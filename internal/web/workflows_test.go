package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the workflow editor (odd/tasks/internal-panel.md, T5 S2 + S3a) as the TRANSPORT
// sees it: the route and its methods, the roles the document admits, the selector, the read-only
// tables, the editable form and the save, and the ways a read or a write can fail (the use case's
// sentence, the form that cannot be read, or the store).
//
// Everything here goes through httptest against DOUBLES. No SQLite is opened and no use case of
// the application layer runs: those decisions have their own suites. What the doubles model is
// exactly the part the transport is responsible for — which use case it calls, with which caller
// and which carrier, and what it does with the answer.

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

// stubWorkflowSave is RF6's save as the transport calls it.
//
// guard models the use case's OWN authorization (requireWorkflowOwner): the save use case refuses
// before it touches anything, so a test can prove that a refusal leaves nothing written without
// re-implementing the Owner rule in the transport. written is the "it actually stored" column:
// only a call that passed the guard appends to it.
type stubWorkflowSave struct {
	result dto.WorkflowConfigResult
	err    error
	guard  func(auth.Caller) error

	callers []auth.Caller
	inputs  []dto.WorkflowConfigInput
	written []dto.WorkflowConfigInput
}

func (s *stubWorkflowSave) Execute(_ context.Context, caller auth.Caller, input dto.WorkflowConfigInput) (dto.WorkflowConfigResult, error) {
	s.callers = append(s.callers, caller)
	s.inputs = append(s.inputs, input)
	if s.guard != nil {
		if err := s.guard(caller); err != nil {
			return dto.WorkflowConfigResult{}, err
		}
	}
	if s.err != nil {
		return dto.WorkflowConfigResult{}, s.err
	}
	s.written = append(s.written, input)
	return s.result, nil
}

// --- fixtures --------------------------------------------------------------

// panelWorkflowFakes is the zero-value editor wiring every panel fixture starts from: two reads
// that answer nothing and a save that stores nothing, so a suite that does not script them gets
// an empty document instead of a panic. It exists beside the slots it fills so the panel's other
// fixtures stay readable.
func panelWorkflowFakes() *WorkflowDependencies {
	return &WorkflowDependencies{
		Config: &stubWorkflowConfig{},
		Types:  &stubTicketTypes{},
		Save:   &stubWorkflowSave{},
	}
}

