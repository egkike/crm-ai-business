package repository_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the persistence adapter of RF23's lead follow-up alert
// (odd/tasks/loyalty-alerts.md, T5; PRD §3.7 `alerts`, kind 'seguimiento-lead').
//
// Two things are the contract, and both are asserted against the migrated product
// schema instead of a hand-made table:
//
//   - WHO is a candidate: a ticket of the seeded 'venta' type (keyed on the
//     internal ID, never on the editable name), OPEN by the configuration-derived
//     predicate the other ticket reads use, ASSIGNED to an account, and carrying at
//     least one 'link enviado' event — the event the sale flow records when Hermes
//     shares the purchase link,
//   - the INSTANT the window is measured from: the ticket's most recent event of
//     ANY kind. An event is activity in this product, so a seller who logs a note is
//     working the ticket and the clock starts over.
//
// The dedupe key (ticket_id, activity_at) is the no-spam rule and the re-arming rule
// in one sentence, exactly like the inactivity reminder's.

// writtenEventInstant reads the instant the HISTORY ROW carries, straight from the
// column the insert stamped, and not through the ticket port. The scan compares
// against this column, so the end-to-end pin has to build its expectation from the
// WRITE — a read-back that reformats or reserializes the carrier would otherwise
// break the pin for a reason that has nothing to do with RF23's wiring
// (review R3-003).
func writtenEventInstant(t *testing.T, handle *sql.DB, ticketID, kind string) string {
	t.Helper()
	var instant string
	if err := handle.QueryRow(
		`SELECT created_at FROM ticket_events WHERE ticket_id = ? AND kind = ?`, ticketID, kind,
	).Scan(&instant); err != nil {
		t.Fatalf("leer el instante escrito del evento %q de %s: %v", kind, ticketID, err)
	}
	return instant
}

// leadFollowUpCutoff is the instant the scans compare against: the comparison is
// strict (activity < cutoff), so a ticket whose last event lands exactly here is not
// stale yet.
const leadFollowUpCutoff = "2026-03-01T00:00:00.000Z"

// saleLinkEventKind is the stored kind of the sale-link event, spelled out because
// the read must be pinned to the literal the adapter reads. Its Go constant
// (dto.TicketEventKindSaleLink) belongs to the unit that PRODUCES the event: this
// suite seeds the row directly so the rule is tested without depending on that
// producer.
const saleLinkEventKind = "link enviado"

// The adapter implements the domain port the use case consumes. Pinned here so a
// signature change breaks the build instead of the wiring.
var _ domain.LeadFollowUpStore = (*repository.LeadFollowUpRepo)(nil)

// leadFollowUpFixture is one migrated database plus the adapter under test.
type leadFollowUpFixture struct {
	handle *sql.DB
	repo   *repository.LeadFollowUpRepo
}

// newLeadFollowUpFixture opens a migrated database, seeds the client every ticket
// below hangs from and wires the adapter over it.
func newLeadFollowUpFixture(t *testing.T) *leadFollowUpFixture {
	t.Helper()
	handle := openDB(t)
	repo, err := repository.NewLeadFollowUpRepo(handle)
	if err != nil {
		t.Fatalf("NewLeadFollowUpRepo() error inesperado: %v", err)
	}
	seedClient(t, handle, client{id: uuid(1), email: "cliente@negocio.example", name: "Cliente"})
	// The assignee of every sale ticket: the account the alert has to reach.
	seedAccount(t, handle, account{
		id: uuid(90), email: "vendedor@negocio.example", role: "staff", active: true, name: "vendedor",
	})
	return &leadFollowUpFixture{handle: handle, repo: repo}
}

// saleTicket is the fixture shape of one tickets row of this suite.
type saleTicket struct {
	id         string
	typeID     string
	state      string
	assignedTo string // "" is stored as NULL: the unassigned pool
}

