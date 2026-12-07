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

// This file pins the write half of the internal-accounts adapter (T6 S3b): the account the panel creates
// with a password, and the edit of its role, its active flag, its bookable flag and its buffer.
//
// It runs against the product schema in a real SQLite file (openDB), because what the adapter must prove
// is exactly what the schema decides: the partial UNIQUE index that admits one owner (`accounts_single_owner_uniq`),
// the case-insensitive address index (`accounts_email_lower_uniq`), the nullable buffer, and the guard
// this adapter adds itself — the owner row cannot be demoted or turned off.

// newAccountsRepoOf wires the adapter over handle.
func newAccountsRepoOf(t *testing.T, handle *sql.DB) *repository.AccountsRepo {
	t.Helper()
	repo, err := repository.NewAccountsRepo(handle)
	if err != nil {
		t.Fatalf("NewAccountsRepo() error inesperado: %v", err)
	}
	return repo
}

// accountsRow is one row read back verbatim, to compare what the adapter wrote with what the schema keeps.
type accountsRow struct {
	phone        sql.NullString
	email        string
	displayName  string
	role         string
	isActive     int
	isBookable   int
	bufferMin    sql.NullInt64
	passwordHash sql.NullString
}

// readAccountsRow reads one account by id.
func readAccountsRow(t *testing.T, handle *sql.DB, id string) (accountsRow, bool) {
	t.Helper()
	var row accountsRow
	err := handle.QueryRow(
		`SELECT phone, email, display_name, role, is_active, is_bookable, buffer_min, password_hash
		 FROM accounts WHERE id = ?`, id,
	).Scan(&row.phone, &row.email, &row.displayName, &row.role, &row.isActive,
		&row.isBookable, &row.bufferMin, &row.passwordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return accountsRow{}, false
	}
	if err != nil {
		t.Fatalf("leer la cuenta %s: %v", id, err)
	}
	return row, true
}

// TestAccountsRepoCreatesAnInternalAccount pins the insert: one row, active, with the hash it was given
// (never a plaintext), the two booking facts of RF10, and NO channel identity — the panel does not set a
// phone, so the column stays NULL.
func TestAccountsRepoCreatesAnInternalAccount(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()
	repo := newAccountsRepoOf(t, handle)

	zero := 0
	hash := "$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$aGFzaA"
	err := repo.CreateInternalAccount(ctx, domain.InternalAccountRegistration{
		ID:            uuid(1),
		Email:         "carla@example.com",
		DisplayName:   "Carla Gómez",
		PasswordHash:  hash,
		Role:          "staff",
		IsBookable:    true,
		BufferMinutes: &zero,
	})
	if err != nil {
		t.Fatalf("CreateInternalAccount() error inesperado: %v", err)
	}

	row, found := readAccountsRow(t, handle, uuid(1))
	if !found {
		t.Fatal("la cuenta no quedó guardada")
	}
	if row.phone.Valid {
		t.Fatalf("phone = %q, se esperaba NULL: el panel no configura la identidad de los canales", row.phone.String)
	}
	if row.email != "carla@example.com" || row.displayName != "Carla Gómez" || row.role != "staff" {
		t.Fatalf("fila = %+v, se esperaban los valores de la entrada", row)
	}
	if row.isActive != 1 {
		t.Fatalf("is_active = %d, una cuenta se crea activa", row.isActive)
	}
	if row.isBookable != 1 {
		t.Fatalf("is_bookable = %d, se esperaba agendable", row.isBookable)
	}
	if !row.bufferMin.Valid || row.bufferMin.Int64 != 0 {
		t.Fatalf("buffer_min = %+v, se esperaba el 0 explícito de la entrada", row.bufferMin)
	}
	if row.passwordHash.String != hash {
		t.Fatalf("password_hash = %q, se esperaba el hash que la entrada trajo", row.passwordHash.String)
	}

	// El alta aparece en la lectura del equipo, que es lo que la pantalla vuelve a mostrar.
	accounts, err := repo.ListInternalAccounts(ctx)
	if err != nil {
		t.Fatalf("ListInternalAccounts() error inesperado: %v", err)
	}
	if len(accounts) != 1 || accounts[0].ID != uuid(1) {
		t.Fatalf("listado = %+v, se esperaba la cuenta creada", accounts)
	}
}

