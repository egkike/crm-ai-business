package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the F2 T6 contract (odd/tasks/workflow-engine.md, S6/S2):
// RF11's alert queue. Three behaviours are pinned here, each through the public
// surface and never by inspecting storage:
//
//   - the EVENT-DRIVEN alerts the engine enqueues (nuevo-ticket, on-enter,
//     on-exit) and the target precedence that decides who is told,
//   - the TICK-DRIVEN overdue sweep and its dedupe key,
//   - the two Hermes tools (get_pending_alerts, mark_alert_as_sent) and their
//     role narrowing, which is RF8's rule applied to the queue.
//
// The store doubles record what the use cases ask for; the SQL those requests turn
// into is pinned by internal/repository/alerts_test.go against a migrated database.

// alertWorkflow is a pipeline whose states declare the notification rules of RF6
// and whose type declares the default area the seeded 'venta' template links:
// 'nuevo' notifies on exit, 'en-proceso' on both sides, and 'listo' on entry.
func alertWorkflow() domain.WorkflowConfig {
	return domain.WorkflowConfig{
		TypeName:      "avisos",
		DefaultAreaID: ventasArea,
		InitialState:  "nuevo",
		States: []domain.StateConfig{
			{Name: "nuevo", OnExitAlert: true},
			{Name: "en-proceso", OnEnterAlert: true, OnExitAlert: true},
			{Name: "listo", OnEnterAlert: true},
		},
		Transitions: []domain.TransitionConfig{
			{From: "nuevo", To: "en-proceso", MinRole: domain.TransitionRoleStaff},
			{From: "en-proceso", To: "listo", MinRole: domain.TransitionRoleStaff},
		},
	}
}

// fakeAlerts is the domain.AlertStore double. It records the writes and answers
// the reads from an in-memory queue, so a test can observe which alerts the engine
// enqueued and which page the tool answered.
type fakeAlerts struct {
	pending  []domain.Alert
	inserted []domain.Alert
	overdue  []domain.OverdueTicket
	marked   []string
	queries  []domain.PendingAlertQuery

	// sweepNow records the instant each sweep compared against, in the order the
	// sweeps ran.
	sweepNow []string

	// judgeDeadlines makes ListOverdueTickets answer what the SQL adapter answers:
	// which candidates are already due AT THE INSTANT IT IS ASKED ABOUT. It is off
	// by default because the dedupe and target tests only care about what the
	// sweeper does with the candidates; switching it on is how a test pins that the
	// due-ness of an alert follows the clock it was given.
	judgeDeadlines bool

	// overdueCreated is the answer InsertOverdueAlert gives: created=false is the
	// dedupe ("the alert already exists").
	overdueCreated bool
	insertErr      error
	sweepErr       error
	listErr        error
	markErr        error
	markMissing    bool
}

func newFakeAlerts() *fakeAlerts {
	return &fakeAlerts{overdueCreated: true}
}

func (f *fakeAlerts) InsertAlert(_ context.Context, alert domain.Alert) error {
	if f.insertErr != nil {
		return f.insertErr
	}
	f.inserted = append(f.inserted, alert)
	return nil
}

func (f *fakeAlerts) ListOverdueTickets(_ context.Context, now string) ([]domain.OverdueTicket, error) {
	if f.sweepErr != nil {
		return nil, f.sweepErr
	}
	// The double remembers the instant it was asked about, so a test can pin that
	// the sweeper compares against the instant its clock answers.
	f.sweepNow = append(f.sweepNow, now)
	if !f.judgeDeadlines {
		return append([]domain.OverdueTicket(nil), f.overdue...), nil
	}
	// The real statement compares the stored deadline with the instant it is given;
	// both are written in the ticket column's layout, which is why the comparison is
	// a plain string one here too (the layout is ISO-8601 UTC, so it sorts).
	due := make([]domain.OverdueTicket, 0, len(f.overdue))
	for _, ticket := range f.overdue {
		if ticket.DeadlineAt < now {
			due = append(due, ticket)
		}
	}
	return due, nil
}

