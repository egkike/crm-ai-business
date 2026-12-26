package domain

import "context"

// This file declares the driven ports of the configurable business
// configuration (RF6 workflows, RF7 areas): the interfaces the application layer
// depends on and the persistence adapter implements.
//
// The ports live in the domain because that is the direction of the dependency
// rule (AGENTS.md layer map: the domain owns the ports, the outer adapters
// implement them). The carriers they exchange are domain entities — a
// WorkflowConfig, an Area — and never wire shapes: no JSON tags, no SQL, no
// transport input structs. F1's ticket ports still live in
// internal/application/usecase, where the F1 use cases that own them were born;
// new configuration ports start here so the next phase does not add a fifth
// dialect of the same interface.

// WorkflowConfigStore is the driven port of the workflow configuration: the
// three config tables (ticket_types, ticket_states, ticket_transitions) read and
// written as the single aggregate the Owner edits (PRD §3.7, RF6).
//
// The aggregate boundary is the point of the port. A workflow is configured as a
// whole and rejected as a whole ("se rechaza la config completa y nada queda
// parcialmente escrito"), so there is no method that adds "just one state" or
// "just one transition": every write replaces the config of a type inside one
// transaction, and a failure leaves the previous config intact.
type WorkflowConfigStore interface {
	// LoadConfig assembles the workflow of the ticket type named typeName: the
	// type row (its default area) plus its states and transitions in declaration
	// order. found=false means no type carries that name.
	//
	// The returned config is NOT validated: it is what the database holds, which
	// is only guaranteed valid if every writer went through Validate first. The
	// readers that act on a config (the engine, the admin tools) validate it
	// again when the answer depends on it being executable.
	LoadConfig(ctx context.Context, typeName string) (WorkflowConfig, bool, error)

	// SaveConfig replaces the whole workflow of an EXISTING ticket type: the
	// type's default area, all of its states and all of its transitions, in one
	// transaction. found=false means no type carries cfg.TypeName, in which case
	// nothing is written — creating a type is a separate decision (RF6's admin
	// tools own it), never a side effect of saving a config.
	//
	// The adapter persists what it is given (its job is the transaction
	// boundary); the semantic validation of the config is the use case's, which
	// calls WorkflowConfig.Validate before it gets here.
	SaveConfig(ctx context.Context, cfg WorkflowConfig) (bool, error)
}

// WorkflowConfigAdminStore is the administration port of the workflow
// configuration: the engine's store plus the two operations only the Owner's tools
// need (RF6: the types themselves are configuration, so the administration creates
// them and lists them).
//
// It embeds WorkflowConfigStore instead of widening it: the engine loads one config
// and never invents a type, so a single interface would force every reader of a
// config to implement a create it must not have.
type WorkflowConfigAdminStore interface {
	WorkflowConfigStore

	// UpsertConfig creates the ticket type cfg.TypeName when no row carries it and
	// otherwise replaces its whole workflow — the admin save is a
	// create-or-replace. It is one transaction, so the aggregate boundary of
	// SaveConfig holds here too, and it reports created=true only when the type row
	// is new.
	//
	// It is a separate method instead of a flag on SaveConfig because the two
	// callers mean different things: the engine only ever edits a type that exists,
	// and the Owner's save may invent one.
	UpsertConfig(ctx context.Context, cfg WorkflowConfig) (created bool, err error)

	// CreateConfig creates the ticket type cfg.TypeName together with its whole
	// workflow in ONE transaction, and answers created=false — writing NOTHING —
	// when a row already carries that name.
	//
	// It is the create-ONLY write of the panel's NEW type form, and its whole point
	// is the barrier: the name a caller must not replace is decided by the write, not
	// by a read the caller takes beforehand. UpsertConfig has to resolve the type row
	// first, so a type created between that read and the write is silently replaced
	// (backlog row R1-create-collision-toctou); here there is nothing to be stale, and
	// ticket_types.name is UNIQUE, so the INSERT either creates the type or fails.
	//
	// It belongs to THIS port rather than to a capability the application layer
	// asserts at run time, because that is what makes the composition root prove an
	// adapter has the write: a store that does not answer it fails to compile where
	// it is wired, instead of answering a 500 on the first create.
	CreateConfig(ctx context.Context, cfg WorkflowConfig) (created bool, err error)

	// ListConfigs returns the workflow of every ticket type, ordered by type name.
	// It is the read behind the type-discovery tool: the agent has to know which
	// types the business configured before it can address one.
	ListConfigs(ctx context.Context) ([]WorkflowConfig, error)
}

// StateOccupancyReader answers how many tickets sit in each state of a ticket
// type. It is the read that makes a config save fail closed (rider R4-001): a
// save that drops a state with tickets in it would leave those tickets in a
// state their type no longer declares, which the engine reads as terminal and
// therefore as a closed conversation with no way back.
//
// It is a port of its own instead of a method of WorkflowConfigStore because the
// question is about TICKETS, not about the configuration: the workflow adapter
// owns the config tables, and the ticket adapter owns the rows that occupy a
// state.
type StateOccupancyReader interface {
	// TicketCountsByState returns the number of tickets per state name for the
	// type named typeName. A type nobody configured (or a type with no tickets)
	// answers an empty map, never nil-by-accident: the caller sums the counts to
	// decide whether a save is allowed.
	TicketCountsByState(ctx context.Context, typeName string) (map[string]int, error)
}

// Area is one configurable service area (PRD §3.7, RF7): a name and the internal
// accounts that are its members. It is a domain entity, so it carries no wire
// tags; the transport adapters map it.
//
// The 'Ventas' area that the seeding migration creates is an ordinary row: it
// can be renamed like any other, and the 'venta' ticket type points at it by id.
type Area struct {
	// ID is the internal UUID primary key.
	ID string

	// Name is the human-facing area name, unique among areas.
	Name string

	// CreatedAt and UpdatedAt are the stored ISO-8601 UTC timestamps.
	CreatedAt string
	UpdatedAt string
}

