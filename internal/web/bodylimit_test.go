package web

import (
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is T9 of odd/tasks/install-release.md (S3): the cap on a panel request's body, and the
// reason it exists here and not at the listener.
//
// The only previous bound was the listener's ReadTimeout — a TIME bound, not a size one — so a body
// that arrived fast enough was read whole however large it was. The remote-access recipes put the
// panel behind a proxy, and a proxy forwards in one request the body it accepted, so the panel has
// to bound itself. Every case below was RED before the cap existed (the oversized request reached
// the mux, and a chunked body was read whole), and the two sentences are spelled out instead of read
// from the package's variables, because a test that asserts a constant against itself passes with a
// typo in the copy a person reads.

// wantBodyTooLargeSentence is the Spanish refusal of a declared body over the cap, verbatim. It is
// spelled here on purpose: the panel's copy is what a person reads, and it must not drift silently.
const wantBodyTooLargeSentence = "el formulario es demasiado grande: el panel acepta hasta 1 MiB " +
	"por envío. volvé a enviarlo con menos texto."

// wantParseFailureSentence is the sentence of this package's parse-failure path (verifyCSRF: "a body
// that cannot be parsed carries no token we can trust. It is the same 403"), verbatim. Case 2 below
// rides that path on purpose: a truncated or chunked body is not a new answer, it is the panel's
// existing refusal of a form it could not read.
const wantParseFailureSentence = "la página venció. recargá e intentá de nuevo."

// repeatingBody is a body of a declared size produced on demand: the bytes never exist in memory at
// once, and Read counts what the panel actually consumed. That count is how a test proves the read
// was truncated at the cap instead of trusting a status code.
type repeatingBody struct {
	remaining int64
	read      int64
}

func (b *repeatingBody) Read(p []byte) (int, error) {
	if b.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	for index := range p {
		p[index] = 'a'
	}
	b.remaining -= int64(len(p))
	b.read += int64(len(p))
	return len(p), nil
}

// postBody issues one form POST with an explicit body, a declared length and — when chunked — a
// transfer encoding, so a case can reproduce the two shapes the cap has to survive.
func postBody(handler http.Handler, path string, body io.Reader, declared int64, chunked bool, cookies map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.ContentLength = declared
	if chunked {
		req.TransferEncoding = []string{"chunked"}
	}
	req.Host = "127.0.0.1:3002"
	for name, value := range cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// --- case 1: a declared Content-Length over the cap ------------------------

// TestPanelRefusesADeclaredBodyOverTheCap pins case 1 of the contract: a request whose
// Content-Length exceeds MaxPanelBodyBytes answers 413 with the panel's Spanish document, and the
// inner handler NEVER runs — proven with a recording mux, not assumed.
func TestPanelRefusesADeclaredBodyOverTheCap(t *testing.T) {
	t.Run("el mux no se ejecuta", func(t *testing.T) {
		panel := buildPanel(t, &stubSessions{}, Assets{})

		// The seam under test is ServeHTTP, so the inner handler is a PROBE: it records whether it
		// was entered. Asserting the status alone would leave "the mux ran and something else
		// answered 413" indistinguishable from the cap doing its job.
		entered := false
		probe := http.NewServeMux()
		probe.HandleFunc("/", func(http.ResponseWriter, *http.Request) { entered = true })
		panel.mux = probe

		body := strings.NewReader(strings.Repeat("a", MaxPanelBodyBytes+1))
		rec := postBody(panel, "/login", body, int64(body.Len()), false, nil)

		if entered {
			t.Fatal("el mux se ejecutó para un cuerpo declarado por encima del tope: el tope no se aplicó antes del handler")
		}
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("POST con Content-Length por encima del tope = %d, se espera 413", rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Fatalf("Content-Type del 413 = %q, se espera el documento del panel", got)
		}
		if rec.Header().Get("Content-Security-Policy") == "" || rec.Header().Get("Cache-Control") != documentsCacheControl {
			t.Fatalf("el 413 no lleva C7: CSP=%q Cache-Control=%q",
				rec.Header().Get("Content-Security-Policy"), rec.Header().Get("Cache-Control"))
		}

		page := rec.Body.String()
		for _, want := range []string{
			`<html lang="es">`,       // es un documento del panel, no la línea en inglés de net/http
			`class="document-title"`, // la plantilla de error de siempre
			html.EscapeString(wantBodyTooLargeSentence),
		} {
			if !strings.Contains(page, want) {
				t.Fatalf("el 413 no contiene %q; el cuerpo es\n%s", want, page)
			}
		}
	})

	t.Run("el caso de uso del login no se alcanza", func(t *testing.T) {
		// The same request through the REAL panel: the refusal happens before a use case, so the
		// scripted login sees no attempt at all.
		login := &scriptedLogin{results: []usecase.LoginResult{{Status: usecase.LoginAuthenticated, Token: testIssuedSessionToken}}}
		panel := buildPanelWith(t, &stubSessions{}, login)

		body := strings.NewReader(strings.Repeat("a", MaxPanelBodyBytes+1))
		rec := postBody(panel, "/login", body, int64(body.Len()), false, csrfCookies())

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("POST /login por encima del tope = %d, se espera 413", rec.Code)
		}
		if len(login.calls) != 0 {
			t.Fatalf("el login recibió %d intentos de un cuerpo que se rechazó por tamaño", len(login.calls))
		}
	})
}

// --- case 2: chunked, or a body that lies about its length -----------------

// TestPanelBoundsABodyThatArrivesChunkedOrLiesAboutItsLength pins case 2: a body of unknown length
// (chunked) or one whose Content-Length is smaller than what it sends is truncated at
// MaxPanelBodyBytes, so the panel's existing parse-failure path answers it — never a 500, never a
// silent success — and nothing reads past the cap.
func TestPanelBoundsABodyThatArrivesChunkedOrLiesAboutItsLength(t *testing.T) {
	cases := []struct {
		name     string
		declared int64
		chunked  bool
		size     int64
	}{
		// A chunked body reaches a handler with no length at all: net/http reports -1.
		{name: "un cuerpo chunked, sin largo declarado", declared: -1, chunked: true, size: MaxPanelBodyBytes * 3 / 2},
		// The lie: it declares twelve bytes and sends a megabyte and a half.
		{name: "un Content-Length que miente", declared: 12, size: MaxPanelBodyBytes * 3 / 2},
		// The boundary of the rule: the cap is exceeded by a body LARGER than it, so one that lands
		// exactly on it is not refused for its size — it is read to the last byte and answered by the
		// route's own parse, which is what pins an off-by-one out of the condition.
		{name: "un cuerpo justo en el tope no se rechaza por tamaño", declared: MaxPanelBodyBytes, size: MaxPanelBodyBytes},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workflow, _, config, save := scriptedWorkflow()
			config.result = workflowConsulta()
			panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

			body := &repeatingBody{remaining: tc.size}
			rec := postBody(panel, pathWorkflows, body, tc.declared, tc.chunked, boardCookies())

			// The normal parse-failure answer: the double-submit field cannot be read from a body
			// that stopped at the cap, so the request reaches no use case and the panel says so.
			if rec.Code != http.StatusForbidden {
				t.Fatalf("POST %s con el cuerpo truncado = %d, se espera el 403 del formulario ilegible; el cuerpo es\n%s",
					pathWorkflows, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), html.EscapeString(wantParseFailureSentence)) {
				t.Fatalf("el rechazo no dice %q; el cuerpo es\n%s", wantParseFailureSentence, rec.Body.String())
			}
			if len(save.inputs) != 0 || len(save.written) != 0 {
				t.Fatalf("un cuerpo truncado alcanzó el guardado del workflow: %v", save.inputs)
			}

			// The cap, measured: the read reached the limit (so the truncation was the cap and not
			// the fixture) and never went past it. MaxBytesReader reads at most one byte beyond the
			// limit to learn that it went over — that +1 is the whole allowance.
			if body.read < MaxPanelBodyBytes {
				t.Fatalf("se leyeron %d bytes de un cuerpo de %d: la petición no llegó al tope",
					body.read, tc.size)
			}
			if body.read > MaxPanelBodyBytes+1 {
				t.Fatalf("se leyeron %d bytes, el tope es %d: el cuerpo se leyó más allá del tope",
					body.read, MaxPanelBodyBytes)
			}
		})
	}
}

