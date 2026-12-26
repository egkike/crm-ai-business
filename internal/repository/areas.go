package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of the configurable areas (RF7): the areas
// and their N:M membership with the internal accounts. It decides nothing — a name
// arrives already validated by the use case, the DDL enforces its bound and its
// uniqueness — and its one destructive statement (DeleteArea) is confirmed by the
// use case's double gate before it is ever reached (RF6).

// The area statements. Each one is a constant, parameterized with '?', and no
// caller value ever reaches the SQL text.
const (
	insertArea = `INSERT INTO areas (id, name) VALUES (?, ?)`

	// renameArea refreshes updated_at with the name: the panel shows the areas by
	// last edit, and the column is maintained by the writer (no trigger), like
	// every other updated_at of the schema.
	renameArea = `
UPDATE areas
SET name = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ?`

	// areaColumns is the projection every area read shares, so the entity is filled
	// by one scan helper and cannot drift between queries.
	areaColumns = `id, name, created_at, updated_at`

	// listAreas orders by name case-insensitively: the areas are read as a menu
	// ("¿a qué área lo paso?"), and NOCASE keeps 'soporte' next to 'Ventas' instead
	// of after every capitalised name.
	listAreas = `SELECT ` + areaColumns + ` FROM areas ORDER BY name COLLATE NOCASE, id`

	// listAreasPage is listAreas bounded to one page (backlog row R4-001 of
	// review-af9acf0e24312ecb): the same projection and the same total order with id as the
	// tiebreaker, so walking the pages cannot lose or repeat a row. LIMIT and OFFSET
	// travel bound (two '?'), never interpolated.
	listAreasPage = `SELECT ` + areaColumns + ` FROM areas ORDER BY name COLLATE NOCASE, id LIMIT ? OFFSET ?`

	// countAreas is the PAGELESS total of the same set the pages walk (the board's header
	// rule): it answers for a page far past the end, where the page read returns nothing.
	countAreas = `SELECT COUNT(*) FROM areas`

	// listAreasByAccount is the read behind RF8's staff visibility rule: the areas
	// whose unassigned tickets a staff member may see.
	listAreasByAccount = `
SELECT a.id, a.name, a.created_at, a.updated_at
FROM areas a
JOIN areas_accounts aa ON aa.area_id = a.id
WHERE aa.account_id = ?
ORDER BY a.name COLLATE NOCASE, a.id`

	// assignStaff inserts one membership. The conflict clause makes the assignment
	// a set operation: assigning the same pair twice is a no-op instead of the
	// UNIQUE violation a form submitted twice would otherwise produce (RF7's admin
	// flow has no way to know the row already exists).
	assignStaff = `
INSERT INTO areas_accounts (area_id, account_id) VALUES (?, ?)
ON CONFLICT DO NOTHING`

	// deleteArea removes one area. Everything the schema declares about its
	// references happens here without a second statement: areas_accounts and
	// alerts cascade, ticket_types.default_area_id and tickets.area_id are set to
	// NULL. No ticket and no workflow is deleted because an area disappeared
	// (PRD §3.7's delete semantics).
	deleteArea = `DELETE FROM areas WHERE id = ?`

	// unassignStaff removes one membership, reporting whether the pair existed.
	unassignStaff = `DELETE FROM areas_accounts WHERE area_id = ? AND account_id = ?`

	// selectAreaByExactName and selectAreaByNameFold are the two halves of the
	// conversation's area lookup. The exact match is tried first because the
	// schema's UNIQUE name is the identity; the folded match is the fallback
	// ('ventas' for 'Ventas'), and it is read with LIMIT 2 so an ambiguous name
	// fails closed instead of resolving to whichever row the planner returned
	// first (domain.ErrAreaNameAmbiguous).
	selectAreaByExactName = `
SELECT ` + areaColumns + ` FROM areas WHERE name = ? ORDER BY id LIMIT 2`

	selectAreaByNameFold = `
SELECT ` + areaColumns + ` FROM areas WHERE name = ? COLLATE NOCASE ORDER BY name, id LIMIT 2`

	// areaUsage counts what deleting one area would touch, in one row: the tickets
	// that sit in it, the staff that are its members and the workflow types that
	// declare it as their default area. The type names travel in their own read
	// because the message the first gate produces names them.
	areaUsage = `
SELECT
    (SELECT COUNT(*) FROM tickets WHERE area_id = ?),
    (SELECT COUNT(*) FROM areas_accounts WHERE area_id = ?)`

	selectTypesUsingArea = `
SELECT name FROM ticket_types WHERE default_area_id = ? ORDER BY name COLLATE NOCASE`

	// listAreaMembers reads the staff of one area with their display name: the
	// Owner reads a membership as a list of people.
	listAreaMembers = `
SELECT a.id, a.display_name
FROM areas_accounts aa
JOIN accounts a ON a.id = aa.account_id
WHERE aa.area_id = ?
ORDER BY a.display_name COLLATE NOCASE, a.id`
)

