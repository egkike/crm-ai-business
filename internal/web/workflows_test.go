package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the read side of the workflow editor (odd/tasks/internal-panel.md, T5 S2) as the
// TRANSPORT sees it: the route and its methods, the roles the page admits, the selector, the
// read-only tables and the two ways a read can fail (the use case's sentence, or the store).
//
// Everything here goes through httptest against DOUBLES. No SQLite is opened and no use case of
// the application layer runs: those decisions have their own suites. What the doubles model is
// exactly the part the transport is responsible for — which read it asks for, with which caller,
// and what it does with the answer.

// --- the doubles -----------------------------------------------------------

// stubWorkflowConfig is RF6's read of one configured pipeline: it records the type and the
// caller of every call and answers what the test scripted.
type stubWorkflowConfig struct {
	result dto.WorkflowConfigResult
	err    error

	types   []string
	callers []auth.Caller
}

func (s *stubWorkflowConfig) Execute(_ context.Context, caller auth.Caller, typeName string) (dto.WorkflowConfigResult, error) {
	s.types = append(s.types, typeName)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.WorkflowConfigResult{}, s.err
	}
	return s.result, nil
}

// stubTicketTypes is the discovery read the selector is built from.
type stubTicketTypes struct {
	result dto.TicketTypeListResult
	err    error

	calls   int
	callers []auth.Caller
}

func (s *stubTicketTypes) Execute(_ context.Context, caller auth.Caller) (dto.TicketTypeListResult, error) {
	s.calls++
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.TicketTypeListResult{}, s.err
	}
	return s.result, nil
}

// --- fixtures --------------------------------------------------------------

// panelWorkflowFakes is the zero-value editor wiring every panel fixture starts from: two reads
// that answer nothing, so a suite that does not script them gets an empty selector instead of a
// panic. It exists beside the slot it fills so the panel's other fixtures stay readable.
func panelWorkflowFakes() *WorkflowDependencies {
	return &WorkflowDependencies{
		Config: &stubWorkflowConfig{},
		Types:  &stubTicketTypes{},
	}
}

// scriptedWorkflow is the editor's wiring with both reads scripted: the discovery read answers
// the fixture types, and the config read answers what the test gives it.
func scriptedWorkflow() (*WorkflowDependencies, *stubTicketTypes, *stubWorkflowConfig) {
	types := &stubTicketTypes{result: ticketTypesFixture()}
	config := &stubWorkflowConfig{}
	return &WorkflowDependencies{Config: config, Types: types}, types, config
}

// ticketTypesFixture is what ListTicketTypes answers for this business: two configured types
// with different pipeline sizes.
func ticketTypesFixture() dto.TicketTypeListResult {
	return dto.TicketTypeListResult{Types: []dto.TicketTypeSummary{
		{Name: "consulta", DefaultAreaName: "Ventas", InitialState: "nuevo", StateCount: 2},
		{Name: "reclamo", InitialState: "abierto", StateCount: 3},
	}}
}

// workflowConsulta is the configured pipeline of the fixture type: two states (one with a
// deadline and an on-enter alert, one without either) and two transitions with different
// minimum roles, the second round-robin.
func workflowConsulta() dto.WorkflowConfigResult {
	hours := 48
	return dto.WorkflowConfigResult{
		Config: domain.WorkflowConfig{
			TypeName:      "consulta",
			DefaultAreaID: "area-ventas",
			InitialState:  "nuevo",
			States: []domain.StateConfig{
				{Name: "nuevo", DeadlineHours: &hours, OnEnterAlert: true},
				{Name: "atendido"},
			},
			Transitions: []domain.TransitionConfig{
				{From: "nuevo", To: "atendido", MinRole: domain.TransitionRoleStaff},
				{From: "atendido", To: "nuevo", MinRole: domain.TransitionRoleAdmin, RoundRobin: true},
			},
		},
		DefaultAreaName: "Ventas",
	}
}

// buildWorkflowPanelFor wires a panel over an explicit session store, the editor's wiring and the
// ROLE the identity read answers. The role travels through the panel's real chain
// (session → Accounts.AccountEligibility → auth.Caller), which is the one RF13 protects.
func buildWorkflowPanelFor(t *testing.T, sessions *stubSessions, workflow *WorkflowDependencies, role auth.Role) *Handler {
	t.Helper()
	board := panelBoardFakes()
	board.Accounts = &stubStanding{standing: dto.AccountEligibility{
		Exists:  true,
		Enabled: true,
		Role:    string(role),
	}}
	return buildBoardPanelWith(t, Dependencies{
		Sessions: sessions,
		Login:    stubLogin{},
		Lockout:  stubLockout{},
		Assets:   Assets{},
		Board:    board,
		Workflow: workflow,
	})
}

