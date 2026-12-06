package usecase

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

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

	// ownerMinPasswordLen is the floor this use case imposes on the ONE credential of the
	// installation. The login only rejects an empty or oversized password (it must not
	// advise an attacker on a field it verifies), so the strength of the Owner's password is
	// decided here or nowhere. 12 characters is length alone — no composition rule, because
	// composition rules push people toward predictable substitutions.
	ownerMinPasswordLen = 12

	// ownerMaxEmailLen is the RFC 5321 maximum for an address, the same bound the login and
	// the gate use, so no legal login identifier is refused and no unbounded value is stored.
	ownerMaxEmailLen = 320
)

var ownerPhoneRE = regexp.MustCompile(ownerPhonePattern)

// ValidateOwnerBootstrap rejects every input the bootstrap cannot store, and it is exported
// because the CLI must run it BEFORE it resolves or opens the database file: an invalid
// invocation must not create a database (the same ordering `setup --timezone` already
// pins). Create calls it too, so the rule exists once.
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

	email := strings.TrimSpace(in.Email)
	switch {
	case email == "":
		return newSemanticError(CodeInvalidOwner,
			"indicá el email del Owner: es el identificador con el que va a entrar al panel.")
	case utf8.RuneCountInString(email) > ownerMaxEmailLen:
		return newSemanticError(CodeInvalidOwner,
			"el email del Owner es demasiado largo.")
	case strings.ContainsAny(email, " \t\r\n"):
		return newSemanticError(CodeInvalidOwner,
			"el email del Owner no puede tener espacios.")
	case strings.Count(email, "@") != 1:
		return newSemanticError(CodeInvalidOwner,
			"el email del Owner no es válido: escribí una dirección con una sola arroba.")
	default:
		parts := strings.SplitN(email, "@", 2)
		if parts[0] == "" || parts[1] == "" {
			return newSemanticError(CodeInvalidOwner,
				"el email del Owner no es válido: faltan la parte anterior o la posterior a la arroba.")
		}
	}

	switch {
	case in.Password == "":
		return newSemanticError(CodeInvalidOwner,
			"la contraseña del Owner no puede estar vacía.")
	case len(in.Password) > auth.MaxPasswordLen:
		return newSemanticError(CodeInvalidOwner,
			fmt.Sprintf("la contraseña del Owner no puede superar %d caracteres.", auth.MaxPasswordLen))
	case utf8.RuneCountInString(in.Password) < ownerMinPasswordLen:
		return newSemanticError(CodeInvalidOwner,
			fmt.Sprintf("la contraseña del Owner necesita al menos %d caracteres: es la única credencial de la instalación.", ownerMinPasswordLen))
	}

	return nil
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
