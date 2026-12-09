package dto

// This file is the cross-layer contract of RF5 (tickets with auditable history):
// the shapes the ticket use cases receive and return, and the shapes
// internal/repository implements against (AGENTS.md boundary contract 4).
// Carriers only — every decision lives in internal/application/usecase and every
// SQL statement in internal/repository.
//
// F2 REPLACED the two fixed facts F1 mirrored here. The ticket type is no longer
// a constant (the creation names one and the engine loads ITS workflow), and the
// state vocabulary is no longer an enum: a ticket's states, its transitions, the
// role each transition requires and the state that ends the conversation are all
// configuration (domain.WorkflowConfig, RF6). What remains here is therefore the
// TYPE that carries a configured state name — `TicketState` — and no predicate
// about which names are legal, because that question has no answer without the
// ticket's type config.

// The ticket types of the shipped seed templates, mirrored from internal/db's
// seeded rows (db.TicketTypeConsultaID/db.TicketTypeConsultaName). The
// application layer must not import the persistence adapter, so the values are
// duplicated and a repository test pins them.
const (
	// ConsultaTicketTypeID is the internal UUID of the seeded 'consulta' type.
	ConsultaTicketTypeID = "00000000-0000-4000-8000-000000000001"

	// ConsultaTicketTypeName is the name of the seeded 'consulta' type: the
	// general contact type, and the type a creation that names none falls back
	// to (a general consultation, not a fixed pipeline).
	ConsultaTicketTypeName = "consulta"
)

// TicketState is the state of a ticket: the NAME of one of the states its type
// configures. It is a carrier, not an enum — its vocabulary is
// domain.WorkflowConfig.States, loaded per ticket type, and every question the
// product asks about a state (is it declared? is it terminal? may this role move
// the ticket into it?) is answered against that config, never against this type.
type TicketState string

// The state names the shipped templates declare, as VALUES. They are not a
// vocabulary: nothing in the product validates a state against this list, and
// deleting or renaming a state in a type's configuration never touches it. They
// stay here because the seeded pipelines are named by them everywhere — and
// because the ceiling fixture of internal/db (an append-only package) writes
// tickets with these two names.
const (
	// TicketStateNew is the initial state of both seed templates.
	TicketStateNew TicketState = "nuevo"

	// TicketStateAttended is the second state of the 'consulta' template.
	TicketStateAttended TicketState = "atendido"
)

// The ticket_events kinds F1 writes. They are open vocabulary on purpose (the
// column has no CHECK): F2 adds the engine's own kinds (on-enter/on-exit
// notifications, template events).
const (
	// TicketEventKindCreated is the opening event of a ticket. Its payload
	// carries the type, the initial state and the motive of the contact.
	TicketEventKindCreated = "creado"

	// TicketEventKindNote is a note or a re-engagement message. A client coming
	// back about an open ticket of the type appends to it instead of opening a
	// new one (RF5), and that message is exactly this kind.
	TicketEventKindNote = "nota"

	// TicketEventKindTransition is a state change. Its payload carries the from
	// and to states, so the history reads "who, when and from/to which state"
	// (RF5 acceptance criterion).
	TicketEventKindTransition = "transicion"

	// TicketEventKindAssigned is an assignment change outside a transition: the
	// staff member who took an unassigned ticket (RF9: "tomar un ticket no
	// asignado de su área"), or the owner/admin who assigned one to somebody
	// (odd/tasks/internal-panel.md B2). Its payload carries the account the ticket
	// now belongs to. RF5 requires every assignment change to be audited, and the
	// round-robin case is already audited by the transition event it happens
	// inside (TicketEventKindTransition).
	TicketEventKindAssigned = "asignacion"

	// TicketEventKindSaleLink is the event RF23 requires the sale flow to record
	// when the purchase link of an item travels to the client ("comparte el link
	// directo del ítem y registra el evento 'link enviado' en el ticket de
	// venta"). Its payload is an empty object: the fact that matters to the
	// follow-up rule is THAT the seller sent the link and WHEN, never the URL the
	// client already holds in the conversation.
	//
	// It is the SINGLE spelling of the kind, and it is also a cross-layer literal:
	// internal/repository/lead_followup.go matches `e.kind = 'link enviado'` in
	// SQL, because a statement cannot bind a Go constant. The two halves are
	// therefore joined by this value alone, and a rename on either side would leave
	// RF23's follow-up rule silently selecting nothing. The end-to-end test that
	// pins them together — record the event through the use case, then run the
	// scan — is TestRecordSaleLinkFeedsTheFollowUpScan in
	// internal/repository/lead_followup_test.go. Never rename one without the
	// other.
	TicketEventKindSaleLink = "link enviado"
)

