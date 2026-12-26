package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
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

// fakeInternalAccountsWrite is the domain.InternalAccountWriteStore double: it records what it was
// asked to write, so "nothing was written" is an observable fact (writes == 0) and the registration
// the use case built can be read verbatim — including that the credential arrives HASHED.
type fakeInternalAccountsWrite struct {
	registrations []domain.InternalAccountRegistration
	updates       []domain.InternalAccountUpdate
	err           error
}

func (f *fakeInternalAccountsWrite) CreateInternalAccount(_ context.Context, account domain.InternalAccountRegistration) error {
	f.registrations = append(f.registrations, account)
	return f.err
}

func (f *fakeInternalAccountsWrite) UpdateInternalAccount(_ context.Context, update domain.InternalAccountUpdate) error {
	f.updates = append(f.updates, update)
	return f.err
}

// accountsFixture is the team of the suite: an Owner, a bookable staff member with an explicit zero
// buffer and a deactivated admin with the schema's NULL buffer.
func accountsFixture(t *testing.T) (*usecase.AccountsAdmin, *fakeInternalAccounts, *fakeInternalAccountsWrite) {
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

	writer := &fakeInternalAccountsWrite{}
	admin, err := usecase.NewAccountsAdmin(store, writer, &fakeProfiles{})
	if err != nil {
		t.Fatalf("NewAccountsAdmin() error inesperado: %v", err)
	}
	return admin, store, writer
}

// accountsFixtureWithProfiles is the same team with a scripted BookingProfileStore: the class
// durations the buffer guard is measured against.
func accountsFixtureWithProfiles(t *testing.T, profiles *fakeProfiles) (*usecase.AccountsAdmin, *fakeInternalAccountsWrite) {
	t.Helper()
	writer := &fakeInternalAccountsWrite{}
	admin, err := usecase.NewAccountsAdmin(&fakeInternalAccounts{}, writer, profiles)
	if err != nil {
		t.Fatalf("NewAccountsAdmin() error inesperado: %v", err)
	}
	return admin, writer
}

