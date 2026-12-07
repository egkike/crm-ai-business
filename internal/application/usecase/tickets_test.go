package usecase_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// fakeTickets is the TicketStore double: it records the commands the use cases
// send and replays the configured answers. The use case tests exercise decisions
// (RBAC, ownership, validation, audit contents), so the port must be answerable;
// the real SQL is pinned by the repository tests.
//
// It also holds the workflow registry its engine call sites need, so a test wires
// the use cases from one fixture and the fake can answer the same question the
// real adapter answers from the config rows ("is this state terminal?").
type fakeTickets struct {
	tickets   map[string]dto.TicketRecord
	events    map[string][]dto.TicketEventRecord
	workflows *fakeWorkflows
	rotation  *fakeRotation
	nextID    int64
	clock     int

	created     []dto.NewTicket
	appended    []dto.NewTicketEvent
	transitions []dto.TicketTransition
	takes       []dto.TicketAssignment
	assigns     []dto.TicketAssignment
	touched     []string

	listQueries   []dto.TicketQuery
	countQueries  []dto.TicketQuery
	clientQueries []clientQuery

	// gets records every GetTicket id, which is how a test pins that a use case
	// refused before reading anything at all.
	gets []string

	createErr     error
	getErr        error
	listErr       error
	transitionErr error
	noteErr       error

	// refuseTransition makes the guarded write report "the ticket moved", which is
	// how the use case sees a concurrent actor.
	refuseTransition bool

	// refuseTake makes the guarded take report "the guard refused", which is how the
	// take use case sees the person who pressed "tomar" first.
	refuseTake bool

	// closeOnNote makes the guarded note write lose the race against a concurrent
	// close: the store closes the ticket and reports "not open", so the use case
	// has to phrase the rejection from what it reads afterwards.
	closeOnNote bool
}

// clientQuery records one ListTicketsByClient call.
type clientQuery struct {
	clientID      string
	includeClosed bool
	limit         int
	offset        int
}

func newFakeTickets() *fakeTickets {
	return &fakeTickets{
		tickets: map[string]dto.TicketRecord{},
		events:  map[string][]dto.TicketEventRecord{},
		// The two seed templates of PRD §3.7, exactly as the domain declares
		// them: the engine tests exercise the pipelines the product ships.
		workflows: newFakeWorkflows(domain.ConsultaTemplate(), domain.VentaTemplate()),
		rotation:  &fakeRotation{},
	}
}

// seed inserts a ticket (and its opening event) as if a previous call had done it.
func (f *fakeTickets) seed(ticket dto.TicketRecord) {
	if ticket.State == "" {
		ticket.State = dto.TicketStateNew
	}
	if ticket.TicketType == "" {
		ticket.TicketType = dto.ConsultaTicketTypeName
	}
	if ticket.TicketTypeID == "" {
		ticket.TicketTypeID = dto.ConsultaTicketTypeID
	}
	ticket.CreatedAt, ticket.UpdatedAt = f.stamp()
	f.tickets[ticket.ID] = ticket
	f.append(ticket.ID, ticket.ClientID, dto.TicketEventKindCreated, `{"motive":"consulta"}`)
}

// isClosed answers "is this ticket's conversation over?" the way the repository
// does: from the configured transitions of its type.
func (f *fakeTickets) isClosed(ticket dto.TicketRecord) bool {
	config, found := f.workflows.configs[ticket.TicketType]
	if !found {
		return true
	}
	return config.IsTerminal(string(ticket.State))
}

// stamp returns the next fake timestamp.
func (f *fakeTickets) stamp() (string, string) {
	f.clock++
	value := fmt.Sprintf("2026-01-01T00:00:%02d.000Z", f.clock)
	return value, value
}

// append stores one event and returns it.
func (f *fakeTickets) append(ticketID, actor, kind, payload string) dto.TicketEventRecord {
	f.nextID++
	createdAt, _ := f.stamp()
	record := dto.TicketEventRecord{
		ID:        f.nextID,
		TicketID:  ticketID,
		Actor:     actor,
		Kind:      kind,
		Payload:   payload,
		CreatedAt: createdAt,
	}
	f.events[ticketID] = append(f.events[ticketID], record)
	return record
}

func (f *fakeTickets) CreateTicket(_ context.Context, ticket dto.NewTicket) error {
	if f.createErr != nil {
		return f.createErr
	}
	f.created = append(f.created, ticket)

	createdAt, updatedAt := f.stamp()
	f.tickets[ticket.ID] = dto.TicketRecord{
		ID:           ticket.ID,
		TicketTypeID: dto.ConsultaTicketTypeID,
		TicketType:   ticket.TicketType,
		ClientID:     ticket.ClientID,
		State:        ticket.State,
		AreaID:       ticket.AreaID,
		DeadlineAt:   ticket.DeadlineAt,
		CreatedAt:    createdAt,
		UpdatedAt:    updatedAt,
	}
	f.append(ticket.ID, ticket.OpeningEvent.Actor, ticket.OpeningEvent.Kind, ticket.OpeningEvent.Payload)
	return nil
}

func (f *fakeTickets) GetTicket(_ context.Context, id string) (dto.TicketRecord, bool, error) {
	f.gets = append(f.gets, id)
	if f.getErr != nil {
		return dto.TicketRecord{}, false, f.getErr
	}
	record, ok := f.tickets[id]
	return record, ok, nil
}

func (f *fakeTickets) ListTicketsByClient(_ context.Context, clientID string, includeClosed bool, visibility dto.TicketVisibility, limit, offset int) ([]dto.TicketRecord, error) {
	f.clientQueries = append(f.clientQueries, clientQuery{clientID: clientID, includeClosed: includeClosed, limit: limit, offset: offset})
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.page(true, clientID, includeClosed, visibility, limit, offset), nil
}

func (f *fakeTickets) ListTickets(_ context.Context, query dto.TicketQuery) ([]dto.TicketRecord, error) {
	f.listQueries = append(f.listQueries, query)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.page(false, query.ClientID, query.IncludeClosed, query.Visibility, query.Limit, query.Offset), nil
}

// CountTickets answers the board's header from the SAME predicate page uses: the
// double counts an unbounded page, so its total can never disagree with the rows
// it returns. It records the query, which is how the tests pin that the count sees
// the caller's visibility and the board filters the page saw.
func (f *fakeTickets) CountTickets(_ context.Context, query dto.TicketQuery) (int, error) {
	f.countQueries = append(f.countQueries, query)

	const unbounded = 1 << 20
	return len(f.page(query.ClientID != "", query.ClientID, query.IncludeClosed, query.Visibility, unbounded, 0)), nil
}

// page filters the stored tickets; byClient tells whether the client filter was
// the explicit ListTicketsByClient call.
func (f *fakeTickets) page(byClient bool, clientID string, includeClosed bool, visibility dto.TicketVisibility, limit, offset int) []dto.TicketRecord {
	matches := make([]dto.TicketRecord, 0, len(f.tickets))
	for _, ticket := range f.tickets {
		if !visibility.Unrestricted && ticket.AssignedTo != visibility.ViewerID && ticket.AssignedTo != "" {
			continue
		}
		if byClient && ticket.ClientID != clientID {
			continue
		}
		if !includeClosed && f.isClosed(ticket) {
			continue
		}
		matches = append(matches, ticket)
	}
	if offset >= len(matches) {
		return nil
	}
	matches = matches[offset:]
	if limit < len(matches) {
		matches = matches[:limit]
	}
	return matches
}

func (f *fakeTickets) TransitionTicket(_ context.Context, transition dto.TicketTransition) (bool, error) {
	if f.transitionErr != nil {
		return false, f.transitionErr
	}
	f.transitions = append(f.transitions, transition)
	if f.refuseTransition {
		return false, nil
	}

	current, ok := f.tickets[transition.TicketID]
	if !ok || current.State != transition.From {
		return false, nil
	}
	current.State = transition.To
	current.DeadlineAt = transition.DeadlineAt
	if transition.Closes {
		_, updatedAt := f.stamp()
		current.ClosedAt = updatedAt
	}
	if transition.AssignTo != "" {
		current.AssignedTo = transition.AssignTo
	}
	_, updatedAt := f.stamp()
	current.UpdatedAt = updatedAt
	f.tickets[transition.TicketID] = current
	f.append(transition.TicketID, transition.Event.Actor, transition.Event.Kind, transition.Event.Payload)
	return true, nil
}

// AddTicketNote is the atomic note write: it refuses a ticket that is not open
// (closing it first when closeOnNote simulates the race) and otherwise stores the
// event AND moves the activity, exactly like the repository transaction.
func (f *fakeTickets) AddTicketNote(_ context.Context, note dto.TicketNoteAppend) (dto.TicketRecord, bool, error) {
	if f.noteErr != nil {
		return dto.TicketRecord{}, false, f.noteErr
	}

	current, ok := f.tickets[note.TicketID]
	if !ok || f.isClosed(current) {
		return dto.TicketRecord{}, false, nil
	}
	if f.closeOnNote {
		// Another actor's close won the race after the use case read the ticket.
		current.State = "resuelto"
		f.tickets[note.TicketID] = current
		return dto.TicketRecord{}, false, nil
	}

	f.appended = append(f.appended, note.Event)
	f.touched = append(f.touched, note.TicketID)
	_, updatedAt := f.stamp()
	current.UpdatedAt = updatedAt
	f.tickets[note.TicketID] = current
	f.append(note.TicketID, note.Event.Actor, note.Event.Kind, note.Event.Payload)
	return current, true, nil
}

func (f *fakeTickets) ListTicketEvents(_ context.Context, ticketID string) ([]dto.TicketEventRecord, error) {
	return append([]dto.TicketEventRecord(nil), f.events[ticketID]...), nil
}

// TakeTicket is the guarded self-assignment: it refuses a ticket that is not in the
// unassigned pool (exactly what `assigned_to IS NULL` decides in the adapter) and
// otherwise stores the assignment AND its event, like the repository transaction.
func (f *fakeTickets) TakeTicket(_ context.Context, assignment dto.TicketAssignment) (bool, error) {
	f.takes = append(f.takes, assignment)
	if f.refuseTake {
		return false, nil
	}

	current, ok := f.tickets[assignment.TicketID]
	if !ok || current.AssignedTo != "" {
		return false, nil
	}
	current.AssignedTo = assignment.AssigneeID
	_, updatedAt := f.stamp()
	current.UpdatedAt = updatedAt
	f.tickets[assignment.TicketID] = current
	f.append(assignment.TicketID, assignment.Event.Actor, assignment.Event.Kind, assignment.Event.Payload)
	return true, nil
}

// AssignTicket is the assignment to a chosen account: it is guarded only by the
// ticket existing, and it reports whether a row was written.
func (f *fakeTickets) AssignTicket(_ context.Context, assignment dto.TicketAssignment) (bool, error) {
	f.assigns = append(f.assigns, assignment)

	current, ok := f.tickets[assignment.TicketID]
	if !ok {
		return false, nil
	}
	current.AssignedTo = assignment.AssigneeID
	_, updatedAt := f.stamp()
	current.UpdatedAt = updatedAt
	f.tickets[assignment.TicketID] = current
	f.append(assignment.TicketID, assignment.Event.Actor, assignment.Event.Kind, assignment.Event.Payload)
	return true, nil
}

// fakeAreaMembership is the usecase.TicketAreaMembership double: which areas each
// account is a member of.
type fakeAreaMembership struct {
	members map[string][]string
	err     error
	asked   []string
}

// newFakeAreaMembership builds the double from account → area ids.
func newFakeAreaMembership(members map[string][]string) *fakeAreaMembership {
	if members == nil {
		members = map[string][]string{}
	}
	return &fakeAreaMembership{members: members}
}

func (f *fakeAreaMembership) ListAreasByAccount(_ context.Context, accountID string) ([]domain.Area, error) {
	f.asked = append(f.asked, accountID)
	if f.err != nil {
		return nil, f.err
	}

	areas := make([]domain.Area, 0, len(f.members[accountID]))
	for _, id := range f.members[accountID] {
		areas = append(areas, domain.Area{ID: id, Name: id})
	}
	return areas, nil
}

// fakeAssigneeDirectory is the usecase.TicketAssigneeDirectory double: the standing
// of each known accounts row.
type fakeAssigneeDirectory struct {
	accounts map[string]dto.AccountEligibility
	err      error
	asked    []string
}

