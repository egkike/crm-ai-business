package repository_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// fixtureInstant is the instant a fixture command carries: the adapter requires one so a
// row's timestamps and its deadline come from the same read (row R3-tickets-rotation-renamed).
const fixtureInstant = "2026-03-02T10:00:00.000Z"

// newTicketsOf wires the adapter over handle.
func newTicketsOf(t *testing.T, handle *sql.DB) *repository.TicketsRepo {
	t.Helper()
	repo, err := repository.NewTicketsRepo(handle)
	if err != nil {
		t.Fatalf("NewTicketsRepo() error inesperado: %v", err)
	}
	return repo
}

// ticketFixture is one clients row plus the two ids used to build tickets.
type ticketFixture struct {
	handle *sql.DB
	repo   *repository.TicketsRepo
	client string
	other  string
}

// newTicketFixture opens a migrated database and seeds the two clients the
// ticket tests reference (the tickets.client_id FK requires real rows).
func newTicketFixture(t *testing.T) *ticketFixture {
	t.Helper()

	handle := openDB(t)
	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedClient(t, handle, client{id: uuid(2), phone: "+5491100000002", name: "Cliente ****0002"})

	return &ticketFixture{
		handle: handle,
		repo:   newTicketsOf(t, handle),
		client: uuid(1),
		other:  uuid(2),
	}
}

// The state names the seeded 'consulta' template declares (PRD §3.7: "'consulta':
// nuevo → atendido → resuelto"). They are values of that configuration, not a
// vocabulary: the adapter validates nothing against them, and the closed rule is
// derived from the configured transitions.
const (
	stateNew      dto.TicketState = "nuevo"
	stateAttended dto.TicketState = "atendido"
	stateResolved dto.TicketState = "resuelto"
)

// openTicket is the fixture shape of a created ticket.
type openTicket struct {
	id       string
	clientID string
	state    dto.TicketState
}

// createTicket inserts one ticket with its opening event through the adapter.
func (f *ticketFixture) createTicket(t *testing.T, ticket openTicket) {
	t.Helper()

	if ticket.state == "" {
		ticket.state = stateNew
	}
	motive, err := json.Marshal(map[string]string{"motive": "consulta por corte de pelo"})
	if err != nil {
		t.Fatalf("serializar el motivo: %v", err)
	}

	err = f.repo.CreateTicket(context.Background(), dto.NewTicket{
		At:         fixtureInstant,
		ID:         ticket.id,
		TicketType: dto.ConsultaTicketTypeName,
		ClientID:   ticket.clientID,
		State:      ticket.state,
		OpeningEvent: dto.NewTicketEvent{
			TicketID: ticket.id,
			Actor:    ticket.clientID,
			Kind:     dto.TicketEventKindCreated,
			Payload:  string(motive),
		},
	})
	if err != nil {
		t.Fatalf("CreateTicket(%s) error inesperado: %v", ticket.id, err)
	}
}

// TestNewTicketsRepoRejectsNilHandle pins the fail-closed construction rule.
func TestNewTicketsRepoRejectsNilHandle(t *testing.T) {
	repo, err := repository.NewTicketsRepo(nil)
	if err == nil {
		t.Fatal("NewTicketsRepo(nil) debía fallar (fail-closed)")
	}
	if repo != nil {
		t.Fatalf("NewTicketsRepo(nil) devolvió un adaptador utilizable: %+v", repo)
	}
}

// TestTicketConstantsMirrorTheSchema pins the mirror the application layer owns:
// the seeded 'consulta' ticket type. The application layer must not import the
// persistence adapter, so the values are duplicated — and this test is what keeps
// the duplication from drifting away from the seeded DDL.
//
// The STATE vocabulary is no longer mirrored (F2 T3): a ticket's states are the
// ones its type configures, so there is no fixed list to compare against. What
// this test still pins is that the seeded types exist and are active.
func TestTicketConstantsMirrorTheSchema(t *testing.T) {
	if dto.ConsultaTicketTypeID != db.TicketTypeConsultaID {
		t.Fatalf("dto.ConsultaTicketTypeID = %q, se esperaba %q", dto.ConsultaTicketTypeID, db.TicketTypeConsultaID)
	}
	if dto.ConsultaTicketTypeName != db.TicketTypeConsultaName {
		t.Fatalf("dto.ConsultaTicketTypeName = %q, se esperaba %q", dto.ConsultaTicketTypeName, db.TicketTypeConsultaName)
	}
	if string(stateNew) != db.TicketStateInitial {
		t.Fatalf("el estado inicial de la plantilla = %q, se esperaba %q", stateNew, db.TicketStateInitial)
	}

	handle := openDB(t)
	name := queryScalar(t, handle, `SELECT name FROM ticket_types WHERE id = ?`, dto.ConsultaTicketTypeID)
	if name != db.TicketTypeConsultaName {
		t.Fatalf("ticket_types.name = %q, se esperaba %q", name, db.TicketTypeConsultaName)
	}
	if active := queryScalar(t, handle, `SELECT is_active FROM ticket_types WHERE id = ?`, dto.ConsultaTicketTypeID); active != "1" {
		t.Fatalf("is_active = %q, se esperaba el tipo sembrado activo", active)
	}

	// The states the fixture speaks are the ones the seeded config declares, and
	// the ending of the conversation is the template's terminal state.
	for _, state := range []dto.TicketState{stateNew, stateAttended, stateResolved} {
		if got := queryScalar(t, handle, `SELECT COUNT(*) FROM ticket_states WHERE name = ? AND ticket_type_id = ?`, state, db.TicketTypeConsultaID); got != "1" {
			t.Fatalf("%q no es un estado declarado por la plantilla 'consulta' (count=%s)", state, got)
		}
	}
}

// TestCreateTicketWritesTicketAndOpeningEvent pins RF5's creation criterion: the
// ticket exists in the configured initial state of its type and its creation event
// is audited with actor and timestamp.
func TestCreateTicketWritesTicketAndOpeningEvent(t *testing.T) {
	fixture := newTicketFixture(t)
	id := uuid(700)

	fixture.createTicket(t, openTicket{id: id, clientID: fixture.client})

	record, found, err := fixture.repo.GetTicket(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTicket() error inesperado: %v", err)
	}
	if !found {
		t.Fatalf("GetTicket(%s) no encontró el ticket recién creado", id)
	}
	if record.State != stateNew {
		t.Fatalf("state = %q, se esperaba %q", record.State, stateNew)
	}
	if record.TicketTypeID != db.TicketTypeConsultaID {
		t.Fatalf("ticket_type_id = %q, se esperaba el tipo sembrado %q", record.TicketTypeID, db.TicketTypeConsultaID)
	}
	if record.ClientID != fixture.client {
		t.Fatalf("client_id = %q, se esperaba %q", record.ClientID, fixture.client)
	}
	if record.AssignedTo != "" {
		t.Fatalf("assigned_to = %q, se esperaba vacío (pool sin asignar)", record.AssignedTo)
	}
	if record.CreatedAt == "" || record.UpdatedAt == "" {
		t.Fatalf("created_at/updated_at = %q/%q, se esperaban marcas de tiempo", record.CreatedAt, record.UpdatedAt)
	}

	events, err := fixture.repo.ListTicketEvents(context.Background(), id)
	if err != nil {
		t.Fatalf("ListTicketEvents() error inesperado: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("eventos = %d, se esperaba el evento de creación", len(events))
	}
	opening := events[0]
	if opening.Kind != dto.TicketEventKindCreated {
		t.Fatalf("kind = %q, se esperaba %q", opening.Kind, dto.TicketEventKindCreated)
	}
	if opening.Actor != fixture.client {
		t.Fatalf("actor = %q, se esperaba el actor %q", opening.Actor, fixture.client)
	}
	if opening.TicketID != id {
		t.Fatalf("ticket_id = %q, se esperaba %q", opening.TicketID, id)
	}
	if opening.ID == 0 || opening.CreatedAt == "" {
		t.Fatalf("evento sin id ni timestamp: %+v", opening)
	}
	if !json.Valid([]byte(opening.Payload)) {
		t.Fatalf("payload = %q, se esperaba un documento JSON", opening.Payload)
	}
}

// TestCreateTicketIsAtomic pins that a refused creation writes NOTHING: an
// unknown ticket type fails the foreign key, and neither the ticket nor its event
// may survive the rollback.
func TestCreateTicketIsAtomic(t *testing.T) {
	fixture := newTicketFixture(t)
	id := uuid(701)

	err := fixture.repo.CreateTicket(context.Background(), dto.NewTicket{
		At:           fixtureInstant,
		ID:           id,
		TicketType:   "no-existe", // no existe en ticket_types
		ClientID:     fixture.client,
		State:        stateNew,
		OpeningEvent: dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindCreated},
	})
	if err == nil {
		t.Fatal("CreateTicket() con un tipo inexistente debía fallar")
	}

	if _, found, err := fixture.repo.GetTicket(context.Background(), id); err != nil || found {
		t.Fatalf("GetTicket() = %t, %v; se esperaba que el ticket NO existiera", found, err)
	}
	events, err := fixture.repo.ListTicketEvents(context.Background(), id)
	if err != nil {
		t.Fatalf("ListTicketEvents() error inesperado: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("eventos = %d, se esperaba ninguno tras el rollback", len(events))
	}
}

// TestCreateTicketPinsTheDroppedTypeBranchClassification pins rider
// R3-tickets-ticket-type-rule (review 3541f9c38c60e2af): the branch that reports a
// type dropped mid-flight (INSERT ... SELECT with RowsAffected() == 0) is the
// adapter's fail-closed guard, and its classification is part of the contract.
//
// It is NOT a *domain.SemanticError on purpose: the use case loads the type's
// config before it creates anything, so a name with no row is unreachable through
// the product surface — it is an internal inconsistency, the same class as the
// incomplete-carrier guards of this file, and the transport collapses it to the
// generic JSON-RPC error instead of inventing a business code for it. Its text is
// still an actionable Spanish sentence that names the offending type, and nothing
// is written: a ticket without a type, or its event, would be a history hole.
func TestCreateTicketPinsTheDroppedTypeBranchClassification(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()
	id := uuid(703)

	err := fixture.repo.CreateTicket(ctx, dto.NewTicket{
		At:           fixtureInstant,
		ID:           id,
		TicketType:   "tipo-eliminado-a-mitad",
		ClientID:     fixture.client,
		State:        stateNew,
		OpeningEvent: dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindCreated},
	})
	if err == nil {
		t.Fatal("CreateTicket() con un tipo inexistente devolvió nil: la rama RowsAffected()==0 no rechaza")
	}
	if !strings.Contains(err.Error(), "tipo-eliminado-a-mitad") {
		t.Fatalf("err = %v, se esperaba que el mensaje nombrara el tipo que desapareció", err)
	}

	// The classification: an internal guard, not a business rejection. A
	// SemanticError here would promise the LLM a code the branch cannot back with a
	// reachable situation.
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		t.Fatalf("err = %v, se esperaba el error interno del adaptador y no un *domain.SemanticError", err)
	}

	if _, found, err := fixture.repo.GetTicket(ctx, id); err != nil || found {
		t.Fatalf("GetTicket() = %t, %v; el rechazo no debe dejar ticket", found, err)
	}
	events, err := fixture.repo.ListTicketEvents(ctx, id)
	if err != nil {
		t.Fatalf("ListTicketEvents() error inesperado: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("eventos = %d, el rechazo no debe dejar eventos", len(events))
	}
}

