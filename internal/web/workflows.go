package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the workflow editor (odd/tasks/internal-panel.md, T5): the document at
// /workflows — one ticket type's configured pipeline, plus the selector that chooses which type
// to look at — and, from S3a and S3b, the form that SAVES that configuration and the row controls
// that edit it without a script.
//
// The boundaries that shape it, because each one is easy to move by accident:
//
//   - Nothing here decides a business question. Which types exist, what a config holds, whether
//     a caller may configure it, and whether a submitted config is legal at all: every one of
//     them is a use case's (RF6), re-asserted inside it. The transport maps a query to a read, a
//     form to the save command, and an answer to a status.
//
//   - The page is for the OWNER and the ADMIN. The gate of the DOCUMENT is
//     auth.Role.CanManageWorkflows (owner and admin) because that is what SEEING the
//     configuration takes. The SAVE has no role gate here at all: usecase.SaveWorkflowConfig is
//     Owner-only and refuses in its own sentence, which the page shows verbatim (L32: the
//     divergence between "may read" and "may write" lives in the use case, not in a second copy
//     of the rule in this file).
//
//   - Every semantic rejection — a blank type, a type nobody configured, a config the domain
//     refuses — is the use case's own sentence: the page's notice for a read, the page's alert
//     for a save. A broken store is the one 500, exactly like the board (S-C2's rule), and it is
//     never disguised as a redirect.
//
//   - ONE form, one route, and the form's hidden `accion` field decides what the POST is (S3a's
//     save, S3b's add and remove). The row controls are ordinary submissions: nothing here needs
//     a script, and every one of them re-renders the page from what the person typed, saving
//     nothing.
//
//   - A rejected save NEVER discards the typed rows: the page comes back (200) with the rows the
//     person submitted and the sentence that says what to fix (S3b). Which of the two shapes the
//     page renders — the editor's form or the read-only tables — is decided from caller.Role;
//     that is a RENDERING decision and it authorizes nothing: the write authority stays in the
//     use case, exactly as S3a put it.
//
//   - From S6 the page also DEFINES a type, not only edits one (RF6: "el Owner define por UI
//     (panel) ... tipos de ticket"; the backlog row RF6-ticket-type-creation-missing). The
//     create is the SAME editor over a name nobody configured, opened by a GET that names the
//     new type — so there is one form, one save and one owner of every row control.
//
//   - What the create mode owns is the COLLISION, in two places that answer the same sentence. The
//     page reads the type list before it opens the form and before it saves, because that answer
//     belongs where the person typed the name; and the save itself goes to the create-ONLY write,
//     whose UNIQUE INSERT is the barrier that a read can never be — a type created between the read
//     and the write ends in a refusal, never in somebody else's pipeline being replaced.

// pathWorkflows is the editor's document, and queryWorkflowType is the `tipo` field of its
// selector: a GET form, because reading a configuration changes nothing.
const (
	pathWorkflows = "/workflows"

	queryWorkflowType = "tipo"

	// queryWorkflowCreate is the marker that opens the NEW type form: the query key the first
	// paint's create form carries, and the hidden field of the form it opens (one name for the one
	// thing both of them say, the choice `tipo` above already makes). Its presence is what tells
	// the save that this submission means to CREATE, the only fact the collision check needs — and
	// it authorizes nothing.
	queryWorkflowCreate = "alta"
)

// The two fields that are not a row of the editor's form: the one that names the ACTION the
// submission is, and the one that names the ROW a removal targets.
//
// One route, one form, five buttons: `accion` is what tells the save from a re-render (add a row,
// remove a row), so the whole page can keep posting to /workflows with no script and no second
// route. A row index is the only thing a removal can be about, and it travels with the removal.
const (
	formWorkflowAction = "accion"
	formWorkflowRow    = "fila"

	actionSaveWorkflow             = "guardar"
	actionAddWorkflowState         = "agregar_estado"
	actionAddWorkflowTransition    = "agregar_transicion"
	actionRemoveWorkflowState      = "quitar_estado"
	actionRemoveWorkflowTransition = "quitar_transicion"
)

// maxWorkflowFormStates and maxWorkflowFormTransitions are the most ROWS a rebuilt table may
// have: the domain's cap of real rows plus the ONE blank row the affordance renders (the row a
// person is in the middle of filling in). They bound the re-render path, which echoes the request
// back: a page that renders whatever the body carried is a table nobody sized.
const (
	maxWorkflowFormStates      = domain.MaxWorkflowStates + 1
	maxWorkflowFormTransitions = domain.MaxWorkflowTransitions + 1
)

// The fields of the editor's save form (S3a).
//
// `tipo` is the selector's query key TOO, and deliberately: one name for the one thing the
// document and its form both talk about — the type being configured.
//
// The repeated fields travel parallel, one entry per row of their table. The two checkbox
// columns carry the ROW INDEX as their value, because a browser omits an unchecked box from the
// body: an index is the only encoding that keeps a checkbox aligned with the text columns of its
// own row, and a value outside the table is a form the transport refuses.
const (
	formWorkflowArea    = "area"
	formWorkflowInitial = "inicial"

	formStateName     = "estado_nombre"
	formStateDeadline = "estado_deadline"
	formStateOnEnter  = "estado_on_enter"
	formStateOnExit   = "estado_on_exit"

	formTransitionFrom       = "trans_desde"
	formTransitionTo         = "trans_hacia"
	formTransitionRole       = "trans_rol"
	formTransitionRoundRobin = "trans_round_robin"
)

// The copy of the ONE family of rejection this transport owns: the FORM it could not read.
//
// Every workflow rule — a blank name, a repeated state, an initial state nobody declares, a
// self-loop, a role outside the vocabulary — is domain.WorkflowConfig.Validate()'s, executed
// inside the save use case, and its sentence is the use case's. Restating any of them here would
// be the second owner B5 forbids, so what lives below is only what the form itself can get
// wrong before a workflow exists at all.
const (
	msgWorkflowStateFieldsMisaligned      = "no pudimos leer la tabla de estados: a alguna fila le falta un campo. volvé a cargarla y guardá de nuevo."
	msgWorkflowTransitionFieldsMisaligned = "no pudimos leer la tabla de transiciones: a alguna fila le falta un campo. volvé a cargarla y guardá de nuevo."
	msgWorkflowDeadlineInvalid            = "el deadline de un estado tiene que ser un número entero de horas, sin negativos."

	// msgWorkflowRowNotApplicable is the refusal of a `fila` sent with an action that does not use
	// one: the row is meaningful only for the two removals, and ignoring it silently made the same
	// submission mean two different things (backlog row R3-003 of review-dba424551b9930f6).
	msgWorkflowRowNotApplicable = "la acción no usa un número de fila: un envío con fila sólo vale para quitar un estado o una transición."

	// The two caps are the DOMAIN's (MaxWorkflowStates, MaxWorkflowTransitions) and are
	// formatted into the sentence: the figure has one owner, and a literal here would drift the
	// day the domain raises it.
	msgWorkflowStatesOverLimit      = "el workflow declara más estados de los que el panel acepta (máximo %d)."
	msgWorkflowTransitionsOverLimit = "el workflow declara más transiciones de las que el panel acepta (máximo %d)."
)

