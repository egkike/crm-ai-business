package auth_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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
	gate, _ := openLoginThrottleWithHandle(t, filepath.Join(t.TempDir(), "crm.db"))
	return gate
}

// openLoginThrottleWithHandle is openLoginThrottle plus the handle, for the tests that must
// write a row the gate has to refuse to read (the corrupt denied_since).
func openLoginThrottleWithHandle(t *testing.T, path string) (*auth.LoginThrottle, *sql.DB) {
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
	return gate, handle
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

	// The walk covers the whole documented crescendo: 30 → 60 → 120 → 240 → 480 s. There is
	// no state in which the gate allows an attempt above its wait, so every round waits out
	// the previous block and the next failure doubles it. The cap of the LADDER itself is a
	// property of the pure function and is pinned below.
	want := []time.Duration{
		30 * time.Second,
		60 * time.Second,
		120 * time.Second,
		240 * time.Second,
		480 * time.Second,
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

	// The cap of the ladder, pinned where it lives: LoginBackoff is the contract the
	// panel documents, and it stops growing at 15 min however many failures accumulate.
	for _, failures := range []int{10, 11, 30, 1_000_000} {
		if got := auth.LoginBackoff(failures); got != auth.LoginBackoffMax {
			t.Fatalf("LoginBackoff(%d) = %s; se esperaba el tope %s", failures, got, auth.LoginBackoffMax)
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

// TestSustainedDenialDoesNotOpenTheGate pins the owner's decision of 2026-12-02: R4-001 is
// resolved WITHOUT failing open. However long the denial lasts, the ladder keeps applying —
// the wait never becomes free, the counter never restarts, and the sustained episode is
// only REPORTED (SustainedThrottle) so the panel can alert the owner.
//
// Why this is the test that matters: an earlier design opened the gate after a denial cap and
// that handed an attacker 1800 attempts/hour forever. Here the same saturated state still
// yields Allowed=false with the ladder's wait, and the attacker's sustained rate stays at
// four an hour.
func TestSustainedDenialDoesNotOpenTheGate(t *testing.T) {
	gate := newLoginThrottle(t)
	ctx := context.Background()
	const identifier = "duenia-sostenida@example.com"

	// Diez fallos, uno por segundo: la escalera queda saturada y la denegación anclada en el
	// quinto fallo.
	deniedSince := loginBase.Add((auth.LoginFailureThreshold - 1) * time.Second)
	lastFailure := loginBase.Add(9 * time.Second)
	for failure := 0; failure < 10; failure++ {
		at := loginBase.Add(time.Duration(failure) * time.Second)
		mustGate(t, func() (auth.LoginGate, error) { return gate.RecordFailure(ctx, identifier, at) })
	}

	sustainedAt := deniedSince.Add(auth.LoginSustainedDenial)

	// Denegación sostenida: el flag está encendido y el veredicto sigue siendo el de la
	// escalera (tope de 15 min desde el último fallo), no una puerta abierta.
	blocked := mustGate(t, func() (auth.LoginGate, error) {
		return gate.Check(ctx, identifier, sustainedAt.Add(time.Second))
	})
	if blocked.Allowed {
		t.Fatalf("una denegación sostenida no puede permitir el intento (fail-open prohibido): %+v", blocked)
	}
	if !blocked.SustainedThrottle {
		t.Fatalf("una denegación sostenida debe informarse (SustainedThrottle): %+v", blocked)
	}
	if want := lastFailure.Add(auth.LoginBackoffMax).Sub(sustainedAt.Add(time.Second)); blocked.RetryAfter != want {
		t.Fatalf("RetryAfter = %s, se esperaba %s (la espera de la escalera, no un piso de 2s)", blocked.RetryAfter, want)
	}

	// Cumplida la espera de la escalera el intento se permite — como siempre — y el flag
	// sigue encendido: describe el episodio, no el permiso.
	afterWait := mustGate(t, func() (auth.LoginGate, error) {
		return gate.Check(ctx, identifier, lastFailure.Add(auth.LoginBackoffMax))
	})
	if !afterWait.Allowed {
		t.Fatalf("cumplida la espera de la escalera el intento debe permitirse: %+v", afterWait)
	}
	if afterWait.RetryAfter != 0 {
		t.Fatalf("un intento permitido informa RetryAfter=%s, se esperaba 0", afterWait.RetryAfter)
	}
	if !afterWait.SustainedThrottle {
		t.Fatalf("el episodio sigue siendo sostenido aunque este intento se permita: %+v", afterWait)
	}

	// Un fallo nuevo en el instante en que la espera vencía vuelve a bloquear con el tope de
	// la escalera y sin reiniciar el contador: ~4 intentos por hora, sostenido en el tiempo.
	renewed := mustGate(t, func() (auth.LoginGate, error) {
		return gate.RecordFailure(ctx, identifier, lastFailure.Add(auth.LoginBackoffMax))
	})
	if renewed.Allowed {
		t.Fatalf("un fallo recién contado debe bloquear de inmediato: %+v", renewed)
	}
	if renewed.RetryAfter != auth.LoginBackoffMax {
		t.Fatalf("RetryAfter tras el fallo = %s, se esperaba el tope %s", renewed.RetryAfter, auth.LoginBackoffMax)
	}
	if renewed.Failures != 11 {
		t.Fatalf("failures = %d, se esperaba 11 (el contador nunca se reinicia)", renewed.Failures)
	}
	if !renewed.SustainedThrottle {
		t.Fatalf("el episodio sostenido debe seguir informándose: %+v", renewed)
	}
}

// TestDeniedSinceIsNotReanchorable pins the anchor that makes the sustained state
// trustworthy: denied_since is stamped once, so no failure moves it, and failures keeps
// growing. Both are observable through the gate: the flag is measured from the anchor (not
// from the last failure) and the counter is reported back.
func TestDeniedSinceIsNotReanchorable(t *testing.T) {
	gate := newLoginThrottle(t)
	ctx := context.Background()
	const identifier = "duenia-anclaje@example.com"

	deniedSince := loginBase.Add((auth.LoginFailureThreshold - 1) * time.Second)
	for failure := 0; failure < 10; failure++ {
		at := loginBase.Add(time.Duration(failure) * time.Second)
		mustGate(t, func() (auth.LoginGate, error) { return gate.RecordFailure(ctx, identifier, at) })
	}

	// Un fallo catorce minutos después del ancla no reinicia el contador ni enciende el flag.
	lateFailure := deniedSince.Add(14 * time.Minute)
	recorded := mustGate(t, func() (auth.LoginGate, error) {
		return gate.RecordFailure(ctx, identifier, lateFailure)
	})
	if recorded.Failures != 11 {
		t.Fatalf("failures tras otro fallo = %d, se esperaba 11", recorded.Failures)
	}
	if recorded.SustainedThrottle {
		t.Fatalf("a 14m del ancla la denegación todavía no es sostenida: %+v", recorded)
	}

	// Un minuto después la denegación YA es sostenida: eso solo puede ser cierto si el ancla
	// sigue siendo el quinto fallo. Si el fallo de hace un minuto la hubiera movido, aquí
	// faltarían catorce minutos para el flag.
	sustained := mustGate(t, func() (auth.LoginGate, error) {
		return gate.Check(ctx, identifier, lateFailure.Add(time.Minute+time.Millisecond))
	})
	if !sustained.SustainedThrottle {
		t.Fatalf("un fallo posterior movió el ancla de la denegación: %+v", sustained)
	}
	if sustained.Allowed {
		t.Fatalf("el fallo de hace un minuto impone la espera de la escalera: %+v", sustained)
	}
}

// TestSustainedThrottleIsNotFlaggedEarly pins the other side of the flag: below
// LoginSustainedDenial it stays false even though the ladder is already denying, and the
// flag never changes the permission — at the exact boundary the verdict is still
// Allowed=false with the ladder's wait.
func TestSustainedThrottleIsNotFlaggedEarly(t *testing.T) {
	gate := newLoginThrottle(t)
	ctx := context.Background()
	const identifier = "duenia-temprana@example.com"

	deniedSince := loginBase.Add((auth.LoginFailureThreshold - 1) * time.Second)
	lastFailure := loginBase.Add(9 * time.Second)
	for failure := 0; failure < 10; failure++ {
		at := loginBase.Add(time.Duration(failure) * time.Second)
		mustGate(t, func() (auth.LoginGate, error) { return gate.RecordFailure(ctx, identifier, at) })
	}

	sustainedAt := deniedSince.Add(auth.LoginSustainedDenial)

	// Un milisegundo antes del umbral: bloqueado, pero NO sostenido.
	early := mustGate(t, func() (auth.LoginGate, error) {
		return gate.Check(ctx, identifier, sustainedAt.Add(-time.Millisecond))
	})
	if early.Allowed {
		t.Fatalf("la escalera saturada debe denegar: %+v", early)
	}
	if early.SustainedThrottle {
		t.Fatalf("a %s del ancla la denegación no es sostenida todavía: %+v", auth.LoginSustainedDenial, early)
	}

	// En el umbral exacto: el flag se enciende y el veredicto NO cambia.
	atThreshold := mustGate(t, func() (auth.LoginGate, error) {
		return gate.Check(ctx, identifier, sustainedAt)
	})
	if !atThreshold.SustainedThrottle {
		t.Fatalf("en el umbral la denegación es sostenida: %+v", atThreshold)
	}
	if atThreshold.Allowed {
		t.Fatalf("el flag no puede cambiar el permiso: %+v", atThreshold)
	}
	if want := lastFailure.Add(auth.LoginBackoffMax).Sub(sustainedAt); atThreshold.RetryAfter != want {
		t.Fatalf("RetryAfter en el umbral = %s, se esperaba %s (la espera de la escalera)", atThreshold.RetryAfter, want)
	}
}

// TestGateFailsClosedOnACorruptDenialInstant pins the fail-closed read of the anchor: a
// denied_since that is not a canonical instant is an INTERNAL error, never "there is no
// denial episode" (which would let one corrupt row silence the sustained flag) and never
// an invented episode.
func TestGateFailsClosedOnACorruptDenialInstant(t *testing.T) {
	gate, handle := openLoginThrottleWithHandle(t, filepath.Join(t.TempDir(), "crm.db"))
	ctx := context.Background()
	const identifier = "duenia-corrupto@example.com"

	for failure := 0; failure < auth.LoginFailureThreshold; failure++ {
		at := loginBase.Add(time.Duration(failure) * time.Second)
		mustGate(t, func() (auth.LoginGate, error) { return gate.RecordFailure(ctx, identifier, at) })
	}

	if _, err := handle.ExecContext(ctx,
		`UPDATE login_attempts SET denied_since = ? WHERE identifier = ?`, "no-es-un-instante", identifier); err != nil {
		t.Fatalf("corromper denied_since: %v", err)
	}

	if _, err := gate.Check(ctx, identifier, loginBase.Add(20*time.Minute)); err == nil {
		t.Fatal("Check() aceptó un denied_since que no es un instante canónico (debía fallar cerrado)")
	}
	if _, err := gate.RecordFailure(ctx, identifier, loginBase.Add(20*time.Minute)); err == nil {
		t.Fatal("RecordFailure() aceptó un denied_since que no es un instante canónico")
	}
}

// TestMaskIdentifierKeepsTheLocalPartOutOfTheLog pins the PII convention the function's own
// doc declares, for the shapes that used to leak: R1-002 of review-a66bc54473160a48 reported
// short identifiers returned in clear. The 1-2 character branch without '@' already masked
// them; the case that really did return an address in clear is a ONE-character local part,
// where the "folded to its first character" rule degenerates into the identity because there
// is no room left for a mask.
//
// This is the DISPLAY mask: it is what the panel and the exports print, and it keeps the tail of a
// phone number on purpose — a person reading the loyalty screen recognizes a client by it, and
// AGENTS.md's audit convention masks phones to their last four digits. What a LINE writes is the
// other mask (TestMaskIdentifierForAuditRevealsNothingOfTheIdentifier); the two are separate on
// purpose and this suite pins that this one did not follow the other (review-7bc5802b0956a50f,
// R3-mask-without-domain-weakened).
func TestMaskIdentifierKeepsTheLocalPartOutOfTheLog(t *testing.T) {
	cases := []struct {
		name       string
		identifier string
		want       string
		localPart  string
	}{
		{name: "un email normal", identifier: "duenia@example.com", want: "d*****@example.com", localPart: "duenia"},
		{name: "una parte local de un carácter", identifier: "a@example.com", want: "*@example.com"},
		{name: "una parte local de un carácter sin dominio", identifier: "a@", want: "*@"},
		{name: "dos caracteres sin arroba", identifier: "ab", want: "**"},
		{name: "un carácter sin arroba", identifier: "a", want: "*"},
		{name: "tres caracteres sin arroba se tapan enteros", identifier: "abc", want: "***"},
		{name: "un teléfono conserva sólo los últimos cuatro", identifier: "5491123456789", want: "*********6789"},
		{name: "un teléfono con signo conserva la misma cola", identifier: "+5491145678901", want: "**********8901"},
		{name: "una parte local multibyte no se corta a la mitad", identifier: "ñ@x.com", want: "*@x.com"},
		{name: "primer carácter multibyte conservado como runa", identifier: "ñu@x.com", want: "ñ*@x.com"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			masked := auth.MaskIdentifier(tc.identifier)
			if masked != tc.want {
				t.Fatalf("MaskIdentifier(%q) = %q, se espera %q", tc.identifier, masked, tc.want)
			}
			if masked == tc.identifier {
				t.Fatalf("MaskIdentifier(%q) devolvió el identificador en claro", tc.identifier)
			}
			if tc.localPart != "" && strings.Contains(masked, tc.localPart) {
				t.Fatalf("MaskIdentifier(%q) = %q deja la parte local en claro", tc.identifier, masked)
			}
		})
	}

	t.Run("toda máscara es UTF-8 válido", func(t *testing.T) {
		for _, identifier := range []string{"ñ@x.com", "ñu@x.com", "ä@b.c", "日本語@x.com", "ñññ", "@x.com"} {
			if masked := auth.MaskIdentifier(identifier); !utf8.ValidString(masked) {
				t.Fatalf("MaskIdentifier(%q) = %q no es UTF-8 válido", identifier, masked)
			}
		}
	})

	t.Run("la cola visible es la de la pantalla, no la de una línea", func(t *testing.T) {
		// El seam de la fila, en sus DOS mitades: sin dominio las dos máscaras difieren en la cola, y
		// con dominio son la MISMA cadena — el dominio no es de la persona y es lo que hace la línea
		// atribuible. Si alguna de las dos se mueve hacia la otra, este subcaso lo dice en vez de dejar
		// que el arreglo de una fila del barrido apague el otro uso.
		const phone = "5491123456789"
		if displayed := auth.MaskIdentifier(phone); !strings.HasSuffix(displayed, "6789") {
			t.Fatalf("MaskIdentifier(%q) = %q: la máscara de pantalla debe conservar los últimos cuatro dígitos", phone, displayed)
		}
		if audited := auth.MaskIdentifierForAudit(phone); strings.Contains(audited, "6789") || audited == auth.MaskIdentifier(phone) {
			t.Fatalf("MaskIdentifierForAudit(%q) = %q: la máscara de la línea no puede conservar la cola", phone, audited)
		}
		for _, address := range []string{"duenia@example.com", "a@example.com", "ñ@x.com", "a@"} {
			displayed, audited := auth.MaskIdentifier(address), auth.MaskIdentifierForAudit(address)
			if displayed != audited {
				t.Fatalf("con dominio las dos máscaras deben coincidir: MaskIdentifier(%q) = %q, MaskIdentifierForAudit(%q) = %q",
					address, displayed, address, audited)
			}
			if domain := address[strings.IndexByte(address, '@'):]; !strings.Contains(audited, domain) {
				t.Fatalf("MaskIdentifierForAudit(%q) = %q: la línea conserva el dominio %q, que es lo que la hace atribuible", address, audited, domain)
			}
		}
	})

	t.Run("el identificador vacío no inventa caracteres", func(t *testing.T) {
		if masked := auth.MaskIdentifier(""); masked != "" {
			t.Fatalf("MaskIdentifier(\"\") = %q, se espera la cadena vacía", masked)
		}
	})
}

// TestMaskIdentifierForAuditDiffersOnlyWithoutADomain pins the OTHER half of the split
// (review-7bc5802b0956a50f, R3-mask-without-domain-weakened), and it pins it NARROW: the two masks
// differ in exactly one branch.
//
// WITH a domain the audit mask IS the display mask: the domain is the business's, not the person's,
// and it is what makes a line attributable without saying who it was — a line that reads `***` for
// every address is a line nobody can use. WITHOUT a domain there is no such part, so the audit mask
// reveals nothing of the value: not the tail of a phone number and not even its length.
//
// The reason the two are separate instead of one: the display mask is also what the panel and the
// exports print, where the tail is the Owner's only way to tell two phone clients apart. Widening
// the audit rule to the display (or the display rule to the audit) is what this suite and the seam
// subtest above forbid.
func TestMaskIdentifierForAuditDiffersOnlyWithoutADomain(t *testing.T) {
	t.Run("con dominio es la máscara de pantalla, dominio incluido", func(t *testing.T) {
		// Las formas con parte local son las que conservan el dominio; "@example.com" es la entrada
		// degenerada que la máscara de pantalla tapa entera, y acá sólo se exige que las dos coincidan.
		for _, address := range []string{"duenia@example.com", "a@example.com", "a@", "ñu@x.com"} {
			audited := auth.MaskIdentifierForAudit(address)
			if displayed := auth.MaskIdentifier(address); audited != displayed {
				t.Fatalf("MaskIdentifierForAudit(%q) = %q, se espera la máscara de pantalla %q", address, audited, displayed)
			}
			if domain := address[strings.IndexByte(address, '@'):]; !strings.Contains(audited, domain) {
				t.Fatalf("MaskIdentifierForAudit(%q) = %q: el dominio %q es del negocio y la línea lo conserva", address, audited, domain)
			}
			local := address[:strings.IndexByte(address, '@')]
			if len([]rune(local)) > 1 && strings.Contains(audited, local) {
				t.Fatalf("MaskIdentifierForAudit(%q) = %q conserva la parte local %q", address, audited, local)
			}
		}
		if displayed, audited := auth.MaskIdentifier("@example.com"), auth.MaskIdentifierForAudit("@example.com"); displayed != audited {
			t.Fatalf("la entrada degenerada debe coincidir con la máscara de pantalla: %q y %q", displayed, audited)
		}
	})

	t.Run("sin dominio no queda nada del valor, ni su largo", func(t *testing.T) {
		widths := map[int]bool{}
		for _, identifier := range []string{"5491123456789", "+5491145678901", "abc", "a", "0000000000000000000000"} {
			masked := auth.MaskIdentifierForAudit(identifier)
			if masked != strings.Repeat("*", len(masked)) || masked == "" {
				t.Fatalf("MaskIdentifierForAudit(%q) = %q, se espera una máscara sin ningún carácter del identificador", identifier, masked)
			}
			for _, fragment := range []string{"6789", "8901", "abc", "549"} {
				if strings.Contains(masked, fragment) {
					t.Fatalf("MaskIdentifierForAudit(%q) = %q conserva el fragmento %q", identifier, masked, fragment)
				}
			}
			widths[len([]rune(masked))] = true
		}
		// El ancho es fijo: la longitud de un identificador también es un dato (un teléfono de trece
		// caracteres se reconoce por su largo).
		if len(widths) != 1 {
			t.Fatalf("la máscara de auditoría toma %d anchos distintos (%v), se espera uno solo", len(widths), widths)
		}
	})

	// El vacío no inventa una máscara: no hay nada que tapar.
	if masked := auth.MaskIdentifierForAudit(""); masked != "" {
		t.Fatalf("MaskIdentifierForAudit(\"\") = %q, se espera la cadena vacía", masked)
	}
}
