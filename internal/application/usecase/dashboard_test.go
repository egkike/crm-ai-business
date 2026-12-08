package usecase_test

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application half of RF17's operational dashboard (F4 T8 S2): the use
// case the internal panel calls to draw the four tables and the weekly trend.
//
// The tests go through the use case over the doubles, so "a refused caller read nothing"
// is an observable fact (calls == 0) and not an inference, and the query the store
// received is read verbatim — including the zone and the Monday, which are the two halves
// of the trend's contract.
//
// What is pinned here is the use case's own contract, not the adapter's (S1 owns the SQL):
// who may read the dashboard, the window it asks for, that EVERY week of the window is
// drawn, that the two weekly series are reported as two independent reads instead of a
// balanced snapshot, that the week is cut in the business zone and not in UTC, and that a
// database failure is never dressed up as a business rejection.

const (
	dashboardOwnerID  = "00000000-0000-4000-8000-00000000d001"
	dashboardAdminID  = "00000000-0000-4000-8000-00000000d002"
	dashboardStaffID  = "00000000-0000-4000-8000-00000000d003"
	dashboardClientID = "00000000-0000-4000-8000-00000000d004"

	// dashboardZone is the business timezone the tests cut the week in. It is three hours
	// behind UTC, which is what makes a Sunday 22:00 local ticket land on the NEXT UTC day
	// — the whole reason the zone travels with the query.
	dashboardZone = "America/Argentina/Buenos_Aires"

	// dashboardNow is the instant the fixture's clock holds: a Thursday, so the local Monday
	// of its week is neither "today" nor "yesterday" and cannot be right by accident.
	dashboardNow = "2026-03-12T15:00:00.000Z"
)

// fakeDashboard is the domain.DashboardStore double: the four answers it was scripted with,
// the failures it can be scripted to return, and the reads it actually received.
type fakeDashboard struct {
	openByType    []domain.CountedGroup
	overdueByType []domain.CountedGroup
	overdueByArea []domain.CountedGroup
	activity      []domain.WeeklyActivity

	openErr        error
	overdueTypeErr error
	overdueAreaErr error
	activityErr    error

	calls   []string
	nows    []string
	queries []domain.WeeklyActivityQuery
}

func (f *fakeDashboard) CountOpenTicketsByType(context.Context) ([]domain.CountedGroup, error) {
	f.calls = append(f.calls, "abiertos por tipo")
	return f.openByType, f.openErr
}

func (f *fakeDashboard) CountOverdueTicketsByType(_ context.Context, now string) ([]domain.CountedGroup, error) {
	f.calls = append(f.calls, "vencidos por tipo")
	f.nows = append(f.nows, now)
	return f.overdueByType, f.overdueTypeErr
}

func (f *fakeDashboard) CountOverdueTicketsByArea(_ context.Context, now string) ([]domain.CountedGroup, error) {
	f.calls = append(f.calls, "vencidos por área")
	f.nows = append(f.nows, now)
	return f.overdueByArea, f.overdueAreaErr
}

func (f *fakeDashboard) WeeklyTicketActivity(_ context.Context, query domain.WeeklyActivityQuery) ([]domain.WeeklyActivity, error) {
	f.calls = append(f.calls, "tendencia semanal")
	f.queries = append(f.queries, query)
	return f.activity, f.activityErr
}

// fakeDashboardZone is the domain.BusinessTimezoneStore double: the stored name (or the
// failure of the read) and how many times the dashboard asked.
type fakeDashboardZone struct {
	name  string
	err   error
	calls int
}

func (f *fakeDashboardZone) LoadTimezone(context.Context) (string, error) {
	f.calls++
	return f.name, f.err
}

// SaveTimezone satisfies the port and refuses, because the dashboard is a read surface:
// nothing but a test wiring mistake could call it.
func (f *fakeDashboardZone) SaveTimezone(context.Context, string, string) error {
	return errors.New("el tablero no escribe la zona horaria del negocio")
}

// dashboardFixture is one dashboard use case wired over the doubles: the store, the stored
// business zone and the clock a test holds fixed.
type dashboardFixture struct {
	store *fakeDashboard
	zone  *fakeDashboardZone
	clock *fakeClock
	uc    *usecase.Dashboard
}

