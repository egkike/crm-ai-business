package usecase_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the panel login use case (RF13) against a real migrated SQLite file, the
// order contract C4 fixes and the numbers C3/C5 declare.
//
// What is asserted here and why it is asserted HERE and not in the transport: every rule of
// "who may log in, and how much it costs to try" is a decision of the application layer. The
// handler of T2 only turns the returned state into an HTTP status and a Spanish sentence, so
// the state machine is pinned before there is a handler to get it wrong.

// loginNow is the instant every login test pins its clock to, in the canonical stored form.
const loginNow = "2026-03-01T10:00:00.000Z"

const (
	// Two internal UUIDs (the accounts PK is length-36 text).
	loginOwnerID = "00000000-0000-4000-8000-000000000901"
	loginStaffID = "00000000-0000-4000-8000-000000000902"

	// loginPassword is the fixture password of every account whose hash is real.
	loginPassword = "clave-de-prueba-del-panel"
)

// loginFixture is one migrated file plus the real adapters and the injected clock.
type loginFixture struct {
	login       *usecase.Login
	credentials *repository.CredentialsRepo
	throttle    *auth.LoginThrottle
	sessions    *repository.SessionsRepo
	attempts    *repository.LoginAttemptsRepo
	handle      *sql.DB
	clock       *fakeClock
}

// newLoginFixture wires the use case over a real migrated file (no doubles except the clock).
func newLoginFixture(t *testing.T) *loginFixture {
	t.Helper()
	handle, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "crm.db"))
	if err != nil {
		t.Fatalf("db.Open(): %v", err)
	}
	t.Cleanup(func() { _ = handle.Close() })

	credentials, err := repository.NewCredentialsRepo(handle)
	if err != nil {
		t.Fatalf("NewCredentialsRepo(): %v", err)
	}
	sessions, err := repository.NewSessionsRepo(handle)
	if err != nil {
		t.Fatalf("NewSessionsRepo(): %v", err)
	}
	attempts, err := repository.NewLoginAttemptsRepo(handle)
	if err != nil {
		t.Fatalf("NewLoginAttemptsRepo(): %v", err)
	}
	throttle, err := auth.NewLoginThrottle(attempts)
	if err != nil {
		t.Fatalf("NewLoginThrottle(): %v", err)
	}
	clock := newFakeClock(t, loginNow)
	login, err := usecase.NewLogin(credentials, throttle, sessions, clock)
	if err != nil {
		t.Fatalf("NewLogin(): %v", err)
	}
	return &loginFixture{
		login: login, credentials: credentials, throttle: throttle,
		sessions: sessions, attempts: attempts, handle: handle, clock: clock,
	}
}

// seedAccount inserts an accounts row. passwordHash == "" writes NULL — the column's
// "cannot log in yet", which C3 calls an unreadable hash — and any other value is stored
// verbatim, so a test can also seed a hash argon2id cannot read.
func (f *loginFixture) seedAccount(t *testing.T, id, email, role string, active bool, passwordHash string) {
	t.Helper()
	activeFlag := 0
	if active {
		activeFlag = 1
	}
	var hash any
	if passwordHash != "" {
		hash = passwordHash
	}
	if _, err := f.handle.Exec(
		`INSERT INTO accounts (id, email, display_name, role, is_active, password_hash) VALUES (?, ?, ?, ?, ?, ?)`,
		id, email, "Cuenta de prueba", role, activeFlag, hash,
	); err != nil {
		t.Fatalf("sembrar la cuenta %s: %v", email, err)
	}
}

// hashedPassword runs the real argon2id hash once per test that needs a verification to
// succeed.
func hashedPassword(t *testing.T) string {
	t.Helper()
	hash, err := auth.HashPassword(loginPassword)
	if err != nil {
		t.Fatalf("HashPassword(): %v", err)
	}
	return hash
}

// gateOf reads the stored gate state of one key through the port; found=false is "no
// attempt was ever counted for this identifier".
func (f *loginFixture) gateOf(t *testing.T, identifier string) (domain.LoginAttempts, bool) {
	t.Helper()
	attempts, found, err := f.attempts.LoadLoginAttempts(context.Background(), identifier)
	if err != nil {
		t.Fatalf("LoadLoginAttempts(%q): %v", identifier, err)
	}
	return attempts, found
}