// newFakeAssigneeDirectory builds the double from account id → eligibility.
func newFakeAssigneeDirectory(accounts map[string]dto.AccountEligibility) *fakeAssigneeDirectory {
	if accounts == nil {
		accounts = map[string]dto.AccountEligibility{}
	}
	return &fakeAssigneeDirectory{accounts: accounts}
}

func (f *fakeAssigneeDirectory) AccountEligibility(_ context.Context, accountID string) (dto.AccountEligibility, error) {
	f.asked = append(f.asked, accountID)
	if f.err != nil {
		return dto.AccountEligibility{}, f.err
	}
	// An id nobody registered answers the zero value, which is "no such account":
	// the double mirrors the adapter's found=false instead of inventing a row.
	return f.accounts[accountID], nil
}

// fakeWorkflows is the domain.WorkflowConfigStore double: an in-memory registry
// of workflow configs keyed by type name, exactly what the engine loads.
type fakeWorkflows struct {
	configs map[string]domain.WorkflowConfig
	loads   []string
	loadErr error
}

// newFakeWorkflows builds the registry from the given configs.
func newFakeWorkflows(configs ...domain.WorkflowConfig) *fakeWorkflows {
	workflows := &fakeWorkflows{configs: map[string]domain.WorkflowConfig{}}
	for _, config := range configs {
		workflows.configs[config.TypeName] = config
	}
	return workflows
}

func (f *fakeWorkflows) LoadConfig(_ context.Context, typeName string) (domain.WorkflowConfig, bool, error) {
	f.loads = append(f.loads, typeName)
	if f.loadErr != nil {
		return domain.WorkflowConfig{}, false, f.loadErr
	}
	config, found := f.configs[typeName]
	return config, found, nil
}

// SaveConfig is not exercised by the ticket use cases (the admin tools of T4 own
// the write side); the double refuses it loudly instead of pretending.
func (f *fakeWorkflows) SaveConfig(context.Context, domain.WorkflowConfig) (bool, error) {
	return false, errors.New("fakeWorkflows: SaveConfig no está implementado")
}

// fakeRotation is the AreaRotator double: a deterministic ring of members that
// records which area it was asked about.
type fakeRotation struct {
	members []string
	next    int
	areas   []string
	err     error
}

func (f *fakeRotation) NextAreaAssignee(_ context.Context, areaID string) (string, error) {
	f.areas = append(f.areas, areaID)
	if f.err != nil {
		return "", f.err
	}
	if len(f.members) == 0 {
		return "", nil
	}
	member := f.members[f.next%len(f.members)]
	f.next++
	return member, nil
}

// fakeClientDirectory is the ClientDirectory double.
type fakeClientDirectory struct {
	known    map[string]bool
	errors   error
	lookedUp []string
}

func newFakeClientDirectory(ids ...string) *fakeClientDirectory {
	clients := &fakeClientDirectory{known: map[string]bool{}}
	for _, id := range ids {
		clients.known[id] = true
	}
	return clients
}

func (f *fakeClientDirectory) ClientExistsByID(_ context.Context, id string) (bool, error) {
	f.lookedUp = append(f.lookedUp, id)
	if f.errors != nil {
		return false, f.errors
	}
	return f.known[id], nil
}

// The identities of the ticket tests.
const (
	clientA = "aaaaaaaa-aaaa-4aaa-8aaa-00000000000a"
	clientB = "bbbbbbbb-bbbb-4bbb-8bbb-00000000000b"
	staffID = "cccccccc-cccc-4ccc-8ccc-00000000000c"
)

// ticketCaller builds a resolved caller with the given id and role.
func ticketCaller(id string, role auth.Role) auth.Caller {
	return auth.Caller{ID: id, Name: "Prueba", Role: role}
}

// createTicketUC wires the creation use case over the doubles.
func createTicketUC(t *testing.T, store *fakeTickets, clients *fakeClientDirectory) *usecase.CreateTicket {
	t.Helper()
	uc, err := usecase.NewCreateTicket(store, clients, store.workflows)
	if err != nil {
		t.Fatalf("NewCreateTicket() error inesperado: %v", err)
	}
	return uc
}

// noteUC wires the note use case over the doubles.
func noteUC(t *testing.T, store *fakeTickets) *usecase.AddTicketNote {
	t.Helper()
	uc, err := usecase.NewAddTicketNote(store, store.workflows)
	if err != nil {
		t.Fatalf("NewAddTicketNote() error inesperado: %v", err)
	}
	return uc
}

// transitionUC wires the transition use case over the doubles.
func transitionUC(t *testing.T, store *fakeTickets) *usecase.TransitionTicket {
	t.Helper()
	uc, err := usecase.NewTransitionTicket(store, store.workflows, store.rotation)
	if err != nil {
		t.Fatalf("NewTransitionTicket() error inesperado: %v", err)
	}
	return uc
}

// payloadOf decodes an event payload into a generic object.
func payloadOf(t *testing.T, payload string) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
		t.Fatalf("payload %q no es un documento JSON: %v", payload, err)
	}
	return decoded
}

// TestNewTicketUseCasesRequireTheirPorts pins the fail-closed construction rule of
// the five use cases: a nil port is a wiring error, never a degraded use case.
func TestNewTicketUseCasesRequireTheirPorts(t *testing.T) {
	store := newFakeTickets()
	if _, err := usecase.NewCreateTicket(nil, newFakeClientDirectory(), store.workflows); err == nil {
		t.Fatal("NewCreateTicket(sin store) debía fallar")
	}
	if _, err := usecase.NewCreateTicket(store, nil, store.workflows); err == nil {
		t.Fatal("NewCreateTicket(sin directorio de clientes) debía fallar")
	}
	if _, err := usecase.NewCreateTicket(store, newFakeClientDirectory(), nil); err == nil {
		t.Fatal("NewCreateTicket(sin workflow) debía fallar")
	}
	if _, err := usecase.NewListMyTickets(nil); err == nil {
		t.Fatal("NewListMyTickets(sin store) debía fallar")
	}
	if _, err := usecase.NewListTickets(nil); err == nil {
		t.Fatal("NewListTickets(sin store) debía fallar")
	}
	if _, err := usecase.NewAddTicketNote(nil, store.workflows); err == nil {
		t.Fatal("NewAddTicketNote(sin store) debía fallar")
	}
	if _, err := usecase.NewAddTicketNote(store, nil); err == nil {
		t.Fatal("NewAddTicketNote(sin workflow) debía fallar")
	}
	if _, err := usecase.NewTransitionTicket(nil, store.workflows, store.rotation); err == nil {
		t.Fatal("NewTransitionTicket(sin store) debía fallar")
	}
	if _, err := usecase.NewTransitionTicket(store, nil, store.rotation); err == nil {
		t.Fatal("NewTransitionTicket(sin workflow) debía fallar")
	}
	if _, err := usecase.NewTransitionTicket(store, store.workflows, nil); err == nil {
		t.Fatal("NewTransitionTicket(sin rotación) debía fallar")
	}
}

// TestCreateTicketClientAlwaysOpensItsOwn pins the anti-injection rule of the
// creation: a client-role caller naming another client in the body still gets the
// ticket attributed to ITSELF, because the identity travels in the request context
// and never in an argument.
func TestCreateTicketClientAlwaysOpensItsOwn(t *testing.T) {
	store := newFakeTickets()
	clients := newFakeClientDirectory(clientA, clientB)
	uc := createTicketUC(t, store, clients)

	result, err := uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.CreateTicketCommand{
		Motive:   "consulta por corte de pelo",
		ClientID: clientB,
	})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	if result.Ticket.ClientID != clientA {
		t.Fatalf("client_id = %q, se esperaba el del caller %q (el body nunca decide la identidad)", result.Ticket.ClientID, clientA)
	}
	if len(clients.lookedUp) != 0 {
		t.Fatalf("el cliente del body se consultó: %v", clients.lookedUp)
	}
	if result.Ticket.State != dto.TicketStateNew || result.Ticket.TicketTypeID != dto.ConsultaTicketTypeID {
		t.Fatalf("ticket = %+v, se esperaba el estado inicial del tipo por defecto", result.Ticket)
	}
	if result.Ticket.TicketType != dto.ConsultaTicketTypeName {
		t.Fatalf("ticket_type = %q, se esperaba el tipo por defecto %q", result.Ticket.TicketType, dto.ConsultaTicketTypeName)
	}

	// The creation event is audited: actor, kind and the motive.
	if len(result.Events) != 1 {
		t.Fatalf("eventos = %d, se esperaba el evento de creación", len(result.Events))
	}
	opening := result.Events[0]
	if opening.Kind != dto.TicketEventKindCreated || opening.Actor != clientA {
		t.Fatalf("evento = %+v, se esperaba la creación con actor %q", opening, clientA)
	}
	payload := payloadOf(t, opening.Payload)
	if payload["motive"] != "consulta por corte de pelo" {
		t.Fatalf("payload.motive = %v, se esperaba el motivo", payload["motive"])
	}
	if payload["state"] != string(dto.TicketStateNew) {
		t.Fatalf("payload.state = %v, se esperaba el estado inicial", payload["state"])
	}
	if payload["ticket_type"] != dto.ConsultaTicketTypeName {
		t.Fatalf("payload.ticket_type = %v, se esperaba el tipo por defecto", payload["ticket_type"])
	}
}

// TestCreateTicketInternalOpensOnBehalf pins the internal path: the staff member
// names the client, an unknown one is a semantic rejection, and a missing one is
// refused before any query.
func TestCreateTicketInternalOpensOnBehalf(t *testing.T) {
	t.Run("cliente existente", func(t *testing.T) {
		store := newFakeTickets()
		clients := newFakeClientDirectory(clientA)
		uc := createTicketUC(t, store, clients)

		result, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.CreateTicketCommand{
			Motive:   "reclamo recibido por teléfono",
			ClientID: clientA,
		})
		if err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if result.Ticket.ClientID != clientA {
			t.Fatalf("client_id = %q, se esperaba %q", result.Ticket.ClientID, clientA)
		}
		if len(result.Events) != 1 || result.Events[0].Actor != staffID {
			t.Fatalf("eventos = %+v, se esperaba la creación con el actor interno", result.Events)
		}
	})

	t.Run("cliente inexistente", func(t *testing.T) {
		store := newFakeTickets()
		clients := newFakeClientDirectory(clientA)
		uc := createTicketUC(t, store, clients)

		_, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.CreateTicketCommand{
			Motive:   "reclamo",
			ClientID: clientB,
		})
		assertSemantic(t, err, usecase.CodeClientNotFound, "no existe un cliente con ese identificador.")
		if len(store.created) != 0 {
			t.Fatal("se creó un ticket para un cliente inexistente")
		}
	})

	t.Run("sin cliente", func(t *testing.T) {
		store := newFakeTickets()
		clients := newFakeClientDirectory(clientA)
		uc := createTicketUC(t, store, clients)

		_, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.CreateTicketCommand{
			Motive: "reclamo",
		})
		assertSemantic(t, err, usecase.CodeInvalidTicket, "indique el cliente para el que se abre el ticket.")
		if len(clients.lookedUp) != 0 {
			t.Fatalf("se consultó un cliente vacío: %v", clients.lookedUp)
		}
	})
}

// TestCreateTicketValidatesTheMotive pins the motive rules: RF5's exception is the
// contact with no business motive, so an empty one is refused, and the cap keeps a
// transcript from becoming a ticket field.
func TestCreateTicketValidatesTheMotive(t *testing.T) {
	store := newFakeTickets()
	uc := createTicketUC(t, store, newFakeClientDirectory(clientA))
	caller := ticketCaller(clientA, auth.RoleClient)

	cases := []struct {
		name    string
		motive  string
		message string
	}{
		{
			name:    "vacío",
			motive:  "",
			message: "el motivo del ticket es obligatorio: un mensaje sin motivo de negocio no genera ticket.",
		},
		{
			name:    "solo espacios",
			motive:  "   \n\t ",
			message: "el motivo del ticket es obligatorio: un mensaje sin motivo de negocio no genera ticket.",
		},
		{name: "al límite", motive: strings.Repeat("á", 120)},
		{
			name:    "demasiado largo",
			motive:  strings.Repeat("á", 121),
			message: "el motivo del ticket no puede superar los 120 caracteres.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := uc.Execute(context.Background(), caller, dto.CreateTicketCommand{Motive: tc.motive})
			if tc.message != "" {
				assertSemantic(t, err, usecase.CodeInvalidTicket, tc.message)
				return
			}
			if err != nil {
				t.Fatalf("Execute() error inesperado: %v", err)
			}
		})
	}

	if len(store.created) != 1 {
		t.Fatalf("tickets creados = %d, se esperaba solo el del motivo válido", len(store.created))
	}
	if motive := store.created[0].OpeningEvent.Payload; !strings.Contains(motive, strings.Repeat("á", 120)) {
		t.Fatalf("el motivo al límite no se guardó completo: %s", motive)
	}
}