// scriptedWorkflow is the editor's wiring with every use case scripted: the discovery read
// answers the fixture types, and the other two answer what the test gives them.
func scriptedWorkflow() (*WorkflowDependencies, *stubTicketTypes, *stubWorkflowConfig, *stubWorkflowSave) {
	types := &stubTicketTypes{result: ticketTypesFixture()}
	config := &stubWorkflowConfig{}
	save := &stubWorkflowSave{}
	return &WorkflowDependencies{Config: config, Types: types, Save: save}, types, config, save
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

// buildWorkflowPanelWithStanding wires a panel over an explicit session store, the editor's
// wiring and the ANSWER of the identity read — the whole dto.AccountEligibility, so a test can
// also prove the two branches an ineligible account takes (it no longer exists, it is disabled).
// The role travels through the panel's real chain (session → Accounts.AccountEligibility →
// auth.Caller), which is the one RF13 protects.
func buildWorkflowPanelWithStanding(t *testing.T, sessions *stubSessions, workflow *WorkflowDependencies, standing dto.AccountEligibility) *Handler {
	t.Helper()
	board := panelBoardFakes()
	board.Accounts = &stubStanding{standing: standing}
	return buildBoardPanelWith(t, Dependencies{
		Sessions: sessions,
		Login:    stubLogin{},
		Lockout:  stubLockout{},
		Assets:   Assets{},
		Board:    board,
		Workflow: workflow,
	})
}

// buildWorkflowPanelFor wires a panel over an explicit session store, the editor's wiring and the
// ROLE the identity read answers.
func buildWorkflowPanelFor(t *testing.T, sessions *stubSessions, workflow *WorkflowDependencies, role auth.Role) *Handler {
	t.Helper()
	return buildWorkflowPanelWithStanding(t, sessions, workflow, dto.AccountEligibility{
		Exists:  true,
		Enabled: true,
		Role:    string(role),
	})
}

// buildWorkflowPanel is the same wiring for the signed-in browser of the rest of the suite.
func buildWorkflowPanel(t *testing.T, workflow *WorkflowDependencies, role auth.Role) *Handler {
	t.Helper()
	return buildWorkflowPanelFor(t, signedIn(t), workflow, role)
}

// workflowSaveForm is the editor's form as a browser submits it: the scalar fields, one entry per
// row of each table and — deliberately — the trailing blank row of each that the document always
// renders. The checkboxes carry the row INDEX of the row they mark, because an unchecked box is
// not submitted at all.
func workflowSaveForm() url.Values {
	form := url.Values{}
	form.Set(formFieldCSRF, testCSRFToken)
	form.Set(queryWorkflowType, "consulta")
	form.Set(formWorkflowArea, "Ventas")
	form.Set(formWorkflowInitial, "nuevo")

	form[formStateName] = []string{"nuevo", "atendido", ""}
	form[formStateDeadline] = []string{"48", "", ""}
	form[formStateOnEnter] = []string{"0"}
	form[formStateOnExit] = []string{}

	form[formTransitionFrom] = []string{"nuevo", "atendido", ""}
	form[formTransitionTo] = []string{"atendido", "nuevo", ""}
	form[formTransitionRole] = []string{"staff", "admin", ""}
	form[formTransitionRoundRobin] = []string{"1"}

	return form
}

// workflowSaveInput is the carrier workflowSaveForm must produce, field for field: the area NAME
// the form speaks (never the uuid the result carries), a nil deadline for the empty cell, and
// both declarative rules.
func workflowSaveInput() dto.WorkflowConfigInput {
	hours := 48
	return dto.WorkflowConfigInput{
		TypeName:        "consulta",
		DefaultAreaName: "Ventas",
		InitialState:    "nuevo",
		States: []dto.WorkflowStateInput{
			{Name: "nuevo", DeadlineHours: &hours, OnEnterAlert: true},
			{Name: "atendido"},
		},
		Transitions: []dto.WorkflowTransitionInput{
			{From: "nuevo", To: "atendido", MinRole: "staff"},
			{From: "atendido", To: "nuevo", MinRole: "admin", RoundRobin: true},
		},
	}
}

// --- the selector ----------------------------------------------------------

// TestWorkflowsSelectorListsTheTypesAndAsksWhichOne pins the first paint of the document: with no
// `tipo`, the page offers the configured types (name and pipeline size), asks which one to open
// and reads NO configuration — the selector is not a read of every config.
func TestWorkflowsSelectorListsTheTypesAndAsksWhichOne(t *testing.T) {
	workflow, types, config, _ := scriptedWorkflow()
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

	// The token every form of the panel repeats is minted on this load (C6): the editor's save
	// form needs the cookie to exist before the browser can submit it.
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

// TestWorkflowsRendersTheReadOnlyConfigurationForTheAdmin pins the ADMITTED reader: an admin reads
// one type's pipeline as tables — initial state, default area, states with their deadline and
// their declarative alerts, transitions with their minimum role and round-robin — with NO
// editable control, because the save is the Owner's (RF6) and the use case would refuse it.
func TestWorkflowsRendersTheReadOnlyConfigurationForTheAdmin(t *testing.T) {
	workflow, types, config, save := scriptedWorkflow()
	config.result = workflowConsulta()
	panel := buildWorkflowPanel(t, workflow, auth.RoleAdmin)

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
	if got := config.callers[0]; got.ID == "" || got.Role != auth.RoleAdmin {
		t.Fatalf("la lectura viajó con el caller %+v, se espera la cuenta del admin de la sesión", got)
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
		"Solo el Owner edita",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("la configuración no contiene %q; el cuerpo es\n%s", want, body)
		}
	}

	// The admin gets no form at all: no POST target and no CSRF field. (The GET selector they may
	// use carries its own submit button, which is why the pin is the two attributes of the SAVE
	// form and not the presence of a button.)
	for _, forbidden := range []string{`method="post"`, `name="csrf"`} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("el admin recibió el formulario del Owner (%q); el cuerpo es\n%s", forbidden, body)
		}
	}
	if len(save.inputs) != 0 {
		t.Fatalf("la lectura de un admin alcanzó el guardado: %v", save.inputs)
	}
}

