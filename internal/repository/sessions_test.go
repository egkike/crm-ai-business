package repository_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the persistence adapter of the panel's session and of the login
// backoff state (RF13, migration 9): the read that authenticates a request, the
// activity stamp, revocation, and the plaintext-token invariant.
//
// The adapters implement the domain ports, pinned here so a signature change breaks
// the build instead of the wiring.
var (
	_ domain.SessionStore      = (*repository.SessionsRepo)(nil)
	_ domain.LoginAttemptStore = (*repository.LoginAttemptsRepo)(nil)
)

// The canonical instants the session fixtures use. They are the schema's own shape
// (UTC, millisecond precision, trailing Z) because the adapter stores them verbatim
// and the read compares them as text.
const (
	// sessionNow is the request instant every read/scenario test resolves at.
	sessionNow = "2026-01-01T12:00:00.000Z"

	// sessionCreated is an hour before sessionNow; the session of a fresh login.
	sessionCreated = "2026-01-01T11:00:00.000Z"

	// sessionExpires is the absolute expiry of a 12-hour session opened at
	// sessionCreated (domain.SessionAbsoluteTTL).
	sessionExpires = "2026-01-01T23:00:00.000Z"

	// sessionLastSeen is a recent activity stamp, ten minutes before sessionNow.
	sessionLastSeen = "2026-01-01T11:50:00.000Z"

	// loginDenialThreshold is the failure count at which the adapter anchors the denial
	// episode. The gate passes its own auth.LoginFailureThreshold; the adapter never
	// hardcodes it, so this fixture states the number explicitly.
	loginDenialThreshold = 5

	// expiredCreatedAt and expiredExpiresAt are a session whose absolute window
	// closed a day before sessionNow — the row an old login leaves behind.
	expiredCreatedAt = "2025-12-30T10:00:00.000Z"
	expiredExpiresAt = "2025-12-31T10:00:00.000Z"
)

// hashToken is the panel's token hash: the hex SHA-256 digest, which is what the
// browser's token becomes before it reaches the store.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// newSessionsOf wires the session adapter over handle.
func newSessionsOf(t *testing.T, handle *sql.DB) *repository.SessionsRepo {
	t.Helper()
	repo, err := repository.NewSessionsRepo(handle)
	if err != nil {
		t.Fatalf("NewSessionsRepo() error inesperado: %v", err)
	}
	return repo
}

// newLoginAttemptsOf wires the backoff adapter over handle.
func newLoginAttemptsOf(t *testing.T, handle *sql.DB) *repository.LoginAttemptsRepo {
	t.Helper()
	repo, err := repository.NewLoginAttemptsRepo(handle)
	if err != nil {
		t.Fatalf("NewLoginAttemptsRepo() error inesperado: %v", err)
	}
	return repo
}

// sessionFixture builds a valid session entity for accountID and token.
func sessionFixture(id, accountID, token, createdAt, expiresAt, lastSeen string) domain.Session {
	return domain.Session{
		ID:         id,
		AccountID:  accountID,
		TokenHash:  hashToken(token),
		CreatedAt:  createdAt,
		ExpiresAt:  expiresAt,
		LastSeenAt: lastSeen,
	}
}

// TestNewSessionReposRejectNilHandle pins the fail-closed construction rule of both
// adapters: a nil handle is a wiring error, not an empty database.
func TestNewSessionReposRejectNilHandle(t *testing.T) {
	if repo, err := repository.NewSessionsRepo(nil); err == nil {
		t.Fatalf("NewSessionsRepo(nil) debía fallar (fail-closed): %+v", repo)
	}
	if repo, err := repository.NewLoginAttemptsRepo(nil); err == nil {
		t.Fatalf("NewLoginAttemptsRepo(nil) debía fallar (fail-closed): %+v", repo)
	}
}