// AreasRepo is the SQLite adapter of the areas and their membership (satisfied by
// domain.AreaStore).
type AreasRepo struct {
	db *sql.DB
}

// The bounded read the panel's areas document consumes is the optional companion port
// (backlog row R4-001 of review-af9acf0e24312ecb); the assertion makes a drifted signature a
// build failure where the adapter is declared.
var _ domain.AreaPageReader = (*AreasRepo)(nil)

// NewAreasRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error.
func NewAreasRepo(handle *sql.DB) (*AreasRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de áreas: se requiere una conexión a la base")
	}
	return &AreasRepo{db: handle}, nil
}

// CreateArea inserts one area. The id comes from the application layer, which owns
// the identity of every business entity (the same convention the ticket creation
// follows).
func (r *AreasRepo) CreateArea(ctx context.Context, area domain.Area) error {
	if area.ID == "" {
		return errors.New("repositorio de áreas: el área a crear no tiene id interno")
	}

	if _, err := r.db.ExecContext(ctx, insertArea, area.ID, area.Name); err != nil {
		return fmt.Errorf("repositorio de áreas: crear el área: %w", err)
	}
	return nil
}

// RenameArea renames the area id and reports whether a row carried that id.
func (r *AreasRepo) RenameArea(ctx context.Context, id, name string) (bool, error) {
	if id == "" {
		return false, errors.New("repositorio de áreas: se requiere el id del área a renombrar")
	}

	result, err := r.db.ExecContext(ctx, renameArea, name, id)
	if err != nil {
		return false, fmt.Errorf("repositorio de áreas: renombrar el área: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de áreas: confirmar el renombrado: %w", err)
	}
	return affected > 0, nil
}

// ListAreas returns every area, ordered by name.
func (r *AreasRepo) ListAreas(ctx context.Context) ([]domain.Area, error) {
	rows, err := r.db.QueryContext(ctx, listAreas)
	if err != nil {
		return nil, fmt.Errorf("repositorio de áreas: listar: %w", err)
	}
	defer func() { _ = rows.Close() }()

	return scanAreas(rows)
}

// ListAreasPage returns one page of the areas ordered by name (case-insensitive) and id.
//
// limit is a ceiling and not a suggestion — a non-positive limit or a negative offset is a
// rejection (the rule the other bounded reads of this package apply) — and nothing is written
// by either: this is a read, and a rejected one touches no row.
func (r *AreasRepo) ListAreasPage(ctx context.Context, limit, offset int) ([]domain.Area, error) {
	if limit < 1 {
		return nil, errors.New("repositorio de áreas: la página requiere un límite positivo")
	}
	if offset < 0 {
		return nil, errors.New("repositorio de áreas: la página requiere un desplazamiento no negativo")
	}

	rows, err := r.db.QueryContext(ctx, listAreasPage, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("repositorio de áreas: listar la página: %w", err)
	}
	defer func() { _ = rows.Close() }()

	return scanAreas(rows)
}

// CountAreas returns how many area rows exist, PAGELESS: the total the document counts so the
// page count is not the page's size.
func (r *AreasRepo) CountAreas(ctx context.Context) (int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx, countAreas).Scan(&total); err != nil {
		return 0, fmt.Errorf("repositorio de áreas: contar: %w", err)
	}
	return total, nil
}