// TicketRecord is one stored ticket as every consumer reads it.
//
// The motive of the contact is NOT a column of `tickets` (the schema is the
// closed contract of F1): it lives in the payload of the opening event, which is
// the audited history of RF5. Readers that need it read the events, never a
// column that does not exist.
type TicketRecord struct {
	// ID is the internal UUID primary key.
	ID string

	// TicketTypeID is the internal UUID of the ticket type (the key of its
	// configuration rows).
	TicketTypeID string

	// TicketType is the NAME of the ticket type: the key the workflow engine
	// loads the config by (domain.WorkflowConfigStore.LoadConfig).
	TicketType string

	// ClientID is the internal UUID of the clients row the ticket belongs to.
	ClientID string

	// State is the stored state: the name of one state of the type's config.
	State TicketState

	// AssignedTo is the internal UUID of the accounts row the ticket is
	// assigned to, or empty when it is in the unassigned pool (RF5).
	AssignedTo string

	// AreaID is the internal UUID of the area the ticket sits in (RF7): the
	// type's default area at creation, and the queue the round-robin rule picks
	// its assignee from (RF6). Empty means the type declares no fixed area
	// ('consulta': "sin área fija").
	AreaID string

	// DeadlineAt is the computed deadline of the current state (RF6: "`deadline`
	// por estado con aviso overdue"): the instant the scheduler compares against.
	// Empty means the current state declares no deadline.
	DeadlineAt string

	// ClosedAt is when the ticket reached a terminal state (RF6: terminality is
	// configuration, so the instant has to be stored). Empty means the
	// conversation is still open.
	ClosedAt string

	// CreatedAt and UpdatedAt are the stored ISO-8601 UTC timestamps. UpdatedAt
	// moves on every activity (transition, note), which is the activity signal
	// the F2 scheduler reads for its inactivity alerts.
	CreatedAt string
	UpdatedAt string
}

// NewTicket carries the row a creation wants to insert: the ticket itself plus
// its opening event.
//
// The two travel together because RF5 requires the audited creation event, and a
// ticket without it would be a history hole. The repository inserts both inside
// one transaction.
type NewTicket struct {
	// ID is the internal UUID primary key, generated by the application layer.
	ID string

	// TicketType is the NAME of the ticket type the ticket belongs to. The
	// adapter resolves it to the internal id: the engine addresses types by name
	// (their configuration is keyed by name), and resolving the row here keeps
	// the internal UUID out of the entity that crosses layers.
	TicketType string

	// ClientID is the internal UUID of the owning client.
	ClientID string

	// State is the initial state of the ticket: the type's configured initial
	// state (RF5: "queda en el estado inicial del tipo").
	State TicketState

	// AreaID is the type's default area, or empty when it declares none.
	AreaID string

	// At is the instant the use case read ONCE for this operation, in the canonical
	// stored form. The adapter binds it instead of asking SQL for its own now, so
	// created_at/updated_at and the deadline of a row written by one command come from
	// the same read and cannot differ by fractions of a second.
	At string

	// DeadlineAt is the deadline computed from the initial state's
	// deadline_hours, or empty when that state declares no deadline.
	DeadlineAt string

	// OpeningEvent is the audited creation event. Its TicketID is ignored: the
	// repository writes the event against this ticket's ID.
	OpeningEvent NewTicketEvent
}