// TestAccountsRepoCreateRefusesASecondOwner pins RF18 where it is decided: the schema's partial UNIQUE
// index. The adapter translates the constraint into the sentinel the use case phrases, and the second
// owner is not written.
func TestAccountsRepoCreateRefusesASecondOwner(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()
	repo := newAccountsRepoOf(t, handle)

	seedAccount(t, handle, account{id: uuid(1), email: "owner@example.com", role: "owner", active: true, name: "Dueña"})

	err := repo.CreateInternalAccount(ctx, domain.InternalAccountRegistration{
		ID:           uuid(2),
		Email:        "otro-owner@example.com",
		DisplayName:  "Otro",
		PasswordHash: "$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$aGFzaA",
		Role:         "owner",
	})
	if !errors.Is(err, domain.ErrOwnerAlreadyExists) {
		t.Fatalf("err = %v, se esperaba domain.ErrOwnerAlreadyExists", err)
	}
	if _, found := readAccountsRow(t, handle, uuid(2)); found {
		t.Fatal("un segundo owner quedó escrito")
	}
}

// TestAccountsRepoCreateRefusesAnAddressAnotherAccountHolds pins the address collision on the
// case-insensitive index the login folds with: a second row for the same address, even spelled
// differently, is refused as the sentinel the use case phrases.
func TestAccountsRepoCreateRefusesAnAddressAnotherAccountHolds(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()
	repo := newAccountsRepoOf(t, handle)

	seedAccount(t, handle, account{id: uuid(1), email: "carla@example.com", role: "staff", active: true, name: "Carla"})

	err := repo.CreateInternalAccount(ctx, domain.InternalAccountRegistration{
		ID:           uuid(2),
		Email:        "Carla@Example.com",
		DisplayName:  "Carla otra vez",
		PasswordHash: "$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$aGFzaA",
		Role:         "staff",
	})
	if !errors.Is(err, domain.ErrIdentifierInAccountEmail) {
		t.Fatalf("err = %v, se esperaba domain.ErrIdentifierInAccountEmail", err)
	}
}

// TestAccountsRepoUpdatesAnAccount pins the edit: the four configurable facts land in the row, and the
// empty buffer is the column's NULL — the two facts the schema keeps apart.
func TestAccountsRepoUpdatesAnAccount(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()
	repo := newAccountsRepoOf(t, handle)

	seedAccount(t, handle, account{id: uuid(1), email: "ana@example.com", role: "staff", active: true, name: "Ana"})

	buffer := 20
	err := repo.UpdateInternalAccount(ctx, domain.InternalAccountUpdate{
		ID:            uuid(1),
		Role:          "admin",
		IsActive:      false,
		IsBookable:    true,
		BufferMinutes: &buffer,
	})
	if err != nil {
		t.Fatalf("UpdateInternalAccount() error inesperado: %v", err)
	}

	row, found := readAccountsRow(t, handle, uuid(1))
	if !found {
		t.Fatal("la cuenta desapareció")
	}
	if row.role != "admin" || row.isActive != 0 || row.isBookable != 1 {
		t.Fatalf("fila = %+v, se esperaban rol admin, desactivada y agendable", row)
	}
	if !row.bufferMin.Valid || row.bufferMin.Int64 != 20 {
		t.Fatalf("buffer_min = %+v, se esperaban 20 minutos", row.bufferMin)
	}

	// Y el buffer vuelve al NULL del esquema cuando la edición no lo trae.
	if err := repo.UpdateInternalAccount(ctx, domain.InternalAccountUpdate{
		ID:         uuid(1),
		Role:       "admin",
		IsActive:   true,
		IsBookable: false,
	}); err != nil {
		t.Fatalf("UpdateInternalAccount() sin buffer = %v", err)
	}
	row, _ = readAccountsRow(t, handle, uuid(1))
	if row.bufferMin.Valid {
		t.Fatalf("buffer_min = %+v, se esperaba NULL (no configurado)", row.bufferMin)
	}
}

