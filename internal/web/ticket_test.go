package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the single-ticket document (S4 of T5, which closes backlog
// R3-board-transition-as-a-text-field) as the TRANSPORT sees it: the route and its codes, the
// facts it renders, the forms it offers, and the reason the page exists — the transition is
// CHOSEN from exactly the transitions the server already answered for that one ticket instead of
// being typed into a text field.
//
// Everything here goes through httptest against the doubles of board_test.go. No SQLite is opened
// and no use case runs: the visibility rule, the role filter of the transitions and B6's
// confirmation stay inside the application layer and have their own suites. What the doubles
// model is what the transport is responsible for — the reads it asks for, the caller it resolves,
// and the answer it maps to a status or to a document.

// ticketDetail settles a panel whose one-ticket read answers the given detail, with the staff
// caller of the suite (an empty area list, unless the test scripts one).
func ticketDetail(t *testing.T, detail dto.BoardTicketDetail) *Handler {
	t.Helper()
	board := panelBoardFakes()
	board.Detail = &stubBoardDetail{detail: detail}
	return buildBoardPanel(t, signedIn(t), board)
}

// oneTicket is a ticket with the facts the page shows: a type, an area, a deadline and a close.
func oneTicket(id, state, assignee string) dto.TicketRecord {
	ticket := boardTicket(id, state, assignee)
	ticket.AreaID = "area-1"
	ticket.DeadlineAt = "2026-02-01T00:00:00.000Z"
	return ticket
}

// offeredDetail is the one-ticket read answering oneTicket plus the given transitions.
func offeredDetail(ticket dto.TicketRecord, transitions ...dto.BoardTransition) dto.BoardTicketDetail {
	return dto.BoardTicketDetail{
		Ticket:      dto.TicketView{Ticket: ticket},
		Transitions: transitions,
	}
}

// optionPattern is the `<option value="…">` of the detail's select. The page has exactly one
// select, so the values it matches are the whole offer.
var optionPattern = regexp.MustCompile(`<option value="([^"]*)">`)

// formOf returns the fragment of the document from the given form action to the form's closing
// tag, so a test reads the fields of ONE form and never of the page.
func formOf(t *testing.T, body, action string) string {
	t.Helper()
	at := strings.Index(body, `action="`+action+`"`)
	if at < 0 {
		t.Fatalf("el documento no tiene un formulario que postee a %s; el cuerpo es\n%s", action, body)
	}
	rest := body[at:]
	end := strings.Index(rest, "</form>")
	if end < 0 {
		t.Fatalf("el formulario de %s no cierra; el cuerpo es\n%s", action, body)
	}
	return rest[:end]
}

// TestTicketDetailRendersTheFactsAndTheServerOfferedTransitions pins the page and the reason it
// exists: 200 with the ticket's identifying facts, and a select whose options are EXACTLY the
// transitions the detail answered — no re-filtering here, and no target the server did not offer.
func TestTicketDetailRendersTheFactsAndTheServerOfferedTransitions(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	ticketRecord := oneTicket(ticket, "nuevo", boardAccount)
	ticketRecord.ClosedAt = "2026-01-20T10:00:00.000Z"
	board := panelBoardFakes()
	board.Detail = &stubBoardDetail{detail: offeredDetail(ticketRecord,
		dto.BoardTransition{State: "atendido"},
		dto.BoardTransition{State: "derivado", Notifies: true},
	)}
	board.Areas = &stubAreas{areas: []domain.Area{{ID: "area-1", Name: "Ventas"}}}
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := get(panel, "/tickets/"+ticket, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tickets/{id} = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		dto.ConsultaTicketTypeName, // el tipo del ticket
		"nuevo",                    // su estado actual
		"Ventas",                   // el NOMBRE del área, no su UUID
		"vos",                      // el asignado, como lo muestra el board
		"2026-02-01T00:00:00.000Z", // el vencimiento del estado actual
		"2026-01-20T10:00:00.000Z", // el instante de cierre, porque está presente
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el detalle del ticket no contiene %q; el cuerpo es\n%s", want, body)
		}
	}

	// The select offers EXACTLY the detail's transitions, in the order the configuration declares
	// them. A state the read did not answer cannot be offered: that would be the panel inventing
	// a target the server refused to compute (B2/B6).
	form := formOf(t, body, "/tickets/"+ticket+"/transicion")
	matches := optionPattern.FindAllStringSubmatch(form, -1)
	offered := make([]string, 0, len(matches))
	for _, match := range matches {
		offered = append(offered, match[1])
	}
	if got, want := strings.Join(offered, ","), "atendido,derivado"; got != want {
		t.Fatalf("el select ofrece %q, se esperan exactamente las transiciones del detalle %q", got, want)
	}
	if strings.Contains(form, `value="resuelto"`) {
		t.Fatalf("el select ofrece un destino que el detalle no respondió; el formulario es\n%s", form)
	}
	// The state is CHOSEN: the field the transition route reads is inside a select, never a text
	// input the person types into (that was the defect R3-board-transition-as-a-text-field).
	if !strings.Contains(form, `<select id="ticket-state" name="state">`) {
		t.Fatalf("el estado destino no se elige de un select; el formulario es\n%s", form)
	}
}

