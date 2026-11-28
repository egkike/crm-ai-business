package dto

import "github.com/egkike/crm-ai-business/internal/domain"

// This file is the cross-layer contract of the F2 configuration administration
// (RF6's conversational workflow configuration, RF7's areas): the shapes the admin
// use cases receive and return (AGENTS.md boundary contract 4). Carriers only —
// every decision lives in internal/application/usecase and every SQL statement in
// internal/repository.
//
// Two deliberate asymmetries:
//
//   - The INPUT of a config save is name-addressed (DefaultAreaName) and the
//     RESULT carries the domain aggregate plus the resolved name. The Owner speaks
//     names ("el área Ventas"), and the internal UUID of an area is an
//     implementation detail of the row — resolving the name to the row is the use
//     case's save-time invariant, not the caller's job.
//   - The result carries domain.WorkflowConfig instead of a fourth dialect of the
//     same fields. The config aggregate is already the carrier of the workflow
//     ports (internal/domain/ports.go documents that choice), so a parallel
//     carrier here would be a copy that drifts on the next field.

// WorkflowStateInput is one state of a workflow as the Owner sends it: a name, an
// optional deadline and the two declarative notification rules (RF6).
type WorkflowStateInput struct {
	// Name is the state name. It must be unique inside the type and at most
	// domain.MaxWorkflowNameLen runes.
	Name string

	// DeadlineHours is the optional hours a ticket may sit in the state before the
	// scheduler alerts its area (RF6). Nil means "no deadline".
	DeadlineHours *int

	// OnEnterAlert and OnExitAlert are the declarative notification rules of RF6:
	// the engine turns them into pending alerts; it never sends messages.
	OnEnterAlert bool
	OnExitAlert  bool
}

// WorkflowTransitionInput is one valid state change as the Owner sends it: origin,
// destination, the minimum role authorized and the optional round-robin rule
// (RF6).
type WorkflowTransitionInput struct {
	From string
	To   string

	// MinRole is the least role that may execute the transition, in the domain's
	// transition vocabulary ("staff", "admin", "owner"). The use case maps the
	// string and lets the domain refuse anything else.
	MinRole string

	// RoundRobin auto-assigns the ticket to the next staff member of its area.
	RoundRobin bool
}

// WorkflowConfigInput is the WHOLE workflow of one ticket type, as the Owner sends
// it (RF6: the config is edited and rejected as a whole).
//
// There is no "add one state" shape: a save replaces the configuration of the type
// entirely, which is what makes "nada queda parcialmente escrito" expressible at
// the transport.
type WorkflowConfigInput struct {
	// TypeName identifies the type. An existing type is replaced; a new name
	// creates the type (the Owner's save is a create-or-replace).
	TypeName string

	// DefaultAreaName is the optional area every new ticket of the type starts in
	// (RF7: "cada tipo de ticket declara su área por defecto"), named as the Owner
	// says it. Empty means "no fixed area" ('consulta' ships that way).
	DefaultAreaName string

	// InitialState is the state a ticket of this type is born in. It must name a
	// declared state.
	InitialState string

	// States are the states of the pipeline, in declaration order.
	States []WorkflowStateInput

	// Transitions are the valid state changes.
	Transitions []WorkflowTransitionInput
}

// WorkflowConfigResult is the answer of a config save or read: what the database
// holds, plus the facts the Owner needs to recognize it.
type WorkflowConfigResult struct {
	// Config is the assembled workflow as stored.
	Config domain.WorkflowConfig

	// DefaultAreaName is the name of Config.DefaultAreaID, or empty when the type
	// declares no fixed area. It is resolved on read so the Owner and the agent
	// read names, not UUIDs.
	DefaultAreaName string

	// Created reports that the save invented the type (create-or-replace). It is
	// false for a read and for a replacement.
	Created bool
}

// TicketTypeSummary is one configured ticket type as the discovery tool reports it
// (the companion of create_ticket's optional ticket_type argument).
type TicketTypeSummary struct {
	// Name is the type name the other tools address.
	Name string

	// DefaultAreaName is the area new tickets of the type start in, or empty.
	DefaultAreaName string

	// InitialState is the state a new ticket is born in.
	InitialState string

	// StateCount is how many states the type declares. It is the size of the
	// pipeline the agent would be operating, without shipping every state name
	// into the conversation context.
	StateCount int
}

// TicketTypeListResult is the answer of the type-discovery read.
type TicketTypeListResult struct {
	// Types are the configured types, ordered by name.
	Types []TicketTypeSummary
}

// AreaRecord is one area together with its staff membership (RF7: "les asigna
// staff"; PRD §3.7: "staff miembros (N:M con `accounts`)").
type AreaRecord struct {
	// Area is the stored area.
	Area domain.Area

	// Members are the internal accounts that belong to it, ordered by display
	// name.
	Members []domain.AreaMember
}

// AreaListResult is the answer of the areas read.
type AreaListResult struct {
	// Areas are the areas, ordered by name (case-insensitive).
	Areas []AreaRecord
}

// AreaStaffInput names the area and the account of an assignment.
//
// The area travels by NAME because that is how the Owner addresses it in
// conversation and the name is UNIQUE in the schema; the account travels by its
// internal UUID because the business names people by channel (phone, e-mail) and
// resolving those would be an identity question this use case does not own.
type AreaStaffInput struct {
	// AreaName is the area to act on, as the Owner says it.
	AreaName string

	// AccountID is the internal UUID of the accounts row.
	AccountID string
}

// AreaDeletion is the outcome of a confirmed area delete: what was removed and
// what happened to the rows that referenced it.
type AreaDeletion struct {
	// Name is the name of the deleted area.
	Name string

	// DetachedTickets is how many tickets were left without an area (they are not
	// deleted: the schema clears their pointer).
	DetachedTickets int

	// UnlinkedTypes names the ticket types that stopped declaring a default area
	// because it was the deleted one.
	UnlinkedTypes []string
}
