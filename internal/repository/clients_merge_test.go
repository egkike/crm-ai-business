package repository_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the persistence adapter of the client merge (RF3, F4 T7): the one
// transaction that hands an absorbed duplicate's history to the survivor, the audit
// trail it leaves and the rejections that must leave both rows exactly as they were.
//
// The tests run against the migrated product schema because every invariant they pin
// — the UNIQUE identifiers, the self-FK mark, the audit CHECKs — is a property of the
// SQL. Everything is observed through MergeClients plus plain reads of the resulting
// rows; no internal helper of the adapter is called.

// The adapter satisfies the domain port the use case depends on (structural
// satisfaction). Pinned here so a signature change breaks the build instead of the
// wiring.
var _ domain.ClientMergeStore = (*repository.ClientsRepo)(nil)

// mergeFixture is one migrated database plus the adapter under test.
type mergeFixture struct {
	handle *sql.DB
	repo   *repository.ClientsRepo
}

// newMergeFixture wires the adapter over a migrated SQLite file in t.TempDir().
func newMergeFixture(t *testing.T) *mergeFixture {
	t.Helper()
	handle := openDB(t)
	repo, err := repository.NewClientsRepo(handle)
	if err != nil {
		t.Fatalf("NewClientsRepo() error inesperado: %v", err)
	}
	return &mergeFixture{handle: handle, repo: repo}
}

// merge runs the adapter and fails the test on an unexpected error.
func (f *mergeFixture) merge(t *testing.T, command domain.ClientMerge) domain.ClientMergeOutcome {
	t.Helper()
	outcome, err := f.repo.MergeClients(context.Background(), command)
	if err != nil {
		t.Fatalf("MergeClients(%s → %s) error inesperado: %v", command.AbsorbedID, command.SurvivorID, err)
	}
	return outcome
}

// wantOutcome compares the whole reported outcome: the counters and the two
// transfer flags are the panel's only statement of what the merge did.
func wantOutcome(t *testing.T, got, want domain.ClientMergeOutcome) {
	t.Helper()
	if got != want {
		t.Fatalf("resultado de la fusión = %+v, se esperaba %+v", got, want)
	}
}

// seedMergeTicket inserts one ticket owned by clientID: the re-point under test is a
// change of client_id, so that column is the whole fixture.
func seedMergeTicket(t *testing.T, handle *sql.DB, id, clientID string) {
	t.Helper()
	if _, err := handle.Exec(
		`INSERT INTO tickets (id, ticket_type_id, client_id) VALUES (?, ?, ?)`,
		id, db.TicketTypeConsultaID, clientID,
	); err != nil {
		t.Fatalf("sembrar el ticket %s: %v", id, err)
	}
}

// seedMergeStaff inserts the account the bookings reference.
func seedMergeStaff(t *testing.T, handle *sql.DB, id string) {
	t.Helper()
	seedAccount(t, handle, account{
		id: id, email: "staff-fusion@example.com", role: "staff", active: true, name: "staff de fusión",
	})
}

// seedMergeBooking inserts one service appointment owned by clientID.
func seedMergeBooking(t *testing.T, handle *sql.DB, id, clientID, accountID string) {
	t.Helper()
	seedBooking(t, handle, activeBooking{
		id:        id,
		clientID:  clientID,
		accountID: accountID,
		kind:      domain.KindService,
		startsAt:  instant(10, 0),
		endsAt:    instant(11, 0),
	})
}

// seedMergeAlert inserts one alert of the absorbed or the survivor client.
func seedMergeAlert(t *testing.T, handle *sql.DB, id, clientID string, kind domain.AlertKind, state string) {
	t.Helper()
	var sentAt any
	if state == domain.AlertStateSent {
		sentAt = instant(9, 0)
	}
	if _, err := handle.Exec(
		`INSERT INTO alerts (id, kind, client_id, state, sent_at) VALUES (?, ?, ?, ?, ?)`,
		id, string(kind), clientID, state, sentAt,
	); err != nil {
		t.Fatalf("sembrar la alerta %s: %v", id, err)
	}
}

