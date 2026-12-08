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
// the three reads of domain.DashboardStore, four statements — the weekly trend reads
// its two series (created, closed) with one range scan each, and the two overdue
// tables come out of ONE cross-tab scan (see countOverdueTickets).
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
// column — the instant — and the bucket is decided per row against the window's
// own boundaries (weeklyBounds), which are its local Mondays: a ticket created
// Sunday 22:00 in the business zone belongs to the earlier local week even though
// UTC already calls it Monday.
//
// # Why the instants are compared as TEXT and no longer parsed
//
// Every returned instant used to be parsed with time.Parse(domain.InstantLayout) and
// compared as a time.Time. The parse is gone: the stored text is compared against the
// window's boundaries ALREADY FORMATTED as canonical text (weeklyBoundTexts).
//
// That is an instant comparison by construction, and the construction is the schema's
// own design property (internal/db/schema.go, timestampDefault): the timestamp format
// is 2006-01-02T15:04:05.000Z — fixed width, UTC, trailing Z — so LEXICOGRAPHIC ORDER
// EQUALS CHRONOLOGICAL ORDER. Two values in that shape are ordered by the moments they
// name, and no two of them need a parser to say which came first. The instants in the
// columns are written by the schema DEFAULT and by writes that accept nothing but the
// canonical shape (domain.NormalizeInstant at the boundary, validateInstant in this
// adapter), never by hand.
//
// Why this is the right lever and not a shortcut:
//
//   - The parse cost ~25 ms of the trend's ~71 ms at the 26-week window (the profile
//     is quoted below), to decide something the bytes already carry: a bound formatted
//     the same way answers the same question from the same bytes.
//   - Text comparison DEGRADES GRACEFULLY where the parse failed CLOSED. A row in
//     another spelling — a direct SQL write, a dump restored by hand — used to return
//     an error and take the WHOLE screen down, because a dashboard is one read. Such a
//     row is now skipped: it is counted in no week and the rest of the trend is still
//     reported (see countInstantsPerWeek). A trend over the rows the adapter can place
//     is a smaller truth than no trend at all.
//
// MEASURED cost (BenchmarkWeeklyTicketActivity, this file's test neighbour): with the
// strict parse, a 26-week window over the declared ceiling (100k tickets, a third of them
// closed inside the window) cost 73.5 ms, of which ~48 ms was the row pipeline itself
// (database/sql scan of ~133k instants through a covering index) and ~25 ms the parse.
// With the comparison the same window costs 52.8 ms per operation, and the volume probe
// (internal/db/volume_test.go) measured 50.6–57.9 ms over ten runs where the same ten runs
// cost 71.5–78.0 ms with the parse: the shape check below costs ~2–3 ms of the ~25 ms the
// parse did, so the 26-week dashboard went from 195.8–211.6 ms to 174.6–181.3 ms and now
// sits inside the 200 ms budget on every run instead of most of them.
//
// # Why the two overdue tables are ONE statement (T8 S5)
//
// They are one question with two labels: identical predicate, and only the GROUP BY
// differs. Measured apart, the two full scans cost 57.8 ms and 42.7 ms over 100k
// tickets — 100.5 ms for the same rows read twice — so the adapter groups by
// (type, area) in one pass and folds the cross-tab into the two tables in memory.
// Measured on the whole dashboard at the 26-week ceiling: 219.1 ms before, ~195 ms after
// (internal/db/volume_test.go, T8 S5). The fold bought ~22 ms and not the ~43 the double
// scan suggested — the cross-tab's group key is the pair, wider than either single-key
// grouping — so the screen sat a few milliseconds under the declared 200 ms and crossed it
// on roughly one run in five. The lever that closed that gap is the trend's comparison
// (see above), not this statement.
// The fold is cheap by construction: tickets are many, labels are few (a handful of
// types times a handful of areas), so the maps and the sort that order the buckets
// cost nothing next to the second scan.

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

	// countOverdueTickets is the SLA number of the dashboard: the open tickets whose
	// stored deadline has passed, grouped by ticket type name AND by area name in one
	// pass. The predicate is the sweep's (selectOverdueTickets in
	// internal/repository/alerts.go), so the dashboard and the `overdue` alert cannot
	// tell two different stories about the same ticket.
	//
	// The grouping key is the PAIR (type, area) and there is deliberately no ORDER BY:
	// neither table's order (count descending, then name) is an order of these rows —
	// a type's total is spread over one row per area it holds — so the adapter sorts
	// the folded buckets in Go instead (foldedGroups). COALESCE folds the NULL area into
	// the empty label the port documents: a ticket in no queue is still overdue, and
	// hiding it would make the area table disagree with the type table.
	countOverdueTickets = `
SELECT tt.name, COALESCE(a.name, ''), COUNT(*)
FROM tickets t
JOIN ticket_types tt ON tt.id = t.ticket_type_id
LEFT JOIN areas a ON a.id = t.area_id
WHERE ` + ticketIsOpen + `
  AND t.deadline_at IS NOT NULL
  AND t.deadline_at < ?
GROUP BY tt.name, COALESCE(a.name, '')`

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

