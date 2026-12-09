package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// The panel's transport suite: C2's routes and codes, C5/C6's cookies and C7's headers,
// all through httptest against a FAKE session store. The suite never opens SQLite and never
// depends on whether web/dist was built on this machine (the asset set is injected).

// --- fakes -----------------------------------------------------------------

// stubSessions is domain.SessionStore as the panel uses it: the authenticated read, the
// activity write and the logout's revocation. The two account-wide methods are not called by
// this package's routes and answer as a store that forgot them would.
type stubSessions struct {
	session    domain.Session
	found      bool
	findErr    error
	touchFound bool
	touchErr   error
	revokeErr  error

	finds   []string
	touches []string
	revokes []string
}

func (s *stubSessions) CreateSession(_ context.Context, session domain.Session) (domain.Session, error) {
	return session, nil
}

func (s *stubSessions) FindSessionByTokenHash(_ context.Context, tokenHash, now string) (domain.Session, bool, error) {
	s.finds = append(s.finds, tokenHash+"@"+now)
	return s.session, s.found, s.findErr
}

func (s *stubSessions) TouchSession(_ context.Context, sessionID, seenAt string) (bool, error) {
	s.touches = append(s.touches, sessionID+"@"+seenAt)
	return s.touchFound, s.touchErr
}

func (s *stubSessions) RevokeSession(_ context.Context, sessionID, revokedAt string) (bool, error) {
	s.revokes = append(s.revokes, sessionID+"@"+revokedAt)
	return s.revokeErr == nil, s.revokeErr
}

func (s *stubSessions) RevokeAccountSessions(context.Context, string, string) (int, error) {
	return 0, nil
}

// stubLogin is the always-failing login of the GET suite: it exists so the routing,
// cookie and header tests never depend on a business answer. The POST suite scripts its own
// (login_test.go).
type stubLogin struct{}

func (stubLogin) Authenticate(context.Context, string, string) (usecase.LoginResult, error) {
	return usecase.LoginResult{}, errors.New("el login no se ejerce en este slice")
}

// stubLockout is the operator's exit, wired and — as C9 and L16 fix — not called by any
// route of this slice. It exists so the suite proves NewHandler ACCEPTS a complete wiring.
type stubLockout struct{}

func (stubLockout) Clear(context.Context, string) (usecase.LockoutCleared, error) {
	return usecase.LockoutCleared{}, errors.New("el desbloqueo no se ejerce en este slice")
}

// --- fixtures --------------------------------------------------------------

var (
	testSessionID                     = "8f14e45f-ceea-467a-9f2e-0f1e6f9a0b11"
	_             domain.SessionStore = (*stubSessions)(nil)
)

// activeSession is a session the domain considers valid at now: created an hour ago,
// expiring in eleven hours, last seen a minute ago.
func activeSession(now time.Time) domain.Session {
	at := now.UTC()
	return domain.Session{
		ID:         testSessionID,
		AccountID:  "2a1b3c4d-0000-4000-8000-000000000001",
		TokenHash:  "no importa: el fake no mira el hash",
		CreatedAt:  at.Add(-time.Hour).Format(domain.InstantLayout),
		ExpiresAt:  at.Add(11 * time.Hour).Format(domain.InstantLayout),
		LastSeenAt: at.Add(-time.Minute).Format(domain.InstantLayout),
	}
}

// panelClientsFakes is the zero-value clients wiring the rest of the suite starts from: a read that
// knows no row and a merge that moves nothing. A test scripts the field it needs, which is the same
// arrangement panelBoardFakes uses — and every suite that builds its own Dependencies{} literal needs
// it, because the screen is a required part of the panel (Dependencies.Clients).
func panelClientsFakes() *ClientsDependencies {
	return &ClientsDependencies{Lookup: &stubClientLookup{}, Merge: &stubClientMerge{}}
}

// panelReportsFakes is the zero-value dashboard wiring the rest of the suite starts from: a read that
// answers an empty business for whatever window it is asked for. Same arrangement, same reason
// (Dependencies.Reports).
func panelReportsFakes() *ReportsDependencies {
	return &ReportsDependencies{Dashboard: &fakeDashboard{}}
}

