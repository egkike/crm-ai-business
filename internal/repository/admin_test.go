package repository_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file pins the persistence half of the F2 T4 administration (S2/S3): the
// create-or-replace of a whole workflow in one transaction, the type discovery read,
// the areas' delete with the schema's cascades and pointer clears, the usage the
// double gate reports, the case-insensitive area lookup that fails closed on an
// ambiguous name, and the per-state ticket count rider R4-001 reads.

// TestWorkflowConfigUpsertAndList pins the create-or-replace save and the type
// discovery read: a type nobody configured is created with its whole workflow, the
// next save replaces it without creating a second row, and the list answers every
// type in name order with its config assembled.
func TestWorkflowConfigUpsertAndList(t *testing.T) {
	handle := openDB(t)
	repo := newWorkflowConfigOf(t, handle)
	ctx := context.Background()

	deadline := 24
	config := domain.WorkflowConfig{
		TypeName:      "postventa",
		DefaultAreaID: db.AreaVentasID,
		InitialState:  "abierto",
		States: []domain.StateConfig{
			{Name: "abierto", DeadlineHours: &deadline, OnEnterAlert: true},
			{Name: "cerrado"},
		},
		Transitions: []domain.TransitionConfig{
			{From: "abierto", To: "cerrado", MinRole: domain.TransitionRoleStaff, RoundRobin: true},
		},
	}

	created, err := repo.UpsertConfig(ctx, config)
	if err != nil {
		t.Fatalf("UpsertConfig() error inesperado: %v", err)
	}
	if !created {
		t.Fatal("UpsertConfig() created=false al crear un tipo nuevo")
	}

	stored := mustLoadConfig(t, repo, "postventa")
	if !reflect.DeepEqual(stored, config) {
		t.Fatalf("config leída = %+v\nse esperaba %+v", stored, config)
	}

	// The second save replaces: no second row, and the lost state is gone.
	config.States = []domain.StateConfig{{Name: "abierto"}}
	config.Transitions = nil
	created, err = repo.UpsertConfig(ctx, config)
	if err != nil {
		t.Fatalf("UpsertConfig() de reemplazo error inesperado: %v", err)
	}
	if created {
		t.Fatal("UpsertConfig() created=true al reemplazar un tipo existente")
	}
	if got := queryScalar(t, handle, `SELECT COUNT(*) FROM ticket_types WHERE name = ?`, "postventa"); got != "1" {
		t.Fatalf("tipos con ese nombre = %s, se esperaba uno solo", got)
	}
	if got := mustLoadConfig(t, repo, "postventa"); len(got.States) != 1 || len(got.Transitions) != 0 {
		t.Fatalf("config reemplazada = %+v, se esperaba el workflow nuevo", got)
	}

	configs, err := repo.ListConfigs(ctx)
	if err != nil {
		t.Fatalf("ListConfigs() error inesperado: %v", err)
	}
	names := make([]string, 0, len(configs))
	for _, listed := range configs {
		names = append(names, listed.TypeName)
	}
	if want := []string{"consulta", "postventa", "venta"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("tipos = %v, se esperaba %v en orden", names, want)
	}
	for _, listed := range configs {
		if listed.TypeName == db.TicketTypeVentaName && listed.DefaultAreaID != db.AreaVentasID {
			t.Fatalf("la config de 'venta' perdió su área por defecto: %+v", listed)
		}
	}
}

