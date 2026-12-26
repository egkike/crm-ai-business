package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of RF12's loyalty report (F5 T2, specs S1/S3/S7 of
// odd/tasks/loyalty-alerts.md): the clients who came back inside a window of weeks, and the
// ranking of consumption — both carrying the TWO measures decision L7 declares, tickets
// (contact) and bookings (actual use of the service).
//
// It decides nothing. The window is the trend's (loyaltyBounds shares activityWindowBounds with
// weeklyBounds, so the Monday rule, the zone requirement and the ceiling have ONE implementation in
// this package, while the rejection names this screen — R3-001 of review-2de1e4cc9f8d048f), the
// counts are COUNT(*) over the two tables, and the order is the port's
// (domain.LoyaltyStore: bookings descending, then tickets descending, then client id).
//
// # What the two statements say, and why they say it
//
//   - `clients.merged_into IS NULL` in the measured set: an absorbed client (RF3's soft merge)
//     no longer resolves, so it can never be reported. The survivor carries the history that
//     matters — and the merge already re-pointed the tickets and bookings to it, so counting
//     the absorbed row as well would double the survivor's numbers.
//   - Tickets are counted by `tickets.created_at` INSIDE the window: a contact is the moment
//     the client came in, which is what the ticket row was created for. `tickets.updated_at`
//     is the business working on that contact, and it is deliberately NOT the measure here —
//     it belongs to the inactivity rule, which asks "has anything happened with this client".
//   - Bookings are counted by `bookings.starts_at` inside the window and ONLY in state
//     'activa'. The instant names the turn the client actually had, and a cancelled or
//     rescheduled row is not consumption: counting it would tell the owner a client shows up
//     for appointments they called off.
//   - The window bound is the HALF-OPEN interval [From, From + Weeks*7 days), the same one the
//     trend's statements bound, so the last instant a bar of the dashboard would count is the
//     last instant this report counts.
//   - Both counts come back as INTEGER: COUNT(*) is an integer in SQLite and it is scanned
//     into an int, so nothing in the pipeline ever rounds a measure into a float.
//
// # Why the measured set is a CTE
//
// The two reads are the same aggregation with a different WHERE and LIMIT (recurrence filters
// on the threshold, the ranking takes the top rows), so the measures are computed ONCE in
// `client_measures` and both statements read that set. Two copies of the aggregation would be
// two chances for the recurrence table and the ranking to disagree about the same client on
// the same screen — the drift the dashboard avoids by reading its two overdue tables from one
// statement (internal/repository/reports.go).

const (
	// loyaltyClientMeasures is the MEASURED set both loyalty reads share: one row per client
	// that was not absorbed, with its two counts inside the window.
	//
	// The identifier is the phone, or the e-mail when the row has no phone — the port's
	// contract, and the raw value: masking is the application layer's job, because a store that
	// masked could not answer the raw value to any other reader. The empty string an absent
	// pair leaves behind is not an identifier, the same way the column's NULL is not one, so
	// both fall through to the next source.
	//
	// The two LEFT JOINs and their COALESCEs are what keep a client who only books (or only
	// writes) in the set with a zero on the other measure: the recurrence rule is an OR of the
	// two measures, so a client missing from one of the joins is still a candidate.
	loyaltyClientMeasures = `
WITH ticket_counts AS (
    SELECT t.client_id AS client_id, COUNT(*) AS tickets
    FROM tickets t
    WHERE t.created_at >= ? AND t.created_at < ?
    GROUP BY t.client_id
),
booking_counts AS (
    SELECT b.client_id AS client_id, COUNT(*) AS bookings
    FROM bookings b
    WHERE b.state = 'activa'
      AND b.starts_at >= ? AND b.starts_at < ?
    GROUP BY b.client_id
),
client_measures AS (
    SELECT c.id AS client_id,
           COALESCE(NULLIF(c.phone, ''), c.email, '') AS identifier,
           c.display_name AS display_name,
           COALESCE(tk.tickets, 0) AS tickets,
           COALESCE(bk.bookings, 0) AS bookings
    FROM clients c
    LEFT JOIN ticket_counts tk ON tk.client_id = c.id
    LEFT JOIN booking_counts bk ON bk.client_id = c.id
    WHERE c.merged_into IS NULL
)`

	// selectRecurringClients is the recurrence table of the screen: the clients with AT LEAST
	// TWO tickets or AT LEAST TWO bookings inside the window. One contact and one turn is a
	// client who came once, not a client who comes back.
	//
	// The order is the port's — turnos first, then tickets, then id — and it is an ORDER BY and
	// not a sort in Go because the threshold leaves the whole candidate set small (it is a
	// subset of the clients of the window, not of the tickets).
	selectRecurringClients = loyaltyClientMeasures + `
SELECT client_id, identifier, display_name, tickets, bookings
FROM client_measures
WHERE tickets >= 2 OR bookings >= 2
ORDER BY bookings DESC, tickets DESC, client_id ASC`

	// selectTopConsumers is the ranking: the same carriers and the same order, bounded by the
	// caller's limit.
	//
	// A client with NO activity inside the window is excluded: the ranking answers "who
	// consumed most", and a row of zeroes would report a consumer of nothing. It does NOT apply
	// the recurrence threshold — that rule belongs to the recurrence read, and the ranking of a
	// business whose clients all came once is still a ranking.
	//
	// LIMIT is bound (one '?'), never interpolated: the limit is data.
	selectTopConsumers = loyaltyClientMeasures + `
SELECT client_id, identifier, display_name, tickets, bookings
FROM client_measures
WHERE tickets > 0 OR bookings > 0
ORDER BY bookings DESC, tickets DESC, client_id ASC
LIMIT ?`
)