// TestAccountsRepoUpdateProtectsTheOnlyOwner pins the guard this adapter owns: the row that carries the
// owner role cannot be demoted and cannot be turned off, because RF18 mints exactly one Owner and no write
// inside the product can create another. Both attempts leave the row EXACTLY as it was.
func TestAccountsRepoUpdateProtectsTheOnlyOwner(t *testing.T) {
	cases := []struct {
		name   string
		update domain.InternalAccountUpdate
	}{
		{
			name:   "degradar el rol",
			update: domain.InternalAccountUpdate{ID: uuid(1), Role: "staff", IsActive: true},
		},
		{
			name:   "desactivar",
			update: domain.InternalAccountUpdate{ID: uuid(1), Role: "owner", IsActive: false},
		},
		{
			name:   "degradar y desactivar a la vez",
			update: domain.InternalAccountUpdate{ID: uuid(1), Role: "admin", IsActive: false},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handle := openDB(t)
			ctx := context.Background()
			repo := newAccountsRepoOf(t, handle)

			seedAccount(t, handle, account{id: uuid(1), email: "owner@example.com", role: "owner", active: true, name: "Dueña"})

			err := repo.UpdateInternalAccount(ctx, tc.update)
			if !errors.Is(err, domain.ErrLastOwnerProtected) {
				t.Fatalf("err = %v, se esperaba domain.ErrLastOwnerProtected", err)
			}

			row, found := readAccountsRow(t, handle, uuid(1))
			if !found {
				t.Fatal("la cuenta Owner desapareció")
			}
			if row.role != "owner" || row.isActive != 1 {
				t.Fatalf("fila = %+v, el intento rechazado dejó la cuenta Owner intacta", row)
			}
		})
	}
}

// TestAccountsRepoUpdateKeepsTheOwnerEditable pins the other side of the guard: the Owner row IS editable
// while the write keeps it an active owner. It also pins the semantics the guard relies on — an UPDATE
// that keeps the same role and the same flag still counts as a write, so a person who saves the Owner's
// row without changing its role is not answered with "no se escribió nada".
func TestAccountsRepoUpdateKeepsTheOwnerEditable(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()
	repo := newAccountsRepoOf(t, handle)

	seedAccount(t, handle, account{id: uuid(1), email: "owner@example.com", role: "owner", active: true, name: "Dueña"})

	buffer := 30
	err := repo.UpdateInternalAccount(ctx, domain.InternalAccountUpdate{
		ID:            uuid(1),
		Role:          "owner",
		IsActive:      true,
		IsBookable:    true,
		BufferMinutes: &buffer,
	})
	if err != nil {
		t.Fatalf("UpdateInternalAccount() de la cuenta Owner = %v, se esperaba la escritura", err)
	}

	row, _ := readAccountsRow(t, handle, uuid(1))
	if row.role != "owner" || row.isActive != 1 || row.isBookable != 1 {
		t.Fatalf("fila = %+v, se esperaba la cuenta Owner con los dos hechos nuevos", row)
	}
	if !row.bufferMin.Valid || row.bufferMin.Int64 != 30 {
		t.Fatalf("buffer_min = %+v, se esperaban 30 minutos", row.bufferMin)
	}
}

// TestAccountsRepoUpdateRefusesAnUnknownAccount pins the third refusal of an edit: an id no row carries is
// its own sentinel, never the owner's guard and never a generic failure — the two have different next steps.
func TestAccountsRepoUpdateRefusesAnUnknownAccount(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()
	repo := newAccountsRepoOf(t, handle)

	err := repo.UpdateInternalAccount(ctx, domain.InternalAccountUpdate{
		ID:       uuid(99),
		Role:     "staff",
		IsActive: true,
	})
	if !errors.Is(err, domain.ErrInternalAccountNotFound) {
		t.Fatalf("err = %v, se esperaba domain.ErrInternalAccountNotFound", err)
	}
}