// TestAreaUsageAndDelete pins the delete's schema contract and the facts the double
// gate reports: the membership dies with the area, the tickets keep existing without
// an area and the types lose their default area — no ticket, workflow or account is
// deleted because an area disappeared.
func TestAreaUsageAndDelete(t *testing.T) {
	handle := openDB(t)
	areas := newAreasOf(t, handle)
	tickets := newTicketsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedAccount(t, handle, account{id: uuid(60), email: "ana@example.com", role: "staff", active: true, name: "Ana"})
	if err := areas.AssignStaff(ctx, db.AreaVentasID, uuid(60)); err != nil {
		t.Fatalf("AssignStaff() error inesperado: %v", err)
	}

	ticketID := uuid(750)
	if err := tickets.CreateTicket(ctx, dto.NewTicket{
		At:         fixtureInstant,
		ID:         ticketID,
		TicketType: db.TicketTypeVentaName,
		ClientID:   uuid(1),
		State:      "nuevo",
		AreaID:     db.AreaVentasID,
		OpeningEvent: dto.NewTicketEvent{
			Actor: uuid(1), Kind: dto.TicketEventKindCreated,
		},
	}); err != nil {
		t.Fatalf("CreateTicket() error inesperado: %v", err)
	}

	usage, err := areas.AreaUsage(ctx, db.AreaVentasID)
	if err != nil {
		t.Fatalf("AreaUsage() error inesperado: %v", err)
	}
	if usage.TicketCount != 1 || usage.MemberCount != 1 {
		t.Fatalf("uso = %+v, se esperaba un ticket y un miembro", usage)
	}
	if !reflect.DeepEqual(usage.DefaultForTypes, []string{db.TicketTypeVentaName}) {
		t.Fatalf("tipos con esa área por defecto = %v", usage.DefaultForTypes)
	}

	members, err := areas.ListAreaMembers(ctx, db.AreaVentasID)
	if err != nil || len(members) != 1 || members[0].AccountID != uuid(60) || members[0].DisplayName != "Ana" {
		t.Fatalf("miembros = %+v, %v", members, err)
	}

	deleted, err := areas.DeleteArea(ctx, db.AreaVentasID)
	if err != nil {
		t.Fatalf("DeleteArea() error inesperado: %v", err)
	}
	if !deleted {
		t.Fatal("DeleteArea() found=false para un área existente")
	}

	if got := queryScalar(t, handle, `SELECT COUNT(*) FROM areas WHERE id = ?`, db.AreaVentasID); got != "0" {
		t.Fatalf("el área sigue existiendo (count=%s)", got)
	}
	if got := queryScalar(t, handle, `SELECT COUNT(*) FROM areas_accounts WHERE area_id = ?`, db.AreaVentasID); got != "0" {
		t.Fatalf("las membresías sobrevivieron (count=%s)", got)
	}
	if got := queryScalar(t, handle, `SELECT COUNT(*) FROM tickets WHERE id = ?`, ticketID); got != "1" {
		t.Fatal("el ticket se eliminó con el área")
	}
	if got := queryScalar(t, handle, `SELECT COALESCE(area_id, '') FROM tickets WHERE id = ?`, ticketID); got != "" {
		t.Fatalf("area_id del ticket = %q, se esperaba NULL (sin área)", got)
	}
	if got := queryScalar(t, handle, `SELECT COALESCE(default_area_id, '') FROM ticket_types WHERE name = ?`, db.TicketTypeVentaName); got != "" {
		t.Fatalf("default_area_id de 'venta' = %q, se esperaba NULL", got)
	}
	if got := queryScalar(t, handle, `SELECT COUNT(*) FROM ticket_types WHERE name = ?`, db.TicketTypeVentaName); got != "1" {
		t.Fatal("el tipo de ticket se eliminó con el área")
	}

	// Deleting again is a no-op that reports it.
	deleted, err = areas.DeleteArea(ctx, db.AreaVentasID)
	if err != nil {
		t.Fatalf("DeleteArea() repetido error inesperado: %v", err)
	}
	if deleted {
		t.Fatal("DeleteArea() found=true para un área ya eliminada")
	}
}

