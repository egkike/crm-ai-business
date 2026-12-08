package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of RF17's operational dashboard (F4 T8):
// the four reads of domain.DashboardStore, five statements — the weekly trend reads
// its two series (created, closed) with one range scan each.
//
// It decides nothing. "Open" is the configuration-derived rule the board and the
// alerts already spell (ticketIsOpen, shared verbatim with this file so the
// dashboard cannot drift from them), the deadline rule is the sweep's
// (internal/repository/alerts.go), and the week the trend counts in is
// domain.WeekStart's — not a second definition of "the week of this instant".
//
// # Why the two weekly series are bucketed in Go and not in SQL
//
// The instants are stored as canonical UTC text; the business lives in a zone. The
// honest SQL options were both rejected:
//
//   - `strftime('%W', created_at, '<offset>')` needs a FIXED offset, and a fixed
//     offset is wrong for every zone that observes DST: the same business would
//     report a different week around the transition. SQLite has no tz database.
//   - bucketing by the stored UTC DAY and re-bucketing those days in Go does not
//     repair the boundary either: the instant that lands on the wrong local day is
//     exactly the one the aggregation already collapsed (a Sunday 22:00 local
//     ticket is stored Monday 01:00Z, which is the wrong UTC day to begin with).
//
// So the statements bound the window with an index range scan and return ONE
// column — the instant — and the bucket is decided per row by comparing instants
// against the window's own boundaries (see weeklyBounds).
//
// MEASURED cost (BenchmarkWeeklyTicketActivity, this file's test neighbour):
// 73.5 ms for a 26-week window over the declared ceiling (100k tickets, a third of
// them closed inside the window) on the development machine, against the 200 ms
// the volume probe budgets per operation. The profile split that measurement gave:
// ~48 ms is the row pipeline itself (database/sql scan of ~133k instants through a
// covering index) and ~25 ms is the strict canonical parse of every instant. The
// parse stays because it is what makes the adapter FAIL on a row it cannot place
// in a week instead of filing it in the wrong one; the documented lever, if S4's
// probe ever needs it, is comparing the stored canonical TEXT against the bounds
// (the schema's "lexicographic order equals chronological order") — measured at
// 48.3 ms — at the price of trusting every stored row to be canonical.

// The dashboard statements. Each one is a constant parameterized with '?': no
// caller value ever reaches the SQL text, and no table or column name is built
// from a value.

const (
	// countOpenTicketsByType groups every open ticket by its type name. The open
	// rule is ticketIsOpen (internal/repository/tickets.go) — the same text the
	// board reads — and it is what makes the dashboard agree with the alerts.
	//
	// Ordered by count descending and then by name, so two groups with the same
	// count still have one order and the panel renders a stable table.
	countOpenTicketsByType = `
SELECT tt.name, COUNT(*)
FROM tickets t
JOIN ticket_types tt ON tt.id = t.ticket_type_id
WHERE ` + ticketIsOpen + `
GROUP BY tt.name
ORDER BY COUNT(*) DESC, tt.name`

	// countOverdueTicketsByType is the SLA number of the dashboard: the open
	// tickets whose stored deadline has passed, per type. The predicate is the
	// sweep's (selectOverdueTickets in internal/repository/alerts.go), so the
	// dashboard and the `overdue` alert cannot tell two different stories about the
	// same ticket.
	countOverdueTicketsByType = `
SELECT tt.name, COUNT(*)
FROM tickets t
JOIN ticket_types tt ON tt.id = t.ticket_type_id
WHERE ` + ticketIsOpen + `
  AND t.deadline_at IS NOT NULL
  AND t.deadline_at < ?
GROUP BY tt.name
ORDER BY COUNT(*) DESC, tt.name`

	// countOverdueTicketsByArea is the same rule as the previous statement, grouped
	// by area instead of by type. COALESCE folds the NULL area into the empty label
	// the port documents: a ticket in no queue is still overdue, and hiding it would
	// make the area table disagree with the type table.
	countOverdueTicketsByArea = `
SELECT COALESCE(a.name, ''), COUNT(*)
FROM tickets t
LEFT JOIN areas a ON a.id = t.area_id
WHERE ` + ticketIsOpen + `
  AND t.deadline_at IS NOT NULL
  AND t.deadline_at < ?
GROUP BY COALESCE(a.name, '')
ORDER BY COUNT(*) DESC, COALESCE(a.name, '')`

	// selectCreatedInstants is the "created per week" scan: the window bounds the
	// range, the projection is the single column the bucket needs, and the index
	// (tickets_created_idx, migration 12) covers it.
	selectCreatedInstants = `
SELECT t.created_at
FROM tickets t
WHERE t.created_at >= ? AND t.created_at < ?`

	// selectClosedInstants is the "closed per week" scan, over the instant a
	// terminal transition stamps (updateTicketStateGuarded) and never clears. The
	// NULL predicate documents the rule and matches the partial index.
	//
	// The one row this series cannot see: a ticket that is terminal but carries no
	// closed_at — the F1 rows migration 5 converted, or any row closed outside the
	// transition that stamps it. Such a ticket counts as NOT open in the by-type
	// aggregates (openness is configuration-derived) while being absent from the
	// closed series, so a week can show fewer closed tickets than the state counts
	// imply. That is deliberate: the series attributes a closure to an instant, and
	// a row with no instant has none to attribute. Backfill or a fallback is a data
	// decision, recorded in the backlog, not a guess made here.
	selectClosedInstants = `
SELECT t.closed_at
FROM tickets t
WHERE t.closed_at IS NOT NULL AND t.closed_at >= ? AND t.closed_at < ?`
)