// newDashboardFixture wires the use case with a configured business zone and the clock
// pinned to instant.
func newDashboardFixture(t *testing.T, instant string) *dashboardFixture {
	t.Helper()
	fixture := &dashboardFixture{
		store: &fakeDashboard{},
		zone:  &fakeDashboardZone{name: dashboardZone},
		clock: newFakeClock(t, instant),
	}
	uc, err := usecase.NewDashboard(fixture.store, fixture.zone, usecase.WithClock(fixture.clock))
	if err != nil {
		t.Fatalf("NewDashboard() error inesperado: %v", err)
	}
	fixture.uc = uc
	return fixture
}

// businessLocation is the location of the configured business zone, which the assertions
// compare the request against.
func businessLocation(t *testing.T) *time.Location {
	t.Helper()
	location, err := time.LoadLocation(dashboardZone)
	if err != nil {
		t.Fatalf("cargar la zona %s: %v", dashboardZone, err)
	}
	return location
}

// weekCells renders the trend as one comparable cell per week, so an assertion about the
// window states the ORDER and the two series at once.
func weekCells(weeks []dto.DashboardWeek) []string {
	cells := make([]string, 0, len(weeks))
	for _, week := range weeks {
		cells = append(cells, week.WeekStart+" "+strconv.Itoa(week.Created)+"/"+strconv.Itoa(week.Closed))
	}
	return cells
}

// groupPairs renders a labelled table as one comparable cell per row.
func groupPairs(groups []dto.DashboardGroup) []string {
	cells := make([]string, 0, len(groups))
	for _, group := range groups {
		cells = append(cells, group.Label+"="+strconv.Itoa(group.Count))
	}
	return cells
}

// TestDashboardRefusesEveryRoleBelowOwnerAndAdmin pins the re-assertion of AGENTS.md
// boundary contract 1 (and the role matrix of odd/tasks/internal-panel.md L4, which gives staff
// no reporting surface at all, this screen included): staff, a client and an unresolved caller
// are refused with the role code, and neither the store NOR the business zone is read. The zone
// read is part of the pin because the refusal must precede every other side effect.
func TestDashboardRefusesEveryRoleBelowOwnerAndAdmin(t *testing.T) {
	callers := map[string]auth.Caller{
		"staff":      ticketCaller(dashboardStaffID, auth.RoleStaff),
		"client":     ticketCaller(dashboardClientID, auth.RoleClient),
		"unresolved": ticketCaller("", ""),
	}

	for name, caller := range callers {
		t.Run(name, func(t *testing.T) {
			fixture := newDashboardFixture(t, dashboardNow)

			_, err := fixture.uc.Execute(context.Background(), caller, dto.DashboardQuery{Weeks: 13})
			if err == nil {
				t.Fatalf("Execute() con un caller %s no falló", name)
			}
			var semantic *domain.SemanticError
			if !errors.As(err, &semantic) {
				t.Fatalf("Execute() error = %v, se esperaba un error semántico", err)
			}
			if semantic.Code() != usecase.CodeRoleNotAllowed {
				t.Fatalf("Execute() code = %v, se esperaba %v", semantic.Code(), usecase.CodeRoleNotAllowed)
			}
			if len(fixture.store.calls) != 0 {
				t.Fatalf("el tablero llegó al store %d vez/veces con un caller %s", len(fixture.store.calls), name)
			}
			if fixture.zone.calls != 0 {
				t.Fatalf("el tablero leyó la zona horaria %d vez/veces con un caller %s", fixture.zone.calls, name)
			}
		})
	}
}