// The copy of the NEW type mode: what the person reads, and where the sentence is owned.
//
// The EDIT writes through a create-or-replace save, so "this name already exists" is not a workflow
// rule of that save: the panel refuses a name it can SEE configured, because that answer belongs at
// the step where the person typed the name.
//
// The barrier itself is the WRITE's, and its sentence has one owner: the use case the create-only
// write belongs to (usecase.WorkflowTypeExistsSentenceFormat). This constant is that same text,
// formatted here for the read that runs before the form opens and before the create is saved — one
// condition, one sentence, whichever of the two answers it.
const msgWorkflowCreateNameMissing = "escribí el nombre del tipo de ticket que querés dar de alta."

// msgWorkflowCreateTypeExists is the collision sentence, byte for byte the one the create-only write
// answers: the text is the application layer's, and naming it here is what keeps the read's answer
// and the write's answer from drifting apart.
var msgWorkflowCreateTypeExists = usecase.WorkflowTypeExistsSentenceFormat

// The ports the editor consumes: the narrow view of each use case, declared here so the panel's
// tests exercise the transport and never a use case's own suite (the precedent is
// LoginAuthenticator in handler.go and BoardLister in board.go).
type (
	// WorkflowConfigReader is RF6's read of ONE configured pipeline, resolved with its default
	// area by name. *usecase.GetWorkflowConfig satisfies it.
	WorkflowConfigReader interface {
		Execute(ctx context.Context, caller auth.Caller, typeName string) (dto.WorkflowConfigResult, error)
	}

	// TicketTypeLister is the discovery read the selector is built from. *usecase.ListTicketTypes
	// satisfies it.
	TicketTypeLister interface {
		Execute(ctx context.Context, caller auth.Caller) (dto.TicketTypeListResult, error)
	}

	// WorkflowConfigSaver is RF6's write: the WHOLE configuration of one type, validated by the
	// use case before anything is written. *usecase.SaveWorkflowConfig satisfies it, and its
	// Owner-only refusal is a *domain.SemanticError like any other business answer — which is
	// why the page carries no second role gate.
	//
	// It has TWO shapes on purpose, and the page picks by what the submission means:
	//
	//   - Execute is the create-or-replace save: the config of this type becomes this config, which
	//     is what an edit is.
	//   - Create is the create-ONLY save: it writes a type that does not exist and REFUSES — writing
	//     nothing — when the name is taken, which is the barrier the NEW type form needs
	//     (backlog row R1-create-collision-toctou).
	//
	// A create must never reach Execute: a name taken between the page's read and its write would be
	// silently replaced, and the person only meant to define a new type.
	WorkflowConfigSaver interface {
		Execute(ctx context.Context, caller auth.Caller, input dto.WorkflowConfigInput) (dto.WorkflowConfigResult, error)
		Create(ctx context.Context, caller auth.Caller, input dto.WorkflowConfigInput) (dto.WorkflowConfigResult, error)
	}
)

// WorkflowDependencies is the editor's wiring. Every field is required and validated at
// composition: a page missing one could only fail on the request that needed it.
type WorkflowDependencies struct {
	// Config is the read of one type's configured pipeline.
	Config WorkflowConfigReader

	// Types is the read that lists the configured types, so the selector can offer them.
	Types TicketTypeLister

	// Save is RF6's write of one type's whole configuration. It is the ADMINISTRATOR's use case,
	// not a transport decision: the Owner-only rule, the domain's Validate, the area resolution
	// and the "one transaction or nothing" write are all inside it.
	Save WorkflowConfigSaver
}

// validate refuses a partial editor, one missing port per message.
func (d *WorkflowDependencies) validate() error {
	switch {
	case d.Config == nil:
		return errors.New("panel web: se requiere la lectura de la configuración de workflows")
	case d.Types == nil:
		return errors.New("panel web: se requiere el listado de tipos de ticket")
	case d.Save == nil:
		return errors.New("panel web: se requiere el guardado de la configuración de workflows")
	}
	return nil
}

// workflowView is everything the editor's document renders. It is built by the handler and read
// by the template, and it carries no container and no service: nothing in it can reach past the
// transport's own decisions. It is not the board (boardView): the two documents share the class
// vocabulary of the design layer and nothing else.
type workflowView struct {
	// Types are the configured types, as the selector offers them and the list shows them.
	Types []workflowTypeOption

	// AskType is true when the request named NO type: the page lists them and asks which one.
	AskType bool

	// Creating is true when the page is the NEW type form the Owner opened by naming a type
	// nobody configured (S6): the same editor, over an empty configuration, with the marker that
	// tells the save this submission means to create. It is set for the Owner only — the mode
	// opens the editable form, and a reader who may not edit gets no editor to open — and it
	// authorizes nothing either: the write authority is still the use case's.
	Creating bool

	// CannotEdit is true for every viewer that is not the Owner: an admin reads the
	// configuration and never edits it (RF6: the Owner defines the workflow), so the page says
	// so and renders the read-only tables instead of a form the use case would refuse.
	CannotEdit bool

	// Notice is the sentence the page shows above the list: the use case's own when it refused
	// the read — a blank type, a type nobody configured — or, in the create mode, the one thing
	// this transport could not accept from the form it rendered (a missing name, a name already
	// in the list). Empty when there is nothing to say.
	Notice string

	// Config is the selected type's configured pipeline, or nil when no type was read.
	Config *workflowConfigView
}

// workflowTypeOption is one offered type: the name the other tools address and the size of its
// pipeline (dto.TicketTypeSummary).
type workflowTypeOption struct {
	Name            string
	DefaultAreaName string
	InitialState    string
	StateCount      int
	Selected        bool
}

// workflowConfigView is one type's pipeline: the two facts that name it and the two lists it is
// made of. The same value feeds the admin's read-only tables and the Owner's form, so the two
// cannot show different configurations.
type workflowConfigView struct {
	TypeName        string
	InitialState    string
	DefaultAreaName string
	States          []workflowStateRow
	Transitions     []workflowTransitionRow
}

// workflowStateRow is one state of the pipeline. Deadline is the page's text — the hours of the
// declared deadline, or the literal for a state that declares none — and DeadlineHours is the
// form's raw value, which must echo exactly what the domain stores.
type workflowStateRow struct {
	Name     string
	Deadline string
	OnEnter  bool
	OnExit   bool

	// DeadlineHours is the editable echo: the declared hours as digits, or empty for a state
	// without a deadline. It is NOT Deadline: the table reads "48 h" and the input has to
	// round-trip "48", or a save would rewrite a value the person never touched.
	DeadlineHours string
}

