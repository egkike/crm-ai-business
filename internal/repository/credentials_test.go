package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the persistence adapter of the panel's credential read (RF13): the
// accounts row behind a submitted e-mail address, with the argon2id hash the login
// verifies and the is_active flag it honours.
//
// The adapter implements the domain port, pinned here so a signature change breaks the
// build instead of the wiring.
var _ domain.CredentialStore = (*repository.CredentialsRepo)(nil)

// credentialHash is a fixture hash. It is deliberately NOT a real argon2id PHC string:
// this adapter never parses it, it only carries the stored text, and a realistic hash
// would suggest a verification that happens in this file and does not exist.
const credentialHash = "$argon2id$fixture-hash-no-se-verifica-aca"

// newCredentialsOf wires the credential adapter over handle.
func newCredentialsOf(t *testing.T, handle *sql.DB) *repository.CredentialsRepo {
	t.Helper()
	repo, err := repository.NewCredentialsRepo(handle)
	if err != nil {
		t.Fatalf("NewCredentialsRepo() error inesperado: %v", err)
	}
	return repo
}

// seedCredentialsAccount inserts an accounts row with an explicit password_hash (NULL
// when passwordHash is empty): the shape the login fixtures need and seedAccount does
// not expose.
func seedCredentialsAccount(t *testing.T, handle *sql.DB, id, email, name, role string, active bool, passwordHash string) {
	t.Helper()
	activeFlag := 0
	if active {
		activeFlag = 1
	}
	if _, err := handle.Exec(
		`INSERT INTO accounts (id, email, display_name, role, is_active, password_hash) VALUES (?, ?, ?, ?, ?, ?)`,
		id, email, name, role, activeFlag, nullable(passwordHash),
	); err != nil {
		t.Fatalf("sembrar la cuenta %s: %v", email, err)
	}
}

// mustFindCredentials resolves email and fails the test unless exactly one account
// answers it.
func mustFindCredentials(t *testing.T, repo *repository.CredentialsRepo, email string) domain.AccountCredentials {
	t.Helper()
	found, ok, err := repo.FindCredentialsByEmail(context.Background(), email)
	if err != nil {
		t.Fatalf("FindCredentialsByEmail(%q) error inesperado: %v", email, err)
	}
	if !ok {
		t.Fatalf("FindCredentialsByEmail(%q) no encontró la cuenta sembrada", email)
	}
	return found
}

// TestNewCredentialsRepoRejectsNilHandle pins the fail-closed construction rule: an
// adapter without a database can only reject, so it refuses to exist.
func TestNewCredentialsRepoRejectsNilHandle(t *testing.T) {
	repo, err := repository.NewCredentialsRepo(nil)
	if err == nil {
		t.Fatalf("NewCredentialsRepo(nil) debía fallar (fail-closed): %+v", repo)
	}
	if repo != nil {
		t.Fatalf("NewCredentialsRepo(nil) devolvió un adaptador utilizable: %+v", repo)
	}
}

// TestFindCredentialsByEmail pins the read the whole login rests on: every field comes
// from the row verbatim, a deactivated account is still returned (the login decides what
// to do with it, not the store), the ASCII case folding is SQLite's, and the e-mail that
// comes back is the REGISTERED spelling — one spelling per account, which is what keeps
// the gate from growing a key per casing (C4).
func TestFindCredentialsByEmail(t *testing.T) {
	handle := openDB(t)
	credentials := newCredentialsOf(t, handle)
	ownerID, inactiveID := uuid(801), uuid(802)
	seedCredentialsAccount(t, handle, ownerID, "Duenia@Example.com", "Dueña", "owner", true, credentialHash)
	seedCredentialsAccount(t, handle, inactiveID, "ex-admin@example.com", "Ex Admin", "admin", false, credentialHash)

	found := mustFindCredentials(t, credentials, "duenia@EXAMPLE.com")
	expected := domain.AccountCredentials{
		AccountID:    ownerID,
		Email:        "Duenia@Example.com",
		DisplayName:  "Dueña",
		Role:         "owner",
		IsActive:     true,
		PasswordHash: credentialHash,
	}
	if found != expected {
		t.Fatalf("credenciales = %+v, se esperaba %+v", found, expected)
	}

	inactive := mustFindCredentials(t, credentials, "ex-admin@example.com")
	if inactive.IsActive {
		t.Fatalf("IsActive = true para una cuenta desactivada: %+v", inactive)
	}
	if inactive.Role != "admin" || inactive.AccountID != inactiveID {
		t.Fatalf("credenciales de la cuenta desactivada = %+v, se esperaba la fila de %s", inactive, inactiveID)
	}
}

