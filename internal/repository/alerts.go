package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of RF11's pending-alert queue (PRD §3.7
// `alerts`): the two inserts, the overdue scan, the page Hermes reads and the
// delivery report. It decides nothing — the kind, the target and the payload arrive
// already decided by the application layer — and it sends nothing: the queue is the
// whole contract with Hermes ("el backend jamás envía mensajes por sí mismo").
//
// What the adapter DOES own is what only SQL can answer safely:
//
//   - the overdue DEDUPE, because it has to be applied by the statement that writes
//     the row (a scan and an insert separated by a round trip can both observe "no
//     alert yet"),
//   - the "is this ticket open?" rule, which is derived from the CONFIGURED
//     transitions — the same expression the ticket list statements use — and never
//     from `closed_at IS NULL`,
//   - the queue ORDER, which is the order of alerts_pending_idx (state, created_at,
//     id) and the order RF11 promises: alerts accumulated while Hermes was down
//     arrive "en orden, sin duplicados".

// The alert statements. Each one is a constant, parameterized with '?', and no
// caller value ever reaches the SQL text.
const (
	// insertAlert is the plain insert of one alert of a known kind. The target
	// columns travel as bound values and may be NULL (the schema CHECKs that at
	// least one of them survives); state, created_at and sent_at are the schema's
	// own defaults, so a caller never chooses when a row was created.
	insertAlert = `
INSERT INTO alerts (id, kind, client_id, account_id, area_id, payload) VALUES (?, ?, ?, ?, ?, ?)`

	// insertOverdueAlert is the overdue insert WITH its dedupe: it writes only when
	// no alert of the same kind already carries this (ticket, deadline) pair, in
	// state pending OR sent.
	//
	// The key is read out of the payload with json_extract, whose two arguments are
	// BOUND: the ticket id and the deadline are data, never SQL text. The pair is the
	// right key — and the ticket alone is not — because a delivered overdue must
	// never be re-delivered for the same deadline (RF11) while a ticket that enters
	// a NEW state with a NEW deadline is a new fact the business must hear about.
	//
	// 'overdue' is spelled literally here, exactly like 'pending' in the queue read:
	// it is the identity of this statement, not a value a caller supplies.
	insertOverdueAlert = `
INSERT INTO alerts (id, kind, area_id, account_id, payload)
SELECT ?, 'overdue', ?, ?, ?
WHERE NOT EXISTS (
    SELECT 1 FROM alerts
    WHERE kind = 'overdue'
      AND json_extract(payload, '$.ticket_id') = ?
      AND json_extract(payload, '$.deadline_at') = ?
)`

	// alertColumns is the projection every alert read shares, so the entity is filled
	// by one scan helper and cannot drift between queries.
	alertColumns = `id, kind, client_id, account_id, area_id, state, payload, created_at, sent_at`

	// selectPendingAlerts is the page behind `get_pending_alerts`, in the order of
	// alerts_pending_idx (state, created_at, id) — oldest first, which is what makes
	// a backlog deliverable in the order it happened.
	//
	// The narrowing is BOUND and static:
	//
	//   - `? = 1` is the unrestricted view (owner/admin).
	//   - the second disjunct resolves the caller's areas with json_each over ONE
	//     bound JSON array instead of a dynamically built `IN (?, ?, ...)`: the
	//     placeholder count never depends on data, so no caller input shapes SQL text
	//     (the same rule the ticket visibility clause follows).
	//   - the third is the alert addressed to the caller's own account.
	//
	// The zero query ("no identity, no areas") therefore answers an empty page: the
	// fail-closed direction, exactly like the RF8 ticket clause.
	selectPendingAlerts = `
SELECT ` + alertColumns + `
FROM alerts
WHERE state = 'pending'
  AND (? = 1
       OR (area_id IS NOT NULL AND area_id IN (SELECT value FROM json_each(?)))
       OR account_id = ?)
ORDER BY created_at, id
LIMIT ? OFFSET ?`

	// markAlertSent records the delivery and returns the row, in ONE statement.
	//
	//   - sent_at keeps its FIRST value (COALESCE): a repeated report is the same
	//     delivery, not a later one, and the queue's trace must say when Hermes
	//     actually told the person.
	//   - the WHERE only names the id, so re-marking an already-sent alert matches
	//     the row again and answers it unchanged: idempotent success, which is what a
	//     retried delivery report deserves. An id no row carries answers ErrNoRows,
	//     which the adapter reports as found=false.
	markAlertSent = `
UPDATE alerts
SET state = 'sent',
    sent_at = COALESCE(sent_at, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
WHERE id = ?
RETURNING ` + alertColumns

	// selectOverdueTickets is the sweep's scan: the tickets whose stored deadline has
	// passed, oldest deadline first.
	//
	// "Open" is the CONFIGURATION-derived rule of the ticket reads (a state with at
	// least one outgoing transition), spelled with the same non-correlated set
	// membership as ticketIsOpen — and deliberately NOT `closed_at IS NULL`: the F1
	// rows converted by migration 5 carry no closed_at, so that column would read
	// them all as open (L10 of the feature doc).
	//
	// deadline_at IS NOT NULL excludes the states that declare none (a NULL compared
	// with a string is never true anyway, but the predicate documents the rule), and
	// the target columns travel so the application layer can apply the area → account
	// precedence. The rows with neither are NOT filtered here: the adapter reports
	// what the schema holds and the sweeper decides who is told (and skips the ticket
	// nobody can be told about).
	selectOverdueTickets = `
SELECT t.id, t.area_id, t.assigned_to, t.deadline_at
FROM tickets t
WHERE (t.ticket_type_id, t.state) IN
      (SELECT ticket_type_id, from_state FROM ticket_transitions)
  AND t.deadline_at IS NOT NULL
  AND t.deadline_at < ?
ORDER BY t.deadline_at, t.id`
)

