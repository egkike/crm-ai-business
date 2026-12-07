package usecase_test

import (
	"context"
	"errors"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application half of RF16's staff settings (T6 S3a): the read of the internal
// accounts — role, active flag, bookable flag and buffer — and the only rule it owns, which is who
// may list the team.
//
// The tests go through the use case over a double, so "a refused caller read nothing" is an
// observable fact (reads == 0) instead of an inference, and the store's answers are scripted
// verbatim.

// zeroBuffer is the explicit "no gap needed"; the schema's NULL ("no buffer configured") is the
// nil the fixtures leave in place, and the two must stay distinguishable.
func zeroBuffer() *int { zero := 0; return &zero }

// fakeInternalAccounts is the domain.InternalAccountStore double: the accounts it holds and the
// reads it received.
type fakeInternalAccounts struct {
	accounts []domain.InternalAccount
	err      error
	reads    int
}

func (f *fakeInternalAccounts) ListInternalAccounts(context.Context) ([]domain.InternalAccount, error) {
	f.reads++
	if f.err != nil {
		return nil, f.err
	}
	return append([]domain.InternalAccount(nil), f.accounts...), nil
}

// accountsFixture is the team of the suite: an Owner, a bookable staff member with an explicit zero
// buffer and a deactivated admin with the schema's NULL buffer.
func accountsFixture(t *testing.T) (*usecase.AccountsAdmin, *fakeInternalAccounts) {
	t.Helper()

	store := &fakeInternalAccounts{accounts: []domain.InternalAccount{
		{
			ID:          adminOwnerID,
			DisplayName: "Dueña del negocio",
			Email:       "owner@example.com",
			Role:        string(auth.RoleOwner),
			IsActive:    true,
		},
		{
			ID:            staffAccount,
			DisplayName:   "Ana Pérez",
			Email:         "ana@example.com",
			Role:          string(auth.RoleStaff),
			IsActive:      true,
			IsBookable:    true,
			BufferMinutes: zeroBuffer(),
		},
		{
			ID:          adminAdminID,
			DisplayName: "Beto Ruiz",
			Email:       "beto@example.com",
			Role:        string(auth.RoleAdmin),
			IsActive:    false,
		},
	}}

	admin, err := usecase.NewAccountsAdmin(store)
	if err != nil {
		t.Fatalf("NewAccountsAdmin() error inesperado: %v", err)
	}
	return admin, store
}

// TestAccountsAdminListsTheTeam pins the read RF16's settings screen shows: the Owner and the Admin
// see every internal account with its role, its active flag, its bookable flag and its buffer, in
// the read's own order, and the deactivated account is NOT hidden — it is a configuration fact the
// person configuring the team needs to see.
func TestAccountsAdminListsTheTeam(t *testing.T) {
	for _, caller := range []auth.Caller{adminOwner(), adminAdmin()} {
		t.Run(string(caller.Role), func(t *testing.T) {
			admin, store := accountsFixture(t)

			result, err := admin.List(context.Background(), caller)
			if err != nil {
				t.Fatalf("List() como %s = %v, se esperaba la lista", caller.Role, err)
			}
			if store.reads != 1 {
				t.Fatalf("lecturas del almacén = %d, se espera una", store.reads)
			}
			if len(result.Accounts) != 3 {
				t.Fatalf("cuentas = %d, se esperaban las tres del fixture", len(result.Accounts))
			}
			if got, want := result.Accounts[0].DisplayName, "Dueña del negocio"; got != want {
				t.Fatalf("primera cuenta = %q, se esperaba %q (el orden es del almacén)", got, want)
			}

			ana := result.Accounts[1]
			if !ana.IsBookable || ana.BufferMinutes == nil || *ana.BufferMinutes != 0 {
				t.Fatalf("Ana = %+v, se esperaba agendable con buffer explícito de 0", ana)
			}
			beto := result.Accounts[2]
			if beto.IsActive {
				t.Fatalf("Beto = %+v, se esperaba listado y desactivado", beto)
			}
			if beto.BufferMinutes != nil {
				t.Fatalf("buffer de Beto = %v, se esperaba el NULL del esquema (sin buffer configurado)", *beto.BufferMinutes)
			}
		})
	}
}

// TestAccountsAdminRefusesRolesBelowOwnerAndAdmin pins the one rule this read owns: a staff member
// does not enumerate the team and a client never sees it. The refusal is the use case's own
// sentence, and the store is never touched — a rejected caller reads nothing.
func TestAccountsAdminRefusesRolesBelowOwnerAndAdmin(t *testing.T) {
	cases := []struct {
		name   string
		caller auth.Caller
	}{
		{name: "staff", caller: adminStaffCaller()},
		{name: "cliente", caller: ticketCaller(clientA, auth.RoleClient)},
		{name: "rol desconocido", caller: ticketCaller(staffAccount, auth.Role("fantasma"))},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			admin, store := accountsFixture(t)

			_, err := admin.List(context.Background(), tc.caller)
			assertSemantic(t, err, usecase.CodeRoleNotAllowed,
				"solo el Owner y el Admin pueden ver las cuentas del equipo.")
			if store.reads != 0 {
				t.Fatalf("lecturas del almacén = %d, un rol sin permiso no debe leer nada", store.reads)
			}
		})
	}
}

// TestNewAccountsAdminRequiresItsPort pins the fail-closed construction rule: a nil port is a wiring
// error, never a team read that answers an empty list.
func TestNewAccountsAdminRequiresItsPort(t *testing.T) {
	if _, err := usecase.NewAccountsAdmin(nil); err == nil {
		t.Fatal("NewAccountsAdmin(nil) = nil error, se espera el rechazo fail-closed")
	}
}

// TestAccountsAdminWrapsStoreFailures pins the error boundary: a broken store is NOT semantic, so it
// can never reach the panel or the LLM as a business sentence, and its cause is preserved for the
// logs.
func TestAccountsAdminWrapsStoreFailures(t *testing.T) {
	admin, store := accountsFixture(t)
	cause := errors.New("disco lleno")
	store.err = cause

	_, err := admin.List(context.Background(), adminOwner())
	if err == nil {
		t.Fatal("List() = nil error con el almacén roto")
	}
	var semantic *usecase.SemanticError
	if errors.As(err, &semantic) {
		t.Fatalf("err = %v (*SemanticError), un fallo del almacén no es una sentencia de negocio", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("err = %v, se espera que envuelva la causa", err)
	}
}