// TestAppendTicketEventKeepsInsertionOrder pins the append-only history: events
// come back in insertion order (the AUTOINCREMENT id), with the id and timestamp
// the database assigned.
func TestAppendTicketEventKeepsInsertionOrder(t *testing.T) {
	fixture := newTicketFixture(t)
	id := uuid(702)
	fixture.createTicket(t, openTicket{id: id, clientID: fixture.client})

	ctx := context.Background()
	texts := []string{"primera consulta", "vuelve sobre lo mismo", "tercera vez"}
	ids := make([]int64, 0, len(texts))
	for _, text := range texts {
		payload, err := json.Marshal(map[string]string{"text": text})
		if err != nil {
			t.Fatalf("serializar el payload: %v", err)
		}
		record, err := fixture.repo.AppendTicketEvent(ctx, dto.NewTicketEvent{
			TicketID: id,
			Actor:    fixture.client,
			Kind:     dto.TicketEventKindNote,
			Payload:  string(payload),
		})
		if err != nil {
			t.Fatalf("AppendTicketEvent(%q) error inesperado: %v", text, err)
		}
		if record.CreatedAt == "" {
			t.Fatalf("el evento %q no trae created_at", text)
		}
		ids = append(ids, record.ID)
	}

	for index := 1; index < len(ids); index++ {
		if ids[index] <= ids[index-1] {
			t.Fatalf("ids = %v, se esperaban crecientes (append-only)", ids)
		}
	}

	events, err := fixture.repo.ListTicketEvents(ctx, id)
	if err != nil {
		t.Fatalf("ListTicketEvents() error inesperado: %v", err)
	}
	if len(events) != len(texts)+1 {
		t.Fatalf("eventos = %d, se esperaban %d (creación + notas)", len(events), len(texts)+1)
	}
	if events[0].Kind != dto.TicketEventKindCreated {
		t.Fatalf("primer evento = %q, se esperaba la creación", events[0].Kind)
	}
	for index, text := range texts {
		var stored struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(events[index+1].Payload), &stored); err != nil {
			t.Fatalf("payload del evento %d ilegible: %v", index+1, err)
		}
		if stored.Text != text {
			t.Fatalf("payload del evento %d = %q, se esperaba %q", index+1, stored.Text, text)
		}
	}
}

// TestAppendTicketEventRejectsBrokenInput pins that the adapter refuses what the
// schema would reject, BEFORE a statement runs: an empty event has no actor and a
// malformed payload fails json_valid.
func TestAppendTicketEventRejectsBrokenInput(t *testing.T) {
	fixture := newTicketFixture(t)
	id := uuid(703)
	fixture.createTicket(t, openTicket{id: id, clientID: fixture.client})

	ctx := context.Background()
	cases := []struct {
		name  string
		event dto.NewTicketEvent
	}{
		{name: "sin ticket", event: dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindNote}},
		{name: "sin actor", event: dto.NewTicketEvent{TicketID: id, Kind: dto.TicketEventKindNote}},
		{name: "sin tipo", event: dto.NewTicketEvent{TicketID: id, Actor: fixture.client}},
		{name: "payload inválido", event: dto.NewTicketEvent{TicketID: id, Actor: fixture.client, Kind: dto.TicketEventKindNote, Payload: "{no es json"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := fixture.repo.AppendTicketEvent(ctx, tc.event); err == nil {
				t.Fatalf("AppendTicketEvent(%+v) debía fallar", tc.event)
			}
		})
	}

	// An empty payload is the empty object, not an empty string: the column is
	// CHECKed as valid JSON.
	record, err := fixture.repo.AppendTicketEvent(ctx, dto.NewTicketEvent{
		TicketID: id,
		Actor:    fixture.client,
		Kind:     dto.TicketEventKindNote,
	})
	if err != nil {
		t.Fatalf("AppendTicketEvent() sin payload error inesperado: %v", err)
	}
	if record.Payload != "{}" {
		t.Fatalf("payload = %q, se esperaba {}", record.Payload)
	}
}

// TestListTicketsFilters pins the two list views: the client's tickets, the whole
// business, the closed-ticket filter and the page window.
func TestListTicketsFilters(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()

	openOne := uuid(710)
	closedOne := uuid(711)
	openOther := uuid(712)
	fixture.createTicket(t, openTicket{id: openOne, clientID: fixture.client})
	fixture.createTicket(t, openTicket{id: closedOne, clientID: fixture.client, state: stateResolved})
	fixture.createTicket(t, openTicket{id: openOther, clientID: fixture.other})

	t.Run("cliente sin cerrados", func(t *testing.T) {
		tickets, err := fixture.repo.ListTicketsByClient(ctx, fixture.client, false, dto.TicketVisibility{Unrestricted: true}, 10, 0)
		if err != nil {
			t.Fatalf("ListTicketsByClient() error inesperado: %v", err)
		}
		if len(tickets) != 1 || tickets[0].ID != openOne {
			t.Fatalf("tickets = %v, se esperaba solo el abierto del cliente", ticketIDs(tickets))
		}
	})

	t.Run("cliente con cerrados", func(t *testing.T) {
		tickets, err := fixture.repo.ListTicketsByClient(ctx, fixture.client, true, dto.TicketVisibility{Unrestricted: true}, 10, 0)
		if err != nil {
			t.Fatalf("ListTicketsByClient() error inesperado: %v", err)
		}
		if len(tickets) != 2 {
			t.Fatalf("tickets = %v, se esperaban los dos del cliente", ticketIDs(tickets))
		}
	})

	t.Run("todos los clientes", func(t *testing.T) {
		tickets, err := fixture.repo.ListTickets(ctx, dto.TicketQuery{Limit: 10})
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if len(tickets) != 2 {
			t.Fatalf("tickets = %v, se esperaban los dos abiertos", ticketIDs(tickets))
		}
		if hasTicketID(tickets, closedOne) {
			t.Fatalf("tickets = %v, no debe incluir el cerrado por defecto", ticketIDs(tickets))
		}
	})

	t.Run("todos con cerrados", func(t *testing.T) {
		tickets, err := fixture.repo.ListTickets(ctx, dto.TicketQuery{IncludeClosed: true, Limit: 10})
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if len(tickets) != 3 {
			t.Fatalf("tickets = %v, se esperaban los tres", ticketIDs(tickets))
		}
	})

	t.Run("paginación", func(t *testing.T) {
		first, err := fixture.repo.ListTickets(ctx, dto.TicketQuery{IncludeClosed: true, Limit: 1, Offset: 0})
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		second, err := fixture.repo.ListTickets(ctx, dto.TicketQuery{IncludeClosed: true, Limit: 1, Offset: 1})
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if len(first) != 1 || len(second) != 1 {
			t.Fatalf("páginas = %v / %v, se esperaba un ticket por página", ticketIDs(first), ticketIDs(second))
		}
		if first[0].ID == second[0].ID {
			t.Fatalf("las dos páginas devolvieron el mismo ticket %q", first[0].ID)
		}
	})

	t.Run("límite no positivo", func(t *testing.T) {
		if _, err := fixture.repo.ListTickets(ctx, dto.TicketQuery{}); err == nil {
			t.Fatal("ListTickets() sin límite debía fallar")
		}
	})
}