// TestCreateAndFindSession pins the round trip every authenticated request depends
// on: the session is stored as given and resolved by the hash of its token.
//
// The unknown hash answers found=false instead of an error: a cookie that names no
// session is an unauthenticated request, not a failure of the backend.
func TestCreateAndFindSession(t *testing.T) {
	handle := openDB(t)
	sessions := newSessionsOf(t, handle)
	ctx := context.Background()
	accountID := uuid(701)
	seedAccount(t, handle, account{id: accountID, email: "duenia@example.com", role: "owner", active: true, name: "Dueña"})

	session := sessionFixture(uuid(702), accountID, "token-de-la-duenia", sessionCreated, sessionExpires, sessionLastSeen)
	if err := session.Validate(); err != nil {
		t.Fatalf("la fixture de sesión no valida: %v", err)
	}
	stored, err := sessions.CreateSession(ctx, session)
	if err != nil {
		t.Fatalf("CreateSession() error inesperado: %v", err)
	}
	if stored.ID != session.ID || stored.TokenHash != session.TokenHash {
		t.Fatalf("sesión guardada = %+v, se esperaba %+v", stored, session)
	}
	if stored.Revoked() {
		t.Fatalf("una sesión recién creada no puede estar revocada: %+v", stored)
	}

	found, ok, err := sessions.FindSessionByTokenHash(ctx, hashToken("token-de-la-duenia"), sessionNow)
	if err != nil {
		t.Fatalf("FindSessionByTokenHash() error inesperado: %v", err)
	}
	if !ok {
		t.Fatal("FindSessionByTokenHash() no encontró la sesión recién creada")
	}
	if found.ID != session.ID || found.AccountID != accountID {
		t.Fatalf("sesión resuelta = %+v, se esperaba %+v", found, session)
	}
	if found.LastSeenAt != sessionLastSeen {
		t.Fatalf("last_seen_at = %q, se esperaba %q", found.LastSeenAt, sessionLastSeen)
	}

	if _, ok, err := sessions.FindSessionByTokenHash(ctx, hashToken("token-de-otra-persona"), sessionNow); err != nil {
		t.Fatalf("FindSessionByTokenHash() con un hash desconocido: %v", err)
	} else if ok {
		t.Fatal("FindSessionByTokenHash() encontró una sesión para un token desconocido")
	}
}

// TestSessionReadExcludesRevokedAndExpired pins the two rejections the read owns
// (RF13): a revoked session and one past its absolute expiry never authenticate a
// request, and neither is reported as an error.
//
// Inactivity is deliberately NOT here: last_seen_at comes back and
// domain.Session.ActiveAt decides, so the rule has a single owner.
func TestSessionReadExcludesRevokedAndExpired(t *testing.T) {
	handle := openDB(t)
	sessions := newSessionsOf(t, handle)
	ctx := context.Background()
	accountID := uuid(703)
	seedAccount(t, handle, account{id: accountID, email: "staff@example.com", role: "staff", active: true, name: "Staff"})

	t.Run("una sesión revocada no se resuelve", func(t *testing.T) {
		if _, err := sessions.CreateSession(ctx, sessionFixture(uuid(704), accountID, "token-revocado",
			sessionCreated, sessionExpires, sessionLastSeen)); err != nil {
			t.Fatalf("CreateSession() error inesperado: %v", err)
		}
		revoked, err := sessions.RevokeSession(ctx, uuid(704), sessionNow)
		if err != nil {
			t.Fatalf("RevokeSession() error inesperado: %v", err)
		}
		if !revoked {
			t.Fatal("RevokeSession() debía revocar la sesión activa")
		}
		if again, err := sessions.RevokeSession(ctx, uuid(704), sessionNow); err != nil {
			t.Fatalf("RevokeSession() repetido: %v", err)
		} else if again {
			t.Fatal("RevokeSession() debía responder false al revocar dos veces")
		}
		if _, ok, err := sessions.FindSessionByTokenHash(ctx, hashToken("token-revocado"), sessionNow); err != nil {
			t.Fatalf("FindSessionByTokenHash() error inesperado: %v", err)
		} else if ok {
			t.Fatal("FindSessionByTokenHash() resolvió una sesión revocada")
		}
	})

	t.Run("una sesión expirada no se resuelve", func(t *testing.T) {
		expired := sessionFixture(uuid(705), accountID, "token-vencido", expiredCreatedAt, expiredExpiresAt, expiredCreatedAt)
		if err := expired.Validate(); err != nil {
			t.Fatalf("la fixture expirada debe ser válida (expiró por el paso del tiempo, no por su forma): %v", err)
		}
		if _, err := sessions.CreateSession(ctx, expired); err != nil {
			t.Fatalf("CreateSession() error inesperado: %v", err)
		}
		if _, ok, err := sessions.FindSessionByTokenHash(ctx, hashToken("token-vencido"), sessionNow); err != nil {
			t.Fatalf("FindSessionByTokenHash() error inesperado: %v", err)
		} else if ok {
			t.Fatal("FindSessionByTokenHash() resolvió una sesión vencida por expires_at")
		}

		// El límite exacto: una sesión que expira EN el instante de la petición ya no
		// autentica (la validez es `now < expires_at`), que es lo que evita una sesión
		// con un milisegundo de vida en cada extremo de la ventana.
		if _, err := sessions.CreateSession(ctx, sessionFixture(uuid(707), accountID, "token-al-limite",
			sessionCreated, sessionNow, sessionLastSeen)); err != nil {
			t.Fatalf("CreateSession() error inesperado: %v", err)
		}
		if _, ok, err := sessions.FindSessionByTokenHash(ctx, hashToken("token-al-limite"), sessionNow); err != nil {
			t.Fatalf("FindSessionByTokenHash() error inesperado: %v", err)
		} else if ok {
			t.Fatal("FindSessionByTokenHash() resolvió una sesión en su instante exacto de expiración")
		}
	})

	t.Run("una sesión de una cuenta desactivada no se resuelve", func(t *testing.T) {
		if _, err := sessions.CreateSession(ctx, sessionFixture(uuid(706), accountID, "token-desactivado",
			sessionCreated, sessionExpires, sessionLastSeen)); err != nil {
			t.Fatalf("CreateSession() error inesperado: %v", err)
		}
		if _, ok, err := sessions.FindSessionByTokenHash(ctx, hashToken("token-desactivado"), sessionNow); err != nil {
			t.Fatalf("FindSessionByTokenHash() error inesperado: %v", err)
		} else if !ok {
			t.Fatal("la sesión debía encontrarse mientras la cuenta está activa")
		}
		if _, err := handle.Exec(`UPDATE accounts SET is_active = 0 WHERE id = ?`, accountID); err != nil {
			t.Fatalf("desactivar la cuenta: %v", err)
		}
		if _, ok, err := sessions.FindSessionByTokenHash(ctx, hashToken("token-desactivado"), sessionNow); err != nil {
			t.Fatalf("FindSessionByTokenHash() error inesperado: %v", err)
		} else if ok {
			t.Fatal("RF13: la sesión de una cuenta desactivada debe quedar revocada en el próximo request")
		}
	})
}

