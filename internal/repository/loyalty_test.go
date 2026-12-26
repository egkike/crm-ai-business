package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the read model of RF12's loyalty report (F5 T2, S1/S3/S7): the clients
// who came back inside a window of weeks, and the ranking of consumption, with the TWO
// measures of decision L7 — tickets (every contact, a pure enquiry included) and bookings
// (actual use of the service) — in every row.
//
// The window is the trend's own (domain.WeeklyActivityQuery), so the boundary these tests
// pin is the same one the dashboard orders its bars by: half-open [From, From + Weeks*7
// days), cut in the business zone.

// loyaltyBookableAccountID is the staff account every seeded booking points at: bookings
// carry an account foreign key, and this suite is not about who attends the appointment.
const loyaltyBookableAccountID = "11111111-1111-4111-8111-000000000900"

// compile-time proof that the adapter IS the port it claims to be (the assertion the rest of
// this package's suites carry next to their fixtures).
var _ domain.LoyaltyStore = (*repository.LoyaltyRepo)(nil)

// newLoyaltyOf wires the loyalty read model over handle.
func newLoyaltyOf(t *testing.T, handle *sql.DB) *repository.LoyaltyRepo {
	t.Helper()
	repo, err := repository.NewLoyaltyRepo(handle)
	if err != nil {
		t.Fatalf("NewLoyaltyRepo() error inesperado: %v", err)
	}
	return repo
}

// loyaltyWindow is the window every test of this file reads: three ISO weeks opened by the
// local Monday of 2026-03-02, in the business zone the trend tests already use — a real
// -03:00 zone, so a Sunday 22:00 local instant is stored on the NEXT UTC day.
func loyaltyWindow(t *testing.T) (domain.WeeklyActivityQuery, *time.Location) {
	t.Helper()
	loc, err := time.LoadLocation(businessZone)
	if err != nil {
		t.Fatalf("cargar la zona %s: %v", businessZone, err)
	}
	return domain.WeeklyActivityQuery{
		From:     time.Date(2026, time.March, 2, 0, 0, 0, 0, loc),
		Weeks:    3,
		Location: loc,
	}, loc
}

// seedLoyaltyAccount seeds the staff account the seeded bookings point at.
func seedLoyaltyAccount(t *testing.T, handle *sql.DB) {
	t.Helper()
	seedAccount(t, handle, account{
		id:     loyaltyBookableAccountID,
		email:  "personal@example.com",
		role:   "staff",
		active: true,
		name:   "Personal",
	})
}

// seedLoyaltyBooking inserts one booking row directly, so a read test can build the stored
// state it needs without going through the writes under test. The row lasts an hour, which
// the schema requires (ends_at > starts_at).
func seedLoyaltyBooking(t *testing.T, handle *sql.DB, clientID, id string, startsAt time.Time, state string) {
	t.Helper()
	if _, err := handle.Exec(
		`INSERT INTO bookings (id, client_id, account_id, kind, starts_at, ends_at, state)
		 VALUES (?, ?, ?, 'servicio', ?, ?, ?)`,
		id, clientID, loyaltyBookableAccountID,
		startsAt.UTC().Format(domain.InstantLayout),
		startsAt.Add(time.Hour).UTC().Format(domain.InstantLayout),
		state,
	); err != nil {
		t.Fatalf("sembrar el turno %s: %v", id, err)
	}
}

// mergeLoyaltyClient marks absorbed as absorbed by survivor — RF3's soft merge, which the
// report must honour: an absorbed row no longer resolves, so it never appears in a report.
func mergeLoyaltyClient(t *testing.T, handle *sql.DB, absorbed, survivor string) {
	t.Helper()
	if _, err := handle.Exec(`UPDATE clients SET merged_into = ? WHERE id = ?`, survivor, absorbed); err != nil {
		t.Fatalf("absorber el cliente %s: %v", absorbed, err)
	}
}

// shortID is the fixture id's numeric tail, so a failure names the client without printing
// a 36-character UUID per row.
func shortID(id string) string {
	if len(id) <= 4 {
		return id
	}
	return id[len(id)-4:]
}

// activityCells renders one report as "client tickets/bookings identifier", so a failure
// shows the two measures, the masking input and the order in one line.
func activityCells(rows []domain.ClientActivity) []string {
	cells := make([]string, 0, len(rows))
	for _, row := range rows {
		cells = append(cells, shortID(row.ClientID)+" "+
			strconv.Itoa(row.Tickets)+"/"+strconv.Itoa(row.Bookings)+" "+row.Identifier)
	}
	return cells
}

