package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of RF11 (notificaciones como alertas
// pendientes): "scheduler in-process (tick configurable) inserta alertas pendientes
// por: deadlines vencidos (overdue), reglas on-enter/on-exit, ... tickets nuevos por
// área; Hermes las recoge con `get_pending_alerts` y las marca con
// `mark_alert_as_sent`. El backend jamás envía mensajes por sí mismo".
//
// The sentence splits the file in three, and the split is the design:
//
//   - The EVENT-DRIVEN alerts (on-enter, on-exit, nuevo-ticket) are enqueued by the
//     use cases that CAUSE them — see the notify* methods below, called from
//     CreateTicket.Execute and TransitionTicket.Execute. A scheduler that polled for
//     state changes could not order them: it would have to reconstruct "did this
//     ticket enter a state with a rule?" from the history, and it would deliver the
//     news minutes late because a tick came between the two.
//   - The TICK-DRIVEN alert (overdue) is the one a poll can answer, and it is the
//     only thing the scheduler of internal/scheduler runs (AlertSweeper.Sweep).
//   - The Hermes side (GetPendingAlerts, MarkAlertAsSent) reads and closes the
//     queue. It never sends either: it answers the tool call that delivered.
//
// Nothing here talks to a channel. The queue is the whole contract (RF11), which is
// what makes "si Hermes cae, las alertas se acumulan y se entregan a su vuelta" true
// without any retry logic in the backend.

const (
	// DefaultAlertListLimit is the page size of the pending queue when the caller
	// sends none: the same default the ticket list uses, for the same reason (the
	// page travels into the agent's context).
	DefaultAlertListLimit = 20

	// MaxAlertListLimit bounds one page of the queue. RF11's page has no business
	// meaning beyond "what is waiting": an unbounded one would let the agent pull
	// the whole accumulated backlog of a two-hour outage into a single context
	// window, which is exactly what the pagination exists to avoid.
	MaxAlertListLimit = 50
)

// The semantic failures of this file. They are built per call so the code stays a
// single spelling (see the sentinels in internal/application/usecase/errors.go for
// the shared ones).
var (
	// errAlertIDRequired rejects a delivery report that names no alert.
	errAlertIDRequired error = newSemanticError(CodeInvalidAlert,
		"el identificador de la alerta es obligatorio.")

	// errAlertNotFound rejects an alert id no row carries. The rejection is
	// semantic, not internal: Hermes reports the delivery of an id it read from the
	// queue, and a miss means the id is wrong, not that the backend broke.
	errAlertNotFound error = newSemanticError(CodeAlertNotFound,
		"no existe una alerta con ese identificador.")
)

// requireAlertReader re-asserts the permission of the queue read: the alerts are
// the team's worklist, so every internal role reads the ones addressed to it and a
// client reads none (RF11 names Hermes as the only consumer, and Hermes speaks for
// the business).
func requireAlertReader(caller auth.Caller) error {
	if caller.Role.IsInternal() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed, "tu rol no permite leer las alertas del negocio.")
}

// requireAlertMarker re-asserts the permission of the delivery report: the same
// internal roles, independently of the transport's registry (double RBAC).
func requireAlertMarker(caller auth.Caller) error {
	if caller.Role.IsInternal() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed, "tu rol no permite marcar alertas del negocio.")
}

// The alert payload documents. Typed structs instead of maps, for the reason the
// event payloads are typed: a key cannot be invented at a call site, and a reader of
// one kind always knows what it holds.
//
// The overdue payload is also the DEDUPE KEY of that kind (the store matches
// ticket_id + deadline_at), so its two fields are a contract, not decoration.
type (
	// nuevoTicketAlertPayload is the payload of a 'nuevo-ticket' alert: the ticket
	// that was opened, in which state and of which configured type. It carries no
	// client identifier — the alert goes to the AREA, and the ticket id is what the
	// staff needs to pick the work up.
	nuevoTicketAlertPayload struct {
		TicketID   string          `json:"ticket_id"`
		TicketType string          `json:"ticket_type"`
		State      dto.TicketState `json:"state"`
	}

	// ticketStateAlertPayload is the payload of an on-enter/on-exit alert: the pair
	// that moved, so the message can say "el ticket X pasó de A a B" without a
	// second read of the ticket.
	ticketStateAlertPayload struct {
		TicketID string          `json:"ticket_id"`
		From     dto.TicketState `json:"from"`
		To       dto.TicketState `json:"to"`
	}

	// overdueAlertPayload is the payload of a deadline alert, and the dedupe key of
	// its kind: at most one overdue alert per (ticket, deadline), pending OR sent, so
	// a delivered overdue re-arms only when the ticket's deadline changes (RF11:
	// "no se re-entrega en la siguiente pasada").
	overdueAlertPayload struct {
		TicketID   string `json:"ticket_id"`
		DeadlineAt string `json:"deadline_at"`
	}
)

