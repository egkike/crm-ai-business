package repository_test

import (
	"context"
	"testing"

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

// TestNewAccountsRepoRequiresItsHandle pins the fail-closed construction rule: a nil handle is a
// wiring error, never an adapter that answers an empty team.
func TestNewAccountsRepoRequiresItsHandle(t *testing.T) {
	if _, err := repository.NewAccountsRepo(nil); err == nil {
		t.Fatal("NewAccountsRepo(nil) = nil error, se espera el rechazo fail-closed")
	}
}
