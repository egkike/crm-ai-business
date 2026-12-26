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

// This file is the board of tickets (odd/tasks/internal-panel.md, B1-B8): the one document at
// `/` with its filters, its count and its pagination, the four POSTs that act on a ticket
// (transicionar, comentar, tomar, asignar), and the single-ticket document at `/tickets/{id}`
// (S4 of T5) where the transition is CHOSEN from the transitions the server already offers.
//
// The boundaries that shape it, because each one is easy to move by accident:
//
//   - Nothing here decides a business question. Who may act, what a transition does, who is
//     allowed to run it, whether a ticket is visible, whether a note is legal on a closed
//     conversation: all of it is the use cases', re-asserted in every one of them
//     (AGENTS.md boundary contract 1). The transport maps a form to a command and an answer to
//     a status.
//   - NO SQL. The four actions write through the use cases only; this package imports no
//     database package at all (TestThePanelNeverImportsSQL pins it).
//   - Every semantic rejection is the SAME 303 back to the board plus the use case's sentence in
//     the flash (B1), never a 500 and never a bare error page. A store failure is the one 500,
//     and it is never disguised as a redirect (S-C2's rule).
//   - The filters travel with the action, so the person returns to the view they were reading
//     (B1). They travel in the `f_*` hidden fields, because `state` is ALSO the target state of
//     a transition: one name cannot be both the action and the view it came from.
//   - B6's confirmation is carried by the FORM's `confirm=1` and decided by the SERVER: whether
//     a transition owes a confirmation is the `Notifies` flag the detail read computes from the
//     ticket's type configuration (never a `type`/`from` field of a form, which a client could
//     choose).

// The routes of B1. The wildcard names the ticket segment instead of a hand-written URL parse:
// a path that is not one of these is not a route at all and falls to the document handler's
// Spanish 404.
const (
	pathTicketTransition = "/tickets/{id}/transicion"
	pathTicketComment    = "/tickets/{id}/comentario"
	pathTicketTake       = "/tickets/{id}/tomar"
	pathTicketAssign     = "/tickets/{id}/asignar"

	// pathTicketDetail is the single-ticket document (S4 of T5, closing backlog
	// R3-board-transition-as-a-text-field): the page whose transition form is a `select` of the
	// transitions the server already offers for THIS ticket and this caller, because here the
	// detail is read for one row instead of one per row of the board.
	pathTicketDetail = "/tickets/{id}"

	// pathTicketID is the wildcard's name, read with r.PathValue.
	pathTicketID = "id"
)

// B3's query keys and B4's page size.
const (
	queryArea          = "area"
	queryState         = "state"
	queryAssignee      = "assignee"
	queryIncludeClosed = "include_closed"
	queryPage          = "page"

	// boardPageSize is B4's fixed page size: 25, not a parameter. A page size a request could
	// choose is a way to pull the whole board into one response.
	boardPageSize = 25

	// maxBoardPage bounds the page a query may name. It is not a product limit: it keeps the
	// offset arithmetic exact (page*boardPageSize can overflow an int on a hand-edited URL) and
	// every page above it is far beyond the end of any board, where B4 already fixes the answer
	// as an empty board with its header.
	maxBoardPage = 1_000_000

	// assigneeNone is B3's literal for the unassigned pool.
	assigneeNone = "none"

	// includeClosedYes is B3's literal for "include the closed conversations".
	includeClosedYes = "1"
)

// The form fields of the four actions and of the view they came from.
const (
	formFieldState   = "state"
	formFieldConfirm = "confirm"
	formFieldNote    = "text"
	formFieldAccount = "account"

	// The `f_*` fields carry the filter of the view the form was rendered in. They are the
	// board's query keys (B3) with a prefix, and location() puts them back in the URL.
	formFilterArea          = "f_area"
	formFilterState         = "f_state"
	formFilterAssignee      = "f_assignee"
	formFilterIncludeClosed = "f_include_closed"
	formFilterPage          = "f_page"

	// confirmYes is B6's hidden value: the second POST of a transition that notifies.
	confirmYes = "1"
)

// The panel's copy for the one state the TRANSPORT decides on the board's actions: the target
// state a form submitted is not one the detail offers. Every other rejection is the use case's
// own sentence and is never restated here (B1, B5).
const (
	// msgTransitionUnavailable answers a transition the detail does not offer — the target is not
	// among the transitions of the ticket's current state (a stale board, or a hand-written
	// form). Executing it would be an unconfirmed action: the detail is what makes B6's gate
	// trustworthy, so a target outside it is refused before the use case is called at all.
	// msgTransitionEmpty answers a submission that names no target. The detail read IS the gate,
	// so this sentence exists before it is consulted (rider R1-transition-empty-state-skips-
	// detail-gate): leaving the field blank is not a transition.
	msgTransitionEmpty       = "elegí el estado al que querés mover el ticket."
	msgTransitionUnavailable = "ese cambio de estado ya no está disponible para el ticket: volvé a leer el board e intentá de nuevo."
)