// scalarString reads one nullable text column of one row, NULL as "". The merge
// tests observe stored state through queries, and this keeps the assertions free of
// Scan boilerplate.
func scalarString(t *testing.T, handle *sql.DB, query string, args ...any) string {
	t.Helper()
	var value sql.NullString
	if err := handle.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("leer un valor de la base: %v", err)
	}
	return value.String
}

// mergedIntoOf reads the soft-merge mark of one clients row.
func mergedIntoOf(t *testing.T, handle *sql.DB, clientID string) string {
	t.Helper()
	return scalarString(t, handle, `SELECT merged_into FROM clients WHERE id = ?`, clientID)
}

// mergeCounts is the stored state a rejected merge must not touch.
type mergeCounts struct {
	clients  int
	tickets  int
	bookings int
	alerts   int
	events   int
	merges   int
}

// mergeSnapshotOf counts every table a merge can write.
func mergeSnapshotOf(t *testing.T, handle *sql.DB) mergeCounts {
	t.Helper()
	return mergeCounts{
		clients:  countRows(t, handle, `SELECT COUNT(*) FROM clients`),
		tickets:  countRows(t, handle, `SELECT COUNT(*) FROM tickets`),
		bookings: countRows(t, handle, `SELECT COUNT(*) FROM bookings`),
		alerts:   countRows(t, handle, `SELECT COUNT(*) FROM alerts`),
		events:   countRows(t, handle, `SELECT COUNT(*) FROM ticket_events`),
		merges:   countRows(t, handle, `SELECT COUNT(*) FROM client_merges`),
	}
}

// TestMergeClientsMovesHistoryAndReportsCounters pins the core of RF3: the absorbed
// client's tickets, bookings and alerts belong to the survivor afterwards, the
// survivor's own rows are untouched and the outcome reports how much moved.
func TestMergeClientsMovesHistoryAndReportsCounters(t *testing.T) {
	f := newMergeFixture(t)
	survivor, absorbed, actor := uuid(100), uuid(101), uuid(190)
	seedClient(t, f.handle, client{id: survivor, phone: "+5491100000100", name: "Sobreviviente"})
	seedClient(t, f.handle, client{id: absorbed, phone: "+5491100000101", name: "Absorbido"})

	seedMergeTicket(t, f.handle, uuid(201), survivor)
	seedMergeTicket(t, f.handle, uuid(202), survivor)
	seedMergeTicket(t, f.handle, uuid(203), absorbed)
	seedMergeTicket(t, f.handle, uuid(204), absorbed)

	staff := uuid(290)
	seedMergeStaff(t, f.handle, staff)
	seedMergeBooking(t, f.handle, uuid(301), survivor, staff)
	seedMergeBooking(t, f.handle, uuid(302), absorbed, staff)

	seedMergeAlert(t, f.handle, uuid(401), survivor, domain.AlertKindOverdue, domain.AlertStatePending)
	seedMergeAlert(t, f.handle, uuid(402), absorbed, domain.AlertKindOverdue, domain.AlertStatePending)
	seedMergeAlert(t, f.handle, uuid(403), absorbed, domain.AlertKindOverdue, domain.AlertStatePending)

	outcome := f.merge(t, domain.ClientMerge{
		SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: "misma persona, dos altas",
	})
	wantOutcome(t, outcome, domain.ClientMergeOutcome{TicketsMoved: 2, BookingsMoved: 1, AlertsMoved: 2})

	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM tickets WHERE client_id = ?`, survivor); got != 4 {
		t.Fatalf("tickets del sobreviviente = %d, se esperaban sus 2 propios más los 2 absorbidos", got)
	}
	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM tickets WHERE client_id = ?`, absorbed); got != 0 {
		t.Fatalf("tickets del absorbido = %d, se esperaba que ninguno quede apuntándolo", got)
	}
	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM bookings WHERE client_id = ?`, survivor); got != 2 {
		t.Fatalf("reservas del sobreviviente = %d, se esperaban la propia más la absorbida", got)
	}
	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM bookings WHERE client_id = ?`, absorbed); got != 0 {
		t.Fatalf("reservas del absorbido = %d, se esperaba que ninguna quede apuntándolo", got)
	}
	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM alerts WHERE client_id = ?`, survivor); got != 3 {
		t.Fatalf("alertas del sobreviviente = %d, se esperaban la propia más las 2 absorbidas", got)
	}
	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM alerts WHERE client_id = ?`, absorbed); got != 0 {
		t.Fatalf("alertas del absorbido = %d, se esperaba que ninguna quede apuntándolo", got)
	}
}

