package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of RF7's areas: "el Owner crea/renombra/elimina
// áreas y les asigna staff". It is one use case with one method per operation
// because the six operations share two ports and one permission rule — the boundary
// is the AREA ADMINISTRATION, not six unrelated flows.
//
// # The double gate (RF6: "con confirmaciones de doble gate para operaciones
// destructivas")
//
// The gate lives HERE, not in the transport, for the two reasons AGENTS.md gives for
// every authorization rule: the transport already filtered the tool by role (that is
// the first barrier), and a use case reached from another adapter — the panel of F4
// — must enforce the same rule without inheriting the transport's decisions. The
// pattern is one shape for every destructive operation the product will add:
//
//  1. The tool takes an optional `confirm` boolean.
//  2. Without it (absent or false) the use case writes NOTHING and answers a
//     semantic rejection with code `confirmation_required`. Its Spanish message
//     states exactly what the operation would affect — counted, named, in the
//     Owner's vocabulary — and instructs to resend with the confirmation.
//  3. With it the operation executes.
//
// The first gate is not a warning the agent may skip: it is the only answer that
// names the consequences, so a correct agent quotes it to the Owner and a wrong one
// cannot make the deletion happen without passing through it.
//
// Deleting an area is today the only destructive operation of this surface. The
// configuration save is NOT gated: dropping a state that holds tickets is REFUSED
// outright (rider R4-001, a rule that no confirmation can waive), and the remaining
// edits are declarations that hide nothing — the Owner sends the whole config, so
// what the save does is what the save said.

// requireAreaOwner re-asserts RF7's authority: the Owner creates, renames, deletes
// and staffs the areas. An admin runs the queue; it does not reshape the business.
func requireAreaOwner(caller auth.Caller) error {
	if caller.Role == auth.RoleOwner {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed, "solo el Owner puede administrar las áreas del negocio.")
}

// requireAreaReader re-asserts the read permission of the areas: every internal
// role needs them (RF8's visibility rule is per area), a client never does.
func requireAreaReader(caller auth.Caller) error {
	if caller.Role.IsInternal() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed, "tu rol no permite consultar las áreas del negocio.")
}

// AreaAdmin is the RF7 administration use case: the areas and their staff.
type AreaAdmin struct {
	areas    domain.AreaStore
	accounts domain.AccountDirectory
}

// NewAreaAdmin wires the use case. Both ports are fail-closed: without the store
// there is nothing to administer, and without the account directory an assignment
// could not tell a real account from a typo before the foreign key does.
func NewAreaAdmin(areas domain.AreaStore, accounts domain.AccountDirectory) (*AreaAdmin, error) {
	if areas == nil {
		return nil, errors.New("áreas: se requiere un AreaStore para administrarlas")
	}
	if accounts == nil {
		return nil, errors.New("áreas: se requiere un AccountDirectory para asignar staff")
	}
	return &AreaAdmin{areas: areas, accounts: accounts}, nil
}

// CreateArea creates the area named name, or returns the existing one.
//
// IDEMPOTENT BY NAME (rider R4-002 of review facf75c0a9cacc06): the model may call
// the tool twice — a retried request, a repeated instruction, an agent that lost the
// answer — and the Owner's intent ("exist an area called Ventas") is a state, not an
// event. The name is the identity the schema already enforces (UNIQUE), so creating
// an existing name answers the existing row instead of failing or duplicating it.
//
// The choice is name-identity instead of a deterministic id derived from the name:
// a derived id would embed the name the area had when it was created, so a rename
// would leave an identity that disagrees with every other row of the product, which
// uses random UUIDs. The pre-check makes the retry cheap; the second check after a
// failed insert closes the race between two concurrent calls.
func (uc *AreaAdmin) Create(ctx context.Context, caller auth.Caller, name string) (dto.AreaRecord, error) {
	if err := requireAreaOwner(caller); err != nil {
		return dto.AreaRecord{}, err
	}

	validated, err := validateAreaName(name)
	if err != nil {
		return dto.AreaRecord{}, err
	}

	if existing, found, err := uc.areas.AreaByName(ctx, validated); err != nil {
		return dto.AreaRecord{}, uc.areaLookupError(err, validated)
	} else if found {
		return uc.record(ctx, existing)
	}

	id, err := newUUID()
	if err != nil {
		return dto.AreaRecord{}, fmt.Errorf("áreas: crear el área: %w", err)
	}
	if err := uc.areas.CreateArea(ctx, domain.Area{ID: id, Name: validated}); err != nil {
		// The name may have been taken between the read and the insert. The
		// answer is the row that exists, not the driver's UNIQUE violation: that
		// is the retry-safe half of R4-002.
		if existing, found, lookupErr := uc.areas.AreaByName(ctx, validated); lookupErr == nil && found {
			return uc.record(ctx, existing)
		}
		return dto.AreaRecord{}, fmt.Errorf("áreas: crear el área %q: %w", validated, err)
	}

	created, found, err := uc.areas.AreaByName(ctx, validated)
	if err != nil {
		return dto.AreaRecord{}, uc.areaLookupError(err, validated)
	}
	if !found {
		return dto.AreaRecord{}, fmt.Errorf("áreas: el área %q no se encontró después de crearla", validated)
	}
	return uc.record(ctx, created)
}

