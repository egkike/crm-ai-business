package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the clients screen (odd/tasks/internal-panel.md, T7: RF3's merge of two duplicate
// rows) as the TRANSPORT sees it: the route and its gate, the two-step confirmation of a destructive
// act, the form refusals that write nothing, the role sentence that comes from the use case, and the
// result the operator reads — including the one warning only this screen can issue (an identifier
// that stayed on the absorbed row).
//
// Everything here goes through httptest against DOUBLES, except the role pin: that one wires the REAL
// usecase.MergeClientsAdmin, because the point of the test is that the sentence is the use case's and
// not a copy this file wrote. The merge itself has its own suites (usecase and repository), and
// duplicating them here would be a second copy that drifts.

// --- doubles --------------------------------------------------------------

// mergeAccount is the account of the authenticated session the suite presents: boardAccount
// (board_test.go), so the panel resolves the caller of every fixture.
const (
	mergeSurvivorID = "11111111-1111-4111-8111-111111111111"
	mergeAbsorbedID = "22222222-2222-4222-8222-222222222222"
)

// clientEntry is one row the fake read answers for one identifier.
type clientEntry struct {
	channel    dto.Channel
	identifier string
	record     dto.ClientRecord
}

// clientLookupCall is one read of the fake store, so a test can pin what the transport asked for.
type clientLookupCall struct {
	channel    dto.Channel
	identifier string
}

// stubClientLookup is the only client read the product has, over an in-memory set of rows: it answers
// the entry whose channel and identifier match the call, and records every read.
type stubClientLookup struct {
	entries []clientEntry
	err     error
	calls   []clientLookupCall
}

func (s *stubClientLookup) ClientByIdentifier(_ context.Context, channel dto.Channel, identifier string) (dto.ClientRecord, bool, error) {
	s.calls = append(s.calls, clientLookupCall{channel: channel, identifier: identifier})
	if s.err != nil {
		return dto.ClientRecord{}, false, s.err
	}
	for _, entry := range s.entries {
		if entry.channel == channel && entry.identifier == identifier {
			return entry.record, true, nil
		}
	}
	return dto.ClientRecord{}, false, nil
}

// stubClientMerge is the merge use case: the command and the caller the transport built are what the
// suite reads, and a scripted result is what the store moved.
type stubClientMerge struct {
	result   dto.ClientMergeResult
	err      error
	commands []dto.ClientMergeCommand
	callers  []auth.Caller
}

func (s *stubClientMerge) Execute(_ context.Context, caller auth.Caller, cmd dto.ClientMergeCommand) (dto.ClientMergeResult, error) {
	s.commands = append(s.commands, cmd)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.ClientMergeResult{}, s.err
	}
	return s.result, nil
}

// stubMergeStore is the persistence port the REAL use case is wired to in the role pin: it answers a
// merge that never happens, and counts the calls so a refusal can prove it wrote nothing.
type stubMergeStore struct {
	calls  int
	result domain.ClientMergeOutcome
	err    error
}

func (s *stubMergeStore) MergeClients(_ context.Context, _ domain.ClientMerge) (domain.ClientMergeOutcome, error) {
	s.calls++
	if s.err != nil {
		return domain.ClientMergeOutcome{}, s.err
	}
	return s.result, nil
}

// clientsFakes is the wiring of a complete clients screen: both rows of the fixtures, and a merge that
// answers what a test scripts.
func clientsFakes() (*ClientsDependencies, *stubClientLookup, *stubClientMerge) {
	lookup := &stubClientLookup{entries: []clientEntry{
		{channel: dto.ChannelPhone, identifier: mergeSurvivorPhone, record: dto.ClientRecord{ID: mergeSurvivorID, DisplayName: "Ana Gómez"}},
		{channel: dto.ChannelPhone, identifier: mergeAbsorbedPhone, record: dto.ClientRecord{ID: mergeAbsorbedID, DisplayName: "Ana G."}},
		{channel: dto.ChannelEmail, identifier: mergeSurvivorEmail, record: dto.ClientRecord{ID: mergeSurvivorID, DisplayName: "Ana Gómez"}},
		{channel: dto.ChannelEmail, identifier: mergeAbsorbedEmail, record: dto.ClientRecord{ID: "33333333-3333-4333-8333-333333333333", DisplayName: "Gómez Ana"}},
	}}
	merge := &stubClientMerge{}
	return &ClientsDependencies{Lookup: lookup, Merge: merge}, lookup, merge
}