// TestWorkflowsRendersTheEditorFormForTheOwner pins S3a's document: the Owner gets ONE form that
// posts to the same route, pre-filled from the stored configuration — the area NAME, the initial
// state, one row per state with its raw deadline and its two rules, one row per transition — plus
// one trailing blank row of each so a new state and a new transition can be typed in. No inline
// script and no inline style (C7: script-src 'self').
func TestWorkflowsRendersTheEditorFormForTheOwner(t *testing.T) {
	workflow, _, config, _ := scriptedWorkflow()
	config.result = workflowConsulta()
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	rec := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s?tipo=consulta como Owner = %d, se espera 200", pathWorkflows, rec.Code)
	}
	token := responseCookie(t, rec, csrfCookieName)
	if token == nil {
		t.Fatal("el documento no emitió el token que su formulario repite")
	}

	body := rec.Body.String()
	for _, want := range []string{
		`method="post" action="/workflows"`,
		`name="csrf" value="` + token.Value + `"`,
		`name="tipo" value="consulta"`,
		`name="inicial" type="text" value="nuevo"`,
		`name="area" type="text" value="Ventas"`,
		`name="estado_deadline" type="text" inputmode="numeric" value="48"`, // la fila del deadline declarado
		`name="estado_deadline" type="text" inputmode="numeric" value=""`,   // la del estado sin deadline
		`name="estado_on_enter" type="checkbox" value="0" checked`,
		`name="trans_desde" type="text" value="nuevo"`,
		`name="trans_hacia" type="text" value="atendido"`,
		`name="trans_rol" type="text" value="staff"`,
		`name="trans_rol" type="text" value="admin"`,
		`name="trans_round_robin" type="checkbox" value="1" checked`,
		"Guardar la configuración",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el formulario del Owner no contiene %q; el cuerpo es\n%s", want, body)
		}
	}

	// Two states and two transitions, plus the ONE blank row of each that lets a person add.
	if got := strings.Count(body, `name="estado_nombre"`); got != 3 {
		t.Fatalf("el formulario tiene %d filas de estado, se esperan 3 (2 declaradas + 1 vacía)", got)
	}
	if got := strings.Count(body, `name="trans_desde"`); got != 3 {
		t.Fatalf("el formulario tiene %d filas de transición, se esperan 3 (2 declaradas + 1 vacía)", got)
	}

	// The Owner is the role that edits: the read-only note describes somebody else.
	if strings.Contains(body, "Solo el Owner edita") {
		t.Fatalf("el Owner recibió el aviso del rol que no edita: %s", body)
	}
	for _, forbidden := range []string{"<script", " style=", "onclick="} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("el documento lleva contenido en línea (%q) que la CSP del panel bloquea", forbidden)
		}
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
			workflow, types, config, save := scriptedWorkflow()
			panel := buildWorkflowPanel(t, workflow, tc.role)

			rec := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Fatalf("GET %s = %d → %q, se espera 303 /login", pathWorkflows, rec.Code, rec.Header().Get("Location"))
			}
			if types.calls != 0 || len(config.types) != 0 || len(save.inputs) != 0 {
				t.Fatalf("la página tocó casos de uso para un rol que no puede verla: tipos=%d config=%v save=%v",
					types.calls, config.types, save.inputs)
			}
		})
	}

	t.Run("sin sesión", func(t *testing.T) {
		workflow, types, config, _ := scriptedWorkflow()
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

// TestWorkflowsAnswersTheLoginWhenTheAccountNoLongerStands pins the branch the S2 verifier
// observed tested only by code: a session that still authenticates but whose ACCOUNT no longer
// stands — the row is gone, or it is disabled — answers the login exactly like an account that
// may not act, and reaches no use case at all (RF13: the role and the standing are read from the
// rows on every request).
func TestWorkflowsAnswersTheLoginWhenTheAccountNoLongerStands(t *testing.T) {
	cases := []struct {
		name     string
		standing dto.AccountEligibility
	}{
		{name: "la cuenta ya no existe", standing: dto.AccountEligibility{Exists: false, Enabled: true, Role: string(auth.RoleOwner)}},
		{name: "la cuenta está deshabilitada", standing: dto.AccountEligibility{Exists: true, Enabled: false, Role: string(auth.RoleOwner)}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workflow, types, config, save := scriptedWorkflow()
			panel := buildWorkflowPanelWithStanding(t, signedIn(t), workflow, tc.standing)

			rec := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Fatalf("GET %s con una cuenta caída = %d → %q, se espera 303 /login",
					pathWorkflows, rec.Code, rec.Header().Get("Location"))
			}
			if types.calls != 0 || len(config.types) != 0 || len(save.inputs) != 0 {
				t.Fatalf("la cuenta caída alcanzó casos de uso: tipos=%d config=%v save=%v",
					types.calls, config.types, save.inputs)
			}
		})
	}
}