// NewTicketEvent carries one event to append to the history (RF5: every
// transition, note, re-engagement message and assignment change is a row with
// actor and timestamp).
//
// The timestamp is NOT part of the carrier: it is the database's DEFAULT, so the
// recorded instant is the instant of the write and never a value a caller could
// choose.
type NewTicketEvent struct {
	// TicketID is the internal UUID of the ticket the event belongs to.
	TicketID string

	// Actor is the identity that acted: the internal UUID of the accounts or
	// clients row. An internal UUID is used instead of the channel identifier
	// because an audit row must never carry raw PII (AGENTS.md: phones are
	// masked in every audit event; storing the UUID means there is nothing to
	// mask) and because the identity survives a phone or e-mail change.
	Actor string

	// Kind is one of the TicketEventKind* values (open vocabulary).
	Kind string

	// Payload is a JSON object document (possibly "{}"). The database rejects a
	// malformed document (CHECK json_valid), so every reader can parse it.
	Payload string
}

// TicketEventRecord is one stored event, as the audit view reads it.
type TicketEventRecord struct {
	// ID is the AUTOINCREMENT primary key: the history is ordered by insertion
	// and a deleted event's id is never reused.
	ID int64

	// TicketID is the internal UUID of the ticket.
	TicketID string

	// Actor is the identity that acted (internal UUID), or "system".
	Actor string

	// Kind is the event kind.
	Kind string

	// Payload is the stored JSON object document.
	Payload string

	// CreatedAt is the instant the event was written.
	CreatedAt string
}

// TicketTransition is one state change to record: the guarded row update plus the
// transition event, written in one transaction.
//
// The pair travels together for the same reason the creation does: an update
// without its event is an unaudited state change, and an event without its update
// is a lie about the history.
type TicketTransition struct {
	// TicketID is the internal UUID of the ticket.
	TicketID string

	// From is the state the caller read. It guards the update (the row is only
	// changed if it is still in From), which is how two concurrent actors cannot
	// silently overwrite each other's transition.
	From TicketState

	// To is the target state.
	To TicketState

	// At is the instant the use case read ONCE for this operation (canonical stored
	// form). Bound instead of SQL's own now, so updated_at/closed_at and the deadline of
	// this transition share one read.
	At string

	// DeadlineAt is the deadline the destination state declares, or empty when
	// it declares none. The write stores it (and clears the previous one), so
	// the scheduler compares one stored instant per ticket.
	DeadlineAt string

	// Closes reports that the destination state is TERMINAL in the type's
	// configuration. The write stamps closed_at for it (RF6: terminality is
	// configured, so the instant the conversation ended is stored).
	Closes bool

	// AssignTo is the accounts row the round-robin rule assigned the ticket to
	// (RF6: "auto-asignación round-robin del área"), or empty for "leave the
	// assignment as it is". An area with no members yields an empty value: the
	// ticket stays in the area's queue and the transition still applies.
	AssignTo string

	// Event is the audited transition event.
	Event NewTicketEvent
}

// TicketAssignment is one assignment of a ticket to an account, audited by the
// event it carries.
//
// It is the carrier of BOTH assignment writes the panel performs (the staff's
// "tomar" and the owner/admin's "asignar"), because the row they write is the
// same one — only the GUARD differs, and the guard belongs to the operation, not
// to the data: `TakeTicket` applies it only while the ticket is unassigned, and
// `AssignTicket` applies it unconditionally. A second identical carrier would be
// two names for one row.
//
// The event travels with the assignment for the reason the transition's does: an
// assignment without its audit row is an unaudited change of who owns a
// conversation, and an audit row without the assignment is a lie about the
// history.
type TicketAssignment struct {
	// TicketID is the internal UUID of the ticket.
	TicketID string

	// AssigneeID is the internal UUID of the accounts row that now owns the
	// ticket. For the take it is the caller; for the assignment it is the account
	// the owner/admin chose. It is never a clients row: the use cases reject a
	// target that is not an internal account before this carrier exists.
	AssigneeID string

	// At is the instant the use case read ONCE for this operation, in the
	// canonical stored form. The adapter binds it instead of asking SQL for its
	// own now, so the assignment's activity stamp is the instant the use case
	// computed from.
	At string

	// Event is the audited assignment event.
	Event NewTicketEvent
}

