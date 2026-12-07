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

// The booking classes (F3 T3, RF10). Three of them are NEW here because the entity
// that owns the appointment (domain.Booking) validates its own shape but cannot
// phrase a rejection about a ROW it does not hold: an overlap the store found, an id
// no row carries, a lifecycle state that refuses the operation. The fourth names a
// request the use case could not even start (nobody to book with).
//
// The duration, class, address and coordinate rejections are the domain's
// (CodeBookingDurationNotConfigured, CodeInvalidBookingDuration,
// CodeInvalidBookingKind, CodeInvalidBookingAddress, CodeInvalidBookingCoordinates,
// CodeInvalidBookingReference): they are pure rules over the entity.
const (
	// CodeBookingSlotTaken: the requested window is already occupied by an active
	// booking of the staff (RF10: "dos reservas activas no pueden solaparse ...; el
	// intento se rechaza con error semántico y no escribe nada"). The message is what
	// the client reads, so it says the slot is taken instead of naming a constraint.
	CodeBookingSlotTaken ErrorCode = "booking_slot_taken"

	// CodeBookingNotFound: no reservation carries the id, OR the caller may not see
	// it. Both answer the same text on purpose: a refusal never confirms that
	// somebody else's appointment exists (the no-oracle rule the ticket reads follow).
	CodeBookingNotFound ErrorCode = "booking_not_found"

	// CodeBookingNotActive: the operation only applies to an active booking, and this
	// one is cancelled or superseded history.
	CodeBookingNotActive ErrorCode = "booking_not_active"

	// CodeBookableStaffNotFound: the request names no bookable staff at all — an
	// explicit account that is not bookable, inactive or unknown, or no account and no
	// area. It is the "who attends this?" rejection.
	CodeBookableStaffNotFound ErrorCode = "bookable_staff_not_found"

	// CodeAreaNotBookable: the area exists but no member is a bookable staff account,
	// so a request addressed to the area can never be scheduled.
	CodeAreaNotBookable ErrorCode = "area_not_bookable"

	// CodeUnknownBookingSelection: the strategy that chooses the staff of an area is
	// outside the RF10 vocabulary (earliest-slot | round-robin).
	CodeUnknownBookingSelection ErrorCode = "unknown_booking_selection"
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

// The panel login's SHAPE codes (F4 T2 S-B, RF13). Born here for the reason the alert codes
// above give: what they reject is the CALL — an empty address, a password over
// auth.MaxPasswordLen — not an invariant of an entity that could phrase it. There are two
// instead of one so the form marks the wrong field without parsing the sentence.
const (
	// CodeInvalidLoginEmail: the address is empty or over the RFC 5321 maximum.
	CodeInvalidLoginEmail ErrorCode = "invalid_login_email"

	// CodeInvalidLoginPassword: the password is empty or over auth.MaxPasswordLen.
	CodeInvalidLoginPassword ErrorCode = "invalid_login_password"
)

// The owner bootstrap's codes (F4 T3, RF18). Two instead of one because the failures have
// different exits: a shape rejection is fixed by retyping a field, while an existing owner
// is not a mistake — it means the bootstrap already ran and the panel owns the account from
// then on.
const (
	// CodeInvalidOwner: a bootstrap field is empty, out of range or of the wrong shape.
	CodeInvalidOwner ErrorCode = "invalid_owner_bootstrap"

	// CodeOwnerAlreadyExists: the installation already has its Owner (RF18's invariant).
	CodeOwnerAlreadyExists ErrorCode = "owner_already_exists"
)

// The internal-accounts write codes (F4 T6 S3b, RF16: "staff (roles, `is_bookable`)"). They are
// born here for the reason the alert codes above give: what they reject is the CONFIGURATION CALL,
// not an invariant an entity could phrase — accounts have no Validate, the schema's CHECKs and
// indexes are their invariants, and the use case is the layer that turns one into a sentence.
const (
	// CodeInvalidInternalAccount: a field of the account form is empty, out of range or of the wrong
	// shape, including a role outside the internal vocabulary.
	CodeInvalidInternalAccount ErrorCode = "invalid_internal_account"

	// CodeLastOwnerProtected: the edit would leave the business without an owner. It has its own
	// code because it has its own next step — the person must pick another row — while the other
	// rejections are fixed by retyping a field.
	CodeLastOwnerProtected ErrorCode = "last_owner_protected"
)

// The business profile's codes (F4 T6 S5, RF16: "perfil del negocio y canales"). Like the internal-account
// codes above, they are born here because what they reject is the CONFIGURATION CALL — business_profile has
// no Validate, the schema's CHECKs are the invariants of the row, and the use case is the layer that turns one
// into a sentence.
const (
	// CodeInvalidBusinessProfile: a field of one section is empty, out of range, of the wrong shape, or
	// contradicts another field of the same section (a lone coordinate, a half-filled social link).
	CodeInvalidBusinessProfile ErrorCode = "invalid_business_profile"

	// CodeBusinessProfileNotConfigured: the write targets a profile the installation does not have yet. It is
	// its own code because it has its own next step — complete the identity section first, which is the one
	// that creates the row — while the other rejections are fixed by retyping a field.
	CodeBusinessProfileNotConfigured ErrorCode = "business_profile_not_configured"
)

// The board's assignment codes (F4 T4 S4, contract B2). They are here with the rest of the
// codes because a code is the machine-readable class a transport branches on, and a code
// declared next to the sentence that happens to use it first is a code the next transport
// cannot find.
const (
	// CodeTicketAlreadyAssigned: the take found the ticket assigned to somebody else, or
	// another actor took it between the read and the guarded write. Both cases have the
	// same next step — read the board again — so one code serves both.
	CodeTicketAlreadyAssigned ErrorCode = "ticket_already_assigned"

	// CodeAccountNotAssignable: the target account exists but may not receive a ticket;
	// it carries the client role, or it is deactivated. A target nobody carries is
	// CodeAccountNotFound instead, which has a different next step.
	CodeAccountNotAssignable ErrorCode = "account_not_assignable"
)

// newSemanticError phrases a rejection whose text depends on the offending
// input. It delegates to the single constructor the domain owns.
func newSemanticError(code ErrorCode, message string) error {
	return domain.NewSemanticError(code, message)
}