// TestMergeClientsWritesOneEventPerMovedTicket pins the per-ticket audit: exactly one
// 'cliente-fusionado' event for every ticket the merge moved, carrying the merge actor
// and a payload that names the survivor — and NO event for a ticket that already
// belonged to the survivor.
func TestMergeClientsWritesOneEventPerMovedTicket(t *testing.T) {
	f := newMergeFixture(t)
	survivor, absorbed, actor := uuid(110), uuid(111), uuid(190)
	seedClient(t, f.handle, client{id: survivor, phone: "+5491100000110", name: "Sobreviviente"})
	seedClient(t, f.handle, client{id: absorbed, phone: "+5491100000111", name: "Absorbido"})

	ownTicket, firstMoved, secondMoved := uuid(211), uuid(212), uuid(213)
	seedMergeTicket(t, f.handle, ownTicket, survivor)
	seedMergeTicket(t, f.handle, firstMoved, absorbed)
	seedMergeTicket(t, f.handle, secondMoved, absorbed)

	f.merge(t, domain.ClientMerge{
		SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: "una sola persona",
	})

	for _, ticketID := range []string{firstMoved, secondMoved} {
		if got := countRows(t, f.handle, `SELECT COUNT(*) FROM ticket_events WHERE ticket_id = ?`, ticketID); got != 1 {
			t.Fatalf("eventos del ticket movido %s = %d, se esperaba exactamente uno", ticketID, got)
		}
		var eventActor, kind, payload string
		if err := f.handle.QueryRow(
			`SELECT actor, kind, payload FROM ticket_events WHERE ticket_id = ?`, ticketID,
		).Scan(&eventActor, &kind, &payload); err != nil {
			t.Fatalf("leer el evento del ticket %s: %v", ticketID, err)
		}
		if eventActor != actor {
			t.Fatalf("actor del evento = %q, se esperaba el que ejecutó la fusión %q", eventActor, actor)
		}
		if kind != "cliente-fusionado" {
			t.Fatalf("tipo de evento = %q, se esperaba %q", kind, "cliente-fusionado")
		}
		var body map[string]string
		if err := json.Unmarshal([]byte(payload), &body); err != nil {
			t.Fatalf("payload del evento = %q, no es un objeto JSON válido: %v", payload, err)
		}
		if body["survivor"] != survivor {
			t.Fatalf("payload del evento = %q, se esperaba nombrar al sobreviviente %s", payload, survivor)
		}
	}
	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM ticket_events WHERE ticket_id = ?`, ownTicket); got != 0 {
		t.Fatalf("eventos del ticket propio del sobreviviente = %d, no debe registrar ninguno", got)
	}
	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM ticket_events`); got != 2 {
		t.Fatalf("eventos totales = %d, se esperaba uno por cada ticket movido", got)
	}
}

