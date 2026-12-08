package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
)

// This file is the persistence adapter of RF5 (tickets con historial auditable):
// the ticket rows and the append-only ticket_events. It decides nothing — it
// stores the validated rows it is given, applies the guarded state change and
// reports what it found.

// The ticket statements. Each one is a constant, parameterized with '?', and no
// caller value ever reaches the SQL text.
const (
	// insertTicket resolves the ticket type by NAME while it inserts. The engine
	// addresses a type by name (the configuration is keyed by name), so the use
	// case never handles the type's internal UUID; a name no row carries inserts
	// nothing, which the adapter reports instead of writing a ticket whose type
	// does not exist.
	insertTicket = `
INSERT INTO tickets (id, ticket_type_id, client_id, state, area_id, deadline_at, created_at, updated_at)
SELECT ?, tt.id, ?, ?, ?, ?, ?, ? FROM ticket_types tt WHERE tt.name = ?`

	// ticketColumns is the projection every ticket read shares, so the carrier is
	// filled by one scan helper and cannot drift between queries. It joins the
	// type for its NAME: that is the key the workflow engine loads the config by.
	ticketColumns = `t.id, t.ticket_type_id, tt.name, t.client_id, t.state, t.assigned_to, ` +
		`t.area_id, t.deadline_at, t.closed_at, t.created_at, t.updated_at`

	// ticketSource is the qualified FROM every ticket read shares.
	ticketSource = ` FROM tickets t JOIN ticket_types tt ON tt.id = t.ticket_type_id`

	selectTicketByID = `SELECT ` + ticketColumns + ticketSource + ` WHERE t.id = ?`

	// ticketIsOpen is the configuration-derived definition of "open": a ticket is
	// open while its current state has at least one outgoing transition. It is
	// the SQL form of domain.WorkflowConfig.IsTerminal (terminal = no outgoing
	// transition), which is why the closed semantics survive the death of the
	// fixed vocabulary (rider R3-001): nothing here names a state, so a renamed or
	// reconfigured terminal state is picked up without touching a statement.
	//
	// It is a non-correlated set membership: the pair (type, state) is looked up
	// against the configured transitions as one IN-operator probe per candidate
	// row, instead of a correlated EXISTS sub-plan per row. Measured at the
	// declared ceiling (10k clients / 100k tickets) the business listing answers in
	// ~90ms median (budget 200ms; ~122ms under -race), against the ~59ms of the
	// retired `state <> 'cerrado'` literal: the difference is the cost of asking
	// the CONFIGURATION instead of a constant, and it stays inside the budget the
	// F1 index earned. If a future phase needs that margin back, the lever is the
	// statement's mixed-direction ORDER BY (which forces the whole candidate set
	// through a temp B-tree before LIMIT), not the rule itself.
	//
	// F4 T8 pulled that lever (selectTickets: the page is decided on `tickets`
	// alone and the type name is joined on the decided page), because the board's
	// list-with-count at the declared ceiling crossed the 200ms budget on a slower
	// runner. Measured with this rule untouched: 138-146 ms for the page read
	// before, 75 ms after. The rule is exactly what it was.
	//
	// The sentence is fail-closed in the direction that matters: a type with no
	// transitions declares no open state, so its tickets read as closed and
	// accept no activity instead of accepting everything.
	ticketIsOpen = `(t.ticket_type_id, t.state) IN ` +
		`(SELECT ticket_type_id, from_state FROM ticket_transitions)`

	// canonicalInstantLayout is the exact form the ticket timestamp columns carry
	// (UTC, milliseconds, literal Z). The adapter validates the instant it is given
	// against it because the column is bound verbatim: a non-canonical string would be
	// stored as-is and later compared lexicographically by the scheduler.
	canonicalInstantLayout = "2006-01-02T15:04:05.000Z"

	// ticketBoardFilters is the WHERE fragment the panel's board adds on top of
	// the visibility predicate (odd/tasks/internal-panel.md B3). It is ONE constant
	// shared by the page read and the count read for two reasons:
	//
	//   - B4: "el conteo ... es el total del mismo predicado". A second copy of the
	//     clause is a second chance for the header to disagree with the page, so
	//     both statements are built from the same text.
	//   - B3: "el filtro compone con la visibilidad, nunca la reemplaza". The
	//     fragment is APPENDED after the closed and visibility predicates and it
	//     only ever ANDs: a filter can remove rows the caller may see and can never
	//     produce a row the visibility clause excluded.
	//
	// Every clause is BOUND, in declaration order, and an empty value is "no
	// filter": no caller input shapes SQL text, and a value that matches no row is
	// an empty board instead of an error (B3). The assignee key is two clauses
	// because it has two mutually exclusive shapes; both empty means "any
	// assignee", and the use case rejects the contradictory pair before it gets
	// here (its intersection would be empty, never wider).
	ticketBoardFilters = `
  AND (? = '' OR t.area_id = ?)
  AND (? = '' OR t.state = ?)
  AND (? = 1 OR t.assigned_to IS NULL)
  AND (? = '' OR t.assigned_to = ?)`

	// ticketPageOrder is the order the board renders. It is ONE constant because
	// selectTickets now applies it TWICE — inside the CTE that decides the page
	// and again on the rows the outer read renders — and two copies of the order
	// is exactly the drift that would make the second half disagree with the page
	// the first half chose. selectTicketsByClient keeps the same order for its own
	// page, so "the list order" has a single definition.
	ticketPageOrder = `
ORDER BY t.updated_at DESC, t.id`

	// selectTickets is the single list statement of both views. Its filters are
	// BOUND, not built: an empty client filter means "every client" and
	// includeClosed=false means "open conversations only", so one statement serves
	// the client view and the internal queue without a second dialect of SQL.
	//
	// It is one statement with TWO halves, and the split is the scale lever this
	// file's ticketIsOpen note predicted ("the statement's mixed-direction ORDER BY
	// ... not the rule itself"). The page is DECIDED by the CTE, which reads
	// `tickets` alone, and RENDERED by the outer read, which fetches the decided
	// rows by primary key and joins their type name.
	//
	// Why the split: (updated_at DESC, id ASC) is not an index order —
	// tickets_activity_idx carries both columns ASCENDING — so SQLite sorts the
	// whole candidate set through a temp B-tree before LIMIT, as it always did.
	// What the join changed was WHAT the sorter holds: joined before the sort,
	// every candidate row is materialized with its type name. Measured at the
	// declared ceiling (100k tickets, two open rows in three, pure-Go driver):
	// joined-then-sorted 138.1-145.9 ms; deciding the page on `tickets` alone
	// 75.0-75.5 ms, for the same page of the same rows. The CTE stays a separate
	// phase (EXPLAIN QUERY PLAN shows it as a CO-ROUTINE that sorts before the join;
	// a LIMIT is not flattened into the outer query), so the outer read touches
	// `limit` rows instead of the whole candidate set.
	//
	// The outer ORDER BY is not redundant: SQLite promises nothing about the order
	// of a result it did not sort, and the board's order is part of its contract
	// (domain, B8). Sorting the decided page is a temp B-tree of `limit` rows.
	//
	// The outer join cannot drop a decided row: ticket_type_id is NOT NULL
	// REFERENCES ticket_types (id) ON DELETE RESTRICT and the adapter refuses to
	// create a ticket whose type does not exist (CreateTicket's RowsAffected
	// check), so the join is 1:1 and the page renders exactly the rows it decided.
	selectTickets = `
WITH page AS (
SELECT t.id AS id
FROM tickets t
WHERE (? = 1 OR ` + ticketIsOpen + `)
  AND (? = 1 OR t.assigned_to IS NULL OR t.assigned_to = ?)` + ticketBoardFilters + ticketPageOrder + `
LIMIT ? OFFSET ?
)
SELECT ` + ticketColumns + `
FROM page
JOIN tickets t ON t.id = page.id
JOIN ticket_types tt ON tt.id = t.ticket_type_id` + ticketPageOrder

	// countTickets answers the board's header: how many tickets the SAME predicate
	// of selectTickets matches (B4). It is that WHERE minus the page, built from
	// the same constants so the count cannot drift from the page it counts.
	countTickets = `
SELECT COUNT(*)
FROM tickets t JOIN ticket_types tt ON tt.id = t.ticket_type_id
WHERE (? = 1 OR ` + ticketIsOpen + `)
  AND (? = 1 OR t.assigned_to IS NULL OR t.assigned_to = ?)` + ticketBoardFilters

	// selectTicketsByClient is the client view as its own statement. It is not a
	// second dialect of SQL for style's sake: the `(? = '' OR client_id = ?)`
	// disjunct of the old single statement made SQLite skip the
	// tickets_activity_idx seek, which at the declared ceiling (100k tickets)
	// measured 2.4s instrumented against a 200ms budget. Split, the client view
	// seeks by client_id and the business view walks the activity index.
	selectTicketsByClient = `
SELECT ` + ticketColumns + ticketSource + `
WHERE t.client_id = ?
  AND (? = 1 OR ` + ticketIsOpen + `)
  AND (? = 1 OR t.assigned_to IS NULL OR t.assigned_to = ?)` + ticketPageOrder + `
LIMIT ? OFFSET ?`

	// countTicketsByClient is the count of the client view: the companion of
	// selectTicketsByClient, split for the same index reason. The board filters do
	// NOT reach it, because they are the team board's and the client view carries
	// none — queryTickets refuses the combination instead of silently ignoring a
	// filter a caller believed it applied.
	countTicketsByClient = `
SELECT COUNT(*)
FROM tickets t JOIN ticket_types tt ON tt.id = t.ticket_type_id
WHERE t.client_id = ?
  AND (? = 1 OR ` + ticketIsOpen + `)
  AND (? = 1 OR t.assigned_to IS NULL OR t.assigned_to = ?)`

	// countTicketsByState answers "how many tickets sit in each state of this
	// type?". It is the read behind the fail-closed config save (rider R4-001): a
	// save that dropped a state with tickets in it would leave those tickets in a
	// state their type no longer declares, and the engine reads an undeclared state
	// as terminal (domain.WorkflowConfig.IsTerminal) — a conversation closed by a
	// configuration edit, with no configured way back.
	countTicketsByState = `
SELECT t.state, COUNT(*)
FROM tickets t
JOIN ticket_types tt ON tt.id = t.ticket_type_id
WHERE tt.name = ?
GROUP BY t.state`

	// updateTicketStateGuarded is the single transition write. The `state = ?`
	// predicate is the guard: the row is only changed if it is still in the state
	// the use case read, so two concurrent actors cannot silently overwrite each
	// other's transition (the loser gets found=false and a semantic rejection).
	//
	// The three computed columns travel with the state because they are functions
	// of the DESTINATION state, and a partial write would leave the scheduler
	// reading a deadline that belongs to the previous state:
	//
	//   - deadline_at is the destination's computed deadline (NULL when the state
	//     declares none, which also CLEARS the previous one).
	//   - closed_at is stamped when the destination is terminal in the type's
	//     config; it is never cleared, because a terminal state has no outgoing
	//     transition by definition, so no configured transition leaves it.
	//   - assigned_to is rewritten only by the round-robin rule (an empty value
	//     leaves the assignment as it is: an area without members assigns nobody
	//     and the ticket stays in its queue).
	updateTicketStateGuarded = `
UPDATE tickets
SET state = ?,
    deadline_at = ?,
    closed_at = CASE WHEN ? = 1 THEN ? ELSE closed_at END,
    assigned_to = CASE WHEN ? = '' THEN assigned_to ELSE ? END,
    updated_at = ?
WHERE id = ? AND state = ?`

	// touchTicket records activity on the ticket. It does not change the state:
	// the inactivity clock of the F2 scheduler reads updated_at, and a note has to
	// reset it.
	touchTicket = `
UPDATE tickets
SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ?`

	// takeUnassignedTicket is the self-assignment of RF9 ("tomar un ticket no
	// asignado de su área", odd/tasks/internal-panel.md B2). The
	// `assigned_to IS NULL` predicate IS the guard, and it is the whole reason this
	// is one statement instead of read-then-write: the database decides who won, so
	// two people pressing "tomar" on the same ticket produce one assignment and one
	// RowsAffected = 0 — never two assignments, and never an overwrite of the person
	// who was there first.
	takeUnassignedTicket = `
UPDATE tickets
SET assigned_to = ?, updated_at = ?
WHERE id = ? AND assigned_to IS NULL`

	// assignTicketTo writes the assignee an owner/admin chose (B2: "asignar |
	// owner, admin | cuenta interna activa; nunca un cliente"). The use case has
	// already refused every ineligible target, so the only thing left to guard is
	// the ROW: `WHERE id = ?` makes RowsAffected = 0 mean "no ticket carries that
	// id" and nothing else. There is no assignment predicate on purpose —
	// reassignment is a legitimate owner/admin action, and assigning the account that
	// already holds the ticket is a no-op that still audits the call.
	assignTicketTo = `
UPDATE tickets
SET assigned_to = ?, updated_at = ?
WHERE id = ?`

	// accountEligibility reads the standing of one accounts row for an assignment
	// (B2). It is one primary-key read of the two columns the decision needs; the
	// adapter decides nothing about them, it reports role and is_active verbatim so
	// the use case can phrase the Spanish rejection.
	accountEligibility = `SELECT role, is_active FROM accounts WHERE id = ?`

	// touchOpenTicket records activity ONLY while the ticket is open. The guard is
	// ticketIsOpen against the row being updated — spelled with the table name
	// because an UPDATE has no alias here and the sub-select's own columns would
	// otherwise shadow the row: the message of a conversation lands on an open
	// ticket or it lands nowhere (a closed conversation is reopened by opening a
	// new ticket, RF5). RowsAffected = 0 is therefore "the guard refused", exactly
	// like updateTicketStateGuarded.
	touchOpenTicket = `
UPDATE tickets
SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ?
  AND (tickets.ticket_type_id, tickets.state) IN
      (SELECT ticket_type_id, from_state FROM ticket_transitions)`

	insertTicketEvent = `
INSERT INTO ticket_events (ticket_id, actor, kind, payload) VALUES (?, ?, ?, ?)`

	ticketEventColumns = `id, ticket_id, actor, kind, payload, created_at`

	// selectTicketEvents orders by the AUTOINCREMENT id: insertion order IS the
	// chronological order of the history (the timestamps are millisecond-precision
	// and can tie).
	selectTicketEvents = `SELECT ` + ticketEventColumns + ` FROM ticket_events WHERE ticket_id = ? ORDER BY id`

	selectTicketEventByID = `SELECT ` + ticketEventColumns + ` FROM ticket_events WHERE id = ?`
)

