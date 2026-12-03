package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
)

// This file pins the client's own place (RF10, T7): the anonymous registration
// seam may carry the sender's address and coordinates, and those two facts are
// validated BEFORE the registration runs and stored on the row it resolved.
//
// The rule the tests defend is one sentence: a malformed place creates NOTHING.
// Not a client row, not a rate-limit hit, not a stored address — which is why the
// invalid cases assert the three doubles were never called at all.

// fakeClientAddresses is the ClientAddressStore double: it records the writes and
// replays the place it is configured with.
type fakeClientAddresses struct {
	stored    usecase.ClientAddress
	found     bool
	readErr   error
	saveErr   error
	createErr error

	createdIDs []string

	savedIDs    []string
	savedPlaces []usecase.ClientAddress
	readIDs     []string
}

func (f *fakeClientAddresses) SaveClientAddress(_ context.Context, clientID string, place usecase.ClientAddress) error {
	f.savedIDs = append(f.savedIDs, clientID)
	f.savedPlaces = append(f.savedPlaces, place)
	if f.saveErr != nil {
		return f.saveErr
	}
	f.stored, f.found = place, true
	return nil
}

// CreateClientWithAddress is the capability the wrapper requires at construction: the
// double admits the row and its place in one call, and createErr is what a broken store
// looks like on that path.
func (f *fakeClientAddresses) CreateClientWithAddress(_ context.Context, client dto.NewClient, place usecase.ClientAddress) error {
	f.createdIDs = append(f.createdIDs, client.ID)
	if f.createErr != nil {
		return f.createErr
	}
	f.savedIDs = append(f.savedIDs, client.ID)
	f.savedPlaces = append(f.savedPlaces, place)
	f.stored, f.found = place, true
	return nil
}

func (f *fakeClientAddresses) ClientAddressByID(_ context.Context, clientID string) (usecase.ClientAddress, bool, error) {
	f.readIDs = append(f.readIDs, clientID)
	if f.readErr != nil {
		return usecase.ClientAddress{}, false, f.readErr
	}
	return f.stored, f.found, nil
}

// point builds the address fixture's coordinate.
func point(value float64) *float64 { return &value }

// newAddressUseCase wires the RF3 seam plus the address store over the doubles.
func newAddressUseCase(t *testing.T, clients *fakeClients, accounts *fakeAccounts, limiter usecase.RegistrationLimiter, addresses *fakeClientAddresses) *usecase.RegisterClientWithAddress {
	t.Helper()
	if addresses == nil {
		addresses = &fakeClientAddresses{}
	}
	uc, err := usecase.NewRegisterClientWithAddress(newUseCase(t, clients, accounts, limiter, nil), addresses)
	if err != nil {
		t.Fatalf("NewRegisterClientWithAddress() error inesperado: %v", err)
	}
	return uc
}

// TestNewRegisterClientWithAddressRejectsNilPorts pins the fail-closed wiring: a
// seam that accepts an address it cannot store would be lying to the client, so it
// refuses to exist instead.
func TestNewRegisterClientWithAddressRejectsNilPorts(t *testing.T) {
	clients := &fakeClients{}
	register := newUseCase(t, clients, nil, nil, nil)

	if uc, err := usecase.NewRegisterClientWithAddress(nil, &fakeClientAddresses{}); err == nil || uc != nil {
		t.Fatalf("NewRegisterClientWithAddress(nil register) = (%v, %v), se esperaba rechazo", uc, err)
	}
	if uc, err := usecase.NewRegisterClientWithAddress(register, nil); err == nil || uc != nil {
		t.Fatalf("NewRegisterClientWithAddress(nil addresses) = (%v, %v), se esperaba rechazo", uc, err)
	}
}

// TestNewRegisterClientWithAddressRequiresTheAtomicCapability pins the wiring rule that
// replaced the old compatibility path: a store that cannot admit the row and its place
// together is REFUSED at construction, so the registration can never silently degrade to
// two statements per request — the shape that left a registered client with no stored
// place whenever the second write failed.
func TestNewRegisterClientWithAddressRequiresTheAtomicCapability(t *testing.T) {
	clients := &fakeClients{}
	register := newUseCase(t, clients, nil, nil, nil)

	uc, err := usecase.NewRegisterClientWithAddress(register, readWriteOnlyAddresses{inner: &fakeClientAddresses{}})
	if err == nil || uc != nil {
		t.Fatalf("NewRegisterClientWithAddress(store sin admisión atómica) = (%v, %v), se esperaba rechazo", uc, err)
	}
	if !strings.Contains(err.Error(), "una sola transacción") {
		t.Fatalf("err = %v, se esperaba que nombre la transacción que falta", err)
	}
}