// buildWorkflowPanel is the same wiring for the signed-in browser of the rest of the suite.
func buildWorkflowPanel(t *testing.T, workflow *WorkflowDependencies, role auth.Role) *Handler {
	t.Helper()
	return buildWorkflowPanelFor(t, signedIn(t), workflow, role)
}

// --- the selector ----------------------------------------------------------

// TestWorkflowsSelectorListsTheTypesAndAsksWhichOne pins the first paint of the document: with no
// `tipo`, the page offers the configured types (name and pipeline size), asks which one to open
// and reads NO configuration — the selector is not a read of every config.
func TestWorkflowsSelectorListsTheTypesAndAsksWhichOne(t *testing.T) {
	workflow, types, config := scriptedWorkflow()
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	rec := get(panel, pathWorkflows, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, se espera 200", pathWorkflows, rec.Code)
	}
	if got, want := rec.Header().Get("Content-Type"), "text/html; charset=utf-8"; got != want {
		t.Fatalf("Content-Type = %q, se espera %q", got, want)
	}
	if types.calls != 1 {
		t.Fatalf("ListTicketTypes se llamó %d veces, se espera exactamente 1", types.calls)
	}
	if len(config.types) != 0 {
		t.Fatalf("sin tipo elegido se leyó la configuración de %v", config.types)
	}

	// The token S3's form will repeat is minted on this load (C6), even though this slice
	// renders no form of its own: the cookie must already exist when the editor arrives.
	if cookie := responseCookie(t, rec, csrfCookieName); cookie == nil || !isCSRFToken(cookie.Value) {
		t.Fatalf("la carga del editor no emitió el token CSRF: %+v", cookie)
	}

	body := rec.Body.String()
	for _, want := range []string{
		`method="get" action="/workflows"`, // el selector es GET: elegir no cambia nada
		`name="tipo"`,
		"consulta · 2 estados", // el tipo con el tamaño de su pipeline
		"reclamo · 3 estados",
		"Área por defecto",
		"Ventas",
		"sin área fija", // el tipo que no declara área por defecto
		"Elegí el tipo cuya configuración querés ver",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el selector no contiene %q; el cuerpo es\n%s", want, body)
		}
	}
}

// --- the configuration -----------------------------------------------------

// TestWorkflowsRendersTheReadOnlyConfiguration pins the document S2 exists for: one type's
// pipeline as tables — initial state, default area, states with their deadline and their
// declarative alerts, transitions with their minimum role and round-robin — with NO editable
// control and NO save path (S3 adds both).
func TestWorkflowsRendersTheReadOnlyConfiguration(t *testing.T) {
	workflow, types, config := scriptedWorkflow()
	config.result = workflowConsulta()
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	rec := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s?tipo=consulta = %d, se espera 200", pathWorkflows, rec.Code)
	}
	if types.calls != 1 {
		t.Fatalf("ListTicketTypes se llamó %d veces, se espera 1: el selector se ofrece siempre", types.calls)
	}
	if len(config.types) != 1 || config.types[0] != "consulta" {
		t.Fatalf("GetWorkflowConfig se llamó con %v, se espera [consulta]", config.types)
	}
	if got := config.callers[0]; got.ID == "" || got.Role != auth.RoleOwner {
		t.Fatalf("la lectura viajó con el caller %+v, se espera la cuenta del Owner de la sesión", got)
	}

	body := rec.Body.String()
	for _, want := range []string{
		"Tipo «consulta»",
		"nuevo",             // estado inicial
		"Ventas",            // nombre del área por defecto, no su UUID
		"48 h",              // el deadline declarado
		"sin deadline",      // el estado que no declara ninguno
		"avisa al entrar",   // la regla on-enter del primer estado
		"no avisa al salir", // la regla on-exit que no declara
		"atendido",          // el destino de la transición
		"staff",             // el rol mínimo de la primera transición
		"admin",             // el rol mínimo de la segunda
		"round-robin",       // la auto-asignación de la segunda
		"manual",            // la que no la declara
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("la configuración no contiene %q; el cuerpo es\n%s", want, body)
		}
	}

	// S2 is read-only (S3 adds the form): no POST anywhere, and the Owner gets no read-only note
	// because the note describes a role that cannot edit at all.
	if strings.Contains(body, `method="post"`) {
		t.Fatalf("el documento de S2 ofrece un formulario que guarda: %s", body)
	}
	if strings.Contains(body, "Solo el Owner edita") {
		t.Fatalf("el Owner recibió el aviso del rol que no edita: %s", body)
	}
}