// AreaStore is the driven port of the configurable areas (RF7: "el Owner
// crea/renombra/elimina áreas y les asigna staff").
//
// The delete is part of the port since T4: deleting an area is a destructive
// operation, and the double gate that confirms it lives in the use case (RF6:
// "con confirmaciones de doble gate para operaciones destructivas"), never in the
// adapter. What the adapter owns is what the schema already declares: the
// membership rows die with the area, the types that pointed at it lose their
// default area and the tickets in it keep existing with no area.
type AreaStore interface {
	// CreateArea inserts one area. The ID is generated by the application layer
	// (the same convention the ticket creation follows), so the adapter never
	// invents identity.
	CreateArea(ctx context.Context, area Area) error

	// RenameArea renames the area id and refreshes its updated_at. found=false
	// means no area carries that id, in which case nothing was written.
	RenameArea(ctx context.Context, id, name string) (bool, error)

	// DeleteArea removes the area id together with the rows the schema cascades
	// from it (its membership links, its alerts) and clears the pointers that
	// reference it (ticket_types.default_area_id, tickets.area_id). found=false
	// means no area carries that id, in which case nothing was written.
	DeleteArea(ctx context.Context, id string) (bool, error)

	// ListAreas returns every area, ordered by name (case-insensitive).
	ListAreas(ctx context.Context) ([]Area, error)

	// AreaByName returns the area named name (case-insensitively, the way the
	// seeded 'Ventas' is spelled in conversation) or found=false.
	AreaByName(ctx context.Context, name string) (Area, bool, error)

	// AreaUsage reports what deleting the area id would touch: the tickets that
	// sit in it, the workflow types that declare it as their default area and the
	// staff that are its members. It is the fact the first gate of the delete
	// states, so the Owner confirms an operation whose effect is named.
	AreaUsage(ctx context.Context, id string) (AreaUsage, error)

	// AssignStaff makes accountID a member of areaID. Membership is a set: an
	// assignment that already exists is a no-op, not a failure (RF7's form can
	// be submitted twice).
	AssignStaff(ctx context.Context, areaID, accountID string) error

	// UnassignStaff removes the membership of accountID in areaID, reporting
	// found=false when the pair was not a member in the first place.
	UnassignStaff(ctx context.Context, areaID, accountID string) (bool, error)

	// ListAreaMembers returns the accounts that are members of areaID, ordered by
	// display name.
	ListAreaMembers(ctx context.Context, areaID string) ([]AreaMember, error)

	// ListAreasByAccount returns the areas accountID is a member of, ordered by
	// name (case-insensitive). It is the read behind RF8's staff visibility rule
	// ("los no asignados de sus áreas").
	ListAreasByAccount(ctx context.Context, accountID string) ([]Area, error)
}

// AreaPageReader is the BOUNDED read of the areas catalogue (backlog row R4-001 of
// review-af9acf0e24312ecb). It is a port of its own instead of two more methods on AreaStore
// because the two questions are different: RF8's visibility narrowing and the default-area
// resolution need the whole catalogue, while the panel's areas document renders one page and
// must not pay for the rows it will not draw (nor for a per-area member read per row).
//
// *repository.AreasRepo satisfies it; internal/repository/areas.go carries the compile-time
// assertion.
type AreaPageReader interface {
	// ListAreasPage returns one page of areas, ordered by name (case-insensitive) and id.
	// limit is a ceiling and not a suggestion — a non-positive limit is a rejection, a
	// negative offset is a rejection — and a rejected read writes nothing.
	ListAreasPage(ctx context.Context, limit, offset int) ([]Area, error)

	// CountAreas returns how many area rows exist, PAGELESS: it is the total the document
	// counts, so the page count is not the page's own size (the board's header rule).
	CountAreas(ctx context.Context) (int, error)
}

// AreaMember is one internal account that belongs to an area (RF7: "les asigna
// staff"; PRD §3.7: "staff miembros (N:M con `accounts`)"). It carries the
// display name because the Owner reads the membership as a list of people, not as
// a list of UUIDs.
type AreaMember struct {
	// AccountID is the internal UUID of the accounts row.
	AccountID string

	// DisplayName is the human-facing name of that account (empty when the row
	// does not carry one).
	DisplayName string
}

// AreaUsage is what deleting one area would affect (RF7's delete, RF6's double
// gate). It is a read-only projection: the delete itself is what the area store's
// DeleteArea performs, and this struct is the fact the first gate states so the
// Owner confirms an operation whose consequences are named instead of guessed.
type AreaUsage struct {
	// TicketCount is the number of tickets that currently sit in the area. They
	// are not deleted: their area pointer is cleared (the schema's ON DELETE SET
	// NULL), so they return to the unassigned pool of no area.
	TicketCount int

	// MemberCount is the number of internal accounts that are members of the
	// area. Their membership rows die with the area.
	MemberCount int

	// DefaultForTypes names the ticket types that declare this area as their
	// default, ordered by name. Their workflows keep existing; they simply stop
	// having a fixed area.
	DefaultForTypes []string
}

// AccountDirectory answers "does this internal account exist?".
//
// It is a one-method port because the area assignment (RF7) is its only consumer:
// assigning staff to an area has to name a real accounts row, and the semantic
// rejection ("no existe una cuenta con ese identificador") is the use case's
// phrasing of that answer — a bare foreign-key violation would reach the Owner as
// an internal error.
type AccountDirectory interface {
	// AccountExistsByID reports whether an accounts row carries this internal
	// UUID.
	AccountExistsByID(ctx context.Context, id string) (bool, error)
}

// InternalAccount is one internal account as the business configures it (RF16's
// staff settings: "staff (roles, `is_bookable`, horarios)"). It is a domain entity,
// so it carries no wire tags: the transport adapters map it.
//
// The human-readable identity is DisplayName, which the schema declares NOT NULL
// DEFAULT ” — so a row MAY carry no name at all, and Email is then the only
// identity it has. That is the schema's fact, not a limit of this read: the panel
// falls back to Email instead of inventing a name, and never shows the UUID to the
// person configuring the team.
type InternalAccount struct {
	// ID is the internal UUID primary key.
	ID string

	// DisplayName is the human-facing name, or the empty string when the row was
	// created without one (the column's default).
	DisplayName string

	// Email is the login identifier and the account's one identity when
	// DisplayName is empty.
	Email string

	// Role is the stored role text, verbatim ("owner", "admin", "staff"). It
	// travels unmapped for the same reason domain.AccountCredentials.Role does: the
	// domain does not import internal/auth, and a consumer that acts on it goes
	// through auth.Role.Valid, which rejects an unknown value instead of defaulting
	// one.
	Role string

	// IsActive is the row's is_active flag. A deactivated account is listed: the
	// person configuring the team needs to see who is turned off.
	IsActive bool

	// IsBookable is the bookable-staff flag of RF10 ("staff con `is_bookable` tiene
	// horarios semanales, excepciones y `buffer_min` opcional").
	IsBookable bool

	// BufferMinutes is the optional gap between appointments (RF10). Nil means the
	// column is NULL — "no buffer configured" — which the schema keeps distinct from
	// 0, an explicit "no gap needed".
	BufferMinutes *int
}