// TestFindCredentialsByEmailNotFound pins the "no such account" outcome: found=false
// without an error and without data. A database failure must never be reported this way —
// the login would turn it into "el email o la contraseña no son correctos".
func TestFindCredentialsByEmailNotFound(t *testing.T) {
	handle := openDB(t)
	credentials := newCredentialsOf(t, handle)
	seedCredentialsAccount(t, handle, uuid(803), "duenia@example.com", "Dueña", "owner", true, credentialHash)

	found, ok, err := credentials.FindCredentialsByEmail(context.Background(), "nadie@example.com")
	if err != nil {
		t.Fatalf("FindCredentialsByEmail() de un email desconocido: %v", err)
	}
	if ok || found != (domain.AccountCredentials{}) {
		t.Fatalf("FindCredentialsByEmail() devolvió %+v (found=%v) para un email desconocido", found, ok)
	}
}

// TestFindCredentialsByEmailMapsAnUnusablePassword pins the stored shape the login must
// tell apart from a password: a NULL password_hash arrives as the empty string — never as
// a NULL each caller has to know about, and never as "no password required" (C3/C4).
func TestFindCredentialsByEmailMapsAnUnusablePassword(t *testing.T) {
	handle := openDB(t)
	credentials := newCredentialsOf(t, handle)
	seedCredentialsAccount(t, handle, uuid(804), "sin-hash@example.com", "Sin Hash", "staff", true, "")

	found := mustFindCredentials(t, credentials, "sin-hash@example.com")
	if strings.TrimSpace(found.PasswordHash) != "" {
		t.Fatalf("PasswordHash = %q para un password_hash NULL, se esperaba la cadena vacía", found.PasswordHash)
	}
	if !found.IsActive {
		t.Fatalf("la cuenta sembrada está activa: %+v", found)
	}
}

// TestFindCredentialsByEmailDoesNotFoldNonASCII pins the boundary L14 named: the read
// folds ASCII (SQLite's lower()) while Go's strings.ToLower folds Unicode, so a non-ASCII
// local part must NOT resolve under the other casing. Diverging here would be a silent
// second identifier for the same account.
func TestFindCredentialsByEmailDoesNotFoldNonASCII(t *testing.T) {
	handle := openDB(t)
	credentials := newCredentialsOf(t, handle)
	seedCredentialsAccount(t, handle, uuid(805), "Ärger@example.com", "Ärger", "staff", true, credentialHash)

	if found, ok, err := credentials.FindCredentialsByEmail(context.Background(), "ärger@example.com"); err != nil {
		t.Fatalf("FindCredentialsByEmail() error inesperado: %v", err)
	} else if ok {
		t.Fatalf("FindCredentialsByEmail() plegó una mayúscula no ASCII y resolvió %+v: SQLite no pliega fuera de ASCII", found)
	}

	// La misma grafía sí resuelve: el rechazo es del plegado, no de la fila.
	if exact := mustFindCredentials(t, credentials, "Ärger@example.com"); exact.AccountID != uuid(805) {
		t.Fatalf("la grafía exacta resolvió %+v, se esperaba la fila sembrada", exact)
	}
}

