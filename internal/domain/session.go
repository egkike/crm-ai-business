package domain

import (
	"fmt"
	"strings"
	"time"
)

// This file owns the panel's session (PRD §3.7 `sessions`, RF13) and the login
// backoff state that goes with it.
//
// Two rules shape every decision here:
//
//   - The credential is NEVER in the entity. A session carries the HASH of the
//     token the browser holds; the plaintext token exists only between the moment
//     the login handler mints it and the moment the response cookie sets it, and
//     no layer below the transport ever sees it. The schema has no column that
//     could hold it, and the repository pin proves it (AGENTS.md "Secrets & PII").
//   - Each expiry has exactly one owner. The ABSOLUTE one is `expires_at` and the
//     persistence adapter already refuses a session past it; the INACTIVITY one is
//     `last_seen_at` plus SessionInactivityTTL and is decided HERE, by ActiveAt,
//     from the value the adapter returns. Splitting the inactivity rule in two
//     places (a SQL predicate and a Go rule with different clocks) is how the same
//     session ends up alive for one layer and dead for the other.
//
// The entity never reads the clock: the instant it compares arrives as an argument,
// like every other instant in this package (see instant.go).
//
// Every instant here travels in the canonical stored form (InstantLayout): a Session
// whose instants are not canonical does not validate, and the persistence adapter
// rejects a non-canonical instant ARGUMENT instead of storing or comparing it
// (internal/repository/sessions.go, requireCanonicalInstant). A caller that formats
// with another layout gets an error, never a silently mis-compared row.

// The two session TTLs of RF13.
//
// RF13 demands "expiración e inactividad" without fixing a number, so these are the
// product's numbers, chosen for the deployment the PRD describes (one business, one
// VPS, the panel on loopback):
//
//   - SessionAbsoluteTTL is 12 hours. It is one working day: the Owner who logs in
//     in the morning works the whole day without re-authenticating, and the session
//     cannot outlive the day it was opened even if the browser is never closed.
//   - SessionInactivityTTL is 30 minutes. It is the compromise between a panel that
//     logs you out mid-conversation (a five-minute window would) and a session left
//     open on the shop's shared machine (an hour would). A half hour of no request
//     is a person who walked away.
//
// Both are Go constants and NOT columns: they are the business's policy, the same
// for every session, and the row stores the instants derived from them so the
// schema does not have to know the policy (migration 9).
const (
	// SessionAbsoluteTTL is how long a session lives from its creation, regardless
	// of activity.
	SessionAbsoluteTTL = 12 * time.Hour

	// SessionInactivityTTL is how long a session survives without a request.
	SessionInactivityTTL = 30 * time.Minute
)

// The semantic failures of the panel session. They are the machine-readable
// contract the panel branches on; the Spanish prose travels in the message.
const (
	// CodeInvalidSession: the session row violates one of its invariants (no
	// account, no token hash, an expiry that is not after its creation).
	CodeInvalidSession ErrorCode = "invalid_session"

	// CodeSessionNotFound: the presented token resolved to no usable session —
	// unknown hash, revoked, expired, or an account that is no longer active. The
	// rejections share one code on purpose: the panel must not tell an unauthenticated
	// caller WHICH of those is true (that would be an oracle for token guessing).
	CodeSessionNotFound ErrorCode = "session_not_found"
)

// ErrSessionNotFound is the semantic failure of an unauthenticated request. The
// transport renders it as "volvé a iniciar sesión", which is the only useful answer:
// retrying the same cookie cannot help.
var ErrSessionNotFound error = &SemanticError{
	code:    CodeSessionNotFound,
	message: "la sesión no es válida o expiró. Volvé a iniciar sesión.",
}

// Session is one panel session: which account opened it, the hash of its token, its
// absolute window and its activity anchor.
//
// It is a domain entity: internal identifiers, canonical instants as strings, no
// wire tags, no SQL. The transport maps it to whatever its cookie needs, and the
// persistence adapter maps it to the row.
type Session struct {
	// ID is the internal UUID primary key. The application layer generates it (the
	// same convention tickets and alerts follow) and the schema enforces its shape;
	// Validate does not restate the column's contract.
	ID string

	// AccountID is the internal UUID of the account that authenticated. A session
	// nobody belongs to is not a session: Validate rejects an empty one, and the
	// schema's foreign key rejects an account that does not exist.
	AccountID string

	// TokenHash is the hash of the cookie token, in the canonical stored form (a
	// 64-character hex SHA-256 digest in the panel's implementation). It is NEVER
	// the token: the entity has no field for that, and the schema has no column.
	TokenHash string

	// CreatedAt and ExpiresAt are the absolute window in the canonical stored form
	// (InstantLayout). ExpiresAt must be strictly later than CreatedAt.
	CreatedAt string
	ExpiresAt string

	// LastSeenAt is the instant of the most recent authenticated request, in the
	// canonical stored form. It is the inactivity anchor and never later than
	// nothing: it starts at CreatedAt.
	LastSeenAt string

	// RevokedAt is the instant the session stopped being valid, or the empty string
	// while it is active. Revocation is a timestamp, not a delete, so the trace of
	// what happened survives (the same convention alerts follow).
	RevokedAt string
}

