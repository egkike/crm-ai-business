package mcp_test

import (
	"context"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
)

// This file pins the transport half of the producer of RF23's 'link enviado' event
// (odd/tasks/loyalty-alerts.md, T5b): who may call mark_sale_link_sent, what a
// successful call leaves in the history, and how the refusals reach the agent.
//
// The authorisation is asserted on BOTH halves of the double RBAC: the registry's
// Access (announcement plus gate, which is what a client meets first) and — through
// the real use case the fixture wires — the use case's own re-assertion.

// markSaleLinkSentTool is the wire name, spelled here so the test pins it
// independently of the constant the package uses.
const markSaleLinkSentTool = "mark_sale_link_sent"

// createSaleTicket opens a 'venta' ticket through the real creation use case and
// returns it as the wire reads it.
func createSaleTicket(t *testing.T, fixture *ticketsFixture) ticketWire {
	t.Helper()
	return ticketCallResult(t, callTool(t, fixture.handler, emailCaller, createTicketTool,
		`{"motive":"quiere comprar el kit","ticket_type":"venta"}`))
}

// countEvents reports how many history rows a ticket has, read through the store the
// use cases write to — the observable counter a refusal must leave untouched.
func countEvents(t *testing.T, fixture *ticketsFixture, ticketID string) int {
	t.Helper()
	events, err := fixture.store.ListTicketEvents(context.Background(), ticketID)
	if err != nil {
		t.Fatalf("ListTicketEvents() error inesperado: %v", err)
	}
	return len(events)
}

// TestMarkSaleLinkSentIsAnnouncedToTheInternalRoles pins RF2's half: the three
// internal roles see the producer, and a client never does — its tools/list is the
// client channel's, exactly as before this tool existed.
func TestMarkSaleLinkSentIsAnnouncedToTheInternalRoles(t *testing.T) {
	fixture := newTicketsFixture(t)

	for _, caller := range []struct {
		name     string
		callerID string
	}{
		{name: "staff", callerID: staffCaller},
		{name: "owner", callerID: ownerCaller},
	} {
		t.Run(caller.name, func(t *testing.T) {
			if names := listTools(t, fixture.handler, caller.callerID); !contains(names, markSaleLinkSentTool) {
				t.Fatalf("tools/list = %v, falta %q", names, markSaleLinkSentTool)
			}
		})
	}

	// The client channel: neither announced nor callable.
	if names := listTools(t, fixture.handler, emailCaller); contains(names, markSaleLinkSentTool) {
		t.Fatalf("tools/list del cliente = %v, no debe anunciar %q", names, markSaleLinkSentTool)
	}

	sale := createSaleTicket(t, fixture)
	response := callTool(t, fixture.handler, emailCaller, markSaleLinkSentTool, `{"ticket_id":"`+sale.ID+`"}`)
	if response.Error == nil {
		t.Fatalf("se esperaba el rechazo de rol, result: %s", response.Result)
	}
	if response.Error.Code != -32000 {
		t.Fatalf("code = %d, se esperaba -32000 (rechazo de autorización)", response.Error.Code)
	}
	if got := response.dataCode(t); got != "role_not_allowed" {
		t.Fatalf("data.code = %q, se esperaba role_not_allowed", got)
	}
	if response.Error.Message != "tu rol no permite usar esta herramienta." {
		t.Fatalf("message = %q, se esperaba el rechazo de rol del transporte", response.Error.Message)
	}
	// The gate refused BEFORE the handler: the client's own sale ticket gained no
	// event.
	if got := countEvents(t, fixture, sale.ID); got != 1 {
		t.Fatalf("eventos = %d, el rechazo de rol no debe escribir", got)
	}
}

