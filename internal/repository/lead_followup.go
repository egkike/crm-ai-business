package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of RF23's lead follow-up alert (PRD §3.7 `alerts`, kind
// 'seguimiento-lead'): the scan of the sale tickets that went quiet after a purchase link was sent,
// and the insert with its dedupe.
//
// It decides nothing about the RULE. How many days the threshold is, and whether there is one at all,
// belongs to the application layer (the profile read); here the cutoff arrives already computed. What
// the adapter owns is what only SQL can answer safely:
//
//   - the ticket TYPE, keyed on the internal ID of the seeded 'venta' type and never on its name: the
//     name is editable from the panel, and a rename must not silently stop the rule,
//   - the OPEN rule derived from the configuration — a state with at least one outgoing transition,
//     the same predicate internal/repository/tickets.go and reports.go use, and deliberately NOT
//     `closed_at IS NULL` (the F1 rows carry no closed_at, so that column would read a finished sale
//     as open),
//   - the 'link enviado' event, the one the sale flow records when Hermes shares the purchase link,
//   - the assignee: an unassigned ticket has no seller to follow the lead up, and inventing a target
//     (the area, the client) would address the wrong person,
//   - the activity INSTANT, which is the ticket's most recent event of any kind (an event is activity
//     in this product, so a seller who logs a note restarts the clock),
//   - and the DEDUPE, because it has to be applied by the statement that writes the row.

const (
	// selectStaleSaleTickets is the sweep's scan, in ONE prepared statement: no caller value ever
	// reaches the SQL text (the cutoff and the type id travel as '?'), and the aggregation cannot be
	// split across round trips without changing what "the activity of the ticket" means between two
	// queries.
	//
	// ticket_activity is the ticket's MAX event instant, correlated to its ticket: MAX over the
	// history, not over tickets.updated_at. Two reasons, and the second is the one that bites:
	//
	//   - an event IS activity (a note, a transition, a re-engagement message, the link itself), and
	//     the criterion of this rule is "sin repetir hasta nueva actividad",
	//   - tickets.updated_at moves for reasons that are not activity and does not move for all the
	//     reasons that are, so it is neither sufficient nor necessary.
	//
	// The EXISTS is what requires the link: a sale ticket nobody sent a link for is not a lead waiting
	// for a follow-up. It is an independent predicate (not folded into the MAX), because the event
	// that qualifies the ticket and the event that measures the window are different facts.
	//
	// 'link enviado' is spelled literally — exactly like 'inactividad' and 'overdue' in the sibling
	// adapters — because it is the identity of this read, not a value a caller supplies. Its Go
	// constant (dto.TicketEventKindSaleLink) belongs to the unit that PRODUCES the event, and the
	// vocabulary of ticket_events.kind is open by design (internal/db/schema.go, ddlTicketEvents).
	//
	// The comparison is STRICT (`<`), so a ticket whose last activity lands exactly on the cutoff is
	// not stale yet: the boundary belongs to the ticket, not to the alert. The order
	// (activity_at, id) makes two passes over the same data read alike, which is what lets a sweep be
	// re-run and compared.
	selectStaleSaleTickets = `
WITH ticket_activity AS (
    SELECT ticket_id, MAX(created_at) AS activity_at
    FROM ticket_events
    GROUP BY ticket_id
)
SELECT t.id, t.assigned_to, a.activity_at
FROM tickets t
JOIN ticket_activity a ON a.ticket_id = t.id
WHERE t.ticket_type_id = ?
  AND (t.ticket_type_id, t.state) IN
      (SELECT ticket_type_id, from_state FROM ticket_transitions)
  AND t.assigned_to IS NOT NULL
  AND EXISTS (
      SELECT 1 FROM ticket_events e
      WHERE e.ticket_id = t.id AND e.kind = 'link enviado'
  )
  AND a.activity_at < ?
ORDER BY a.activity_at, t.id`

	// insertLeadFollowUpAlert is the follow-up insert WITH its dedupe: it writes only when no alert of
	// the same kind already carries this (ticket, activity instant), in state pending OR sent.
	//
	// The pair is read out of the payload with json_extract, whose two arguments are BOUND: the ticket
	// id and the instant are data, never SQL text. The pair is the right key — and the ticket alone is
	// not — because a ticket that STAYS quiet never re-alerts (its instant does not move) while a
	// ticket that sees activity and later crosses the threshold a SECOND time must be told again (the
	// new activity produced a new instant).
	//
	// 'seguimiento-lead' is spelled literally here, exactly like 'inactividad' and 'overdue' in their
	// inserts: it is the identity of this statement, not a value a caller supplies.
	insertLeadFollowUpAlert = `
INSERT INTO alerts (id, kind, account_id, payload)
SELECT ?, 'seguimiento-lead', ?, ?
WHERE NOT EXISTS (
    SELECT 1 FROM alerts
    WHERE kind = 'seguimiento-lead'
      AND json_extract(payload, '$.ticket_id') = ?
      AND json_extract(payload, '$.activity_at') = ?
)`
)