// TestCreateTicketRefusesAnUnresolvedCaller pins the in-use-case RBAC of the
// creation: the transport already gated the tool, and the use case refuses an
// identity that is not resolved (or that has no internal id to audit).
func TestCreateTicketRefusesAnUnresolvedCaller(t *testing.T) {
	store := newFakeTickets()
	uc := createTicketUC(t, store, newFakeClientDirectory())

	for _, caller := range []auth.Caller{{}, {ID: clientA}, {Role: auth.RoleClient}} {
		_, err := uc.Execute(context.Background(), caller, dto.CreateTicketCommand{Motive: "consulta"})
		assertSemantic(t, err, usecase.CodeRoleNotAllowed, "tu rol no permite consultar tickets.")
	}
	if len(store.created) != 0 {
		t.Fatal("se creó un ticket sin identidad resuelta")
	}
}

// TestCreateTicketMasksPhonesInTheAudit pins AGENTS.md's PII rule for the audit
// payload: a phone the client typed into the motive is stored masked to its last
// four digits.
func TestCreateTicketMasksPhonesInTheAudit(t *testing.T) {
	store := newFakeTickets()
	uc := createTicketUC(t, store, newFakeClientDirectory(clientA))

	result, err := uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.CreateTicketCommand{
		Motive: "llamame al +5491155550000 por favor",
	})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	payload := payloadOf(t, result.Events[0].Payload)
	motive, _ := payload["motive"].(string)
	if strings.Contains(motive, "5491155550000") || strings.Contains(motive, "115555") {
		t.Fatalf("motive = %q, no debe retener el teléfono completo", motive)
	}
	if !strings.Contains(motive, "****0000") {
		t.Fatalf("motive = %q, se esperaba el teléfono enmascarado en sus últimos 4 dígitos", motive)
	}
	// The rest of the message survives: masking is not truncation.
	if !strings.Contains(motive, "llamame al") || !strings.Contains(motive, "por favor") {
		t.Fatalf("motive = %q, el texto alrededor del teléfono debe sobrevivir", motive)
	}
}

// TestCreateTicketMasksSplitPhones pins the correction R3-mask-split-run: a phone
// written with separators ("9 11 5555-0000", digit runs of 1/2/4/4) is ONE cluster
// and is masked as a whole — per-run masking left it verbatim in the audit.
func TestCreateTicketMasksSplitPhones(t *testing.T) {
	store := newFakeTickets()
	uc := createTicketUC(t, store, newFakeClientDirectory(clientA))

	result, err := uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.CreateTicketCommand{
		Motive: "mi numero es 9 11 5555-0000 llamenme",
	})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	payload := payloadOf(t, result.Events[0].Payload)
	motive, _ := payload["motive"].(string)
	if strings.Contains(motive, "5555") || strings.Contains(motive, "9 11") {
		t.Fatalf("motive = %q, el teléfono partido por separadores debe quedar enmascarado", motive)
	}
	if !strings.Contains(motive, "****-0000") {
		t.Fatalf("motive = %q, se esperaba el cluster enmascarado con los últimos 4 dígitos", motive)
	}
}

// TestCreateTicketKeepsShortNumbers pins the cluster threshold: short digit
// groups below the phone threshold stay verbatim (a date, a quantity, a street
// number) — masking is for phone-shaped clusters only.
func TestCreateTicketKeepsShortNumbers(t *testing.T) {
	store := newFakeTickets()
	uc := createTicketUC(t, store, newFakeClientDirectory(clientA))

	result, err := uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.CreateTicketCommand{
		Motive: "compre 3 articulos el 26/11/2026 en la calle 1234",
	})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	payload := payloadOf(t, result.Events[0].Payload)
	motive, _ := payload["motive"].(string)
	if !strings.Contains(motive, "3 articulos") || !strings.Contains(motive, "26/11/2026") || !strings.Contains(motive, "calle 1234") {
		t.Fatalf("motive = %q, los números cortos no-phone deben sobrevivir verbatim", motive)
	}
}

// TestListMyTicketsClientSeesOnlyItsOwn pins the client view: the caller's id
// overwrites the body filter, so a cross-client query returns the caller's data and
// never somebody else's.
func TestListMyTicketsClientSeesOnlyItsOwn(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})
	store.seed(dto.TicketRecord{ID: "ticket-b", ClientID: clientB})

	uc, err := usecase.NewListMyTickets(store)
	if err != nil {
		t.Fatalf("NewListMyTickets() error inesperado: %v", err)
	}

	result, err := uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.TicketQuery{ClientID: clientB})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if len(result.Tickets) != 1 || result.Tickets[0].Ticket.ID != "ticket-a" {
		t.Fatalf("tickets = %+v, se esperaba solo el del caller", result.Tickets)
	}
	if len(store.clientQueries) != 1 || store.clientQueries[0].clientID != clientA {
		t.Fatalf("consultas = %+v, se esperaba el id del caller y no el del body", store.clientQueries)
	}
	if len(result.Tickets[0].Events) != 1 || result.Tickets[0].Events[0].Kind != dto.TicketEventKindCreated {
		t.Fatalf("el listado no lleva el historial del ticket: %+v", result.Tickets[0].Events)
	}

	// A client with no tickets gets an empty page, never somebody else's.
	empty, err := uc.Execute(context.Background(), ticketCaller("dddddddd-dddd-4ddd-8ddd-00000000000d", auth.RoleClient), dto.TicketQuery{})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if len(empty.Tickets) != 0 {
		t.Fatalf("tickets = %+v, se esperaba una lista vacía", empty.Tickets)
	}
}

// TestListMyTicketsInternalMayFilterByClient pins the internal half: the filter is
// honored, and no filter lists the whole business.
func TestListMyTicketsInternalMayFilterByClient(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})
	store.seed(dto.TicketRecord{ID: "ticket-b", ClientID: clientB})

	uc, err := usecase.NewListMyTickets(store)
	if err != nil {
		t.Fatalf("NewListMyTickets() error inesperado: %v", err)
	}
	caller := ticketCaller(staffID, auth.RoleStaff)

	filtered, err := uc.Execute(context.Background(), caller, dto.TicketQuery{ClientID: clientB})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if len(filtered.Tickets) != 1 || filtered.Tickets[0].Ticket.ID != "ticket-b" {
		t.Fatalf("tickets = %+v, se esperaba el del cliente filtrado", filtered.Tickets)
	}

	every, err := uc.Execute(context.Background(), caller, dto.TicketQuery{})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if len(every.Tickets) != 2 {
		t.Fatalf("tickets = %d, se esperaban los dos del negocio", len(every.Tickets))
	}
	if len(store.listQueries) != 1 || store.listQueries[0].ClientID != "" {
		t.Fatalf("consultas = %+v, se esperaba el listado sin filtro de cliente", store.listQueries)
	}
}

// TestListMyTicketsNormalizesPagination pins the page policy: the default is small,
// an oversized request is capped and a negative offset is zero.
func TestListMyTicketsNormalizesPagination(t *testing.T) {
	cases := []struct {
		name       string
		query      dto.TicketQuery
		wantLimit  int
		wantOffset int
	}{
		{name: "sin límite usa el default", wantLimit: usecase.DefaultTicketListLimit},
		{name: "límite negativo usa el default", query: dto.TicketQuery{Limit: -4}, wantLimit: usecase.DefaultTicketListLimit},
		{name: "límite excesivo se recorta", query: dto.TicketQuery{Limit: 5000}, wantLimit: usecase.MaxTicketListLimit},
		{name: "offset negativo es cero", query: dto.TicketQuery{Offset: -7}, wantLimit: usecase.DefaultTicketListLimit, wantOffset: 0},
		{name: "valores válidos se respetan", query: dto.TicketQuery{Limit: 5, Offset: 10}, wantLimit: 5, wantOffset: 10},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeTickets()
			uc, err := usecase.NewListMyTickets(store)
			if err != nil {
				t.Fatalf("NewListMyTickets() error inesperado: %v", err)
			}

			result, err := uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), tc.query)
			if err != nil {
				t.Fatalf("Execute() error inesperado: %v", err)
			}
			if result.Limit != tc.wantLimit || result.Offset != tc.wantOffset {
				t.Fatalf("paginación = (%d, %d), se esperaba (%d, %d)", result.Limit, result.Offset, tc.wantLimit, tc.wantOffset)
			}
		})
	}
}

// TestListTicketsIsInternalOnly pins the double RBAC of the internal queue: the
// transport hid the tool, and the use case independently refuses a client role with
// the Spanish role rejection before touching persistence.
func TestListTicketsIsInternalOnly(t *testing.T) {
	store := newFakeTickets()
	uc, err := usecase.NewListTickets(store)
	if err != nil {
		t.Fatalf("NewListTickets() error inesperado: %v", err)
	}

	for _, role := range []auth.Role{auth.RoleClient, ""} {
		caller := ticketCaller(clientA, role)
		_, err := uc.Execute(context.Background(), caller, dto.TicketQuery{})
		assertSemantic(t, err, usecase.CodeRoleNotAllowed, "tu rol no permite listar los tickets del negocio.")
	}
	if len(store.listQueries) != 0 {
		t.Fatalf("consultas = %+v, no debe llegar ninguna al repositorio", store.listQueries)
	}

	for _, role := range []auth.Role{auth.RoleOwner, auth.RoleAdmin, auth.RoleStaff} {
		t.Run(string(role), func(t *testing.T) {
			if _, err := uc.Execute(context.Background(), ticketCaller(staffID, role), dto.TicketQuery{}); err != nil {
				t.Fatalf("Execute(%q) error inesperado: %v", role, err)
			}
		})
	}
}

// TestAddTicketNoteOnOwnOpenTicket pins the re-engagement base: the client's message
// becomes an event of the existing open ticket, the ticket's activity moves, and no
// new ticket is created.
func TestAddTicketNoteOnOwnOpenTicket(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})

	uc, err := usecase.NewAddTicketNote(store, store.workflows)
	if err != nil {
		t.Fatalf("NewAddTicketNote() error inesperado: %v", err)
	}

	result, err := uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.TicketNote{
		TicketID: "ticket-a",
		Text:     "  vuelvo por lo mismo, mi número es 1155550000  ",
	})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	if len(store.created) != 0 {
		t.Fatal("la nota abrió un ticket nuevo: el re-engagement nunca debe crear otro")
	}
	if len(result.Events) != 2 {
		t.Fatalf("eventos = %d, se esperaba la creación y la nota", len(result.Events))
	}
	note := result.Events[1]
	if note.Kind != dto.TicketEventKindNote || note.Actor != clientA {
		t.Fatalf("nota = %+v, se esperaba una nota con el actor del caller", note)
	}
	payload := payloadOf(t, note.Payload)
	text, _ := payload["text"].(string)
	if strings.Contains(text, "1155550000") {
		t.Fatalf("text = %q, no debe retener el teléfono completo", text)
	}
	if !strings.Contains(text, "****0000") {
		t.Fatalf("text = %q, se esperaba el teléfono enmascarado", text)
	}
	if !strings.Contains(text, "vuelvo por lo mismo") {
		t.Fatalf("text = %q, se esperaba el mensaje recortado y completo", text)
	}
	if len(store.touched) != 1 || store.touched[0] != "ticket-a" {
		t.Fatalf("tocados = %v, se esperaba la marca de actividad del ticket", store.touched)
	}
}

