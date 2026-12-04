package auth_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the login backoff gate (RF13: "Dados 5 intentos fallidos, cuando se
// intenta un 6.º, entonces hay backoff creciente documentado (no lock-out
// permanente)").
//
// It runs against a REAL migrated SQLite file in t.TempDir(), not against a fake
// store, because half of the contract IS the persistence: a gate whose state dies
// with the process is a gate an attacker resets by waiting for a deploy. The
// assertions are on the observable contract — is the identifier blocked, and for how
// long — never on stored fields.
//
// The instants are fixed values handed to the gate, never time.Now(): the wait
// arithmetic is compared exactly, so the boundaries (29s vs 30s) are provable.

// loginBase is the instant every scenario starts at.
var loginBase = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// openLoginThrottle opens a real migrated database at path and returns a gate over it
// with the close function, so a test can prove the state survives a reopen.
func openLoginThrottle(t *testing.T, path string) (*auth.LoginThrottle, func()) {
	t.Helper()

	handle, err := db.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("db.Open() error inesperado: %v", err)
	}
	t.Cleanup(func() { _ = handle.Close() })

	attempts, err := repository.NewLoginAttemptsRepo(handle)
	if err != nil {
		t.Fatalf("NewLoginAttemptsRepo() error inesperado: %v", err)
	}
	gate, err := auth.NewLoginThrottle(attempts)
	if err != nil {
		t.Fatalf("NewLoginThrottle() error inesperado: %v", err)
	}
	return gate, func() { _ = handle.Close() }
}

// newLoginThrottle opens a gate over a fresh database file.
func newLoginThrottle(t *testing.T) *auth.LoginThrottle {
	t.Helper()
	gate, _ := openLoginThrottle(t, filepath.Join(t.TempDir(), "crm.db"))
	return gate
}

// mustGate runs one gate operation and fails the test on an unexpected error.
func mustGate(t *testing.T, run func() (auth.LoginGate, error)) auth.LoginGate {
	t.Helper()
	gate, err := run()
	if err != nil {
		t.Fatalf("el gate de login falló: %v", err)
	}
	return gate
}

// TestNewLoginThrottleRejectsNilStore pins the fail-closed construction rule: a gate
// without persistence would throttle nothing.
func TestNewLoginThrottleRejectsNilStore(t *testing.T) {
	if gate, err := auth.NewLoginThrottle(nil); err == nil {
		t.Fatalf("NewLoginThrottle(nil) debía fallar (fail-closed): %+v", gate)
	}
}

// TestFourFailuresDoNotThrottle pins the threshold: the four first failures are
// counted and answered "allowed" — the fifth is the one that starts the wait, which
// is what RF13 asks ("dados 5 intentos fallidos ... hay backoff").
func TestFourFailuresDoNotThrottle(t *testing.T) {
	gate := newLoginThrottle(t)
	ctx := context.Background()
	const identifier = "duenia@example.com"

	for failure := 1; failure <= auth.LoginFailureThreshold-1; failure++ {
		verdict := mustGate(t, func() (auth.LoginGate, error) {
			return gate.RecordFailure(ctx, identifier, loginBase)
		})
		if !verdict.Allowed {
			t.Fatalf("el fallo %d no puede imponer espera: %+v", failure, verdict)
		}
		if verdict.RetryAfter != 0 {
			t.Fatalf("el fallo %d informa RetryAfter=%s, se esperaba 0", failure, verdict.RetryAfter)
		}
		if verdict.Failures != failure {
			t.Fatalf("el fallo %d informa %d fallos contados", failure, verdict.Failures)
		}
	}

	if verdict := mustGate(t, func() (auth.LoginGate, error) {
		return gate.Check(ctx, identifier, loginBase)
	}); !verdict.Allowed {
		t.Fatalf("4 fallos no deben bloquear: %+v", verdict)
	}
}