// TestMergeClientsMarksAbsorbedRowWithoutDeleting pins the soft-merge doctrine: the
// absorbed row survives with merged_into pointing at the survivor, and the survivor
// row stays unmarked.
func TestMergeClientsMarksAbsorbedRowWithoutDeleting(t *testing.T) {
	f := newMergeFixture(t)
	survivor, absorbed, actor := uuid(120), uuid(121), uuid(190)
	seedClient(t, f.handle, client{id: survivor, phone: "+5491100000120", name: "Sobreviviente"})
	seedClient(t, f.handle, client{id: absorbed, phone: "+5491100000121", name: "Absorbido"})

	f.merge(t, domain.ClientMerge{
		SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: "duplicado real",
	})

	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM clients WHERE id = ?`, absorbed); got != 1 {
		t.Fatalf("filas del absorbido = %d, la fusión es soft y no debe borrar la fila", got)
	}
	if got := mergedIntoOf(t, f.handle, absorbed); got != survivor {
		t.Fatalf("merged_into del absorbido = %q, se esperaba el sobreviviente %q", got, survivor)
	}
	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM clients WHERE id = ?`, survivor); got != 1 {
		t.Fatalf("filas del sobreviviente = %d, debe seguir existiendo", got)
	}
	if got := mergedIntoOf(t, f.handle, survivor); got != "" {
		t.Fatalf("merged_into del sobreviviente = %q, debe quedar sin marcar", got)
	}
	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM clients`); got != 2 {
		t.Fatalf("clientes totales = %d, la fusión no borra ninguna fila", got)
	}
}

// TestMergeClientsTransfersFreeIdentifiers pins decision 3 of the feature: when the
// survivor's column is free, the absorbed identifier moves over — the survivor gets
// the value, the absorbed row releases it (NULL) and the outcome says it moved.
func TestMergeClientsTransfersFreeIdentifiers(t *testing.T) {
	f := newMergeFixture(t)
	survivor, absorbed, actor := uuid(130), uuid(131), uuid(190)
	seedClient(t, f.handle, client{id: survivor, name: "Sobreviviente sin datos"})
	seedClient(t, f.handle, client{
		id: absorbed, phone: "+5491100000131", email: "absorbido@example.com", name: "Absorbido",
	})

	outcome := f.merge(t, domain.ClientMerge{
		SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: "misma persona",
	})
	wantOutcome(t, outcome, domain.ClientMergeOutcome{PhoneTransferred: true, EmailTransferred: true})

	if got := scalarString(t, f.handle, `SELECT phone FROM clients WHERE id = ?`, survivor); got != "+5491100000131" {
		t.Fatalf("teléfono del sobreviviente = %q, se esperaba el transferido", got)
	}
	if got := scalarString(t, f.handle, `SELECT email FROM clients WHERE id = ?`, survivor); got != "absorbido@example.com" {
		t.Fatalf("email del sobreviviente = %q, se esperaba el transferido", got)
	}
	if got := scalarString(t, f.handle, `SELECT phone FROM clients WHERE id = ?`, absorbed); got != "" {
		t.Fatalf("teléfono del absorbido = %q, se esperaba liberado (NULL) tras transferirlo", got)
	}
	if got := scalarString(t, f.handle, `SELECT email FROM clients WHERE id = ?`, absorbed); got != "" {
		t.Fatalf("email del absorbido = %q, se esperaba liberado (NULL) tras transferirlo", got)
	}
	if got := mergedIntoOf(t, f.handle, absorbed); got != survivor {
		t.Fatalf("merged_into del absorbido = %q, se esperaba el sobreviviente %q", got, survivor)
	}
}

// TestMergeClientsTransfersEachIdentifierIndependently pins that the two natural
// identifiers are decided one by one: a free column moves even when the other one is
// taken, and the taken one stays where it was. Pinned apart because a single
// COALESCE-style write would tie them together and hide the collision.
func TestMergeClientsTransfersEachIdentifierIndependently(t *testing.T) {
	t.Run("el teléfono se transfiere y el email queda en el absorbido", func(t *testing.T) {
		f := newMergeFixture(t)
		survivor, absorbed, actor := uuid(135), uuid(136), uuid(190)
		seedClient(t, f.handle, client{id: survivor, email: "sobreviviente@example.com", name: "Sobreviviente"})
		seedClient(t, f.handle, client{
			id: absorbed, phone: "+5491100000136", email: "absorbido@example.com", name: "Absorbido",
		})

		outcome := f.merge(t, domain.ClientMerge{
			SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: "misma persona",
		})
		wantOutcome(t, outcome, domain.ClientMergeOutcome{PhoneTransferred: true})

		if got := scalarString(t, f.handle, `SELECT phone FROM clients WHERE id = ?`, survivor); got != "+5491100000136" {
			t.Fatalf("teléfono del sobreviviente = %q, se esperaba el transferido", got)
		}
		if got := scalarString(t, f.handle, `SELECT email FROM clients WHERE id = ?`, survivor); got != "sobreviviente@example.com" {
			t.Fatalf("email del sobreviviente = %q, no debe cambiar el suyo propio", got)
		}
		if got := scalarString(t, f.handle, `SELECT phone FROM clients WHERE id = ?`, absorbed); got != "" {
			t.Fatalf("teléfono del absorbido = %q, se esperaba liberado (NULL)", got)
		}
		if got := scalarString(t, f.handle, `SELECT email FROM clients WHERE id = ?`, absorbed); got != "absorbido@example.com" {
			t.Fatalf("email del absorbido = %q, debe conservarlo cuando no puede moverse", got)
		}
	})

	t.Run("el email se transfiere y el teléfono queda en el absorbido", func(t *testing.T) {
		f := newMergeFixture(t)
		survivor, absorbed, actor := uuid(137), uuid(138), uuid(190)
		seedClient(t, f.handle, client{id: survivor, phone: "+5491100000137", name: "Sobreviviente"})
		seedClient(t, f.handle, client{
			id: absorbed, phone: "+5491100000138", email: "absorbido@example.com", name: "Absorbido",
		})

		outcome := f.merge(t, domain.ClientMerge{
			SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: "misma persona",
		})
		wantOutcome(t, outcome, domain.ClientMergeOutcome{EmailTransferred: true})

		if got := scalarString(t, f.handle, `SELECT email FROM clients WHERE id = ?`, survivor); got != "absorbido@example.com" {
			t.Fatalf("email del sobreviviente = %q, se esperaba el transferido", got)
		}
		if got := scalarString(t, f.handle, `SELECT phone FROM clients WHERE id = ?`, survivor); got != "+5491100000137" {
			t.Fatalf("teléfono del sobreviviente = %q, no debe cambiar el suyo propio", got)
		}
		if got := scalarString(t, f.handle, `SELECT email FROM clients WHERE id = ?`, absorbed); got != "" {
			t.Fatalf("email del absorbido = %q, se esperaba liberado (NULL)", got)
		}
		if got := scalarString(t, f.handle, `SELECT phone FROM clients WHERE id = ?`, absorbed); got != "+5491100000138" {
			t.Fatalf("teléfono del absorbido = %q, debe conservarlo cuando no puede moverse", got)
		}
	})
}

// TestMergeClientsKeepsShadowedIdentifierWhenSurvivorIsTaken pins the R1-enabled-shadow
// case of decision 3: the survivor already has a value of its own, so the absorbed
// identifier does NOT move — the absorbed row keeps its own (nothing is lost), the
// survivor's value is unchanged and the outcome says the value did not move, which is
// exactly the advisory the panel shows the operator.
func TestMergeClientsKeepsShadowedIdentifierWhenSurvivorIsTaken(t *testing.T) {
	f := newMergeFixture(t)
	survivor, absorbed, actor := uuid(140), uuid(141), uuid(190)
	seedClient(t, f.handle, client{
		id: survivor, phone: "+5491100000140", email: "sobreviviente@example.com", name: "Sobreviviente",
	})
	seedClient(t, f.handle, client{
		id: absorbed, phone: "+5491100000141", email: "absorbido@example.com", name: "Absorbido",
	})

	outcome := f.merge(t, domain.ClientMerge{
		SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: "misma persona",
	})
	// R1-enabled-shadow: the absorbed identifier survives its owner but no longer
	// resolves to anybody; the operator has to be warned, hence the false flags.
	wantOutcome(t, outcome, domain.ClientMergeOutcome{})

	if got := scalarString(t, f.handle, `SELECT phone FROM clients WHERE id = ?`, survivor); got != "+5491100000140" {
		t.Fatalf("teléfono del sobreviviente = %q, no debe cambiar el suyo propio", got)
	}
	if got := scalarString(t, f.handle, `SELECT email FROM clients WHERE id = ?`, survivor); got != "sobreviviente@example.com" {
		t.Fatalf("email del sobreviviente = %q, no debe cambiar el suyo propio", got)
	}
	if got := scalarString(t, f.handle, `SELECT phone FROM clients WHERE id = ?`, absorbed); got != "+5491100000141" {
		t.Fatalf("teléfono del absorbido = %q, debe conservarlo cuando no puede moverse", got)
	}
	if got := scalarString(t, f.handle, `SELECT email FROM clients WHERE id = ?`, absorbed); got != "absorbido@example.com" {
		t.Fatalf("email del absorbido = %q, debe conservarlo cuando no puede moverse", got)
	}
	if got := mergedIntoOf(t, f.handle, absorbed); got != survivor {
		t.Fatalf("merged_into del absorbido = %q, se esperaba el sobreviviente %q", got, survivor)
	}
}

// TestMergeClientsClosesDuplicateAlertsAndRepointsTheRest pins decision 4 and the
// alert vocabulary: the absorbed client's PENDING 'posible-duplicado' alerts disappear
// (the merge answers the suggestion), a SENT one survives re-pointed as the trace of
// what was delivered, and other kinds are re-pointed and survive too.
func TestMergeClientsClosesDuplicateAlertsAndRepointsTheRest(t *testing.T) {
	f := newMergeFixture(t)
	survivor, absorbed, actor := uuid(150), uuid(151), uuid(190)
	seedClient(t, f.handle, client{id: survivor, phone: "+5491100000150", name: "Sobreviviente"})
	seedClient(t, f.handle, client{id: absorbed, phone: "+5491100000151", name: "Absorbido"})

	pendingDuplicate, sentDuplicate := uuid(451), uuid(452)
	absorbedOverdue, survivorOverdue := uuid(453), uuid(454)
	seedMergeAlert(t, f.handle, pendingDuplicate, absorbed, domain.AlertKindPossibleDuplicate, domain.AlertStatePending)
	seedMergeAlert(t, f.handle, sentDuplicate, absorbed, domain.AlertKindPossibleDuplicate, domain.AlertStateSent)
	seedMergeAlert(t, f.handle, absorbedOverdue, absorbed, domain.AlertKindOverdue, domain.AlertStatePending)
	seedMergeAlert(t, f.handle, survivorOverdue, survivor, domain.AlertKindOverdue, domain.AlertStatePending)

	outcome := f.merge(t, domain.ClientMerge{
		SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: "misma persona",
	})
	wantOutcome(t, outcome, domain.ClientMergeOutcome{AlertsMoved: 2, DuplicateAlertsCleared: 1})

	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM alerts WHERE id = ?`, pendingDuplicate); got != 0 {
		t.Fatalf("la alerta posible-duplicado pendiente del absorbido sigue existiendo (filas=%d), la fusión debe cerrarla", got)
	}
	if got := scalarString(t, f.handle, `SELECT client_id FROM alerts WHERE id = ?`, sentDuplicate); got != survivor {
		t.Fatalf("la alerta posible-duplicado ya enviada quedó en %q, se esperaba re-apuntada al sobreviviente", got)
	}
	if got := scalarString(t, f.handle, `SELECT state FROM alerts WHERE id = ?`, sentDuplicate); got != domain.AlertStateSent {
		t.Fatalf("estado de la alerta ya enviada = %q, se esperaba conservarlo", got)
	}
	if got := scalarString(t, f.handle, `SELECT client_id FROM alerts WHERE id = ?`, absorbedOverdue); got != survivor {
		t.Fatalf("la alerta overdue del absorbido quedó en %q, se esperaba re-apuntada al sobreviviente", got)
	}
	if got := scalarString(t, f.handle, `SELECT kind FROM alerts WHERE id = ?`, absorbedOverdue); got != string(domain.AlertKindOverdue) {
		t.Fatalf("tipo de la alerta re-apuntada = %q, se esperaba conservarlo", got)
	}
	if got := scalarString(t, f.handle, `SELECT client_id FROM alerts WHERE id = ?`, survivorOverdue); got != survivor {
		t.Fatalf("la alerta propia del sobreviviente quedó en %q, no debe cambiar", got)
	}
}

