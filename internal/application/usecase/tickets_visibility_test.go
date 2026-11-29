package usecase_test

import (
	"context"
	"sort"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
)

// peerStaffID is a second staff identity used to prove the narrowing is
// caller-specific, not a shared "internal" bucket (RF8).
const peerStaffID = "dddddddd-dddd-4ddd-8ddd-00000000000d"

// unassignedID / ownAssignedID / peerAssignedID name the queue-shaped fixture
// tickets of this file.
const (
	unassignedID   = "eeeeeeee-eeee-4eee-8eee-000000000001"
	ownAssignedID  = "eeeeeeee-eeee-4eee-8eee-000000000002"
	peerAssignedID = "eeeeeeee-eeee-4eee-8eee-000000000003"
)

func mustListTickets(t *testing.T, store *fakeTickets) *usecase.ListTickets {
	t.Helper()
	uc, err := usecase.NewListTickets(store)
	if err != nil {
		t.Fatalf("NewListTickets() error inesperado: %v", err)
	}
	return uc
}

// mustListMyTickets wires the internal caller path of list_my_tickets.
func mustListMyTickets(t *testing.T, store *fakeTickets) *usecase.ListMyTickets {
	t.Helper()
	uc, err := usecase.NewListMyTickets(store)
	if err != nil {
		t.Fatalf("NewListMyTickets() error inesperado: %v", err)
	}
	return uc
}

