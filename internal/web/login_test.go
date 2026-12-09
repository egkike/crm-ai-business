package web

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the transport half of C2-C6: POST /login with the four states of C3, POST
// /logout with C5's revocation, the CSRF verification of C6 and HEAD answering like GET
// (advisory R3-001).
//
// It runs against a SCRIPTED login: the sequence of C4 and the ladder of RF13 have their own
// suites (internal/application/usecase, internal/auth), so here the use case is a fake that
// answers a state on demand and the assertions are about the HTTP contract — status, headers,
// cookies, the exact sentence and which field carries it.

// --- fakes -----------------------------------------------------------------

// scriptedLogin is LoginAuthenticator with the answers a test needs, in order. A missing
// answer is an error, not a default: a test that posts more attempts than it scripted is a
// test whose premise is wrong.
type scriptedLogin struct {
	results []usecase.LoginResult
	errs    []error
	calls   []loginAttempt
}

// loginAttempt is what the use case received, so a test can prove the transport normalized
// the form exactly once and handed it over verbatim.
type loginAttempt struct {
	email    string
	password string
}

func (s *scriptedLogin) Authenticate(_ context.Context, email, password string) (usecase.LoginResult, error) {
	s.calls = append(s.calls, loginAttempt{email: email, password: password})
	index := len(s.calls) - 1
	if index < len(s.errs) && s.errs[index] != nil {
		return usecase.LoginResult{}, s.errs[index]
	}
	if index >= len(s.results) {
		return usecase.LoginResult{}, errors.New("el guion del fake no tiene ese intento")
	}
	return s.results[index], nil
}

var _ LoginAuthenticator = (*scriptedLogin)(nil)

// --- fixtures and helpers --------------------------------------------------

const (
	// The presented CSRF token of a signed-out browser: 43 base64url characters, the shape
	// this panel mints. verifyCSRF compares it with the field; nothing else reads its shape.
	testCSRFToken = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	// The session token the scripted use case answers on success.
	testIssuedSessionToken = "sesion-de-prueba-0123456789abcdefghijklmno"
)

// csrfCookies is the browser that already holds a token.
func csrfCookies() map[string]string {
	return map[string]string{csrfCookieName: testCSRFToken}
}

// loginForm is one submission of the access form, with the token attached unless a test
// removes it.
func loginForm(email, password string) url.Values {
	form := url.Values{formFieldEmail: {email}, formFieldPassword: {password}}
	form.Set(formFieldCSRF, testCSRFToken)
	return form
}

// buildPanelWith wires a handler over the given fakes, so the login suite can script the use
// case instead of the always-failing stub of the GET suite.
func buildPanelWith(t *testing.T, sessions *stubSessions, login LoginAuthenticator) *Handler {
	t.Helper()
	return buildPanelWithDeps(t, Dependencies{
		Sessions: sessions,
		Login:    login,
		Lockout:  stubLockout{},
		Assets:   Assets{},
		Board:    panelBoardFakes(),
		Workflow: panelWorkflowFakes(),
		Settings: panelSettingsFakes(),
		Clients:  panelClientsFakes(),
		Reports:  panelReportsFakes(),
		Loyalty:  panelLoyaltyFakes(),
	})
}

// buildPanelWithDeps wires a handler over an explicit dependency set, for the tests that need
// a field beyond the session store and the login — the CSRF minter seam.
func buildPanelWithDeps(t *testing.T, deps Dependencies) *Handler {
	t.Helper()
	handler, err := NewHandler(deps)
	if err != nil {
		t.Fatalf("NewHandler() = %v", err)
	}
	return handler
}

// post issues one form submission with the given cookie values (name → value) and Host.
func post(handler http.Handler, path, host string, cookies map[string]string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if host != "" {
		req.Host = host
	}
	for name, value := range cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// responseCookie finds one cookie of the response by name.
func responseCookie(t *testing.T, rec *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}

// captureLog redirects the package's log lines to a buffer for one test, so an assertion can
// read what the operator would read.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buffer := &bytes.Buffer{}
	previous := log.Writer()
	log.SetOutput(buffer)
	t.Cleanup(func() { log.SetOutput(previous) })
	return buffer
}

// --- POST /login: success --------------------------------------------------