// ReportsRepo is the SQLite adapter of the dashboard's read model (satisfied by
// domain.DashboardStore).
type ReportsRepo struct {
	db *sql.DB
}

// NewReportsRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error: an adapter without a database can only fail.
func NewReportsRepo(handle *sql.DB) (*ReportsRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio del tablero: se requiere una conexión a la base")
	}
	return &ReportsRepo{db: handle}, nil
}

// CountOpenTicketsByType returns the open tickets grouped by ticket type name.
func (r *ReportsRepo) CountOpenTicketsByType(ctx context.Context) ([]domain.CountedGroup, error) {
	return r.countGroupsBy(ctx, countOpenTicketsByType)
}

// CountOverdueTicketsByType returns the overdue open tickets grouped by ticket
// type name, compared against the canonical instant now.
func (r *ReportsRepo) CountOverdueTicketsByType(ctx context.Context, now string) ([]domain.CountedGroup, error) {
	if err := requireReportInstant(now); err != nil {
		return nil, err
	}
	return r.countGroupsBy(ctx, countOverdueTicketsByType, now)
}

// CountOverdueTicketsByArea returns the overdue open tickets grouped by area name,
// compared against the canonical instant now.
func (r *ReportsRepo) CountOverdueTicketsByArea(ctx context.Context, now string) ([]domain.CountedGroup, error) {
	if err := requireReportInstant(now); err != nil {
		return nil, err
	}
	return r.countGroupsBy(ctx, countOverdueTicketsByArea, now)
}

// WeeklyTicketActivity returns the weeks of the window that hold at least one
// created or closed ticket, ascending by week.
func (r *ReportsRepo) WeeklyTicketActivity(ctx context.Context, query domain.WeeklyActivityQuery) ([]domain.WeeklyActivity, error) {
	bounds, err := weeklyBounds(query)
	if err != nil {
		return nil, err
	}

	created, err := r.countInstantsPerWeek(ctx, selectCreatedInstants, bounds)
	if err != nil {
		return nil, err
	}
	closed, err := r.countInstantsPerWeek(ctx, selectClosedInstants, bounds)
	if err != nil {
		return nil, err
	}

	// Only the weeks that HOLD a ticket are reported; the use case fills the empty
	// ones, because it is the layer that knows how many bars the chart draws.
	weeks := make([]domain.WeeklyActivity, 0, len(created)+len(closed))
	for index := 0; index < query.Weeks; index++ {
		if created[index] == 0 && closed[index] == 0 {
			continue
		}
		weeks = append(weeks, domain.WeeklyActivity{
			WeekStart: bounds[index].Format(domain.WeekDateLayout),
			Created:   created[index],
			Closed:    closed[index],
		})
	}
	return weeks, nil
}

// countGroupsBy runs one "label, COUNT(*)" aggregate and fills the carriers in the
// order the statement produced, which is the order the port documents.
func (r *ReportsRepo) countGroupsBy(ctx context.Context, statement string, args ...any) ([]domain.CountedGroup, error) {
	rows, err := r.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("repositorio del tablero: contar los tickets: %w", err)
	}
	defer func() { _ = rows.Close() }()

	groups := make([]domain.CountedGroup, 0, 8)
	for rows.Next() {
		var group domain.CountedGroup
		if err := rows.Scan(&group.Name, &group.Count); err != nil {
			return nil, fmt.Errorf("repositorio del tablero: leer un grupo contado: %w", err)
		}
		groups = append(groups, group)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio del tablero: contar los tickets: %w", err)
	}
	return groups, nil
}

