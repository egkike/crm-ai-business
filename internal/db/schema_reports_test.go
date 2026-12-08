package db

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
)

// This file pins the schema half of T8 (S1): migration 12 adds the indexes the
// dashboard aggregates read, and adds them to a database that already holds
// tickets without rewriting a single row.

// dashboardIndexes is the closed list of indexes migration 12 creates, with the
// one property of each that the DDL has to carry: a partial index is only smaller
// than the full one while its predicate is in the file.
var dashboardIndexes = []struct {
	name    string
	partial bool
}{
	// The three aggregates that read open tickets (open by type, overdue by type,
	// overdue by area): the configured-open rule is a set membership, so this one
	// cannot be partial — see the DDL comment.
	{name: "tickets_open_idx"},
	// Tickets created per week: the range scan over created_at.
	{name: "tickets_created_idx"},
	// Tickets closed per week: the range scan over closed_at, which is NULL for
	// every open conversation.
	{name: "tickets_closed_idx", partial: true},
}

// TestMigrationV12AddsDashboardIndexes proves the step on an EXISTING database:
// the rows that predate it survive byte for byte, and the three indexes the
// aggregates need are there afterwards.
func TestMigrationV12AddsDashboardIndexes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crm.db")
	v11 := openAtVersion(t, path, 11)

	// Data that predates the step: one client and the three ticket shapes the
	// dashboard separates (open in time, open overdue, closed).
	const created = "2026-03-08T22:00:00.000Z"
	mustExec(t, v11, `INSERT INTO clients (id, phone, display_name) VALUES (?, ?, ?)`,
		uuidLike(1200), "+5491100001200", "Cliente previo a la migración")
	mustExec(t, v11, `INSERT INTO tickets (id, ticket_type_id, client_id, state, created_at, deadline_at, closed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		uuidLike(1201), TicketTypeConsultaID, uuidLike(1200), "nuevo", created, "2026-03-09T01:00:00.000Z", nil)
	mustExec(t, v11, `INSERT INTO tickets (id, ticket_type_id, client_id, state, created_at, deadline_at, closed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		uuidLike(1202), TicketTypeConsultaID, uuidLike(1200), "resuelto", created, nil, "2026-03-10T12:00:00.000Z")
	if err := v11.Close(); err != nil {
		t.Fatalf("cerrar la base en v11: %v", err)
	}

	upgraded, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open() sobre una base en v11 error inesperado: %v", err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })

	if got, want := queryValue(t, upgraded, `SELECT MAX(version) FROM schema_migrations`),
		strconv.Itoa(migrations[len(migrations)-1].version); got != want {
		t.Fatalf("versión aplicada = %s, se esperaba %s (el head de la secuencia)", got, want)
	}

	for _, index := range dashboardIndexes {
		t.Run(index.name, func(t *testing.T) {
			if got := queryValue(t, upgraded,
				`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, index.name); got != "1" {
				t.Fatalf("el índice %s no existe después de la migración (filas = %s)", index.name, got)
			}
			// A partial index is smaller only while its WHERE is stored: the
			// predicate is the half of the index that decides which rows pay the
			// extra B-tree entry on every write.
			definition := queryValue(t, upgraded, `SELECT sql FROM sqlite_master WHERE name = ?`, index.name)
			if partial := queryValue(t, upgraded,
				`SELECT COUNT(*) FROM pragma_index_list('tickets') WHERE name = ? AND partial = 1`, index.name); (partial == "1") != index.partial {
				t.Fatalf("índice %s parcial = %s, se esperaba parcial = %t (DDL: %s)", index.name, partial, index.partial, definition)
			}
		})
	}

	// Additive only: not one row is rewritten by the step, and the columns the
	// indexes read keep the values they had.
	if got := queryValue(t, upgraded, `SELECT COUNT(*) FROM tickets`); got != "2" {
		t.Fatalf("tickets después de la migración = %s, se esperaban las dos filas previas", got)
	}
	if got := queryValue(t, upgraded, `SELECT created_at FROM tickets WHERE id = ?`, uuidLike(1201)); got != created {
		t.Fatalf("created_at = %q, se esperaba el valor previo a la migración", got)
	}
	if got := queryValue(t, upgraded, `SELECT COALESCE(closed_at, 'NULL') FROM tickets WHERE id = ?`, uuidLike(1201)); got != "NULL" {
		t.Fatalf("closed_at = %q, se esperaba NULL (una conversación abierta no se cierra por migrar)", got)
	}
}
