package db

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
)

// TestMigrationV11AddsClientMerge pins the second half of the merge doctrine the
// schema had only documented in prose until now (schema.go: "a client is merged
// (merge_clients), never deleted").
//
// Two additions, and each rule below belongs to one of them: `clients.merged_into`
// is the soft-merge marker that keeps the absorbed row out of identity resolution
// without deleting history, and `client_merges` is the immutable record of who was
// merged into whom, by whom, and what actually moved.
func TestMigrationV11AddsClientMerge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crm.db")
	v10 := openAtVersion(t, path, 10)

	// Data that predates the step: two clients the RF3 seam already admitted, which
	// is exactly the duplicate the feature exists for.
	mustExec(t, v10, `INSERT INTO clients (id, phone, display_name) VALUES (?, ?, ?)`,
		uuidLike(1100), "+5491100001100", "Cliente previo por teléfono")
	mustExec(t, v10, `INSERT INTO clients (id, email, display_name) VALUES (?, ?, ?)`,
		uuidLike(1101), "previo@example.com", "Cliente previo por email")
	if err := v10.Close(); err != nil {
		t.Fatalf("cerrar la base en v10: %v", err)
	}

	upgraded, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open() sobre una base en v10 error inesperado: %v", err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })

	if got, want := queryValue(t, upgraded, `SELECT MAX(version) FROM schema_migrations`),
		strconv.Itoa(migrations[len(migrations)-1].version); got != want {
		t.Fatalf("versión aplicada = %s, se esperaba %s (el head de la secuencia)", got, want)
	}

	// Nothing that predates the step is rewritten: both rows survive and the new
	// column is born NULL, which is the only value that means "not merged".
	if got := queryValue(t, upgraded, `SELECT COUNT(*) FROM clients WHERE merged_into IS NULL`); got != "2" {
		t.Fatalf("merged_into no nació NULL en las filas previas (count=%s)", got)
	}
	if got := queryValue(t, upgraded, `SELECT display_name FROM clients WHERE id = ?`, uuidLike(1100)); got != "Cliente previo por teléfono" {
		t.Fatalf("display_name = %q, se esperaba el valor previo a la migración", got)
	}

	t.Run("un cliente absorbido apunta a su sobreviviente", func(t *testing.T) {
		mustExec(t, upgraded, `UPDATE clients SET merged_into = ? WHERE id = ?`, uuidLike(1100), uuidLike(1101))
		if got := queryValue(t, upgraded, `SELECT merged_into FROM clients WHERE id = ?`, uuidLike(1101)); got != uuidLike(1100) {
			t.Fatalf("merged_into = %q, se esperaba el sobreviviente", got)
		}
	})

	t.Run("merged_into no puede apuntar a una fila que no existe", func(t *testing.T) {
		// ON DELETE RESTRICT plus foreign_keys=ON make the column a real reference, so
		// a merge that names a client the database does not have never lands.
		mustFail(t, upgraded, "FOREIGN KEY",
			`UPDATE clients SET merged_into = ? WHERE id = ?`, uuidLike(9999), uuidLike(1100))
	})

	t.Run("el registro del merge exige sobreviviente y absorbido distintos", func(t *testing.T) {
		mustExec(t, upgraded, `
INSERT INTO client_merges (survivor_id, absorbed_id, actor, reason, tickets_moved, bookings_moved, alerts_moved, phone_transferred)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			uuidLike(1100), uuidLike(1101), uuidLike(500), "mismo humano en dos canales", 3, 1, 2, 1)

		mustFail(t, upgraded, "CHECK", `
INSERT INTO client_merges (survivor_id, absorbed_id, actor, reason)
VALUES (?, ?, ?, ?)`, uuidLike(1100), uuidLike(1100), uuidLike(500), "mismo cliente")
	})

	t.Run("un cliente no puede absorberse dos veces", func(t *testing.T) {
		// The duplicate absorbed once is gone from resolution forever: a second row
		// claiming the same absorbed_id would describe a merge that cannot happen.
		mustFail(t, upgraded, "UNIQUE", `
INSERT INTO client_merges (survivor_id, absorbed_id, actor, reason)
VALUES (?, ?, ?, ?)`, uuidLike(1102), uuidLike(1101), uuidLike(500), "otra vez")
	})

	t.Run("el motivo es obligatorio", func(t *testing.T) {
		mustExec(t, upgraded, `INSERT INTO clients (id, phone, display_name) VALUES (?, ?, ?)`,
			uuidLike(1103), "+5491100001103", "Otro duplicado")
		mustFail(t, upgraded, "CHECK", `
INSERT INTO client_merges (survivor_id, absorbed_id, actor, reason)
VALUES (?, ?, ?, ?)`, uuidLike(1100), uuidLike(1103), uuidLike(500), "")
		mustFail(t, upgraded, "CHECK", `
INSERT INTO client_merges (survivor_id, absorbed_id, actor, reason)
VALUES (?, ?, ?, ?)`, uuidLike(1100), uuidLike(1103), uuidLike(500), "   ")
	})

	t.Run("los contadores no pueden ser negativos", func(t *testing.T) {
		mustFail(t, upgraded, "CHECK", `
INSERT INTO client_merges (survivor_id, absorbed_id, actor, reason, tickets_moved)
VALUES (?, ?, ?, ?, ?)`, uuidLike(1100), uuidLike(1103), uuidLike(500), "cuenta inválida", -1)
	})

	t.Run("el sobreviviente no puede borrarse mientras tenga absorbidos", func(t *testing.T) {
		// The whole feature rests on "never deleted": a merge record whose survivor
		// vanished would describe history that no longer has an anchor.
		mustFail(t, upgraded, "FOREIGN KEY", `DELETE FROM clients WHERE id = ?`, uuidLike(1100))
	})
}