// The ports the board consumes: the narrow view of each use case, declared here so the panel's
// tests exercise the transport and never a use case's own suite (the precedent is
// LoginAuthenticator in handler.go).
type (
	// BoardLister is B3/B4's read: one filtered page plus the total of the same predicate.
	BoardLister interface {
		Execute(ctx context.Context, caller auth.Caller, query dto.TicketQuery) (dto.TicketListResult, error)
	}

	// BoardDetailReader resolves ONE ticket with the listing's visibility rule and answers the
	// transitions its type declares from the current state, each with B6's Notifies flag.
	BoardDetailReader interface {
		Execute(ctx context.Context, caller auth.Caller, ticketID string) (dto.BoardTicketDetail, error)
	}

	// TicketTransitioner is the transition use case (RF5/RF6): the role per transition and the
	// configured pipeline are its decisions.
	TicketTransitioner interface {
		Execute(ctx context.Context, caller auth.Caller, cmd dto.TransitionCommand) (dto.TransitionTicketResult, error)
	}

	// TicketCommenter appends a note to the ticket's audited history.
	TicketCommenter interface {
		Execute(ctx context.Context, caller auth.Caller, note dto.TicketNote) (dto.TicketNoteResult, error)
	}

	// TicketTaker is the self-assignment of RF9:486. It carries no account, so the assignee is
	// always the caller — which is why the board's "tomar" cannot assign to a third party.
	TicketTaker interface {
		Execute(ctx context.Context, caller auth.Caller, cmd dto.TakeCommand) (dto.TicketAssignmentResult, error)
	}

	// TicketAssigner hands a ticket to an internal active account (B2: owner and admin only).
	TicketAssigner interface {
		Execute(ctx context.Context, caller auth.Caller, cmd dto.AssignCommand) (dto.TicketAssignmentResult, error)
	}

	// AccountStandingReader answers the panel's identity question about the account a session
	// belongs to: does the row exist, is it active, and which role does it carry. It is the narrow
	// read owned by the accounts adapter (domain.AccountStandingReader), no longer borrowed from the
	// assignment precondition's read, and the panel needs exactly those three facts to build the
	// caller of a session.
	AccountStandingReader interface {
		AccountStanding(ctx context.Context, accountID string) (domain.AccountStanding, error)
	}

	// AreaDirectory answers the board's area list: the filter's options and the name of the area
	// each ticket sits in. It is the narrow read of domain.AreaStore the panel consumes.
	AreaDirectory interface {
		ListAreas(ctx context.Context) ([]domain.Area, error)
	}

	// AssigneeNameDirectory answers the display name of the accounts a page of tickets ALREADY names,
	// so the board and the ticket detail show a person instead of an account UUID.
	//
	// It is NOT the team listing and it does not resolve the CALLER: BoardDependencies.Accounts answers
	// the identity of a session (existence, role, active flag) through the accounts adapter's own
	// narrow standing read. This port is domain.AccountNameReader — the narrow read that answers names
	// for the ids it is given and cannot be used to enumerate the team, which matters because the board
	// is read by staff too, while RF16's team listing is Owner and Admin only.
	AssigneeNameDirectory interface {
		AccountDisplayNames(ctx context.Context, accountIDs []string) (map[string]string, error)
	}
)

// BoardDependencies is the board's wiring. Every field is required and validated at
// composition: a board missing one could only fail on the request that needed it.
type BoardDependencies struct {
	// List is the filtered read of the board (B3/B4).
	List BoardLister

	// Detail is the one-ticket read that B6's confirmation gate consumes.
	Detail BoardDetailReader

	// Transition, Comment, Take and Assign are B2's four actions.
	Transition TicketTransitioner
	Comment    TicketCommenter
	Take       TicketTaker
	Assign     TicketAssigner

	// Accounts resolves the caller of an authenticated session (the session carries the account
	// id, never a role: the role is always read from the database).
	Accounts AccountStandingReader

	// Areas renders the area filter and the area column.
	Areas AreaDirectory

	// AssigneeNames renders the assignee column: the display name of the account a ticket is
	// assigned to, resolved for the ids the page already carries.
	AssigneeNames AssigneeNameDirectory
}

// validate refuses a partial board, one missing port per message.
func (d *BoardDependencies) validate() error {
	switch {
	case d.List == nil:
		return errors.New("panel web: se requiere el listado de tickets del board")
	case d.Detail == nil:
		return errors.New("panel web: se requiere el detalle del ticket para confirmar las transiciones")
	case d.Transition == nil:
		return errors.New("panel web: se requiere el caso de uso de transición de tickets")
	case d.Comment == nil:
		return errors.New("panel web: se requiere el caso de uso de notas de tickets")
	case d.Take == nil:
		return errors.New("panel web: se requiere el caso de uso de tomar tickets")
	case d.Assign == nil:
		return errors.New("panel web: se requiere el caso de uso de asignar tickets")
	case d.Accounts == nil:
		return errors.New("panel web: se requiere la lectura de cuentas del board")
	case d.Areas == nil:
		return errors.New("panel web: se requiere la lectura de áreas del board")
	case d.AssigneeNames == nil:
		return errors.New("panel web: se requiere la lectura de los nombres de las cuentas del board")
	}
	return nil
}

// --- the filter (B3 + B4) --------------------------------------------------

// boardFilters is the state of one board view: the four narrowing values of B3 plus the page of
// B4. The zero value is "every open ticket, first page".
type boardFilters struct {
	// Area is B3's `area`: the internal UUID of an area, or empty.
	Area string

	// State is B3's `state`: a state NAME, or empty. A name no type declares matches no row —
	// it is not an error (B3).
	State string

	// Assignee is B3's `assignee`: an account id, the literal `none`, or empty.
	Assignee string

	// IncludeClosed is B3's `include_closed=1`: include the closed conversations.
	IncludeClosed bool

	// Page is B4's 1-based page.
	Page int
}

// boardFiltersFromQuery reads B3's keys out of the URL. A hand-edited value is never an error
// (B3: "un valor que no existe no es un error"): an unknown area, state or account simply
// matches no row, and a nonsense page is the first one.
func boardFiltersFromQuery(query url.Values) boardFilters {
	return boardFilters{
		Area:          strings.TrimSpace(query.Get(queryArea)),
		State:         strings.TrimSpace(query.Get(queryState)),
		Assignee:      strings.TrimSpace(query.Get(queryAssignee)),
		IncludeClosed: query.Get(queryIncludeClosed) == includeClosedYes,
		Page:          boardPage(query.Get(queryPage)),
	}
}

