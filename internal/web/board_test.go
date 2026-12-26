package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the board of tickets (odd/tasks/internal-panel.md, B1-B8) as the TRANSPORT sees
// it: the routes and their codes, the filters and the pagination of the document, the four
// actions through their use cases, B6's double gate, and the two flash rules (a first visit is
// not an expiry; a sentence authored by a use case travels as an opaque token).
//
// Everything here goes through httptest against DOUBLES. No SQLite is opened and no use case of
// the application layer runs: those decisions have their own suites, and duplication here would
// be a second copy of them that drifts. What the doubles DO model is the part the transport is
// responsible for: the query it builds, the caller it resolves, and the answer it maps.

// --- the doubles -----------------------------------------------------------

// boardAccount is the account of the authenticated session the suite presents: the same one
// activeSession (handler_test.go) carries, so the panel resolves the caller of every fixture.
const boardAccount = "2a1b3c4d-0000-4000-8000-000000000001"

// otherAccount is a second internal account, for the tickets assigned to somebody else.
const otherAccount = "3b2c4d5e-0000-4000-8000-000000000002"

// visibilityBoard is the board's read over an in-memory set of tickets. It applies the RF8
// visibility and B3's filters the way the store does — the transport must not do either — so a
// test can prove the request asked for the right narrowing and that the SAME request renders
// differently for two callers.
type visibilityBoard struct {
	tickets []dto.TicketRecord
	err     error

	// queries are the queries the transport built, in call order.
	queries []dto.TicketQuery

	// callers are the callers the transport resolved, in call order.
	callers []auth.Caller
}

func (b *visibilityBoard) Execute(_ context.Context, caller auth.Caller, query dto.TicketQuery) (dto.TicketListResult, error) {
	b.queries = append(b.queries, query)
	b.callers = append(b.callers, caller)
	if b.err != nil {
		return dto.TicketListResult{}, b.err
	}

	// The RF8 narrowing is the USE CASE's (visibilityFor), so the double derives it from the
	// caller the transport resolved — never from the query, which travels without a view.
	unrestricted := caller.Role.CanManageWorkflows()
	matched := make([]dto.TicketRecord, 0, len(b.tickets))
	for _, ticket := range b.tickets {
		if !unrestricted && ticket.AssignedTo != "" && ticket.AssignedTo != caller.ID {
			continue
		}
		if query.AreaID != "" && ticket.AreaID != query.AreaID {
			continue
		}
		if query.State != "" && string(ticket.State) != query.State {
			continue
		}
		if query.UnassignedOnly && ticket.AssignedTo != "" {
			continue
		}
		if query.AssignedTo != "" && ticket.AssignedTo != query.AssignedTo {
			continue
		}
		matched = append(matched, ticket)
	}

	start := query.Offset
	if start > len(matched) {
		start = len(matched)
	}
	end := start + query.Limit
	if end > len(matched) {
		end = len(matched)
	}

	views := make([]dto.TicketView, 0, end-start)
	for _, ticket := range matched[start:end] {
		views = append(views, dto.TicketView{Ticket: ticket})
	}
	return dto.TicketListResult{Tickets: views, Total: len(matched), Limit: query.Limit, Offset: query.Offset}, nil
}

// stubBoardDetail is the one-ticket read: it records what it was asked and answers the scripted
// detail, which is where B6's Notifies flag comes from.
type stubBoardDetail struct {
	detail dto.BoardTicketDetail
	err    error

	ids     []string
	callers []auth.Caller
}

func (d *stubBoardDetail) Execute(_ context.Context, caller auth.Caller, ticketID string) (dto.BoardTicketDetail, error) {
	d.ids = append(d.ids, ticketID)
	d.callers = append(d.callers, caller)
	if d.err != nil {
		return dto.BoardTicketDetail{}, d.err
	}
	return d.detail, nil
}

// stubTransition records the transitions the transport executed.
type stubTransition struct {
	err     error
	callers []auth.Caller
	cmds    []dto.TransitionCommand
}

func (s *stubTransition) Execute(_ context.Context, caller auth.Caller, cmd dto.TransitionCommand) (dto.TransitionTicketResult, error) {
	s.callers = append(s.callers, caller)
	s.cmds = append(s.cmds, cmd)
	if s.err != nil {
		return dto.TransitionTicketResult{}, s.err
	}
	return dto.TransitionTicketResult{}, nil
}

// stubComment records the notes the transport appended.
type stubComment struct {
	err     error
	callers []auth.Caller
	notes   []dto.TicketNote
}

func (s *stubComment) Execute(_ context.Context, caller auth.Caller, note dto.TicketNote) (dto.TicketNoteResult, error) {
	s.callers = append(s.callers, caller)
	s.notes = append(s.notes, note)
	if s.err != nil {
		return dto.TicketNoteResult{}, s.err
	}
	return dto.TicketNoteResult{}, nil
}

// stubTake records the takes the transport issued. It asserts the RF9 self-assignment from the
// transport's side: the command carries no account, so the assignee can only be the caller.
type stubTake struct {
	err     error
	callers []auth.Caller
	cmds    []dto.TakeCommand
}

func (s *stubTake) Execute(_ context.Context, caller auth.Caller, cmd dto.TakeCommand) (dto.TicketAssignmentResult, error) {
	s.callers = append(s.callers, caller)
	s.cmds = append(s.cmds, cmd)
	if s.err != nil {
		return dto.TicketAssignmentResult{}, s.err
	}
	return dto.TicketAssignmentResult{}, nil
}

// stubAssign records the assignments the transport issued, and can refuse them the way the use
// case does (B2: owner and admin only).
type stubAssign struct {
	err     error
	guard   func(auth.Caller) error
	callers []auth.Caller
	cmds    []dto.AssignCommand
}

func (s *stubAssign) Execute(_ context.Context, caller auth.Caller, cmd dto.AssignCommand) (dto.TicketAssignmentResult, error) {
	s.callers = append(s.callers, caller)
	s.cmds = append(s.cmds, cmd)
	if s.guard != nil {
		if err := s.guard(caller); err != nil {
			return dto.TicketAssignmentResult{}, err
		}
	}
	if s.err != nil {
		return dto.TicketAssignmentResult{}, s.err
	}
	return dto.TicketAssignmentResult{}, nil
}

// stubStanding is the panel's identity read over the accounts rows.
type stubStanding struct {
	standing dto.AccountEligibility
	err      error
	reads    []string
}

func (s *stubStanding) AccountStanding(_ context.Context, accountID string) (domain.AccountStanding, error) {
	s.reads = append(s.reads, accountID)
	if s.err != nil {
		return domain.AccountStanding{}, s.err
	}
	return domain.AccountStanding{Exists: s.standing.Exists, Role: s.standing.Role, Enabled: s.standing.Enabled}, nil
}

// stubAssigneeNames is the board's narrow name read: it answers the names it was scripted with for
// the ids it was ASKED about — never a whole roster — and records every read, so a test can pin that
// one page resolves its assignees once and that an id with no answer stays absent (the template then
// renders the id).
type stubAssigneeNames struct {
	names map[string]string
	err   error
	reads [][]string
}

func (s *stubAssigneeNames) AccountDisplayNames(_ context.Context, accountIDs []string) (map[string]string, error) {
	s.reads = append(s.reads, append([]string(nil), accountIDs...))
	if s.err != nil {
		return nil, s.err
	}
	answered := make(map[string]string, len(accountIDs))
	for _, accountID := range accountIDs {
		if name, found := s.names[accountID]; found {
			answered[accountID] = name
		}
	}
	return answered, nil
}

// stubAreas is the area read: the filter's options and the names of the rows.
type stubAreas struct {
	areas []domain.Area
	err   error
}

func (s *stubAreas) ListAreas(context.Context) ([]domain.Area, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.areas, nil
}

