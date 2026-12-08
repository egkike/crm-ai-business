//go:build !race

// The scale ceiling probe is excluded from -race builds: the race detector
// instruments every memory access, so a latency measured under -race is
// race overhead plus latency, not the product's latency (issue #72: the same
// code passed CI on a fast runner and failed 2/2 on main with medians
// 222ms/208ms against the 200ms budget — runner variance at the budget edge,
// not a query regression: every other probe ran in 2-6ms). CI runs this probe
// in its own step WITHOUT -race (ci.yml, "go test ceiling probe (no -race)"),
// which keeps the declared 200ms ceiling asserted on real latency. The rest
// of the package's correctness tests still run under -race.
//
// Since T8 S4/S5 (odd/tasks/internal-panel.md) the same probe covers the surface the PANEL
// waits on at the ceiling, not only the MCP tool paths: the dashboard's four tables out of
// three reads plus its weekly trend in ONE read (the way the screen asks for them), the trend
// alone, and the board's list-with-count (advisory R1-list-count-amplification: every board
// request runs a second, pageless COUNT(*) over the same predicate, and nobody had measured
// it). The budget is the one declared above and it is the same for every probe: a path that
// does not fit is a finding to report, never a budget to widen.
//
// The budget is asserted ON THE REFERENCE MACHINE, not on whatever hardware CI handed us
// (T8 S7, issue #198). Two CI runs of ONE commit on ONE runner pool disagreed in both
// directions at the budget edge:
//
//	run A (18:15): tablero 26 semanas 170.3 ms (verde) · board con conteo 204.3 ms (ROJO)
//	run B (18:43): tablero 26 semanas 231.7 ms (ROJO)  · board con conteo 164.6 ms (verde)
//
// and the machine moved with the disagreement: resolution 32.3 → 53.3 µs (+65%), catalog search
// 171 → 241 µs (+41%), trend alone 43.0 → 63.2 ms (+47%), 12-week dashboard 145.9 → 197.0 ms
// (+35%). Two runs of one commit cannot both be right about the code and both be wrong about
// the hardware, so an absolute millisecond assertion at this workload measures the runner. The
// declared promise — 200 ms at 10k clients / 100k tickets on the reference machine — does not
// change; what changes is that every millisecond-scale probe divides its median by how far this
// machine sits from the reference (referenceCalibrationMs below), so a slow runner is compared
// to its own speed and a genuine regression still shows up as growth against a machine that has
// not moved. The microsecond probes stay ABSOLUTE on purpose: see measure.
//
// What this scheme does NOT buy is stated where it belongs: measureMachineRelative records the
// residual it leaves behind (per-probe I/O luck — that board number went DOWN while the rest of
// the machine went up — and the anchor's own noise).

package db_test

import (
	"context"
	"database/sql"
	"errors"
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

// The product declares a validated ceiling, not an assumed one (PRD §2.2 / RNF
// Escalabilidad): 10k clients and 100k tickets with their events, and the tools
// still answer inside the loopback p95 budget.
const (
	volumeClients = 10_000
	volumeTickets = 100_000

	// ceilingBudget is the PRD's p95 target for tool answers on loopback with the
	// ceiling dataset loaded. Generous but real: it fails on an accidental O(n)
	// scan, not on CI jitter.
	ceilingBudget = 200 * time.Millisecond

	// ceilingPageSize is the page the ticket views are measured with: the value the
	// application layer applies by default (usecase.DefaultTicketListLimit).
	ceilingPageSize = 20

	// ceilingZone is the business timezone of the reports fixture: UTC-3, so a week
	// boundary cut in UTC and one cut in the business zone fall on different days
	// (the whole reason the trend is bucketed in the business zone).
	ceilingZone = "America/Argentina/Buenos_Aires"

	// ceilingTrendWeeks is the window the dashboard probes ask for: 26 ISO weeks, the
	// same window internal/repository/reports.go documents for the trend alone (73.5 ms
	// over 100k tickets), so the numbers of the two measurements describe the same
	// question instead of different ones.
	ceilingTrendWeeks = 26

	// ceilingScreenWeeks is the window the panel asks for when the URL does not say
	// (web.reportsWeeks' default, which that package does not export): the window an
	// operator actually lands on, and therefore the one the dashboard is measured with
	// first.
	ceilingScreenWeeks = 12

	// ceilingSamples is the timed repetitions of EVERY probe, the calibration included: the
	// median of 20 is the idiom this file already used, and the anchor is measured with the
	// same idiom so anchor and probes are the same statistic instead of two methods.
	ceilingSamples = 20

	// referenceCalibrationMs is the anchor of the whole machine-relative scheme: the median of
	// the calibration workload (calibrationStatement) measured on the REFERENCE MACHINE, the
	// machine the 200 ms promise is declared on.
	//
	// Provenance — reproducible; do not "refresh" it without reading this:
	//
	//	machine:  13th Gen Intel(R) Core(TM) i9-13900H, 20 logical CPUs, Linux, load ~1 of 20
	//	go:       go1.27.4 linux/amd64, modernc.org/sqlite (pure Go), NO -race (build tag above)
	//	measured: 2026-12-08
	//	method:   `go test ./internal/db/ -run Ceiling -count=10 -v`, read the "calibración de
	//	          esta máquina" that every heavy probe prints. Ten runs, 60 medians, of which
	//	          the 26-week probe's own (the query that flaked on CI) were:
	//	            22.520 22.496 22.611 22.758 22.555 22.592 22.620 22.435 22.549 22.668 ms
	//	            → median 22.574, spread 1.44% (min 22.435, max 22.758)
	//	          A second batch of ten taken while this scheme was being written read
	//	          22.52-23.47 (median 22.638, spread 4.2%), so the anchor drifts ~2% between
	//	          batches — one order of magnitude below the 1.36x the CI runners moved.
	//	          This constant is 22.6: the ten-run median rounded to a tenth of a millisecond,
	//	          within 1% of every single run. It is a property of the machine, so the test
	//	          never re-measures it — it compares against it.
	//
	// It is deliberately a machine constant and not a budget: the budget stays 200 ms and means
	// "milliseconds on THIS machine". Editing this number to make a runner pass is the one thing
	// this scheme must never do — a real regression would ride along with it.
	referenceCalibrationMs = 22.6
)

// ceilingNow is the instant the reports fixture and the dashboard probe agree on: a
// Monday at 09:00 in the business zone, the day the window's last bar is named after.
// It is FIXED, and not the wall clock, because the use case cuts the window from the
// clock it reads: a fixed clock keeps the probe reading the window the fixture was
// seeded for, on every run, whatever the day.
var ceilingNow = time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)