// TestDashboardServesOwnerAndAdmin pins the two authorized roles and that the four tables
// reach the panel exactly as the store answered them — labels and counts together, order
// untouched (the port already orders them and the panel never sorts).
func TestDashboardServesOwnerAndAdmin(t *testing.T) {
	callers := map[string]auth.Caller{
		"owner": ticketCaller(dashboardOwnerID, auth.RoleOwner),
		"admin": ticketCaller(dashboardAdminID, auth.RoleAdmin),
	}

	for name, caller := range callers {
		t.Run(name, func(t *testing.T) {
			fixture := newDashboardFixture(t, dashboardNow)
			fixture.store.openByType = []domain.CountedGroup{{Name: "consulta", Count: 7}, {Name: "venta", Count: 2}}
			fixture.store.overdueByType = []domain.CountedGroup{{Name: "consulta", Count: 3}}
			// The empty name is the "no area" bucket the port documents: it crosses this
			// layer untouched, because "sin área" is a label the screen writes.
			fixture.store.overdueByArea = []domain.CountedGroup{{Name: "Ventas", Count: 2}, {Name: "", Count: 1}}
			fixture.store.activity = []domain.WeeklyActivity{{WeekStart: "2026-03-09", Created: 4, Closed: 2}}

			report, err := fixture.uc.Execute(context.Background(), caller, dto.DashboardQuery{Weeks: 2})
			if err != nil {
				t.Fatalf("Execute() error = %v, se esperaba un tablero", err)
			}

			if got, want := groupPairs(report.OpenByType), []string{"consulta=7", "venta=2"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("abiertos por tipo = %v, se esperaba %v", got, want)
			}
			if got, want := groupPairs(report.OverdueByType), []string{"consulta=3"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("vencidos por tipo = %v, se esperaba %v", got, want)
			}
			if got, want := groupPairs(report.OverdueByArea), []string{"Ventas=2", "=1"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("vencidos por área = %v, se esperaba %v", got, want)
			}
			if got, want := report.GeneratedAt, dashboardNow; got != want {
				t.Fatalf("GeneratedAt = %q, se esperaba %q", got, want)
			}
			if got, want := report.TimeZone, dashboardZone; got != want {
				t.Fatalf("TimeZone = %q, se esperaba %q", got, want)
			}
		})
	}
}

// TestDashboardAsksForTheWindowOpenedByTheLocalMondayOfNow pins the query: the window opens
// at the Monday of the week of the instant the clock answered, spans exactly the requested
// weeks, and carries the loaded business zone. The clock is read ONCE for the whole screen
// (the application layer's one-read rule of clock.go), so the overdue comparison and the
// trend cannot disagree about "now".
func TestDashboardAsksForTheWindowClosedByTheLocalMondayOfNow(t *testing.T) {
	fixture := newDashboardFixture(t, dashboardNow)

	report, err := fixture.uc.Execute(context.Background(), ticketCaller(dashboardOwnerID, auth.RoleOwner),
		dto.DashboardQuery{Weeks: 4})
	if err != nil {
		t.Fatalf("Execute() error = %v, se esperaba un tablero", err)
	}

	if len(fixture.store.queries) != 1 {
		t.Fatalf("el store recibió %d consulta(s) de la tendencia, se esperaba 1", len(fixture.store.queries))
	}
	query := fixture.store.queries[0]
	location := businessLocation(t)
	// 2026-03-12T15:00Z is Thursday 12:00 in the business zone, whose ISO week is opened by
	// Monday 2026-03-09 — and that is the LAST week of the window, so a 4-week trend opens
	// three weeks earlier. A trend is a record of what happened, not a chart of the future.
	wantFrom := time.Date(2026, time.February, 16, 0, 0, 0, 0, location)
	if !query.From.Equal(wantFrom) {
		t.Fatalf("la ventana empieza en %v, se esperaba el lunes local %v",
			query.From.In(location), wantFrom.In(location))
	}
	if got, want := query.Weeks, 4; got != want {
		t.Fatalf("la ventana pide %d semanas, se esperaba %d", got, want)
	}
	if got, want := query.Location.String(), dashboardZone; got != want {
		t.Fatalf("la zona de la ventana = %q, se esperaba %q", got, want)
	}

	if got, want := len(report.Weekly), 4; got != want {
		t.Fatalf("el tablero dibuja %d semana(s), se esperaban %d", got, want)
	}
	if got, want := report.Weekly[0].WeekStart, "2026-02-16"; got != want {
		t.Fatalf("la primera semana dibujada es %q, se esperaba %q", got, want)
	}
	if got, want := report.Weekly[len(report.Weekly)-1].WeekStart, "2026-03-09"; got != want {
		t.Fatalf("la última semana dibujada es %q, se esperaba la semana de now %q", got, want)
	}

	if fixture.clock.reads != 1 {
		t.Fatalf("el caso de uso leyó el reloj %d vez/veces, se esperaba 1", fixture.clock.reads)
	}
	for _, now := range fixture.store.nows {
		if now != dashboardNow {
			t.Fatalf("el corte de vencidos = %q, se esperaba el instante canónico %q", now, dashboardNow)
		}
	}
}

