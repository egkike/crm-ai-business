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
// The stored facts are (failures, last_failed_at, denied_since). The wait is a pure
// function of the counter — LoginBackoff — anchored to the instant of the last failure.
// Storing a `blocked_until` as well would be a second source of truth for the same fact,
// and the two would disagree the first time a number below changes. denied_since is not
// that: it records when the DENIAL began, a fact no other column holds, and it is read only
// to decide whether the episode is worth reporting.
//
// # There is no fail-open, and the ladder is never reset
//
// Two temptations are refused here, and each one has a recorded failure behind it:
//
//   - FAILING OPEN after a "denial cap". Check refuses every attempt during a wait —
//     including one carrying the correct password, because the password is verified only
//     after the gate allows — so the ladder alone can deny the owner for as long as an
//     attacker keeps failing. Opening the gate after a cap looks like the fix and is not:
//     it turns the cap into a free oracle for anyone willing to hammer, which is a
//     brute-force regression (measured on the discarded design: 1800 attempts/hour per
//     identifier, forever). This gate NEVER allows an attempt above the ladder, however
//     long the denial lasts.
//   - RESETTING the counter on a time boundary (an "episode"). A restart re-imposes the
//     30-second wait, so the owner is denied anyway, and it raises the sustained guess rate
//     from ~4/hour to ~12/hour — a second brute-force regression. `failures` only ever goes
//     up; only a successful login deletes the row.
//
// # A sustained denial is an operator problem, not a time problem
//
// Because nothing expires, an attacker who fails once per wait can keep an identifier
// throttled for as long as they keep going. RF13's "no lock-out permanente" is therefore
// satisfied by ACTION, never by time: the gate REPORTS the episode (SustainedThrottle, once
// the denial has lasted LoginSustainedDenial) so the panel can alert the owner that their
// account is being hammered, and the operator clears the state with an explicit Owner-only
// operation. domain.LoginAttemptStore.ClearLoginAttempts IS that operation: it must keep
// existing, and it is the ONLY exit from a throttle other than a successful login. The tool
// that exposes it to the owner (an Owner-only MCP tool, `clear_login_attempts`) lands as its
// own unit (T1b), deliberately: the chat has to work while the panel is blocked, which is
// exactly the situation a sustained denial creates.
//
// # What this gate is NOT
//
// It is not an account lock: the counter never touches `accounts.is_active`, and a single
// attempt never waits more than LoginBackoffMax. What it can do is keep an identifier
// throttled while failures accumulate — that is the accepted trade of protecting the
// password, and the reason a sustained denial has to be visible to the operator instead of
// expiring on its own.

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
	// Why a cap at all: the wait has to stop growing somewhere, or a long attack would push
	// the next legitimate attempt days away and the ladder would be a ban by arithmetic. Why
	// 15 minutes: long enough to make a sustained attack pointless (once the sequence reaches
	// the cap the attacker gets four guesses an hour) and short enough that a mistyped
	// password costs minutes, not hours.
	//
	// Note what it does NOT do: capping the WAIT does not bound the DENIAL, because the next
	// failure re-anchors the wait. A denial that lasts is reported (SustainedThrottle) and
	// resolved by the operator, never by expiry — see the package comment.
	LoginBackoffMax = 15 * time.Minute

	// LoginSustainedDenial is how long a denial episode has to last before the gate calls
	// it SUSTAINED: fifteen minutes measured from the instant the episode began
	// (denied_since), which is exactly the worst wait the ladder ever imposes.
	//
	// It changes NOTHING about the permission — the ladder keeps denying while failures
	// accumulate, however long the episode lasts. It is observability: a verdict past this
	// instant carries SustainedThrottle, and the panel turns that into the business alert
	// that tells the owner someone is hammering one account. Fifteen minutes is the point
	// where "a person mistyping their password" has been ruled out and "someone is
	// guessing" is the only reading left, while still being short enough that the owner
	// learns about the attack the same hour it starts.
	LoginSustainedDenial = 15 * time.Minute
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

	// SustainedThrottle reports that the identifier's denial episode has lasted at least
	// LoginSustainedDenial, measured from denied_since — the instant the episode began, which
	// no failure can move.
	//
	// It does NOT change the verdict: Allowed and RetryAfter are the ladder's, exactly as
	// they would be without it. It is observability — the signal the panel logs and turns
	// into the business alert that tells the owner someone has been hammering this account
	// for a quarter of an hour, which is no longer explicable as a mistyped password. It is
	// INTERNAL: it never reaches the browser, the client or the LLM, only the panel's logging
	// and alerting.
	SustainedThrottle bool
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
	key, err := NormalizeLoginIdentifier(identifier)
	if err != nil {
		return LoginGate{}, err
	}

	attempts, found, err := t.attempts.LoadLoginAttempts(ctx, key)
	if err != nil {
		return LoginGate{}, fmt.Errorf("gate de login: leer el estado de %s: %w", MaskIdentifierForAudit(key), err)
	}
	if !found {
		return LoginGate{Allowed: true}, nil
	}
	return verdictAt(attempts, now)
}