// AccountEligibility is what an assignment needs to know about the account it
// points at (odd/tasks/internal-panel.md B2: "asignar valida que la cuenta
// destino sea interna y esté activa, y rechaza con error semántico en español si
// no lo es").
//
// It is three facts instead of one boolean because the use case phrases two
// different rejections from them: an account nobody carries is "no existe una
// cuenta con ese identificador" (a typo, or a clients row), while an account that
// exists and may not receive a ticket names the requirement it fails. Answering
// both with one "no" would send the operator hunting for a typo in a row that is
// simply deactivated.
type AccountEligibility struct {
	// Exists reports whether an accounts row carries the id. False means the id
	// belongs to no internal account — a clients row is not one.
	Exists bool

	// Role is `accounts.role` verbatim. It is NOT an authorization type here (the
	// dto layer names no role): the consumer maps it with auth.Role and asks
	// IsInternal, so an unrecognized value fails closed into "not an internal
	// account" instead of granting anything.
	Role string

	// Enabled mirrors `accounts.is_active`, and only the stored 1 means enabled:
	// any other value is a deactivated account (fail-closed).
	Enabled bool
}

// TicketNoteAppend is one note to append to a ticket's history, guarded by the
// ticket still being open.
//
// The note travels with its guard for the same reason the transition does: the
// audit and the activity signal must be written by the same statement group, so
// a concurrent close cannot let the message land on a closed conversation.
//
// The guard carries NO state vocabulary any more (rider R3-001): whether a state
// ends the conversation is configuration (domain.WorkflowConfig.IsTerminal), so
// the adapter derives it from the transitions stored for the ticket's type — the
// same rule the use case reads from the config, expressed once for SQL instead of
// travelling here as a fixed value that a migrated ticket could contradict.
type TicketNoteAppend struct {
	// TicketID is the internal UUID of the ticket the note belongs to.
	TicketID string

	// Event is the audited note event.
	Event NewTicketEvent
}

// TicketVisibility is the RF8 narrowing filter of an internal ticket list:
// what the caller may see is computed by the application layer from the RESOLVED
// caller (never by the transport) and travels inside the query so the
// persistence layer stays address-space-free.
//
// Two views exist:
//
//   - Unrestricted (owner/admin): the whole business ("admin/owner ven todo").
//   - Bound (staff): "sus asignados + los no asignados de sus áreas" (RF8).
//
// The bound view's unassigned clause is deliberately arealess-inclusive: the
// seeded 'consulta' template declares no default area (PRD v1.12 §3.7), so a
// strict "their areas only" reading would strand arealess new tickets where no
// staff could ever see or take them (RF9). The arealess unassigned pool is the
// shared pool every internal caller operates from.
//
// The zero value binds the list to the unassigned pool with no identity: the
// store's fail-closed contract (an identity less view never opens the
// business) makes an accidentally-unsupplied view see LESS, not more.
type TicketVisibility struct {
	// ViewerID is the internal UUID of the accounts row the list is bound to
	// (the staff caller). Empty in the unrestricted view.
	ViewerID string

	// Unrestricted removes all narrowing: the caller manages the workflow
	// (owner or admin, auth.Role.CanManageWorkflows).
	Unrestricted bool
}