// storedSessions counts the session rows. It is a query and not a port call because the
// session port only answers by token hash, and the tests that must prove "nothing was
// written" are exactly the ones that hold no token.
func (f *loginFixture) storedSessions(t *testing.T) int {
	t.Helper()
	var rows int
	if err := f.handle.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM sessions`).Scan(&rows); err != nil {
		t.Fatalf("contar las sesiones guardadas: %v", err)
	}
	return rows
}

// TestLoginRejectsAnUnusableShapeWithoutSpendingAnAttempt pins C3's first four rows and the
// reason the shape step exists at all (R3-02, L13): a rejection of the FORM is a semantic
// error with the exact Spanish text, it costs no attempt and it writes nothing.
func TestLoginRejectsAnUnusableShapeWithoutSpendingAnAttempt(t *testing.T) {
	f := newLoginFixture(t)
	f.seedAccount(t, loginOwnerID, "owner@example.com", "owner", true, hashedPassword(t))

	cases := []struct {
		name     string
		email    string
		password string
		code     domain.ErrorCode
		message  string
	}{
		{"email vacío", "", loginPassword, usecase.CodeInvalidLoginEmail, "el email no puede estar vacío."},
		{"email en blanco", "   ", loginPassword, usecase.CodeInvalidLoginEmail, "el email no puede estar vacío."},
		{"email demasiado largo", strings.Repeat("a", 321) + "@example.com", loginPassword, usecase.CodeInvalidLoginEmail, "el email es demasiado largo."},
		{"contraseña vacía", "owner@example.com", "", usecase.CodeInvalidLoginPassword, "la contraseña no puede estar vacía."},
		{"contraseña demasiado larga", "owner@example.com", strings.Repeat("c", auth.MaxPasswordLen+1), usecase.CodeInvalidLoginPassword, "la contraseña es demasiado larga."},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			result, err := f.login.Authenticate(context.Background(), testCase.email, testCase.password)
			var semantic *domain.SemanticError
			if !errors.As(err, &semantic) {
				t.Fatalf("Authenticate() = %+v, %v; se esperaba *domain.SemanticError", result, err)
			}
			if semantic.Code() != testCase.code || semantic.Message() != testCase.message {
				t.Fatalf("rechazo = %q (%q); se esperaba %q (%q)",
					semantic.Message(), semantic.Code(), testCase.message, testCase.code)
			}
			if result != (usecase.LoginResult{}) {
				t.Fatalf("el rechazo de forma devolvió %+v; no debía producir ningún estado", result)
			}
		})
	}

	// One count, not one read per key: the shape step must write nothing for ANY
	// identifier, and the port answers one key at a time.
	var attempts int
	if err := f.handle.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM login_attempts`).Scan(&attempts); err != nil {
		t.Fatalf("contar los intentos guardados: %v", err)
	}
	if attempts != 0 {
		t.Fatalf("intentos guardados = %d; un rechazo de forma no toca el gate (C3)", attempts)
	}
	if stored := f.storedSessions(t); stored != 0 {
		t.Fatalf("sesiones guardadas = %d; un rechazo de forma no abre sesión", stored)
	}
}

