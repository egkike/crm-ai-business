package usecase_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file pins RF18's bootstrap use case: the shape rules that must reject before
// anything is written, the argon2id hash it mints, and the phrasing of the store's
// refusals. The row itself is the adapter's business (internal/repository/owner_test.go)
// and the invariant it rests on is the schema's (internal/db/schema_owner_test.go).

// ownerUUIDShape is the generator's contract: RFC 4122 version 4, because the schema's
// seeds and every other entity of this product share that shape.
var ownerUUIDShape = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

const (
	bootstrapPhone    = "+5491155500001"
	bootstrapEmail    = "dueno@example.com"
	bootstrapPassword = "una-clave-larga-2026"
)

// ownerStoreStub records what the use case asked to write, so a rejected call can be
// proven to have written nothing at all.
type ownerStoreStub struct {
	calls int
	last  domain.OwnerRegistration
	err   error
}

func (s *ownerStoreStub) CreateOwner(_ context.Context, owner domain.OwnerRegistration) error {
	s.calls++
	s.last = owner
	return s.err
}

// validBootstrap is the input every case starts from, so each one varies exactly the field
// it is about.
func validBootstrap() usecase.OwnerBootstrapInput {
	return usecase.OwnerBootstrapInput{
		Phone:       bootstrapPhone,
		Email:       bootstrapEmail,
		DisplayName: "Kike",
		Password:    bootstrapPassword,
	}
}

// semanticCodeOf returns the code of a semantic failure, or "" when err is not one.
func semanticCodeOf(t *testing.T, err error) usecase.ErrorCode {
	t.Helper()
	var semantic *usecase.SemanticError
	if !errors.As(err, &semantic) {
		return ""
	}
	return semantic.Code()
}

func TestNewOwnerBootstrapRejectsNilStore(t *testing.T) {
	if _, err := usecase.NewOwnerBootstrap(nil); err == nil {
		t.Fatal("NewOwnerBootstrap(nil) = nil error; se esperaba el rechazo")
	}
}

// TestOwnerBootstrapCreatesTheOwner pins the happy path: the hash the adapter receives
// verifies with the password the operator typed, the id is a v4 UUID, and nothing but the
// hash form of the password crosses the port.
func TestOwnerBootstrapCreatesTheOwner(t *testing.T) {
	store := &ownerStoreStub{}
	bootstrap, err := usecase.NewOwnerBootstrap(store)
	if err != nil {
		t.Fatalf("NewOwnerBootstrap() error inesperado: %v", err)
	}

	created, err := bootstrap.Create(context.Background(), validBootstrap())
	if err != nil {
		t.Fatalf("Create() error inesperado: %v", err)
	}

	if store.calls != 1 {
		t.Fatalf("llamadas al almacén = %d, se esperaba 1", store.calls)
	}
	if !ownerUUIDShape.MatchString(created.ID) {
		t.Errorf("ID = %q, se esperaba un UUID v4", created.ID)
	}
	if created.Phone != bootstrapPhone {
		t.Errorf("Phone = %q, se esperaba %q", created.Phone, bootstrapPhone)
	}
	if created.Email != bootstrapEmail {
		t.Errorf("Email = %q, se esperaba %q", created.Email, bootstrapEmail)
	}
	if created.DisplayName != "Kike" {
		t.Errorf("DisplayName = %q, se esperaba Kike", created.DisplayName)
	}

	if store.last.ID != created.ID {
		t.Errorf("id escrito = %q, se esperaba el devuelto %q", store.last.ID, created.ID)
	}
	if store.last.PasswordHash == bootstrapPassword || store.last.PasswordHash == "" {
		t.Fatalf("PasswordHash = %q: la contraseña en claro no puede cruzar el puerto", store.last.PasswordHash)
	}
	if err := auth.VerifyPassword(store.last.PasswordHash, bootstrapPassword); err != nil {
		t.Errorf("el hash escrito no verifica la contraseña elegida: %v", err)
	}
}