// InternalAccountStore is the driven port of the internal-accounts read: the team
// the Owner and the Admin configure from the panel's settings (RF16).
//
// It is a WRITE-FREE read, and it is deliberately not the directory every layer
// gets: who may read it is the use case's decision (usecase.AccountsAdmin re-asserts
// the business-settings role rule), and the accounts a ticket or an area already
// names are resolved through AccountNameReader, which cannot enumerate.
type InternalAccountStore interface {
	// ListInternalAccounts returns every INTERNAL account (owner, admin and staff —
	// a client is a customer, never part of the team), ordered by display name and
	// then by e-mail. A business with only the bootstrap Owner answers one row; an
	// empty slice is possible in theory and is not an error.
	ListInternalAccounts(ctx context.Context) ([]InternalAccount, error)
}

// AccountNameReader is the narrow read of the display names of accounts a caller
// ALREADY named: the assignee of the tickets on one board page, the assignee of one
// ticket.
//
// It exists as its own port instead of a method of InternalAccountStore for two
// reasons that are both about privilege:
//
//   - the board and the ticket detail are read by EVERY internal role, while the
//     team listing of RF16 is Owner and Admin only. Sharing one interface would make
//     every staff request carry a method that enumerates the team;
//   - it cannot enumerate: it answers names for the ids it is given, so it cannot be
//     turned into "who works here?" by a caller that may not ask (least privilege,
//     AGENTS.md §Cybersecurity).
//
// A missing row is simply absent from the answer: the panel then renders the id it
// already had, which is honest and never a blank cell.
type AccountNameReader interface {
	// AccountDisplayNames returns the display name of each internal account in
	// accountIDs. Ids no row carries are absent from the map, and an account whose
	// display_name is empty maps to the empty string (the caller decides the
	// fallback). An empty input answers an empty map without touching the database.
	AccountDisplayNames(ctx context.Context, accountIDs []string) (map[string]string, error)
}

// AccountStanding is what the panel needs about the account a session belongs to:
// whether the row exists, the role it carries verbatim and whether it is active.
//
// It is the identity fact of one request, never an authorization: the consumer maps
// Role through auth.Role and rejects anything that is not an internal role (fail
// closed), and every use case re-asserts its own role rule.
type AccountStanding struct {
	// Exists reports whether an accounts row carries the id.
	Exists bool

	// Role is accounts.role verbatim ("owner", "admin", "staff", "client", or a
	// corrupt value). It is not mapped to an authorization type in this layer.
	Role string

	// Enabled mirrors accounts.is_active; only the stored 1 means enabled.
	Enabled bool
}

// AccountStandingReader is the panel's narrow identity read of ONE account row by id.
//
// It lives beside AccountNameReader instead of reusing the assignment precondition's
// read (TicketsRepo.AccountEligibility): the panel resolves the identity of a session
// per request, while assignment checks the destinee of a ticket. Both answer the same
// three facts from the accounts table, but each adapter owns its own read so the panel
// does not borrow a read from another use case. It cannot enumerate accounts.
type AccountStandingReader interface {
	// AccountStanding returns existence, verbatim role and active flag for accountID.
	// A missing row answers the zero value (Exists=false) and is not an error; an
	// empty id is rejected.
	AccountStanding(ctx context.Context, accountID string) (AccountStanding, error)
}

// AlertKind is the closed alert vocabulary of PRD §3.7 ("`alerts`: Alertas
// pendientes — tipo (overdue/on-enter/on-exit/inactividad/nuevo-ticket/
// posible-duplicado/seguimiento-lead)").
//
// It is closed on purpose, and unlike ticket_events.kind the schema CHECKs it: the
// kinds are a product taxonomy that does not grow with the business's
// configuration, so a new kind is a product change (a migration), not a value a
// caller may invent. F2 only PRODUCES four of them (overdue, on-enter, on-exit and
// nuevo-ticket); the rest are declared because the queue they live in is the same
// one RF11 describes, and a consumer that reads the stored queue must be able to
// name every kind it may find.
type AlertKind string

const (
	// AlertKindOverdue is the VENCIDO deadline alert of RF6: "un estado con
	// `deadline_hours=48` ... cuando el scheduler corre pasada la fecha ... se
	// genera una alerta `overdue` pendiente para el área asignada". It is the only
	// tick-driven alert of F2.
	AlertKindOverdue AlertKind = "overdue"

	// AlertKindOnEnter is the configured notification of entering a state
	// (RF6: "notificación on-enter/on-exit"). The ENGINE produces it inside the
	// transition, never the scheduler: polling cannot order a state change.
	AlertKindOnEnter AlertKind = "on-enter"

	// AlertKindOnExit is the configured notification of leaving a state.
	AlertKindOnExit AlertKind = "on-exit"

	// AlertKindInactivity is the inactivity reminder of F5 (the F2 scheduler
	// skeleton does not produce it).
	AlertKindInactivity AlertKind = "inactividad"

	// AlertKindNewTicket is the "un ticket nuevo entró al área" alert (RF11:
	// "tickets nuevos por área"), produced by the creation when the ticket's type
	// declares a default area.
	AlertKindNewTicket AlertKind = "nuevo-ticket"

	// AlertKindPossibleDuplicate is the duplicate-contact alert the registration
	// seam may raise (its producer is not part of F2).
	AlertKindPossibleDuplicate AlertKind = "posible-duplicado"

	// AlertKindLeadFollowUp is the lead follow-up alert of F5.
	AlertKindLeadFollowUp AlertKind = "seguimiento-lead"
)

// The two states of the queue (PRD §3.7: "estado (pending/sent)"). They are
// values of the schema's CHECK, not a vocabulary a caller passes: the insert is
// always pending and the only write that changes it is the delivery report.
const (
	// AlertStatePending is an alert Hermes has not delivered yet.
	AlertStatePending = "pending"

	// AlertStateSent is an alert Hermes reported as delivered.
	AlertStateSent = "sent"
)

// Alert is one row of the pending-alert queue (PRD §3.7): what happened, who has
// to be told and the data the message needs.
//
// It is a domain entity, so it carries no wire tags and no SQL: the transport maps
// it to its own wire shape and the adapter maps it to columns.
type Alert struct {
	// ID is the internal UUID primary key, generated by the application layer
	// (the same convention every entity of this product follows).
	ID string

	// Kind is the closed vocabulary of what the alert is about.
	Kind AlertKind

	// ClientID, AccountID and AreaID are the possible targets. At least one is
	// set — the schema CHECKs it, because an alert nobody can be told about could
	// never be delivered and would sit in the queue forever. F2 targets the AREA
	// of the ticket (RF6: "para el área asignada") and falls back to the assigned
	// account; it never targets the client (a client is the SUBJECT of a
	// notification, not a recipient of an internal one).
	ClientID  string
	AccountID string
	AreaID    string

	// State is the stored lifecycle state: empty on insert (the column defaults to
	// 'pending') and 'sent' after the delivery report.
	State string

	// Payload is a JSON object document carrying what the message needs (the
	// ticket id, the state, the deadline). The schema CHECKs json_valid, so every
	// reader can parse it; the INSERT writes '{}' when the kind needs no data.
	Payload string

	// CreatedAt is the stored insertion instant, and SentAt the instant Hermes
	// reported the delivery. Both are ISO-8601 UTC and both are written by the
	// database (a caller never chooses when a row was created or delivered).
	CreatedAt string
	SentAt    string
}