// AlertsRepo is the SQLite adapter of the pending-alert queue (satisfied by
// domain.AlertStore).
type AlertsRepo struct {
	db *sql.DB
}

// NewAlertsRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error: an adapter without a database can only fail.
func NewAlertsRepo(handle *sql.DB) (*AlertsRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de alertas: se requiere una conexión a la base")
	}
	return &AlertsRepo{db: handle}, nil
}

// InsertAlert enqueues one alert exactly as it is given.
func (r *AlertsRepo) InsertAlert(ctx context.Context, alert domain.Alert) error {
	if err := validateAlert(alert); err != nil {
		return err
	}

	// An empty payload is stored as the empty object, exactly like a ticket event:
	// the column CHECKs json_valid and defaults to '{}', and a kind that carries no
	// data should not force its caller to spell one.
	payload, err := eventPayload(alert.Payload)
	if err != nil {
		return fmt.Errorf("repositorio de alertas: insertar la alerta: %w", err)
	}

	if _, err := r.db.ExecContext(ctx, insertAlert,
		alert.ID,
		string(alert.Kind),
		nullText(alert.ClientID),
		nullText(alert.AccountID),
		nullText(alert.AreaID),
		payload,
	); err != nil {
		return fmt.Errorf("repositorio de alertas: insertar la alerta: %w", err)
	}
	return nil
}

