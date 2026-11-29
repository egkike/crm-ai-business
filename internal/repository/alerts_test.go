package repository_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the persistence adapter of RF11's pending-alert queue
// (PRD §3.7 `alerts`, migration 5): the two inserts, the overdue scan, the page the
// Hermes tool reads and the delivery report. The tests run against the migrated
// product schema — the CHECKs, the pending index and the target rule are the
// contract, and a hand-made table would prove nothing about them.
//
// The DDL invariants themselves are pinned by internal/db/TestAlertsInvariants; what
// is pinned HERE is the adapter: dedupe, target columns, ordering and idempotency.

// alertFixture is one migrated database plus the adapter under test, with the two
// clients and one staff account the alerts reference.
type alertFixture struct {
	handle *sql.DB
	repo   *repository.AlertsRepo
}

func newAlertFixture(t *testing.T) *alertFixture {
	t.Helper()

	handle := openDB(t)
	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedClient(t, handle, client{id: uuid(2), phone: "+5491100000002", name: "Cliente ****0002"})

	repo, err := repository.NewAlertsRepo(handle)
	if err != nil {
		t.Fatalf("NewAlertsRepo() error inesperado: %v", err)
	}
	return &alertFixture{handle: handle, repo: repo}
}

// staffA is the internal account the tests assign tickets to.
func staffA() string { return uuid(90) }

// seedStaffAccount inserts the staff row the assignments and the queue reference.
func (f *alertFixture) seedStaffAccount(t *testing.T) {
	t.Helper()
	seedAccount(t, f.handle, account{
		id: staffA(), phone: "+5491100000090", email: "ana@negocio.example",
		role: "staff", active: true, name: "ana",
	})
}

// TestNewAlertsRepoRejectsNilHandle pins the fail-closed construction rule.
func TestNewAlertsRepoRejectsNilHandle(t *testing.T) {
	repo, err := repository.NewAlertsRepo(nil)
	if err == nil {
		t.Fatal("NewAlertsRepo(nil) debía fallar (fail-closed)")
	}
	if repo != nil {
		t.Fatalf("NewAlertsRepo(nil) devolvió un adaptador utilizable: %+v", repo)
	}
}

// TestInsertAlertStoresTheTarget pins the write the engine uses: the kind, the
// target and the payload land as given, the row is born pending, and the schema
// keeps refusing what has no target.
func TestInsertAlertStoresTheTarget(t *testing.T) {
	fixture := newAlertFixture(t)
	ctx := context.Background()

	if err := fixture.repo.InsertAlert(ctx, domain.Alert{
		ID:      uuid(600),
		Kind:    domain.AlertKindNewTicket,
		AreaID:  db.AreaVentasID,
		Payload: `{"ticket_id":"` + uuid(601) + `"}`,
	}); err != nil {
		t.Fatalf("InsertAlert() error inesperado: %v", err)
	}

	var (
		kind      string
		area      sql.NullString
		state     string
		createdAt string
		sentAt    sql.NullString
	)
	err := fixture.handle.QueryRow(`SELECT kind, area_id, state, created_at, sent_at FROM alerts WHERE id = ?`, uuid(600)).
		Scan(&kind, &area, &state, &createdAt, &sentAt)
	if err != nil {
		t.Fatalf("leer la alerta insertada: %v", err)
	}
	if kind != string(domain.AlertKindNewTicket) || area.String != db.AreaVentasID {
		t.Fatalf("alerta = kind %q / área %q, se esperaba el tipo y el área dados", kind, area.String)
	}
	if state != domain.AlertStatePending || sentAt.String != "" || createdAt == "" {
		t.Fatalf("estado = %q, sent_at = %q, created_at = %q; una alerta nace pendiente y sin enviar",
			state, sentAt.String, createdAt)
	}

	// The schema's target rule is the adapter's fail-closed guard: an alert with no
	// target cannot be inserted at all.
	if err := fixture.repo.InsertAlert(ctx, domain.Alert{
		ID:      uuid(602),
		Kind:    domain.AlertKindOverdue,
		Payload: "{}",
	}); err == nil {
		t.Fatal("InsertAlert(sin target) = nil error, el esquema exige cliente, cuenta o área")
	}
}