// encodeAlertPayload marshals one alert payload document.
func encodeAlertPayload(payload any) (string, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("alerts: serializar el payload: %w", err)
	}
	return string(encoded), nil
}

// newAlert builds one queued alert with a fresh identity: the application layer
// generates the id (the same convention the ticket creation and the area creation
// follow, so no adapter invents identity).
func newAlert(kind domain.AlertKind, targetArea, targetAccount, payload string) (domain.Alert, error) {
	id, err := newUUID()
	if err != nil {
		return domain.Alert{}, fmt.Errorf("alerts: generar el identificador: %w", err)
	}
	return domain.Alert{
		ID:        id,
		Kind:      kind,
		AreaID:    targetArea,
		AccountID: targetAccount,
		Payload:   payload,
	}, nil
}

// emitAlert enqueues one alert, or writes nothing when no writer is wired.
//
// A nil writer is not an error: the option that attaches it (WithAlertWriter) is a
// NOTIFICATION seam, and a use case built without it (the fixtures of this package,
// a future single-purpose job) executes exactly the same workflow. What may never
// happen is an alert that half-exists, which is why the id and the payload are
// built before the write.
func emitAlert(ctx context.Context, writer AlertWriter, kind domain.AlertKind, targetArea, targetAccount, payload string) error {
	if writer == nil {
		return nil
	}
	alert, err := newAlert(kind, targetArea, targetAccount, payload)
	if err != nil {
		return err
	}
	if err := writer.InsertAlert(ctx, alert); err != nil {
		return fmt.Errorf("alerts: encolar la alerta '%s': %w", kind, err)
	}
	return nil
}

// ticketAlertTarget applies the target precedence of the ticket-driven alerts:
// the ticket's AREA first, then the account it is assigned to, and no target at all
// when the ticket has neither.
//
// Why the area wins: RF6 pins it verbatim for the overdue rule ("se genera una
// alerta `overdue` pendiente para el área asignada"), and an area is where work is
// taken from ("el pool del área"), so a notification addressed to the area reaches
// whoever is on duty instead of somebody who may be away.
//
// Why no target means NO alert: the schema CHECKs that at least one target is
// present (an alert nobody can be told about would sit in the queue forever), and
// picking the CLIENT instead would be a different product decision — RF6 sends the
// business's overdue notice to the area, never to the person waiting. The skip is
// therefore fail-closed and documented at the call site rather than a silent guess.
func ticketAlertTarget(areaID, accountID string) (targetArea, targetAccount string, ok bool) {
	if areaID != "" {
		return areaID, "", true
	}
	if accountID != "" {
		return "", accountID, true
	}
	return "", "", false
}

// notifyNewTicket enqueues the RF11 "tickets nuevos por área" alert of a freshly
// created ticket.
//
// It fires only when the ticket's TYPE declares a default area: the alert is
// addressed to the area (see ticketAlertTarget), and the seeded 'consulta' template
// declares none — an arealess new ticket has nobody to notify, so the engine skips
// it instead of writing a row the schema would refuse or inventing a target the
// configuration never named.
func (uc *CreateTicket) notifyNewTicket(ctx context.Context, config domain.WorkflowConfig, ticketID string) error {
	targetArea, targetAccount, ok := ticketAlertTarget(config.DefaultAreaID, "")
	if !ok {
		return nil
	}

	payload, err := encodeAlertPayload(nuevoTicketAlertPayload{
		TicketID:   ticketID,
		TicketType: config.TypeName,
		State:      dto.TicketState(config.InitialState),
	})
	if err != nil {
		return fmt.Errorf("tickets: notificar el ticket nuevo: %w", err)
	}
	return emitAlert(ctx, uc.wiring.writer, domain.AlertKindNewTicket, targetArea, targetAccount, payload)
}