func (f *fakeAlerts) InsertOverdueAlert(_ context.Context, alert domain.Alert) (bool, error) {
	if f.insertErr != nil {
		return false, f.insertErr
	}
	f.inserted = append(f.inserted, alert)
	return f.overdueCreated, nil
}

func (f *fakeAlerts) ListPendingAlerts(_ context.Context, query domain.PendingAlertQuery) ([]domain.Alert, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.queries = append(f.queries, query)
	return append([]domain.Alert(nil), f.pending...), nil
}

func (f *fakeAlerts) MarkAlertSent(_ context.Context, id string) (domain.Alert, bool, error) {
	if f.markErr != nil {
		return domain.Alert{}, false, f.markErr
	}
	f.marked = append(f.marked, id)
	if f.markMissing {
		return domain.Alert{}, false, nil
	}
	return domain.Alert{ID: id, Kind: domain.AlertKindOverdue, State: domain.AlertStateSent, SentAt: "2026-01-01T10:00:00.000Z"}, true, nil
}

// alertPayloadOf decodes an alert payload into a generic object.
func alertPayloadOf(t *testing.T, payload string) map[string]any {
	t.Helper()
	return payloadOf(t, payload)
}

// createTicketWithAlerts wires the creation over the doubles plus its queue.
func createTicketWithAlerts(t *testing.T, store *fakeTickets, alerts *fakeAlerts) *usecase.CreateTicket {
	t.Helper()
	uc, err := usecase.NewCreateTicket(store, newFakeClientDirectory(clientA), store.workflows, usecase.WithAlertWriter(alerts))
	if err != nil {
		t.Fatalf("NewCreateTicket() error inesperado: %v", err)
	}
	return uc
}

// transitionWithAlerts wires the transition over the doubles plus its queue.
func transitionWithAlerts(t *testing.T, store *fakeTickets, alerts *fakeAlerts) *usecase.TransitionTicket {
	t.Helper()
	uc, err := usecase.NewTransitionTicket(store, store.workflows, store.rotation, usecase.WithAlertWriter(alerts))
	if err != nil {
		t.Fatalf("NewTransitionTicket() error inesperado: %v", err)
	}
	return uc
}