// LeadFollowUpRepo is the SQLite adapter of RF23's lead follow-up alert (satisfied by
// domain.LeadFollowUpStore).
type LeadFollowUpRepo struct {
	db *sql.DB
}

// NewLeadFollowUpRepo wires the adapter to its database handle. A nil handle is a fail-closed
// configuration error: an adapter without a database can only fail.
func NewLeadFollowUpRepo(handle *sql.DB) (*LeadFollowUpRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de seguimiento de leads: se requiere una conexión a la base")
	}
	return &LeadFollowUpRepo{db: handle}, nil
}

// ListStaleSaleTickets returns the sale tickets whose most recent event instant is strictly before
// cutoff, oldest activity first.
//
// The type is bound as an argument (never interpolated) and it is the INTERNAL ID of the seeded 'venta'
// type: read from internal/db instead of duplicated here, because two constants would eventually
// disagree and the rule would silently stop selecting anything.
func (r *LeadFollowUpRepo) ListStaleSaleTickets(ctx context.Context, cutoff string) ([]domain.StaleSaleTicket, error) {
	if strings.TrimSpace(cutoff) == "" {
		return nil, errors.New("repositorio de seguimiento de leads: se requiere el instante del barrido")
	}

	rows, err := r.db.QueryContext(ctx, selectStaleSaleTickets, db.TicketTypeVentaID, cutoff)
	if err != nil {
		return nil, fmt.Errorf("repositorio de seguimiento de leads: listar los tickets de venta: %w", err)
	}
	defer func() { _ = rows.Close() }()

	tickets := make([]domain.StaleSaleTicket, 0, 8)
	for rows.Next() {
		var ticket domain.StaleSaleTicket
		if err := rows.Scan(&ticket.TicketID, &ticket.AccountID, &ticket.ActivityAt); err != nil {
			return nil, fmt.Errorf("repositorio de seguimiento de leads: leer un ticket de venta: %w", err)
		}
		tickets = append(tickets, ticket)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de seguimiento de leads: leer los tickets de venta: %w", err)
	}
	return tickets, nil
}

// InsertLeadFollowUpAlert enqueues one follow-up unless the same (ticket, activity instant) is already
// queued or already delivered.
//
// The INSERT ... WHERE NOT EXISTS is a single statement, so the decision and the write cannot
// interleave with another sweep: two ticks racing on the same ticket produce one alert.
func (r *LeadFollowUpRepo) InsertLeadFollowUpAlert(
	ctx context.Context, alert domain.Alert, ticketID, activityAt string,
) (bool, error) {
	if err := validateAlert(alert); err != nil {
		return false, err
	}
	// The statement spells 'seguimiento-lead' itself (it is the identity of this write, and its dedupe
	// is that kind's key), so a caller passing another kind is a programming error, not a request this
	// method can honour.
	if alert.Kind != domain.AlertKindLeadFollowUp {
		return false, fmt.Errorf(
			"repositorio de seguimiento de leads: InsertLeadFollowUpAlert sólo encola seguimiento-lead (%q)", alert.Kind)
	}

	payload, err := eventPayload(alert.Payload)
	if err != nil {
		return false, fmt.Errorf("repositorio de seguimiento de leads: insertar la alerta: %w", err)
	}
	payloadTicket, payloadInstant, err := leadFollowUpKey(payload)
	if err != nil {
		return false, err
	}
	// The dedupe key is ONE fact, so it cannot be spelled twice and disagree: the statement compares
	// the stored pair with the arguments while the row carries the payload, and a mismatch would write
	// an alert the next pass could not dedupe against. It is a programming error, never a semantic
	// rejection.
	if payloadTicket != ticketID || payloadInstant != activityAt {
		return false, errors.New("repositorio de seguimiento de leads: la clave de la alerta no coincide con su payload")
	}

	result, err := r.db.ExecContext(ctx, insertLeadFollowUpAlert,
		alert.ID,
		alert.AccountID,
		payload,
		ticketID,
		activityAt,
	)
	if err != nil {
		return false, fmt.Errorf("repositorio de seguimiento de leads: insertar la alerta: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de seguimiento de leads: confirmar la alerta: %w", err)
	}
	return affected > 0, nil
}

// leadFollowUpKey reads the dedupe key out of the follow-up payload. The two values are what the
// statement compares with json_extract, so they are extracted here once and bound — the adapter never
// searches the JSON text for them.
func leadFollowUpKey(payload string) (ticketID, activityAt string, err error) {
	var document struct {
		TicketID   string `json:"ticket_id"`
		ActivityAt string `json:"activity_at"`
	}
	if err := json.Unmarshal([]byte(payload), &document); err != nil {
		return "", "", fmt.Errorf("repositorio de seguimiento de leads: leer la clave de la alerta: %w", err)
	}
	if document.TicketID == "" || document.ActivityAt == "" {
		return "", "", errors.New("repositorio de seguimiento de leads: el payload de una alerta requiere ticket_id y activity_at")
	}
	return document.TicketID, document.ActivityAt, nil
}
