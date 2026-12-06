package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the persistence adapter of RF18's bootstrap: the first — and only —
// accounts row the product creates from the command line.
//
// The adapter implements the domain port, pinned here so a signature change breaks the
// build instead of the wiring in cmd/server.
var _ domain.OwnerBootstrapStore = (*repository.OwnerRepo)(nil)

const (
	ownerID    = "11111111-1111-4111-8111-111111111111"
	ownerPhone = "+5491155500001"
	ownerEmail = "dueno@example.com"
	// ownerHash is deliberately NOT a real argon2id PHC string: this adapter only
	// carries the stored text, and the verification it would suggest happens in the use
	// case, not here.
	ownerHash = "$argon2id$fixture-hash-no-se-verifica-aca"
)

// newOwnerRepoOf wires the owner adapter over handle.
func newOwnerRepoOf(t *testing.T, handle *sql.DB) *repository.OwnerRepo {
	t.Helper()
	repo, err := repository.NewOwnerRepo(handle)
	if err != nil {
		t.Fatalf("NewOwnerRepo() error inesperado: %v", err)
	}
	return repo
}

// ownerRegistration is the valid row every test starts from, so each case varies exactly
// the one thing it is about.
func ownerRegistration() domain.OwnerRegistration {
	return domain.OwnerRegistration{
		ID:           ownerID,
		Phone:        ownerPhone,
		Email:        ownerEmail,
		DisplayName:  "Kike",
		PasswordHash: ownerHash,
	}
}

// TestNewOwnerRepoRejectsNilHandle pins the fail-closed construction rule shared by every
// adapter of this package: one without a database can only reject.
func TestNewOwnerRepoRejectsNilHandle(t *testing.T) {
	if _, err := repository.NewOwnerRepo(nil); err == nil {
		t.Fatal("NewOwnerRepo(nil) = nil error; se esperaba el rechazo")
	}
}

// TestCreateOwner pins what the bootstrap writes once: the role, the active flag and the
// three values the operator typed, with the hash stored as it arrived.
func TestCreateOwner(t *testing.T) {
	handle := openDB(t)
	repo := newOwnerRepoOf(t, handle)

	if err := repo.CreateOwner(context.Background(), ownerRegistration()); err != nil {
		t.Fatalf("CreateOwner() error inesperado: %v", err)
	}

	var (
		role, email, phone, name, hash string
		active                         int
	)
	if err := handle.QueryRow(
		`SELECT role, email, phone, display_name, password_hash, is_active FROM accounts WHERE id = ?`,
		ownerID,
	).Scan(&role, &email, &phone, &name, &hash, &active); err != nil {
		t.Fatalf("leer la cuenta creada: %v", err)
	}

	if role != "owner" {
		t.Errorf("role = %q, se esperaba owner", role)
	}
	if active != 1 {
		t.Errorf("is_active = %d, se esperaba 1", active)
	}
	if email != ownerEmail {
		t.Errorf("email = %q, se esperaba %q", email, ownerEmail)
	}
	if phone != ownerPhone {
		t.Errorf("phone = %q, se esperaba %q (byte-exacto)", phone, ownerPhone)
	}
	if name != "Kike" {
		t.Errorf("display_name = %q, se esperaba Kike", name)
	}
	if hash != ownerHash {
		t.Errorf("password_hash = %q, se esperaba el hash tal cual llegó", hash)
	}
}

// TestCreateOwnerRefusesASecondOwner pins the invariant as the adapter reports it: the
// schema refuses the row, and the adapter turns that into the sentinel the use case
// phrases. The first row must be untouched.
func TestCreateOwnerRefusesASecondOwner(t *testing.T) {
	handle := openDB(t)
	repo := newOwnerRepoOf(t, handle)

	if err := repo.CreateOwner(context.Background(), ownerRegistration()); err != nil {
		t.Fatalf("CreateOwner() error inesperado: %v", err)
	}

	second := ownerRegistration()
	second.ID = "22222222-2222-4222-8222-222222222222"
	second.Email = "segundo@example.com"
	second.Phone = "+5491155500002"

	err := repo.CreateOwner(context.Background(), second)
	if !errors.Is(err, domain.ErrOwnerAlreadyExists) {
		t.Fatalf("CreateOwner() segunda vez = %v, se esperaba domain.ErrOwnerAlreadyExists", err)
	}

	var owners int
	if err := handle.QueryRow(`SELECT COUNT(*) FROM accounts WHERE role = 'owner'`).Scan(&owners); err != nil {
		t.Fatalf("contar owners: %v", err)
	}
	if owners != 1 {
		t.Errorf("owners = %d, se esperaba 1: el rechazo no debe escribir nada", owners)
	}
}

