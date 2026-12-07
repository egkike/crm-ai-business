package web

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
)

// This file is B5 (odd/tasks/internal-panel.md): the one-shot flash, its cookie, and the two
// documents that render it. It closes the `flash-caducidad` backlog row, so the assertions are
// about the CONTRACT and not about the implementation's convenience:
//
//   - the cookie carries B5's attributes, with Secure by L3's loopback rule and nothing else;
//   - the load that shows the sentence deletes it in the same response, and the next load of
//     the same browser sees nothing — modelled with a real cookie jar, not with an assumption;
//   - the text is the server's: a value the panel did not write renders nothing, never a 500,
//     and is never echoed back into the document;
//   - the expired-session 303 carries the flash, and the successful login redirect does not.

// The name and the window of the cookie are spelled out here instead of read from the
// package's constants: a test that asserts a constant against itself passes with a typo in the
// value B5 fixed.
const (
	wantFlashCookieName   = "crm_panel_flash"
	wantFlashCookieMaxAge = 60
)

// presentedFlash issues one document GET that carries the given flash cookie value.
func presentedFlash(panel http.Handler, value string) *httptest.ResponseRecorder {
	return get(panel, "/login", "127.0.0.1:3002", map[string]string{wantFlashCookieName: value})
}

// TestFlashCookieCarriesTheB5Attributes pins B5's attributes and L3's exception: HttpOnly,
// SameSite=Strict, Path=/, a 60 s window, and Secure everywhere except the loopback origin the
// panel is served from.
func TestFlashCookieCarriesTheB5Attributes(t *testing.T) {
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
			request := httptest.NewRequest(http.MethodPost, "/tickets/1/tomar", nil)
			request.Host = tc.host
			rec := httptest.NewRecorder()

			setFlash(rec, request, expiredFlash())

			cookie := responseCookie(t, rec, wantFlashCookieName)
			if cookie == nil {
				t.Fatalf("setFlash no emitió la cookie %q", wantFlashCookieName)
			}
			if cookie.Value != string(flashKindExpired) {
				t.Fatalf("el valor de la cookie es %q, se espera el tipo %q", cookie.Value, flashKindExpired)
			}
			if !cookie.HttpOnly {
				t.Fatalf("la cookie no es HttpOnly: un script podría escribir el texto del aviso")
			}
			if cookie.Path != "/" {
				t.Fatalf("Path = %q, se espera /", cookie.Path)
			}
			if cookie.SameSite != http.SameSiteStrictMode {
				t.Fatalf("SameSite = %v, se espera Strict", cookie.SameSite)
			}
			if cookie.MaxAge != wantFlashCookieMaxAge {
				t.Fatalf("Max-Age = %d, se espera %d", cookie.MaxAge, wantFlashCookieMaxAge)
			}
			if cookie.Secure != tc.wantSecure {
				t.Fatalf("Secure = %v, se espera %v para Host %q", cookie.Secure, tc.wantSecure, tc.host)
			}
		})
	}
}

// TestTheExpiredSessionRedirectCarriesTheFlashAndTheLoginShowsIt pins the emission point of
// C3/B5 — and, from rider R3-flash-first-visit-copy, its CONDITION: the 303 hands the notice over
// only when the request arrived with a session cookie that no longer resolves. A first visit is
// not an expiry, so the same redirect says nothing to a browser that never signed in.
func TestTheExpiredSessionRedirectCarriesTheFlashAndTheLoginShowsIt(t *testing.T) {
	panel := buildPanel(t, &stubSessions{}, Assets{})

	t.Run("una visita sin sesión no recibe el aviso", func(t *testing.T) {
		first := get(panel, "/", "127.0.0.1:3002", nil)
		if first.Code != http.StatusSeeOther || first.Header().Get("Location") != "/login" {
			t.Fatalf("GET / sin sesión = %d → %q, se espera 303 /login",
				first.Code, first.Header().Get("Location"))
		}
		if cookie := responseCookie(t, first, wantFlashCookieName); cookie != nil {
			t.Fatalf("una primera visita recibió el aviso de sesión vencida (%q): no hubo sesión que venciera",
				cookie.Value)
		}
	})

	// The same redirect, for a browser that DID present a session cookie: now the notice is the
	// truth about what happened.
	redirect := get(panel, "/", "127.0.0.1:3002", authenticated())
	if redirect.Code != http.StatusSeeOther || redirect.Header().Get("Location") != "/login" {
		t.Fatalf("GET / con una sesión que no resuelve = %d → %q, se espera 303 /login",
			redirect.Code, redirect.Header().Get("Location"))
	}
	cookie := responseCookie(t, redirect, wantFlashCookieName)
	if cookie == nil {
		t.Fatalf("el 303 a /login no lleva el aviso de sesión vencida: la fila flash-caducidad sigue abierta")
	}

	shown := presentedFlash(panel, cookie.Value)
	if shown.Code != http.StatusOK {
		t.Fatalf("GET /login con el aviso = %d, se espera 200", shown.Code)
	}
	body := shown.Body.String()
	if !strings.Contains(body, msgSessionExpired) {
		t.Fatalf("el formulario no muestra el aviso de sesión vencida; el cuerpo es %q", body)
	}
	if !strings.Contains(body, `role="alert"`) {
		t.Fatalf("el aviso no se anuncia con role=\"alert\"")
	}
	if count := strings.Count(body, msgSessionExpired); count != 1 {
		t.Fatalf("la sentencia aparece %d veces en el documento, se espera una", count)
	}
}

