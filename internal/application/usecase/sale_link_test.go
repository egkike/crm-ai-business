package usecase_test

import (
	"context"
	"errors"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
)

// This file pins the producer of the 'link enviado' event (RF23: "comparte el link
// directo del ítem y registra el evento 'link enviado' en el ticket de venta"),
// the half that makes the follow-up rule of RF23 selectable at all.
//
// What is asserted is the OBSERVABLE contract: the event the store receives (its
// kind, its actor and its payload), the ticket's activity, and the Spanish prose
// of every refusal. The end-to-end half — that the kind written here is the one
// the scan reads — lives in internal/repository/lead_followup_test.go, because only
// a real database can run the SQL literal.

// saleTicketTypeID is the sale type id THIS suite wires into the use case. It is the
// test's own value on purpose: the id arrives by constructor (the composition root
// passes db.TicketTypeVentaID), so a production hardcode would fail every assertion
// below instead of hiding behind a passing test.
const saleTicketTypeID = "00000000-0000-4000-8000-0000000000f5"

// seedSaleLinkTicket seeds one ticket of the wired sale type, in the initial state of
// the 'venta' template (which has an outgoing transition, so it is open).
func seedSaleLinkTicket(store *fakeTickets, id, clientID string) {
	store.seed(dto.TicketRecord{
		ID:           id,
		ClientID:     clientID,
		TicketType:   domainVentaTypeName,
		TicketTypeID: saleTicketTypeID,
	})
}

// domainVentaTypeName is the name of the 'venta' seed template: the key the engine
// loads the config by.
const domainVentaTypeName = "venta"

// saleLinkUC wires the producer over the doubles.
func saleLinkUC(t *testing.T, store *fakeTickets) *usecase.RecordSaleLink {
	t.Helper()
	uc, err := usecase.NewRecordSaleLink(store, store.workflows, saleTicketTypeID)
	if err != nil {
		t.Fatalf("NewRecordSaleLink() error inesperado: %v", err)
	}
	return uc
}

// TestRecordSaleLinkAppendsTheSaleLinkEvent pins the successful half: one call
// appends exactly one event whose kind is the single spelling of the sale link, whose
// actor is the resolved caller and whose payload is an empty object — the event
// records THAT the link was sent, not the URL. It also pins that the ticket's
// activity moves, because an event is activity in this product and the follow-up
// window is measured from it.
func TestRecordSaleLinkAppendsTheSaleLinkEvent(t *testing.T) {
	store := newFakeTickets()
	seedSaleLinkTicket(store, "ticket-venta", clientA)

	result, err := saleLinkUC(t, store).Execute(
		context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.SaleLinkCommand{TicketID: "ticket-venta"})
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	if len(store.appended) != 1 {
		t.Fatalf("eventos escritos = %d, se esperaba exactamente uno", len(store.appended))
	}
	event := store.appended[0]
	if event.Kind != dto.TicketEventKindSaleLink {
		t.Fatalf("kind = %q, se esperaba %q", event.Kind, dto.TicketEventKindSaleLink)
	}
	if event.Actor != staffID {
		t.Fatalf("actor = %q, se esperaba el llamador resuelto %q", event.Actor, staffID)
	}
	if event.Payload != "{}" {
		t.Fatalf("payload = %q, se esperaba el objeto vacío", event.Payload)
	}
	if event.TicketID != "ticket-venta" {
		t.Fatalf("ticket del evento = %q, se esperaba %q", event.TicketID, "ticket-venta")
	}

	// The activity moved: the same instant the follow-up window is measured from.
	if len(store.touched) != 1 || store.touched[0] != "ticket-venta" {
		t.Fatalf("actividades = %v, se esperaba la marca de actividad del ticket", store.touched)
	}

	// The answer is the ticket with its history, and the link is the last event.
	if result.Ticket.ID != "ticket-venta" {
		t.Fatalf("result.Ticket.ID = %q, se esperaba %q", result.Ticket.ID, "ticket-venta")
	}
	if len(result.Events) == 0 {
		t.Fatal("result.Events está vacío, el llamador tiene que ver el historial auditado")
	}
	if !result.HistoryComplete {
		t.Fatal("result.HistoryComplete = false sobre una relectura que sí se pudo hacer: el historial devuelto es el completo")
	}
	last := result.Events[len(result.Events)-1]
	if last.Kind != dto.TicketEventKindSaleLink || last.Actor != staffID {
		t.Fatalf("último evento = %q/%q, se esperaba %q/%q",
			last.Kind, last.Actor, dto.TicketEventKindSaleLink, staffID)
	}
}