// readWriteOnlyAddresses is a ClientAddressStore that deliberately LACKS the atomic
// admission, which is exactly what the constructor has to refuse.
// It DELEGATES instead of embedding: embedding would promote CreateClientWithAddress
// and the type would silently satisfy the capability, which is the test passing for the
// wrong reason.
type readWriteOnlyAddresses struct {
	inner *fakeClientAddresses
}

func (r readWriteOnlyAddresses) SaveClientAddress(ctx context.Context, clientID string, place usecase.ClientAddress) error {
	return r.inner.SaveClientAddress(ctx, clientID, place)
}

func (r readWriteOnlyAddresses) ClientAddressByID(ctx context.Context, clientID string) (usecase.ClientAddress, bool, error) {
	return r.inner.ClientAddressByID(ctx, clientID)
}

// TestRegisterClientWithAddressRejectsInvalidPlaceBeforeWriting pins the rule: a
// malformed or partial coordinate, or coordinates without an address, rejects the
// WHOLE registration and creates nothing. The assertion is on the stored data (no
// create, no address write) and on the controls (the limiter is not even asked), so
// a rejection cannot leave a trace of a half-attempt behind.
func TestRegisterClientWithAddressRejectsInvalidPlaceBeforeWriting(t *testing.T) {
	cases := map[string]usecase.ClientAddress{
		"coordenadas sin dirección": {Lat: point(-34.6037), Lng: point(-58.3816)},
		"dirección en blanco":       {Address: "   "},
		"latitud sola":              {Address: "Av. Siempreviva 742", Lat: point(-34.6037)},
		"longitud sola":             {Address: "Av. Siempreviva 742", Lng: point(-58.3816)},
		"latitud fuera de rango":    {Address: "Av. Siempreviva 742", Lat: point(91), Lng: point(-58.3816)},
		"longitud fuera de rango":   {Address: "Av. Siempreviva 742", Lat: point(-34.6037), Lng: point(181)},
	}

	for name, invalid := range cases {
		t.Run(name, func(t *testing.T) {
			clients := &fakeClients{}
			limiter := &countingLimiter{allow: true}
			addresses := &fakeClientAddresses{}
			uc := newAddressUseCase(t, clients, nil, limiter, addresses)

			result, err := uc.ExecuteWithAddress(context.Background(),
				dto.RegisterClientCommand{CallerID: "+5491100000002", DisplayName: "Ana"}, invalid)
			if err == nil {
				t.Fatalf("ExecuteWithAddress() = %+v, se esperaba un rechazo semántico", result)
			}

			var semantic *usecase.SemanticError
			if !errors.As(err, &semantic) {
				t.Fatalf("err = %v (%T), se esperaba *usecase.SemanticError", err, err)
			}
			if semantic.Code() != usecase.CodeInvalidClientAddress {
				t.Fatalf("code = %q, se esperaba %q", semantic.Code(), usecase.CodeInvalidClientAddress)
			}
			if semantic.Message() == "" {
				t.Fatal("el rechazo debe traer el mensaje en español que el cliente lee")
			}

			if clients.createCalls != 0 {
				t.Fatalf("CreateClient llamadas = %d, se esperaba 0 (nada se crea)", clients.createCalls)
			}
			if clients.lookupCalls != 0 {
				t.Fatalf("ClientByIdentifier llamadas = %d, se esperaba 0", clients.lookupCalls)
			}
			if limiter.calls != 0 {
				t.Fatalf("rate limit consultado %d veces; el rechazo ocurre antes de la cadena", limiter.calls)
			}
			if len(addresses.savedIDs) != 0 {
				t.Fatalf("SaveClientAddress llamadas = %d, se esperaba 0", len(addresses.savedIDs))
			}
		})
	}
}