// TestAccountsAdminListsTheTeam pins the read RF16's settings screen shows: the Owner and the Admin
// see every internal account with its role, its active flag, its bookable flag and its buffer, in
// the read's own order, and the deactivated account is NOT hidden — it is a configuration fact the
// person configuring the team needs to see.
func TestAccountsAdminListsTheTeam(t *testing.T) {
	for _, caller := range []auth.Caller{adminOwner(), adminAdmin()} {
		t.Run(string(caller.Role), func(t *testing.T) {
			admin, store, _ := accountsFixture(t)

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
			admin, store, _ := accountsFixture(t)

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
	if _, err := usecase.NewAccountsAdmin(nil, &fakeInternalAccountsWrite{}, &fakeProfiles{}); err == nil {
		t.Fatal("NewAccountsAdmin(nil, escritura, perfiles) = nil error, se espera el rechazo fail-closed")
	}
	if _, err := usecase.NewAccountsAdmin(&fakeInternalAccounts{}, nil, &fakeProfiles{}); err == nil {
		t.Fatal("NewAccountsAdmin(lectura, nil, perfiles) = nil error, se espera el rechazo fail-closed")
	}
	if _, err := usecase.NewAccountsAdmin(&fakeInternalAccounts{}, &fakeInternalAccountsWrite{}, nil); err == nil {
		t.Fatal("NewAccountsAdmin(lectura, escritura, nil) = nil error, se espera el rechazo fail-closed")
	}
}

// TestAccountsAdminBufferIsCheckedAgainstTheShortestConfiguredClass pins the fix of backlog row
// buffer-min-checked-against-a-stricter-bound: the buffer's ceiling is the one a day can hold with
// the SHORTEST configured appointment class (the same measure ScheduleAdmin uses), not the
// conservative 719 an empty profile assumes. With a 30-minute class the ceiling is 705: 705 is
// accepted and written and 719 is rejected with nothing written.
func TestAccountsAdminBufferIsCheckedAgainstTheShortestConfiguredClass(t *testing.T) {
	profiles := func(minutes map[domain.BookingKind]int) *fakeProfiles {
		return &fakeProfiles{minutes: minutes}
	}

	t.Run("acepta el tope real de la clase más corta", func(t *testing.T) {
		// Con clases de 60, 30 y 90 minutos la más corta es 30: (1440-30)/2 = 705.
		admin, writer := accountsFixtureWithProfiles(t, profiles(map[domain.BookingKind]int{
			domain.KindService:  60,
			domain.KindOnsite:   30,
			domain.KindDelivery: 90,
		}))
		buffer := 705
		input := staffCreateInput()
		input.IsBookable = true
		input.BufferMinutes = &buffer

		_, err := admin.Create(context.Background(), adminOwner(), input)
		if err != nil {
			t.Fatalf("Create(buffer=705 con clase de 30) = %v, se esperaba aceptado", err)
		}
		if len(writer.registrations) != 1 {
			t.Fatalf("escrituras = %d, se esperaba una", len(writer.registrations))
		}

		update := dto.InternalAccountUpdateInput{
			ID:            adminOwnerID,
			Role:          string(auth.RoleAdmin),
			IsActive:      true,
			IsBookable:    true,
			BufferMinutes: &buffer,
		}
		if err := admin.Update(context.Background(), adminOwner(), update); err != nil {
			t.Fatalf("Update(buffer=705 con clase de 30) = %v, se esperaba aceptado", err)
		}
		if len(writer.updates) != 1 {
			t.Fatalf("ediciones = %d, se esperaba una", len(writer.updates))
		}
	})

	t.Run("rechaza un buffer que la clase más corta no deja entrar", func(t *testing.T) {
		admin, writer := accountsFixtureWithProfiles(t, profiles(map[domain.BookingKind]int{
			domain.KindService: 30,
		}))
		buffer := 719
		input := staffCreateInput()
		input.IsBookable = true
		input.BufferMinutes = &buffer

		_, err := admin.Create(context.Background(), adminOwner(), input)
		assertSemantic(t, err, domain.CodeInvalidBufferMin,
			"el buffer entre reservas (719 minutos) no deja lugar a un turno de 30 minutos en un día completo (1440 minutos): el máximo es 705 minutos.")
		if len(writer.registrations) != 0 {
			t.Fatalf("escrituras = %d, una entrada rechazada no escribe nada", len(writer.registrations))
		}

		update := dto.InternalAccountUpdateInput{
			ID:            adminOwnerID,
			Role:          string(auth.RoleAdmin),
			IsActive:      true,
			IsBookable:    true,
			BufferMinutes: &buffer,
		}
		err = admin.Update(context.Background(), adminOwner(), update)
		assertSemantic(t, err, domain.CodeInvalidBufferMin,
			"el buffer entre reservas (719 minutos) no deja lugar a un turno de 30 minutos en un día completo (1440 minutos): el máximo es 705 minutos.")
		if len(writer.updates) != 0 {
			t.Fatalf("ediciones = %d, una edición rechazada no escribe nada", len(writer.updates))
		}
	})

	t.Run("sin clases configuradas sigue el tope conservador", func(t *testing.T) {
		admin, writer := accountsFixtureWithProfiles(t, profiles(nil))
		accepted := 719
		input := staffCreateInput()
		input.IsBookable = true
		input.BufferMinutes = &accepted

		if _, err := admin.Create(context.Background(), adminOwner(), input); err != nil {
			t.Fatalf("Create(buffer=719 sin clases) = %v, se esperaba aceptado con el tope conservador", err)
		}
		if len(writer.registrations) != 1 {
			t.Fatalf("escrituras = %d, se esperaba una", len(writer.registrations))
		}

		rejected := 720
		input.BufferMinutes = &rejected
		_, err := admin.Create(context.Background(), adminOwner(), input)
		assertSemantic(t, err, domain.CodeInvalidBufferMin,
			"el buffer entre reservas (720 minutos) no deja lugar a un turno de 1 minutos en un día completo (1440 minutos): el máximo es 719 minutos.")
		if len(writer.registrations) != 1 {
			t.Fatalf("escrituras = %d, el rechazo no debe escribir", len(writer.registrations))
		}
	})

	t.Run("un perfil que no se puede leer no es una sentencia de negocio", func(t *testing.T) {
		cause := errors.New("disco lleno")
		admin, writer := accountsFixtureWithProfiles(t, &fakeProfiles{err: cause})
		buffer := 15
		input := staffCreateInput()
		input.IsBookable = true
		input.BufferMinutes = &buffer

		_, err := admin.Create(context.Background(), adminOwner(), input)
		assertInternal(t, err, cause)
		if len(writer.registrations) != 0 {
			t.Fatalf("escrituras = %d, se esperaba ninguna", len(writer.registrations))
		}
	})
}

// TestAccountsAdminWrapsStoreFailures pins the error boundary: a broken store is NOT semantic, so it
// can never reach the panel or the LLM as a business sentence, and its cause is preserved for the
// logs.
func TestAccountsAdminWrapsStoreFailures(t *testing.T) {
	admin, store, _ := accountsFixture(t)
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

// --- T6 S3b: the two writes of the team surface ---------------------------

const (
	// staffPassword is the credential the suite types. It is a fake secret and it must never leave the
	// input struct: no registration, no record and no error message may carry it.
	staffPassword = "clave-de-prueba-1234"
)

// staffCreateInput is the carrier of a valid creation, so each test overwrites only the field it is
// about — which keeps every rejection attributable to the field the test names.
func staffCreateInput() dto.InternalAccountInput {
	return dto.InternalAccountInput{
		Email:       "carla@example.com",
		DisplayName: "Carla Gómez",
		Password:    staffPassword,
		Role:        string(auth.RoleStaff),
	}
}

// recordCarriesPassword reports whether any field of the record renders the plaintext. It formats
// the WHOLE record instead of enumerating fields: dto.InternalAccountRecord has one field today, and
// a predicate over its rendering cannot miss a field a later slice adds to it.
func recordCarriesPassword(record dto.InternalAccountRecord) bool {
	return strings.Contains(fmt.Sprintf("%+v", record), staffPassword)
}

// TestAccountsAdminCreatesAnAccountWithTheSharedCredentialRules pins the creation the panel needs: the
// password reaches the store HASHED with the Owner bootstrap's own parameters (one hasher, one cost),
// the plaintext does not leave the input, and the answer is the stored record without a credential.
func TestAccountsAdminCreatesAnAccountWithTheSharedCredentialRules(t *testing.T) {
	admin, _, writer := accountsFixture(t)

	buffer := 15
	input := staffCreateInput()
	input.Role = string(auth.RoleAdmin)
	input.IsBookable = true
	input.BufferMinutes = &buffer

	record, err := admin.Create(context.Background(), adminOwner(), input)
	if err != nil {
		t.Fatalf("Create() error inesperado: %v", err)
	}
	if len(writer.registrations) != 1 {
		t.Fatalf("escrituras = %d, se espera una", len(writer.registrations))
	}

	stored := writer.registrations[0]
	if stored.PasswordHash == staffPassword || strings.Contains(stored.PasswordHash, staffPassword) {
		t.Fatal("la contraseña llegó al almacén sin hashear")
	}
	// El prefijo es el del argon2id con los parámetros del bootstrap del Owner: memoria 64 MiB, tres
	// pasadas y dos carriles. Un hasher distinto habría cambiado esta cadena.
	if !strings.HasPrefix(stored.PasswordHash, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("hash = %q, se esperaban los parámetros del bootstrap del Owner", stored.PasswordHash)
	}
	if err := auth.VerifyPassword(stored.PasswordHash, staffPassword); err != nil {
		t.Fatalf("el hash no verifica la contraseña tipeada: %v", err)
	}
	if stored.Email != "carla@example.com" || stored.DisplayName != "Carla Gómez" || stored.Role != "admin" {
		t.Fatalf("registration = %+v, se esperaban los valores de la entrada", stored)
	}
	if !stored.IsBookable || stored.BufferMinutes == nil || *stored.BufferMinutes != 15 {
		t.Fatalf("registration = %+v, se esperaban los dos hechos de RF10", stored)
	}
	if len(stored.ID) != 36 {
		t.Fatalf("id = %q, se esperaba un UUID interno", stored.ID)
	}

	// El registro que se devuelve no lleva la contraseña en ninguna forma.
	//
	// La comprobación se hace con DOS registros: el real y uno de control que sí lleva la contraseña en
	// un campo. El control prueba que el predicado PUEDE fallar —la versión vacua de este chequeo
	// comparaba el registro consigo mismo y nunca podía fallar (advisory R3-001 de la review de
	// S3b)— y la aserción real es la misma condición sobre el registro devuelto.
	carrier := record
	carrier.Account.Email = staffPassword
	if !recordCarriesPassword(carrier) {
		t.Fatalf("el control no detectó una contraseña escrita en el registro: la aserción de abajo sería vacua")
	}
	if recordCarriesPassword(record) {
		t.Fatalf("el registro devuelto contiene la contraseña: %+v", record)
	}
	if record.Account.ID != stored.ID || record.Account.Email != stored.Email || !record.Account.IsActive {
		t.Fatalf("record = %+v, se esperaba la cuenta creada y activa", record.Account)
	}
}

// TestAccountsAdminRefusesInvalidAccountFields pins the rules the creation shares with the Owner
// bootstrap, one sentence each, with NOTHING written: a refused form costs no hash and no row.
func TestAccountsAdminRefusesInvalidAccountFields(t *testing.T) {
	negative := -5
	outOfRange := 900

	cases := []struct {
		name    string
		mutate  func(*dto.InternalAccountInput)
		code    usecase.ErrorCode
		message string
	}{
		{
			name:    "email vacío",
			mutate:  func(in *dto.InternalAccountInput) { in.Email = "  " },
			code:    usecase.CodeInvalidInternalAccount,
			message: "indicá el email de la cuenta: es el identificador con el que va a entrar al panel.",
		},
		{
			name:    "email con dos arrobas",
			mutate:  func(in *dto.InternalAccountInput) { in.Email = "carla@@example.com" },
			code:    usecase.CodeInvalidInternalAccount,
			message: "el email de la cuenta no es válido: escribí una dirección con una sola arroba.",
		},
		{
			name:    "nombre en blanco",
			mutate:  func(in *dto.InternalAccountInput) { in.DisplayName = "   " },
			code:    usecase.CodeInvalidInternalAccount,
			message: "indicá el nombre de la cuenta: es lo que el equipo lee en el panel.",
		},
		{
			name:    "contraseña vacía",
			mutate:  func(in *dto.InternalAccountInput) { in.Password = "" },
			code:    usecase.CodeInvalidInternalAccount,
			message: "la contraseña de la cuenta no puede estar vacía.",
		},
		{
			name:    "contraseña demasiado corta",
			mutate:  func(in *dto.InternalAccountInput) { in.Password = "corta" },
			code:    usecase.CodeInvalidInternalAccount,
			message: "la contraseña de la cuenta necesita al menos 12 caracteres.",
		},
		{
			// Doce espacios satisfacen el piso de longitud y no son un secreto: el piso cuenta
			// CARACTERES, así que la regla de sólo espacios es propia y no un caso más del largo
			// (advisory R1-password-whitespace-policy de la review de S3b).
			name:    "contraseña de solo espacios",
			mutate:  func(in *dto.InternalAccountInput) { in.Password = "            " },
			code:    usecase.CodeInvalidInternalAccount,
			message: "la contraseña de la cuenta no puede ser solo espacios.",
		},
		{
			name:    "rol de cliente",
			mutate:  func(in *dto.InternalAccountInput) { in.Role = string(auth.RoleClient) },
			code:    usecase.CodeInvalidInternalAccount,
			message: "el rol de la cuenta tiene que ser Owner, Admin o Staff: un cliente no es parte del equipo del negocio.",
		},
		{
			name:    "rol inventado",
			mutate:  func(in *dto.InternalAccountInput) { in.Role = "superusuario" },
			code:    usecase.CodeInvalidInternalAccount,
			message: "el rol de la cuenta tiene que ser Owner, Admin o Staff: un cliente no es parte del equipo del negocio.",
		},
		{
			name:    "buffer negativo",
			mutate:  func(in *dto.InternalAccountInput) { in.BufferMinutes = &negative },
			code:    domain.CodeInvalidBufferMin,
			message: "el buffer entre reservas (-5 minutos) debe estar entre 0 y 1440.",
		},
		{
			name:    "buffer fuera de un día",
			mutate:  func(in *dto.InternalAccountInput) { in.BufferMinutes = &outOfRange },
			code:    domain.CodeInvalidBufferMin,
			message: "el buffer entre reservas (900 minutos) no deja lugar a un turno de 1 minutos en un día completo (1440 minutos): el máximo es 719 minutos.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			admin, _, writer := accountsFixture(t)
			input := staffCreateInput()
			tc.mutate(&input)

			_, err := admin.Create(context.Background(), adminOwner(), input)
			assertSemantic(t, err, tc.code, tc.message)
			if len(writer.registrations) != 0 {
				t.Fatalf("escrituras = %d, una entrada rechazada no escribe nada", len(writer.registrations))
			}
		})
	}
}

// TestAccountsAdminPhrasesTheCreationCollisions pins the two collisions a person can cause, in Spanish
// and as the use case's sentences: a second owner (RF18's invariant, decided by the schema's partial
// UNIQUE index) and an address another account already holds. Neither is a raw constraint message.
func TestAccountsAdminPhrasesTheCreationCollisions(t *testing.T) {
	cases := []struct {
		name    string
		store   error
		code    usecase.ErrorCode
		message string
	}{
		{
			name:    "segundo owner",
			store:   domain.ErrOwnerAlreadyExists,
			code:    usecase.CodeOwnerAlreadyExists,
			message: "el negocio ya tiene su cuenta Owner y es una sola: no se puede crear otra desde el panel. no se escribió nada.",
		},
		{
			name:    "email de otra cuenta",
			store:   domain.ErrIdentifierInAccountEmail,
			code:    usecase.CodeInvalidInternalAccount,
			message: "ese email ya pertenece a otra cuenta del negocio. no se escribió nada.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			admin, _, writer := accountsFixture(t)
			writer.err = tc.store

			_, err := admin.Create(context.Background(), adminOwner(), staffCreateInput())
			assertSemantic(t, err, tc.code, tc.message)
		})
	}

	t.Run("un fallo del almacén no es una sentencia", func(t *testing.T) {
		admin, _, writer := accountsFixture(t)
		cause := errors.New("disco lleno")
		writer.err = cause

		_, err := admin.Create(context.Background(), adminOwner(), staffCreateInput())
		assertInternal(t, err, cause)
	})
}

// TestAccountsAdminUpdatesAnAccount pins the edit: the carrier reaches the store with the four
// configurable facts, and the use case answers nothing on success (the panel redirects, and a write that
// invents a sentence would be a second owner of the answer).
func TestAccountsAdminUpdatesAnAccount(t *testing.T) {
	admin, _, writer := accountsFixture(t)
	buffer := 30

	err := admin.Update(context.Background(), adminAdmin(), dto.InternalAccountUpdateInput{
		ID:            staffAccount,
		Role:          string(auth.RoleAdmin),
		IsActive:      false,
		IsBookable:    true,
		BufferMinutes: &buffer,
	})
	if err != nil {
		t.Fatalf("Update() error inesperado: %v", err)
	}
	if len(writer.updates) != 1 {
		t.Fatalf("ediciones = %d, se espera una", len(writer.updates))
	}
	stored := writer.updates[0]
	if stored.ID != staffAccount || stored.Role != "admin" || stored.IsActive || !stored.IsBookable {
		t.Fatalf("update = %+v, se esperaban los valores de la entrada", stored)
	}
	if stored.BufferMinutes == nil || *stored.BufferMinutes != 30 {
		t.Fatalf("buffer = %v, se esperaban 30 minutos", stored.BufferMinutes)
	}
}

// TestAccountsAdminPhrasesTheUpdateRefusals pins the three refusals of an edit. The last-owner rule is
// the ADAPTER's (the guarded statement), and what this layer owns is its sentence: the business cannot be
// left without an owner, and the person reads why.
func TestAccountsAdminPhrasesTheUpdateRefusals(t *testing.T) {
	cases := []struct {
		name    string
		store   error
		code    usecase.ErrorCode
		message string
	}{
		{
			name:    "se queda sin owner",
			store:   domain.ErrLastOwnerProtected,
			code:    usecase.CodeLastOwnerProtected,
			message: "el negocio tiene una sola cuenta Owner y no puede quedar sin dueño: no se puede desactivar ni cambiarle el rol. no se escribió nada.",
		},
		{
			name:    "la cuenta no existe",
			store:   domain.ErrInternalAccountNotFound,
			code:    usecase.CodeAccountNotFound,
			message: "no encontramos esa cuenta en el equipo: puede que ya no exista. volvé a cargar la lista. no se escribió nada.",
		},
		{
			name:    "un segundo owner",
			store:   domain.ErrOwnerAlreadyExists,
			code:    usecase.CodeOwnerAlreadyExists,
			message: "el negocio ya tiene su cuenta Owner y es una sola: otra cuenta no puede tomar ese rol. no se escribió nada.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			admin, _, writer := accountsFixture(t)
			writer.err = tc.store

			err := admin.Update(context.Background(), adminOwner(), dto.InternalAccountUpdateInput{
				ID:         adminOwnerID,
				Role:       string(auth.RoleStaff),
				IsBookable: false,
			})
			assertSemantic(t, err, tc.code, tc.message)
		})
	}

	t.Run("un fallo del almacén no es una sentencia", func(t *testing.T) {
		admin, _, writer := accountsFixture(t)
		cause := errors.New("disco lleno")
		writer.err = cause

		err := admin.Update(context.Background(), adminOwner(), dto.InternalAccountUpdateInput{
			ID:   staffAccount,
			Role: string(auth.RoleStaff),
		})
		assertInternal(t, err, cause)
	})
}

// TestAccountsAdminRefusesAnEmptyUpdateID pins the one field the form cannot invent: a submission that
// names no account is refused before the store, because "the row you meant" is not a guess.
func TestAccountsAdminRefusesAnEmptyUpdateID(t *testing.T) {
	admin, _, writer := accountsFixture(t)

	err := admin.Update(context.Background(), adminOwner(), dto.InternalAccountUpdateInput{
		ID:   "   ",
		Role: string(auth.RoleStaff),
	})
	assertSemantic(t, err, usecase.CodeInvalidInternalAccount,
		"no sabemos qué cuenta querés editar: elegí una fila de la lista y volvé a enviarla.")
	if len(writer.updates) != 0 {
		t.Fatalf("ediciones = %d, se esperaba ninguna", len(writer.updates))
	}
}

// TestAccountsAdminRefusesWritersBelowOwnerAndAdmin pins the write half of the team rule: a staff member,
// a client and an unrecognized role are refused with the use case's own sentence, and NOTHING is written
// — the credential is never hashed for a caller who may not mint one.
func TestAccountsAdminRefusesWritersBelowOwnerAndAdmin(t *testing.T) {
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
			admin, _, writer := accountsFixture(t)

			_, err := admin.Create(context.Background(), tc.caller, staffCreateInput())
			assertSemantic(t, err, usecase.CodeRoleNotAllowed,
				"solo el Owner y el Admin pueden administrar las cuentas del equipo.")

			err = admin.Update(context.Background(), tc.caller, dto.InternalAccountUpdateInput{
				ID:   staffAccount,
				Role: string(auth.RoleStaff),
			})
			assertSemantic(t, err, usecase.CodeRoleNotAllowed,
				"solo el Owner y el Admin pueden administrar las cuentas del equipo.")

			if len(writer.registrations) != 0 || len(writer.updates) != 0 {
				t.Fatalf("escrituras = %d altas y %d ediciones, se esperaba ninguna",
					len(writer.registrations), len(writer.updates))
			}
		})
	}
}
