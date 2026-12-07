package web

import (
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

// This file is the NEW type form of the workflow editor (odd/tasks/internal-panel.md, T6 S6) as the
// TRANSPORT sees it, and it closes the backlog row RF6-ticket-type-creation-missing: RF6 asks the
// Owner to DEFINE the ticket types by UI, and until this slice the editor only edited the ones that
// already existed.
//
// The shape the tests pin, and why it is this one:
//
//   - The create is NOT a second form. The first paint offers a GET that names the new type, and
//     that request opens the SAME editor over an empty configuration, so there is one table of
//     states, one set of row controls and one save path (RF6 edits and rejects a config as a
//     whole). A second form would be a second owner of every row rule the editor already has.
//
//   - The save is the EXISTING one: usecase.SaveWorkflowConfig, which is create-or-replace. Nothing
//     in the use case changed for this slice, and the carrier the transport hands it is the same
//     dto.WorkflowConfigInput the edit path sends.
//
//   - Because the use case REPLACES a name that exists, the panel refuses that name itself, before
//     the write, with its own sentence: a create must never overwrite a whole pipeline. The
//     refusal is pinned on the way IN (the GET that opens the form) and on the way OUT (the save),
//     and it is pinned to leave nothing written.
//
//   - The write stays the Owner's, one layer in: this file pins the rendering and the read the
//     collision needs, never a second copy of the role rule (L32).

// workflowCreateForm is the editor's form as the NEW type page submits it: the same fields the
// edit form carries, plus the `alta` marker that says this submission means to create.
func workflowCreateForm() url.Values {
	form := url.Values{}
	form.Set(formFieldCSRF, testCSRFToken)
	form.Set(formWorkflowAction, actionSaveWorkflow)
	form.Set(queryWorkflowCreate, "1")
	form.Set(queryWorkflowType, "postventa")
	form.Set(formWorkflowArea, "")
	form.Set(formWorkflowInitial, "abierto")

	form[formStateName] = []string{"abierto", "cerrado", ""}
	form[formStateDeadline] = []string{"", "", ""}
	form[formStateOnEnter] = []string{"0"}
	form[formStateOnExit] = []string{}

	form[formTransitionFrom] = []string{"abierto", ""}
	form[formTransitionTo] = []string{"cerrado", ""}
	form[formTransitionRole] = []string{"staff", ""}
	form[formTransitionRoundRobin] = []string{}

	return form
}

// workflowCreateInput is the carrier workflowCreateForm must produce: the new type as the Owner
// typed it, with the blank trailing rows dropped and no area fixed.
func workflowCreateInput() dto.WorkflowConfigInput {
	return dto.WorkflowConfigInput{
		TypeName:     "postventa",
		InitialState: "abierto",
		States: []dto.WorkflowStateInput{
			{Name: "abierto", OnEnterAlert: true},
			{Name: "cerrado"},
		},
		Transitions: []dto.WorkflowTransitionInput{
			{From: "abierto", To: "cerrado", MinRole: "staff"},
		},
	}
}

// workflowCreateExistsSentence is the sentence of a create whose name is already configured: one
// owner (the transport's constant), formatted the same way everywhere it shows.
func workflowCreateExistsSentence(name string) string {
	return fmt.Sprintf(msgWorkflowCreateTypeExists, name)
}

// TestWorkflowsFirstPaintOffersTheCreateAffordanceToTheOwner pins the first paint of the document
// (S6): besides the selector and the list of configured types, the Owner gets the way to DEFINE a
// new one — a GET form, because naming a type changes nothing — and the admin, who reads the
// configuration without editing it, gets no such control at all.
func TestWorkflowsFirstPaintOffersTheCreateAffordanceToTheOwner(t *testing.T) {
	t.Run("el Owner", func(t *testing.T) {
		workflow, _, _, save := scriptedWorkflow()
		panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

		rec := get(panel, pathWorkflows, "127.0.0.1:3002", authenticated())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, se espera 200", pathWorkflows, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{
			`name="alta" value="1"`,
			`id="workflow-new-type" name="tipo" type="text" value=""`,
			"Abrir el editor del tipo nuevo",
			// El alta es un GET: abrir el formulario de un tipo que todavía no existe no cambia
			// nada, así que no se escribe nada para ofrecerlo.
			`method="get" action="/workflows"`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("la primera carga del editor no ofrece %q; el cuerpo es\n%s", want, body)
			}
		}
		// El alta no es una escritura: no hay formulario POST en la primera carga.
		if strings.Contains(body, `method="post"`) {
			t.Fatalf("la primera carga ofrece un POST: el alta se abre, no se guarda; el cuerpo es\n%s", body)
		}
		if len(save.inputs) != 0 {
			t.Fatalf("la primera carga alcanzó el guardado: %v", save.inputs)
		}
	})

	t.Run("el admin", func(t *testing.T) {
		workflow, types, _, save := scriptedWorkflow()
		panel := buildWorkflowPanel(t, workflow, auth.RoleAdmin)

		rec := get(panel, pathWorkflows, "127.0.0.1:3002", authenticated())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s como admin = %d, se espera 200", pathWorkflows, rec.Code)
		}
		body := rec.Body.String()
		// El admin sigue leyendo el selector y la lista: el alta es lo que no se le ofrece.
		for _, want := range []string{`name="tipo"`, "consulta · 2 estados", "Solo el Owner edita"} {
			if !strings.Contains(body, want) {
				t.Fatalf("la página del admin no muestra %q; el cuerpo es\n%s", want, body)
			}
		}
		for _, forbidden := range []string{`name="alta"`, "Abrir el editor del tipo nuevo", "Tipo nuevo"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("el admin recibió el alta del tipo nuevo (%q); el cuerpo es\n%s", forbidden, body)
			}
		}
		if types.calls != 1 {
			t.Fatalf("ListTicketTypes se llamó %d veces, se espera 1", types.calls)
		}
		if len(save.inputs) != 0 {
			t.Fatalf("la página del admin alcanzó el guardado: %v", save.inputs)
		}
	})
}