// TestAccountsEmailUniquenessLeavesNoAmbiguousRow pins what the SCHEMA allows, which is
// the honest way to cover the adapter's ambiguity branch: the UNIQUE index over
// lower(email) makes two rows this read would both match impossible, so the fixture
// cannot exist and LIMIT 2 stays defence in depth (a hand-edited file or a dropped index
// is what it is for).
//
// The counterpart is pinned too: addresses differing only in the case of a NON-ASCII
// character coexist, because the index folds ASCII only — and each still resolves to
// exactly one row, because the read folds with the same expression.
func TestAccountsEmailUniquenessLeavesNoAmbiguousRow(t *testing.T) {
	handle := openDB(t)
	credentials := newCredentialsOf(t, handle)
	seedCredentialsAccount(t, handle, uuid(806), "duenia@example.com", "Dueña", "owner", true, credentialHash)

	_, err := handle.Exec(`INSERT INTO accounts (id, email, role) VALUES (?, ?, ?)`,
		uuid(807), "Duenia@Example.com", "staff")
	if err == nil {
		t.Fatal("el esquema aceptó dos cuentas que difieren sólo en el caso ASCII del email: la ambigüedad del login sería alcanzable")
	}
	if !strings.Contains(err.Error(), "UNIQUE") {
		t.Fatalf("el insert duplicado falló por otro motivo: %v", err)
	}
	if rows := countAccounts(t, handle); rows != 1 {
		t.Fatalf("accounts tiene %d filas tras el insert rechazado, se esperaba 1", rows)
	}

	seedCredentialsAccount(t, handle, uuid(808), "Ärger@example.com", "Ärger", "staff", true, credentialHash)
	seedCredentialsAccount(t, handle, uuid(809), "ärger@example.com", "ärger", "staff", true, credentialHash)
	for id, email := range map[string]string{uuid(808): "Ärger@example.com", uuid(809): "ärger@example.com"} {
		if found := mustFindCredentials(t, credentials, email); found.AccountID != id {
			t.Fatalf("FindCredentialsByEmail(%q) = %+v, se esperaba la cuenta %s", email, found, id)
		}
	}
}

// countAccounts is how many accounts rows the database holds right now.
func countAccounts(t *testing.T, handle *sql.DB) int {
	t.Helper()
	var rows int
	if err := handle.QueryRow(`SELECT COUNT(*) FROM accounts`).Scan(&rows); err != nil {
		t.Fatalf("contar las cuentas guardadas: %v", err)
	}
	return rows
}

// TestFindCredentialsByEmailReportsAmbiguity covers the adapter's own rule, not the
// schema's: the UNIQUE index over lower(email) makes two matching rows unreachable in a
// healthy file, so this drops it in a scratch database and builds the state a hand-edited
// file or a lost index would leave behind. The adapter must answer ErrAmbiguousCredentials
// and no entity — resolving whichever row came first would authenticate a caller as
// somebody they may not be.
func TestFindCredentialsByEmailReportsAmbiguity(t *testing.T) {
	handle := openDB(t)
	credentials := newCredentialsOf(t, handle)
	seedCredentialsAccount(t, handle, uuid(810), "duenia@example.com", "Dueña", "owner", true, credentialHash)

	if _, err := handle.Exec(`DROP INDEX accounts_email_lower_uniq`); err != nil {
		t.Fatalf("quitar el índice para provocar la ambigüedad: %v", err)
	}
	if _, err := handle.Exec(`INSERT INTO accounts (id, email, role) VALUES (?, ?, ?)`,
		uuid(811), "Duenia@Example.com", "staff"); err != nil {
		t.Fatalf("sembrar la segunda cuenta ambigua: %v", err)
	}

	found, ok, err := credentials.FindCredentialsByEmail(t.Context(), "duenia@example.com")
	if !errors.Is(err, domain.ErrAmbiguousCredentials) {
		t.Fatalf("error = %v, se esperaba domain.ErrAmbiguousCredentials", err)
	}
	if ok {
		t.Fatal("la lectura ambigua no puede devolver una cuenta")
	}
	if found.AccountID != "" {
		t.Fatalf("la lectura ambigua devolvió la cuenta %q; debía devolver ninguna", found.AccountID)
	}
}