// notifyStateAlerts enqueues the on-exit and on-enter alerts of one applied
// transition (RF6: "notificación on-enter/on-exit").
//
// The two rules are read from the states, not from the transition: leaving `from`
// fires 'from'.OnExitAlert and entering destination fires destination.OnEnterAlert,
// which is exactly what the Owner declared and what the schema stores as two integer
// flags. The order is chronological (exit, then enter), so the queue reads like the
// history does.
//
// The ticket passed here is the one read BACK after the guarded write, so its area
// and its assignee — including the one the round-robin rule just set — are the ones
// the alert targets. A stale read would address the notification to whoever was on
// duty before the transition.
func (uc *TransitionTicket) notifyStateAlerts(
	ctx context.Context,
	config domain.WorkflowConfig,
	from string,
	destination domain.StateConfig,
	updated dto.TicketRecord,
) error {
	targetArea, targetAccount, ok := ticketAlertTarget(updated.AreaID, updated.AssignedTo)
	if !ok {
		// The fail-closed skip: an arealess, unassigned ticket has nobody to
		// notify, and the alerts target CHECK would refuse the row anyway.
		return nil
	}

	origin, declared := config.State(from)
	if !declared {
		// Unreachable: the transition only applies between states the config
		// declares (Validate rejects the config otherwise), so the state the ticket
		// left is always one of them. Kept local instead of trusting it.
		return nil
	}
	if !origin.OnExitAlert && !destination.OnEnterAlert {
		return nil
	}

	payload, err := encodeAlertPayload(ticketStateAlertPayload{
		TicketID: updated.ID,
		From:     dto.TicketState(from),
		To:       dto.TicketState(destination.Name),
	})
	if err != nil {
		return fmt.Errorf("tickets: notificar la transición: %w", err)
	}

	if origin.OnExitAlert {
		if err := emitAlert(ctx, uc.wiring.writer, domain.AlertKindOnExit, targetArea, targetAccount, payload); err != nil {
			return err
		}
	}
	if destination.OnEnterAlert {
		if err := emitAlert(ctx, uc.wiring.writer, domain.AlertKindOnEnter, targetArea, targetAccount, payload); err != nil {
			return err
		}
	}
	return nil
}

// AlertSweeper is the tick-driven job of RF11: one pass over the tickets whose
// configured deadline has passed, enqueueing one overdue alert each.
//
// It is the ONLY thing the scheduler runs, and the scheduler is its only caller
// (internal/scheduler.RunAlertSweeper), which is why it is a use case and not a
// goroutine of its own: the loop owns the clock and the panic recovery, and this
// owns the semantics.
//
// # Who inserts
//
// The sweeper inserts, and the store only says whether the alert already existed
// (domain.AlertStore.InsertOverdueAlert). The alternative — a single repository
// statement that scanned, deduped and inserted — would have to generate ids in SQL,
// and every identity of this product is generated by the application layer. Keeping
// the insert here also keeps the DECISION testable without a database: the target
// precedence and the "skip a ticket nobody can be told about" rule are pinned by a
// use-case test over a double.
//
// # The clock
//
// The instant is read ONCE per sweep and compared against every candidate: a sweep
// is one moment, and every deadline it judges is judged against that same moment. It
// comes from the Clock port (clock.go), so the moment is the one the caller's clock
// answers — the wall clock in production, a fixed one in a test, which is what makes
// "this alert is not due yet, and now it is" an assertion instead of a race against
// time.Now().
type AlertSweeper struct {
	alerts domain.AlertStore
	wiring *ticketOptions
}

// NewAlertSweeper wires the sweeper. The store is fail-closed: without it there is
// nothing to scan and nothing to enqueue.
//
// It takes the ticket engine's option set (TicketOption) because the sweep belongs to
// that engine and shares its one wiring that time depends on: the clock. A
// notification seam passed here is REFUSED — the sweep enqueues its own alerts in the
// store, it never re-notifies through the engine's writer, and accepting one would
// turn a wiring mistake into a silent no-op.
func NewAlertSweeper(alerts domain.AlertStore, options ...TicketOption) (*AlertSweeper, error) {
	if alerts == nil {
		return nil, errors.New("alerts: se requiere un AlertStore para barrer los vencidos")
	}
	wiring, err := applyTicketOptions(options)
	if err != nil {
		return nil, err
	}
	if wiring.writer != nil {
		return nil, errors.New("alerts: el barrido no acepta un AlertWriter: encola los vencidos en el AlertStore")
	}
	return &AlertSweeper{alerts: alerts, wiring: wiring}, nil
}