// panelBoardFakes is the zero-value board wiring the rest of the suite starts from: an empty
// board, no detail, and actions that answer their zero value. A test scripts the field it
// needs, which is what keeps every transport test readable.
func panelBoardFakes() *BoardDependencies {
	return &BoardDependencies{
		List:       &visibilityBoard{},
		Detail:     &stubBoardDetail{},
		Transition: &stubTransition{},
		Comment:    &stubComment{},
		Take:       &stubTake{},
		Assign:     &stubAssign{},
		Accounts:   &stubStanding{standing: dto.AccountEligibility{Exists: true, Role: string(auth.RoleStaff), Enabled: true}},
		Areas:      &stubAreas{},
		// Sin nombres scripteados el double no responde por ningún id, que es el caso del tablero
		// que conserva el id de una cuenta sin fila.
		AssigneeNames: &stubAssigneeNames{},
	}
}

// buildBoardPanel wires a handler over the given board wiring, with the session store and the
// always-failing login the rest of the transport suite uses.
func buildBoardPanel(t *testing.T, sessions *stubSessions, board *BoardDependencies) *Handler {
	t.Helper()
	return buildBoardPanelWith(t, Dependencies{
		Sessions: sessions,
		Login:    stubLogin{},
		Lockout:  stubLockout{},
		Assets:   Assets{},
		Board:    board,
		Workflow: panelWorkflowFakes(),
		Settings: panelSettingsFakes(),
		Clients:  panelClientsFakes(),
		Reports:  panelReportsFakes(),
		Loyalty:  panelLoyaltyFakes(),
	})
}

// buildBoardPanelWith wires a handler over an explicit dependency set.
func buildBoardPanelWith(t *testing.T, deps Dependencies) *Handler {
	t.Helper()
	handler, err := NewHandler(deps)
	if err != nil {
		t.Fatalf("NewHandler() = %v", err)
	}
	return handler
}

// signedIn is the session store of an authenticated browser: one active session of boardAccount.
func signedIn(t *testing.T) *stubSessions {
	t.Helper()
	return &stubSessions{session: activeSession(time.Now()), found: true, touchFound: true}
}

// boardCookies is a browser with a session and the CSRF token its forms repeat.
func boardCookies() map[string]string {
	cookies := authenticated()
	cookies[csrfCookieName] = testCSRFToken
	return cookies
}

// boardForm is one action submission: the given fields plus the double-submit token, unless a
// test removes it to prove the 403.
func boardForm(fields map[string]string) url.Values {
	form := url.Values{}
	for name, value := range fields {
		form.Set(name, value)
	}
	form.Set(formFieldCSRF, testCSRFToken)
	return form
}

// boardTicket is one ticket of the fake board.
func boardTicket(id, state, assignee string) dto.TicketRecord {
	return dto.TicketRecord{
		ID:         id,
		State:      dto.TicketState(state),
		TicketType: dto.ConsultaTicketTypeName,
		ClientID:   "aaaaaaaa-aaaa-4aaa-8aaa-00000000000a",
		AssignedTo: assignee,
		UpdatedAt:  "2026-01-01T00:00:00.000Z",
	}
}

// --- B1: the document ------------------------------------------------------

// TestBoardRendersTheCountTheRowsAndTheFourActions pins the board itself: 200, the count of the
// whole predicate (B4: never the page's length), one row per ticket with its state, area,
// assignee and deadline, and the four action forms posting to B1's four routes.
func TestBoardRendersTheCountTheRowsAndTheFourActions(t *testing.T) {
	board := panelBoardFakes()
	board.List = &visibilityBoard{
		tickets: []dto.TicketRecord{
			boardTicket("11111111-1111-4111-8111-111111111111", "nuevo", ""),
			boardTicket("22222222-2222-4222-8222-222222222222", "atendido", boardAccount),
		},
	}
	board.Areas = &stubAreas{areas: []domain.Area{{ID: "area-1", Name: "Ventas"}}}
	panel := buildBoardPanel(t, signedIn(t), board)

	// The browser presents its token, so every form repeats THAT value (C6: the field and the
	// cookie must agree, or the person's first click is a 403).
	rec := get(panel, "/", "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"2 tickets", // el conteo del predicado entero (B4)
		// El cambio de estado se elige en el detalle del ticket: la fila enlaza ahí con los
		// filtros de esta vista, y el POST de la transición sigue siendo el mismo.
		//
		// El href se pide EXACTO, con el `href="/tickets/<id>"` completo: el prefijo
		// `/tickets/<id>` a secas también lo satisfacen las acciones `/comentario` y `/tomar`
		// de la misma fila, así que esa forma no probaba que el enlace al detalle exista (la
		// forma exacta queda fijada, con los filtros, en ticket_test.go, en este mismo paquete).
		`href="/tickets/11111111-1111-4111-8111-111111111111"`,
		"/tickets/11111111-1111-4111-8111-111111111111/comentario",
		"/tickets/11111111-1111-4111-8111-111111111111/tomar",
		"Ventas",          // el nombre del área, no su UUID
		"sin asignar",     // la fila del ticket sin asignar
		"vos",             // la fila del ticket propio
		"sin vencimiento", // el ticket no declara deadline
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el board no contiene %q; el cuerpo es\n%s", want, body)
		}
	}

	// The staff's board does NOT offer "asignar" (B2/L4: people management is owner/admin).
	if strings.Contains(body, "/asignar") {
		t.Fatalf("el board de un staff ofrece «asignar»: %s", body)
	}

	// Every form repeats the double-submit token: a button without it would answer 403.
	// La fila sin asignar del staff ofrece dos formularios de acción —comentario y tomar—:
	// el cambio de estado se elige en el documento del ticket.
	if count := strings.Count(body, `name="csrf" value="`+testCSRFToken+`"`); count < 2 {
		t.Fatalf("el board repite el token CSRF %d veces, se esperaba una por formulario de acción (2)", count)
	}
}

// TestBoardOffersAssignToTheOwner pins the other half of B2's render rule: an owner's board
// offers the assignment form, which is the only difference the template makes between roles.
func TestBoardOffersAssignToTheOwner(t *testing.T) {
	board := panelBoardFakes()
	board.List = &visibilityBoard{tickets: []dto.TicketRecord{
		boardTicket("11111111-1111-4111-8111-111111111111", "nuevo", otherAccount),
	}}
	board.Accounts = &stubStanding{standing: dto.AccountEligibility{Exists: true, Role: string(auth.RoleOwner), Enabled: true}}
	panel := buildBoardPanel(t, signedIn(t), board)

	body := get(panel, "/", "127.0.0.1:3002", authenticated()).Body.String()

	if !strings.Contains(body, "/tickets/11111111-1111-4111-8111-111111111111/asignar") {
		t.Fatalf("el board de un owner no ofrece «asignar»; el cuerpo es\n%s", body)
	}
}