// ceilingClock is the Clock the dashboard probe holds (usecase.Clock satisfied).
type ceilingClock struct{ now time.Time }

func (c ceilingClock) Now() time.Time { return c.now }

// TestScaleCeiling seeds the declared ceiling and pins that the tool paths README
// promises answer inside the budget on the loaded database: identity resolution,
// catalog search, the two ticket list views and a guarded transition
// (review R3-coverage-scope — the first version measured resolution and search
// only, so "the tools answer inside the budget" was a claim about half the
// surface).
//
// T8 S4 adds the two reads that were never measured there: the panel's dashboard
// (the four tables of RF17's operational half and the trend, one screen read) and the
// board's list-with-count.
func TestScaleCeiling(t *testing.T) {
	ctx := context.Background()

	dbPath, err := db.ResolvePath(t.TempDir() + "/ceiling.db")
	if err != nil {
		t.Fatalf("db.ResolvePath() error inesperado: %v", err)
	}
	handle, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open() error inesperado: %v", err)
	}
	t.Cleanup(func() { _ = handle.Close() })

	seedCeiling(t, handle)

	lookup, err := repository.NewCallerLookup(handle)
	if err != nil {
		t.Fatalf("NewCallerLookup() error inesperado: %v", err)
	}
	catalog, err := repository.NewCatalogRepo(handle)
	if err != nil {
		t.Fatalf("NewCatalogRepo() error inesperado: %v", err)
	}
	tickets, err := repository.NewTicketsRepo(handle)
	if err != nil {
		t.Fatalf("NewTicketsRepo() error inesperado: %v", err)
	}

	// T8 S4's wiring: the dashboard read exactly as the panel composes it (the reports
	// adapter, the business zone and one clock), and the board's list use case, which is
	// the path that pays the header's second COUNT(*).
	reports, err := repository.NewReportsRepo(handle)
	if err != nil {
		t.Fatalf("NewReportsRepo() error inesperado: %v", err)
	}
	bookings, err := repository.NewBookingsRepo(handle)
	if err != nil {
		t.Fatalf("NewBookingsRepo() error inesperado: %v", err)
	}
	// The zone is business data and the dashboard refuses to cut a week without it: the
	// fixture configures it the way the bootstrap subcommand does.
	if err := bookings.SaveTimezone(ctx, ceilingZone, "Negocio de carga"); err != nil {
		t.Fatalf("configurar la zona horaria del negocio: %v", err)
	}
	dashboard, err := usecase.NewDashboard(reports, bookings, usecase.WithClock(ceilingClock{now: ceilingNow}))
	if err != nil {
		t.Fatalf("NewDashboard() error inesperado: %v", err)
	}
	board, err := usecase.NewListTickets(tickets)
	if err != nil {
		t.Fatalf("NewListTickets() error inesperado: %v", err)
	}
	// The owner reads the whole business, which is the direction the dashboard and the
	// board are measured in: no visibility narrowing and no per-area filter, the widest
	// predicate either read can be asked for.
	owner := auth.Caller{Role: auth.RoleOwner}

	// The machine-speed anchor: the calibration workload (calibrationStatement) read through
	// this same handle, on this same file, with this same driver, prepared once the way the
	// repository adapters prepare theirs. Every millisecond-scale probe below re-measures it
	// immediately before its own samples, so the factor it divides by describes the machine at
	// that moment and not a lucky instant at the start of a 25-second test.
	anchor, err := newCeilingCalibration(ctx, handle)
	if err != nil {
		t.Fatalf("preparar la calibración de la máquina: %v", err)
	}
	t.Cleanup(func() { _ = anchor.Close() })

	// A client written first and one written last: the last is the honest probe
	// (a resolver that scans and happens to hit the first row proves nothing). Both are
	// microsecond reads and stay ABSOLUTE — see measure.
	for _, probe := range []struct {
		name  string
		phone string
	}{
		{"primer cliente", volumePhone(0)},
		{"último cliente", volumePhone(volumeClients - 1)},
	} {
		t.Run("resolución "+probe.name, func(t *testing.T) {
			measure(t, ceilingBudget, func() error {
				_, err := lookup.LookupCaller(ctx, probe.phone)
				return err
			})
		})
	}

	t.Run("búsqueda de catálogo con el techo cargado", func(t *testing.T) {
		measure(t, ceilingBudget, func() error {
			_, err := catalog.SearchCatalog(ctx, dto.SearchCatalogQuery{Text: "freezer no enfría", Limit: 10})
			return err
		})
	})

	// The ticket views are measured at the ceiling too, and each one is checked for a
	// non-empty page first: timing an empty result would prove nothing about the
	// query that the agent actually waits on.
	t.Run("listado de los tickets de un cliente", func(t *testing.T) {
		assertPage(t, tickets, ctx, volumeClientID(0))
		measure(t, ceilingBudget, func() error {
			_, err := tickets.ListTicketsByClient(ctx, volumeClientID(0), false, dto.TicketVisibility{Unrestricted: true}, ceilingPageSize, 0)
			return err
		})
	})

	t.Run("listado de los tickets del negocio", func(t *testing.T) {
		page, err := tickets.ListTickets(ctx, dto.TicketQuery{Limit: ceilingPageSize})
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if len(page) == 0 {
			t.Fatal("ListTickets() no devolvió tickets con el techo cargado")
		}
		measureMachineRelative(t, ceilingBudget, calibrate(t, ctx, anchor), func() error {
			_, err := tickets.ListTickets(ctx, dto.TicketQuery{Limit: ceilingPageSize})
			return err
		})
	})

	// One transition, measured over alternating directions so every sample is a real
	// guarded write on the loaded file (nuevo ↔ atendido are both legal in F1: it has
	// no workflow engine yet). A guarded write by primary key is microseconds (253-374 µs
	// measured on CI), so it stays ABSOLUTE like the other micro probes.
	t.Run("una transición", func(t *testing.T) {
		id := volumeTicketID(0)
		sample := 0
		measure(t, ceilingBudget, func() error {
			from, to := dto.TicketStateNew, dto.TicketStateAttended
			if sample%2 == 1 {
				from, to = to, from
			}
			sample++

			applied, err := tickets.TransitionTicket(ctx, dto.TicketTransition{
				TicketID: id,
				From:     from,
				To:       to,
				// The probe carries the instant like every other caller: since the clock
				// port, the adapter refuses a command without one instead of letting SQL
				// stamp the row from a second read (row R3-tickets-rotation-renamed).
				At: "2026-03-02T10:00:00.000Z",
				Event: dto.NewTicketEvent{
					TicketID: id,
					Actor:    actorSystem,
					Kind:     dto.TicketEventKindTransition,
					Payload:  `{"from":"` + string(from) + `","to":"` + string(to) + `"}`,
				},
			})
			if err != nil {
				return err
			}
			if !applied {
				return errTransitionNotApplied
			}
			return nil
		})
	})

	// --- T8 S4: the panel's reads against the SAME declared ceiling ---------------------

	// assertDashboard reads the dashboard once and refuses to time an empty answer: every
	// table has to hold the rows the fixture seeded, and every week of the window has to
	// hold activity, or the measurement would describe queries that answer nothing.
	assertDashboard := func(t *testing.T, query dto.DashboardQuery) {
		t.Helper()

		report, err := dashboard.Execute(ctx, owner, query)
		if err != nil {
			t.Fatalf("Dashboard.Execute() error inesperado: %v", err)
		}
		if len(report.OpenByType) == 0 || len(report.OverdueByType) == 0 || len(report.OverdueByArea) == 0 {
			t.Fatalf("el tablero contó %d grupos abiertos y %d vencidos por tipo y %d vencidos por área con el techo cargado",
				len(report.OpenByType), len(report.OverdueByType), len(report.OverdueByArea))
		}
		busy := 0
		for _, week := range report.Weekly {
			if week.Created > 0 || week.Closed > 0 {
				busy++
			}
		}
		if len(report.Weekly) != query.Weeks || busy != query.Weeks {
			t.Fatalf("la tendencia dibuja %d semanas, %d con datos; se esperan %d con datos",
				len(report.Weekly), busy, query.Weeks)
		}
		t.Logf("tablero de %d semanas: %d grupos abiertos por tipo, %d vencidos por tipo, %d vencidos por área, %d/%d semanas con datos",
			query.Weeks, len(report.OpenByType), len(report.OverdueByType), len(report.OverdueByArea), busy, len(report.Weekly))
	}

	// The dashboard: the four tables of RF17's operational half — out of three reads, since S5
	// folds the two overdue ones — plus the weekly trend, in ONE screen read, the way the panel
	// asks for the whole screen. It is measured in the two windows the product actually asks
	// for, because the trend grows with the window and the budget does not: the screen's default
	// first, then the window reports.go documents.
	t.Run("tablero operativo: la ventana por omisión del panel (12 semanas)", func(t *testing.T) {
		query := dto.DashboardQuery{Weeks: ceilingScreenWeeks}
		assertDashboard(t, query)

		measureMachineRelative(t, ceilingBudget, calibrate(t, ctx, anchor), func() error {
			_, err := dashboard.Execute(ctx, owner, query)
			return err
		})
	})

	// The same screen in the 26-week window the trend's own benchmark uses (reports.go: 73.5 ms
	// for the trend alone). This probe is the FINDING of T8 S4, and it is left asserting the
	// declared budget instead of a budget of its own.
	//
	// S4 MEASURED it RED: ~220 ms median (three count aggregates 148.9 ms = open 48.3 + overdue
	// by type 57.8 + overdue by area 42.7, each paying the configuration-derived open-set
	// membership — ticketIsOpen, an IN over ticket_transitions — over the whole tickets table,
	// plus the trend's 70.5 ms) against 200 ms for the SUM. The attributed causes were, in that
	// order: the two overdue aggregates describing ONE set with TWO labels, and the trend's
	// strict canonical parse of every instant.
	//
	// S5 pulled the first lever — domain.DashboardStore.CountOverdueTickets answers both tables
	// from one (type, area) scan folded in Go — and this is what it measured: 219.1 ms before;
	// after, ten runs of this same probe: 201.8 / 199.9 / 197.8 / 197.6 / 196.0 / 195.5 /
	// 195.3 / 195.1 / 194.9 ms (and one more run over the budget, median not logged). So the
	// fold bought ~22 ms and NOT the ~43 ms the double scan suggested (the cross-tab's group key
	// is the pair, wider than either single-key grouping), and the screen sat a few milliseconds
	// under the ceiling and crossed it on roughly one run in five.
	//
	// S5's follow-up pulled the second lever — the trend compares the stored canonical TEXT
	// against the window's bounds instead of parsing every instant (reports.go) — and this is
	// what it measured, ten runs of this same probe:
	//
	//	12 semanas: 147.1 147.2 147.4 147.8 148.1 148.2 148.8 149.2 151.5 152.0 ms
	//	26 semanas: 174.6 175.1 176.3 177.7 178.2 178.5 179.3 179.5 180.1 181.3 ms
	//
	// Ten green out of ten, worst case 18.7 ms inside the budget, against 195.8–211.6 ms and six
	// RED in the ten runs immediately before it; the trend's own subtest below went from
	// 71.5–78.0 ms to 50.6–57.9 ms over those same ten runs. The margin is now real, and it is
	// the WHOLE margin. The next lever, NOT pulled, is that the open-by-type aggregate (~48 ms)
	// and the overdue one share one predicate over one table and could be answered by one
	// conditional-aggregation scan; an index on tickets (ticket_type_id, state) was measured too
	// (148.9 → 126.8 ms for the three aggregates, with a deadline_at index and ANALYZE alongside,
	// so the split is not isolated) and it is a migration, i.e. its own decision. Either one now
	// buys headroom this probe does not need, which is why neither is here.
	t.Run("tablero operativo: la ventana de la tendencia documentada (26 semanas)", func(t *testing.T) {
		query := dto.DashboardQuery{Weeks: ceilingTrendWeeks}
		assertDashboard(t, query)

		measureMachineRelative(t, ceilingBudget, calibrate(t, ctx, anchor), func() error {
			_, err := dashboard.Execute(ctx, owner, query)
			return err
		})
	})

	// The trend ON ITS OWN, over the same window and the same fixture: it is the statement
	// reports.go documents at 73.5 ms / 26 weeks, so measuring it apart from the three count
	// aggregates is what separates the bucket scan's cost from the dashboard's.
	t.Run("la tendencia semanal sola", func(t *testing.T) {
		fixture := newCeilingFixture(t)
		query := domain.WeeklyActivityQuery{
			From:     fixture.firstMonday,
			Weeks:    ceilingTrendWeeks,
			Location: fixture.location,
		}

		weeks, err := reports.WeeklyTicketActivity(ctx, query)
		if err != nil {
			t.Fatalf("WeeklyTicketActivity() error inesperado: %v", err)
		}
		if len(weeks) != ceilingTrendWeeks {
			t.Fatalf("la tendencia devolvió %d semanas con datos, se esperan %d", len(weeks), ceilingTrendWeeks)
		}
		// The fixture's own check: every seeded ticket was created inside the window, so the
		// created series of the whole window has to add up to the seeded ceiling exactly.
		created, closed := 0, 0
		for _, week := range weeks {
			created += week.Created
			closed += week.Closed
		}
		if created != volumeTickets {
			t.Fatalf("la serie de creados suma %d, se esperan los %d tickets sembrados", created, volumeTickets)
		}
		t.Logf("tendencia sobre %d semanas: %d creados, %d cerrados", ceilingTrendWeeks, created, closed)

		measureMachineRelative(t, ceilingBudget, calibrate(t, ctx, anchor), func() error {
			_, err := reports.WeeklyTicketActivity(ctx, query)
			return err
		})
	})

	// The board's list-WITH-COUNT (advisory R1-list-count-amplification): every request of the
	// panel's board runs the page read and then a SECOND, pageless COUNT(*) over the same
	// predicate. It had never been measured against the declared ceiling; this is that probe.
	//
	// It measured RED on CI the first time: 204.3 ms (listing 145.9 + count 43.0, the rest being
	// the pool and the per-ticket history reads) after 189.7 ms locally — a 10 ms margin that did
	// not survive the hardware change. It was NOT the dashboard: both of its windows below passed
	// on that same runner. The cause was the F3 list statement — (updated_at DESC, id ASC) is not
	// an index order, so SQLite sorts the whole candidate set through a temp B-tree before LIMIT,
	// and with the type join inside that sort every candidate row is materialized joined. The
	// lever is the one internal/repository/tickets.go records: the page is decided on `tickets`
	// alone and the type name joins the decided page. Measured before/after over ten runs each:
	//
	//	listing del negocio: 138.1-145.9 ms → 76.1-76.7 ms
	//	conteo del encabezado: 45.7-46.1 ms → 46.2-46.4 ms (untouched)
	//	this probe: 189.9-190.0 ms (204.3 on CI) → 120.8-121.6 ms, median 121.1
	//
	// The budget was not widened and no schema index was added: the probe asserts the same 200 ms.
	t.Run("listado del board con su conteo", func(t *testing.T) {
		query := dto.TicketQuery{Limit: ceilingPageSize}

		result, err := board.Execute(ctx, owner, query)
		if err != nil {
			t.Fatalf("ListTickets.Execute() error inesperado: %v", err)
		}
		if len(result.Tickets) != ceilingPageSize {
			t.Fatalf("el board devolvió %d tickets, se espera la página de %d", len(result.Tickets), ceilingPageSize)
		}
		// B4: the header's number is the total of the same predicate, not the page's size. A
		// count that collapsed into len(page) would leave the amplification unmeasured.
		if result.Total <= len(result.Tickets) {
			t.Fatalf("el total del encabezado = %d, se espera el total del predicado (la página es %d)",
				result.Total, len(result.Tickets))
		}
		t.Logf("el encabezado cuenta %d tickets y la página trae %d", result.Total, len(result.Tickets))

		measureMachineRelative(t, ceilingBudget, calibrate(t, ctx, anchor), func() error {
			_, err := board.Execute(ctx, owner, query)
			return err
		})
	})

	// The header's count on its own: the second evaluation the advisory names, measured apart
	// from the page it accompanies, so the amplification has a number instead of an adjective.
	t.Run("el conteo del encabezado solo", func(t *testing.T) {
		query := dto.TicketQuery{
			Limit:      ceilingPageSize,
			Visibility: dto.TicketVisibility{Unrestricted: true},
		}
		measureMachineRelative(t, ceilingBudget, calibrate(t, ctx, anchor), func() error {
			_, err := tickets.CountTickets(ctx, query)
			return err
		})
	})
}