// TestMergeClientsRejectionsLeaveTheDatabaseUntouched pins every refusal: the
// semantic code, a non-empty Spanish message, and that not one row of any table the
// merge writes changes.
func TestMergeClientsRejectionsLeaveTheDatabaseUntouched(t *testing.T) {
	const validReason = "misma persona, dos altas"

	rejections := []struct {
		name    string
		prepare func(t *testing.T, handle *sql.DB, survivor, absorbed, third string)
		command func(survivor, absorbed, actor, third string) domain.ClientMerge
		code    domain.ErrorCode
	}{
		{
			name: "el absorbido ya fue fusionado",
			prepare: func(t *testing.T, handle *sql.DB, _, absorbed, third string) {
				t.Helper()
				if _, err := handle.Exec(`UPDATE clients SET merged_into = ? WHERE id = ?`, third, absorbed); err != nil {
					t.Fatalf("marcar el absorbido como ya fusionado: %v", err)
				}
			},
			command: func(survivor, absorbed, actor, _ string) domain.ClientMerge {
				return domain.ClientMerge{SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: validReason}
			},
			code: domain.CodeClientAlreadyMerged,
		},
		{
			name: "el sobreviviente ya fue fusionado",
			prepare: func(t *testing.T, handle *sql.DB, survivor, _, third string) {
				t.Helper()
				if _, err := handle.Exec(`UPDATE clients SET merged_into = ? WHERE id = ?`, third, survivor); err != nil {
					t.Fatalf("marcar el sobreviviente como ya fusionado: %v", err)
				}
			},
			command: func(survivor, absorbed, actor, _ string) domain.ClientMerge {
				return domain.ClientMerge{SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: validReason}
			},
			code: domain.CodeInvalidClientMerge,
		},
		{
			name: "no existe el sobreviviente",
			command: func(_, absorbed, actor, _ string) domain.ClientMerge {
				return domain.ClientMerge{SurvivorID: uuid(9090), AbsorbedID: absorbed, ActorID: actor, Reason: validReason}
			},
			code: domain.CodeClientNotFound,
		},
		{
			name: "no existe el absorbido",
			command: func(survivor, _, actor, _ string) domain.ClientMerge {
				return domain.ClientMerge{SurvivorID: survivor, AbsorbedID: uuid(9091), ActorID: actor, Reason: validReason}
			},
			code: domain.CodeClientNotFound,
		},
		{
			name: "el mismo cliente en los dos lados",
			command: func(_, absorbed, actor, _ string) domain.ClientMerge {
				return domain.ClientMerge{SurvivorID: absorbed, AbsorbedID: absorbed, ActorID: actor, Reason: validReason}
			},
			code: domain.CodeInvalidClientMerge,
		},
		{
			name: "el motivo está en blanco",
			command: func(survivor, absorbed, actor, _ string) domain.ClientMerge {
				return domain.ClientMerge{SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: "   "}
			},
			code: domain.CodeInvalidClientMerge,
		},
	}

	for _, rejection := range rejections {
		t.Run(rejection.name, func(t *testing.T) {
			f := newMergeFixture(t)
			survivor, absorbed, actor, third := uuid(160), uuid(161), uuid(190), uuid(162)
			seedClient(t, f.handle, client{id: survivor, phone: "+5491100000160", name: "Sobreviviente"})
			seedClient(t, f.handle, client{id: absorbed, phone: "+5491100000161", name: "Absorbido"})
			seedClient(t, f.handle, client{id: third, phone: "+5491100000162", name: "Tercero"})

			seedMergeTicket(t, f.handle, uuid(261), absorbed)
			staff := uuid(290)
			seedMergeStaff(t, f.handle, staff)
			seedMergeBooking(t, f.handle, uuid(262), absorbed, staff)
			seedMergeAlert(t, f.handle, uuid(263), absorbed, domain.AlertKindOverdue, domain.AlertStatePending)

			if rejection.prepare != nil {
				rejection.prepare(t, f.handle, survivor, absorbed, third)
			}
			before := mergeSnapshotOf(t, f.handle)

			_, err := f.repo.MergeClients(context.Background(), rejection.command(survivor, absorbed, actor, third))
			if err == nil {
				t.Fatal("MergeClients() debía rechazar la fusión")
			}
			var semantic *domain.SemanticError
			if !errors.As(err, &semantic) {
				t.Fatalf("error = %v, se esperaba un error semántico", err)
			}
			if semantic.Code() != rejection.code {
				t.Fatalf("código = %q, se esperaba %q (mensaje: %s)", semantic.Code(), rejection.code, semantic.Message())
			}
			if semantic.Message() == "" {
				t.Fatal("el error semántico no trae mensaje en español")
			}

			if after := mergeSnapshotOf(t, f.handle); after != before {
				t.Fatalf("la base cambió con un rechazo: antes %+v, después %+v", before, after)
			}
		})
	}
}