// TestWorkflowsCreateOpensTheEditorEmptyForANewType pins the shape chosen for the create: the same
// editor, over an empty configuration, for the name the request carried — one blank row of each
// table (the row a person types the first state into), the name in the form's hidden `tipo` field
// and the `alta` marker that tells the save this submission means to create.
//
// It also pins what the page does NOT do: it never reads the stored configuration of a type nobody
// configured. Asking the store there would answer "no existe el tipo" to the person who is in the
// middle of defining it.
func TestWorkflowsCreateOpensTheEditorEmptyForANewType(t *testing.T) {
	workflow, types, config, save := scriptedWorkflow()
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	rec := get(panel, pathWorkflows+"?alta=1&tipo=postventa", "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s?alta=1&tipo=postventa = %d, se espera 200", pathWorkflows, rec.Code)
	}
	if len(config.types) != 0 {
		t.Fatalf("el alta leyó la configuración guardada de %v: nadie configuró ese tipo todavía", config.types)
	}
	if types.calls != 1 {
		t.Fatalf("ListTicketTypes se llamó %d veces, se espera 1 (el selector del alta)", types.calls)
	}
	if len(save.inputs) != 0 {
		t.Fatalf("abrir el alta escribió: %v", save.inputs)
	}

	token := responseCookie(t, rec, csrfCookieName)
	if token == nil {
		t.Fatal("el alta no emitió el token que su formulario repite")
	}

	body := rec.Body.String()
	for _, want := range []string{
		"Tipo «postventa»",
		"Estás dando de alta un tipo nuevo",
		`method="post" action="/workflows"`,
		`name="csrf" value="` + token.Value + `"`,
		`name="tipo" value="postventa"`,
		`name="alta" value="1"`,
		`name="inicial" type="text" value=""`,
		`name="area" type="text" value=""`,
		"Guardar la configuración",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el editor del tipo nuevo no contiene %q; el cuerpo es\n%s", want, body)
		}
	}

	// Una fila en blanco de cada tabla: la maquinaria del editor es la misma, y la primera fila es
	// la que la persona llena.
	if got := strings.Count(body, `name="estado_nombre"`); got != 1 {
		t.Fatalf("el editor del tipo nuevo tiene %d filas de estado, se espera 1 en blanco; el cuerpo es\n%s", got, body)
	}
	if got := strings.Count(body, `name="trans_desde"`); got != 1 {
		t.Fatalf("el editor del tipo nuevo tiene %d filas de transición, se espera 1 en blanco; el cuerpo es\n%s", got, body)
	}
	if !strings.Contains(body, `name="accion" value="agregar_estado"`) {
		t.Fatalf("el alta no trae los botones de fila del editor; el cuerpo es\n%s", body)
	}
}