// InsertOverdueAlert enqueues one overdue alert unless the same (ticket, deadline)
// is already queued or already delivered.
//
// The INSERT ... WHERE NOT EXISTS is a single statement, so the decision and the
// write cannot interleave with another sweep: two ticks racing on the same ticket
// produce one alert, which is the "sin duplicados" half of RF11's criterion.
func (r *AlertsRepo) InsertOverdueAlert(ctx context.Context, alert domain.Alert) (bool, error) {
	if err := validateAlert(alert); err != nil {
		return false, err
	}
	// The statement spells 'overdue' itself (it is the identity of this write, and its
	// dedupe is that kind's key), so a caller passing another kind is a programming
	// error, not a request this method can honour.
	if alert.Kind != domain.AlertKindOverdue {
		return false, fmt.Errorf("repositorio de alertas: InsertOverdueAlert sólo encola vencidos (%q)", alert.Kind)
	}

	payload, err := eventPayload(alert.Payload)
	if err != nil {
		return false, fmt.Errorf("repositorio de alertas: insertar el vencido: %w", err)
	}
	ticketID, deadlineAt, err := overdueKey(payload)
	if err != nil {
		return false, err
	}

	result, err := r.db.ExecContext(ctx, insertOverdueAlert,
		alert.ID,
		nullText(alert.AreaID),
		nullText(alert.AccountID),
		payload,
		ticketID,
		deadlineAt,
	)
	if err != nil {
		return false, fmt.Errorf("repositorio de alertas: insertar el vencido: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de alertas: confirmar el vencido: %w", err)
	}
	return affected > 0, nil
}

// ListOverdueTickets returns the open tickets whose deadline is before now.
func (r *AlertsRepo) ListOverdueTickets(ctx context.Context, now string) ([]domain.OverdueTicket, error) {
	if strings.TrimSpace(now) == "" {
		return nil, errors.New("repositorio de alertas: se requiere el instante del barrido")
	}

	rows, err := r.db.QueryContext(ctx, selectOverdueTickets, now)
	if err != nil {
		return nil, fmt.Errorf("repositorio de alertas: listar los vencidos: %w", err)
	}
	defer func() { _ = rows.Close() }()

	due := make([]domain.OverdueTicket, 0, 8)
	for rows.Next() {
		var (
			ticket  domain.OverdueTicket
			areaID  sql.NullString
			account sql.NullString
		)
		if err := rows.Scan(&ticket.TicketID, &areaID, &account, &ticket.DeadlineAt); err != nil {
			return nil, fmt.Errorf("repositorio de alertas: leer un vencido: %w", err)
		}
		ticket.AreaID = areaID.String
		ticket.AccountID = account.String
		due = append(due, ticket)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de alertas: leer los vencidos: %w", err)
	}
	return due, nil
}