// TestLoginPostAuthenticatesAndRotatesTheCSRF pins C2's success row and C6's rotation: the
// session cookie carries the minted token in the clear with C5's attributes, the CSRF token
// is replaced, and the answer is a 303 so a reload never resubmits credentials.
func TestLoginPostAuthenticatesAndRotatesTheCSRF(t *testing.T) {
	login := &scriptedLogin{results: []usecase.LoginResult{{
		Status: usecase.LoginAuthenticated,
		Token:  testIssuedSessionToken,
	}}}
	for _, tc := range []struct {
		name       string
		host       string
		wantSecure bool
	}{
		{name: "loopback no lleva Secure", host: "127.0.0.1:3002", wantSecure: false},
		{name: "un origen remoto sí", host: "panel.ejemplo.com", wantSecure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			login.calls = nil
			panel := buildPanelWith(t, &stubSessions{}, login)

			// El formulario llega con espacios de más: el transporte los recorta UNA vez y la
			// contraseña viaja verbatim (C3/C4 paso 3).
			rec := post(panel, "/login", tc.host, csrfCookies(), loginForm("  Duenia@Example.COM  ", "clave correcta"))

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
				t.Fatalf("POST /login = %d → %q, se espera 303 /", rec.Code, rec.Header().Get("Location"))
			}
			if len(login.calls) != 1 {
				t.Fatalf("el caso de uso recibió %d intentos, se espera 1", len(login.calls))
			}
			if got := login.calls[0].email; got != "Duenia@Example.COM" {
				t.Fatalf("el email llegó al caso de uso como %q; el transporte sólo recorta espacios", got)
			}
			if got := login.calls[0].password; got != "clave correcta" {
				t.Fatalf("la contraseña llegó como %q; no se recorta ni se normaliza", got)
			}

			session := responseCookie(t, rec, sessionCookieName)
			if session == nil {
				t.Fatalf("el login exitoso no emitió la cookie de sesión")
			}
			if session.Value != testIssuedSessionToken {
				t.Fatalf("la cookie de sesión no lleva el token minteado")
			}
			if !session.HttpOnly || session.Path != "/" || session.SameSite != http.SameSiteStrictMode {
				t.Fatalf("atributos de la sesión = HttpOnly:%v Path:%q SameSite:%v", session.HttpOnly, session.Path, session.SameSite)
			}
			if session.Secure != tc.wantSecure {
				t.Fatalf("Secure = %v, se espera %v para Host %q", session.Secure, tc.wantSecure, tc.host)
			}
			if session.MaxAge != int(domain.SessionAbsoluteTTL.Seconds()) {
				t.Fatalf("Max-Age = %d, se espera %d", session.MaxAge, int(domain.SessionAbsoluteTTL.Seconds()))
			}

			rotated := responseCookie(t, rec, csrfCookieName)
			if rotated == nil {
				t.Fatalf("el login exitoso no rotó el token CSRF (C6)")
			}
			if rotated.Value == testCSRFToken {
				t.Fatalf("el token CSRF no se rotó: sigue siendo el presentado")
			}
			if !isCSRFToken(rotated.Value) {
				t.Fatalf("el token CSRF rotado no tiene la forma que el panel emite: %q", rotated.Value)
			}
		})
	}
}

// TestLoginPostRotationFailureKeepsTheResponseAtomic pins the atomicity advisories
// R1-session-cookie-before-csrf-rotation-failure and
// R3-login-partial-cookie-on-csrf-mint-failure: minting the rotated token can fail, and when it
// does, NOTHING of the response may survive. A 500 that already carried the session cookie
// hands the browser a live session for a login the panel just reported as impossible — the
// person would be signed in while being told the operation could not be completed.
func TestLoginPostRotationFailureKeepsTheResponseAtomic(t *testing.T) {
	login := &scriptedLogin{results: []usecase.LoginResult{{
		Status: usecase.LoginAuthenticated,
		Token:  testIssuedSessionToken,
	}}}
	panel := buildPanelWithDeps(t, Dependencies{
		Sessions: &stubSessions{},
		Login:    login,
		Lockout:  stubLockout{},
		Board:    panelBoardFakes(),
		Workflow: panelWorkflowFakes(),
		Settings: panelSettingsFakes(),
		Clients:  panelClientsFakes(),
		Reports:  panelReportsFakes(),
		Loyalty:  panelLoyaltyFakes(),
		MintCSRF: func() (string, error) { return "", errors.New("sin entropía") },
	})
	logs := captureLog(t)

	rec := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "clave correcta"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /login con el minteo del CSRF roto = %d, se espera 500", rec.Code)
	}
	if cookie := responseCookie(t, rec, sessionCookieName); cookie != nil {
		t.Fatalf("la respuesta 500 emitió la cookie de sesión %q: el navegador quedó con una sesión viva", cookie.Value)
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("la respuesta emitió %d cookies, se espera ninguna: la rotación es atómica", len(cookies))
	}
	if !strings.Contains(rec.Body.String(), msgInternal) {
		t.Fatalf("el cuerpo no muestra el error interno genérico; el cuerpo es %q", rec.Body.String())
	}
	if !strings.Contains(logs.String(), "no se pudo rotar el token CSRF") {
		t.Fatalf("no se registró la causa del fallo; el log es %q", logs.String())
	}
}