// TestOwnerBootstrapRejectsInvalidInput pins the shape rules, and that a rejection never
// reaches the store: the CLI opens the database after validating, so anything that fails
// here cannot have created a file or a row.
func TestOwnerBootstrapRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*usecase.OwnerBootstrapInput)
	}{
		{"teléfono vacío", func(in *usecase.OwnerBootstrapInput) { in.Phone = "   " }},
		{"teléfono con separadores", func(in *usecase.OwnerBootstrapInput) { in.Phone = "+54 9 11 5550 0001" }},
		{"teléfono con letras", func(in *usecase.OwnerBootstrapInput) { in.Phone = "+54911555000AB" }},
		{"teléfono demasiado corto", func(in *usecase.OwnerBootstrapInput) { in.Phone = "1234" }},
		{"teléfono demasiado largo", func(in *usecase.OwnerBootstrapInput) { in.Phone = "+1234567890123456" }},
		{"email vacío", func(in *usecase.OwnerBootstrapInput) { in.Email = "" }},
		{"email sin arroba", func(in *usecase.OwnerBootstrapInput) { in.Email = "dueno.example.com" }},
		{"email sin dominio", func(in *usecase.OwnerBootstrapInput) { in.Email = "dueno@" }},
		{"email sin parte local", func(in *usecase.OwnerBootstrapInput) { in.Email = "@example.com" }},
		{"email con espacios", func(in *usecase.OwnerBootstrapInput) { in.Email = "dueno @example.com" }},
		{"email con dos arrobas", func(in *usecase.OwnerBootstrapInput) { in.Email = "dueno@@example.com" }},
		{"email demasiado largo", func(in *usecase.OwnerBootstrapInput) {
			in.Email = strings.Repeat("a", 320) + "@example.com"
		}},
		{"contraseña vacía", func(in *usecase.OwnerBootstrapInput) { in.Password = "" }},
		{"contraseña demasiado corta", func(in *usecase.OwnerBootstrapInput) { in.Password = "corta" }},
		{"contraseña demasiado larga", func(in *usecase.OwnerBootstrapInput) {
			in.Password = strings.Repeat("x", auth.MaxPasswordLen+1)
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := validBootstrap()
			tc.mutate(&input)

			if err := usecase.ValidateOwnerBootstrap(input); err == nil {
				t.Fatal("ValidateOwnerBootstrap() = nil; se esperaba el rechazo")
			} else if code := semanticCodeOf(t, err); code != usecase.CodeInvalidOwner {
				t.Fatalf("código = %q, se esperaba %q", code, usecase.CodeInvalidOwner)
			}

			store := &ownerStoreStub{}
			bootstrap, err := usecase.NewOwnerBootstrap(store)
			if err != nil {
				t.Fatalf("NewOwnerBootstrap() error inesperado: %v", err)
			}
			if _, err := bootstrap.Create(context.Background(), input); err == nil {
				t.Fatal("Create() = nil; se esperaba el rechazo")
			}
			if store.calls != 0 {
				t.Errorf("llamadas al almacén = %d, se esperaba 0: la validación va antes de escribir", store.calls)
			}
		})
	}
}

// TestOwnerBootstrapRejectsAPaddedPhoneOnlyAfterTrimming pins the one normalization the
// input gets: surrounding spaces are the shell's, not the phone's, and the stored value is
// byte-exact so the channels resolve it.
func TestOwnerBootstrapTrimsTheSubmittedPhone(t *testing.T) {
	store := &ownerStoreStub{}
	bootstrap, err := usecase.NewOwnerBootstrap(store)
	if err != nil {
		t.Fatalf("NewOwnerBootstrap() error inesperado: %v", err)
	}

	input := validBootstrap()
	input.Phone = "  " + bootstrapPhone + "  "
	input.Email = "  " + bootstrapEmail + "  "

	if _, err := bootstrap.Create(context.Background(), input); err != nil {
		t.Fatalf("Create() error inesperado: %v", err)
	}
	if store.last.Phone != bootstrapPhone {
		t.Errorf("Phone escrito = %q, se esperaba %q", store.last.Phone, bootstrapPhone)
	}
	if store.last.Email != bootstrapEmail {
		t.Errorf("Email escrito = %q, se esperaba %q", store.last.Email, bootstrapEmail)
	}
}

// TestOwnerBootstrapPhrasesStoreRefusals pins that every refusal a person can cause is a
// semantic error with an operator's sentence, not a raw constraint message — and that an
// infrastructure failure stays an internal error (the sanitization boundary).
func TestOwnerBootstrapPhrasesStoreRefusals(t *testing.T) {
	cases := []struct {
		name     string
		storeErr error
		wantCode usecase.ErrorCode
		wantText string
	}{
		{
			name:     "ya existe un owner",
			storeErr: domain.ErrOwnerAlreadyExists,
			wantCode: usecase.CodeOwnerAlreadyExists,
			wantText: "Owner",
		},
		{
			name:     "email tomado",
			storeErr: domain.ErrIdentifierInAccountEmail,
			wantCode: usecase.CodeInvalidOwner,
			wantText: "email",
		},
		{
			name:     "teléfono tomado",
			storeErr: domain.ErrIdentifierInAccountPhone,
			wantCode: usecase.CodeInvalidOwner,
			wantText: "teléfono",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bootstrap, err := usecase.NewOwnerBootstrap(&ownerStoreStub{err: tc.storeErr})
			if err != nil {
				t.Fatalf("NewOwnerBootstrap() error inesperado: %v", err)
			}

			_, err = bootstrap.Create(context.Background(), validBootstrap())
			if err == nil {
				t.Fatal("Create() = nil; se esperaba el rechazo")
			}
			if code := semanticCodeOf(t, err); code != tc.wantCode {
				t.Fatalf("código = %q, se esperaba %q (err = %v)", code, tc.wantCode, err)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("mensaje = %q, se esperaba que nombrara %q", err.Error(), tc.wantText)
			}
		})
	}
}

// TestOwnerBootstrapKeepsInfrastructureFailuresInternal pins the sanitization boundary: a
// store that could not answer is not the operator's fault and never becomes a semantic
// error, so its text cannot reach the person at the terminal.
func TestOwnerBootstrapKeepsInfrastructureFailuresInternal(t *testing.T) {
	broken := errors.New("base de datos no disponible")
	bootstrap, err := usecase.NewOwnerBootstrap(&ownerStoreStub{err: broken})
	if err != nil {
		t.Fatalf("NewOwnerBootstrap() error inesperado: %v", err)
	}

	_, err = bootstrap.Create(context.Background(), validBootstrap())
	if err == nil {
		t.Fatal("Create() = nil; se esperaba el error")
	}
	if code := semanticCodeOf(t, err); code != "" {
		t.Fatalf("código = %q, se esperaba un error interno (no semántico)", code)
	}
	if !errors.Is(err, broken) {
		t.Errorf("err = %v, se esperaba que envolviera el fallo del almacén", err)
	}
}