// TicketQuery is the filter of a ticket list.
//
// IncludeClosed defaults to false: the list views are the ACTIVE views, so a
// ticket whose state is terminal drops out of the working list unless the caller
// asks for it explicitly. "Terminal" is configuration (the states with no
// outgoing transition), so the filter is derived from the transitions of each
// ticket's type — never from a fixed state name. Limit and Offset arrive already
// normalized by the application layer (a caller asks for a page, not for a page
// size).
//
// The BOARD filters (AreaID, State, AssignedTo, UnassignedOnly) are the narrowing
// the panel's board adds on top of the caller's RF8 view (odd/tasks/
// internal-panel.md, B3). They are all optional — an empty string or false means
// "no filter" — and every one of them COMPOSES with Visibility: it narrows the
// rows the caller may already see, it never replaces or widens that narrowing
// (B3: "el filtro compone con la visibilidad, nunca la reemplaza"). That is why
// they are carriers of a value and not of a view: the view is derived from the
// caller and cannot be transported.
type TicketQuery struct {
	// ClientID filters the tickets of one client. Empty means "no client
	// filter" — which the application layer only ever allows for an internal
	// caller.
	ClientID string

	// Visibility is the RF8 narrowing the application layer computed for the
	// caller (see TicketVisibility). It is NEVER transported: the wire shape of
	// the ticket tools carries no visibility argument (mcp decoders accept only
	// their declared keys), so this field can only be filled by the use cases
	// themselves.
	Visibility TicketVisibility

	// IncludeClosed includes the tickets whose conversation is closed.
	IncludeClosed bool

	// AreaID filters the tickets of one area (B3's `area` key: "tickets de esa
	// área"). Empty means "no area filter". It COMPOSES with Visibility and
	// never replaces it: a staff filtering by an area outside its view reads an
	// empty board, never the tickets of that area.
	AreaID string

	// State filters the tickets whose stored state carries this NAME (B3's
	// `state` key). Empty means "no state filter". The name is not validated
	// here: a value no type declares is not an error, it matches no row (B3: "un
	// valor que no existe no es un error"). It COMPOSES with Visibility and
	// never replaces it.
	State string

	// AssignedTo filters the tickets assigned to one account, by internal UUID
	// (B3's `assignee` key). Empty means "no assignee filter". It COMPOSES with
	// Visibility and never replaces it: naming another staff's id reads an empty
	// board, never that staff's work.
	//
	// It is mutually exclusive with UnassignedOnly: the application layer rejects
	// the pair with a semantic error instead of resolving the contradiction in a
	// silent precedence rule.
	AssignedTo string

	// UnassignedOnly filters the tickets in the unassigned pool (B3's `assignee`
	// key with the value `none`). false means "no filter", not "assigned only".
	// It COMPOSES with Visibility and never replaces it, and it is mutually
	// exclusive with AssignedTo (see above).
	UnassignedOnly bool

	// Limit is the page size already normalized.
	Limit int

	// Offset is the number of tickets to skip.
	Offset int
}

// TicketView is one ticket plus its audited history.
//
// The history travels with the ticket because RF5's criterion is "cuando se
// listan sus eventos, entonces cada transición muestra quién, cuándo y
// desde/hacia qué estado" — and F1 has no separate events tool. F1's history per
// ticket is small (the ticket lives for one contact), so the read stays bounded
// by the list page.
type TicketView struct {
	// Ticket is the stored ticket.
	Ticket TicketRecord

	// Events is the ticket's history, oldest first. It is EMPTY when the append
	// succeeded but the history could not be read back: the write is durable, so the
	// result still answers it and the caller must not retry (a retry would append a
	// second event for the same link).
	Events []TicketEventRecord
}

// BoardTransition is one state change the panel's ticket detail offers: a
// transition the ticket's type declares FROM the state the ticket is in right
// now.
//
// Notifies is the answer to B6 of odd/tasks/internal-panel.md ("una transición
// pide confirmación explícita cuando el estado destino tiene `OnEnterAlert` o el
// origen tiene `OnExitAlert`"), and it is the fact that makes that extra
// confirmation DUE: when it is true the panel renders the transition's consequence
// and executes it only on the second POST, and when it is false the transition is
// applied without a confirmation (B6: "una transición que no avisa no pide
// confirmación: pedirla siempre enseña a confirmar sin leer").
//
// It is computed SERVER-SIDE by the application layer (GetBoardTicket) from the
// ticket's type configuration, never derived by the transport from a `type`/`from`
// field of a form: a client that could name the source state or the type would be
// choosing whether the gate applies (B2: the transport decides neither who may act
// nor on what).
type BoardTransition struct {
	// State is the NAME of the destination state, as the ticket's type declares it:
	// the value the transition form submits back, and the name the confirmation
	// shows.
	State string

	// Notifies reports that this transition produces an alert — the destination
	// state's OnEnterAlert or the current state's OnExitAlert — so entering it owes
	// B6's explicit confirmation.
	Notifies bool
}