// workflowTransitionRow is one valid state change with the two rules RF6 attaches to it.
type workflowTransitionRow struct {
	From       string
	To         string
	MinRole    string
	RoundRobin bool
}

// workflowNoDeadlineLabel is how a state without a deadline reads in a table. The literal has one
// owner because two readers need it: the stored configuration's label and the cell a rebuilt row
// echoes.
const workflowNoDeadlineLabel = "sin deadline"

// deadlineLabel is how a state's optional deadline reads: the hours it declares, or the literal
// for a state without one. The domain keeps the value optional (StateConfig.DeadlineHours) and
// the page must not render an empty cell where a reader expects an answer.
func deadlineLabel(hours *int) string {
	if hours == nil {
		return workflowNoDeadlineLabel
	}
	return strconv.Itoa(*hours) + " h"
}

// deadlineHoursValue is the form's echo of the same optional value: the hours as digits, or the
// empty string for a state that declares no deadline.
func deadlineHoursValue(hours *int) string {
	if hours == nil {
		return ""
	}
	return strconv.Itoa(*hours)
}

// workflowConfigViewOf maps the stored aggregate onto the page. It decides nothing: the order is
// the database's (declaration order) and every rule shown was already applied by the use cases.
func workflowConfigViewOf(result dto.WorkflowConfigResult) *workflowConfigView {
	states := make([]workflowStateRow, 0, len(result.Config.States))
	for _, state := range result.Config.States {
		states = append(states, workflowStateRow{
			Name:          state.Name,
			Deadline:      deadlineLabel(state.DeadlineHours),
			DeadlineHours: deadlineHoursValue(state.DeadlineHours),
			OnEnter:       state.OnEnterAlert,
			OnExit:        state.OnExitAlert,
		})
	}

	transitions := make([]workflowTransitionRow, 0, len(result.Config.Transitions))
	for _, transition := range result.Config.Transitions {
		transitions = append(transitions, workflowTransitionRow{
			From:       transition.From,
			To:         transition.To,
			MinRole:    string(transition.MinRole),
			RoundRobin: transition.RoundRobin,
		})
	}

	return &workflowConfigView{
		TypeName:        result.Config.TypeName,
		InitialState:    result.Config.InitialState,
		DefaultAreaName: result.DefaultAreaName,
		States:          states,
		Transitions:     transitions,
	}
}

// handleWorkflows answers the ONE route of the editor, and the METHOD decides which half of it
// runs: POST is the save, GET is the document.
//
// The method is checked INSIDE the handler and never as two mux patterns (`GET /workflows` plus
// `POST /workflows`): a refusal has to be a Spanish document that names every method the route
// accepts, and ServeMux's own 405 is a bare English line. That is also why the refusal below
// declares both methods — a PUT or a DELETE is answered with `Allow: POST, GET`, not with the
// half of the route a pattern happened to match.
func (h *Handler) handleWorkflows(w http.ResponseWriter, r *http.Request, session sessionState) {
	if r.Method == http.MethodPost {
		h.handleSaveWorkflow(w, r, session)
		return
	}
	if r.Method != http.MethodGet {
		h.methodNotAllowed(w, http.MethodPost, http.MethodGet)
		return
	}

	// The document's order is the board's:
	//
	//  1. the session: without one, the login;
	//  2. the caller, whose ROLE is read from the rows on every request, and the owner/admin
	//     gate. A staff member — or an account that may no longer act — answers the login
	//     exactly like an account that may not act, because there is nothing to tell apart for
	//     the person;
	//  3. the reads and the status mapped from their answers, which is showWorkflows.
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller de los workflows: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	// owner and admin read the configuration; staff operates the pipeline without configuring
	// it, so the page it may not open answers as an account that may not act.
	if !ok || !caller.Role.CanManageWorkflows() {
		redirectToLogin(w, r)
		return
	}

	query := r.URL.Query()
	h.showWorkflows(w, r, caller, workflowQuery{
		Type: strings.TrimSpace(query.Get(queryWorkflowType)),
		Ask:  !query.Has(queryWorkflowType),
		// The create mode is the OWNER's, and the role is what decides it here: the mode opens
		// the editor, so an admin who carries the marker is answered with the ordinary read of
		// that name — which is exactly the truth of a type nobody configured (the use case says
		// so in its own sentence) and never a form the save would refuse.
		Create: query.Has(queryWorkflowCreate) && caller.Role == auth.RoleOwner,
	}, "")
}

// workflowQuery is what the editor's GET asked for, after the transport read it: the type the
// request named (blank included, because the use case answers a blank name in its own words),
// whether it named no type at all — the selector's first paint — and whether it asked to CREATE
// that name instead of reading it.
type workflowQuery struct {
	Type   string
	Ask    bool
	Create bool
}

// workflowTypeOptions is the selector's model: every configured type, with the one the request
// asked about marked. It decides nothing — the size and the initial state are the read's.
func workflowTypeOptions(listed dto.TicketTypeListResult, selected string) []workflowTypeOption {
	options := make([]workflowTypeOption, 0, len(listed.Types))
	for _, summary := range listed.Types {
		options = append(options, workflowTypeOption{
			Name:            summary.Name,
			DefaultAreaName: summary.DefaultAreaName,
			InitialState:    summary.InitialState,
			StateCount:      summary.StateCount,
			Selected:        summary.Name == selected,
		})
	}
	return options
}

// withWorkflowBlankRows is the editor's form model: the rows the page renders plus the ONE blank
// row of each table that lets a person type a new state or transition without a script.
//
// The blank row belongs to the MODEL and never to the template, because an add or a remove is an
// ordinary submission that rebuilds this same table from the form: the page has to render exactly
// the rows it was given, or the row a person is filling in would be duplicated and then lost.
func withWorkflowBlankRows(config *workflowConfigView) *workflowConfigView {
	config.States = append(config.States, workflowStateRow{})
	config.Transitions = append(config.Transitions, workflowTransitionRow{})
	return config
}

// workflowNewConfigView is the DRAFT of a type nobody configured: the name the request asked to
// create and no rows at all. The blank row of each table comes from withWorkflowBlankRows, the
// same one the editor already renders for a stored configuration — the new type is typed into the
// very machinery that edits an existing one, which is the whole point of not shaping a second
// form.
func workflowNewConfigView(typeName string) *workflowConfigView {
	return &workflowConfigView{TypeName: typeName}
}