// TestWorkflowsCreateReachesTheUseCaseWithTheExactConfig pins requirement 2: the create goes through
// the EXISTING save, with the same carrier the edit path sends — the type, the area name, the
// initial state, the non-blank rows and their rules — and the answer is B1's 303 back to the type
// the use case says it created.
func TestWorkflowsCreateReachesTheUseCaseWithTheExactConfig(t *testing.T) {
	workflow, types, config, save := scriptedWorkflow()
	save.result = dto.WorkflowConfigResult{
		Config:  domain.WorkflowConfig{TypeName: "postventa"},
		Created: true,
	}
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	rec := post(panel, pathWorkflows, "127.0.0.1:3002", boardCookies(), workflowCreateForm())

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST del alta = %d, se espera 303", rec.Code)
	}
	if got, want := rec.Header().Get("Location"), "/workflows?tipo=postventa"; got != want {
		t.Fatalf("Location = %q, se espera %q", got, want)
	}
	if len(save.callers) != 1 || save.callers[0].Role != auth.RoleOwner {
		t.Fatalf("el alta viajó con los callers %+v, se espera el Owner de la sesión", save.callers)
	}
	if len(save.inputs) != 1 || len(save.written) != 1 {
		t.Fatalf("el guardado corrió %d veces y escribió %d, se espera una de cada", len(save.inputs), len(save.written))
	}
	if got, want := save.inputs[0], workflowCreateInput(); !reflect.DeepEqual(got, want) {
		t.Fatalf("el caso de uso recibió\n%#v\nse espera\n%#v", got, want)
	}
	// El único leído extra del alta es la lista con la que se comprueba la colisión.
	if types.calls != 1 {
		t.Fatalf("ListTicketTypes se llamó %d veces, se espera 1 (la comprobación del nombre)", types.calls)
	}
	if len(config.types) != 0 {
		t.Fatalf("el alta leyó la configuración guardada: %v", config.types)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie == nil {
		t.Fatal("el alta exitosa no aparcó el aviso")
	}
}