// TestAddTicketNoteRejections pins the note rules: a foreign ticket is
// indistinguishable from a missing one (no oracle), a closed ticket cannot be
// written into, and the text is required and bounded.
func TestAddTicketNoteRejections(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})
	store.seed(dto.TicketRecord{ID: "ticket-closed", ClientID: clientA, State: "resuelto"})

	uc, err := usecase.NewAddTicketNote(store, store.workflows)
	if err != nil {
		t.Fatalf("NewAddTicketNote() error inesperado: %v", err)
	}
	client := ticketCaller(clientA, auth.RoleClient)

	t.Run("ticket de otro cliente", func(t *testing.T) {
		_, err := uc.Execute(context.Background(), ticketCaller(clientB, auth.RoleClient), dto.TicketNote{
			TicketID: "ticket-a",
			Text:     "hola",
		})
		assertSemantic(t, err, usecase.CodeTicketNotFound, "no existe un ticket con ese identificador.")
	})

	t.Run("ticket inexistente", func(t *testing.T) {
		// Same rejection as somebody else's ticket: the answer never confirms that a
		// ticket exists.
		_, err := uc.Execute(context.Background(), client, dto.TicketNote{TicketID: "no-existe", Text: "hola"})
		assertSemantic(t, err, usecase.CodeTicketNotFound, "no existe un ticket con ese identificador.")
	})

	t.Run("ticket cerrado", func(t *testing.T) {
		_, err := uc.Execute(context.Background(), client, dto.TicketNote{TicketID: "ticket-closed", Text: "hola"})
		assertSemantic(t, err, usecase.CodeTicketClosed,
			"el ticket está cerrado: una conversación cerrada no se reabre con una nota. Si el cliente vuelve, se abre un ticket nuevo.")
	})

	t.Run("texto vacío", func(t *testing.T) {
		_, err := uc.Execute(context.Background(), client, dto.TicketNote{TicketID: "ticket-a", Text: "   "})
		assertSemantic(t, err, usecase.CodeInvalidTicket, "el texto de la nota es obligatorio.")
	})

	t.Run("texto demasiado largo", func(t *testing.T) {
		_, err := uc.Execute(context.Background(), client, dto.TicketNote{TicketID: "ticket-a", Text: strings.Repeat("x", 2001)})
		assertSemantic(t, err, usecase.CodeInvalidTicket, "la nota no puede superar los 2000 caracteres.")
	})

	t.Run("sin ticket", func(t *testing.T) {
		_, err := uc.Execute(context.Background(), client, dto.TicketNote{Text: "hola"})
		assertSemantic(t, err, usecase.CodeInvalidTicket, "el identificador del ticket es obligatorio.")
	})

	if len(store.appended) != 0 {
		t.Fatalf("eventos escritos = %d, ningún rechazo debe escribir", len(store.appended))
	}
}

// TestAddTicketNoteRejectsAConcurrentClose pins the guard of the note (review
// R1-NOTE-RACE): the closed check the use case reads is not the one that decides
// the write. When another actor closes the ticket between that read and the
// atomic repository operation, the guard refuses and the caller gets the closed
// rejection — the note never lands on a closed conversation.
func TestAddTicketNoteRejectsAConcurrentClose(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})
	store.closeOnNote = true

	uc, err := usecase.NewAddTicketNote(store, store.workflows)
	if err != nil {
		t.Fatalf("NewAddTicketNote() error inesperado: %v", err)
	}

	_, err = uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.TicketNote{
		TicketID: "ticket-a",
		Text:     "hola",
	})
	assertSemantic(t, err, usecase.CodeTicketClosed,
		"el ticket está cerrado: una conversación cerrada no se reabre con una nota. Si el cliente vuelve, se abre un ticket nuevo.")

	// Nothing was written by the losing call: no event and no activity of its own.
	if len(store.appended) != 0 {
		t.Fatalf("eventos escritos = %d, la nota rechazada no debe escribir", len(store.appended))
	}
	if len(store.touched) != 0 {
		t.Fatalf("actividades = %v, la nota rechazada no debe mover el reloj de inactividad", store.touched)
	}
}

// TestAddTicketNoteInternalOnAnyTicket pins the internal half: the team annotates
// any ticket, including one assigned to somebody else and one that is closed.
func TestAddTicketNoteInternalOnAnyTicket(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})
	store.seed(dto.TicketRecord{ID: "ticket-closed", ClientID: clientB, State: "resuelto"})

	uc, err := usecase.NewAddTicketNote(store, store.workflows)
	if err != nil {
		t.Fatalf("NewAddTicketNote() error inesperado: %v", err)
	}
	staff := ticketCaller(staffID, auth.RoleStaff)

	if _, err := uc.Execute(context.Background(), staff, dto.TicketNote{TicketID: "ticket-a", Text: "lo estoy viendo"}); err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if len(store.appended) != 1 || store.appended[0].Actor != staffID {
		t.Fatalf("eventos = %+v, se esperaba la nota con el actor interno", store.appended)
	}

	// The closed rule is about the conversation, not about the role: RF5 opens a
	// new ticket when the client comes back, and the audit history stays closed.
	_, err = uc.Execute(context.Background(), staff, dto.TicketNote{TicketID: "ticket-closed", Text: "reabro"})
	assertSemantic(t, err, usecase.CodeTicketClosed,
		"el ticket está cerrado: una conversación cerrada no se reabre con una nota. Si el cliente vuelve, se abre un ticket nuevo.")
}

// TestTransitionTicketIsInternalOnly pins the double RBAC of the transition: a
// client role is refused by the use case even though the transport already hid the
// tool.
func TestTransitionTicketIsInternalOnly(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})

	uc, err := usecase.NewTransitionTicket(store, store.workflows, store.rotation)
	if err != nil {
		t.Fatalf("NewTransitionTicket() error inesperado: %v", err)
	}

	for _, role := range []auth.Role{auth.RoleClient, ""} {
		_, err := uc.Execute(context.Background(), ticketCaller(clientA, role), dto.TransitionCommand{
			TicketID: "ticket-a",
			State:    dto.TicketStateAttended,
		})
		assertSemantic(t, err, usecase.CodeRoleNotAllowed, "tu rol no permite cambiar el estado de un ticket.")
	}
	if len(store.transitions) != 0 {
		t.Fatalf("transiciones = %+v, no debe llegar ninguna al repositorio", store.transitions)
	}
}

// TestTransitionTicketValidatesTheState pins the config-driven vocabulary: a state
// the ticket's type does not declare, the state the ticket is already in and a
// pair the workflow does not declare are all rejected with Spanish prose, before
// any write.
func TestTransitionTicketValidatesTheState(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA, State: dto.TicketStateAttended})

	uc, err := usecase.NewTransitionTicket(store, store.workflows, store.rotation)
	if err != nil {
		t.Fatalf("NewTransitionTicket() error inesperado: %v", err)
	}
	staff := ticketCaller(staffID, auth.RoleStaff)

	_, err = uc.Execute(context.Background(), staff, dto.TransitionCommand{TicketID: "ticket-a", State: "en-proceso"})
	assertSemantic(t, err, usecase.CodeInvalidTicketState,
		"el estado 'en-proceso' no existe en el workflow del tipo 'consulta'.")

	_, err = uc.Execute(context.Background(), staff, dto.TransitionCommand{TicketID: "ticket-a", State: dto.TicketStateAttended})
	assertSemantic(t, err, usecase.CodeInvalidTicketState, "el ticket ya está en el estado 'atendido'.")

	// 'nuevo' is a declared state, but the consulta pipeline declares no
	// transition back to it: the pair is not a transition, so the ticket is not
	// moved by inference.
	_, err = uc.Execute(context.Background(), staff, dto.TransitionCommand{TicketID: "ticket-a", State: dto.TicketStateNew})
	assertSemantic(t, err, usecase.CodeInvalidTicketState,
		"no se puede pasar el ticket del estado 'atendido' al 'nuevo': esa transición no está declarada en el workflow del tipo 'consulta'.")

	_, err = uc.Execute(context.Background(), staff, dto.TransitionCommand{TicketID: "ticket-a", State: " "})
	assertSemantic(t, err, usecase.CodeInvalidTicketState, "indicá el estado destino del ticket.")

	_, err = uc.Execute(context.Background(), staff, dto.TransitionCommand{State: "resuelto"})
	assertSemantic(t, err, usecase.CodeInvalidTicket, "el identificador del ticket es obligatorio.")

	_, err = uc.Execute(context.Background(), staff, dto.TransitionCommand{TicketID: "no-existe", State: "resuelto"})
	assertSemantic(t, err, usecase.CodeTicketNotFound, "no existe un ticket con ese identificador.")

	if len(store.transitions) != 0 {
		t.Fatalf("transiciones = %+v, ningún rechazo debe escribir", store.transitions)
	}
}

// TestTransitionTicketAuditsTheChange pins the RF5 acceptance criterion for a
// transition: the state changes, and the history shows who, when and from/to which
// state.
func TestTransitionTicketAuditsTheChange(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})

	uc, err := usecase.NewTransitionTicket(store, store.workflows, store.rotation)
	if err != nil {
		t.Fatalf("NewTransitionTicket() error inesperado: %v", err)
	}

	result, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TransitionCommand{
		TicketID: "ticket-a",
		State:    dto.TicketStateAttended,
	})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	if result.Ticket.State != dto.TicketStateAttended {
		t.Fatalf("state = %q, se esperaba %q", result.Ticket.State, dto.TicketStateAttended)
	}
	if len(result.Events) != 2 {
		t.Fatalf("eventos = %d, se esperaba la creación y la transición", len(result.Events))
	}
	transition := result.Events[1]
	if transition.Kind != dto.TicketEventKindTransition || transition.Actor != staffID {
		t.Fatalf("evento = %+v, se esperaba la transición con el actor interno", transition)
	}
	if transition.CreatedAt == "" {
		t.Fatal("la transición no quedó fechada")
	}
	payload := payloadOf(t, transition.Payload)
	if payload["from"] != string(dto.TicketStateNew) || payload["to"] != string(dto.TicketStateAttended) {
		t.Fatalf("payload = %v, se esperaba el estado de origen y destino", payload)
	}
}

// TestTransitionTicketRejectsAConcurrentChange pins the guarded write: when another
// actor moved the ticket between the read and the write, the caller gets a semantic
// rejection instead of a silent overwrite.
func TestTransitionTicketRejectsAConcurrentChange(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})
	store.refuseTransition = true

	uc, err := usecase.NewTransitionTicket(store, store.workflows, store.rotation)
	if err != nil {
		t.Fatalf("NewTransitionTicket() error inesperado: %v", err)
	}

	_, err = uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TransitionCommand{
		TicketID: "ticket-a",
		State:    dto.TicketStateAttended,
	})
	assertSemantic(t, err, usecase.CodeTicketStateChanged,
		"el ticket cambió mientras lo operabas: volvé a leerlo e intentá de nuevo.")
}

// TestTicketUseCasesWrapInternalFailures pins AGENTS.md boundary contract 2: a
// persistence failure is NOT semantic, so the transport collapses it to the generic
// internal error instead of rendering a driver message.
func TestTicketUseCasesWrapInternalFailures(t *testing.T) {
	cause := errors.New("sqlite: no such table: tickets")

	store := newFakeTickets()
	store.createErr = cause
	create := createTicketUC(t, store, newFakeClientDirectory(clientA))
	_, err := create.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.CreateTicketCommand{Motive: "consulta"})
	assertInternal(t, err, cause)

	store = newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})
	store.listErr = cause
	list, err := usecase.NewListMyTickets(store)
	if err != nil {
		t.Fatalf("NewListMyTickets() error inesperado: %v", err)
	}
	_, listErr := list.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.TicketQuery{})
	assertInternal(t, listErr, cause)

	store = newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})
	store.noteErr = cause
	note, err := usecase.NewAddTicketNote(store, store.workflows)
	if err != nil {
		t.Fatalf("NewAddTicketNote() error inesperado: %v", err)
	}
	_, err = note.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.TicketNote{TicketID: "ticket-a", Text: "hola"})
	assertInternal(t, err, cause)

	store = newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA})
	store.transitionErr = cause
	transition, err := usecase.NewTransitionTicket(store, store.workflows, store.rotation)
	if err != nil {
		t.Fatalf("NewTransitionTicket() error inesperado: %v", err)
	}
	_, err = transition.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TransitionCommand{
		TicketID: "ticket-a",
		State:    dto.TicketStateAttended,
	})
	assertInternal(t, err, cause)
}