// TestTicketDetailFormsCarryTheTokenAndTheBoardView pins the three fields every action needs to
// keep working: the CSRF token of C6, and the `f_*` filters of the board view the ticket was
// opened from, so the POST lands the person back on the page they were reading (B1).
//
// The FOUR actions are walked, `asignar` included: that form is the one that only renders under
// `CanAssign`, so the page is built for the owner — a template that dropped the token (or the
// filters) inside the assign form would otherwise be invisible to this suite.
func TestTicketDetailFormsCarryTheTokenAndTheBoardView(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	board := panelBoardFakes()
	board.Detail = &stubBoardDetail{detail: offeredDetail(oneTicket(ticket, "nuevo", ""),
		dto.BoardTransition{State: "atendido"})}
	board.Accounts = &stubStanding{standing: dto.AccountEligibility{
		Exists:  true,
		Enabled: true,
		Role:    string(auth.RoleOwner),
	}}
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := get(panel, "/tickets/"+ticket+"?area=area-1&state=nuevo&page=2", "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tickets/{id} = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()

	for _, action := range []string{
		"/tickets/" + ticket + "/transicion",
		"/tickets/" + ticket + "/comentario",
		"/tickets/" + ticket + "/tomar",
		"/tickets/" + ticket + "/asignar",
	} {
		form := formOf(t, body, action)
		if !strings.Contains(form, `name="csrf" value="`+testCSRFToken+`"`) {
			t.Fatalf("el formulario de %s no repite el token CSRF; el formulario es\n%s", action, form)
		}
		for _, field := range []string{
			`name="f_area" value="area-1"`,
			`name="f_state" value="nuevo"`,
			`name="f_page" value="2"`,
		} {
			if !strings.Contains(form, field) {
				t.Fatalf("el formulario de %s no conserva la vista del board (%s); es\n%s", action, field, form)
			}
		}
	}

	// The comment form keeps the board's own field name, so the POST it feeds is unchanged.
	if !strings.Contains(body, `name="text"`) {
		t.Fatalf("el formulario de comentario no usa el campo del board; el cuerpo es\n%s", body)
	}
	// And the way back is the filtered board, not its first page.
	if !strings.Contains(body, `href="/?area=area-1&amp;page=2&amp;state=nuevo"`) {
		t.Fatalf("el detalle no ofrece volver a la vista de la que se abrió; el cuerpo es\n%s", body)
	}
}

// TestTicketDetailOffersTakeOnlyForTheUnassigned pins the first half of B2's render rule: "tomar"
// is offered on a ticket in the unassigned pool and withdrawn as soon as somebody has it. The
// form is the interface, never the control — the use case re-asserts the precondition.
func TestTicketDetailOffersTakeOnlyForTheUnassigned(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"
	const takeAction = "/tickets/" + ticket + "/tomar"

	cases := []struct {
		name     string
		assignee string
		want     bool
	}{
		{name: "sin asignar", assignee: "", want: true},
		{name: "asignado a otra persona", assignee: otherAccount, want: false},
		{name: "asignado a mí", assignee: boardAccount, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			panel := ticketDetail(t, offeredDetail(oneTicket(ticket, "nuevo", tc.assignee),
				dto.BoardTransition{State: "atendido"}))

			body := get(panel, "/tickets/"+ticket, "127.0.0.1:3002", boardCookies()).Body.String()

			if got := strings.Contains(body, takeAction); got != tc.want {
				t.Fatalf("el detalle ofrece «tomar» = %v, se espera %v; el cuerpo es\n%s", got, tc.want, body)
			}
		})
	}
}