// prepareWorkflowCreate fills the NEW type form (S6), or refuses to open it.
//
// The two refusals are this transport's and each has its reason:
//
//   - A blank name never becomes a type: the use case would refuse it too, in its own sentence,
//     but the person is typing a NAME here, not a configuration, and the page can say so at the
//     step where it is wrong.
//   - A name that is already configured is REFUSED, never opened as a new type: the person asked to
//     DEFINE a type and one already carries that name, so the answer is the way to the type they
//     asked about — the selector opens it as the edit it is. The save would refuse it too (the
//     create-only write's UNIQUE INSERT), but a form whose save can only fail is not a form worth
//     opening.
//
// Both refusals leave the FIRST PAINT on the page (the list, the selector and the create form), so
// the person can pick the existing type or type another name, and neither has read or written
// anything.
func (h *Handler) prepareWorkflowCreate(view *workflowView, listed dto.TicketTypeListResult, typeName string) {
	name := strings.TrimSpace(typeName)
	switch {
	case name == "":
		view.AskType = true
		view.Notice = msgWorkflowCreateNameMissing
	case workflowTypeNamed(listed, name):
		view.AskType = true
		view.Notice = fmt.Sprintf(msgWorkflowCreateTypeExists, name)
	default:
		view.Config = withWorkflowBlankRows(workflowNewConfigView(name))
	}
}

// workflowTypeNamed reports whether a configured type already carries that name. The comparison is
// byte-exact and after a trim, which is the identity the store uses for a type name (a config is
// looked up by its own name): "consulta" and "Consulta" are two different types there, so they
// are two different names here, and the collision check must not be stricter than the write it
// guards.
func workflowTypeNamed(listed dto.TicketTypeListResult, name string) bool {
	name = strings.TrimSpace(name)
	for _, summary := range listed.Types {
		if summary.Name == name {
			return true
		}
	}
	return false
}

// showWorkflows reads the document's two sources and renders it: the discovery read behind the
// selector, and — when the request named a type — that type's configured pipeline.
//
// alert is the sentence of a save this request already ran but could not park in a flash (see
// workflowRedirect). It is never set by the GET, whose sentence comes from the cookie.
func (h *Handler) showWorkflows(w http.ResponseWriter, r *http.Request, caller auth.Caller, query workflowQuery, alert string) {
	view := &workflowView{
		AskType:    query.Ask,
		Creating:   query.Create,
		CannotEdit: caller.Role != auth.RoleOwner,
	}

	listed, err := h.deps.Workflow.Types.Execute(r.Context(), caller)
	if err != nil {
		if !h.workflowNoticeOr500(w, view, "no se pudo listar los tipos de ticket", err) {
			return
		}
		// Advisory R2-001 of S2's review: the discovery read was REFUSED, so there is no list
		// to build a selector from. The page ends here — the notice is its whole answer — and
		// no configuration is read behind a list nobody could choose from. Building the selector
		// from the zero-value answer would render "no types" under a notice that says the list
		// failed, which is two answers to one question.
		h.renderWorkflowsPage(w, r, view, alert)
		return
	}

	view.Types = workflowTypeOptions(listed, query.Type)

	// The NEW type form (S6) reads NO configuration: nobody configured that name yet, and asking
	// the store for it would answer "no existe el tipo" to the person who is in the middle of
	// defining it. Its two refusals are this transport's, because neither reaches a use case.
	if query.Create {
		h.prepareWorkflowCreate(view, listed, query.Type)
		h.renderWorkflowsPage(w, r, view, alert)
		return
	}

	// Advisory R2-002 of S2's review: the read happens for ONE reason, and it is named. The old
	// `!AskType && Notice == ""` coupled two unrelated things — the request naming no type, and
	// "a notice is on the page" — so any failure path added above could skip a read that should
	// have run. A refused discovery read returns above (R2-001), so the only condition left is
	// the request's own question.
	//
	// A request that names no type is the selector's first paint: the list and the question. One
	// that names a type — even a blank one, which the use case refuses in its own words — asks
	// the read, so the page shows exactly what the use case answered.
	if !query.Ask {
		result, err := h.deps.Workflow.Config.Execute(r.Context(), caller, query.Type)
		if err != nil {
			if !h.workflowNoticeOr500(w, view, "no se pudo leer la configuración del workflow", err) {
				return
			}
		} else {
			view.Config = workflowConfigViewOf(result)
			// The blank row an editor needs to type a new state or transition into exists only
			// where the form is: a read-only reader is shown the stored pipeline and nothing else.
			if !view.CannotEdit {
				view.Config = withWorkflowBlankRows(view.Config)
			}
		}
	}

	h.renderWorkflowsPage(w, r, view, alert)
}

// renderWorkflowsPage writes the document: the flash a previous request parked and, when a save
// could not park one, the sentence of THIS request.
//
// Both are taken/written BEFORE the body: a Set-Cookie after WriteHeader is ignored, and the
// deletion of a flash must travel with the very body that shows it (B5).
func (h *Handler) renderWorkflowsPage(w http.ResponseWriter, r *http.Request, view *workflowView, alert string) {
	// The flash of a PREVIOUS load is collected only when this response does not carry its own
	// notice: the two never share the page (renderBoardPage makes the same choice), because one
	// belongs to the load before and the other to this one.
	flash := ""
	if alert == "" {
		flash = h.takeFlashSentence(w, r)
	}

	// The token is minted after the reads and before the body is written: the forms of this
	// document repeat it, and a Set-Cookie written after WriteHeader is ignored.
	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		log.Printf("panel: no se pudo emitir el token CSRF de los workflows: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, http.StatusOK, templateWorkflows, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
		Flash:      flash,
		Alert:      alert,
		Workflow:   view,
	})
}

// workflowNoticeOr500 maps a failed read onto this page's answer and reports whether the request
// can still render. A *domain.SemanticError is the business answer — "no existe el tipo de ticket
// 'x'", "indicá el tipo de ticket cuya configuración querés ver" — and becomes the page's notice
// with the sentence the use case wrote, never a copy of it here (B5: the sentence has one owner).
// Anything else is the store failing: the panel's generic 500.
func (h *Handler) workflowNoticeOr500(w http.ResponseWriter, view *workflowView, what string, err error) bool {
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		view.Notice = semantic.Message()
		return true
	}
	log.Printf("panel: %s: %v", what, err)
	h.renderError(w, http.StatusInternalServerError, msgInternal)
	return false
}

// --- the save and the row controls (S3a, S3b) ------------------------------