// TestNewLoyaltyRepoRejectsNilHandle pins the fail-closed construction rule the rest of this
// package follows.
func TestNewLoyaltyRepoRejectsNilHandle(t *testing.T) {
	repo, err := repository.NewLoyaltyRepo(nil)
	if err == nil {
		t.Fatal("NewLoyaltyRepo(nil) debía fallar (fail-closed)")
	}
	if repo != nil {
		t.Fatalf("NewLoyaltyRepo(nil) devolvió un adaptador utilizable: %+v", repo)
	}
}

// TestLoyaltyRecurrenceCountsBothMeasures is the contract of T2 with decision L7: a client
// is reported when it has AT LEAST TWO tickets or AT LEAST TWO bookings inside the window,
// and each row carries BOTH numbers — tickets measure contact (a pure enquiry is a ticket)
// and bookings measure actual use, so one column alone cannot tell "asks a lot" from "buys
// a lot".
//
// The same test pins the four rules that make the numbers honest:
//
//   - the window's lower bound is INCLUSIVE and the bound above it is not: a ticket created
//     exactly at From counts, one created a second before it does not;
//   - a CANCELLED booking is not consumption (the statement filters state 'activa');
//   - a booking or a ticket OUTSIDE the window is not counted at all;
//   - an absorbed client (merged_into NOT NULL) never appears.
func TestLoyaltyRecurrenceCountsBothMeasures(t *testing.T) {
	handle := openDB(t)
	repo := newLoyaltyOf(t, handle)
	query, loc := loyaltyWindow(t)
	seedLoyaltyAccount(t, handle)

	// The window as instants, so the boundary seeds name what they mean.
	opening := query.From
	justBefore := opening.Add(-time.Second)
	afterWindow := opening.AddDate(0, 0, 7*query.Weeks)

	// A — the client with the most of both: 3 tickets inside (one exactly ON the opening
	// bound), 2 active bookings inside, plus three rows that must NOT count: a ticket a
	// second before the window, a cancelled booking and a booking after the window.
	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Ana"})
	seedReportTicket(t, handle, uuid(1), reportTicket{id: uuid(801), typeID: db.TicketTypeConsultaID, state: "nuevo",
		createdAt: opening.UTC().Format(domain.InstantLayout)})
	seedReportTicket(t, handle, uuid(1), reportTicket{id: uuid(802), typeID: db.TicketTypeConsultaID, state: "nuevo",
		createdAt: localInstant(loc, 2026, time.March, 3, 10, 0)})
	seedReportTicket(t, handle, uuid(1), reportTicket{id: uuid(803), typeID: db.TicketTypeVentaID, state: "nuevo",
		createdAt: localInstant(loc, 2026, time.March, 4, 10, 0)})
	seedReportTicket(t, handle, uuid(1), reportTicket{id: uuid(804), typeID: db.TicketTypeConsultaID, state: "nuevo",
		createdAt: justBefore.UTC().Format(domain.InstantLayout)})
	seedLoyaltyBooking(t, handle, uuid(1), uuid(901), localInstantInstant(loc, 2026, time.March, 3, 12, 0), "activa")
	seedLoyaltyBooking(t, handle, uuid(1), uuid(902), localInstantInstant(loc, 2026, time.March, 10, 12, 0), "activa")
	seedLoyaltyBooking(t, handle, uuid(1), uuid(903), localInstantInstant(loc, 2026, time.March, 11, 12, 0), "cancelada")
	seedLoyaltyBooking(t, handle, uuid(1), uuid(904), afterWindow.Add(time.Hour), "activa")

	// B — the client who only books: 2 active bookings, nobody wrote a ticket for them, and
	// they are reported all the same (the recurrence rule is an OR, not an AND).
	seedClient(t, handle, client{id: uuid(2), email: "bruno@example.com", name: "Bruno"})
	seedLoyaltyBooking(t, handle, uuid(2), uuid(905), localInstantInstant(loc, 2026, time.March, 5, 9, 0), "activa")
	seedLoyaltyBooking(t, handle, uuid(2), uuid(906), localInstantInstant(loc, 2026, time.March, 12, 9, 0), "activa")

	// C — the client who only writes: 2 tickets and no booking.
	seedClient(t, handle, client{id: uuid(3), phone: "+5491100000003", name: "Carla"})
	seedReportTicket(t, handle, uuid(3), reportTicket{id: uuid(807), typeID: db.TicketTypeConsultaID, state: "nuevo",
		createdAt: localInstant(loc, 2026, time.March, 6, 10, 0)})
	seedReportTicket(t, handle, uuid(3), reportTicket{id: uuid(808), typeID: db.TicketTypeConsultaID, state: "nuevo",
		createdAt: localInstant(loc, 2026, time.March, 13, 10, 0)})

	// E — one of each: a single contact and a single turn is NOT recurrence, and the row is
	// absent instead of reported with two ones.
	seedClient(t, handle, client{id: uuid(5), phone: "+5491100000005", name: "Elsa"})
	seedReportTicket(t, handle, uuid(5), reportTicket{id: uuid(809), typeID: db.TicketTypeConsultaID, state: "nuevo",
		createdAt: localInstant(loc, 2026, time.March, 6, 11, 0)})
	seedLoyaltyBooking(t, handle, uuid(5), uuid(907), localInstantInstant(loc, 2026, time.March, 6, 15, 0), "activa")

	// F — plenty of history, but only one of each INSIDE the window.
	seedClient(t, handle, client{id: uuid(6), phone: "+5491100000006", name: "Fede"})
	seedReportTicket(t, handle, uuid(6), reportTicket{id: uuid(810), typeID: db.TicketTypeVentaID, state: "nuevo",
		createdAt: justBefore.UTC().Format(domain.InstantLayout)})
	seedReportTicket(t, handle, uuid(6), reportTicket{id: uuid(811), typeID: db.TicketTypeVentaID, state: "nuevo",
		createdAt: localInstant(loc, 2026, time.March, 7, 10, 0)})
	seedLoyaltyBooking(t, handle, uuid(6), uuid(908), localInstantInstant(loc, 2026, time.March, 2, 8, 0), "cancelada")

	// G — absorbed by A: its two tickets and two bookings are real rows and must never be
	// reported, because the survivor carries the history that matters.
	seedClient(t, handle, client{id: uuid(7), phone: "+5491100000007", name: "Gabi"})
	seedReportTicket(t, handle, uuid(7), reportTicket{id: uuid(812), typeID: db.TicketTypeConsultaID, state: "nuevo",
		createdAt: localInstant(loc, 2026, time.March, 3, 9, 0)})
	seedReportTicket(t, handle, uuid(7), reportTicket{id: uuid(813), typeID: db.TicketTypeConsultaID, state: "nuevo",
		createdAt: localInstant(loc, 2026, time.March, 4, 9, 0)})
	seedLoyaltyBooking(t, handle, uuid(7), uuid(909), localInstantInstant(loc, 2026, time.March, 4, 9, 0), "activa")
	seedLoyaltyBooking(t, handle, uuid(7), uuid(910), localInstantInstant(loc, 2026, time.March, 5, 9, 0), "activa")
	mergeLoyaltyClient(t, handle, uuid(7), uuid(1))

	rows, err := repo.ListRecurringClients(context.Background(), query)
	if err != nil {
		t.Fatalf("ListRecurringClients() error inesperado: %v", err)
	}

	// Ordered by bookings DESCENDING, then tickets DESCENDING, then client id: A holds two
	// turns and three tickets, B two turns and no ticket, C no turn and two tickets.
	want := []string{"0001 3/2 +5491100000001", "0002 0/2 bruno@example.com", "0003 2/0 +5491100000003"}
	if got := activityCells(rows); !reflect.DeepEqual(got, want) {
		t.Fatalf("clientes recurrentes = %v, se esperaba %v", got, want)
	}
}

