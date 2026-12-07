package dto

import "github.com/egkike/crm-ai-business/internal/domain"

// This file is the cross-layer contract of RF16's staff settings: the team read the
// panel's settings surface shows and the Owner configures. Carrier only — the
// permission rule lives in usecase.AccountsAdmin and the SQL in
// internal/repository/accounts.go.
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