// handleSaveWorkflow answers POST /workflows, and it is a DISPATCHER: the form's hidden `accion`
// field says which of the form's five buttons sent it.
//
// The prologue is the board's POST prologue, unchanged, and it is reused rather than copied
// (beginBoardAction): the session first, because "sin sesión → 303 /login" holds for every POST
// of the panel; the double-submit token second, BEFORE any use case, so a request without it
// cannot read, write or disclose anything (B1: "403 sin efectos"); the caller last, whose role
// the store answers. EVERY action below goes through it, the row controls included: each of them
// echoes submitted content back, and the prologue is what makes that echo a panel document and
// not a reflection.
//
// There is NO second role gate anywhere below. The write is the Owner's, and the refusal — "solo
// el Owner puede configurar los workflows del negocio." — is usecase.SaveWorkflowConfig's own
// sentence: a copy of the rule here would be the second owner of a decision that already exists
// one layer in (L32), and the page shows the sentence verbatim.
//
// A submission that names no action — or one this route does not have — is a malformed submission and
// not a method problem: the verb is the one the route accepts, so it answers this same document (200)
// with the panel's sentence and executes and reads NOTHING. The 405 stays for a verb the route does
// not accept (T5's open R3-001, the same defect the catalog screen had).
func (h *Handler) handleSaveWorkflow(w http.ResponseWriter, r *http.Request, session sessionState) {
	// The method is already POST: handleWorkflows dispatched here on it. beginBoardAction
	// re-checks it (its own prologue starts with requireMethod) and that check is what keeps the
	// order identical to the board's four actions instead of nearly identical.
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}

	action, row, ok := workflowFormAction(r.PostForm)
	if !ok {
		h.showWorkflowSentence(w, r, caller, msgWorkflowRowNotApplicable)
		return
	}
	switch action {
	case actionSaveWorkflow:
		h.saveWorkflowConfiguration(w, r, caller)
	case actionAddWorkflowState, actionAddWorkflowTransition, actionRemoveWorkflowState, actionRemoveWorkflowTransition:
		h.rerenderWorkflowRows(w, r, caller, action, row)
	default:
		h.showWorkflowSentence(w, r, caller, msgUnknownAction)
	}
}

// showWorkflowSentence renders the editor's document with a sentence and NO read: it is the answer to a
// submission that named no action of this route.
//
// It is deliberately the one document path of this file that skips the type list. A submission nobody
// can attribute asked no question about a type, so reading the configuration (or even the discovery
// list) would answer something the person did not ask, and a selector built from a zero-value read
// would look like a different answer to the same page. The sentence is the whole response, the shape a
// refused read takes (R2-001).
func (h *Handler) showWorkflowSentence(w http.ResponseWriter, r *http.Request, caller auth.Caller, sentence string) {
	h.renderWorkflowsPage(w, r, &workflowView{CannotEdit: caller.Role != auth.RoleOwner}, sentence)
}

// workflowCreateCollision is the PRE-READ of the NEW type mode: it answers the sentence when the name
// the form carries is already configured, so the person is told at the step where they typed it.
//
// It is NOT the barrier, and this file must not treat it as one. A read cannot be the barrier: the
// type may be created between this check and the write (a second tab, a Hermes call, the same person
// twice), and the create would then arrive at the save with a name that already exists. The barrier is
// the create-only write (usecase.SaveWorkflowConfig.Create → the store's pure INSERT on a UNIQUE
// name), which refuses instead of replacing — backlog row R1-create-collision-toctou. Both answer the
// SAME sentence, from one owner.
//
// The comparison is workflowTypeNamed's — the store's own identity for a type name — so the pre-read
// can never be stricter than the write that is the authority, and never looser either.
//
// A discovery read the use case REFUSES is answered with its sentence and no write: the panel
// still learned nothing it could check against, and guessing is the one thing this mode must not
// do. Anything else is a store that cannot answer, which is the panel's plain 500.
func (h *Handler) workflowCreateCollision(ctx context.Context, caller auth.Caller, typeName string) (string, error) {
	listed, err := h.deps.Workflow.Types.Execute(ctx, caller)
	if err != nil {
		var semantic *domain.SemanticError
		if errors.As(err, &semantic) {
			return semantic.Message(), nil
		}
		return "", err
	}
	if workflowTypeNamed(listed, typeName) {
		return fmt.Sprintf(msgWorkflowCreateTypeExists, strings.TrimSpace(typeName)), nil
	}
	return "", nil
}

