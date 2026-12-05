package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of the panel's session (RF13) and of the
// login backoff state that protects it.
//
// The adapter decides nothing: Session.Validate and auth.LoginBackoff are the
// callers' rules, and the DDL's CHECKs are the second barrier. What it owns is what
// the schema declares and the caller cannot: the ONE statement that authenticates a
// request (revoked, absolutely expired and deactivated-account sessions are not
// returned), the transaction that revokes a whole account, and the atomic increment
// of a failure counter.
//
// The inactivity rule is deliberately NOT here. The read returns last_seen_at and
// the upper layer decides with domain.Session.ActiveAt, so the inactivity window has
// exactly one owner and cannot disagree with a second clock hidden in SQL.

// The session statements. Each one is a constant, parameterized with '?', and no
// caller value ever reaches the SQL text.
const (
	// sessionColumns is the projection of one session row, unqualified: it is used by
	// the single-table reads.
	sessionColumns = `id, account_id, token_hash, created_at, expires_at, last_seen_at, COALESCE(revoked_at, '')`

	// activeSessionByTokenHash is THE read of every authenticated request, in one
	// statement, for the three reasons the row can stop authenticating:
	//
	//   - `revoked_at IS NULL` skips a revocation (logout, account deactivation by
	//     the Owner, password change);
	//   - `expires_at > ?` compares the stored canonical text against the request
	//     instant, which is chronological because the format is (instant.go);
	//   - the JOIN on accounts with `is_active = 1` is RF13's acceptance criterion
	//     made structural: "cuando el Owner/Admin ... desactiva al usuario, entonces
	//     la sesión queda revocada en el próximo request". Doing it here, and not in
	//     a handler, means a future reader of the token cannot forget it. (A DELETED
	//     account needs no join: its sessions are gone by the foreign key's cascade.)
	//
	// It does NOT filter on last_seen_at: inactivity is domain.Session's decision.
	activeSessionByTokenHash = `
SELECT s.id, s.account_id, s.token_hash, s.created_at, s.expires_at, s.last_seen_at, COALESCE(s.revoked_at, '')
FROM sessions s
JOIN accounts a ON a.id = s.account_id
WHERE s.token_hash = ?
  AND s.revoked_at IS NULL
  AND s.expires_at > ?
  AND a.is_active = 1`

	// insertSession stores a new session. The three instants travel from the entity:
	// the adapter never reads the clock, so the window the caller derived from
	// domain.SessionAbsoluteTTL is exactly the window that is stored.
	insertSession = `
INSERT INTO sessions (id, account_id, token_hash, created_at, expires_at, last_seen_at)
VALUES (?, ?, ?, ?, ?, ?)`

	// selectSessionByID reads a session back, so CreateSession answers the row as it
	// is stored (a column default can never disagree with what the caller gets).
	selectSessionByID = `SELECT ` + sessionColumns + ` FROM sessions WHERE id = ?`

	// touchSession records activity at seenAt. Only an active session is touched: a
	// request that arrives after a revocation must not look like usage.
	//
	// The stamp is MONOTONIC (`last_seen_at < ?`): two requests of the same browser can
	// reach the panel out of order, and an instant older than the stored one would REWIND
	// the inactivity window — an idle session would look fresh, or a fresh one idle —
	// while the value the panel authenticates with moves backwards. A stale instant is
	// therefore a no-op, and the session keeps the later stamp it already had.
	touchSession = `UPDATE sessions SET last_seen_at = ? WHERE id = ? AND revoked_at IS NULL AND expires_at > ? AND last_seen_at < ?`

	// activeSessionExists answers whether the session is STILL ACTIVE at seenAt — not
	// revoked and not expired, the two conditions the read enforces — so it is the second
	// half of TouchSession: zero rows affected by the UPDATE means EITHER a stale instant
	// (the session is fine and unchanged, the probe says so) OR a session that is no
	// longer active (`found=false`). Without this probe a clock that ran backwards by a
	// millisecond would log the user out; without the expiry predicate the panel would
	// report a dead session as alive and keep writing usage onto it.
	activeSessionExists = `SELECT 1 FROM sessions WHERE id = ? AND revoked_at IS NULL AND expires_at > ?`

	// revokeSession revokes one session. Revoking twice is not an error and not a
	// second timestamp: the row keeps the instant it stopped being valid.
	revokeSession = `UPDATE sessions SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`

	// revokeAccountSessions revokes every active session of one account. The account
	// is the predicate, never a list of ids: the caller does not have to read the
	// sessions first, so a session created between the read and the write cannot
	// survive the revocation.
	revokeAccountSessions = `UPDATE sessions SET revoked_at = ? WHERE account_id = ? AND revoked_at IS NULL`

	// loadLoginAttempts reads the backoff state of one identifier. denied_since is
	// COALESCEd to the empty string because the entity carries "no denial episode" as
	// "", never as a NULL every caller would have to know about.
	loadLoginAttempts = `SELECT identifier, failures, first_failed_at, last_failed_at, COALESCE(denied_since, '') FROM login_attempts WHERE identifier = ?`

	// registerLoginFailure counts one failure. It is an UPSERT and not a read
	// followed by a write because two concurrent failed logins must count as two
	// failures: a lost update would make the gate weaker exactly when it is being
	// hammered.
	//
	// Two rules are structural, not conventions:
	//
	//   - `failures = login_attempts.failures + 1` NEVER restarts the count. Restarting
	//     it on a time boundary (an "episode") would re-impose a fresh ladder and, worse,
	//     raise the sustained guess rate the ladder is there to bound.
	//   - denied_since is stamped exactly once: the CASE keeps the stored anchor whatever
	//     the count does, and only stamps it when a failure reaches the threshold that
	//     arrived as an argument. The gate reports a SUSTAINED denial from it, so a later
	//     failure must not be able to make the episode look young again — if it could, an
	//     attacker failing once per wait would keep the alert from ever firing.
	registerLoginFailure = `
INSERT INTO login_attempts (identifier, failures, first_failed_at, last_failed_at, denied_since)
VALUES (?, 1, ?, ?, CASE WHEN 1 >= ? THEN ? ELSE NULL END)
ON CONFLICT (identifier) DO UPDATE SET
    failures = login_attempts.failures + 1,
    last_failed_at = excluded.last_failed_at,
    denied_since = CASE
        WHEN login_attempts.denied_since IS NOT NULL THEN login_attempts.denied_since
        WHEN login_attempts.failures + 1 >= ? THEN excluded.last_failed_at
    END`

	// clearLoginAttempts forgets the identifier: what a successful login does, and what the
	// operator's explicit action (T1b's Owner-only tool) will call. It is the ONLY exit from
	// a throttle besides a successful login — the state never expires on its own, by design.
	clearLoginAttempts = `DELETE FROM login_attempts WHERE identifier = ?`
)