// --- case 3: the ordinary flows are untouched ------------------------------

// TestPanelLeavesTheOrdinaryFormFlowsUnderTheCap pins case 3: the two form flows the panel lives on
// keep answering exactly what they answer today, so the cap cannot buy its protection with the
// happy path.
func TestPanelLeavesTheOrdinaryFormFlowsUnderTheCap(t *testing.T) {
	t.Run("POST /login", func(t *testing.T) {
		login := &scriptedLogin{results: []usecase.LoginResult{{
			Status: usecase.LoginAuthenticated,
			Token:  testIssuedSessionToken,
		}}}
		panel := buildPanelWith(t, &stubSessions{}, login)

		rec := post(panel, "/login", "127.0.0.1:3002", csrfCookies(), loginForm("duenia@example.com", "clave correcta"))

		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
			t.Fatalf("POST /login = %d → %q, se espera 303 /", rec.Code, rec.Header().Get("Location"))
		}
		if len(login.calls) != 1 {
			t.Fatalf("el login corrió %d veces, se espera exactamente 1", len(login.calls))
		}
	})

	t.Run("POST /workflows", func(t *testing.T) {
		workflow, _, config, save := scriptedWorkflow()
		config.result = workflowConsulta()
		save.result = dto.WorkflowConfigResult{Config: domain.WorkflowConfig{TypeName: "consulta"}}
		panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

		rec := post(panel, pathWorkflows, "127.0.0.1:3002", boardCookies(), workflowSaveForm())

		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/workflows?tipo=consulta" {
			t.Fatalf("POST %s = %d → %q, se espera 303 /workflows?tipo=consulta",
				pathWorkflows, rec.Code, rec.Header().Get("Location"))
		}
		if len(save.inputs) != 1 || len(save.written) != 1 {
			t.Fatalf("el guardado corrió %d veces y escribió %d, se espera una de cada",
				len(save.inputs), len(save.written))
		}
	})
}