// TestDashboardCutsTheWeekInTheLoadedBusinessZoneNotUTC is the timezone pin, and it is
// built so UTC and the business zone disagree: the instant is Sunday 22:00 in Buenos Aires
// and already Monday 01:00 UTC, so a use case that cut the week in UTC would open the
// window on 2026-03-09 instead of the local Monday 2026-03-02. The activity the store
// answers for the LOCAL week must therefore be drawn in the local week's row.
func TestDashboardCutsTheWeekInTheLoadedBusinessZoneNotUTC(t *testing.T) {
	fixture := newDashboardFixture(t, "2026-03-09T01:00:00.000Z")
	fixture.store.activity = []domain.WeeklyActivity{{WeekStart: "2026-03-02", Created: 3, Closed: 1}}

	report, err := fixture.uc.Execute(context.Background(), ticketCaller(dashboardOwnerID, auth.RoleOwner),
		dto.DashboardQuery{Weeks: 2})
	if err != nil {
		t.Fatalf("Execute() error = %v, se esperaba un tablero", err)
	}

	location := businessLocation(t)
	// The window closes in the week `now` falls in — the local Monday 2026-03-02 — so a
	// 2-week trend opens one week earlier, on 2026-02-23. Cutting in UTC would put the last
	// week on 2026-03-09 instead.
	localMonday := time.Date(2026, time.February, 23, 0, 0, 0, 0, location)
	utcMonday := time.Date(2026, time.March, 9, 0, 0, 0, 0, time.UTC)

	query := fixture.store.queries[0]
	if !query.From.Equal(localMonday) {
		t.Fatalf("la ventana empieza en %v, se esperaba el lunes local %v",
			query.From.In(location), localMonday.In(location))
	}
	if query.From.Equal(utcMonday) {
		t.Fatalf("la ventana empieza en %v: la semana se cortó en UTC", utcMonday)
	}
	if got, want := query.Location.String(), dashboardZone; got != want {
		t.Fatalf("la zona de la ventana = %q, se esperaba la cargada %q", got, want)
	}

	if got, want := weekCells(report.Weekly), []string{"2026-02-23 0/0", "2026-03-02 3/1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tendencia = %v, se esperaba %v", got, want)
	}
}

// TestDashboardDrawsEveryWeekOfTheWindowWithZeroesInOrder pins the gap filling: the port
// answers only the weeks that HOLD a ticket, and a chart that skipped an empty week would
// join two distant weeks into one bar and lie about the trend. Every week of the window is
// drawn, in ascending order, with zeroes where nothing happened.
func TestDashboardDrawsEveryWeekOfTheWindowWithZeroesInOrder(t *testing.T) {
	fixture := newDashboardFixture(t, dashboardNow)
	// The window of a 3-week read closes at 2026-03-09 (the week of `now`), so it spans
	// 2026-02-23..2026-03-09; the store only answered the middle week, which is what the port
	// does with an empty first and last week.
	fixture.store.activity = []domain.WeeklyActivity{{WeekStart: "2026-03-02", Created: 4, Closed: 2}}

	report, err := fixture.uc.Execute(context.Background(), ticketCaller(dashboardOwnerID, auth.RoleOwner),
		dto.DashboardQuery{Weeks: 3})
	if err != nil {
		t.Fatalf("Execute() error = %v, se esperaba un tablero", err)
	}

	want := []string{
		"2026-02-23 0/0",
		"2026-03-02 4/2",
		"2026-03-09 0/0",
	}
	if got := weekCells(report.Weekly); !reflect.DeepEqual(got, want) {
		t.Fatalf("tendencia = %v, se esperaba %v", got, want)
	}
}