// boardFiltersFromForm reads the view back out of an action form's `f_*` fields, so the 303
// lands the person on the page they were reading (B1).
func boardFiltersFromForm(r *http.Request) boardFilters {
	return boardFilters{
		Area:          strings.TrimSpace(r.PostForm.Get(formFilterArea)),
		State:         strings.TrimSpace(r.PostForm.Get(formFilterState)),
		Assignee:      strings.TrimSpace(r.PostForm.Get(formFilterAssignee)),
		IncludeClosed: r.PostForm.Get(formFilterIncludeClosed) == includeClosedYes,
		Page:          boardPage(r.PostForm.Get(formFilterPage)),
	}
}

// boardPage parses B4's page. Anything that is not an integer of at least 1 is the first page:
// a page is a view, not an input to validate. It is capped (see maxBoardPage) so the offset it
// becomes is exact whatever the URL said.
func boardPage(value string) int {
	page, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || page < 1 {
		return 1
	}
	if page > maxBoardPage {
		return maxBoardPage
	}
	return page
}

// values is the filter as B3's query keys, so a link (the pagination, a removed chip) can be
// built from it.
func (f boardFilters) values() url.Values {
	query := url.Values{}
	if f.Area != "" {
		query.Set(queryArea, f.Area)
	}
	if f.State != "" {
		query.Set(queryState, f.State)
	}
	if f.Assignee != "" {
		query.Set(queryAssignee, f.Assignee)
	}
	if f.IncludeClosed {
		query.Set(queryIncludeClosed, includeClosedYes)
	}
	if f.Page > 1 {
		query.Set(queryPage, strconv.Itoa(f.Page))
	}
	return query
}

// location is the URL of this view. The board lives at `/`, so the filters are its only
// path-independent part.
func (f boardFilters) location() string {
	if encoded := f.values().Encode(); encoded != "" {
		return "/?" + encoded
	}
	return "/"
}

// Location is the same value as location(), under the exported name the templates resolve: B6's
// confirmation page and the ticket document both link back to the view with it, and a template
// cannot reach an unexported method. One owner, one URL.
func (f boardFilters) Location() string { return f.location() }

// DetailURL is the document of ONE ticket, opened with THIS view: the detail's forms repeat these
// filters, so the four actions land the person back on the page they were reading (B1).
func (f boardFilters) DetailURL(ticketID string) string {
	path := "/tickets/" + url.PathEscape(ticketID)
	if encoded := f.values().Encode(); encoded != "" {
		return path + "?" + encoded
	}
	return path
}

// Hidden is the filter as the action forms must repeat it: the `f_*` fields.
func (f boardFilters) Hidden() []boardField {
	fields := make([]boardField, 0, 5)
	if f.Area != "" {
		fields = append(fields, boardField{Name: formFilterArea, Value: f.Area})
	}
	if f.State != "" {
		fields = append(fields, boardField{Name: formFilterState, Value: f.State})
	}
	if f.Assignee != "" {
		fields = append(fields, boardField{Name: formFilterAssignee, Value: f.Assignee})
	}
	if f.IncludeClosed {
		fields = append(fields, boardField{Name: formFilterIncludeClosed, Value: includeClosedYes})
	}
	if f.Page > 1 {
		fields = append(fields, boardField{Name: formFilterPage, Value: strconv.Itoa(f.Page)})
	}
	return fields
}

// boardField is one hidden input of a form: a name and a value, already server-decided.
type boardField struct {
	Name  string
	Value string
}

// boardChip is one active filter and the URL of the same view without it. The chip removes
// exactly one narrowing, which is what makes it readable as a filter (D1's "chips removibles").
type boardChip struct {
	Label     string
	RemoveURL string
}

// chips enumerates the active filters, in the order B3 declares them.
//
// areaNames and assigneeNames are what turns a filter's ID into what a person reads: both columns
// are names on this page, and a chip is part of the page. An id neither read answered keeps the id
// the filter already carried — the same honest degradation the columns apply to an account or an
// area that no longer has a row.
func (f boardFilters) chips(areaNames map[string]string, assigneeNames map[string]string, viewerID string) []boardChip {
	chips := make([]boardChip, 0, 4)

	without := func(mutate func(*boardFilters)) string {
		copied := f
		copied.Page = 1
		mutate(&copied)
		return copied.location()
	}

	if f.Area != "" {
		label := f.Area
		if name := areaNames[f.Area]; name != "" {
			label = name
		}
		chips = append(chips, boardChip{Label: "área " + label, RemoveURL: without(func(b *boardFilters) { b.Area = "" })})
	}
	if f.State != "" {
		chips = append(chips, boardChip{Label: "estado " + f.State, RemoveURL: without(func(b *boardFilters) { b.State = "" })})
	}
	if f.Assignee != "" {
		chips = append(chips, boardChip{
			Label:     assigneeChipLabel(f.Assignee, assigneeNames, viewerID),
			RemoveURL: without(func(b *boardFilters) { b.Assignee = "" }),
		})
	}
	if f.IncludeClosed {
		chips = append(chips, boardChip{Label: "incluye cerrados", RemoveURL: without(func(b *boardFilters) { b.IncludeClosed = false })})
	}
	return chips
}