// TestTheFlashIsShownOnceAndTheNextLoadSeesNothing is B5's one-shot rule end to end, with a
// real cookie jar: the browser keeps what the panel sets, the load that shows the sentence
// deletes it, and the load after that renders nothing. Going through a jar is what proves the
// deletion is a real one — a header with a Path or a Secure that did not match the cookie's
// would leave the old value in place and this test would fail on the second body.
func TestTheFlashIsShownOnceAndTheNextLoadSeesNothing(t *testing.T) {
	server := httptest.NewServer(buildPanel(t, &stubSessions{}, Assets{}))
	defer server.Close()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New() = %v", err)
	}
	client := &http.Client{Jar: jar}

	// The browser presents a session cookie that no longer authenticates: that is the case B5's
	// notice describes (rider R3-flash-first-visit-copy keeps it off a first visit).
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("url.Parse(%q) = %v", server.URL, err)
	}
	jar.SetCookies(serverURL, []*http.Cookie{{Name: sessionCookieName, Value: "token-que-ya-no-resuelve", Path: "/"}})

	// The redirect is followed, exactly as a browser does: / → 303 /login → the form.
	first, err := client.Get(server.URL + "/")
	if err != nil {
		t.Fatalf("GET / = %v", err)
	}
	defer func() { _ = first.Body.Close() }()
	firstBody, err := io.ReadAll(first.Body)
	if err != nil {
		t.Fatalf("leer el primer documento = %v", err)
	}
	if !strings.Contains(string(firstBody), msgSessionExpired) {
		t.Fatalf("la primera carga no muestra el aviso de sesión vencida; el cuerpo es %q", firstBody)
	}

	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("url.Parse(%q) = %v", server.URL, err)
	}
	for _, cookie := range jar.Cookies(origin) {
		if cookie.Name == wantFlashCookieName {
			t.Fatalf("el navegador conserva la cookie %q después de que la carga la mostrara: no es de un solo uso",
				wantFlashCookieName)
		}
	}

	second, err := client.Get(server.URL + "/login")
	if err != nil {
		t.Fatalf("segundo GET /login = %v", err)
	}
	defer func() { _ = second.Body.Close() }()
	secondBody, err := io.ReadAll(second.Body)
	if err != nil {
		t.Fatalf("leer el segundo documento = %v", err)
	}
	if strings.Contains(string(secondBody), msgSessionExpired) {
		t.Fatalf("la segunda carga repite el aviso; el cuerpo es %q", secondBody)
	}
	if strings.Contains(string(secondBody), `role="alert"`) {
		t.Fatalf("la segunda carga inventa una alerta que nadie provocó; el cuerpo es %q", secondBody)
	}
}