// TestFifthFailureBlocksForThirtySeconds pins the first wait of the documented
// sequence and its two boundaries: at 29s it is still blocked (with 1s left), at 30s
// the wait is over and the next attempt is let through. A gate that never releases
// would be the permanent lock-out RF13 forbids.
func TestFifthFailureBlocksForThirtySeconds(t *testing.T) {
	gate := newLoginThrottle(t)
	ctx := context.Background()
	const identifier = "duenia@example.com"

	for failure := 1; failure <= auth.LoginFailureThreshold; failure++ {
		mustGate(t, func() (auth.LoginGate, error) {
			return gate.RecordFailure(ctx, identifier, loginBase)
		})
	}

	blocked := mustGate(t, func() (auth.LoginGate, error) {
		return gate.Check(ctx, identifier, loginBase)
	})
	if blocked.Allowed {
		t.Fatalf("el 5.º fallo debe imponer espera: %+v", blocked)
	}
	if blocked.RetryAfter != 30*time.Second {
		t.Fatalf("el 5.º fallo impone %s de espera, se esperaban 30s", blocked.RetryAfter)
	}

	almost := mustGate(t, func() (auth.LoginGate, error) {
		return gate.Check(ctx, identifier, loginBase.Add(29*time.Second))
	})
	if almost.Allowed {
		t.Fatalf("a 29s del 5.º fallo la espera sigue vigente: %+v", almost)
	}
	if almost.RetryAfter != time.Second {
		t.Fatalf("a 29s del 5.º fallo faltan %s, se esperaba 1s", almost.RetryAfter)
	}

	if verdict := mustGate(t, func() (auth.LoginGate, error) {
		return gate.Check(ctx, identifier, loginBase.Add(30*time.Second))
	}); !verdict.Allowed {
		t.Fatalf("cumplida la espera de 30s el intento debe permitirse: %+v", verdict)
	}
}

// TestBackoffDoublesUpToFifteenMinutes pins the whole documented sequence —
// 30s → 60s → 120s → 240s → 480s, capped at 15 min — and the fact that the cap is
// where the sequence stops growing. Each round waits out the previous block first, so
// every wait is measured as the gate reports it.
func TestBackoffDoublesUpToFifteenMinutes(t *testing.T) {
	gate := newLoginThrottle(t)
	ctx := context.Background()
	const identifier = "duenia@example.com"

	want := []time.Duration{
		30 * time.Second,
		60 * time.Second,
		120 * time.Second,
		240 * time.Second,
		480 * time.Second,
		15 * time.Minute,
		15 * time.Minute,
	}

	now := loginBase
	for failure := 1; failure < auth.LoginFailureThreshold; failure++ {
		mustGate(t, func() (auth.LoginGate, error) {
			return gate.RecordFailure(ctx, identifier, now)
		})
	}

	for index, wantWait := range want {
		verdict := mustGate(t, func() (auth.LoginGate, error) {
			return gate.RecordFailure(ctx, identifier, now)
		})
		if verdict.Allowed {
			t.Fatalf("el fallo %d debe imponer espera: %+v", index+auth.LoginFailureThreshold, verdict)
		}
		if verdict.RetryAfter != wantWait {
			t.Fatalf("el fallo %d impone %s, se esperaban %s", index+auth.LoginFailureThreshold, verdict.RetryAfter, wantWait)
		}
		// La espera se cumple exactamente en el instante reportado: a partir de ahí
		// el siguiente intento está permitido y el siguiente fallo duplica.
		now = now.Add(wantWait)
		if next := mustGate(t, func() (auth.LoginGate, error) {
			return gate.Check(ctx, identifier, now)
		}); !next.Allowed {
			t.Fatalf("cumplida la espera de %s el intento debe permitirse: %+v", wantWait, next)
		}
	}
}

// TestSuccessfulLoginResetsTheCounter pins the reset: a successful login forgets the
// failures, so the threshold starts over. It is what makes the backoff crescendo a
// throttle and not a ban.
func TestSuccessfulLoginResetsTheCounter(t *testing.T) {
	gate := newLoginThrottle(t)
	ctx := context.Background()
	const identifier = "duenia@example.com"

	for failure := 1; failure <= auth.LoginFailureThreshold; failure++ {
		mustGate(t, func() (auth.LoginGate, error) {
			return gate.RecordFailure(ctx, identifier, loginBase)
		})
	}
	if err := gate.RecordSuccess(ctx, identifier); err != nil {
		t.Fatalf("RecordSuccess() error inesperado: %v", err)
	}

	reset := mustGate(t, func() (auth.LoginGate, error) {
		return gate.Check(ctx, identifier, loginBase)
	})
	if !reset.Allowed {
		t.Fatalf("un login exitoso debe dejar el identificador libre: %+v", reset)
	}
	if reset.Failures != 0 {
		t.Fatalf("un login exitoso reinicia el contador, se informaron %d fallos", reset.Failures)
	}

	// El contador reiniciado vuelve a tolerar cuatro fallos, y hasta el quinto no se
	// impone espera: la prueba de que el reinicio no fue cosmético.
	for failure := 1; failure <= auth.LoginFailureThreshold-1; failure++ {
		verdict := mustGate(t, func() (auth.LoginGate, error) {
			return gate.RecordFailure(ctx, identifier, loginBase)
		})
		if !verdict.Allowed {
			t.Fatalf("tras el reinicio, el fallo %d no puede imponer espera: %+v", failure, verdict)
		}
	}
}