// Validate checks the session against its invariants and rejects it with a semantic
// error if any rule is violated.
//
// The order is fixed (identity, hash, window) so the first rejection is
// deterministic. The messages name the offending part in Spanish, so the panel and
// the logs say what to fix instead of "invalid input".
func (s Session) Validate() error {
	if strings.TrimSpace(s.AccountID) == "" {
		return NewSemanticError(CodeInvalidSession,
			"la sesión debe indicar la cuenta que la abrió.")
	}
	if strings.TrimSpace(s.TokenHash) == "" {
		return NewSemanticError(CodeInvalidSession,
			"la sesión debe guardar el hash del token con el que se abrió.")
	}

	created, err := parseCanonicalInstant(s.CreatedAt)
	if err != nil {
		return NewSemanticError(CodeInvalidSession, fmt.Sprintf(
			"la creación de la sesión %q no es un instante UTC canónico (formato esperado: %s).",
			s.CreatedAt, expectedInstantExample))
	}
	expires, err := parseCanonicalInstant(s.ExpiresAt)
	if err != nil {
		return NewSemanticError(CodeInvalidSession, fmt.Sprintf(
			"la expiración de la sesión %q no es un instante UTC canónico (formato esperado: %s).",
			s.ExpiresAt, expectedInstantExample))
	}
	if !expires.After(created) {
		return NewSemanticError(CodeInvalidSession, fmt.Sprintf(
			"la expiración de la sesión (%s) debe ser posterior a su creación (%s).",
			s.ExpiresAt, s.CreatedAt))
	}

	lastSeen, err := parseCanonicalInstant(s.LastSeenAt)
	if err != nil {
		return NewSemanticError(CodeInvalidSession, fmt.Sprintf(
			"la última actividad de la sesión %q no es un instante UTC canónico (formato esperado: %s).",
			s.LastSeenAt, expectedInstantExample))
	}
	if lastSeen.Before(created) {
		return NewSemanticError(CodeInvalidSession, fmt.Sprintf(
			"la última actividad de la sesión (%s) no puede ser anterior a su creación (%s).",
			s.LastSeenAt, s.CreatedAt))
	}

	if s.Revoked() {
		revoked, err := parseCanonicalInstant(s.RevokedAt)
		if err != nil {
			return NewSemanticError(CodeInvalidSession, fmt.Sprintf(
				"la revocación de la sesión %q no es un instante UTC canónico (formato esperado: %s).",
				s.RevokedAt, expectedInstantExample))
		}
		if revoked.Before(created) {
			return NewSemanticError(CodeInvalidSession, fmt.Sprintf(
				"la revocación de la sesión (%s) no puede ser anterior a su creación (%s).",
				s.RevokedAt, s.CreatedAt))
		}
	}
	return nil
}

// Revoked reports whether the session was revoked. The stored form uses NULL for
// "active"; the entity carries the empty string, so both read as "not revoked".
func (s Session) Revoked() bool { return strings.TrimSpace(s.RevokedAt) != "" }

// ExpiredAt reports whether the ABSOLUTE expiry has passed at now: a session is
// valid while `now < expires_at`, so the expiry instant itself is already over.
//
// It is FAIL-CLOSED: a stored instant that cannot be read, or a `now` that is not an
// instant, answers "expired". The alternative — treating an unreadable row as valid —
// would turn a corrupt row into a permanent credential.
//
// The persistence adapter already refuses an expired session, so this method is the
// second, independent barrier: it is what a handler uses on a session it holds in
// memory without another read.
func (s Session) ExpiredAt(now string) bool {
	at, err := parseInstant(now)
	if err != nil {
		return true
	}
	expires, err := parseCanonicalInstant(s.ExpiresAt)
	if err != nil {
		return true
	}
	return !at.Before(expires)
}