// The two fixtures' identifiers. The phone is a fake number: no real identity is ever committed
// (AGENTS.md, and the CI scan that enforces it).
const (
	mergeSurvivorPhone = "+5490000000001"
	mergeAbsorbedPhone = "+5490000000002"
	mergeSurvivorEmail = "ana@example.com"
	mergeAbsorbedEmail = "ana.gomez@example.com"
)

// buildClientsPanel wires the panel over the given clients screen, with the session store and the
// identity read the rest of the transport suite uses. role is the standing of the signed-in account,
// so a test can present an owner, an admin or a staff member.
func buildClientsPanel(t *testing.T, sessions *stubSessions, role auth.Role, clients *ClientsDependencies) *Handler {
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
		Workflow: panelWorkflowFakes(),
		Settings: panelSettingsFakes(),
		Clients:  clients,
	})
}

// mergeForm is one submission of the screen: the two sides, the reason, the token and the action.
func mergeForm(action string) url.Values {
	return boardForm(map[string]string{
		formClientAction:             action,
		formClientSurvivorChannel:    string(dto.ChannelPhone),
		formClientSurvivorIdentifier: mergeSurvivorPhone,
		formClientAbsorbedChannel:    string(dto.ChannelPhone),
		formClientAbsorbedIdentifier: mergeAbsorbedPhone,
		formClientMergeReason:        "son la misma persona, escribió dos veces",
	})
}

// --- the document ---------------------------------------------------------

// TestClientsScreenWithoutSessionRedirectsToLogin pins B1's column for the new document: a request
// without a session never reads a client row and never sees the form.
func TestClientsScreenWithoutSessionRedirectsToLogin(t *testing.T) {
	clients, lookup, _ := clientsFakes()
	panel := buildClientsPanel(t, &stubSessions{}, auth.RoleOwner, clients)

	rec := get(panel, pathSettingsClients, "127.0.0.1:3002", nil)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET %s sin sesión = %d, se espera 303", pathSettingsClients, rec.Code)
	}
	if location := rec.Header().Get("Location"); location != "/login" {
		t.Fatalf("Location = %q, se espera /login", location)
	}
	if len(lookup.calls) != 0 {
		t.Fatalf("la pantalla sin sesión leyó %d clientes; el GET no resuelve nada", len(lookup.calls))
	}
}