// TestCreateTicketEnqueuesTheNewTicketAlert pins the creation half of RF11:
// "tickets nuevos por área" fires when the type declares a default area, targets
// THAT area, and carries the new ticket's id — the id Hermes needs to talk about
// it. A type with no area (the seeded 'consulta') enqueues nothing: an alert with
// no target could never be delivered, so the engine skips it instead of writing a
// row the schema would refuse.
func TestCreateTicketEnqueuesTheNewTicketAlert(t *testing.T) {
	t.Run("tipo con área por defecto", func(t *testing.T) {
		store := engineStore(alertWorkflow())
		alerts := newFakeAlerts()

		result, err := createTicketWithAlerts(t, store, alerts).Execute(context.Background(),
			ticketCaller(clientA, auth.RoleClient), dto.CreateTicketCommand{Motive: "consulta", TicketType: "avisos"})
		if err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}

		if len(alerts.inserted) != 1 {
			t.Fatalf("alertas encoladas = %+v, se esperaba la de 'nuevo-ticket'", alerts.inserted)
		}
		alert := alerts.inserted[0]
		if alert.Kind != domain.AlertKindNewTicket {
			t.Fatalf("kind = %q, se esperaba %q", alert.Kind, domain.AlertKindNewTicket)
		}
		if alert.AreaID != ventasArea {
			t.Fatalf("area_id = %q, se esperaba el área por defecto del tipo", alert.AreaID)
		}
		if alert.AccountID != "" || alert.ClientID != "" {
			t.Fatalf("targets = %q/%q, la alerta de un ticket nuevo va al área", alert.AccountID, alert.ClientID)
		}
		if alert.ID == "" || len(alert.ID) != 36 {
			t.Fatalf("id = %q, se espera un UUID generado por la capa de aplicación", alert.ID)
		}
		payload := alertPayloadOf(t, alert.Payload)
		if payload["ticket_id"] != result.Ticket.ID {
			t.Fatalf("payload = %v, se esperaba el id del ticket recién creado (%s)", payload, result.Ticket.ID)
		}
		if payload["ticket_type"] != "avisos" {
			t.Fatalf("payload = %v, se esperaba el nombre del tipo configurado", payload)
		}
	})

	t.Run("tipo sin área por defecto no emite", func(t *testing.T) {
		store := engineStore(domain.ConsultaTemplate())
		alerts := newFakeAlerts()

		if _, err := createTicketWithAlerts(t, store, alerts).Execute(context.Background(),
			ticketCaller(clientA, auth.RoleClient), dto.CreateTicketCommand{Motive: "consulta"}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if len(alerts.inserted) != 0 {
			t.Fatalf("alertas encoladas = %+v, un tipo sin área no tiene a quién avisar", alerts.inserted)
		}
	})

	t.Run("un fallo de la cola no pierde el ticket ni miente", func(t *testing.T) {
		store := engineStore(alertWorkflow())
		alerts := newFakeAlerts()
		alerts.insertErr = errors.New("cola no disponible")

		// Rider R3-001 (review-d3ae28018c6f28db): the ticket is committed BEFORE the
		// alert seams run, so returning an error would tell the caller an operation
		// failed whose durable effect happened — a retrying client would create a
		// duplicate ticket. The call answers what actually happened (the ticket) and
		// only the notification may be lost (RF11 makes loss recoverable).
		created, err := createTicketWithAlerts(t, store, alerts).Execute(context.Background(),
			ticketCaller(clientA, auth.RoleClient), dto.CreateTicketCommand{Motive: "consulta", TicketType: "avisos"})
		if err != nil {
			t.Fatalf("Execute() = %v, un fallo de la cola no debe hacer fallar la creación", err)
		}
		if len(store.created) != 1 {
			t.Fatalf("tickets creados = %+v, el ticket estaba escrito", store.created)
		}
		if created.Ticket.ID == "" {
			t.Fatalf("resultado = %+v, se esperaba el ticket creado", created)
		}
	})

	t.Run("sin cola cableada no emite y no falla", func(t *testing.T) {
		store := engineStore(alertWorkflow())
		uc, err := usecase.NewCreateTicket(store, newFakeClientDirectory(clientA), store.workflows)
		if err != nil {
			t.Fatalf("NewCreateTicket() error inesperado: %v", err)
		}
		if _, err := uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient),
			dto.CreateTicketCommand{Motive: "consulta", TicketType: "avisos"}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
	})
}