// BoardTicketDetail is ONE ticket as the board's detail needs it: the ticket with
// its audited history, plus the transitions available from its current state.
//
// The read exists because neither half is a transport decision. The ticket must be
// resolved with the LISTING's visibility rule INSIDE the application layer (B2:
// "toda acción resuelve primero el ticket con la misma regla de visibilidad del
// listado"), and the transitions owe B6's confirmation flag (see BoardTransition).
// A transport carrying the ticket's type and source state would be deciding both.
type BoardTicketDetail struct {
	// Ticket is the stored ticket with its history — the shape every ticket read
	// already answers with, never a second projection of the same row.
	Ticket TicketView

	// Transitions are the transitions the type declares FROM the ticket's current
	// state **that the caller is allowed to execute** (the same role rule the
	// transition use case enforces at execution time), in the configuration's
	// declaration order (the order the panel renders).
	//
	// The role filter is a filter and never an authorization: execution still
	// re-asserts it. It is here so the panel never offers a button that can only
	// fail, and so a reader below a transition's minimum role does not learn that
	// the transition exists.
	//
	// An empty list is a real answer — the ticket sits in a terminal state, or no
	// transition above the caller's role is declared — and it is deliberately
	// distinguishable from a failed read: a type configuration that cannot be read
	// is an internal error, because an empty list would silently skip B6's gate.
	Transitions []BoardTransition
}

// CreateTicketCommand is the input of the creation use case.
type CreateTicketCommand struct {
	// Motive is the business motive of the contact — the reason the ticket
	// exists. It is required: RF5's exception is the message with no business
	// motive (off-topic puro), which must not open a ticket at all.
	Motive string

	// TicketType is the NAME of the ticket type the contact belongs to, as the
	// business configures it (RF6). Empty means the general consultation type
	// (ConsultaTicketTypeName); a name nobody configured is the fail-closed
	// "no existe un tipo de ticket" rejection, never a silent fallback.
	TicketType string

	// ClientID is the client the ticket is opened for. It is honored ONLY for an
	// internal caller opening a ticket on behalf of a client; a client role
	// always opens its own ticket and this field is ignored (the caller's
	// identity from the request context wins, never a field of the body).
	ClientID string
}

// CreateTicketResult is the answer of a creation: the created ticket plus its
// opening event, so the caller sees the audited creation without a second read.
type CreateTicketResult struct {
	// Ticket is the created ticket.
	Ticket TicketRecord

	// Events is the ticket's history (the opening event, in F1).
	Events []TicketEventRecord
}

// TicketNote is a note or a re-engagement message to append to a ticket.
type TicketNote struct {
	// TicketID is the internal UUID of the ticket.
	TicketID string

	// Text is the message. It is the re-engagement base of RF5: a client that
	// comes back about an open ticket of the type appends here instead of
	// opening a second ticket.
	Text string
}

// TicketNoteResult is the answer of a note: the ticket after the activity plus its
// full history.
type TicketNoteResult struct {
	// Ticket is the ticket after the note.
	Ticket TicketRecord

	// Events is the ticket's history, oldest first (the note is the last one).
	Events []TicketEventRecord
}

// SaleLinkCommand is the input of the sale-link event (RF23: "comparte el link
// directo del ítem y registra el evento 'link enviado' en el ticket de venta").
//
// It carries the ticket and nothing else, on purpose: WHO sent the link is the
// resolved caller — the seller working the ticket — and never a field of the
// request, and the link itself is not stored. The event records that the purchase
// link was sent, which is what the follow-up rule reads; the URL is already in the
// client's conversation and keeping a second copy in the audit would only add
// rotable content to a row that can never be edited.
type SaleLinkCommand struct {
	// TicketID is the internal UUID of the SALE ticket the link belongs to. A
	// ticket of another type is refused: the follow-up rule of RF23 reads the sale
	// type, so a link recorded anywhere else would be an event nobody consumes.
	TicketID string
}

