package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// This file pins the panel's session entity and the login backoff carrier (RF13,
// internal/domain/session.go): the invariants Session.Validate enforces, and the three
// expiry decisions with their EXACT boundaries — which is what the persistence read
// deliberately does not decide (it returns last_seen_at so inactivity has one owner).
//
// The assertions are on the observable contract: whether Validate rejects, with which
// semantic code, and whether ActiveAt answers at the millisecond of the boundary.

// The canonical instants of the session fixtures: the shape the columns hold.
const (
	sessionFixtureCreated = "2026-01-01T11:00:00.000Z"
	sessionFixtureExpires = "2026-01-01T23:00:00.000Z"
	sessionFixtureSeen    = "2026-01-01T11:50:00.000Z"
	sessionFixtureRevoked = "2026-01-01T12:00:00.000Z"
)

// sessionThatIsActive builds a session that satisfies every invariant of the entity.
func sessionThatIsActive() Session {
	return Session{
		ID:         "11111111-1111-4111-8111-000000000001",
		AccountID:  "11111111-1111-4111-8111-000000000002",
		TokenHash:  strings.Repeat("a", 64),
		CreatedAt:  sessionFixtureCreated,
		ExpiresAt:  sessionFixtureExpires,
		LastSeenAt: sessionFixtureSeen,
	}
}

// assertInvalidSession rejects with a semantic failure of the session codes, so a test
// can never pass because of an unrelated error.
func assertInvalidSession(t *testing.T, err error) *SemanticError {
	t.Helper()
	var semantic *SemanticError
	if !errors.As(err, &semantic) {
		t.Fatalf("error = %v, se esperaba un *SemanticError", err)
	}
	if semantic.Code() != CodeInvalidSession {
		t.Fatalf("code = %q, se esperaba %q (mensaje: %s)", semantic.Code(), CodeInvalidSession, semantic.Message())
	}
	return semantic
}

// TestSessionValidateAcceptsAWellFormedSession pins the happy path, including a revoked
// session: revocation is a valid end state, not a malformed row.
func TestSessionValidateAcceptsAWellFormedSession(t *testing.T) {
	if err := sessionThatIsActive().Validate(); err != nil {
		t.Fatalf("Validate() rechazó una sesión válida: %v", err)
	}

	revoked := sessionThatIsActive()
	revoked.RevokedAt = sessionFixtureRevoked
	if err := revoked.Validate(); err != nil {
		t.Fatalf("Validate() rechazó una sesión revocada correctamente: %v", err)
	}
}

// TestSessionValidateRejectsBrokenSessions pins every invariant with its Spanish
// rejection: the entity, not the column, is what names what the caller has to fix.
func TestSessionValidateRejectsBrokenSessions(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(Session) Session
		fragment string
	}{
		{
			name:     "sin cuenta",
			mutate:   func(s Session) Session { s.AccountID = ""; return s },
			fragment: "cuenta",
		},
		{
			name:     "cuenta en blanco",
			mutate:   func(s Session) Session { s.AccountID = "   "; return s },
			fragment: "cuenta",
		},
		{
			name:     "sin hash de token",
			mutate:   func(s Session) Session { s.TokenHash = ""; return s },
			fragment: "hash del token",
		},
		{
			name:     "hash de token en blanco",
			mutate:   func(s Session) Session { s.TokenHash = "  "; return s },
			fragment: "hash del token",
		},
		{
			name:     "creación no canónica",
			mutate:   func(s Session) Session { s.CreatedAt = "2026-01-01T11:00:00Z"; return s },
			fragment: "creación",
		},
		{
			name:     "expiración no canónica",
			mutate:   func(s Session) Session { s.ExpiresAt = "2026-01-01T23:00:00+01:00"; return s },
			fragment: "expiración",
		},
		{
			name:     "expiración igual a la creación",
			mutate:   func(s Session) Session { s.ExpiresAt = sessionFixtureCreated; return s },
			fragment: "posterior a su creación",
		},
		{
			name:     "expiración anterior a la creación",
			mutate:   func(s Session) Session { s.ExpiresAt = "2026-01-01T10:59:59.999Z"; return s },
			fragment: "posterior a su creación",
		},
		{
			name:     "última actividad no canónica",
			mutate:   func(s Session) Session { s.LastSeenAt = "2026-01-01T11:50:00Z"; return s },
			fragment: "última actividad",
		},
		{
			name:     "última actividad anterior a la creación",
			mutate:   func(s Session) Session { s.LastSeenAt = "2026-01-01T10:59:59.999Z"; return s },
			fragment: "no puede ser anterior",
		},
		{
			name:     "revocación no canónica",
			mutate:   func(s Session) Session { s.RevokedAt = "2026-01-01T12:00:00Z"; return s },
			fragment: "revocación",
		},
		{
			name:     "revocación anterior a la creación",
			mutate:   func(s Session) Session { s.RevokedAt = "2026-01-01T10:59:59.999Z"; return s },
			fragment: "no puede ser anterior",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			semantic := assertInvalidSession(t, testCase.mutate(sessionThatIsActive()).Validate())
			if !strings.Contains(strings.ToLower(semantic.Message()), strings.ToLower(testCase.fragment)) {
				t.Fatalf("mensaje = %q, se esperaba que nombre %q", semantic.Message(), testCase.fragment)
			}
		})
	}
}