// TestRecordSaleLinkRejections pins every refusal of the producer that is neither a
// role nor a visibility question: a ticket nobody carries, an unnamed ticket, a ticket
// that is NOT of the sale type, and a closed conversation. Nothing is written by any of
// them.
func TestRecordSaleLinkRejections(t *testing.T) {
	newStore := func() *fakeTickets {
		store := newFakeTickets()
		seedSaleLinkTicket(store, "ticket-venta", clientA)
		// A ticket of the caller's own client but of ANOTHER type: the sale link is
		// recorded on the sale ticket, never on a consultation.
		store.seed(dto.TicketRecord{ID: "ticket-consulta", ClientID: clientA})
		// A sale ticket in a terminal state of its template.
		store.seed(dto.TicketRecord{
			ID:           "ticket-cerrado",
			ClientID:     clientA,
			TicketType:   domainVentaTypeName,
			TicketTypeID: saleTicketTypeID,
			State:        "cerrado",
		})
		return store
	}

	staff := ticketCaller(staffID, auth.RoleStaff)

	cases := []struct {
		name    string
		caller  auth.Caller
		command dto.SaleLinkCommand
		code    usecase.ErrorCode
		message string
	}{
		{
			name:    "ticket inexistente",
			caller:  staff,
			command: dto.SaleLinkCommand{TicketID: "00000000-0000-4000-8000-0000000000ff"},
			code:    usecase.CodeTicketNotFound,
			message: "no existe un ticket con ese identificador.",
		},
		{
			name:    "sin identificador",
			caller:  staff,
			command: dto.SaleLinkCommand{},
			code:    usecase.CodeInvalidTicket,
			message: "el identificador del ticket es obligatorio.",
		},
		{
			name:    "ticket que no es de venta",
			caller:  staff,
			command: dto.SaleLinkCommand{TicketID: "ticket-consulta"},
			code:    usecase.CodeInvalidTicket,
			message: "el ticket no es de venta: el envío del link se registra sólo en un ticket de tipo venta.",
		},
		{
			name:    "ticket cerrado",
			caller:  staff,
			command: dto.SaleLinkCommand{TicketID: "ticket-cerrado"},
			code:    usecase.CodeTicketClosed,
			message: "el ticket está cerrado: no se registra actividad en una conversación cerrada. " +
				"Si el cliente vuelve, se abre un ticket nuevo.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore()

			_, err := saleLinkUC(t, store).Execute(context.Background(), tc.caller, tc.command)
			assertSemantic(t, err, tc.code, tc.message)

			assertNothingWritten(t, store)
		})
	}
}

// TestRecordSaleLinkRefusesAClientRole pins the ROLE half on its own: a client is
// refused even on its OWN open sale ticket, because recording that the purchase link
// travelled is the business's step, not the client's. The distinction matters beyond
// semantics — the event restarts the RF23 follow-up window, so a client able to write
// it could keep its seller's 'seguimiento-lead' from ever firing.
func TestRecordSaleLinkRefusesAClientRole(t *testing.T) {
	store := newFakeTickets()
	seedSaleLinkTicket(store, "ticket-venta", clientA)

	// The client OWNS this ticket: the refusal is the role's, not a visibility
	// accident. The same happens with an identity that did not resolve into a role.
	callers := map[string]auth.Caller{
		"cliente y dueño del ticket": ticketCaller(clientA, auth.RoleClient),
		"llamador sin rol resuelto":  {},
	}

	for name, caller := range callers {
		t.Run(name, func(t *testing.T) {
			_, err := saleLinkUC(t, store).Execute(
				context.Background(), caller, dto.SaleLinkCommand{TicketID: "ticket-venta"})
			assertSemantic(t, err, usecase.CodeRoleNotAllowed,
				"tu rol no permite registrar el envío del link de venta: sólo el equipo interno comparte el link del ítem.")

			assertNothingWritten(t, store)
		})
	}
}