// SessionsRepo is the SQLite adapter of the panel's sessions (satisfied by
// domain.SessionStore).
type SessionsRepo struct {
	db *sql.DB
}

// NewSessionsRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error.
func NewSessionsRepo(handle *sql.DB) (*SessionsRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de sesiones: se requiere una conexión a la base")
	}
	return &SessionsRepo{db: handle}, nil
}

// CreateSession stores the session and returns it as stored. The caller owns
// validation (Session.Validate) and the absolute window; the adapter only writes.
func (r *SessionsRepo) CreateSession(ctx context.Context, session domain.Session) (domain.Session, error) {
	if strings.TrimSpace(session.ID) == "" {
		return domain.Session{}, errors.New("repositorio de sesiones: la sesión no tiene id interno")
	}
	if strings.TrimSpace(session.AccountID) == "" {
		return domain.Session{}, errors.New("repositorio de sesiones: la sesión no indica la cuenta")
	}
	if strings.TrimSpace(session.TokenHash) == "" {
		return domain.Session{}, errors.New("repositorio de sesiones: la sesión no guarda el hash del token")
	}
	// A session that arrives already revoked is REJECTED, not inserted: the insert
	// writes no revoked_at, so accepting it would store an active row while the caller
	// believed it had stored a revoked one — a credential the operator thinks is gone
	// and the panel still honours. Revoking is RevokeSession's operation, on a row that
	// exists.
	if session.Revoked() {
		return domain.Session{}, fmt.Errorf("repositorio de sesiones: no se crea una sesión ya revocada (revoked_at = %q)", session.RevokedAt)
	}
	// Anything non-empty that is not an instant is rejected too, whitespace included: the
	// entity trims first (so a blank value reads as "not revoked"), and reading a value the
	// caller did fill in as if it were empty is guessing about a revocation. Non-empty
	// either is a canonical instant — which the gate above already refused — or it is not
	// an instant at all, and this file gates every instant it writes.
	if session.RevokedAt != "" {
		if err := requireCanonicalInstant("revoked_at", session.RevokedAt); err != nil {
			return domain.Session{}, err
		}
	}
	// The three instants are gated here like on every other write path of this file.
	// The insert compares them as text, so a non-canonical spelling (an offset, a
	// missing fraction, an empty string) would be stored as a different moment than
	// the one it means. Relying on the caller's Validate made this the only path whose
	// defense was a documented convention instead of the same structural gate.
	for _, instant := range []struct{ label, value string }{
		{"el instante de creación de la sesión", session.CreatedAt},
		{"el instante de expiración de la sesión", session.ExpiresAt},
		{"el último instante de actividad de la sesión", session.LastSeenAt},
	} {
		if err := requireCanonicalInstant(instant.label, instant.value); err != nil {
			return domain.Session{}, err
		}
	}

	if _, err := r.db.ExecContext(ctx, insertSession,
		session.ID, session.AccountID, session.TokenHash,
		session.CreatedAt, session.ExpiresAt, session.LastSeenAt,
	); err != nil {
		return domain.Session{}, fmt.Errorf("repositorio de sesiones: guardar la sesión: %w", err)
	}

	stored, err := scanSession(r.db.QueryRowContext(ctx, selectSessionByID, session.ID))
	if err != nil {
		return domain.Session{}, fmt.Errorf("repositorio de sesiones: leer la sesión guardada: %w", err)
	}
	return stored, nil
}