// TestBoardFiltersTravelInTheQuery pins B3 folded into B4: the five query keys become the
// query of the use case, with the fixed page size and the 1-based page turned into an offset,
// and a value that exists in no row is NOT an error (empty board with its header).
func TestBoardFiltersTravelInTheQuery(t *testing.T) {
	board := panelBoardFakes()
	list := &visibilityBoard{}
	board.List = list
	panel := buildBoardPanel(t, signedIn(t), board)

	cases := []struct {
		name      string
		path      string
		wantQuery dto.TicketQuery
	}{
		{
			name:      "sin filtros",
			path:      "/",
			wantQuery: dto.TicketQuery{Limit: boardPageSize, Offset: 0},
		},
		{
			name:      "área, estado y página",
			path:      "/?area=area-1&state=atendido&page=3",
			wantQuery: dto.TicketQuery{AreaID: "area-1", State: "atendido", Limit: boardPageSize, Offset: 2 * boardPageSize},
		},
		{
			name:      "el pool sin asignar",
			path:      "/?assignee=none",
			wantQuery: dto.TicketQuery{UnassignedOnly: true, Limit: boardPageSize},
		},
		{
			name:      "una cuenta concreta",
			path:      "/?assignee=" + otherAccount,
			wantQuery: dto.TicketQuery{AssignedTo: otherAccount, Limit: boardPageSize},
		},
		{
			name:      "incluye cerrados",
			path:      "/?include_closed=1",
			wantQuery: dto.TicketQuery{IncludeClosed: true, Limit: boardPageSize},
		},
		{
			// B3: "un valor que no existe no es un error". A hand-edited page is the first one,
			// and a page nobody could reach is capped instead of overflowing the offset.
			name:      "basura en la query",
			path:      "/?page=0&area=" + url.QueryEscape("no existe") + "&state=" + url.QueryEscape("zzz") + "&include_closed=0",
			wantQuery: dto.TicketQuery{AreaID: "no existe", State: "zzz", Limit: boardPageSize},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			list.queries = nil
			rec := get(panel, tc.path, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d, se espera 200 (un filtro sin filas no es un error)", tc.path, rec.Code)
			}
			if len(list.queries) != 1 {
				t.Fatalf("el listado corrió %d veces, se espera 1", len(list.queries))
			}
			got := list.queries[0]
			if got != tc.wantQuery {
				t.Fatalf("query = %+v, se esperaba %+v", got, tc.wantQuery)
			}
			if !strings.Contains(rec.Body.String(), "0 tickets") {
				t.Fatalf("el board vacío no muestra su encabezado con el conteo")
			}
		})
	}
}

// TestBoardIsNarrowedByTheCallerVisibility pins B8's first invariant from the transport's side:
// the SAME request over the SAME data renders the staff's visibility for a staff caller and the
// whole business for an owner. The narrowing itself is the use case's — what this pins is that
// the panel asks for it and never replaces it with a filter of its own.
func TestBoardIsNarrowedByTheCallerVisibility(t *testing.T) {
	tickets := []dto.TicketRecord{
		boardTicket("11111111-1111-4111-8111-111111111111", "nuevo", ""),           // el pool
		boardTicket("22222222-2222-4222-8222-222222222222", "nuevo", boardAccount), // propio
		boardTicket("33333333-3333-4333-8333-333333333333", "nuevo", otherAccount), // ajeno
	}

	staffBoard := panelBoardFakes()
	staffList := &visibilityBoard{tickets: tickets}
	staffBoard.List = staffList
	// A staff caller: the fake store applies the bound visibility (pool + own).
	staffPanel := buildBoardPanel(t, signedIn(t), staffBoard)
	staffBody := get(staffPanel, "/", "127.0.0.1:3002", authenticated()).Body.String()

	ownerBoard := panelBoardFakes()
	ownerList := &visibilityBoard{tickets: tickets}
	ownerBoard.List = ownerList
	ownerBoard.Accounts = &stubStanding{standing: dto.AccountEligibility{Exists: true, Role: string(auth.RoleOwner), Enabled: true}}
	ownerPanel := buildBoardPanel(t, signedIn(t), ownerBoard)
	ownerBody := get(ownerPanel, "/", "127.0.0.1:3002", authenticated()).Body.String()

	// The caller the panel resolves carries the ROLE it read from the rows, never one the
	// browser sent: that is what makes the two boards different.
	if got := staffList.callers[0]; got.ID != boardAccount || got.Role != auth.RoleStaff {
		t.Fatalf("caller del staff = %+v, se esperaba la cuenta de la sesión con rol staff", got)
	}
	if got := ownerList.callers[0]; got.Role != auth.RoleOwner {
		t.Fatalf("caller del owner = %+v, se esperaba el rol de la fila", got)
	}
	// The visibility is NEVER the transport's: both requests carry the zero value and the use
	// case fills it from the caller (B3: "el filtro compone con la visibilidad, nunca la
	// reemplaza"). What differs is the caller, which is what the two boards render.
	for name, list := range map[string]*visibilityBoard{"staff": staffList, "owner": ownerList} {
		if got := list.queries[0].Visibility; got != (dto.TicketVisibility{}) {
			t.Fatalf("el board del %s inventó una visibilidad: %+v", name, got)
		}
	}

	if strings.Contains(staffBody, "3 tickets") || strings.Contains(staffBody, "33333333-3333-4333-8333-333333333333") {
		t.Fatalf("el board del staff incluye tickets fuera de su visibilidad:\n%s", staffBody)
	}
	if !strings.Contains(staffBody, "2 tickets") {
		t.Fatalf("el board del staff no muestra sus dos tickets visibles:\n%s", staffBody)
	}
	if !strings.Contains(ownerBody, "3 tickets") || !strings.Contains(ownerBody, "33333333-3333-4333-8333-333333333333") {
		t.Fatalf("el board del owner no muestra el negocio entero:\n%s", ownerBody)
	}
}

// TestBoardPaginatesWithoutLosingOrRepeatingRows pins B4: 25 per page, the total of the whole
// predicate in the header, the page links moving one page while keeping the filters, and a page
// past the end rendered as an empty board with its header (never a 404).
func TestBoardPaginatesWithoutLosingOrRepeatingRows(t *testing.T) {
	tickets := make([]dto.TicketRecord, 0, 30)
	for index := 0; index < 30; index++ {
		tickets = append(tickets, boardTicket(fmt.Sprintf("00000000-0000-4000-8000-%012d", index), "nuevo", ""))
	}

	board := panelBoardFakes()
	board.List = &visibilityBoard{tickets: tickets}
	panel := buildBoardPanel(t, signedIn(t), board)

	first := get(panel, "/?state=nuevo", "127.0.0.1:3002", authenticated())
	second := get(panel, "/?state=nuevo&page=2", "127.0.0.1:3002", authenticated())
	beyond := get(panel, "/?state=nuevo&page=4", "127.0.0.1:3002", authenticated())

	for name, rec := range map[string]*httptest.ResponseRecorder{"primera": first, "segunda": second, "más allá": beyond} {
		if rec.Code != http.StatusOK {
			t.Fatalf("la página %s = %d, se espera 200", name, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "30 tickets") {
			t.Fatalf("la página %s no muestra el total del predicado (30):\n%s", name, rec.Body.String())
		}
	}

	if count := strings.Count(first.Body.String(), `<form method="post" action="/tickets/`); count != 25*2 {
		t.Fatalf("la primera página renderizó %d formularios; 25 filas con 2 acciones (staff sin asignar) son %d", count, 25*2)
	}
	if !strings.Contains(first.Body.String(), "Página siguiente") || !strings.Contains(first.Body.String(), `page=2`) {
		t.Fatal("la primera página no ofrece la siguiente")
	}
	if strings.Contains(first.Body.String(), "Página anterior") {
		t.Fatal("la primera página ofrece una anterior que no existe")
	}
	// The previous page is the FIRST one, and its URL carries no `page` key at all: page 1 is
	// the bare view, which is why the link is not spelled `page=1`.
	if !strings.Contains(second.Body.String(), "Página anterior") {
		t.Fatal("la segunda página no ofrece la anterior")
	}
	if strings.Contains(second.Body.String(), "Página siguiente") {
		t.Fatal("la segunda página ofrece una siguiente que no existe")
	}
	// No row repeats across the two pages, and the second one carries the remaining five.
	// Dos formularios de acción por fila —comentario y tomar—: la transición se elige en el
	// documento del ticket, no se tipea en una fila.
	if count := strings.Count(second.Body.String(), `<form method="post" action="/tickets/`); count != 5*2 {
		t.Fatalf("la segunda página renderizó %d formularios, se esperaban 5 filas × 2 acciones", count)
	}
	if !strings.Contains(beyond.Body.String(), "No hay tickets en esta vista") {
		t.Fatalf("una página más allá del final no renderiza el board vacío:\n%s", beyond.Body.String())
	}
}

// TestBoardShowsTheActiveFiltersAsRemovableChips pins B3's chips: every active filter names
// itself and links to the same view without it, and the pagination keeps the other filters.
func TestBoardShowsTheActiveFiltersAsRemovableChips(t *testing.T) {
	board := panelBoardFakes()
	board.Areas = &stubAreas{areas: []domain.Area{{ID: "area-1", Name: "Ventas"}}}
	panel := buildBoardPanel(t, signedIn(t), board)

	body := get(panel, "/?area=area-1&assignee=none&include_closed=1&page=2", "127.0.0.1:3002", authenticated()).Body.String()

	for _, want := range []string{
		"Quitar «área Ventas»",
		"Quitar «sin asignar»",
		"Quitar «incluye cerrados»",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el board no ofrece %q; el cuerpo es\n%s", want, body)
		}
	}
	// Removing the area keeps the other two filters: the chip is a view, not a reset.
	if !strings.Contains(body, "assignee=none&amp;include_closed=1") &&
		!strings.Contains(body, "include_closed=1&amp;assignee=none") {
		t.Fatalf("el chip del área no conserva los otros filtros:\n%s", body)
	}
}