// OverdueTicket is one ticket whose configured deadline has passed: the read side
// of RF6's overdue rule.
//
// It carries the two columns the target precedence needs instead of a decided
// target: "area_id → assigned account" is an application rule (it decides who is
// told), and keeping the decision out of the adapter is what lets a use-case test
// pin it without a database.
type OverdueTicket struct {
	// TicketID is the internal UUID of the overdue ticket.
	TicketID string

	// AreaID is the area the ticket sits in, or empty when its type declares no
	// default area (the 'consulta' seed).
	AreaID string

	// AccountID is the internal account the ticket is assigned to, or empty when
	// it is in the unassigned pool.
	AccountID string

	// DeadlineAt is the stored deadline the ticket has passed. It is part of the
	// alert's dedupe key: the same ticket re-arms only when this instant changes.
	DeadlineAt string
}

// PendingAlertQuery is the filter of one page of the pending queue (RF11's
// `get_pending_alerts`).
//
// The narrowing mirrors RF8: owner and admin read the whole queue, a staff member
// reads the alerts of the areas it belongs to plus the ones addressed to its own
// account. Like dto.TicketVisibility, the narrowing is NEVER transported — the
// application layer computes it from the resolved caller, so no request body can
// widen it.
type PendingAlertQuery struct {
	// Unrestricted removes all narrowing: the caller manages the workflow (owner
	// or admin). The zero value is NOT unrestricted, so a view that was never
	// computed sees less, not more.
	Unrestricted bool

	// ViewerID is the internal UUID of the staff account the page is bound to
	// (the account-targeted half of the filter). Empty in the unrestricted view.
	ViewerID string

	// AreaIDs are the areas the caller belongs to (the area-targeted half). Empty
	// means the caller belongs to none, so it sees only what is addressed to its
	// own account.
	AreaIDs []string

	// Limit is the page size already normalized by the application layer.
	Limit int

	// Offset is the number of alerts to skip.
	Offset int
}

// AlertStore is the driven port of the pending-alert queue (RF11, PRD §3.7
// `alerts`).
//
// The port has exactly the five operations F2 gives a live consumer:
//
//   - the two writes the engine and the sweeper need (one alert of a known kind,
//     and the overdue one whose dedupe key must be applied by the statement that
//     inserts it),
//   - the scan the sweeper reads,
//   - the page the `get_pending_alerts` tool returns,
//   - the delivery report `mark_alert_as_sent` sends.
//
// Nothing here sends a message: RF11 is explicit that "el backend jamás envía
// mensajes por sí mismo" — the queue is the whole contract with Hermes.
type AlertStore interface {
	// InsertAlert enqueues one alert of any kind, exactly as it is given. The
	// adapter inserts it unconditionally: the event-driven kinds are produced by
	// the operation that caused them (a state change, a creation), which happens
	// once, so there is nothing to dedupe.
	InsertAlert(ctx context.Context, alert Alert) error

	// ListOverdueTickets returns the open tickets whose stored deadline is before
	// now, oldest deadline first.
	//
	// "Open" is the configuration-derived rule the ticket reads already use (a
	// state with at least one outgoing transition), never `closed_at IS NULL`: the
	// F1 rows converted by migration 5 carry no closed_at, so that column would
	// read them all as open (L10).
	ListOverdueTickets(ctx context.Context, now string) ([]OverdueTicket, error)

	// InsertOverdueAlert enqueues one overdue alert, reporting created=false when a
	// pending OR sent alert already exists for the same (ticket, deadline_at).
	//
	// The dedupe lives HERE — in the statement that writes the row — instead of in
	// the caller, for the reason the sweeper runs on a timer: a scan and an insert
	// separated by a round trip can both observe "no alert yet" and enqueue the
	// same overdue twice. The key is the ticket plus the DEADLINE, not the ticket
	// alone, so a ticket that enters a new state with a new deadline is alerted
	// again (the RF11 criterion: an alert is delivered once, and a new fact is a
	// new alert).
	InsertOverdueAlert(ctx context.Context, alert Alert) (created bool, err error)

	// ListPendingAlerts returns one page of the pending queue, oldest first, in the
	// order of the alerts_pending_idx index (created_at, id) — the order the RF11
	// criterion pins: alerts accumulated while Hermes was down arrive "en orden,
	// sin duplicados".
	ListPendingAlerts(ctx context.Context, query PendingAlertQuery) ([]Alert, error)

	// MarkAlertSent records the delivery of the alert id and returns the row as it
	// is stored afterwards.
	//
	// Re-marking an alert that was already sent is SUCCESS, not a failure: Hermes
	// retrying a delivery report it is not sure about must not surface an error,
	// and the first sent_at is the honest instant of delivery (the second report is
	// a repeat, not a second delivery). found=false means no alert carries that id,
	// which the use case phrases as its Spanish rejection.
	MarkAlertSent(ctx context.Context, id string) (alert Alert, found bool, err error)
}

// InactiveClient is one client the inactivity rule must consider: who it is and
// the instant its derived activity happened.
type InactiveClient struct {
	// ClientID is the internal UUID of the client.
	ClientID string

	// DisplayName is the client's stored name, verbatim. The EMPTY string is
	// meaningful — the schema defaults it to '' for a client that arrived through a
	// channel that carried no name — and the screen is the layer that decides what an
	// unnamed client reads as.
	DisplayName string

	// Identifier is the client's RAW stored natural identifier, exactly as
	// ClientActivity.Identifier is: the phone, or the e-mail when the row has no
	// phone. Masking is the application layer's job (auth.MaskIdentifier), never the
	// adapter's — a store that masked would make the raw value unavailable to any
	// other reader, and one that formatted would turn a PII convention into a
	// persistence contract.
	//
	// The reminder does not need it (its dedupe key is the pair below); it travels
	// because the loyalty report names a client by its person, and that report reads
	// this same port instead of deriving "inactivity" a second time.
	Identifier string

	// ActivityAt is the DERIVED activity instant, in the schema's layout (ISO-8601
	// UTC, milliseconds, trailing Z). It is part of the alert's dedupe key, so it is
	// compared as a string against the stored payload and never reformatted.
	ActivityAt string
}