// CountOverdueTickets returns the overdue open tickets grouped by ticket type name
// and by area name, compared against the canonical instant now.
func (r *ReportsRepo) CountOverdueTickets(ctx context.Context, now string) (domain.OverdueTickets, error) {
	if err := requireReportInstant(now); err != nil {
		return domain.OverdueTickets{}, err
	}

	rows, err := r.db.QueryContext(ctx, countOverdueTickets, now)
	if err != nil {
		return domain.OverdueTickets{}, fmt.Errorf("repositorio del tablero: contar los tickets vencidos: %w", err)
	}
	defer func() { _ = rows.Close() }()

	// One cross-tab row per (type, area) pair that holds tickets: the same count feeds
	// both tables, which is what keeps their totals equal by construction instead of by
	// two statements agreeing.
	byType := make(map[string]int, 8)
	byArea := make(map[string]int, 8)
	for rows.Next() {
		var typeName, areaName string
		var count int
		if err := rows.Scan(&typeName, &areaName, &count); err != nil {
			return domain.OverdueTickets{}, fmt.Errorf("repositorio del tablero: leer un grupo vencido: %w", err)
		}
		byType[typeName] += count
		byArea[areaName] += count
	}
	if err := rows.Err(); err != nil {
		return domain.OverdueTickets{}, fmt.Errorf("repositorio del tablero: contar los tickets vencidos: %w", err)
	}

	return domain.OverdueTickets{
		ByType: foldedGroups(byType),
		ByArea: foldedGroups(byArea),
	}, nil
}

// foldedGroups turns one label→count map into the buckets the port documents — count
// descending, then name ascending — and never returns nil: an empty database renders an
// empty table, and a nil slice and an empty one are the same table with a different
// amount of work for the screen.
//
// The order is built here and not by the statement because it is an order of the FOLDED
// labels: a type's total is spread over one row per area it holds, so no ORDER BY of the
// cross-tab rows names the order of the sum. Sorting the few labels in Go is the cheap
// half of the trade the second scan was paying for.
func foldedGroups(counts map[string]int) []domain.CountedGroup {
	groups := make([]domain.CountedGroup, 0, len(counts))
	for name, count := range counts {
		groups = append(groups, domain.CountedGroup{Name: name, Count: count})
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Count != groups[j].Count {
			return groups[i].Count > groups[j].Count
		}
		return groups[i].Name < groups[j].Name
	})
	return groups
}