// --- the two failures of the read ------------------------------------------

// TestWorkflowsListLevelRejectionIsTheNoticeAndReadsNoConfig pins advisory R2-001 of S2's review:
// a discovery read the use case REFUSES is a 200 whose whole answer is that sentence — no
// selector built from the zero-value result, and above all NO configuration read behind a list
// nobody could choose from. The early exit is what makes "read, then render" explicit instead of
// inferred from a notice nobody set.
func TestWorkflowsListLevelRejectionIsTheNoticeAndReadsNoConfig(t *testing.T) {
	workflow, _, config, _ := scriptedWorkflow()
	sentence := "tu rol no permite consultar la configuración de workflows del negocio."
	workflow.Types.(*stubTicketTypes).err = rejection(sentence)
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	rec := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s con el listado rechazado = %d, se espera 200 con el aviso", pathWorkflows, rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, html.EscapeString(sentence)) {
		t.Fatalf("el aviso no es la sentencia del caso de uso %q; el cuerpo es\n%s", sentence, body)
	}
	if len(config.types) != 0 {
		t.Fatalf("se leyó la configuración detrás de un listado rechazado: %v", config.types)
	}
	// The notice replaces the tables: there is no configuration to show.
	if strings.Contains(body, "Tipo «") {
		t.Fatalf("la página pintó tablas de una configuración que no se pudo leer: %s", body)
	}
}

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
			workflow, _, config, _ := scriptedWorkflow()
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
			workflow, types, config, _ := scriptedWorkflow()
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

// --- the save (S3a) --------------------------------------------------------

// TestWorkflowsSaveStoresTheWholeConfiguration pins the happy path: the form becomes the carrier
// the use case takes — the area NAME (never the uuid the read answers), a nil deadline for the
// empty cell, both declarative rules and both transition rules — the blank trailing rows are not
// configurations, the answer is B1's 303 back to the same type with the transport's confirmation,
// and the confirmation travels in a one-shot flash, never in the URL.
func TestWorkflowsSaveStoresTheWholeConfiguration(t *testing.T) {
	workflow, types, config, save := scriptedWorkflow()
	config.result = workflowConsulta()
	save.result = dto.WorkflowConfigResult{Config: domain.WorkflowConfig{TypeName: "consulta"}}
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	rec := post(panel, pathWorkflows, "127.0.0.1:3002", boardCookies(), workflowSaveForm())

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, se espera 303", pathWorkflows, rec.Code)
	}
	if got, want := rec.Header().Get("Location"), "/workflows?tipo=consulta"; got != want {
		t.Fatalf("Location = %q, se espera %q", got, want)
	}
	if len(save.callers) != 1 || save.callers[0].Role != auth.RoleOwner {
		t.Fatalf("el guardado viajó con los callers %+v, se espera el Owner de la sesión", save.callers)
	}
	if len(save.inputs) != 1 {
		t.Fatalf("el guardado corrió %d veces, se espera exactamente 1", len(save.inputs))
	}
	if got, want := save.inputs[0], workflowSaveInput(); !reflect.DeepEqual(got, want) {
		t.Fatalf("el caso de uso recibió\n%#v\nse espera\n%#v", got, want)
	}

	// The confirmation is parked as a token (B5), never as the sentence: the cookie is opaque and
	// lives one minute.
	cookie := responseCookie(t, rec, flashCookieName)
	if cookie == nil {
		t.Fatal("el guardado exitoso no aparcó el aviso")
	}
	if cookie.Value == msgOperationDone || len(cookie.Value) != 32 {
		// flashTokenBytes (24 bytes) in base64url without padding: the sentence never rides the
		// cookie, so the worst a forged one can do is fail a lookup.
		t.Fatalf("la cookie del aviso lleva %q; se espera un token opaco", cookie.Value)
	}
	if cookie.MaxAge != flashCookieMaxAge {
		t.Fatalf("Max-Age del aviso = %d, se espera %d", cookie.MaxAge, flashCookieMaxAge)
	}

	// A POST reads nothing: the document that follows is the one that renders the configuration.
	if types.calls != 0 || len(config.types) != 0 {
		t.Fatalf("el guardado leyó casos de uso del documento: tipos=%d config=%v", types.calls, config.types)
	}
}

