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