// emptyEventPayload is the payload of an event that carries no data. The column
// defaults to '{}' and is CHECKed as valid JSON, so the adapter writes the empty
// object instead of an empty string.
const emptyEventPayload = "{}"

// TicketsRepo is the SQLite adapter of the tickets and their history (satisfied
// by usecase.TicketStore).
type TicketsRepo struct {
	db *sql.DB
}

// NewTicketsRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error: an adapter without a database can only fail.
func NewTicketsRepo(handle *sql.DB) (*TicketsRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de tickets: se requiere una conexión a la base")
	}
	return &TicketsRepo{db: handle}, nil
}

// CreateTicket inserts the ticket and its opening event inside one transaction.
//
// Both, or neither: RF5's first acceptance criterion is "queda en el estado
// inicial del tipo ... y un evento de creación auditado", so a ticket without its
// creation event would be a history hole, and an event without its ticket could
// not be stored at all (the FK forbids it).
// validateInstant rejects an instant that is not in the canonical stored form. It runs
// where the value is written, so the guarantee does not rest on every caller being
// careful: the column is bound verbatim and read back lexicographically.
func validateInstant(field, instant string) error {
	parsed, err := time.Parse(canonicalInstantLayout, instant)
	if err != nil || parsed.UTC().Format(canonicalInstantLayout) != instant {
		return fmt.Errorf("repositorio de tickets: %s debe ser un instante canónico (UTC, milisegundos, Z): %q", field, instant)
	}
	return nil
}

