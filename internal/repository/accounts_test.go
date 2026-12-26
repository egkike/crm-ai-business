package repository_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the persistence half of RF16's staff settings (T6 S3a): the internal-accounts
// listing the panel's team screen shows and the narrow display-name read the board renders instead
// of an account UUID.
//
// Both run against the product schema in a real SQLite file (openDB), because what the adapter must
// prove is exactly what the schema stores: display_name NOT NULL DEFAULT '', the internal role
// vocabulary, and the nullable buffer_min that keeps "no buffer configured" apart from an explicit 0.

// TestAccountsRepoListsInternalAccounts pins the listing: only the internal roles (a client is a
// customer, not part of the team), ordered by display name, with the two booking flags and the
// buffer read as the schema stores them — NULL is nil and 0 is a pointer to zero.
func TestAccountsRepoListsInternalAccounts(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()

	repo, err := repository.NewAccountsRepo(handle)
	if err != nil {
		t.Fatalf("NewAccountsRepo() error inesperado: %v", err)
	}

	seedAccount(t, handle, account{id: uuid(1), email: "owner@example.com", role: "owner", active: true, name: "Dueña"})
	seedAccount(t, handle, account{id: uuid(2), email: "beto@example.com", role: "admin", active: false, name: "Beto"})
	seedAccount(t, handle, account{id: uuid(3), email: "ana@example.com", role: "staff", active: true, name: "Ana"})
	// El cliente no es parte del equipo: no entra en la lista.
	seedAccount(t, handle, account{id: uuid(4), email: "cliente@example.com", role: "client", active: true, name: "Cliente"})

	// La columna del buffer es nullable: 0 es un "no necesito espacio" explícito y NULL es
	// "todavía no lo configuré". El listado tiene que distinguirlos.
	if _, err := handle.Exec(
		`UPDATE accounts SET is_bookable = 1, buffer_min = 0 WHERE id = ?`, uuid(3),
	); err != nil {
		t.Fatalf("marcar a Ana como agendable: %v", err)
	}
	if _, err := handle.Exec(
		`UPDATE accounts SET buffer_min = 15 WHERE id = ?`, uuid(2),
	); err != nil {
		t.Fatalf("configurar el buffer de Beto: %v", err)
	}

	accounts, err := repo.ListInternalAccounts(ctx)
	if err != nil {
		t.Fatalf("ListInternalAccounts() error inesperado: %v", err)
	}
	if len(accounts) != 3 {
		t.Fatalf("cuentas = %d, se esperaban las tres internas (el cliente no es equipo): %+v", len(accounts), accounts)
	}

	names := []string{accounts[0].DisplayName, accounts[1].DisplayName, accounts[2].DisplayName}
	if want := []string{"Ana", "Beto", "Dueña"}; names[0] != want[0] || names[1] != want[1] || names[2] != want[2] {
		t.Fatalf("orden = %v, se esperaba el orden por nombre %v", names, want)
	}

	ana := accounts[0]
	if ana.ID != uuid(3) || ana.Role != "staff" || !ana.IsActive || !ana.IsBookable {
		t.Fatalf("Ana = %+v, se esperaba staff activa y agendable", ana)
	}
	if ana.BufferMinutes == nil || *ana.BufferMinutes != 0 {
		t.Fatalf("buffer de Ana = %v, se esperaba el 0 explícito de la columna", ana.BufferMinutes)
	}

	beto := accounts[1]
	if beto.IsActive {
		t.Fatalf("Beto = %+v, se esperaba listado como desactivado", beto)
	}
	if beto.IsBookable {
		t.Fatalf("Beto = %+v, se esperaba no agendable", beto)
	}
	if beto.BufferMinutes == nil || *beto.BufferMinutes != 15 {
		t.Fatalf("buffer de Beto = %v, se esperaban 15 minutos", beto.BufferMinutes)
	}

	owner := accounts[2]
	if owner.BufferMinutes != nil {
		t.Fatalf("buffer de la dueña = %v, se esperaba el NULL del esquema", *owner.BufferMinutes)
	}
}

