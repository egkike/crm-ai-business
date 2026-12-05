package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of the panel's credential read (RF13): the
// accounts row behind an e-mail address, with the argon2id hash the login verifies.
//
// It is a read and nothing else: it does not verify a password, does not mint a session
// and authorizes nobody. auth.VerifyPassword and usecase.Login own those rules, and the
// channel identity keeps resolving through auth.CallerLookup.

// findCredentialsByEmail is the login's credential read: one prepared statement with one
// placeholder, folding with SQLite's lower() — the same expression the UNIQUE index
// enforces, so "matches the index" and "matches at login" cannot diverge.
//
// LIMIT 2 is deliberate: the adapter needs to know whether a SECOND row exists, not a
// third one. Under the UNIQUE index over lower(email) two matching rows are impossible, so
// a second row can only come from a hand-edited file or a dropped index — and in that
// state picking one is exactly what must not happen (PRD §3.7: "0 o 1, nunca ambiguo").
const findCredentialsByEmail = `
SELECT id, email, display_name, role, is_active, password_hash
FROM accounts
WHERE lower(email) = lower(?)
LIMIT 2`

// CredentialsRepo is the SQLite adapter of the panel's credential read (satisfied by
// domain.CredentialStore).
type CredentialsRepo struct {
	db *sql.DB
}

// NewCredentialsRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error.
func NewCredentialsRepo(handle *sql.DB) (*CredentialsRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de credenciales: se requiere una conexión a la base")
	}
	return &CredentialsRepo{db: handle}, nil
}

// FindCredentialsByEmail returns the account that logs in with email.
//
// found=false is "no account carries this address" — the login reports failed
// credentials, never a backend failure. Two matching rows are an ERROR: identity that is
// not unique is not resolved by choosing. Only the shape that could stop the read from
// running at all is rejected here (an empty address names no account); the length and
// format of the submitted address are the transport's validation, not this adapter's.
func (r *CredentialsRepo) FindCredentialsByEmail(ctx context.Context, email string) (domain.AccountCredentials, bool, error) {
	if strings.TrimSpace(email) == "" {
		return domain.AccountCredentials{}, false, errors.New("repositorio de credenciales: buscar credenciales requiere el email")
	}

	rows, err := r.db.QueryContext(ctx, findCredentialsByEmail, email)
	if err != nil {
		return domain.AccountCredentials{}, false, fmt.Errorf("repositorio de credenciales: buscar la cuenta del email: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var matched []domain.AccountCredentials
	for rows.Next() {
		credentials, err := scanCredentials(rows)
		if err != nil {
			return domain.AccountCredentials{}, false, fmt.Errorf("repositorio de credenciales: leer la cuenta del email: %w", err)
		}
		matched = append(matched, credentials)
	}
	if err := rows.Err(); err != nil {
		return domain.AccountCredentials{}, false, fmt.Errorf("repositorio de credenciales: leer la cuenta del email: %w", err)
	}

	switch len(matched) {
	case 0:
		return domain.AccountCredentials{}, false, nil
	case 1:
		return matched[0], true, nil
	default:
		return domain.AccountCredentials{}, false, fmt.Errorf(
			"repositorio de credenciales: %d cuentas responden al mismo email (se espera 0 o 1): %w", len(matched), domain.ErrAmbiguousCredentials)
	}
}

// scanCredentials fills the entity from one accounts row: password_hash NULL becomes "",
// and is_active is true only for the stored 1 (any other value fails closed into a
// disabled account).
func scanCredentials(rows *sql.Rows) (domain.AccountCredentials, error) {
	var (
		credentials domain.AccountCredentials
		active      int64
		password    sql.NullString
	)
	if err := rows.Scan(
		&credentials.AccountID, &credentials.Email, &credentials.DisplayName,
		&credentials.Role, &active, &password,
	); err != nil {
		return domain.AccountCredentials{}, err
	}
	credentials.IsActive = active == 1
	if password.Valid {
		credentials.PasswordHash = password.String
	}
	return credentials, nil
}