// localInstantInstant is the time.Time form of a wall time in loc, which the booking seed
// needs (the ticket seed takes the formatted text): one helper per shape, both from the
// same zone, so a booking and a ticket can be seeded on the same instant.
func localInstantInstant(loc *time.Location, year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, loc)
}

// TestLoyaltyRecurrenceBreaksTiesByClientID pins the last term of the order: two clients
// with the SAME two measures have one order and only one, and it is the client id —
// without it the report of the same data would come back in whatever order SQLite felt
// like, which is not a report.
func TestLoyaltyRecurrenceBreaksTiesByClientID(t *testing.T) {
	handle := openDB(t)
	repo := newLoyaltyOf(t, handle)
	query, loc := loyaltyWindow(t)
	seedLoyaltyAccount(t, handle)

	// Three clients with the same two measures, seeded in the opposite order of their ids.
	for _, clientNumber := range []int{13, 12, 11} {
		seedClient(t, handle, client{id: uuid(clientNumber), phone: "+549110000001" + strconv.Itoa(clientNumber), name: "Cliente"})
		seedLoyaltyBooking(t, handle, uuid(clientNumber), uuid(920+clientNumber),
			localInstantInstant(loc, 2026, time.March, 3, 9, 0), "activa")
		seedLoyaltyBooking(t, handle, uuid(clientNumber), uuid(930+clientNumber),
			localInstantInstant(loc, 2026, time.March, 4, 9, 0), "activa")
	}

	rows, err := repo.ListRecurringClients(context.Background(), query)
	if err != nil {
		t.Fatalf("ListRecurringClients() error inesperado: %v", err)
	}

	// Same counts, ascending id: the seeded order has nothing to do with the reported one.
	want := []string{"0011 0/2 +54911000000111", "0012 0/2 +54911000000112", "0013 0/2 +54911000000113"}
	if got := activityCells(rows); !reflect.DeepEqual(got, want) {
		t.Fatalf("clientes recurrentes = %v, se esperaba %v", got, want)
	}
}