// TestWorkflowsSaveParksTheConfirmationAndTheDocumentShowsItOnce pins B5 on this document: the
// sentence a save parked is shown by the NEXT load and consumed by it — the same response deletes
// the cookie — so a reload or a second tab cannot repeat it, and a replayed token renders nothing.
func TestWorkflowsSaveParksTheConfirmationAndTheDocumentShowsItOnce(t *testing.T) {
	workflow, _, config, save := scriptedWorkflow()
	config.result = workflowConsulta()
	save.result = dto.WorkflowConfigResult{Config: domain.WorkflowConfig{TypeName: "consulta"}}
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	saved := post(panel, pathWorkflows, "127.0.0.1:3002", boardCookies(), workflowSaveForm())
	token := responseCookie(t, saved, flashCookieName)
	if token == nil {
		t.Fatal("el guardado exitoso no aparcó el aviso")
	}

	shown := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", map[string]string{
		sessionCookieName: "cookie-token",
		flashCookieName:   token.Value,
	})

	if shown.Code != http.StatusOK {
		t.Fatalf("GET %s con el aviso = %d, se espera 200", pathWorkflows, shown.Code)
	}
	if !strings.Contains(shown.Body.String(), msgOperationDone) {
		t.Fatalf("la carga no mostró el aviso %q; el cuerpo es\n%s", msgOperationDone, shown.Body.String())
	}
	// The load that shows it deletes it in the same response (B5).
	if cleared := responseCookie(t, shown, flashCookieName); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("la carga que muestra el aviso no lo borró: %+v", cleared)
	}

	// The token was redeemed: presenting it again renders nothing.
	replayed := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", map[string]string{
		sessionCookieName: "cookie-token",
		flashCookieName:   token.Value,
	})
	if strings.Contains(replayed.Body.String(), msgOperationDone) {
		t.Fatalf("un token ya canjeado volvió a mostrar el aviso; el cuerpo es\n%s", replayed.Body.String())
	}
}

// TestWorkflowsSaveRefusedByTheUseCaseWritesNothing pins the write gate the L32 decision fixes:
// the panel carries NO second role gate, so an admin's POST reaches the use case and it is the
// USE CASE's own sentence — "solo el Owner puede configurar los workflows del negocio." — that
// comes back, as B1's 303 plus flash. Nothing was written, and the document says so in the use
// case's words, not in a copy of them authored here.
func TestWorkflowsSaveRefusedByTheUseCaseWritesNothing(t *testing.T) {
	workflow, _, config, save := scriptedWorkflow()
	config.result = workflowConsulta()
	save.guard = func(caller auth.Caller) error {
		if caller.Role == auth.RoleOwner {
			return nil
		}
		return rejection("solo el Owner puede configurar los workflows del negocio.")
	}
	panel := buildWorkflowPanel(t, workflow, auth.RoleAdmin)

	rec := post(panel, pathWorkflows, "127.0.0.1:3002", boardCookies(), workflowSaveForm())

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST %s como admin = %d, se espera el 303 del rechazo", pathWorkflows, rec.Code)
	}
	if got, want := rec.Header().Get("Location"), "/workflows?tipo=consulta"; got != want {
		t.Fatalf("Location = %q, se espera %q", got, want)
	}
	if len(save.written) != 0 {
		t.Fatalf("el rechazo escribió: %v", save.written)
	}
	cookie := responseCookie(t, rec, flashCookieName)
	if cookie == nil {
		t.Fatal("el rechazo del caso de uso no dejó su sentencia en el aviso")
	}

	shown := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", map[string]string{
		sessionCookieName: "cookie-token",
		flashCookieName:   cookie.Value,
	})
	if !strings.Contains(shown.Body.String(), "solo el Owner puede configurar los workflows del negocio.") {
		t.Fatalf("el documento no muestra la sentencia del caso de uso; el cuerpo es\n%s", shown.Body.String())
	}
}