// TestTransitionTicketEnqueuesTheStateAlerts pins the transition half of RF11:
// leaving a state with on-exit and entering one with on-enter enqueue one alert
// each, in that order, targeting the ticket's AREA — and the fallback target when
// the ticket has no area.
func TestTransitionTicketEnqueuesTheStateAlerts(t *testing.T) {
	t.Run("área del ticket", func(t *testing.T) {
		store := engineStore(alertWorkflow())
		alerts := newFakeAlerts()
		store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA, TicketType: "avisos", State: "nuevo", AreaID: ventasArea})

		if _, err := transitionWithAlerts(t, store, alerts).Execute(context.Background(),
			ticketCaller(staffID, auth.RoleStaff), dto.TransitionCommand{TicketID: "ticket-a", State: "en-proceso"}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}

		if len(alerts.inserted) != 2 {
			t.Fatalf("alertas encoladas = %+v, se esperaban on-exit y on-enter", alerts.inserted)
		}
		if alerts.inserted[0].Kind != domain.AlertKindOnExit || alerts.inserted[1].Kind != domain.AlertKindOnEnter {
			t.Fatalf("kinds = %q, %q; se esperaban on-exit y on-enter en ese orden",
				alerts.inserted[0].Kind, alerts.inserted[1].Kind)
		}
		for _, alert := range alerts.inserted {
			if alert.AreaID != ventasArea {
				t.Fatalf("area target = %q, se esperaba el área del ticket", alert.AreaID)
			}
			payload := alertPayloadOf(t, alert.Payload)
			if payload["ticket_id"] != "ticket-a" || payload["from"] != "nuevo" || payload["to"] != "en-proceso" {
				t.Fatalf("payload = %v, se esperaba ticket, from y to", payload)
			}
		}
	})

	t.Run("sin área cae en la cuenta asignada", func(t *testing.T) {
		store := engineStore(alertWorkflow())
		alerts := newFakeAlerts()
		store.seed(dto.TicketRecord{ID: "ticket-b", ClientID: clientA, TicketType: "avisos", State: "nuevo", AssignedTo: staffID})

		if _, err := transitionWithAlerts(t, store, alerts).Execute(context.Background(),
			ticketCaller(staffID, auth.RoleStaff), dto.TransitionCommand{TicketID: "ticket-b", State: "en-proceso"}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if len(alerts.inserted) != 2 {
			t.Fatalf("alertas encoladas = %+v, se esperaban on-exit y on-enter", alerts.inserted)
		}
		for _, alert := range alerts.inserted {
			if alert.AccountID != staffID || alert.AreaID != "" {
				t.Fatalf("target = área %q / cuenta %q, se esperaba la cuenta asignada", alert.AreaID, alert.AccountID)
			}
		}
	})

	t.Run("sin área ni asignado no emite", func(t *testing.T) {
		store := engineStore(alertWorkflow())
		alerts := newFakeAlerts()
		store.seed(dto.TicketRecord{ID: "ticket-c", ClientID: clientA, TicketType: "avisos", State: "nuevo"})

		if _, err := transitionWithAlerts(t, store, alerts).Execute(context.Background(),
			ticketCaller(staffID, auth.RoleStaff), dto.TransitionCommand{TicketID: "ticket-c", State: "en-proceso"}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if len(alerts.inserted) != 0 {
			t.Fatalf("alertas encoladas = %+v, sin target no hay a quién avisar", alerts.inserted)
		}
	})

	t.Run("un fallo de la cola no miente sobre la transición (R3-001)", func(t *testing.T) {
		store := engineStore(alertWorkflow())
		alerts := newFakeAlerts()
		alerts.insertErr = errors.New("cola no disponible")
		store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA, TicketType: "avisos", State: "nuevo", AreaID: ventasArea})

		// Same non-fatal rule as the creation: the transition is durable when the
		// hooks run, and a phantom failure would invite the caller to retry an
		// already-recorded state change.
		updated, err := transitionWithAlerts(t, store, alerts).Execute(context.Background(),
			ticketCaller(staffID, auth.RoleStaff), dto.TransitionCommand{TicketID: "ticket-a", State: "en-proceso"})
		if err != nil {
			t.Fatalf("Execute() = %v, un fallo de la cola no debe hacer fallar la transición", err)
		}
		if updated.Ticket.State != "en-proceso" {
			t.Fatalf("state = %q, la transición estaba aplicada", updated.Ticket.State)
		}
	})

	t.Run("las reglas se leen por estado", func(t *testing.T) {
		store := engineStore(alertWorkflow())
		alerts := newFakeAlerts()
		store.seed(dto.TicketRecord{ID: "ticket-d", ClientID: clientA, TicketType: "avisos", State: "en-proceso", AreaID: ventasArea})

		// 'en-proceso' declares on-exit and 'listo' declares on-enter: the flags are
		// read from the state being LEFT and the state being ENTERED, not from the
		// transition the engine applied.
		if _, err := transitionWithAlerts(t, store, alerts).Execute(context.Background(),
			ticketCaller(staffID, auth.RoleStaff), dto.TransitionCommand{TicketID: "ticket-d", State: "listo"}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if len(alerts.inserted) != 2 {
			t.Fatalf("alertas encoladas = %+v, se esperaban las dos reglas declaradas", alerts.inserted)
		}
	})
}

