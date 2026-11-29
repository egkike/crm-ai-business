package mcp_test

import (
	"encoding/json"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
)

// peerAccountID is a second internal account whose work the fixture staff must
// never see (RF8: the narrowing follows the resolved identity, per caller).
const peerAccountID = "55555555-5555-4555-8555-555555555555"

// poolTicketID seeds the always-visible unassigned row of this test.
const poolTicketID = "66666666-6666-4666-8666-666666666666"

// assign writes the assignment column of one stored ticket (the fixture's
// counterpart of the RF9 "take this ticket" flow, which T6's transition rules
// will drive for real).
func (f *ticketsFixture) assign(t *testing.T, ticketID, accountID string) {
	t.Helper()

	f.store.mu.Lock()
	taken := f.store.tickets[ticketID]
	taken.AssignedTo = accountID
	f.store.tickets[ticketID] = taken
	f.store.mu.Unlock()
}

// seedPoolTicket inserts one unassigned ticket the staff keeps seeing (the
// arealess 'consulta' pool, RF9's takeable work).
func (f *ticketsFixture) seedPoolTicket(t *testing.T) {
	t.Helper()

	f.store.mu.Lock()
	f.store.tickets[poolTicketID] = dto.TicketRecord{
		ID:           poolTicketID,
		TicketTypeID: dto.ConsultaTicketTypeID,
		TicketType:   dto.ConsultaTicketTypeName,
		ClientID:     registeredClientID,
		State:        dto.TicketStateNew,
	}
	f.store.mu.Unlock()
}

// TestStaffQueueHidesPeerAssignments pins RF8 at the transport: the staff's
// list_tickets call carries no argument able to widen it, the narrowing is
// computed by the use case from the resolved caller, a peer's assignment never
// reaches the staff's queue, and the unassigned pool stays there to be taken
// (RF9) — including in the arealess 'consulta' pool the seed template declares.
func TestStaffQueueHidesPeerAssignments(t *testing.T) {
	fixture := newTicketsFixture(t)

	// A registered client opens one ticket; a peer takes it.
	var registration struct {
		ClientID string `json:"client_id"`
		Created  bool   `json:"created"`
	}
	registrationResponse := callTool(t, fixture.handler, demoCaller, registerClientToolName, `{}`)
	var registeredResult callToolResult
	if err := json.Unmarshal(registrationResponse.Result, &registeredResult); err != nil {
		t.Fatalf("register_client result ilegible: %v", err)
	}
	if err := json.Unmarshal(registeredResult.StructuredContent, &registration); err != nil {
		t.Fatalf("register_client structuredContent ilegible: %v", err)
	}
	taken := ticketCallResult(t, callTool(t, fixture.handler, demoCaller, createTicketTool,
		`{"motive":"me quedé sin la factura del servicio"}`))
	fixture.assign(t, taken.ID, peerAccountID)

	// A second ticket stays in the unassigned pool: RF8 must NOT strand it.
	fixture.seedPoolTicket(t)

	listed := ticketListCallResult(t, callTool(t, fixture.handler, staffCaller, listTicketsTool, `{}`))
	foundPool := false
	for _, view := range listed {
		if view.ID == taken.ID {
			t.Fatalf("tickets = %+v, el ticket asignado a otro staff no debe aparecerle al caller", listed)
		}
		if view.ID == poolTicketID {
			foundPool = true
		}
	}
	if !foundPool {
		t.Fatalf("tickets = %+v, el pool sin asignar debe seguir visible para el staff", listed)
	}

	// The owner sees the whole business — the narrowing follows the caller.
	ownerListed := ticketListCallResult(t, callTool(t, fixture.handler, ownerCaller, listTicketsTool, `{}`))
	seen := 0
	for _, view := range ownerListed {
		if view.ID == taken.ID || view.ID == poolTicketID {
			seen++
		}
	}
	if seen != 2 {
		t.Fatalf("tickets del owner = %+v, el owner debe ver el negocio entero", ownerListed)
	}
}