// TestTransitionTicketIsGuarded pins the single transition write: the row changes
// state and gains its audited event, and a transition whose `from` no longer
// matches writes NOTHING (no state change, no event).
func TestTransitionTicketIsGuarded(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()
	id := uuid(720)
	fixture.createTicket(t, openTicket{id: id, clientID: fixture.client})

	payload := `{"from":"nuevo","to":"atendido"}`
	applied, err := fixture.repo.TransitionTicket(ctx, dto.TicketTransition{
		At:       fixtureInstant,
		TicketID: id,
		From:     stateNew,
		To:       stateAttended,
		Event:    dto.NewTicketEvent{Actor: uuid(50), Kind: dto.TicketEventKindTransition, Payload: payload},
	})
	if err != nil {
		t.Fatalf("TransitionTicket() error inesperado: %v", err)
	}
	if !applied {
		t.Fatal("TransitionTicket() no aplicó una transición desde el estado real")
	}

	record, found, err := fixture.repo.GetTicket(ctx, id)
	if err != nil || !found {
		t.Fatalf("GetTicket() = %t, %v", found, err)
	}
	if record.State != stateAttended {
		t.Fatalf("state = %q, se esperaba %q", record.State, stateAttended)
	}

	events, err := fixture.repo.ListTicketEvents(ctx, id)
	if err != nil {
		t.Fatalf("ListTicketEvents() error inesperado: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("eventos = %d, se esperaba la creación y la transición", len(events))
	}
	last := events[len(events)-1]
	if last.Kind != dto.TicketEventKindTransition || last.Actor != uuid(50) {
		t.Fatalf("último evento = %+v, se esperaba la transición con su actor", last)
	}
	if last.Payload != payload {
		t.Fatalf("payload = %q, se esperaba %q", last.Payload, payload)
	}

	// The same `from` is now stale: the guarded update applies nothing.
	applied, err = fixture.repo.TransitionTicket(ctx, dto.TicketTransition{
		At:       fixtureInstant,
		TicketID: id,
		From:     stateNew,
		To:       stateResolved,
		Event:    dto.NewTicketEvent{Actor: uuid(50), Kind: dto.TicketEventKindTransition},
	})
	if err != nil {
		t.Fatalf("TransitionTicket() error inesperado: %v", err)
	}
	if applied {
		t.Fatal("TransitionTicket() aplicó una transición desde un estado obsoleto")
	}

	afterStale, _, err := fixture.repo.GetTicket(ctx, id)
	if err != nil {
		t.Fatalf("GetTicket() error inesperado: %v", err)
	}
	if afterStale.State != stateAttended {
		t.Fatalf("state = %q, se esperaba que siguiera en %q", afterStale.State, stateAttended)
	}
	staleEvents, err := fixture.repo.ListTicketEvents(ctx, id)
	if err != nil {
		t.Fatalf("ListTicketEvents() error inesperado: %v", err)
	}
	if len(staleEvents) != 2 {
		t.Fatalf("eventos = %d, la transición rechazada no debe dejar evento", len(staleEvents))
	}

	// A ticket that does not exist behaves like a stale guard: found=false, no
	// event, no state.
	applied, err = fixture.repo.TransitionTicket(ctx, dto.TicketTransition{
		At:       fixtureInstant,
		TicketID: uuid(721),
		From:     stateNew,
		To:       stateAttended,
		Event:    dto.NewTicketEvent{Actor: uuid(50), Kind: dto.TicketEventKindTransition},
	})
	if err != nil {
		t.Fatalf("TransitionTicket() error inesperado: %v", err)
	}
	if applied {
		t.Fatal("TransitionTicket() aplicó una transición sobre un ticket inexistente")
	}
}

// TestAddTicketNoteWritesEventAndActivity pins the single write group of a note
// (review R3-note-nonatomic): the audited event AND the activity of the ticket
// land together, and the ticket the adapter reads back is the one after its own
// note.
func TestAddTicketNoteWritesEventAndActivity(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()
	id := uuid(725)
	fixture.createTicket(t, openTicket{id: id, clientID: fixture.client})

	before, found, err := fixture.repo.GetTicket(ctx, id)
	if err != nil || !found {
		t.Fatalf("GetTicket() = %t, %v", found, err)
	}

	// The timestamps have millisecond precision, so the two writes must be at
	// least a millisecond apart to be distinguishable.
	time.Sleep(3 * time.Millisecond)

	payload := `{"text":"vuelvo por lo mismo"}`
	record, applied, err := fixture.repo.AddTicketNote(ctx, dto.TicketNoteAppend{
		TicketID: id,
		Event:    dto.NewTicketEvent{Actor: uuid(51), Kind: dto.TicketEventKindNote, Payload: payload},
	})
	if err != nil {
		t.Fatalf("AddTicketNote() error inesperado: %v", err)
	}
	if !applied {
		t.Fatal("AddTicketNote() no anotó un ticket abierto")
	}
	if record.ID != id {
		t.Fatalf("record.ID = %q, se esperaba %q", record.ID, id)
	}
	if record.UpdatedAt == before.UpdatedAt {
		t.Fatalf("updated_at = %q, se esperaba que la nota moviera la actividad", record.UpdatedAt)
	}
	if record.State != before.State {
		t.Fatalf("state = %q, la nota no debe cambiar el estado", record.State)
	}

	events, err := fixture.repo.ListTicketEvents(ctx, id)
	if err != nil {
		t.Fatalf("ListTicketEvents() error inesperado: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("eventos = %d, se esperaba la creación y la nota", len(events))
	}
	note := events[len(events)-1]
	if note.Kind != dto.TicketEventKindNote || note.Actor != uuid(51) {
		t.Fatalf("último evento = %+v, se esperaba la nota con su actor", note)
	}
	if note.Payload != payload {
		t.Fatalf("payload = %q, se esperaba %q", note.Payload, payload)
	}
}

// TestAddTicketNoteRefusesAClosedTicket pins the state guard of the note (review
// R1-NOTE-RACE): against a closed ticket the guarded touch matches no row, so the
// note writes NOTHING — no event and no activity — instead of reopening a closed
// conversation. A ticket that does not exist behaves the same (found=false).
func TestAddTicketNoteRefusesAClosedTicket(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()
	id := uuid(726)
	fixture.createTicket(t, openTicket{id: id, clientID: fixture.client, state: stateResolved})

	before, found, err := fixture.repo.GetTicket(ctx, id)
	if err != nil || !found {
		t.Fatalf("GetTicket() = %t, %v", found, err)
	}
	time.Sleep(3 * time.Millisecond)

	note := dto.TicketNoteAppend{
		TicketID: id,
		Event:    dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindNote},
	}
	if _, applied, err := fixture.repo.AddTicketNote(ctx, note); err != nil || applied {
		t.Fatalf("AddTicketNote(ticket cerrado) = %t, %v; se esperaba false sin error", applied, err)
	}

	after, _, err := fixture.repo.GetTicket(ctx, id)
	if err != nil {
		t.Fatalf("GetTicket() error inesperado: %v", err)
	}
	if after.UpdatedAt != before.UpdatedAt {
		t.Fatalf("updated_at = %q, el ticket cerrado no debe moverse", after.UpdatedAt)
	}
	if events, err := fixture.repo.ListTicketEvents(ctx, id); err != nil || len(events) != 1 {
		t.Fatalf("eventos = %d, %v; se esperaba solo la creación", len(events), err)
	}

	note.TicketID = uuid(727)
	if _, applied, err := fixture.repo.AddTicketNote(ctx, note); err != nil || applied {
		t.Fatalf("AddTicketNote(ticket inexistente) = %t, %v; se esperaba false sin error", applied, err)
	}
}

// TestAddTicketNoteRollsBackAFailedAppend pins the atomicity of the failed path:
// when the event cannot be written, the activity the transaction already touched
// is rolled back with it, so the F2 inactivity clock never reads a note that does
// not exist.
func TestAddTicketNoteRollsBackAFailedAppend(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()
	id := uuid(728)
	fixture.createTicket(t, openTicket{id: id, clientID: fixture.client})

	before, found, err := fixture.repo.GetTicket(ctx, id)
	if err != nil || !found {
		t.Fatalf("GetTicket() = %t, %v", found, err)
	}
	time.Sleep(3 * time.Millisecond)

	if _, err := fixture.handle.Exec(`DROP TABLE ticket_events`); err != nil {
		t.Fatalf("romper la tabla de eventos: %v", err)
	}
	if _, _, err := fixture.repo.AddTicketNote(ctx, dto.TicketNoteAppend{
		TicketID: id,
		Event:    dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindNote},
	}); err == nil {
		t.Fatal("AddTicketNote() debía fallar con la tabla de eventos ausente")
	}

	after, found, err := fixture.repo.GetTicket(ctx, id)
	if err != nil || !found {
		t.Fatalf("GetTicket() = %t, %v", found, err)
	}
	if after.UpdatedAt != before.UpdatedAt {
		t.Fatalf("updated_at = %q, la nota fallida no debe mover la actividad", after.UpdatedAt)
	}
}

// TestAddTicketNoteRejectsBrokenInput pins that the adapter refuses what cannot
// be written BEFORE a transaction exists. The guard needs no state argument any
// more (it derives terminality from the configured transitions), so what remains
// refusable is the event itself.
func TestAddTicketNoteRejectsBrokenInput(t *testing.T) {
	fixture := newTicketFixture(t)
	id := uuid(729)
	fixture.createTicket(t, openTicket{id: id, clientID: fixture.client})

	cases := []struct {
		name string
		note dto.TicketNoteAppend
	}{
		{"sin ticket", dto.TicketNoteAppend{
			Event: dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindNote},
		}},
		{"sin actor", dto.TicketNoteAppend{
			TicketID: id,
			Event:    dto.NewTicketEvent{Kind: dto.TicketEventKindNote},
		}},
		{"payload inválido", dto.TicketNoteAppend{
			TicketID: id,
			Event:    dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindNote, Payload: "{no es json"},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, applied, err := fixture.repo.AddTicketNote(context.Background(), tc.note); err == nil || applied {
				t.Fatalf("AddTicketNote(%+v) = %t, %v; debía fallar", tc.note, applied, err)
			}
		})
	}
}

// TestTouchTicketMovesActivity pins the activity signal: updated_at moves forward
// (it is what the F2 scheduler reads for inactivity) while the state is untouched.
func TestTouchTicketMovesActivity(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()
	id := uuid(730)
	fixture.createTicket(t, openTicket{id: id, clientID: fixture.client})

	before, found, err := fixture.repo.GetTicket(ctx, id)
	if err != nil || !found {
		t.Fatalf("GetTicket() = %t, %v", found, err)
	}

	// The timestamps have millisecond precision, so the two writes must be at
	// least a millisecond apart to be distinguishable.
	time.Sleep(3 * time.Millisecond)

	touched, err := fixture.repo.TouchTicket(ctx, id)
	if err != nil {
		t.Fatalf("TouchTicket() error inesperado: %v", err)
	}
	if !touched {
		t.Fatal("TouchTicket() no encontró el ticket")
	}

	after, _, err := fixture.repo.GetTicket(ctx, id)
	if err != nil {
		t.Fatalf("GetTicket() error inesperado: %v", err)
	}
	if after.UpdatedAt == before.UpdatedAt {
		t.Fatalf("updated_at = %q, se esperaba que la actividad lo moviera", after.UpdatedAt)
	}
	if after.State != before.State {
		t.Fatalf("state = %q, la actividad no debe cambiar el estado", after.State)
	}

	if touched, err := fixture.repo.TouchTicket(ctx, uuid(731)); err != nil || touched {
		t.Fatalf("TouchTicket(inexistente) = %t, %v; se esperaba false sin error", touched, err)
	}
}

// TestTicketsRepoPropagatesDatabaseFailure pins that an infrastructure failure is
// reported as an error and never as an empty result.
func TestTicketsRepoPropagatesDatabaseFailure(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()
	id := uuid(740)
	fixture.createTicket(t, openTicket{id: id, clientID: fixture.client})

	if _, err := fixture.handle.Exec(`DROP TABLE ticket_events`); err != nil {
		t.Fatalf("romper la tabla de eventos: %v", err)
	}
	if _, err := fixture.repo.ListTicketEvents(ctx, id); err == nil {
		t.Fatal("ListTicketEvents() debía fallar con la tabla ausente")
	}
	if _, err := fixture.repo.AppendTicketEvent(ctx, dto.NewTicketEvent{
		TicketID: id, Actor: fixture.client, Kind: dto.TicketEventKindNote,
	}); err == nil {
		t.Fatal("AppendTicketEvent() debía fallar con la tabla ausente")
	}

	if _, err := fixture.handle.Exec(`DROP TABLE tickets`); err != nil {
		t.Fatalf("romper la tabla de tickets: %v", err)
	}
	if _, _, err := fixture.repo.GetTicket(ctx, id); err == nil {
		t.Fatal("GetTicket() debía fallar con la tabla ausente")
	}
	if _, err := fixture.repo.ListTickets(ctx, dto.TicketQuery{Limit: 10}); err == nil {
		t.Fatal("ListTickets() debía fallar con la tabla ausente")
	}
	if _, err := fixture.repo.TransitionTicket(ctx, dto.TicketTransition{
		At:       fixtureInstant,
		TicketID: id,
		From:     stateNew,
		To:       stateResolved,
		Event:    dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindTransition},
	}); err == nil {
		t.Fatal("TransitionTicket() debía fallar con la tabla ausente")
	}
}