// Sweep is one tick: it returns how many alerts it CREATED, which is what a log
// line and a test need (a deduped candidate is not news).
//
// A failure aborts the pass and reports what was already enqueued: the alerts of the
// tickets before the failure are real, and pretending the pass was atomic would be
// worse than saying how far it got. The scheduler treats the error as "record and
// keep ticking", which is the recovery RF11 describes ("si Hermes cae, las alertas
// se acumulan": the backend neither retries nor gives up).
func (uc *AlertSweeper) Sweep(ctx context.Context) (int, error) {
	// One read of the clock for the whole pass: every candidate is judged against
	// the same instant, formatted in the ticket column's layout so it sorts against
	// the stored deadlines.
	now := uc.wiring.clock.Now().UTC().Format(ticketTimestampLayout)

	due, err := uc.alerts.ListOverdueTickets(ctx, now)
	if err != nil {
		return 0, fmt.Errorf("alerts: listar los tickets vencidos: %w", err)
	}

	created := 0
	for _, ticket := range due {
		targetArea, targetAccount, ok := ticketAlertTarget(ticket.AreaID, ticket.AccountID)
		if !ok {
			// The scan already excludes these rows; the rule is repeated here so the
			// sweeper cannot enqueue an untargeted alert even if a future statement
			// stopped filtering (defense in depth).
			continue
		}

		payload, err := encodeAlertPayload(overdueAlertPayload{
			TicketID:   ticket.TicketID,
			DeadlineAt: ticket.DeadlineAt,
		})
		if err != nil {
			return created, fmt.Errorf("alerts: preparar el vencido del ticket %s: %w", ticket.TicketID, err)
		}

		alert, err := newAlert(domain.AlertKindOverdue, targetArea, targetAccount, payload)
		if err != nil {
			return created, err
		}

		wasCreated, err := uc.alerts.InsertOverdueAlert(ctx, alert)
		if err != nil {
			return created, fmt.Errorf("alerts: encolar el vencido del ticket %s: %w", ticket.TicketID, err)
		}
		if wasCreated {
			created++
		}
	}
	return created, nil
}

// GetPendingAlerts is the RF11 read behind get_pending_alerts: the pending queue,
// oldest first, narrowed by the caller's role.
//
// The narrowing is RF8's rule applied to alerts, and it is computed HERE from the
// resolved caller — never transported:
//
//   - owner and admin read the whole queue (they see the whole business),
//   - a staff member reads the alerts targeted at the areas it belongs to (resolved
//     through the SAME seam RF8 uses, domain.AreaStore.ListAreasByAccount) plus the
//     ones targeted at its own account,
//   - a staff member without a resolved identity fails closed, exactly like the
//     ticket visibility rule does: a view that cannot be bounded must not be widened.
type GetPendingAlerts struct {
	alerts domain.AlertStore
	areas  domain.AreaStore
}

// NewGetPendingAlerts wires the use case. Both ports are fail-closed: without the
// store there is no queue, and without the areas a staff page could not be bounded
// to its own areas.
func NewGetPendingAlerts(alerts domain.AlertStore, areas domain.AreaStore) (*GetPendingAlerts, error) {
	if alerts == nil {
		return nil, errors.New("alerts: se requiere un AlertStore para leer las alertas")
	}
	if areas == nil {
		return nil, errors.New("alerts: se requiere un AreaStore para acotar las alertas del staff")
	}
	return &GetPendingAlerts{alerts: alerts, areas: areas}, nil
}