// --- POST /login: the refusals of C3 ---------------------------------------

// TestLoginPostRejectedShowsTheGenericSentenceAndTheAttemptHelp pins C3's rejected row: the
// single credentials sentence, the counter as FIELD HELP, no alert-free form, and NO cookie.
func TestLoginPostRejectedShowsTheGenericSentenceAndTheAttemptHelp(t *testing.T) {
	login := &scriptedLogin{results: []usecase.LoginResult{{Status: usecase.LoginRejected, Failures: 3}}}
	panel := buildPanelWith(t, &stubSessions{}, login)

	rec := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "mal"))

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /login rechazado = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, msgBadCredentials) {
		t.Fatalf("el formulario no muestra %q", msgBadCredentials)
	}
	if !strings.Contains(body, `role="alert"`) {
		t.Fatalf("la alerta no se anuncia con role=\"alert\"")
	}
	if !strings.Contains(body, "intento 3 de 5") {
		t.Fatalf("el formulario no muestra el contador como ayuda del campo")
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("un rechazo emitió %d cookies, se espera ninguna", len(cookies))
	}
	if !strings.Contains(body, `name="csrf" value="`+testCSRFToken+`"`) {
		t.Fatalf("el formulario no repite el token presentado; el envío siguiente fallaría")
	}
}

// TestLoginPostThrottledRoundsTheWaitUp pins C3's throttled row and L13's rounding: 429, a
// `Retry-After` in seconds rounded UP (never truncated) and the sentence agreeing with it,
// singular included.
func TestLoginPostThrottledRoundsTheWaitUp(t *testing.T) {
	cases := []struct {
		name        string
		retryAfter  time.Duration
		wantHeader  string
		wantMessage string
	}{
		{name: "treinta segundos", retryAfter: 30 * time.Second, wantHeader: "30", wantMessage: "volvé a intentar en 30 segundos."},
		{name: "un segundo exacto", retryAfter: time.Second, wantHeader: "1", wantMessage: "volvé a intentar en 1 segundo."},
		{name: "medio segundo sube a uno", retryAfter: 500 * time.Millisecond, wantHeader: "1", wantMessage: "volvé a intentar en 1 segundo."},
		{name: "29s y medio sube a treinta", retryAfter: 29500 * time.Millisecond, wantHeader: "30", wantMessage: "volvé a intentar en 30 segundos."},
		{name: "el tope de quince minutos", retryAfter: auth.LoginBackoffMax, wantHeader: "900", wantMessage: "volvé a intentar en 900 segundos."},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			login := &scriptedLogin{results: []usecase.LoginResult{{
				Status:     usecase.LoginThrottled,
				RetryAfter: tc.retryAfter,
				Failures:   auth.LoginFailureThreshold,
			}}}
			panel := buildPanelWith(t, &stubSessions{}, login)

			rec := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "mal"))

			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("POST /login throttled = %d, se espera 429", rec.Code)
			}
			if got := rec.Header().Get("Retry-After"); got != tc.wantHeader {
				t.Fatalf("Retry-After = %q, se espera %q", got, tc.wantHeader)
			}
			if body := rec.Body.String(); !strings.Contains(body, tc.wantMessage) {
				t.Fatalf("el formulario no dice %q", tc.wantMessage)
			}
			if cookies := rec.Result().Cookies(); len(cookies) != 0 {
				t.Fatalf("un throttled emitió %d cookies, se espera ninguna", len(cookies))
			}
		})
	}
}