// ticketIDs projects the ids of a ticket page.
func ticketIDs(tickets []dto.TicketRecord) []string {
	values := make([]string, 0, len(tickets))
	for _, ticket := range tickets {
		values = append(values, ticket.ID)
	}
	return values
}

// hasTicketID reports whether the page contains want.
func hasTicketID(tickets []dto.TicketRecord, want string) bool {
	for _, ticket := range tickets {
		if ticket.ID == want {
			return true
		}
	}
	return false
}

// TestOneCommandStampsItsRowFromOneRead pins the second half of rider
// R3-tickets-rotation-renamed: after the clock port, the instant a command carries is what the
// adapter writes, so created_at/updated_at/closed_at and the deadline of ONE command cannot
// differ by fractions of a second — the SQL no longer asks for its own now.
func TestOneCommandStampsItsRowFromOneRead(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()
	const created = "2026-03-03T10:00:00.000Z"

	err := fixture.repo.CreateTicket(ctx, dto.NewTicket{
		ID:           uuid(900),
		TicketType:   dto.ConsultaTicketTypeName,
		ClientID:     fixture.client,
		State:        stateNew,
		At:           created,
		DeadlineAt:   "2026-03-04T10:00:00.000Z",
		OpeningEvent: dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindCreated},
	})
	if err != nil {
		t.Fatalf("CreateTicket() error inesperado: %v", err)
	}

	var createdAt, updatedAt string
	if err := fixture.handle.QueryRow(
		`SELECT created_at, updated_at FROM tickets WHERE id = ?`, uuid(900)).
		Scan(&createdAt, &updatedAt); err != nil {
		t.Fatalf("leer las marcas del ticket: %v", err)
	}
	if createdAt != created || updatedAt != created {
		t.Fatalf("created_at/updated_at = %q/%q, se esperaba el instante de la operación %q",
			createdAt, updatedAt, created)
	}

	const closed = "2026-03-05T12:30:00.000Z"
	applied, err := fixture.repo.TransitionTicket(ctx, dto.TicketTransition{
		TicketID: uuid(900),
		From:     stateNew,
		To:       stateResolved,
		At:       closed,
		Closes:   true,
		Event:    dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindNote},
	})
	if err != nil || !applied {
		t.Fatalf("TransitionTicket() = (%v, %v), se esperaba aplicada", applied, err)
	}

	var updated, closedAt string
	if err := fixture.handle.QueryRow(
		`SELECT updated_at, closed_at FROM tickets WHERE id = ?`, uuid(900)).
		Scan(&updated, &closedAt); err != nil {
		t.Fatalf("leer las marcas de la transición: %v", err)
	}
	if updated != closed || closedAt != closed {
		t.Fatalf("updated_at/closed_at = %q/%q, se esperaba el instante de la transición %q",
			updated, closedAt, closed)
	}
}

// TestTicketListVisibilityPredicate pins the RF8 predicate WHERE THE SQL LIVES, so the
// use case double cannot drift away from the adapter unnoticed (rider
// R3-visibilityf-staff-test-authority):
//
//	unrestricted            → every ticket
//	restricted to a viewer  → the UNASSIGNED ones plus the ones assigned to that viewer
//	the client view         → only that client's rows
//
// The AREA narrowing is NOT in this statement: the adapter receives a viewer id, and the
// use case composes the area filter on top of it. That split is the contract this test
// pins; the area narrowing itself is pinned by the RF8 use case tests.
func TestTicketListVisibilityPredicate(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()

	other := uuid(3)
	seedClient(t, fixture.handle, client{id: other, phone: "+5491100000003", name: "Cliente ****0003"})
	staffID := uuid(900)
	seedStaff(t, fixture, staffID, "Santi Staff")

	mine := uuid(910)
	theirs := uuid(911)
	fixture.createTicket(t, openTicket{id: mine, clientID: fixture.client})
	fixture.createTicket(t, openTicket{id: theirs, clientID: other})

	assigned := uuid(912)
	fixture.createTicket(t, openTicket{id: assigned, clientID: other})
	if applied, err := fixture.repo.TransitionTicket(ctx, dto.TicketTransition{
		At:       fixtureInstant,
		TicketID: assigned,
		From:     stateNew,
		To:       stateAttended,
		AssignTo: staffID,
		Event:    dto.NewTicketEvent{Actor: staffID, Kind: dto.TicketEventKindTransition},
	}); err != nil || !applied {
		t.Fatalf("asignar el ticket = (%v, %v), se esperaba aplicada", applied, err)
	}

	ids := func(records []dto.TicketRecord) map[string]bool {
		out := make(map[string]bool, len(records))
		for _, record := range records {
			out[record.ID] = true
		}
		return out
	}

	t.Run("sin restricción ve todo", func(t *testing.T) {
		got, err := fixture.repo.ListTickets(ctx, dto.TicketQuery{
			Limit: 100, Visibility: dto.TicketVisibility{Unrestricted: true},
		})
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if seen := ids(got); !seen[mine] || !seen[theirs] || !seen[assigned] {
			t.Fatalf("vista sin restricción = %v, se esperaban los tres tickets", seen)
		}
	})

	t.Run("el staff restringido ve los no asignados y los suyos", func(t *testing.T) {
		got, err := fixture.repo.ListTickets(ctx, dto.TicketQuery{
			Limit: 100, Visibility: dto.TicketVisibility{ViewerID: staffID},
		})
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		seen := ids(got)
		if !seen[assigned] {
			t.Fatal("el ticket asignado al staff no aparece en su vista")
		}
		if !seen[mine] || !seen[theirs] {
			t.Fatalf("los tickets sin asignar no aparecen en la vista restringida: %v", seen)
		}
	})

	t.Run("el staff restringido no ve lo asignado a otro", func(t *testing.T) {
		otherStaff := uuid(901)
		seedStaff(t, fixture, otherStaff, "Otro Staff")
		foreign := uuid(913)
		fixture.createTicket(t, openTicket{id: foreign, clientID: other})
		if applied, err := fixture.repo.TransitionTicket(ctx, dto.TicketTransition{
			At:       fixtureInstant,
			TicketID: foreign,
			From:     stateNew,
			To:       stateAttended,
			AssignTo: otherStaff,
			Event:    dto.NewTicketEvent{Actor: otherStaff, Kind: dto.TicketEventKindTransition},
		}); err != nil || !applied {
			t.Fatalf("asignar a otro staff = (%v, %v)", applied, err)
		}
		got, err := fixture.repo.ListTickets(ctx, dto.TicketQuery{
			Limit: 100, Visibility: dto.TicketVisibility{ViewerID: staffID},
		})
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if ids(got)[foreign] {
			t.Fatal("un ticket asignado a otro staff aparece en la vista restringida")
		}
	})

	t.Run("la vista del cliente no incluye a otro cliente", func(t *testing.T) {
		got, err := fixture.repo.ListTicketsByClient(ctx, fixture.client, false, dto.TicketVisibility{}, 100, 0)
		if err != nil {
			t.Fatalf("ListTicketsByClient() error inesperado: %v", err)
		}
		seen := ids(got)
		if !seen[mine] {
			t.Fatal("el ticket propio no aparece en la vista del cliente")
		}
		if seen[theirs] || seen[assigned] || seen[uuid(913)] {
			t.Fatalf("la vista del cliente incluye tickets ajenos: %v", seen)
		}
	})
}

// TestTicketInstantsMustBeCanonical pins the adapter's second half of
// R3-at-unvalidated: the instant is bound verbatim, so a non-canonical string is refused
// instead of written into a column the scheduler later compares lexicographically.
func TestTicketInstantsMustBeCanonical(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()

	cases := map[string]string{
		"con offset":        "2026-03-02T07:00:00.000-03:00",
		"sin milisegundos":  "2026-03-02T10:00:00Z",
		"sin zona":          "2026-03-02T10:00:00.000",
		"con microsegundos": "2026-03-02T10:00:00.000123Z",
	}
	for name, instant := range cases {
		t.Run(name, func(t *testing.T) {
			err := fixture.repo.CreateTicket(ctx, dto.NewTicket{
				ID:           uuid(920),
				TicketType:   dto.ConsultaTicketTypeName,
				ClientID:     fixture.client,
				State:        stateNew,
				At:           instant,
				OpeningEvent: dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindCreated},
			})
			if err == nil {
				t.Fatalf("CreateTicket() aceptó el instante %q; se esperaba rechazo", instant)
			}
			var rows int
			if err := fixture.handle.QueryRow(`SELECT COUNT(*) FROM tickets WHERE id = ?`, uuid(920)).Scan(&rows); err != nil {
				t.Fatalf("contar: %v", err)
			}
			if rows != 0 {
				t.Fatalf("el rechazo escribió %d filas", rows)
			}
		})
	}

	t.Run("el canónico entra", func(t *testing.T) {
		if err := fixture.repo.CreateTicket(ctx, dto.NewTicket{
			ID:           uuid(921),
			TicketType:   dto.ConsultaTicketTypeName,
			ClientID:     fixture.client,
			State:        stateNew,
			At:           fixtureInstant,
			OpeningEvent: dto.NewTicketEvent{Actor: fixture.client, Kind: dto.TicketEventKindCreated},
		}); err != nil {
			t.Fatalf("CreateTicket() rechazó el instante canónico: %v", err)
		}
	})
}

// setArea places a stored ticket in an area. The fixture mirrors the engine's
// default-area write directly on the handle, because the seeded 'consulta' type
// declares no area (PRD §3.7: "sin área fija") and the board filters are about
// the tickets that DO sit in one.
func (f *ticketFixture) setArea(t *testing.T, ticketID, areaID string) {
	t.Helper()

	const placement = `UPDATE tickets SET area_id = ? WHERE id = ?`
	if _, err := f.handle.Exec(placement, areaID, ticketID); err != nil {
		t.Fatalf("fixture: poner el ticket %s en el área %s: %v", ticketID, areaID, err)
	}
}

