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

	t.Run("el índice del marcador de absorbidos existe", func(t *testing.T) {
		// The marker is read on every identity resolution and every panel list
		// (`merged_into IS NULL`), so the index is part of the step, not an optimisation
		// a later migration may or may not add: the file that creates the column has to
		// create its index too, and this is what keeps that pair honest.
		if got := queryValue(t, upgraded,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`,
			"clients_merged_into_idx"); got != "1" {
			t.Fatalf("falta el índice clients_merged_into_idx del marcador de absorbidos (count=%s)", got)
		}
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

	t.Run("la bandera de teléfono transferido es booleana", func(t *testing.T) {
		// The transfer columns are FLAGS, not counters: they record what moved without
		// writing the identifier into the audit row, so a value outside 0/1 would describe
		// a merge that cannot exist. Each column is pinned on its own WITH ITS OWN absorbed
		// row, so the rejection is attributable to this subcase's column even if a future
		// edit inserts state between the two (backlog row R3-001, review-143b295be3d8ef5b).
		mustExec(t, upgraded, `INSERT INTO clients (id, phone, display_name) VALUES (?, ?, ?)`,
			uuidLike(1104), "+5491100001104", "Duplicado con la bandera de teléfono")
		mustFail(t, upgraded, "CHECK", `
INSERT INTO client_merges (survivor_id, absorbed_id, actor, reason, phone_transferred)
VALUES (?, ?, ?, ?, ?)`, uuidLike(1100), uuidLike(1104), uuidLike(500), "bandera fuera de rango", 2)
	})

	t.Run("la bandera de email transferido es booleana", func(t *testing.T) {
		// The same rule for the second column, over a fixture of its own: sharing the row
		// above would leave this rejection unattributable the moment anything writes
		// state in between.
		mustExec(t, upgraded, `INSERT INTO clients (id, phone, display_name) VALUES (?, ?, ?)`,
			uuidLike(1108), "+5491100001108", "Duplicado con la bandera de email")
		mustFail(t, upgraded, "CHECK", `
INSERT INTO client_merges (survivor_id, absorbed_id, actor, reason, email_transferred)
VALUES (?, ?, ?, ?, ?)`, uuidLike(1100), uuidLike(1108), uuidLike(500), "bandera fuera de rango", 2)
	})

	t.Run("el sobreviviente del registro tiene que existir", func(t *testing.T) {
		// survivor_id is a real reference as well, and that is the half no case pinned:
		// the UNIQUE above only exercises absorbed_id, so a record naming a survivor the
		// database does not have would be history without an anchor. The absorbed row
		// EXISTS on purpose, so the rejection can only be the survivor's reference.
		mustExec(t, upgraded, `INSERT INTO clients (id, phone, display_name) VALUES (?, ?, ?)`,
			uuidLike(1105), "+5491100001105", "Duplicado con sobreviviente fantasma")
		mustFail(t, upgraded, "FOREIGN KEY", `
INSERT INTO client_merges (survivor_id, absorbed_id, actor, reason)
VALUES (?, ?, ?, ?)`, uuidLike(9999), uuidLike(1105), uuidLike(500), "sobreviviente inexistente")
	})

	t.Run("el sobreviviente no puede borrarse mientras tenga absorbidos", func(t *testing.T) {
		// The whole feature rests on "never deleted": a merge record whose survivor
		// vanished would describe history that no longer has an anchor.
		mustFail(t, upgraded, "FOREIGN KEY", `DELETE FROM clients WHERE id = ?`, uuidLike(1100))
	})

	t.Run("el absorbido no puede borrarse mientras el registro del merge lo nombre", func(t *testing.T) {
		// The other side of the same record: this deletion violates NO other reference
		// (an absorbed row keeps its own outgoing marker, which a delete does not touch),
		// so only client_merges.absorbed_id can be what rejects it.
		mustFail(t, upgraded, "FOREIGN KEY", `DELETE FROM clients WHERE id = ?`, uuidLike(1101))
	})

	t.Run("el marcador de absorbido protege al sobreviviente", func(t *testing.T) {
		// The column's own RESTRICT, isolated from client_merges: the survivor here is
		// named by no merge record at all, so only merged_into can reject the deletion.
		mustExec(t, upgraded, `INSERT INTO clients (id, phone, display_name) VALUES (?, ?, ?)`,
			uuidLike(1106), "+5491100001106", "Sobreviviente sin registro")
		mustExec(t, upgraded, `INSERT INTO clients (id, phone, display_name, merged_into) VALUES (?, ?, ?, ?)`,
			uuidLike(1107), "+5491100001107", "Absorbido por el marcador", uuidLike(1106))
		mustFail(t, upgraded, "FOREIGN KEY", `DELETE FROM clients WHERE id = ?`, uuidLike(1106))
	})
}
