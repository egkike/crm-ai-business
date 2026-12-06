package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// insertOwner writes the one account RF18's bootstrap creates. The role and the active
// flag are literals of this statement, not parameters: the bootstrap cannot create anything
// but an active owner, so the caller has no way to ask for another role — and no future
// caller can reuse this statement to seed a staff account by mistake.
const insertOwner = `
INSERT INTO accounts (id, phone, email, password_hash, role, is_active, display_name)
VALUES (?, ?, ?, ?, 'owner', 1, ?)`

// OwnerRepo is the SQLite adapter of domain.OwnerBootstrapStore: the single-owner rule is
// not implemented here, it is enforced by the schema's partial UNIQUE index
// (accounts_single_owner_uniq, migration 10). This adapter only translates the constraint
// that fires into the sentinel the use case phrases, which is why it needs no transaction:
// one INSERT is atomic, and a read-then-write check would be the race the index removes.
type OwnerRepo struct {
	db *sql.DB
}

// NewOwnerRepo wires the adapter. A nil handle is a fail-closed configuration error.
func NewOwnerRepo(db *sql.DB) (*OwnerRepo, error) {
	if db == nil {
		return nil, errors.New("repositorio del owner: se requiere la base")
	}
	return &OwnerRepo{db: db}, nil
}

// CreateOwner inserts the account and reports the collisions a person can cause as
// sentinels: an existing owner, a phone or an e-mail another account already holds.
//
// Any other failure is returned wrapped and stays an internal error: it describes what
// happened to the process, and its text must never reach the operator (AGENTS.md, the
// sanitization boundary).
func (r *OwnerRepo) CreateOwner(ctx context.Context, owner domain.OwnerRegistration) error {
	if strings.TrimSpace(owner.ID) == "" {
		return errors.New("repositorio del owner: se requiere el id de la cuenta")
	}

	_, err := r.db.ExecContext(ctx, insertOwner,
		owner.ID, owner.Phone, owner.Email, owner.PasswordHash, owner.DisplayName)
	if err != nil {
		if mapped := mapOwnerConstraint(err); mapped != nil {
			return mapped
		}
		return fmt.Errorf("repositorio del owner: crear la cuenta: %w", err)
	}
	return nil
}

// mapOwnerConstraint classifies a SQLite UNIQUE violation by the constraint the message
// names, or answers nil when err is not a UNIQUE violation.
//
// Matching on the message is deliberate and narrow: SQLite reports the column for a column
// constraint (`accounts.role`, `accounts.phone`, `accounts.email`) and the index name for an
// index over an expression (`accounts_email_lower_uniq`). Both spellings are accepted so a
// future schema change from one to the other does not silently degrade a person-readable
// rejection into an internal error.
func mapOwnerConstraint(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	switch {
	case strings.Contains(text, "accounts_single_owner_uniq"),
		strings.Contains(text, "accounts.role"):
		return domain.ErrOwnerAlreadyExists
	case strings.Contains(text, "accounts_email_lower_uniq"),
		strings.Contains(text, "accounts.email"):
		return domain.ErrIdentifierInAccountEmail
	case strings.Contains(text, "accounts.phone"):
		return domain.ErrIdentifierInAccountPhone
	}
	return nil
}
