package usecase

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// OwnerBootstrap is RF18's use case: it mints the single account the product creates from
// the command line, hashes the chosen password and hands the row to the store.
//
// There is no caller and no role to check: the bootstrap runs before any session exists,
// which is exactly why the compensating control is the single-owner invariant the schema
// enforces, not a permission.
type OwnerBootstrap struct {
	store domain.OwnerBootstrapStore
}

// NewOwnerBootstrap wires the use case. A nil store is a fail-closed configuration error,
// like every other use case of this package.
func NewOwnerBootstrap(store domain.OwnerBootstrapStore) (*OwnerBootstrap, error) {
	if store == nil {
		return nil, errors.New("bootstrap del owner: se requiere el almacén de cuentas")
	}
	return &OwnerBootstrap{store: store}, nil
}

// OwnerBootstrapInput is what the operator supplies at the terminal. The password travels
// as plaintext only this far: the use case hashes it, and nothing below this layer ever
// sees the original.
type OwnerBootstrapInput struct {
	Phone       string
	Email       string
	DisplayName string
	Password    string
}

// OwnerCreated is the account that now exists, without any credential material.
type OwnerCreated struct {
	ID          string
	Phone       string
	Email       string
	DisplayName string
}

const (
	// ownerPhonePattern is the shape a channel can actually send. The resolver compares
	// `accounts.phone` BYTE-EXACT (RF19, §3.8), so a value with separators or letters would
	// be an Owner no WhatsApp or Telegram message can ever reach: better to reject it at the
	// terminal, where the operator is looking, than to store an account that silently never
	// resolves. 8 digits is the shortest national number in common use and 15 is the E.164
	// ceiling, so no real number is refused.
	ownerPhonePattern = `^\+?[0-9]{8,15}$`
)

var ownerPhoneRE = regexp.MustCompile(ownerPhonePattern)

// ValidateOwnerBootstrap rejects every input the bootstrap cannot store, and it is exported
// because the CLI must run it BEFORE it resolves or opens the database file: an invalid
// invocation must not create a database (the same ordering `setup --timezone` already
// pins). Create calls it too, so the rule exists once.
//
// The email and the password rules are the SHARED ones of account_rules.go, which the panel's staff
// creation also applies: one hasher, one floor, one address shape, and the subject parameter is what
// lets each caller phrase its own case without a second copy of the rule.
func ValidateOwnerBootstrap(in OwnerBootstrapInput) error {
	phone := strings.TrimSpace(in.Phone)
	switch {
	case phone == "":
		return newSemanticError(CodeInvalidOwner,
			"indicá el teléfono del Owner, el que usará en los canales del negocio.")
	case !ownerPhoneRE.MatchString(phone):
		return newSemanticError(CodeInvalidOwner,
			"el teléfono del Owner debe ser solo dígitos, con un '+' opcional adelante y entre 8 y 15 dígitos: es la identidad con la que los canales lo resuelven, y se guarda tal cual.")
	}

	if err := validateAccountEmail(in.Email, "del Owner", CodeInvalidOwner); err != nil {
		return err
	}
	// The Owner's password is the ONE credential of the installation, so the shared floor is
	// justified in its own sentence here and nowhere else.
	return validateAccountPassword(in.Password, "del Owner",
		"es la única credencial de la instalación", CodeInvalidOwner)
}

// Create validates the input, hashes the password and writes the account.
//
// A rejected invitation never reaches the store, so no partial write is possible: the
// adapter inserts one row or nothing.
func (b *OwnerBootstrap) Create(ctx context.Context, in OwnerBootstrapInput) (OwnerCreated, error) {
	if err := ValidateOwnerBootstrap(in); err != nil {
		return OwnerCreated{}, err
	}

	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		return OwnerCreated{}, fmt.Errorf("bootstrap del owner: hashear la contraseña: %w", err)
	}
	id, err := newUUID()
	if err != nil {
		return OwnerCreated{}, err
	}

	owner := domain.OwnerRegistration{
		ID:           id,
		Phone:        strings.TrimSpace(in.Phone),
		Email:        strings.TrimSpace(in.Email),
		DisplayName:  strings.TrimSpace(in.DisplayName),
		PasswordHash: hash,
	}

	if err := b.store.CreateOwner(ctx, owner); err != nil {
		switch {
		case errors.Is(err, domain.ErrOwnerAlreadyExists):
			return OwnerCreated{}, newSemanticError(CodeOwnerAlreadyExists,
				"ya existe una cuenta Owner: el bootstrap del producto crea solo la primera. No se escribió nada.")
		case errors.Is(err, domain.ErrIdentifierInAccountEmail):
			return OwnerCreated{}, newSemanticError(CodeInvalidOwner,
				"ese email ya pertenece a otra cuenta del negocio. No se escribió nada.")
		case errors.Is(err, domain.ErrIdentifierInAccountPhone):
			return OwnerCreated{}, newSemanticError(CodeInvalidOwner,
				"ese teléfono ya pertenece a otra cuenta del negocio. No se escribió nada.")
		}
		return OwnerCreated{}, fmt.Errorf("bootstrap del owner: crear la cuenta: %w", err)
	}

	return OwnerCreated{
		ID:          owner.ID,
		Phone:       owner.Phone,
		Email:       owner.Email,
		DisplayName: owner.DisplayName,
	}, nil
}