// TestThrottleCountsTheIdentifierCaseInsensitively pins the normalization: the gate
// counts one identifier, not one spelling of it. The login resolves the account over
// lower(email), so a throttle keyed on the raw text would be bypassed by changing the
// case of the address it attacks.
func TestThrottleCountsTheIdentifierCaseInsensitively(t *testing.T) {
	gate := newLoginThrottle(t)
	ctx := context.Background()

	for failure := 1; failure <= auth.LoginFailureThreshold; failure++ {
		mustGate(t, func() (auth.LoginGate, error) {
			return gate.RecordFailure(ctx, "  Duenia@Example.COM  ", loginBase)
		})
	}

	for _, spelling := range []string{"duenia@example.com", "DUENIA@EXAMPLE.COM", " Duenia@example.com "} {
		verdict := mustGate(t, func() (auth.LoginGate, error) {
			return gate.Check(ctx, spelling, loginBase)
		})
		if verdict.Allowed {
			t.Fatalf("el identificador %q elude el backoff del mismo login: %+v", spelling, verdict)
		}
	}
}

// TestThrottleSurvivesRestart pins the reason the state is in SQLite: the gate's
// verdict is the same after the process (here, the handle) is gone. An in-memory
// counter would answer "allowed" and hand an attacker a reset for free.
func TestThrottleSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crm.db")
	ctx := context.Background()
	const identifier = "duenia@example.com"

	first, closeFirst := openLoginThrottle(t, path)
	for failure := 1; failure <= auth.LoginFailureThreshold; failure++ {
		mustGate(t, func() (auth.LoginGate, error) {
			return first.RecordFailure(ctx, identifier, loginBase)
		})
	}
	closeFirst()

	second, _ := openLoginThrottle(t, path)
	verdict := mustGate(t, func() (auth.LoginGate, error) {
		return second.Check(ctx, identifier, loginBase.Add(10*time.Second))
	})
	if verdict.Allowed {
		t.Fatalf("el backoff debe sobrevivir un reinicio: %+v", verdict)
	}
	if verdict.RetryAfter != 20*time.Second {
		t.Fatalf("tras el reinicio faltan %s de espera, se esperaban 20s", verdict.RetryAfter)
	}
}

// TestGateRefusesAnEmptyIdentifier pins the fail-closed input rule: no identifier is
// a programming error, not a shared bucket. Counting failures under a key that every
// malformed attempt shares would let one person's failures throttle everyone.
func TestGateRefusesAnEmptyIdentifier(t *testing.T) {
	gate := newLoginThrottle(t)
	ctx := context.Background()

	if _, err := gate.Check(ctx, "   ", loginBase); err == nil {
		t.Fatal("Check() con un identificador vacío debía fallar")
	}
	if _, err := gate.RecordFailure(ctx, "", loginBase); err == nil {
		t.Fatal("RecordFailure() con un identificador vacío debía fallar")
	}
	if err := gate.RecordSuccess(ctx, ""); err == nil {
		t.Fatal("RecordSuccess() con un identificador vacío debía fallar")
	}
}

// TestLoginBackoffCapsAnAbsurdCounter pins the arithmetic of the documented sequence
// at the extreme: however many failures a long-lived database accumulates, the wait is
// the cap and never a wrapped-around duration (a small number would silently reopen the
// gate, which is why the doubling checks the cap before it grows).
func TestLoginBackoffCapsAnAbsurdCounter(t *testing.T) {
	for _, failures := range []int{auth.LoginFailureThreshold, 10, 64, 1_000_000} {
		if failures >= 10 {
			if wait := auth.LoginBackoff(failures); wait != auth.LoginBackoffMax {
				t.Fatalf("LoginBackoff(%d) = %s, se esperaba el tope %s", failures, wait, auth.LoginBackoffMax)
			}
		}
	}
	if wait := auth.LoginBackoff(0); wait != 0 {
		t.Fatalf("LoginBackoff(0) = %s, se esperaba 0", wait)
	}
	if wait := auth.LoginBackoff(auth.LoginFailureThreshold - 1); wait != 0 {
		t.Fatalf("LoginBackoff(%d) = %s, se esperaba 0", auth.LoginFailureThreshold-1, wait)
	}
}