// buildPanel wires a handler over the given fakes and asset set.
func buildPanel(t *testing.T, sessions *stubSessions, assets Assets) *Handler {
	t.Helper()
	handler, err := NewHandler(Dependencies{
		Sessions: sessions,
		Login:    stubLogin{},
		Lockout:  stubLockout{},
		Assets:   assets,
		Workflow: panelWorkflowFakes(),
		Settings: panelSettingsFakes(),
		// The board is part of every panel from F4 T4 on (B1: `/` IS the board). The zero-value
		// wiring lives beside its own suite in board_test.go, so a transport test that does not
		// script it gets an empty board and actions that answer their zero value.
		Board: panelBoardFakes(),
		// From F4 T7 and T8 on the clients screen and the dashboard are part of every panel too: no
		// surface of this package is optional any more, so a fixture that leaves one out does not
		// compose at all.
		Clients: panelClientsFakes(),
		Reports: panelReportsFakes(),
		Loyalty: panelLoyaltyFakes(),
	})
	if err != nil {
		t.Fatalf("NewHandler() = %v", err)
	}
	return handler
}

// get issues one GET with the given cookie values (name → value) and Host.
func get(handler http.Handler, path, host string, cookies map[string]string) *httptest.ResponseRecorder {
	return issue(handler, http.MethodGet, path, host, cookies)
}

// issue builds one request of the given method with its cookies and Host.
func issue(handler http.Handler, method, path, host string, cookies map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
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

func authenticated() map[string]string {
	return map[string]string{sessionCookieName: "cookie-token"}
}

// --- headers (C7) ----------------------------------------------------------

// TestEveryResponseCarriesTheSecurityHeaders pins C7 on every route of this slice,
// including the refusals: a CSP that only covers the happy path is not a CSP.
func TestEveryResponseCarriesTheSecurityHeaders(t *testing.T) {
	sessions := &stubSessions{touchFound: true}
	assets := Assets{
		Files:      fstest.MapFS{"_astro/app.css": &fstest.MapFile{Data: []byte("body{}")}},
		Stylesheet: "_astro/app.css",
	}
	panel := buildPanel(t, sessions, assets)

	// The expected policy and cache directives are SPELLED OUT here, not read from the
	// package's constants: a test that asserts a constant against itself would pass with a
	// typo in the header the operator's browser actually receives.
	const wantCSP = "default-src 'self'; img-src 'self' data:; style-src 'self'; " +
		"script-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

	cases := []struct {
		name  string
		path  string
		cache string
	}{
		{name: "acceso", path: "/login", cache: "no-store"},
		{name: "documento sin sesión", path: "/", cache: "no-store"},
		// El editor de workflows es un documento como cualquier otro: sus cabeceras se aplican en
		// ServeHTTP, antes del mux, y también en el 303 que un visitante sin sesión recibe.
		{name: "workflows", path: "/workflows", cache: "no-store"},
		{name: "inexistente", path: "/no-existe", cache: "no-store"},
		{name: "logout", path: "/logout", cache: "no-store"},
		{name: "recurso", path: "/assets/_astro/app.css", cache: "public, max-age=31536000, immutable"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(panel, tc.path, "127.0.0.1:3002", nil)

			want := map[string]string{
				"X-Content-Type-Options":  "nosniff",
				"X-Frame-Options":         "DENY",
				"Referrer-Policy":         "no-referrer",
				"Content-Security-Policy": wantCSP,
				"Cache-Control":           tc.cache,
			}
			for header, value := range want {
				if got := rec.Header().Get(header); got != value {
					t.Fatalf("%s: cabecera %s = %q, se espera %q", tc.path, header, got, value)
				}
			}
		})
	}
}

// --- routes (C2) -----------------------------------------------------------