// setUpdatedAt moves the activity instant of a stored ticket, which is the first
// key of the board's total order (ORDER BY t.updated_at DESC, t.id). The fixture
// writes it directly for the same reason setState does: the ordering is a fact of
// the stored rows, not of the transition that usually produces it.
func (f *ticketFixture) setUpdatedAt(t *testing.T, ticketID, instant string) {
	t.Helper()

	const activity = `UPDATE tickets SET updated_at = ? WHERE id = ?`
	if _, err := f.handle.Exec(activity, instant, ticketID); err != nil {
		t.Fatalf("fixture: mover la actividad del ticket %s a %s: %v", ticketID, instant, err)
	}
}

// seedBoardArea creates one area next to the seeded 'Ventas', so the filter tests
// have two real areas to tell apart (the tickets.area_id FK refuses an invented id).
func seedBoardArea(t *testing.T, handle *sql.DB, id, name string) string {
	t.Helper()

	if err := newAreasOf(t, handle).CreateArea(context.Background(), domain.Area{ID: id, Name: name}); err != nil {
		t.Fatalf("sembrar el área %q: %v", name, err)
	}
	return id
}

// boardFixture is the ticket fixture plus the two areas and two staff accounts the
// board filter tests compare: member A belongs to 'Ventas' and member B to
// 'soporte'. The seeded 'consulta' tickets are created through the adapter and
// then placed, exactly like the engine places them.
type boardFixture struct {
	*ticketFixture
	ventas  string
	soporte string
	memberA string
	memberB string
}

func newBoardFixture(t *testing.T) *boardFixture {
	t.Helper()

	fixture := newTicketFixture(t)
	board := &boardFixture{
		ticketFixture: fixture,
		ventas:        db.AreaVentasID,
		soporte:       seedBoardArea(t, fixture.handle, uuid(500), "soporte"),
		memberA:       uuid(200),
		memberB:       uuid(201),
	}
	seedAccount(t, fixture.handle, account{id: board.memberA, phone: "+5491100000200", email: "a@negocio.example", role: "staff", active: true, name: "A"})
	seedAccount(t, fixture.handle, account{id: board.memberB, phone: "+5491100000201", email: "b@negocio.example", role: "staff", active: true, name: "B"})

	areas := newAreasOf(t, fixture.handle)
	if err := areas.AssignStaff(context.Background(), board.ventas, board.memberA); err != nil {
		t.Fatalf("sumar a A al área Ventas: %v", err)
	}
	if err := areas.AssignStaff(context.Background(), board.soporte, board.memberB); err != nil {
		t.Fatalf("sumar a B al área soporte: %v", err)
	}
	return board
}

// TestListTicketsBoardFilters pins B3's filters at the persistence boundary: the
// area, the state and the assignee narrow the BOARD, they combine with each other
// AND with the RF8 view, and an empty value is exactly today's read (no filter).
//
// Every clause is a bound `(? = ” OR ...)` conjunct, so a value that matches
// nothing is an empty page and never an error (B3: "un valor que no existe no es
// un error").
func TestListTicketsBoardFilters(t *testing.T) {
	board := newBoardFixture(t)
	ctx := context.Background()
	unrestricted := dto.TicketVisibility{Unrestricted: true}

	ventasNew := uuid(750)
	ventasAttended := uuid(751)
	ventasAssigned := uuid(752)
	soporteNew := uuid(753)
	arealess := uuid(754)

	board.createTicket(t, openTicket{id: ventasNew, clientID: board.client})
	board.createTicket(t, openTicket{id: ventasAttended, clientID: board.other})
	board.createTicket(t, openTicket{id: ventasAssigned, clientID: board.client})
	board.createTicket(t, openTicket{id: soporteNew, clientID: board.other})
	board.createTicket(t, openTicket{id: arealess, clientID: board.client})

	for _, id := range []string{ventasNew, ventasAttended, ventasAssigned} {
		board.setArea(t, id, board.ventas)
	}
	board.setArea(t, soporteNew, board.soporte)
	board.setState(t, ventasAttended, stateAttended)
	board.setAssignee(t, ventasAssigned, board.memberA)

	list := func(t *testing.T, query dto.TicketQuery) []string {
		t.Helper()
		query.Limit = 100
		query.Visibility = unrestricted
		tickets, err := board.repo.ListTickets(ctx, query)
		if err != nil {
			t.Fatalf("ListTickets(%+v) error inesperado: %v", query, err)
		}
		return ticketIDs(tickets)
	}

	t.Run("sin filtros el board es el de siempre", func(t *testing.T) {
		want := []string{ventasNew, ventasAttended, ventasAssigned, soporteNew, arealess}
		if got := list(t, dto.TicketQuery{}); !equalIDSets(got, want) {
			t.Fatalf("board = %v, se esperaba el negocio entero %v", got, want)
		}
	})

	t.Run("el área acota", func(t *testing.T) {
		if got, want := list(t, dto.TicketQuery{AreaID: board.soporte}), []string{soporteNew}; !equalIDSets(got, want) {
			t.Fatalf("board del área = %v, se esperaba %v", got, want)
		}
		// A ticket with no area is not "in the empty area": the filter names one.
		if got := list(t, dto.TicketQuery{AreaID: board.ventas}); hasString(got, arealess) {
			t.Fatalf("board del área Ventas = %v, no debe incluir el ticket sin área", got)
		}
	})

	t.Run("el estado acota", func(t *testing.T) {
		if got, want := list(t, dto.TicketQuery{State: string(stateAttended)}), []string{ventasAttended}; !equalIDSets(got, want) {
			t.Fatalf("board del estado = %v, se esperaba %v", got, want)
		}
	})

	t.Run("una persona acota", func(t *testing.T) {
		if got, want := list(t, dto.TicketQuery{AssignedTo: board.memberA}), []string{ventasAssigned}; !equalIDSets(got, want) {
			t.Fatalf("board de la persona = %v, se esperaba %v", got, want)
		}
	})

	t.Run("los no asignados acotan", func(t *testing.T) {
		want := []string{ventasNew, ventasAttended, soporteNew, arealess}
		got := list(t, dto.TicketQuery{UnassignedOnly: true})
		if !equalIDSets(got, want) {
			t.Fatalf("board sin asignar = %v, se esperaba %v", got, want)
		}
		if hasString(got, ventasAssigned) {
			t.Fatalf("board sin asignar = %v, incluye un ticket asignado", got)
		}
	})

	t.Run("los tres filtros se combinan", func(t *testing.T) {
		query := dto.TicketQuery{
			AreaID:         board.ventas,
			State:          string(stateNew),
			UnassignedOnly: true,
		}
		if got, want := list(t, query), []string{ventasNew}; !equalIDSets(got, want) {
			t.Fatalf("board combinado = %v, se esperaba %v", got, want)
		}
	})

	t.Run("un valor que no existe es un board vacío, no un error", func(t *testing.T) {
		queries := []dto.TicketQuery{
			{AreaID: uuid(999)},
			{State: "estado-inventado"},
			{AssignedTo: uuid(998)},
		}
		for _, query := range queries {
			query.Limit = 100
			query.Visibility = unrestricted
			tickets, err := board.repo.ListTickets(ctx, query)
			if err != nil {
				t.Fatalf("ListTickets(%+v) error inesperado para un valor inexistente: %v", query, err)
			}
			if len(tickets) != 0 {
				t.Fatalf("ListTickets(%+v) = %v, se esperaba vacío", query, ticketIDs(tickets))
			}
		}
	})

	t.Run("los filtros del board no aplican a la vista de un cliente", func(t *testing.T) {
		// Fail-closed instead of silently ignoring the filter: the client view
		// has its own statement and no board filters, so a query that carries
		// both is refused rather than answered with more rows than it asked for.
		_, err := board.repo.ListTickets(ctx, dto.TicketQuery{
			ClientID: board.client,
			AreaID:   board.ventas,
			Limit:    10,
		})
		if err == nil {
			t.Fatal("ListTickets() con filtros del board y cliente debía fallar (fail-closed)")
		}
		if _, err := board.repo.CountTickets(ctx, dto.TicketQuery{
			ClientID:   board.client,
			AssignedTo: board.memberA,
		}); err == nil {
			t.Fatal("CountTickets() con filtros del board y cliente debía fallar (fail-closed)")
		}
	})
}

// TestListTicketsBoardFilterNeverWidensVisibility pins B3's most dangerous
// sentence where the SQL lives: "el filtro compone con la visibilidad, nunca la
// reemplaza".
//
// Two staff callers, one database: A belongs to 'Ventas' and B to 'soporte'. The
// store's RF8 clause narrows by ASSIGNMENT (the unassigned pool plus the viewer's
// own work — the pool is deliberately arealess-inclusive, see
// TestListTicketsVisibility), so what the board filter must never do is turn a
// filter value into a second, wider view: naming B, or B's area, from A's session
// reads nothing that A could not already see, and in this fixture that is an
// empty board.
func TestListTicketsBoardFilterNeverWidensVisibility(t *testing.T) {
	board := newBoardFixture(t)
	ctx := context.Background()

	aOwn := uuid(760)
	bOwn := uuid(761)
	poolVentas := uuid(762)

	board.createTicket(t, openTicket{id: aOwn, clientID: board.client})
	board.createTicket(t, openTicket{id: bOwn, clientID: board.other})
	board.createTicket(t, openTicket{id: poolVentas, clientID: board.client})
	board.setArea(t, aOwn, board.ventas)
	board.setArea(t, bOwn, board.soporte)
	board.setArea(t, poolVentas, board.ventas)
	board.setAssignee(t, aOwn, board.memberA)
	board.setAssignee(t, bOwn, board.memberB)

	viewOf := func(t *testing.T, viewer string, query dto.TicketQuery) []string {
		t.Helper()
		query.Limit = 100
		query.Visibility = dto.TicketVisibility{ViewerID: viewer}
		tickets, err := board.repo.ListTickets(ctx, query)
		if err != nil {
			t.Fatalf("ListTickets(%+v) error inesperado: %v", query, err)
		}
		return ticketIDs(tickets)
	}

	t.Run("A ve su trabajo y el pool, no lo de B", func(t *testing.T) {
		if got, want := viewOf(t, board.memberA, dto.TicketQuery{}), []string{aOwn, poolVentas}; !equalIDSets(got, want) {
			t.Fatalf("vista de A = %v, se esperaba %v", got, want)
		}
	})

	t.Run("A filtrando por B ve vacío, no el trabajo de B", func(t *testing.T) {
		got := viewOf(t, board.memberA, dto.TicketQuery{AssignedTo: board.memberB})
		if len(got) != 0 {
			t.Fatalf("vista de A filtrada por B = %v, se esperaba vacío", got)
		}
	})

	t.Run("A filtrando por el área de B ve vacío, no el ticket de B", func(t *testing.T) {
		got := viewOf(t, board.memberA, dto.TicketQuery{AreaID: board.soporte})
		if len(got) != 0 {
			t.Fatalf("vista de A filtrada por el área de B = %v, se esperaba vacío", got)
		}
	})

	t.Run("B sí ve lo suyo al filtrar por su área y su persona", func(t *testing.T) {
		got := viewOf(t, board.memberB, dto.TicketQuery{AreaID: board.soporte, AssignedTo: board.memberB})
		if want := []string{bOwn}; !equalIDSets(got, want) {
			t.Fatalf("vista de B = %v, se esperaba %v", got, want)
		}
	})

	t.Run("el filtro es un subconjunto de la vista, nunca una ampliación", func(t *testing.T) {
		// The general form of the invariant, with a ticket in B's area that A can
		// already see (the arealess-inclusive pool): the area filter may leave it
		// in, and what it may never do is add a row.
		poolSoporte := uuid(763)
		board.createTicket(t, openTicket{id: poolSoporte, clientID: board.other})
		board.setArea(t, poolSoporte, board.soporte)

		visible := viewOf(t, board.memberA, dto.TicketQuery{})
		filtered := viewOf(t, board.memberA, dto.TicketQuery{AreaID: board.soporte})
		for _, id := range filtered {
			if !hasString(visible, id) {
				t.Fatalf("el filtro devolvió %q, que no está en la vista sin filtro %v", id, visible)
			}
		}
		if hasString(filtered, bOwn) {
			t.Fatalf("el filtro del área de B devolvió el ticket de B: %v", filtered)
		}
		if want := []string{poolSoporte}; !equalIDSets(filtered, want) {
			t.Fatalf("vista de A filtrada por el área de B = %v, se esperaba sólo el pool %v", filtered, want)
		}
	})
}

