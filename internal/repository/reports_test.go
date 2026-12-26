package repository_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the read model of RF17's operational dashboard (F4 T8, S1):
// open and overdue tickets by type and area, and the weekly trend of created and
// closed tickets — the trend cut in the BUSINESS timezone, which is the invariant
// the whole slice exists for.

// businessZone is the zone the trend tests cut their weeks in. It is a real IANA
// zone with a fixed -03:00 offset today, so the boundary the test pins is a real
// business's, not a synthetic label: a ticket created Sunday 22:00 there is Monday
// 01:00 UTC.
const businessZone = "America/Argentina/Buenos_Aires"

// newReportsOf wires the dashboard read model over handle.
func newReportsOf(t *testing.T, handle *sql.DB) *repository.ReportsRepo {
	t.Helper()
	repo, err := repository.NewReportsRepo(handle)
	if err != nil {
		t.Fatalf("NewReportsRepo() error inesperado: %v", err)
	}
	return repo
}

// reportTicket is the stored shape of a ticket the aggregates read. Empty strings
// are stored as NULL, which is how the schema spells an absent area, deadline or
// closing instant.
type reportTicket struct {
	id         string
	typeID     string
	state      string
	areaID     string
	createdAt  string
	deadlineAt string
	closedAt   string
}

// seedReportTicket inserts one ticket row directly, so a read test can build the
// stored state it needs without going through the writes under test.
func seedReportTicket(t *testing.T, handle *sql.DB, clientID string, row reportTicket) {
	t.Helper()
	createdAt := row.createdAt
	if createdAt == "" {
		createdAt = "2026-03-02T10:00:00.000Z"
	}
	if _, err := handle.Exec(
		`INSERT INTO tickets (id, ticket_type_id, client_id, state, area_id, deadline_at, closed_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.id, row.typeID, clientID, row.state,
		nullable(row.areaID), nullable(row.deadlineAt), nullable(row.closedAt),
		createdAt, createdAt,
	); err != nil {
		t.Fatalf("sembrar el ticket %s: %v", row.id, err)
	}
}

// seedReportEvent inserts one history row directly, so a trend test can build the
// audit anchor of a closure without going through the write under test.
func seedReportEvent(t *testing.T, handle *sql.DB, ticketID, kind, payload, createdAt string) {
	t.Helper()
	if _, err := handle.Exec(
		`INSERT INTO ticket_events (ticket_id, actor, kind, payload, created_at) VALUES (?, 'system', ?, ?, ?)`,
		ticketID, kind, payload, createdAt,
	); err != nil {
		t.Fatalf("sembrar el evento %s del ticket %s: %v", kind, ticketID, err)
	}
}

// seedReportArea inserts one area, so an aggregate can be asserted on a name no
// seed ships.
func seedReportArea(t *testing.T, handle *sql.DB, id, name string) {
	t.Helper()
	if _, err := handle.Exec(`INSERT INTO areas (id, name) VALUES (?, ?)`, id, name); err != nil {
		t.Fatalf("sembrar el área %s: %v", id, err)
	}
}

// groupPairs renders the aggregate as the "label=count" list the panel prints, so
// a failure shows the numbers and their order instead of a struct dump.
func groupPairs(groups []domain.CountedGroup) []string {
	pairs := make([]string, 0, len(groups))
	for _, group := range groups {
		pairs = append(pairs, group.Name+"="+strconv.Itoa(group.Count))
	}
	return pairs
}

// weekCells renders the trend as "monday created/closed".
func weekCells(weeks []domain.WeeklyActivity) []string {
	cells := make([]string, 0, len(weeks))
	for _, week := range weeks {
		cells = append(cells, week.WeekStart+" "+strconv.Itoa(week.Created)+"/"+strconv.Itoa(week.Closed))
	}
	return cells
}

// localInstant is the canonical UTC text of a wall time in loc: what the ticket
// columns actually store for an event that happened at that local time.
func localInstant(loc *time.Location, year int, month time.Month, day, hour, minute int) string {
	return time.Date(year, month, day, hour, minute, 0, 0, loc).UTC().Format(domain.InstantLayout)
}

// TestNewReportsRepoRejectsNilHandle pins the fail-closed construction rule.
func TestNewReportsRepoRejectsNilHandle(t *testing.T) {
	repo, err := repository.NewReportsRepo(nil)
	if err == nil {
		t.Fatal("NewReportsRepo(nil) debía fallar (fail-closed)")
	}
	if repo != nil {
		t.Fatalf("NewReportsRepo(nil) devolvió un adaptador utilizable: %+v", repo)
	}
}

// TestOpenTicketsCountedByType pins the first aggregate of the dashboard: open
// tickets grouped by ticket type name, where "open" is the configuration-derived
// rule the board and the alerts already use — a state with at least one outgoing
// transition. A ticket whose state is terminal in its type's config is NOT open,
// whatever its closed_at says.
func TestReportsOpenTicketsCountedByType(t *testing.T) {
	handle := openDB(t)
	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	repo := newReportsOf(t, handle)

	seed := func(id string, typeID, state string) {
		seedReportTicket(t, handle, uuid(1), reportTicket{id: id, typeID: typeID, state: state})
	}
	seed(uuid(800), db.TicketTypeConsultaID, "nuevo")      // open: consulta declares nuevo → atendido
	seed(uuid(801), db.TicketTypeConsultaID, "atendido")   // open: atendido → resuelto
	seed(uuid(802), db.TicketTypeConsultaID, "resuelto")   // terminal: no outgoing transition
	seed(uuid(803), db.TicketTypeVentaID, "nuevo")         // open
	seed(uuid(804), db.TicketTypeVentaID, "contactado")    // open
	seed(uuid(805), db.TicketTypeVentaID, "presupuestado") // open

	groups, err := repo.CountOpenTicketsByType(context.Background())
	if err != nil {
		t.Fatalf("CountOpenTicketsByType() error inesperado: %v", err)
	}

	// Ordered by count descending, then label ascending, so the panel is stable
	// without sorting anything itself.
	want := []string{"venta=3", "consulta=2"}
	if got := groupPairs(groups); !reflect.DeepEqual(got, want) {
		t.Fatalf("abiertos por tipo = %v, se esperaba %v", got, want)
	}
}

// TestOverdueTicketsCountedByTypeAndArea pins the SLA aggregate of L55 decision 3:
// open tickets whose stored deadline is in the past, grouped by type and by area —
// BOTH tables out of ONE read (domain.OverdueTickets). A CLOSED ticket that still
// carries a past deadline is the case the rule exists for, and it must not be counted:
// the dashboard cannot report as overdue a conversation that ended.
//
// The fixture is shaped so the fold has to work: one type (consulta) sits in TWO areas,
// so its per-type number is a sum over two cross-tab rows and not a single row copied
// across — a fold that reported the row instead of adding it would answer consulta=1.
func TestReportsOverdueTicketsCountedByTypeAndArea(t *testing.T) {
	handle := openDB(t)
	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedReportArea(t, handle, uuid(90), "Soporte")
	repo := newReportsOf(t, handle)

	past := "2026-01-01T00:00:00.000Z"
	future := "2027-01-01T00:00:00.000Z"
	seed := func(row reportTicket) {
		seedReportTicket(t, handle, uuid(1), row)
	}

	// Overdue and open.
	seed(reportTicket{id: uuid(810), typeID: db.TicketTypeConsultaID, state: "nuevo", areaID: db.AreaVentasID, deadlineAt: past})
	seed(reportTicket{id: uuid(811), typeID: db.TicketTypeConsultaID, state: "nuevo", deadlineAt: past})
	seed(reportTicket{id: uuid(812), typeID: db.TicketTypeVentaID, state: "contactado", areaID: uuid(90), deadlineAt: past})

	// NOT counted: closed in its type's config while still carrying a past deadline.
	seed(reportTicket{id: uuid(813), typeID: db.TicketTypeConsultaID, state: "resuelto", areaID: db.AreaVentasID,
		deadlineAt: past, closedAt: "2026-01-02T00:00:00.000Z"})
	// NOT counted: still in time, and no deadline at all.
	seed(reportTicket{id: uuid(814), typeID: db.TicketTypeConsultaID, state: "nuevo", areaID: db.AreaVentasID, deadlineAt: future})
	seed(reportTicket{id: uuid(815), typeID: db.TicketTypeConsultaID, state: "nuevo", areaID: db.AreaVentasID})

	now := "2026-06-01T00:00:00.000Z"

	counts, err := repo.CountOverdueTickets(context.Background(), now)
	if err != nil {
		t.Fatalf("CountOverdueTickets() error inesperado: %v", err)
	}

	// Ordered by count descending, then label ascending: consulta holds two tickets and
	// venta one.
	if want := []string{"consulta=2", "venta=1"}; !reflect.DeepEqual(groupPairs(counts.ByType), want) {
		t.Fatalf("vencidos por tipo = %v, se esperaba %v", groupPairs(counts.ByType), want)
	}

	// The empty name is the "no area" bucket: the schema keeps area_id NULL for a
	// ticket in no queue, and dropping those rows would make the area total
	// disagree with the type total on the same screen. All three groups hold one
	// ticket, so the tie is broken by label ascending ("" first).
	if want := []string{"=1", "Soporte=1", "Ventas=1"}; !reflect.DeepEqual(groupPairs(counts.ByArea), want) {
		t.Fatalf("vencidos por área = %v, se esperaba %v", groupPairs(counts.ByArea), want)
	}

	// One read, two labels: the totals cannot disagree, because the same counted rows
	// fed both tables. It is asserted because it is the invariant the fold buys.
	if typeTotal, areaTotal := totalGroups(counts.ByType), totalGroups(counts.ByArea); typeTotal != areaTotal {
		t.Fatalf("las dos tablas de vencidos suman %d por tipo y %d por área", typeTotal, areaTotal)
	}
}

// totalGroups adds up one table, so a test can state that two groupings describe the
// same set of tickets.
func totalGroups(groups []domain.CountedGroup) int {
	total := 0
	for _, group := range groups {
		total += group.Count
	}
	return total
}

// TestReportsOverdueByAreaNeverFoldsAnUnnamedAreaIntoNoArea pins backlog row
// reports-empty-area-name-collides (review-30e591f742cb2204 R3-003): the EMPTY label is the
// «sin área» bucket and only it. The canonical schema's CHECK (length(name) BETWEEN 1 AND 50)
// rejects a blank area name, so the row is planted with the check disabled on one connection —
// the shape a restored dump or a legacy file could carry — and the read must still keep its
// identity: it neither merges with the no-area bucket nor disappears from the totals. The
// unnamed area is labelled «área sin nombre» (the same idiom the loyalty report uses for an
// unnamed client) and the folded tables keep adding up to the same set.
func TestReportsOverdueByAreaNeverFoldsAnUnnamedAreaIntoNoArea(t *testing.T) {
	handle := openDB(t)
	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedReportArea(t, handle, uuid(90), "Soporte")
	repo := newReportsOf(t, handle)

	ctx := context.Background()
	unnamedArea := uuid(91)
	conn, err := handle.Conn(ctx)
	if err != nil {
		t.Fatalf("tomar una conexión para sembrar el área sin nombre: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA ignore_check_constraints = ON`); err != nil {
		t.Fatalf("desactivar el CHECK para sembrar la fila: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO areas (id, name) VALUES (?, ?)`, unnamedArea, ""); err != nil {
		t.Fatalf("sembrar el área sin nombre: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA ignore_check_constraints = OFF`); err != nil {
		t.Fatalf("restaurar el CHECK tras sembrar: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("devolver la conexión al pool: %v", err)
	}
	if got := queryScalar(t, handle, `SELECT COUNT(*) FROM areas WHERE id = ? AND name = ''`, unnamedArea); got != "1" {
		t.Fatalf("el área sin nombre no quedó sembrada (count=%s)", got)
	}

	past := "2026-01-01T00:00:00.000Z"
	seed := func(id, areaID string) {
		seedReportTicket(t, handle, uuid(1), reportTicket{
			id: id, typeID: db.TicketTypeConsultaID, state: "nuevo", areaID: areaID, deadlineAt: past,
		})
	}
	for i := 0; i < 3; i++ {
		seed(uuid(840+i), uuid(90)) // Soporte
	}
	for i := 0; i < 2; i++ {
		seed(uuid(850+i), unnamedArea) // área con nombre vacío
	}
	seed(uuid(860), "") // sin área (area_id NULL)

	counts, err := repo.CountOverdueTickets(ctx, "2026-06-01T00:00:00.000Z")
	if err != nil {
		t.Fatalf("CountOverdueTickets() error inesperado: %v", err)
	}

	if want := []string{"consulta=6"}; !reflect.DeepEqual(groupPairs(counts.ByType), want) {
		t.Fatalf("vencidos por tipo = %v, se esperaba %v", groupPairs(counts.ByType), want)
	}
	// El área sin nombre es su propio bucket y NO se funde con «sin área»: si se fundiera,
	// quedaría un único bucket '' con 3 y la etiqueta vacía dejaría de ser exclusiva del caso sin área.
	if want := []string{"Soporte=3", "área sin nombre=2", "=1"}; !reflect.DeepEqual(groupPairs(counts.ByArea), want) {
		t.Fatalf("vencidos por área = %v, se esperaba %v", groupPairs(counts.ByArea), want)
	}
	if typeTotal, areaTotal := totalGroups(counts.ByType), totalGroups(counts.ByArea); typeTotal != areaTotal || areaTotal != 6 {
		t.Fatalf("las dos tablas suman %d por tipo y %d por área, se esperaban 6 en ambas", typeTotal, areaTotal)
	}
}

// TestWeeklyActivityCutsTheWeekInTheBusinessTimezone is the contract of this
// slice. The instants are stored in UTC, but the business lives in another zone:
// a ticket created Sunday 22:00 in Buenos Aires is Monday 01:00 UTC, so bucketing
// in UTC would count it in the FOLLOWING ISO week and the trend would lie about the
// week the business actually had.
func TestReportsWeeklyActivityCutsTheWeekInTheBusinessTimezone(t *testing.T) {
	handle := openDB(t)
	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	repo := newReportsOf(t, handle)

	loc, err := time.LoadLocation(businessZone)
	if err != nil {
		t.Fatalf("cargar la zona %s: %v", businessZone, err)
	}

	// The window: three ISO weeks, opened by the local Monday of 2026-03-02.
	from := time.Date(2026, time.March, 2, 0, 0, 0, 0, loc)
	query := domain.WeeklyActivityQuery{From: from, Weeks: 3, Location: loc}

	t.Run("el domingo 22:00 local no cae en la semana que dice UTC", func(t *testing.T) {
		sunday := time.Date(2026, time.March, 8, 22, 0, 0, 0, loc)
		if got, want := sunday.UTC().Format(domain.InstantLayout), "2026-03-09T01:00:00.000Z"; got != want {
			t.Fatalf("el domingo 22:00 local se guarda como %q, se esperaba %q", got, want)
		}
		// The helper both the adapter and the use case bucket with.
		if got := domain.WeekStart(sunday, loc); !got.Equal(from) {
			t.Fatalf("WeekStart(domingo 22:00 local) = %v, se esperaba el lunes %v", got, from)
		}
	})

	seed := func(id, typeID, state, createdAt, closedAt string) {
		seedReportTicket(t, handle, uuid(1), reportTicket{
			id: id, typeID: typeID, state: state, createdAt: createdAt, closedAt: closedAt,
		})
	}

	// Created in the local week of 2026-03-02 (Sunday 22:00 local).
	seed(uuid(820), db.TicketTypeConsultaID, "nuevo", localInstant(loc, 2026, time.March, 8, 22, 0), "")
	// Created EXACTLY on the boundary that opens the following week (local Monday 00:00):
	// the window's weeks are half-open — [monday, next monday) — so this ticket belongs to
	// 2026-03-09 and not to the week that closes on it.
	seed(uuid(826), db.TicketTypeConsultaID, "nuevo", localInstant(loc, 2026, time.March, 9, 0, 0), "")
	// Created in the local week of 2026-03-09 (Monday 00:30 local), the week UTC
	// would have given the ticket above.
	seed(uuid(821), db.TicketTypeConsultaID, "nuevo", localInstant(loc, 2026, time.March, 9, 0, 30), "")
	// Outside the window on both sides: an older ticket and a later one.
	seed(uuid(822), db.TicketTypeConsultaID, "nuevo", localInstant(loc, 2026, time.February, 20, 10, 0), "")
	seed(uuid(823), db.TicketTypeConsultaID, "nuevo", localInstant(loc, 2026, time.April, 1, 10, 0), "")
	// Closed in the local week of 2026-03-02 (Sunday 22:00 local, again the UTC
	// boundary) and in the local week of 2026-03-16.
	seed(uuid(824), db.TicketTypeConsultaID, "resuelto", localInstant(loc, 2026, time.February, 25, 9, 0),
		localInstant(loc, 2026, time.March, 8, 22, 0))
	seed(uuid(825), db.TicketTypeConsultaID, "resuelto", localInstant(loc, 2026, time.February, 25, 9, 0),
		localInstant(loc, 2026, time.March, 16, 1, 0))

	weeks, err := repo.WeeklyTicketActivity(context.Background(), query)
	if err != nil {
		t.Fatalf("WeeklyTicketActivity() error inesperado: %v", err)
	}

	// Only the weeks that hold a ticket are reported: the use case fills the empty
	// ones, because it is the layer that knows how many weeks the chart draws.
	// The boundary ticket of 2026-03-09 00:00 local is in the second week, not in the first.
	want := []string{"2026-03-02 1/1", "2026-03-09 2/0", "2026-03-16 0/1"}
	if got := weekCells(weeks); !reflect.DeepEqual(got, want) {
		t.Fatalf("tendencia semanal = %v, se esperaba %v", got, want)
	}
}

// TestWeeklyActivitySkipsANonCanonicalInstant pins what the trend does with a row that no
// writer of the product produced: the columns hold the canonical instant text (the schema
// DEFAULT and domain.NormalizeInstant), and the adapter places a row by comparing that
// text against the window's bounds. A row whose text is not in the canonical shape cannot
// be placed by that comparison, so it is SKIPPED — not counted in any week, and not an
// error for the screen.
//
// The trade is deliberate and therefore pinned: the strict parse this replaced failed
// CLOSED, so one hand-written row (a direct SQL write, a restored dump) took the whole
// dashboard down. The trend now reports the rows it can place and leaves the others out;
// the count of skipped rows is not reported, which is the price of not failing.
//
// The fixture asserts first that the rows really do reach the adapter — they sort INSIDE
// the window the statement bounds — because a row the range scan filtered out would prove
// nothing about the skip.
func TestReportsWeeklyActivitySkipsANonCanonicalInstant(t *testing.T) {
	handle := openDB(t)
	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	repo := newReportsOf(t, handle)

	loc, err := time.LoadLocation(businessZone)
	if err != nil {
		t.Fatalf("cargar la zona %s: %v", businessZone, err)
	}

	from := time.Date(2026, time.March, 2, 0, 0, 0, 0, loc)
	query := domain.WeeklyActivityQuery{From: from, Weeks: 3, Location: loc}

	// The window as the statement bounds it, in the stored shape.
	opening := from.UTC().Format(domain.InstantLayout)
	closing := from.AddDate(0, 0, 7*query.Weeks).UTC().Format(domain.InstantLayout)

	// Three spellings of a moment inside the window that are NOT the stored shape: an
	// offset instead of UTC, no fractional part at all, and a space where the 'T'
	// separator belongs.
	nonCanonical := map[string]string{
		"con desfase horario":   "2026-03-08T22:00:00-03:00",
		"sin fracción":          "2026-03-20T10:00:00Z",
		"con espacio separador": "2026-03-12 09:00:00.000Z",
	}
	for name, stored := range nonCanonical {
		if stored < opening || stored >= closing {
			t.Fatalf("%s = %q queda fuera de la ventana %s..%s: la prueba no ejercitaría el descarte",
				name, stored, opening, closing)
		}
	}

	seed := func(id, createdAt, closedAt string) {
		seedReportTicket(t, handle, uuid(1), reportTicket{
			id: id, typeID: db.TicketTypeConsultaID, state: "nuevo", createdAt: createdAt, closedAt: closedAt,
		})
	}

	// The rows the trend must report: three tickets created in the local week of 2026-03-02,
	// one of them carrying a canonical closing instant in the week of 2026-03-09.
	seed(uuid(830), localInstant(loc, 2026, time.March, 2, 10, 0), "")
	seed(uuid(831), localInstant(loc, 2026, time.March, 2, 11, 0), localInstant(loc, 2026, time.March, 10, 9, 0))
	// The rows it must not report: one per non-canonical spelling of created_at …
	seed(uuid(832), "2026-03-08T22:00:00-03:00", "")
	seed(uuid(833), "2026-03-20T10:00:00Z", "")
	seed(uuid(834), "2026-03-12 09:00:00.000Z", "")
	// … and one whose unplaceable column is closed_at, over a canonical created_at (so it
	// counts as created and not as closed).
	seed(uuid(835), localInstant(loc, 2026, time.March, 2, 12, 0), "2026-03-12 09:00:00")

	weeks, err := repo.WeeklyTicketActivity(context.Background(), query)
	if err != nil {
		t.Fatalf("WeeklyTicketActivity() con un instante no canónico devolvió error: %v", err)
	}

	// Exactly the placeable rows, in their weeks: the three canonical creations in the first
	// week, the one canonical closure in the second, and nothing at all from the four
	// unplaceable instants — no extra week, no count borrowed by a neighbour.
	want := []string{"2026-03-02 3/0", "2026-03-09 0/1"}
	if got := weekCells(weeks); !reflect.DeepEqual(got, want) {
		t.Fatalf("tendencia semanal = %v, se esperaba %v", got, want)
	}
}

// TestWeeklyActivityClosedSeriesCountsTerminalTicketsWithoutClosedAt pins backlog row
// closed-series-ignores-null-closed-at (T8 S1): the closed series read `tickets.closed_at` alone, so a
// ticket that IS terminal by configuration but carries no stamp — the F1 rows migration 5 converted,
// or anything closed outside the transition that stamps it — was absent from the trend while the
// state counts already reported it as not open. A week could show fewer closed tickets than the
// state counts imply.
//
// The adapter now derives the missing instant from the ticket's own history: the last 'transicion'
// event, which is the moment it entered the state it sits in. The stamp still wins when it exists,
// an open ticket's transition is never read as a closure, and a terminal row with no history at all
// has no instant to attribute and is skipped (documented, never guessed).
func TestWeeklyActivityClosedSeriesCountsTerminalTicketsWithoutClosedAt(t *testing.T) {
	ctx := context.Background()
	loc, err := time.LoadLocation(businessZone)
	if err != nil {
		t.Fatalf("cargar la zona %s: %v", businessZone, err)
	}
	from := time.Date(2026, time.March, 2, 0, 0, 0, 0, loc)
	query := domain.WeeklyActivityQuery{From: from, Weeks: 3, Location: loc}

	t.Run("la fila terminal sin sello aparece con el instante de su última transición", func(t *testing.T) {
		handle := openDB(t)
		seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
		repo := newReportsOf(t, handle)

		// Terminal en su config, SIN closed_at; su historial guarda el instante en que entró al estado final.
		seedReportTicket(t, handle, uuid(1), reportTicket{
			id: uuid(870), typeID: db.TicketTypeConsultaID, state: "resuelto",
			createdAt: localInstant(loc, 2026, time.February, 25, 9, 0),
		})
		seedReportEvent(t, handle, uuid(870), dto.TicketEventKindTransition, `{"from":"atendido","to":"resuelto"}`,
			localInstant(loc, 2026, time.March, 4, 12, 0))
		// Terminal CON sello: el sello sigue ganando sobre cualquier evento.
		seedReportTicket(t, handle, uuid(1), reportTicket{
			id: uuid(871), typeID: db.TicketTypeConsultaID, state: "resuelto",
			createdAt: localInstant(loc, 2026, time.February, 25, 9, 0),
			closedAt:  localInstant(loc, 2026, time.March, 10, 9, 0),
		})
		// Abierto con una transición dentro de la ventana: NO es un cierre.
		seedReportTicket(t, handle, uuid(1), reportTicket{
			id: uuid(872), typeID: db.TicketTypeConsultaID, state: "nuevo",
			createdAt: localInstant(loc, 2026, time.March, 2, 10, 0),
		})
		seedReportEvent(t, handle, uuid(872), dto.TicketEventKindTransition, `{"from":"nuevo","to":"atendido"}`,
			localInstant(loc, 2026, time.March, 3, 10, 0))
		// Terminal sin sello y sin historial: no hay instante que atribuir y no se inventa.
		seedReportTicket(t, handle, uuid(1), reportTicket{
			id: uuid(873), typeID: db.TicketTypeConsultaID, state: "resuelto",
			createdAt: localInstant(loc, 2026, time.March, 2, 11, 0),
		})
		// Terminal sin sello cuyo último evento cae FUERA de la ventana.
		seedReportTicket(t, handle, uuid(1), reportTicket{
			id: uuid(874), typeID: db.TicketTypeConsultaID, state: "resuelto",
			createdAt: localInstant(loc, 2026, time.February, 1, 9, 0),
		})
		seedReportEvent(t, handle, uuid(874), dto.TicketEventKindTransition, `{"from":"atendido","to":"resuelto"}`,
			localInstant(loc, 2026, time.February, 10, 9, 0))

		weeks, err := repo.WeeklyTicketActivity(ctx, query)
		if err != nil {
			t.Fatalf("WeeklyTicketActivity() error inesperado: %v", err)
		}
		// Semana del 2026-03-02: creados 872 y 873 (2), cerrado 870 (1).
		// Semana del 2026-03-09: cerrado 871 por su sello (1).
		want := []string{"2026-03-02 2/1", "2026-03-09 0/1"}
		if got := weekCells(weeks); !reflect.DeepEqual(got, want) {
			t.Fatalf("tendencia semanal = %v, se esperaba %v", got, want)
		}
	})

	t.Run("la serie de cerrados suma lo mismo que los conteos de estado", func(t *testing.T) {
		handle := openDB(t)
		seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
		repo := newReportsOf(t, handle)

		// Cinco tickets: dos cerrados con sello, dos cerrados sin sello con su transición en la
		// ventana y uno abierto. La serie de cerrados debe sumar los cuatro cerrados, que es
		// exactamente lo que los conteos de estado reportan como no abiertos.
		for i, row := range []reportTicket{
			{id: uuid(880), state: "resuelto", closedAt: localInstant(loc, 2026, time.March, 3, 9, 0)},
			{id: uuid(881), state: "resuelto", closedAt: localInstant(loc, 2026, time.March, 4, 9, 0)},
			{id: uuid(882), state: "resuelto"},
			{id: uuid(883), state: "resuelto"},
			{id: uuid(884), state: "nuevo"},
		} {
			row.typeID = db.TicketTypeConsultaID
			row.createdAt = localInstant(loc, 2026, time.March, 2, 10+i, 0)
			seedReportTicket(t, handle, uuid(1), row)
		}
		for i, id := range []string{uuid(882), uuid(883)} {
			seedReportEvent(t, handle, id, dto.TicketEventKindTransition, `{"from":"atendido","to":"resuelto"}`,
				localInstant(loc, 2026, time.March, 5+i, 9, 0))
		}

		weeks, err := repo.WeeklyTicketActivity(ctx, query)
		if err != nil {
			t.Fatalf("WeeklyTicketActivity() error inesperado: %v", err)
		}
		closed := 0
		for _, week := range weeks {
			closed += week.Closed
		}

		openGroups, err := repo.CountOpenTicketsByType(ctx)
		if err != nil {
			t.Fatalf("CountOpenTicketsByType() error inesperado: %v", err)
		}
		open := totalGroups(openGroups)
		const seeded = 5
		if open != 1 {
			t.Fatalf("tickets abiertos = %d, se esperaba 1 (el estado 'nuevo')", open)
		}
		if closed != seeded-open {
			t.Fatalf("la serie de cerrados suma %d; los conteos de estado implican %d cerrados (%d sembrados - %d abiertos)",
				closed, seeded-open, seeded, open)
		}
	})
}

// TestWeeklyActivityIsEmptyWithoutTickets pins the empty answer: no ticket in the
// window is an empty result, never an error and never invented zero weeks.
func TestReportsWeeklyActivityIsEmptyWithoutTickets(t *testing.T) {
	handle := openDB(t)
	repo := newReportsOf(t, handle)
	loc, err := time.LoadLocation(businessZone)
	if err != nil {
		t.Fatalf("cargar la zona %s: %v", businessZone, err)
	}

	weeks, err := repo.WeeklyTicketActivity(context.Background(), domain.WeeklyActivityQuery{
		From: time.Date(2026, time.March, 2, 0, 0, 0, 0, loc), Weeks: 4, Location: loc,
	})
	if err != nil {
		t.Fatalf("WeeklyTicketActivity() sin tickets error inesperado: %v", err)
	}
	if len(weeks) != 0 {
		t.Fatalf("tendencia sin tickets = %v, se esperaba vacía", weekCells(weeks))
	}

	open, err := repo.CountOpenTicketsByType(context.Background())
	if err != nil {
		t.Fatalf("CountOpenTicketsByType() sin tickets error inesperado: %v", err)
	}
	if len(open) != 0 {
		t.Fatalf("abiertos sin tickets = %v, se esperaba vacío", groupPairs(open))
	}

	// The overdue read answers BOTH tables empty — and not nil, which is the same table
	// with a different amount of work for the screen.
	overdue, err := repo.CountOverdueTickets(context.Background(), "2026-06-01T00:00:00.000Z")
	if err != nil {
		t.Fatalf("CountOverdueTickets() sin tickets error inesperado: %v", err)
	}
	if overdue.ByType == nil || overdue.ByArea == nil {
		t.Fatalf("vencidos sin tickets = %#v, se esperaban dos tablas vacías y no nulas", overdue)
	}
	if len(overdue.ByType) != 0 || len(overdue.ByArea) != 0 {
		t.Fatalf("vencidos sin tickets = %v / %v, se esperaba vacío",
			groupPairs(overdue.ByType), groupPairs(overdue.ByArea))
	}
}

// TestWeeklyActivityRejectsAnInvalidWindow pins the fail-closed bounds of the
// query: the adapter never guesses the zone, never widens a window that does not
// start on a local Monday, and never allocates an unbounded number of weeks.
func TestReportsWeeklyActivityRejectsAnInvalidWindow(t *testing.T) {
	handle := openDB(t)
	repo := newReportsOf(t, handle)
	loc, err := time.LoadLocation(businessZone)
	if err != nil {
		t.Fatalf("cargar la zona %s: %v", businessZone, err)
	}
	monday := time.Date(2026, time.March, 2, 0, 0, 0, 0, loc)

	cases := map[string]domain.WeeklyActivityQuery{
		"sin zona":           {From: monday, Weeks: 3, Location: nil},
		"desde un miércoles": {From: monday.AddDate(0, 0, 2), Weeks: 3, Location: loc},
		"cero semanas":       {From: monday, Weeks: 0, Location: loc},
		"semanas negativas":  {From: monday, Weeks: -4, Location: loc},
		"semanas sin techo":  {From: monday, Weeks: 521, Location: loc},
	}
	for name, query := range cases {
		t.Run(name, func(t *testing.T) {
			if weeks, err := repo.WeeklyTicketActivity(context.Background(), query); err == nil {
				t.Fatalf("WeeklyTicketActivity(%+v) = %v, se esperaba un rechazo", query, weekCells(weeks))
			}
		})
	}
}

// TestOverdueTicketsRejectANonCanonicalInstant pins the fail-closed rule the stored
// columns rest on: the deadline comparison is lexicographic, so an instant in another
// spelling would silently compare as a different moment. The rejection happens before the
// statement runs, so neither table is answered.
func TestReportsOverdueTicketsRejectANonCanonicalInstant(t *testing.T) {
	handle := openDB(t)
	repo := newReportsOf(t, handle)

	for _, now := range []string{"", "2026-06-01", "2026-06-01T00:00:00-03:00", "2026-06-01 00:00:00"} {
		if counts, err := repo.CountOverdueTickets(context.Background(), now); err == nil {
			t.Fatalf("CountOverdueTickets(%q) = %v / %v, se esperaba un rechazo",
				now, groupPairs(counts.ByType), groupPairs(counts.ByArea))
		}
	}
}

// BenchmarkWeeklyTicketActivity measures the cost of the trend's bucketing
// strategy — a covering index range scan plus one instant comparison per row —
// at the product's declared ceiling (10k clients / 100k tickets,
// internal/db/volume_test.go).
//
// It is a benchmark and not a test on purpose: seeding the ceiling takes seconds,
// so `go test ./internal/repository/` never runs it. Measure it with
//
//	go test ./internal/repository/ -run XXX -bench BenchmarkWeeklyTicketActivity
func BenchmarkWeeklyTicketActivity(b *testing.B) {
	handle, err := db.Open(context.Background(), filepath.Join(b.TempDir(), "crm.db"))
	if err != nil {
		b.Fatalf("db.Open(): %v", err)
	}
	b.Cleanup(func() { _ = handle.Close() })

	if _, err := handle.Exec(
		`INSERT INTO clients (id, phone, display_name) VALUES (?, ?, ?)`,
		uuid(1), "+5491100000001", "Cliente de carga"); err != nil {
		b.Fatalf("sembrar el cliente: %v", err)
	}

	// 100k tickets spread over 26 weeks of created_at, one in three closed a day
	// after being created: the shape a year of a busy business has.
	const tickets = 100000
	loc, err := time.LoadLocation(businessZone)
	if err != nil {
		b.Fatalf("cargar la zona %s: %v", businessZone, err)
	}
	start := time.Date(2026, time.January, 5, 0, 0, 0, 0, loc) // a local Monday
	tx, err := handle.Begin()
	if err != nil {
		b.Fatalf("abrir la transacción de carga: %v", err)
	}
	statement, err := tx.Prepare(
		`INSERT INTO tickets (id, ticket_type_id, client_id, state, created_at, updated_at, closed_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("preparar la carga: %v", err)
	}
	for index := 0; index < tickets; index++ {
		created := start.Add(time.Duration(index) * 2 * time.Minute)
		state, closed := "nuevo", any(nil)
		if index%3 == 0 {
			state = "resuelto"
			closed = created.Add(24 * time.Hour).UTC().Format(domain.InstantLayout)
		}
		if _, err := statement.Exec(
			uuid(1000+index), db.TicketTypeConsultaID, uuid(1), state,
			created.UTC().Format(domain.InstantLayout), created.UTC().Format(domain.InstantLayout), closed,
		); err != nil {
			b.Fatalf("sembrar el ticket %d: %v", index, err)
		}
	}
	if err := statement.Close(); err != nil {
		b.Fatalf("cerrar la carga: %v", err)
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("confirmar la carga: %v", err)
	}

	repo, err := repository.NewReportsRepo(handle)
	if err != nil {
		b.Fatalf("NewReportsRepo(): %v", err)
	}
	query := domain.WeeklyActivityQuery{From: start, Weeks: 26, Location: loc}

	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		if _, err := repo.WeeklyTicketActivity(context.Background(), query); err != nil {
			b.Fatalf("WeeklyTicketActivity(): %v", err)
		}
	}
}