// TestTicketDetailOffersAssignOnlyToTheOwnerAndTheAdmin pins the other half of B2's render rule:
// assignment is people management, so the page offers it to owner and admin and never to staff.
func TestTicketDetailOffersAssignOnlyToTheOwnerAndTheAdmin(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	cases := []struct {
		role   auth.Role
		offers bool
	}{
		{role: auth.RoleStaff, offers: false},
		{role: auth.RoleOwner, offers: true},
		{role: auth.RoleAdmin, offers: true},
	}

	for _, tc := range cases {
		t.Run(string(tc.role), func(t *testing.T) {
			board := panelBoardFakes()
			board.Detail = &stubBoardDetail{detail: offeredDetail(oneTicket(ticket, "nuevo", otherAccount),
				dto.BoardTransition{State: "atendido"})}
			board.Accounts = &stubStanding{standing: dto.AccountEligibility{
				Exists:  true,
				Enabled: true,
				Role:    string(tc.role),
			}}
			panel := buildBoardPanel(t, signedIn(t), board)

			body := get(panel, "/tickets/"+ticket, "127.0.0.1:3002", boardCookies()).Body.String()

			if got := strings.Contains(body, "/tickets/"+ticket+"/asignar"); got != tc.offers {
				t.Fatalf("el detalle ofrece «asignar» = %v, se espera %v; el cuerpo es\n%s", got, tc.offers, body)
			}
			if tc.offers && !strings.Contains(body, `name="account"`) {
				t.Fatalf("el formulario de asignación no lleva la cuenta destino; el cuerpo es\n%s", body)
			}
		})
	}
}

// TestTicketDetailOfAMissingOrInvisibleTicketAnswers404 pins the pair that makes the status mean
// something, and the pair that keeps it from meaning TOO much:
//
//   - a ticket that does not exist is a 404, so a monitor, a cache or a proxy can tell "there is
//     no such document" from "here it is" (the status this screen was missing);
//   - a ticket that EXISTS but this caller cannot see answers byte for byte the same thing — same
//     status, same body — because the use case resolves both with the listing's visibility rule
//     (B2). A different status for the invisible one would turn the code into an existence oracle,
//     which is exactly what the indistinguishability rule forbids.
//
// The pin is the STATUS CODE, never the sentence: the sentence is the use case's and may be
// reworded without touching this contract. A broken store is the ONLY 500, and it is a third,
// different answer on purpose.
func TestTicketDetailOfAMissingOrInvisibleTicketAnswers404(t *testing.T) {
	const (
		sentence  = "no existe un ticket con ese identificador."
		missing   = "22222222-2222-4222-8222-222222222222" // ninguna fila lo lleva
		invisible = "11111111-1111-4111-8111-111111111111" // existe, fuera de la vista del caller
	)

	cases := []struct {
		name   string
		ticket string
	}{
		{name: "no existe", ticket: missing},
		{name: "existe y no se ve", ticket: invisible},
	}

	bodies := make(map[string]string, len(cases))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			board := panelBoardFakes()
			// The use case answers ONE rejection for both cases: that is the rule the panel
			// inherits, and the double carries it verbatim.
			board.Detail = &stubBoardDetail{err: rejection(sentence)}
			panel := buildBoardPanel(t, signedIn(t), board)

			rec := get(panel, "/tickets/"+tc.ticket, "127.0.0.1:3002", boardCookies())

			if rec.Code != http.StatusNotFound {
				t.Fatalf("el detalle de un ticket que no se puede mostrar = %d, se espera 404", rec.Code)
			}
			body := rec.Body.String()
			// Nothing about the ticket is rendered: no facts, no forms, no identifier.
			for _, unwanted := range []string{tc.ticket, `name="state"`, "/tomar", "/asignar"} {
				if strings.Contains(body, unwanted) {
					t.Fatalf("el detalle de un ticket que no se puede mostrar contiene %q, y no debería revelar nada; el cuerpo es\n%s", unwanted, body)
				}
			}
			bodies[tc.name] = body
		})
	}

	// The pair, and the whole point of the row: the two answers are the SAME answer. The CSRF
	// token is the session's, so the suite's cookies make both documents byte-identical.
	if got, want := bodies["no existe"], bodies["existe y no se ve"]; got != want {
		t.Fatalf("el 404 de un ticket inexistente y el de uno invisible difieren:\nno existe:\n%s\ninvisible:\n%s", got, want)
	}
}