// TestNoFlashCookieRendersNothingAndDeletesNothing pins the other side of the one-shot rule: a
// request that brings no flash gets no deletion header and no block on either document, and a
// 200 never invents the expired-session sentence.
func TestNoFlashCookieRendersNothingAndDeletesNothing(t *testing.T) {
	sessions := &stubSessions{session: activeSession(time.Now()), found: true, touchFound: true}
	panel := buildPanel(t, sessions, Assets{})

	cases := []struct {
		name    string
		path    string
		cookies map[string]string
	}{
		{name: "acceso limpio", path: "/login"},
		{name: "documento con sesión", path: "/", cookies: authenticated()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(panel, tc.path, "127.0.0.1:3002", tc.cookies)

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d, se espera 200", tc.path, rec.Code)
			}
			if cookie := responseCookie(t, rec, wantFlashCookieName); cookie != nil {
				t.Fatalf("GET %s emitió la cookie %q sin haberla presentado", tc.path, wantFlashCookieName)
			}
			body := rec.Body.String()
			if strings.Contains(body, `role="alert"`) {
				t.Fatalf("GET %s renderizó una alerta sin aviso pendiente; el cuerpo es %q", tc.path, body)
			}
			for _, sentence := range []string{msgSessionExpired, msgOperationDone} {
				if strings.Contains(body, sentence) {
					t.Fatalf("GET %s muestra %q sin que ningún estado la provocara", tc.path, sentence)
				}
			}
		})
	}
}

// TestAnUnknownFlashValueRendersNothingAndNeverFails covers B5's "malformed or unknown value is
// discarded silently". The list mixes a value that is not a kind, a kind outside the vocabulary,
// a kind with a payload a client would like the panel to render, and shapes that would break a
// naive parser. None of them may reach the document, none of them may answer a 500, and none of
// them may be reflected.
func TestAnUnknownFlashValueRendersNothingAndNeverFails(t *testing.T) {
	sessions := &stubSessions{}
	panel := buildPanel(t, sessions, Assets{})

	values := []struct {
		name  string
		value string
	}{
		{name: "no es un tipo", value: "garbage"},
		{name: "tipo de otro panel", value: "passed"},
		{name: "el tipo con otra caja", value: "EXPIRED"},
		{name: "el tipo con un espacio de más", value: "expired "},
		{name: "tipo válido con texto adjunto", value: "expired.sesion falsa"},
		{name: "forma de query string", value: "done=1"},
		{name: "atributo de cookie inyectado", value: "rejected; Path=/"},
		{name: "marcado inyectado", value: "<script>alert(1)</script>"},
		{name: "fin de línea inyectado", value: "expired\r\nSet-Cookie: otro=1"},
		{name: "valor desmedido", value: strings.Repeat("a", 4096)},
	}

	for _, tc := range values {
		t.Run(tc.name, func(t *testing.T) {
			rec := presentedFlash(panel, tc.value)

			if rec.Code != http.StatusOK {
				t.Fatalf("un valor desconocido respondió %d, se espera 200", rec.Code)
			}
			body := rec.Body.String()
			if strings.Contains(body, `role="alert"`) {
				t.Fatalf("un valor desconocido renderizó una alerta; el cuerpo es %q", body)
			}
			if tc.value != "" && strings.Contains(body, tc.value) {
				t.Fatalf("el valor presentado (%q) se reflejó en el documento", tc.value)
			}
			// Presented but unusable: it is deleted anyway, so the browser cannot keep a value
			// the panel will never show.
			deletion := responseCookie(t, rec, wantFlashCookieName)
			if deletion == nil {
				t.Fatalf("un valor desconocido no se borró: la cookie sigue en el navegador")
			}
			if deletion.MaxAge >= 0 {
				t.Fatalf("la cookie de borrado tiene Max-Age %d, se espera negativo", deletion.MaxAge)
			}
		})
	}
}

// TestEachKindOfTheFlashHasOneSentence pins B5's closed vocabulary: three kinds, one sentence
// each, all written by the server. The expired sentence is C3's, verbatim.
func TestEachKindOfTheFlashHasOneSentence(t *testing.T) {
	cases := []struct {
		name string
		got  flashMessage
		want string
	}{
		{name: "sesión vencida", got: expiredFlash(), want: "tu sesión venció. volvé a iniciar sesión."},
		{name: "sin tipo", got: flashMessage{}, want: ""},
		// El vocabulario cerrado tiene UN tipo desde R1-flash-kind-forgeable: la confirmación y
		// el rechazo de una acción los redacta un caso de uso y viajan como token, así que un
		// cookie con esos nombres no rinde sentencia alguna.
		{name: "el tipo que ya no existe", got: flashMessage{kind: "done"}, want: ""},
		{name: "el rechazo como tipo", got: flashMessage{kind: "rejected"}, want: ""},
		{name: "tipo ajeno al vocabulario", got: flashMessage{kind: "otro"}, want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.got.sentence(); got != tc.want {
				t.Fatalf("sentence() = %q, se espera %q", got, tc.want)
			}
		})
	}
}