// TestRegisterClientWithoutPlaceKeepsTheF1Behaviour pins the compatibility half:
// a call that declares no place is the F1 call exactly — nothing is validated and
// nothing is stored — through BOTH entry points.
func TestRegisterClientWithoutPlaceKeepsTheF1Behaviour(t *testing.T) {
	ctx := context.Background()

	t.Run("Execute no toca la dirección", func(t *testing.T) {
		clients := &fakeClients{}
		addresses := &fakeClientAddresses{}
		uc := newAddressUseCase(t, clients, nil, nil, addresses)

		result, err := uc.Execute(ctx, dto.RegisterClientCommand{CallerID: "+5491100000003", DisplayName: "Ana"})
		if err != nil || !result.Created {
			t.Fatalf("Execute() = (%+v, %v), se esperaba una primera admisión", result, err)
		}
		if len(addresses.savedIDs) != 0 || len(addresses.readIDs) != 0 {
			t.Fatalf("la dirección se tocó sin lugar declarado: writes=%v reads=%v", addresses.savedIDs, addresses.readIDs)
		}
	})

	t.Run("ExecuteWithAddress sin lugar es la misma llamada", func(t *testing.T) {
		clients := &fakeClients{}
		addresses := &fakeClientAddresses{}
		uc := newAddressUseCase(t, clients, nil, nil, addresses)

		result, err := uc.ExecuteWithAddress(ctx, dto.RegisterClientCommand{CallerID: "+5491100000004", DisplayName: "Ana"}, usecase.ClientAddress{})
		if err != nil || !result.Created {
			t.Fatalf("ExecuteWithAddress() = (%+v, %v), se esperaba una primera admisión", result, err)
		}
		if len(addresses.savedIDs) != 0 {
			t.Fatalf("SaveClientAddress llamadas = %d, se esperaba 0", len(addresses.savedIDs))
		}
	})
}

// TestRegisterClientWithAddressStoresOnIdempotentAdmission pins the documented
// semantics of the retry: the client's LATEST statement about where it lives is the
// one the next appointment is pre-filled with, so repeating the registration with a
// new place updates it (created=false, the row is the same one).
func TestRegisterClientWithAddressStoresOnIdempotentAdmission(t *testing.T) {
	const existingID = "33333333-3333-4333-8333-333333333333"
	clients := &fakeClients{existing: dto.ClientRecord{ID: existingID, DisplayName: "Ana"}, found: true}
	addresses := &fakeClientAddresses{}
	uc := newAddressUseCase(t, clients, nil, nil, addresses)

	place := usecase.ClientAddress{Address: "Calle Nueva 456"}
	result, err := uc.ExecuteWithAddress(context.Background(),
		dto.RegisterClientCommand{CallerID: "+5491100000005"}, place)
	if err != nil {
		t.Fatalf("ExecuteWithAddress() error inesperado: %v", err)
	}
	if result.Created {
		t.Fatal("created = true en un registro idempotente")
	}
	if len(addresses.savedIDs) != 1 || addresses.savedIDs[0] != existingID {
		t.Fatalf("dirección guardada sobre %v, se esperaba la fila existente %q", addresses.savedIDs, existingID)
	}
	if clients.createCalls != 0 {
		t.Fatalf("CreateClient llamadas = %d, se esperaba 0 (el registro es idempotente)", clients.createCalls)
	}
}

// TestRegisterClientWithAddressPropagatesTheChainRejection pins that the address is
// written only AFTER the chain succeeded: a rate-limited or colliding registration
// stores no place.
func TestRegisterClientWithAddressPropagatesTheChainRejection(t *testing.T) {
	clients := &fakeClients{}
	addresses := &fakeClientAddresses{}
	uc := newAddressUseCase(t, clients, nil, &countingLimiter{allow: false}, addresses)

	_, err := uc.ExecuteWithAddress(context.Background(),
		dto.RegisterClientCommand{CallerID: "+5491100000006"},
		usecase.ClientAddress{Address: "Av. Siempreviva 742"})
	if !errors.Is(err, usecase.ErrRateLimited) {
		t.Fatalf("err = %v, se esperaba ErrRateLimited de la cadena de RF3", err)
	}
	if len(addresses.savedIDs) != 0 {
		t.Fatalf("SaveClientAddress llamadas = %d, se esperaba 0", len(addresses.savedIDs))
	}
}

// TestRegisterClientWithAddressFailsClosedOnTheAddressWrite pins the last step: a
// store failure is an INTERNAL error (never a semantic one) whose text names no
// storage detail to the client — the sanitization boundary owns what reaches the
// wire.
func TestRegisterClientWithAddressFailsClosedOnTheAddressWrite(t *testing.T) {
	clients := &fakeClients{}
	addresses := &fakeClientAddresses{createErr: errors.New("database is locked")}
	uc := newAddressUseCase(t, clients, nil, nil, addresses)

	_, err := uc.ExecuteWithAddress(context.Background(),
		dto.RegisterClientCommand{CallerID: "+5491100000007"},
		usecase.ClientAddress{Address: "Av. Siempreviva 742"})
	if err == nil {
		t.Fatal("ExecuteWithAddress() debía fallar con el almacenamiento roto")
	}
	var semantic *usecase.SemanticError
	if errors.As(err, &semantic) {
		t.Fatalf("err = %v, un fallo de almacenamiento no es un rechazo de negocio", err)
	}
	if !strings.Contains(err.Error(), "crear el cliente") {
		t.Fatalf("err = %v, se esperaba el contexto del paso que falló", err)
	}
}