// TestTicketDetailOfABrokenStoreAnswers500 pins the ONLY third answer: a store that cannot answer
// is the panel's generic 500, never a 404 and never the sentence of a missing ticket — the two are
// never merged, in either direction.
func TestTicketDetailOfABrokenStoreAnswers500(t *testing.T) {
	const (
		ticket   = "11111111-1111-4111-8111-111111111111"
		sentence = "no existe un ticket con ese identificador."
	)

	board := panelBoardFakes()
	board.Detail = &stubBoardDetail{err: errStubStore}
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := get(panel, "/tickets/"+ticket, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("el detalle con el almacén roto = %d, se espera 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), sentence) {
		t.Fatalf("el 500 repite la sentencia de un ticket inexistente; el cuerpo es\n%s", rec.Body.String())
	}
}

// visibilityDetailStub answers one visible ticket and the use case's not-found rejection for every
// other id. It models the case where the detail can tell visibility apart while the AREA store is
// in a failure window: reading the detail first would make the visible id answer 500 and the
// invisible/missing ids answer 404, turning the status into an existence oracle.
type visibilityDetailStub struct {
	visibleID string
	sentence  string
	called    []string
}

func (s *visibilityDetailStub) Execute(_ context.Context, _ auth.Caller, ticketID string) (dto.BoardTicketDetail, error) {
	s.called = append(s.called, ticketID)
	if ticketID == s.visibleID {
		return offeredDetail(oneTicket(ticketID, "nuevo", "")), nil
	}
	return dto.BoardTicketDetail{}, rejection(s.sentence)
}

// TestTicketDetailAreaStoreFailureIsNotAVisibilityOracle pins backlog row
// R1-detail-visibility-window-500: during an area-store failure the detail MUST NOT distinguish a
// visible ticket from an invisible or nonexistent one — all three ids answer the same 500 and the
// same body, and the detail is not even consulted. Normal rendering with readable areas is pinned
// separately by TestTicketDetailRendersTheFactsAndTheServerOfferedTransitions.
func TestTicketDetailAreaStoreFailureIsNotAVisibilityOracle(t *testing.T) {
	const (
		visible   = "11111111-1111-4111-8111-111111111111"
		invisible = "22222222-2222-4222-8222-222222222222"
		missing   = "33333333-3333-4333-8333-333333333333"
		sentence  = "no existe un ticket con ese identificador."
	)

	board := panelBoardFakes()
	board.Areas = &stubAreas{err: errStubStore}
	detail := &visibilityDetailStub{visibleID: visible, sentence: sentence}
	board.Detail = detail
	panel := buildBoardPanel(t, signedIn(t), board)

	type answer struct {
		code int
		body string
	}
	answers := map[string]answer{}
	for _, tc := range []struct{ name, ticket string }{
		{name: "visible", ticket: visible},
		{name: "invisible", ticket: invisible},
		{name: "inexistente", ticket: missing},
	} {
		rec := get(panel, "/tickets/"+tc.ticket, "127.0.0.1:3002", boardCookies())
		body := rec.Body.String()
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET /tickets/%s con el almacén de áreas roto = %d, se espera 500 indistinto para todos los ids", tc.ticket, rec.Code)
		}
		for _, unwanted := range []string{tc.ticket, sentence} {
			if strings.Contains(body, unwanted) {
				t.Fatalf("el 500 del detalle (%s) contiene %q y revela identidad o visibilidad; el cuerpo es\n%s", tc.name, unwanted, body)
			}
		}
		answers[tc.name] = answer{code: rec.Code, body: body}
	}

	if len(detail.called) != 0 {
		t.Fatalf("el detalle se leyó durante la falla del almacén de áreas: %v", detail.called)
	}
	for _, name := range []string{"invisible", "inexistente"} {
		if answers[name] != answers["visible"] {
			t.Fatalf("la respuesta de %s difiere de la del ticket visible:\nvisible: %+v\n%s: %+v", name, answers["visible"], name, answers[name])
		}
	}
}