// TestTicketDeadlinesComeFromTheClockTheTestChose pins the determinism the clock port
// buys (R3-tickets-rotation-renamed, review-3541f9c38c60e2af): the instant a deadline
// is computed from is the fixture's, so the assertion is an EQUALITY instead of a
// window around the wall clock — the same two halves the ±2 min window of
// tickets_engine_test.go could only approximate.
//
// Both operations of the engine are pinned: the creation, whose deadline comes from
// the initial state, and the transition, whose deadline comes from the state being
// entered. Each one reads the clock exactly ONCE, because two reads of the same
// request are two different instants.
func TestTicketDeadlinesComeFromTheClockTheTestChose(t *testing.T) {
	const (
		instant        = "2026-03-01T10:00:00.000Z"
		wantCreation   = "2026-03-02T10:00:00.000Z" // 'pedido' declara 24 horas
		wantTransition = "2026-03-03T10:00:00.000Z" // 'en-proceso' declara 48 horas
	)

	t.Run("el alta calcula el deadline desde el reloj inyectado", func(t *testing.T) {
		config := domain.WorkflowConfig{
			TypeName:      "instalacion",
			DefaultAreaID: ventasArea,
			InitialState:  "pedido",
			States: []domain.StateConfig{
				{Name: "pedido", DeadlineHours: hours(24)},
				{Name: "instalado"},
			},
			Transitions: []domain.TransitionConfig{
				{From: "pedido", To: "instalado", MinRole: domain.TransitionRoleStaff},
			},
		}
		store := engineStore(config)
		clock := newFakeClock(t, instant)

		uc, err := usecase.NewCreateTicket(store, newFakeClientDirectory(clientA), store.workflows, usecase.WithClock(clock))
		if err != nil {
			t.Fatalf("NewCreateTicket() error inesperado: %v", err)
		}
		result, err := uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.CreateTicketCommand{
			Motive:     "quiero instalar el equipo",
			TicketType: "instalacion",
		})
		if err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if len(store.created) != 1 || store.created[0].DeadlineAt != wantCreation {
			t.Fatalf("deadline escrito = %+v, se esperaba %s (el instante del reloj fijo + 24h)", store.created, wantCreation)
		}
		if result.Ticket.DeadlineAt != wantCreation {
			t.Fatalf("deadline_at = %q, se esperaba %s", result.Ticket.DeadlineAt, wantCreation)
		}
		if clock.reads != 1 {
			t.Fatalf("lecturas del reloj = %d, el alta debe leerlo una sola vez", clock.reads)
		}
	})

	t.Run("la transición calcula el deadline desde el reloj inyectado", func(t *testing.T) {
		store := engineStore(deadlineWorkflow())
		store.seed(dto.TicketRecord{ID: "ticket-a", ClientID: clientA, TicketType: "soporte"})
		clock := newFakeClock(t, instant)

		uc, err := usecase.NewTransitionTicket(store, store.workflows, store.rotation, usecase.WithClock(clock))
		if err != nil {
			t.Fatalf("NewTransitionTicket() error inesperado: %v", err)
		}
		result, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TransitionCommand{
			TicketID: "ticket-a",
			State:    "en-proceso",
		})
		if err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if len(store.transitions) != 1 || store.transitions[0].DeadlineAt != wantTransition {
			t.Fatalf("transiciones = %+v, se esperaba el deadline %s escrito (el instante del reloj fijo + 48h)", store.transitions, wantTransition)
		}
		if result.Ticket.DeadlineAt != wantTransition {
			t.Fatalf("deadline_at = %q, se esperaba %s", result.Ticket.DeadlineAt, wantTransition)
		}
		if clock.reads != 1 {
			t.Fatalf("lecturas del reloj = %d, la transición debe leerlo una sola vez", clock.reads)
		}
	})
}

// TestListTicketsPassesBoardFiltersThrough pins the use case's half of B3: the
// board filters (area, state, assignee) reach the store UNCHANGED, and they travel
// alongside the RF8 narrowing the caller's role dictates — never instead of it.
// The filter is a value; the view is derived from the resolved caller and cannot
// be transported, so a staff filtering by an area still asks the store for that
// staff's view.
func TestListTicketsPassesBoardFiltersThrough(t *testing.T) {
	t.Run("el staff filtra dentro de su propia vista", func(t *testing.T) {
		store := newFakeTickets()
		uc, err := usecase.NewListTickets(store)
		if err != nil {
			t.Fatalf("NewListTickets() error inesperado: %v", err)
		}

		query := dto.TicketQuery{AreaID: "area-ventas", State: "atendido", AssignedTo: "cuenta-1", IncludeClosed: true, Limit: 5, Offset: 10}
		if _, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), query); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if len(store.listQueries) != 1 {
			t.Fatalf("consultas = %d, se esperaba una sola lectura", len(store.listQueries))
		}
		sent := store.listQueries[0]
		if sent.AreaID != "area-ventas" || sent.State != "atendido" || sent.AssignedTo != "cuenta-1" || sent.UnassignedOnly {
			t.Fatalf("filtros enviados = %+v, se esperaban los del board verbatim", sent)
		}
		if !sent.IncludeClosed || sent.Limit != 5 || sent.Offset != 10 {
			t.Fatalf("consulta enviada = %+v, se esperaba también la paginación y los cerrados", sent)
		}
		if sent.Visibility != (dto.TicketVisibility{ViewerID: staffID}) {
			t.Fatalf("visibilidad = %+v, se esperaba la del staff %q (el filtro no la reemplaza)", sent.Visibility, staffID)
		}
	})

	t.Run("el dueño filtra el negocio entero", func(t *testing.T) {
		store := newFakeTickets()
		uc, err := usecase.NewListTickets(store)
		if err != nil {
			t.Fatalf("NewListTickets() error inesperado: %v", err)
		}

		query := dto.TicketQuery{UnassignedOnly: true, Limit: 5}
		if _, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleOwner), query); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		sent := store.listQueries[0]
		if !sent.UnassignedOnly {
			t.Fatalf("consulta enviada = %+v, se esperaba el filtro de no asignados", sent)
		}
		if !sent.Visibility.Unrestricted {
			t.Fatalf("visibilidad = %+v, se esperaba la vista sin restricción del dueño", sent.Visibility)
		}
	})
}

// TestListTicketsRejectsContradictoryAssigneeFilter pins the one assignee rule B3
// leaves open, defined here instead of in the adapter: `assignee` is one key with
// two shapes (an account id, or `none`), so asking for both is a caller mistake and
// it is refused with a Spanish semantic error — never resolved by a silent
// precedence rule, and never turned into a read.
func TestListTicketsRejectsContradictoryAssigneeFilter(t *testing.T) {
	store := newFakeTickets()
	uc, err := usecase.NewListTickets(store)
	if err != nil {
		t.Fatalf("NewListTickets() error inesperado: %v", err)
	}

	_, err = uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TicketQuery{
		AssignedTo:     "cuenta-1",
		UnassignedOnly: true,
	})
	assertSemantic(t, err, usecase.CodeInvalidTicket,
		"no se puede filtrar a la vez por una persona y por los tickets sin asignar.")

	if len(store.listQueries) != 0 {
		t.Fatalf("consultas = %+v, el rechazo no debe leer del store", store.listQueries)
	}
}

// TestListTicketsReportsTheTotalOfThePredicate pins B4's header through the use
// case: Total is how many tickets the SAME predicate matches, while len(Tickets)
// stays bounded by the page — two different questions that a header must not
// confuse. It also pins that the count travels with the same narrowing the page
// did, so a staff's header can never count the business it may not read.
func TestListTicketsReportsTheTotalOfThePredicate(t *testing.T) {
	store := newFakeTickets()
	for index := 0; index < 4; index++ {
		store.seed(dto.TicketRecord{ID: fmt.Sprintf("ticket-%d", index), ClientID: clientA})
	}
	uc, err := usecase.NewListTickets(store)
	if err != nil {
		t.Fatalf("NewListTickets() error inesperado: %v", err)
	}

	result, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TicketQuery{
		AreaID: "area-ventas",
		Limit:  2,
	})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	if result.Total != 4 {
		t.Fatalf("Total = %d, se esperaban los 4 del predicado", result.Total)
	}
	if len(result.Tickets) != 2 {
		t.Fatalf("la página trajo %d tickets, se esperaba el límite 2", len(result.Tickets))
	}
	if len(store.countQueries) != 1 {
		t.Fatalf("consultas de conteo = %d, se esperaba una", len(store.countQueries))
	}
	counted := store.countQueries[0]
	listed := store.listQueries[0]
	if counted != listed {
		t.Fatalf("la consulta del conteo = %+v, la de la página = %+v: deben ser la misma", counted, listed)
	}
	if counted.AreaID != "area-ventas" || counted.Visibility != (dto.TicketVisibility{ViewerID: staffID}) {
		t.Fatalf("la consulta del conteo = %+v, se esperaban el filtro y la vista de la página", counted)
	}
}

// --- The two assignment use cases (F4 T4, odd/tasks/internal-panel.md B2/B8) ---

// The identities and areas the assignment tests use. staffID, clientA and clientB
// come from the fixture above.
const (
	otherStaffID = "eeeeeeee-eeee-4eee-8eee-00000000000e"
	ownerID      = "dddddddd-dddd-4ddd-8ddd-00000000000d"
	adminID      = "ffffffff-ffff-4fff-8fff-00000000000f"

	areaVentas  = "00000000-0000-4000-8000-000000000101"
	areaSoporte = "00000000-0000-4000-8000-000000000102"
)

// takeUC wires the take use case over the doubles.
func takeUC(t *testing.T, store *fakeTickets, areas usecase.TicketAreaMembership) *usecase.TakeTicket {
	t.Helper()
	uc, err := usecase.NewTakeTicket(store, areas)
	if err != nil {
		t.Fatalf("NewTakeTicket() error inesperado: %v", err)
	}
	return uc
}

// assignUC wires the assignment use case over the doubles.
func assignUC(t *testing.T, store *fakeTickets, accounts usecase.TicketAssigneeDirectory) *usecase.AssignTicket {
	t.Helper()
	uc, err := usecase.NewAssignTicket(store, accounts)
	if err != nil {
		t.Fatalf("NewAssignTicket() error inesperado: %v", err)
	}
	return uc
}

// assigneeOf answers what the store holds as the ticket's assignee.
func assigneeOf(t *testing.T, store *fakeTickets, ticketID string) string {
	t.Helper()
	record, found := store.tickets[ticketID]
	if !found {
		t.Fatalf("el ticket %s no está en el doble", ticketID)
	}
	return record.AssignedTo
}

// mustNotWriteAssignment pins the "nothing is written when a rule fails" invariant:
// the store received no assignment command at all.
func mustNotWriteAssignment(t *testing.T, store *fakeTickets) {
	t.Helper()
	if len(store.takes) != 0 || len(store.assigns) != 0 {
		t.Fatalf("se escribió una asignación con un rechazo previo: tomas=%v asignaciones=%v", store.takes, store.assigns)
	}
}

// TestNewAssignmentUseCasesRequireTheirPorts pins the fail-closed construction rule
// of the two assignment use cases: a nil port is a wiring error, never a degraded use
// case (take without the membership read could not apply RF9's area rule; assign
// without the directory would have to believe the caller).
func TestNewAssignmentUseCasesRequireTheirPorts(t *testing.T) {
	store := newFakeTickets()
	if _, err := usecase.NewTakeTicket(nil, newFakeAreaMembership(nil)); err == nil {
		t.Fatal("NewTakeTicket(sin store) debía fallar")
	}
	if _, err := usecase.NewTakeTicket(store, nil); err == nil {
		t.Fatal("NewTakeTicket(sin pertenencia a áreas) debía fallar")
	}
	if _, err := usecase.NewAssignTicket(nil, newFakeAssigneeDirectory(nil)); err == nil {
		t.Fatal("NewAssignTicket(sin store) debía fallar")
	}
	if _, err := usecase.NewAssignTicket(store, nil); err == nil {
		t.Fatal("NewAssignTicket(sin directorio de cuentas) debía fallar")
	}
}