// TestLoginPageMintsTheCSRFCookie pins C6's first half: the cookie the form carries, its
// attributes, and the hidden field that repeats exactly that value.
func TestLoginPageMintsTheCSRFCookie(t *testing.T) {
	cases := []struct {
		name       string
		host       string
		wantSecure bool
	}{
		{name: "loopback no lleva Secure", host: "127.0.0.1:3002", wantSecure: false},
		{name: "localhost no lleva Secure", host: "localhost:3002", wantSecure: false},
		{name: "un origen remoto sí", host: "panel.ejemplo.com", wantSecure: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			panel := buildPanel(t, &stubSessions{}, Assets{})
			rec := get(panel, "/login", tc.host, nil)

			if rec.Code != http.StatusOK {
				t.Fatalf("GET /login = %d, se espera 200", rec.Code)
			}
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("GET /login emitió %d cookies, se espera sólo la CSRF", len(cookies))
			}
			cookie := cookies[0]
			if cookie.Name != csrfCookieName {
				t.Fatalf("cookie = %q, se espera %q", cookie.Name, csrfCookieName)
			}
			if !isCSRFToken(cookie.Value) {
				t.Fatalf("el valor de la cookie no es un token de 32 bytes: %q", cookie.Value)
			}
			if !cookie.HttpOnly || cookie.Path != "/" || cookie.SameSite != http.SameSiteStrictMode {
				t.Fatalf("atributos = HttpOnly:%v Path:%q SameSite:%v", cookie.HttpOnly, cookie.Path, cookie.SameSite)
			}
			if cookie.Secure != tc.wantSecure {
				t.Fatalf("Secure = %v, se espera %v para Host %q", cookie.Secure, tc.wantSecure, tc.host)
			}
			if cookie.MaxAge != int(domain.SessionAbsoluteTTL.Seconds()) {
				t.Fatalf("Max-Age = %d, se espera %d", cookie.MaxAge, int(domain.SessionAbsoluteTTL.Seconds()))
			}
			if !strings.Contains(rec.Body.String(), `name="csrf" value="`+cookie.Value+`"`) {
				t.Fatalf("el formulario no repite el token de la cookie")
			}
		})
	}
}

// TestLoginPageKeepsAnExistingCSRFToken pins the other half: a request that already carries
// a usable token gets no second cookie, and the field repeats the one it brought.
func TestLoginPageKeepsAnExistingCSRFToken(t *testing.T) {
	panel := buildPanel(t, &stubSessions{}, Assets{})
	existing := strings.Repeat("a", 43)

	rec := get(panel, "/login", "127.0.0.1:3002", map[string]string{csrfCookieName: existing})

	if got := rec.Result().Cookies(); len(got) != 0 {
		t.Fatalf("GET /login con token presentó %d cookies nuevas, se espera ninguna", len(got))
	}
	if !strings.Contains(rec.Body.String(), `value="`+existing+`"`) {
		t.Fatalf("el formulario no repitió el token presentado")
	}
}

// TestLoginPageReplacesAnUnusableCSRFToken pins the branch S-C1 left untested (R3-003 of that
// review): a token that is PRESENT but is not one this panel mints — truncated, forged, empty
// — is replaced, never reused. A reused token is a form whose field and cookie disagree, which
// is a 403 on the person's first submission.
func TestLoginPageReplacesAnUnusableCSRFToken(t *testing.T) {
	cases := []struct {
		name    string
		present string
	}{
		{name: "truncado", present: "abc"},
		{name: "vacío", present: ""},
		{name: "forjado con la longitud correcta", present: strings.Repeat("z", 43) + "resto"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			panel := buildPanel(t, &stubSessions{}, Assets{})

			rec := get(panel, "/login", "127.0.0.1:3002", map[string]string{csrfCookieName: tc.present})

			if rec.Code != http.StatusOK {
				t.Fatalf("GET /login = %d, se espera 200", rec.Code)
			}
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("GET /login emitió %d cookies, se espera exactamente el reemplazo", len(cookies))
			}
			cookie := cookies[0]
			if cookie.Name != csrfCookieName {
				t.Fatalf("cookie = %q, se espera %q", cookie.Name, csrfCookieName)
			}
			if cookie.Value == tc.present {
				t.Fatalf("el token presentado (%q) se reutilizó en vez de reemplazarse", tc.present)
			}
			if !isCSRFToken(cookie.Value) {
				t.Fatalf("el reemplazo no tiene la forma que el panel emite: %q", cookie.Value)
			}
			if !strings.Contains(rec.Body.String(), `name="csrf" value="`+cookie.Value+`"`) {
				t.Fatalf("el campo del formulario no coincide con la cookie reemplazada")
			}
		})
	}
}

