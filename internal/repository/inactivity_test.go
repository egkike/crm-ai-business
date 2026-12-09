package repository_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the persistence adapter of RF12's inactivity reminder
// (odd/tasks/loyalty-alerts.md, T1; PRD §3.7 `alerts`, kind 'inactividad').
//
// Two things are the contract and are asserted against the migrated product
// schema, never against a hand-made table:
//
//   - the DERIVED activity instant, which is the greatest of clients.created_at,
//     the client's tickets.created_at/updated_at, the created_at of those tickets'
//     events, their bookings.created_at and the starts_at of their 'activa'
//     bookings (a future appointment is engagement, not absence),
//   - the DEDUPE KEY of the insert, (client_id, activity_at) pending OR sent, which
//     is what makes the reminder fire once and re-arm only on new activity.

// inactivityCutoff is the instant the scans compare against: the rule is strict
// (`activity_at < cutoff`), so a client whose activity lands exactly here is NOT
// inactive.
const inactivityCutoff = "2026-03-01T00:00:00.000Z"

// The adapter implements the domain port the use case consumes. Pinned here so a
// signature change breaks the build instead of the wiring.
var _ domain.InactivityStore = (*repository.InactivityRepo)(nil)

// inactivityFixture is one migrated database plus the adapter under test.
type inactivityFixture struct {
	handle *sql.DB
	repo   *repository.InactivityRepo
}

// newInactivityFixture opens a migrated database and wires the adapter over it.
func newInactivityFixture(t *testing.T) *inactivityFixture {
	t.Helper()
	handle := openDB(t)
	repo, err := repository.NewInactivityRepo(handle)
	if err != nil {
		t.Fatalf("NewInactivityRepo() error inesperado: %v", err)
	}
	return &inactivityFixture{handle: handle, repo: repo}
}

// seedInactivityClient inserts one clients row with an explicit registration
// instant, and with the soft-merge marker when absorbedBy is set (the schema's
// own columns, which the fixtures of the other files do not need).
func seedInactivityClient(t *testing.T, handle *sql.DB, id, createdAt, absorbedBy string) {
	t.Helper()
	if _, err := handle.Exec(
		`INSERT INTO clients (id, phone, display_name, created_at, updated_at, merged_into)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		id, "+54911"+id[len(id)-8:], "Cliente ****"+id[len(id)-4:], createdAt, createdAt, nullable(absorbedBy),
	); err != nil {
		t.Fatalf("sembrar el cliente %s: %v", id, err)
	}
}

// seedInactivityLabeledClient inserts one clients row with the exact identities the
// report reads: its phone, its e-mail (nullable) and its stored display name. The
// label projection is what this fixture exists for, so nothing here is derived.
func seedInactivityLabeledClient(t *testing.T, handle *sql.DB, id, phone, email, name, createdAt, absorbedBy string) {
	t.Helper()
	if _, err := handle.Exec(
		`INSERT INTO clients (id, phone, email, display_name, created_at, updated_at, merged_into)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, nullable(phone), nullable(email), name, createdAt, createdAt, nullable(absorbedBy),
	); err != nil {
		t.Fatalf("sembrar el cliente etiquetado %s: %v", id, err)
	}
}

