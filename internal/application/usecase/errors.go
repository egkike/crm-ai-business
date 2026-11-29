package usecase

import "github.com/egkike/crm-ai-business/internal/domain"

// The semantic error machinery moved to internal/domain in F2 (the package
// the AGENTS.md layer map always reserved for it). This file is the
// compatibility surface every F1 use case already compiles against: the type
// aliases below are the SAME types, not copies — errors.As and the
// sanitization boundary in internal/mcp keep matching a single
// *domain.SemanticError.
//
// WHEN THIS FILE DIES (rider R2-003 of review 8fc68db721abce52): the aliases and
// the constant re-exports are deleted together, in one commit, as soon as the
// post-F4 panel migration removes the last consumer — that is, once internal/web
// exists and consumes domain.ErrorCode / domain.SemanticError / the domain codes
// directly, and no file of internal/application/usecase, internal/mcp or the
// composition root names the aliases (usecase.CodeInv..., usecase.SemanticError,
// usecase.ErrorCode) any more. The condition is a fact about the imports, not a
// date: deleting them earlier breaks the F1 use cases this file exists for, and
// keeping them after the panel stops needing the F1 names would be a second
// vocabulary of the same codes. The unaliased locals below (newSemanticError) go
// with them or stay on the domain constructor directly.

// ErrorCode identifies an application-level semantic failure. Alias of
// domain.ErrorCode (same type, zero migration).
type ErrorCode = domain.ErrorCode

// SemanticError is the user-facing failure of a business rule. Alias of
// domain.SemanticError.
type SemanticError = domain.SemanticError

// The error-code constants, re-exported so the F1 files keep their names.
const (
	CodeInvalidIdentifier       = domain.CodeInvalidIdentifier
	CodeRegistrationRateLimited = domain.CodeRegistrationRateLimited
	CodeIdentifierInAccount     = domain.CodeIdentifierInAccount
	CodeIdentifierTaken         = domain.CodeIdentifierTaken

	CodeRoleNotAllowed      = domain.CodeRoleNotAllowed
	CodeInvalidCatalogKind  = domain.CodeInvalidCatalogKind
	CodeInvalidCatalogItem  = domain.CodeInvalidCatalogItem
	CodeCatalogItemNotFound = domain.CodeCatalogItemNotFound

	CodeInvalidTicket      = domain.CodeInvalidTicket
	CodeInvalidTicketState = domain.CodeInvalidTicketState
	CodeTicketNotFound     = domain.CodeTicketNotFound
	CodeTicketClosed       = domain.CodeTicketClosed
	CodeTicketStateChanged = domain.CodeTicketStateChanged
	CodeClientNotFound     = domain.CodeClientNotFound

	// The engine's own classes (F2 T3): a type nobody configured, and a stored
	// workflow that cannot be executed.
	CodeUnknownTicketType = domain.CodeUnknownTicketType
	CodeUnusableWorkflow  = domain.CodeUnusableWorkflow

	// The administration classes (F2 T4): the double gate of the destructive
	// operations, the areas of RF7 and the save-time invariants of a config.
	CodeConfirmationRequired = domain.CodeConfirmationRequired
	CodeInvalidArea          = domain.CodeInvalidArea
	CodeAreaNotFound         = domain.CodeAreaNotFound
	CodeWorkflowAreaNotFound = domain.CodeWorkflowAreaNotFound
	CodeAccountNotFound      = domain.CodeAccountNotFound

	// The workflow validation classes (F2 T1/T4): the domain's fail-closed
	// vocabulary, re-exported here for the same reason the F1 codes are — the
	// administration use cases and their callers branch on them.
	CodeInvalidWorkflowName       = domain.CodeInvalidWorkflowName
	CodeInvalidWorkflowState      = domain.CodeInvalidWorkflowState
	CodeInvalidWorkflowInitial    = domain.CodeInvalidWorkflowInitial
	CodeInvalidWorkflowTransition = domain.CodeInvalidWorkflowTransition
	CodeInvalidWorkflowArea       = domain.CodeInvalidWorkflowArea
)

// The alert-queue classes (F2 T6, RF11: the tools `get_pending_alerts` and
// `mark_alert_as_sent`).
//
// These two are BORN here instead of in internal/domain/errors.go, and the
// difference is not a filing decision: every domain code names a rejected DOMAIN
// invariant (a config that does not validate, a state the workflow does not
// declare), and the entity that owns the queue — domain.Alert — carries no
// Validate: the schema's own CHECKs are its invariants (a closed kind vocabulary, a
// mandatory target, a JSON payload). What these two reject is the CALL, not the
// entity: an empty id and an id no row carries. They move to the domain the day an
// alert rule becomes a domain rule, together with the Validate that phrases it.
const (
	// CodeInvalidAlert: the delivery report names no alert at all (empty or
	// whitespace-only id).
	CodeInvalidAlert ErrorCode = "invalid_alert"

	// CodeAlertNotFound: the delivery report names an alert no row carries. It is
	// the semantic answer to a mistyped id, never an internal error.
	CodeAlertNotFound ErrorCode = "alert_not_found"
)

// The sentinel semantic failures of the registration seam, re-exported as the
// same values (errors.Is keeps working across the move).
var (
	ErrInvalidIdentifier        = domain.ErrInvalidIdentifier
	ErrRateLimited              = domain.ErrRateLimited
	ErrIdentifierInAccountPhone = domain.ErrIdentifierInAccountPhone
	ErrIdentifierInAccountEmail = domain.ErrIdentifierInAccountEmail
	ErrIdentifierTaken          = domain.ErrIdentifierTaken
)

// newSemanticError phrases a rejection whose text depends on the offending
// input. It delegates to the single constructor the domain owns.
func newSemanticError(code ErrorCode, message string) error {
	return domain.NewSemanticError(code, message)
}