// TestTouchSession pins the activity stamp: it moves last_seen_at forward for an
// active session, and reports false for a session that is no longer active (the
// caller then treats the request as unauthenticated).
func TestTouchSession(t *testing.T) {
	handle := openDB(t)
	sessions := newSessionsOf(t, handle)
	ctx := context.Background()
	accountID := uuid(710)
	seedAccount(t, handle, account{id: accountID, email: "admin@example.com", role: "admin", active: true, name: "Admin"})

	if _, err := sessions.CreateSession(ctx, sessionFixture(uuid(711), accountID, "token-activo",
		sessionCreated, sessionExpires, sessionCreated)); err != nil {
		t.Fatalf("CreateSession() error inesperado: %v", err)
	}

	touchedAt := "2026-01-01T11:59:00.000Z"
	if ok, err := sessions.TouchSession(ctx, uuid(711), touchedAt); err != nil {
		t.Fatalf("TouchSession() error inesperado: %v", err)
	} else if !ok {
		t.Fatal("TouchSession() debía tocar la sesión activa")
	}
	found, ok, err := sessions.FindSessionByTokenHash(ctx, hashToken("token-activo"), sessionNow)
	if err != nil {
		t.Fatalf("FindSessionByTokenHash() error inesperado: %v", err)
	}
	if !ok {
		t.Fatal("FindSessionByTokenHash() no encontró la sesión tocada")
	}
	if found.LastSeenAt != touchedAt {
		t.Fatalf("last_seen_at = %q, se esperaba %q", found.LastSeenAt, touchedAt)
	}

	if ok, err := sessions.TouchSession(ctx, uuid(999), touchedAt); err != nil {
		t.Fatalf("TouchSession() con un id desconocido: %v", err)
	} else if ok {
		t.Fatal("TouchSession() no puede tocar una sesión que no existe")
	}

	if _, err := sessions.RevokeSession(ctx, uuid(711), sessionNow); err != nil {
		t.Fatalf("RevokeSession() error inesperado: %v", err)
	}
	if ok, err := sessions.TouchSession(ctx, uuid(711), sessionNow); err != nil {
		t.Fatalf("TouchSession() sobre una sesión revocada: %v", err)
	} else if ok {
		t.Fatal("TouchSession() no puede tocar una sesión revocada")
	}
}

