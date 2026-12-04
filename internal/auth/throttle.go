package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the login backoff gate of RF13: "Argon2id ... rate-limit/backoff en
// intentos fallidos. ... Dados 5 intentos fallidos, cuando se intenta un 6.º,
// entonces hay backoff creciente documentado (no lock-out permanente)".
//
// # What lives here and what does not
//
// The DECISION lives here: how many consecutive failures are tolerated, how long the
// identifier has to wait afterwards, and whether a request may authenticate at a
// given instant. The STATE lives in SQLite through domain.LoginAttemptStore, and the
// SQL lives in its adapter (AGENTS.md boundary contract 3). That split is what makes
// the gate testable with exact instants AND what makes the backoff survive a restart:
// a counter in a map of the process is reset by the very deploy (or crash) an
// attacker would wait for.
//
// # Why the wait derives instead of being stored
//
// The stored facts are (failures, last_failed_at). The wait is a pure function of the
// counter — LoginBackoff — anchored to the instant of the last failure. Storing a
// `blocked_until` as well would be a second source of truth for the same fact, and
// the two would disagree the first time a number below changes.
//
// # What this gate is NOT
//
// It is not an account lock. The counter never bans the account, it never touches
// `accounts.is_active`, and the wait is always bounded by LoginBackoffMax: an
// identifier at the cap may try again after fifteen minutes, forever. Recovery is
// time, not an administrator.

const (
	// LoginFailureThreshold is how many consecutive failures are tolerated before the
	// gate imposes a wait. The number is RF13's own: five failures are free, the sixth
	// attempt is the one that has to wait (the acceptance criterion counts 5 → backoff).
	LoginFailureThreshold = 5

	// LoginBackoffBase is the wait after the fifth failure: 30 seconds.
	//
	// Why 30 seconds: it is the point where online guessing stops being cheap
	// (30 seconds per password caps an attacker at two attempts a minute against one
	// account, while a challenge-response hash costs the server far more) and still
	// short enough that the person who mistyped a password five times is not locked out
	// of their own business panel — they wait half a minute and continue.
	LoginBackoffBase = 30 * time.Second

	// LoginBackoffMax caps the crescendo: 15 minutes.
	//
	// Why a cap at all: RF13 forbids a permanent lock-out, so the wait must stop
	// growing somewhere. Why 15 minutes: it is long enough to make a sustained attack
	// pointless (once the sequence reaches the cap, the attacker gets four guesses an
	// hour) and short enough that the legitimate owner who burned the counter reaches
	// the panel again without asking anyone for help — the recovery path is waiting,
	// never an administrator, which is also what keeps the product's single-owner
	// installations usable.
	LoginBackoffMax = 15 * time.Minute
)

// errLoginIdentifierRequired is a programming error, not a business rejection: a login
// gate asked about no identifier at all cannot answer anything useful, and throttling
// a shared key (the empty string) would make one person's failures lock out everyone.
var errLoginIdentifierRequired = errors.New("el gate de login requiere el identificador de la cuenta")

// LoginGate is the verdict of the gate for one identifier at one instant.
//
// It is a value, not an error: being throttled is the gate WORKING, not a failure of
// the backend. The caller (the login handler) decides what to render — the panel shows
// the Spanish message and the wait, and refuses to verify the password while Allowed
// is false.
type LoginGate struct {
	// Allowed reports whether an authentication attempt may proceed now.
	Allowed bool

	// RetryAfter is how much of the wait is left; it is zero exactly when Allowed is
	// true. A caller rendering an HTTP `Retry-After` header rounds it UP to seconds, so
	// a sub-second remainder never advertises "0 seconds" for a gate that is still shut.
	RetryAfter time.Duration

	// Failures is the number of consecutive failures the gate has counted for the
	// identifier, including the one that produced this verdict. It is what the panel
	// says back to the person ("intento 3 de 5") and what an administrator reads when
	// the account's login is challenged from outside.
	Failures int
}

// LoginThrottle is the login backoff gate.
//
// It holds no state of its own: every verdict is derived from what the store reports at
// the instant the caller passes in. Two consequences worth knowing: the gate is safe
// for concurrent use (the adapter's upsert is the atomic increment), and no test needs
// to sleep, because the clock is an argument.
type LoginThrottle struct {
	attempts domain.LoginAttemptStore
}

// NewLoginThrottle wires the gate to its persistence. A nil store is a fail-closed
// configuration error: a gate that cannot remember a failure throttles nothing.
func NewLoginThrottle(attempts domain.LoginAttemptStore) (*LoginThrottle, error) {
	if attempts == nil {
		return nil, errors.New("gate de login: se requiere el almacén de intentos")
	}
	return &LoginThrottle{attempts: attempts}, nil
}