// countInstantsPerWeek streams the instants one series holds inside the window and
// counts them per bucket, WITHOUT storing the rows: the projection is one text
// column and the memory held is the bucket map.
//
// The bucket is decided by comparing instants against the window's own boundaries
// (bounds[i] <= instant < bounds[i+1]) and never by formatting a date in SQL: the
// boundaries are local midnights in the business zone, so the decision is exact
// around a DST transition and around local midnight of a Sunday, which is the whole
// point of this slice.
func (r *ReportsRepo) countInstantsPerWeek(ctx context.Context, statement string, bounds []time.Time) (map[int]int, error) {
	// The column holds canonical UTC text, so the bounds travel in the same shape:
	// the comparison the range scan makes is the byte comparison the index orders.
	first := bounds[0].UTC().Format(domain.InstantLayout)
	last := bounds[len(bounds)-1].UTC().Format(domain.InstantLayout)

	rows, err := r.db.QueryContext(ctx, statement, first, last)
	if err != nil {
		return nil, fmt.Errorf("repositorio del tablero: leer la tendencia semanal: %w", err)
	}
	defer func() { _ = rows.Close() }()

	counts := make(map[int]int, len(bounds))
	for rows.Next() {
		var stored string
		if err := rows.Scan(&stored); err != nil {
			return nil, fmt.Errorf("repositorio del tablero: leer un instante de la tendencia: %w", err)
		}
		instant, err := time.Parse(domain.InstantLayout, stored)
		if err != nil {
			// A row whose instant is not canonical cannot be placed in a week
			// without guessing which moment it meant, and guessing is how a trend
			// silently lies. The adapter reports it instead of dropping the row.
			return nil, fmt.Errorf(
				"repositorio del tablero: el instante %q de la tabla de tickets no está en la forma canónica %q: %w",
				stored, domain.InstantLayout, err)
		}

		// The first boundary after the instant opens the bucket the instant does NOT
		// belong to; the bucket is the one before it.
		index := sort.Search(len(bounds), func(i int) bool { return bounds[i].After(instant) }) - 1
		if index < 0 || index >= len(bounds)-1 {
			return nil, fmt.Errorf(
				"repositorio del tablero: el instante %q quedó fuera de la ventana de la tendencia (límites %s..%s)",
				stored, first, last)
		}
		counts[index]++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio del tablero: leer la tendencia semanal: %w", err)
	}
	return counts, nil
}

// weeklyBounds validates the trend query and returns the Weeks+1 local midnights
// that delimit its weeks.
//
// The boundaries are advanced with AddDate over the CALENDAR, so a DST transition
// inside the window moves the wall clock of every later Monday with the business's
// own rules rather than by a fixed 168-hour step.
func weeklyBounds(query domain.WeeklyActivityQuery) ([]time.Time, error) {
	if query.Location == nil {
		return nil, errors.New("repositorio del tablero: la tendencia semanal requiere la zona horaria del negocio")
	}
	if query.Weeks < 1 || query.Weeks > domain.MaxReportWeeks {
		return nil, fmt.Errorf(
			"repositorio del tablero: la tendencia semanal pide %d semanas, el rango admitido es 1..%d",
			query.Weeks, domain.MaxReportWeeks)
	}

	// From must already BE the local Monday that opens the window: the adapter never
	// widens or shifts a window it was given, because a partial first week would
	// render as a drop the business did not have.
	first := domain.WeekStart(query.From, query.Location)
	if !first.Equal(query.From) {
		return nil, fmt.Errorf(
			"repositorio del tablero: la tendencia semanal debe empezar en el lunes local %s (%s), recibió %s",
			first.Format(domain.WeekDateLayout), query.Location, query.From.In(query.Location).Format(time.RFC3339))
	}

	bounds := make([]time.Time, 0, query.Weeks+1)
	for index := 0; index <= query.Weeks; index++ {
		bounds = append(bounds, first.AddDate(0, 0, 7*index))
	}
	return bounds, nil
}

// requireReportInstant rejects a comparison instant that is not in the canonical
// stored shape. The overdue predicate compares stored TEXT, so another spelling of
// the same moment (an offset, no fraction) would compare as a different one.
func requireReportInstant(now string) error {
	if !domain.IsCanonicalInstant(now) {
		return fmt.Errorf(
			"repositorio del tablero: el instante de corte %q no está en la forma canónica %q",
			now, domain.InstantLayout)
	}
	return nil
}