// TestDashboardOnAnEmptyBusinessDrawsTheWholeWindowOfZeroes pins the empty database: the
// four aggregates answer empty slices (never nil-with-an-error, never a missing week), so
// the screen renders its headings with an empty table and a flat trend of the requested
// length instead of a broken page.
func TestDashboardOnAnEmptyBusinessDrawsTheWholeWindowOfZeroes(t *testing.T) {
	fixture := newDashboardFixture(t, dashboardNow)

	report, err := fixture.uc.Execute(context.Background(), ticketCaller(dashboardOwnerID, auth.RoleOwner),
		dto.DashboardQuery{Weeks: 2})
	if err != nil {
		t.Fatalf("Execute() error = %v, se esperaba un tablero vacío", err)
	}

	if len(report.OpenByType) != 0 || len(report.OverdueByType) != 0 || len(report.OverdueByArea) != 0 {
		t.Fatalf("un negocio vacío trajo conteos: %v / %v / %v",
			groupPairs(report.OpenByType), groupPairs(report.OverdueByType), groupPairs(report.OverdueByArea))
	}
	if got, want := weekCells(report.Weekly), []string{"2026-03-02 0/0", "2026-03-09 0/0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tendencia de un negocio vacío = %v, se esperaba %v", got, want)
	}
}

// TestDashboardReportsTwoIndependentReadsInsteadOfAnAtomicSnapshot pins the disposition of
// the accepted advisory reports-snapshot-not-atomic (odd/tasks/backlog.md, R3-002): the
// created and closed series come from two separate scans with no shared transaction, so a
// ticket written between them appears in one series and not the other. The dashboard
// reports the reads it made and never balances them — a week with more closed than created
// tickets is rendered exactly like that, and the four questions reach the store as four
// independent reads.
func TestDashboardReportsTwoIndependentReadsInsteadOfAnAtomicSnapshot(t *testing.T) {
	fixture := newDashboardFixture(t, dashboardNow)
	// A ticket written between the two scans: the week reports five closed and two created.
	fixture.store.activity = []domain.WeeklyActivity{{WeekStart: "2026-03-09", Created: 2, Closed: 5}}

	report, err := fixture.uc.Execute(context.Background(), ticketCaller(dashboardOwnerID, auth.RoleOwner),
		dto.DashboardQuery{Weeks: 1})
	if err != nil {
		t.Fatalf("Execute() error = %v, se esperaba un tablero", err)
	}

	if got, want := weekCells(report.Weekly), []string{"2026-03-09 2/5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tendencia = %v, se esperaba %v (el tablero no equilibra las dos lecturas)", got, want)
	}

	// Four independent questions, one per aggregate: no shared read, no snapshot.
	asked := append([]string(nil), fixture.store.calls...)
	if len(asked) != 4 {
		t.Fatalf("el store recibió %d lectura(s) (%v), se esperaban las 4 independientes", len(asked), asked)
	}
	for _, question := range []string{"abiertos por tipo", "vencidos por tipo", "vencidos por área", "tendencia semanal"} {
		found := false
		for _, call := range asked {
			if call == question {
				found = true
			}
		}
		if !found {
			t.Fatalf("el store no recibió la lectura %q (recibió %v)", question, asked)
		}
	}
	// The two overdue reads share ONE instant: the screen compares both against the same
	// moment even though they are two reads of a moving table.
	if len(fixture.store.nows) != 2 || fixture.store.nows[0] != fixture.store.nows[1] {
		t.Fatalf("los vencidos compararon contra instantes distintos: %v", fixture.store.nows)
	}
}