// TestLoyaltyRankingIsOrderedAndBounded pins the ranking: the same counts and the same
// order as the recurrence table, bounded by the caller's limit — and the bound is the
// FIRST rows of that order, never a different order of the same data.
func TestLoyaltyRankingIsOrderedAndBounded(t *testing.T) {
	handle := openDB(t)
	repo := newLoyaltyOf(t, handle)
	query, loc := loyaltyWindow(t)
	seedLoyaltyAccount(t, handle)

	// Five clients, one measure each, deliberately out of order: tickets 1..5.
	for _, clientNumber := range []int{21, 22, 23, 24, 25} {
		seedClient(t, handle, client{id: uuid(clientNumber), email: "ranking" + strconv.Itoa(clientNumber) + "@example.com"})
		for ticket := 0; ticket < clientNumber-20; ticket++ {
			seedReportTicket(t, handle, uuid(clientNumber), reportTicket{
				id:        uuid(1000 + clientNumber*10 + ticket),
				typeID:    db.TicketTypeConsultaID,
				state:     "nuevo",
				createdAt: localInstant(loc, 2026, time.March, 3+ticket, 10, 0),
			})
		}
	}

	rows, err := repo.ListTopConsumers(context.Background(), query, 3)
	if err != nil {
		t.Fatalf("ListTopConsumers() error inesperado: %v", err)
	}

	// The three clients with the most tickets, in descending order — the limit trims the
	// tail of the ranking and never reorders it.
	want := []string{"0025 5/0 ranking25@example.com", "0024 4/0 ranking24@example.com", "0023 3/0 ranking23@example.com"}
	if got := activityCells(rows); !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, se esperaba %v", got, want)
	}

	// A limit above the population answers the whole ranking: a bound is a ceiling, not a
	// padding rule.
	all, err := repo.ListTopConsumers(context.Background(), query, 10)
	if err != nil {
		t.Fatalf("ListTopConsumers() sin recorte error inesperado: %v", err)
	}
	if len(all) != 5 {
		t.Fatalf("el ranking con límite 10 trajo %d clientes, se esperaban 5", len(all))
	}
}

// TestLoyaltyReadsRejectANonPositiveLimit pins the bounded-read rule the other limited
// reads of this package follow: a limit is a CEILING, so zero or a negative number is a
// refusal and not an unbounded read.
//
// Backlog row R3-002 (review-2de1e4cc9f8d048f): the refusal is the BUSINESS rejection the
// port documents (domain.LoyaltyStore.ListTopConsumers), not a plain adapter error — the
// use case wraps a plain error as an internal failure, which the panel collapses into a
// generic 500. A *domain.SemanticError crosses that boundary with its Spanish sentence
// and code intact.
func TestLoyaltyReadsRejectANonPositiveLimit(t *testing.T) {
	handle := openDB(t)
	repo := newLoyaltyOf(t, handle)
	query, _ := loyaltyWindow(t)

	for _, limit := range []int{0, -1, -10} {
		rows, err := repo.ListTopConsumers(context.Background(), query, limit)
		if err == nil {
			t.Fatalf("ListTopConsumers(límite %d) = %v, se esperaba un rechazo", limit, activityCells(rows))
		}
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			t.Fatalf("ListTopConsumers(límite %d) = %v; se esperaba un *domain.SemanticError, no un error plano", limit, err)
		}
		if semantic.Code() != domain.CodeInvalidReportLimit {
			t.Fatalf("ListTopConsumers(límite %d): code = %q, se esperaba %q", limit, semantic.Code(), domain.CodeInvalidReportLimit)
		}
		if !strings.Contains(semantic.Message(), "ranking") {
			t.Fatalf("ListTopConsumers(límite %d): la frase no nombra el ranking: %q", limit, semantic.Message())
		}
	}
}