// InactiveAt reports whether the session has been idle for at least
// SessionInactivityTTL at now. Like ExpiredAt it is fail-closed: an unreadable
// last_seen_at answers "inactive".
//
// It is the ONE place the inactivity rule exists. The adapter returns last_seen_at
// and never filters on it, precisely so the rule is not duplicated with a second
// clock.
func (s Session) InactiveAt(now string) bool {
	at, err := parseInstant(now)
	if err != nil {
		return true
	}
	lastSeen, err := parseCanonicalInstant(s.LastSeenAt)
	if err != nil {
		return true
	}
	return at.Sub(lastSeen) >= SessionInactivityTTL
}

// ActiveAt reports whether the session may authenticate a request at now: it was not
// revoked, its absolute window has not closed and it has not gone idle.
//
// It composes the three rules so a consumer cannot forget one of them; the pieces
// stay exported for the panel, which differs on which of them is worth a specific
// message (an expired cookie and an idle one are both "log in again", but only the
// second is expected by a person who walked away).
func (s Session) ActiveAt(now string) bool {
	return !s.Revoked() && !s.ExpiredAt(now) && !s.InactiveAt(now)
}

// LoginAttempts is the persisted login backoff state of one identifier (RF13). It
// is not a business entity with a lifetime of its own: it exists so the login gate
// survives a restart, which is why the row carries the counter and the instants and
// NOT the computed wait — the wait is auth.LoginBackoff's rule, derived on read.
//
// The two instants answer two different questions, and both are needed:
// LastFailedAt anchors the WAIT of the ladder, while DeniedSince anchors the DENIAL
// EPISODE, which is what the gate reports on once it has been sustained
// (auth.LoginSustainedDenial). A single anchor cannot answer both: the first moves on
// every failure, so it cannot say how long the account has been under attack.
type LoginAttempts struct {
	// Identifier is the login identifier (the account's e-mail), normalized by the
	// gate before it reaches the store: trimmed and lowercased, the same shape
	// `accounts` matches over lower(email).
	Identifier string

	// Failures is the number of CONSECUTIVE failed attempts. A successful login
	// deletes the row, and the count never decays on its own and is never restarted on
	// any other path: NOTHING may shrink it, because restarting the ladder would hand
	// an attacker a fresh set of free guesses (see migration 9).
	Failures int

	// FirstFailedAt is the canonical instant of the first failure still counted. It is
	// history, not a rule: the gate no longer derives anything from it, and it must not
	// become an episode boundary again — resetting the count on a time boundary is
	// exactly the brute-force regression that shrinking the ladder would be.
	FirstFailedAt string

	// LastFailedAt is the canonical instant of the most recent failure; the wait is
	// anchored to it.
	LastFailedAt string

	// DeniedSince is the canonical instant the CURRENT denial episode began — the
	// failure that reached the gate's threshold — or the empty string while there is
	// no episode. The adapter stamps it once and never moves it, and only a
	// successful login (which deletes the row) or the operator's explicit
	// ClearLoginAttempts clears it.
	//
	// It decides nothing about permission: the gate's ladder allows nothing above its
	// wait whatever this instant says. It is the anchor of the gate's OBSERVABILITY
	// (auth.LoginSustainedDenial): because it cannot move, "this account has been
	// throttled for a quarter of an hour" is a fact the panel can trust and alert on.
	DeniedSince string
}

// LastFailureTime reads LastFailedAt as a time.Time so the gate can do the wait
// arithmetic without owning the stored layout.
//
// The parse happens here, and not in the gate, because the canonical instant shape is
// this package's contract (instant.go): an adapter that stored something else is
// reported as an error instead of being read as some other moment.
func (a LoginAttempts) LastFailureTime() (time.Time, error) {
	return parseCanonicalInstant(a.LastFailedAt)
}

// DenialTime reads DeniedSince as a time.Time and reports whether a denial episode is
// recorded at all.
//
// found=false is "no episode". An unreadable instant is an ERROR and never "no
// episode": a corrupt anchor must not silently silence the sustained-denial report, and it
// certainly must not be turned into an invented episode. The gate reports it as an internal
// failure (fail-closed).
func (a LoginAttempts) DenialTime() (time.Time, bool, error) {
	if strings.TrimSpace(a.DeniedSince) == "" {
		return time.Time{}, false, nil
	}
	denied, err := parseCanonicalInstant(a.DeniedSince)
	if err != nil {
		return time.Time{}, false, err
	}
	return denied, true, nil
}