// TestLoginChecksTheGateBeforeTouchingThePassword is the ORDER proof of C4: the account's
// hash is unreadable — the state that answers hash_unreadable — and the gate is already
// throttled, so the answer must be throttled. It also pins that a throttled attempt neither
// re-anchors the wait (L15) nor counts a new failure.
func TestLoginChecksTheGateBeforeTouchingThePassword(t *testing.T) {
	f := newLoginFixture(t)
	f.seedAccount(t, loginOwnerID, "owner@example.com", "owner", true, "")
	ctx := context.Background()
	for i := 0; i < auth.LoginFailureThreshold; i++ {
		if _, err := f.attempts.RegisterLoginFailure(ctx, "owner@example.com", loginNow, auth.LoginFailureThreshold); err != nil {
			t.Fatalf("RegisterLoginFailure(): %v", err)
		}
	}
	before, found := f.gateOf(t, "owner@example.com")
	if !found || before.Failures != auth.LoginFailureThreshold {
		t.Fatalf("estado del gate sembrado = %+v found=%v; se esperaban %d fallos", before, found, auth.LoginFailureThreshold)
	}

	result, err := f.login.Authenticate(ctx, "owner@example.com", loginPassword)
	if err != nil {
		t.Fatalf("Authenticate() error inesperado: %v", err)
	}
	if result.Status != usecase.LoginThrottled {
		t.Fatalf("estado = %q; se esperaba %q: el gate corre ANTES de tocar la contraseña (C4)",
			result.Status, usecase.LoginThrottled)
	}
	if result.Failures != auth.LoginFailureThreshold || result.RetryAfter != auth.LoginBackoff(auth.LoginFailureThreshold) {
		t.Fatalf("veredicto = %+v; se esperaban %d fallos y %s de espera",
			result, auth.LoginFailureThreshold, auth.LoginBackoff(auth.LoginFailureThreshold))
	}
	after, _ := f.gateOf(t, "owner@example.com")
	if after != before {
		t.Fatalf("el estado del gate cambió de %+v a %+v: un intento throttled no se cuenta ni re-ancla (L15)", before, after)
	}
}

// TestLoginDoesNotSpendAnAttemptOnAnUnreadableHash pins C3/L14: a password_hash that is NULL
// or that argon2id cannot read is an OPERATOR fault. It answers its own state and it does not
// consume one of the five attempts, so the operator cannot lock the account out by retrying.
func TestLoginDoesNotSpendAnAttemptOnAnUnreadableHash(t *testing.T) {
	f := newLoginFixture(t)
	f.seedAccount(t, loginOwnerID, "nulo@example.com", "owner", true, "")
	f.seedAccount(t, loginStaffID, "ilegible@example.com", "staff", true, "$argon2id$v=19$m=65536,t=3,p=2$no-es-un-hash")

	for _, email := range []string{"nulo@example.com", "ilegible@example.com"} {
		result, err := f.login.Authenticate(context.Background(), email, loginPassword)
		if err != nil {
			t.Fatalf("%s: Authenticate() error inesperado: %v", email, err)
		}
		if result.Status != usecase.LoginHashUnreadable {
			t.Fatalf("%s: estado = %q; se esperaba %q", email, result.Status, usecase.LoginHashUnreadable)
		}
		if result.Token != "" || result.Session != (domain.Session{}) {
			t.Fatalf("%s: el hash ilegible devolvió credenciales: %+v", email, result)
		}
		if _, found := f.gateOf(t, email); found {
			t.Fatalf("%s: un hash ilegible consumió un intento (C3/L14)", email)
		}
	}
	if stored := f.storedSessions(t); stored != 0 {
		t.Fatalf("sesiones guardadas = %d; un hash ilegible no abre sesión", stored)
	}
}

// TestLoginAnswersTheSameStateForUnknownWrongAndInactiveAccounts pins the no-oracle rule of
// C3: the three failures share one state, one attempt cost and one absence of credentials.
// The transport renders them with the same sentence, which is why the use case must not offer
// a way to tell them apart.
func TestLoginAnswersTheSameStateForUnknownWrongAndInactiveAccounts(t *testing.T) {
	f := newLoginFixture(t)
	f.seedAccount(t, loginOwnerID, "activa@example.com", "owner", true, hashedPassword(t))
	f.seedAccount(t, loginStaffID, "inactiva@example.com", "staff", false, hashedPassword(t))

	cases := []struct{ name, email, password string }{
		{"cuenta inexistente", "nadie@example.com", loginPassword},
		{"contraseña incorrecta", "activa@example.com", "otra-clave"},
		{"cuenta desactivada", "inactiva@example.com", loginPassword},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			result, err := f.login.Authenticate(context.Background(), testCase.email, testCase.password)
			if err != nil {
				t.Fatalf("Authenticate() = %v; las credenciales fallidas son ESTADO, no error (C8)", err)
			}
			if result.Status != usecase.LoginRejected {
				t.Fatalf("estado = %q; se esperaba %q", result.Status, usecase.LoginRejected)
			}
			if result.Failures != 1 || result.RetryAfter != 0 || result.SustainedDenial {
				t.Fatalf("veredicto = %+v; se esperaba el primer fallo, sin espera y sin denegación sostenida", result)
			}
			if result.Token != "" || result.Session != (domain.Session{}) {
				t.Fatalf("un rechazo devolvió credenciales: %+v", result)
			}
		})
	}
	if stored := f.storedSessions(t); stored != 0 {
		t.Fatalf("sesiones guardadas = %d; ninguna de las tres puede autenticar", stored)
	}
}

