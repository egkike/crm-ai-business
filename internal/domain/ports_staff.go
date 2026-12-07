package domain

import (
	"context"
	"errors"
)

// This file is the write side of the internal accounts (RF16's "staff (roles, `is_bookable`,
// horarios)": the team the Owner and the Admin configure from the panel).
//
// It sits beside ports_owner.go on purpose. That port (`OwnerBootstrapStore`) mints the ONE account
// the product creates from the terminal, and its statement is hard-wired to the owner role. This one
// creates the accounts the business adds afterwards, and it can refuse a write; they are two ports
// because they answer two different questions, not because two adapters happen to touch one table.
//
// What it does NOT carry, and why:
//
//   - No plaintext password. Both entities carry the argon2id PHC string auth.HashPassword produced,
//     for the reason OwnerRegistration documents: below the application layer the plaintext simply
//     does not exist.
//   - No permission rule. Who may write is usecase.AccountsAdmin's decision, re-asserted inside the
//     use case; an adapter that authorized would be a second (and weaker) owner of that rule.

// InternalAccountRegistration is the material of ONE internal account created from the panel.
type InternalAccountRegistration struct {
	// ID is the internal UUID v4 the use case mints. It is the identity every later reference
	// uses (sessions, tickets, areas, schedules); no natural identifier is ever a key (PRD §3.7).
	ID string

	// Email is the panel login identifier. The schema keeps it UNIQUE over lower(email), so two
	// spellings that fold to the same ASCII string cannot share one login.
	Email string

	// DisplayName is what the team reads in the panel. The column defaults to '' and the panel
	// refuses an empty one, so a row created from here always carries a name.
	DisplayName string

	// PasswordHash is the argon2id PHC string produced by auth.HashPassword, with the SAME
	// parameters the Owner bootstrap uses: one hasher, one cost.
	PasswordHash string

	// Role is the stored role text: "owner", "admin" or "staff" (a client is a customer, never a
	// member of the team). The value reaches this struct already validated against that closed
	// vocabulary, and the schema CHECKs it again.
	Role string

	// IsBookable is RF10's booking flag ("staff con `is_bookable` tiene horarios semanales,
	// excepciones y `buffer_min` opcional").
	IsBookable bool

	// BufferMinutes is the optional gap between appointments. Nil is the column's NULL — "no buffer
	// configured" — which stays distinct from an explicit 0.
	BufferMinutes *int
}

// InternalAccountUpdate is the full replacement of the configurable facts of one account.
//
// There is no password field: the product has no password-reset flow (see usecase.AccountsAdmin),
// and a carrier that could carry one would invite an adapter to write a credential nobody decided
// the rules for.
type InternalAccountUpdate struct {
	// ID is the account being edited.
	ID string

	// Role is the new stored role, already validated against the internal vocabulary.
	Role string

	// IsActive is the new active flag. A deactivated account keeps its row — and, per RF13, its
	// sessions stop being usable on the next request — but it is no longer a member who can act.
	IsActive bool

	// IsBookable is RF10's booking flag.
	IsBookable bool

	// BufferMinutes is the optional gap between appointments (NULL when nil).
	BufferMinutes *int
}

// The sentinels of the accounts write. They are sentinels and not only messages because the use
// case has to phrase each one for a person, and a constraint name is not a sentence.
var (
	// ErrLastOwnerProtected reports that the edit would leave the business without an owner: the
	// row carries the owner role and the write would demote it or turn it off.
	//
	// It is not a style rule. RF18 mints exactly one Owner and the schema makes that structural
	// (the partial UNIQUE index `accounts_single_owner_uniq` admits one owner row and no more), so
	// demoting or deactivating that row does not "reduce" the team: it leaves the business with no
	// owner at all, and no write inside the product can create another one.
	ErrLastOwnerProtected = errors.New("la cuenta owner no puede quedar inactiva ni perder su rol")

	// ErrInternalAccountNotFound reports that no accounts row carries the id being edited. It is
	// the semantic answer to a stale page, never an internal failure.
	ErrInternalAccountNotFound = errors.New("no existe esa cuenta interna")
)

// InternalAccountWriteStore is the write port of the internal accounts, the counterpart of
// InternalAccountStore.
//
// It is a SEPARATE interface from the read for the reason AccountNameReader is: privilege. Creating
// an account with a credential and deciding who is active are the business-settings writes of
// PRD §4.1, and the read side of the same table is what a screen renders; folding both into one
// interface would hand every reader a method that writes a password hash.
//
// Both methods are ACCEPT-OR-REFUSE: they answer a sentinel (or a caller-readable cause wrapped in
// an error) rather than a row. Nothing here mints, hashes or phrases anything.
type InternalAccountWriteStore interface {
	// CreateInternalAccount inserts an active account with the role the registration names.
	//
	// It answers ErrOwnerAlreadyExists when a row already carries the owner role (RF18's
	// invariant, decided by the schema), and ErrIdentifierInAccountEmail when the address belongs
	// to another account — never a raw constraint failure, because the caller has to phrase it for
	// a person.
	CreateInternalAccount(ctx context.Context, account InternalAccountRegistration) error

	// UpdateInternalAccount replaces the role, the active flag, the bookable flag and the buffer of
	// one account, and answers ErrInternalAccountNotFound when no row carries the id.
	//
	// The last-owner guard is the ADAPTER's, not a read-then-write in the use case: "the owner row
	// keeps being an active owner" is one guarded statement, so two concurrent edits cannot both
	// observe an owner and both remove it. A refused guard answers ErrLastOwnerProtected and writes
	// nothing.
	UpdateInternalAccount(ctx context.Context, update InternalAccountUpdate) error
}
