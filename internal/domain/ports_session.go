package domain

import "context"

// This file declares the driven ports of the panel's session (RF13) and of the login
// backoff state that protects it.
//
// They live in the domain because that is the direction of the dependency rule
// (AGENTS.md layer map): the domain owns the ports, the outer adapters implement
// them, and the application layer depends on the interface rather than on SQLite.
// The carriers they exchange are domain values — a Session, a LoginAttempts — and
// every instant travels in the canonical stored form (InstantLayout), which is the
// same text the columns hold, so a port value and a row never spell the same moment
// two ways.

// SessionStore is the driven port of the panel's server-side sessions (PRD §3.7
// `sessions`, RF13): create one when the credentials verify, resolve one from the
// presented token, record activity, and revoke.
//
// The read is the contract's center of gravity, so it is spelled out: FindSessionByTokenHash
// answers an ACTIVE session only — it never returns a revoked one, one past its
// absolute expiry, or one whose account was deactivated (RF13: "cuando el
// Owner/Admin borra la cuenta o desactiva al usuario, entonces la sesión queda
// revocada en el próximo request"). It deliberately does NOT judge inactivity: it
// returns LastSeenAt and the caller decides with Session.ActiveAt, so the inactivity
// rule has exactly one owner.
type SessionStore interface {
	// CreateSession stores the session and returns it as stored (created_at,
	// last_seen_at and revoked_at are the ones the row now holds). The entity must
	// already be valid — Validate is the caller's job — and it must carry the
	// absolutely derived window: CreatedAt and ExpiresAt are supplied by the caller
	// (SessionAbsoluteTTL), not computed here, so the adapter never reads the clock.
	CreateSession(ctx context.Context, session Session) (Session, error)

	// FindSessionByTokenHash resolves the session of tokenHash as of now: found=false
	// means the presented token authenticates nothing (unknown hash, revoked,
	// expired, or the account is no longer active). The three rejections are
	// indistinguishable on purpose — the panel must not answer which one it was.
	//
	// now is the canonical instant of the request; the absolute expiry is compared
	// against it inside the read, in one statement.
	FindSessionByTokenHash(ctx context.Context, tokenHash, now string) (Session, bool, error)

	// TouchSession records activity at seenAt. found=false means there is no active
	// session with that id any more (revoked between the read and the write), which
	// the caller must treat as an unauthenticated request rather than as a warning.
	TouchSession(ctx context.Context, sessionID, seenAt string) (bool, error)

	// RevokeSession revokes one session at revokedAt. found=false means it was
	// already revoked (or never existed); revoking twice is not an error.
	RevokeSession(ctx context.Context, sessionID, revokedAt string) (bool, error)

	// RevokeAccountSessions revokes every active session of the account, in ONE
	// transaction, and answers how many it revoked. It is the operation RF13 and the
	// panel's role matrix need when an account is deactivated, deleted or its
	// password changes: all of its sessions, or none.
	RevokeAccountSessions(ctx context.Context, accountID, revokedAt string) (int, error)
}

// LoginAttemptStore is the driven port of the login backoff state (RF13:
// "rate-limit/backoff en intentos fallidos"). It persists one counter per login
// identifier so the gate survives a restart.
//
// The port stores FACTS, never the decision: how many consecutive failures and when
// the last one happened. The wait derives from them through auth.LoginBackoff, and
// the gate is the only place that rule exists.
type LoginAttemptStore interface {
	// LoadLoginAttempts returns the state of the identifier. found=false means no
	// failure is recorded, which the gate reads as "not throttled".
	LoadLoginAttempts(ctx context.Context, identifier string) (LoginAttempts, bool, error)

	// RegisterLoginFailure increments the consecutive failure count of the identifier
	// and stamps failedAt, returning the state AFTER the write.
	//
	// The increment is atomic in the adapter (one upsert, not a read followed by a
	// write): two concurrent failed logins must count as two failures, which is the
	// whole point of a gate.
	RegisterLoginFailure(ctx context.Context, identifier, failedAt string) (LoginAttempts, error)

	// ClearLoginAttempts forgets the identifier, which is what a successful login
	// does (RF13: the backoff resets, it never locks the account permanently).
	ClearLoginAttempts(ctx context.Context, identifier string) error
}