// Execute returns the page of pending alerts the caller may see.
func (uc *GetPendingAlerts) Execute(ctx context.Context, caller auth.Caller, query dto.AlertQuery) (dto.AlertListResult, error) {
	if err := requireAlertReader(caller); err != nil {
		return dto.AlertListResult{}, err
	}

	query = normalizeAlertQuery(query)

	narrowing := domain.PendingAlertQuery{Limit: query.Limit, Offset: query.Offset}
	if caller.Role.CanManageWorkflows() {
		narrowing.Unrestricted = true
	} else {
		if strings.TrimSpace(caller.ID) == "" {
			return dto.AlertListResult{}, errors.New("alerts: el staff necesita una identidad resuelta para ver sus alertas")
		}
		areas, err := uc.areas.ListAreasByAccount(ctx, caller.ID)
		if err != nil {
			return dto.AlertListResult{}, fmt.Errorf("alerts: resolver las áreas del staff: %w", err)
		}
		narrowing.ViewerID = caller.ID
		narrowing.AreaIDs = make([]string, 0, len(areas))
		for _, area := range areas {
			narrowing.AreaIDs = append(narrowing.AreaIDs, area.ID)
		}
	}

	alerts, err := uc.alerts.ListPendingAlerts(ctx, narrowing)
	if err != nil {
		return dto.AlertListResult{}, fmt.Errorf("alerts: listar las alertas pendientes: %w", err)
	}

	records := make([]dto.AlertRecord, 0, len(alerts))
	for _, alert := range alerts {
		records = append(records, newAlertRecord(alert))
	}
	return dto.AlertListResult{Alerts: records, Limit: query.Limit, Offset: query.Offset}, nil
}

// normalizeAlertQuery applies the page policy of the queue: absent (or nonsense)
// means the default, an oversized page is capped, and a negative offset is zero —
// the same rules the ticket list applies, so the two tools read alike.
func normalizeAlertQuery(query dto.AlertQuery) dto.AlertQuery {
	switch {
	case query.Limit <= 0:
		query.Limit = DefaultAlertListLimit
	case query.Limit > MaxAlertListLimit:
		query.Limit = MaxAlertListLimit
	}
	if query.Offset < 0 {
		query.Offset = 0
	}
	return query
}

// newAlertRecord carries one stored alert to the application boundary. The domain
// entity speaks domain.AlertKind; the carrier speaks the stored string, which is
// what the wire announces.
func newAlertRecord(alert domain.Alert) dto.AlertRecord {
	return dto.AlertRecord{
		ID:        alert.ID,
		Kind:      string(alert.Kind),
		ClientID:  alert.ClientID,
		AccountID: alert.AccountID,
		AreaID:    alert.AreaID,
		State:     alert.State,
		Payload:   alert.Payload,
		CreatedAt: alert.CreatedAt,
		SentAt:    alert.SentAt,
	}
}

// MarkAlertAsSent is the RF11 delivery report behind mark_alert_as_sent: "Hermes
// las recoge con `get_pending_alerts` y las marca con `mark_alert_as_sent` ...
// cuando Hermes consulta y entrega, entonces queda `sent` y no se re-entrega en la
// siguiente pasada".
//
// Re-marking an alert that is already sent is SUCCESS: Hermes retrying a report it
// is not sure about must not be counted as a failure, and the first sent_at is the
// honest instant of delivery (the store keeps it; see domain.AlertStore).
//
// The report is NOT narrowed per area, and the reason is RF11's own contract: the
// alert id comes from the page the caller just read, so a staff member can only mark
// what it was allowed to see. Scoping the write would need a read port this unit
// does not have, and the queue is internal — no client can reach either tool.
type MarkAlertAsSent struct {
	alerts domain.AlertStore
}

// NewMarkAlertAsSent wires the use case.
func NewMarkAlertAsSent(alerts domain.AlertStore) (*MarkAlertAsSent, error) {
	if alerts == nil {
		return nil, errors.New("alerts: se requiere un AlertStore para marcar alertas")
	}
	return &MarkAlertAsSent{alerts: alerts}, nil
}

// Execute reports the delivery of alertID.
func (uc *MarkAlertAsSent) Execute(ctx context.Context, caller auth.Caller, alertID string) (dto.AlertSentResult, error) {
	if err := requireAlertMarker(caller); err != nil {
		return dto.AlertSentResult{}, err
	}

	trimmed := strings.TrimSpace(alertID)
	if trimmed == "" {
		return dto.AlertSentResult{}, errAlertIDRequired
	}

	alert, found, err := uc.alerts.MarkAlertSent(ctx, trimmed)
	if err != nil {
		return dto.AlertSentResult{}, fmt.Errorf("alerts: marcar la alerta como enviada: %w", err)
	}
	if !found {
		return dto.AlertSentResult{}, errAlertNotFound
	}
	return dto.AlertSentResult{Alert: newAlertRecord(alert)}, nil
}