// TestBoardWithoutASessionGoesToTheLoginWithNoNotice pins B1's first column on the new
// document, and rider R3-flash-first-visit-copy through it: a browser that never signed in is
// NOT told that its session expired.
func TestBoardWithoutASessionGoesToTheLoginWithNoNotice(t *testing.T) {
	board := panelBoardFakes()
	panel := buildBoardPanel(t, &stubSessions{}, board)

	rec := get(panel, "/", "127.0.0.1:3002", nil)

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("GET / sin sesión = %d → %q, se espera 303 /login", rec.Code, rec.Header().Get("Location"))
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatalf("la primera visita recibió el aviso de sesión vencida (%q): no hubo sesión que venciera", cookie.Value)
	}
}

// TestBoardWithASessionThatNoLongerResolvesCarriesTheExpiredNotice pins the other half of the
// same finding: a browser that DID present a session cookie which no longer authenticates is
// told that its session expired, because that is what happened.
func TestBoardWithASessionThatNoLongerResolvesCarriesTheExpiredNotice(t *testing.T) {
	board := panelBoardFakes()
	panel := buildBoardPanel(t, &stubSessions{}, board)

	rec := get(panel, "/", "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("GET / con una sesión que no resuelve = %d → %q, se espera 303 /login",
			rec.Code, rec.Header().Get("Location"))
	}
	cookie := responseCookie(t, rec, flashCookieName)
	if cookie == nil || cookie.Value != string(flashKindExpired) {
		t.Fatalf("el 303 no lleva el aviso de sesión vencida: %+v", cookie)
	}
}

// TestBoardRefusesAnAccountThatMayNoLongerAct pins the identity rule of the panel: the ROLE of a
// request is read from the rows on every request, so an account deactivated — or no longer
// internal — answers the login instead of the board, with no 500 and no downgraded role.
func TestBoardRefusesAnAccountThatMayNoLongerAct(t *testing.T) {
	cases := []struct {
		name     string
		standing dto.AccountEligibility
	}{
		{name: "la cuenta ya no existe", standing: dto.AccountEligibility{}},
		{name: "la cuenta está desactivada", standing: dto.AccountEligibility{Exists: true, Enabled: false, Role: string(auth.RoleStaff)}},
		{name: "el rol no es interno", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleClient)}},
		{name: "el rol es desconocido", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: "fantasma"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			board := panelBoardFakes()
			board.Accounts = &stubStanding{standing: tc.standing}
			panel := buildBoardPanel(t, signedIn(t), board)

			rec := get(panel, "/", "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Fatalf("GET / = %d → %q, se espera 303 /login", rec.Code, rec.Header().Get("Location"))
			}
			if len((board.List.(*visibilityBoard)).queries) != 0 {
				t.Fatal("el board se leyó para una cuenta que ya no puede actuar")
			}
		})
	}
}

// TestBoardStoreFailureIs500NeverAnEmptyBoard pins that a failed read is not a board that
// claims zero tickets.
func TestBoardStoreFailureIs500NeverAnEmptyBoard(t *testing.T) {
	board := panelBoardFakes()
	board.List = &visibilityBoard{err: errors.New("base rota")}
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := get(panel, "/", "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET / = %d, se espera 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), msgInternal) {
		t.Fatalf("el 500 no dice %q", msgInternal)
	}
}

// TestBoardAreaReadFailureIs500 pins that the area read is part of the document: a board whose
// area names (and filter options) could not be read would show a different board.
func TestBoardAreaReadFailureIs500(t *testing.T) {
	board := panelBoardFakes()
	board.Areas = &stubAreas{err: errors.New("base rota")}
	panel := buildBoardPanel(t, signedIn(t), board)

	if rec := get(panel, "/", "127.0.0.1:3002", authenticated()); rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET / = %d, se espera 500", rec.Code)
	}
}

// --- B1/B6: the methods and the routes ------------------------------------

// TestBoardRoutesRefuseOtherMethodsAndUnknownPaths pins B1's 405 and 404 on the new surface: a
// GET of an action route is a Spanish 405 declaring POST, and a path that is not one of the four
// is the Spanish 404.
func TestBoardRoutesRefuseOtherMethodsAndUnknownPaths(t *testing.T) {
	board := panelBoardFakes()
	panel := buildBoardPanel(t, signedIn(t), board)

	ticket := "11111111-1111-4111-8111-111111111111"
	for _, path := range []string{
		"/tickets/" + ticket + "/transicion",
		"/tickets/" + ticket + "/comentario",
		"/tickets/" + ticket + "/tomar",
		"/tickets/" + ticket + "/asignar",
	} {
		t.Run("GET "+path, func(t *testing.T) {
			rec := get(panel, path, "127.0.0.1:3002", authenticated())
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("GET %s = %d, se espera 405", path, rec.Code)
			}
			if got := rec.Header().Get("Allow"); got != http.MethodPost {
				t.Fatalf("Allow = %q, se espera POST", got)
			}
		})
	}

	t.Run("una ruta que no existe", func(t *testing.T) {
		if rec := get(panel, "/tickets/"+ticket+"/borrar", "127.0.0.1:3002", authenticated()); rec.Code != http.StatusNotFound {
			t.Fatalf("GET de una ruta inexistente = %d, se espera 404", rec.Code)
		}
	})

	t.Run("un POST sin sesión va al acceso", func(t *testing.T) {
		rec := post(panel, "/tickets/"+ticket+"/tomar", "127.0.0.1:3002", nil, boardForm(nil))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Fatalf("POST sin sesión = %d → %q, se espera 303 /login", rec.Code, rec.Header().Get("Location"))
		}
	})
}

