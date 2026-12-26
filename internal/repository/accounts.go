package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of the internal-accounts read (RF16's staff
// settings): the team the Owner and the Admin configure from the panel, and the
// narrow name read the board renders instead of an account UUID.
//
// This file is the READ half. Creating an account with a password and editing its role are the
// writes of the same table, and they live in accounts_write.go, on this same type: the two files
// keep the identity columns of one row in one adapter instead of two. Nothing here verifies a
// credential or authorizes anybody.
//
// The human-readable identity is the schema's: display_name (NOT NULL DEFAULT '')
// first, email as the account's other identity. There is no third column to invent —
// `accounts` carries id, phone, email, password_hash, role, is_active,
// display_name, created_at, updated_at plus the two bookable-staff columns of
// migration 6 (is_bookable, buffer_min), and those are the nine the two statements
// below read.

// listInternalAccounts is the team listing: the internal roles only (a client is a
// customer of the business, never part of its team), name-ordered so the screen reads
// like a roster.
//
// The role filter is a static IN over the schema's own CHECK vocabulary — the same
// three values auth.Role.IsInternal accepts. It is not built from input.
//
// Ordering by lower(display_name) puts the rows WITHOUT a name first (the column's
// default is ”); the e-mail then breaks the tie, so two unnamed accounts still have
// a stable order. Ordering by the display name is the one the screen reads.
const listInternalAccounts = `
SELECT id, display_name, email, role, is_active, is_bookable, buffer_min
FROM accounts
WHERE role IN ('owner', 'admin', 'staff')
ORDER BY lower(display_name), lower(email), id`

// selectAccountDisplayNames is the placeholder template of the narrow name read. The
// placeholder list is appended from the ARITY of the argument, never from its
// content (the convention internal/repository/bookings.go already documents): every
// value still travels as a bound parameter.
const selectAccountDisplayNames = `
SELECT id, display_name
FROM accounts
WHERE id IN (%s)
  AND role IN ('owner', 'admin', 'staff')`

// selectAccountStanding is the one-row panel identity read: existence, verbatim role
// and active flag. It is a fixed statement with one placeholder; the role is NOT
// interpreted here (the panel maps it with auth.Role and fails closed).
const selectAccountStanding = `
SELECT role, is_active
FROM accounts
WHERE id = ?`

// AccountsRepo is the SQLite adapter of the internal-accounts read. One type answers
// both ports (domain.InternalAccountStore and domain.AccountNameReader) because they
// read the same table with the same identity columns; keeping them in one adapter is
// what makes "the name the screen shows" and "the name the board shows" the same
// answer.
type AccountsRepo struct {
	db *sql.DB
}

// NewAccountsRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error.
func NewAccountsRepo(handle *sql.DB) (*AccountsRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de cuentas: se requiere una conexión a la base")
	}
	return &AccountsRepo{db: handle}, nil
}

// ListInternalAccounts returns the internal accounts of the business, ordered by
// display name and then by e-mail.
//
// It never filters by activity: a deactivated account is exactly what the person
// configuring the team needs to see, and hiding it would make "no such account" and
// "turned off" indistinguishable.
func (r *AccountsRepo) ListInternalAccounts(ctx context.Context) ([]domain.InternalAccount, error) {
	rows, err := r.db.QueryContext(ctx, listInternalAccounts)
	if err != nil {
		return nil, fmt.Errorf("repositorio de cuentas: listar las cuentas internas: %w", err)
	}
	defer func() { _ = rows.Close() }()

	accounts := make([]domain.InternalAccount, 0, 8)
	for rows.Next() {
		var (
			account   domain.InternalAccount
			isActive  int
			bookable  int
			bufferMin sql.NullInt64
		)
		if err := rows.Scan(
			&account.ID, &account.DisplayName, &account.Email, &account.Role,
			&isActive, &bookable, &bufferMin,
		); err != nil {
			return nil, fmt.Errorf("repositorio de cuentas: leer una cuenta interna: %w", err)
		}
		account.IsActive = isActive == 1
		account.IsBookable = bookable == 1
		if bufferMin.Valid {
			// NULL and 0 are different facts (the schema keeps them apart: 0 is an
			// explicit "no gap needed"), so the pointer only exists when the column
			// does.
			minutes := int(bufferMin.Int64)
			account.BufferMinutes = &minutes
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de cuentas: leer una cuenta interna: %w", err)
	}
	return accounts, nil
}

// AccountStanding reports the panel-identity facts of ONE account row: whether it
// exists, its role verbatim and whether it is active.
//
// A missing row answers the zero value (Exists=false) and is not an error. Only the
// stored 1 means enabled — fails closed for any other value. The role is not
// interpreted here. An empty id is rejected before touching the database.
func (r *AccountsRepo) AccountStanding(ctx context.Context, accountID string) (domain.AccountStanding, error) {
	if strings.TrimSpace(accountID) == "" {
		return domain.AccountStanding{}, errors.New("repositorio de cuentas: se requiere el id de la cuenta")
	}

	var (
		role   string
		active int
	)
	if err := r.db.QueryRowContext(ctx, selectAccountStanding, accountID).Scan(&role, &active); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.AccountStanding{}, nil
		}
		return domain.AccountStanding{}, fmt.Errorf("repositorio de cuentas: leer la identidad de la cuenta: %w", err)
	}
	return domain.AccountStanding{Exists: true, Role: role, Enabled: active == 1}, nil
}

// AccountDisplayNames returns the display name of each internal account in
// accountIDs, keyed by id.
//
// Ids no row carries are ABSENT from the map — the caller renders the id it already
// had, which is the honest degradation — and a row whose display_name is empty maps
// to the empty string, so "the account exists but carries no name" stays
// distinguishable from "there is no such account".
//
// An empty input answers an empty map without touching the database: a board page
// with no assignee has no name to resolve.
func (r *AccountsRepo) AccountDisplayNames(ctx context.Context, accountIDs []string) (map[string]string, error) {
	names := make(map[string]string, len(accountIDs))
	if len(accountIDs) == 0 {
		return names, nil
	}

	// The placeholder list is built from the ARITY of the argument, never from its
	// content: every value still travels as a bound parameter.
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(accountIDs)), ",")
	query := fmt.Sprintf(selectAccountDisplayNames, placeholders)

	args := make([]any, 0, len(accountIDs))
	for _, accountID := range accountIDs {
		args = append(args, accountID)
	}

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("repositorio de cuentas: buscar los nombres de las cuentas: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var id, displayName string
		if err := rows.Scan(&id, &displayName); err != nil {
			return nil, fmt.Errorf("repositorio de cuentas: leer el nombre de una cuenta: %w", err)
		}
		names[id] = displayName
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de cuentas: leer el nombre de una cuenta: %w", err)
	}
	return names, nil
}