// TestLoginKeepsOneGateKeyPerAccountAndReportsTheCounter pins C4 step 4 (R1-001): the three
// spellings of one address share ONE counter, keyed on the account's own spelling, and the
// failures the gate reports grow with it.
func TestLoginKeepsOneGateKeyPerAccountAndReportsTheCounter(t *testing.T) {
	f := newLoginFixture(t)
	f.seedAccount(t, loginOwnerID, "Duenia@Example.com", "owner", true, hashedPassword(t))

	for expected, spelling := range []string{"Duenia@Example.com", "duenia@example.com", "DUENIA@EXAMPLE.COM"} {
		result, err := f.login.Authenticate(context.Background(), spelling, "otra-clave")
		if err != nil {
			t.Fatalf("%s: Authenticate() error inesperado: %v", spelling, err)
		}
		if result.Status != usecase.LoginRejected || result.Failures != expected+1 {
			t.Fatalf("%s: veredicto = %+v; se esperaba %q con %d fallo(s) contados en una sola clave",
				spelling, result, usecase.LoginRejected, expected+1)
		}
	}
	attempts, found := f.gateOf(t, "duenia@example.com")
	if !found || attempts.Failures != 3 {
		t.Fatalf("estado de la cuenta = %+v found=%v; las tres grafías debían contar en una sola clave", attempts, found)
	}
}

// TestLoginAuthenticatesAndStoresOnlyTheTokenHash pins C5 and the success row of C3: 32 CSPRNG
// bytes, base64url without padding for the caller, only the sha256 hex in the row, a 12-hour
// window from the injected clock, and the ladder reset.
func TestLoginAuthenticatesAndStoresOnlyTheTokenHash(t *testing.T) {
	f := newLoginFixture(t)
	f.seedAccount(t, loginOwnerID, "owner@example.com", "owner", true, hashedPassword(t))
	ctx := context.Background()
	// One failure before the success, so "the ladder is reset" is observable.
	if _, err := f.attempts.RegisterLoginFailure(ctx, "owner@example.com", loginNow, auth.LoginFailureThreshold); err != nil {
		t.Fatalf("RegisterLoginFailure(): %v", err)
	}

	result, err := f.login.Authenticate(ctx, "owner@example.com", loginPassword)
	if err != nil {
		t.Fatalf("Authenticate() error inesperado: %v", err)
	}
	if result.Status != usecase.LoginAuthenticated || result.Failures != 0 || result.RetryAfter != 0 {
		t.Fatalf("veredicto = %+v; se esperaba %q con el contador reiniciado", result, usecase.LoginAuthenticated)
	}
	if len(result.Token) != 43 {
		t.Fatalf("largo del token = %d; se esperaban 43 caracteres de base64url sin padding (C5)", len(result.Token))
	}
	if raw, err := base64.RawURLEncoding.DecodeString(result.Token); err != nil || len(raw) != 32 {
		t.Fatalf("el token %q no son 32 bytes en base64url sin padding (C5): %v", result.Token, err)
	}

	if result.Session.AccountID != loginOwnerID || len(result.Session.ID) != 36 || result.Session.Revoked() {
		t.Fatalf("sesión = %+v; se esperaba una sesión activa del UUID de la cuenta", result.Session)
	}
	if result.Session.CreatedAt != loginNow || result.Session.LastSeenAt != loginNow {
		t.Fatalf("instantes de la sesión = %q/%q; se esperaban los del reloj inyectado en %q",
			result.Session.CreatedAt, result.Session.LastSeenAt, loginNow)
	}
	created, err := time.Parse(domain.InstantLayout, result.Session.CreatedAt)
	if err != nil {
		t.Fatalf("created_at %q no es canónico: %v", result.Session.CreatedAt, err)
	}
	expires, err := time.Parse(domain.InstantLayout, result.Session.ExpiresAt)
	if err != nil {
		t.Fatalf("expires_at %q no es canónico: %v", result.Session.ExpiresAt, err)
	}
	if expires.Sub(created) != domain.SessionAbsoluteTTL {
		t.Fatalf("ventana absoluta = %s; se esperaba %s (C5)", expires.Sub(created), domain.SessionAbsoluteTTL)
	}

	// The stored digest is the ONE thing with no surface in the returned values: the port
	// only finds by hash and never returns the column, so it is read explicitly here.
	digest := sha256.Sum256([]byte(result.Token))
	tokenHash := hex.EncodeToString(digest[:])
	var stored string
	if err := f.handle.QueryRowContext(ctx, `SELECT token_hash FROM sessions WHERE id = ?`, result.Session.ID).Scan(&stored); err != nil {
		t.Fatalf("leer el hash guardado de la sesión: %v", err)
	}
	if stored != tokenHash || len(stored) != 64 {
		t.Fatalf("token_hash guardado = %q; se esperaba el sha256 hex (64 caracteres) del token", stored)
	}
	if stored == result.Token {
		t.Fatalf("la base guardó el token en claro (C5, R1-token-hash-unsalted)")
	}

	// The new session authenticates through the panel's own read: that is what "active" means.
	if _, found, err := f.sessions.FindSessionByTokenHash(ctx, tokenHash, loginNow); err != nil || !found {
		t.Fatalf("la sesión recién abierta no autentica: found=%v err=%v", found, err)
	}
	if _, found := f.gateOf(t, "owner@example.com"); found {
		t.Fatalf("el login exitoso no reinició el gate (C3/L13)")
	}
}