// TestTicketDetailRequiresASession pins B1's first column for the new document: without a session
// it is the same 303 to the login the board answers, so the page adds no anonymous surface.
func TestTicketDetailRequiresASession(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	detail := &stubBoardDetail{detail: offeredDetail(oneTicket(ticket, "nuevo", ""),
		dto.BoardTransition{State: "atendido"})}
	board := panelBoardFakes()
	board.Detail = detail
	// No session: the store has nothing for the cookie.
	panel := buildBoardPanel(t, &stubSessions{touchFound: true}, board)

	rec := get(panel, "/tickets/"+ticket, "127.0.0.1:3002", nil)

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("GET /tickets/{id} sin sesión = %d → %q, se espera 303 /login", rec.Code, rec.Header().Get("Location"))
	}
	if len(detail.ids) != 0 {
		t.Fatalf("el detalle se leyó sin sesión (%v): el documento no tiene columna anónima", detail.ids)
	}
}

// TestTicketDetailRefusesEveryOtherMethod pins the method rule of the new document: the route is
// a GET, and anything else answers the panel's Spanish 405 with its `Allow` header — checked
// INSIDE the handler, because the mux's own refusal is a bare English line.
func TestTicketDetailRefusesEveryOtherMethod(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"
	panel := ticketDetail(t, offeredDetail(oneTicket(ticket, "nuevo", ""), dto.BoardTransition{State: "atendido"}))

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		rec := issue(panel, method, "/tickets/"+ticket, "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /tickets/{id} = %d, se espera 405", method, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
			t.Fatalf("%s /tickets/{id} Allow = %q, se espera %q", method, allow, http.MethodGet)
		}
		if !strings.Contains(rec.Body.String(), msgMethodNotAllowed) {
			t.Fatalf("%s /tickets/{id} no responde el 405 en español; el cuerpo es\n%s", method, rec.Body.String())
		}
	}
}

// TestTicketDetailSaysWhenNoTransitionIsOffered pins the empty answer: the use case can offer no
// transition at all (a terminal state, or no transition above the caller's role), and the page
// then says so instead of rendering a select with nothing in it.
func TestTicketDetailSaysWhenNoTransitionIsOffered(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"
	panel := ticketDetail(t, offeredDetail(oneTicket(ticket, "resuelto", "")))

	rec := get(panel, "/tickets/"+ticket, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tickets/{id} sin transiciones = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, `/transicion`) {
		t.Fatalf("el detalle ofrece un formulario de transición sin transiciones; el cuerpo es\n%s", body)
	}
	if !strings.Contains(body, "no tiene cambios de estado disponibles") {
		t.Fatalf("el detalle no dice que no hay cambios de estado disponibles; el cuerpo es\n%s", body)
	}
	// The other two actions are still there: the ticket can be commented (and taken, if unassigned).
	if !strings.Contains(body, "/tickets/"+ticket+"/comentario") {
		t.Fatalf("el detalle perdió el formulario de comentario; el cuerpo es\n%s", body)
	}
}