// errTransitionNotApplied reports a guarded write that refused its own from-state
// during the measurement: that is a broken fixture, not a slow sample.
var errTransitionNotApplied = errors.New("la transición medida no se aplicó")

// actorSystem is the audit actor of the backend itself (a scheduler or the engine
// of F2): the ceiling seed and the measured transition act as the system, not as a
// person.
const actorSystem = "system"

// assertPage fails when the client view of the seeded client answers no tickets (the
// list timings must measure a real page).
func assertPage(t *testing.T, tickets *repository.TicketsRepo, ctx context.Context, clientID string) {
	t.Helper()

	page, err := tickets.ListTicketsByClient(ctx, clientID, false, dto.TicketVisibility{Unrestricted: true}, ceilingPageSize, 0)
	if err != nil {
		t.Fatalf("ListTicketsByClient() error inesperado: %v", err)
	}
	if len(page) == 0 {
		t.Fatalf("ListTicketsByClient(%s) no devolvió tickets con el techo cargado", clientID)
	}
}

// calibrationStatement is the machine-speed anchor: a pageless scan of the seeded tickets
// table that reads three of the columns the heavy probes read (state, area_id, deadline_at) on
// every one of the 100k rows.
//
// Why it is a fair proxy for "how fast is this machine right now":
//
//   - It is the SAME KIND of work the heavy probes do — a full scan of `tickets` through
//     modernc.org/sqlite with a per-row text decode and a length evaluation — so it moves with
//     the CPU, the memory bandwidth and the page cache that the aggregates move with. A
//     microsecond index seek would NOT be a fair proxy: the two CI runs above moved the
//     millisecond-scale dashboard by 1.36x while the microsecond probes moved by 1.41-1.65x,
//     i.e. different kinds of work do not move in lockstep, and the anchor has to be the kind
//     of work the assertion is about.
//   - It is INDEPENDENT of the aggregates under test: no predicate derived from the workflow
//     configuration, no join, no GROUP BY, no ordering, no clock, no parameters. Nothing the
//     dashboard or the board computes can move it; only the machine can. And no subtest below
//     asserts the numbers it returns — the ONLY contract is that it visited every seeded row,
//     so a shrunken fixture is a failure instead of a fast timing (the principle the rest of
//     this file applies to every probe: an empty answer proves nothing).
//   - It cannot be answered by an index: area_id and deadline_at are in no index, so SQLite
//     scans the table — the same pages the overdue aggregate scans. A bare COUNT(*) would not
//     do, because SQLite answers that from the narrowest B-tree it can find.
const calibrationStatement = `
SELECT COUNT(*),
       COALESCE(SUM(LENGTH(COALESCE(area_id, '')) + LENGTH(COALESCE(deadline_at, '')) + LENGTH(state)), 0)
FROM tickets`