// TestWorkflowsRendersForTheAdminWithTheReadOnlyNote pins the second admitted role: an admin
// reads the configuration and the page says so in words, instead of offering the edit the use
// case would refuse (RF6: the Owner alone defines the workflow).
func TestWorkflowsRendersForTheAdminWithTheReadOnlyNote(t *testing.T) {
	workflow, _, config := scriptedWorkflow()
	config.result = workflowConsulta()
	panel := buildWorkflowPanel(t, workflow, auth.RoleAdmin)

	rec := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s?tipo=consulta como admin = %d, se espera 200", pathWorkflows, rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Solo el Owner edita") {
		t.Fatalf("el admin no recibió el aviso de solo lectura; el cuerpo es\n%s", body)
	}
	if !strings.Contains(body, "Tipo «consulta»") {
		t.Fatalf("el admin no ve la configuración que puede leer: %s", body)
	}
}

// --- the roles -------------------------------------------------------------

// TestWorkflowsRefusesRolesThatMayNotSeeTheConfiguration pins the gate: staff operates the
// pipeline without configuring it, and an account whose role is not the business team's is not a
// panel caller at all. Both answer the LOGIN — the same answer as an account that may no longer
// act — and neither reaches a single use case.
func TestWorkflowsRefusesRolesThatMayNotSeeTheConfiguration(t *testing.T) {
	cases := []struct {
		name string
		role auth.Role
	}{
		{name: "un staff", role: auth.RoleStaff},
		{name: "un cliente", role: auth.RoleClient},
		{name: "un rol desconocido", role: auth.Role("fantasma")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workflow, types, config := scriptedWorkflow()
			panel := buildWorkflowPanel(t, workflow, tc.role)

			rec := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Fatalf("GET %s = %d → %q, se espera 303 /login", pathWorkflows, rec.Code, rec.Header().Get("Location"))
			}
			if types.calls != 0 || len(config.types) != 0 {
				t.Fatalf("la página leyó casos de uso para un rol que no puede verla: tipos=%d config=%v",
					types.calls, config.types)
			}
		})
	}

	t.Run("sin sesión", func(t *testing.T) {
		workflow, types, config := scriptedWorkflow()
		panel := buildWorkflowPanelFor(t, &stubSessions{}, workflow, auth.RoleOwner)

		rec := get(panel, pathWorkflows, "127.0.0.1:3002", nil)

		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Fatalf("GET %s sin sesión = %d → %q, se espera 303 /login", pathWorkflows, rec.Code, rec.Header().Get("Location"))
		}
		if types.calls != 0 || len(config.types) != 0 {
			t.Fatal("el documento leyó casos de uso sin una sesión que lo autenticara")
		}
	})
}

// --- the two failures ------------------------------------------------------

// TestWorkflowsSemanticRejectionIsTheUseCaseOwnSentence pins B5's rule on this document: a read
// the use case refused — a blank type, a type nobody configured — is a 200 whose notice is the
// sentence the use case wrote, never a 500 and never a copy of it authored here.
func TestWorkflowsSemanticRejectionIsTheUseCaseOwnSentence(t *testing.T) {
	cases := []struct {
		name     string
		query    string
		sentence string
	}{
		{
			name:     "un tipo en blanco",
			query:    "?tipo=%20%20",
			sentence: "indicá el tipo de ticket cuya configuración querés ver.",
		},
		{
			name:     "un tipo que no existe",
			query:    "?tipo=fantasma",
			sentence: "no existe el tipo de ticket 'fantasma'.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workflow, _, config := scriptedWorkflow()
			config.err = rejection(tc.sentence)
			panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

			rec := get(panel, pathWorkflows+tc.query, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s%s = %d, se espera 200 con el aviso", pathWorkflows, tc.query, rec.Code)
			}
			body := rec.Body.String()
			// The sentence crosses INTACT: the only transformation between the use case and the
			// browser is html/template's contextual escaping (the quotes of a type name become
			// entities), which is why the pin is the escaped form. Anything else — a truncated
			// sentence, a generic message the transport invented — fails this.
			if !strings.Contains(body, html.EscapeString(tc.sentence)) {
				t.Fatalf("el aviso no es la sentencia del caso de uso %q; el cuerpo es\n%s", tc.sentence, body)
			}
			if strings.Contains(body, msgInternal) {
				t.Fatalf("una sentencia de negocio se renderizó como error interno: %s", body)
			}
			// The notice replaces the tables: there is no configuration to show.
			if strings.Contains(body, "Tipo «") {
				t.Fatalf("la página pintó tablas de una configuración que no se pudo leer: %s", body)
			}
		})
	}
}

