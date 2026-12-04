package usecase

import (
	"context"
	"errors"
	"fmt"

	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// LockoutAdmin is the operator's exit from the login gate (RF13, "no lock-out permanente"): the
// gate never expires a denial, so a sustained lock-out is cleared by an explicit action.
type LockoutAdmin struct {
	attempts domain.LoginAttemptStore
}

// NewLockoutAdmin wires the use case. A nil store is a fail-closed configuration error.
func NewLockoutAdmin(attempts domain.LoginAttemptStore) (*LockoutAdmin, error) {
	if attempts == nil {
		return nil, errors.New("desbloqueo de login: se requiere el almacén de intentos")
	}
	return &LockoutAdmin{attempts: attempts}, nil
}

// LockoutCleared is the identifier as the gate spells it and the state before the delete.
type LockoutCleared struct {
	Identifier string
	Found      bool
	Failures   int
}

// Clear deletes the backoff state of identifier and reports what it deleted. No state is not
// an error, and the identifier never travels in an error: it is PII.
func (l *LockoutAdmin) Clear(ctx context.Context, identifier string) (LockoutCleared, error) {
	key, err := auth.NormalizeLoginIdentifier(identifier)
	if err != nil {
		return LockoutCleared{}, newSemanticError(CodeInvalidIdentifier,
			"el identificador del login no puede estar vacío.")
	}
	attempts, found, err := l.attempts.LoadLoginAttempts(ctx, key)
	if err != nil {
		return LockoutCleared{}, fmt.Errorf("desbloqueo de login: leer el estado guardado: %w", err)
	}
	if err := l.attempts.ClearLoginAttempts(ctx, key); err != nil {
		return LockoutCleared{}, fmt.Errorf("desbloqueo de login: borrar el estado guardado: %w", err)
	}
	return LockoutCleared{Identifier: key, Found: found, Failures: attempts.Failures}, nil
}