// TestCountTicketsCountsTheSamePredicate pins B4's header: the count is the total
// of the SAME predicate the page was read with — filters, closed rule and RF8
// view included — and it ignores the page window, so a page far past the end
// still reports how many rows match.
func TestCountTicketsCountsTheSamePredicate(t *testing.T) {
	board := newBoardFixture(t)
	ctx := context.Background()

	openOne := uuid(770)
	openTwo := uuid(771)
	closedOne := uuid(772)
	assigned := uuid(773)
	soporte := uuid(774)

	board.createTicket(t, openTicket{id: openOne, clientID: board.client})
	board.createTicket(t, openTicket{id: openTwo, clientID: board.other})
	board.createTicket(t, openTicket{id: closedOne, clientID: board.client, state: stateResolved})
	board.createTicket(t, openTicket{id: assigned, clientID: board.other})
	board.createTicket(t, openTicket{id: soporte, clientID: board.client})
	board.setArea(t, openOne, board.ventas)
	board.setArea(t, assigned, board.ventas)
	board.setArea(t, soporte, board.soporte)
	board.setAssignee(t, assigned, board.memberA)
	board.setAssignee(t, soporte, board.memberB)

	queries := []struct {
		name  string
		query dto.TicketQuery
		want  int
	}{
		{name: "abiertos de todo el negocio", query: dto.TicketQuery{}, want: 4},
		{name: "con cerrados", query: dto.TicketQuery{IncludeClosed: true}, want: 5},
		{name: "por área", query: dto.TicketQuery{AreaID: board.ventas}, want: 2},
		{name: "por estado", query: dto.TicketQuery{State: string(stateResolved), IncludeClosed: true}, want: 1},
		{name: "por persona", query: dto.TicketQuery{AssignedTo: board.memberA}, want: 1},
		{name: "sin asignar", query: dto.TicketQuery{UnassignedOnly: true}, want: 2},
	}

	for _, tc := range queries {
		t.Run(tc.name, func(t *testing.T) {
			tc.query.Visibility = dto.TicketVisibility{Unrestricted: true}
			tc.query.Limit = 1000
			rows, err := board.repo.ListTickets(ctx, tc.query)
			if err != nil {
				t.Fatalf("ListTickets() error inesperado: %v", err)
			}
			total, err := board.repo.CountTickets(ctx, tc.query)
			if err != nil {
				t.Fatalf("CountTickets() error inesperado: %v", err)
			}
			if total != tc.want {
				t.Fatalf("CountTickets() = %d, se esperaban %d (%v)", total, tc.want, ticketIDs(rows))
			}
			if total != len(rows) {
				t.Fatalf("conteo = %d, la misma consulta devolvió %d filas (%v)", total, len(rows), ticketIDs(rows))
			}
		})
	}

	t.Run("el conteo ignora la página", func(t *testing.T) {
		query := dto.TicketQuery{
			IncludeClosed: true,
			Limit:         1,
			Offset:        99,
			Visibility:    dto.TicketVisibility{Unrestricted: true},
		}
		rows, err := board.repo.ListTickets(ctx, query)
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if len(rows) != 0 {
			t.Fatalf("la página 100 debía estar vacía: %v", ticketIDs(rows))
		}
		total, err := board.repo.CountTickets(ctx, query)
		if err != nil {
			t.Fatalf("CountTickets() error inesperado: %v", err)
		}
		if total != 5 {
			t.Fatalf("CountTickets() pasado el final = %d, se esperaban 5", total)
		}
	})

	t.Run("el conteo respeta la vista del staff", func(t *testing.T) {
		// A sees its own assignment plus the unassigned pool, so the header counts
		// that view — never the business it may not read.
		query := dto.TicketQuery{
			IncludeClosed: true,
			Limit:         1000,
			Visibility:    dto.TicketVisibility{ViewerID: board.memberA},
		}
		rows, err := board.repo.ListTickets(ctx, query)
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		total, err := board.repo.CountTickets(ctx, query)
		if err != nil {
			t.Fatalf("CountTickets() error inesperado: %v", err)
		}
		if total != len(rows) || total != 4 {
			t.Fatalf("conteo de la vista de A = %d con %d filas, se esperaban 4", total, len(rows))
		}
	})

	t.Run("el conteo de la vista por cliente", func(t *testing.T) {
		query := dto.TicketQuery{
			ClientID:      board.client,
			IncludeClosed: true,
			Limit:         1000,
			Visibility:    dto.TicketVisibility{Unrestricted: true},
		}
		rows, err := board.repo.ListTickets(ctx, query)
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		total, err := board.repo.CountTickets(ctx, query)
		if err != nil {
			t.Fatalf("CountTickets() error inesperado: %v", err)
		}
		if total != len(rows) || total != 3 {
			t.Fatalf("conteo del cliente = %d con %d filas, se esperaban 3", total, len(rows))
		}
	})
}

// TestListTicketsPaginationIsTotal pins B8's "paginación sin pérdidas ni
// duplicados": the page window slides over ONE total order
// (ORDER BY t.updated_at DESC, t.id), so consecutive pages contain every row
// exactly once — including the rows whose activity instant ties, which is what
// the id tiebreak is for.
func TestListTicketsPaginationIsTotal(t *testing.T) {
	board := newBoardFixture(t)
	ctx := context.Background()

	// Five rows over three activity instants: two share the newest, so the id
	// decides their relative order and a naive "ORDER BY updated_at" would have no
	// total order to page over.
	oldest := uuid(780)
	oldestSecond := uuid(781)
	tiedLow := uuid(782)
	tiedHigh := uuid(783)
	middle := uuid(784)
	for _, id := range []string{oldest, oldestSecond, tiedLow, tiedHigh, middle} {
		board.createTicket(t, openTicket{id: id, clientID: board.client})
	}
	board.setUpdatedAt(t, oldest, "2026-03-01T09:00:00.000Z")
	board.setUpdatedAt(t, oldestSecond, "2026-03-01T09:00:00.000Z")
	board.setUpdatedAt(t, middle, "2026-03-02T09:00:00.000Z")
	board.setUpdatedAt(t, tiedLow, "2026-03-03T09:00:00.000Z")
	board.setUpdatedAt(t, tiedHigh, "2026-03-03T09:00:00.000Z")

	page := func(offset int) []string {
		t.Helper()
		tickets, err := board.repo.ListTickets(ctx, dto.TicketQuery{
			Limit:      2,
			Offset:     offset,
			Visibility: dto.TicketVisibility{Unrestricted: true},
		})
		if err != nil {
			t.Fatalf("ListTickets(offset %d) error inesperado: %v", offset, err)
		}
		return ticketIDs(tickets)
	}

	want := []string{tiedLow, tiedHigh, middle, oldest, oldestSecond}
	var seen []string
	for offset := 0; offset < 6; offset += 2 {
		seen = append(seen, page(offset)...)
	}
	if len(seen) != len(want) {
		t.Fatalf("las páginas devolvieron %d filas, se esperaban %d: %v", len(seen), len(want), seen)
	}
	unique := make(map[string]bool, len(seen))
	for _, id := range seen {
		if unique[id] {
			t.Fatalf("el ticket %q apareció en más de una página: %v", id, seen)
		}
		unique[id] = true
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("orden paginado = %v, se esperaba %v", seen, want)
		}
	}
}