// SaleLinkResult is the answer of a sale-link record: the ticket after the activity
// plus its full history (the link event is the last one).
//
// It is the shape every ticket write answers with, and it is NOT dto.TicketNoteResult
// for the reason the other three results are separate carriers: a caller reading
// "note" in a type name would be reading the wrong operation, and the panel and the
// agent both branch on what happened.
type SaleLinkResult struct {
	// Ticket is the ticket after the link was recorded.
	Ticket TicketRecord

	// Events is the ticket's history, oldest first (the link event is the last
	// one). It is EMPTY when HistoryComplete is false, and that empty slice means
	// "could not be read", never "there are no events".
	Events []TicketEventRecord

	// HistoryComplete reports whether Events is the ticket's WHOLE history, which
	// is what every normal answer carries.
	//
	// It is false in exactly one state: the append applied and reading the history
	// back afterwards failed, so the durable effect happened (the event is in the
	// history and the ticket's activity moved) but this answer could not see it.
	// Ticket is returned either way — it is what the guarded write read — and a
	// caller that needs the history must branch on this flag, because `len(Events) ==
	// 0` cannot tell "no events yet" from "the read-back was lost".
	HistoryComplete bool
}

// TransitionCommand is the input of the transition use case.
type TransitionCommand struct {
	// TicketID is the internal UUID of the ticket.
	TicketID string

	// State is the target state, as a NAME. The vocabulary is the configured one
	// of the ticket's type, so the wire carries a string and the decision is the
	// engine's (RF6): a pair the workflow does not declare is rejected, and so is
	// a transition the caller's role may not execute.
	State TicketState
}

// TransitionTicketResult is the answer of a transition: the ticket in its new
// state plus its full history, which is where "quién, cuándo y desde/hacia qué
// estado" is readable.
type TransitionTicketResult struct {
	// Ticket is the ticket after the transition.
	Ticket TicketRecord

	// Events is the ticket's history, oldest first (the transition is the last
	// one).
	Events []TicketEventRecord
}

// TakeCommand is the input of the take use case (RF9:486, "tomar un ticket no
// asignado de su área").
//
// It carries no account on purpose: taking a ticket is a SELF-assignment, so the
// assignee is the caller's resolved identity and never a field of the request
// (the same rule the creation follows with the client of a client-role caller).
type TakeCommand struct {
	// TicketID is the internal UUID of the ticket to take.
	TicketID string
}

// AssignCommand is the input of the assignment use case (odd/tasks/
// internal-panel.md B2: "asignar | owner, admin | cuenta interna activa; nunca
// un cliente").
type AssignCommand struct {
	// TicketID is the internal UUID of the ticket.
	TicketID string

	// AccountID is the internal UUID of the accounts row that receives the
	// ticket. It is validated: a clients row, an inactive account or an id nobody
	// carries is a semantic rejection, and nothing is written.
	AccountID string
}

// TicketAssignmentResult is the answer of an assignment (take or assign): the
// ticket as it is stored after the write plus its full history, which is where
// the audited assignment is readable.
type TicketAssignmentResult struct {
	// Ticket is the ticket after the assignment.
	Ticket TicketRecord

	// Events is the ticket's history, oldest first (the assignment is the last
	// one).
	Events []TicketEventRecord
}

// TicketListResult is a page of tickets with their histories, plus the pagination
// the application layer applied.
type TicketListResult struct {
	// Tickets are the matching tickets, most recently active first.
	Tickets []TicketView

	// Total is how many tickets match the query's predicate — the WHOLE match,
	// not the page (B4: "el conteo que muestra el encabezado es el total del
	// mismo predicado, no el de la página"). It is the count of the same
	// visibility narrowing plus the same filters the page was read with, so a
	// long board stays below a million rows per page while its header still
	// says the truth.
	Total int

	// Limit is the page size applied.
	Limit int

	// Offset is the number of tickets skipped.
	Offset int
}