// TestRecordSaleLinkRefusesAStaffOutsideTheTicketVisibility pins the VISIBILITY half
// on its own, and separately from the role half: a staff member whose RF8 view does
// not include the ticket is refused, while an owner/admin (the unrestricted view) is
// not. The refusal is the not-found rejection on purpose — the answer must not confirm
// that the id is a real ticket of this business (odd/tasks/internal-panel.md B2).
func TestRecordSaleLinkRefusesAStaffOutsideTheTicketVisibility(t *testing.T) {
	const otherStaffID = "eeeeeeee-eeee-4eee-8eee-00000000000e"

	newStore := func() *fakeTickets {
		store := newFakeTickets()
		// A sale ticket assigned to SOMEBODY ELSE: outside this staff's view.
		store.seed(dto.TicketRecord{
			ID:           "ticket-ajeno",
			ClientID:     clientA,
			TicketType:   domainVentaTypeName,
			TicketTypeID: saleTicketTypeID,
			AssignedTo:   otherStaffID,
		})
		return store
	}

	t.Run("staff fuera de la visibilidad", func(t *testing.T) {
		store := newStore()

		_, err := saleLinkUC(t, store).Execute(
			context.Background(), ticketCaller(staffID, auth.RoleStaff), dto.SaleLinkCommand{TicketID: "ticket-ajeno"})
		assertSemantic(t, err, usecase.CodeTicketNotFound, "no existe un ticket con ese identificador.")

		// The ticket exists: the refusal was the visibility rule, not the lookup.
		if _, found, err := store.GetTicket(context.Background(), "ticket-ajeno"); err != nil || !found {
			t.Fatalf("found = %t, %v; el ticket tiene que existir para que el rechazo sea el de visibilidad", found, err)
		}

		assertNothingWritten(t, store)
	})

	t.Run("owner ve todo el negocio", func(t *testing.T) {
		store := newStore()

		if _, err := saleLinkUC(t, store).Execute(
			context.Background(), ticketCaller(ownerID, auth.RoleOwner), dto.SaleLinkCommand{TicketID: "ticket-ajeno"}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if len(store.appended) != 1 {
			t.Fatalf("eventos escritos = %d, el owner alcanza cualquier ticket del negocio", len(store.appended))
		}
	})
}

// assertNothingWritten pins the observable counter of every rejection: no event and no
// activity stamp.
func assertNothingWritten(t *testing.T, store *fakeTickets) {
	t.Helper()
	if len(store.appended) != 0 {
		t.Fatalf("eventos escritos = %d, ningún rechazo debe escribir", len(store.appended))
	}
	if len(store.touched) != 0 {
		t.Fatalf("actividades = %v, ningún rechazo debe mover el reloj del ticket", store.touched)
	}
}

// failingEventsTickets is the store of ONE production seam: the append succeeds and moving the
// ticket's activity succeeds, but reading the history back afterwards fails. It embeds the fake the
// rest of this file uses so every other method answers exactly as before — only the read that comes
// AFTER the write is blind.
type failingEventsTickets struct {
	*fakeTickets
	err error
}

func (f *failingEventsTickets) ListTicketEvents(context.Context, string) ([]dto.TicketEventRecord, error) {
	return nil, f.err
}

// TestRecordSaleLinkAnswersTheWriteWhenTheHistoryCannotBeRead pins the honest answer of a write that
// HAPPENED (review R3-001): once AddTicketNote applied, the event is in the history and the ticket's
// activity moved, so a failure reading the events back cannot turn the operation into an error. A
// caller that heard "failed" would retry, and every retry appends a SECOND 'link enviado' event — a
// legitimately new activity that restarts the seller's follow-up window of RF23.
//
// What the caller receives is the ticket the guarded write read, with no history: the loss is the
// read-back, and the answer says so by omission instead of claiming a failure that did not happen.
func TestRecordSaleLinkAnswersTheWriteWhenTheHistoryCannotBeRead(t *testing.T) {
	store := newFakeTickets()
	seedSaleLinkTicket(store, "ticket-venta", clientA)
	blind := &failingEventsTickets{fakeTickets: store, err: errors.New("SQLITE_BUSY: cuerpo interno del motor")}

	uc, err := usecase.NewRecordSaleLink(blind, store.workflows, saleTicketTypeID)
	if err != nil {
		t.Fatalf("NewRecordSaleLink() error inesperado: %v", err)
	}

	result, err := uc.Execute(context.Background(), ticketCaller(staffID, auth.RoleStaff),
		dto.SaleLinkCommand{TicketID: "ticket-venta"})
	if err != nil {
		t.Fatalf("Execute() error inesperado sobre un envío que sí se aplicó: %v", err)
	}

	// The durable effect is the one that decides the answer: the event was appended.
	if len(store.appended) != 1 {
		t.Fatalf("eventos escritos = %d, se esperaba el envío que sí se aplicó", len(store.appended))
	}
	if result.Ticket.ID != "ticket-venta" {
		t.Fatalf("result.Ticket.ID = %q, se esperaba el ticket que se escribió", result.Ticket.ID)
	}
	if len(result.Events) != 0 {
		t.Fatalf("result.Events = %d eventos, la relectura falló y el historial no se inventa", len(result.Events))
	}
	// Y el vacío se DECLARA incompleto: `len(Events) == 0` no distingue «el ticket no tiene
	// eventos» de «la relectura se perdió», que es la única razón por la que la respuesta no
	// falla (backlog row R3-inline-1a).
	if result.HistoryComplete {
		t.Fatal("result.HistoryComplete = true sobre una relectura perdida: el historial vacío no se declara completo")
	}
}

// TestRecordSaleLinkAppendsAnEventOnEveryCall pins the intended repetition: the
// history is an audit trail, not a state flag, so a second send appends a second
// event instead of being swallowed. It is also what re-arms the follow-up alert: the
// dedupe key of the rule is the activity instant, so a seller who legitimately sends
// the link again restarts the clock.
func TestRecordSaleLinkAppendsAnEventOnEveryCall(t *testing.T) {
	store := newFakeTickets()
	seedSaleLinkTicket(store, "ticket-venta", clientA)

	uc := saleLinkUC(t, store)
	staff := ticketCaller(staffID, auth.RoleStaff)

	first, err := uc.Execute(context.Background(), staff, dto.SaleLinkCommand{TicketID: "ticket-venta"})
	if err != nil {
		t.Fatalf("primer Execute() error inesperado: %v", err)
	}
	second, err := uc.Execute(context.Background(), staff, dto.SaleLinkCommand{TicketID: "ticket-venta"})
	if err != nil {
		t.Fatalf("segundo Execute() error inesperado: %v", err)
	}

	if len(store.appended) != 2 {
		t.Fatalf("eventos escritos = %d, se esperaban dos envíos auditados", len(store.appended))
	}
	for index, event := range store.appended {
		if event.Kind != dto.TicketEventKindSaleLink {
			t.Fatalf("evento %d kind = %q, se esperaba %q", index, event.Kind, dto.TicketEventKindSaleLink)
		}
	}
	if len(second.Events) != len(first.Events)+1 {
		t.Fatalf("historial = %d eventos tras el segundo envío, se esperaba uno más que %d",
			len(second.Events), len(first.Events))
	}
}

// TestNewRecordSaleLinkRejectsMissingPorts pins the fail-closed construction: without
// a store there is nothing to write into, without the workflow store the open rule
// cannot be read, and without the sale type id the producer would not know which
// tickets it may audit.
func TestNewRecordSaleLinkRejectsMissingPorts(t *testing.T) {
	store := newFakeTickets()

	if _, err := usecase.NewRecordSaleLink(nil, store.workflows, saleTicketTypeID); err == nil {
		t.Fatal("NewRecordSaleLink(sin store) debía fallar")
	}
	if _, err := usecase.NewRecordSaleLink(store, nil, saleTicketTypeID); err == nil {
		t.Fatal("NewRecordSaleLink(sin workflow) debía fallar")
	}
	if _, err := usecase.NewRecordSaleLink(store, store.workflows, "   "); err == nil {
		t.Fatal("NewRecordSaleLink(sin tipo de venta) debía fallar")
	}
}
