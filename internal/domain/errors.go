// Package domain is the hexagonal center: entities with their invariants,
// and the semantic error machinery every layer phrases business failures with.
//
// The package imports nothing from outer layers (AGENTS.md dependency rule).
// It was born in F2 — F1 kept the semantic error machinery in
// internal/application/usecase; this file is that machinery, moved verbatim
// (F2 task L5, odd/tasks/workflow-engine.md), with the workflow entities of
// RF6 as its first resident.
package domain

import (
	"errors"
)

// ErrorCode identifies an application-level semantic failure. Transports need
// the code, not the prose, to map a rejection to their own wire contract
// (internal/mcp maps it to a JSON-RPC server error) without parsing strings.
//
// The shape mirrors auth.CallerErrorCode on purpose: a transport must be able
// to treat both packages the same way. CallerError still lives in
// internal/auth (odd/tasks/backlog.md, "CallerError placement"); until it
// moves here, the code contract is what keeps the mapping from losing
// information.
type ErrorCode string

// The semantic failures of the anonymous registration seam.
const (
	// CodeInvalidIdentifier: the caller-id cannot be a natural identifier at
	// all (empty, or longer than any identifier the product stores).
	CodeInvalidIdentifier ErrorCode = "invalid_identifier"
	// CodeRegistrationRateLimited: the per-identifier registration budget of
	// the current window is exhausted (RF3 rate limit).
	CodeRegistrationRateLimited ErrorCode = "registration_rate_limited"
	// CodeIdentifierInAccount: the identifier already belongs to an internal
	// account, so it can never become a client identifier (PRD §3.8 forbids
	// internal self-registration).
	CodeIdentifierInAccount ErrorCode = "identifier_in_account"
	// CodeIdentifierTaken: the identifier already belongs to another client
	// row and is NOT auto-linked (RF3, fail-closed).
	CodeIdentifierTaken ErrorCode = "identifier_taken"
)

// The semantic failures of the RF4 catalog.
const (
	// CodeRoleNotAllowed: the caller's role may not perform this operation. It
	// is the in-use-case re-assertion of AGENTS.md's double RBAC: the transport
	// already filtered the tool, and this is the second, independent barrier that
	// a use case called from another adapter (the panel of F4) still enforces.
	CodeRoleNotAllowed ErrorCode = "role_not_allowed"

	// CodeInvalidCatalogKind: the kind is outside the RF4 vocabulary
	// (producto|servicio).
	CodeInvalidCatalogKind ErrorCode = "invalid_catalog_kind"

	// CodeInvalidCatalogItem: a catalog field violates its rule (empty name,
	// negative price, duration on a product, oversized text).
	CodeInvalidCatalogItem ErrorCode = "invalid_catalog_item"

	// CodeCatalogItemNotFound: the update names an id no row carries.
	CodeCatalogItemNotFound ErrorCode = "catalog_item_not_found"
)

// The semantic failures of the RF5 tickets.
const (
	// CodeInvalidTicket: a ticket input violates its rule (no motive, no note
	// text, oversized text, no ticket id).
	CodeInvalidTicket ErrorCode = "invalid_ticket"

	// CodeInvalidTicketState: the requested state is outside the workflow the
	// ticket's type declares, or it is the state the ticket is already in.
	CodeInvalidTicketState ErrorCode = "invalid_ticket_state"

	// CodeTicketNotFound: no visible ticket carries that id. It is also the
	// answer to a client naming someone else's ticket: the rejection does not
	// confirm that the ticket exists (no oracle).
	CodeTicketNotFound ErrorCode = "ticket_not_found"

	// CodeTicketClosed: the ticket's conversation is closed, so it accepts no
	// further notes (RF5: a closed ticket is not re-engagement, it is history).
	CodeTicketClosed ErrorCode = "ticket_closed"

	// CodeTicketStateChanged: the ticket moved between the read and the write,
	// so the guarded transition did not apply.
	CodeTicketStateChanged ErrorCode = "ticket_state_changed"

	// CodeClientNotFound: the ticket names a client no row carries.
	CodeClientNotFound ErrorCode = "client_not_found"

	// CodeUnknownTicketType: the ticket names a type the business does not
	// configure. Since F2 the ticket types are configuration (RF6), so a type
	// nobody declared has no states, no transitions and no engine — the engine
	// fails closed instead of falling back to a fixed vocabulary.
	CodeUnknownTicketType ErrorCode = "unknown_ticket_type"

	// CodeUnusableWorkflow: the type exists but the configuration stored for it
	// cannot be executed (it does not validate). It is the fail-closed answer of
	// an engine whose rules would otherwise be guessed: the ticket is refused
	// with a Spanish rejection instead of being moved by half a workflow.
	CodeUnusableWorkflow ErrorCode = "unusable_workflow"
)