// eqIDSet compares two id lists ignoring order.
func eqIDSet(got, want []string) bool {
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

// TestListTicketsComputesRF8Visibility pins that the list use case derives the
// caller's RF8 narrowing itself from the resolved identity — the transport
// never chooses it. Staff travel bound to their account UUID; owner/admin ask
// for the whole business; a staff whose identity did not resolve fails closed
// instead of widening the view.
func TestListTicketsComputesRF8Visibility(t *testing.T) {
	ctx := context.Background()
	store := newFakeTickets()
	uc := mustListTickets(t, store)

	t.Run("el staff viaja identificado", func(t *testing.T) {
		if _, err := uc.Execute(ctx, ticketCaller(staffID, auth.RoleStaff), dto.TicketQuery{}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		got := store.listQueries[len(store.listQueries)-1]
		if got.Visibility.Unrestricted {
			t.Fatalf("visibilidad = unrestricted, el staff debía viajar identificado: %+v", got.Visibility)
		}
		if got.Visibility.ViewerID != staffID {
			t.Fatalf("viewer = %q, se esperaba el caller %q", got.Visibility.ViewerID, staffID)
		}
	})

	t.Run("el owner ve todo el negocio", func(t *testing.T) {
		if _, err := uc.Execute(ctx, ticketCaller(staffID, auth.RoleOwner), dto.TicketQuery{}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		got := store.listQueries[len(store.listQueries)-1]
		if !got.Visibility.Unrestricted {
			t.Fatalf("visibilidad = %+v, el owner debe ver todo el negocio", got.Visibility)
		}
	})

	t.Run("el admin ve todo el negocio", func(t *testing.T) {
		if _, err := uc.Execute(ctx, ticketCaller(staffID, auth.RoleAdmin), dto.TicketQuery{}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		got := store.listQueries[len(store.listQueries)-1]
		if !got.Visibility.Unrestricted {
			t.Fatalf("visibilidad = %+v, el admin debe ver todo el negocio", got.Visibility)
		}
	})

	t.Run("el staff sin identidad no puede listar", func(t *testing.T) {
		before := len(store.listQueries)
		if _, err := uc.Execute(ctx, ticketCaller("", auth.RoleStaff), dto.TicketQuery{}); err == nil {
			t.Fatal("Execute() con staff sin identidad debía fallar (fail-closed)")
		}
		if len(store.listQueries) != before {
			t.Fatalf("consultas = %+v, con identidad rota no debe llegar nada al store", store.listQueries[before:])
		}
	})
}

// TestListTicketsStaffQueueContents pins WHAT the staff queue holds: the
// unassigned pool plus the caller's own assignments — never a peer's assigned
// ticket, and everything when the caller manages the workflow (owner/admin).
func TestListTicketsStaffQueueContents(t *testing.T) {
	ctx := context.Background()
	store := newFakeTickets()
	uc := mustListTickets(t, store)

	// The queue is seeded directly: the fake's CreateTicket is the client flow
	// (no assignment), and assignment columns are exactly what RF8 narrows by.
	// The type travels too: the fake's closed rule reads the configured
	// transitions of the ticket's type.
	store.tickets[unassignedID] = dto.TicketRecord{
		ID: unassignedID, TicketTypeID: dto.ConsultaTicketTypeID, TicketType: dto.ConsultaTicketTypeName,
		ClientID: clientA, State: dto.TicketStateNew,
	}
	store.tickets[ownAssignedID] = dto.TicketRecord{
		ID: ownAssignedID, TicketTypeID: dto.ConsultaTicketTypeID, TicketType: dto.ConsultaTicketTypeName,
		ClientID: clientA, State: dto.TicketStateNew, AssignedTo: staffID,
	}
	store.tickets[peerAssignedID] = dto.TicketRecord{
		ID: peerAssignedID, TicketTypeID: dto.ConsultaTicketTypeID, TicketType: dto.ConsultaTicketTypeName,
		ClientID: clientB, State: dto.TicketStateNew, AssignedTo: peerStaffID,
	}

	t.Run("el staff ve el pool y lo suyo", func(t *testing.T) {
		result, err := uc.Execute(ctx, ticketCaller(staffID, auth.RoleStaff), dto.TicketQuery{})
		if err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		names := make([]string, 0, len(result.Tickets))
		for _, view := range result.Tickets {
			names = append(names, view.Ticket.ID)
		}
		if got, want := names, []string{unassignedID, ownAssignedID}; !eqIDSet(got, want) {
			t.Fatalf("tickets = %v, se esperaba %v (sin el asignado al peer %s)", got, want, peerAssignedID)
		}
	})

	t.Run("el owner ve los tres", func(t *testing.T) {
		result, err := uc.Execute(ctx, ticketCaller(staffID, auth.RoleOwner), dto.TicketQuery{})
		if err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		if len(result.Tickets) != 3 {
			t.Fatalf("tickets = %d, el owner debe ver el negocio entero", len(result.Tickets))
		}
	})
}

// TestListMyTicketsInternalQueueIsRf8Narrowed pins the SAME RF8 rule on the
// client-facing list when the caller is internal: a staff filtering nobody's
// context gets the identity-bound view instead of the whole business.
func TestListMyTicketsInternalQueueIsRf8Narrowed(t *testing.T) {
	ctx := context.Background()
	store := newFakeTickets()
	uc := mustListMyTickets(t, store)

	t.Run("el staff quizo el negocio entero y no lo obtiene", func(t *testing.T) {
		if _, err := uc.Execute(ctx, ticketCaller(staffID, auth.RoleStaff), dto.TicketQuery{}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		got := store.listQueries[len(store.listQueries)-1]
		if got.Visibility.Unrestricted || got.Visibility.ViewerID != staffID {
			t.Fatalf("visibilidad = %+v, el interno staff debía viajar identificado", got.Visibility)
		}
	})

	t.Run("el owner sigue viendo todo", func(t *testing.T) {
		if _, err := uc.Execute(ctx, ticketCaller(staffID, auth.RoleOwner), dto.TicketQuery{}); err != nil {
			t.Fatalf("Execute() error inesperado: %v", err)
		}
		got := store.listQueries[len(store.listQueries)-1]
		if !got.Visibility.Unrestricted {
			t.Fatalf("visibilidad = %+v, el owner debía quedar sin atadura", got.Visibility)
		}
	})
}