// TestWorkflowsStoreFailureIs500 pins the other branch: a store that cannot answer is the panel's
// generic 500, never a page that claims the business has no types and no configuration.
func TestWorkflowsStoreFailureIs500(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*stubTicketTypes, *stubWorkflowConfig)
	}{
		{
			name: "falla el listado de tipos",
			mutate: func(types *stubTicketTypes, _ *stubWorkflowConfig) {
				types.err = errors.New("base rota")
			},
		},
		{
			name: "falla la lectura de la configuración",
			mutate: func(_ *stubTicketTypes, config *stubWorkflowConfig) {
				config.err = errors.New("base rota")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workflow, types, config := scriptedWorkflow()
			tc.mutate(types, config)
			panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

			rec := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("GET %s = %d, se espera 500", pathWorkflows, rec.Code)
			}
			if !strings.Contains(rec.Body.String(), msgInternal) {
				t.Fatalf("el 500 no dice %q", msgInternal)
			}
		})
	}
}

// --- the method and the wiring ---------------------------------------------

// TestWorkflowsRefusesOtherMethods pins that the method is checked INSIDE the handler: a POST to
// the read side is a Spanish 405 that declares GET, never the mux's bare English line and never
// a route that silently accepts a write S2 does not have.
func TestWorkflowsRefusesOtherMethods(t *testing.T) {
	workflow, types, _ := scriptedWorkflow()
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			rec := issue(panel, method, pathWorkflows, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s = %d, se espera 405", method, pathWorkflows, rec.Code)
			}
			if got := rec.Header().Get("Allow"); got != http.MethodGet {
				t.Fatalf("Allow = %q, se espera GET", got)
			}
			if !strings.Contains(rec.Body.String(), msgMethodNotAllowed) {
				t.Fatalf("el 405 no es el documento en español: %s", rec.Body.String())
			}
		})
	}

	if types.calls != 0 {
		t.Fatalf("un método que la ruta no acepta alcanzó el listado: %d llamadas", types.calls)
	}
}

// TestNewHandlerRefusesAnIncompleteWorkflowSurface pins the fail-closed composition of the
// editor's read side: a page missing either of its two reads refuses to be built, one message
// per missing port.
func TestNewHandlerRefusesAnIncompleteWorkflowSurface(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*WorkflowDependencies)
	}{
		{name: "sin lectura de la configuración", mutate: func(d *WorkflowDependencies) { d.Config = nil }},
		{name: "sin listado de tipos", mutate: func(d *WorkflowDependencies) { d.Types = nil }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workflow := panelWorkflowFakes()
			tc.mutate(workflow)

			_, err := NewHandler(Dependencies{
				Sessions: &stubSessions{},
				Login:    stubLogin{},
				Lockout:  stubLockout{},
				Assets:   Assets{},
				Board:    panelBoardFakes(),
				Workflow: workflow,
			})
			if err == nil {
				t.Fatal("NewHandler() = nil error, se espera el rechazo fail-closed")
			}
		})
	}

	t.Run("sin editor de workflows", func(t *testing.T) {
		_, err := NewHandler(Dependencies{
			Sessions: &stubSessions{},
			Login:    stubLogin{},
			Lockout:  stubLockout{},
			Assets:   Assets{},
			Board:    panelBoardFakes(),
		})
		if err == nil {
			t.Fatal("NewHandler() = nil error, se espera el rechazo de un panel sin editor de workflows")
		}
	})
}