// TestDashboardRefusesAnUnusableBusinessZone pins the fail-closed configuration of the
// trend: a business that never configured a zone, or whose stored name this binary cannot
// load, has no week to cut, so the read is refused with one Spanish sentence that names the
// remedy — and NOTHING is read from the store. Assuming UTC here would move every week of
// the chart (the same reasoning domain.WeeklyActivityQuery documents).
func TestDashboardRefusesAnUnusableBusinessZone(t *testing.T) {
	// A FAILED read of the profile is a different fact (an infrastructure failure, pinned in
	// its own test below), so the table holds only the two configuration states.
	zones := map[string]*fakeDashboardZone{
		"sin configurar":  {name: ""},
		"en blanco":       {name: "  \n "},
		"nombre ilegible": {name: "Marte/Olympus_Mons"},
	}

	for name, zone := range zones {
		t.Run(name, func(t *testing.T) {
			fixture := newDashboardFixture(t, dashboardNow)
			fixture.zone = zone
			uc, err := usecase.NewDashboard(fixture.store, fixture.zone, usecase.WithClock(fixture.clock))
			if err != nil {
				t.Fatalf("NewDashboard() error inesperado: %v", err)
			}

			_, err = uc.Execute(context.Background(), ticketCaller(dashboardOwnerID, auth.RoleOwner),
				dto.DashboardQuery{Weeks: 13})
			if err == nil {
				t.Fatalf("Execute() con la zona %s no falló", name)
			}
			var semantic *domain.SemanticError
			if !errors.As(err, &semantic) {
				t.Fatalf("Execute() error = %v, se esperaba un error semántico", err)
			}
			if semantic.Code() != usecase.CodeDashboardTimezoneNotConfigured {
				t.Fatalf("Execute() code = %v, se esperaba %v", semantic.Code(), usecase.CodeDashboardTimezoneNotConfigured)
			}
			if strings.TrimSpace(semantic.Message()) == "" {
				t.Fatalf("el rechazo de %s no trae frase para el operador", name)
			}
			if len(fixture.store.calls) != 0 {
				t.Fatalf("el tablero llegó al store %d vez/veces sin zona horaria", len(fixture.store.calls))
			}
		})
	}
}

// TestDashboardRejectsAWindowOutsideTheDeclaredBound pins the query's fail-closed bounds: a
// screen asks for a number of weeks between 1 and domain.MaxReportWeeks, and an arithmetic
// slip that asked for zero or for a decade and a half is refused before any read instead of
// being silently widened.
func TestDashboardRejectsAWindowOutsideTheDeclaredBound(t *testing.T) {
	queries := map[string]dto.DashboardQuery{
		"cero semanas":           {Weeks: 0},
		"negativo":               {Weeks: -3},
		"más que el techo":       {Weeks: domain.MaxReportWeeks + 1},
		"mucho más que el techo": {Weeks: 100000},
	}

	for name, query := range queries {
		t.Run(name, func(t *testing.T) {
			fixture := newDashboardFixture(t, dashboardNow)

			_, err := fixture.uc.Execute(context.Background(), ticketCaller(dashboardOwnerID, auth.RoleOwner), query)
			if err == nil {
				t.Fatalf("Execute() aceptó una ventana de %s", name)
			}
			var semantic *domain.SemanticError
			if !errors.As(err, &semantic) {
				t.Fatalf("Execute() error = %v, se esperaba un error semántico", err)
			}
			if semantic.Code() != usecase.CodeInvalidDashboardQuery {
				t.Fatalf("Execute() code = %v, se esperaba %v", semantic.Code(), usecase.CodeInvalidDashboardQuery)
			}
			if len(fixture.store.calls) != 0 {
				t.Fatalf("una ventana rechazada (%s) llegó al store %d vez/veces", name, len(fixture.store.calls))
			}
		})
	}
}