// TestAlertSweepEnqueuesTheOverdueAlerts pins the tick-driven half of RF11/RF6:
// the sweep enqueues one overdue alert per due open ticket, targets the area
// first and the assigned account second, and skips a ticket nobody can be told
// about.
//
// The instant it judges against is the CLOCK'S, not the wall clock's: the assertion
// is an equality with the fixture's instant (R3-tickets-rotation-renamed,
// review-3541f9c38c60e2af), and the sweep reads it exactly once per pass.
func TestAlertSweepEnqueuesTheOverdueAlerts(t *testing.T) {
	alerts := newFakeAlerts()
	alerts.overdue = []domain.OverdueTicket{
		{TicketID: "ticket-a", AreaID: ventasArea, DeadlineAt: "2026-01-01T00:00:00.000Z"},
		{TicketID: "ticket-b", AccountID: staffID, DeadlineAt: "2026-01-02T00:00:00.000Z"},
		{TicketID: "ticket-c", DeadlineAt: "2026-01-03T00:00:00.000Z"},
	}
	clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")

	sweeper, err := usecase.NewAlertSweeper(alerts, usecase.WithClock(clock))
	if err != nil {
		t.Fatalf("NewAlertSweeper() error inesperado: %v", err)
	}

	created, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}
	if created != 2 {
		t.Fatalf("creadas = %d, se esperaban 2 (el ticket sin target se saltea)", created)
	}
	if len(alerts.inserted) != 2 {
		t.Fatalf("alertas encoladas = %+v, se esperaban 2", alerts.inserted)
	}
	if alerts.inserted[0].Kind != domain.AlertKindOverdue {
		t.Fatalf("kind = %q, se esperaba %q", alerts.inserted[0].Kind, domain.AlertKindOverdue)
	}
	if alerts.inserted[0].AreaID != ventasArea || alerts.inserted[0].AccountID != "" {
		t.Fatalf("target = área %q / cuenta %q, el área tiene prioridad", alerts.inserted[0].AreaID, alerts.inserted[0].AccountID)
	}
	if alerts.inserted[1].AccountID != staffID || alerts.inserted[1].AreaID != "" {
		t.Fatalf("target = área %q / cuenta %q, sin área cae en la cuenta asignada",
			alerts.inserted[1].AreaID, alerts.inserted[1].AccountID)
	}
	payload := alertPayloadOf(t, alerts.inserted[0].Payload)
	if payload["ticket_id"] != "ticket-a" || payload["deadline_at"] != "2026-01-01T00:00:00.000Z" {
		t.Fatalf("payload = %v, la clave de dedupe es (ticket, deadline)", payload)
	}

	// The instant the sweep compared against is the clock's, in the ticket column's
	// own layout, so it sorts against the stored deadlines.
	if len(alerts.sweepNow) != 1 || alerts.sweepNow[0] != "2026-03-01T10:00:00.000Z" {
		t.Fatalf("barridos = %v, se esperaba el único instante del reloj inyectado", alerts.sweepNow)
	}
	if clock.reads != 1 {
		t.Fatalf("lecturas del reloj = %d, el barrido debe leerlo una sola vez", clock.reads)
	}
}