// AssignStaff makes accountID a member of areaID. It is idempotent: the pair is
// the primary key, so a repeated assignment writes nothing and is not an error.
//
// An unknown area or account is still a foreign-key violation here: the use case
// validates both rows first (semantic rejections), and this adapter keeps failing
// loudly if a row disappears between that read and this write instead of
// reporting a membership that was never stored.
func (r *AreasRepo) AssignStaff(ctx context.Context, areaID, accountID string) error {
	if areaID == "" || accountID == "" {
		return errors.New("repositorio de áreas: la asignación requiere área y cuenta")
	}

	if _, err := r.db.ExecContext(ctx, assignStaff, areaID, accountID); err != nil {
		return fmt.Errorf("repositorio de áreas: asignar el staff: %w", err)
	}
	return nil
}

// UnassignStaff removes the membership of accountID in areaID and reports whether
// the pair was a member. Removing a membership that is not there is not an error
// the Owner has to handle: it is a no-op, so the answer is found=false.
func (r *AreasRepo) UnassignStaff(ctx context.Context, areaID, accountID string) (bool, error) {
	if areaID == "" || accountID == "" {
		return false, errors.New("repositorio de áreas: la desasignación requiere área y cuenta")
	}

	result, err := r.db.ExecContext(ctx, unassignStaff, areaID, accountID)
	if err != nil {
		return false, fmt.Errorf("repositorio de áreas: quitar el staff: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de áreas: confirmar la desasignación: %w", err)
	}
	return affected > 0, nil
}

// DeleteArea removes the area id and reports whether a row carried it.
//
// The cascades and the pointer clears are the schema's (ON DELETE CASCADE on the
// links and the alerts, ON DELETE SET NULL on ticket_types.default_area_id and
// tickets.area_id), so the delete is one statement and no ticket, no workflow and
// no account disappears with the area. The confirmation that this is what the
// Owner wants is the use case's double gate, never this adapter's.
func (r *AreasRepo) DeleteArea(ctx context.Context, id string) (bool, error) {
	if id == "" {
		return false, errors.New("repositorio de áreas: se requiere el id del área a eliminar")
	}

	result, err := r.db.ExecContext(ctx, deleteArea, id)
	if err != nil {
		return false, fmt.Errorf("repositorio de áreas: eliminar el área: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de áreas: confirmar la eliminación: %w", err)
	}
	return affected > 0, nil
}

// AreaByName returns the area named name: the exact match first (the schema's
// UNIQUE name is the identity) and the case-insensitive one second, because the
// conversation says 'ventas' for 'Ventas'.
//
// An ambiguous folded match returns domain.ErrAreaNameAmbiguous instead of picking
// a row: two areas whose names differ only in case make the spoken name mean two
// rows, and the product never guesses which one the Owner meant.
func (r *AreasRepo) AreaByName(ctx context.Context, name string) (domain.Area, bool, error) {
	if name == "" {
		return domain.Area{}, false, errors.New("repositorio de áreas: se requiere el nombre del área")
	}

	exact, found, err := r.areaByQuery(ctx, selectAreaByExactName, name)
	if err != nil || found {
		return exact, found, err
	}

	folded, err := r.areasByQuery(ctx, selectAreaByNameFold, name)
	if err != nil {
		return domain.Area{}, false, err
	}
	switch len(folded) {
	case 0:
		return domain.Area{}, false, nil
	case 1:
		return folded[0], true, nil
	default:
		return domain.Area{}, false, domain.ErrAreaNameAmbiguous
	}
}

// areaByQuery reads at most one area.
func (r *AreasRepo) areaByQuery(ctx context.Context, query, name string) (domain.Area, bool, error) {
	areas, err := r.areasByQuery(ctx, query, name)
	if err != nil || len(areas) == 0 {
		return domain.Area{}, false, err
	}
	return areas[0], true, nil
}