// InactivityStore is the driven port of RF12's inactivity reminder (PRD §3.7
// `alerts`, kind 'inactividad').
//
// It is a separate port from AlertStore on purpose: the reminder's READ is a
// question about the business's history (who has not been seen for a while) and
// its dedupe key is that history's own instant, so the two halves belong to the
// rule that consumes them rather than to the generic queue.
//
// # The derived activity instant
//
// There is no `last_activity` column, and there is not going to be one: a stored
// timestamp would have to be re-stamped by every writer that touches a client's
// history (a ticket created, a ticket updated, an event appended, a booking made,
// an appointment moved), and a single missed writer would resurrect a reminder for
// a client who is present.
//
// The activity of a client is therefore DERIVED, and it is the GREATEST of:
//
//   - `clients.created_at`,
//   - the client's `tickets.created_at` and `tickets.updated_at`,
//   - `ticket_events.created_at` of that client's tickets,
//   - `bookings.created_at` of that client,
//   - `bookings.starts_at` of that client's bookings in state 'activa' — an
//     appointment already on the calendar is engagement even when it is still in
//     the FUTURE (the client booked it, and the business is expecting them).
//
// Registration is the FLOOR: a client with no history at all is judged by
// `clients.created_at`, so nobody is born already inactive and the rule never
// needs a special case for the row it just created.
//
// # Who is never a candidate
//
// Clients with `merged_into IS NOT NULL` are EXCLUDED: an absorbed row no longer
// resolves (RF3's soft merge), so it can never be delivered to and must never
// produce a reminder. The survivor of the merge carries the history that matters.
type InactivityStore interface {
	// ListInactiveClients returns the clients whose derived activity instant is
	// STRICTLY before cutoff, oldest activity first (ties broken by client id, so the
	// order is deterministic).
	//
	// A client whose activity lands exactly ON the cutoff is NOT inactive: the rule is
	// "more than the configured days without activity", and the boundary belongs to
	// the client, not to the reminder.
	ListInactiveClients(ctx context.Context, cutoff string) ([]InactiveClient, error)

	// InsertInactivityAlert enqueues one inactivity reminder, reporting created=false
	// when one already exists for the same (client_id, activity_at), pending OR sent.
	//
	// The dedupe lives HERE — in the statement that writes the row — for the reason
	// the overdue insert applies it: a scan and an insert separated by a round trip
	// can both observe "no alert yet" and enqueue the same reminder twice.
	//
	// The key is the client PLUS the activity instant, and that pair is what makes
	// the no-spam rule and the re-arming rule the same sentence:
	//
	//   - a client that STAYS inactive is never re-alerted, because its derived
	//     instant does not move while nothing happens;
	//   - a client that becomes active again and LATER crosses the threshold a second
	//     time IS alerted again, because the new activity produced a new instant.
	//
	// Keying on the client alone would silence the second absence forever; keying on
	// nothing would spam every tick.
	InsertInactivityAlert(ctx context.Context, alert Alert, activityAt string) (created bool, err error)
}

// StaleSaleTicket is one sale ticket the lead follow-up rule must consider: which ticket it is, who
// sells it and the instant its history last moved.
type StaleSaleTicket struct {
	// TicketID is the internal UUID of the ticket.
	TicketID string

	// AccountID is the internal account the ticket is ASSIGNED to, and therefore the recipient of the
	// follow-up. It is never empty: the port excludes the unassigned pool (see LeadFollowUpStore).
	AccountID string

	// ActivityAt is the ticket's MOST RECENT EVENT instant, in the schema's layout (ISO-8601 UTC,
	// milliseconds, trailing Z). It is part of the alert's dedupe key, so it is compared as a string
	// against the stored payload and never reformatted.
	ActivityAt string
}

// LeadFollowUpStore is the driven port of RF23's lead follow-up alert (PRD §3.7 `alerts`, kind
// 'seguimiento-lead'): the sale tickets that went quiet after a purchase link was sent, and the
// insert with its dedupe.
//
// It is a separate port from AlertStore and from InactivityStore for the reason the inactivity one
// already documents: the follow-up's READ is a question about a ticket's own history, and its dedupe
// key is that history's own instant, so both halves belong to the rule that consumes them.
//
// # Who is a candidate, and why each clause is there
//
// The rule is RF23's criterion (S9): "Dado un ticket 'venta' con link enviado y sin compra
// confirmada pasado el umbral, cuando corre el scheduler, entonces genera una única alerta
// `seguimiento-lead` al vendedor asignado (sin repetir hasta nueva actividad)". Read as clauses:
//
//   - the ticket's TYPE is the seeded 'venta' type, keyed on its internal ID and never on its
//     name: the name is editable from the panel, and a rename must not silently stop the rule.
//   - the ticket is still OPEN by the CONFIGURATION-derived rule — a state with at least one
//     outgoing transition, `(t.ticket_type_id, t.state) IN (SELECT ticket_type_id, from_state FROM
//     ticket_transitions)` — and never `closed_at IS NULL`: the F1 rows carry no closed_at, so that
//     column would read a finished sale as open.
//   - it carries at least one 'link enviado' event, the event the sale flow records when Hermes
//     shares the purchase link. A sale ticket nobody sent a link for is not a lead waiting for a
//     follow-up.
//   - it is ASSIGNED to an account. An unassigned ticket produces NO alert, fail-closed: the schema
//     CHECKs that an alert carries a target, and inventing one (the area, the client) would address
//     the wrong person. The same rule ticketAlertTarget applies for tickets.
//
// # The window is measured from the last EVENT, not from the link
//
// The instant is the ticket's most recent event of ANY kind, and the window is measured from it.
// The criterion says "sin repetir hasta nueva actividad", and in this product an event IS activity:
// a seller who logs a note or moves the ticket is working it, so the clock starts over. Measuring
// from the link event instead would alert a seller who is demonstrably still on the sale.
type LeadFollowUpStore interface {
	// ListStaleSaleTickets returns the sale tickets whose most recent event instant is STRICTLY
	// before cutoff, oldest activity first (ties broken by ticket id, so the order is
	// deterministic).
	//
	// A ticket whose activity lands exactly ON the cutoff is NOT stale: the rule is "more than the
	// configured days without activity", and the boundary belongs to the ticket, not to the alert.
	ListStaleSaleTickets(ctx context.Context, cutoff string) ([]StaleSaleTicket, error)

	// InsertLeadFollowUpAlert enqueues one follow-up alert, reporting created=false when one already
	// exists for the same (ticket_id, activity_at), pending OR sent.
	//
	// The dedupe lives HERE — in the statement that writes the row — for the reason the inactivity
	// insert applies it: a scan and an insert separated by a round trip can both observe "no alert
	// yet" and enqueue the same follow-up twice.
	//
	// The key is the ticket PLUS the activity instant, and that pair is what makes the no-spam rule
	// and the re-arming rule the same sentence: a ticket that stays quiet is never re-alerted (its
	// instant does not move), while a ticket that sees activity and later crosses the threshold a
	// second time IS alerted again (the new activity produced a new instant).
	//
	// The alert is always written PENDING (the column's default) and targets the ACCOUNT: the sweep
	// never sends anything (S13), and Hermes is the one that delivers.
	InsertLeadFollowUpAlert(ctx context.Context, alert Alert, ticketID, activityAt string) (created bool, err error)
}