// nonUniqueOwnerMessage is the driver message of TestCreateOwnerLeavesANonUniqueFailureInternal:
// it mentions a column token of the accounts table without being a UNIQUE violation, which is
// exactly the shape the advisory reported.
const nonUniqueOwnerMessage = "write failed: accounts.role check"

// ownerGuardTrigger fails every insert with a message of the test's choosing. It exists because
// no constraint of this schema produces that shape on its own: the message that names a column
// (`accounts.role`, `accounts.phone`, `accounts.email`) IS a UNIQUE violation, so the only way
// to hand the adapter a non-UNIQUE error that still mentions the token is to raise one.
const ownerGuardTrigger = `CREATE TRIGGER owner_guard BEFORE INSERT ON accounts
BEGIN
    SELECT RAISE(ABORT, '%s');
END`

// TestCreateOwnerLeavesANonUniqueFailureInternal pins R3-003: the classifier used to answer a
// sentinel for ANY failure whose text merely mentioned a column token, so a driver or wrapper
// message could be phrased to the operator as "ese email ya pertenece a otro cliente" about a
// failure that has nothing to do with a collision. Only SQLite's UNIQUE phrasing may become one
// of the three sentinels; everything else stays an internal error, wrapped, with its cause
// reachable only inside the process.
func TestCreateOwnerLeavesANonUniqueFailureInternal(t *testing.T) {
	handle := openDB(t)
	repo := newOwnerRepoOf(t, handle)
	if _, err := handle.Exec(fmt.Sprintf(ownerGuardTrigger, nonUniqueOwnerMessage)); err != nil {
		t.Fatalf("crear el disparador que fuerza el fallo: %v", err)
	}

	err := repo.CreateOwner(context.Background(), ownerRegistration())
	if err == nil {
		t.Fatal("CreateOwner() = nil error; el disparador aborta el alta")
	}
	for _, sentinel := range []error{
		domain.ErrOwnerAlreadyExists,
		domain.ErrIdentifierInAccountEmail,
		domain.ErrIdentifierInAccountPhone,
	} {
		if errors.Is(err, sentinel) {
			t.Fatalf("CreateOwner() = %v; un fallo que no es de unicidad no puede reportarse como %v", err, sentinel)
		}
	}
	if !strings.Contains(err.Error(), nonUniqueOwnerMessage) {
		t.Fatalf("el error debe volver envuelto y conservar la causa, se leyó: %v", err)
	}
	if !strings.Contains(err.Error(), "repositorio del owner: crear la cuenta") {
		t.Fatalf("el error no está envuelto por el adaptador: %v", err)
	}
}

// TestCreateOwnerReportsATakenIdentifier pins the two collisions the schema knows about
// outside the owner rule: an e-mail or a phone another account already holds. Each has its
// own sentence, so the operator is told which field to change.
func TestCreateOwnerReportsATakenIdentifier(t *testing.T) {
	cases := []struct {
		name    string
		seed    string
		args    []any
		wantErr error
	}{
		{
			name:    "email",
			seed:    `INSERT INTO accounts (id, email, role) VALUES (?, ?, 'staff')`,
			args:    []any{"33333333-3333-4333-8333-333333333333", ownerEmail},
			wantErr: domain.ErrIdentifierInAccountEmail,
		},
		{
			name:    "phone",
			seed:    `INSERT INTO accounts (id, email, phone, role) VALUES (?, ?, ?, 'staff')`,
			args:    []any{"44444444-4444-4444-8444-444444444444", "staff@example.com", ownerPhone},
			wantErr: domain.ErrIdentifierInAccountPhone,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handle := openDB(t)
			repo := newOwnerRepoOf(t, handle)
			if _, err := handle.Exec(tc.seed, tc.args...); err != nil {
				t.Fatalf("sembrar la cuenta en conflicto: %v", err)
			}

			err := repo.CreateOwner(context.Background(), ownerRegistration())
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("CreateOwner() = %v, se esperaba %v", err, tc.wantErr)
			}

			var owners int
			if err := handle.QueryRow(`SELECT COUNT(*) FROM accounts WHERE role = 'owner'`).Scan(&owners); err != nil {
				t.Fatalf("contar owners: %v", err)
			}
			if owners != 0 {
				t.Errorf("owners = %d, se esperaba 0: el rechazo no debe escribir nada", owners)
			}
		})
	}
}