// TestAlertSweepJudgesDueAgainstItsClock pins the other half of the same rider: which
// candidates are due is decided against the clock's instant, so advancing the fake
// clock — with no sleep anywhere — turns a future deadline into a due one. The due-ness
// itself is the store's statement (the use case hands it one instant); what the use
// case owns is that the instant MOVES with its clock and that nothing is judged before
// the deadline.
func TestAlertSweepJudgesDueAgainstItsClock(t *testing.T) {
	alerts := newFakeAlerts()
	alerts.judgeDeadlines = true
	alerts.overdue = []domain.OverdueTicket{
		{TicketID: "ticket-a", AreaID: ventasArea, DeadlineAt: "2026-03-01T12:00:00.000Z"},
	}
	clock := newFakeClock(t, "2026-03-01T11:00:00.000Z")

	sweeper, err := usecase.NewAlertSweeper(alerts, usecase.WithClock(clock))
	if err != nil {
		t.Fatalf("NewAlertSweeper() error inesperado: %v", err)
	}

	// 11:00 is before the 12:00 deadline: nothing is due, and nothing is enqueued.
	created, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}
	if created != 0 || len(alerts.inserted) != 0 {
		t.Fatalf("creadas = %d (%+v), una alerta antes de su deadline no está vencida", created, alerts.inserted)
	}

	// Advance the clock past the deadline — no sleeping, no wall clock. The scan is
	// STRICT (`deadline_at < ahora`, selectOverdueTickets), so landing exactly on the
	// deadline is still not due and the advance crosses it by a millisecond: the
	// boundary is pinned, not worked around.
	clock.Advance(time.Hour + time.Millisecond)
	created, err = sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}
	if created != 1 || len(alerts.inserted) != 1 || alerts.inserted[0].Kind != domain.AlertKindOverdue {
		t.Fatalf("creadas = %d (%+v), con el reloj avanzado la alerta está vencida", created, alerts.inserted)
	}
	if want := []string{"2026-03-01T11:00:00.000Z", "2026-03-01T12:00:00.001Z"}; len(alerts.sweepNow) != 2 ||
		alerts.sweepNow[0] != want[0] || alerts.sweepNow[1] != want[1] {
		t.Fatalf("barridos = %v, se esperaban %v (cada pasada con su instante)", alerts.sweepNow, want)
	}
	if clock.reads != 2 {
		t.Fatalf("lecturas del reloj = %d, se esperaba una por barrido", clock.reads)
	}
}

// TestAlertSweepHonoursTheDedupe pins the RF11 criterion "queda sent y no se
// re-entrega en la siguiente pasada": the store is the side that decides whether
// the alert already exists, and the sweeper reports only what it actually
// created.
func TestAlertSweepHonoursTheDedupe(t *testing.T) {
	alerts := newFakeAlerts()
	alerts.overdueCreated = false
	alerts.overdue = []domain.OverdueTicket{{TicketID: "ticket-a", AreaID: ventasArea, DeadlineAt: "2026-01-01T00:00:00.000Z"}}

	sweeper, err := usecase.NewAlertSweeper(alerts)
	if err != nil {
		t.Fatalf("NewAlertSweeper() error inesperado: %v", err)
	}
	created, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}
	if created != 0 {
		t.Fatalf("creadas = %d, una alerta ya existente no se vuelve a crear", created)
	}

	// A sweep that cannot read the queue fails loudly instead of pretending it
	// found nothing.
	broken := newFakeAlerts()
	broken.sweepErr = errFakeAlertFailure
	failing, err := usecase.NewAlertSweeper(broken)
	if err != nil {
		t.Fatalf("NewAlertSweeper() error inesperado: %v", err)
	}
	if _, err := failing.Sweep(context.Background()); err == nil {
		t.Fatal("Sweep() = nil error, un fallo de lectura debe propagarse")
	}
}

// errFakeAlertFailure is the internal failure the sweep tests inject.
var errFakeAlertFailure = fmt.Errorf("sqlite: disco lleno")