// TestTouchSessionDoesNotMoveLastSeenBackwards pins R3-3: the activity stamp is
// MONOTONIC. Two requests of the same browser can reach the panel out of order, and a
// stale instant that overwrote last_seen_at would rewind the inactivity window the
// panel authenticates with (an idle session looking fresh, or a fresh one looking
// idle). An older — or equal — instant is a no-op.
//
// It is a no-op and NOT an unauthenticated request: the port reserves found=false for
// "there is no active session any more", so a stale clock must still answer true.
func TestTouchSessionDoesNotMoveLastSeenBackwards(t *testing.T) {
	handle := openDB(t)
	sessions := newSessionsOf(t, handle)
	ctx := context.Background()
	accountID := uuid(712)
	seedAccount(t, handle, account{id: accountID, email: "monotonia@example.com", role: "staff", active: true, name: "Staff"})

	stored := "2026-01-01T11:50:00.000Z"
	if _, err := sessions.CreateSession(ctx, sessionFixture(uuid(713), accountID, "token-monotono",
		sessionCreated, sessionExpires, stored)); err != nil {
		t.Fatalf("CreateSession() error inesperado: %v", err)
	}

	// readSeen answers the stored last_seen_at through the public read.
	readSeen := func(t *testing.T) string {
		t.Helper()
		found, ok, err := sessions.FindSessionByTokenHash(ctx, hashToken("token-monotono"), sessionNow)
		if err != nil {
			t.Fatalf("FindSessionByTokenHash() error inesperado: %v", err)
		}
		if !ok {
			t.Fatal("la sesión debía seguir activa")
		}
		return found.LastSeenAt
	}

	for _, earlier := range []string{"2026-01-01T11:45:00.000Z", stored} {
		ok, err := sessions.TouchSession(ctx, uuid(713), earlier)
		if err != nil {
			t.Fatalf("TouchSession(%q) error inesperado: %v", earlier, err)
		}
		if !ok {
			t.Fatalf("TouchSession(%q) respondió que la sesión no está activa: un instante viejo no desautentica", earlier)
		}
		if got := readSeen(t); got != stored {
			t.Fatalf("last_seen_at = %q tras tocar con %q, se esperaba que siguiera en %q", got, earlier, stored)
		}
	}

	newer := "2026-01-01T11:59:00.000Z"
	if ok, err := sessions.TouchSession(ctx, uuid(713), newer); err != nil {
		t.Fatalf("TouchSession(%q) error inesperado: %v", newer, err)
	} else if !ok {
		t.Fatalf("TouchSession(%q) debía tocar la sesión activa", newer)
	}
	if got := readSeen(t); got != newer {
		t.Fatalf("last_seen_at = %q tras tocar con un instante posterior, se esperaba %q", got, newer)
	}
}

// TestRevokeAccountSessions pins the RF13 operation the role matrix needs: every
// active session of ONE account is revoked, the count says how many were, and no
// other account is touched.
func TestRevokeAccountSessions(t *testing.T) {
	handle := openDB(t)
	sessions := newSessionsOf(t, handle)
	ctx := context.Background()
	departedID, otherID := uuid(720), uuid(721)
	seedAccount(t, handle, account{id: departedID, email: "sale@example.com", role: "staff", active: true, name: "Sale"})
	seedAccount(t, handle, account{id: otherID, email: "queda@example.com", role: "staff", active: true, name: "Queda"})

	for i, token := range []string{"token-sale-1", "token-sale-2"} {
		if _, err := sessions.CreateSession(ctx, sessionFixture(uuid(730+i), departedID, token,
			sessionCreated, sessionExpires, sessionLastSeen)); err != nil {
			t.Fatalf("CreateSession() error inesperado: %v", err)
		}
	}
	if _, err := sessions.CreateSession(ctx, sessionFixture(uuid(732), otherID, "token-que-queda",
		sessionCreated, sessionExpires, sessionLastSeen)); err != nil {
		t.Fatalf("CreateSession() error inesperado: %v", err)
	}

	revoked, err := sessions.RevokeAccountSessions(ctx, departedID, sessionNow)
	if err != nil {
		t.Fatalf("RevokeAccountSessions() error inesperado: %v", err)
	}
	if revoked != 2 {
		t.Fatalf("RevokeAccountSessions() revocó %d sesiones, se esperaban las 2 de la cuenta", revoked)
	}
	for _, token := range []string{"token-sale-1", "token-sale-2"} {
		if _, ok, err := sessions.FindSessionByTokenHash(ctx, hashToken(token), sessionNow); err != nil {
			t.Fatalf("FindSessionByTokenHash() error inesperado: %v", err)
		} else if ok {
			t.Fatalf("la sesión %q de la cuenta revocada sigue activa", token)
		}
	}
	if _, ok, err := sessions.FindSessionByTokenHash(ctx, hashToken("token-que-queda"), sessionNow); err != nil {
		t.Fatalf("FindSessionByTokenHash() error inesperado: %v", err)
	} else if !ok {
		t.Fatal("revocar las sesiones de una cuenta tocó las de otra")
	}

	if revoked, err := sessions.RevokeAccountSessions(ctx, departedID, sessionNow); err != nil {
		t.Fatalf("RevokeAccountSessions() repetido: %v", err)
	} else if revoked != 0 {
		t.Fatalf("RevokeAccountSessions() repetido revocó %d sesiones, se esperaba 0 (ya no queda ninguna activa)", revoked)
	}
}