// ceilingCalibration is the anchor of the machine-relative ceiling: the calibration statement
// prepared once on the ceiling handle, the way a repository adapter prepares its own, so the
// scan pays the same driver, the same connection pool, the same file and the same decode path
// as the probes it normalises.
type ceilingCalibration struct{ stmt *sql.Stmt }

// newCeilingCalibration prepares the anchor on the ceiling handle, after checking that the
// anchor really is the table scan the comment above claims.
func newCeilingCalibration(ctx context.Context, handle *sql.DB) (*ceilingCalibration, error) {
	stmt, err := handle.PrepareContext(ctx, calibrationStatement)
	if err != nil {
		return nil, err
	}
	if err := verifyCalibrationPlan(ctx, handle); err != nil {
		_ = stmt.Close()
		return nil, err
	}
	return &ceilingCalibration{stmt: stmt}, nil
}

// verifyCalibrationPlan asserts the plan the anchor depends on. If a future index ever answers
// the statement — SQLite reads the cheapest B-tree it can find, which is why a bare COUNT(*)
// would not do — the anchor would get cheaper without the machine getting faster, the factor
// would inflate, and every probe below would be divided by a lie. The plan is a premise of the
// whole scheme, so it is checked once instead of assumed.
func verifyCalibrationPlan(ctx context.Context, handle *sql.DB) error {
	plan, err := handle.QueryContext(ctx, "EXPLAIN QUERY PLAN "+calibrationStatement)
	if err != nil {
		return err
	}
	defer func() { _ = plan.Close() }()

	scanned := false
	for plan.Next() {
		var id, parent, unused int
		var detail string
		if err := plan.Scan(&id, &parent, &unused, &detail); err != nil {
			return err
		}
		if detail == "SCAN tickets" {
			scanned = true
		}
	}
	if err := plan.Err(); err != nil {
		return err
	}
	if !scanned {
		return errors.New("la calibración de la máquina ya no escanea la tabla `tickets`: no está midiendo la máquina")
	}
	return nil
}

