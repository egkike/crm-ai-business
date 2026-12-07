package dto

import "github.com/egkike/crm-ai-business/internal/domain"

// This file is the cross-layer contract of RF16's staff settings: the team read the
// panel's settings surface shows, the account the Owner and the Admin create, and the edit of one
// account's role and flags. Carriers only — the permission rules and the field validation live in
// usecase.AccountsAdmin and the SQL in internal/repository/accounts_write.go.
//
// It carries domain.InternalAccount instead of a fourth dialect of the same fields:
// the entity is already the carrier of the accounts read (internal/domain/ports.go
// documents that choice), so the panel, the use case and the adapter read one shape.

// InternalAccountListResult is the answer of the internal-accounts read.
type InternalAccountListResult struct {
	// Accounts are the internal accounts of the business, ordered by display name and
	// then by e-mail. A deactivated account is listed: it is a configuration fact,
	// not a hidden row.
	Accounts []domain.InternalAccount
}

// InternalAccountInput is one internal account as the panel CREATES it: the identity, the human
// name, the chosen credential and the three facts RF16 and RF10 configure (role, bookable flag,
// buffer).
//
// Password is the plaintext credential, and this carrier is the only DTO of the product that holds
// one. It travels from the request to the use case, which hashes it before anything is written; it
// is never echoed into a document, never logged, and it has no field in the record the write
// answers.
type InternalAccountInput struct {
	// Email is the login identifier of the new account.
	Email string

	// DisplayName is what the team reads in the panel.
	DisplayName string

	// Password is the credential the person typed, hashed with the same argon2id helper and
	// parameters the Owner bootstrap uses.
	Password string

	// Role is the requested role text: one of the three internal roles. A client account is
	// never created here (a client is a customer, not a member of the team).
	Role string

	// IsBookable is RF10's booking flag.
	IsBookable bool

	// BufferMinutes is the optional gap between appointments; nil is the schema's NULL.
	BufferMinutes *int
}

// InternalAccountUpdateInput is the full replacement of the configurable facts of ONE account.
//
// It carries no password: the product has no password-reset flow (usecase.AccountsAdmin says why),
// and a carrier with a credential field would be an invitation to build half of one.
type InternalAccountUpdateInput struct {
	// ID is the account being edited. An empty id names nothing and is refused.
	ID string

	// Role is the requested role text (internal roles only).
	Role string

	// IsActive is the new active flag. Deactivating an account revokes its sessions on the next
	// request (RF13); the use case is what refuses to leave the business without an owner.
	IsActive bool

	// IsBookable is RF10's booking flag.
	IsBookable bool

	// BufferMinutes is the optional gap between appointments (nil is the schema's NULL).
	BufferMinutes *int
}

// InternalAccountRecord is the answer of an account write: the stored facts of the row, and nothing
// else.
type InternalAccountRecord struct {
	// Account is the account as the read side already carries it (domain.InternalAccount).
	//
	// There is no password field here and no hash field: the record is what a screen renders, so the
	// credential is not merely omitted from it — it has nowhere to travel.
	Account domain.InternalAccount
}