// TestSessionStoresOnlyTheTokenHash is the AGENTS.md secrets invariant at the
// storage boundary: the plaintext token appears in NO column of the row, and the
// column that does exist holds exactly its hash.
func TestSessionStoresOnlyTheTokenHash(t *testing.T) {
	handle := openDB(t)
	sessions := newSessionsOf(t, handle)
	ctx := context.Background()
	accountID := uuid(740)
	seedAccount(t, handle, account{id: accountID, email: "duenia@example.com", role: "owner", active: true, name: "Dueña"})

	const plaintext = "token-en-claro-que-nunca-se-guarda"
	if _, err := sessions.CreateSession(ctx, sessionFixture(uuid(741), accountID, plaintext,
		sessionCreated, sessionExpires, sessionLastSeen)); err != nil {
		t.Fatalf("CreateSession() error inesperado: %v", err)
	}

	var id, storedAccount, tokenHash, createdAt, expiresAt, lastSeenAt, revokedAt string
	if err := handle.QueryRow(
		`SELECT id, account_id, token_hash, created_at, expires_at, last_seen_at, COALESCE(revoked_at, '') FROM sessions WHERE id = ?`,
		uuid(741),
	).Scan(&id, &storedAccount, &tokenHash, &createdAt, &expiresAt, &lastSeenAt, &revokedAt); err != nil {
		t.Fatalf("leer la fila guardada: %v", err)
	}

	for name, value := range map[string]string{
		"id": id, "account_id": storedAccount, "token_hash": tokenHash,
		"created_at": createdAt, "expires_at": expiresAt,
		"last_seen_at": lastSeenAt, "revoked_at": revokedAt,
	} {
		if strings.Contains(value, plaintext) {
			t.Fatalf("la columna %q guarda el token en claro: %q", name, value)
		}
	}
	if tokenHash != hashToken(plaintext) {
		t.Fatalf("token_hash = %q, se esperaba el hash %q del token", tokenHash, hashToken(plaintext))
	}
}

// TestRegisterLoginFailureCounts pins the backoff store's write: the counter
// advances one per failure (an upsert, not a read-then-write), the instant travels
// with it, no denial episode is anchored below the threshold, and clearing forgets the
// identifier (a successful login).
func TestRegisterLoginFailureCounts(t *testing.T) {
	handle := openDB(t)
	attempts := newLoginAttemptsOf(t, handle)
	ctx := context.Background()
	const identifier = "duenia@example.com"

	if _, found, err := attempts.LoadLoginAttempts(ctx, identifier); err != nil {
		t.Fatalf("LoadLoginAttempts() error inesperado: %v", err)
	} else if found {
		t.Fatal("un identificador sin intentos no puede tener estado guardado")
	}

	firstAt := "2026-01-01T10:00:00.000Z"
	secondAt := "2026-01-01T10:00:30.000Z"
	first, err := attempts.RegisterLoginFailure(ctx, identifier, firstAt, loginDenialThreshold)
	if err != nil {
		t.Fatalf("RegisterLoginFailure() error inesperado: %v", err)
	}
	if first.Failures != 1 || first.LastFailedAt != firstAt {
		t.Fatalf("estado tras el primer fallo = %+v, se esperaba 1 fallo en %q", first, firstAt)
	}
	if first.DeniedSince != "" {
		t.Fatalf("denied_since tras el primer fallo = %q, se esperaba vacío (bajo el umbral)", first.DeniedSince)
	}
	second, err := attempts.RegisterLoginFailure(ctx, identifier, secondAt, loginDenialThreshold)
	if err != nil {
		t.Fatalf("RegisterLoginFailure() error inesperado: %v", err)
	}
	if second.Failures != 2 || second.LastFailedAt != secondAt {
		t.Fatalf("estado tras el segundo fallo = %+v, se esperaba 2 fallos en %q", second, secondAt)
	}
	if second.DeniedSince != "" {
		t.Fatalf("denied_since tras el segundo fallo = %q, se esperaba vacío (bajo el umbral)", second.DeniedSince)
	}

	loaded, found, err := attempts.LoadLoginAttempts(ctx, identifier)
	if err != nil {
		t.Fatalf("LoadLoginAttempts() error inesperado: %v", err)
	}
	if !found || loaded.Failures != 2 || loaded.LastFailedAt != secondAt {
		t.Fatalf("estado leído = %+v (found=%v), se esperaban 2 fallos en %q", loaded, found, secondAt)
	}
	if loaded.DeniedSince != "" {
		t.Fatalf("estado leído con denied_since = %q, se esperaba vacío", loaded.DeniedSince)
	}

	if err := attempts.ClearLoginAttempts(ctx, identifier); err != nil {
		t.Fatalf("ClearLoginAttempts() error inesperado: %v", err)
	}
	if _, found, err := attempts.LoadLoginAttempts(ctx, identifier); err != nil {
		t.Fatalf("LoadLoginAttempts() error inesperado: %v", err)
	} else if found {
		t.Fatal("ClearLoginAttempts() debía olvidar el identificador (login exitoso)")
	}
}