// TestDashboardKeepsStoreFailuresInternalAndPassesSemanticRefusalsThrough pins the two
// answers a failed read can have: a *domain.SemanticError the adapter phrased in Spanish
// crosses this layer bare (same code, same sentence, no internal prefix riding along), and
// anything else stays an internal failure that the transport must collapse to a generic
// error — never dressed up as a business rejection.
func TestDashboardKeepsStoreFailuresInternalAndPassesSemanticRefusalsThrough(t *testing.T) {
	reads := map[string]func(*fakeDashboard, error){
		"abiertos por tipo": func(f *fakeDashboard, err error) { f.openErr = err },
		"vencidos por tipo": func(f *fakeDashboard, err error) { f.overdueTypeErr = err },
		"vencidos por área": func(f *fakeDashboard, err error) { f.overdueAreaErr = err },
		"tendencia semanal": func(f *fakeDashboard, err error) { f.activityErr = err },
	}

	for name, script := range reads {
		t.Run(name+"/falla interna", func(t *testing.T) {
			fixture := newDashboardFixture(t, dashboardNow)
			script(fixture.store, errors.New("database is locked"))

			_, err := fixture.uc.Execute(context.Background(), ticketCaller(dashboardOwnerID, auth.RoleOwner),
				dto.DashboardQuery{Weeks: 13})
			if err == nil {
				t.Fatalf("Execute() no falló con la lectura %s rota", name)
			}
			var semantic *domain.SemanticError
			if errors.As(err, &semantic) {
				t.Fatalf("la falla interna de %s se disfrazó de rechazo de negocio: %v", name, semantic)
			}
			if !strings.HasPrefix(err.Error(), "tablero:") {
				t.Fatalf("el error interno de %s no lleva el prefijo del tablero: %v", name, err)
			}
			if !strings.Contains(err.Error(), "database is locked") {
				t.Fatalf("el error interno de %s perdió su causa: %v", name, err)
			}
		})

		t.Run(name+"/rechazo del adaptador", func(t *testing.T) {
			fixture := newDashboardFixture(t, dashboardNow)
			refusal := domain.NewSemanticError(domain.CodeInvalidTicket, "el ticket que se quiere leer no existe")
			script(fixture.store, refusal)

			_, err := fixture.uc.Execute(context.Background(), ticketCaller(dashboardOwnerID, auth.RoleOwner),
				dto.DashboardQuery{Weeks: 13})
			if err == nil {
				t.Fatalf("Execute() no falló con el rechazo de %s", name)
			}
			var semantic *domain.SemanticError
			if !errors.As(err, &semantic) {
				t.Fatalf("Execute() error = %v, se esperaba el rechazo semántico del adaptador", err)
			}
			if semantic.Code() != domain.CodeInvalidTicket {
				t.Fatalf("Execute() code = %v, se esperaba %v", semantic.Code(), domain.CodeInvalidTicket)
			}
			if got, want := semantic.Message(), "el ticket que se quiere leer no existe"; got != want {
				t.Fatalf("Execute() mensaje = %q, se esperaba %q sin prefijo interno", got, want)
			}
		})
	}
}

// TestDashboardRefusesAFailedTimezoneReadAsAnInternalFailure pins the fourth read: a
// profile the store cannot read is an infrastructure failure, not a configuration state, so
// it must not become the "no zone configured" sentence that would tell the operator to
// configure what is already configured.
func TestDashboardRefusesAFailedTimezoneReadAsAnInternalFailure(t *testing.T) {
	fixture := newDashboardFixture(t, dashboardNow)
	zone := &fakeDashboardZone{name: dashboardZone, err: errors.New("database is locked")}
	uc, err := usecase.NewDashboard(fixture.store, zone, usecase.WithClock(fixture.clock))
	if err != nil {
		t.Fatalf("NewDashboard() error inesperado: %v", err)
	}

	_, err = uc.Execute(context.Background(), ticketCaller(dashboardOwnerID, auth.RoleOwner),
		dto.DashboardQuery{Weeks: 13})
	if err == nil {
		t.Fatalf("Execute() no falló cuando la zona horaria no se pudo leer")
	}
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		t.Fatalf("la falla de lectura de la zona se disfrazó de rechazo: %v", semantic)
	}
	if !strings.HasPrefix(err.Error(), "tablero:") {
		t.Fatalf("el error interno no lleva el prefijo del tablero: %v", err)
	}
	if len(fixture.store.calls) != 0 {
		t.Fatalf("el tablero llegó al store %d vez/veces sin zona horaria", len(fixture.store.calls))
	}
}

// TestNewDashboardRefusesAnIncompleteWiring pins fail-closed construction: a dashboard
// without a store or without the business zone could only fail per request, and a nil
// clock is a wiring mistake of the same family.
func TestNewDashboardRefusesAnIncompleteWiring(t *testing.T) {
	store := &fakeDashboard{}
	zone := &fakeDashboardZone{name: dashboardZone}

	if _, err := usecase.NewDashboard(nil, zone); err == nil {
		t.Fatalf("NewDashboard() sin store no falló")
	}
	if _, err := usecase.NewDashboard(store, nil); err == nil {
		t.Fatalf("NewDashboard() sin zona horaria no falló")
	}
	if _, err := usecase.NewDashboard(store, zone, usecase.WithClock(nil)); err == nil {
		t.Fatalf("NewDashboard() con reloj nulo no falló")
	}
}
