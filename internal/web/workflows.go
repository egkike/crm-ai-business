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
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the workflow editor (odd/tasks/internal-panel.md, T5): the document at
// /workflows — one ticket type's configured pipeline, plus the selector that chooses which type
// to look at — and, from S3a, the form that SAVES that configuration.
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
//     refuses — is the use case's own sentence: the page's notice for a read, the flash for a
//     save. A broken store is the one 500, exactly like the board (S-C2's rule), and it is never
//     disguised as a redirect.
//
//   - A rejected save does NOT echo the submitted rows back: the person lands on the STORED
//     configuration and re-enters what they typed. That is the accepted limitation of this
//     slice; rendering the rejection over a re-populated form is the "+ agregar/quitar fila"
//     unit's page (S3b), not a second shape here.

// pathWorkflows is the editor's document, and queryWorkflowType is the `tipo` field of its
// selector: a GET form, because reading a configuration changes nothing.
const (
	pathWorkflows = "/workflows"

	queryWorkflowType = "tipo"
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

	// The two caps are the DOMAIN's (MaxWorkflowStates, MaxWorkflowTransitions) and are
	// formatted into the sentence: the figure has one owner, and a literal here would drift the
	// day the domain raises it.
	msgWorkflowStatesOverLimit      = "el workflow declara más estados de los que el panel acepta (máximo %d)."
	msgWorkflowTransitionsOverLimit = "el workflow declara más transiciones de las que el panel acepta (máximo %d)."
)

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
	WorkflowConfigSaver interface {
		Execute(ctx context.Context, caller auth.Caller, input dto.WorkflowConfigInput) (dto.WorkflowConfigResult, error)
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

	// CannotEdit is true for every viewer that is not the Owner: an admin reads the
	// configuration and never edits it (RF6: the Owner defines the workflow), so the page says
	// so and renders the read-only tables instead of a form the use case would refuse.
	CannotEdit bool

	// Notice is the use case's own sentence when it refused the read — a blank type, a type
	// nobody configured — rendered above the list. Empty when there is nothing to say.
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

// deadlineLabel is how a state's optional deadline reads: the hours it declares, or the literal
// for a state without one. The domain keeps the value optional (StateConfig.DeadlineHours) and
// the page must not render an empty cell where a reader expects an answer.
func deadlineLabel(hours *int) string {
	if hours == nil {
		return "sin deadline"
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
	h.showWorkflows(w, r, caller, strings.TrimSpace(query.Get(queryWorkflowType)), !query.Has(queryWorkflowType), "")
}

// showWorkflows reads the document's two sources and renders it: the discovery read behind the
// selector, and — when the request named a type — that type's configured pipeline.
//
// alert is the sentence of a save this request already ran but could not park in a flash (see
// workflowRedirect). It is never set by the GET, whose sentence comes from the cookie.
func (h *Handler) showWorkflows(w http.ResponseWriter, r *http.Request, caller auth.Caller, selected string, asksNoType bool, alert string) {
	view := &workflowView{
		AskType:    asksNoType,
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

	for _, summary := range listed.Types {
		view.Types = append(view.Types, workflowTypeOption{
			Name:            summary.Name,
			DefaultAreaName: summary.DefaultAreaName,
			InitialState:    summary.InitialState,
			StateCount:      summary.StateCount,
			Selected:        summary.Name == selected,
		})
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
	if !asksNoType {
		result, err := h.deps.Workflow.Config.Execute(r.Context(), caller, selected)
		if err != nil {
			if !h.workflowNoticeOr500(w, view, "no se pudo leer la configuración del workflow", err) {
				return
			}
		} else {
			view.Config = workflowConfigViewOf(result)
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

// --- the save (S3a) --------------------------------------------------------

// handleSaveWorkflow answers POST /workflows: RF6's whole-configuration save.
//
// The prologue is the board's POST prologue, unchanged, and it is reused rather than copied
// (beginBoardAction): the session first, because "sin sesión → 303 /login" holds for every POST
// of the panel; the double-submit token second, BEFORE any use case, so a request without it
// cannot read, write or disclose anything (B1: "403 sin efectos"); the caller last, whose role
// the store answers.
//
// There is NO second role gate after it. The write is the Owner's, and the refusal — "solo el
// Owner puede configurar los workflows del negocio." — is usecase.SaveWorkflowConfig's own
// sentence: a copy of the rule here would be the second owner of a decision that already exists
// one layer in (L32), and the page shows the sentence verbatim.
//
// The answer follows B1: a save is a 303 back to the same type with the transport's
// confirmation, a *domain.SemanticError is the same 303 with the use case's sentence (nothing
// was written — the domain's Validate runs before the first read and the write is one
// transaction), and a broken store is the 500 that is never disguised as a redirect.
//
// Accepted limitation of this slice: a refused save does not echo the submitted rows back. The
// person reopens the STORED configuration and re-enters what they typed; a form that returns the
// rejection with the rows intact needs the add/remove-row affordance (S3b), because a
// re-populated table a person cannot edit is worse than the plain stored one.
func (h *Handler) handleSaveWorkflow(w http.ResponseWriter, r *http.Request, session sessionState) {
	// The method is already POST: handleWorkflows dispatched here on it. beginBoardAction
	// re-checks it (its own prologue starts with requireMethod) and that check is what keeps the
	// order identical to the board's four actions instead of nearly identical.
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}

	input, refusal := workflowConfigInputFromForm(r.PostForm)
	if refusal != "" {
		// The form could not be READ, so nothing reached the use case and nothing was written.
		// The sentence is this transport's own (the workflow rules are not consulted), and the
		// answer is the panel's refusal shape: 303 back to the document with the sentence.
		h.workflowRedirect(w, r, caller, input.TypeName, refusal)
		return
	}

	result, err := h.deps.Workflow.Save.Execute(r.Context(), caller, input)
	if err != nil {
		var semantic *domain.SemanticError
		if errors.As(err, &semantic) {
			h.workflowRedirect(w, r, caller, input.TypeName, semantic.Message())
			return
		}
		log.Printf("panel: no se pudo guardar la configuración del workflow: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	// The result's type name, not the input's: the save is a create-or-replace and the use case
	// answers the canonical name the database now holds.
	h.workflowRedirect(w, r, caller, result.Config.TypeName, msgOperationDone)
}

// workflowRedirect is the editor's Post/Redirect/Get, the board's shape: the flash (a token,
// never the text) is parked first, because a Set-Cookie after the redirect's WriteHeader is
// ignored, and the location reopens the type the save was about so the person reads the
// configuration as the database now holds it.
//
// A store that cannot mint does NOT lose the sentence (rider R1-flash-claim-loss-on-mint-
// failure): it is rendered on the document this request answers instead, read exactly the way
// the GET reads it, with the same sentence in the page's own notice slot.
func (h *Handler) workflowRedirect(w http.ResponseWriter, r *http.Request, caller auth.Caller, typeName, sentence string) {
	if h.setFlashText(w, r, sentence) {
		seeOther(w, r, workflowsLocation(typeName))
		return
	}
	h.showWorkflows(w, r, caller, typeName, typeName == "", sentence)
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