// --- F3: bookings on bookable staff (RF10) ---------------------------------
//
// The three ports below are what the booking use cases of T3/T5 consume: the
// appointments themselves, the availability a bookable account declares, and the
// per-class durations of the business profile. They are interfaces only — no
// adapter exists in this work unit, and nothing here knows how a row is stored.
//
// The carriers are domain entities (Booking, ScheduleEntry, HoursException) and
// the maps of the duration rule, never wire shapes: the transport adapters of T4
// map them, and the persistence adapter of T3 materializes them.

// BookingRange narrows a booking read to a window of instants.
//
// Both bounds are ISO-8601 UTC instants in the schema's format (millisecond
// precision, trailing Z), because that is what the columns store and what the
// overlap comparison reads. An empty bound is unbounded on that side: the client
// history read passes neither, the agenda of a day passes both.
type BookingRange struct {
	// From is the inclusive lower bound of the window, or empty for unbounded.
	From string

	// To is the exclusive upper bound of the window, or empty for unbounded.
	To string
}

// DateRange narrows an exception read to a window of calendar dates.
//
// Both bounds are YYYY-MM-DD and INCLUSIVE on both ends — a date range is spoken
// that way ("del 24 al 31 de diciembre"), and an exception that starts before the
// window or ends after it still touches it. Empty bounds are unbounded.
type DateRange struct {
	// From is the inclusive first date of the window, or empty for unbounded.
	From string

	// To is the inclusive last date of the window, or empty for unbounded.
	To string
}

// BookingStore is the driven port of the appointments (RF10, PRD §3.7
// `bookings`).
//
// THE NO-OVERBOOKING CONTRACT (RF10: "dos reservas activas no pueden solaparse
// para el mismo staff agendable; el intento se rechaza con error semántico y no
// escribe nada"):
//
//   - InsertBooking and RescheduleBooking MUST reject the write when an ACTIVE
//     booking of the same account_id intersects the requested window, where two
//     windows intersect when `existing.starts_at < new.ends_at AND
//     existing.ends_at > new.starts_at` (half-open: an appointment that ends at
//     10:30 leaves the 10:30 slot free).
//   - The verdict is taken from the WRITE, inside the transaction that writes the
//     row, and it is reported as domain.ErrBookingOverlap. Nothing is written in
//     that case: the rejection is total, never a partial booking the caller has to
//     undo.
//   - It cannot be a prior read: a check-then-insert leaves exactly the race the
//     rule exists to close (two callers, two reads, two inserts), and the agent
//     calling the tools is concurrent by nature.
//   - Only 'activa' blocks. 'cancelada' frees the window (RF10 criterion: "queda
//     cancelada y el slot vuelve a estar disponible") and 'reprogramada' is the
//     history of a superseded row.
//   - The staff's optional buffer between appointments is NOT part of this
//     comparison: the buffer widens what the slot calculation offers (T2), and a
//     caller that wants it respected passes the buffer-inclusive window.
type BookingStore interface {
	// InsertBooking stores one appointment as given. The state is the entity's
	// ('activa' for a new booking) and the ID is generated by the application
	// layer: the adapter never invents identity nor decides lifecycle.
	//
	// The no-overbooking contract above applies: a colliding request reports
	// domain.ErrBookingOverlap and writes nothing.
	InsertBooking(ctx context.Context, booking Booking) error

	// CancelBooking marks the booking id as 'cancelada', which frees its window,
	// and returns the row as it is stored afterwards.
	//
	// Cancelling an already-cancelled booking is SUCCESS and changes nothing: the
	// client retrying a cancellation over a flaky channel must not read a failure,
	// and the window was already free. found=false means no booking carries that
	// id, which the use case phrases as its Spanish rejection.
	CancelBooking(ctx context.Context, id string) (booking Booking, found bool, err error)

	// RescheduleBooking moves the appointment previousID to next, in one
	// transaction that is all-or-nothing:
	//
	//   - the previous row becomes 'reprogramada'. It keeps its ORIGINAL window,
	//     because that is the history of what was moved, and it is no longer active
	//     — so the time it occupied is free again;
	//   - next is inserted as a new row with the new window (the application layer
	//     generates its ID and fills every field; the adapter copies nothing
	//     implicitly), subject to the same no-overbooking contract as
	//     InsertBooking.
	//
	// Superseding instead of updating in place is what keeps RF10's two rules
	// coherent: only an ACTIVE booking collides, and a rescheduled appointment
	// still has to occupy its new slot. found=false means no booking carries
	// previousID, in which case nothing is written.
	//
	// SUPERSEDED ROWS ARE HISTORY AND ARE NEVER REUSED. Consequence, stated here
	// instead of being left to be discovered: rescheduling the same appointment
	// twice supersedes the row the FIRST reschedule created (that is the current
	// active one), so the transaction writes one more history row and one more
	// active row — the chain of 'reprogramada' rows IS the history of the
	// appointment, and no row is ever mutated back into service. A caller that
	// passes the id of a 'reprogramada' row is moving history, and the use case
	// rejects it (only an active booking can be reprogrammed); this port does not
	// decide lifecycle, so it reports ids and windows, never "the state is wrong".
	RescheduleBooking(ctx context.Context, previousID string, next Booking) (Booking, bool, error)

	// BookingsByAccount returns every booking of the staff account that
	// intersects the window, ordered by starts_at, in every state (the state is
	// the caller's filter: the agenda shows all, the occupancy query wants
	// 'activa'). It is the read behind both "la agenda del propio staff" and the
	// occupancy half of the slot calculation.
	BookingsByAccount(ctx context.Context, accountID string, window BookingRange) ([]Booking, error)

	// BookingsByClient returns every booking of the client that intersects the
	// window, ordered by starts_at, in every state — the client's history and the
	// "do I already have an appointment?" answer.
	BookingsByClient(ctx context.Context, clientID string, window BookingRange) ([]Booking, error)
}