// TestBoardRowLinksToTheDetailInsteadOfAskingForTheState pins the board's half of the backlog
// row: the per-row transition form is gone — the target state is never typed — and the row links
// to the detail preserving the filters of the view it is on.
func TestBoardRowLinksToTheDetailInsteadOfAskingForTheState(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	board := panelBoardFakes()
	board.List = &visibilityBoard{tickets: []dto.TicketRecord{oneTicket(ticket, "nuevo", "")}}
	board.Areas = &stubAreas{areas: []domain.Area{{ID: "area-1", Name: "Ventas"}}}
	panel := buildBoardPanel(t, signedIn(t), board)

	rec := get(panel, "/?area=area-1&state=nuevo", "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()

	// The row offers the detail, with the view it was read in.
	want := `href="/tickets/` + ticket + `?area=area-1&amp;state=nuevo"`
	if !strings.Contains(body, want) {
		t.Fatalf("la fila no enlaza al detalle del ticket con los filtros de la vista (%s); el cuerpo es\n%s", want, body)
	}
	// The transition form is gone: the POST the row used to make is now made from the detail.
	if strings.Contains(body, "/tickets/"+ticket+"/transicion") {
		t.Fatalf("la fila sigue ofreciendo el formulario de transición; el cuerpo es\n%s", body)
	}

	// Inside the row's action cell there is no `state` field at all: the target is chosen on the
	// detail page, never typed here.
	cell := body[strings.Index(body, `<td class="board-actions">`):]
	cell = cell[:strings.Index(cell, "</td>")]
	if strings.Contains(cell, `name="state"`) {
		t.Fatalf("la fila del board todavía pide el estado destino; la celda es\n%s", cell)
	}

	// The FILTER keeps its `state` field, deliberately: `state` is B3's query key and it travels
	// in the chips, the pagination links and the detail link. What the slice removed is the
	// per-row transition input, so this pins both halves of the narrow claim — the filter is not
	// the defect and must not be renamed away.
	if !strings.Contains(body, `id="filter-state" name="state"`) {
		t.Fatalf("el filtro del board perdió su campo `state`, que es la clave de B3; el cuerpo es\n%s", body)
	}
}

// TestTheDetailRouteDoesNotSwallowTheFourActions pins the routes apart: the four POSTs of B1 keep
// their own paths, so adding one document did not turn them into the detail's 405.
//
// All FOUR are walked, each with its own submission: pinning only the transition would leave the
// other three covered by implication, and a mux that sent `comentario`, `tomar` or `asignar` to the
// transition handler (or to the detail) would still leave this suite green.
func TestTheDetailRouteDoesNotSwallowTheFourActions(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	cases := []struct {
		name string
		path string
		form url.Values
		// own is the stub count that proves the POST reached THIS action's use case and no
		// other: the four are counted apart because the point is which one ran.
		own func(transition *stubTransition, comment *stubComment, take *stubTake, assign *stubAssign) int
	}{
		{
			name: "transición",
			path: "/tickets/" + ticket + "/transicion",
			form: boardForm(map[string]string{formFieldState: "atendido"}),
			own: func(transition *stubTransition, _ *stubComment, _ *stubTake, _ *stubAssign) int {
				return len(transition.cmds)
			},
		},
		{
			name: "comentario",
			path: "/tickets/" + ticket + "/comentario",
			form: boardForm(map[string]string{formFieldNote: "el cliente confirmó el turno"}),
			own: func(_ *stubTransition, comment *stubComment, _ *stubTake, _ *stubAssign) int {
				return len(comment.notes)
			},
		},
		{
			name: "tomar",
			path: "/tickets/" + ticket + "/tomar",
			form: boardForm(nil),
			own: func(_ *stubTransition, _ *stubComment, take *stubTake, _ *stubAssign) int {
				return len(take.cmds)
			},
		},
		{
			name: "asignar",
			path: "/tickets/" + ticket + "/asignar",
			form: boardForm(map[string]string{formFieldAccount: otherAccount}),
			own: func(_ *stubTransition, _ *stubComment, _ *stubTake, assign *stubAssign) int {
				return len(assign.cmds)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			board := panelBoardFakes()
			board.Detail = &stubBoardDetail{detail: offeredDetail(oneTicket(ticket, "nuevo", ""),
				dto.BoardTransition{State: "atendido"})}
			transition, comment, take, assign := &stubTransition{}, &stubComment{}, &stubTake{}, &stubAssign{}
			board.Transition, board.Comment, board.Take, board.Assign = transition, comment, take, assign
			panel := buildBoardPanel(t, signedIn(t), board)

			rec := post(panel, tc.path, "127.0.0.1:3002", boardCookies(), tc.form)

			if rec.Code != http.StatusSeeOther {
				t.Fatalf("POST %s = %d, se espera 303", tc.path, rec.Code)
			}
			own := tc.own(transition, comment, take, assign)
			total := len(transition.cmds) + len(comment.notes) + len(take.cmds) + len(assign.cmds)
			if own != 1 || total != 1 {
				t.Fatalf("POST %s: su caso de uso se ejecutó %d vez/veces y el total de acciones fue %d, se espera 1 y 1",
					tc.path, own, total)
			}
		})
	}
}

// errStubStore is the store failure of the detail's own cases: it is not a semantic answer, so it
// must surface as the panel's 500 and never as a missing ticket.
var errStubStore = stubStoreError("base rota")

// stubStoreError is a plain error, declared as a type so the suite does not need a dependency for
// the one failure it has to model.
type stubStoreError string

func (e stubStoreError) Error() string { return string(e) }

// --- the assignee of the ticket (T6 S3a) -----------------------------------

// TestTicketDetailRendersTheAssigneeName pins the same resolution on the single-ticket document: a
// ticket assigned to somebody else shows that person's name, and an id the narrow read does not answer
// keeps the id the page already had — never a blank cell and never a 500.
func TestTicketDetailRendersTheAssigneeName(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	cases := []struct {
		name string
		// names is what the narrow read answers; nil is "no such account".
		names map[string]string
		// want is the text the Asignado row must show; keepID says that text IS the id, so the
		// "never the UUID" assertion only applies when it is not.
		want   string
		keepID bool
	}{
		{name: "nombre resuelto", names: map[string]string{otherAccount: "Ana Pérez"}, want: "Ana Pérez"},
		{name: "cuenta sin fila", names: nil, want: otherAccount, keepID: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			board := panelBoardFakes()
			board.Detail = &stubBoardDetail{detail: offeredDetail(
				oneTicket(ticket, "nuevo", otherAccount),
				dto.BoardTransition{State: "atendido"},
			)}
			board.AssigneeNames = &stubAssigneeNames{names: tc.names}
			panel := buildBoardPanel(t, signedIn(t), board)

			rec := get(panel, "/tickets/"+ticket, "127.0.0.1:3002", boardCookies())

			if rec.Code != http.StatusOK {
				t.Fatalf("GET /tickets/{id} = %d, se espera 200", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.want) {
				t.Fatalf("el detalle no muestra %q en la fila del asignado; el cuerpo es\n%s", tc.want, body)
			}
			if !tc.keepID && strings.Contains(body, otherAccount) {
				t.Fatalf("el detalle todavía muestra el UUID del asignado; el cuerpo es\n%s", body)
			}
		})
	}
}