// The semantic failures of the configuration administration of F2 (RF6's
// conversational configuration, RF7's areas): the Owner tools of the MCP surface
// (T4).
const (
	// CodeConfirmationRequired: a destructive operation was invoked without the
	// explicit confirmation of the double gate (RF6: "con operaciones
	// destructivas" — the config is applied conversationally, so the operation
	// that removes data must be confirmed by a second, deliberate call). Nothing
	// was written: the first gate only describes what the operation would affect.
	CodeConfirmationRequired ErrorCode = "confirmation_required"

	// CodeInvalidArea: an area input violates its rule (empty name, surrounding
	// spaces, over the 50-character bound of the schema).
	CodeInvalidArea ErrorCode = "invalid_area"

	// CodeAreaNotFound: the operation names an area no row carries. Areas are
	// addressed by NAME in conversation (the schema's UNIQUE name exists for
	// exactly that), so this is the "no existe el área" rejection.
	CodeAreaNotFound ErrorCode = "area_not_found"

	// CodeWorkflowAreaNotFound: a workflow config names a default area that does
	// not exist. The domain validates the shape of the declaration; resolving the
	// name to a row is the application layer's save-time invariant.
	CodeWorkflowAreaNotFound ErrorCode = "workflow_area_not_found"

	// CodeAccountNotFound: an assignment names an internal account no row carries.
	// It is the semantic form of the foreign-key violation a bare INSERT would
	// produce, so the Owner reads what to fix instead of an internal error.
	CodeAccountNotFound ErrorCode = "account_not_found"
)

// ErrAreaNameAmbiguous reports that an area lookup by name matched more than one
// row. Area names are UNIQUE in the schema, but the conversation addresses them
// case-insensitively ('ventas' for 'Ventas'), so two areas that differ only in
// case make one spoken name mean two rows.
//
// The lookup fails closed instead of picking one: the product never guesses which
// row the Owner meant, and the use case phrases this cause as a Spanish rejection
// that asks for the exact name.
var ErrAreaNameAmbiguous = errors.New("el nombre del área coincide con más de un área")

// SemanticError is the user-facing failure of a business rule.
//
// Its Message is the only text that may cross the sanitization boundary
// (AGENTS.md boundary contract 2): Spanish prose addressed to the human on
// the other side of the channel, with no internals — no paths, no SQL, no
// wrapped causes. Every other error a use case returns is an internal failure
// and must collapse to a generic error at the transport boundary.
type SemanticError struct {
	code    ErrorCode
	message string
}

// Error implements error. It returns the user-facing text so that incidental
// logging stays semantic; transports branch on Code.
func (e *SemanticError) Error() string { return e.message }

// Code returns the machine-readable failure class.
func (e *SemanticError) Code() ErrorCode { return e.code }

// Message returns the Spanish, user-facing text of the failure.
func (e *SemanticError) Message() string { return e.message }

// NewSemanticError builds a semantic failure. It is exported so the
// application layer can phrase its rejections through the same type the
// domain already uses — there is exactly one semantic error machinery, and it
// lives here (AGENTS.md layer map: domain owns SemanticError + error codes).
func NewSemanticError(code ErrorCode, message string) error {
	return &SemanticError{code: code, message: message}
}

// The sentinel semantic failures of the registration seam. They are returned
// unwrapped so callers can match with errors.Is and render Message verbatim.
var (
	// ErrInvalidIdentifier rejects a caller-id that cannot be a natural
	// identifier. It is a validation failure, not a registration limit: no
	// budget is consumed and nothing is written.
	ErrInvalidIdentifier error = &SemanticError{
		code:    CodeInvalidIdentifier,
		message: "el identificador recibido no es válido. Contactá al negocio.",
	}

	// ErrRateLimited rejects an attempt once the per-identifier budget of the
	// window is exhausted. The caller is told both ways out: wait, or ask the
	// business to register them (the operator path always exists).
	ErrRateLimited error = &SemanticError{
		code:    CodeRegistrationRateLimited,
		message: "se superó el límite de intentos de registro. Volvé a intentarlo más tarde o pedile al negocio que te registre.",
	}

	// ErrIdentifierInAccountPhone rejects a phone that already belongs to an
	// internal account. The caller is told to ask an administrator: an internal
	// identifier is never self-registrable (PRD §3.8), so retrying cannot help.
	ErrIdentifierInAccountPhone error = &SemanticError{
		code:    CodeIdentifierInAccount,
		message: "este número ya pertenece a una cuenta del negocio. Contactá al administrador.",
	}

	// ErrIdentifierInAccountEmail is the e-mail variant of the account
	// collision: the phrasing names the identifier the sender used.
	ErrIdentifierInAccountEmail error = &SemanticError{
		code:    CodeIdentifierInAccount,
		message: "este email ya pertenece a una cuenta del negocio. Contactá al administrador.",
	}

	// ErrIdentifierTaken rejects a client-identifier collision. It is the
	// fail-closed answer of RF3: the attempt is refused, the existing row is
	// untouched and nothing is auto-linked.
	ErrIdentifierTaken error = &SemanticError{
		code:    CodeIdentifierTaken,
		message: "ya existe un cliente con ese dato. Contactá al negocio.",
	}
)