// saveWorkflowConfiguration is RF6's whole-configuration save (S3a), unchanged in its order: the
// transport reads the form, the use case decides, the answer becomes a status.
//
// The successful answer follows B1 — a 303 back to the same type with the transport's
// confirmation, Post/Redirect/Get after a real write — and a broken store is still the 500 that
// is never disguised as a redirect. What changed in S3b is the two REJECTIONS: they no longer
// redirect with a flash, because a redirect throws away every row the person typed. They render
// the document (200) around those rows with the sentence above them.
func (h *Handler) saveWorkflowConfiguration(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	input, refusal := workflowConfigInputFromForm(r.PostForm)
	if refusal != "" {
		// The form could not be READ, so nothing reached the use case and nothing was written.
		// The sentence is this transport's own (no workflow rule was consulted) and it is shown
		// over the rows the lenient reading could rebuild.
		h.showWorkflowRejection(w, r, caller, refusal)
		return
	}

	// The NEW type mode's own pre-read (S6), which tells the person at the step where they typed the
	// name. The BARRIER is below, in the write: this read can be stale, and the create-only write is
	// what makes a stale one harmless instead of destructive.
	//
	// Only a create reads the list: the edit path below reaches the use case with the reads it has
	// always made, and nothing more.
	creating := workflowFormIsCreate(r.PostForm)
	if creating {
		sentence, err := h.workflowCreateCollision(r.Context(), caller, input.TypeName)
		if err != nil {
			log.Printf("panel: no se pudo verificar el tipo nuevo del workflow: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		if sentence != "" {
			h.showWorkflowRejection(w, r, caller, sentence)
			return
		}
	}

	// The write authority is the use case's ON PURPOSE: it re-asserts the Owner rule, resolves
	// the area and validates the whole configuration in one transaction, and its refusal is the
	// sentence the page shows. handleAssignTicket (board.go) follows the same panel convention —
	// the transport maps, the use case decides — so this is the house rule, not an omission.
	//
	// WHICH write is the mode's, and it is the whole point of the row this fixes: a create goes to the
	// create-ONLY save, whose pure INSERT refuses a name that was taken after the pre-read instead of
	// replacing the pipeline somebody just defined.
	result, err := h.workflowSave(r.Context(), caller, input, creating)
	if err != nil {
		var semantic *domain.SemanticError
		if errors.As(err, &semantic) {
			// Nothing was written: the domain's Validate runs before the first read and the
			// write is one transaction. The rows come back with the use case's sentence.
			h.showWorkflowRejection(w, r, caller, semantic.Message())
			return
		}
		log.Printf("panel: no se pudo guardar la configuración del workflow: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	// The result's type name, not the input's: the use case answers the canonical name the database
	// now holds, and it is the one the redirect reopens.
	h.workflowRedirect(w, r, caller, result.Config.TypeName, msgOperationDone)
}

// workflowSave is the write a save submission means: the create-ONLY save for a submission that
// carries the NEW type marker, the create-or-replace save for an edit.
//
// The distinction is the submission's own marker and it authorizes nothing — the write authority is
// still the use case's — but it is what keeps a create from reaching a write that REPLACES: a name
// taken between this page's read and this write must end in a refusal, never in somebody else's
// pipeline being overwritten.
func (h *Handler) workflowSave(ctx context.Context, caller auth.Caller, input dto.WorkflowConfigInput, creating bool) (dto.WorkflowConfigResult, error) {
	if creating {
		return h.deps.Workflow.Save.Create(ctx, caller, input)
	}
	return h.deps.Workflow.Save.Execute(ctx, caller, input)
}

// rerenderWorkflowRows answers the editor's row controls: `+ agregar estado`,
// `+ agregar transición` and the per-row `quitar`. Each one rebuilds the page from the submitted
// fields, adds or drops ONE row, and saves nothing — the write only ever happens on `guardar`.
//
// A body whose columns do not line up is answered with the misaligned-table sentence and left
// untouched: this path must never guess which cell was meant, and never index past the end of a
// column. Removing a row the table does not have is the same refusal, for the same reason.
func (h *Handler) rerenderWorkflowRows(w http.ResponseWriter, r *http.Request, caller auth.Caller, action, row string) {
	rows, refusal := workflowRowsFromForm(r.PostForm)
	if refusal != "" {
		h.showWorkflowSubmission(w, r, caller, rows, refusal)
		return
	}

	switch action {
	case actionAddWorkflowState:
		// At the cap the table already holds every row it may render, so the affordance cannot
		// add one: the page keeps the rows it has and says which limit it hit.
		if len(rows.States) >= maxWorkflowFormStates {
			h.showWorkflowSubmission(w, r, caller, rows, fmt.Sprintf(msgWorkflowStatesOverLimit, domain.MaxWorkflowStates))
			return
		}
		rows.States = append(rows.States, workflowStateRow{})
	case actionAddWorkflowTransition:
		if len(rows.Transitions) >= maxWorkflowFormTransitions {
			h.showWorkflowSubmission(w, r, caller, rows, fmt.Sprintf(msgWorkflowTransitionsOverLimit, domain.MaxWorkflowTransitions))
			return
		}
		rows.Transitions = append(rows.Transitions, workflowTransitionRow{})
	case actionRemoveWorkflowState:
		index, ok := workflowRowIndex(row, len(rows.States))
		if !ok {
			h.showWorkflowSubmission(w, r, caller, rows, msgWorkflowStateFieldsMisaligned)
			return
		}
		rows.States = append(rows.States[:index], rows.States[index+1:]...)
	case actionRemoveWorkflowTransition:
		index, ok := workflowRowIndex(row, len(rows.Transitions))
		if !ok {
			h.showWorkflowSubmission(w, r, caller, rows, msgWorkflowTransitionFieldsMisaligned)
			return
		}
		rows.Transitions = append(rows.Transitions[:index], rows.Transitions[index+1:]...)
	}

	h.showWorkflowSubmission(w, r, caller, rows, "")
}

// showWorkflowRejection is the answer to a save this request refused — the form it could not read,
// or the *domain.SemanticError the use case answered: the rows the person submitted and the
// sentence, rebuilt leniently from the very body that was refused.
func (h *Handler) showWorkflowRejection(w http.ResponseWriter, r *http.Request, caller auth.Caller, sentence string) {
	rows, _ := workflowRowsFromForm(r.PostForm)
	h.showWorkflowSubmission(w, r, caller, rows, sentence)
}

// showWorkflowSubmission renders the document around the rows THIS request submitted. It is the
// page a rejection returns to and the page a row control answers with; it saves nothing.
//
// The rows are not the store's: they are the submission, read leniently (workflowRowsFromForm),
// so an invalid deadline, a blank name or a half-filled row survives exactly as it was typed. The
// configuration is deliberately NOT read here — the person would then be looking at the database
// instead of their own work — and that is also why a refused selector read only adds its notice
// instead of replacing the page (the read page's R2-001 rule covers content that came FROM the
// store; this content did not).
//
// What the page renders is decided from caller.Role and authorizes nothing: the Owner gets the
// editable form, every other admitted reader gets the read-only tables and the sentence that says
// the Owner is the one who edits. The write authority stays where S3a put it — in the use case.
//
// rows is nil when the body could not be read at all (a column that does not line up, a checkbox
// naming a row that does not exist, a table over the domain's cap): there is then no table to
// render, and the sentence is the page's whole answer — the same shape a refused read takes.
func (h *Handler) showWorkflowSubmission(w http.ResponseWriter, r *http.Request, caller auth.Caller, rows *workflowFormRows, sentence string) {
	view := &workflowView{
		CannotEdit: caller.Role != auth.RoleOwner,
		// The page that answers a submission keeps the SHAPE of the submission, exactly as it
		// keeps its rows: a create that was refused comes back as a create, with the marker still
		// on its form, so the second attempt is decided by the same rule — the create-only write —
		// instead of quietly becoming the replacement the first one was stopped from being. The role
		// is asked again for the same reason every other rendering decision asks it: the marker
		// opens the editor, and there is no editor to open for a reader who may not edit.
		Creating: workflowFormIsCreate(r.PostForm) && caller.Role == auth.RoleOwner,
	}
	// The selector's selection is the type the submission NAMED, and it survives having no rows:
	// an unreadable table cannot be rendered, but it is still a submission about one type, and
	// `selected = ""` silently stopped pointing at the type the person had open (backlog row
	// R3-002 of review-dba424551b9930f6). The name is trimmed exactly as the read path trims the
	// query, so the selector compares the identity the store uses.
	selected := strings.TrimSpace(r.PostForm.Get(queryWorkflowType))
	if rows != nil {
		view.Config = workflowConfigViewFromRows(rows)
		selected = view.Config.TypeName
	}

	listed, err := h.deps.Workflow.Types.Execute(r.Context(), caller)
	if err != nil {
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			log.Printf("panel: no se pudo listar los tipos de ticket: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		view.Notice = semantic.Message()
	} else {
		view.Types = workflowTypeOptions(listed, selected)
	}

	h.renderWorkflowsPage(w, r, view, sentence)
}

// workflowFormAction reads a submission's ACTION and, for a removal, the ROW it targets.
//
// A submit button carries exactly ONE name/value pair, so a rendered "quitar" cannot send
// `accion=quitar_estado` AND `fila=3` at once: the row rides inside the one value the button does
// send (`accion=quitar_estado:3`). Both shapes are read — the pair across two fields is the
// contract, and a hand-written body still sends it that way — and only a removal reads a row.
//
// A save or an add that carries a row (either shape) is NOT silently treated as the action it names:
// the row is refused (ok=false) and the handler answers the panel's sentence without reading or
// writing anything, because ignoring it made one contract mean two things (R3-003).
func workflowFormAction(form url.Values) (action, row string, ok bool) {
	action, row, _ = strings.Cut(strings.TrimSpace(form.Get(formWorkflowAction)), ":")
	action = strings.TrimSpace(action)
	row = strings.TrimSpace(row)
	if action == actionRemoveWorkflowState || action == actionRemoveWorkflowTransition {
		if row == "" {
			row = strings.TrimSpace(form.Get(formWorkflowRow))
		}
		return action, row, true
	}
	if row != "" || strings.TrimSpace(form.Get(formWorkflowRow)) != "" {
		return action, "", false
	}
	return action, "", true
}

// workflowFormIsCreate reads the marker of the editor's NEW type form (S6). Any non-empty value
// counts: the marker says WHICH form the submission came from — a browser submits "1", a body
// composed by hand may say anything — and it authorizes nothing, because the write authority is
// still the use case's. What it buys is the collision check, which is a READING of the form and
// belongs to the layer that rendered it.
func workflowFormIsCreate(form url.Values) bool {
	return strings.TrimSpace(form.Get(queryWorkflowCreate)) != ""
}

// workflowRowIndex reads a removal's target: an index of THIS table, or nothing. A row the table
// does not have is refused, never bounded into a neighbour's row.
func workflowRowIndex(raw string, rows int) (int, bool) {
	index, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || index < 0 || index >= rows {
		return 0, false
	}
	return index, true
}

// workflowRedirect is the editor's Post/Redirect/Get for a save that WROTE something, the board's
// shape: the flash (a token, never the text) is parked first, because a Set-Cookie after the
// redirect's WriteHeader is ignored, and the location reopens the type the save was about so the
// person reads the configuration as the database now holds it.
//
// Only a real write comes through here. A rejection renders the document instead
// (showWorkflowSubmission), because a redirect to the stored configuration would discard every
// row the person had just typed.
//
// A store that cannot mint does NOT lose the confirmation (rider R1-flash-claim-loss-on-mint-
// failure): it is rendered on the document this request answers instead, read exactly the way the
// GET reads it, with the same sentence in the page's own notice slot.
func (h *Handler) workflowRedirect(w http.ResponseWriter, r *http.Request, caller auth.Caller, typeName, sentence string) {
	if h.setFlashText(w, r, sentence) {
		seeOther(w, r, workflowsLocation(typeName))
		return
	}
	h.showWorkflows(w, r, caller, workflowQuery{Type: typeName, Ask: typeName == ""}, sentence)
}

// workflowsLocation is the document of one type. The name is user data — it can carry spaces, a
// quote or an accent — so it travels escaped; an empty name is the selector's first paint.
func workflowsLocation(typeName string) string {
	if typeName == "" {
		return pathWorkflows
	}
	query := url.Values{}
	query.Set(queryWorkflowType, typeName)
	return pathWorkflows + "?" + query.Encode()
}

// workflowFormRows is the LENIENT reading of the editor's two tables: exactly the rows the person
// submitted, in their own order and with their own text, so a page can be rebuilt around them.
//
// It is NOT dto.WorkflowConfigInput and deliberately not. That carrier is the STRICT reading a
// save takes (workflowConfigInputFromForm), and the two must never converge: a page that had
// already validated the work would tell the person their edit was understood when the use case
// never saw it. Here an unparsable deadline, a blank name and the blank trailing row are all
// kept, because all three are what the person is looking at.
type workflowFormRows struct {
	TypeName        string
	DefaultAreaName string
	InitialState    string
	States          []workflowStateRow
	Transitions     []workflowTransitionRow
}

// workflowRowsFromForm rebuilds the page's rows from the submitted fields.
//
// It decides only what the TRANSPORT cannot read, never what a workflow may be:
//
//   - a table whose columns do not line up with its anchor column (the states' names, the
//     transitions' origin) is answered with the misaligned-table sentence, and the rows are still
//     returned — padded where a column sent fewer values — so the person sees the work they just
//     did instead of an empty table. Each value keeps the position it was submitted at: nothing
//     is re-ordered and nothing is inferred.
//   - a checkbox that names a row the table does not have, or a table over the domain's cap, has
//     no page to render: nil rows and the sentence, never an unbounded table and never an index
//     past the end of a column.
//
// The scalar fields (type, area, initial state) cross exactly as submitted, blank included: the
// form's job is to carry them, and the domain's to judge them.
func workflowRowsFromForm(form url.Values) (*workflowFormRows, string) {
	rows := &workflowFormRows{
		TypeName:        form.Get(queryWorkflowType),
		DefaultAreaName: form.Get(formWorkflowArea),
		InitialState:    form.Get(formWorkflowInitial),
	}

	names, deadlines := form[formStateName], form[formStateDeadline]
	stateCount := workflowTableRows(names, deadlines)
	if stateCount > maxWorkflowFormStates {
		return nil, fmt.Sprintf(msgWorkflowStatesOverLimit, domain.MaxWorkflowStates)
	}
	onEnter, aligned := workflowCheckedRows(form[formStateOnEnter], stateCount)
	if !aligned {
		return nil, msgWorkflowStateFieldsMisaligned
	}
	onExit, aligned := workflowCheckedRows(form[formStateOnExit], stateCount)
	if !aligned {
		return nil, msgWorkflowStateFieldsMisaligned
	}

	refusal := ""
	if len(deadlines) != len(names) {
		refusal = msgWorkflowStateFieldsMisaligned
	}
	for index := 0; index < stateCount; index++ {
		hours := workflowCell(deadlines, index)
		rows.States = append(rows.States, workflowStateRow{
			Name:          workflowCell(names, index),
			Deadline:      workflowTypedDeadline(hours),
			DeadlineHours: hours,
			OnEnter:       onEnter[index],
			OnExit:        onExit[index],
		})
	}

	from, to, roles := form[formTransitionFrom], form[formTransitionTo], form[formTransitionRole]
	transitionCount := workflowTableRows(from, to, roles)
	if transitionCount > maxWorkflowFormTransitions {
		return nil, fmt.Sprintf(msgWorkflowTransitionsOverLimit, domain.MaxWorkflowTransitions)
	}
	roundRobin, aligned := workflowCheckedRows(form[formTransitionRoundRobin], transitionCount)
	if !aligned {
		return nil, msgWorkflowTransitionFieldsMisaligned
	}
	if len(to) != len(from) || len(roles) != len(from) {
		if refusal == "" {
			refusal = msgWorkflowTransitionFieldsMisaligned
		}
	}
	for index := 0; index < transitionCount; index++ {
		rows.Transitions = append(rows.Transitions, workflowTransitionRow{
			From:       workflowCell(from, index),
			To:         workflowCell(to, index),
			MinRole:    workflowCell(roles, index),
			RoundRobin: roundRobin[index],
		})
	}

	return rows, refusal
}

// workflowConfigViewFromRows is the draft the page renders: the submitted rows, in their own
// order, with the scalars the form carried. It applies no rule and drops nothing.
func workflowConfigViewFromRows(rows *workflowFormRows) *workflowConfigView {
	return &workflowConfigView{
		TypeName:        rows.TypeName,
		InitialState:    rows.InitialState,
		DefaultAreaName: rows.DefaultAreaName,
		States:          rows.States,
		Transitions:     rows.Transitions,
	}
}

// workflowTableRows is how many rows a submitted table has: the longest of its columns. A
// browser-submitted table lines up by construction, so this is only longer than the anchor column
// for a body composed by hand — and even then every value keeps its own position.
func workflowTableRows(columns ...[]string) int {
	rows := 0
	for _, column := range columns {
		if len(column) > rows {
			rows = len(column)
		}
	}
	return rows
}

// workflowCell is one cell of a rebuilt row: the value that column carries at that index, or the
// empty string when this request did not send that many. It never indexes past the end of a
// column: a hand-crafted body is a shape to survive, not to panic on.
func workflowCell(column []string, index int) string {
	if index < 0 || index >= len(column) {
		return ""
	}
	return column[index]
}

// workflowTypedDeadline is how a deadline cell reads in a rebuilt READ-ONLY table: the very text
// the person wrote. It is not parsed here on purpose — a page that echoes a typo back has to show
// the typo — and an empty cell reads as the literal the read-only table already uses.
func workflowTypedDeadline(raw string) string {
	if raw == "" {
		return workflowNoDeadlineLabel
	}
	return raw
}

// workflowConfigInputFromForm maps the editor's form onto the carrier the save use case takes.
//
// It decides FOUR things, and each one is about the FORM rather than about a workflow:
//
//   - A row that carries nothing at all is not a row. The document always renders one empty
//     state row and one empty transition row so a person can add, and a browser submits them
//     empty; dropping them is what makes the form usable. A row that carries anything is left
//     for the domain to judge, even when what it carries is a blank name — that rejection has an
//     owner already.
//   - The repeated fields must line up by index: a row missing one of its text fields cannot be
//     read, and guessing which one was meant is worse than refusing.
//   - A deadline is hours: a value that is not an integer, or one below zero, never reaches the
//     domain. Zero is NOT refused here — "mayor que cero" is a workflow rule and the domain owns
//     it, together with its ceiling.
//   - The list sizes stay under the domain's caps, so an oversized form answers one sentence
//     instead of starting a validation pass over thousands of rows.
//
// Everything else — the names, their uniqueness, the initial state, no self-loop, the role
// vocabulary, the transitions of a state nobody declares — is WorkflowConfig.Validate() inside
// the use case (RF6). Nothing here trims, normalizes or re-checks one of those: the values cross
// exactly as the person wrote them.
//
// The answer on a refusal still carries the scalar fields (the type, the area, the initial
// state), because the caller's redirect has to reopen the type the form was about.
func workflowConfigInputFromForm(form url.Values) (dto.WorkflowConfigInput, string) {
	input := dto.WorkflowConfigInput{
		TypeName:        form.Get(queryWorkflowType),
		DefaultAreaName: form.Get(formWorkflowArea),
		InitialState:    form.Get(formWorkflowInitial),
	}

	names := form[formStateName]
	deadlines := form[formStateDeadline]
	if len(deadlines) != len(names) {
		return input, msgWorkflowStateFieldsMisaligned
	}
	if len(names) > domain.MaxWorkflowStates {
		return input, fmt.Sprintf(msgWorkflowStatesOverLimit, domain.MaxWorkflowStates)
	}
	onEnter, aligned := workflowCheckedRows(form[formStateOnEnter], len(names))
	if !aligned {
		return input, msgWorkflowStateFieldsMisaligned
	}
	onExit, aligned := workflowCheckedRows(form[formStateOnExit], len(names))
	if !aligned {
		return input, msgWorkflowStateFieldsMisaligned
	}

	for index, name := range names {
		rawDeadline := deadlines[index]
		if name == "" && rawDeadline == "" && !onEnter[index] && !onExit[index] {
			continue
		}
		hours, refusal := workflowDeadlineHours(rawDeadline)
		if refusal != "" {
			return input, refusal
		}
		input.States = append(input.States, dto.WorkflowStateInput{
			Name:          name,
			DeadlineHours: hours,
			OnEnterAlert:  onEnter[index],
			OnExitAlert:   onExit[index],
		})
	}

	from := form[formTransitionFrom]
	to := form[formTransitionTo]
	roles := form[formTransitionRole]
	if len(to) != len(from) || len(roles) != len(from) {
		return input, msgWorkflowTransitionFieldsMisaligned
	}
	if len(from) > domain.MaxWorkflowTransitions {
		return input, fmt.Sprintf(msgWorkflowTransitionsOverLimit, domain.MaxWorkflowTransitions)
	}
	roundRobin, aligned := workflowCheckedRows(form[formTransitionRoundRobin], len(from))
	if !aligned {
		return input, msgWorkflowTransitionFieldsMisaligned
	}

	for index := range from {
		if from[index] == "" && to[index] == "" && roles[index] == "" && !roundRobin[index] {
			continue
		}
		input.Transitions = append(input.Transitions, dto.WorkflowTransitionInput{
			From:       from[index],
			To:         to[index],
			MinRole:    roles[index],
			RoundRobin: roundRobin[index],
		})
	}

	return input, ""
}

// workflowCheckedRows reads one checkbox column as the set of row indexes it marks. A checkbox is
// submitted only when it is checked, so its VALUE is the row's index — the one encoding that
// keeps a repeated checkbox aligned with the text columns of its own row. A value that is not an
// index of this table is a form the transport refuses (aligned=false).
func workflowCheckedRows(values []string, rows int) (map[int]bool, bool) {
	checked := make(map[int]bool, len(values))
	for _, value := range values {
		index, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || index < 0 || index >= rows {
			return nil, false
		}
		checked[index] = true
	}
	return checked, true
}

// workflowDeadlineHours reads one deadline cell. Empty is the domain's "no deadline"; anything
// that is not a non-negative integer is a typo, and the sentence that says so is the transport's
// (the number never becomes a workflow, so no domain rule was skipped).
func workflowDeadlineHours(raw string) (*int, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil, ""
	}
	hours, err := strconv.Atoi(value)
	if err != nil || hours < 0 {
		return nil, msgWorkflowDeadlineInvalid
	}
	return &hours, ""
}