// TestLoginPageRendersNoErrorAlert pins advisory R3-001: the first paint of the login is a
// clean form. An alert is a state, and a state that did not happen is false content.
func TestLoginPageRendersNoErrorAlert(t *testing.T) {
	panel := buildPanel(t, &stubSessions{}, Assets{})

	body := get(panel, "/login", "127.0.0.1:3002", nil).Body.String()

	for _, forbidden := range []string{"role=\"alert\"", "form-error", "incorrectos"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("el primer render del acceso contiene %q; no debe llevar alerta", forbidden)
		}
	}
	if !strings.Contains(body, `lang="es"`) {
		t.Fatalf("el documento no declara lang=\"es\"")
	}
}

// TestDocumentRoutes pins the 303s and the minimal session page of C2.
func TestDocumentRoutes(t *testing.T) {
	now := time.Now()
	sessions := &stubSessions{session: activeSession(now), found: true, touchFound: true}
	panel := buildPanel(t, sessions, Assets{})

	t.Run("raíz sin sesión va al acceso", func(t *testing.T) {
		rec := get(panel, "/", "127.0.0.1:3002", nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("GET / sin sesión = %d, se espera 303", rec.Code)
		}
		if location := rec.Header().Get("Location"); location != "/login" {
			t.Fatalf("Location = %q, se espera /login", location)
		}
	})

	t.Run("acceso con sesión va a la raíz", func(t *testing.T) {
		rec := get(panel, "/login", "127.0.0.1:3002", authenticated())
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("GET /login con sesión = %d, se espera 303", rec.Code)
		}
		if location := rec.Header().Get("Location"); location != "/" {
			t.Fatalf("Location = %q, se espera /", location)
		}
	})

	t.Run("raíz con sesión es el board", func(t *testing.T) {
		rec := get(panel, "/", "127.0.0.1:3002", authenticated())
		if rec.Code != http.StatusOK {
			t.Fatalf("GET / con sesión = %d, se espera 200", rec.Code)
		}
		// B1: `/` IS the board from F4 T4 on; the provisional session page it replaced is gone.
		if !strings.Contains(rec.Body.String(), "board-table") {
			t.Fatalf("el documento de / no es el board")
		}
		if strings.Contains(rec.Body.String(), "Tu sesión está activa") {
			t.Fatalf("el documento de / sigue siendo la página mínima de sesión")
		}
		if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Fatalf("Content-Type = %q", got)
		}
	})
}

// TestSessionReadUsesTheDigestAndTouchesOnce pins C5's arithmetic at the transport: the
// store receives the sha256 hex of the cookie (never the token) and the ONE canonical instant
// the whole request is judged and stamped with, and one document costs exactly one activity
// write.
//
// The instant is compared against the CLOCK, not against itself (advisory R3-004,
// review-98a3c461c83bcf31): asking `mustCanonical` whether its own answer is canonical proves
// the shape and says nothing about which mark was used. This package has no injectable clock
// (middleware.go reads time.Now once per request), so the honest check is the bracketing one:
// the instant must fall between a read taken before the request and one taken after it, and
// the activity write must carry the very same mark the session read was judged with.
func TestSessionReadUsesTheDigestAndTouchesOnce(t *testing.T) {
	sessions := &stubSessions{session: activeSession(time.Now()), found: true, touchFound: true}
	panel := buildPanel(t, sessions, Assets{})

	before := time.Now().UTC().Format(domain.InstantLayout)
	get(panel, "/", "127.0.0.1:3002", authenticated())
	after := time.Now().UTC().Format(domain.InstantLayout)

	wantDigest := sha256.Sum256([]byte("cookie-token"))
	want := hex.EncodeToString(wantDigest[:])
	if len(sessions.finds) != 1 {
		t.Fatalf("la lectura autenticada corrió %d veces, se espera 1", len(sessions.finds))
	}
	hash, instant, _ := strings.Cut(sessions.finds[0], "@")
	if hash != want {
		t.Fatalf("el store recibió %q, se espera el sha256 hex del token", hash)
	}
	if !domain.IsCanonicalInstant(instant) {
		t.Fatalf("el instante %q no está en la forma canónica %q", instant, domain.InstantLayout)
	}
	// Lexicographic order is chronological order: InstantLayout is fixed-width and padded.
	if instant < before || instant > after {
		t.Fatalf("el instante %q queda fuera del reloj del request [%s, %s]", instant, before, after)
	}
	if len(sessions.touches) != 1 {
		t.Fatalf("TouchSession corrió %d veces en un documento, se espera 1", len(sessions.touches))
	}
	// One clock read for the request (middleware.go): the mark that JUDGED the session and the
	// one that STAMPED its activity cannot be two different instants.
	_, touched, _ := strings.Cut(sessions.touches[0], "@")
	if touched != instant {
		t.Fatalf("la actividad se selló con %q y la sesión se juzgó con %q; debe ser una sola marca", touched, instant)
	}
}