// RecordFailure counts one failed attempt at now and answers the gate state
// afterwards, so a single call both records and reports ("you are now blocked for 30
// seconds"). The counter advances by one in the adapter, atomically, and it is never
// restarted there; the denial episode is anchored once, also atomically, at the failure that
// reaches LoginFailureThreshold. A failure recorded during a sustained denial keeps the
// episode sustained: the anchor does not move, so the report keeps being raised until the
// operator clears the state or a login succeeds.
func (t *LoginThrottle) RecordFailure(ctx context.Context, identifier string, now time.Time) (LoginGate, error) {
	key, err := NormalizeLoginIdentifier(identifier)
	if err != nil {
		return LoginGate{}, err
	}

	attempts, err := t.attempts.RegisterLoginFailure(ctx, key, instantOf(now), LoginFailureThreshold)
	if err != nil {
		return LoginGate{}, fmt.Errorf("gate de login: contar el fallo de %s: %w", MaskIdentifierForAudit(key), err)
	}
	return verdictAt(attempts, now)
}

// RecordSuccess forgets the identifier's failures: it is what a successful login does, and
// the primary way out of a throttle. The other one is the operator's explicit action
// (ClearLoginAttempts, exposed to the owner as T1b's Owner-only tool): a sustained denial is
// not cleared by waiting, deliberately — expiring it would hand an attacker a fresh ladder.
func (t *LoginThrottle) RecordSuccess(ctx context.Context, identifier string) error {
	key, err := NormalizeLoginIdentifier(identifier)
	if err != nil {
		return err
	}
	if err := t.attempts.ClearLoginAttempts(ctx, key); err != nil {
		return fmt.Errorf("gate de login: reiniciar el estado de %s: %w", MaskIdentifierForAudit(key), err)
	}
	return nil
}

// verdictAt derives the verdict of one stored state at now.
//
// There is exactly ONE rule for the permission: the ladder of LoginBackoff, anchored to the
// last failure. No state of the row — however many failures, however old the denial — allows
// an attempt before that wait expires; the only two outcomes are "wait RetryAfter" and
// "allowed because the wait is over".
//
// The denial anchor adds OBSERVABILITY, never permission: SustainedThrottle is true once the
// episode has lasted LoginSustainedDenial, and it is reported on every verdict of that
// episode — allowed or not — so the panel can alert the owner about a sustained attack.
//
// The read of every instant is FAIL-CLOSED: a denied_since or last_failed_at that is not a
// canonical instant is an internal error, never "there is no denial episode" (which would
// silence the alert on a corrupt row) and never an invented one.
func verdictAt(attempts domain.LoginAttempts, now time.Time) (LoginGate, error) {
	deniedSince, hasDenial, err := attempts.DenialTime()
	if err != nil {
		return LoginGate{}, fmt.Errorf("gate de login: el inicio de la denegación no es un instante canónico: %w", err)
	}
	sustained := hasDenial && !now.Before(deniedSince.Add(LoginSustainedDenial))

	wait := LoginBackoff(attempts.Failures)
	if wait == 0 {
		return LoginGate{Allowed: true, Failures: attempts.Failures, SustainedThrottle: sustained}, nil
	}

	lastFailure, err := attempts.LastFailureTime()
	if err != nil {
		return LoginGate{}, fmt.Errorf("gate de login: el último fallo guardado no es un instante canónico: %w", err)
	}

	blockedUntil := lastFailure.Add(wait)
	if !now.Before(blockedUntil) {
		return LoginGate{Allowed: true, Failures: attempts.Failures, SustainedThrottle: sustained}, nil
	}
	return LoginGate{
		Allowed:           false,
		RetryAfter:        blockedUntil.Sub(now),
		Failures:          attempts.Failures,
		SustainedThrottle: sustained,
	}, nil
}