// TestLoginPostHashUnreadableIsAnOperatorFault pins C3's hash-unreadable row: the message
// names the owner, and ONE log line reports it with the address MASKED and no hash anywhere
// (AGENTS.md: raw PII never reaches a log file).
func TestLoginPostHashUnreadableIsAnOperatorFault(t *testing.T) {
	login := &scriptedLogin{results: []usecase.LoginResult{{Status: usecase.LoginHashUnreadable}}}
	panel := buildPanelWith(t, &stubSessions{}, login)
	logs := captureLog(t)

	rec := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "lo-que-sea"))

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /login con hash ilegible = %d, se espera 200", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, msgHashUnreadable) {
		t.Fatalf("el formulario no muestra %q", msgHashUnreadable)
	}
	if body := rec.Body.String(); strings.Contains(body, msgBadCredentials) {
		t.Fatalf("un hash ilegible no puede leerse como credenciales incorrectas (C3/L14)")
	}

	if lines := strings.Count(logs.String(), "\n"); lines != 1 {
		t.Fatalf("el hash ilegible escribió %d líneas de log, se espera exactamente 1:\n%s", lines, logs.String())
	}
	if strings.Contains(logs.String(), "duenia") {
		t.Fatalf("el log nombra el identificador en claro: %q", logs.String())
	}
	if !strings.Contains(logs.String(), auth.MaskIdentifierForAudit("duenia@example.com")) {
		t.Fatalf("el log no informa el identificador enmascarado para la línea: %q", logs.String())
	}
}

