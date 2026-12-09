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
		if mapped := mapAccountConstraint(ctx, r.db, err, accountIdentifiers{
			// The statement's role is the literal 'owner', so the single-owner index is one of
			// the constraints this write can collide with.
			WritesOwnerRole: true,
			Email:           &owner.Email,
			Phone:           &owner.Phone,
		}); mapped != nil {
			return mapped
		}
		return fmt.Errorf("repositorio del owner: crear la cuenta: %w", err)
	}
	return nil
}

// accountIdentifiers are the values one accounts statement writes, so the read behind
// mapAccountConstraint can only report a collision the statement could have caused: an address an
// UPDATE does not set is never the reason it failed.
type accountIdentifiers struct {
	// WritesOwnerRole reports that the statement sets role = 'owner', the only value the partial
	// UNIQUE index accounts_single_owner_uniq covers. A statement that writes any other role can
	// never collide with it.
	WritesOwnerRole bool

	// Email is the address the statement writes, or nil when it writes none. Phone is the same for
	// the phone column, whose NULL a statement may write any number of times.
	Email *string
	Phone *string
}

// mapAccountConstraint translates the driver failure of an accounts write into the sentinel that
// names WHICH collision a person caused, or answers nil when the failure is not one (the caller then
// keeps it as an internal error).
//
// The CLASS comes from the driver's extended result code and never from its text: 2067
// (SQLITE_CONSTRAINT_UNIQUE) is a uniqueness collision, and everything else — a CHECK, a NOT NULL,
// the primary key's own 1555, a trigger's RAISE(ABORT) at 1811, or any code a future driver adds —
// is not. The driver wraps that code in a phrase of its own — `constraint failed: <the constraint it
// names> (<code>)` — which it owns and may reformulate, and which is the reason this classifier used
// to degrade a real collision into an internal error (backlog row R1-owner-unique-phrasing-coupling).
// Nothing here reads it, and nothing in this package depends on it.
//
// The extended code says uniqueness collided but NOT which constraint did: this schema has three
// (accounts.phone, the lower(email) index, and the single-owner partial index), all three answer
// 2067, and they carry three different sentences to the operator. The identity therefore comes from
// the DATA — one read per constraint, asking the same predicate the index enforces about the value
// the statement carried. The order below is the order the operator should read them in (RF18 decides
// who may operate at all, then the address, then the phone) and it is also the order this schema's
// engine applies them — measured on this table: when the owner index collides it is the one reported,
// whatever else collides at the same time, and the e-mail index is reported ahead of the phone. A
// simultaneous collision therefore keeps answering the sentence it answered before, and the answer no
// longer moves if a future engine reorders its own checks.
//
// A diagnostic read that fails answers no sentinel: the caller wraps the ORIGINAL failure, so an
// unavailable read costs the diagnosis, never a wrong claim about which field to change.
func mapAccountConstraint(ctx context.Context, handle *sql.DB, err error, written accountIdentifiers) error {
	code, ok := sqliteResultCode(err)
	if !ok || code != sqliteConstraintUnique {
		return nil
	}

	if written.WritesOwnerRole {
		matched, readErr := accountsRowMatches(ctx, handle, `SELECT 1 FROM accounts WHERE role = 'owner'`)
		if readErr != nil {
			return nil
		}
		if matched {
			return domain.ErrOwnerAlreadyExists
		}
	}
	if written.Email != nil {
		matched, readErr := accountsRowMatches(ctx, handle,
			`SELECT 1 FROM accounts WHERE lower(email) = lower(?)`, *written.Email)
		if readErr != nil {
			return nil
		}
		if matched {
			return domain.ErrIdentifierInAccountEmail
		}
	}
	if written.Phone != nil {
		matched, readErr := accountsRowMatches(ctx, handle,
			`SELECT 1 FROM accounts WHERE phone = ?`, *written.Phone)
		if readErr != nil {
			return nil
		}
		if matched {
			return domain.ErrIdentifierInAccountPhone
		}
	}

	// Uniqueness collided and no identifier this statement wrote is taken: the constraint is one this
	// adapter cannot name (a primary key reports its own code; a rule added later would not), so it
	// stays an internal error instead of borrowing a sentence about the wrong field.
	return nil
}

// sqliteResultCode answers the driver's extended result code of err, and ok=false when the chain
// carries no SQLite result code at all.
//
// The match is structural (sqliteCoder, clients.go) instead of an import of modernc.org/sqlite: the
// engine binding belongs to internal/db, and an adapter that imported its driver would re-point the
// whole persistence layer at one binding. The codes themselves are the ones clients.go declares.
func sqliteResultCode(err error) (int, bool) {
	var coder sqliteCoder
	if !errors.As(err, &coder) {
		return 0, false
	}
	return coder.Code(), true
}

// accountsRowMatches reports whether the diagnostic read found a row. Its statements are existence
// predicates only — they write nothing and leave no state behind.
func accountsRowMatches(ctx context.Context, handle *sql.DB, query string, args ...any) (bool, error) {
	var one int
	err := handle.QueryRowContext(ctx, query, args...).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("repositorio de cuentas: clasificar el conflicto de unicidad: %w", err)
	}
	return true, nil
}