// atomicClientAddresses is the ClientAddressStore double that ALSO knows how to admit a
// client row and its place in one write — the capability the adapter gained for
// advisories R4-001/R3-001 of the T7 review (review-4752ce9307f33209). It records the
// admissions so a test can tell the atomic path from the compatibility one.
type atomicClientAddresses struct {
	*fakeClientAddresses
	admitErr error

	admittedIDs    []string
	admittedPlaces []usecase.ClientAddress
}

func newAtomicClientAddresses() *atomicClientAddresses {
	return &atomicClientAddresses{fakeClientAddresses: &fakeClientAddresses{}}
}

// CreateClientWithAddress implements usecase.ClientPlaceRegistrar.
func (f *atomicClientAddresses) CreateClientWithAddress(_ context.Context, client dto.NewClient, place usecase.ClientAddress) error {
	f.admittedIDs = append(f.admittedIDs, client.ID)
	f.admittedPlaces = append(f.admittedPlaces, place)
	if f.admitErr != nil {
		return f.admitErr
	}
	return nil
}

// newAtomicAddressUseCase wires the seam over a store that can admit the row and its
// place together.
func newAtomicAddressUseCase(t *testing.T, clients *fakeClients, limiter usecase.RegistrationLimiter, addresses *atomicClientAddresses) *usecase.RegisterClientWithAddress {
	t.Helper()
	uc, err := usecase.NewRegisterClientWithAddress(newUseCase(t, clients, nil, limiter, nil), addresses)
	if err != nil {
		t.Fatalf("NewRegisterClientWithAddress() error inesperado: %v", err)
	}
	return uc
}

// TestRegisterClientWithAddressAdmitsTheRowAndItsPlaceInOneWrite pins advisories
// R4-001/R3-001 of the T7 review (review-4752ce9307f33209): when the store can admit the
// client and the place together, a registration carrying a place uses that ONE write.
// The row is never created by one statement and the address by another, which is the
// half-registered state a failure between them used to leave behind.
func TestRegisterClientWithAddressAdmitsTheRowAndItsPlaceInOneWrite(t *testing.T) {
	clients := &fakeClients{}
	limiter := &countingLimiter{allow: true}
	addresses := newAtomicClientAddresses()
	uc := newAtomicAddressUseCase(t, clients, limiter, addresses)

	place := usecase.ClientAddress{Address: "Av. Siempreviva 742", Lat: point(-34.6037), Lng: point(-58.3816)}
	result, err := uc.ExecuteWithAddress(context.Background(),
		dto.RegisterClientCommand{CallerID: "+5491100000010", DisplayName: "Ana"}, place)
	if err != nil {
		t.Fatalf("ExecuteWithAddress() error inesperado: %v", err)
	}
	if !result.Created {
		t.Fatal("created = false, se esperaba una primera admisión")
	}

	if len(addresses.admittedIDs) != 1 {
		t.Fatalf("admisiones atómicas = %d, se esperaba 1 (el cliente y su lugar en una sola escritura)", len(addresses.admittedIDs))
	}
	if addresses.admittedIDs[0] != result.ClientID {
		t.Fatalf("admisión sobre %q, se esperaba la fila creada %q", addresses.admittedIDs[0], result.ClientID)
	}
	if admitted := addresses.admittedPlaces[0]; admitted.Address != place.Address ||
		admitted.Lat == nil || admitted.Lng == nil || *admitted.Lat != *place.Lat || *admitted.Lng != *place.Lng {
		t.Fatalf("lugar admitido = %+v, se esperaba %+v", admitted, place)
	}
	if len(addresses.savedIDs) != 0 {
		t.Fatalf("SaveClientAddress llamadas = %d, se esperaba 0: el lugar no es una segunda sentencia", len(addresses.savedIDs))
	}
	if clients.createCalls != 0 {
		t.Fatalf("CreateClient llamadas = %d, se esperaba 0: la admisión atómica reemplaza el insert simple", clients.createCalls)
	}
}