// seedSaleTicket inserts one ticket with the explicit instants the test chooses.
//
// The two ticket instants are parameters on purpose: the window of this rule is
// measured from the ticket's EVENTS, so a test has to be able to make
// tickets.updated_at disagree with the history and prove which one the read obeyed.
func seedSaleTicket(t *testing.T, handle *sql.DB, ticket saleTicket, createdAt, updatedAt string) {
	t.Helper()
	if _, err := handle.Exec(
		`INSERT INTO tickets (id, ticket_type_id, client_id, state, assigned_to, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ticket.id, ticket.typeID, uuid(1), ticket.state, nullable(ticket.assignedTo), createdAt, updatedAt,
	); err != nil {
		t.Fatalf("sembrar el ticket %s: %v", ticket.id, err)
	}
}

// seedTicketEventOfKind appends one history row of the requested kind.
func seedTicketEventOfKind(t *testing.T, handle *sql.DB, ticketID, kind, createdAt string) {
	t.Helper()
	if _, err := handle.Exec(
		`INSERT INTO ticket_events (ticket_id, actor, kind, created_at) VALUES (?, 'staff', ?, ?)`,
		ticketID, kind, createdAt,
	); err != nil {
		t.Fatalf("sembrar el evento %q de %s: %v", kind, ticketID, err)
	}
}

// stalePairs renders the scan as an ordered "ticket@account=instant" list, so a
// failure shows who was reported, to whom and with which instant instead of a
// struct dump.
func stalePairs(tickets []domain.StaleSaleTicket) []string {
	pairs := make([]string, 0, len(tickets))
	for _, ticket := range tickets {
		pairs = append(pairs, ticket.TicketID+"@"+ticket.AccountID+"="+ticket.ActivityAt)
	}
	return pairs
}

// TestNewLeadFollowUpRepoRejectsNilHandle pins the fail-closed construction rule the
// other adapters of the package follow.
func TestNewLeadFollowUpRepoRejectsNilHandle(t *testing.T) {
	repo, err := repository.NewLeadFollowUpRepo(nil)
	if err == nil {
		t.Fatal("NewLeadFollowUpRepo(nil) debía fallar (fail-closed)")
	}
	if repo != nil {
		t.Fatalf("NewLeadFollowUpRepo(nil) devolvió un adaptador utilizable: %+v", repo)
	}
}

// TestLeadFollowUpScanSelectsOnlySaleTicketsWithTheLinkEvent pins the two halves of
// the type rule and the event half of the trigger:
//
//   - the type is keyed on TicketTypeVentaID, the internal ID, because the NAME
//     ('venta') is editable from the panel and a rename must not silently stop the
//     rule. An open 'consulta' ticket with the same event is therefore never listed,
//   - the ticket must carry at least one 'link enviado' event: a sale ticket the
//     business never sent a link for is not a lead waiting for a follow-up.
func TestLeadFollowUpScanSelectsOnlySaleTicketsWithTheLinkEvent(t *testing.T) {
	fixture := newLeadFollowUpFixture(t)
	ctx := context.Background()

	// The one candidate: 'venta', open ('nuevo' has an outgoing transition),
	// assigned, with the link event.
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(201), typeID: db.TicketTypeVentaID, state: "nuevo", assignedTo: uuid(90),
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(201), saleLinkEventKind, "2026-01-05T09:00:00.000Z")

	// A 'consulta' ticket, equally open, equally assigned, with the same event: the
	// type is what excludes it, not the state.
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(202), typeID: db.TicketTypeConsultaID, state: "nuevo", assignedTo: uuid(90),
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(202), saleLinkEventKind, "2026-01-05T09:00:00.000Z")

	// A 'venta' ticket that never carried the link: it has history, but none of it is
	// the sale link.
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(203), typeID: db.TicketTypeVentaID, state: "contactado", assignedTo: uuid(90),
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(203), "nota", "2026-01-06T09:00:00.000Z")

	// A 'venta' ticket with NO history at all: nothing to measure and no link ever sent,
	// so it cannot be a follow-up either (a future LEFT JOIN must not turn it into one).
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(204), typeID: db.TicketTypeVentaID, state: "nuevo", assignedTo: uuid(90),
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")

	tickets, err := fixture.repo.ListStaleSaleTickets(ctx, leadFollowUpCutoff)
	if err != nil {
		t.Fatalf("ListStaleSaleTickets() error inesperado: %v", err)
	}
	want := []string{uuid(201) + "@" + uuid(90) + "=2026-01-05T09:00:00.000Z"}
	if got := stalePairs(tickets); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("candidatos = %v, se esperaba %v (sólo 'venta', sólo con el link enviado)", got, want)
	}
}

// TestLeadFollowUpScanUsesTheConfigurationDerivedOpenRule pins the predicate the
// ticket reads and the overdue sweep share — "open" is a state with at least one
// outgoing transition, never `closed_at IS NULL` — on both sides of the boundary:
// the terminal state of the 'venta' pipeline is excluded, and the two intermediate
// states are not.
func TestLeadFollowUpScanUsesTheConfigurationDerivedOpenRule(t *testing.T) {
	fixture := newLeadFollowUpFixture(t)
	ctx := context.Background()

	// 'cerrado' has no outgoing transition: the sale is over, so there is nothing to
	// follow up.
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(201), typeID: db.TicketTypeVentaID, state: "cerrado", assignedTo: uuid(90),
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(201), saleLinkEventKind, "2026-01-05T09:00:00.000Z")

	// 'perdido' is the other terminal state of the template.
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(202), typeID: db.TicketTypeVentaID, state: "perdido", assignedTo: uuid(90),
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(202), saleLinkEventKind, "2026-01-05T09:00:00.000Z")

	// The intermediate states still have a way out of them: they are open.
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(203), typeID: db.TicketTypeVentaID, state: "contactado", assignedTo: uuid(90),
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(203), saleLinkEventKind, "2026-01-05T09:00:00.000Z")

	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(204), typeID: db.TicketTypeVentaID, state: "presupuestado", assignedTo: uuid(90),
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(204), saleLinkEventKind, "2026-01-07T09:00:00.000Z")

	tickets, err := fixture.repo.ListStaleSaleTickets(ctx, leadFollowUpCutoff)
	if err != nil {
		t.Fatalf("ListStaleSaleTickets() error inesperado: %v", err)
	}
	want := []string{
		uuid(203) + "@" + uuid(90) + "=2026-01-05T09:00:00.000Z",
		uuid(204) + "@" + uuid(90) + "=2026-01-07T09:00:00.000Z",
	}
	if got := stalePairs(tickets); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("candidatos = %v, se esperaban los estados abiertos %v", got, want)
	}
}

// TestLeadFollowUpScanExcludesUnassignedTickets pins the fail-closed target rule the
// use case repeats: an alert must reach a person, and a ticket nobody is assigned to
// has no seller to follow the lead up. The schema CHECKs that an alert carries a
// target, so inventing one (the area, the client) would address the wrong person.
func TestLeadFollowUpScanExcludesUnassignedTickets(t *testing.T) {
	fixture := newLeadFollowUpFixture(t)
	ctx := context.Background()

	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(201), typeID: db.TicketTypeVentaID, state: "nuevo",
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(201), saleLinkEventKind, "2026-01-05T09:00:00.000Z")

	tickets, err := fixture.repo.ListStaleSaleTickets(ctx, leadFollowUpCutoff)
	if err != nil {
		t.Fatalf("ListStaleSaleTickets() error inesperado: %v", err)
	}
	if len(tickets) != 0 {
		t.Fatalf("candidatos = %v, un ticket sin vendedor asignado no puede generar seguimiento", stalePairs(tickets))
	}
}

// TestLeadFollowUpScanMeasuresFromTheLastEventOfAnyKind pins the window's source: the
// instant is the ticket's MOST RECENT EVENT, whatever its kind, and never
// tickets.updated_at.
//
// The rationale the port documents: the criterion says "sin repetir hasta nueva
// actividad", and in this product an event is activity — a seller who logs a comment
// is working the ticket, so the clock starts over. The first ticket below has an old
// updated_at and a RECENT note, so reading the ticket row would call it stale; the
// second has a recent updated_at and an OLD history, so the ticket row would hide a
// genuinely stale lead. Neither may happen.
func TestLeadFollowUpScanMeasuresFromTheLastEventOfAnyKind(t *testing.T) {
	fixture := newLeadFollowUpFixture(t)
	ctx := context.Background()

	// Old ticket columns, recent activity: the note after the link moved the instant,
	// so the ticket is NOT stale — reading the link event instead would alert a seller
	// who is still on the sale.
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(201), typeID: db.TicketTypeVentaID, state: "nuevo", assignedTo: uuid(90),
	}, "2026-01-02T09:00:00.000Z", "2026-01-02T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(201), saleLinkEventKind, "2026-01-03T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(201), "nota", "2026-03-10T09:00:00.000Z")

	// Recent ticket columns, old history: the row was touched after the cutoff, but the
	// HISTORY is what decides, and here it is stale — reading tickets.updated_at would
	// hide a lead nobody is following up.
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(202), typeID: db.TicketTypeVentaID, state: "contactado", assignedTo: uuid(90),
	}, "2026-01-02T09:00:00.000Z", "2026-03-05T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(202), saleLinkEventKind, "2026-01-04T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(202), "transicion", "2026-01-04T09:00:00.000Z")

	tickets, err := fixture.repo.ListStaleSaleTickets(ctx, leadFollowUpCutoff)
	if err != nil {
		t.Fatalf("ListStaleSaleTickets() error inesperado: %v", err)
	}
	want := []string{uuid(202) + "@" + uuid(90) + "=2026-01-04T09:00:00.000Z"}
	if got := stalePairs(tickets); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("candidatos = %v, se esperaba %v (el instante es el último evento, no tickets.updated_at)", got, want)
	}
}

// TestLeadFollowUpScanBoundaryAndOrder pins the two properties the cutoff comparison
// and the sweep's determinism rely on: the comparison is STRICT (a ticket exactly at
// the cutoff is not stale), and the answer is ordered by activity and then by ticket
// id, so two passes over the same data read alike.
func TestLeadFollowUpScanBoundaryAndOrder(t *testing.T) {
	fixture := newLeadFollowUpFixture(t)
	ctx := context.Background()

	// Exactly ON the cutoff: not stale yet.
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(201), typeID: db.TicketTypeVentaID, state: "nuevo", assignedTo: uuid(90),
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")
	seedTicketEventOfKind(t, fixture.handle, uuid(201), saleLinkEventKind, leadFollowUpCutoff)

	// Two tickets sharing one instant: the id breaks the tie deterministically, and
	// uuid(203) sorts before uuid(204).
	for _, id := range []string{uuid(204), uuid(203)} {
		seedSaleTicket(t, fixture.handle, saleTicket{
			id: id, typeID: db.TicketTypeVentaID, state: "nuevo", assignedTo: uuid(90),
		}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")
		seedTicketEventOfKind(t, fixture.handle, id, saleLinkEventKind, "2026-01-02T00:00:00.000Z")
	}

	tickets, err := fixture.repo.ListStaleSaleTickets(ctx, leadFollowUpCutoff)
	if err != nil {
		t.Fatalf("ListStaleSaleTickets() error inesperado: %v", err)
	}
	want := []string{
		uuid(203) + "@" + uuid(90) + "=2026-01-02T00:00:00.000Z",
		uuid(204) + "@" + uuid(90) + "=2026-01-02T00:00:00.000Z",
	}
	if got := stalePairs(tickets); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("candidatos = %v, se esperaban %v (el instante del corte no cuenta y el orden es determinista)", got, want)
	}
}

// TestLeadFollowUpScanRejectsAnEmptyCutoff pins the fail-closed argument rule: the
// scan has no "unbounded" reading, so a blank instant is an internal error instead of
// a query that would call every sale ticket stale.
func TestLeadFollowUpScanRejectsAnEmptyCutoff(t *testing.T) {
	fixture := newLeadFollowUpFixture(t)

	for _, cutoff := range []string{"", "   "} {
		if _, err := fixture.repo.ListStaleSaleTickets(context.Background(), cutoff); err == nil {
			t.Fatalf("ListStaleSaleTickets(%q) = nil error, el barrido requiere un instante", cutoff)
		}
	}
}

// leadFollowUpAlert builds the alert the use case builds for a ticket and its last
// activity instant: the payload carries both, because that pair IS the dedupe key.
func leadFollowUpAlert(id, accountID, ticketID, activityAt string) domain.Alert {
	return domain.Alert{
		ID:        id,
		Kind:      domain.AlertKindLeadFollowUp,
		AccountID: accountID,
		Payload:   fmt.Sprintf(`{"ticket_id":%q,"activity_at":%q}`, ticketID, activityAt),
	}
}

// countLeadFollowUpAlerts reports how many follow-up alerts are stored for ticketID,
// in any state — the observable counter a rejected dedupe must leave untouched.
func countLeadFollowUpAlerts(t *testing.T, handle *sql.DB, ticketID string) int {
	t.Helper()
	var count int
	if err := handle.QueryRow(
		`SELECT COUNT(*) FROM alerts
		 WHERE kind = 'seguimiento-lead' AND json_extract(payload, '$.ticket_id') = ?`, ticketID).
		Scan(&count); err != nil {
		t.Fatalf("contar los seguimientos del ticket %s: %v", ticketID, err)
	}
	return count
}

// TestInsertLeadFollowUpAlertDedupesByTicketAndInstant pins the no-spam rule and the
// re-arming rule in the same test, because they are one sentence: the same (ticket,
// instant) is alerted once, pending OR sent, and a NEW activity instant alerts again.
func TestInsertLeadFollowUpAlertDedupesByTicketAndInstant(t *testing.T) {
	fixture := newLeadFollowUpFixture(t)
	ctx := context.Background()
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: uuid(201), typeID: db.TicketTypeVentaID, state: "nuevo", assignedTo: uuid(90),
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")

	const instant = "2026-01-05T09:00:00.000Z"

	created, err := fixture.repo.InsertLeadFollowUpAlert(ctx,
		leadFollowUpAlert(uuid(600), uuid(90), uuid(201), instant), uuid(201), instant)
	if err != nil {
		t.Fatalf("InsertLeadFollowUpAlert() error inesperado: %v", err)
	}
	if !created {
		t.Fatal("InsertLeadFollowUpAlert() created = false, el primer seguimiento debía crearse")
	}

	// The row is born pending (S13: the backend never sends), targets the ACCOUNT of
	// the ticket and carries no area or client — the alert is for the seller.
	var (
		kind       string
		clientCol  sql.NullString
		areaCol    sql.NullString
		accountCol sql.NullString
		state      string
		payload    string
	)
	if err := fixture.handle.QueryRow(
		`SELECT kind, client_id, area_id, account_id, state, payload FROM alerts WHERE id = ?`, uuid(600)).
		Scan(&kind, &clientCol, &areaCol, &accountCol, &state, &payload); err != nil {
		t.Fatalf("leer el seguimiento insertado: %v", err)
	}
	if kind != string(domain.AlertKindLeadFollowUp) {
		t.Fatalf("tipo = %q, se esperaba %q", kind, domain.AlertKindLeadFollowUp)
	}
	if accountCol.String != uuid(90) {
		t.Fatalf("cuenta = %q, se esperaba el vendedor asignado %q", accountCol.String, uuid(90))
	}
	if areaCol.String != "" || clientCol.String != "" {
		t.Fatalf("destinos = área %q / cliente %q, el seguimiento apunta a la cuenta",
			areaCol.String, clientCol.String)
	}
	if state != domain.AlertStatePending {
		t.Fatalf("estado = %q, una alerta nace pendiente y el barrido no envía nada", state)
	}
	if payload != leadFollowUpAlert(uuid(600), uuid(90), uuid(201), instant).Payload {
		t.Fatalf("payload = %q, se esperaba el documento con la clave de dedupe", payload)
	}

	// The same (ticket, instant) again — a second tick while nothing happened — writes
	// nothing.
	created, err = fixture.repo.InsertLeadFollowUpAlert(ctx,
		leadFollowUpAlert(uuid(601), uuid(90), uuid(201), instant), uuid(201), instant)
	if err != nil {
		t.Fatalf("InsertLeadFollowUpAlert() repetido error inesperado: %v", err)
	}
	if created {
		t.Fatal("InsertLeadFollowUpAlert() creado = true en el segundo barrido, la clave (ticket, instante) ya existía")
	}
	if got := countLeadFollowUpAlerts(t, fixture.handle, uuid(201)); got != 1 {
		t.Fatalf("seguimientos = %d, se esperaba uno solo por (ticket, instante)", got)
	}

	// A DELIVERED follow-up still blocks the duplicate: the key is the fact, not the
	// queue state (RF11: "queda sent y no se re-entrega en la siguiente pasada").
	if _, err := fixture.handle.Exec(
		`UPDATE alerts SET state = 'sent', sent_at = '2026-03-02T00:00:00.000Z' WHERE id = ?`, uuid(600)); err != nil {
		t.Fatalf("marcar el seguimiento como enviado: %v", err)
	}
	created, err = fixture.repo.InsertLeadFollowUpAlert(ctx,
		leadFollowUpAlert(uuid(602), uuid(90), uuid(201), instant), uuid(201), instant)
	if err != nil {
		t.Fatalf("InsertLeadFollowUpAlert() tras enviar error inesperado: %v", err)
	}
	if created || countLeadFollowUpAlerts(t, fixture.handle, uuid(201)) != 1 {
		t.Fatalf("creado = %v con %d seguimientos, un envío previo también bloquea el duplicado",
			created, countLeadFollowUpAlerts(t, fixture.handle, uuid(201)))
	}

	// New activity produces a new instant, and that is a new fact the seller must hear
	// about: the second crossing of the threshold DOES alert.
	const laterInstant = "2026-04-01T00:00:00.000Z"
	created, err = fixture.repo.InsertLeadFollowUpAlert(ctx,
		leadFollowUpAlert(uuid(603), uuid(90), uuid(201), laterInstant), uuid(201), laterInstant)
	if err != nil {
		t.Fatalf("InsertLeadFollowUpAlert() con actividad nueva error inesperado: %v", err)
	}
	if !created {
		t.Fatal("InsertLeadFollowUpAlert() con un instante nuevo creado = false, la clave es el instante de actividad")
	}
	if got := countLeadFollowUpAlerts(t, fixture.handle, uuid(201)); got != 2 {
		t.Fatalf("seguimientos = %d, se esperaban dos cruces del umbral con actividad nueva en el medio", got)
	}
}

// TestInsertLeadFollowUpAlertRefusesAnotherKind pins the programming-error guard the
// inactivity insert also applies: the statement spells 'seguimiento-lead' itself (it
// is the identity of the write and its dedupe key), so another kind cannot be
// honoured.
func TestInsertLeadFollowUpAlertRefusesAnotherKind(t *testing.T) {
	fixture := newLeadFollowUpFixture(t)

	wrong := domain.Alert{
		ID:        uuid(600),
		Kind:      domain.AlertKindInactivity,
		AccountID: uuid(90),
		Payload:   `{"ticket_id":"x","activity_at":"2026-01-01T00:00:00.000Z"}`,
	}
	if _, err := fixture.repo.InsertLeadFollowUpAlert(context.Background(), wrong,
		uuid(201), "2026-01-01T00:00:00.000Z"); err == nil {
		t.Fatal("InsertLeadFollowUpAlert(inactividad) = nil error, la sentencia sólo encola seguimiento-lead")
	}
}

// TestRecordSaleLinkFeedsTheFollowUpScan is the END-TO-END PIN of the two halves of
// RF23, and the reason the Go constant exists at all.
//
// The scan spells the kind LITERALLY ('link enviado') because a statement cannot bind
// a constant, while the producer writes dto.TicketEventKindSaleLink. Nothing in the
// compiler connects the two, so without this test they agree only by convention — and
// a rename on either side would leave the rule silently selecting nothing, which is
// exactly the failure this unit exists to close.
//
// The event is therefore recorded THROUGH the use case over the real adapters, and the
// scan is asked afterwards with a cutoff past the write: the ticket must come back.
// The expectation is built from the instant the WRITE stamped (read from the column it
// went into), never from the carrier the read-back produced: the pin is about the two
// halves agreeing, not about a serialization format.
func TestRecordSaleLinkFeedsTheFollowUpScan(t *testing.T) {
	fixture := newLeadFollowUpFixture(t)
	ctx := context.Background()

	// The real adapters of the two ports the producer consumes, over the migrated
	// database: the same wiring the composition root performs, one layer down.
	ticketsRepo, err := repository.NewTicketsRepo(fixture.handle)
	if err != nil {
		t.Fatalf("NewTicketsRepo() error inesperado: %v", err)
	}
	workflowsRepo, err := repository.NewWorkflowConfigRepo(fixture.handle)
	if err != nil {
		t.Fatalf("NewWorkflowConfigRepo() error inesperado: %v", err)
	}
	// The type id comes from internal/db, exactly like cmd/server does it: the
	// producer never names the sale type itself.
	recordLink, err := usecase.NewRecordSaleLink(ticketsRepo, workflowsRepo, db.TicketTypeVentaID)
	if err != nil {
		t.Fatalf("NewRecordSaleLink() error inesperado: %v", err)
	}

	// A sale ticket, open ('nuevo' has an outgoing transition in the template) and
	// assigned to the seller: the shape the follow-up rule selects.
	const ticketID = "00000000-0000-4000-8000-00000000020a"
	seedSaleTicket(t, fixture.handle, saleTicket{
		id: ticketID, typeID: db.TicketTypeVentaID, state: "nuevo", assignedTo: uuid(90),
	}, "2026-01-01T09:00:00.000Z", "2026-01-01T09:00:00.000Z")

	if _, err := recordLink.Execute(ctx,
		auth.Caller{ID: uuid(90), Name: "vendedor", Role: auth.RoleStaff},
		dto.SaleLinkCommand{TicketID: ticketID}); err != nil {
		t.Fatalf("recordLink.Execute() error inesperado: %v", err)
	}

	// The audited row the producer wrote, read back through the ticket port: the kind
	// is the constant's value, spelled nowhere in this test.
	events, err := ticketsRepo.ListTicketEvents(ctx, ticketID)
	if err != nil {
		t.Fatalf("ListTicketEvents() error inesperado: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("eventos = %d, se esperaba el único evento del link", len(events))
	}
	if events[0].Kind != dto.TicketEventKindSaleLink || events[0].Actor != uuid(90) {
		t.Fatalf("evento = %q/%q, se esperaba %q/%q",
			events[0].Kind, events[0].Actor, dto.TicketEventKindSaleLink, uuid(90))
	}

	// A cutoff AFTER the event the producer stamped: the ticket is now stale, so the
	// scan has to select it. The comparison is strict, so the cutoff is in the future
	// relative to the WRITE, not a fixed instant, because the event's timestamp is the
	// database's own now().
	cutoff := time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05.000Z")
	selected, err := fixture.repo.ListStaleSaleTickets(ctx, cutoff)
	if err != nil {
		t.Fatalf("ListStaleSaleTickets() error inesperado: %v", err)
	}
	// The instant the producer's write landed in the column, which is exactly what the
	// scan projects as the activity of the ticket.
	writtenInstant := writtenEventInstant(t, fixture.handle, ticketID, saleLinkEventKind)
	want := []string{ticketID + "@" + uuid(90) + "=" + writtenInstant}
	if got := stalePairs(selected); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("candidatos = %v, se esperaba %v (el evento del caso de uso es el que el barrido lee)", got, want)
	}
}