// TestWorkflowsCreateRefusesANameThatAlreadyExists pins requirement 4 on the way IN and on the way
// OUT. The save is a create-or-replace, so a create carrying the name of an existing type would
// REPLACE that type's whole pipeline — states dropped, transitions gone — and the person would
// never have said they meant to edit it. The panel refuses that name with its own sentence, before
// the write, and the way to the type they asked about is the selector's edit.
//
// The refusal keeps the SHAPE of the submission: the page that answers a refused create is still a
// create, with the marker on its form, so a second attempt is refused by the same barrier instead
// of quietly becoming the replacement the first one was stopped from being.
func TestWorkflowsCreateRefusesANameThatAlreadyExists(t *testing.T) {
	t.Run("al abrir el editor", func(t *testing.T) {
		workflow, _, config, save := scriptedWorkflow()
		panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

		rec := get(panel, pathWorkflows+"?alta=1&tipo=consulta", "127.0.0.1:3002", authenticated())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET del alta de un tipo existente = %d, se espera 200 con la sentencia", rec.Code)
		}
		if len(config.types) != 0 || len(save.inputs) != 0 {
			t.Fatalf("el alta rechazada tocó casos de uso: config=%v save=%v", config.types, save.inputs)
		}
		body := rec.Body.String()
		if !strings.Contains(body, html.EscapeString(workflowCreateExistsSentence("consulta"))) {
			t.Fatalf("la página no dice %q; el cuerpo es\n%s", workflowCreateExistsSentence("consulta"), body)
		}
		// No hay editor que abrir: el tipo existe, y el camino es el selector.
		for _, forbidden := range []string{`name="estado_nombre"`, `name="trans_desde"`, `method="post"`} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("el alta de un tipo existente igual abrió el editor (%q); el cuerpo es\n%s", forbidden, body)
			}
		}
		// La primera carga queda a la vista: el selector, la lista y el alta, para elegir el tipo
		// existente o escribir otro nombre.
		for _, want := range []string{`name="alta" value="1"`, "consulta · 2 estados", "Elegí el tipo cuya configuración querés ver"} {
			if !strings.Contains(body, want) {
				t.Fatalf("la página del rechazo no conserva %q; el cuerpo es\n%s", want, body)
			}
		}
	})

	t.Run("al guardar", func(t *testing.T) {
		workflow, _, _, save := scriptedWorkflow()
		panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

		form := workflowCreateForm()
		form.Set(queryWorkflowType, "consulta")
		form.Set(formWorkflowArea, "Ventas")

		rec := post(panel, pathWorkflows, "127.0.0.1:3002", boardCookies(), form)

		if rec.Code != http.StatusOK {
			t.Fatalf("POST del alta de un tipo existente = %d, se espera el 200 con las filas y la sentencia", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "" {
			t.Fatalf("el rechazo redirigió a %q: eso descarta lo que la persona tipeó", got)
		}
		// Lo que el requisito pide: NADA se reemplazó. Ninguna escritura llegó al caso de uso.
		if len(save.inputs) != 0 || len(save.written) != 0 {
			t.Fatalf("un alta con el nombre de un tipo existente llegó al guardado: %v", save.inputs)
		}
		body := rec.Body.String()
		if !strings.Contains(body, html.EscapeString(workflowCreateExistsSentence("consulta"))) {
			t.Fatalf("la página no dice %q; el cuerpo es\n%s", workflowCreateExistsSentence("consulta"), body)
		}
		// Las filas enviadas vuelven, y el formulario sigue siendo el del alta.
		for _, want := range []string{
			`name="alta" value="1"`,
			`name="tipo" value="consulta"`,
			`name="estado_nombre" type="text" value="abierto"`,
			`name="estado_nombre" type="text" value="cerrado"`,
			`name="area" type="text" value="Ventas"`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("la página del rechazo no conserva %q; el cuerpo es\n%s", want, body)
			}
		}
	})

	t.Run("sin nombre", func(t *testing.T) {
		workflow, _, config, save := scriptedWorkflow()
		panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

		rec := get(panel, pathWorkflows+"?alta=1&tipo=", "127.0.0.1:3002", authenticated())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET del alta sin nombre = %d, se espera 200 con la sentencia", rec.Code)
		}
		if len(config.types) != 0 || len(save.inputs) != 0 {
			t.Fatalf("el alta sin nombre tocó casos de uso: config=%v save=%v", config.types, save.inputs)
		}
		body := rec.Body.String()
		if !strings.Contains(body, msgWorkflowCreateNameMissing) {
			t.Fatalf("la página no dice %q; el cuerpo es\n%s", msgWorkflowCreateNameMissing, body)
		}
		if strings.Contains(body, `name="estado_nombre"`) {
			t.Fatalf("un alta sin nombre abrió el editor; el cuerpo es\n%s", body)
		}
	})
}

// TestWorkflowsCreateCollisionBarrierAnswersTheTypeListFailures pins what the barrier does when the
// list it checks against cannot answer: a discovery read the use case REFUSES is its own sentence
// and no write (the panel learned nothing it could check, and guessing is the one thing this mode
// must not do), and anything else is the panel's 500 — never a save the person reads as refused
// while it may have replaced a pipeline.
func TestWorkflowsCreateCollisionBarrierAnswersTheTypeListFailures(t *testing.T) {
	t.Run("el listado rechazado", func(t *testing.T) {
		workflow, types, _, save := scriptedWorkflow()
		sentence := "tu rol no permite consultar la configuración de workflows del negocio."
		types.err = rejection(sentence)
		panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

		rec := post(panel, pathWorkflows, "127.0.0.1:3002", boardCookies(), workflowCreateForm())

		if rec.Code != http.StatusOK {
			t.Fatalf("POST del alta con el listado rechazado = %d, se espera 200 con la sentencia", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), html.EscapeString(sentence)) {
			t.Fatalf("la página no dice %q; el cuerpo es\n%s", sentence, rec.Body.String())
		}
		if len(save.inputs) != 0 || len(save.written) != 0 {
			t.Fatalf("un listado rechazado igual guardó: %v", save.inputs)
		}
	})

	t.Run("el almacén roto", func(t *testing.T) {
		workflow, types, _, save := scriptedWorkflow()
		types.err = errors.New("base rota")
		panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

		rec := post(panel, pathWorkflows, "127.0.0.1:3002", boardCookies(), workflowCreateForm())

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("POST del alta con el almacén roto = %d, se espera 500", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "" {
			t.Fatalf("un almacén roto redirigió a %q; no puede disfrazarse de 303", got)
		}
		if len(save.inputs) != 0 || len(save.written) != 0 {
			t.Fatalf("un almacén roto igual guardó: %v", save.inputs)
		}
		if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
			t.Fatalf("un 500 aparcó un aviso: %+v", cookie)
		}
	})
}