// TestSessionAdapterRefusesANonCanonicalInstant pins the fail-closed input rule of the
// write paths: the instants of this adapter are compared as TEXT, so one that is not in
// the stored shape (offset, other precision, empty) is rejected instead of being stored
// and later compared as a different moment — which would silently keep a session alive
// past its expiry or end one early.
func TestSessionAdapterRefusesANonCanonicalInstant(t *testing.T) {
	handle := openDB(t)
	sessions := newSessionsOf(t, handle)
	attempts := newLoginAttemptsOf(t, handle)
	ctx := context.Background()
	accountID := uuid(750)
	seedAccount(t, handle, account{id: accountID, email: "duenia@example.com", role: "owner", active: true, name: "Dueña"})

	session := sessionFixture(uuid(751), accountID, "token-canonico", sessionCreated, sessionExpires, sessionLastSeen)
	if _, err := sessions.CreateSession(ctx, session); err != nil {
		t.Fatalf("CreateSession() error inesperado: %v", err)
	}

	for _, wrong := range []string{"2026-01-01T12:00:00Z", "2026-01-01T12:00:00+02:00", "2026-01-01T12:00:00.000", ""} {
		if _, _, err := sessions.FindSessionByTokenHash(ctx, session.TokenHash, wrong); err == nil {
			t.Fatalf("FindSessionByTokenHash() aceptó el instante no canónico %q", wrong)
		}
		if _, err := sessions.TouchSession(ctx, session.ID, wrong); err == nil {
			t.Fatalf("TouchSession() aceptó el instante no canónico %q", wrong)
		}
		if _, err := sessions.RevokeSession(ctx, session.ID, wrong); err == nil {
			t.Fatalf("RevokeSession() aceptó el instante no canónico %q", wrong)
		}
		if _, err := sessions.RevokeAccountSessions(ctx, accountID, wrong); err == nil {
			t.Fatalf("RevokeAccountSessions() aceptó el instante no canónico %q", wrong)
		}
		if _, err := attempts.RegisterLoginFailure(ctx, "duenia@example.com", wrong, loginDenialThreshold); err == nil {
			t.Fatalf("RegisterLoginFailure() aceptó el instante no canónico %q", wrong)
		}
	}

	// Nada de lo rechazado se escribió: la sesión sigue activa con su ventana original.
	found, ok, err := sessions.FindSessionByTokenHash(ctx, session.TokenHash, sessionNow)
	if err != nil {
		t.Fatalf("FindSessionByTokenHash() error inesperado: %v", err)
	}
	if !ok {
		t.Fatal("la sesión debía seguir activa: los rechazos no pueden escribir")
	}
	if found.LastSeenAt != sessionLastSeen || found.Revoked() {
		t.Fatalf("la sesión cambió pese al rechazo: %+v", found)
	}
}

// TestCreateSessionRefusesANonCanonicalInstant closes the one write path of this
// adapter that relied on the caller's Validate instead of gating the instant
// itself: an offset-carrying timestamp compares as text, so it would be stored as
// a different moment than it means. Nothing is written on rejection.
func TestCreateSessionRefusesANonCanonicalInstant(t *testing.T) {
	handle := openDB(t)
	sessions := newSessionsOf(t, handle)
	ctx := context.Background()
	accountID := uuid(770)
	seedAccount(t, handle, account{id: accountID, email: "duenia-instant@example.com", role: "owner", active: true, name: "Dueña"})

	for _, wrong := range []string{"2026-01-01T12:00:00Z", "2026-01-01T12:00:00+02:00", "2026-01-01T12:00:00.000", ""} {
		cases := map[string]domain.Session{
			"created_at":   sessionFixture(uuid(771), accountID, "token-created-instant", wrong, sessionExpires, sessionLastSeen),
			"expires_at":   sessionFixture(uuid(772), accountID, "token-expires-instant", sessionCreated, wrong, sessionLastSeen),
			"last_seen_at": sessionFixture(uuid(773), accountID, "token-seen-instant", sessionCreated, sessionExpires, wrong),
		}
		for field, session := range cases {
			if _, err := sessions.CreateSession(ctx, session); err == nil {
				t.Fatalf("CreateSession() aceptó %s no canónico %q", field, wrong)
			}
			if _, found, err := sessions.FindSessionByTokenHash(ctx, session.TokenHash, sessionCreated); err != nil || found {
				t.Fatalf("CreateSession() con %s no canónico %q escribió una fila (found=%v, err=%v)", field, wrong, found, err)
			}
		}
	}
}