// TestGetPendingAlertsNarrowsByRole pins RF11's queue against RF8's visibility
// rule: owner and admin read the whole queue, a staff member reads the alerts of
// its areas plus the ones addressed to its own account — and the narrowing is
// computed from the resolved caller, never transported.
func TestGetPendingAlertsNarrowsByRole(t *testing.T) {
	soporte := "00000000-0000-4000-8000-000000000101"

	areas := newFakeAreas(domain.Area{ID: soporte, Name: "Soporte"})
	areas.members[soporte] = []domain.AreaMember{{AccountID: staffID, DisplayName: "Staff"}}

	t.Run("owner lee todo", func(t *testing.T) {
		alerts := newFakeAlerts()
		alerts.pending = []domain.Alert{{ID: "alerta-a", Kind: domain.AlertKindOverdue, AreaID: soporte, Payload: "{}"}}

		uc, err := usecase.NewGetPendingAlerts(alerts, areas)
		if err != nil {
			t.Fatalf("NewGetPendingAlerts() error inesperado: %v", err)
		}
		result, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleOwner), dto.AlertQuery{})
		if err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if len(result.Alerts) != 1 || result.Alerts[0].ID != "alerta-a" {
			t.Fatalf("alerts = %+v, se esperaba la alerta encolada", result.Alerts)
		}
		if !alerts.queries[0].Unrestricted {
			t.Fatalf("query = %+v, el owner lee la cola entera", alerts.queries[0])
		}
		if result.Limit != usecase.DefaultAlertListLimit {
			t.Fatalf("limit = %d, se esperaba el default %d", result.Limit, usecase.DefaultAlertListLimit)
		}
	})

	t.Run("staff se limita a sus áreas y a su cuenta", func(t *testing.T) {
		alerts := newFakeAlerts()
		uc, err := usecase.NewGetPendingAlerts(alerts, areas)
		if err != nil {
			t.Fatalf("NewGetPendingAlerts() error inesperado: %v", err)
		}
		if _, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.AlertQuery{Limit: 5, Offset: 2}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		query := alerts.queries[0]
		if query.Unrestricted {
			t.Fatalf("query = %+v, un staff nunca lee la cola entera", query)
		}
		if query.ViewerID != staffID {
			t.Fatalf("viewer = %q, se esperaba la identidad resuelta", query.ViewerID)
		}
		if len(query.AreaIDs) != 1 || query.AreaIDs[0] != soporte {
			t.Fatalf("áreas = %v, se esperaban las áreas del staff (ListAreasByAccount)", query.AreaIDs)
		}
		if query.Limit != 5 || query.Offset != 2 {
			t.Fatalf("page = %d/%d, se esperaba la pedida", query.Limit, query.Offset)
		}
	})

	t.Run("staff sin identidad resuelta falla cerrado", func(t *testing.T) {
		alerts := newFakeAlerts()
		uc, err := usecase.NewGetPendingAlerts(alerts, areas)
		if err != nil {
			t.Fatalf("NewGetPendingAlerts() error inesperado: %v", err)
		}
		if _, err := uc.Execute(context.Background(), ticketCaller("", auth.RoleStaff), dto.AlertQuery{}); err == nil {
			t.Fatal("Execute() = nil error, un staff sin identidad no puede acotar la cola")
		}
		if len(alerts.queries) != 0 {
			t.Fatalf("consultas = %+v, el rechazo ocurre antes de leer", alerts.queries)
		}
	})

	t.Run("client rechazado", func(t *testing.T) {
		alerts := newFakeAlerts()
		uc, err := usecase.NewGetPendingAlerts(alerts, areas)
		if err != nil {
			t.Fatalf("NewGetPendingAlerts() error inesperado: %v", err)
		}
		_, err = uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.AlertQuery{})
		assertSemantic(t, err, usecase.CodeRoleNotAllowed, "tu rol no permite leer las alertas del negocio.")
		if len(alerts.queries) != 0 {
			t.Fatalf("consultas = %+v, un cliente no llega a leer la cola", alerts.queries)
		}
	})

	t.Run("la página se acota como la de tickets", func(t *testing.T) {
		alerts := newFakeAlerts()
		uc, err := usecase.NewGetPendingAlerts(alerts, areas)
		if err != nil {
			t.Fatalf("NewGetPendingAlerts() error inesperado: %v", err)
		}
		result, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleOwner), dto.AlertQuery{Limit: 500, Offset: -3})
		if err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if result.Limit != usecase.MaxAlertListLimit || result.Offset != 0 {
			t.Fatalf("page = %d/%d, se esperaba el tope %d y offset 0", result.Limit, result.Offset, usecase.MaxAlertListLimit)
		}
	})
}