// TestClientsScreenRendersTheForm pins the read side: 200 with the two sides of the form, the reason,
// the token every form repeats, and NOT a single client read — the GET resolves nothing.
func TestClientsScreenRendersTheForm(t *testing.T) {
	clients, lookup, _ := clientsFakes()
	panel := buildClientsPanel(t, signedIn(t), auth.RoleOwner, clients)

	rec := get(panel, pathSettingsClients, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, se espera 200", pathSettingsClients, rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Fusionar dos clientes",
		`name="csrf" value="` + testCSRFToken + `"`,
		`action="/settings/clientes/fusionar"`,
		`name="canal_sobreviviente"`,
		`name="identificador_sobreviviente"`,
		`name="canal_absorbido"`,
		`name="identificador_absorbido"`,
		`name="motivo"`,
		`value="fusionar"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el formulario no contiene %q; el cuerpo es\n%s", want, body)
		}
	}
	if len(lookup.calls) != 0 {
		t.Fatalf("el GET resolvió %d clientes; la lectura es del envío, nunca del documento", len(lookup.calls))
	}
}

// TestClientsScreenIsClosedToStaff pins the visibility gate: the screen is Owner and Admin (RF16's
// surface, L4's matrix), so a staff session answers exactly like an account that may no longer act.
func TestClientsScreenIsClosedToStaff(t *testing.T) {
	clients, _, _ := clientsFakes()
	panel := buildClientsPanel(t, signedIn(t), auth.RoleStaff, clients)

	rec := get(panel, pathSettingsClients, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET %s con rol staff = %d, se espera 303 al login", pathSettingsClients, rec.Code)
	}
	if location := rec.Header().Get("Location"); location != "/login" {
		t.Fatalf("Location = %q, se espera /login", location)
	}
}

// TestClientsScreenIsNotMountedWithoutItsWiring pins the documented composition rule of
// Dependencies.Clients: a panel built without the screen answers the panel's own Spanish 404 instead of
// panicking on a nil port (the fixtures of the other slices build exactly that panel).
func TestClientsScreenIsNotMountedWithoutItsWiring(t *testing.T) {
	panel := buildPanel(t, signedIn(t), Assets{})

	for _, path := range []string{pathSettingsClients, pathSettingsClientsMerge} {
		rec := get(panel, path, "127.0.0.1:3002", boardCookies())
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s sin el cableado de clientes = %d, se espera 404", path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), msgNotFound) {
			t.Fatalf("GET %s no responde la frase en español del 404: %s", path, rec.Body.String())
		}
	}
}

// TestClientsScreenRefusesItsOwnPartialWiring pins the other half of that composition rule: a clients
// screen that IS wired must be wired completely, one missing port per message, exactly like every other
// surface of the panel.
func TestClientsScreenRefusesItsOwnPartialWiring(t *testing.T) {
	clients, _, _ := clientsFakes()

	cases := []struct {
		name   string
		mutate func(*ClientsDependencies)
	}{
		{name: "sin la lectura de clientes", mutate: func(d *ClientsDependencies) { d.Lookup = nil }},
		{name: "sin el caso de uso de la fusión", mutate: func(d *ClientsDependencies) { d.Merge = nil }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wiring := &ClientsDependencies{Lookup: clients.Lookup, Merge: clients.Merge}
			tc.mutate(wiring)

			board := panelBoardFakes()
			board.Accounts = &stubStanding{standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleOwner)}}

			_, err := NewHandler(Dependencies{
				Sessions: &stubSessions{},
				Login:    stubLogin{},
				Lockout:  stubLockout{},
				Board:    board,
				Workflow: panelWorkflowFakes(),
				Settings: panelSettingsFakes(),
				Clients:  wiring,
			})
			if err == nil {
				t.Fatalf("NewHandler() = nil error, se espera el rechazo fail-closed del cableado parcial")
			}
		})
	}
}

// --- the write route ------------------------------------------------------

// TestClientsMergeWithoutCSRFIsForbidden pins C6/B1 on the new write: 403 with no read and no merge, so
// a request without the double-submit token cannot even resolve which rows the form names.
func TestClientsMergeWithoutCSRFIsForbidden(t *testing.T) {
	clients, lookup, merge := clientsFakes()
	panel := buildClientsPanel(t, signedIn(t), auth.RoleOwner, clients)

	form := mergeForm(actionConfirmMergeClients)
	form.Del(formFieldCSRF)

	rec := post(panel, pathSettingsClientsMerge, "127.0.0.1:3002", authenticated(), form)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST %s sin CSRF = %d, se espera 403", pathSettingsClientsMerge, rec.Code)
	}
	if len(lookup.calls) != 0 || len(merge.commands) != 0 {
		t.Fatalf("el POST sin token leyó %d clientes y fusionó %d veces; sin token no hay efectos",
			len(lookup.calls), len(merge.commands))
	}
}

// TestClientsMergeWithoutSessionRedirectsToLogin pins B1's other column for the write route: a POST
// without a session never resolves a client, and it answers the same 303 the other actions of the panel do.
func TestClientsMergeWithoutSessionRedirectsToLogin(t *testing.T) {
	clients, lookup, merge := clientsFakes()
	panel := buildClientsPanel(t, &stubSessions{}, auth.RoleOwner, clients)

	rec := post(panel, pathSettingsClientsMerge, "127.0.0.1:3002", nil, mergeForm(actionConfirmMergeClients))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST %s sin sesión = %d, se espera 303", pathSettingsClientsMerge, rec.Code)
	}
	if location := rec.Header().Get("Location"); location != "/login" {
		t.Fatalf("Location = %q, se espera /login", location)
	}
	// The order is the prologue's: the session answers before the token is even read, so a request with
	// neither is redirected and nothing is resolved.
	if len(lookup.calls) != 0 || len(merge.commands) != 0 {
		t.Fatalf("el POST sin sesión leyó %d clientes y fusionó %d veces", len(lookup.calls), len(merge.commands))
	}
}

// TestClientsMergeIsPostOnly pins the method refusal of the write route: the Spanish 405 that NAMES the
// method, never the mux's bare English line.
func TestClientsMergeIsPostOnly(t *testing.T) {
	clients, _, _ := clientsFakes()
	panel := buildClientsPanel(t, signedIn(t), auth.RoleOwner, clients)

	rec := get(panel, pathSettingsClientsMerge, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET %s = %d, se espera 405", pathSettingsClientsMerge, rec.Code)
	}
	if allow := rec.Header().Get("Allow"); allow != http.MethodPost {
		t.Fatalf("Allow = %q, se espera %q", allow, http.MethodPost)
	}
}

// TestClientsMergeRefusesASubmissionWithNoAction pins the dispatcher's default: a form that says nothing
// executes nothing and renders the panel's own sentence, which is a 200 — the verb IS the one the route
// accepts.
func TestClientsMergeRefusesASubmissionWithNoAction(t *testing.T) {
	clients, lookup, merge := clientsFakes()
	panel := buildClientsPanel(t, signedIn(t), auth.RoleOwner, clients)

	form := mergeForm("")
	rec := post(panel, pathSettingsClientsMerge, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST %s sin acción = %d, se espera 200", pathSettingsClientsMerge, rec.Code)
	}
	if !strings.Contains(rec.Body.String(), msgUnknownAction) {
		t.Fatalf("la página no dice %q:\n%s", msgUnknownAction, rec.Body.String())
	}
	if len(lookup.calls) != 0 || len(merge.commands) != 0 {
		t.Fatalf("un envío sin acción leyó %d clientes y fusionó %d veces", len(lookup.calls), len(merge.commands))
	}
}

// TestClientsMergeAsksBeforeFusing pins the first gate: it resolves both sides, executes NOTHING, and
// renders the pair with the second POST's button (the `eliminar-confirmado` idiom).
func TestClientsMergeAsksBeforeFusing(t *testing.T) {
	clients, lookup, merge := clientsFakes()
	panel := buildClientsPanel(t, signedIn(t), auth.RoleOwner, clients)

	rec := post(panel, pathSettingsClientsMerge, "127.0.0.1:3002", boardCookies(), mergeForm(actionMergeClients))

	if rec.Code != http.StatusOK {
		t.Fatalf("POST %s (primera puerta) = %d, se espera 200", pathSettingsClientsMerge, rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Fusionar «Ana Gómez» con «Ana G.»",
		`value="fusionar-confirmado"`,
		msgClientsMergeConfirm,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("la confirmación no contiene %q; el cuerpo es\n%s", want, body)
		}
	}
	if len(merge.commands) != 0 {
		t.Fatalf("la primera puerta fusionó %d veces; ejecuta la segunda", len(merge.commands))
	}
	if len(lookup.calls) != 2 {
		t.Fatalf("la primera puerta leyó %d clientes, se esperan 2 (uno por lado)", len(lookup.calls))
	}
}

// TestClientsMergeNamesAPairThatResolvesToNothing pins the read's refusal: an identifier that answers no
// row renders the Spanish sentence, writes nothing, and does not offer the confirmation.
func TestClientsMergeNamesAPairThatResolvesToNothing(t *testing.T) {
	clients, _, merge := clientsFakes()
	panel := buildClientsPanel(t, signedIn(t), auth.RoleOwner, clients)

	form := mergeForm(actionMergeClients)
	form.Set(formClientAbsorbedIdentifier, "+5490000009999")

	rec := post(panel, pathSettingsClientsMerge, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST %s con un dato sin ficha = %d, se espera 200", pathSettingsClientsMerge, rec.Code)
	}
	body := rec.Body.String()
	const want = "no encontramos ningún cliente con ese teléfono: revisá el dato del cliente que se fusiona."
	if !strings.Contains(body, want) {
		t.Fatalf("la página no dice %q; el cuerpo es\n%s", want, body)
	}
	if strings.Contains(body, `value="fusionar-confirmado"`) {
		t.Fatalf("la página ofrece confirmar una fusión que no resolvió los dos lados:\n%s", body)
	}
	if len(merge.commands) != 0 {
		t.Fatalf("un dato sin ficha llegó a la fusión %d veces; no se escribe nada", len(merge.commands))
	}
}

// TestClientsMergeRefusesOneRowOnBothSides pins the form's own observation: two identifiers that arrive
// at the same row are not a merge, and the screen says so before offering the confirmation.
func TestClientsMergeRefusesOneRowOnBothSides(t *testing.T) {
	clients, _, merge := clientsFakes()
	panel := buildClientsPanel(t, signedIn(t), auth.RoleOwner, clients)

	form := mergeForm(actionMergeClients)
	form.Set(formClientAbsorbedIdentifier, mergeSurvivorPhone)

	body := post(panel, pathSettingsClientsMerge, "127.0.0.1:3002", boardCookies(), form).Body.String()

	if !strings.Contains(body, msgClientsMergeSameRow) {
		t.Fatalf("la página no dice %q; el cuerpo es\n%s", msgClientsMergeSameRow, body)
	}
	if len(merge.commands) != 0 {
		t.Fatalf("la fusión de una ficha consigo misma llegó al caso de uso %d veces", len(merge.commands))
	}
}

// TestClientsMergeRendersTheRoleSentenceOfTheUseCase pins the double gate of AGENTS.md boundary contract
// 1: a staff member who crafts the POST is refused by the REAL use case, and the sentence the panel
// renders is that one — the transport holds no copy of the rule.
func TestClientsMergeRendersTheRoleSentenceOfTheUseCase(t *testing.T) {
	clients, _, _ := clientsFakes()
	store := &stubMergeStore{}
	merge, err := usecase.NewMergeClientsAdmin(store)
	if err != nil {
		t.Fatalf("NewMergeClientsAdmin() = %v", err)
	}
	clients.Merge = merge

	panel := buildClientsPanel(t, signedIn(t), auth.RoleStaff, clients)

	rec := post(panel, pathSettingsClientsMerge, "127.0.0.1:3002", boardCookies(), mergeForm(actionConfirmMergeClients))

	if rec.Code != http.StatusOK {
		t.Fatalf("POST %s confirmado con rol staff = %d, se espera 200 con la sentencia", pathSettingsClientsMerge, rec.Code)
	}
	const want = "solo el Owner y el Admin pueden fusionar clientes."
	if !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("la página no dice %q; el cuerpo es\n%s", want, rec.Body.String())
	}
	if store.calls != 0 {
		t.Fatalf("el almacén fusionó %d veces para un rol rechazado; no se escribe nada", store.calls)
	}
}

// TestClientsMergeRendersWhatMoved pins the result: the confirmed POST fuses the two resolved rows with
// the reason, redirects (Post/Redirect/Get) and the counts reach the operator as the one-shot flash.
func TestClientsMergeRendersWhatMoved(t *testing.T) {
	clients, _, merge := clientsFakes()
	merge.result = dto.ClientMergeResult{
		SurvivorID: mergeSurvivorID,
		AbsorbedID: mergeAbsorbedID,
		Outcome: domain.ClientMergeOutcome{
			TicketsMoved:     3,
			BookingsMoved:    1,
			AlertsMoved:      2,
			PhoneTransferred: true,
		},
	}
	panel := buildClientsPanel(t, signedIn(t), auth.RoleOwner, clients)

	form := mergeForm(actionConfirmMergeClients)
	form.Set(formClientMergeReason, "  son la misma persona  ")

	rec := post(panel, pathSettingsClientsMerge, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST %s confirmado = %d, se espera 303 (Post/Redirect/Get)", pathSettingsClientsMerge, rec.Code)
	}
	if location := rec.Header().Get("Location"); location != pathSettingsClients {
		t.Fatalf("Location = %q, se espera %q", location, pathSettingsClients)
	}

	if len(merge.commands) != 1 {
		t.Fatalf("la fusión se ejecutó %d veces, se espera 1", len(merge.commands))
	}
	command := merge.commands[0]
	if command.SurvivorID != mergeSurvivorID || command.AbsorbedID != mergeAbsorbedID {
		t.Fatalf("la fusión recibió %s → %s; se esperaba %s → %s",
			command.AbsorbedID, command.SurvivorID, mergeAbsorbedID, mergeSurvivorID)
	}
	if command.Reason != "  son la misma persona  " {
		t.Fatalf("el motivo llegó como %q; el transporte no recorta lo que el caso de uso recorta", command.Reason)
	}
	if merge.callers[0].ID != boardAccount {
		t.Fatalf("el actor de la fusión es %q, se espera la cuenta de la sesión %q", merge.callers[0].ID, boardAccount)
	}

	flash := responseCookie(t, rec, flashCookieName)
	if flash == nil {
		t.Fatal("la respuesta no publica el aviso con el resultado")
	}
	cookies := boardCookies()
	cookies[flashCookieName] = flash.Value

	body := get(panel, pathSettingsClients, "127.0.0.1:3002", cookies).Body.String()
	if want := "3 tickets, 1 reserva y 2 alertas"; !strings.Contains(body, want) {
		t.Fatalf("el resultado no dice %q; el cuerpo es\n%s", want, body)
	}
	// The confirmation of the transported command is not a warning: nothing stayed behind.
	if strings.Contains(body, "quedó en la ficha absorbida") {
		t.Fatalf("la pantalla avisó de un identificador que SÍ se transfirió:\n%s", body)
	}
}

// TestClientsMergeWarnsOnlyAboutAnIdentifierThatStayedBehind pins the accepted advisory R1-enabled-shadow
// in its merge form, and the line dto.ClientMergeResult draws: the warning needs BOTH a false transfer
// flag AND that identifier having been on the absorbed side — the only one the screen can prove, because
// it is the one that resolved that row.
func TestClientsMergeWarnsOnlyAboutAnIdentifierThatStayedBehind(t *testing.T) {
	cases := []struct {
		name string
		// channel and identifier of the absorbed side, as the form names it.
		absorbedChannel    dto.Channel
		absorbedIdentifier string
		outcome            domain.ClientMergeOutcome
		wantWarning        bool
	}{
		{
			name:               "el teléfono quedó en la ficha absorbida",
			absorbedChannel:    dto.ChannelPhone,
			absorbedIdentifier: mergeAbsorbedPhone,
			outcome:            domain.ClientMergeOutcome{TicketsMoved: 1, EmailTransferred: true},
			wantWarning:        true,
		},
		{
			name:               "el teléfono se transfirió",
			absorbedChannel:    dto.ChannelPhone,
			absorbedIdentifier: mergeAbsorbedPhone,
			outcome:            domain.ClientMergeOutcome{TicketsMoved: 1, PhoneTransferred: true},
			wantWarning:        false,
		},
		{
			name:               "el email quedó en la ficha absorbida",
			absorbedChannel:    dto.ChannelEmail,
			absorbedIdentifier: mergeAbsorbedEmail,
			outcome:            domain.ClientMergeOutcome{TicketsMoved: 1, PhoneTransferred: true},
			wantWarning:        true,
		},
		{
			name:               "el email se transfirió",
			absorbedChannel:    dto.ChannelEmail,
			absorbedIdentifier: mergeAbsorbedEmail,
			outcome:            domain.ClientMergeOutcome{TicketsMoved: 1, EmailTransferred: true},
			wantWarning:        false,
		},
		{
			// El lado absorbido se nombró por email y el que no se transfirió fue el teléfono: la
			// pantalla no puede probar que esa ficha tuviera uno, y no inventa el aviso. Su email SÍ se
			// transfirió, así que tampoco hay aviso por ese lado.
			name:               "el teléfono que nadie nombró no se avisa",
			absorbedChannel:    dto.ChannelEmail,
			absorbedIdentifier: mergeAbsorbedEmail,
			outcome:            domain.ClientMergeOutcome{TicketsMoved: 1, EmailTransferred: true},
			wantWarning:        false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clients, _, merge := clientsFakes()
			merge.result = dto.ClientMergeResult{SurvivorID: mergeSurvivorID, AbsorbedID: mergeAbsorbedID, Outcome: tc.outcome}
			panel := buildClientsPanel(t, signedIn(t), auth.RoleOwner, clients)

			form := mergeForm(actionConfirmMergeClients)
			form.Set(formClientAbsorbedChannel, string(tc.absorbedChannel))
			form.Set(formClientAbsorbedIdentifier, tc.absorbedIdentifier)

			rec := post(panel, pathSettingsClientsMerge, "127.0.0.1:3002", boardCookies(), form)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("POST %s confirmado = %d, se espera 303", pathSettingsClientsMerge, rec.Code)
			}
			flash := responseCookie(t, rec, flashCookieName)
			if flash == nil {
				t.Fatal("la respuesta no publica el aviso con el resultado")
			}

			cookies := boardCookies()
			cookies[flashCookieName] = flash.Value
			body := get(panel, pathSettingsClients, "127.0.0.1:3002", cookies).Body.String()

			const warning = "quedó en la ficha absorbida"
			if tc.wantWarning {
				if !strings.Contains(body, warning) {
					t.Fatalf("la página no avisa del identificador que quedó atrás; el cuerpo es\n%s", body)
				}
				// El aviso dice la consecuencia, no sólo el hecho.
				if !strings.Contains(body, "ya no identifica a ningún cliente") {
					t.Fatalf("el aviso no dice que ese dato ya no identifica a nadie; el cuerpo es\n%s", body)
				}
				// The identifier travels MASKED: the panel never renders it raw into a sentence.
				masked := auth.MaskIdentifier(tc.absorbedIdentifier)
				if !strings.Contains(body, masked) {
					t.Fatalf("el aviso no nombra el dato enmascarado %q; el cuerpo es\n%s", masked, body)
				}
				if strings.Contains(body, tc.absorbedIdentifier) {
					t.Fatalf("el aviso escribe el identificador sin enmascarar %q:\n%s", tc.absorbedIdentifier, body)
				}
				return
			}
			if strings.Contains(body, warning) {
				t.Fatalf("la pantalla avisó de un identificador que no quedó atrás:\n%s", body)
			}
		})
	}
}

// TestClientsMergeCollapsesAStoreFailure pins the sanitization boundary (AGENTS.md contract 2): a broken
// store is the panel's generic 500, never a Spanish business sentence and never a redirect that would
// claim the merge happened.
func TestClientsMergeCollapsesAStoreFailure(t *testing.T) {
	clients, _, merge := clientsFakes()
	merge.err = errors.New("database is locked: SELECT ... FROM clients")
	panel := buildClientsPanel(t, signedIn(t), auth.RoleOwner, clients)

	rec := post(panel, pathSettingsClientsMerge, "127.0.0.1:3002", boardCookies(), mergeForm(actionConfirmMergeClients))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST %s con el almacén roto = %d, se espera 500", pathSettingsClientsMerge, rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, msgInternal) || strings.Contains(body, "database is locked") {
		t.Fatalf("el 500 no es la frase genérica del panel:\n%s", body)
	}
}