// TestCreateSessionRefusesAnAlreadyRevokedSession pins R3-1: a session that arrives with
// a revocation instant is REJECTED, never inserted. The insert writes no revoked_at, so
// accepting it would store an active row while the caller believed it had stored a
// revoked one — a credential the operator thinks is gone and the panel still honours.
func TestCreateSessionRefusesAnAlreadyRevokedSession(t *testing.T) {
	handle := openDB(t)
	sessions := newSessionsOf(t, handle)
	ctx := context.Background()
	accountID := uuid(714)
	seedAccount(t, handle, account{id: accountID, email: "revocada-al-nacer@example.com", role: "admin", active: true, name: "Admin"})

	revokedOnArrival := sessionFixture(uuid(715), accountID, "token-nace-revocado",
		sessionCreated, sessionExpires, sessionLastSeen)
	revokedOnArrival.RevokedAt = sessionNow
	if err := revokedOnArrival.Validate(); err != nil {
		t.Fatalf("la fixture debe validar (revocada después de crearse): %v", err)
	}

	if _, err := sessions.CreateSession(ctx, revokedOnArrival); err == nil {
		t.Fatal("CreateSession() aceptó una sesión con revoked_at no vacío: la fila quedaría activa aunque el llamador la creyó revocada")
	}
	if rows := countSessions(t, handle); rows != 0 {
		t.Fatalf("sessions tiene %d filas tras rechazar la creación, se esperaba 0", rows)
	}
}

// countSessions is how many session rows the database holds right now. It reads the
// table (not the adapter) because the point is what was WRITTEN, not what a read
// returns.
func countSessions(t *testing.T, handle *sql.DB) int {
	t.Helper()
	var rows int
	if err := handle.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&rows); err != nil {
		t.Fatalf("contar las sesiones guardadas: %v", err)
	}
	return rows
}

// TestRegisterLoginFailureAnchorsTheDenialOnce pins the write the gate's sustained-denial
// report rests on: denied_since stays empty below the threshold, is stamped with the
// instant of the failure that REACHES it, is never moved afterwards (not later by a new
// failure, and not earlier by re-stamping), and the counter never restarts — restarting it
// would hand an attacker a fresh ladder and raise the sustained guess rate (the regression
// the R4-001 validator rejected). Only a successful login — or the operator's explicit
// ClearLoginAttempts — clears the row.
func TestRegisterLoginFailureAnchorsTheDenialOnce(t *testing.T) {
	handle := openDB(t)
	attempts := newLoginAttemptsOf(t, handle)
	ctx := context.Background()
	identifier := "duenia-anclaje@example.com"

	// Fallos 1..4: no hay episodio de denegación todavía, y el primer instante no se mueve.
	firstAt := "2026-01-01T12:00:00.000Z"
	for failure := 1; failure < loginDenialThreshold; failure++ {
		at := "2026-01-01T12:00:0" + strconv.Itoa(failure-1) + ".000Z"
		state, err := attempts.RegisterLoginFailure(ctx, identifier, at, loginDenialThreshold)
		if err != nil {
			t.Fatalf("RegisterLoginFailure() error inesperado: %v", err)
		}
		if state.DeniedSince != "" {
			t.Fatalf("denied_since tras %d fallos = %q, se esperaba vacío", failure, state.DeniedSince)
		}
		if state.Failures != failure {
			t.Fatalf("failures tras el fallo %d = %d", failure, state.Failures)
		}
	}

	// El fallo que ALCANZA el umbral ancla el episodio a su propio instante.
	anchoredAt := "2026-01-01T12:00:04.000Z"
	anchored, err := attempts.RegisterLoginFailure(ctx, identifier, anchoredAt, loginDenialThreshold)
	if err != nil {
		t.Fatalf("RegisterLoginFailure() error inesperado: %v", err)
	}
	if anchored.Failures != loginDenialThreshold {
		t.Fatalf("failures al alcanzar el umbral = %d, se esperaba %d", anchored.Failures, loginDenialThreshold)
	}
	if anchored.DeniedSince != anchoredAt {
		t.Fatalf("denied_since al alcanzar el umbral = %q, se esperaba %q", anchored.DeniedSince, anchoredAt)
	}

	// Un fallo muy posterior (más de quince minutos después) NO vuelve a anclar: es el
	// anclaje el que hace que el aviso de denegación sostenida no se pueda postergar.
	laterAt := "2026-01-01T12:40:00.000Z"
	later, err := attempts.RegisterLoginFailure(ctx, identifier, laterAt, loginDenialThreshold)
	if err != nil {
		t.Fatalf("RegisterLoginFailure() error inesperado: %v", err)
	}
	if later.DeniedSince != anchoredAt {
		t.Fatalf("denied_since tras un fallo posterior = %q, se esperaba el anclaje original %q", later.DeniedSince, anchoredAt)
	}
	if later.Failures != loginDenialThreshold+1 {
		t.Fatalf("failures tras un fallo posterior = %d, se esperaba %d (el contador no se reinicia)", later.Failures, loginDenialThreshold+1)
	}
	if later.FirstFailedAt != firstAt {
		t.Fatalf("first_failed_at = %q, se esperaba el del primer fallo %q (nunca se reinicia)", later.FirstFailedAt, firstAt)
	}

	stored, found, err := attempts.LoadLoginAttempts(ctx, identifier)
	if err != nil {
		t.Fatalf("LoadLoginAttempts() error inesperado: %v", err)
	}
	if !found || stored.DeniedSince != anchoredAt {
		t.Fatalf("estado guardado = %+v (found=%v), se esperaba denied_since %q", stored, found, anchoredAt)
	}

	// El login exitoso borra todo, anclaje incluido.
	if err := attempts.ClearLoginAttempts(ctx, identifier); err != nil {
		t.Fatalf("ClearLoginAttempts() error inesperado: %v", err)
	}
	if _, found, err := attempts.LoadLoginAttempts(ctx, identifier); err != nil {
		t.Fatalf("LoadLoginAttempts() error inesperado: %v", err)
	} else if found {
		t.Fatal("ClearLoginAttempts() debía olvidar el identificador (login exitoso)")
	}
}