// TestLoginThrottlesWithoutVerifyingOrCountingAgain pins the throttled row of C3 and the two
// numbers it carries: the wait from the ladder, and the sustained episode of C9 — with a
// CORRECT password on the table, so a login that ignored the gate would authenticate.
func TestLoginThrottlesWithoutVerifyingOrCountingAgain(t *testing.T) {
	f := newLoginFixture(t)
	f.seedAccount(t, loginOwnerID, "owner@example.com", "owner", true, hashedPassword(t))
	ctx := context.Background()

	// Five failures twenty minutes ago anchor the denial episode; the sixth, now, re-anchors
	// the WAIT but not the episode, which is exactly the state a sustained attack leaves.
	started := fixedInstant(t, loginNow).Add(-20 * time.Minute).UTC().Format(domain.InstantLayout)
	for i := 0; i < auth.LoginFailureThreshold; i++ {
		if _, err := f.attempts.RegisterLoginFailure(ctx, "owner@example.com", started, auth.LoginFailureThreshold); err != nil {
			t.Fatalf("RegisterLoginFailure(): %v", err)
		}
	}
	gate, err := f.attempts.RegisterLoginFailure(ctx, "owner@example.com", loginNow, auth.LoginFailureThreshold)
	if err != nil {
		t.Fatalf("RegisterLoginFailure(): %v", err)
	}

	result, err := f.login.Authenticate(ctx, "owner@example.com", loginPassword)
	if err != nil {
		t.Fatalf("Authenticate() error inesperado: %v", err)
	}
	if result.Status != usecase.LoginThrottled {
		t.Fatalf("estado = %q; se esperaba %q aunque la contraseña sea correcta (C4)", result.Status, usecase.LoginThrottled)
	}
	if result.RetryAfter != auth.LoginBackoff(gate.Failures) || result.RetryAfter <= 0 {
		t.Fatalf("RetryAfter = %s; se esperaba %s (la escalera, no el fallo nuevo)", result.RetryAfter, auth.LoginBackoff(gate.Failures))
	}
	if result.Failures != gate.Failures || !result.SustainedDenial {
		t.Fatalf("veredicto = %+v; se esperaban %d fallos y la denegación sostenida (C9)", result, gate.Failures)
	}
	if result.Token != "" || result.Session != (domain.Session{}) {
		t.Fatalf("un intento throttled devolvió credenciales: %+v", result)
	}
	if stored := f.storedSessions(t); stored != 0 {
		t.Fatalf("sesiones guardadas = %d; un intento throttled no abre sesión", stored)
	}
	if after, _ := f.gateOf(t, "owner@example.com"); after != gate {
		t.Fatalf("el gate pasó de %+v a %+v: un intento throttled no se cuenta (L15)", gate, after)
	}
}

