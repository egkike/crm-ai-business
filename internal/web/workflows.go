package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the READ side of the workflow editor (odd/tasks/internal-panel.md, T5 S2): the
// document at /workflows that shows one ticket type's configured pipeline as read-only tables,
// plus the selector that chooses which type to look at.
//
// The boundaries that shape it, because each one is easy to move by accident:
//
//   - Nothing here decides a business question. Which types exist, what a config holds, whether
//     a caller may configure it: all of it is the use cases' (RF6), re-asserted in every one of
//     them. The transport maps a query to a read and an answer to a status.
//
//   - NO write path and NO editable control. S3 adds the form and the save; this slice renders
//     what the database holds, so a person can read the pipeline before anything can change it.
//
//   - The page is for the OWNER and the ADMIN. The role gate here is
//     auth.Role.CanManageWorkflows (owner and admin) because that is what SEEING the
//     configuration takes; the SAVE is Owner-only (usecase.SaveWorkflowConfig) and will need a
//     gate of its own, never this one.
//
//   - Every semantic rejection — a blank type, a type nobody configured — is shown as this
//     page's notice, in the use case's own sentence. A broken store is the one 500, exactly like
//     the board (S-C2's rule).

// pathWorkflows is the editor's document, and queryWorkflowType is the `tipo` field of its
// selector: a GET form, because reading a configuration changes nothing.
const (
	pathWorkflows = "/workflows"

	queryWorkflowType = "tipo"
)

// The ports the read side consumes: the narrow view of each use case, declared here so the
// panel's tests exercise the transport and never a use case's own suite (the precedent is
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
)

// WorkflowDependencies is the editor's wiring. Both fields are required and validated at
// composition: a page missing one could only fail on the request that needed it.
type WorkflowDependencies struct {
	// Config is the read of one type's configured pipeline.
	Config WorkflowConfigReader

	// Types is the read that lists the configured types, so the selector can offer them.
	Types TicketTypeLister
}

// validate refuses a partial editor, one missing port per message.
func (d *WorkflowDependencies) validate() error {
	switch {
	case d.Config == nil:
		return errors.New("panel web: se requiere la lectura de la configuración de workflows")
	case d.Types == nil:
		return errors.New("panel web: se requiere el listado de tipos de ticket")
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
	// so instead of offering a control that would be refused.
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

// workflowConfigView is one type's pipeline as the tables render it: the two facts that name it
// and the two lists it is made of.
type workflowConfigView struct {
	TypeName        string
	InitialState    string
	DefaultAreaName string
	States          []workflowStateRow
	Transitions     []workflowTransitionRow
}

// workflowStateRow is one state of the pipeline. Deadline is already the page's text: the hours
// of the declared deadline, or the literal for a state that declares none.
type workflowStateRow struct {
	Name     string
	Deadline string
	OnEnter  bool
	OnExit   bool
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

// workflowConfigViewOf maps the stored aggregate onto the page. It decides nothing: the order is
// the database's (declaration order) and every rule shown was already applied by the use cases.
func workflowConfigViewOf(result dto.WorkflowConfigResult) *workflowConfigView {
	states := make([]workflowStateRow, 0, len(result.Config.States))
	for _, state := range result.Config.States {
		states = append(states, workflowStateRow{
			Name:     state.Name,
			Deadline: deadlineLabel(state.DeadlineHours),
			OnEnter:  state.OnEnterAlert,
			OnExit:   state.OnExitAlert,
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

// handleWorkflows answers GET /workflows: the type selector, the list of configured types and —
// when the request names one — that type's pipeline as read-only tables.
//
// The order is the contract, and it is the board's:
//
//  1. the method, INSIDE the handler (never a `GET /workflows` pattern): a refusal has to be a
//     Spanish document, and ServeMux's own 405 is a bare English line;
//  2. the session: without one, the login;
//  3. the caller, whose ROLE is read from the rows on every request, and the owner/admin gate.
//     A staff member — or an account that may no longer act — answers the login exactly like an
//     account that may not act, because there is nothing to tell apart for the person;
//  4. the reads, and the status mapped from their answers: a semantic rejection is the notice of
//     a 200 (the sentence is the use case's), a broken store is the 500.
func (h *Handler) handleWorkflows(w http.ResponseWriter, r *http.Request, session sessionState) {
	if !h.requireMethod(w, r, http.MethodGet) {
		return
	}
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

	view := &workflowView{CannotEdit: caller.Role != auth.RoleOwner}

	listed, err := h.deps.Workflow.Types.Execute(r.Context(), caller)
	if err != nil {
		if !h.workflowNoticeOr500(w, view, "no se pudo listar los tipos de ticket", err) {
			return
		}
	}

	query := r.URL.Query()
	selected := strings.TrimSpace(query.Get(queryWorkflowType))
	view.AskType = !query.Has(queryWorkflowType)

	for _, summary := range listed.Types {
		view.Types = append(view.Types, workflowTypeOption{
			Name:            summary.Name,
			DefaultAreaName: summary.DefaultAreaName,
			InitialState:    summary.InitialState,
			StateCount:      summary.StateCount,
			Selected:        summary.Name == selected,
		})
	}

	// A request that names no type is the selector's first paint: the list and the question.
	// One that names a type — even a blank one, which the use case refuses in its own words —
	// asks the read, so the page shows exactly what the use case answered.
	if !view.AskType && view.Notice == "" {
		result, err := h.deps.Workflow.Config.Execute(r.Context(), caller, selected)
		if err != nil {
			if !h.workflowNoticeOr500(w, view, "no se pudo leer la configuración del workflow", err) {
				return
			}
		} else {
			view.Config = workflowConfigViewOf(result)
		}
	}

	// The token is minted BEFORE the body is written (S3's form will repeat it) and after the
	// reads: a Set-Cookie written after WriteHeader is ignored.
	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		log.Printf("panel: no se pudo emitir el token CSRF de los workflows: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, http.StatusOK, templateWorkflows, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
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