// TestListTicketsFilteredPagesWalkTheTotalOrder pins the property the page read's
// two halves have to keep together (F4 T8): the page is DECIDED by the predicate —
// the closed rule, the board filters and the RF8 view — and RENDERED in the total
// order, so sliding pages over ANY filter rebuild that filtered order with no gap,
// no duplicate and no row the predicate excluded, and the header's count equals the
// same order's length instead of the page size.
//
// The fixture is built so a wrong half shows: the newest activity of all belongs to
// a CLOSED ticket, two open tickets tie at the newest instant (the id decides) and a
// page boundary falls inside that tie.
func TestListTicketsFilteredPagesWalkTheTotalOrder(t *testing.T) {
	board := newBoardFixture(t)
	ctx := context.Background()

	freshLow := uuid(790)
	freshHigh := uuid(791)
	ventasOld := uuid(792)
	soporteFresh := uuid(793)
	soporteOld := uuid(794)
	closedNewest := uuid(795)
	assignedFresh := uuid(796)

	board.createTicket(t, openTicket{id: freshLow, clientID: board.client})
	board.createTicket(t, openTicket{id: freshHigh, clientID: board.client})
	board.createTicket(t, openTicket{id: ventasOld, clientID: board.other, state: stateAttended})
	board.createTicket(t, openTicket{id: soporteFresh, clientID: board.other})
	board.createTicket(t, openTicket{id: soporteOld, clientID: board.client, state: stateAttended})
	board.createTicket(t, openTicket{id: closedNewest, clientID: board.client, state: stateResolved})
	board.createTicket(t, openTicket{id: assignedFresh, clientID: board.other})

	for _, id := range []string{freshLow, freshHigh, ventasOld, closedNewest, assignedFresh} {
		board.setArea(t, id, board.ventas)
	}
	for _, id := range []string{soporteFresh, soporteOld} {
		board.setArea(t, id, board.soporte)
	}
	board.setAssignee(t, assignedFresh, board.memberA)

	board.setUpdatedAt(t, freshLow, "2026-03-05T09:00:00.000Z")
	board.setUpdatedAt(t, freshHigh, "2026-03-05T09:00:00.000Z")
	board.setUpdatedAt(t, ventasOld, "2026-03-01T09:00:00.000Z")
	board.setUpdatedAt(t, soporteFresh, "2026-03-04T09:00:00.000Z")
	board.setUpdatedAt(t, soporteOld, "2026-03-02T09:00:00.000Z")
	board.setUpdatedAt(t, closedNewest, "2026-03-06T09:00:00.000Z")
	board.setUpdatedAt(t, assignedFresh, "2026-03-03T09:00:00.000Z")

	cases := []struct {
		name  string
		query dto.TicketQuery
		want  []string
	}{
		{
			name:  "abiertos de todo el negocio",
			query: dto.TicketQuery{},
			// closedNewest is the most recent activity of the database and still
			// the FIRST row the open board must not render.
			want: []string{freshLow, freshHigh, soporteFresh, assignedFresh, soporteOld, ventasOld},
		},
		{
			name:  "con cerrados",
			query: dto.TicketQuery{IncludeClosed: true},
			want:  []string{closedNewest, freshLow, freshHigh, soporteFresh, assignedFresh, soporteOld, ventasOld},
		},
		{
			name:  "por área",
			query: dto.TicketQuery{AreaID: board.ventas},
			want:  []string{freshLow, freshHigh, assignedFresh, ventasOld},
		},
		{
			name:  "por estado",
			query: dto.TicketQuery{State: string(stateNew)},
			want:  []string{freshLow, freshHigh, soporteFresh, assignedFresh},
		},
		{
			name:  "sin asignar",
			query: dto.TicketQuery{UnassignedOnly: true},
			want:  []string{freshLow, freshHigh, soporteFresh, soporteOld, ventasOld},
		},
		{
			name:  "por persona",
			query: dto.TicketQuery{AssignedTo: board.memberA},
			want:  []string{assignedFresh},
		},
		{
			name:  "la vista del staff",
			query: dto.TicketQuery{Visibility: dto.TicketVisibility{ViewerID: board.memberA}},
			want:  []string{freshLow, freshHigh, soporteFresh, assignedFresh, soporteOld, ventasOld},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The case may ask for a narrowed view (the staff one does); every other
			// case reads the whole business.
			if tc.query.Visibility == (dto.TicketVisibility{}) {
				tc.query.Visibility = dto.TicketVisibility{Unrestricted: true}
			}
			tc.query.Limit = 100
			reference, err := board.repo.ListTickets(ctx, tc.query)
			if err != nil {
				t.Fatalf("ListTickets(%+v) error inesperado: %v", tc.query, err)
			}
			if got := ticketIDs(reference); !sameOrder(got, tc.want) {
				t.Fatalf("el listado ordenó %v, se esperaba %v", got, tc.want)
			}

			total, err := board.repo.CountTickets(ctx, tc.query)
			if err != nil {
				t.Fatalf("CountTickets(%+v) error inesperado: %v", tc.query, err)
			}
			if total != len(tc.want) {
				t.Fatalf("el encabezado cuenta %d, el mismo predicado ordena %d: %v", total, len(tc.want), tc.want)
			}

			// Every page size that does NOT divide the set, so the last page is a
			// partial one and a boundary that falls inside the tie is exercised.
			for _, size := range []int{1, 2, 3, 4} {
				seen := make([]string, 0, len(tc.want))
				for offset := 0; offset <= len(tc.want); offset += size {
					page := tc.query
					page.Limit = size
					page.Offset = offset
					rows, err := board.repo.ListTickets(ctx, page)
					if err != nil {
						t.Fatalf("ListTickets(límite %d, desplazamiento %d) error inesperado: %v", size, offset, err)
					}
					seen = append(seen, ticketIDs(rows)...)
				}
				if !sameOrder(seen, tc.want) {
					t.Fatalf("las páginas de %d recorrieron %v, se esperaba %v", size, seen, tc.want)
				}
			}
		})
	}
}