// TestRegisterClientWithAddressKeepsTheIdempotentPathAPlaceOnlyUpdate pins the second
// half of that decision: a registration that resolves to an EXISTING row creates nothing,
// so there is nothing to admit — only the place moves, exactly as before this unit.
func TestRegisterClientWithAddressKeepsTheIdempotentPathAPlaceOnlyUpdate(t *testing.T) {
	const existingID = "44444444-4444-4444-8444-444444444444"
	clients := &fakeClients{existing: dto.ClientRecord{ID: existingID, DisplayName: "Ana"}, found: true}
	addresses := newAtomicClientAddresses()
	uc := newAtomicAddressUseCase(t, clients, nil, addresses)

	result, err := uc.ExecuteWithAddress(context.Background(),
		dto.RegisterClientCommand{CallerID: "+5491100000011"},
		usecase.ClientAddress{Address: "Calle Nueva 456"})
	if err != nil {
		t.Fatalf("ExecuteWithAddress() error inesperado: %v", err)
	}
	if result.Created {
		t.Fatal("created = true en un registro idempotente")
	}
	if len(addresses.admittedIDs) != 0 {
		t.Fatalf("admisiones atómicas = %d, se esperaba 0 (el cliente ya existía)", len(addresses.admittedIDs))
	}
	if len(addresses.savedIDs) != 1 || addresses.savedIDs[0] != existingID {
		t.Fatalf("dirección guardada sobre %v, se esperaba la fila existente %q", addresses.savedIDs, existingID)
	}
}

// TestRegisterClientWithAddressKeepsAnAtomicFailureInternal pins the failure class of the
// new write: a store failure inside the admission is an INTERNAL error (never a semantic
// one, never a second statement retried on its own), nothing else is written, and the
// rate-limit budget of the attempt is spent ONCE — the chain is consulted one time and the
// failed write is not retried, so a caller's retry is what costs the next hit.
func TestRegisterClientWithAddressKeepsAnAtomicFailureInternal(t *testing.T) {
	clients := &fakeClients{}
	limiter := &countingLimiter{allow: true}
	addresses := newAtomicClientAddresses()
	addresses.admitErr = errors.New("database is locked")
	uc := newAtomicAddressUseCase(t, clients, limiter, addresses)

	_, err := uc.ExecuteWithAddress(context.Background(),
		dto.RegisterClientCommand{CallerID: "+5491100000012"},
		usecase.ClientAddress{Address: "Av. Siempreviva 742"})
	if err == nil {
		t.Fatal("ExecuteWithAddress() debía fallar con el almacenamiento roto")
	}
	var semantic *usecase.SemanticError
	if errors.As(err, &semantic) {
		t.Fatalf("err = %v, un fallo de almacenamiento no es un rechazo de negocio", err)
	}
	if len(addresses.savedIDs) != 0 {
		t.Fatalf("SaveClientAddress llamadas = %d, se esperaba 0 (la admisión falló entera)", len(addresses.savedIDs))
	}
	if limiter.calls != 1 {
		t.Fatalf("rate limit consultado %d veces, se esperaba 1 (la cadena corre una vez; el fallo no se reintenta)", limiter.calls)
	}
}

// TestRegisterClientWithAddressKeepsAnIdempotentPlaceFailureInternal pins the failure class of
// the one path that cannot be atomic: an EXISTING client whose place write fails. There is no
// insert to widen, so the row keeps the place it had and the caller reads an INTERNAL error —
// never a semantic rejection and never a success that hides a write which did not happen
// (rider R3-003/R4-001 of review-3bedea9422c35a63).
func TestRegisterClientWithAddressKeepsAnIdempotentPlaceFailureInternal(t *testing.T) {
	const existingID = "55555555-5555-4555-8555-555555555555"
	previous := usecase.ClientAddress{Address: "Calle Vieja 123"}
	clients := &fakeClients{existing: dto.ClientRecord{ID: existingID, DisplayName: "Ana"}, found: true}
	addresses := newAtomicClientAddresses()
	addresses.stored, addresses.found = previous, true
	addresses.saveErr = errors.New("database is locked")
	uc := newAtomicAddressUseCase(t, clients, nil, addresses)

	_, err := uc.ExecuteWithAddress(context.Background(),
		dto.RegisterClientCommand{CallerID: "+5491100000012"},
		usecase.ClientAddress{Address: "Calle Nueva 456"})
	if err == nil {
		t.Fatal("ExecuteWithAddress() debía fallar con el almacenamiento roto")
	}
	var semantic *usecase.SemanticError
	if errors.As(err, &semantic) {
		t.Fatalf("err = %v, un fallo de almacenamiento no es un rechazo de negocio", err)
	}
	if addresses.stored.Address != previous.Address {
		t.Fatalf("lugar tras el fallo = %q, se esperaba el previo %q", addresses.stored.Address, previous.Address)
	}
	if len(addresses.admittedIDs) != 0 {
		t.Fatalf("admisiones atómicas = %d, se esperaba 0 (el cliente ya existía)", len(addresses.admittedIDs))
	}
}