// TestAssetsRequireNoSessionAndCostNoActivity pins C2/C5: the design layer of the login must
// reach a browser that has not authenticated, and loading it is not a person being active.
func TestAssetsRequireNoSessionAndCostNoActivity(t *testing.T) {
	sessions := &stubSessions{}
	assets := Assets{
		Files:      fstest.MapFS{"_astro/app.css": &fstest.MapFile{Data: []byte("body{}")}},
		Stylesheet: "_astro/app.css",
	}
	panel := buildPanel(t, sessions, assets)

	rec := get(panel, "/assets/_astro/app.css", "127.0.0.1:3002", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET del recurso sin sesión = %d, se espera 200", rec.Code)
	}
	if body := rec.Body.String(); body != "body{}" {
		t.Fatalf("cuerpo del recurso = %q", body)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/css") {
		t.Fatalf("Content-Type = %q, se espera text/css", got)
	}
	if len(sessions.finds) != 0 || len(sessions.touches) != 0 {
		t.Fatalf("un recurso tocó la sesión: %d lecturas, %d escrituras", len(sessions.finds), len(sessions.touches))
	}

	t.Run("un recurso ausente no se cachea un año", func(t *testing.T) {
		missing := get(panel, "/assets/_astro/no-existe.css", "127.0.0.1:3002", nil)
		if missing.Code != http.StatusNotFound {
			t.Fatalf("recurso ausente = %d, se espera 404", missing.Code)
		}
		if got := missing.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control de un 404 = %q, se espera no-store", got)
		}
	})

	t.Run("el árbol no se lista", func(t *testing.T) {
		if listing := get(panel, "/assets/_astro/", "127.0.0.1:3002", nil); listing.Code != http.StatusNotFound {
			t.Fatalf("listado de directorio = %d, se espera 404", listing.Code)
		}
	})
}

// TestStylesheetIsLinkedWhenTheBuildExists pins the two asset-set sizes the panel renders
// differently, without depending on whether web/dist was built here.
func TestStylesheetIsLinkedWhenTheBuildExists(t *testing.T) {
	t.Run("sin build el documento no lleva link", func(t *testing.T) {
		panel := buildPanel(t, &stubSessions{}, Assets{Files: fstest.MapFS{}})
		body := get(panel, "/login", "127.0.0.1:3002", nil).Body.String()
		if strings.Contains(body, "<link") {
			t.Fatalf("sin build el acceso no debe linkear una hoja inexistente")
		}
	})

	t.Run("con build linkea la hoja resuelta", func(t *testing.T) {
		assets := Assets{
			Files:      fstest.MapFS{"_astro/app.css": &fstest.MapFile{Data: []byte("body{}")}},
			Stylesheet: "_astro/app.css",
		}
		panel := buildPanel(t, &stubSessions{}, assets)
		body := get(panel, "/login", "127.0.0.1:3002", nil).Body.String()
		if !strings.Contains(body, `href="/assets/_astro/app.css"`) {
			t.Fatalf("el acceso no linkea la hoja resuelta")
		}
	})
}