// Close releases the prepared statement.
func (c *ceilingCalibration) Close() error { return c.stmt.Close() }

// scan runs the anchor once. The row count is checked against the seeded ceiling on every
// sample: the anchor is only a machine measurement while it actually visits the fixture.
func (c *ceilingCalibration) scan(ctx context.Context) error {
	var rows, lengths int64
	if err := c.stmt.QueryRowContext(ctx).Scan(&rows, &lengths); err != nil {
		return err
	}
	if rows != volumeTickets {
		return fmt.Errorf("la calibración recorrió %d tickets, se esperan %d", rows, volumeTickets)
	}
	return nil
}

// calibrate measures the anchor with the file's own sampling idiom and returns its median.
func calibrate(t *testing.T, ctx context.Context, anchor *ceilingCalibration) time.Duration {
	t.Helper()

	return medianOf(sample(t, func() error { return anchor.scan(ctx) }))
}

// measure runs fn repeatedly and fails when the median answer exceeds the budget: a
// single slow sample must not fail the test, a systematically slow path must.
//
// It is the ABSOLUTE assertion, kept for the microsecond probes — a resolver lookup, the
// catalog FTS search, the client's ticket page and one guarded transition, measured on CI at
// 32-374 µs, i.e. THREE TO FOUR ORDERS OF MAGNITUDE below the 200 ms budget. A runner would have
// to be 500x slower to flake one of them, not 1.4x — and they are the probes that expose the
// machine's own shift most clearly (32.3 -> 53.3 µs across the two CI runs), which is signal
// worth keeping raw: normalising them would hide it and buy nothing, since they cannot fail.
func measure(t *testing.T, budget time.Duration, fn func() error) {
	t.Helper()

	durations := sample(t, fn)
	median := medianOf(durations)
	if median > budget {
		t.Fatalf("mediana = %v, presupuesto = %v (el techo declarado no se cumple)", median, budget)
	}
	t.Logf("mediana = %v (presupuesto %v) sobre %d muestras", median, budget, len(durations))
}

