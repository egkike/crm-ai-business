package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the WRITE half of the internal-accounts adapter (RF16's staff settings): the account
// the Owner or the Admin adds from the panel, and the edit of its role, its active flag, its
// bookable flag and its buffer.
//
// The methods live on AccountsRepo — the type that already reads this table — because a second type
// over `accounts` would only be a second place to keep the same identity columns in step. What they
// are NOT is a credential path: the password arrives as the argon2id PHC string auth.HashPassword
// produced in the use case, and nothing in this file hashes, verifies or logs a credential (the
// statement binds the hash as an ordinary parameter, and no error message of this file carries a
// bound value).
//
// # The one invariant this adapter enforces itself
//
// RF18 mints exactly ONE Owner and the schema makes it structural: `accounts_single_owner_uniq` is a
// partial UNIQUE index over `role = 'owner'`, so no writer — this one included — can insert a second
// owner row. What a unique index cannot express is "the existing owner row must keep being an owner
// and must stay active": demoting it or turning it off leaves the business with zero owners, and no
// write inside the product can mint another one.
//
// So the update carries that guard in its own WHERE clause. Two reasons for a guarded statement
// instead of "read the row, decide, write it":
//
//   - atomicity: two concurrent edits cannot both observe the owner and both remove it, because
//     SQLite evaluates the guard and writes in one statement under the write lock;
//   - one owner: the rule reads the row's stored role, which is the same fact the unique index
//     keys on, so the guard costs no second query on the happy path.

// insertInternalAccount creates one internal account from the panel.
//
// The columns are the same nine the read documents, and three of them are literals of the statement
// on purpose: `is_active = 1` (an account is created so somebody can start working),
// `phone IS NULL` (the panel does not set a channel identity: a staff account logs into the panel,
// and RF19's channel binding is its own later step) and the canonical `created_at`/`updated_at`
// defaults of the table.
const insertInternalAccount = `
INSERT INTO accounts (id, phone, email, password_hash, role, is_active, is_bookable, buffer_min, display_name)
VALUES (?, NULL, ?, ?, ?, 1, ?, ?, ?)`

// updateInternalAccount replaces the four configurable facts of one account.
//
// The trailing predicate is the last-owner guard documented above: the row being written is either
// not the owner (nothing to protect) or it is the owner AND the write keeps it an active owner. The
// role and the flag therefore travel TWICE — once as the new values, once inside the guard — which
// is what makes "the owner row stays an owner" a property of the statement instead of a promise of
// the caller.
//
// updated_at moves with the write because the row IS the account's configuration record; nothing in
// the product reads that instant for authorization.
const updateInternalAccount = `
UPDATE accounts
SET role = ?, is_active = ?, is_bookable = ?, buffer_min = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ?
  AND (role <> 'owner' OR (? = 'owner' AND ? = 1))`

// readAccountRole is how a missed update is classified: the row's stored role, to tell "that account
// does not exist" from "that account is the owner and the guard refused".
const readAccountRole = `SELECT role FROM accounts WHERE id = ?`

// ownerRole is the schema's own spelling of the role the last-owner guard protects. It is a static
// literal of the predicate and of the comparison above, never a value that comes from input.
const ownerRole = "owner"

// CreateInternalAccount inserts the account and reports the collisions a person can cause as
// sentinels: an existing owner and an address another account already holds.
//
// The single-owner rule is not implemented here — the schema's partial UNIQUE index decides it — and
// this method only translates the constraint that fires into the sentinel the use case phrases,
// exactly as OwnerRepo does for the bootstrap. Any other failure is returned wrapped and stays an
// internal error; its text must never reach a person.
func (r *AccountsRepo) CreateInternalAccount(ctx context.Context, account domain.InternalAccountRegistration) error {
	_, err := r.db.ExecContext(ctx, insertInternalAccount,
		account.ID, account.Email, account.PasswordHash, account.Role,
		boolFlag(account.IsBookable), optionalInt(account.BufferMinutes), account.DisplayName)
	if err != nil {
		if mapped := mapAccountConstraint(ctx, r.db, err, accountIdentifiers{
			WritesOwnerRole: account.Role == ownerRole,
			Email:           &account.Email,
			// Phone is nil: the insert writes phone NULL, which the column accepts any number
			// of times, so this write cannot collide with another account's phone.
		}); mapped != nil {
			return mapped
		}
		return fmt.Errorf("repositorio de cuentas: crear la cuenta interna: %w", err)
	}
	return nil
}

// UpdateInternalAccount replaces the configurable facts of one account.
//
// A write the guard or the id refuses answers a sentinel, and the two are told apart by one read
// that only happens on that path: the happy path is one statement, and a refusal is one statement
// plus the classification of why it wrote nothing.
func (r *AccountsRepo) UpdateInternalAccount(ctx context.Context, update domain.InternalAccountUpdate) error {
	result, err := r.db.ExecContext(ctx, updateInternalAccount,
		update.Role, boolFlag(update.IsActive), boolFlag(update.IsBookable),
		optionalInt(update.BufferMinutes), update.ID,
		update.Role, boolFlag(update.IsActive))
	if err != nil {
		// A role change that would mint a SECOND owner is the schema's refusal (RF18), and it
		// arrives here as the same uniqueness collision the bootstrap maps. The statement writes
		// no identifier — neither the address nor the phone — so the owner index is the only
		// constraint it can collide with.
		if mapped := mapAccountConstraint(ctx, r.db, err, accountIdentifiers{
			WritesOwnerRole: update.Role == ownerRole,
		}); mapped != nil {
			return mapped
		}
		return fmt.Errorf("repositorio de cuentas: actualizar la cuenta interna: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("repositorio de cuentas: contar las filas actualizadas: %w", err)
	}
	if affected > 0 {
		return nil
	}
	return r.classifyMissedUpdate(ctx, update.ID)
}

// classifyMissedUpdate says WHY the update wrote no row: an id nobody carries, or the last-owner
// guard. Both are refusals with a different next step, so both must reach the caller as their own
// sentinel instead of a generic "nothing happened".
//
// The third answer — a row that exists, is not the owner and still was not written — is an anomaly of
// the adapter, and its message carries NO value of the request: the id comes from the transport, the
// caller of this adapter logs what it gets, and a log line built from a request value is a line a
// hostile id can break with a newline or forge with a verb (advisory R3-004 of the S3b review). The
// sentinel branches carry no message at all, so "the id never reaches an error text" is a property of
// this whole classification rather than of one branch.
func (r *AccountsRepo) classifyMissedUpdate(ctx context.Context, accountID string) error {
	var role string
	err := r.db.QueryRowContext(ctx, readAccountRole, accountID).Scan(&role)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.ErrInternalAccountNotFound
	case err != nil:
		return fmt.Errorf("repositorio de cuentas: leer el rol de la cuenta: %w", err)
	case role == ownerRole:
		// The row exists, it is the owner, and the guard refused: the only write the WHERE clause
		// rejects is one that leaves no active owner.
		return domain.ErrLastOwnerProtected
	}
	// A row that exists, is not the owner, and was not written cannot happen through the guard of
	// the statement above; report it instead of dressing the anomaly as a business refusal. The id
	// is deliberately absent: see the note above, where the message is kept free of request values.
	return errors.New("repositorio de cuentas: la cuenta no se actualizó y no es la cuenta owner (estado inesperado)")
}