// RenameArea renames an existing area.
func (uc *AreaAdmin) Rename(ctx context.Context, caller auth.Caller, name, newName string) (dto.AreaRecord, error) {
	if err := requireAreaOwner(caller); err != nil {
		return dto.AreaRecord{}, err
	}

	area, err := uc.areaByName(ctx, name)
	if err != nil {
		return dto.AreaRecord{}, err
	}
	validated, err := validateAreaName(newName)
	if err != nil {
		return dto.AreaRecord{}, err
	}

	found, err := uc.areas.RenameArea(ctx, area.ID, validated)
	if err != nil {
		return dto.AreaRecord{}, fmt.Errorf("áreas: renombrar el área %q: %w", area.Name, err)
	}
	if !found {
		return dto.AreaRecord{}, areaNotFoundError(area.Name)
	}

	renamed, err := uc.areaByName(ctx, validated)
	if err != nil {
		return dto.AreaRecord{}, err
	}
	return uc.record(ctx, renamed)
}

// Delete deletes an area behind the double gate.
//
// Without confirmation it writes nothing and answers the semantic
// `confirmation_required` rejection, whose message is built from what the area
// would take with it (RF7's delete is the destructive operation, and the schema's
// cascades are what make its effect worth confirming): the tickets that stay
// without an area, the staff that lose the membership and the ticket types that
// lose their default area. With confirmation the delete executes and the same
// facts come back as the result.
//
// The usage is a snapshot read before the delete: it is what the Owner confirmed,
// and it may be a few tickets stale if the queue moved between the two calls. That
// is the right direction — the delete itself is one statement (the schema's cascades
// are atomic), and a number that lagged a second is a better answer than a
// confirmation gate that reads the database twice and still races.
func (uc *AreaAdmin) Delete(ctx context.Context, caller auth.Caller, name string, confirm bool) (dto.AreaDeletion, error) {
	if err := requireAreaOwner(caller); err != nil {
		return dto.AreaDeletion{}, err
	}

	area, err := uc.areaByName(ctx, name)
	if err != nil {
		return dto.AreaDeletion{}, err
	}

	usage, err := uc.areas.AreaUsage(ctx, area.ID)
	if err != nil {
		return dto.AreaDeletion{}, fmt.Errorf("áreas: medir el uso del área %q: %w", area.Name, err)
	}
	if !confirm {
		return dto.AreaDeletion{}, newSemanticError(CodeConfirmationRequired,
			deletionConfirmationMessage(area.Name, usage))
	}

	found, err := uc.areas.DeleteArea(ctx, area.ID)
	if err != nil {
		return dto.AreaDeletion{}, fmt.Errorf("áreas: eliminar el área %q: %w", area.Name, err)
	}
	if !found {
		return dto.AreaDeletion{}, areaNotFoundError(area.Name)
	}

	return dto.AreaDeletion{
		Name:            area.Name,
		DetachedTickets: usage.TicketCount,
		UnlinkedTypes:   usage.DefaultForTypes,
	}, nil
}

// AssignStaff makes an internal account a member of an area (RF7: "les asigna
// staff"). The assignment is a set operation at every layer: the schema's primary
// key is the pair, so assigning twice is a no-op and the answer is the membership as
// it stands.
func (uc *AreaAdmin) AssignStaff(ctx context.Context, caller auth.Caller, input dto.AreaStaffInput) (dto.AreaRecord, error) {
	if err := requireAreaOwner(caller); err != nil {
		return dto.AreaRecord{}, err
	}

	area, err := uc.areaByName(ctx, input.AreaName)
	if err != nil {
		return dto.AreaRecord{}, err
	}

	accountID := strings.TrimSpace(input.AccountID)
	if accountID == "" {
		return dto.AreaRecord{}, newSemanticError(CodeInvalidArea,
			"indicá la cuenta interna que querés asignar al área.")
	}
	exists, err := uc.accounts.AccountExistsByID(ctx, accountID)
	if err != nil {
		return dto.AreaRecord{}, fmt.Errorf("áreas: verificar la cuenta %q: %w", accountID, err)
	}
	if !exists {
		return dto.AreaRecord{}, newSemanticError(CodeAccountNotFound,
			"no existe una cuenta interna con ese identificador.")
	}

	if err := uc.areas.AssignStaff(ctx, area.ID, accountID); err != nil {
		return dto.AreaRecord{}, fmt.Errorf("áreas: asignar la cuenta al área %q: %w", area.Name, err)
	}
	return uc.record(ctx, area)
}