// TestMergeClientsRecordsOneAuditRowAndRejectsASecondMerge pins the immutable record:
// exactly one client_merges row with the real counters and the 0/1 transfer flags, and
// a second merge of the same absorbed row refused with nothing written.
func TestMergeClientsRecordsOneAuditRowAndRejectsASecondMerge(t *testing.T) {
	f := newMergeFixture(t)
	survivor, absorbed, actor := uuid(170), uuid(171), uuid(190)
	seedClient(t, f.handle, client{id: survivor, name: "Sobreviviente sin datos"})
	seedClient(t, f.handle, client{
		id: absorbed, phone: "+5491100000171", email: "absorbido@example.com", name: "Absorbido",
	})

	seedMergeTicket(t, f.handle, uuid(271), absorbed)
	seedMergeTicket(t, f.handle, uuid(272), absorbed)
	staff := uuid(290)
	seedMergeStaff(t, f.handle, staff)
	seedMergeBooking(t, f.handle, uuid(273), absorbed, staff)
	seedMergeAlert(t, f.handle, uuid(274), absorbed, domain.AlertKindOverdue, domain.AlertStatePending)

	command := domain.ClientMerge{
		SurvivorID: survivor, AbsorbedID: absorbed, ActorID: actor, Reason: "duplicado por dos altas",
	}
	outcome := f.merge(t, command)
	wantOutcome(t, outcome, domain.ClientMergeOutcome{
		TicketsMoved: 2, BookingsMoved: 1, AlertsMoved: 1, PhoneTransferred: true, EmailTransferred: true,
	})

	if got := countRows(t, f.handle, `SELECT COUNT(*) FROM client_merges`); got != 1 {
		t.Fatalf("filas de client_merges = %d, se esperaba exactamente una", got)
	}
	var survivorID, absorbedID, auditActor, reason string
	var ticketsMoved, bookingsMoved, alertsMoved, phoneTransferred, emailTransferred int
	if err := f.handle.QueryRow(
		`SELECT survivor_id, absorbed_id, actor, reason, tickets_moved, bookings_moved, alerts_moved,
		        phone_transferred, email_transferred
		 FROM client_merges`,
	).Scan(&survivorID, &absorbedID, &auditActor, &reason, &ticketsMoved, &bookingsMoved,
		&alertsMoved, &phoneTransferred, &emailTransferred); err != nil {
		t.Fatalf("leer la fila de auditoría de la fusión: %v", err)
	}
	if survivorID != survivor || absorbedID != absorbed || auditActor != actor {
		t.Fatalf("auditoría = sobreviviente %q / absorbido %q / actor %q, se esperaban %q / %q / %q",
			survivorID, absorbedID, auditActor, survivor, absorbed, actor)
	}
	if reason != command.Reason {
		t.Fatalf("motivo registrado = %q, se esperaba %q", reason, command.Reason)
	}
	if ticketsMoved != 2 || bookingsMoved != 1 || alertsMoved != 1 {
		t.Fatalf("contadores registrados = %d/%d/%d, se esperaban 2 tickets, 1 reserva y 1 alerta",
			ticketsMoved, bookingsMoved, alertsMoved)
	}
	if phoneTransferred != 1 || emailTransferred != 1 {
		t.Fatalf("banderas de transferencia = %d/%d, se esperaban 1/1", phoneTransferred, emailTransferred)
	}

	before := mergeSnapshotOf(t, f.handle)
	_, err := f.repo.MergeClients(context.Background(), command)
	if err == nil {
		t.Fatal("una segunda fusión del mismo absorbido debía rechazarse")
	}
	var semantic *domain.SemanticError
	if !errors.As(err, &semantic) {
		t.Fatalf("error = %v, se esperaba un error semántico", err)
	}
	if semantic.Code() != domain.CodeClientAlreadyMerged {
		t.Fatalf("código = %q, se esperaba %q (mensaje: %s)",
			semantic.Code(), domain.CodeClientAlreadyMerged, semantic.Message())
	}
	if semantic.Message() == "" {
		t.Fatal("el error semántico no trae mensaje en español")
	}
	if after := mergeSnapshotOf(t, f.handle); after != before {
		t.Fatalf("la segunda fusión escribió filas: antes %+v, después %+v", before, after)
	}
}