// TestHeadAnswersLikeGetWithNoBody pins advisory R3-001: a HEAD of a document used to be the
// Spanish 405. It now answers exactly like the GET of the same URL — same status, same
// headers, cookies included — with the body discarded, and no handler was duplicated to do it.
func TestHeadAnswersLikeGetWithNoBody(t *testing.T) {
	now := time.Now()

	cases := []struct {
		name     string
		path     string
		cookies  map[string]string
		sessions *stubSessions
	}{
		{name: "acceso", path: "/login", sessions: &stubSessions{}},
		{name: "raíz sin sesión", path: "/", sessions: &stubSessions{}},
		{
			name:     "raíz con sesión",
			path:     "/",
			cookies:  authenticated(),
			sessions: &stubSessions{session: activeSession(now), found: true, touchFound: true},
		},
		{name: "inexistente", path: "/no-existe", sessions: &stubSessions{}},
		{name: "logout", path: "/logout", sessions: &stubSessions{}},
	}

	wantHeaders := []string{
		"Content-Type",
		"Cache-Control",
		"Location",
		"Allow",
		"X-Content-Type-Options",
		"X-Frame-Options",
		"Referrer-Policy",
		"Content-Security-Policy",
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			panel := buildPanel(t, tc.sessions, Assets{})

			want := get(panel, tc.path, "127.0.0.1:3002", tc.cookies)
			got := issue(panel, http.MethodHead, tc.path, "127.0.0.1:3002", tc.cookies)

			if got.Code != want.Code {
				t.Fatalf("HEAD %s = %d, el GET responde %d", tc.path, got.Code, want.Code)
			}
			// /logout es POST-only y su GET ES un 405 (C2): ahí el HEAD hereda el 405 del
			// GET, que es justamente la respuesta correcta. Lo que R3-001 prohibía era que un
			// HEAD de un DOCUMENTO cayera en el 405 del método equivocado.
			if got.Code == http.StatusMethodNotAllowed && want.Code != http.StatusMethodNotAllowed {
				t.Fatalf("HEAD %s cayó en el 405 que R3-001 reporta", tc.path)
			}
			if body := got.Body.String(); body != "" {
				t.Fatalf("HEAD %s devolvió %d bytes de cuerpo, se espera ninguno", tc.path, len(body))
			}
			for _, header := range wantHeaders {
				if got.Header().Get(header) != want.Header().Get(header) {
					t.Fatalf("HEAD %s: cabecera %s = %q, el GET responde %q",
						tc.path, header, got.Header().Get(header), want.Header().Get(header))
				}
			}
			if len(got.Result().Cookies()) != len(want.Result().Cookies()) {
				t.Fatalf("HEAD %s emitió %d cookies, el GET responde %d",
					tc.path, len(got.Result().Cookies()), len(want.Result().Cookies()))
			}
		})
	}
}

// TestRefusalsAreSpanishDocuments pins C2's "cualquier otra → 404 en español" plus the 405
// of /logout, which is POST-only by contract and whose verb lands in S-C2.
func TestRefusalsAreSpanishDocuments(t *testing.T) {
	panel := buildPanel(t, &stubSessions{}, Assets{})

	cases := []struct {
		name     string
		path     string
		allow    string
		wantCode int
		wantText string
	}{
		{name: "inaugural 404", path: "/cualquier-cosa", wantCode: http.StatusNotFound, wantText: msgNotFound},
		{name: "logout nunca es GET", path: "/logout", allow: http.MethodPost, wantCode: http.StatusMethodNotAllowed, wantText: msgMethodNotAllowed},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(panel, tc.path, "127.0.0.1:3002", nil)
			if rec.Code != tc.wantCode {
				t.Fatalf("%s = %d, se espera %d", tc.path, rec.Code, tc.wantCode)
			}
			if !strings.Contains(rec.Body.String(), tc.wantText) {
				t.Fatalf("el cuerpo no dice %q", tc.wantText)
			}
			if got := rec.Header().Get("Allow"); tc.allow != "" && got != tc.allow {
				t.Fatalf("Allow = %q, se espera %q", got, tc.allow)
			}
		})
	}
}