// TestOverdueScanReportsTheDueOpenTickets pins the sweep's read: open tickets
// whose stored deadline has passed, with the two target columns the precedence
// needs — and NOT the closed ones, NOT the ones without a deadline, NOT the ones
// still in time.
func TestOverdueScanReportsTheDueOpenTickets(t *testing.T) {
	fixture := newAlertFixture(t)
	ctx := context.Background()

	// 'nuevo' declares an outgoing transition (open); 'resuelto' does not (terminal).
	past := "2026-01-01T00:00:00.000Z"
	future := "2027-01-01T00:00:00.000Z"
	fixture.seedStaffAccount(t)

	seed := func(id string, state string, areaID, assignedTo, deadline string) {
		_, err := fixture.handle.Exec(
			`INSERT INTO tickets (id, ticket_type_id, client_id, state, area_id, assigned_to, deadline_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, db.TicketTypeConsultaID, uuid(1), state, nullable(areaID), nullable(assignedTo), nullable(deadline))
		if err != nil {
			t.Fatalf("sembrar el ticket %s: %v", id, err)
		}
	}

	seed(uuid(700), "nuevo", db.AreaVentasID, "", past)    // due, area target
	seed(uuid(701), "nuevo", "", staffA(), past)           // due, account target
	seed(uuid(702), "nuevo", "", "", past)                 // due, no target
	seed(uuid(703), "nuevo", db.AreaVentasID, "", future)  // not due yet
	seed(uuid(704), "nuevo", db.AreaVentasID, "", "")      // no deadline
	seed(uuid(705), "resuelto", db.AreaVentasID, "", past) // terminal: not open

	due, err := fixture.repo.ListOverdueTickets(ctx, "2026-06-01T00:00:00.000Z")
	if err != nil {
		t.Fatalf("ListOverdueTickets() error inesperado: %v", err)
	}
	seen := map[string]domain.OverdueTicket{}
	for _, ticket := range due {
		seen[ticket.TicketID] = ticket
	}
	if len(seen) != 3 {
		t.Fatalf("vencidos = %+v, se esperaban los tres tickets abiertos con deadline pasada", due)
	}
	if seen[uuid(700)].AreaID != db.AreaVentasID || seen[uuid(700)].DeadlineAt != past {
		t.Fatalf("ticket 700 = %+v, se esperaba su área y su deadline", seen[uuid(700)])
	}
	if seen[uuid(701)].AccountID != staffA() {
		t.Fatalf("ticket 701 = %+v, se esperaba la cuenta asignada", seen[uuid(701)])
	}
	for _, absent := range []string{uuid(703), uuid(704), uuid(705)} {
		if _, present := seen[absent]; present {
			t.Fatalf("ticket %s = %+v, no debe estar en el barrido (no vencido, sin deadline o cerrado)", absent, seen[absent])
		}
	}
}

// TestInsertOverdueAlertDedupesOnTheDeadline pins the RF11 criterion "queda sent y
// no se re-entrega en la siguiente pasada": at most ONE overdue alert per (ticket,
// deadline) — considering pending AND sent — and a NEW deadline re-arms it.
func TestInsertOverdueAlertDedupesOnTheDeadline(t *testing.T) {
	fixture := newAlertFixture(t)
	ctx := context.Background()

	alert := func(id, ticketID, deadlineAt string) domain.Alert {
		return domain.Alert{
			ID:      id,
			Kind:    domain.AlertKindOverdue,
			AreaID:  db.AreaVentasID,
			Payload: `{"ticket_id":"` + ticketID + `","deadline_at":"` + deadlineAt + `"}`,
		}
	}

	created, err := fixture.repo.InsertOverdueAlert(ctx, alert(uuid(710), uuid(711), "2026-01-01T00:00:00.000Z"))
	if err != nil || !created {
		t.Fatalf("InsertOverdueAlert(primera) = %t, %v; se esperaba creada", created, err)
	}

	// The same (ticket, deadline) while the alert is still PENDING is a duplicate.
	created, err = fixture.repo.InsertOverdueAlert(ctx, alert(uuid(712), uuid(711), "2026-01-01T00:00:00.000Z"))
	if err != nil {
		t.Fatalf("InsertOverdueAlert(repetida) error inesperado: %v", err)
	}
	if created {
		t.Fatal("InsertOverdueAlert(repetida) creó otra alerta: la dedupe debe mirar también las pendientes")
	}

	// Delivering it does NOT re-arm it: sent counts as delivered-once.
	if got := countAlerts(t, fixture.handle, `SELECT COUNT(*) FROM alerts WHERE kind = 'overdue'`); got != 1 {
		t.Fatalf("alertas overdue = %d, se esperaba 1", got)
	}
	if _, _, err := fixture.repo.MarkAlertSent(ctx, uuid(710)); err != nil {
		t.Fatalf("MarkAlertSent() error inesperado: %v", err)
	}
	created, err = fixture.repo.InsertOverdueAlert(ctx, alert(uuid(713), uuid(711), "2026-01-01T00:00:00.000Z"))
	if err != nil {
		t.Fatalf("InsertOverdueAlert(tras enviar) error inesperado: %v", err)
	}
	if created {
		t.Fatal("InsertOverdueAlert(tras enviar) re-encoló una alerta ya entregada")
	}

	// A NEW deadline is a NEW fact: the ticket moved into a state with another
	// deadline, so the business must be told again.
	created, err = fixture.repo.InsertOverdueAlert(ctx, alert(uuid(714), uuid(711), "2026-02-01T00:00:00.000Z"))
	if err != nil {
		t.Fatalf("InsertOverdueAlert(nuevo deadline) error inesperado: %v", err)
	}
	if !created {
		t.Fatal("InsertOverdueAlert(nuevo deadline) no creó la alerta: un deadline distinto re-arma el aviso")
	}

	// Two different tickets with the same deadline are two facts.
	created, err = fixture.repo.InsertOverdueAlert(ctx, alert(uuid(715), uuid(716), "2026-01-01T00:00:00.000Z"))
	if err != nil || !created {
		t.Fatalf("InsertOverdueAlert(otro ticket) = %t, %v; se esperaba creada", created, err)
	}

	// The statement is the overdue one: another kind is a programming error.
	if _, err := fixture.repo.InsertOverdueAlert(ctx, domain.Alert{
		ID:      uuid(717),
		Kind:    domain.AlertKindOnEnter,
		AreaID:  db.AreaVentasID,
		Payload: `{"ticket_id":"` + uuid(711) + `","deadline_at":"2026-01-01T00:00:00.000Z"}`,
	}); err == nil {
		t.Fatal("InsertOverdueAlert(on-enter) = nil error; el método sólo escribe vencidos")
	}
}

// TestListPendingAlertsPagesOldestFirst pins the queue read Hermes depends on: only
// pending rows, oldest first, and the RF8-style narrowing of the page.
func TestListPendingAlertsPagesOldestFirst(t *testing.T) {
	fixture := newAlertFixture(t)
	ctx := context.Background()
	fixture.seedStaffAccount(t)

	otherArea := uuid(720)
	if _, err := fixture.handle.Exec(`INSERT INTO areas (id, name) VALUES (?, ?)`, otherArea, "Soporte"); err != nil {
		t.Fatalf("sembrar el área: %v", err)
	}

	insert := func(id string, areaID, accountID string, createdAt string) {
		_, err := fixture.handle.Exec(
			`INSERT INTO alerts (id, kind, area_id, account_id, payload, created_at) VALUES (?, 'overdue', ?, ?, '{}', ?)`,
			id, nullable(areaID), nullable(accountID), createdAt)
		if err != nil {
			t.Fatalf("sembrar la alerta %s: %v", id, err)
		}
	}
	insert(uuid(730), db.AreaVentasID, "", "2026-01-03T00:00:00.000Z")
	insert(uuid(731), otherArea, "", "2026-01-01T00:00:00.000Z")
	insert(uuid(732), "", staffA(), "2026-01-02T00:00:00.000Z")

	// A delivered alert never comes back: it is not pending any more.
	insert(uuid(733), db.AreaVentasID, "", "2026-01-04T00:00:00.000Z")
	if _, _, err := fixture.repo.MarkAlertSent(ctx, uuid(733)); err != nil {
		t.Fatalf("MarkAlertSent() error inesperado: %v", err)
	}

	t.Run("owner lee la cola entera, del más viejo al más nuevo", func(t *testing.T) {
		page, err := fixture.repo.ListPendingAlerts(ctx, domain.PendingAlertQuery{Unrestricted: true, Limit: 10})
		if err != nil {
			t.Fatalf("ListPendingAlerts() error inesperado: %v", err)
		}
		ids := alertIDs(page)
		want := []string{uuid(731), uuid(732), uuid(730)}
		if strings.Join(ids, ",") != strings.Join(want, ",") {
			t.Fatalf("ids = %v, se esperaba el orden de alerts_pending_idx %v", ids, want)
		}
		if page[0].State != domain.AlertStatePending {
			t.Fatalf("state = %q, la página sólo lleva pendientes", page[0].State)
		}
	})

	t.Run("staff se acota a sus áreas y a su cuenta", func(t *testing.T) {
		page, err := fixture.repo.ListPendingAlerts(ctx, domain.PendingAlertQuery{
			ViewerID: staffA(),
			AreaIDs:  []string{db.AreaVentasID},
			Limit:    10,
		})
		if err != nil {
			t.Fatalf("ListPendingAlerts() error inesperado: %v", err)
		}
		ids := alertIDs(page)
		want := []string{uuid(732), uuid(730)}
		if strings.Join(ids, ",") != strings.Join(want, ",") {
			t.Fatalf("ids = %v, se esperaba el área del staff + su cuenta (%v)", ids, want)
		}
	})

	t.Run("staff sin áreas ni cuenta no ve nada", func(t *testing.T) {
		page, err := fixture.repo.ListPendingAlerts(ctx, domain.PendingAlertQuery{Limit: 10})
		if err != nil {
			t.Fatalf("ListPendingAlerts() error inesperado: %v", err)
		}
		if len(page) != 0 {
			t.Fatalf("página = %+v, el zero value de la consulta no abre la cola", page)
		}
	})

	t.Run("la página se pide por offset", func(t *testing.T) {
		page, err := fixture.repo.ListPendingAlerts(ctx, domain.PendingAlertQuery{Unrestricted: true, Limit: 1, Offset: 1})
		if err != nil {
			t.Fatalf("ListPendingAlerts() error inesperado: %v", err)
		}
		if len(page) != 1 || page[0].ID != uuid(732) {
			t.Fatalf("página = %v, se esperaba la segunda alerta", alertIDs(page))
		}
	})
}

// TestMarkAlertSentIsIdempotent pins the delivery report: the alert is not deleted,
// its sent_at is the first report, and reporting it again succeeds with the same
// instant. An unknown id answers found=false, never an error.
func TestMarkAlertSentIsIdempotent(t *testing.T) {
	fixture := newAlertFixture(t)
	ctx := context.Background()

	if err := fixture.repo.InsertAlert(ctx, domain.Alert{ID: uuid(740), Kind: domain.AlertKindOnEnter, AreaID: db.AreaVentasID}); err != nil {
		t.Fatalf("InsertAlert() error inesperado: %v", err)
	}

	sent, found, err := fixture.repo.MarkAlertSent(ctx, uuid(740))
	if err != nil || !found {
		t.Fatalf("MarkAlertSent() = %t, %v; se esperaba la alerta", found, err)
	}
	if sent.State != domain.AlertStateSent || sent.SentAt == "" {
		t.Fatalf("alerta = %+v, se esperaba 'sent' con su instante", sent)
	}

	again, found, err := fixture.repo.MarkAlertSent(ctx, uuid(740))
	if err != nil || !found {
		t.Fatalf("MarkAlertSent(reintento) = %t, %v; el reintento es éxito", found, err)
	}
	if again.SentAt != sent.SentAt {
		t.Fatalf("sent_at cambió en el reintento (%q → %q): el primer reporte es el instante real", sent.SentAt, again.SentAt)
	}
	if got := countAlerts(t, fixture.handle, `SELECT COUNT(*) FROM alerts`); got != 1 {
		t.Fatalf("alertas = %d, marcar como enviada no borra la fila", got)
	}

	if _, found, err := fixture.repo.MarkAlertSent(ctx, uuid(741)); err != nil || found {
		t.Fatalf("MarkAlertSent(desconocida) = %t, %v; se esperaba found=false sin error", found, err)
	}
}

// alertIDs projects the ids of a page.
func alertIDs(page []domain.Alert) []string {
	ids := make([]string, 0, len(page))
	for _, alert := range page {
		ids = append(ids, alert.ID)
	}
	return ids
}

// countAlerts answers one COUNT(*) over the alerts table.
func countAlerts(t *testing.T, handle *sql.DB, query string, args ...any) int {
	t.Helper()
	var count int
	if err := handle.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("contar alertas: %v", err)
	}
	return count
}