// TestAccountsRepoUpdateCannotMintASecondOwner pins the schema as the guard of the OTHER direction: with the
// Owner already there, promoting another account collides with the partial UNIQUE index, and the adapter
// reports the collision the use case phrases instead of a raw constraint message.
func TestAccountsRepoUpdateCannotMintASecondOwner(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()
	repo := newAccountsRepoOf(t, handle)

	seedAccount(t, handle, account{id: uuid(1), email: "owner@example.com", role: "owner", active: true, name: "Dueña"})
	seedAccount(t, handle, account{id: uuid(2), email: "ana@example.com", role: "staff", active: true, name: "Ana"})

	err := repo.UpdateInternalAccount(ctx, domain.InternalAccountUpdate{
		ID:       uuid(2),
		Role:     "owner",
		IsActive: true,
	})
	if !errors.Is(err, domain.ErrOwnerAlreadyExists) {
		t.Fatalf("err = %v, se esperaba domain.ErrOwnerAlreadyExists", err)
	}

	row, _ := readAccountsRow(t, handle, uuid(2))
	if row.role != "staff" {
		t.Fatalf("rol = %q, el intento rechazado no debe cambiar la fila", row.role)
	}
}

// TestAccountsRepoUpdateKeepsAHostileIDOutOfTheError pins advisory R3-004 of the S3b review: the id of
// an edit comes from the transport, and the adapter answers an unexpected state with an error the panel
// LOGS. A message built from that id is a log line a request can break (a newline writes a second line)
// or forge (a verb), so no text this classification produces may carry it.
//
// The anomaly it classifies — a row that exists, is not the owner and still was not written — cannot
// happen through the guard of the statement, so the test MANUFACTURES it with a trigger that ignores the
// update: the row is there, the role is read, and the answer is the "estado inesperado" branch. The
// positive control comes first (the same hostile id DOES write while the trigger is absent), which is
// what proves the second call took the anomaly path instead of a refusal nobody reached.
func TestAccountsRepoUpdateKeepsAHostileIDOutOfTheError(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()
	repo := newAccountsRepoOf(t, handle)

	// Un id hostil con la forma que el esquema acepta (36 caracteres) y el contenido que rompería una
	// línea de log: dos saltos de línea y dos verbos de formato.
	hostileID := "a\n%s%v\n" + strings.Repeat("b", 29)
	if len(hostileID) != 36 {
		t.Fatalf("el fixture mide %d caracteres, el esquema exige 36", len(hostileID))
	}
	seedAccount(t, handle, account{id: hostileID, email: "ana@example.com", role: "staff", active: true, name: "Ana"})

	update := domain.InternalAccountUpdate{ID: hostileID, Role: "staff", IsActive: true, IsBookable: true}
	if err := repo.UpdateInternalAccount(ctx, update); err != nil {
		t.Fatalf("el control debía escribir: UpdateInternalAccount() = %v", err)
	}

	if _, err := handle.Exec(`CREATE TRIGGER skip_account_updates BEFORE UPDATE ON accounts BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatalf("crear el disparador del escenario: %v", err)
	}

	err := repo.UpdateInternalAccount(ctx, update)
	if err == nil {
		t.Fatal("UpdateInternalAccount() = nil: el escenario debía caer en el estado inesperado")
	}
	if errors.Is(err, domain.ErrInternalAccountNotFound) || errors.Is(err, domain.ErrLastOwnerProtected) {
		t.Fatalf("err = %v, se esperaba el estado inesperado y no un centinela de negocio", err)
	}
	if strings.Contains(err.Error(), hostileID) {
		t.Fatalf("el id del request llegó al texto del error (y por lo tanto al log): %q", err.Error())
	}
	if strings.ContainsAny(err.Error(), "\r\n") {
		t.Fatalf("el texto del error trae un salto de línea: %q", err.Error())
	}

	// Y un id hostil que ninguna fila lleva sigue siendo el centinela mudo de "esa cuenta no existe",
	// nunca un mensaje que lo recite.
	missing := domain.InternalAccountUpdate{ID: "c\n%v" + strings.Repeat("d", 31), Role: "staff", IsActive: true}
	if err := repo.UpdateInternalAccount(ctx, missing); !errors.Is(err, domain.ErrInternalAccountNotFound) {
		t.Fatalf("err = %v, se esperaba domain.ErrInternalAccountNotFound", err)
	}
}