// TestBoardActionWithoutCSRFIs403AndTouchesNothing pins B1's "403 sin efectos": on each of the
// four routes, a submission without the double-submit token is a 403 that reaches no use case.
func TestBoardActionWithoutCSRFIs403AndTouchesNothing(t *testing.T) {
	ticket := "11111111-1111-4111-8111-111111111111"

	cases := []struct {
		name string
		path string
		form url.Values
	}{
		{name: "transición", path: "/tickets/" + ticket + "/transicion", form: url.Values{formFieldState: {"atendido"}}},
		{name: "comentario", path: "/tickets/" + ticket + "/comentario", form: url.Values{formFieldNote: {"hola"}}},
		{name: "tomar", path: "/tickets/" + ticket + "/tomar", form: url.Values{}},
		{name: "asignar", path: "/tickets/" + ticket + "/asignar", form: url.Values{formFieldAccount: {otherAccount}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			board := panelBoardFakes()
			transition, comment, take, assign := &stubTransition{}, &stubComment{}, &stubTake{}, &stubAssign{}
			detail := &stubBoardDetail{}
			board.Transition, board.Comment, board.Take, board.Assign, board.Detail = transition, comment, take, assign, detail
			panel := buildBoardPanel(t, signedIn(t), board)

			// The cookie is there but the field is not: the token is a PAIR, and half of it is
			// exactly what an attacker can produce.
			rec := post(panel, tc.path, "127.0.0.1:3002", boardCookies(), tc.form)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("POST %s sin CSRF = %d, se espera 403", tc.path, rec.Code)
			}
			if len(transition.cmds)+len(comment.notes)+len(take.cmds)+len(assign.cmds)+len(detail.ids) != 0 {
				t.Fatal("un POST sin CSRF llegó a un caso de uso: el 403 debe ocurrir antes de leer o escribir")
			}
		})
	}
}

// --- B6: the confirmation --------------------------------------------------

// notifyingDetail is the detail of a ticket whose only offered transition notifies.
func notifyingDetail(ticketID, from, to string) dto.BoardTicketDetail {
	return dto.BoardTicketDetail{
		Ticket: dto.TicketView{Ticket: boardTicket(ticketID, from, "")},
		Transitions: []dto.BoardTransition{
			{State: to, Notifies: true},
		},
	}
}