// TestTakeTicketAssignsTheTicketToTheCaller pins the happy path of RF9:486 — a staff
// member takes an unassigned ticket of its own area, the assignment is stored against
// the CALLER (never against a body field) and the change is audited.
func TestTakeTicketAssignsTheTicketToTheCaller(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA, AreaID: areaVentas})
	areas := newFakeAreaMembership(map[string][]string{staffID: {areaVentas}})
	uc := takeUC(t, store, areas)

	result, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TakeCommand{TicketID: "ticket-1"})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	if assigneeOf(t, store, "ticket-1") != staffID {
		t.Fatalf("assigned_to = %q, se esperaba el caller %q", assigneeOf(t, store, "ticket-1"), staffID)
	}
	if result.Ticket.AssignedTo != staffID {
		t.Fatalf("el ticket devuelto tiene assigned_to = %q, se esperaba %q", result.Ticket.AssignedTo, staffID)
	}

	// RF5: the assignment change is audited with its actor and the account it went to.
	last := result.Events[len(result.Events)-1]
	if last.Kind != dto.TicketEventKindAssigned || last.Actor != staffID {
		t.Fatalf("último evento = %+v, se esperaba la asignación con actor %q", last, staffID)
	}
	if payload := payloadOf(t, last.Payload); payload["assigned_to"] != staffID {
		t.Fatalf("payload.assigned_to = %v, se esperaba %q", payload["assigned_to"], staffID)
	}
	if len(areas.asked) != 1 || areas.asked[0] != staffID {
		t.Fatalf("áreas consultadas = %v, se esperaba la pertenencia del caller", areas.asked)
	}
}

// TestTakeTicketDoesNotTouchAnAssignedTicket pins B8's first invariant: taking a
// ticket somebody else holds never changes assigned_to — and it pins the two
// rejections the rule produces, which are deliberately different:
//
//   - a staff caller cannot even SEE the ticket (RF8: the pool plus its own
//     assignments), so the answer is the not-found rejection: the panel must not
//     confirm that an id is a real ticket of the business (B2's no-oracle rule);
//   - an owner/admin sees the whole business, so the answer states the fact.
func TestTakeTicketDoesNotTouchAnAssignedTicket(t *testing.T) {
	seedAssigned := func() *fakeTickets {
		store := newFakeTickets()
		store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA, AssignedTo: otherStaffID})
		return store
	}

	t.Run("el staff no ve el ticket de otro", func(t *testing.T) {
		store := seedAssigned()
		uc := takeUC(t, store, newFakeAreaMembership(map[string][]string{staffID: {areaVentas}}))

		_, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TakeCommand{TicketID: "ticket-1"})
		assertSemantic(t, err, usecase.CodeTicketNotFound, "no existe un ticket con ese identificador.")
		if assigneeOf(t, store, "ticket-1") != otherStaffID {
			t.Fatalf("assigned_to = %q, un rechazo no debe cambiar la asignación", assigneeOf(t, store, "ticket-1"))
		}
		mustNotWriteAssignment(t, store)
	})

	t.Run("el owner ve el ticket y recibe el rechazo explícito", func(t *testing.T) {
		store := seedAssigned()
		uc := takeUC(t, store, newFakeAreaMembership(nil))

		_, err := uc.Execute(context.Background(), ticketCaller(ownerID, auth.RoleOwner), dto.TakeCommand{TicketID: "ticket-1"})
		assertSemantic(t, err, usecase.CodeTicketAlreadyAssigned,
			"el ticket ya está asignado a otra persona: volvé a leer el board y elegí otro.")
		if assigneeOf(t, store, "ticket-1") != otherStaffID {
			t.Fatalf("assigned_to = %q, un rechazo no debe cambiar la asignación", assigneeOf(t, store, "ticket-1"))
		}
		mustNotWriteAssignment(t, store)
	})

	t.Run("tomar lo que ya es mío no es un error ni una escritura", func(t *testing.T) {
		store := newFakeTickets()
		store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA, AssignedTo: staffID})
		uc := takeUC(t, store, newFakeAreaMembership(map[string][]string{staffID: {areaVentas}}))

		result, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TakeCommand{TicketID: "ticket-1"})
		if err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if result.Ticket.AssignedTo != staffID {
			t.Fatalf("assigned_to = %q, se esperaba el caller", result.Ticket.AssignedTo)
		}
		mustNotWriteAssignment(t, store)
	})
}

// TestTakeTicketRefusesAnAreaTheStaffIsNotIn pins RF9's other half plus B8's
// invariant: a staff member cannot take a ticket of an area it does not belong to,
// and nothing is written. The ticket IS visible (the unassigned pool is shared, RF8),
// so the refusal is the authorization one and not a not-found.
func TestTakeTicketRefusesAnAreaTheStaffIsNotIn(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA, AreaID: areaSoporte})
	uc := takeUC(t, store, newFakeAreaMembership(map[string][]string{staffID: {areaVentas}}))

	_, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TakeCommand{TicketID: "ticket-1"})
	assertSemantic(t, err, usecase.CodeRoleNotAllowed,
		"ese ticket es de un área de la que no sos miembro: pedile a un admin que te sume al área o que lo asigne.")
	if assigneeOf(t, store, "ticket-1") != "" {
		t.Fatalf("assigned_to = %q, se esperaba el pool sin asignar", assigneeOf(t, store, "ticket-1"))
	}
	mustNotWriteAssignment(t, store)
}

// TestTakeTicketAllowsTheSharedPoolOfAnAreaLessTicket pins the decision RF8 already
// documents: the 'consulta' template declares no default area, so its unassigned
// tickets belong to everybody. Refusing them would strand them forever, because no
// membership could ever cover them.
func TestTakeTicketAllowsTheSharedPoolOfAnAreaLessTicket(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA})
	areas := newFakeAreaMembership(nil)
	uc := takeUC(t, store, areas)

	if _, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TakeCommand{TicketID: "ticket-1"}); err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if len(areas.asked) != 0 {
		t.Fatalf("áreas consultadas = %v, un ticket sin área no tiene pertenencia que consultar", areas.asked)
	}
}

// TestTakeTicketRefusesAClientRole pins that the take is internal-only: a client —
// and an unresolved caller — is refused before anything is read or written.
func TestTakeTicketRefusesAClientRole(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA})
	uc := takeUC(t, store, newFakeAreaMembership(nil))

	_, err := uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.TakeCommand{TicketID: "ticket-1"})
	assertSemantic(t, err, usecase.CodeRoleNotAllowed,
		"tu rol no permite tomar tickets: sólo el equipo interno toma tickets del pool.")

	unknown := auth.Caller{ID: "", Role: ""}
	_, err = uc.Execute(context.Background(), unknown, dto.TakeCommand{TicketID: "ticket-1"})
	assertSemantic(t, err, usecase.CodeRoleNotAllowed,
		"tu rol no permite tomar tickets: sólo el equipo interno toma tickets del pool.")

	if assigneeOf(t, store, "ticket-1") != "" {
		t.Fatalf("assigned_to = %q, un rechazo de rol no debe asignar", assigneeOf(t, store, "ticket-1"))
	}
	mustNotWriteAssignment(t, store)
}

// TestTakeTicketRequiresTheTicketID pins the input rule.
func TestTakeTicketRequiresTheTicketID(t *testing.T) {
	store := newFakeTickets()
	uc := takeUC(t, store, newFakeAreaMembership(nil))

	_, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TakeCommand{})
	assertSemantic(t, err, usecase.CodeInvalidTicket, "el identificador del ticket es obligatorio.")
	mustNotWriteAssignment(t, store)
}

// TestTakeTicketRefusesAMissingTicket pins B2's "invisible responde como
// inexistente" for an id no row carries.
func TestTakeTicketRefusesAMissingTicket(t *testing.T) {
	store := newFakeTickets()
	uc := takeUC(t, store, newFakeAreaMembership(nil))

	_, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TakeCommand{TicketID: "ticket-inexistente"})
	assertSemantic(t, err, usecase.CodeTicketNotFound, "no existe un ticket con ese identificador.")
	mustNotWriteAssignment(t, store)
}

// TestTakeTicketLosesTheRaceToAnotherTaker pins the concurrent case as the use case
// sees it: the guarded write reports that it did not apply, and the answer is the
// same semantic rejection the pre-write read produces — never a silent success.
func TestTakeTicketLosesTheRaceToAnotherTaker(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA})
	store.refuseTake = true
	uc := takeUC(t, store, newFakeAreaMembership(nil))

	_, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.TakeCommand{TicketID: "ticket-1"})
	assertSemantic(t, err, usecase.CodeTicketAlreadyAssigned,
		"el ticket ya está asignado a otra persona: volvé a leer el board y elegí otro.")
	if assigneeOf(t, store, "ticket-1") != "" {
		t.Fatalf("assigned_to = %q, se esperaba el pool sin asignar", assigneeOf(t, store, "ticket-1"))
	}
}

// TestAssignTicketRefusesStaff pins B8's invariant: from a staff caller `asignar`
// returns the role rejection and does not change assigned_to.
func TestAssignTicketRefusesStaff(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA, AssignedTo: otherStaffID})
	accounts := newFakeAssigneeDirectory(map[string]dto.AccountEligibility{
		staffID: {Exists: true, Role: string(auth.RoleStaff), Enabled: true},
	})
	uc := assignUC(t, store, accounts)

	_, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.AssignCommand{
		TicketID:  "ticket-1",
		AccountID: staffID,
	})
	assertSemantic(t, err, usecase.CodeRoleNotAllowed,
		"tu rol no permite asignar el ticket a otra persona: pedíselo a un owner o a un admin.")

	if assigneeOf(t, store, "ticket-1") != otherStaffID {
		t.Fatalf("assigned_to = %q, un rechazo de rol no debe reasignar", assigneeOf(t, store, "ticket-1"))
	}
	if len(accounts.asked) != 0 {
		t.Fatalf("cuentas consultadas = %v, el rol se rechaza antes de mirar la cuenta", accounts.asked)
	}
	mustNotWriteAssignment(t, store)
}

// TestAssignTicketRefusesAnIneligibleAccount pins B8's other invariant: assigning to
// a client account or to an inactive one is refused and writes nothing, and an id
// nobody carries is the not-found rejection instead (a different next step).
func TestAssignTicketRefusesAnIneligibleAccount(t *testing.T) {
	cases := []struct {
		name        string
		eligibility dto.AccountEligibility
		code        usecase.ErrorCode
		message     string
	}{
		{
			name:        "cuenta con rol cliente",
			eligibility: dto.AccountEligibility{Exists: true, Role: string(auth.RoleClient), Enabled: true},
			code:        usecase.CodeAccountNotAssignable,
			message:     "esa cuenta no puede recibir el ticket: la cuenta destino tiene que ser interna y estar activa. Elegí otra de la lista.",
		},
		{
			name:        "cuenta desactivada",
			eligibility: dto.AccountEligibility{Exists: true, Role: string(auth.RoleStaff), Enabled: false},
			code:        usecase.CodeAccountNotAssignable,
			message:     "esa cuenta no puede recibir el ticket: la cuenta destino tiene que ser interna y estar activa. Elegí otra de la lista.",
		},
		{
			name:        "cuenta inexistente",
			eligibility: dto.AccountEligibility{},
			code:        usecase.CodeAccountNotFound,
			message:     "no existe una cuenta con ese identificador.",
		},
		{
			name:        "rol almacenado ilegible",
			eligibility: dto.AccountEligibility{Exists: true, Role: "dueño", Enabled: true},
			code:        usecase.CodeAccountNotAssignable,
			message:     "esa cuenta no puede recibir el ticket: la cuenta destino tiene que ser interna y estar activa. Elegí otra de la lista.",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := newFakeTickets()
			store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA})
			uc := assignUC(t, store, newFakeAssigneeDirectory(map[string]dto.AccountEligibility{
				clientA: testCase.eligibility,
			}))

			_, err := uc.Execute(context.Background(), ticketCaller(adminID, auth.RoleAdmin), dto.AssignCommand{
				TicketID:  "ticket-1",
				AccountID: clientA,
			})
			assertSemantic(t, err, testCase.code, testCase.message)
			if assigneeOf(t, store, "ticket-1") != "" {
				t.Fatalf("assigned_to = %q, una cuenta no asignable no debe quedar asignada", assigneeOf(t, store, "ticket-1"))
			}
			mustNotWriteAssignment(t, store)
		})
	}
}