// TestAccountsRepoAccountDisplayNames pins the narrow read the board consumes: the names of the ids
// it is given, an unnamed row mapped to the empty string (the account exists but carries no name),
// an id no row carries ABSENT from the map (the caller keeps the id it already had), a client id not
// resolved (the read answers only the team), and an empty input that never touches the database.
func TestAccountsRepoAccountDisplayNames(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()

	repo, err := repository.NewAccountsRepo(handle)
	if err != nil {
		t.Fatalf("NewAccountsRepo() error inesperado: %v", err)
	}

	// Una cuenta sin nombre: la columna default del esquema es '', y esa fila se lee como "".
	if _, err := handle.Exec(
		`INSERT INTO accounts (id, email, role) VALUES (?, ?, 'staff')`, uuid(1), "sin-nombre@example.com",
	); err != nil {
		t.Fatalf("sembrar la cuenta sin nombre: %v", err)
	}
	seedAccount(t, handle, account{id: uuid(2), email: "ana@example.com", role: "staff", active: true, name: "Ana"})
	seedAccount(t, handle, account{id: uuid(3), email: "cliente@example.com", role: "client", active: true, name: "Cliente"})

	names, err := repo.AccountDisplayNames(ctx, []string{uuid(1), uuid(2), uuid(3), uuid(99)})
	if err != nil {
		t.Fatalf("AccountDisplayNames() error inesperado: %v", err)
	}
	if got := names[uuid(2)]; got != "Ana" {
		t.Fatalf("nombre de Ana = %q, se esperaba \"Ana\"", got)
	}
	if got, found := names[uuid(1)]; !found || got != "" {
		t.Fatalf("la cuenta sin nombre = (%q, %v), se esperaba la clave presente con nombre vacío", got, found)
	}
	if _, found := names[uuid(3)]; found {
		t.Fatal("un cliente no debe aparecer con nombre: la lectura es de las cuentas internas")
	}
	if _, found := names[uuid(99)]; found {
		t.Fatal("un id sin fila no debe aparecer en el mapa: el tablero conserva el id que ya tenía")
	}

	empty, err := repo.AccountDisplayNames(ctx, nil)
	if err != nil {
		t.Fatalf("AccountDisplayNames(nil) error inesperado: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("AccountDisplayNames(nil) = %v, se esperaba el mapa vacío", empty)
	}
}

// TestAccountsRepoAccountStanding pins the panel-identity read moved to the accounts adapter: the
// existence, verbatim role and active flag of ONE account id (the facts the panel reads on every
// request to build the caller), the missing row answering zero, the client role returned verbatim so
// the panel's auth.Role check fails closed, and the empty id rejected without reading.
func TestAccountsRepoAccountStanding(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()

	repo, err := repository.NewAccountsRepo(handle)
	if err != nil {
		t.Fatalf("NewAccountsRepo() error inesperado: %v", err)
	}

	seedAccount(t, handle, account{id: uuid(1), email: "ana@example.com", role: "staff", active: true, name: "Ana"})
	seedAccount(t, handle, account{id: uuid(2), email: "beto@example.com", role: "admin", active: false, name: "Beto"})
	seedAccount(t, handle, account{id: uuid(3), email: "cliente@example.com", role: "client", active: true, name: "Cliente"})

	cases := []struct {
		name string
		id   string
		want domain.AccountStanding
	}{
		{name: "cuenta interna activa", id: uuid(1), want: domain.AccountStanding{Exists: true, Role: "staff", Enabled: true}},
		{name: "cuenta desactivada", id: uuid(2), want: domain.AccountStanding{Exists: true, Role: "admin", Enabled: false}},
		{name: "rol cliente devuelto literal", id: uuid(3), want: domain.AccountStanding{Exists: true, Role: "client", Enabled: true}},
		{name: "id sin fila", id: uuid(99), want: domain.AccountStanding{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := repo.AccountStanding(ctx, tc.id)
			if err != nil {
				t.Fatalf("AccountStanding() error inesperado: %v", err)
			}
			if got != tc.want {
				t.Fatalf("AccountStanding(%s) = %+v, se esperaba %+v", tc.id, got, tc.want)
			}
		})
	}

	if _, err := repo.AccountStanding(ctx, ""); err == nil {
		t.Fatal("AccountStanding(\"\") debía fallar: un id vacío no es un lookup válido")
	}
}

// TestNewAccountsRepoRequiresItsHandle pins the fail-closed construction rule: a nil handle is a
// wiring error, never an adapter that answers an empty team.
func TestNewAccountsRepoRequiresItsHandle(t *testing.T) {
	if _, err := repository.NewAccountsRepo(nil); err == nil {
		t.Fatal("NewAccountsRepo(nil) = nil error, se espera el rechazo fail-closed")
	}
}

// uniqueEmailMessage is the text SQLite's OWN uniqueness failure of the address carries, spelled the
// way the driver spells it today. The trigger below raises it with an unrelated result code.
const uniqueEmailMessage = "UNIQUE constraint failed: accounts.email"

// TestCreateOwnerClassifiesTheConstraintByCodeNotByText pins backlog row
// R1-owner-unique-phrasing-coupling where the coupling was: the classifier keyed on the exact English
// phrase `UNIQUE constraint failed`, so a driver that reformulated it turned a real collision into an
// internal error, and an unrelated failure that merely mentioned the phrase could be reported to the
// operator as one of the three identifier collisions.
//
// The failure here carries that exact phrase and the trigger's own result code (1811): the phrase is
// the ONLY thing a message classifier could listen to, and it must stay an internal error. So this case
// cannot pass by text matching. The complement is the rest of the suite — TestCreateOwnerRefusesASecondOwner,
// TestCreateOwnerReportsATakenIdentifier and the accounts-write cases — where a REAL UNIQUE violation
// still answers its sentinel without any test spelling the driver's wording: those survive any
// reformulation, because the classification reads the code.
func TestCreateOwnerClassifiesTheConstraintByCodeNotByText(t *testing.T) {
	handle := openDB(t)
	repo := newOwnerRepoOf(t, handle)
	if _, err := handle.Exec(fmt.Sprintf(ownerGuardTrigger, uniqueEmailMessage)); err != nil {
		t.Fatalf("crear el disparador que imita el texto de SQLite: %v", err)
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
			t.Fatalf("CreateOwner() = %v; el código del motor no es una violación de unicidad, así que su texto no puede convertirlo en %v", err, sentinel)
		}
	}
	if !strings.Contains(err.Error(), uniqueEmailMessage) {
		t.Fatalf("el error debe volver envuelto y conservar la causa, se leyó: %v", err)
	}
}