// TestWorkflowsCreateIsTheOwnersMode pins that the new type form is a RENDERING decision of the
// Owner's page and authorizes nothing: the admin who carries the marker is answered with the
// ordinary read of that name — the use case's own "no existe el tipo" — and never with an editor
// the save would refuse.
func TestWorkflowsCreateIsTheOwnersMode(t *testing.T) {
	workflow, _, config, save := scriptedWorkflow()
	sentence := "no existe el tipo de ticket 'postventa'."
	config.err = rejection(sentence)
	panel := buildWorkflowPanel(t, workflow, auth.RoleAdmin)

	rec := get(panel, pathWorkflows+"?alta=1&tipo=postventa", "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET del alta como admin = %d, se espera 200 con el aviso de la lectura", rec.Code)
	}
	if len(config.types) != 1 || config.types[0] != "postventa" {
		t.Fatalf("la lectura se llamó con %v, se espera [postventa]: el marcador no abre el editor de un admin", config.types)
	}
	body := rec.Body.String()
	if !strings.Contains(body, html.EscapeString(sentence)) {
		t.Fatalf("la página no dice %q; el cuerpo es\n%s", sentence, body)
	}
	for _, forbidden := range []string{`name="alta"`, `name="estado_nombre"`, `method="post"`} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("el admin recibió el editor del alta (%q); el cuerpo es\n%s", forbidden, body)
		}
	}
	if len(save.inputs) != 0 {
		t.Fatalf("el admin alcanzó el guardado: %v", save.inputs)
	}
}

// TestWorkflowsEditPathIsUnchangedByTheCreate pins requirement 2 on the other side: editing a type
// that exists takes the very path it took before this slice — the same carrier, the same 303, and
// NOT ONE read before the write. The collision check belongs to the create mode and to nothing
// else, so an edit never pays for it.
func TestWorkflowsEditPathIsUnchangedByTheCreate(t *testing.T) {
	// El formulario del alta y el de la edición se diferencian en UNA cosa: el marcador.
	form := workflowSaveForm()
	if workflowFormIsCreate(form) {
		t.Fatal("el formulario de la edición lleva el marcador del alta")
	}
	if !workflowFormIsCreate(workflowCreateForm()) {
		t.Fatal("el formulario del alta no lleva su marcador")
	}

	workflow, types, config, save := scriptedWorkflow()
	save.result = dto.WorkflowConfigResult{Config: domain.WorkflowConfig{TypeName: "consulta"}}
	panel := buildWorkflowPanel(t, workflow, auth.RoleOwner)

	rec := post(panel, pathWorkflows, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de la edición = %d, se espera 303", rec.Code)
	}
	if got, want := rec.Header().Get("Location"), "/workflows?tipo=consulta"; got != want {
		t.Fatalf("Location = %q, se espera %q", got, want)
	}
	if got, want := save.inputs[0], workflowSaveInput(); !reflect.DeepEqual(got, want) {
		t.Fatalf("el caso de uso recibió\n%#v\nse espera\n%#v", got, want)
	}
	if len(save.written) != 1 {
		t.Fatalf("escrituras = %d, se espera 1", len(save.written))
	}
	// La edición no lee nada antes de escribir: ni el listado de tipos ni la configuración.
	if types.calls != 0 || len(config.types) != 0 {
		t.Fatalf("la edición leyó antes de guardar: tipos=%d config=%v", types.calls, config.types)
	}
}