// TestAssignTicketAssignsToAnInternalActiveAccount pins the happy path: an owner (or
// an admin) hands the ticket to an internal active account, the assignment is stored
// and audited, and reassigning a ticket somebody already held is allowed.
func TestAssignTicketAssignsToAnInternalActiveAccount(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA, AssignedTo: otherStaffID})
	uc := assignUC(t, store, newFakeAssigneeDirectory(map[string]dto.AccountEligibility{
		staffID: {Exists: true, Role: string(auth.RoleStaff), Enabled: true},
	}))

	result, err := uc.Execute(context.Background(), ticketCaller(ownerID, auth.RoleOwner), dto.AssignCommand{
		TicketID:  "ticket-1",
		AccountID: staffID,
	})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	if assigneeOf(t, store, "ticket-1") != staffID {
		t.Fatalf("assigned_to = %q, se esperaba %q", assigneeOf(t, store, "ticket-1"), staffID)
	}
	last := result.Events[len(result.Events)-1]
	if last.Kind != dto.TicketEventKindAssigned || last.Actor != ownerID {
		t.Fatalf("último evento = %+v, se esperaba la asignación con actor %q", last, ownerID)
	}
	if payload := payloadOf(t, last.Payload); payload["assigned_to"] != staffID {
		t.Fatalf("payload.assigned_to = %v, se esperaba %q", payload["assigned_to"], staffID)
	}
}

// TestAssignTicketToTheSameAccountIsANoOp pins the rule B2 states: assigning the
// ticket to the account that already holds it is not an error.
func TestAssignTicketToTheSameAccountIsANoOp(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA, AssignedTo: staffID})
	uc := assignUC(t, store, newFakeAssigneeDirectory(map[string]dto.AccountEligibility{
		staffID: {Exists: true, Role: string(auth.RoleStaff), Enabled: true},
	}))

	result, err := uc.Execute(context.Background(), ticketCaller(adminID, auth.RoleAdmin), dto.AssignCommand{
		TicketID:  "ticket-1",
		AccountID: staffID,
	})
	if err != nil {
		t.Fatalf("Execute() error inesperado: una reasignación al mismo asignado no es un error: %v", err)
	}
	if result.Ticket.AssignedTo != staffID {
		t.Fatalf("assigned_to = %q, se esperaba %q", result.Ticket.AssignedTo, staffID)
	}
}

// TestAssignTicketRefusesAMissingTicket pins B8's "empty assignment of a ticket that
// does not exist is not-found, not a silent success": the guarded write reports that
// no row was written and the use case phrases it as the not-found rejection.
func TestAssignTicketRefusesAMissingTicket(t *testing.T) {
	store := newFakeTickets()
	uc := assignUC(t, store, newFakeAssigneeDirectory(map[string]dto.AccountEligibility{
		staffID: {Exists: true, Role: string(auth.RoleStaff), Enabled: true},
	}))

	_, err := uc.Execute(context.Background(), ticketCaller(ownerID, auth.RoleOwner), dto.AssignCommand{
		TicketID:  "ticket-inexistente",
		AccountID: staffID,
	})
	assertSemantic(t, err, usecase.CodeTicketNotFound, "no existe un ticket con ese identificador.")
	if len(store.assigns) != 1 {
		t.Fatalf("asignaciones intentadas = %d, se esperaba el intento guardado por la fila", len(store.assigns))
	}
	if len(store.events["ticket-inexistente"]) != 0 {
		t.Fatal("se auditó una asignación que no se aplicó")
	}
}

// TestAssignTicketRequiresBothIdentifiers pins the input rules of the assignment.
func TestAssignTicketRequiresBothIdentifiers(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA})
	uc := assignUC(t, store, newFakeAssigneeDirectory(nil))

	_, err := uc.Execute(context.Background(), ticketCaller(ownerID, auth.RoleOwner), dto.AssignCommand{AccountID: staffID})
	assertSemantic(t, err, usecase.CodeInvalidTicket, "el identificador del ticket es obligatorio.")

	_, err = uc.Execute(context.Background(), ticketCaller(ownerID, auth.RoleOwner), dto.AssignCommand{TicketID: "ticket-1", AccountID: "  "})
	assertSemantic(t, err, usecase.CodeInvalidTicket, "indicá la cuenta del equipo que va a recibir el ticket.")

	mustNotWriteAssignment(t, store)
}

// --- The panel's ticket detail (B2 + B6) -----------------------------------
//
// The read behind the board's ticket page answers two facts the transport may not
// decide: the ticket, resolved with the LISTING's visibility rule (B2), and the
// transitions it offers, each carrying whether it owes B6's extra confirmation.

// boardTicketUC wires the detail read over the doubles.
func boardTicketUC(t *testing.T, store *fakeTickets) *usecase.GetBoardTicket {
	t.Helper()
	uc, err := usecase.NewGetBoardTicket(store, store.workflows)
	if err != nil {
		t.Fatalf("NewGetBoardTicket() error inesperado: %v", err)
	}
	return uc
}

// mustNotReadTicket pins the fail-closed half of a refusal: a caller that may not
// read the detail neither reads a ticket nor loads a configuration.
func mustNotReadTicket(t *testing.T, store *fakeTickets) {
	t.Helper()
	if len(store.gets) != 0 {
		t.Fatalf("tickets leídos = %v, el rechazo debía ocurrir antes de leer", store.gets)
	}
	if len(store.workflows.loads) != 0 {
		t.Fatalf("workflows leídos = %v, el rechazo debía ocurrir antes de cargar la config", store.workflows.loads)
	}
}

// TestNewGetBoardTicketRequiresItsPorts pins the fail-closed construction rule: a nil
// port is a wiring error, never a use case that answers half the detail.
func TestNewGetBoardTicketRequiresItsPorts(t *testing.T) {
	store := newFakeTickets()

	if _, err := usecase.NewGetBoardTicket(nil, store.workflows); err == nil {
		t.Fatal("NewGetBoardTicket(nil, workflows) = nil, se esperaba el rechazo del puerto faltante")
	}
	if _, err := usecase.NewGetBoardTicket(store, nil); err == nil {
		t.Fatal("NewGetBoardTicket(tickets, nil) = nil, se esperaba el rechazo del puerto faltante")
	}

	// The option set is the engine's, so a nil clock is refused here too.
	if _, err := usecase.NewGetBoardTicket(store, store.workflows, usecase.WithClock(nil)); err == nil {
		t.Fatal("NewGetBoardTicket(..., WithClock(nil)) = nil, se esperaba el rechazo del reloj nulo")
	}
}

// TestGetBoardTicketResolvesTheTicketWithTheListingVisibility pins B2 for this read:
// a ticket outside the caller's RF8 view answers EXACTLY like a ticket nobody carries
// — same code, same sentence — so the rejection never confirms that the id is real.
// The type configuration is not even loaded for it, which is what keeps a broken
// config from answering a different error and leaking the ticket's existence.
func TestGetBoardTicketResolvesTheTicketWithTheListingVisibility(t *testing.T) {
	ctx := context.Background()
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: ownAssignedID, ClientID: clientA, AssignedTo: staffID})
	store.seed(dto.TicketRecord{ID: peerAssignedID, ClientID: clientA, AssignedTo: peerStaffID})
	uc := boardTicketUC(t, store)

	var (
		missingSemantic *usecase.SemanticError
		hiddenSemantic  *usecase.SemanticError
	)

	_, missingErr := uc.Execute(ctx, ticketCaller(staffID, auth.RoleStaff), "ticket-que-nadie-carga")
	assertSemantic(t, missingErr, usecase.CodeTicketNotFound, "no existe un ticket con ese identificador.")
	if !errors.As(missingErr, &missingSemantic) {
		t.Fatalf("err = %v (%T), se esperaba *usecase.SemanticError", missingErr, missingErr)
	}

	store.workflows.loads = nil
	_, hiddenErr := uc.Execute(ctx, ticketCaller(staffID, auth.RoleStaff), peerAssignedID)
	assertSemantic(t, hiddenErr, usecase.CodeTicketNotFound, "no existe un ticket con ese identificador.")
	if !errors.As(hiddenErr, &hiddenSemantic) {
		t.Fatalf("err = %v (%T), se esperaba *usecase.SemanticError", hiddenErr, hiddenErr)
	}

	if hiddenSemantic.Code() != missingSemantic.Code() || hiddenSemantic.Message() != missingSemantic.Message() {
		t.Fatalf("el ticket invisible respondió %q/%q y el inexistente %q/%q: las dos respuestas deben ser indistinguibles",
			hiddenSemantic.Code(), hiddenSemantic.Message(), missingSemantic.Code(), missingSemantic.Message())
	}
	if len(store.workflows.loads) != 0 {
		t.Fatalf("workflows leídos = %v para un ticket invisible: la visibilidad se decide antes de la config",
			store.workflows.loads)
	}

	// The other half of B2: a visible ticket answers, with its history and its
	// transitions.
	detail, err := uc.Execute(ctx, ticketCaller(staffID, auth.RoleStaff), ownAssignedID)
	if err != nil {
		t.Fatalf("Execute(ownAssignedID) error inesperado: %v", err)
	}
	if detail.Ticket.Ticket.ID != ownAssignedID {
		t.Fatalf("ticket = %q, se esperaba %q", detail.Ticket.Ticket.ID, ownAssignedID)
	}
	if len(detail.Ticket.Events) == 0 {
		t.Fatal("el detalle llegó sin historial: el lector del panel no puede auditar la conversación")
	}
}

// TestGetBoardTicketAnswersTheOwnerTheWholeBusiness pins that the same ticket the
// staff caller cannot see is answered — with its transitions — to an owner.
func TestGetBoardTicketAnswersTheOwnerTheWholeBusiness(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: peerAssignedID, ClientID: clientA, AssignedTo: peerStaffID})
	uc := boardTicketUC(t, store)

	detail, err := uc.Execute(context.Background(), ticketCaller(ownerID, auth.RoleOwner), peerAssignedID)
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if detail.Ticket.Ticket.ID != peerAssignedID {
		t.Fatalf("ticket = %q, se esperaba %q", detail.Ticket.Ticket.ID, peerAssignedID)
	}
	if len(detail.Ticket.Events) == 0 {
		t.Fatal("el detalle llegó sin historial")
	}
	// The seeded 'consulta' pipeline only moves nuevo → atendido, and neither state
	// declares an alert flag.
	if len(detail.Transitions) != 1 {
		t.Fatalf("transiciones = %+v, se esperaba la única que declara el tipo en 'nuevo'", detail.Transitions)
	}
	if detail.Transitions[0].State != string(dto.TicketStateAttended) || detail.Transitions[0].Notifies {
		t.Fatalf("transición = %+v, se esperaba {atendido false}", detail.Transitions[0])
	}
}

// TestGetBoardTicketMarksOnlyTheTransitionsThatNotify pins B6's rule: a transition
// notifies exactly when the DESTINATION declares OnEnterAlert or the ORIGIN declares
// OnExitAlert. It covers neither, target only, source only and both, and it pins that
// only the transitions FROM the ticket's current state are offered, in the
// configuration's declaration order.
func TestGetBoardTicketMarksOnlyTheTransitionsThatNotify(t *testing.T) {
	ctx := context.Background()

	const (
		quietID   = "ffffffff-ffff-4fff-8fff-000000000001"
		leavingID = "ffffffff-ffff-4fff-8fff-000000000002"
	)

	// 'tablero' declares every combination of the two flags around two origin states:
	// a quiet one and one that alerts on exit.
	tablero := domain.WorkflowConfig{
		TypeName:     "tablero",
		InitialState: "tranquilo",
		States: []domain.StateConfig{
			{Name: "tranquilo"},
			{Name: "mudo"},
			{Name: "avisa-al-entrar", OnEnterAlert: true},
			{Name: "avisa-al-salir", OnExitAlert: true},
		},
		Transitions: []domain.TransitionConfig{
			{From: "tranquilo", To: "mudo", MinRole: domain.TransitionRoleStaff},
			{From: "tranquilo", To: "avisa-al-entrar", MinRole: domain.TransitionRoleStaff},
			{From: "avisa-al-salir", To: "mudo", MinRole: domain.TransitionRoleStaff},
			{From: "avisa-al-salir", To: "avisa-al-entrar", MinRole: domain.TransitionRoleStaff},
			{From: "mudo", To: "avisa-al-salir", MinRole: domain.TransitionRoleStaff},
		},
	}

	store := newFakeTickets()
	store.workflows = newFakeWorkflows(domain.ConsultaTemplate(), domain.VentaTemplate(), tablero)
	store.seed(dto.TicketRecord{ID: quietID, ClientID: clientA, TicketType: "tablero", State: "tranquilo"})
	store.seed(dto.TicketRecord{ID: leavingID, ClientID: clientA, TicketType: "tablero", State: "avisa-al-salir"})
	uc := boardTicketUC(t, store)

	cases := []struct {
		name   string
		ticket string
		want   []dto.BoardTransition
	}{
		{
			// Neither flag: the transition applies without a confirmation.
			name:   "ninguno de los dos avisa",
			ticket: quietID,
			want: []dto.BoardTransition{
				{State: "mudo", Notifies: false},
				// Destination only.
				{State: "avisa-al-entrar", Notifies: true},
			},
		},
		{
			// Source only, and both (the origin alerts on exit, so every transition
			// out of it owes the confirmation).
			name:   "el origen avisa al salir",
			ticket: leavingID,
			want: []dto.BoardTransition{
				{State: "mudo", Notifies: true},
				{State: "avisa-al-entrar", Notifies: true},
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			detail, err := uc.Execute(ctx, ticketCaller(ownerID, auth.RoleOwner), testCase.ticket)
			if err != nil {
				t.Fatalf("Execute() error inesperado: %v", err)
			}
			if len(detail.Transitions) != len(testCase.want) {
				t.Fatalf("transiciones = %+v, se esperaban %+v", detail.Transitions, testCase.want)
			}
			for index, want := range testCase.want {
				if detail.Transitions[index] != want {
					t.Fatalf("transición %d = %+v, se esperaba %+v (orden de declaración)", index,
						detail.Transitions[index], want)
				}
			}
		})
	}
}