// TestMarkSaleLinkSentRecordsTheEvent pins the successful call: the audit row the wire
// answers with carries the sale-link kind, the resolved caller as actor and an empty
// payload — the three facts the follow-up rule reads.
func TestMarkSaleLinkSentRecordsTheEvent(t *testing.T) {
	fixture := newTicketsFixture(t)
	sale := createSaleTicket(t, fixture)

	result := ticketCallResult(t, callTool(t, fixture.handler, staffCaller, markSaleLinkSentTool,
		`{"ticket_id":"`+sale.ID+`"}`))

	if result.ID != sale.ID {
		t.Fatalf("ticket = %q, se esperaba %q", result.ID, sale.ID)
	}
	if len(result.Events) != len(sale.Events)+1 {
		t.Fatalf("eventos = %d, se esperaba uno más que los %d de la creación", len(result.Events), len(sale.Events))
	}
	last := result.Events[len(result.Events)-1]
	if last.Kind != dto.TicketEventKindSaleLink {
		t.Fatalf("kind = %q, se esperaba %q", last.Kind, dto.TicketEventKindSaleLink)
	}
	if last.Actor != staffAccountID {
		t.Fatalf("actor = %q, se esperaba el llamador resuelto %q", last.Actor, staffAccountID)
	}
	if string(last.Payload) != "{}" {
		t.Fatalf("payload = %s, se esperaba el objeto vacío", last.Payload)
	}

	// A second send is a second audited event, never a silent no-op: the follow-up
	// rule re-arms on the new activity instant.
	ticketCallResult(t, callTool(t, fixture.handler, staffCaller, markSaleLinkSentTool,
		`{"ticket_id":"`+sale.ID+`"}`))
	if got := countEvents(t, fixture, sale.ID); got != len(sale.Events)+2 {
		t.Fatalf("eventos = %d, se esperaban dos envíos auditados sobre los %d de la creación",
			got, len(sale.Events))
	}
}

// TestMarkSaleLinkSentRefusals pins how the business rejections reach the agent: the
// semantic class with its data.code and the exact Spanish sentence, and never the
// internal wrap the use case builds around them (a wrapped cause on the wire would leak
// a layer, a table or a path into the LLM context).
func TestMarkSaleLinkSentRefusals(t *testing.T) {
	fixture := newTicketsFixture(t)
	sale := createSaleTicket(t, fixture)
	// A ticket of the default type ('consulta'): not a sale, so the link cannot be
	// recorded on it.
	consulta := ticketCallResult(t, callTool(t, fixture.handler, emailCaller, createTicketTool, `{"motive":"consulta"}`))

	t.Run("ticket inexistente", func(t *testing.T) {
		response := callTool(t, fixture.handler, staffCaller, markSaleLinkSentTool,
			`{"ticket_id":"00000000-0000-4000-8000-0000000000ff"}`)
		assertSemanticWire(t, response, usecase.CodeTicketNotFound, "no existe un ticket con ese identificador.")
	})

	t.Run("ticket que no es de venta", func(t *testing.T) {
		response := callTool(t, fixture.handler, staffCaller, markSaleLinkSentTool,
			`{"ticket_id":"`+consulta.ID+`"}`)
		assertSemanticWire(t, response, usecase.CodeInvalidTicket,
			"el ticket no es de venta: el envío del link se registra sólo en un ticket de tipo venta.")

		if got := countEvents(t, fixture, consulta.ID); got != len(consulta.Events) {
			t.Fatalf("eventos = %d, el rechazo no debe escribir", got)
		}
	})

	t.Run("argumentos que no son objeto", func(t *testing.T) {
		response := callTool(t, fixture.handler, staffCaller, markSaleLinkSentTool, `"`+sale.ID+`"`)
		assertInvalidArguments(t, response)
	})

	t.Run("argumento adicional", func(t *testing.T) {
		response := callTool(t, fixture.handler, staffCaller, markSaleLinkSentTool,
			`{"ticket_id":"`+sale.ID+`","actor":"otro"}`)
		assertInvalidArguments(t, response)
	})

	// None of the refusals above appended anything to the sale ticket either.
	if got := countEvents(t, fixture, sale.ID); got != len(sale.Events) {
		t.Fatalf("eventos = %d, ningún rechazo debe escribir en el ticket de venta", got)
	}
}