// ListPendingAlerts returns one page of the pending queue, oldest first.
func (r *AlertsRepo) ListPendingAlerts(ctx context.Context, query domain.PendingAlertQuery) ([]domain.Alert, error) {
	if query.Limit <= 0 {
		return nil, errors.New("repositorio de alertas: la página requiere un límite positivo")
	}
	if query.Offset < 0 {
		return nil, errors.New("repositorio de alertas: la página requiere un desplazamiento no negativo")
	}

	unrestrictedFlag := 0
	if query.Unrestricted {
		unrestrictedFlag = 1
	}

	// The caller's areas travel as ONE bound JSON array (see selectPendingAlerts).
	// An empty list is marshaled as [] (never null), so json_each yields no rows and
	// the area half of the filter matches nothing.
	areas := query.AreaIDs
	if areas == nil {
		areas = []string{}
	}
	areaDocument, err := json.Marshal(areas)
	if err != nil {
		return nil, fmt.Errorf("repositorio de alertas: serializar las áreas del filtro: %w", err)
	}

	rows, err := r.db.QueryContext(ctx, selectPendingAlerts,
		unrestrictedFlag,
		string(areaDocument),
		query.ViewerID,
		query.Limit,
		query.Offset,
	)
	if err != nil {
		return nil, fmt.Errorf("repositorio de alertas: listar las pendientes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	alerts := make([]domain.Alert, 0, query.Limit)
	for rows.Next() {
		alert, err := scanAlert(rows)
		if err != nil {
			return nil, fmt.Errorf("repositorio de alertas: leer una alerta: %w", err)
		}
		alerts = append(alerts, alert)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de alertas: leer las pendientes: %w", err)
	}
	return alerts, nil
}

// MarkAlertSent records the delivery of the alert id and returns the stored row.
//
// found=false is "no alert carries that id" — a semantic rejection the use case
// phrases. A row that was already sent is returned unchanged (its first sent_at),
// which is the idempotent success RF11 needs for a retried report.
func (r *AlertsRepo) MarkAlertSent(ctx context.Context, id string) (domain.Alert, bool, error) {
	if strings.TrimSpace(id) == "" {
		return domain.Alert{}, false, errors.New("repositorio de alertas: se requiere el id de la alerta")
	}

	alert, err := scanAlert(r.db.QueryRowContext(ctx, markAlertSent, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Alert{}, false, nil
	}
	if err != nil {
		return domain.Alert{}, false, fmt.Errorf("repositorio de alertas: marcar la alerta: %w", err)
	}
	return alert, true, nil
}

// scanAlert fills the entity from one row.
func scanAlert(row scanner) (domain.Alert, error) {
	var (
		alert     domain.Alert
		kind      string
		clientID  sql.NullString
		accountID sql.NullString
		areaID    sql.NullString
		sentAt    sql.NullString
	)
	if err := row.Scan(
		&alert.ID,
		&kind,
		&clientID,
		&accountID,
		&areaID,
		&alert.State,
		&alert.Payload,
		&alert.CreatedAt,
		&sentAt,
	); err != nil {
		return domain.Alert{}, err
	}

	alert.Kind = domain.AlertKind(kind)
	alert.ClientID = clientID.String
	alert.AccountID = accountID.String
	alert.AreaID = areaID.String
	alert.SentAt = sentAt.String
	return alert, nil
}

// validateAlert rejects an alert the schema would refuse, so the caller reads an
// internal error before a statement instead of a driver failure in the middle of a
// pass.
//
// These are PROGRAMMING errors (the application layer builds the row), which is why
// they are untranslated and unwrapped — the opposite of a semantic rejection.
func validateAlert(alert domain.Alert) error {
	if alert.ID == "" {
		return errors.New("repositorio de alertas: la alerta no tiene id interno")
	}
	if !knownAlertKind(alert.Kind) {
		return fmt.Errorf("repositorio de alertas: el tipo de alerta %q no pertenece al vocabulario del PRD", alert.Kind)
	}
	if alert.ClientID == "" && alert.AccountID == "" && alert.AreaID == "" {
		return errors.New("repositorio de alertas: la alerta no tiene destino (cliente, cuenta o área)")
	}
	// The payload is normalized and validated by eventPayload (the same helper the
	// ticket events use): '{}' when the kind carries no data, and a readable internal
	// error when the document is not JSON.
	return nil
}

// knownAlertKind reports whether kind is one of the closed vocabulary of PRD §3.7.
// The schema CHECKs the same list; asking here keeps the failure a readable internal
// error instead of a constraint violation.
func knownAlertKind(kind domain.AlertKind) bool {
	switch kind {
	case domain.AlertKindOverdue,
		domain.AlertKindOnEnter,
		domain.AlertKindOnExit,
		domain.AlertKindInactivity,
		domain.AlertKindNewTicket,
		domain.AlertKindPossibleDuplicate,
		domain.AlertKindLeadFollowUp:
		return true
	}
	return false
}

// overdueKey reads the dedupe key out of the overdue payload. The two values are
// what the statement compares with json_extract, so they are extracted here once and
// bound — the adapter never searches the JSON text for them.
func overdueKey(payload string) (ticketID, deadlineAt string, err error) {
	var document struct {
		TicketID   string `json:"ticket_id"`
		DeadlineAt string `json:"deadline_at"`
	}
	if err := json.Unmarshal([]byte(payload), &document); err != nil {
		return "", "", fmt.Errorf("repositorio de alertas: leer la clave del vencido: %w", err)
	}
	if document.TicketID == "" || document.DeadlineAt == "" {
		return "", "", errors.New("repositorio de alertas: el payload de un vencido requiere ticket_id y deadline_at")
	}
	return document.TicketID, document.DeadlineAt, nil
}