// TestLoyaltyReadsNameTheirOwnScreenInTheWindowRejection pins backlog row R3-001
// (review-2de1e4cc9f8d048f): the window validation is shared with the weekly trend, but the
// rejection a reader of the loyalty report receives must name the screen that asked — never
// «la tendencia semanal». The path is unreachable from the production wiring (the use case
// builds the window from declared constants), which is why an adapter-level test is the one
// surface that can pin the wording.
func TestLoyaltyReadsNameTheirOwnScreenInTheWindowRejection(t *testing.T) {
	handle := openDB(t)
	repo := newLoyaltyOf(t, handle)
	query, loc := loyaltyWindow(t)
	monday := query.From

	invalid := map[string]domain.WeeklyActivityQuery{
		"sin zona":        {From: monday, Weeks: 3, Location: nil},
		"desde un martes": {From: monday.AddDate(0, 0, 1), Weeks: 3, Location: loc},
		"cero semanas":    {From: monday, Weeks: 0, Location: loc},
		"sin techo":       {From: monday, Weeks: 521, Location: loc},
	}
	reads := map[string]func(domain.WeeklyActivityQuery) error{
		"recurrencia": func(q domain.WeeklyActivityQuery) error {
			_, err := repo.ListRecurringClients(context.Background(), q)
			return err
		},
		"ranking": func(q domain.WeeklyActivityQuery) error {
			_, err := repo.ListTopConsumers(context.Background(), q, 5)
			return err
		},
	}
	for readName, read := range reads {
		for caseName, q := range invalid {
			t.Run(readName+"/"+caseName, func(t *testing.T) {
				err := read(q)
				if err == nil {
					t.Fatalf("%s(%+v) = nil, se esperaba un rechazo", readName, q)
				}
				if !strings.Contains(err.Error(), "reporte de fidelización") {
					t.Fatalf("el rechazo no nombra el reporte de fidelización: %v", err)
				}
				if strings.Contains(err.Error(), "tendencia semanal") {
					t.Fatalf("el rechazo del reporte de fidelización nombra la pantalla equivocada: %v", err)
				}
			})
		}
	}
}

// TestLoyaltyReadsRejectAnInvalidWindow pins that both reads validate the window with the
// SAME rule the trend applies — no silent UTC default, no window that does not open on a
// local Monday, no unbounded bucket list — because a window this adapter guessed would be a
// report of a period nobody asked for.
func TestLoyaltyReadsRejectAnInvalidWindow(t *testing.T) {
	handle := openDB(t)
	repo := newLoyaltyOf(t, handle)
	query, loc := loyaltyWindow(t)
	monday := query.From

	cases := map[string]domain.WeeklyActivityQuery{
		"sin zona":        {From: monday, Weeks: 3, Location: nil},
		"desde un martes": {From: monday.AddDate(0, 0, 1), Weeks: 3, Location: loc},
		"cero semanas":    {From: monday, Weeks: 0, Location: loc},
		"sin techo":       {From: monday, Weeks: 521, Location: loc},
	}
	for name, invalid := range cases {
		t.Run(name, func(t *testing.T) {
			if rows, err := repo.ListRecurringClients(context.Background(), invalid); err == nil {
				t.Fatalf("ListRecurringClients(%+v) = %v, se esperaba un rechazo", invalid, activityCells(rows))
			}
			if rows, err := repo.ListTopConsumers(context.Background(), invalid, 5); err == nil {
				t.Fatalf("ListTopConsumers(%+v) = %v, se esperaba un rechazo", invalid, activityCells(rows))
			}
		})
	}
}

// TestLoyaltyReadsAreEmptyWithoutClients pins the empty answer: no client inside the window
// is an empty slice, never an error, never nil (the same table with less work for the
// screen).
func TestLoyaltyReadsAreEmptyWithoutClients(t *testing.T) {
	handle := openDB(t)
	repo := newLoyaltyOf(t, handle)
	query, _ := loyaltyWindow(t)

	recurring, err := repo.ListRecurringClients(context.Background(), query)
	if err != nil {
		t.Fatalf("ListRecurringClients() sin clientes error inesperado: %v", err)
	}
	if recurring == nil || len(recurring) != 0 {
		t.Fatalf("clientes recurrentes sin clientes = %#v, se esperaba una lista vacía y no nula", recurring)
	}

	ranking, err := repo.ListTopConsumers(context.Background(), query, 5)
	if err != nil {
		t.Fatalf("ListTopConsumers() sin clientes error inesperado: %v", err)
	}
	if ranking == nil || len(ranking) != 0 {
		t.Fatalf("ranking sin clientes = %#v, se esperaba una lista vacía y no nula", ranking)
	}
}