// areasByQuery reads the areas matching one bounded lookup.
func (r *AreasRepo) areasByQuery(ctx context.Context, query, name string) ([]domain.Area, error) {
	rows, err := r.db.QueryContext(ctx, query, name)
	if err != nil {
		return nil, fmt.Errorf("repositorio de áreas: buscar por nombre: %w", err)
	}
	defer func() { _ = rows.Close() }()

	return scanAreas(rows)
}

// AreaUsage reports what deleting the area id would touch. The three reads are one
// row plus one list, taken in a read transaction so the numbers and the type names
// describe the same instant.
func (r *AreasRepo) AreaUsage(ctx context.Context, id string) (domain.AreaUsage, error) {
	if id == "" {
		return domain.AreaUsage{}, errors.New("repositorio de áreas: se requiere el id del área para medir su uso")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.AreaUsage{}, fmt.Errorf("repositorio de áreas: abrir la medición: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var usage domain.AreaUsage
	if err := tx.QueryRowContext(ctx, areaUsage, id, id).
		Scan(&usage.TicketCount, &usage.MemberCount); err != nil {
		return domain.AreaUsage{}, fmt.Errorf("repositorio de áreas: medir el uso: %w", err)
	}

	rows, err := tx.QueryContext(ctx, selectTypesUsingArea, id)
	if err != nil {
		return domain.AreaUsage{}, fmt.Errorf("repositorio de áreas: leer los tipos del área: %w", err)
	}
	defer func() { _ = rows.Close() }()

	usage.DefaultForTypes = make([]string, 0, 2)
	for rows.Next() {
		var typeName string
		if err := rows.Scan(&typeName); err != nil {
			return domain.AreaUsage{}, fmt.Errorf("repositorio de áreas: leer un tipo del área: %w", err)
		}
		usage.DefaultForTypes = append(usage.DefaultForTypes, typeName)
	}
	if err := rows.Err(); err != nil {
		return domain.AreaUsage{}, fmt.Errorf("repositorio de áreas: leer los tipos del área: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return domain.AreaUsage{}, fmt.Errorf("repositorio de áreas: cerrar la medición: %w", err)
	}
	return usage, nil
}

// ListAreaMembers returns the accounts that are members of areaID, ordered by
// display name.
func (r *AreasRepo) ListAreaMembers(ctx context.Context, areaID string) ([]domain.AreaMember, error) {
	if areaID == "" {
		return nil, errors.New("repositorio de áreas: se requiere el id del área para listar sus miembros")
	}

	rows, err := r.db.QueryContext(ctx, listAreaMembers, areaID)
	if err != nil {
		return nil, fmt.Errorf("repositorio de áreas: listar los miembros: %w", err)
	}
	defer func() { _ = rows.Close() }()

	members := make([]domain.AreaMember, 0, 4)
	for rows.Next() {
		var member domain.AreaMember
		if err := rows.Scan(&member.AccountID, &member.DisplayName); err != nil {
			return nil, fmt.Errorf("repositorio de áreas: leer un miembro: %w", err)
		}
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de áreas: leer un miembro: %w", err)
	}
	return members, nil
}

// ListAreasByAccount returns the areas accountID belongs to, ordered by name.
func (r *AreasRepo) ListAreasByAccount(ctx context.Context, accountID string) ([]domain.Area, error) {
	if accountID == "" {
		return nil, errors.New("repositorio de áreas: se requiere el id de la cuenta")
	}

	rows, err := r.db.QueryContext(ctx, listAreasByAccount, accountID)
	if err != nil {
		return nil, fmt.Errorf("repositorio de áreas: listar las del staff: %w", err)
	}
	defer func() { _ = rows.Close() }()

	return scanAreas(rows)
}

// scanAreas fills the entity from a result set of areaColumns.
func scanAreas(rows *sql.Rows) ([]domain.Area, error) {
	areas := make([]domain.Area, 0, 8)
	for rows.Next() {
		var area domain.Area
		if err := rows.Scan(&area.ID, &area.Name, &area.CreatedAt, &area.UpdatedAt); err != nil {
			return nil, fmt.Errorf("repositorio de áreas: leer un área: %w", err)
		}
		areas = append(areas, area)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de áreas: leer un área: %w", err)
	}
	return areas, nil
}