// measureMachineRelative asserts the SAME 200 ms ceiling, read as milliseconds ON THE
// REFERENCE MACHINE: the measured median is divided by how much slower this machine is than
// the anchor's machine.
//
//	normalised = measured / factor,  factor = calibration(here) / referenceCalibrationMs
//
// so the assertion is `measured * (referenceCalibrationMs / measuredCalibration) <= budget`,
// which is literally "200 ms on the i9-13900H". A runner 1.4x slower divides its own timings
// by 1.4 and is judged on the machine it actually measured, while a genuine regression grows
// the numerator alone and still fails. Both numbers are logged on every probe — the raw median
// AND the normalised one — because a human reading CI has to be able to see the machine and the
// code separately; a probe that hid either would be asking for trust instead of reporting.
//
// What it would have done with the two CI runs that motivated it (prediction, not a measurement
// — no CI run has printed a calibration yet): a probe passes when `raw <= budget * factor`, so
// run B's 231.7 ms dashboard needs factor >= 1.16 and run A's 204.3 ms board needs >= 1.02. Those
// runners measured 1.25x and 1.9x the reference machine on the microsecond probes above (32-53 µs
// against 25 µs, 171-241 µs against 132 µs), so a full scan of the same 100k rows cannot come in
// near parity: both would have normalised into 120-170 ms and BOTH red probes become green, while
// the reference machine's own 176-180 ms sits at factor 1.00 and keeps its 20-24 ms of margin.
//
// The residual, honestly: this removes the machine's scale factor, which is the part the two runs
// agree on. It does NOT remove per-probe I/O luck — on those same two runs the board's own read
// went 204.3 → 164.6 ms while everything else on the machine got slower, and no anchor can know
// that — nor the gap between the anchor's cost profile and a given probe's. Those are bounded and
// visible: the raw median sits next to the normalised one in the log line, so a human reading CI
// sees the machine and the code separately. A probe whose normalised median crosses 200 ms is a
// finding to report, with both numbers attached, never a reason to move referenceCalibrationMs.
func measureMachineRelative(t *testing.T, budget time.Duration, calibration time.Duration, fn func() error) {
	t.Helper()

	if calibration <= 0 {
		t.Fatalf("la calibración de la máquina midió %v: no hay contra qué normalizar", calibration)
	}

	durations := sample(t, fn)
	measured := medianOf(durations)
	factor := float64(calibration) / (referenceCalibrationMs * float64(time.Millisecond))
	normalised := time.Duration(float64(measured) / factor)

	t.Logf("mediana = %v; calibración de esta máquina = %v (referencia %.1f ms en la i9-13900H); factor = %.2fx; normalizada = %v (presupuesto %v) sobre %d muestras",
		measured, calibration, referenceCalibrationMs, factor, normalised, budget, len(durations))

	if normalised > budget {
		t.Fatalf("normalizada = %v (mediana %v ÷ factor %.2fx de una calibración de %v), presupuesto = %v: el techo no se cumple ni en la máquina de referencia",
			normalised, measured, factor, calibration, budget)
	}
}