func (r *TicketsRepo) CreateTicket(ctx context.Context, ticket dto.NewTicket) error {
	if ticket.At == "" {
		return errors.New("repositorio de tickets: el alta requiere el instante de la operación")
	}
	if err := validateInstant("el alta", ticket.At); err != nil {
		return err
	}
	if err := validateNewTicket(ticket); err != nil {
		return err
	}
	payload, err := eventPayload(ticket.OpeningEvent.Payload)
	if err != nil {
		return err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("repositorio de tickets: abrir la transacción: %w", err)
	}
	// Rollback after a failed statement and after a successful commit (where it
	// answers sql.ErrTxDone) — the deferred call is the leak guard, not the
	// control flow.
	defer func() { _ = tx.Rollback() }()

	inserted, err := tx.ExecContext(ctx, insertTicket,
		ticket.ID,
		ticket.ClientID,
		string(ticket.State),
		nullText(ticket.AreaID),
		nullText(ticket.DeadlineAt),
		ticket.At,
		ticket.At,
		ticket.TicketType,
	)
	if err != nil {
		return fmt.Errorf("repositorio de tickets: insertar el ticket: %w", err)
	}
	// INSERT ... SELECT writes nothing when no type carries the name. The use
	// case resolves the config first, so a missing type here is an internal
	// inconsistency, never a business rejection.
	affected, err := inserted.RowsAffected()
	if err != nil {
		return fmt.Errorf("repositorio de tickets: confirmar el alta del ticket: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("repositorio de tickets: el tipo de ticket %q no existe", ticket.TicketType)
	}

	// The event is written against THIS ticket's id: the carrier's own TicketID is
	// ignored, so an event can never be filed under the wrong ticket by a caller
	// mistake.
	if _, err := tx.ExecContext(ctx, insertTicketEvent,
		ticket.ID,
		ticket.OpeningEvent.Actor,
		ticket.OpeningEvent.Kind,
		payload,
	); err != nil {
		return fmt.Errorf("repositorio de tickets: insertar el evento de apertura: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("repositorio de tickets: confirmar el ticket: %w", err)
	}
	return nil
}

// GetTicket returns one stored ticket, or found=false. It is the read that carries
// the state, which is what every use case branches on ("is this ticket closed?").
func (r *TicketsRepo) GetTicket(ctx context.Context, id string) (dto.TicketRecord, bool, error) {
	if id == "" {
		return dto.TicketRecord{}, false, errors.New("repositorio de tickets: se requiere el id del ticket")
	}

	record, err := scanTicket(r.db.QueryRowContext(ctx, selectTicketByID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return dto.TicketRecord{}, false, nil
	}
	if err != nil {
		return dto.TicketRecord{}, false, fmt.Errorf("repositorio de tickets: leer el ticket: %w", err)
	}
	return record, true, nil
}

// ListTickets returns the tickets of the query's filter. For the internal
// queues the query carries the caller's RF8 visibility (dto.TicketVisibility),
// which the WHERE applies as a second bound clause: an unrestricted caller
// (owner/admin) reads the whole business, a bound staff reads the unassigned
// pool plus their own assignments. The board filters (area, state, assignee) are
// ANDed AFTER that clause, so they narrow the visible set and can never widen it.
func (r *TicketsRepo) ListTickets(ctx context.Context, query dto.TicketQuery) ([]dto.TicketRecord, error) {
	return r.queryTickets(ctx, query)
}

// CountTickets counts the tickets the query's predicate matches, PAGELESS: it is
// the total the board's header renders (odd/tasks/internal-panel.md B4: "el
// conteo que muestra el encabezado es el total del mismo predicado, no el de la
// página"), not the size of a page.
//
// It is a second statement and not a `COUNT(*) OVER ()` column on the page read
// because the two answer different questions (a page of rows versus one number)
// and the count must also answer for a page far past the end, where the page read
// returns nothing at all. What must NOT be a second copy is the PREDICATE: both
// reads bind the same argument builders (ticketVisibilityArgs, ticketBoardArgs)
// against the same ticketBoardFilters text, and the equality is pinned by
// TestCountTicketsCountsTheSamePredicate — that is what keeps the header from
// disagreeing with the rows under it.
//
// The RF8 narrowing is part of that shared predicate, so the count can never
// reveal work the list would hide: a staff's header counts that staff's own view.
func (r *TicketsRepo) CountTickets(ctx context.Context, query dto.TicketQuery) (int, error) {
	if err := validateTicketFilters(query); err != nil {
		return 0, err
	}

	statement := countTickets
	args := append(ticketVisibilityArgs(query), ticketBoardArgs(query)...)
	if query.ClientID != "" {
		statement = countTicketsByClient
		args = append([]any{query.ClientID}, ticketVisibilityArgs(query)...)
	}

	var total int
	if err := r.db.QueryRowContext(ctx, statement, args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("repositorio de tickets: contar: %w", err)
	}
	return total, nil
}

// ListTicketsByClient returns the tickets of one client, most recently active
// first. visibility mirrors the RF8 narrowing of ListTickets so an internal
// caller filtering by client stays identity-bound (RF8: "la misma regla aplica
// a las tools MCP de listado"); a client's own list travels unrestricted — the
// use case already bound that page to the caller's own client identity.
func (r *TicketsRepo) ListTicketsByClient(ctx context.Context, clientID string, includeClosed bool, visibility dto.TicketVisibility, limit, offset int) ([]dto.TicketRecord, error) {
	if clientID == "" {
		return nil, errors.New("repositorio de tickets: se requiere el id del cliente")
	}
	return r.queryTickets(ctx, dto.TicketQuery{
		ClientID:      clientID,
		IncludeClosed: includeClosed,
		Visibility:    visibility,
		Limit:         limit,
		Offset:        offset,
	})
}

// validateTicketFilters holds the invariants BOTH ticket reads share, so the page
// and its count accept and refuse the same queries.
//
// The client view carries no board filters, and that is a refusal instead of a
// silent ignore: a caller that asked for one area of one client would otherwise
// read every area of that client while believing it had filtered. Failing closed
// here keeps a wrong answer from being rendered as a right one.
func validateTicketFilters(query dto.TicketQuery) error {
	if query.ClientID != "" && (query.AreaID != "" || query.State != "" || query.AssignedTo != "" || query.UnassignedOnly) {
		return errors.New("repositorio de tickets: los filtros del board no aplican a la vista de un cliente")
	}
	return nil
}

// ticketVisibilityArgs is the argument list of the predicate every ticket read
// shares, in the exact order the statements declare it: the closed flag and the
// RF8 visibility (the flag and its viewer). ONE builder for the page and the count
// is what makes "the same predicate" a fact instead of a promise (B4).
//
// The convention every optional clause here and in ticketBoardArgs follows is
// "1 (or a non-empty value) means the clause is OFF": a filter that arrives empty
// is bound as the value that makes its conjunct true, so it narrows nothing.
func ticketVisibilityArgs(query dto.TicketQuery) []any {
	includeClosedFlag := 0
	if query.IncludeClosed {
		includeClosedFlag = 1
	}

	unrestrictedFlag := 0
	if query.Visibility.Unrestricted {
		unrestrictedFlag = 1
	}

	return []any{includeClosedFlag, unrestrictedFlag, query.Visibility.ViewerID}
}

// ticketBoardArgs is the argument list ticketBoardFilters declares, in declaration
// order: the area, the state and the two assignee shapes.
//
// anyAssigneeFlag is the "clause is off" form of the unassigned clause: it is 1
// unless the caller asked for the unassigned pool, which is the same polarity the
// visibility flags use. Both assignee clauses therefore read the same query from
// two directions without a second dialect of SQL per combination.
func ticketBoardArgs(query dto.TicketQuery) []any {
	anyAssigneeFlag := 1
	if query.UnassignedOnly {
		anyAssigneeFlag = 0
	}

	return []any{
		query.AreaID, query.AreaID,
		query.State, query.State,
		anyAssigneeFlag, query.AssignedTo, query.AssignedTo,
	}
}

// queryTickets runs the shared list statements, split by the same index seek
// they always were. The visibility clause is BOUND, not built: the unrestricted
// flag and the viewer id are placeholders, so no caller input shapes SQL text. The
// board filters are bound the same way and ANDed after it, so they narrow the
// visible set and can never widen it.
func (r *TicketsRepo) queryTickets(ctx context.Context, query dto.TicketQuery) ([]dto.TicketRecord, error) {
	if err := validateTicketFilters(query); err != nil {
		return nil, err
	}
	if query.Limit <= 0 {
		return nil, errors.New("repositorio de tickets: la lista requiere un límite positivo")
	}
	if query.Offset < 0 {
		return nil, errors.New("repositorio de tickets: la lista requiere un desplazamiento no negativo")
	}

	var (
		rows *sql.Rows
		err  error
	)
	if query.ClientID == "" {
		args := append(ticketVisibilityArgs(query), ticketBoardArgs(query)...)
		rows, err = r.db.QueryContext(ctx, selectTickets, append(args, query.Limit, query.Offset)...)
	} else {
		// The client statement declares no board filters (see
		// validateTicketFilters): its argument list is the client id, the shared
		// visibility predicate and the page, in that order.
		args := append([]any{query.ClientID}, ticketVisibilityArgs(query)...)
		rows, err = r.db.QueryContext(ctx, selectTicketsByClient, append(args, query.Limit, query.Offset)...)
	}
	if err != nil {
		return nil, fmt.Errorf("repositorio de tickets: listar: %w", err)
	}
	defer func() { _ = rows.Close() }()

	tickets := make([]dto.TicketRecord, 0, query.Limit)
	for rows.Next() {
		record, err := scanTicket(rows)
		if err != nil {
			return nil, fmt.Errorf("repositorio de tickets: leer resultados: %w", err)
		}
		tickets = append(tickets, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de tickets: leer resultados: %w", err)
	}
	return tickets, nil
}

// TransitionTicket applies the guarded state change and appends its event inside
// one transaction, reporting whether the row was still in transition.From.
//
// The guard is what makes the audit honest under concurrency: a transition that
// no longer applies (another actor moved the ticket) writes nothing at all — no
// state change and no event — instead of recording a from-state that was not the
// real one.
func (r *TicketsRepo) TransitionTicket(ctx context.Context, transition dto.TicketTransition) (bool, error) {
	if transition.At == "" {
		return false, errors.New("repositorio de tickets: la transición requiere el instante de la operación")
	}
	if err := validateInstant("la transición", transition.At); err != nil {
		return false, err
	}
	if err := validateTransition(transition); err != nil {
		return false, err
	}
	payload, err := eventPayload(transition.Event.Payload)
	if err != nil {
		return false, err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("repositorio de tickets: abrir la transición: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	result, err := tx.ExecContext(ctx, updateTicketStateGuarded,
		string(transition.To),
		nullText(transition.DeadlineAt),
		boolFlag(transition.Closes),
		transition.At,
		transition.AssignTo,
		transition.AssignTo,
		transition.At,
		transition.TicketID,
		string(transition.From),
	)
	if err != nil {
		return false, fmt.Errorf("repositorio de tickets: cambiar el estado: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de tickets: confirmar el cambio de estado: %w", err)
	}
	if affected == 0 {
		// The ticket is gone or is no longer in From. Either way the use case owns
		// the Spanish rejection; the adapter only reports the fact, and the
		// deferred rollback discards nothing because nothing was written.
		return false, nil
	}

	if _, err := tx.ExecContext(ctx, insertTicketEvent,
		transition.TicketID,
		transition.Event.Actor,
		transition.Event.Kind,
		payload,
	); err != nil {
		return false, fmt.Errorf("repositorio de tickets: insertar el evento de la transición: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("repositorio de tickets: confirmar la transición: %w", err)
	}
	return true, nil
}

// AppendTicketEvent appends one event and reads it back, so the caller gets the
// database-assigned id and timestamp instead of having to guess them.
//
// There is no update and no delete: the history is append-only (AUTOINCREMENT ids
// guarantee a deleted event's id is never reused, and nothing here ever deletes).
func (r *TicketsRepo) AppendTicketEvent(ctx context.Context, event dto.NewTicketEvent) (dto.TicketEventRecord, error) {
	if err := validateNewEvent(event); err != nil {
		return dto.TicketEventRecord{}, err
	}
	payload, err := eventPayload(event.Payload)
	if err != nil {
		return dto.TicketEventRecord{}, err
	}

	result, err := r.db.ExecContext(ctx, insertTicketEvent,
		event.TicketID,
		event.Actor,
		event.Kind,
		payload,
	)
	if err != nil {
		return dto.TicketEventRecord{}, fmt.Errorf("repositorio de tickets: insertar el evento: %w", err)
	}

	id, err := result.LastInsertId()
	if err != nil {
		return dto.TicketEventRecord{}, fmt.Errorf("repositorio de tickets: leer el id del evento: %w", err)
	}

	record, err := scanTicketEvent(r.db.QueryRowContext(ctx, selectTicketEventByID, id))
	if err != nil {
		return dto.TicketEventRecord{}, fmt.Errorf("repositorio de tickets: leer el evento insertado: %w", err)
	}
	return record, nil
}

// ListTicketEvents returns a ticket's history, oldest first.
func (r *TicketsRepo) ListTicketEvents(ctx context.Context, ticketID string) ([]dto.TicketEventRecord, error) {
	if ticketID == "" {
		return nil, errors.New("repositorio de tickets: se requiere el id del ticket para leer su historial")
	}

	rows, err := r.db.QueryContext(ctx, selectTicketEvents, ticketID)
	if err != nil {
		return nil, fmt.Errorf("repositorio de tickets: leer el historial: %w", err)
	}
	defer func() { _ = rows.Close() }()

	events := make([]dto.TicketEventRecord, 0, 8)
	for rows.Next() {
		record, err := scanTicketEvent(rows)
		if err != nil {
			return nil, fmt.Errorf("repositorio de tickets: leer el historial: %w", err)
		}
		events = append(events, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de tickets: leer el historial: %w", err)
	}
	return events, nil
}

// AddTicketNote appends a note to the ticket's history, moves its activity and
// reads the ticket back, all inside ONE transaction guarded by the ticket still
// being open (review R1-NOTE-RACE / R3-note-nonatomic).
//
// The three steps are one write group for the same reason the creation is: a
// note that is audited while updated_at stays put leaves the F2 inactivity clock
// believing the conversation is idle, and a note written after somebody closed
// the ticket reopens a conversation RF5 closed. The guard is decided by the
// database (`state <> closed`), not by the read the use case already did, so the
// decision and the write cannot interleave with another actor.
//
// It reports found=false when the ticket is gone or is closed: either way nothing
// was written, and the use case owns the Spanish rejection.
func (r *TicketsRepo) AddTicketNote(ctx context.Context, note dto.TicketNoteAppend) (dto.TicketRecord, bool, error) {
	if err := validateNoteAppend(note); err != nil {
		return dto.TicketRecord{}, false, err
	}
	payload, err := eventPayload(note.Event.Payload)
	if err != nil {
		return dto.TicketRecord{}, false, err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return dto.TicketRecord{}, false, fmt.Errorf("repositorio de tickets: abrir la nota: %w", err)
	}
	// The deferred rollback is the leak guard and the atomicity of the failed
	// append: if the event insert fails, the activity touch above it is discarded
	// with the transaction.
	defer func() { _ = tx.Rollback() }()

	activity, err := tx.ExecContext(ctx, touchOpenTicket, note.TicketID)
	if err != nil {
		return dto.TicketRecord{}, false, fmt.Errorf("repositorio de tickets: marcar la actividad de la nota: %w", err)
	}
	opened, err := activity.RowsAffected()
	if err != nil {
		return dto.TicketRecord{}, false, fmt.Errorf("repositorio de tickets: confirmar la actividad de la nota: %w", err)
	}
	if opened == 0 {
		// Closed or gone: nothing was written, so the rollback has nothing to undo.
		return dto.TicketRecord{}, false, nil
	}

	// The event is filed against THIS ticket's id (the carrier's own TicketID is
	// ignored), so a note can never be attached to the wrong history.
	if _, err := tx.ExecContext(ctx, insertTicketEvent,
		note.TicketID,
		note.Event.Actor,
		note.Event.Kind,
		payload,
	); err != nil {
		return dto.TicketRecord{}, false, fmt.Errorf("repositorio de tickets: insertar la nota: %w", err)
	}

	// The readback happens in the same transaction, so the caller gets the ticket
	// as it is after its own note and not as some later writer left it.
	record, err := scanTicket(tx.QueryRowContext(ctx, selectTicketByID, note.TicketID))
	if err != nil {
		return dto.TicketRecord{}, false, fmt.Errorf("repositorio de tickets: leer el ticket anotado: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return dto.TicketRecord{}, false, fmt.Errorf("repositorio de tickets: confirmar la nota: %w", err)
	}
	return record, true, nil
}

// TakeTicket applies the self-assignment of RF9 and appends the event that audits
// it, both inside one transaction guarded by the ticket still being unassigned
// (usecase.TakeTicket).
//
// The guard is decided by the database: RowsAffected = 0 means the ticket is gone
// or somebody else assigned it first, and in that case NOTHING is written — no
// assignment and no event — because a transaction that touched a row it did not
// change would audit an assignment that never happened. The use case owns the
// Spanish rejection.
func (r *TicketsRepo) TakeTicket(ctx context.Context, assignment dto.TicketAssignment) (bool, error) {
	return r.assignGuarded(ctx, takeUnassignedTicket, assignment, "tomar el ticket")
}

// AssignTicket applies the assignment an owner/admin chose and appends its event
// inside one transaction, reporting whether the ticket existed
// (usecase.AssignTicket).
//
// Unlike the take, the statement carries no assignment predicate: reassigning a
// ticket somebody already holds is a legitimate action of the role that performs it,
// and the write stays guarded by the ticket's own existence.
func (r *TicketsRepo) AssignTicket(ctx context.Context, assignment dto.TicketAssignment) (bool, error) {
	return r.assignGuarded(ctx, assignTicketTo, assignment, "asignar el ticket")
}

// assignGuarded is the one shape both assignment writes share: run the guarded
// statement and, only when it matched, append the event that audits it in the same
// transaction. The statement is a package constant (never built from input) and it is
// the only difference between the two callers, which is what keeps "take" and
// "assign" from drifting into two dialects of the same write.
func (r *TicketsRepo) assignGuarded(ctx context.Context, statement string, assignment dto.TicketAssignment, what string) (bool, error) {
	if err := validateAssignment(assignment); err != nil {
		return false, err
	}
	payload, err := eventPayload(assignment.Event.Payload)
	if err != nil {
		return false, err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("repositorio de tickets: abrir la asignación: %w", err)
	}
	// The deferred rollback is the leak guard and the atomicity of a failed write: if
	// the event insert fails, the assignment above it is discarded with the
	// transaction.
	defer func() { _ = tx.Rollback() }()

	result, err := tx.ExecContext(ctx, statement, assignment.AssigneeID, assignment.At, assignment.TicketID)
	if err != nil {
		return false, fmt.Errorf("repositorio de tickets: %s: %w", what, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de tickets: confirmar la asignación: %w", err)
	}
	if affected == 0 {
		// The guard refused (somebody took it first) or no row carries the id: either
		// way nothing was written, so there is nothing to audit.
		return false, nil
	}

	if _, err := tx.ExecContext(ctx, insertTicketEvent,
		assignment.TicketID,
		assignment.Event.Actor,
		assignment.Event.Kind,
		payload,
	); err != nil {
		return false, fmt.Errorf("repositorio de tickets: insertar el evento de la asignación: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("repositorio de tickets: confirmar la asignación: %w", err)
	}
	return true, nil
}

// AccountEligibility reports what an assignment needs to know about accounts row
// accountID (usecase.TicketAssigneeDirectory): whether it exists, the role it carries
// verbatim and whether it is active.
//
// is_active is mapped strictly — only the stored 1 means enabled — so a value the
// schema forbids but a hand-edited file could carry fails closed into "deactivated"
// instead of being read as a grant. The role is NOT interpreted here (the adapter maps
// no authorization): the use case asks auth.Role.IsInternal about it.
func (r *TicketsRepo) AccountEligibility(ctx context.Context, accountID string) (dto.AccountEligibility, error) {
	if strings.TrimSpace(accountID) == "" {
		return dto.AccountEligibility{}, errors.New("repositorio de tickets: se requiere el id de la cuenta destino")
	}

	var (
		role   string
		active int
	)
	if err := r.db.QueryRowContext(ctx, accountEligibility, accountID).Scan(&role, &active); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return dto.AccountEligibility{}, nil
		}
		return dto.AccountEligibility{}, fmt.Errorf("repositorio de tickets: verificar la cuenta destino: %w", err)
	}
	return dto.AccountEligibility{Exists: true, Role: role, Enabled: active == 1}, nil
}

// TouchTicket records activity on the ticket and reports whether the row existed.
func (r *TicketsRepo) TouchTicket(ctx context.Context, id string) (bool, error) {
	if id == "" {
		return false, errors.New("repositorio de tickets: se requiere el id del ticket a marcar")
	}

	result, err := r.db.ExecContext(ctx, touchTicket, id)
	if err != nil {
		return false, fmt.Errorf("repositorio de tickets: marcar la actividad: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de tickets: confirmar la actividad: %w", err)
	}
	return affected > 0, nil
}

// TicketCountsByState reports how many tickets sit in each state of the ticket
// type named typeName (domain.StateOccupancyReader).
//
// A type nobody configured, or a type whose tickets were all closed and deleted,
// answers an empty map: the caller asks "which of the states I am about to drop
// still holds tickets?", and "none" is an empty answer, not an error.
func (r *TicketsRepo) TicketCountsByState(ctx context.Context, typeName string) (map[string]int, error) {
	if typeName == "" {
		return nil, errors.New("repositorio de tickets: se requiere el nombre del tipo para contar por estado")
	}

	rows, err := r.db.QueryContext(ctx, countTicketsByState, typeName)
	if err != nil {
		return nil, fmt.Errorf("repositorio de tickets: contar por estado: %w", err)
	}
	defer func() { _ = rows.Close() }()

	counts := make(map[string]int, 8)
	for rows.Next() {
		var (
			state string
			count int
		)
		if err := rows.Scan(&state, &count); err != nil {
			return nil, fmt.Errorf("repositorio de tickets: leer un conteo por estado: %w", err)
		}
		counts[state] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de tickets: contar por estado: %w", err)
	}
	return counts, nil
}

// scanTicket fills the carrier from one row. assigned_to, area_id, deadline_at and
// closed_at are nullable (the unassigned pool, "sin área fija", a state without a
// deadline, an open conversation) and become the empty string, so no consumer
// ever sees a sql.Null* type.
func scanTicket(row scanner) (dto.TicketRecord, error) {
	var (
		record     dto.TicketRecord
		state      string
		assignedTo sql.NullString
		areaID     sql.NullString
		deadlineAt sql.NullString
		closedAt   sql.NullString
	)
	if err := row.Scan(
		&record.ID,
		&record.TicketTypeID,
		&record.TicketType,
		&record.ClientID,
		&state,
		&assignedTo,
		&areaID,
		&deadlineAt,
		&closedAt,
		&record.CreatedAt,
		&record.UpdatedAt,
	); err != nil {
		return dto.TicketRecord{}, err
	}

	record.State = dto.TicketState(state)
	record.AssignedTo = assignedTo.String
	record.AreaID = areaID.String
	record.DeadlineAt = deadlineAt.String
	record.ClosedAt = closedAt.String
	return record, nil
}

// scanTicketEvent fills the carrier from one history row.
func scanTicketEvent(row scanner) (dto.TicketEventRecord, error) {
	var record dto.TicketEventRecord
	if err := row.Scan(
		&record.ID,
		&record.TicketID,
		&record.Actor,
		&record.Kind,
		&record.Payload,
		&record.CreatedAt,
	); err != nil {
		return dto.TicketEventRecord{}, err
	}
	return record, nil
}

// validateNewTicket rejects an incomplete row before it reaches the database.
// These are programming errors (the application layer builds the row), so they are
// internal and stay untranslated.
//
// The state is NOT validated against a vocabulary: since F2 the legal states are
// the ones the ticket's type configures, and the adapter holds no config. What it
// can reject is an empty row.
func validateNewTicket(ticket dto.NewTicket) error {
	if ticket.ID == "" {
		return errors.New("repositorio de tickets: el ticket a crear no tiene id interno")
	}
	if ticket.TicketType == "" {
		return errors.New("repositorio de tickets: el ticket a crear no tiene tipo")
	}
	if ticket.ClientID == "" {
		return errors.New("repositorio de tickets: el ticket a crear no tiene cliente")
	}
	if ticket.State == "" {
		return errors.New("repositorio de tickets: el ticket a crear no tiene estado inicial")
	}
	return validateNewEvent(dto.NewTicketEvent{
		TicketID: ticket.ID,
		Actor:    ticket.OpeningEvent.Actor,
		Kind:     ticket.OpeningEvent.Kind,
		Payload:  ticket.OpeningEvent.Payload,
	})
}

// validateTransition rejects an incomplete transition before it reaches the
// database.
func validateTransition(transition dto.TicketTransition) error {
	if transition.TicketID == "" {
		return errors.New("repositorio de tickets: la transición no tiene ticket")
	}
	if transition.From == "" || transition.To == "" {
		return errors.New("repositorio de tickets: la transición requiere estado de origen y destino")
	}
	if transition.From == transition.To {
		return errors.New("repositorio de tickets: la transición no cambia el estado")
	}
	return validateNewEvent(dto.NewTicketEvent{
		TicketID: transition.TicketID,
		Actor:    transition.Event.Actor,
		Kind:     transition.Event.Kind,
		Payload:  transition.Event.Payload,
	})
}

// validateAssignment rejects an assignment that cannot be written before a
// transaction exists.
//
// The guards differ per operation (the take requires an unassigned ticket, the
// assignment only a real one) and live in the statements; what both need is the same
// complete row, so this is the shape check they share.
func validateAssignment(assignment dto.TicketAssignment) error {
	if assignment.TicketID == "" {
		return errors.New("repositorio de tickets: la asignación no tiene ticket")
	}
	if strings.TrimSpace(assignment.AssigneeID) == "" {
		return errors.New("repositorio de tickets: la asignación no tiene cuenta destino")
	}
	if assignment.At == "" {
		return errors.New("repositorio de tickets: la asignación requiere el instante de la operación")
	}
	if err := validateInstant("la asignación", assignment.At); err != nil {
		return err
	}
	return validateNewEvent(dto.NewTicketEvent{
		TicketID: assignment.TicketID,
		Actor:    assignment.Event.Actor,
		Kind:     assignment.Event.Kind,
		Payload:  assignment.Event.Payload,
	})
}

// validateNoteAppend rejects a note that cannot be written before a transaction
// exists.
//
// The guard needs no state argument any more: it is derived from the transitions
// of the ticket's type, so there is no "closed state" a caller could name wrong
// (rider R3-001). What remains checked is the event itself.
func validateNoteAppend(note dto.TicketNoteAppend) error {
	if note.TicketID == "" {
		return errors.New("repositorio de tickets: la nota no tiene ticket")
	}
	return validateNewEvent(dto.NewTicketEvent{
		TicketID: note.TicketID,
		Actor:    note.Event.Actor,
		Kind:     note.Event.Kind,
		Payload:  note.Event.Payload,
	})
}

// validateNewEvent rejects an event the schema would refuse, so the caller gets
// the error before a transaction rather than after it.
func validateNewEvent(event dto.NewTicketEvent) error {
	if event.TicketID == "" {
		return errors.New("repositorio de tickets: el evento no tiene ticket")
	}
	// actor and kind are CHECK (length > 0) in the schema: an empty one is a
	// programming error, not a business rejection.
	if strings.TrimSpace(event.Actor) == "" {
		return errors.New("repositorio de tickets: el evento no tiene actor")
	}
	if strings.TrimSpace(event.Kind) == "" {
		return errors.New("repositorio de tickets: el evento no tiene tipo")
	}
	return nil
}

// eventPayload normalizes and validates the payload document: the schema CHECKs
// json_valid, and an invalid document must be an internal error here instead of a
// driver failure in the middle of a transaction.
func eventPayload(payload string) (string, error) {
	if strings.TrimSpace(payload) == "" {
		return emptyEventPayload, nil
	}
	if !json.Valid([]byte(payload)) {
		return "", errors.New("repositorio de tickets: el payload del evento no es un documento JSON válido")
	}
	return payload, nil
}