// LoginBackoff returns how long the identifier must wait after failures consecutive
// failed attempts:
//
//	failures < 5           → 0 (no wait)
//	5 → 30s, 6 → 60s, 7 → 120s, 8 → 240s, 9 → 480s, 10 and beyond → 15 min (cap)
//
// It is exported because it is the documented contract of the gate: the panel can
// explain the sequence, and a test can pin it without a database.
func LoginBackoff(failures int) time.Duration {
	if failures < LoginFailureThreshold {
		return 0
	}

	wait := LoginBackoffBase
	for counted := LoginFailureThreshold; counted < failures; counted++ {
		// Checked before doubling, so the duration can never overflow into a small
		// positive value however many failures a long-lived database accumulates.
		if wait >= LoginBackoffMax {
			return LoginBackoffMax
		}
		wait *= 2
	}
	if wait > LoginBackoffMax {
		return LoginBackoffMax
	}
	return wait
}

// Check answers whether the identifier may authenticate at now. It writes nothing, so
// the login handler calls it BEFORE verifying the password: a throttled identifier
// must not even reach the hash comparison.
func (t *LoginThrottle) Check(ctx context.Context, identifier string, now time.Time) (LoginGate, error) {
	key, err := normalizeLoginIdentifier(identifier)
	if err != nil {
		return LoginGate{}, err
	}

	attempts, found, err := t.attempts.LoadLoginAttempts(ctx, key)
	if err != nil {
		return LoginGate{}, fmt.Errorf("gate de login: leer el estado de %s: %w", maskIdentifier(key), err)
	}
	if !found {
		return LoginGate{Allowed: true}, nil
	}
	return verdictAt(attempts, now)
}

// RecordFailure counts one failed attempt at now and answers the gate state
// afterwards, so a single call both records and reports ("you are now blocked for 30
// seconds"). The counter advances by one in the adapter, atomically.
func (t *LoginThrottle) RecordFailure(ctx context.Context, identifier string, now time.Time) (LoginGate, error) {
	key, err := normalizeLoginIdentifier(identifier)
	if err != nil {
		return LoginGate{}, err
	}

	attempts, err := t.attempts.RegisterLoginFailure(ctx, key, instantOf(now))
	if err != nil {
		return LoginGate{}, fmt.Errorf("gate de login: contar el fallo de %s: %w", maskIdentifier(key), err)
	}
	return verdictAt(attempts, now)
}

// RecordSuccess forgets the identifier's failures: it is what a successful login does,
// and what makes the crescendo a throttle instead of a ban (RF13: "no lock-out
// permanente").
func (t *LoginThrottle) RecordSuccess(ctx context.Context, identifier string) error {
	key, err := normalizeLoginIdentifier(identifier)
	if err != nil {
		return err
	}
	if err := t.attempts.ClearLoginAttempts(ctx, key); err != nil {
		return fmt.Errorf("gate de login: reiniciar el estado de %s: %w", maskIdentifier(key), err)
	}
	return nil
}

// verdictAt derives the verdict of one stored state at now.
func verdictAt(attempts domain.LoginAttempts, now time.Time) (LoginGate, error) {
	wait := LoginBackoff(attempts.Failures)
	if wait == 0 {
		return LoginGate{Allowed: true, Failures: attempts.Failures}, nil
	}

	lastFailure, err := attempts.LastFailureTime()
	if err != nil {
		// Fail-closed: a state whose instant cannot be read is not evidence that the
		// identifier is free, and treating it as free would let a corrupt row disable
		// the gate. The internal error is reported, never shown.
		return LoginGate{}, fmt.Errorf("gate de login: el último fallo guardado no es un instante canónico: %w", err)
	}

	blockedUntil := lastFailure.Add(wait)
	if !now.Before(blockedUntil) {
		return LoginGate{Allowed: true, Failures: attempts.Failures}, nil
	}
	return LoginGate{Allowed: false, RetryAfter: blockedUntil.Sub(now), Failures: attempts.Failures}, nil
}

// normalizeLoginIdentifier folds the identifier the way the login itself does:
// trimmed and lowercased. `accounts` matches e-mail over lower(email), so a throttle
// keyed on the raw spelling would be bypassed by changing the case of the address
// being attacked — five failures on 'Owner@Example.com' would not count for
// 'owner@example.com'.
func normalizeLoginIdentifier(identifier string) (string, error) {
	key := strings.ToLower(strings.TrimSpace(identifier))
	if key == "" {
		return "", errLoginIdentifierRequired
	}
	return key, nil
}

// instantOf renders now in the canonical stored form (domain.InstantLayout), which is
// the shape the column holds and the gate compares.
func instantOf(now time.Time) string {
	return now.UTC().Format(domain.InstantLayout)
}

// maskIdentifier keeps a login identifier out of the logs' raw form: RF13's login is
// an e-mail, so the local part is PII and is folded to its first character. The agent
// runs on the owner's VPS with no telemetry, but a wrapped error can end up in a log
// file, and AGENTS.md "Secrets & PII" forbids logging raw identifiers there.
func maskIdentifier(identifier string) string {
	at := strings.IndexByte(identifier, '@')
	if at <= 0 {
		if len(identifier) <= 2 {
			return strings.Repeat("*", len(identifier))
		}
		return identifier[:1] + strings.Repeat("*", len(identifier)-2) + identifier[len(identifier)-1:]
	}
	return identifier[:1] + strings.Repeat("*", at-1) + identifier[at:]
}