// WeeklyTicketActivity returns the weeks of the window that hold at least one
// created or closed ticket, ascending by week.
func (r *ReportsRepo) WeeklyTicketActivity(ctx context.Context, query domain.WeeklyActivityQuery) ([]domain.WeeklyActivity, error) {
	bounds, err := weeklyBounds(query)
	if err != nil {
		return nil, err
	}

	// The window's boundaries travel in the shape the columns hold, converted ONCE per
	// read and shared by both series: from here on, placing a row is a byte comparison
	// (see weeklyBoundTexts for why that is exact).
	boundTexts := weeklyBoundTexts(bounds)

	created, err := r.countInstantsPerWeek(ctx, selectCreatedInstants, boundTexts)
	if err != nil {
		return nil, err
	}
	closed, err := r.countInstantsPerWeek(ctx, selectClosedInstants, boundTexts)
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
// counts them per bucket, WITHOUT storing the rows: the projection is one text column
// and the memory held is the bucket map.
//
// The bucket is decided by comparing the stored text against the window's boundary
// texts (boundTexts[i] <= instant < boundTexts[i+1]) and never by formatting a date in
// SQL: the boundaries are local midnights in the business zone, so the decision is exact
// around a DST transition and around local midnight of a Sunday, which is the whole
// point of this slice. The comparison is a valid instant comparison because both sides
// are in domain.InstantLayout — fixed width, UTC — where lexicographic order equals
// chronological order (the schema states the property).
//
// A row whose text is NOT in the canonical shape is SKIPPED: counted in no week, and not
// an error. That is the trade this comparison makes against the strict parse it
// replaced, which returned an error and took the screen down with it. The read is a
// measurement of the weeks, not an accounting of every row: a row the adapter cannot
// place is left out, silently, and the trend still answers for the rest. The behaviour is
// pinned by TestReportsWeeklyActivitySkipsANonCanonicalInstant.
func (r *ReportsRepo) countInstantsPerWeek(ctx context.Context, statement string, boundTexts []string) (map[int]int, error) {
	// The column holds canonical UTC text, so the bounds travel in the same shape: the
	// comparison the range scan makes is the byte comparison the index orders.
	first, last := boundTexts[0], boundTexts[len(boundTexts)-1]

	rows, err := r.db.QueryContext(ctx, statement, first, last)
	if err != nil {
		return nil, fmt.Errorf("repositorio del tablero: leer la tendencia semanal: %w", err)
	}
	defer func() { _ = rows.Close() }()

	counts := make(map[int]int, len(boundTexts))
	for rows.Next() {
		var stored string
		if err := rows.Scan(&stored); err != nil {
			return nil, fmt.Errorf("repositorio del tablero: leer un instante de la tendencia: %w", err)
		}
		if !isCanonicalInstantText(stored) {
			continue
		}

		// The first boundary the instant does not reach opens the bucket the instant does
		// NOT belong to; the bucket is the one before it.
		index := sort.Search(len(boundTexts), func(i int) bool { return boundTexts[i] > stored }) - 1
		if index < 0 || index >= len(boundTexts)-1 {
			// Unreachable while the statement bounds the range with the same two texts,
			// and skipped rather than raised for the reason the canonicality check is: a
			// row the window cannot place must not take the screen down.
			continue
		}
		counts[index]++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio del tablero: leer la tendencia semanal: %w", err)
	}
	return counts, nil
}

// weeklyBoundTexts formats the window's local Monday midnights as the canonical stored
// instant text — the ONLY conversion the placement of a whole series needs.
//
// The substitution is exact and not an approximation: domain.InstantLayout is fixed width
// and always UTC (trailing Z, millisecond fraction), which is the shape in which
// lexicographic order equals chronological order — the design property the schema states
// (timestampDefault). Comparing two of these texts compares the moments they name, so a
// row is placed by the same byte order the index already uses to bound the range.
func weeklyBoundTexts(bounds []time.Time) []string {
	texts := make([]string, len(bounds))
	for index, bound := range bounds {
		texts[index] = bound.UTC().Format(domain.InstantLayout)
	}
	return texts
}

// canonicalInstantWidth is the fixed width of domain.InstantLayout. Half of what makes a
// text comparison a chronological one is that width; the other half is the punctuation in
// its positions.
const canonicalInstantWidth = len(domain.InstantLayout)

// canonicalInstantDigits are the positions of domain.InstantLayout that hold a decimal
// digit. The rest are its separators — '-' at 4 and 7, 'T' at 10, ':' at 13 and 16, '.' at
// 19 — and the trailing 'Z' at 23.
var canonicalInstantDigits = [...]int{0, 1, 2, 3, 5, 6, 8, 9, 11, 12, 14, 15, 17, 18, 20, 21, 22}

// isCanonicalInstantText reports whether stored is in the canonical stored shape, WITHOUT
// parsing it: a structural check of width and punctuation, not a time.Parse.
//
// It exists because the trend places rows by comparing text, so a row in another spelling
// is not a slower row but an UNPLACEABLE one: "2026-03-08 22:00:00" and
// "2026-03-08T22:00:00.000Z" are the same second written differently and sort apart, and
// "2026-03-08T22:00:00-03:00" names a different moment altogether. Deciding that by
// parsing every row is exactly what this change removed; deciding it by shape is what 24
// bytes cost.
//
// What it does NOT do is validate the moment (month 13, hour 25): no writer of the product
// can produce such a value — the schema DEFAULT formats 'now', every instant that arrives
// from outside is normalized by domain.NormalizeInstant, and the adapter rejects a
// transition whose instant is not canonical before it writes it (validateInstant) — and a
// hand-written row that keeps the shape is placed by the same byte order as every other
// row instead of failing the read.
func isCanonicalInstantText(stored string) bool {
	if len(stored) != canonicalInstantWidth {
		return false
	}
	if stored[4] != '-' || stored[7] != '-' || stored[10] != 'T' ||
		stored[13] != ':' || stored[16] != ':' || stored[19] != '.' || stored[23] != 'Z' {
		return false
	}
	for _, position := range canonicalInstantDigits {
		if digit := stored[position]; digit < '0' || digit > '9' {
			return false
		}
	}
	return true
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