// FindSessionByTokenHash resolves the active session of tokenHash as of now.
// found=false covers every rejection the read owns (unknown hash, revoked, expired,
// deactivated account) — the panel must not say which one it was.
func (r *SessionsRepo) FindSessionByTokenHash(ctx context.Context, tokenHash, now string) (domain.Session, bool, error) {
	if strings.TrimSpace(tokenHash) == "" {
		return domain.Session{}, false, errors.New("repositorio de sesiones: buscar una sesión requiere el hash del token")
	}
	if err := requireCanonicalInstant("el instante de la petición", now); err != nil {
		return domain.Session{}, false, err
	}

	session, err := scanSession(r.db.QueryRowContext(ctx, activeSessionByTokenHash, tokenHash, now))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Session{}, false, nil
	}
	if err != nil {
		return domain.Session{}, false, fmt.Errorf("repositorio de sesiones: buscar la sesión: %w", err)
	}
	return session, true, nil
}

// TouchSession records activity at seenAt on an active session, and never moves
// last_seen_at backwards. found=false means the session is no longer active (revoked
// in between, or never existed); an instant that is not later than the stored one is a
// successful no-op, because the session still authenticates the request.
func (r *SessionsRepo) TouchSession(ctx context.Context, sessionID, seenAt string) (bool, error) {
	if strings.TrimSpace(sessionID) == "" {
		return false, errors.New("repositorio de sesiones: tocar una sesión requiere su id")
	}
	if err := requireCanonicalInstant("el instante de actividad", seenAt); err != nil {
		return false, err
	}

	result, err := r.db.ExecContext(ctx, touchSession, seenAt, sessionID, seenAt, seenAt)
	if err != nil {
		return false, fmt.Errorf("repositorio de sesiones: registrar la actividad de la sesión: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de sesiones: confirmar la actividad de la sesión: %w", err)
	}
	if affected > 0 {
		return true, nil
	}

	// No row changed: the session is gone, or the instant was not later than the stored
	// one. The probe decides which — the caller must not log a user out because two of
	// its requests raced.
	var active int
	err = r.db.QueryRowContext(ctx, activeSessionExists, sessionID, seenAt).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("repositorio de sesiones: confirmar la actividad de la sesión: %w", err)
	}
	return true, nil
}