// NormalizeLoginIdentifier folds the identifier the way the login itself does:
// trimmed and lowercased. `accounts` matches e-mail over lower(email), so a throttle
// keyed on the raw spelling would be bypassed by changing the case of the address
// being attacked. It is exported because every writer of that state must use the SAME key
// — the operator's unlock included — or a second spelling clears a row nobody reads.
func NormalizeLoginIdentifier(identifier string) (string, error) {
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

// MaskIdentifier keeps a login identifier out of the logs' raw form: RF13's login is
// an e-mail, so the local part is PII and is folded to its first character. The agent
// runs on the owner's VPS with no telemetry, but a wrapped error can end up in a log
// file, and AGENTS.md "Secrets & PII" forbids logging raw identifiers there.
//
// It is exported because every writer of a masked line must use the SAME convention: the panel's
// transport masks the identifier it shows, and a second copy of the rule would drift from it, which
// is how a raw address reaches a page.
//
// This is the DISPLAY mask — a person reading a screen — and a LINE writes
// MaskIdentifierForAudit instead: see the split documented there.
//
// The contract is "no character of the local part survives except the mask":
//
//	"duenia@example.com" → "d*****@example.com"   (domain stays: it is the business's)
//	"a@example.com"      → "*@example.com"        (one character leaves no room to mask)
//	"5491123456789"      → "*********6789"        (no domain: the tail is what a screen reads by)
//
// R1-002 of review-a66bc54473160a48 reported short identifiers returned in clear. The 1-2
// character branch without '@' already masked them; the case that really did return an
// address in clear is a ONE-character local part, where `at-1` stars is zero stars and the
// "folded to its first character" rule degenerates into the identity.
func MaskIdentifier(identifier string) string {
	at := strings.IndexByte(identifier, '@')
	switch {
	case at > 1:
		return maskLocalPart(identifier[:at]) + identifier[at:]
	case at == 1:
		// A one-character local part IS the secret: the character itself does not survive.
		return "*" + identifier[at:]
	case at == 0:
		// Degenerate input ("@domain"): nothing of it is worth reading in a log.
		return strings.Repeat("*", len(identifier))
	default:
		return maskWithoutDomain(identifier)
	}
}

// maskLocalPart keeps the first CHARACTER of the local part and stars the rest. It counts
// RUNES on purpose: indexing bytes would cut a multi-byte character in half and write invalid
// UTF-8 into the log (`ñ` is two bytes; `ñ@x.com` used to render as half a rune).
func maskLocalPart(local string) string {
	runes := []rune(local)
	if len(runes) <= 1 {
		return strings.Repeat("*", len(runes))
	}
	return string(runes[0]) + strings.Repeat("*", len(runes)-1)
}

// maskNoDomainWidth is the width of the mask an identifier WITHOUT a domain gets. It is fixed on
// purpose: with no domain nothing of the value belongs to the business, so neither its characters
// nor its LENGTH survives — a thirteen-character run already reads as a phone number.
const maskNoDomainWidth = 3

// MaskIdentifierForAudit masks an identifier for a LINE — a log entry or an alert — and it differs
// from MaskIdentifier in exactly ONE branch, on purpose (review-7bc5802b0956a50f,
// R3-mask-without-domain-weakened).
//
// WITH a domain the two masks are the SAME string: the domain is the business's, not the person's,
// and it is what makes a line attributable without saying who it was. A line that read `***` for
// every address would be a line nobody can read, so this function delegates those shapes to
// MaskIdentifier — one implementation of the '@' branches, so they cannot drift.
//
// WITHOUT a domain there is no part of the value that belongs to the business, so nothing of it
// survives: not the tail of a phone number, which is the client's PII, and not even its length. That
// is the only difference from the display mask, and it is the whole point: the display mask keeps the
// tail because a person reading the loyalty screen recognises a client by it.
//
// What such a line carries is the greppable prefix, the masked identifier, the minutes the episode
// has lasted and the status; the operator's action (`setup --clear-login-attempts=<identificador>`)
// takes the FULL identifier from their own record, never a suffix read off a log. Consequence,
// accepted with the split: two identifiers of the same channel look alike in a line.
//
// The empty string stays empty instead of becoming stars: there is nothing to mask, and inventing a
// mask would claim an identifier the caller never sent.
func MaskIdentifierForAudit(identifier string) string {
	if strings.Contains(identifier, "@") {
		return MaskIdentifier(identifier)
	}
	if identifier == "" {
		return ""
	}
	return strings.Repeat("*", maskNoDomainWidth)
}

// maskWithoutDomain applies the repository's PII convention (AGENTS.md: phones keep their last
// four digits) to an identifier that carries no domain: the last four characters stay and
// everything before them is starred. Four characters or fewer are masked whole, because a
// three-character identifier would otherwise show two thirds of itself.
//
// That tail is deliberate HERE because this is the display mask; MaskIdentifierForAudit is the one
// that reveals nothing, and the split is why neither rule has to be negotiated for the other's sake.
func maskWithoutDomain(identifier string) string {
	runes := []rune(identifier)
	if len(runes) <= 4 {
		return strings.Repeat("*", len(runes))
	}
	return strings.Repeat("*", len(runes)-4) + string(runes[len(runes)-4:])
}