// TestGetBoardTicketOffersOnlyTheTransitionsTheCallerMayExecute pins rider
// R1-board-transitions-no-role-filter: the detail offers ONLY the transitions the caller
// may execute, with the same predicate the execute path enforces (the "rol autorizado
// por transición" of RF6). A role below a transition's minimum role does not receive it,
// so the panel can neither render a button that always fails nor disclose the restricted
// shape of the workflow to a role that may not run it. B6's flag survives the filter: the
// owner's only notifying transition is marked, and the staff's list never carries a
// transition it does not offer.
func TestGetBoardTicketOffersOnlyTheTransitionsTheCallerMayExecute(t *testing.T) {
	ctx := context.Background()

	const ticketID = "ffffffff-ffff-4fff-8fff-000000000011"

	escalera := domain.WorkflowConfig{
		TypeName:     "escalera",
		InitialState: "nuevo",
		States: []domain.StateConfig{
			{Name: "nuevo"},
			{Name: "de-staff"},
			{Name: "de-admin"},
			{Name: "de-owner", OnEnterAlert: true},
		},
		Transitions: []domain.TransitionConfig{
			{From: "nuevo", To: "de-staff", MinRole: domain.TransitionRoleStaff},
			{From: "nuevo", To: "de-admin", MinRole: domain.TransitionRoleAdmin},
			{From: "nuevo", To: "de-owner", MinRole: domain.TransitionRoleOwner},
		},
	}

	store := newFakeTickets()
	store.workflows = newFakeWorkflows(escalera)
	store.seed(dto.TicketRecord{ID: ticketID, ClientID: clientA, TicketType: "escalera"})
	uc := boardTicketUC(t, store)

	cases := []struct {
		name   string
		caller auth.Caller
		want   []dto.BoardTransition
	}{
		{
			name:   "staff",
			caller: ticketCaller(staffID, auth.RoleStaff),
			want:   []dto.BoardTransition{{State: "de-staff"}},
		},
		{
			name:   "admin",
			caller: ticketCaller(adminID, auth.RoleAdmin),
			want:   []dto.BoardTransition{{State: "de-staff"}, {State: "de-admin"}},
		},
		{
			// The only transition that notifies is the owner-only one: the flag is
			// computed for what the caller may actually execute.
			name:   "owner",
			caller: ticketCaller(ownerID, auth.RoleOwner),
			want: []dto.BoardTransition{
				{State: "de-staff"},
				{State: "de-admin"},
				{State: "de-owner", Notifies: true},
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			detail, err := uc.Execute(ctx, testCase.caller, ticketID)
			if err != nil {
				t.Fatalf("Execute() error inesperado: %v", err)
			}
			if len(detail.Transitions) != len(testCase.want) {
				t.Fatalf("transiciones = %+v, se esperaban %+v", detail.Transitions, testCase.want)
			}
			for index, want := range testCase.want {
				if detail.Transitions[index] != want {
					t.Fatalf("transición %d = %+v, se esperaba %+v (sin filtrar por rol quedaría ofrecida)",
						index, detail.Transitions[index], want)
				}
			}
		})
	}
}

// TestGetBoardTicketFailsClosedOnAConfigThatContradictsTheTicket pins rider R3-001: the
// two branches that prevent a silent Notifies=false — a ticket sitting in a state its
// type no longer declares, and a declared transition pointing at an undeclared
// destination — are INTERNAL errors. Either of them answered as an empty list would let
// the panel skip B6's confirmation for every transition of that ticket.
func TestGetBoardTicketFailsClosedOnAConfigThatContradictsTheTicket(t *testing.T) {
	ctx := context.Background()
	owner := ticketCaller(ownerID, auth.RoleOwner)

	t.Run("el ticket está en un estado que el tipo no declara", func(t *testing.T) {
		store := newFakeTickets()
		store.workflows = newFakeWorkflows(domain.ConsultaTemplate())
		store.seed(dto.TicketRecord{ID: "ticket-fantasma", ClientID: clientA, State: "desaparecido"})
		uc := boardTicketUC(t, store)

		detail, err := uc.Execute(ctx, owner, "ticket-fantasma")
		if err == nil {
			t.Fatalf("Execute() = %+v, se esperaba el error interno del estado no declarado", detail)
		}
		assertInternalError(t, err)
		if !strings.Contains(err.Error(), "desaparecido") {
			t.Fatalf("err = %v, debe nombrar el estado que la config no declara (diagnóstico del operador)", err)
		}
		if len(detail.Transitions) != 0 {
			t.Fatalf("transiciones = %+v, una config contradictoria no puede responder transiciones", detail.Transitions)
		}
	})

	t.Run("una transición apunta a un estado que el tipo no declara", func(t *testing.T) {
		// The store persists what it is given, so a hand-edited file can hold this
		// contradiction even though Validate would refuse it.
		roto := domain.WorkflowConfig{
			TypeName:     "roto",
			InitialState: "nuevo",
			States:       []domain.StateConfig{{Name: "nuevo"}},
			Transitions: []domain.TransitionConfig{
				{From: "nuevo", To: "fantasma", MinRole: domain.TransitionRoleStaff},
			},
		}

		store := newFakeTickets()
		store.workflows = newFakeWorkflows(roto)
		store.seed(dto.TicketRecord{ID: "ticket-roto", ClientID: clientA, TicketType: "roto"})
		uc := boardTicketUC(t, store)

		detail, err := uc.Execute(ctx, owner, "ticket-roto")
		if err == nil {
			t.Fatalf("Execute() = %+v, se esperaba el error interno del destino no declarado", detail)
		}
		assertInternalError(t, err)
		if !strings.Contains(err.Error(), "fantasma") {
			t.Fatalf("err = %v, debe nombrar el destino que la config no declara (diagnóstico del operador)", err)
		}
		if len(detail.Transitions) != 0 {
			t.Fatalf("transiciones = %+v, una config contradictoria no puede responder transiciones", detail.Transitions)
		}
	})
}

// TestGetBoardTicketFailsClosedWithoutAReadableConfiguration pins that a ticket whose
// type configuration cannot be read answers an INTERNAL error: a detail with no
// transitions would silently skip B6's gate for every transition of that ticket, and a
// semantic "no existe el tipo" would blame the operator for a type nobody named.
func TestGetBoardTicketFailsClosedWithoutAReadableConfiguration(t *testing.T) {
	ctx := context.Background()
	owner := ticketCaller(ownerID, auth.RoleOwner)

	t.Run("el tipo no tiene workflow", func(t *testing.T) {
		store := newFakeTickets()
		store.seed(dto.TicketRecord{ID: "ticket-huerfano", ClientID: clientA, TicketType: "tipo-sin-config"})
		uc := boardTicketUC(t, store)

		detail, err := uc.Execute(ctx, owner, "ticket-huerfano")
		if err == nil {
			t.Fatalf("Execute() = %+v, se esperaba el error interno de una config ausente", detail)
		}
		assertInternalError(t, err)
		if len(detail.Transitions) != 0 {
			t.Fatalf("transiciones = %+v, un fallo de lectura no puede responder transiciones", detail.Transitions)
		}
	})

	t.Run("el almacén de workflows falla", func(t *testing.T) {
		store := newFakeTickets()
		store.seed(dto.TicketRecord{ID: "ticket-1", ClientID: clientA})
		store.workflows.loadErr = errBoardWorkflowDown
		uc := boardTicketUC(t, store)

		detail, err := uc.Execute(ctx, owner, "ticket-1")
		if err == nil {
			t.Fatalf("Execute() = %+v, se esperaba el error interno del almacén", detail)
		}
		assertInternalError(t, err)
		if !errors.Is(err, errBoardWorkflowDown) {
			t.Fatalf("err = %v, se esperaba el error del almacén envuelto", err)
		}
		if len(detail.Transitions) != 0 {
			t.Fatalf("transiciones = %+v, un fallo de lectura no puede responder transiciones", detail.Transitions)
		}
	})
}

// errBoardWorkflowDown is the store failure of the workflow registry, wrapped by the
// use case and unwrappable by the caller.
var errBoardWorkflowDown = errors.New("workflows: el almacén no responde")

// assertInternalError pins that an answer is NOT a semantic rejection: an internal
// failure is the only thing the sanitization boundary collapses to a generic message.
func assertInternalError(t *testing.T, err error) {
	t.Helper()
	var semantic *usecase.SemanticError
	if errors.As(err, &semantic) {
		t.Fatalf("err = %v, se esperaba un error interno, no el rechazo semántico %q", err, semantic.Code())
	}
}

// TestGetBoardTicketAnswersATerminalTicketWithNoTransitions pins the difference the
// detail relies on: an empty list is a real answer for a ticket that sits in a
// terminal state, so the panel offers no action — unlike a failed read, which must not
// look like "nothing to do".
func TestGetBoardTicketAnswersATerminalTicketWithNoTransitions(t *testing.T) {
	store := newFakeTickets()
	store.seed(dto.TicketRecord{ID: "ticket-resuelto", ClientID: clientA, State: "resuelto"})
	uc := boardTicketUC(t, store)

	detail, err := uc.Execute(context.Background(), ticketCaller(ownerID, auth.RoleOwner), "ticket-resuelto")
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if detail.Transitions == nil {
		t.Fatal("transiciones = nil, se esperaba la lista vacía de un estado terminal")
	}
	if len(detail.Transitions) != 0 {
		t.Fatalf("transiciones = %+v, 'resuelto' no declara ninguna salida", detail.Transitions)
	}
}

// TestGetBoardTicketRefusesAClientAndAnEmptyIdentifier pins the two input gates: the
// board detail is the team's queue, so a client role is refused (list_my_tickets is
// where a client reads its own tickets), and an absent identifier is a semantic
// rejection. Neither path touches the data.
func TestGetBoardTicketRefusesAClientAndAnEmptyIdentifier(t *testing.T) {
	ctx := context.Background()

	t.Run("un cliente no lee el board", func(t *testing.T) {
		store := newFakeTickets()
		store.seed(dto.TicketRecord{ID: "ticket-propio", ClientID: clientA, AssignedTo: ""})
		uc := boardTicketUC(t, store)

		_, err := uc.Execute(ctx, ticketCaller(clientA, auth.RoleClient), "ticket-propio")
		assertSemantic(t, err, usecase.CodeRoleNotAllowed,
			"tu rol no permite listar los tickets del negocio.")
		mustNotReadTicket(t, store)
	})

	t.Run("sin identificador no se lee nada", func(t *testing.T) {
		for _, empty := range []string{"", "   "} {
			store := newFakeTickets()
			uc := boardTicketUC(t, store)

			_, err := uc.Execute(ctx, ticketCaller(ownerID, auth.RoleOwner), empty)
			assertSemantic(t, err, usecase.CodeInvalidTicket,
				"el identificador del ticket es obligatorio.")
			mustNotReadTicket(t, store)
		}
	})

	t.Run("sin identidad resuelta no se lee nada", func(t *testing.T) {
		store := newFakeTickets()
		uc := boardTicketUC(t, store)

		_, err := uc.Execute(ctx, auth.Caller{}, "ticket-propio")
		assertSemantic(t, err, usecase.CodeRoleNotAllowed, "tu rol no permite consultar tickets.")
		mustNotReadTicket(t, store)
	})
}