// TestSessionRefusalsFailClosed pins the three ways a presented session authenticates
// nothing: not found, idle, and a session that died between the read and the activity write.
// Every one of them is a 303 to the login and no activity write is invented. The fourth
// family — a store that cannot answer — is NOT a refusal and has its own test below
// (advisory R3-002).
func TestSessionRefusalsFailClosed(t *testing.T) {
	idle := activeSession(time.Now())
	idle.LastSeenAt = time.Now().UTC().Add(-domain.SessionInactivityTTL - time.Minute).Format(domain.InstantLayout)

	cases := []struct {
		name         string
		sessions     *stubSessions
		wantActivity int
	}{
		{name: "token desconocido", sessions: &stubSessions{}},
		{name: "sesión inactiva", sessions: &stubSessions{session: idle, found: true, touchFound: true}},
		// La sesión murió entre la lectura y la escritura: se INTENTÓ registrar actividad (una
		// escritura, la que el store respondió found=false) y el request no autenticó.
		{name: "murió entre la lectura y la escritura", sessions: &stubSessions{session: activeSession(time.Now()), found: true}, wantActivity: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			panel := buildPanel(t, tc.sessions, Assets{})
			rec := get(panel, "/", "127.0.0.1:3002", authenticated())
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Fatalf("GET / = %d → %q, se espera 303 /login", rec.Code, rec.Header().Get("Location"))
			}
			if len(tc.sessions.touches) != tc.wantActivity {
				t.Fatalf("escrituras de actividad = %d, se espera %d", len(tc.sessions.touches), tc.wantActivity)
			}
		})
	}
}

// TestStoreFailureIsNotALogout pins advisory R3-002: when the session store cannot answer,
// every document answers 500 with the panel's internal-error copy. A 303 to /login would
// tell a person whose session is intact that it expired and would hide a broken database
// behind the sentence of an ordinary sign-out.
func TestStoreFailureIsNotALogout(t *testing.T) {
	cases := []struct {
		name     string
		sessions *stubSessions
	}{
		{
			name:     "la lectura autenticada falla",
			sessions: &stubSessions{found: true, findErr: errors.New("base rota")},
		},
		{
			name:     "la escritura de actividad falla",
			sessions: &stubSessions{session: activeSession(time.Now()), found: true, touchErr: errors.New("disco lleno")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			panel := buildPanel(t, tc.sessions, Assets{})

			for _, path := range []string{"/", "/login"} {
				rec := get(panel, path, "127.0.0.1:3002", authenticated())
				if rec.Code != http.StatusInternalServerError {
					t.Fatalf("GET %s = %d, se espera 500 (un almacén roto no es un logout)", path, rec.Code)
				}
				if got := rec.Header().Get("Location"); got != "" {
					t.Fatalf("GET %s redirigió a %q; un almacén roto no es un logout", path, got)
				}
				if !strings.Contains(rec.Body.String(), msgInternal) {
					t.Fatalf("GET %s no dice %q", path, msgInternal)
				}
			}
		})
	}
}

// TestNewHandlerRefusesIncompleteWiring pins C8 item 7's fail-closed composition: the pieces
// S-C2 will call must be present now, and a nil is a startup error, never a panic later.
func TestNewHandlerRefusesIncompleteWiring(t *testing.T) {
	complete := Dependencies{
		Sessions: &stubSessions{},
		Login:    stubLogin{},
		Lockout:  stubLockout{},
		Board:    panelBoardFakes(),
		Workflow: panelWorkflowFakes(),
		Settings: panelSettingsFakes(),
		Clients:  panelClientsFakes(),
		Reports:  panelReportsFakes(),
		Loyalty:  panelLoyaltyFakes(),
	}

	cases := []struct {
		name   string
		mutate func(*Dependencies)
	}{
		{name: "sin almacén de sesiones", mutate: func(d *Dependencies) { d.Sessions = nil }},
		{name: "sin caso de uso de login", mutate: func(d *Dependencies) { d.Login = nil }},
		{name: "sin desbloqueo", mutate: func(d *Dependencies) { d.Lockout = nil }},
		{name: "hoja resuelta sin árbol", mutate: func(d *Dependencies) { d.Assets = Assets{Stylesheet: "_astro/app.css"} }},
		// No surface of this panel is optional: a screen left out is a startup error, never a route
		// that answers the Spanish 404 while the navigation still points at it.
		{name: "sin pantalla de clientes", mutate: func(d *Dependencies) { d.Clients = nil }},
		{name: "sin tablero operativo", mutate: func(d *Dependencies) { d.Reports = nil }},
		{name: "sin reporte de fidelización", mutate: func(d *Dependencies) { d.Loyalty = nil }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := complete
			tc.mutate(&deps)
			if _, err := NewHandler(deps); err == nil {
				t.Fatalf("NewHandler() = nil error, se espera el rechazo fail-closed")
			}
		})
	}
}