// TestNotifyingTransitionConfirmsFirstAndExecutesOnTheSecondPOST is B6 end to end: the first
// POST answers 200 with the transition, its destination and its consequence and a hidden
// confirm=1 — and executes NOTHING; the second POST executes exactly once and lands on the
// board with its flash.
func TestNotifyingTransitionConfirmsFirstAndExecutesOnTheSecondPOST(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	board := panelBoardFakes()
	detail := &stubBoardDetail{detail: notifyingDetail(ticket, "nuevo", "atendido")}
	transition := &stubTransition{}
	board.Detail, board.Transition = detail, transition
	panel := buildBoardPanel(t, signedIn(t), board)

	first := post(panel, "/tickets/"+ticket+"/transicion", "127.0.0.1:3002", boardCookies(),
		boardForm(map[string]string{formFieldState: "atendido"}))

	if first.Code != http.StatusOK {
		t.Fatalf("primer POST = %d, se espera 200 (la confirmación)", first.Code)
	}
	if len(transition.cmds) != 0 {
		t.Fatalf("el primer POST ejecutó la transición %+v: B6 prohíbe ejecutar sin confirmar", transition.cmds)
	}
	body := first.Body.String()
	for _, want := range []string{
		"nuevo",           // el estado de origen
		"atendido",        // el destino
		"avisa al equipo", // la consecuencia, nombrada
		`name="confirm" value="1"`,
		`name="state" value="atendido"`,
		`action="/tickets/` + ticket + `/transicion"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("la confirmación no contiene %q; el cuerpo es\n%s", want, body)
		}
	}
	if strings.Contains(body, "board-table") {
		t.Fatalf("la confirmación renderizó el board entero en vez de la confirmación")
	}

	second := post(panel, "/tickets/"+ticket+"/transicion", "127.0.0.1:3002", boardCookies(),
		boardForm(map[string]string{formFieldState: "atendido", formFieldConfirm: confirmYes}))

	if second.Code != http.StatusSeeOther || second.Header().Get("Location") != "/" {
		t.Fatalf("segundo POST = %d → %q, se espera 303 /", second.Code, second.Header().Get("Location"))
	}
	if len(transition.cmds) != 1 {
		t.Fatalf("el segundo POST ejecutó %d transiciones, se espera exactamente 1", len(transition.cmds))
	}
	if got := transition.cmds[0]; got.TicketID != ticket || string(got.State) != "atendido" {
		t.Fatalf("lo ejecutado = %+v, se esperaba la transición confirmada", got)
	}
	if cookie := responseCookie(t, second, flashCookieName); cookie == nil {
		t.Fatal("el 303 no lleva el aviso de la acción")
	}
}

// TestNonNotifyingTransitionExecutesAtOnce pins the other half of B6: a transition that does not
// notify executes on the first POST, because asking always teaches people to confirm without
// reading.
func TestNonNotifyingTransitionExecutesAtOnce(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	board := panelBoardFakes()
	board.Detail = &stubBoardDetail{detail: dto.BoardTicketDetail{
		Ticket:      dto.TicketView{Ticket: boardTicket(ticket, "nuevo", "")},
		Transitions: []dto.BoardTransition{{State: "atendido"}},
	}}
	transition := &stubTransition{}
	board.Transition = transition
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := post(panel, "/tickets/"+ticket+"/transicion", "127.0.0.1:3002", boardCookies(),
		boardForm(map[string]string{formFieldState: "atendido"}))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de una transición que no avisa = %d, se espera 303 (se ejecuta)", rec.Code)
	}
	if len(transition.cmds) != 1 {
		t.Fatalf("transiciones ejecutadas = %d, se espera 1", len(transition.cmds))
	}
}

// TestTransitionOutsideTheDetailIsRejectedWithoutExecuting pins the gate's trustworthiness: the
// detail decides what is offered, so a target it does not list — a stale board, a hand-written
// form — is a rejection, never an execution and never a confirmation.
func TestTransitionOutsideTheDetailIsRejectedWithoutExecuting(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	board := panelBoardFakes()
	board.Detail = &stubBoardDetail{detail: notifyingDetail(ticket, "nuevo", "atendido")}
	transition := &stubTransition{}
	board.Transition = transition
	panel := buildBoardPanel(t, signedIn(t), board)

	// `confirm=1` is NOT a bypass: the target is not offered, so there is nothing to confirm.
	rec := post(panel, "/tickets/"+ticket+"/transicion", "127.0.0.1:3002", boardCookies(),
		boardForm(map[string]string{formFieldState: "resuelto", formFieldConfirm: confirmYes}))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de un destino no ofrecido = %d, se espera 303 (rechazo)", rec.Code)
	}
	if len(transition.cmds) != 0 {
		t.Fatalf("se ejecutó una transición que el detalle no ofrece: %+v", transition.cmds)
	}
	cookie := responseCookie(t, rec, flashCookieName)
	if cookie == nil {
		t.Fatal("el rechazo no lleva aviso")
	}
}

// TestTransitionOfAnInvisibleTicketIsRejectedByTheDetail pins B2 through the confirmation path:
// the detail is what resolves the ticket for the caller, so a ticket outside its view answers
// the use case's not-found sentence, in the flash, with no confirmation and no execution.
func TestTransitionOfAnInvisibleTicketIsRejectedByTheDetail(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"
	const sentence = "no existe un ticket con ese identificador."

	board := panelBoardFakes()
	// The rejection has to be the use case's own sentence; the panel repeats it verbatim.
	board.Detail = &stubBoardDetail{err: rejection(sentence)}
	transition := &stubTransition{}
	board.Transition = transition
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := post(panel, "/tickets/"+ticket+"/transicion", "127.0.0.1:3002", boardCookies(),
		boardForm(map[string]string{formFieldState: "atendido"}))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de un ticket invisible = %d, se espera 303", rec.Code)
	}
	if len(transition.cmds) != 0 {
		t.Fatal("se ejecutó una transición sobre un ticket que el lector no puede ver")
	}
	cookie := responseCookie(t, rec, flashCookieName)
	if cookie == nil {
		t.Fatal("el rechazo no lleva aviso")
	}
	shown := get(panel, "/", "127.0.0.1:3002", map[string]string{
		sessionCookieName: "cookie-token",
		flashCookieName:   cookie.Value,
	})
	if count := strings.Count(shown.Body.String(), sentence); count != 1 {
		t.Fatalf("la sentencia del caso de uso aparece %d veces, se espera una", count)
	}
}

// --- B1/B2/B5: the actions and their answers ------------------------------

// TestRejectedActionLandsOnTheSameViewWithTheUseCaseSentence pins B1 + B5's central rule: every
// semantic rejection is a 303 back to the SAME filtered view, and the sentence the person reads
// is the use case's — carried as an opaque token, shown exactly once, and never in the cookie.
func TestRejectedActionLandsOnTheSameViewWithTheUseCaseSentence(t *testing.T) {
	const (
		ticket   = "11111111-1111-4111-8111-111111111111"
		sentence = "ese ticket es de un área de la que no sos miembro: pedile a un admin que te sume al área o que lo asigne."
	)

	board := panelBoardFakes()
	board.Take = &stubTake{err: rejection(sentence)}
	panel := buildBoardPanel(t, signedIn(t), board)

	form := boardForm(map[string]string{
		formFilterArea:          "area-1",
		formFilterState:         "nuevo",
		formFilterAssignee:      assigneeNone,
		formFilterIncludeClosed: includeClosedYes,
		formFilterPage:          "2",
	})
	rec := post(panel, "/tickets/"+ticket+"/tomar", "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("rechazo semántico = %d, se espera 303 (nunca un 500 ni una página seca)", rec.Code)
	}
	wantLocation := "/?area=area-1&assignee=none&include_closed=1&page=2&state=nuevo"
	if got := rec.Header().Get("Location"); got != wantLocation {
		t.Fatalf("Location = %q, se espera la misma vista con sus filtros %q", got, wantLocation)
	}

	cookie := responseCookie(t, rec, flashCookieName)
	if cookie == nil {
		t.Fatal("el rechazo no lleva aviso")
	}
	if strings.Contains(cookie.Value, " ") || strings.Contains(cookie.Value, sentence) {
		t.Fatalf("la cookie lleva el TEXTO del aviso (%q): el cliente nunca sostiene la frase", cookie.Value)
	}

	shown := get(panel, "/", "127.0.0.1:3002", map[string]string{
		sessionCookieName: "cookie-token",
		flashCookieName:   cookie.Value,
	})
	if shown.Code != http.StatusOK {
		t.Fatalf("GET / con el aviso = %d, se espera 200", shown.Code)
	}
	if count := strings.Count(shown.Body.String(), sentence); count != 1 {
		t.Fatalf("la sentencia del caso de uso aparece %d veces, se espera exactamente una", count)
	}

	// And the load after that one shows nothing: the token was redeemed.
	again := get(panel, "/", "127.0.0.1:3002", map[string]string{
		sessionCookieName: "cookie-token",
		flashCookieName:   cookie.Value,
	})
	if strings.Contains(again.Body.String(), sentence) {
		t.Fatal("el aviso se mostró dos veces: el token debe ser de un solo uso")
	}
}

// TestUnknownFlashTokenRendersNothing pins B5's forging rule: a hand-written kind or a token the
// server never issued is discarded silently and never echoed — the board claims nothing.
func TestUnknownFlashTokenRendersNothing(t *testing.T) {
	values := []struct {
		name  string
		value string
	}{
		{name: "el tipo que ya no existe", value: "done"},
		{name: "el rechazo como tipo", value: "rejected"},
		{name: "un token con la forma correcta", value: strings.Repeat("a", 32)},
		{name: "texto libre", value: "listo, la operación se completó."},
		{name: "inyección", value: "<script>alert(1)</script>"},
	}

	for _, tc := range values {
		t.Run(tc.name, func(t *testing.T) {
			board := panelBoardFakes()
			panel := buildBoardPanel(t, signedIn(t), board)

			rec := get(panel, "/", "127.0.0.1:3002", map[string]string{
				sessionCookieName: "cookie-token",
				flashCookieName:   tc.value,
			})

			if rec.Code != http.StatusOK {
				t.Fatalf("GET / = %d, se espera 200", rec.Code)
			}
			body := rec.Body.String()
			if strings.Contains(body, `role="alert"`) {
				t.Fatalf("un valor que el servidor no emitió renderizó una alerta; el cuerpo es\n%s", body)
			}
			if strings.Contains(body, tc.value) || strings.Contains(body, msgOperationDone) {
				t.Fatalf("el valor presentado (%q) se reflejó en el documento", tc.value)
			}
			if deletion := responseCookie(t, rec, flashCookieName); deletion == nil || deletion.MaxAge >= 0 {
				t.Fatal("el valor desconocido no se borró: seguiría en el navegador")
			}
		})
	}
}

// TestTakeFromTheBoardAssignsTheCaller pins B2's take: the transport issues the command with NO
// account — the assignee is the caller the panel resolved from the session — and lands on the
// board with its flash.
func TestTakeFromTheBoardAssignsTheCaller(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	board := panelBoardFakes()
	take := &stubTake{}
	board.Take = take
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := post(panel, "/tickets/"+ticket+"/tomar", "127.0.0.1:3002", boardCookies(), boardForm(nil))

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("POST tomar = %d → %q, se espera 303 /", rec.Code, rec.Header().Get("Location"))
	}
	if len(take.cmds) != 1 || take.cmds[0].TicketID != ticket {
		t.Fatalf("las tomas = %+v, se esperaba la toma de %q", take.cmds, ticket)
	}
	if got := take.callers[0]; got.ID != boardAccount || got.Role != auth.RoleStaff {
		t.Fatalf("caller = %+v, se esperaba la cuenta de la sesión con su rol", got)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie == nil {
		t.Fatal("la toma no dejó aviso")
	}
}

// TestAssignFromStaffIsRefusedWithTheRoleSentence pins B2's refusal: the panel passes the
// caller's OWN role, the use case refuses it, and the answer is the use case's sentence in the
// flash — with nothing written.
func TestAssignFromStaffIsRefusedWithTheRoleSentence(t *testing.T) {
	const (
		ticket   = "11111111-1111-4111-8111-111111111111"
		sentence = "tu rol no permite asignar el ticket a otra persona: pedíselo a un owner o a un admin."
	)

	board := panelBoardFakes()
	assign := &stubAssign{guard: func(caller auth.Caller) error {
		if caller.Role.CanManageWorkflows() {
			return nil
		}
		return rejection(sentence)
	}}
	board.Assign = assign
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := post(panel, "/tickets/"+ticket+"/asignar", "127.0.0.1:3002", boardCookies(),
		boardForm(map[string]string{formFieldAccount: otherAccount}))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST asignar de un staff = %d, se espera 303 (rechazo con aviso)", rec.Code)
	}
	if len(assign.cmds) != 1 {
		t.Fatalf("el rechazo no llegó al caso de uso: %+v", assign.cmds)
	}
	if got := assign.callers[0]; got.Role != auth.RoleStaff {
		t.Fatalf("el panel mandó el rol %q: la sesión de un staff no puede escalar", got.Role)
	}

	// The sentence reaches the board once, through the token store.
	cookie := responseCookie(t, rec, flashCookieName)
	if cookie == nil {
		t.Fatal("el rechazo no dejó aviso")
	}
	shown := get(panel, "/", "127.0.0.1:3002", map[string]string{
		sessionCookieName: "cookie-token",
		flashCookieName:   cookie.Value,
	})
	if count := strings.Count(shown.Body.String(), sentence); count != 1 {
		t.Fatalf("la sentencia del rol aparece %d veces, se espera una", count)
	}
}

// TestCommentFromTheBoardAppendsTheNote pins the third action's mapping: the field becomes the
// note, the ticket comes from the path, and the answer is the 303 with the flash.
func TestCommentFromTheBoardAppendsTheNote(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	board := panelBoardFakes()
	comment := &stubComment{}
	board.Comment = comment
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := post(panel, "/tickets/"+ticket+"/comentario", "127.0.0.1:3002", boardCookies(),
		boardForm(map[string]string{formFieldNote: "el cliente confirmó el turno"}))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST comentario = %d, se espera 303", rec.Code)
	}
	if len(comment.notes) != 1 || comment.notes[0].TicketID != ticket ||
		comment.notes[0].Text != "el cliente confirmó el turno" {
		t.Fatalf("notas = %+v, se esperaba la nota del formulario sobre el ticket del path", comment.notes)
	}
}

// TestBoardActionStoreFailureIs500NeverA303 pins S-C2's rule on the actions: a store failure is
// the panel's 500 and is never disguised as a redirect, because that would tell the person
// their action was refused when it may have executed.
func TestBoardActionStoreFailureIs500NeverA303(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	board := panelBoardFakes()
	board.Take = &stubTake{err: errors.New("disco lleno")}
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := post(panel, "/tickets/"+ticket+"/tomar", "127.0.0.1:3002", boardCookies(), boardForm(nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("fallo del almacén = %d, se espera 500", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("un fallo del almacén redirigió a %q: nunca se disfraza de 303", got)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatal("un 500 dejó un aviso de acción: no hay nada que confirmar")
	}
}

// --- B5: the token store ---------------------------------------------------

// TestFlashTokenIsRedeemableOnceAndOnlyInsideItsWindow pins the store's two rules directly: a
// token answers its sentence exactly once, and a window that closed answers nothing.
func TestFlashTokenIsRedeemableOnceAndOnlyInsideItsWindow(t *testing.T) {
	store := newFlashStore()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	token, err := store.issue("la acción se completó")
	if err != nil {
		t.Fatalf("issue() = %v", err)
	}
	if token == "" || strings.Contains(token, " ") {
		t.Fatalf("token = %q, se espera un valor opaco", token)
	}

	if sentence, ok := store.redeem(token); !ok || sentence != "la acción se completó" {
		t.Fatalf("redeem() = (%q, %v), se esperaba la sentencia", sentence, ok)
	}
	if _, ok := store.redeem(token); ok {
		t.Fatal("el token se canjeó dos veces: el aviso se mostraría dos veces")
	}

	expiring, err := store.issue("un aviso que nadie leyó")
	if err != nil {
		t.Fatalf("issue() = %v", err)
	}
	now = now.Add(flashWindow + time.Second)
	if _, ok := store.redeem(expiring); ok {
		t.Fatal("un token vencido sigue rindiendo su sentencia")
	}
}

// TestFlashStoreDropsExpiredSentences pins the lazy cleanup: the map is bounded by the sentences
// of the last minute, so an abandoned flash cannot accumulate in memory.
func TestFlashStoreDropsExpiredSentences(t *testing.T) {
	store := newFlashStore()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	for index := 0; index < 5; index++ {
		if _, err := store.issue(fmt.Sprintf("aviso %d", index)); err != nil {
			t.Fatalf("issue() = %v", err)
		}
	}
	if len(store.texts) != 5 {
		t.Fatalf("el almacén tiene %d avisos, se esperaban 5", len(store.texts))
	}

	now = now.Add(flashWindow + time.Second)
	if _, err := store.issue("uno nuevo"); err != nil {
		t.Fatalf("issue() = %v", err)
	}
	if len(store.texts) != 1 {
		t.Fatalf("el almacén tiene %d avisos tras vencer los anteriores, se esperaba 1", len(store.texts))
	}
}

// TestThePanelNeverImportsSQL pins the boundary B8 asks for structurally: the four actions write
// through the use cases only, so this package holds no SQL and no database driver at all. A grep
// would be evidence; reading the package's own imports is a test.
func TestThePanelNeverImportsSQL(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("leer el paquete: %v", err)
	}

	// Built at runtime so this file does not trip its own scan: the check covers every .go file
	// of the package, tests included.
	forbidden := []string{
		`"database` + `/sql"`,
		"modernc.org" + "/sqlite",
		`"github.com/egkike/crm-ai-business/internal` + `/repository"`,
	}
	seen := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		seen++
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("leer %s: %v", name, err)
		}
		for _, banned := range forbidden {
			if strings.Contains(string(source), banned) {
				t.Fatalf("%s importa %s: el panel escribe por los casos de uso, nunca por SQL", name, banned)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no se leyó ningún archivo del paquete: la prueba no está mirando nada")
	}
}

// --- the wiring ------------------------------------------------------------

// TestNewHandlerRefusesAnIncompleteBoard pins the fail-closed composition of B1's surface: a
// board missing any of its ports refuses to be built.
func TestNewHandlerRefusesAnIncompleteBoard(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*BoardDependencies)
	}{
		{name: "sin listado", mutate: func(d *BoardDependencies) { d.List = nil }},
		{name: "sin detalle", mutate: func(d *BoardDependencies) { d.Detail = nil }},
		{name: "sin transición", mutate: func(d *BoardDependencies) { d.Transition = nil }},
		{name: "sin comentario", mutate: func(d *BoardDependencies) { d.Comment = nil }},
		{name: "sin tomar", mutate: func(d *BoardDependencies) { d.Take = nil }},
		{name: "sin asignar", mutate: func(d *BoardDependencies) { d.Assign = nil }},
		{name: "sin cuentas", mutate: func(d *BoardDependencies) { d.Accounts = nil }},
		{name: "sin áreas", mutate: func(d *BoardDependencies) { d.Areas = nil }},
		{name: "sin nombres de cuentas", mutate: func(d *BoardDependencies) { d.AssigneeNames = nil }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			board := panelBoardFakes()
			tc.mutate(board)

			_, err := NewHandler(Dependencies{
				Sessions: &stubSessions{},
				Login:    stubLogin{},
				Lockout:  stubLockout{},
				Assets:   Assets{},
				Board:    board,
				Settings: panelSettingsFakes(),
				Clients:  panelClientsFakes(),
				Reports:  panelReportsFakes(),
				Loyalty:  panelLoyaltyFakes(),
			})
			if err == nil {
				t.Fatal("NewHandler() = nil error, se espera el rechazo fail-closed")
			}
		})
	}

	t.Run("sin board", func(t *testing.T) {
		_, err := NewHandler(Dependencies{
			Sessions: &stubSessions{},
			Login:    stubLogin{},
			Lockout:  stubLockout{},
			Assets:   Assets{},
			Settings: panelSettingsFakes(),
			Clients:  panelClientsFakes(),
			Reports:  panelReportsFakes(),
			Loyalty:  panelLoyaltyFakes(),
		})
		if err == nil {
			t.Fatal("NewHandler() = nil error, se espera el rechazo de un panel sin board")
		}
	})
}

// rejection is a semantic failure with the given sentence, built through the domain's own
// constructor: the transport's rule is "whatever the use case wrote, verbatim", and a test of
// it has to carry the same TYPE the use case returns (a plain error would take the 500 branch).
func rejection(sentence string) error {
	return domain.NewSemanticError(domain.CodeTicketNotFound, sentence)
}

// --- the assignee column (T6 S3a) -------------------------------------------

// TestBoardRendersTheAssigneeNameInsteadOfTheUUID pins the reason this slice exists: a row assigned
// to somebody else shows that person's NAME, resolved with ONE narrow read for the whole page (the
// ids deduplicated), and the account's UUID never reaches the document.
func TestBoardRendersTheAssigneeNameInsteadOfTheUUID(t *testing.T) {
	const first = "11111111-1111-4111-8111-111111111111"
	const second = "22222222-2222-4222-8222-222222222222"

	board := panelBoardFakes()
	board.List = &visibilityBoard{tickets: []dto.TicketRecord{
		boardTicket(first, "nuevo", otherAccount),
		boardTicket(second, "nuevo", otherAccount),
	}}
	names := &stubAssigneeNames{names: map[string]string{otherAccount: "Ana Pérez"}}
	board.AssigneeNames = names
	// El board lo lee el Owner: la visibilidad de RF8 es de la persona, y un staff no vería el
	// ticket asignado a otra cuenta (y entonces no habría nombre que resolver).
	board.Accounts = &stubStanding{standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleOwner)}}
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := get(panel, "/", "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Ana Pérez") {
		t.Fatalf("la fila no muestra el nombre de la cuenta asignada; el cuerpo es\n%s", body)
	}
	if strings.Contains(body, otherAccount) {
		t.Fatalf("el board sigue mostrando el UUID de la cuenta asignada; el cuerpo es\n%s", body)
	}
	if len(names.reads) != 1 {
		t.Fatalf("lecturas de nombres = %d, se espera una por página", len(names.reads))
	}
	if got := names.reads[0]; len(got) != 1 || got[0] != otherAccount {
		t.Fatalf("la lectura pidió %v, se esperaba una sola vez la cuenta repetida", got)
	}
}

// TestBoardFallsBackToTheIDWhenTheAccountHasNoRow pins the honest degradation: an id the read does
// not answer (an account deleted after the assignment) renders as the id the page already had — not a
// blank cell, and not a 500.
func TestBoardFallsBackToTheIDWhenTheAccountHasNoRow(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	board := panelBoardFakes()
	board.List = &visibilityBoard{tickets: []dto.TicketRecord{boardTicket(ticket, "nuevo", otherAccount)}}
	board.AssigneeNames = &stubAssigneeNames{}
	board.Accounts = &stubStanding{standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleOwner)}}
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := get(panel, "/", "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / con una cuenta sin fila = %d, se espera 200", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, otherAccount) {
		t.Fatalf("la fila quedó en blanco en vez de mostrar el id conocido; el cuerpo es\n%s", body)
	}
}

// TestBoardFailsClosedWhenTheNameReadBreaks pins the one case that is NOT a degradation: a store that
// cannot answer the names is the board's read failing, and the panel answers its single 500 instead of
// quietly rendering UUIDs where names belong (the same rule the area read follows).
func TestBoardFailsClosedWhenTheNameReadBreaks(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	board := panelBoardFakes()
	board.List = &visibilityBoard{tickets: []dto.TicketRecord{boardTicket(ticket, "nuevo", otherAccount)}}
	board.AssigneeNames = &stubAssigneeNames{err: errors.New("disco lleno")}
	board.Accounts = &stubStanding{standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleOwner)}}
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := get(panel, "/", "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET / con la lectura de nombres rota = %d, se espera 500", rec.Code)
	}
}

// TestBoardNamesTheFilteredAssigneeInsteadOfTheUUID pins B3's assignee chip: a filter that names an
// account whose id is NOT among the page's rows — a view with no tickets of that person, a page past
// the last one — used to print `asignado a <uuid>`, because the page's name read resolves the
// VISIBLE assignees and the filter was never one of them. The chip's label now comes from the same
// narrow read, so the identifier never reaches the document.
//
// The filter keeps its SEMANTICS: the query still narrows by that account, the chip still removes
// exactly that narrowing, and the only thing that changed is where its label comes from. The value
// the filter FORM carries is still the submitted id — that field is what a person types or pastes,
// and turning it into a selector of the team is S3b's own work, not this row's.
func TestBoardNamesTheFilteredAssigneeInsteadOfTheUUID(t *testing.T) {
	const filtered = otherAccount

	board := panelBoardFakes()
	list := &visibilityBoard{}
	board.List = list
	names := &stubAssigneeNames{names: map[string]string{filtered: "Ana Pérez"}}
	board.AssigneeNames = names
	board.Accounts = &stubStanding{standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleOwner)}}
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := get(panel, "/?assignee="+filtered, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / con el filtro de asignado = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Quitar «asignado a Ana Pérez»") {
		t.Fatalf("el chip del filtro no muestra el nombre de la cuenta; el cuerpo es\n%s", body)
	}
	if strings.Contains(body, "asignado a "+filtered) {
		t.Fatalf("el chip del filtro sigue mostrando el UUID de la cuenta; el cuerpo es\n%s", body)
	}

	// La lectura que resuelve el chip es la misma del slice, y pide el id del FILTRO: la página no
	// trae ninguna fila que lo nombre.
	if len(names.reads) != 1 {
		t.Fatalf("lecturas de nombres = %d, se espera una", len(names.reads))
	}
	if got := names.reads[0]; len(got) != 1 || got[0] != filtered {
		t.Fatalf("la lectura pidió %v, se esperaba una sola vez la cuenta del filtro", got)
	}

	// El filtro no cambió de semántica: el mismo recorte por cuenta, y el chip quita sólo eso.
	if got := list.queries[0].AssignedTo; got != filtered {
		t.Fatalf("la consulta recortó por %q, se espera la cuenta del filtro", got)
	}
	if !strings.Contains(body, `href="/">Quitar «asignado a Ana Pérez»`) {
		t.Fatalf("el chip no apunta a la misma vista sin el filtro; el cuerpo es\n%s", body)
	}
}

// TestTheAssigneeFilterIsNamedOnceAlongsideItsPage pins the deduplication: when the page's rows DO
// name the filtered account, the filter adds nothing to the read — one request asks for that id
// once, not twice — and the chip still shows the name.
func TestTheAssigneeFilterIsNamedOnceAlongsideItsPage(t *testing.T) {
	const (
		ticket   = "11111111-1111-4111-8111-111111111111"
		filtered = otherAccount
	)

	board := panelBoardFakes()
	board.List = &visibilityBoard{tickets: []dto.TicketRecord{boardTicket(ticket, "nuevo", filtered)}}
	names := &stubAssigneeNames{names: map[string]string{filtered: "Ana Pérez"}}
	board.AssigneeNames = names
	board.Accounts = &stubStanding{standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleOwner)}}
	panel := buildBoardPanel(t, signedIn(t), board)

	body := get(panel, "/?assignee="+filtered, "127.0.0.1:3002", authenticated()).Body.String()

	if !strings.Contains(body, "Quitar «asignado a Ana Pérez»") {
		t.Fatalf("el chip del filtro no muestra el nombre de la cuenta; el cuerpo es\n%s", body)
	}
	if len(names.reads) != 1 {
		t.Fatalf("lecturas de nombres = %d, se espera una", len(names.reads))
	}
	if got := names.reads[0]; len(got) != 1 || got[0] != filtered {
		t.Fatalf("la lectura pidió %v, se espera la cuenta una sola vez", got)
	}
}

// TestTheAssigneeFilterKeepsTheChipsOwners pins the two labels that are NOT an account id: the
// unassigned pool and the caller's own queue never reach the name read, and they keep their own
// copy.
func TestTheAssigneeFilterKeepsTheChipsOwners(t *testing.T) {
	cases := []struct {
		filter string
		want   string
	}{
		{filter: assigneeNone, want: "Quitar «sin asignar»"},
		{filter: boardAccount, want: "Quitar «asignados a mí»"},
	}

	for _, tc := range cases {
		t.Run(tc.filter, func(t *testing.T) {
			board := panelBoardFakes()
			names := &stubAssigneeNames{}
			board.AssigneeNames = names
			panel := buildBoardPanel(t, signedIn(t), board)

			body := get(panel, "/?assignee="+tc.filter, "127.0.0.1:3002", authenticated()).Body.String()

			if !strings.Contains(body, tc.want) {
				t.Fatalf("el chip no dice %q; el cuerpo es\n%s", tc.want, body)
			}
			if len(names.reads) != 0 {
				t.Fatalf("el chip leyó nombres para %q: %v", tc.filter, names.reads)
			}
		})
	}
}
