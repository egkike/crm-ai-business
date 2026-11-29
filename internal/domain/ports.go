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