// TestWorkflowsSaveRequiresTheCSRF pins B1's "403 sin efectos" on the save: without the
// double-submit token the request reaches NO use case — no read, no write — and the answer is the
// panel's Spanish 403.
func TestWorkflowsSaveRequiresTheCSRF(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(url.Values)
		cookies map[string]string
	}{
		{
			name:    "sin el campo del formulario",
			mutate:  func(form url.Values) { form.Del(formFieldCSRF) },
			cookies: boardCookies(),
		},
		{
			name:    "sin la cookie",
			mutate:  func(url.Values) {},
			cookies: authenticated(),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workflow, types, config, save := scriptedWorkflow()
			panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

			form := workflowSaveForm()
			tc.mutate(form)

			rec := post(panel, pathWorkflows, "127.0.0.1:3002", tc.cookies, form)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("POST %s sin token = %d, se espera 403", pathWorkflows, rec.Code)
			}
			if !strings.Contains(rec.Body.String(), msgCSRFRejected) {
				t.Fatalf("el 403 no dice %q", msgCSRFRejected)
			}
			if len(save.inputs) != 0 || types.calls != 0 || len(config.types) != 0 {
				t.Fatalf("un POST sin token alcanzó casos de uso: save=%v tipos=%d config=%v",
					save.inputs, types.calls, config.types)
			}
		})
	}
}

// TestWorkflowsSaveWithoutASessionAnswersTheLogin pins B1 on the write route: the session is
// answered BEFORE the token, so a submission from a browser whose session died is a 303 to the
// login (with the one-shot notice that says so) and never the 403 of a token, because there is
// nothing to protect and nobody to tell.
func TestWorkflowsSaveWithoutASessionAnswersTheLogin(t *testing.T) {
	workflow, types, config, save := scriptedWorkflow()
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	rec := post(panel, pathWorkflows, "127.0.0.1:3002", map[string]string{csrfCookieName: testCSRFToken}, workflowSaveForm())

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("POST %s sin sesión = %d → %q, se espera 303 /login",
			pathWorkflows, rec.Code, rec.Header().Get("Location"))
	}
	if len(save.inputs) != 0 || types.calls != 0 || len(config.types) != 0 {
		t.Fatalf("un POST sin sesión alcanzó casos de uso: save=%v tipos=%d config=%v",
			save.inputs, types.calls, config.types)
	}
}

// TestWorkflowsSaveRefusesAFormItCannotRead pins the FOUR things this transport decides before any
// use case runs, one Spanish sentence each: a repeated column that does not line up, a deadline
// that is not hours, and a list over the domain's caps. Nothing reaches the use case, so nothing
// is written, and the refusal travels as B1's 303 plus flash like every other refusal of the
// panel.
func TestWorkflowsSaveRefusesAFormItCannotRead(t *testing.T) {
	manyStates := func(count int) func(url.Values) {
		return func(form url.Values) {
			names := make([]string, 0, count)
			deadlines := make([]string, 0, count)
			for index := 0; index < count; index++ {
				names = append(names, fmt.Sprintf("estado-%d", index))
				deadlines = append(deadlines, "")
			}
			form[formStateName] = names
			form[formStateDeadline] = deadlines
		}
	}
	manyTransitions := func(count int) func(url.Values) {
		return func(form url.Values) {
			from := make([]string, 0, count)
			to := make([]string, 0, count)
			roles := make([]string, 0, count)
			for index := 0; index < count; index++ {
				from = append(from, "nuevo")
				to = append(to, "atendido")
				roles = append(roles, "staff")
			}
			form[formTransitionFrom] = from
			form[formTransitionTo] = to
			form[formTransitionRole] = roles
		}
	}

	cases := []struct {
		name     string
		mutate   func(url.Values)
		sentence string
	}{
		{
			name: "una fila de estados sin su deadline",
			mutate: func(form url.Values) {
				form[formStateDeadline] = []string{"48"}
			},
			sentence: msgWorkflowStateFieldsMisaligned,
		},
		{
			name: "un deadline que no es un número",
			mutate: func(form url.Values) {
				form[formStateDeadline] = []string{"cuarenta", "", ""}
			},
			sentence: msgWorkflowDeadlineInvalid,
		},
		{
			name: "un deadline negativo",
			mutate: func(form url.Values) {
				form[formStateDeadline] = []string{"-3", "", ""}
			},
			sentence: msgWorkflowDeadlineInvalid,
		},
		{
			name: "una fila de transiciones sin su rol",
			mutate: func(form url.Values) {
				form[formTransitionRole] = []string{"staff"}
			},
			sentence: msgWorkflowTransitionFieldsMisaligned,
		},
		{
			name: "un checkbox de una fila que no existe",
			mutate: func(form url.Values) {
				form[formStateOnEnter] = []string{"9"}
			},
			sentence: msgWorkflowStateFieldsMisaligned,
		},
		{
			name:     "más estados que el tope del dominio",
			mutate:   manyStates(domain.MaxWorkflowStates + 1),
			sentence: fmt.Sprintf("el workflow declara más estados de los que el panel acepta (máximo %d).", domain.MaxWorkflowStates),
		},
		{
			name:     "más transiciones que el tope del dominio",
			mutate:   manyTransitions(domain.MaxWorkflowTransitions + 1),
			sentence: fmt.Sprintf("el workflow declara más transiciones de las que el panel acepta (máximo %d).", domain.MaxWorkflowTransitions),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workflow, _, config, save := scriptedWorkflow()
			config.result = workflowConsulta()
			panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

			form := workflowSaveForm()
			tc.mutate(form)

			rec := post(panel, pathWorkflows, "127.0.0.1:3002", boardCookies(), form)

			if rec.Code != http.StatusSeeOther {
				t.Fatalf("POST %s = %d, se espera el 303 del rechazo", pathWorkflows, rec.Code)
			}
			if len(save.inputs) != 0 || len(save.written) != 0 {
				t.Fatalf("un formulario ilegible alcanzó el guardado: %v", save.inputs)
			}
			cookie := responseCookie(t, rec, flashCookieName)
			if cookie == nil {
				t.Fatal("el rechazo del formulario no dejó su sentencia en el aviso")
			}

			shown := get(panel, pathWorkflows+"?tipo=consulta", "127.0.0.1:3002", map[string]string{
				sessionCookieName: "cookie-token",
				flashCookieName:   cookie.Value,
			})
			if !strings.Contains(shown.Body.String(), html.EscapeString(tc.sentence)) {
				t.Fatalf("el aviso no es %q; el cuerpo es\n%s", tc.sentence, shown.Body.String())
			}
		})
	}
}

