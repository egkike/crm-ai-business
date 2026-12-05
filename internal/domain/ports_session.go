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
	// session with that id any more — revoked, or expired between the read and the write,
	// the same two conditions the authenticated read enforces — which the caller must
	// treat as an unauthenticated request rather than as a warning.
	//
	// The write is MONOTONIC: last_seen_at never moves backwards, so an instant that is
	// not later than the stored one is a successful no-op and found stays true. Two
	// requests of the same browser can arrive out of order, and an older stamp applied on
	// top of a newer one would rewind the inactivity window — the panel would log a
	// person out in the middle of a session, which is what found=false must never mean.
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
// The port stores FACTS, never the decision: how many consecutive failures there have
// been, when the last one happened, and when the current denial episode began. The
// wait derives from them through auth.LoginBackoff; the sustained-denial report derives
// through auth.LoginSustainedDenial; and the gate is the only place those rules exist.
type LoginAttemptStore interface {
	// LoadLoginAttempts returns the state of the identifier. found=false means no
	// failure is recorded, which the gate reads as "not throttled".
	LoadLoginAttempts(ctx context.Context, identifier string) (LoginAttempts, bool, error)

	// RegisterLoginFailure counts one failed attempt at failedAt and returns the state
	// AFTER the write.
	//
	// denialThreshold is the failure count at which a denial EPISODE begins. It travels
	// as an argument because it is the gate's rule, not the storage's: the adapter never
	// hardcodes the number and this layer never learns what a "safe" count is.
	//
	// Two writes happen in the same atomic upsert, and both are contracts the caller
	// relies on:
	//
	//   - the counter advances by one and is NEVER restarted (only ClearLoginAttempts
	//     resets it). A sanity reset on a time boundary would hand an attacker a fresh
	//     ladder, which is a brute-force regression;
	//   - DeniedSince is stamped with failedAt exactly ONCE, when the counted failure
	//     reaches denialThreshold and the row has no anchor yet, and it is never moved
	//     afterwards. The gate reports a SUSTAINED denial from it, so an attacker who
	//     keeps failing cannot make the episode look young and postpone the alert that
	//     tells the owner their account is being hammered.
	//
	// Two concurrent failed logins must count as two failures (one upsert, not a read
	// followed by a write), which is the whole point of a gate.
	RegisterLoginFailure(ctx context.Context, identifier, failedAt string, denialThreshold int) (LoginAttempts, error)

	// ClearLoginAttempts forgets the identifier: it deletes the counter, the instants and
	// the denial anchor in one statement.
	//
	// It is the OPERATOR'S exit, and it has to exist as such. A successful login is the
	// normal way the state is forgotten; when the owner cannot log in because the ladder
	// has been re-anchored by someone else's failures, the honest recovery is an explicit
	// Owner-only action, never an expiry the attacker can also benefit from. So this method
	// is the only exit from a throttle other than a successful login, and it must keep
	// being the one an Owner-only tool (T1b's `clear_login_attempts`, exposed over MCP so it
	// works while the panel is blocked) is built on.
	ClearLoginAttempts(ctx context.Context, identifier string) error
}