// TestSetFlashRefusesATypeOutsideTheVocabulary pins the write side: a flash the panel could
// never render is not written at all, and the operator gets one line saying so.
func TestSetFlashRefusesATypeOutsideTheVocabulary(t *testing.T) {
	logs := captureLog(t)
	rec := httptest.NewRecorder()
	setFlash(rec, httptest.NewRequest(http.MethodGet, "/", nil), flashMessage{kind: "otro"})

	if cookie := responseCookie(t, rec, wantFlashCookieName); cookie != nil {
		t.Fatalf("setFlash escribió la cookie para un tipo que ninguna carga puede mostrar")
	}
	if !strings.Contains(logs.String(), "no se escribe la cookie") {
		t.Fatalf("el rechazo no dejó línea de log; el log es %q", logs.String())
	}
}

// TestTheBoardsAnswerTravelsAsAnOpaqueTokenAndIsShownOnce is B5 as amended by rider
// R1-flash-kind-forgeable: the sentence of a completed action is authored by the SERVER, parked
// under an opaque token, and rendered once by the load that redeems it. The cookie never carries
// the text, so nothing a person can type into their own cookie jar makes the board claim an
// operation that did not happen.
func TestTheBoardsAnswerTravelsAsAnOpaqueTokenAndIsShownOnce(t *testing.T) {
	board := panelBoardFakes()
	board.Take = &stubTake{}
	panel := buildBoardPanel(t, signedIn(t), board)

	const ticket = "11111111-1111-4111-8111-111111111111"
	redirect := post(panel, "/tickets/"+ticket+"/tomar", "127.0.0.1:3002", boardCookies(), boardForm(nil))
	if redirect.Code != http.StatusSeeOther {
		t.Fatalf("POST tomar = %d, se espera 303", redirect.Code)
	}

	cookie := responseCookie(t, redirect, wantFlashCookieName)
	if cookie == nil {
		t.Fatal("la acción no dejó aviso")
	}
	if cookie.Value == msgOperationDone || strings.Contains(cookie.Value, " ") {
		t.Fatalf("la cookie lleva el TEXTO del aviso (%q): el cliente nunca sostiene la frase", cookie.Value)
	}
	if cookie.MaxAge != wantFlashCookieMaxAge || !cookie.HttpOnly {
		t.Fatalf("atributos del aviso = Max-Age %d, HttpOnly %v", cookie.MaxAge, cookie.HttpOnly)
	}

	presented := map[string]string{sessionCookieName: "cookie-token", wantFlashCookieName: cookie.Value}
	shown := get(panel, "/", "127.0.0.1:3002", presented)

	body := shown.Body.String()
	if !strings.Contains(body, msgOperationDone) {
		t.Fatalf("el documento no muestra %q; el cuerpo es %q", msgOperationDone, body)
	}
	if count := strings.Count(body, msgOperationDone); count != 1 {
		t.Fatalf("la sentencia aparece %d veces en el documento, se espera una", count)
	}
	deletion := responseCookie(t, shown, wantFlashCookieName)
	if deletion == nil || deletion.MaxAge >= 0 {
		t.Fatal("la carga que muestra el aviso no borró la cookie")
	}

	// The token was redeemed: presenting it again renders nothing, which is the other half of
	// "un solo uso" even if a browser somehow kept the cookie.
	again := get(panel, "/", "127.0.0.1:3002", presented)
	if strings.Contains(again.Body.String(), msgOperationDone) {
		t.Fatal("el token rindió su sentencia dos veces")
	}
}

// TestTheSuccessfulLoginRedirectCarriesNoFlash pins the boundary B5 draws: the flash exists for
// the expired session and for the board's answers, so the redirect after a successful login
// adds nothing. A "bienvenida" nobody asked for is false content in the contract's terms.
func TestTheSuccessfulLoginRedirectCarriesNoFlash(t *testing.T) {
	login := &scriptedLogin{results: []usecase.LoginResult{{
		Status: usecase.LoginAuthenticated,
		Token:  testIssuedSessionToken,
	}}}
	panel := buildPanelWith(t, &stubSessions{}, login)

	rec := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "clave correcta"))

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("POST /login = %d → %q, se espera 303 /", rec.Code, rec.Header().Get("Location"))
	}
	if cookie := responseCookie(t, rec, wantFlashCookieName); cookie != nil {
		t.Fatalf("el login exitoso emitió un flash que B5 no pide: %q", cookie.Value)
	}
}