// assigneeChipLabel is the assignee filter as a person reads it. The two IDENTIFIERS of the
// unassigned pool and of the caller's own queue are not accounts and keep their own copy; any
// other value is an account id, and the chip shows the person that account is. An id the name read
// does not answer stays as the id — the same degradation the assignee column makes, and never a
// blank chip that would hide which filter is active.
func assigneeChipLabel(assignee string, assigneeNames map[string]string, viewerID string) string {
	switch assignee {
	case assigneeNone:
		return "sin asignar"
	case viewerID:
		return "asignados a mí"
	}
	if name := assigneeNames[assignee]; name != "" {
		return "asignado a " + name
	}
	return "asignado a " + assignee
}

// --- the view --------------------------------------------------------------

// boardView is everything the board's document renders. It is built by the handler and read by
// the template; it carries no container and no service, so nothing in it can reach past the
// transport's own decisions.
type boardView struct {
	// Filters is the view this page was read with.
	Filters boardFilters

	// Rows are the tickets of the page, most recently active first.
	Rows []boardRow

	// Total is how many tickets the SAME predicate matches (B4), never the page's length.
	Total int

	// Page and PageCount are B4's pagination, for the "página N de M" line.
	Page      int
	PageCount int

	// PrevURL and NextURL are empty when there is no such page.
	PrevURL string
	NextURL string

	// Chips are the active filters, each removable.
	Chips []boardChip

	// Areas are the filter's options, with the current one marked.
	Areas []boardAreaOption

	// CanAssign reports that the caller manages the business, so the row offers "asignar"
	// (B2: owner and admin only). It is a RENDER decision, never a control: the use case
	// re-asserts the role.
	CanAssign bool
}

// boardRow is one ticket of the page: the facts the table shows plus the two the actions need.
type boardRow struct {
	TicketID string
	State    string
	AreaName string

	// AssigneeID is the account the ticket is assigned to, and AssigneeName its display name as the
	// page resolves it. The name is empty when the read did not answer that account (an id with no
	// row, or a row with no name) and the template then shows the id it already had: an honest
	// fallback, never a blank cell.
	AssigneeID   string
	AssigneeName string
	IsMine       bool
	Unassigned   bool
	DeadlineAt   string
	UpdatedAt    string
	ClosedAt     string
}

// boardAreaOption is one option of the area filter.
type boardAreaOption struct {
	ID       string
	Name     string
	Selected bool
}

// boardConfirm is B6's confirmation state: the transition the person submitted, not executed,
// with the consequence named.
type boardConfirm struct {
	TicketID string
	From     string
	To       string
	Filters  boardFilters
}

// ticketView is what the single-ticket document renders (S4 of T5): the facts of ONE ticket, the
// transitions the SERVER offers for it, and the forms that act on it. It is built by the handler
// and read by the template, and it carries no container and no service.
type ticketView struct {
	// Found reports that the use case resolved the ticket for this caller. When it is false the
	// page carries the use case's own sentence and NOTHING else: B2 makes an invisible ticket
	// answer as a missing one, so there are no facts to show and no row to leak.
	Found bool

	// Notice is the use case's sentence when it refused the read. Empty on a found ticket.
	Notice string

	// TicketID is the internal UUID the four action forms post to.
	TicketID string

	// TypeName is the name of the ticket type (RF6), as the ticket stores it.
	TypeName string

	// State is the ticket's current state, the name its type declares.
	State string

	// AreaName is the name of the area the ticket sits in, resolved through the area read; empty
	// when the type declares no fixed area.
	AreaName string

	// AssigneeID, AssigneeName, IsMine and Unassigned are the assignee as the board already shows
	// it: the unassigned pool, "vos", the account's display name, or its id when the read did not
	// answer that account. AssigneeName empty keeps the id fallback honest.
	AssigneeID   string
	AssigneeName string
	IsMine       bool
	Unassigned   bool

	// DeadlineAt is the current state's deadline, or empty when it declares none. ClosedAt is when
	// the ticket reached a terminal state, and it is shown only when it is present.
	DeadlineAt string
	ClosedAt   string

	// Transitions are EXACTLY the ones the detail answered: the use case already filtered them by
	// the caller's role, so this page neither re-filters them nor adds a target of its own. The
	// select offers them and B6's confirmation still decides on the POST that follows.
	Transitions []ticketTransition

	// Filters is the board view this ticket was opened from, repeated by every form as its `f_*`
	// fields (B1).
	Filters boardFilters

	// CanAssign reports that the caller manages the business, so the page offers "asignar" (B2:
	// owner and admin only). It is a RENDER decision, never a control: the use case re-asserts
	// the role.
	CanAssign bool
}

// ticketTransition is one option of the detail's select: the destination state's NAME, which is
// the value the transition form submits back and the only thing the select needs.
type ticketTransition struct {
	State string
}

// --- the document (B1) -----------------------------------------------------