// TestLoginPostShapeErrorsAttachToTheirField pins the shape refusals: the use case's exact
// Spanish sentence at 200, attached to the field that produced it, so the person knows which
// input to fix without parsing the text.
func TestLoginPostShapeErrorsAttachToTheirField(t *testing.T) {
	cases := []struct {
		name       string
		code       domain.ErrorCode
		message    string
		wantField  string
		otherField string
	}{
		{
			name:       "email vacío",
			code:       usecase.CodeInvalidLoginEmail,
			message:    "el email no puede estar vacío.",
			wantField:  `id="email-error"`,
			otherField: `id="password-error"`,
		},
		{
			name:       "contraseña demasiado larga",
			code:       usecase.CodeInvalidLoginPassword,
			message:    "la contraseña es demasiado larga.",
			wantField:  `id="password-error"`,
			otherField: `id="email-error"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			login := &scriptedLogin{errs: []error{domain.NewSemanticError(tc.code, tc.message)}}
			panel := buildPanelWith(t, &stubSessions{}, login)

			rec := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("", ""))

			if rec.Code != http.StatusOK {
				t.Fatalf("POST /login con forma inválida = %d, se espera 200", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.message) {
				t.Fatalf("el formulario no muestra el mensaje exacto %q", tc.message)
			}
			if !strings.Contains(body, tc.wantField) {
				t.Fatalf("el mensaje no está adjunto al campo correcto (%s)", tc.wantField)
			}
			if strings.Contains(body, tc.otherField) {
				t.Fatalf("el mensaje se adjuntó al campo equivocado (%s)", tc.otherField)
			}
			if !strings.Contains(body, `aria-invalid="true"`) {
				t.Fatalf("el campo rechazado no se anuncia como inválido")
			}
			if cookies := rec.Result().Cookies(); len(cookies) != 0 {
				t.Fatalf("una forma inválida emitió %d cookies, se espera ninguna", len(cookies))
			}
		})
	}

	t.Run("un código sin campo en el formulario falla cerrado", func(t *testing.T) {
		login := &scriptedLogin{errs: []error{domain.NewSemanticError(domain.CodeTicketNotFound, "otro mensaje")}}
		panel := buildPanelWith(t, &stubSessions{}, login)

		rec := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "x"))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("un rechazo sin campo = %d, se espera 500", rec.Code)
		}
		if body := rec.Body.String(); !strings.Contains(body, msgInternal) || strings.Contains(body, "otro mensaje") {
			t.Fatalf("el rechazo sin campo no cayó en el error interno genérico")
		}
	})
}

// TestLoginPostInternalFailureIsNotACredentialAnswer pins the sanitization boundary
// (AGENTS.md contract 2): an infrastructure failure is the panel's generic internal error,
// never a sentence that tells the person their password was wrong.
func TestLoginPostInternalFailureIsNotACredentialAnswer(t *testing.T) {
	login := &scriptedLogin{errs: []error{errors.New("la base no responde: detalle interno")}}
	panel := buildPanelWith(t, &stubSessions{}, login)
	captureLog(t)

	rec := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "x"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /login con falla de infraestructura = %d, se espera 500", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, msgInternal) {
		t.Fatalf("el documento no muestra %q", msgInternal)
	}
	if strings.Contains(body, msgBadCredentials) {
		t.Fatalf("una falla interna no puede responder «credenciales incorrectas»")
	}
	if strings.Contains(body, "detalle interno") {
		t.Fatalf("el documento filtró el error interno: %q", body)
	}
}

// --- C6: the token on every POST -------------------------------------------

// TestCSRFIsRequiredOnEveryPost pins C6: a field that does not match the cookie, a missing
// cookie, a missing field, or a token smuggled in the query string are all a 403 with the
// C3 sentence, and NOTHING else happens — no gate call, no session write, no cookie change.
func TestCSRFIsRequiredOnEveryPost(t *testing.T) {
	cases := []struct {
		name    string
		cookies map[string]string
		form    url.Values
	}{
		{
			name:    "sin cookie",
			cookies: nil,
			form:    loginForm("duenia@example.com", "x"),
		},
		{
			name:    "sin campo",
			cookies: csrfCookies(),
			form:    url.Values{formFieldEmail: {"duenia@example.com"}, formFieldPassword: {"x"}},
		},
		{
			name:    "campo distinto de la cookie",
			cookies: csrfCookies(),
			form: func() url.Values {
				form := loginForm("duenia@example.com", "x")
				form.Set(formFieldCSRF, strings.Repeat("b", 43))
				return form
			}(),
		},
		{
			name:    "sólo en la query string",
			cookies: csrfCookies(),
			form:    url.Values{formFieldEmail: {"duenia@example.com"}, formFieldPassword: {"x"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sessions := &stubSessions{session: activeSession(time.Now()), found: true, touchFound: true}
			login := &scriptedLogin{results: []usecase.LoginResult{{Status: usecase.LoginAuthenticated, Token: testIssuedSessionToken}}}
			panel := buildPanelWith(t, sessions, login)

			path := "/login"
			if tc.name == "sólo en la query string" {
				// El token viaja en la URL y no en el cuerpo: el doble envío exige las dos
				// mitades, y la query es la mitad que el atacante puede elegir.
				path = "/login?" + formFieldCSRF + "=" + testCSRFToken
			}

			rec := post(panel, path, "127.0.0.1:3002", tc.cookies, tc.form)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("POST %s = %d, se espera 403", path, rec.Code)
			}
			if body := rec.Body.String(); !strings.Contains(body, msgCSRFRejected) {
				t.Fatalf("el documento no muestra %q", msgCSRFRejected)
			}
			if len(login.calls) != 0 {
				t.Fatalf("el token inválido llegó al caso de uso: %d intentos", len(login.calls))
			}
			if cookies := rec.Result().Cookies(); len(cookies) != 0 {
				t.Fatalf("un 403 emitió %d cookies, se espera ninguna", len(cookies))
			}
		})
	}
}

// --- item 7: the threshold, at the transport -------------------------------

// TestFifthFailureIsRejectedAndTheSixthIsThrottled pins RF13's criterion at the transport
// (C3's closing rule): the attempt that REACHES the threshold still answers "rejected" with
// Failures=5 — the gate has not denied it — and the next one answers 429 with the first wait
// of the ladder, 30 seconds. The ladder itself is pinned in internal/auth.
func TestFifthFailureIsRejectedAndTheSixthIsThrottled(t *testing.T) {
	const threshold = auth.LoginFailureThreshold

	login := &scriptedLogin{}
	for failures := 1; failures <= threshold; failures++ {
		login.results = append(login.results, usecase.LoginResult{Status: usecase.LoginRejected, Failures: failures})
	}
	login.results = append(login.results, usecase.LoginResult{
		Status:     usecase.LoginThrottled,
		RetryAfter: 30 * time.Second,
		Failures:   threshold,
	})

	panel := buildPanelWith(t, &stubSessions{}, login)

	for failures := 1; failures < threshold; failures++ {
		rec := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "mal"))
		if rec.Code != http.StatusOK {
			t.Fatalf("el intento %d = %d, se espera 200 (todavía no lo niega el gate)", failures, rec.Code)
		}
		if got := rec.Header().Get("Retry-After"); got != "" {
			t.Fatalf("el intento %d anunció Retry-After %q sin estar bloqueado", failures, got)
		}
	}

	fifth := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "mal"))
	if fifth.Code != http.StatusOK {
		t.Fatalf("el intento umbral = %d, se espera 200", fifth.Code)
	}
	if body := fifth.Body.String(); !strings.Contains(body, "intento 5 de 5") {
		t.Fatalf("el intento umbral no muestra «intento 5 de 5»: %q", body)
	}
	if body := fifth.Body.String(); strings.Contains(body, "demasiados intentos seguidos") {
		t.Fatalf("el intento umbral no puede responder como throttled (C3)")
	}

	sixth := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "mal"))
	if sixth.Code != http.StatusTooManyRequests {
		t.Fatalf("el sexto intento = %d, se espera 429", sixth.Code)
	}
	if got := sixth.Header().Get("Retry-After"); got != strconv.Itoa(int((30 * time.Second).Seconds())) {
		t.Fatalf("Retry-After del sexto intento = %q, se espera %q", got, "30")
	}
	if body := sixth.Body.String(); !strings.Contains(body, "volvé a intentar en 30 segundos.") {
		t.Fatalf("el sexto intento no muestra la espera de 30 segundos: %q", body)
	}
}

// --- C9: the sustained denial's consumer -----------------------------------

// TestSustainedDenialLogsOneMaskedAlert pins C9: a denial the gate calls SUSTAINED writes ONE
// line, with a distinguishable prefix, the MASKED identifier and the minutes of denial —
// never the address in the clear, and never anything on the page (SustainedThrottle is
// internal).
func TestSustainedDenialLogsOneMaskedAlert(t *testing.T) {
	t.Run("denegación sostenida", func(t *testing.T) {
		login := &scriptedLogin{results: []usecase.LoginResult{{
			Status:          usecase.LoginThrottled,
			RetryAfter:      30 * time.Second,
			Failures:        auth.LoginFailureThreshold,
			SustainedDenial: true,
		}}}
		panel := buildPanelWith(t, &stubSessions{}, login)
		logs := captureLog(t)

		rec := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "x"))

		if lines := strings.Count(logs.String(), "\n"); lines != 1 {
			t.Fatalf("la denegación sostenida escribió %d líneas, se espera exactamente 1:\n%s", lines, logs.String())
		}
		line := logs.String()
		if !strings.Contains(line, sustainedDenialPrefix) {
			t.Fatalf("la línea no arranca con el prefijo distinguible %q: %q", sustainedDenialPrefix, line)
		}
		if strings.Contains(line, "duenia") {
			t.Fatalf("la línea nombra el identificador en claro: %q", line)
		}
		if !strings.Contains(line, auth.MaskIdentifierForAudit("duenia@example.com")) {
			t.Fatalf("la línea no informa el identificador enmascarado para la línea: %q", line)
		}
		if want := strconv.Itoa(int(auth.LoginSustainedDenial.Minutes())); !strings.Contains(line, want+" minutos") {
			t.Fatalf("la línea no informa los minutos de denegación (%s): %q", want, line)
		}
		if body := rec.Body.String(); strings.Contains(body, sustainedDenialPrefix) || strings.Contains(body, "minutos denegado") {
			t.Fatalf("la señal interna llegó a la pantalla")
		}
	})

	t.Run("una denegación joven no se registra", func(t *testing.T) {
		login := &scriptedLogin{results: []usecase.LoginResult{{
			Status:     usecase.LoginThrottled,
			RetryAfter: 30 * time.Second,
			Failures:   auth.LoginFailureThreshold,
		}}}
		panel := buildPanelWith(t, &stubSessions{}, login)
		logs := captureLog(t)

		post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "x"))

		if logs.Len() != 0 {
			t.Fatalf("una denegación no sostenida no escribe log: %q", logs.String())
		}
	})
}

// --- POST /logout (C2, C5) -------------------------------------------------

// TestLogoutRevokesTheSessionAndExpiresBothCookies pins C2's authenticated row of /logout:
// the presented session is revoked with the CANONICAL instant, both panel cookies are expired
// in the same response, and the answer is a 303 to the login.
func TestLogoutRevokesTheSessionAndExpiresBothCookies(t *testing.T) {
	sessions := &stubSessions{session: activeSession(time.Now()), found: true, touchFound: true}
	panel := buildPanelWith(t, sessions, &scriptedLogin{})

	form := url.Values{formFieldCSRF: {testCSRFToken}}
	cookies := map[string]string{sessionCookieName: "cookie-token", csrfCookieName: testCSRFToken}

	rec := post(panel, "/logout", "127.0.0.1:3002", cookies, form)

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("POST /logout = %d → %q, se espera 303 /login", rec.Code, rec.Header().Get("Location"))
	}
	if len(sessions.revokes) != 1 {
		t.Fatalf("el logout revocó %d sesiones, se espera 1", len(sessions.revokes))
	}
	sessionID, instant, _ := strings.Cut(sessions.revokes[0], "@")
	if sessionID != testSessionID {
		t.Fatalf("el logout revocó %q, se espera la sesión presentada", sessionID)
	}
	if !domain.IsCanonicalInstant(instant) {
		t.Fatalf("el instante de revocación %q no está en la forma canónica", instant)
	}

	for _, name := range []string{sessionCookieName, csrfCookieName} {
		cookie := responseCookie(t, rec, name)
		if cookie == nil {
			t.Fatalf("el logout no venció la cookie %q", name)
		}
		if cookie.MaxAge >= 0 || cookie.Value != "" {
			t.Fatalf("la cookie %q no se venció: Max-Age=%d valor=%q", name, cookie.MaxAge, cookie.Value)
		}
	}
}

// TestLogoutIsIdempotentWithoutASession pins C2's other row: with no cookie, or with one that
// authenticates nothing, /logout ends at the login with no error and revokes nothing. The
// CSRF token is not demanded when there is no state to change, which is what makes the
// idempotent answer possible.
func TestLogoutIsIdempotentWithoutASession(t *testing.T) {
	cases := []struct {
		name    string
		cookies map[string]string
	}{
		{name: "sin cookie", cookies: nil},
		{name: "con un token desconocido", cookies: map[string]string{sessionCookieName: "cookie-vencida"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sessions := &stubSessions{}
			panel := buildPanelWith(t, sessions, &scriptedLogin{})

			rec := post(panel, "/logout", "127.0.0.1:3002", tc.cookies, url.Values{})

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Fatalf("POST /logout = %d → %q, se espera 303 /login", rec.Code, rec.Header().Get("Location"))
			}
			if len(sessions.revokes) != 0 {
				t.Fatalf("el logout revocó %d sesiones sin sesión presentada", len(sessions.revokes))
			}
			if cookie := responseCookie(t, rec, sessionCookieName); cookie == nil || cookie.MaxAge >= 0 {
				t.Fatalf("el logout no venció la cookie de sesión presentada")
			}
		})
	}
}

// TestLogoutRefusesAForgedCSRFAndKeepsTheSession pins the one case where a logout DOES have
// something to change: with an active session, a missing or foreign token is a 403 with no
// effect — the session stays alive — because a logout fired by a link is the defect C2 names.
func TestLogoutRefusesAForgedCSRFAndKeepsTheSession(t *testing.T) {
	sessions := &stubSessions{session: activeSession(time.Now()), found: true, touchFound: true}
	panel := buildPanelWith(t, sessions, &scriptedLogin{})

	form := url.Values{formFieldCSRF: {strings.Repeat("b", 43)}}
	cookies := map[string]string{sessionCookieName: "cookie-token", csrfCookieName: testCSRFToken}

	rec := post(panel, "/logout", "127.0.0.1:3002", cookies, form)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /logout con token ajeno = %d, se espera 403", rec.Code)
	}
	if len(sessions.revokes) != 0 {
		t.Fatalf("un 403 revocó la sesión: no debía tener efecto")
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("un 403 de logout cambió %d cookies", len(cookies))
	}
}

// TestLogoutStoreFailureIsNotALogout pins advisory R3-002 on the state-changing verb: a store
// that cannot revoke answers 500 and NEVER claims the person left while the session is still
// valid.
func TestLogoutStoreFailureIsNotALogout(t *testing.T) {
	sessions := &stubSessions{
		session:    activeSession(time.Now()),
		found:      true,
		touchFound: true,
		revokeErr:  errors.New("disco lleno"),
	}
	panel := buildPanelWith(t, sessions, &scriptedLogin{})
	captureLog(t)

	form := url.Values{formFieldCSRF: {testCSRFToken}}
	cookies := map[string]string{sessionCookieName: "cookie-token", csrfCookieName: testCSRFToken}

	rec := post(panel, "/logout", "127.0.0.1:3002", cookies, form)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /logout con el store roto = %d, se espera 500", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, msgInternal) {
		t.Fatalf("el documento no muestra %q", msgInternal)
	}
	if cookie := responseCookie(t, rec, sessionCookieName); cookie != nil {
		t.Fatalf("un logout fallido venció la cookie como si hubiera funcionado")
	}
}

// TestLoginLogLinesMaskTheIdentifierForTheLine pins the seam where the panel's TWO login lines are
// written (review-7bc5802b0956a50f, R3-mask-without-domain-weakened): both mask with
// auth.MaskIdentifierForAudit, so an identifier with NO domain keeps nothing of itself — not the
// four-digit tail the display mask keeps — while an address keeps its domain and loses only the local
// part, which is what makes the line readable.
//
// The form is what reaches these lines: the transport trims the identifier and logs it verbatim, so
// the case that used to publish four characters of a phone number is reachable through an ordinary
// POST. A deployment that keyed its accounts by phone would have found them in its own log.
func TestLoginLogLinesMaskTheIdentifierForTheLine(t *testing.T) {
	const phone = "+5491145678901"

	t.Run("la denegación sostenida no publica la cola", func(t *testing.T) {
		login := &scriptedLogin{results: []usecase.LoginResult{{
			Status:          usecase.LoginThrottled,
			RetryAfter:      30 * time.Second,
			Failures:        auth.LoginFailureThreshold,
			SustainedDenial: true,
		}}}
		panel := buildPanelWith(t, &stubSessions{}, login)
		logs := captureLog(t)

		post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm(phone, "x"))

		line := logs.String()
		if !strings.Contains(line, sustainedDenialPrefix) {
			t.Fatalf("no se escribió la línea de C9: %q", line)
		}
		if strings.Contains(line, "8901") || strings.Contains(line, phone) {
			t.Fatalf("la línea de C9 conserva la cola del identificador: %q", line)
		}
		if !strings.Contains(line, auth.MaskIdentifierForAudit(phone)) {
			t.Fatalf("la línea de C9 no lleva la máscara de la línea %q: %q", auth.MaskIdentifierForAudit(phone), line)
		}
	})

	t.Run("el hash ilegible no publica la cola", func(t *testing.T) {
		login := &scriptedLogin{results: []usecase.LoginResult{{Status: usecase.LoginHashUnreadable}}}
		panel := buildPanelWith(t, &stubSessions{}, login)
		logs := captureLog(t)

		post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm(phone, "x"))

		line := logs.String()
		if !strings.Contains(line, "hash de contraseña ilegible") {
			t.Fatalf("no se escribió la línea del hash ilegible: %q", line)
		}
		if strings.Contains(line, "8901") || strings.Contains(line, phone) {
			t.Fatalf("la línea del hash ilegible conserva la cola del identificador: %q", line)
		}
	})

	t.Run("con dominio las dos líneas conservan el dominio", func(t *testing.T) {
		login := &scriptedLogin{results: []usecase.LoginResult{{
			Status:          usecase.LoginThrottled,
			RetryAfter:      30 * time.Second,
			Failures:        auth.LoginFailureThreshold,
			SustainedDenial: true,
		}}}
		panel := buildPanelWith(t, &stubSessions{}, login)
		logs := captureLog(t)

		post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "x"))

		line := logs.String()
		if !strings.Contains(line, "d*****@example.com") {
			t.Fatalf("la línea no conserva el dominio del identificador: %q", line)
		}
		if strings.Contains(line, "duenia") {
			t.Fatalf("la línea conserva la parte local: %q", line)
		}
	})
}