// UnassignStaff removes a membership. Removing one that does not exist leaves the
// membership as the Owner wants it, so it is not an error — the same set semantics
// the assignment has.
func (uc *AreaAdmin) UnassignStaff(ctx context.Context, caller auth.Caller, input dto.AreaStaffInput) (dto.AreaRecord, error) {
	if err := requireAreaOwner(caller); err != nil {
		return dto.AreaRecord{}, err
	}

	area, err := uc.areaByName(ctx, input.AreaName)
	if err != nil {
		return dto.AreaRecord{}, err
	}

	accountID := strings.TrimSpace(input.AccountID)
	if accountID == "" {
		return dto.AreaRecord{}, newSemanticError(CodeInvalidArea,
			"indicá la cuenta interna que querés quitar del área.")
	}

	if _, err := uc.areas.UnassignStaff(ctx, area.ID, accountID); err != nil {
		return dto.AreaRecord{}, fmt.Errorf("áreas: quitar la cuenta del área %q: %w", area.Name, err)
	}
	return uc.record(ctx, area)
}

// List returns every area with its staff membership, ordered by name.
//
// The members are read per area: the areas are a bounded catalogue (a small business
// has a handful), and one read per area keeps the port simple instead of adding a
// join-shaped method nobody else needs. The panel's document does NOT use this read: it uses
// ListPage, whose bounded contract exists precisely so a catalogue of many areas cannot make
// one screen pay for all of them (backlog row R4-001 of review-af9acf0e24312ecb).
func (uc *AreaAdmin) List(ctx context.Context, caller auth.Caller) (dto.AreaListResult, error) {
	if err := requireAreaReader(caller); err != nil {
		return dto.AreaListResult{}, err
	}

	areas, err := uc.areas.ListAreas(ctx)
	if err != nil {
		return dto.AreaListResult{}, fmt.Errorf("áreas: listar: %w", err)
	}

	records := make([]dto.AreaRecord, 0, len(areas))
	for _, area := range areas {
		record, err := uc.record(ctx, area)
		if err != nil {
			return dto.AreaListResult{}, err
		}
		records = append(records, record)
	}
	return dto.AreaListResult{Areas: records}, nil
}

// AreaPage is the bounded answer of the panel's areas document: one page of records plus the
// PAGELESS total, so the screen can say «página X de Y» without reading the rest of the
// catalogue (backlog row R4-001 of review-af9acf0e24312ecb).
type AreaPage struct {
	// Areas are the records of this page, in the read's order (by name).
	Areas []dto.AreaRecord

	// Total is how many areas exist, PAGELESS: the header's number, never the page's size.
	Total int
}

// ListPage is the panel document's bounded read: one page of areas plus the total.
//
// It re-asserts the same reader rule List does, and bounds BOTH halves the unbounded document paid
// for: the store answers one page (domain.AreaPageReader: LIMIT/OFFSET plus COUNT, not the whole
// table) and the per-area membership read runs only for the rows of that page. A store without the
// bounded read fails closed instead of silently falling back to the whole catalogue, which would
// restore the cost this exists to remove.
func (uc *AreaAdmin) ListPage(ctx context.Context, caller auth.Caller, limit, offset int) (AreaPage, error) {
	if err := requireAreaReader(caller); err != nil {
		return AreaPage{}, err
	}

	pager, ok := uc.areas.(domain.AreaPageReader)
	if !ok {
		return AreaPage{}, errors.New("áreas: el almacén no responde la lectura acotada de áreas")
	}

	areas, err := pager.ListAreasPage(ctx, limit, offset)
	if err != nil {
		return AreaPage{}, fmt.Errorf("áreas: listar la página: %w", err)
	}
	total, err := pager.CountAreas(ctx)
	if err != nil {
		return AreaPage{}, fmt.Errorf("áreas: contar el catálogo: %w", err)
	}

	records := make([]dto.AreaRecord, 0, len(areas))
	for _, area := range areas {
		record, err := uc.record(ctx, area)
		if err != nil {
			return AreaPage{}, err
		}
		records = append(records, record)
	}
	return AreaPage{Areas: records, Total: total}, nil
}