// renderBoard answers GET `/`: the filtered page, its count, its pagination and its actions.
func (h *Handler) renderBoard(w http.ResponseWriter, r *http.Request, session sessionState) {
	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller del board: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	if !ok {
		// The session resolved, but the account behind it may no longer act: same answer as an
		// unauthenticated document, because there is nothing to tell apart for the person.
		redirectToLogin(w, r)
		return
	}

	page, err := h.readBoard(r.Context(), caller, boardFiltersFromQuery(r.URL.Query()))
	if err != nil {
		// A broken store is not an empty board: a page that claims "0 tickets" over a failed
		// read is a lie the operator would act on. It is ALSO not the load that shows a flash,
		// which is why the token is taken below and not before: a take ahead of a read that
		// fails eats the sentence nobody saw (rider R3-001).
		log.Printf("panel: no se pudo leer el board: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	// Taken BEFORE rendering, and after the read succeeded: the deletion header must travel with
	// the very body that shows the sentence (B5), and a Set-Cookie written after WriteHeader is
	// ignored.
	flash := h.takeFlashSentence(w, r)

	h.renderBoardPage(w, r, page, flash, "")
}

// renderBoardPage renders one already-read board with its notices: the flash a previous action
// parked, or the sentence of the action that could not park one. They are never both set — a
// flash belongs to the previous request and an alert to this one — and neither carries text the
// transport invented for itself.
func (h *Handler) renderBoardPage(w http.ResponseWriter, r *http.Request, page *boardView, flash, alert string) {
	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		// The token is the field every action form repeats: without it the board is not
		// renderable, because every button would answer 403.
		log.Printf("panel: no se pudo emitir el token CSRF del board: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, http.StatusOK, templateBoard, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
		Flash:      flash,
		Alert:      alert,
		Board:      page,
	})
}

// renderBoardWithSentence renders the board that CARRIES the sentence of the action that just
// ran (rider R1-flash-claim-loss-on-mint-failure). The action already executed, so a redirect
// to a board with nothing on it would tell the person their operation produced nothing.
func (h *Handler) renderBoardWithSentence(w http.ResponseWriter, r *http.Request, caller auth.Caller, filters boardFilters, sentence string) {
	page, err := h.readBoard(r.Context(), caller, filters)
	if err != nil {
		// There is nothing left to be honest with: the store cannot announce the action it did
		// run. The log names both failures, because one of them is invisible in the response.
		log.Printf("panel: no se pudo leer el board para mostrar el aviso %q de la acción: %v", sentence, err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	h.renderBoardPage(w, r, page, "", sentence)
}

// readBoard reads one page of the board and assembles the view.
//
// The query travels with B3's filters and B4's page, and WITHOUT a visibility: that is derived
// from the caller inside the use case (visibilityFor), so the transport cannot widen or
// replace it. The filter COMPOSES with it (B3: "el filtro compone con la visibilidad, nunca la
// reemplaza").
func (h *Handler) readBoard(ctx context.Context, caller auth.Caller, filters boardFilters) (*boardView, error) {
	query := dto.TicketQuery{
		AreaID:        filters.Area,
		State:         filters.State,
		IncludeClosed: filters.IncludeClosed,
		Limit:         boardPageSize,
		Offset:        (filters.Page - 1) * boardPageSize,
	}
	// B3's one key with two meanings: the literal `none` is the unassigned pool, anything else
	// is an account id. They are mutually exclusive in the query, and one field can only be one
	// of them.
	if filters.Assignee == assigneeNone {
		query.UnassignedOnly = true
	} else {
		query.AssignedTo = filters.Assignee
	}

	result, err := h.deps.Board.List.Execute(ctx, caller, query)
	if err != nil {
		return nil, err
	}

	areas, err := h.deps.Board.Areas.ListAreas(ctx)
	if err != nil {
		// The area column and the area filter are both area NAMES; a board that renders UUIDs (or
		// an empty select) because the read failed would be showing a different board.
		return nil, err
	}
	areaNames := make(map[string]string, len(areas))
	options := make([]boardAreaOption, 0, len(areas))
	for _, area := range areas {
		areaNames[area.ID] = area.Name
		options = append(options, boardAreaOption{
			ID:       area.ID,
			Name:     area.Name,
			Selected: area.ID == filters.Area,
		})
	}

	rows := make([]boardRow, 0, len(result.Tickets))
	// The assignee column is a NAME (the id only when the read answers no such account): a board that
	// rendered UUIDs because this read failed would be showing a different board, exactly as the area
	// column would.
	//
	// The FILTER is resolved by the same read, and that is the whole point: it is an account id too,
	// and the account it names need not be on this page — a page past the last one, or a view with
	// none of that person's tickets. Resolving only the visible assignees left the chip printing the
	// raw id to a person (backlog row R3-assignee-filter-shows-uuid).
	ids := make([]string, 0, len(result.Tickets)+1)
	for _, ticket := range result.Tickets {
		ids = append(ids, ticket.Ticket.AssignedTo)
	}
	// The two filters whose chip is NOT a name are not read either: the unassigned pool and the
	// caller's own queue say "sin asignar" and "asignados a mí", so asking the store for them
	// would be a read whose answer nothing renders.
	if filters.Assignee != "" && filters.Assignee != assigneeNone && filters.Assignee != caller.ID {
		ids = append(ids, filters.Assignee)
	}
	assigneeNames, err := h.accountNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, ticket := range result.Tickets {
		rows = append(rows, boardRow{
			TicketID:     ticket.Ticket.ID,
			State:        string(ticket.Ticket.State),
			AreaName:     areaNames[ticket.Ticket.AreaID],
			AssigneeID:   ticket.Ticket.AssignedTo,
			AssigneeName: assigneeNames[ticket.Ticket.AssignedTo],
			IsMine:       ticket.Ticket.AssignedTo == caller.ID,
			Unassigned:   ticket.Ticket.AssignedTo == "",
			DeadlineAt:   ticket.Ticket.DeadlineAt,
			UpdatedAt:    ticket.Ticket.UpdatedAt,
			ClosedAt:     ticket.Ticket.ClosedAt,
		})
	}

	pageCount := 1
	if result.Total > 0 {
		pageCount = (result.Total + boardPageSize - 1) / boardPageSize
	}

	// The links keep every filter and move one page. A page past the end still renders (B4):
	// only the links disappear, which is how a person finds their way back.
	var prevURL, nextURL string
	if filters.Page > 1 {
		prevURL = withPage(filters, filters.Page-1)
	}
	if result.Total > filters.Page*boardPageSize {
		nextURL = withPage(filters, filters.Page+1)
	}

	return &boardView{
		Filters:   filters,
		Rows:      rows,
		Total:     result.Total,
		Page:      filters.Page,
		PageCount: pageCount,
		PrevURL:   prevURL,
		NextURL:   nextURL,
		Chips:     filters.chips(areaNames, assigneeNames, caller.ID),
		Areas:     options,
		CanAssign: caller.Role.CanManageWorkflows(),
	}, nil
}

// withPage is the same view one page away.
func withPage(filters boardFilters, page int) string {
	moved := filters
	moved.Page = page
	return moved.location()
}

// assigneeNames resolves the display name of every account the given tickets name, ONE read per page
// instead of one per row (accountNames holds the rules the read follows).
func (h *Handler) assigneeNames(ctx context.Context, tickets []dto.TicketView) (map[string]string, error) {
	ids := make([]string, 0, len(tickets))
	for _, ticket := range tickets {
		ids = append(ids, ticket.Ticket.AssignedTo)
	}
	return h.accountNames(ctx, ids)
}

// accountNames resolves the display name of the given accounts with ONE read.
//
// The ids are deduplicated and the unassigned pool contributes none, so a page of tickets nobody
// took asks the store nothing at all. An id the store does not answer stays absent from the map: the
// template then renders the id the page already had, which is the honest degradation for an account
// that was deleted after a ticket was assigned to it. A store failure is NOT degraded that way: it
// is the board's read failing, and the panel answers its one 500 (S-C2's rule) instead of quietly
// rendering UUIDs where names belong.
func (h *Handler) accountNames(ctx context.Context, ids []string) (map[string]string, error) {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return map[string]string{}, nil
	}

	names, err := h.deps.Board.AssigneeNames.AccountDisplayNames(ctx, unique)
	if err != nil {
		return nil, fmt.Errorf("panel: resolver el nombre de las cuentas asignadas: %w", err)
	}
	return names, nil
}

// panelCaller resolves the caller of an authenticated panel session.
//
// The panel's identity chain is NOT the channel's (§3.8: X-Caller-Id resolved per request by
// auth.CallerLookup, untouched by this file). A panel request is attributed to the account its
// SERVER-SIDE session row belongs to (C5), and the ROLE is read from the database on every
// request — never carried in the cookie, never remembered across requests — so deactivating an
// account or changing its role takes effect on the next request, which is what RF13 requires.
//
// A session whose account no longer stands — deleted, deactivated, or carrying a role this
// business does not grant the panel — answers ok=false: that request is unauthenticated, and
// the caller's answer is the login (never a 500, and never a downgraded role).
func (h *Handler) panelCaller(ctx context.Context, session sessionState) (auth.Caller, bool, error) {
	accountID := strings.TrimSpace(session.Session.AccountID)
	if !session.Active || accountID == "" {
		return auth.Caller{}, false, nil
	}

	standing, err := h.deps.Board.Accounts.AccountStanding(ctx, accountID)
	if err != nil {
		return auth.Caller{}, false, err
	}
	role := auth.Role(standing.Role)
	if !standing.Exists || !standing.Enabled || !role.IsInternal() {
		// An unrecognized role is not internal (auth.Role.IsInternal fails closed), so a corrupt
		// row cannot become a panel caller either.
		return auth.Caller{}, false, nil
	}
	return auth.Caller{ID: accountID, Role: role}, true, nil
}

// --- the single-ticket document (S4 of T5) -------------------------------

// renderTicket answers GET /tickets/{id}: ONE ticket, read through the existing detail use case
// and rendered with the forms that act on it.
//
// The authorization and the visibility are the USE CASE's (B2): the detail resolves the ticket
// with the LISTING's rule, so a ticket the caller cannot see answers the use case's not-found
// sentence.
//
// That rejection is a 404, and it is the SAME 404 for the ticket that does not exist and for the
// one that exists and cannot be seen. The two halves are one decision: the status has to mean
// something to a monitor, a cache or a proxy — "there is no such document" — so a screen that
// answers 200 with a notice leaves them unable to tell it from a page that was found; and it has
// to mean the SAME thing for both cases, because a different code for the invisible one would turn
// the status into an existence oracle, which is exactly what B2's indistinguishability forbids.
// The body is identical too, so nothing but the status distinguishes them from each other, and the
// status distinguishes neither. A broken store is the only 500, and the area read runs first so an
// area-store failure answers that same 500 for every id instead of an oracle (R1-detail-visibility-window-500).
func (h *Handler) renderTicket(w http.ResponseWriter, r *http.Request, caller auth.Caller, ticketID string) {
	filters := boardFiltersFromQuery(r.URL.Query())

	// The area read comes BEFORE the detail so an area-store failure cannot become an
	// existence/visibility oracle (backlog R1-detail-visibility-window-500): reading the
	// detail first made a visible ticket answer 500 while an invisible or missing id took
	// the early 404 before touching the areas read. Now every id answers the same 500 (same
	// status, same body) while the areas store is failing, and the detail is not consulted.
	areas, err := h.deps.Board.Areas.ListAreas(r.Context())
	if err != nil {
		// The area column is a NAME: a page that rendered a UUID (or "sin área") because the read
		// failed would be showing a different ticket.
		log.Printf("panel: no se pudieron leer las áreas del ticket %q: %v", ticketID, err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	detail, err := h.deps.Board.Detail.Execute(r.Context(), caller, ticketID)
	if err != nil {
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			// A broken store is not a missing ticket: it is the one 500, exactly as the board's
			// read answers it (S-C2's rule).
			log.Printf("panel: no se pudo leer el ticket %q: %v", ticketID, err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		// The only semantic rejections this read can answer are "no visible ticket carries that
		// id" and "no id at all" — the second one unreachable through this route, whose wildcard
		// names a non-empty segment. Both mean the same thing here: there is no document to show.
		h.renderTicketPage(w, r, &ticketView{Filters: filters, Notice: semantic.Message()}, http.StatusNotFound)
		return
	}

	// The assignee is a NAME too, resolved with the board's narrow read: an account the read does not
	// answer leaves AssigneeName empty and the page keeps the id it already had.
	assigneeNames, err := h.assigneeNames(r.Context(), []dto.TicketView{detail.Ticket})
	if err != nil {
		log.Printf("panel: no se pudieron resolver los nombres de las cuentas del ticket %q: %v", ticketID, err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.renderTicketPage(w, r, newTicketView(detail, areas, assigneeNames, caller, filters), http.StatusOK)
}

// newTicketView assembles the document from the one-ticket read. It decides nothing: the
// transitions are the ones the use case filtered, and the two render flags mirror the board's
// row (B2).
func newTicketView(detail dto.BoardTicketDetail, areas []domain.Area, assigneeNames map[string]string, caller auth.Caller, filters boardFilters) *ticketView {
	areaNames := make(map[string]string, len(areas))
	for _, area := range areas {
		areaNames[area.ID] = area.Name
	}

	ticket := detail.Ticket.Ticket
	transitions := make([]ticketTransition, 0, len(detail.Transitions))
	for _, transition := range detail.Transitions {
		transitions = append(transitions, ticketTransition{State: transition.State})
	}

	return &ticketView{
		Found:        true,
		TicketID:     ticket.ID,
		TypeName:     ticket.TicketType,
		State:        string(ticket.State),
		AreaName:     areaNames[ticket.AreaID],
		AssigneeID:   ticket.AssignedTo,
		AssigneeName: assigneeNames[ticket.AssignedTo],
		IsMine:       ticket.AssignedTo == caller.ID,
		Unassigned:   ticket.AssignedTo == "",
		DeadlineAt:   ticket.DeadlineAt,
		ClosedAt:     ticket.ClosedAt,
		Transitions:  transitions,
		Filters:      filters,
		CanAssign:    caller.Role.CanManageWorkflows(),
	}
}

// renderTicketPage renders one already-assembled ticket with the given status. It carries the CSRF
// token every one of its forms repeats (C6) and the filters of the board view it was opened from
// (B1).
//
// The status is a parameter because the same document answers a found ticket (200) and one that
// cannot be shown (404): the NOTICE is the only difference, and rendering it through this one path
// is what guarantees the two answers cannot drift apart.
func (h *Handler) renderTicketPage(w http.ResponseWriter, r *http.Request, view *ticketView, status int) {
	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		log.Printf("panel: no se pudo emitir el token CSRF del ticket: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, status, templateTicket, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
		Ticket:     view,
	})
}

// --- the four actions (B1 + B2 + B6) --------------------------------------

// beginBoardAction is the prologue the four POSTs share: the method, the session and the
// double-submit token, in B1's order.
//
// The session is answered first because B1 fixes "sin sesión → 303 /login" for every one of
// them, and only the authenticated column carries the 403. The token then comes BEFORE any use
// case — B1: "403 sin efectos, verificado antes de tocar cualquier caso de uso" — so a request
// without it cannot read, write or disclose anything.
func (h *Handler) beginBoardAction(w http.ResponseWriter, r *http.Request, session sessionState) (auth.Caller, bool) {
	if !h.requireMethod(w, r, http.MethodPost) {
		return auth.Caller{}, false
	}
	if !session.Active {
		redirectToLogin(w, r)
		return auth.Caller{}, false
	}
	if _, ok := h.verifyCSRF(r); !ok {
		// verifyCSRF parses the form, so every caller can read r.PostForm afterwards.
		h.renderError(w, http.StatusForbidden, msgCSRFRejected)
		return auth.Caller{}, false
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller de la acción: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return auth.Caller{}, false
	}
	if !ok {
		redirectToLogin(w, r)
		return auth.Caller{}, false
	}
	return caller, true
}

// handleTransitionTicket is POST /tickets/{id}/transicion: B6's double gate over the transition
// use case.
//
// The order is the contract:
//
//  1. the detail read resolves the ticket with the LISTING's visibility rule and answers the
//     transitions its type declares from the current state — filtered by the caller's role — so
//     an invisible ticket answers as a rejection and a transition the role cannot run is not
//     offered at all;
//  2. a target that is not one of them is REJECTED, never confirmed: the detail is what makes
//     the gate trustworthy, so a stale or hand-written form cannot reach the use case;
//  3. a target that notifies requires the second POST (`confirm=1`) and renders the
//     consequence instead of executing (B6);
//  4. otherwise — and on the second POST — the use case executes, and its answer is a 303 back
//     to the same view.
func (h *Handler) handleTransitionTicket(w http.ResponseWriter, r *http.Request, session sessionState) {
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}

	ticketID := r.PathValue(pathTicketID)
	filters := boardFiltersFromForm(r)
	target := strings.TrimSpace(r.PostForm.Get(formFieldState))

	// The detail is what makes the gate trustworthy, so a submission that names no target is
	// refused BEFORE it: skipping the read on an empty field made a blank form the way around
	// B6 (rider R1-transition-empty-state-skips-detail-gate, R3-002).
	if target == "" {
		h.boardRedirect(w, r, caller, filters, msgTransitionEmpty)
		return
	}

	detail, err := h.deps.Board.Detail.Execute(r.Context(), caller, ticketID)
	if err != nil {
		h.boardActionError(w, r, caller, filters, err)
		return
	}

	notifies, offered := transitionOffers(detail.Transitions, target)
	if !offered {
		h.boardRedirect(w, r, caller, filters, msgTransitionUnavailable)
		return
	}
	if notifies && r.PostForm.Get(formFieldConfirm) != confirmYes {
		h.renderTransitionConfirmation(w, r, detail, target, filters)
		return
	}

	if _, err := h.deps.Board.Transition.Execute(r.Context(), caller, dto.TransitionCommand{
		TicketID: ticketID,
		State:    dto.TicketState(target),
	}); err != nil {
		h.boardActionError(w, r, caller, filters, err)
		return
	}
	h.boardRedirect(w, r, caller, filters, msgOperationDone)
}

// transitionOffers answers whether the detail offers target, and whether that transition
// notifies. Both come from the SERVER's detail, never from the form.
func transitionOffers(transitions []dto.BoardTransition, target string) (notifies, offered bool) {
	for _, transition := range transitions {
		if transition.State == target {
			return transition.Notifies, true
		}
	}
	return false, false
}

// renderTransitionConfirmation is B6's first half: 200, the transition and its consequence, and
// a form that posts the SAME action with `confirm=1`. Nothing has been executed.
func (h *Handler) renderTransitionConfirmation(w http.ResponseWriter, r *http.Request, detail dto.BoardTicketDetail, target string, filters boardFilters) {
	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		log.Printf("panel: no se pudo emitir el token CSRF de la confirmación: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, http.StatusOK, templateBoard, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
		Confirm: &boardConfirm{
			TicketID: detail.Ticket.Ticket.ID,
			From:     string(detail.Ticket.Ticket.State),
			To:       target,
			Filters:  filters,
		},
	})
}

// handleCommentTicket is POST /tickets/{id}/comentario: a note on the ticket's history.
func (h *Handler) handleCommentTicket(w http.ResponseWriter, r *http.Request, session sessionState) {
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}
	filters := boardFiltersFromForm(r)

	if _, err := h.deps.Board.Comment.Execute(r.Context(), caller, dto.TicketNote{
		TicketID: r.PathValue(pathTicketID),
		Text:     r.PostForm.Get(formFieldNote),
	}); err != nil {
		h.boardActionError(w, r, caller, filters, err)
		return
	}
	h.boardRedirect(w, r, caller, filters, msgOperationDone)
}

// handleTakeTicket is POST /tickets/{id}/tomar: the caller takes the ticket for itself. The
// command carries no account — the assignee is the caller's resolved identity, inside the use
// case (RF9:486).
func (h *Handler) handleTakeTicket(w http.ResponseWriter, r *http.Request, session sessionState) {
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}
	filters := boardFiltersFromForm(r)

	if _, err := h.deps.Board.Take.Execute(r.Context(), caller, dto.TakeCommand{
		TicketID: r.PathValue(pathTicketID),
	}); err != nil {
		h.boardActionError(w, r, caller, filters, err)
		return
	}
	h.boardRedirect(w, r, caller, filters, msgOperationDone)
}

// handleAssignTicket is POST /tickets/{id}/asignar: an owner/admin hands the ticket to an
// internal active account. The role gate, the eligibility of the account and the refusal
// sentences are the use case's.
func (h *Handler) handleAssignTicket(w http.ResponseWriter, r *http.Request, session sessionState) {
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}
	filters := boardFiltersFromForm(r)

	if _, err := h.deps.Board.Assign.Execute(r.Context(), caller, dto.AssignCommand{
		TicketID:  r.PathValue(pathTicketID),
		AccountID: strings.TrimSpace(r.PostForm.Get(formFieldAccount)),
	}); err != nil {
		h.boardActionError(w, r, caller, filters, err)
		return
	}
	h.boardRedirect(w, r, caller, filters, msgOperationDone)
}

// boardActionError maps a failed action to its answer (B1).
//
// A *domain.SemanticError is the business answer — "ese email ya pertenece a otro cliente", "el
// ticket ya está asignado a otra persona", "tu rol no permite asignar" — and it goes back to the
// board as a flash, with the message the use case wrote and never a copy of it here (B5: the
// sentence has one owner). Anything else is the store failing, which is the panel's generic 500
// and is NEVER a disguised 303 (S-C2's rule): a redirect would tell the person their action was
// refused when it may have executed.
func (h *Handler) boardActionError(w http.ResponseWriter, r *http.Request, caller auth.Caller, filters boardFilters, err error) {
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		h.boardRedirect(w, r, caller, filters, semantic.Message())
		return
	}
	log.Printf("panel: la acción del board falló: %v", err)
	h.renderError(w, http.StatusInternalServerError, msgInternal)
}

// boardRedirect is B1's Post/Redirect/Get for the actions: the flash (a token, never the text)
// is set first, because a Set-Cookie after the redirect's WriteHeader is ignored, and the
// location preserves the view the form came from.
//
// A store that cannot mint does NOT lose the sentence (rider R1-flash-claim-loss-on-mint-
// failure): the action already ran, so the same sentence is rendered on the board this request
// answers, which is the only way the person hears about it.
func (h *Handler) boardRedirect(w http.ResponseWriter, r *http.Request, caller auth.Caller, filters boardFilters, sentence string) {
	if h.setFlashText(w, r, sentence) {
		seeOther(w, r, filters.location())
		return
	}
	h.renderBoardWithSentence(w, r, caller, filters, sentence)
}