// sample runs fn ceilingSamples times and returns the durations, one entry per repetition:
// the sampling idiom every probe in this file uses, extracted so the calibration and the
// probes are timed the same way.
func sample(t *testing.T, fn func() error) []time.Duration {
	t.Helper()

	durations := make([]time.Duration, 0, ceilingSamples)
	for index := 0; index < ceilingSamples; index++ {
		start := time.Now()
		if err := fn(); err != nil {
			t.Fatalf("operación falló: %v", err)
		}
		durations = append(durations, time.Since(start))
	}
	return durations
}

// medianOf sorts the sample slice in place and returns its median: the statistic this file
// has always asserted, because it survives a single unlucky sample without hiding a
// systematically slow path.
func medianOf(durations []time.Duration) time.Duration {
	for i := 1; i < len(durations); i++ {
		for j := i; j > 0 && durations[j] < durations[j-1]; j-- {
			durations[j], durations[j-1] = durations[j-1], durations[j]
		}
	}
	return durations[len(durations)/2]
}

// seedCeiling loads the ceiling dataset: clients, the fixed ticket type from the
// migration seed, tickets with their opening events, and catalog rows carrying
// knowledge text so the FTS index has real content to search.
//
// The ticket rows carry CANONICAL instants spread over the dashboard's trend window
// (ceilingFixture below), not `datetime('now')`: the reports adapter places a row by
// comparing its stored text against the window's bounds, so a row written in another shape
// would be SKIPPED (reports.go), and a trend over rows all stamped in the same second
// would measure no bucketing at all. The fixture also
// declares the columns the dashboard's aggregates read — the terminal state with its
// closed_at, a deadline in the past, and an area — because timing a scan that answers
// no rows would prove nothing about the statements the panel waits on.
func seedCeiling(t *testing.T, handle *sql.DB) {
	t.Helper()

	seed := func(label, statement string, rows int, args func(int) []any) {
		t.Helper()
		tx, err := handle.Begin()
		if err != nil {
			t.Fatalf("begin %s: %v", label, err)
		}
		defer func() { _ = tx.Rollback() }()
		stmt, err := tx.Prepare(statement)
		if err != nil {
			t.Fatalf("prepare %s: %v", label, err)
		}
		defer func() { _ = stmt.Close() }()
		for index := 0; index < rows; index++ {
			if _, err := stmt.Exec(args(index)...); err != nil {
				t.Fatalf("insert %s[%d]: %v", label, index, err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit %s: %v", label, err)
		}
	}

	seed("clients",
		`INSERT INTO clients (id, phone, display_name, created_at, updated_at) VALUES (?, ?, ?, datetime('now'), datetime('now'))`,
		volumeClients,
		func(index int) []any {
			return []any{volumeClientID(index), volumePhone(index), "Cliente " + volumePhone(index)}
		})

	for index := 0; index < 5; index++ {
		seed("catalog",
			`INSERT INTO catalog_items (id, kind, name, description, use_cases, limitations, price_cents, is_active, created_at, updated_at)
			 VALUES (?, 'servicio', ?, ?, ?, ?, ?, 1, datetime('now'), datetime('now'))`,
			1,
			func(int) []any {
				return []any{
					volumeCatalogID(index),
					"Servicio " + string(rune('A'+index)),
					"Asistencia técnica",
					"reparación de heladeras y freezer que no enfría",
					"no cubre equipos en garantía",
					1500000 + index,
				}
			})
	}

	const ticketTypeID = "00000000-0000-4000-8000-000000000001"
	fixture := newCeilingFixture(t)
	seed("tickets",
		`INSERT INTO tickets (id, ticket_type_id, client_id, area_id, state, created_at, updated_at, closed_at, deadline_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		volumeTickets,
		func(index int) []any {
			created := fixture.created(index)

			state := fixture.initialState
			var closedAt any
			if instant, closed := fixture.closedAt(index, created); closed {
				state, closedAt = fixture.terminalState, instant
			}

			var deadlineAt any
			if instant, overdue := fixture.deadlineAt(index, created); overdue {
				deadlineAt = instant
			}

			var areaID any
			if id, inArea := fixture.areaID(index); inArea {
				areaID = id
			}

			instant := created.UTC().Format(domain.InstantLayout)
			return []any{
				volumeTicketID(index), ticketTypeID, volumeClientID(index % volumeClients),
				areaID, state, instant, instant, closedAt, deadlineAt,
			}
		})

	seed("ticket_events",
		`INSERT INTO ticket_events (ticket_id, actor, kind, payload, created_at) VALUES (?, 'system', 'opened', '{}', ?)`,
		volumeTickets,
		func(index int) []any {
			// The opening event is stamped at the instant its ticket was created: the two
			// are one write of one fact (dto.NewTicket), and a fixture that dated them apart
			// would describe a history the product cannot produce.
			return []any{volumeTicketID(index), fixture.created(index).UTC().Format(domain.InstantLayout)}
		})
}

// ceilingFixture is the geometry of the seeded ticket rows: the first local Monday of the
// dashboard's trend window, the step between two consecutive creations and the business
// zone the window is cut in.
type ceilingFixture struct {
	// firstMonday is the local Monday that opens the window, computed the way the
	// dashboard use case computes it for ceilingNow (domain.WeekStart minus weeks-1
	// weeks), so every seeded creation lands inside the window the probe reads.
	firstMonday time.Time

	// step is the distance between two consecutive creations: 100k rows spread evenly
	// across the window, which is the shape a year of a busy business has.
	step time.Duration

	// location is the business zone the weeks are cut in.
	location *time.Location

	// initialState and terminalState are the ends of the 'consulta' pipeline the schema seeds
	// its rows from (domain.ConsultaTemplate), read from the template instead of hardcoded:
	// the "open" rows have to be open and the closed ones terminal by the SAME configuration
	// the aggregates ask (ticketIsOpen), or the fixture would be asserting a vocabulary of its
	// own.
	initialState  string
	terminalState string
}

// newCeilingFixture builds the geometry from ceilingNow and the business zone.
func newCeilingFixture(t *testing.T) ceilingFixture {
	t.Helper()

	location, err := time.LoadLocation(ceilingZone)
	if err != nil {
		t.Fatalf("cargar la zona horaria del negocio %s: %v", ceilingZone, err)
	}
	terminal := domain.ConsultaTemplate().TerminalStates()
	if len(terminal) != 1 {
		t.Fatalf("la plantilla 'consulta' declara %d estados sin transición de salida, se espera uno", len(terminal))
	}

	firstMonday := domain.WeekStart(ceilingNow, location).AddDate(0, 0, -7*(ceilingTrendWeeks-1))
	return ceilingFixture{
		firstMonday:   firstMonday,
		step:          ceilingNow.Sub(firstMonday) / time.Duration(volumeTickets),
		location:      location,
		initialState:  domain.ConsultaTemplate().InitialState,
		terminalState: terminal[0],
	}
}

// created is the canonical instant seed row index was created at, inside the window.
func (f ceilingFixture) created(index int) time.Time {
	return f.firstMonday.Add(time.Duration(index) * f.step)
}

// closedAt is the instant seed row index reached the terminal state, when it does: one row
// in three is closed a day after being created, the move that stamps closed_at and feeds
// the trend's closed series. Row 0 stays OPEN because the transition probe above moves it
// back and forth between two non-terminal states.
func (f ceilingFixture) closedAt(index int, created time.Time) (string, bool) {
	if index%3 != 1 {
		return "", false
	}
	closed := created.Add(24 * time.Hour)
	if closed.After(ceilingNow) {
		closed = ceilingNow
	}
	return closed.UTC().Format(domain.InstantLayout), true
}

// deadlineAt is the stored SLA instant of seed row index: two open rows in three carry one,
// six hours after their creation and always in the past, which is what gives the overdue
// aggregates rows to count instead of an empty walk.
func (f ceilingFixture) deadlineAt(index int, created time.Time) (string, bool) {
	if index%3 == 1 || index%2 != 0 {
		return "", false
	}
	deadline := created.Add(6 * time.Hour)
	if deadline.After(ceilingNow) {
		return "", false
	}
	return deadline.UTC().Format(domain.InstantLayout), true
}

// areaID is the area of seed row index: two rows in three sit in the seeded area and the rest
// carry no area, so the by-area aggregate answers more than one bucket (the empty label the
// port documents is one of them).
func (f ceilingFixture) areaID(index int) (string, bool) {
	if index%3 == 0 {
		return "", false
	}
	return db.AreaVentasID, true
}

// uuidFromInt renders a deterministic RFC 4122 v4-shaped UUID for seed row n.
func uuidFromInt(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
}

// volumePhone renders a deterministic, format-valid phone for seed row n.
func volumePhone(n int) string {
	return fmt.Sprintf("+54911%07d", n)
}

func volumeClientID(index int) string  { return uuidFromInt(index + 1_000_000) }
func volumeTicketID(index int) string  { return uuidFromInt(index + 9_000_000) }
func volumeCatalogID(index int) string { return uuidFromInt(index + 5_000_000) }