// TestLoginMapsACredentialReadFailureToItsOwnOutcome pins C4 step 3 for the two read failures
// that are not "found": ambiguity is NOT FOUND (same state, attempt counted) and any other
// read failure is infrastructure — wrapped, never a semantic rejection, nothing counted.
func TestLoginMapsACredentialReadFailureToItsOwnOutcome(t *testing.T) {
	f := newLoginFixture(t)
	ctx := context.Background()

	ambiguous, err := usecase.NewLogin(
		failingCredentials{err: fmt.Errorf("repositorio de credenciales: %w", domain.ErrAmbiguousCredentials)},
		f.throttle, f.sessions, f.clock)
	if err != nil {
		t.Fatalf("NewLogin(): %v", err)
	}
	result, err := ambiguous.Authenticate(ctx, "quien@example.com", loginPassword)
	if err != nil || result.Status != usecase.LoginRejected || result.Failures != 1 {
		t.Fatalf("Authenticate() = %+v, %v; la ambigüedad debía tratarse como cuenta inexistente (C4)", result, err)
	}
	if _, found := f.gateOf(t, "quien@example.com"); !found {
		t.Fatalf("la ambigüedad no contó el intento: es la misma respuesta que una cuenta inexistente")
	}

	broken, err := usecase.NewLogin(failingCredentials{err: errors.New("disco caído")}, f.throttle, f.sessions, f.clock)
	if err != nil {
		t.Fatalf("NewLogin(): %v", err)
	}
	_, readErr := broken.Authenticate(ctx, "otra@example.com", loginPassword)
	var semantic *domain.SemanticError
	if readErr == nil || errors.As(readErr, &semantic) {
		t.Fatalf("Authenticate() = %v; una falla de lectura es error de infraestructura, nunca semántico", readErr)
	}
	if !strings.Contains(readErr.Error(), "disco caído") {
		t.Fatalf("el error de infraestructura perdió su causa: %v", readErr)
	}
	if _, found := f.gateOf(t, "otra@example.com"); found {
		t.Fatalf("una falla de lectura contó un intento contra la cuenta")
	}
}

// failingCredentials is the port double of the read failures the real adapter cannot produce
// on demand (ambiguity needs a hand-edited file, an infrastructure failure needs a broken disk).
type failingCredentials struct{ err error }

func (c failingCredentials) FindCredentialsByEmail(context.Context, string) (domain.AccountCredentials, bool, error) {
	return domain.AccountCredentials{}, false, c.err
}

// TestNewLoginFailsClosedWithoutItsDependencies pins the wiring rule: a login missing a port
// could only fail at the first attempt, so it refuses to be built (AGENTS.md fail-closed).
func TestNewLoginFailsClosedWithoutItsDependencies(t *testing.T) {
	f := newLoginFixture(t)
	cases := []struct {
		name  string
		build func() (*usecase.Login, error)
	}{
		{"sin lectura de credenciales", func() (*usecase.Login, error) {
			return usecase.NewLogin(nil, f.throttle, f.sessions, f.clock)
		}},
		{"sin gate de intentos", func() (*usecase.Login, error) {
			return usecase.NewLogin(f.credentials, nil, f.sessions, f.clock)
		}},
		{"sin almacén de sesiones", func() (*usecase.Login, error) {
			return usecase.NewLogin(f.credentials, f.throttle, nil, f.clock)
		}},
		{"sin reloj", func() (*usecase.Login, error) {
			return usecase.NewLogin(f.credentials, f.throttle, f.sessions, nil)
		}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			login, err := testCase.build()
			if err == nil || login != nil {
				t.Fatalf("NewLogin() = %+v, %v; debía rechazar la configuración (fail-closed)", login, err)
			}
			if !strings.Contains(err.Error(), "login") {
				t.Fatalf("mensaje de configuración = %q; debía nombrar el caso de uso", err.Error())
			}
		})
	}
}