// TestWorkflowsSaveStoreFailureIs500 pins S-C2's rule on the write: a store that cannot answer is
// the panel's generic 500, and it is NEVER disguised as the 303 that would tell the person their
// save was refused when it may have been applied.
func TestWorkflowsSaveStoreFailureIs500(t *testing.T) {
	workflow, _, _, save := scriptedWorkflow()
	save.err = errors.New("base rota")
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	rec := post(panel, pathWorkflows, "127.0.0.1:3002", boardCookies(), workflowSaveForm())

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST %s con el almacén roto = %d, se espera 500", pathWorkflows, rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("un almacén roto redirigió a %q; no puede disfrazarse de 303", got)
	}
	if !strings.Contains(rec.Body.String(), msgInternal) {
		t.Fatalf("el 500 no dice %q", msgInternal)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatalf("un 500 aparcó un aviso: %+v", cookie)
	}
}

// --- the method and the wiring ---------------------------------------------

// TestWorkflowsRefusesOtherMethods pins that the method is checked INSIDE the handler: the route
// answers GET (the document) and POST (the save), so any other verb is a Spanish 405 that
// declares BOTH, never the mux's bare English line and never the half of the route a pattern
// happened to match.
func TestWorkflowsRefusesOtherMethods(t *testing.T) {
	workflow, types, config, save := scriptedWorkflow()
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			rec := issue(panel, method, pathWorkflows, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s = %d, se espera 405", method, pathWorkflows, rec.Code)
			}
			if got := rec.Header().Get("Allow"); got != "POST, GET" {
				t.Fatalf("Allow = %q, se espera %q", got, "POST, GET")
			}
			if !strings.Contains(rec.Body.String(), msgMethodNotAllowed) {
				t.Fatalf("el 405 no es el documento en español: %s", rec.Body.String())
			}
		})
	}

	if types.calls != 0 || len(config.types) != 0 || len(save.inputs) != 0 {
		t.Fatalf("un método que la ruta no acepta alcanzó casos de uso: tipos=%d config=%v save=%v",
			types.calls, config.types, save.inputs)
	}
}

// TestNewHandlerRefusesAnIncompleteWorkflowSurface pins the fail-closed composition of the
// editor: a page missing any of its three use cases refuses to be built, one message per missing
// port.
func TestNewHandlerRefusesAnIncompleteWorkflowSurface(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*WorkflowDependencies)
	}{
		{name: "sin lectura de la configuración", mutate: func(d *WorkflowDependencies) { d.Config = nil }},
		{name: "sin listado de tipos", mutate: func(d *WorkflowDependencies) { d.Types = nil }},
		{name: "sin guardado de la configuración", mutate: func(d *WorkflowDependencies) { d.Save = nil }},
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
