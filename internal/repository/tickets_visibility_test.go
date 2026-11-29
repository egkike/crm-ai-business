package repository_test

import (
	"context"
	"sort"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
)

// setAssignee writes the assignment columns of one stored ticket. The list
// fixture cannot reach them through CreateTicket (taking a ticket is the F2 RF9
// flow, not the opening write), so the fixture mirrors the engine's write
// directly on the handle.
func (f *ticketFixture) setAssignee(t *testing.T, ticketID, accountID string) {
	t.Helper()

	const assignment = `UPDATE tickets SET assigned_to = ? WHERE id = ?`
	if _, err := f.handle.Exec(assignment, accountID, ticketID); err != nil {
		t.Fatalf("fixture: asignar el ticket %s a %s: %v", ticketID, accountID, err)
	}
}

// setState rewrites the workflow state of one stored ticket (the fixture's
// counterpart of the engine's transition).
func (f *ticketFixture) setState(t *testing.T, ticketID string, state dto.TicketState) {
	t.Helper()

	const transition = `UPDATE tickets SET state = ? WHERE id = ?`
	if _, err := f.handle.Exec(transition, state, ticketID); err != nil {
		t.Fatalf("fixture: transicionar el ticket %s a %s: %v", ticketID, state, err)
	}
}

// equalIDSets compares two ticket-id lists ignoring order and duplicates, so
// the assertions name WHAT is visible, not in which order the engine returned.
func equalIDSets(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	sort.Strings(got)
	sort.Strings(want)
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// TestListTicketsVisibility pins RF8's narrowing at the persistence boundary
// ("staff ve sus asignados + los no asignados de sus áreas; admin/owner ven
// todo"). The store offers exactly two views: unrestricted (every internal
// manager account) and identity-bound (one staff account).
//
// The "unassigned pool" a staff sees is deliberately arealess-inclusive: the
// seeded 'consulta' template declares NO default area (PRD §3.7), so a strict
// "their areas only" reading would strand arealess new tickets where no staff
// could ever take them (RF9). See the use case's visibilityFor for the mirror
// of this rule at the RBAC boundary.
func TestListTicketsVisibility(t *testing.T) {
	fixture := newTicketFixture(t)
	ctx := context.Background()

	viewer := uuid(200)
	peer := uuid(201)
	seedAccount(t, fixture.handle, account{id: viewer, email: "vista@example.com", role: "staff", active: true, name: "Vista"})
	seedAccount(t, fixture.handle, account{id: peer, email: "par@example.com", role: "staff", active: true, name: "Par"})

	unassigned := uuid(720)
	ownAssigned := uuid(721)
	peerAssigned := uuid(722)
	fixture.createTicket(t, openTicket{id: unassigned, clientID: fixture.client})
	fixture.createTicket(t, openTicket{id: ownAssigned, clientID: fixture.other})
	fixture.createTicket(t, openTicket{id: peerAssigned, clientID: fixture.client})
	fixture.setAssignee(t, ownAssigned, viewer)
	fixture.setAssignee(t, peerAssigned, peer)

	t.Run("sin atadura (owner/admin) se ve todo el negocio", func(t *testing.T) {
		query := dto.TicketQuery{Limit: 10, Visibility: dto.TicketVisibility{Unrestricted: true}}
		tickets, err := fixture.repo.ListTickets(ctx, query)
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if got, want := ticketIDs(tickets), []string{unassigned, ownAssigned, peerAssigned}; !equalIDSets(got, want) {
			t.Fatalf("tickets = %v, se esperaba el negocio entero %v", got, want)
		}
	})

	t.Run("el staff ve el pool sin asignar y sus asignados", func(t *testing.T) {
		query := dto.TicketQuery{Limit: 10, Visibility: dto.TicketVisibility{ViewerID: viewer}}
		tickets, err := fixture.repo.ListTickets(ctx, query)
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if got, want := ticketIDs(tickets), []string{unassigned, ownAssigned}; !equalIDSets(got, want) {
			t.Fatalf("tickets = %v, se esperaban %v", got, want)
		}
		if hasTicketID(tickets, peerAssigned) {
			t.Fatalf("tickets = %v, el asignado a otro staff no debe aparecer", ticketIDs(tickets))
		}
	})

	t.Run("otro staff solo ve su propia vista", func(t *testing.T) {
		query := dto.TicketQuery{Limit: 10, Visibility: dto.TicketVisibility{ViewerID: peer}}
		tickets, err := fixture.repo.ListTickets(ctx, query)
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if got, want := ticketIDs(tickets), []string{unassigned, peerAssigned}; !equalIDSets(got, want) {
			t.Fatalf("tickets = %v, se esperaban %v", got, want)
		}
	})

	t.Run("el filtro de cliente respeta la vista del staff", func(t *testing.T) {
		// ownAssigned belongs to fixture.other, so the client filter cuts the
		// visible set deterministically — this also pins that the visibility
		// clause reaches the by-client statement, not only the business view.
		query := dto.TicketQuery{
			ClientID:   fixture.other,
			Limit:      10,
			Visibility: dto.TicketVisibility{ViewerID: viewer},
		}
		tickets, err := fixture.repo.ListTickets(ctx, query)
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if got, want := ticketIDs(tickets), []string{ownAssigned}; !equalIDSets(got, want) {
			t.Fatalf("tickets = %v, se esperaba solo el asignado propio de esa vista %v", got, want)
		}
	})

	t.Run("un cerrado propio se sigue viendo, el ajeno no", func(t *testing.T) {
		fixture.setState(t, ownAssigned, stateResolved)
		query := dto.TicketQuery{
			IncludeClosed: true,
			Limit:         10,
			Visibility:    dto.TicketVisibility{ViewerID: viewer},
		}
		tickets, err := fixture.repo.ListTickets(ctx, query)
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if got, want := ticketIDs(tickets), []string{unassigned, ownAssigned}; !equalIDSets(got, want) {
			t.Fatalf("tickets = %v, se esperaban %v", got, want)
		}
	})

	t.Run("una identidad vacía no abre el negocio", func(t *testing.T) {
		// Fail-closed corner at the store's own contract: a bound view with no
		// identity still sees the pool it is entitled to, never assigned work
		// of anyone else.
		query := dto.TicketQuery{Limit: 10}
		tickets, err := fixture.repo.ListTickets(ctx, query)
		if err != nil {
			t.Fatalf("ListTickets() error inesperado: %v", err)
		}
		if got, want := ticketIDs(tickets), []string{unassigned}; !equalIDSets(got, want) {
			t.Fatalf("tickets = %v, se esperaba solo el pool %v", got, want)
		}
	})
}