// TestRegisterLoginFailureRefusesAThresholdBelowOne pins the fail-closed input rule of the
// new argument: a threshold of zero would mean "the first failure already denies", which
// is not a ladder, and it is rejected before anything is written.
func TestRegisterLoginFailureRefusesAThresholdBelowOne(t *testing.T) {
	handle := openDB(t)
	attempts := newLoginAttemptsOf(t, handle)
	ctx := context.Background()
	identifier := "duenia-umbral@example.com"

	for _, threshold := range []int{0, -1} {
		if _, err := attempts.RegisterLoginFailure(ctx, identifier, "2026-01-01T12:00:00.000Z", threshold); err == nil {
			t.Fatalf("RegisterLoginFailure() aceptó el umbral %d", threshold)
		}
	}
	if _, found, err := attempts.LoadLoginAttempts(ctx, identifier); err != nil {
		t.Fatalf("LoadLoginAttempts() error inesperado: %v", err)
	} else if found {
		t.Fatal("un umbral rechazado no puede escribir estado")
	}
}

// TestCreateSessionRefusesARevokedAtThatIsNotAnInstant pins the second half of R3-1: the
// entity trims first, so a whitespace-only value reads as "not revoked". Storing it would
// leave a session active that the caller may have meant to hand over revoked, and this
// file gates every other instant it writes.
func TestCreateSessionRefusesARevokedAtThatIsNotAnInstant(t *testing.T) {
	for _, spelling := range []string{" ", "   ", "ayer"} {
		t.Run(spelling, func(t *testing.T) {
			handle := openDB(t)
			sessions := newSessionsOf(t, handle)
			seedAccount(t, handle, account{id: uuid(910), email: "admin@example.com", role: "admin", active: true, name: "Admin"})
			before := countSessions(t, handle)

			session := sessionFixture(uuid(911), uuid(910), "token-revocado-raro", sessionCreated, sessionExpires, sessionCreated)
			session.RevokedAt = spelling
			if _, err := sessions.CreateSession(t.Context(), session); err == nil {
				t.Fatalf("CreateSession() aceptó revoked_at = %q; debía rechazarlo", spelling)
			}
			if after := countSessions(t, handle); after != before {
				t.Fatalf("sessions tiene %d filas tras el rechazo, se esperaba %d", after, before)
			}
		})
	}
}

// TestTouchSessionDoesNotReportAnExpiredSessionAsActive pins the other half of the port
// contract: "found=false means there is no ACTIVE session any more". A session can pass
// its absolute expiry between the read and the touch, and the panel must not answer that
// request as live nor keep writing usage onto a dead row.
func TestTouchSessionDoesNotReportAnExpiredSessionAsActive(t *testing.T) {
	handle := openDB(t)
	sessions := newSessionsOf(t, handle)
	seedAccount(t, handle, account{id: uuid(920), email: "admin@example.com", role: "admin", active: true, name: "Admin"})

	const (
		created  = "2026-01-01T10:00:00.000Z"
		expires  = "2026-01-01T11:00:00.000Z"
		lastSeen = "2026-01-01T10:30:00.000Z"
	)
	if _, err := sessions.CreateSession(t.Context(), sessionFixture(uuid(921), uuid(920), "token-vencido", created, expires, lastSeen)); err != nil {
		t.Fatalf("CreateSession() error inesperado: %v", err)
	}

	// Exactly at expiry: excluded, like the read that authenticates requests.
	found, err := sessions.TouchSession(t.Context(), uuid(921), expires)
	if err != nil {
		t.Fatalf("TouchSession() error inesperado: %v", err)
	}
	if found {
		t.Fatal("TouchSession() informó viva una sesión vencida")
	}
	var stored string
	if err := handle.QueryRow(`SELECT last_seen_at FROM sessions WHERE id = ?`, uuid(921)).Scan(&stored); err != nil {
		t.Fatalf("leer last_seen_at de la sesión vencida: %v", err)
	}
	if stored != lastSeen {
		t.Fatalf("se escribió actividad en una sesión vencida: last_seen_at = %q, se esperaba %q", stored, lastSeen)
	}
}