// RevokeSession revokes one session at revokedAt. found=false means it was already
// revoked or never existed; revoking twice is not an error.
func (r *SessionsRepo) RevokeSession(ctx context.Context, sessionID, revokedAt string) (bool, error) {
	if strings.TrimSpace(sessionID) == "" {
		return false, errors.New("repositorio de sesiones: revocar una sesión requiere su id")
	}
	if err := requireCanonicalInstant("el instante de revocación", revokedAt); err != nil {
		return false, err
	}

	result, err := r.db.ExecContext(ctx, revokeSession, revokedAt, sessionID)
	if err != nil {
		return false, fmt.Errorf("repositorio de sesiones: revocar la sesión: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de sesiones: confirmar la revocación: %w", err)
	}
	return affected > 0, nil
}

// RevokeAccountSessions revokes every active session of the account in ONE
// transaction and answers how many it revoked: all of them or none.
//
// The transaction is explicit even though a single UPDATE is already atomic, because
// what the caller needs is the pair (the rows changed, the count) as one fact: a
// revocation that half-happened would leave an account logged in on a device the
// Owner believes disconnected.
func (r *SessionsRepo) RevokeAccountSessions(ctx context.Context, accountID, revokedAt string) (int, error) {
	if strings.TrimSpace(accountID) == "" {
		return 0, errors.New("repositorio de sesiones: revocar las sesiones de una cuenta requiere la cuenta")
	}
	if err := requireCanonicalInstant("el instante de revocación", revokedAt); err != nil {
		return 0, err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("repositorio de sesiones: abrir la revocación de la cuenta: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	result, err := tx.ExecContext(ctx, revokeAccountSessions, revokedAt, accountID)
	if err != nil {
		return 0, fmt.Errorf("repositorio de sesiones: revocar las sesiones de la cuenta: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("repositorio de sesiones: confirmar la revocación de la cuenta: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("repositorio de sesiones: confirmar la revocación de la cuenta: %w", err)
	}
	return int(affected), nil
}

// scanSession fills the entity from one stored row. revoked_at is read with
// COALESCE so a stored NULL becomes the empty string: the entity carries "not
// revoked" that way, and no caller has to translate a sql.NullString.
func scanSession(row scanner) (domain.Session, error) {
	var session domain.Session
	if err := row.Scan(
		&session.ID, &session.AccountID, &session.TokenHash,
		&session.CreatedAt, &session.ExpiresAt, &session.LastSeenAt, &session.RevokedAt,
	); err != nil {
		return domain.Session{}, err
	}
	return session, nil
}

// requireCanonicalInstant rejects an instant that is not already in the schema's
// stored form (UTC, millisecond precision, trailing Z).
//
// It matters because these columns are COMPARED AS TEXT: lexicographic order equals
// chronological order only when every writer normalized the zone and the precision, so
// a caller's '+02:00' or a fraction-less 'Z' instant would sort as another moment and
// silently keep a session alive (or expire a live one). The write paths of this file
// receive their instants as plain arguments rather than through an entity, so this is
// where the canonical shape is enforced.
func requireCanonicalInstant(label, value string) error {
	if !domain.IsCanonicalInstant(value) {
		return fmt.Errorf("repositorio de sesiones: %s no es un instante UTC canónico: %q", label, value)
	}
	return nil
}

// LoginAttemptsRepo is the SQLite adapter of the login backoff state (satisfied by
// domain.LoginAttemptStore). Its rows are the reason the gate survives a restart:
// the state lives in the file, not in a map of the process.
type LoginAttemptsRepo struct {
	db *sql.DB
}

// NewLoginAttemptsRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error.
func NewLoginAttemptsRepo(handle *sql.DB) (*LoginAttemptsRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de intentos de login: se requiere una conexión a la base")
	}
	return &LoginAttemptsRepo{db: handle}, nil
}

// LoadLoginAttempts returns the backoff state of the identifier. found=false means
// no failure is recorded for it, which the gate reads as "not throttled".
func (r *LoginAttemptsRepo) LoadLoginAttempts(ctx context.Context, identifier string) (domain.LoginAttempts, bool, error) {
	if strings.TrimSpace(identifier) == "" {
		return domain.LoginAttempts{}, false, errors.New("repositorio de intentos de login: se requiere el identificador")
	}

	attempts, err := scanLoginAttempts(r.db.QueryRowContext(ctx, loadLoginAttempts, identifier))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.LoginAttempts{}, false, nil
	}
	if err != nil {
		return domain.LoginAttempts{}, false, fmt.Errorf("repositorio de intentos de login: leer el estado: %w", err)
	}
	return attempts, true, nil
}

// RegisterLoginFailure counts one failure and returns the state after the write.
//
// The write and the read happen in one transaction: the upsert is the atomic
// increment, and the SELECT reads back what this transaction wrote (the write lock
// is held from the upsert on, so no concurrent failure can slip between them).
//
// denialThreshold is the gate's threshold: the adapter stamps denied_since when the
// counted failure reaches it and the row has no anchor yet. A threshold below one
// would mean "the first failure already denies", which is not a ladder — it is a
// programming error and is rejected before anything is written.
func (r *LoginAttemptsRepo) RegisterLoginFailure(ctx context.Context, identifier, failedAt string, denialThreshold int) (domain.LoginAttempts, error) {
	if strings.TrimSpace(identifier) == "" {
		return domain.LoginAttempts{}, errors.New("repositorio de intentos de login: contar un fallo requiere el identificador")
	}
	if err := requireCanonicalInstant("el instante del fallo", failedAt); err != nil {
		return domain.LoginAttempts{}, err
	}
	if denialThreshold < 1 {
		return domain.LoginAttempts{}, fmt.Errorf("repositorio de intentos de login: el umbral de denegación %d no es un conteo de fallos", denialThreshold)
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.LoginAttempts{}, fmt.Errorf("repositorio de intentos de login: abrir el conteo: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, registerLoginFailure, identifier, failedAt, failedAt, denialThreshold, failedAt, denialThreshold); err != nil {
		return domain.LoginAttempts{}, fmt.Errorf("repositorio de intentos de login: contar el fallo: %w", err)
	}

	attempts, err := scanLoginAttempts(tx.QueryRowContext(ctx, loadLoginAttempts, identifier))
	if err != nil {
		return domain.LoginAttempts{}, fmt.Errorf("repositorio de intentos de login: leer el estado contado: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return domain.LoginAttempts{}, fmt.Errorf("repositorio de intentos de login: confirmar el conteo: %w", err)
	}
	return attempts, nil
}

// ClearLoginAttempts forgets the identifier: the reset a successful login performs, and the
// operation an Owner-only tool (T1b) exposes so the owner can clear a sustained denial while
// the panel itself is blocked. It is the only exit from a throttle besides a successful
// login; nothing here expires by time.
func (r *LoginAttemptsRepo) ClearLoginAttempts(ctx context.Context, identifier string) error {
	if strings.TrimSpace(identifier) == "" {
		return errors.New("repositorio de intentos de login: se requiere el identificador")
	}

	if _, err := r.db.ExecContext(ctx, clearLoginAttempts, identifier); err != nil {
		return fmt.Errorf("repositorio de intentos de login: borrar el estado: %w", err)
	}
	return nil
}

// scanLoginAttempts fills the carrier from one stored row.
func scanLoginAttempts(row scanner) (domain.LoginAttempts, error) {
	var attempts domain.LoginAttempts
	if err := row.Scan(&attempts.Identifier, &attempts.Failures, &attempts.FirstFailedAt, &attempts.LastFailedAt, &attempts.DeniedSince); err != nil {
		return domain.LoginAttempts{}, err
	}
	return attempts, nil
}