// TestAreaLookupAndMembershipRemoval pins the lookup the conversation uses and the
// unassignment: the exact name wins, the folded match answers a lowercase spelling,
// an ambiguous folded match fails closed instead of guessing, and removing a
// membership reports whether it existed.
func TestAreaLookupAndMembershipRemoval(t *testing.T) {
	handle := openDB(t)
	areas := newAreasOf(t, handle)
	ctx := context.Background()

	t.Run("nombre exacto y plegado", func(t *testing.T) {
		area, found, err := areas.AreaByName(ctx, db.AreaVentasName)
		if err != nil || !found {
			t.Fatalf("AreaByName(%q) = %t, %v", db.AreaVentasName, found, err)
		}
		if area.ID != db.AreaVentasID {
			t.Fatalf("id = %q, se esperaba el área sembrada", area.ID)
		}

		folded, found, err := areas.AreaByName(ctx, "ventas")
		if err != nil || !found {
			t.Fatalf("AreaByName('ventas') = %t, %v", found, err)
		}
		if folded.ID != db.AreaVentasID {
			t.Fatalf("id = %q, se esperaba el área 'Ventas' plegada", folded.ID)
		}

		if _, found, err := areas.AreaByName(ctx, "Soporte"); err != nil || found {
			t.Fatalf("AreaByName('Soporte') = %t, %v, se esperaba no encontrada", found, err)
		}
	})

	t.Run("nombre ambiguo falla cerrado", func(t *testing.T) {
		if err := areas.CreateArea(ctx, domain.Area{ID: uuid(500), Name: "soporte"}); err != nil {
			t.Fatalf("CreateArea() error inesperado: %v", err)
		}
		if err := areas.CreateArea(ctx, domain.Area{ID: uuid(501), Name: "Soporte"}); err != nil {
			t.Fatalf("CreateArea() error inesperado: %v", err)
		}

		_, found, err := areas.AreaByName(ctx, "SOPORTE")
		if !errors.Is(err, domain.ErrAreaNameAmbiguous) {
			t.Fatalf("err = %v, se esperaba domain.ErrAreaNameAmbiguous", err)
		}
		if found {
			t.Fatal("found = true con un nombre ambiguo: nunca se adivina el área")
		}

		// The exact name still resolves, which is what the message asks for.
		exact, found, err := areas.AreaByName(ctx, "Soporte")
		if err != nil || !found || exact.ID != uuid(501) {
			t.Fatalf("AreaByName('Soporte') = %+v, %t, %v", exact, found, err)
		}
	})

	t.Run("quitar una membresía", func(t *testing.T) {
		seedAccount(t, handle, account{id: uuid(601), email: "beto@example.com", role: "staff", active: true, name: "Beto"})
		if err := areas.AssignStaff(ctx, db.AreaVentasID, uuid(601)); err != nil {
			t.Fatalf("AssignStaff() error inesperado: %v", err)
		}

		removed, err := areas.UnassignStaff(ctx, db.AreaVentasID, uuid(601))
		if err != nil || !removed {
			t.Fatalf("UnassignStaff() = %t, %v", removed, err)
		}
		removed, err = areas.UnassignStaff(ctx, db.AreaVentasID, uuid(601))
		if err != nil {
			t.Fatalf("UnassignStaff() repetido error inesperado: %v", err)
		}
		if removed {
			t.Fatal("UnassignStaff() found=true para una membresía que ya no existía")
		}
	})
}

// TestTicketCountsByState pins the read behind rider R4-001: the tickets of a type
// counted per state, and an empty answer for a type nobody configured.
func TestTicketCountsByState(t *testing.T) {
	handle := openDB(t)
	tickets := newTicketsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})

	for index, state := range []string{"nuevo", "nuevo", "contactado"} {
		if err := tickets.CreateTicket(ctx, dto.NewTicket{
			At:         fixtureInstant,
			ID:         uuid(760 + index),
			TicketType: db.TicketTypeVentaName,
			ClientID:   uuid(1),
			State:      dto.TicketState(state),
			OpeningEvent: dto.NewTicketEvent{
				Actor: uuid(1), Kind: dto.TicketEventKindCreated,
			},
		}); err != nil {
			t.Fatalf("CreateTicket() error inesperado: %v", err)
		}
	}

	counts, err := tickets.TicketCountsByState(ctx, db.TicketTypeVentaName)
	if err != nil {
		t.Fatalf("TicketCountsByState() error inesperado: %v", err)
	}
	if want := map[string]int{"nuevo": 2, "contactado": 1}; !reflect.DeepEqual(counts, want) {
		t.Fatalf("conteos = %v, se esperaba %v", counts, want)
	}

	counts, err = tickets.TicketCountsByState(ctx, "inventado")
	if err != nil {
		t.Fatalf("TicketCountsByState() de un tipo inexistente error inesperado: %v", err)
	}
	if len(counts) != 0 {
		t.Fatalf("conteos de un tipo inexistente = %v, se esperaba vacío", counts)
	}
}

// TestAccountExistsByID pins the existence probe of the area assignment.
func TestAccountExistsByID(t *testing.T) {
	handle := openDB(t)
	lookup := newLookupOf(t, handle)
	ctx := context.Background()

	seedAccount(t, handle, account{id: uuid(70), email: "ana@example.com", role: "staff", active: true, name: "Ana"})

	exists, err := lookup.AccountExistsByID(ctx, uuid(70))
	if err != nil || !exists {
		t.Fatalf("AccountExistsByID() = %t, %v", exists, err)
	}
	exists, err = lookup.AccountExistsByID(ctx, uuid(999))
	if err != nil {
		t.Fatalf("AccountExistsByID() de una cuenta inexistente = %v", err)
	}
	if exists {
		t.Fatal("AccountExistsByID() = true para una cuenta inexistente")
	}
	if _, err := lookup.AccountExistsByID(ctx, ""); err == nil {
		t.Fatal("AccountExistsByID(\"\") debía fallar")
	}
}