// seedInactivityTicket inserts one ticket of the seeded 'consulta' type, so the
// ticket half of the derivation can be built with the instants the test chooses.
func seedInactivityTicket(t *testing.T, handle *sql.DB, id, clientID, createdAt, updatedAt string) {
	t.Helper()
	if _, err := handle.Exec(
		`INSERT INTO tickets (id, ticket_type_id, client_id, state, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		id, db.TicketTypeConsultaID, clientID, "nuevo", createdAt, updatedAt,
	); err != nil {
		t.Fatalf("sembrar el ticket %s: %v", id, err)
	}
}

// seedInactivityEvent appends one history row to a ticket.
func seedInactivityEvent(t *testing.T, handle *sql.DB, ticketID, createdAt string) {
	t.Helper()
	if _, err := handle.Exec(
		`INSERT INTO ticket_events (ticket_id, actor, kind, created_at) VALUES (?, ?, ?, ?)`,
		ticketID, "staff", "nota", createdAt,
	); err != nil {
		t.Fatalf("sembrar el evento de %s: %v", ticketID, err)
	}
}

// seedInactivityBooking inserts one booking row in the requested state. The kind is
// 'servicio' because it is the one the schema lets carry no address, and ends_at is
// one hour after starts_at (the CHECK requires it).
func seedInactivityBooking(t *testing.T, handle *sql.DB, id, clientID, accountID, state, startsAt, createdAt string) {
	t.Helper()
	endsAt := storedAfter(t, startsAt, 30*time.Minute)
	if _, err := handle.Exec(
		`INSERT INTO bookings (id, client_id, account_id, kind, starts_at, ends_at, state, created_at, updated_at)
		 VALUES (?, ?, ?, 'servicio', ?, ?, ?, ?, ?)`,
		id, clientID, accountID, startsAt, endsAt, state, createdAt, createdAt,
	); err != nil {
		t.Fatalf("sembrar la reserva %s: %v", id, err)
	}
}

// storedAfter renders instant plus delta in the schema's instant layout.
func storedAfter(t *testing.T, instant string, delta time.Duration) string {
	t.Helper()
	parsed, err := time.Parse(domain.InstantLayout, instant)
	if err != nil {
		t.Fatalf("el instante %q no es ISO-8601 UTC con milisegundos: %v", instant, err)
	}
	return parsed.Add(delta).Format(domain.InstantLayout)
}

// activityPairs renders the scan as the ordered "client=activity" list, so a
// failure shows who was reported and in which order instead of a struct dump.
func activityPairs(clients []domain.InactiveClient) []string {
	pairs := make([]string, 0, len(clients))
	for _, client := range clients {
		pairs = append(pairs, client.ClientID+"="+client.ActivityAt)
	}
	return pairs
}

// TestNewInactivityRepoRejectsNilHandle pins the fail-closed construction rule the
// other adapters of the package follow.
func TestNewInactivityRepoRejectsNilHandle(t *testing.T) {
	repo, err := repository.NewInactivityRepo(nil)
	if err == nil {
		t.Fatal("NewInactivityRepo(nil) debía fallar (fail-closed)")
	}
	if repo != nil {
		t.Fatalf("NewInactivityRepo(nil) devolvió un adaptador utilizable: %+v", repo)
	}
}

// TestInactivityScanDerivesActivityFromEverySource pins the derivation the port's
// contract documents: the activity of a client is the GREATEST of its registration,
// its tickets (created and updated), their events, its bookings and its 'activa'
// appointments — a future appointment included, because an appointment already on
// the calendar is engagement even when the client has not come back yet.
//
// Every client below is built with its own registration instant, so the assertion
// says which SOURCE produced the instant and not merely that something was found.
func TestInactivityScanDerivesActivityFromEverySource(t *testing.T) {
	fixture := newInactivityFixture(t)
	ctx := context.Background()

	for n := 1; n <= 7; n++ {
		seedInactivityClient(t, fixture.handle, uuid(n), "2026-01-01T00:00:00.000Z", "")
	}
	// The bookings below name this account, so it exists before them.
	seedAccount(t, fixture.handle, account{
		id: uuid(90), email: "ana@negocio.example", role: "staff", active: true, name: "ana",
	})
	// client 2: a ticket created after the registration, updated the same day.
	seedInactivityTicket(t, fixture.handle, uuid(201), uuid(2), "2026-02-20T09:00:00.000Z", "2026-02-20T09:00:00.000Z")
	// client 3: an OLD ticket whose latest update is what the read must pick.
	seedInactivityTicket(t, fixture.handle, uuid(202), uuid(3), "2026-01-05T09:00:00.000Z", "2026-02-25T09:00:00.000Z")
	// client 4: an old ticket with a recent history event.
	seedInactivityTicket(t, fixture.handle, uuid(203), uuid(4), "2026-01-05T09:00:00.000Z", "2026-01-05T09:00:00.000Z")
	seedInactivityEvent(t, fixture.handle, uuid(203), "2026-02-26T09:00:00.000Z")
	// client 5: a booking made recently for an appointment that already happened.
	seedInactivityBooking(t, fixture.handle, uuid(204), uuid(5), uuid(90), "activa",
		"2026-01-10T10:00:00.000Z", "2026-02-27T08:00:00.000Z")
	// client 6: a booking made long ago for an appointment still in the FUTURE,
	// which is the engagement the rule must count.
	seedInactivityBooking(t, fixture.handle, uuid(205), uuid(6), uuid(90), "activa",
		"2026-06-01T10:00:00.000Z", "2026-01-02T08:00:00.000Z")
	// client 7: a CANCELLED appointment for the same future day. The booking itself is
	// still activity (it was made), but its starts_at is not — only 'activa' counts.
	seedInactivityBooking(t, fixture.handle, uuid(206), uuid(7), uuid(90), "cancelada",
		"2026-06-02T10:00:00.000Z", "2026-01-03T08:00:00.000Z")

	clients, err := fixture.repo.ListInactiveClients(ctx, inactivityCutoff)
	if err != nil {
		t.Fatalf("ListInactiveClients() error inesperado: %v", err)
	}

	got := activityPairs(clients)
	want := []string{
		uuid(1) + "=2026-01-01T00:00:00.000Z", // no history at all: registration is the floor
		uuid(7) + "=2026-01-03T08:00:00.000Z", // the cancelled booking's created_at, never its starts_at
		uuid(2) + "=2026-02-20T09:00:00.000Z", // tickets.created_at and updated_at
		uuid(3) + "=2026-02-25T09:00:00.000Z", // tickets.updated_at wins over the older created_at
		uuid(4) + "=2026-02-26T09:00:00.000Z", // ticket_events.created_at
		uuid(5) + "=2026-02-27T08:00:00.000Z", // bookings.created_at wins over the past starts_at
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("inactivos = %v, se esperaban %v", got, want)
	}

	// The future appointment is engagement: client 6 is NOT a candidate, whatever its
	// registration says.
	for _, client := range clients {
		if client.ClientID == uuid(6) {
			t.Fatalf("el cliente con una reserva activa futura (%s) quedó como inactivo", client.ActivityAt)
		}
	}
}

// TestInactivityScanFallsBackToRegistration pins the floor: a client with no history
// at all is judged by clients.created_at, so nobody is born already inactive and the
// rule needs no special case for the row it just created.
func TestInactivityScanFallsBackToRegistration(t *testing.T) {
	fixture := newInactivityFixture(t)
	ctx := context.Background()

	seedInactivityClient(t, fixture.handle, uuid(1), "2026-01-15T12:00:00.000Z", "")

	clients, err := fixture.repo.ListInactiveClients(ctx, inactivityCutoff)
	if err != nil {
		t.Fatalf("ListInactiveClients() error inesperado: %v", err)
	}
	want := []string{uuid(1) + "=2026-01-15T12:00:00.000Z"}
	if got := activityPairs(clients); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("inactivos = %v, se esperaba la fecha de alta %v", got, want)
	}
}

// TestInactivityScanExcludesMergedClients pins the soft-merge invariant (RF3): an
// absorbed row no longer resolves, so it can never be delivered to and must never
// produce a reminder. Its survivor is the row the rule judges.
func TestInactivityScanExcludesMergedClients(t *testing.T) {
	fixture := newInactivityFixture(t)
	ctx := context.Background()

	seedInactivityClient(t, fixture.handle, uuid(1), "2026-01-01T00:00:00.000Z", "")
	seedInactivityClient(t, fixture.handle, uuid(2), "2026-01-01T00:00:00.000Z", uuid(1))

	clients, err := fixture.repo.ListInactiveClients(ctx, inactivityCutoff)
	if err != nil {
		t.Fatalf("ListInactiveClients() error inesperado: %v", err)
	}
	if len(clients) != 1 || clients[0].ClientID != uuid(1) {
		t.Fatalf("inactivos = %v, el absorbido (%s) no puede producir recordatorio", activityPairs(clients), uuid(2))
	}
}

// labelPairs renders the scan as the ordered "client=name|identifier" list, so a
// failure shows which label travelled with which candidate.
func labelPairs(clients []domain.InactiveClient) []string {
	pairs := make([]string, 0, len(clients))
	for _, client := range clients {
		pairs = append(pairs, client.ClientID+"="+client.DisplayName+"|"+client.Identifier)
	}
	return pairs
}

// TestInactivityScanProjectsTheClientLabel pins the label the loyalty report names a
// client by (F5 T6): the scan carries the stored display name and the RAW natural
// identifier — the phone, or the e-mail when the row has no phone — because masking
// is the application layer's job and never the adapter's.
//
// The absorbed client is seeded NEXT to a labelled one on purpose: the projection is
// a column more in a statement whose soft-merge exclusion must not move.
func TestInactivityScanProjectsTheClientLabel(t *testing.T) {
	fixture := newInactivityFixture(t)
	ctx := context.Background()

	// A client with both identifiers: the phone is the one the section names it by.
	seedInactivityLabeledClient(t, fixture.handle, uuid(1), "+5491100020001", "ana@negocio.example",
		"Ana Demo", "2026-01-01T00:00:00.000Z", "")
	// A client that arrived through a channel that carried no name and no phone.
	seedInactivityLabeledClient(t, fixture.handle, uuid(2), "", "bruno@negocio.example",
		"", "2026-01-02T00:00:00.000Z", "")
	// The absorbed row: no reminder, and therefore no label either.
	seedInactivityLabeledClient(t, fixture.handle, uuid(3), "+5491100020003", "",
		"Absorbido", "2026-01-03T00:00:00.000Z", uuid(1))

	clients, err := fixture.repo.ListInactiveClients(ctx, inactivityCutoff)
	if err != nil {
		t.Fatalf("ListInactiveClients() error inesperado: %v", err)
	}

	want := []string{
		uuid(1) + "=Ana Demo|+5491100020001",
		uuid(2) + "=|bruno@negocio.example",
	}
	if got := labelPairs(clients); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("etiquetas = %v, se esperaban %v", got, want)
	}
	for _, client := range clients {
		if client.ClientID == uuid(3) {
			t.Fatal("el cliente absorbido produjo una etiqueta: el barrido no puede nombrar a quien no resuelve")
		}
	}
}

// TestInactivityScanFallsThroughAWhitespacePhone pins the fall-through of the identifier
// projection on the case an empty-string test does not catch (review R3-inline-1): a phone
// that carries ONLY whitespace is written to the column but names nobody, so the scan has to reach
// the e-mail instead of answering the row with blanks. A client left with a whitespace identifier
// would reach the loyalty report masked as whitespace — a cell that says nothing while claiming a
// datum exists.
func TestInactivityScanFallsThroughAWhitespacePhone(t *testing.T) {
	fixture := newInactivityFixture(t)
	ctx := context.Background()

	// Only spaces, and spaces mixed with a tab: the two shapes TRIM has to absorb.
	seedInactivityLabeledClient(t, fixture.handle, uuid(1), "   ", "ana@negocio.example",
		"Ana Demo", "2026-01-01T00:00:00.000Z", "")
	seedInactivityLabeledClient(t, fixture.handle, uuid(2), " \t ", "bruno@negocio.example",
		"Bruno Demo", "2026-01-02T00:00:00.000Z", "")

	clients, err := fixture.repo.ListInactiveClients(ctx, inactivityCutoff)
	if err != nil {
		t.Fatalf("ListInactiveClients() error inesperado: %v", err)
	}

	want := []string{
		uuid(1) + "=Ana Demo|ana@negocio.example",
		uuid(2) + "=Bruno Demo|bruno@negocio.example",
	}
	if got := labelPairs(clients); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("etiquetas = %v, se esperaban %v (un teléfono en blanco cae al email)", got, want)
	}
}

// TestInactivityScanBoundaryAndOrder pins the two properties the cutoff comparison
// and the sweep's determinism rely on: the comparison is STRICT (a client exactly at
// the cutoff is not inactive), and the answer is ordered by activity and then by
// client id, so two passes over the same data read alike.
func TestInactivityScanBoundaryAndOrder(t *testing.T) {
	fixture := newInactivityFixture(t)
	ctx := context.Background()

	// Exactly ON the cutoff: not inactive.
	seedInactivityClient(t, fixture.handle, uuid(1), inactivityCutoff, "")
	// One millisecond before it: inactive, and the newest candidate.
	seedInactivityClient(t, fixture.handle, uuid(2), "2026-02-28T23:59:59.999Z", "")
	// Two clients sharing one instant: the id breaks the tie deterministically, and
	// uuid(3) sorts before uuid(4).
	seedInactivityClient(t, fixture.handle, uuid(4), "2026-01-02T00:00:00.000Z", "")
	seedInactivityClient(t, fixture.handle, uuid(3), "2026-01-02T00:00:00.000Z", "")

	clients, err := fixture.repo.ListInactiveClients(ctx, inactivityCutoff)
	if err != nil {
		t.Fatalf("ListInactiveClients() error inesperado: %v", err)
	}
	want := []string{
		uuid(3) + "=2026-01-02T00:00:00.000Z",
		uuid(4) + "=2026-01-02T00:00:00.000Z",
		uuid(2) + "=2026-02-28T23:59:59.999Z",
	}
	if got := activityPairs(clients); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("inactivos = %v, se esperaban %v (el instante del corte no cuenta y el orden es determinista)", got, want)
	}
}

// TestInactivityScanRejectsAnEmptyCutoff pins the fail-closed argument rule: the scan
// has no "unbounded" reading, so a blank instant is an internal error instead of a
// query that would call every client inactive.
func TestInactivityScanRejectsAnEmptyCutoff(t *testing.T) {
	fixture := newInactivityFixture(t)

	for _, cutoff := range []string{"", "   "} {
		if _, err := fixture.repo.ListInactiveClients(context.Background(), cutoff); err == nil {
			t.Fatalf("ListInactiveClients(%q) = nil error, el barrido requiere un instante", cutoff)
		}
	}
}

// inactivityAlert builds the alert the use case builds for clientID and its derived
// instant: the payload carries both, because that pair IS the dedupe key.
func inactivityAlert(id, clientID, activityAt string) domain.Alert {
	return domain.Alert{
		ID:       id,
		Kind:     domain.AlertKindInactivity,
		ClientID: clientID,
		Payload:  fmt.Sprintf(`{"client_id":%q,"activity_at":%q}`, clientID, activityAt),
	}
}

// countInactivityAlerts reports how many reminders are stored for clientID, in any
// state — the observable counter a rejected dedupe must leave untouched.
func countInactivityAlerts(t *testing.T, handle *sql.DB, clientID string) int {
	t.Helper()
	var count int
	if err := handle.QueryRow(
		`SELECT COUNT(*) FROM alerts WHERE kind = 'inactividad' AND client_id = ?`, clientID).Scan(&count); err != nil {
		t.Fatalf("contar los recordatorios del cliente %s: %v", clientID, err)
	}
	return count
}

// TestInsertInactivityAlertDedupesByClientAndInstant pins the no-spam rule of RF12's
// criterion and the re-arming rule in the same test, because they are one sentence:
// the same (client, instant) is alerted once, pending OR sent, and a NEW activity
// instant alerts again.
func TestInsertInactivityAlertDedupesByClientAndInstant(t *testing.T) {
	fixture := newInactivityFixture(t)
	ctx := context.Background()
	seedInactivityClient(t, fixture.handle, uuid(1), "2026-01-01T00:00:00.000Z", "")

	const instantUTC = "2026-01-01T00:00:00.000Z"

	created, err := fixture.repo.InsertInactivityAlert(ctx,
		inactivityAlert(uuid(600), uuid(1), instantUTC), instantUTC)
	if err != nil {
		t.Fatalf("InsertInactivityAlert() error inesperado: %v", err)
	}
	if !created {
		t.Fatal("InsertInactivityAlert() created = false, el primer recordatorio debía crearse")
	}

	// The row is born pending (S13: the backend never sends), targets the CLIENT and
	// carries no area or account — that is what the reward is about.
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
		t.Fatalf("leer el recordatorio insertado: %v", err)
	}
	if kind != string(domain.AlertKindInactivity) || clientCol.String != uuid(1) {
		t.Fatalf("alerta = tipo %q / cliente %q, se esperaba la inactividad del cliente", kind, clientCol.String)
	}
	if areaCol.String != "" || accountCol.String != "" {
		t.Fatalf("destinos = área %q / cuenta %q, el recordatorio de inactividad apunta al cliente",
			areaCol.String, accountCol.String)
	}
	if state != domain.AlertStatePending {
		t.Fatalf("estado = %q, una alerta nace pendiente y el barrido no envía nada", state)
	}
	if payload != inactivityAlert(uuid(600), uuid(1), instantUTC).Payload {
		t.Fatalf("payload = %q, se esperaba el documento con la clave de dedupe", payload)
	}

	// The same (client, instant) again — a second tick while the client is still
	// inactive — writes nothing.
	created, err = fixture.repo.InsertInactivityAlert(ctx,
		inactivityAlert(uuid(601), uuid(1), instantUTC), instantUTC)
	if err != nil {
		t.Fatalf("InsertInactivityAlert() repetido error inesperado: %v", err)
	}
	if created {
		t.Fatal("InsertInactivityAlert() creado = true en el segundo barrido, la clave (cliente, instante) ya existía")
	}
	if got := countInactivityAlerts(t, fixture.handle, uuid(1)); got != 1 {
		t.Fatalf("recordatorios = %d, se esperaba uno solo por (cliente, instante)", got)
	}

	// A DELIVERED reminder still blocks the duplicate: the key is the fact, not the
	// queue state (RF11: "queda sent y no se re-entrega en la siguiente pasada").
	if _, err := fixture.handle.Exec(
		`UPDATE alerts SET state = 'sent', sent_at = '2026-03-02T00:00:00.000Z' WHERE id = ?`, uuid(600)); err != nil {
		t.Fatalf("marcar el recordatorio como enviado: %v", err)
	}
	created, err = fixture.repo.InsertInactivityAlert(ctx,
		inactivityAlert(uuid(602), uuid(1), instantUTC), instantUTC)
	if err != nil {
		t.Fatalf("InsertInactivityAlert() tras enviar error inesperado: %v", err)
	}
	if created || countInactivityAlerts(t, fixture.handle, uuid(1)) != 1 {
		t.Fatalf("creado = %v con %d recordatorios, un envío previo también bloquea el duplicado",
			created, countInactivityAlerts(t, fixture.handle, uuid(1)))
	}

	// New activity produces a new instant, and that is a new fact the business must
	// hear about: the second crossing of the threshold DOES alert.
	const laterInstant = "2026-04-01T00:00:00.000Z"
	created, err = fixture.repo.InsertInactivityAlert(ctx,
		inactivityAlert(uuid(603), uuid(1), laterInstant), laterInstant)
	if err != nil {
		t.Fatalf("InsertInactivityAlert() con actividad nueva error inesperado: %v", err)
	}
	if !created {
		t.Fatal("InsertInactivityAlert() con un instante nuevo creado = false, la clave es el instante de actividad")
	}
	if got := countInactivityAlerts(t, fixture.handle, uuid(1)); got != 2 {
		t.Fatalf("recordatorios = %d, se esperaban dos cruces del umbral con actividad nueva en el medio", got)
	}
}

// TestInsertInactivityAlertRefusesAnotherKind pins the programming-error guard the
// overdue insert also applies: the statement spells 'inactividad' itself (it is the
// identity of the write and its dedupe key), so another kind cannot be honoured.
func TestInsertInactivityAlertRefusesAnotherKind(t *testing.T) {
	fixture := newInactivityFixture(t)

	wrong := domain.Alert{
		ID:       uuid(600),
		Kind:     domain.AlertKindOverdue,
		ClientID: uuid(1),
		Payload:  `{"client_id":"x","activity_at":"2026-01-01T00:00:00.000Z"}`,
	}
	if _, err := fixture.repo.InsertInactivityAlert(context.Background(), wrong, "2026-01-01T00:00:00.000Z"); err == nil {
		t.Fatal("InsertInactivityAlert(overdue) = nil error, la sentencia sólo encola inactividad")
	}
}

// BenchmarkInactivityScan measures the cost of the new scan over a seeded set of the
// product's own shape. It is a MEASUREMENT, not a gate: no assertion lives here (T1
// adds no millisecond budget to CI), and the numbers are reported in the feature
// doc's Log by whoever runs it.
func BenchmarkInactivityScan(b *testing.B) {
	handle, err := db.Open(context.Background(), filepath.Join(b.TempDir(), "crm.db"))
	if err != nil {
		b.Fatalf("db.Open() error inesperado: %v", err)
	}
	b.Cleanup(func() { _ = handle.Close() })

	repo, err := repository.NewInactivityRepo(handle)
	if err != nil {
		b.Fatalf("NewInactivityRepo() error inesperado: %v", err)
	}

	// 2k clients, 4k tickets, 8k events and 2k bookings: a mid-size business, all
	// written inside one transaction so the fixture does not dominate the run.
	const clients = 2000
	tx, err := handle.Begin()
	if err != nil {
		b.Fatalf("abrir la transacción del fixture: %v", err)
	}
	const staffID = "33333333-3333-4333-8333-000000000001"
	if _, err := tx.Exec(
		`INSERT INTO accounts (id, email, role, is_active, display_name) VALUES (?, 'staff@negocio.example', 'staff', 1, 'staff')`,
		staffID); err != nil {
		b.Fatalf("sembrar el staff: %v", err)
	}
	for n := 0; n < clients; n++ {
		clientID := fmt.Sprintf("11111111-1111-4111-8111-%012d", n+1)
		if _, err := tx.Exec(
			`INSERT INTO clients (id, phone, display_name, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			clientID, fmt.Sprintf("+54911%08d", n), "Cliente", "2025-01-01T00:00:00.000Z", "2025-01-01T00:00:00.000Z"); err != nil {
			b.Fatalf("sembrar el cliente %d: %v", n, err)
		}
		for slot := 0; slot < 2; slot++ {
			ticketID := fmt.Sprintf("22222222-2222-4222-8222-%012d", n*2+slot+1)
			if _, err := tx.Exec(
				`INSERT INTO tickets (id, ticket_type_id, client_id, state, created_at, updated_at) VALUES (?, ?, ?, 'nuevo', ?, ?)`,
				ticketID, db.TicketTypeConsultaID, clientID, "2025-06-01T00:00:00.000Z", "2025-06-02T00:00:00.000Z"); err != nil {
				b.Fatalf("sembrar el ticket %d: %v", n, err)
			}
			for event := 0; event < 2; event++ {
				if _, err := tx.Exec(
					`INSERT INTO ticket_events (ticket_id, actor, kind, created_at) VALUES (?, 'staff', 'nota', '2025-06-03T00:00:00.000Z')`,
					ticketID); err != nil {
					b.Fatalf("sembrar el evento %d: %v", n, err)
				}
			}
		}
		if _, err := tx.Exec(
			`INSERT INTO bookings (id, client_id, account_id, kind, starts_at, ends_at, state, created_at, updated_at)
			 VALUES (?, ?, ?, 'servicio', '2025-06-01T10:00:00.000Z', '2025-06-01T10:30:00.000Z', 'activa', '2025-06-01T08:00:00.000Z', '2025-06-01T08:00:00.000Z')`,
			fmt.Sprintf("44444444-4444-4444-8444-%012d", n+1), clientID, staffID); err != nil {
			b.Fatalf("sembrar la reserva %d: %v", n, err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("confirmar el fixture: %v", err)
	}

	ctx := context.Background()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		candidates, err := repo.ListInactiveClients(ctx, "2025-05-01T00:00:00.000Z")
		if err != nil {
			b.Fatalf("ListInactiveClients() error inesperado: %v", err)
		}
		if len(candidates) != 0 {
			b.Fatalf("candidatos = %d, el fixture debía dejar a todos con actividad reciente", len(candidates))
		}
	}
}