// record reads the membership of one area and pairs it with the area itself.
func (uc *AreaAdmin) record(ctx context.Context, area domain.Area) (dto.AreaRecord, error) {
	members, err := uc.areas.ListAreaMembers(ctx, area.ID)
	if err != nil {
		return dto.AreaRecord{}, fmt.Errorf("áreas: listar los miembros del área %q: %w", area.Name, err)
	}
	return dto.AreaRecord{Area: area, Members: members}, nil
}

// areaByName resolves the area the Owner named, with the Spanish rejections of the
// lookup: an empty name, a name no area carries, and an ambiguous folded match.
func (uc *AreaAdmin) areaByName(ctx context.Context, name string) (domain.Area, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return domain.Area{}, newSemanticError(CodeInvalidArea, "indicá el nombre del área.")
	}

	area, found, err := uc.areas.AreaByName(ctx, trimmed)
	if err != nil {
		return domain.Area{}, uc.areaLookupError(err, trimmed)
	}
	if !found {
		return domain.Area{}, areaNotFoundError(trimmed)
	}
	return area, nil
}

// areaLookupError phrases a failed area lookup. The ambiguity is the only cause the
// Owner can act on, so it gets its own message; anything else is internal.
func (uc *AreaAdmin) areaLookupError(err error, name string) error {
	if errors.Is(err, domain.ErrAreaNameAmbiguous) {
		return newSemanticError(CodeInvalidArea, fmt.Sprintf(
			"hay más de un área que coincide con '%s': usá el nombre exacto del área.", name))
	}
	return fmt.Errorf("áreas: buscar el área %q: %w", name, err)
}

// areaNotFoundError is the "no existe el área" rejection.
func areaNotFoundError(name string) error {
	return newSemanticError(CodeAreaNotFound, fmt.Sprintf("no existe un área llamada '%s'.", name))
}

// validateAreaName trims the name and applies the rules the schema enforces: a name
// of 1..domain.MaxWorkflowNameLen runes (the 50-character bound of areas.name) with
// no surrounding spaces left after the trim.
func validateAreaName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", newSemanticError(CodeInvalidArea, "el nombre del área es obligatorio.")
	}
	if utf8.RuneCountInString(trimmed) > domain.MaxWorkflowNameLen {
		return "", newSemanticError(CodeInvalidArea, fmt.Sprintf(
			"el nombre del área no puede superar los %d caracteres.", domain.MaxWorkflowNameLen))
	}
	return trimmed, nil
}

// deletionConfirmationMessage is the first gate of the delete: it states, in the
// Owner's vocabulary, everything the deletion would touch, and asks for the
// confirmation. Nothing here is a guess — every number and every name comes from the
// usage read of the row.
//
// The sentence has ONE owner and two readers — the agent in the chat and the panel, which prints it
// VERBATIM — so it is written for both: it says what the delete would take with it and that nothing is
// deleted until the confirmation arrives, and it names no tool vocabulary (`confirm=true`, "volvé a
// llamar"), which on a screen is noise the Owner cannot act on. The instruction an AGENT needs lives
// where it belongs: the tool description (internal/mcp/admin_areas.go), which tells it to call the tool
// again with confirm once the Owner agrees (review de T6 S2,
// R3-confirmation-sentence-speaks-agent-copy).
func deletionConfirmationMessage(name string, usage domain.AreaUsage) string {
	effects := make([]string, 0, 3)
	if usage.TicketCount > 0 {
		effects = append(effects, fmt.Sprintf(
			"%d ticket(s) quedarán sin área (los tickets no se eliminan)", usage.TicketCount))
	}
	if len(usage.DefaultForTypes) > 0 {
		effects = append(effects, fmt.Sprintf(
			"el tipo de ticket %s se quedará sin área por defecto", quotedList(usage.DefaultForTypes)))
	}
	if usage.MemberCount > 0 {
		effects = append(effects, fmt.Sprintf(
			"%d miembro(s) del equipo perderán la membresía", usage.MemberCount))
	}
	if len(effects) == 0 {
		effects = append(effects, "no hay tickets, tipos de ticket ni miembros asociados")
	}

	return fmt.Sprintf(
		"eliminar el área '%s' afecta lo siguiente: %s. "+
			"Si querés seguir adelante, confirmá la eliminación: no se borra nada hasta que la confirmes.",
		name, strings.Join(effects, "; "))
}

// quotedList renders a Spanish list of quoted names ("'venta'" or "'venta' y 'postventa'").
func quotedList(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, fmt.Sprintf("'%s'", name))
	}
	if len(quoted) == 1 {
		return quoted[0]
	}
	return strings.Join(quoted[:len(quoted)-1], ", ") + " y " + quoted[len(quoted)-1]
}