// LoyaltyRepo is the SQLite adapter of RF12's loyalty report (satisfied by
// domain.LoyaltyStore).
type LoyaltyRepo struct {
	db *sql.DB
}

// NewLoyaltyRepo wires the adapter to its database handle. A nil handle is a fail-closed
// configuration error: an adapter without a database can only fail.
func NewLoyaltyRepo(handle *sql.DB) (*LoyaltyRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de fidelización: se requiere una conexión a la base")
	}
	return &LoyaltyRepo{db: handle}, nil
}

// ListRecurringClients returns the clients that came back inside the window, with both counts.
func (r *LoyaltyRepo) ListRecurringClients(ctx context.Context, query domain.WeeklyActivityQuery) ([]domain.ClientActivity, error) {
	opening, closing, err := loyaltyBounds(query)
	if err != nil {
		return nil, err
	}
	return r.listClientActivity(ctx, selectRecurringClients, opening, closing, opening, closing)
}

// ListTopConsumers returns the ranking of consumption inside the window, bounded to limit rows.
func (r *LoyaltyRepo) ListTopConsumers(ctx context.Context, query domain.WeeklyActivityQuery, limit int) ([]domain.ClientActivity, error) {
	// The ceiling is checked before the window: a non-positive limit is not a request this
	// method can honour, and an unbounded read of every client of the business is not a
	// ranking (the same rule the other limited reads of this package apply). The refusal is
	// the port's business rejection — a *domain.SemanticError (backlog row R3-002 of
	// review-2de1e4cc9f8d048f) — so it crosses the use case bare instead of collapsing into a
	// generic 500 at the panel.
	if limit < 1 {
		return nil, domain.NewSemanticError(domain.CodeInvalidReportLimit, fmt.Sprintf(
			"el ranking de consumo requiere un límite mayor que cero; se recibió %d.", limit))
	}
	opening, closing, err := loyaltyBounds(query)
	if err != nil {
		return nil, err
	}
	return r.listClientActivity(ctx, selectTopConsumers, opening, closing, opening, closing, limit)
}

// listClientActivity runs one of the two loyalty statements and fills the carriers in the order
// the statement produced, which is the port's order.
//
// The four window arguments travel in the shape the columns hold (canonical UTC text), so the
// range scan compares bytes against an index and no value is ever parsed or formatted per row:
// the counts are the database's.
func (r *LoyaltyRepo) listClientActivity(ctx context.Context, statement string, args ...any) ([]domain.ClientActivity, error) {
	rows, err := r.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("repositorio de fidelización: leer la actividad de los clientes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	activity := make([]domain.ClientActivity, 0, 16)
	for rows.Next() {
		var client domain.ClientActivity
		if err := rows.Scan(&client.ClientID, &client.Identifier, &client.DisplayName,
			&client.Tickets, &client.Bookings); err != nil {
			return nil, fmt.Errorf("repositorio de fidelización: leer una fila de actividad: %w", err)
		}
		activity = append(activity, client)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de fidelización: leer la actividad de los clientes: %w", err)
	}
	return activity, nil
}

// loyaltyBounds validates the window and returns its two edges as the canonical instant text
// the columns hold: the inclusive opening and the EXCLUSIVE closing.
//
// The validation is shared with the trend through activityWindowBounds — a local Monday, no
// silent UTC default, and the declared ceiling (domain.MaxReportWeeks) — but the rejection is
// phrased for THIS screen (backlog row R3-001 of review-2de1e4cc9f8d048f): a reader of the
// loyalty report must never receive a sentence about «la tendencia semanal». The path is
// unreachable from the production wiring, which is why the adapter-level suite pins the
// wording. The loyalty report derives its own window, so an invalid one is a wiring defect of
// the application layer, never a value a person typed.
//
// The closing edge is the boundary AFTER the last week (Weeks+1 of them), which is what makes
// the interval half-open: a booking that starts exactly at the closing Monday belongs to the
// NEXT window, exactly as the trend's last bar does.
func loyaltyBounds(query domain.WeeklyActivityQuery) (opening, closing string, err error) {
	bounds, err := activityWindowBounds(query, "repositorio de fidelización", "el reporte de fidelización")
	if err != nil {
		return "", "", err
	}
	return bounds[0].UTC().Format(domain.InstantLayout),
		bounds[len(bounds)-1].UTC().Format(domain.InstantLayout), nil
}