// ScheduleStore is the driven port of the availability a bookable staff account
// declares (PRD §3.7 `schedules` / `hours_exceptions`, RF10).
//
// The weekly schedule is an AGGREGATE, not a set of rows to patch: it is read as
// one week and saved as one week (ReplaceSchedule, inside one transaction), for
// the same reason the workflow config is saved as a whole — a half-saved week is
// availability the business never declared. Exceptions are individual rows,
// because they are created and removed one at a time ("bloqueame el 25").
//
// Every entry and every exception crossing this port is validated by the caller
// (ScheduleEntry.Validate, HoursException.Validate): the adapter persists what it
// is given, the domain owns the rules.
type ScheduleStore interface {
	// ListSchedule returns the weekly availability of the account, ordered by
	// weekday and start minute. An account with no configured week answers an
	// empty slice, and the slot calculation then offers nothing — a bookable staff
	// member with no schedule is not available, which is fail-closed.
	ListSchedule(ctx context.Context, accountID string) ([]ScheduleEntry, error)

	// ReplaceSchedule replaces the whole weekly availability of the account with
	// entries, in one transaction: an empty slice clears it. Every row of the
	// previous week that is not in the new one disappears — that is what "the
	// business edited its hours" means.
	ReplaceSchedule(ctx context.Context, accountID string, entries []ScheduleEntry) error

	// ListExceptions returns the exceptions of the account that touch the date
	// window (an exception starting before the window or ending after it still
	// touches it), ordered by start date and start minute. Both directions are
	// returned together: the caller applies RF10's rule
	// (`horario semanal ∪ ventanas extra − bloqueos`, the block winning on overlap),
	// which is why the kind travels with each row.
	ListExceptions(ctx context.Context, accountID string, window DateRange) ([]HoursException, error)

	// SaveException inserts the exception when its ID is new and replaces it when
	// it exists, refreshing updated_at. The ID is generated by the application
	// layer; the account, the direction, the dates and the window come from the
	// entity.
	SaveException(ctx context.Context, exception HoursException) (HoursException, error)

	// DeleteException removes the exception id of the account. The account is part
	// of the filter on purpose: an id from another staff member's calendar must not
	// be deletable by naming it. found=false means the pair does not exist, in
	// which case nothing was written.
	DeleteException(ctx context.Context, accountID, id string) (bool, error)
}

// BookingProfileStore is the driven port of the per-class appointment durations
// (RF10: "el negocio configura la duración de cada clase
// (service_min/onsite_min/delivery_min)").
//
// It is the write and read half of EffectiveDuration: the class defaults live in
// business_profile, and the item override (catalog_items.duration_min) comes from
// the catalog, never from here.
//
// The compatibility alias of PRD §3.7 (`default_delivery_min`) is folded by the
// adapter on the READ: the delivery default is delivery_min, and the alias is
// consulted only when delivery_min is NULL. A write always targets delivery_min,
// so the alias can never become a second, diverging source of truth.
type BookingProfileStore interface {
	// LoadKindMinutes returns the configured duration of each appointment class,
	// in minutes. Only classes the business configured are present: a missing key
	// means "not configured", and EffectiveDuration turns that into its Spanish
	// rejection — never into a zero-minute appointment.
	LoadKindMinutes(ctx context.Context) (map[BookingKind]int, error)

	// SaveKindMinutes writes the duration of every class present in kindMinutes,
	// in one transaction, so a rejected save leaves the previous configuration
	// intact. A class absent from the map is left as it is; the application layer
	// validates each value against the 1..MaxBookingDurationMin rule of
	// EffectiveDuration before calling.
	SaveKindMinutes(ctx context.Context, kindMinutes map[BookingKind]int) error
}

// BusinessTimezoneStore is the driven port of the business timezone: the zone
// every appointment of RF10 is expressed in, stored as business data.
//
// It is NOT deployment configuration. A deployment may serve one business whose
// staff, clients and reminders live in a zone that has nothing to do with where
// the binary happens to run, and the value must travel with the data (backup,
// restore, migration) instead of with the container's TZ. That is why it lives
// in business_profile and why the bootstrap subcommand (setup --timezone) is the
// only writer besides the panel of F4.
//
// # An empty answer is "not configured"
//
// LoadTimezone answers "" when the business never configured its zone, and that
// is not an error: the profile row itself may not exist yet. The booking tools
// turn an empty answer into their Spanish rejection ("el negocio todavía no
// configuró su zona horaria"), which is the fail-closed behavior — a booking in
// an invented zone is worse than a booking that asks the owner to configure one.
//
// UTC is a legal business timezone and must never be confused with "unset": a
// business that works in UTC is configured, and its appointments are unambiguous.
// A UTC default, or reading an unset column as UTC, would erase that distinction
// in the direction that silently moves appointments.
type BusinessTimezoneStore interface {
	// LoadTimezone returns the stored IANA name of the business timezone, or ""
	// when it was never configured. A missing profile row is "not configured",
	// never a failure.
	//
	// The returned value is what the file holds. A reader that acts on it (the
	// booking tools, the startup log) asks the runtime whether it can load the
	// name: the write path validates it, but a restored or hand-edited file can
	// still carry a name this binary's zone database does not know.
	LoadTimezone(ctx context.Context) (string, error)

	// SaveTimezone stores the IANA name of the business timezone and refuses —
	// writing nothing — when the name is empty or when the runtime cannot load it
	// (time.LoadLocation is the arbiter: the vocabulary is the tz database, not a
	// list this product maintains).
	//
	// It creates the single business_profile row when it does not exist yet,
	// because nothing else in the product creates it: the panel that will own the
	// profile is F4. Creating it requires a name for the business, which is what
	// businessName is for; a blank businessName on a missing row is therefore a
	// refusal (there is nowhere to store the zone, and inventing a business name
	// is not this port's job). On an existing row, a non-blank businessName
	// updates the name and a blank one leaves it untouched.
	//
	// Every rejection leaves the row exactly as it was: the write is one
	// transaction, and a refused save is not a partially written one.
	SaveTimezone(ctx context.Context, iana string, businessName string) error
}

// --- F4 T6: the business profile (RF16) ------------------------------------
//
// The ports below are the profile the owner edits from the panel: the single row of
// business_profile as RF16's settings screen reads it and writes it, section by section.
//
// The row is ONE row of the product (id pinned to 1 by the schema's CHECK) and it is owned
// by several surfaces at once: the bootstrap subcommand owns the timezone
// (BusinessTimezoneStore, RF10), the booking use cases own the per-class durations
// (BookingProfileStore, RF10), and this port owns the identity, the contact channels, the
// address and the loyalty threshold. Each of them writes its OWN columns and none of them
// rewrites the row, which is why none of them can lose another one's edit.

