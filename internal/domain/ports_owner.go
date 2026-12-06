package domain

import (
	"context"
	"errors"
)

// OwnerRegistration is the material of the one account the product's bootstrap writes
// (`crm-ai-business setup --create-owner`, RF18).
//
// It carries the argon2id PHC string, never the chosen password: hashing belongs to the
// use case, so the adapter that writes the row can never see a plaintext credential — the
// hash is the only form of it that exists below the application layer.
type OwnerRegistration struct {
	// ID is the internal UUID v4 the use case mints. It is the identity every later
	// reference uses (sessions, tickets, areas); no natural identifier is ever a key
	// (PRD §3.7).
	ID string

	// Phone is the Owner's identity in the messaging channels, stored byte-exact: the
	// caller resolver compares `accounts.phone` byte for byte (RF19, §3.8), so a
	// normalized copy here would be an account the channels can never reach.
	Phone string

	// Email is the panel login identifier. The schema keeps it UNIQUE over lower(email),
	// so two spellings that fold to the same ASCII string cannot share one login.
	Email string

	// DisplayName is what the panel shows. Empty is allowed: the column defaults to ''.
	DisplayName string

	// PasswordHash is the argon2id PHC string produced by auth.HashPassword.
	PasswordHash string
}

// ErrOwnerAlreadyExists is what the store answers when an accounts row already carries the
// owner role. RF18 forbids a second one and the schema enforces it (the partial UNIQUE
// index `accounts_single_owner_uniq`), so this sentinel exists for the use case to phrase
// the rejection without reading a constraint message.
var ErrOwnerAlreadyExists = errors.New("ya existe una cuenta owner")

// OwnerBootstrapStore is the write side of `accounts` (RF18): the only port in the product
// that creates an internal account.
//
// It has one method because the single-owner invariant is not the caller's job. The adapter
// inserts and lets the schema's partial UNIQUE index decide, so no reader-then-writer
// sequence — the shape a "does an owner exist?" check would take — can interleave into two
// owners when two bootstraps run at once.
type OwnerBootstrapStore interface {
	// CreateOwner inserts the account as active with role `owner`, and answers
	// ErrOwnerAlreadyExists when one is already there. A phone or email another account
	// already holds is ErrIdentifierInAccountPhone / ErrIdentifierInAccountEmail, never a
	// raw constraint failure: the caller has to phrase it for a person.
	CreateOwner(ctx context.Context, owner OwnerRegistration) error
}