// TestMarkAlertAsSent pins the delivery report of RF11: the mark is recorded, a
// second report of the same alert is success (Hermes retrying must not see an
// error), and an unknown id is the Spanish semantic rejection.
func TestMarkAlertAsSent(t *testing.T) {
	t.Run("marca la alerta", func(t *testing.T) {
		alerts := newFakeAlerts()
		uc, err := usecase.NewMarkAlertAsSent(alerts)
		if err != nil {
			t.Fatalf("NewMarkAlertAsSent() error inesperado: %v", err)
		}
		result, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), " alerta-a ")
		if err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if len(alerts.marked) != 1 || alerts.marked[0] != "alerta-a" {
			t.Fatalf("marcadas = %v, se esperaba 'alerta-a' (el id se recorta, no se confía en el padding)", alerts.marked)
		}
		if result.Alert.State != domain.AlertStateSent || result.Alert.SentAt == "" {
			t.Fatalf("alerta devuelta = %+v, se esperaba marcada con su instante", result.Alert)
		}
	})

	t.Run("volver a marcarla es éxito", func(t *testing.T) {
		alerts := newFakeAlerts()
		uc, err := usecase.NewMarkAlertAsSent(alerts)
		if err != nil {
			t.Fatalf("NewMarkAlertAsSent() error inesperado: %v", err)
		}
		for range 2 {
			if _, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), "alerta-a"); err != nil {
				t.Fatalf("Execute() error inesperado en el reintento: %v", err)
			}
		}
		if len(alerts.marked) != 2 {
			t.Fatalf("marcadas = %v, los dos informes de envío llegan al store", alerts.marked)
		}
	})

	t.Run("id desconocido es rechazo semántico", func(t *testing.T) {
		alerts := newFakeAlerts()
		alerts.markMissing = true
		uc, err := usecase.NewMarkAlertAsSent(alerts)
		if err != nil {
			t.Fatalf("NewMarkAlertAsSent() error inesperado: %v", err)
		}
		_, err = uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), "alerta-inexistente")
		assertSemantic(t, err, usecase.CodeAlertNotFound, "no existe una alerta con ese identificador.")
	})

	t.Run("id vacío es rechazo semántico", func(t *testing.T) {
		alerts := newFakeAlerts()
		uc, err := usecase.NewMarkAlertAsSent(alerts)
		if err != nil {
			t.Fatalf("NewMarkAlertAsSent() error inesperado: %v", err)
		}
		_, err = uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), "   ")
		assertSemantic(t, err, usecase.CodeInvalidAlert, "el identificador de la alerta es obligatorio.")
	})

	t.Run("client rechazado", func(t *testing.T) {
		alerts := newFakeAlerts()
		uc, err := usecase.NewMarkAlertAsSent(alerts)
		if err != nil {
			t.Fatalf("NewMarkAlertAsSent() error inesperado: %v", err)
		}
		_, err = uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), "alerta-a")
		assertSemantic(t, err, usecase.CodeRoleNotAllowed, "tu rol no permite marcar alertas del negocio.")
		if len(alerts.marked) != 0 {
			t.Fatalf("marcadas = %v, un cliente no llega a escribir", alerts.marked)
		}
	})
}

// TestNewAlertUseCasesRequireTheirPorts pins the fail-closed construction rule.
func TestNewAlertUseCasesRequireTheirPorts(t *testing.T) {
	if _, err := usecase.NewAlertSweeper(nil); err == nil {
		t.Fatal("NewAlertSweeper(nil) debía fallar")
	}
	if _, err := usecase.NewGetPendingAlerts(nil, newFakeAreas()); err == nil {
		t.Fatal("NewGetPendingAlerts(sin store) debía fallar")
	}
	if _, err := usecase.NewGetPendingAlerts(newFakeAlerts(), nil); err == nil {
		t.Fatal("NewGetPendingAlerts(sin áreas) debía fallar")
	}
	if _, err := usecase.NewMarkAlertAsSent(nil); err == nil {
		t.Fatal("NewMarkAlertAsSent(nil) debía fallar")
	}
}