// BusinessProfile is the business's profile as the settings surface reads it.
//
// It carries the columns RF16's screen shows and nothing else. The exclusions are decisions,
// not omissions:
//
//   - timezone is read and written by BusinessTimezoneStore (`setup --timezone` owns it, and
//     RF10's appointments are expressed in it). Two writers of one column would be two owners
//     of the zone, and a second one would eventually disagree with the first.
//   - service_min/onsite_min/delivery_min (and the compatibility alias) belong to
//     BookingProfileStore: they are RF10's booking defaults, not contact data.
//   - lead_followup_days IS here, because an alert reads it: RF23's follow-up rule
//     (`LeadFollowUpStore` below) judges a sale ticket against it, so the threshold is a
//     configuration the product applies and the panel must be able to edit. Until T5 it was
//     excluded for the opposite reason — a settings field that configures a rule nothing applies
//     is a knob that lies.
//
// SocialLinks is the schema's JSON object map (network → URL, "instagram" → "https://…")
// materialized: the entity never carries a JSON document, and the adapter is what marshals
// and parses it.
type BusinessProfile struct {
	// Name is the business name. It is the schema's only NOT NULL text column of the row, which
	// is why the identity section is the one that can create the row.
	Name string

	// Description is the short description Hermes quotes when a client asks what the business
	// does. The empty string is the schema's default and means "not written yet".
	Description string

	// Phone is the number clients call (PRD §3.7: "`phone` (llamadas, distinto del
	// `messenger_id`)"), and Email the address they write to. Both are optional and both are
	// NULL when the business did not publish one.
	Phone string
	Email string

	// WebsiteURL and OnlineStoreURL are the business's web and its online store (the fallback
	// RF4's sales flow points a client at). Empty means "not published".
	WebsiteURL     string
	OnlineStoreURL string

	// SocialLinks is the network → URL map. An empty map is the schema's default '{}'.
	SocialLinks map[string]string

	// Address is where the business is, and MapsURL the link Hermes hands to a client who is
	// driving there. Lat and Lng are the optional coordinates of that address.
	//
	// Lat and Lng are a PAIR: the schema constrains each range, and the pair rule ("both or
	// neither, and only with an address") is the use case's, applied before the write.
	Address string
	Lat     *float64
	Lng     *float64
	MapsURL string

	// InactivityDays is RF12's threshold: a client with no activity for more days than this
	// earns one inactivity reminder. Nil is the column's NULL — "no reminder configured" — and
	// the schema keeps it distinct from any positive number.
	InactivityDays *int

	// LeadFollowupDays is RF23's threshold: a sale ticket whose seller sent the purchase link and
	// that has had no activity for more days than this earns one follow-up alert for the assigned
	// account. Nil is the column's NULL — "no follow-up configured" — the same distinction
	// InactivityDays makes.
	LeadFollowupDays *int
}

// BusinessIdentity is the identity-and-channels section of the profile (RF16: "perfil del
// negocio y canales"). It is the section that CREATES the row, because Name is the only
// NOT NULL text column business_profile declares.
//
// messenger_platform / messenger_id are NOT part of it, and the reason is the schema's own
// (ddlBusinessProfile): the channel pairing configuration lives in Hermes' runtime
// configuration, the columns were deferred by that comment, and the panel cannot edit a column
// that does not exist. The business's channel is configured where the channel runs.
type BusinessIdentity struct {
	Name           string
	Description    string
	Phone          string
	Email          string
	WebsiteURL     string
	OnlineStoreURL string
	SocialLinks    map[string]string
}

// BusinessAddress is the address section of the profile: where the business is and the optional
// coordinates of that place. Both coordinates are set or neither is (see BusinessProfile).
type BusinessAddress struct {
	Address string
	Lat     *float64
	Lng     *float64
	MapsURL string
}

// BusinessLoyalty is the loyalty section of the profile: RF12's inactivity threshold and RF23's
// lead follow-up threshold. The two travel together because they are one section and one submission
// (see BusinessProfileStore for why the write names both columns).
type BusinessLoyalty struct {
	// InactivityDays is RF12's threshold; nil clears it (the column's NULL).
	InactivityDays *int

	// LeadFollowupDays is RF23's threshold; nil clears it (the column's NULL).
	LeadFollowupDays *int
}

// BusinessProfileStore is the driven port of the business profile (PRD §3.7
// `business_profile`, RF16).
//
// # One read, three section writes
//
// The write is PER SECTION and each one is a partial UPDATE of the single row: the identity
// write names the seven identity columns, the address write names address/lat/lng/maps_url, and
// the loyalty write names inactivity_days and lead_followup_days. Nothing here is a
// read-modify-write of the whole row.
//
// That is the safe choice, and it is safe for a reason a read-modify-write is not: the panel
// edits one section per submission, so a whole-row write would carry a snapshot of the OTHER
// sections read before the person started typing — a second tab, another operator or a later
// `setup --timezone` would have its column silently rolled back. A partial UPDATE touches only
// the columns its section owns, so no section can overwrite another section's edit, and SQLite
// still validates every CHECK of the resulting row (the lat/lng ranges, json_valid on
// social_links, both loyalty thresholds > 0) on the write.
//
// A rejected section writes NOTHING: the use case validates the whole section before calling,
// and each method here is a single statement (the identity one is a single INSERT … ON CONFLICT
// … DO UPDATE), so there is no partial section to undo.
type BusinessProfileStore interface {
	// LoadBusinessProfile returns the stored profile, or found=false when the row does not
	// exist yet — the state of an installation whose owner has not configured the profile. A
	// missing row is not a failure: the panel renders its empty sections and the identity
	// section is what creates it.
	//
	// A stored social_links document that is not an object map is an error (the schema's
	// json_valid CHECK makes it unreachable, so it means the file was edited outside the
	// product): guessing at a malformed document is worse than refusing to render it.
	LoadBusinessProfile(ctx context.Context) (profile BusinessProfile, found bool, err error)

	// SaveBusinessIdentity writes the identity-and-channels section, creating the single
	// profile row when it does not exist yet (Name is what the row needs, and the section
	// requires it). It replaces exactly those seven columns: every other column of the row keeps
	// its stored value.
	SaveBusinessIdentity(ctx context.Context, identity BusinessIdentity) error

	// UpdateBusinessAddress writes the address section and reports found=false when the profile
	// row does not exist yet, in which case nothing was written (creating the row is the
	// identity section's job, and a row with no business name is not a profile).
	UpdateBusinessAddress(ctx context.Context, address BusinessAddress) (found bool, err error)

	// UpdateBusinessLoyalty writes the loyalty section and reports found=false when the profile
	// row does not exist yet, in which case nothing was written. Both thresholds are written by the
	// same statement: a nil InactivityDays or LeadFollowupDays stores NULL, which CLEARS that
	// threshold — the schema's "no reminder configured" — and is distinct from any positive number.
	UpdateBusinessLoyalty(ctx context.Context, loyalty BusinessLoyalty) (found bool, err error)
}