// TestSessionExpiredAtBoundary pins the absolute expiry at its exact millisecond: the
// session is valid while now < expires_at, so the expiry instant itself is over.
func TestSessionExpiredAtBoundary(t *testing.T) {
	session := sessionThatIsActive()

	if !session.ExpiredAt(sessionFixtureExpires) {
		t.Fatalf("ExpiredAt(%s) = false: la validez es now < expires_at, así que en el instante exacto ya expiró", sessionFixtureExpires)
	}
	if session.ExpiredAt("2026-01-01T22:59:59.999Z") {
		t.Fatal("ExpiredAt() dijo expirada un milisegundo antes de la expiración")
	}
	if !session.ExpiredAt("2026-01-01T23:00:00.001Z") {
		t.Fatal("ExpiredAt() no dijo expirada un milisegundo después de la expiración")
	}

	// El lector tolerante acepta otra forma del mismo instante: la decisión es sobre el
	// punto en el tiempo, no sobre cómo lo escribió el llamador.
	if !session.ExpiredAt("2026-01-01T23:00:00Z") {
		t.Fatal("ExpiredAt() no reconoció el instante de expiración escrito sin fracción")
	}
}

// TestSessionInactiveAtBoundary pins the inactivity window at its exact millisecond:
// SessionInactivityTTL of silence is already inactivity.
func TestSessionInactiveAtBoundary(t *testing.T) {
	session := sessionThatIsActive()

	if session.InactiveAt(sessionFixtureSeen) {
		t.Fatal("InactiveAt() dijo inactiva una sesión recién usada")
	}
	justBefore := time.Date(2026, time.January, 1, 12, 19, 59, 999_000_000, time.UTC).Format(InstantLayout)
	if session.InactiveAt(justBefore) {
		t.Fatalf("InactiveAt(%s) = true, se esperaba inactiva recién a los %s", justBefore, SessionInactivityTTL)
	}
	exactly := time.Date(2026, time.January, 1, 12, 20, 0, 0, time.UTC).Format(InstantLayout)
	if !session.InactiveAt(exactly) {
		t.Fatalf("InactiveAt(%s) = false, se esperaba inactiva a los %s exactos de silencio", exactly, SessionInactivityTTL)
	}
}

// TestSessionActiveAt pins the composed decision: all three rules at once, so a
// consumer that uses ActiveAt cannot forget one of them.
func TestSessionActiveAt(t *testing.T) {
	now := sessionFixtureSeen

	if !sessionThatIsActive().ActiveAt(now) {
		t.Fatal("una sesión vigente, sin revocar y con actividad reciente debe estar activa")
	}

	revoked := sessionThatIsActive()
	revoked.RevokedAt = sessionFixtureRevoked
	if revoked.ActiveAt(now) {
		t.Fatal("una sesión revocada no puede estar activa")
	}

	expired := sessionThatIsActive()
	expired.ExpiresAt = "2026-01-01T11:50:00.000Z"
	if expired.ActiveAt(sessionFixtureSeen) {
		t.Fatal("una sesión expirada no puede estar activa")
	}

	idle := sessionThatIsActive()
	idle.LastSeenAt = "2026-01-01T10:00:00.000Z"
	if idle.ActiveAt(sessionFixtureSeen) {
		t.Fatalf("una sesión con más de %s sin actividad no puede estar activa", SessionInactivityTTL)
	}
}

// TestSessionDecisionsFailClosed pins the fail-closed direction: a row whose instants
// cannot be read, or a caller that names no instant, is finished — never valid. The
// alternative turns a corrupt row into a permanent credential.
func TestSessionDecisionsFailClosed(t *testing.T) {
	corruptExpiry := sessionThatIsActive()
	corruptExpiry.ExpiresAt = "el martes"
	if !corruptExpiry.ExpiredAt(sessionFixtureSeen) {
		t.Fatal("ExpiredAt() con una expiración ilegible debía responder expirada")
	}
	if corruptExpiry.ActiveAt(sessionFixtureSeen) {
		t.Fatal("ActiveAt() con una expiración ilegible debía responder inactiva")
	}

	corruptSeen := sessionThatIsActive()
	corruptSeen.LastSeenAt = "ayer"
	if !corruptSeen.InactiveAt(sessionFixtureSeen) {
		t.Fatal("InactiveAt() con una última actividad ilegible debía responder inactiva")
	}

	session := sessionThatIsActive()
	for _, broken := range []string{"", "  ", "no-es-un-instante"} {
		if !session.ExpiredAt(broken) {
			t.Fatalf("ExpiredAt(%q) debía responder expirada (fail-closed)", broken)
		}
		if !session.InactiveAt(broken) {
			t.Fatalf("InactiveAt(%q) debía responder inactiva (fail-closed)", broken)
		}
		if session.ActiveAt(broken) {
			t.Fatalf("ActiveAt(%q) debía responder inactiva (fail-closed)", broken)
		}
	}
}

// TestLoginAttemptsLastFailureTime pins the read the gate anchors its wait to: the
// canonical instant is parsed, and anything else is an error instead of "some other
// moment" (a wrong anchor silently shortens or lengthens the backoff).
func TestLoginAttemptsLastFailureTime(t *testing.T) {
	attempts := LoginAttempts{
		Identifier:   "duenia@example.com",
		Failures:     5,
		LastFailedAt: "2026-01-01T10:00:00.000Z",
	}

	parsed, err := attempts.LastFailureTime()
	if err != nil {
		t.Fatalf("LastFailureTime() error inesperado: %v", err)
	}
	want := time.Date(2026, time.January, 1, 10, 0, 0, 0, time.UTC)
	if !parsed.Equal(want) {
		t.Fatalf("LastFailureTime() = %s, se esperaba %s", parsed, want)
	}

	for _, broken := range []string{"", "2026-01-01T10:00:00Z", "2026-01-01T10:00:00+01:00", "no-es-un-instante"} {
		attempts.LastFailedAt = broken
		if _, err := attempts.LastFailureTime(); err == nil {
			t.Fatalf("LastFailureTime() aceptó el instante no canónico %q", broken)
		}
	}
}