// sameOrder reports whether got is exactly want, element by element: the total
// order is part of the list's contract, so a set comparison is not enough.
func sameOrder(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// hasString reports whether values contains want.
func hasString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// --- The two assignment writes of the board (F4 T4, internal-panel B2/B8) ---

// assignmentOf reads a ticket's assignee straight from the row, so the assertions do
// not go through the code under test.
func assignmentOf(t *testing.T, handle *sql.DB, ticketID string) string {
	t.Helper()
	return queryScalar(t, handle, `SELECT COALESCE(assigned_to, '') FROM tickets WHERE id = ?`, ticketID)
}

// eventCountOf reads how many history rows a ticket has.
func eventCountOf(t *testing.T, handle *sql.DB, ticketID string) string {
	t.Helper()
	return queryScalar(t, handle, `SELECT COUNT(*) FROM ticket_events WHERE ticket_id = ?`, ticketID)
}

// assignmentCommand builds the carrier the adapter writes, with the fixture instant
// and the audited event of an assignment.
func assignmentCommand(ticketID, assigneeID string) dto.TicketAssignment {
	return dto.TicketAssignment{
		TicketID:   ticketID,
		AssigneeID: assigneeID,
		At:         fixtureInstant,
		Event: dto.NewTicketEvent{
			TicketID: ticketID,
			Actor:    assigneeID,
			Kind:     dto.TicketEventKindAssigned,
			Payload:  `{"assigned_to":"` + assigneeID + `"}`,
		},
	}
}

// TestTakeTicketWritesTheAssignmentAndItsEvent pins the take as the adapter applies
// it: the row's assignee moves to the caller, its activity stamp is the instant the
// use case read (never SQL's own clock) and the change is audited in the same
// transaction (RF5).
func TestTakeTicketWritesTheAssignmentAndItsEvent(t *testing.T) {
	fixture := newTicketFixture(t)
	staff := uuid(50)
	seedStaff(t, fixture, staff, "ana")
	ticketID := uuid(900)
	fixture.createTicket(t, openTicket{id: ticketID, clientID: fixture.client})

	applied, err := fixture.repo.TakeTicket(context.Background(), assignmentCommand(ticketID, staff))
	if err != nil {
		t.Fatalf("TakeTicket() error inesperado: %v", err)
	}
	if !applied {
		t.Fatal("TakeTicket() = no aplicada, se esperaba la toma del ticket libre")
	}

	if got := assignmentOf(t, fixture.handle, ticketID); got != staff {
		t.Fatalf("assigned_to = %q, se esperaba %q", got, staff)
	}
	if got := queryScalar(t, fixture.handle, `SELECT updated_at FROM tickets WHERE id = ?`, ticketID); got != fixtureInstant {
		t.Fatalf("updated_at = %q, se esperaba el instante de la operación %q", got, fixtureInstant)
	}
	if got := eventCountOf(t, fixture.handle, ticketID); got != "2" {
		t.Fatalf("eventos = %s, se esperaban la creación y la asignación", got)
	}
	record, found, err := fixture.repo.GetTicket(context.Background(), ticketID)
	if err != nil || !found {
		t.Fatalf("GetTicket() = (%v, %v)", found, err)
	}
	if record.AssignedTo != staff {
		t.Fatalf("el ticket leído tiene assigned_to = %q, se esperaba %q", record.AssignedTo, staff)
	}
}

// TestTakeTicketRefusesATicketAlreadyAssigned pins B8's invariant at the statement
// level: the `assigned_to IS NULL` guard refuses the second take, nothing is written
// (no assignee change and no event) and the adapter reports it instead of overwriting
// the winner.
func TestTakeTicketRefusesATicketAlreadyAssigned(t *testing.T) {
	fixture := newTicketFixture(t)
	first, second := uuid(50), uuid(51)
	seedStaff(t, fixture, first, "ana")
	seedStaff(t, fixture, second, "bruno")
	ticketID := uuid(900)
	fixture.createTicket(t, openTicket{id: ticketID, clientID: fixture.client})

	if applied, err := fixture.repo.TakeTicket(context.Background(), assignmentCommand(ticketID, first)); err != nil || !applied {
		t.Fatalf("primera toma = (%v, %v), se esperaba aplicada", applied, err)
	}
	applied, err := fixture.repo.TakeTicket(context.Background(), assignmentCommand(ticketID, second))
	if err != nil {
		t.Fatalf("segunda toma: error inesperado %v", err)
	}
	if applied {
		t.Fatal("segunda toma aplicada: el guard assigned_to IS NULL no se respetó")
	}

	if got := assignmentOf(t, fixture.handle, ticketID); got != first {
		t.Fatalf("assigned_to = %q, se esperaba el primero %q", got, first)
	}
	if got := eventCountOf(t, fixture.handle, ticketID); got != "2" {
		t.Fatalf("eventos = %s, la toma rechazada no debe auditar nada", got)
	}
}

// TestAssignTicketWritesTheAssignmentAndItsEvent pins the owner/admin write: the row
// takes the chosen assignee — including a reassignment of a ticket somebody already
// held, which is legitimate for the role — and each change is audited.
func TestAssignTicketWritesTheAssignmentAndItsEvent(t *testing.T) {
	fixture := newTicketFixture(t)
	first, second := uuid(50), uuid(51)
	seedStaff(t, fixture, first, "ana")
	seedStaff(t, fixture, second, "bruno")
	ticketID := uuid(900)
	fixture.createTicket(t, openTicket{id: ticketID, clientID: fixture.client})

	for index, assignee := range []string{first, second} {
		applied, err := fixture.repo.AssignTicket(context.Background(), assignmentCommand(ticketID, assignee))
		if err != nil {
			t.Fatalf("AssignTicket() error inesperado: %v", err)
		}
		if !applied {
			t.Fatalf("AssignTicket() paso %d = no aplicada", index)
		}
		if got := assignmentOf(t, fixture.handle, ticketID); got != assignee {
			t.Fatalf("assigned_to = %q, se esperaba %q", got, assignee)
		}
	}

	if got := eventCountOf(t, fixture.handle, ticketID); got != "3" {
		t.Fatalf("eventos = %s, se esperaban la creación y las dos asignaciones", got)
	}
}

// TestAssignTicketRefusesAMissingTicket pins B8's "empty assignment of a ticket that
// does not exist is not-found, not a silent success" at the write: the statement
// matches no row, the adapter reports it and no event is written.
func TestAssignTicketRefusesAMissingTicket(t *testing.T) {
	fixture := newTicketFixture(t)
	staff := uuid(50)
	seedStaff(t, fixture, staff, "ana")
	missing := uuid(901)

	applied, err := fixture.repo.AssignTicket(context.Background(), assignmentCommand(missing, staff))
	if err != nil {
		t.Fatalf("AssignTicket() error inesperado: %v", err)
	}
	if applied {
		t.Fatal("AssignTicket() = aplicada para un ticket inexistente")
	}
	if got := eventCountOf(t, fixture.handle, missing); got != "0" {
		t.Fatalf("eventos del ticket inexistente = %s, no se debe auditar nada", got)
	}
}

// TestTakeTicketHasExactlyOneWinner drives the concurrent take with two goroutines
// against the real migrated database, which is the case the guard exists for: exactly
// one take applies, the other reports that it did not, and the stored assignee is the
// winner's.
//
// The race is exercised as goroutines instead of as a statement-level test because the
// guard's job IS the interleaving: a direct `UPDATE` would only restate the SQL. The
// outcome is deterministic (one winner) even though the ORDER is not, and the database's
// own busy_timeout serializes the two writes, so the test does not depend on timing to
// pass.
//
// Backlog row R3-001 (review-8e517be1e68f32ee): two deferred transactions contending for
// the same row can still answer SQLITE_BUSY on a loaded runner instead of losing the race,
// and treating that as a Fatal made the concurrency pin flake as an ERROR. Contention is a
// POSSIBLE OUTCOME of this scene — «one wins, the other retries» — so the contender retries
// explicitly (takeTicketWithBusyRetry) without relaxing the invariant: still exactly one
// winner, still exactly one audited assignment, and any non-contention error still fails.
func TestTakeTicketHasExactlyOneWinner(t *testing.T) {
	fixture := newTicketFixture(t)
	first, second := uuid(50), uuid(51)
	seedStaff(t, fixture, first, "ana")
	seedStaff(t, fixture, second, "bruno")
	ticketID := uuid(900)
	fixture.createTicket(t, openTicket{id: ticketID, clientID: fixture.client})

	commands := []dto.TicketAssignment{
		assignmentCommand(ticketID, first),
		assignmentCommand(ticketID, second),
	}

	type outcome struct {
		assigneeID string
		applied    bool
		err        error
	}
	results := make(chan outcome, len(commands))
	start := make(chan struct{})
	var wait sync.WaitGroup
	for _, command := range commands {
		wait.Add(1)
		go func(command dto.TicketAssignment) {
			defer wait.Done()
			<-start
			applied, err := takeTicketWithBusyRetry(func() (bool, error) {
				return fixture.repo.TakeTicket(context.Background(), command)
			})
			results <- outcome{assigneeID: command.AssigneeID, applied: applied, err: err}
		}(command)
	}
	close(start)
	wait.Wait()
	close(results)

	winners := make([]string, 0, 1)
	for result := range results {
		if result.err != nil {
			t.Fatalf("toma concurrente: error inesperado %v", result.err)
		}
		if result.applied {
			winners = append(winners, result.assigneeID)
		}
	}
	if len(winners) != 1 {
		t.Fatalf("ganadores = %v, se esperaba exactamente uno", winners)
	}
	if got := assignmentOf(t, fixture.handle, ticketID); got != winners[0] {
		t.Fatalf("assigned_to = %q, se esperaba el ganador %q", got, winners[0])
	}
	if got := eventCountOf(t, fixture.handle, ticketID); got != "2" {
		t.Fatalf("eventos = %s, se esperaban exactamente una asignación auditada", got)
	}
}

// sqliteCodedError is the shape of the driver's error the contention classification reads: the
// extended result code, never the message text (the same rule the adapters follow).
type sqliteCodedError struct{ code int }

func (e sqliteCodedError) Error() string { return "sqlite: resultado con código extendido" }
func (e sqliteCodedError) Code() int     { return e.code }

// sqliteBusyError reports whether err belongs to SQLite's contention family — SQLITE_BUSY (base 5)
// or SQLITE_LOCKED (base 6), extended codes included — which is a retryable outcome of two writers
// contending, never a text match.
func sqliteBusyError(err error) bool {
	var coder interface{ Code() int }
	if !errors.As(err, &coder) {
		return false
	}
	base := coder.Code() & 0xff
	return base == 5 || base == 6
}

// takeTicketBusyAttempts bounds the retries of a contention: a database that stays locked still
// surfaces as an error instead of looping forever, and a lost race still answers applied=false.
const takeTicketBusyAttempts = 6

// takeTicketWithBusyRetry runs one guarded take and treats SQLITE_BUSY as a possible outcome of the
// contention scene (backlog row R3-001 of review-8e517be1e68f32ee): the contender of «one wins, the
// other retries» retries with a growing backoff, bounded. Everything that is not contention — a
// plain error, a lock that never releases — is returned as it came.
func takeTicketWithBusyRetry(attempt func() (bool, error)) (bool, error) {
	var lastErr error
	backoff := time.Millisecond
	for tries := 0; tries < takeTicketBusyAttempts; tries++ {
		applied, err := attempt()
		if err == nil {
			return applied, nil
		}
		if !sqliteBusyError(err) {
			return applied, err
		}
		lastErr = err
		time.Sleep(backoff)
		if backoff < 50*time.Millisecond {
			backoff *= 2
		}
	}
	return false, lastErr
}

// TestTakeTicketBusyContentionRetriesWithoutRelaxingTheInvariant pins the retry half of backlog row
// R3-001 (review-8e517be1e68f32ee) deterministically, without depending on scheduler timing: a
// contention answer is retried until the write lands, a loser still answers applied=false, a
// permanent busy exhausts the bounded attempts and surfaces the error, and a plain error whose
// TEXT says SQLITE_BUSY is not retried — the classification reads the code, never the message.
func TestTakeTicketBusyContentionRetriesWithoutRelaxingTheInvariant(t *testing.T) {
	t.Run("un BUSY del contendiente se reintenta y la toma llega", func(t *testing.T) {
		calls := 0
		applied, err := takeTicketWithBusyRetry(func() (bool, error) {
			calls++
			if calls < 3 {
				return false, sqliteCodedError{code: 517} // SQLITE_BUSY_SNAPSHOT
			}
			return true, nil
		})
		if err != nil || !applied {
			t.Fatalf("toma tras BUSY = (%v, %v), se esperaba aplicada", applied, err)
		}
		if calls != 3 {
			t.Fatalf("intentos = %d, se esperaban 3 (dos BUSY y el que llega)", calls)
		}
	})

	t.Run("el que pierde la carrera es applied=false y no un error", func(t *testing.T) {
		applied, err := takeTicketWithBusyRetry(func() (bool, error) { return false, nil })
		if err != nil || applied {
			t.Fatalf("perdedor = (%v, %v), se esperaba (false, nil)", applied, err)
		}
	})

	t.Run("un BUSY permanente agota los intentos acotados y devuelve el error", func(t *testing.T) {
		calls := 0
		_, err := takeTicketWithBusyRetry(func() (bool, error) {
			calls++
			return false, sqliteCodedError{code: 5} // SQLITE_BUSY
		})
		if err == nil {
			t.Fatal("un BUSY permanente devolvió nil: el fallo se escondió")
		}
		if !sqliteBusyError(err) {
			t.Fatalf("el error devuelto = %v, se esperaba el BUSY que agotó los intentos", err)
		}
		if calls != takeTicketBusyAttempts {
			t.Fatalf("intentos = %d, se esperaban %d", calls, takeTicketBusyAttempts)
		}
	})

	t.Run("un error que no es contención no se reintenta", func(t *testing.T) {
		boom := errors.New("SQLITE_BUSY: el texto lo dice pero el código no")
		calls := 0
		applied, err := takeTicketWithBusyRetry(func() (bool, error) {
			calls++
			return false, boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("error = %v, se esperaba el original sin reintentar", err)
		}
		if applied {
			t.Fatal("applied=true sobre un error interno")
		}
		if calls != 1 {
			t.Fatalf("intentos = %d, se esperaba 1: el texto no clasifica", calls)
		}
	})
}

// TestAccountEligibility pins the read the assignment precondition is decided on: the
// role travels verbatim, is_active is mapped strictly (only 1 means enabled) and an id
// no row carries answers "does not exist" instead of an error.
func TestAccountEligibility(t *testing.T) {
	fixture := newTicketFixture(t)
	active, inactive, clientRole := uuid(50), uuid(51), uuid(52)
	seedAccount(t, fixture.handle, account{id: active, email: "ana@negocio.example", role: "staff", active: true, name: "ana"})
	seedAccount(t, fixture.handle, account{id: inactive, email: "bruno@negocio.example", role: "staff", active: false, name: "bruno"})
	seedAccount(t, fixture.handle, account{id: clientRole, email: "cliente@negocio.example", role: "client", active: true, name: "cliente"})

	cases := []struct {
		name string
		id   string
		want dto.AccountEligibility
	}{
		{name: "cuenta interna activa", id: active, want: dto.AccountEligibility{Exists: true, Role: "staff", Enabled: true}},
		{name: "cuenta desactivada", id: inactive, want: dto.AccountEligibility{Exists: true, Role: "staff", Enabled: false}},
		{name: "cuenta con rol cliente", id: clientRole, want: dto.AccountEligibility{Exists: true, Role: "client", Enabled: true}},
		{name: "id inexistente", id: uuid(999), want: dto.AccountEligibility{}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := fixture.repo.AccountEligibility(context.Background(), testCase.id)
			if err != nil {
				t.Fatalf("AccountEligibility() error inesperado: %v", err)
			}
			if got != testCase.want {
				t.Fatalf("AccountEligibility(%s) = %+v, se esperaba %+v", testCase.id, got, testCase.want)
			}
		})
	}

	if _, err := fixture.repo.AccountEligibility(context.Background(), ""); err == nil {
		t.Fatal("AccountEligibility(\"\") debía fallar")
	}
}

// The adapters that serve the two ports the assignment use cases consume. The
// composition root (cmd/server) is where this wiring lands, and it is not part of this
// unit: the assertions keep the pair honest in the meantime, because a signature that
// drifts here would otherwise surface as a build failure in a file nobody was editing.
var (
	_ usecase.TicketAreaMembership    = (*repository.AreasRepo)(nil)
	_ usecase.TicketAssigneeDirectory = (*repository.TicketsRepo)(nil)
)
