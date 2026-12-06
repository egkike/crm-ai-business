package db

import "testing"

// TestSingleOwnerInvariant pins RF18's "no se puede crear un segundo owner" where it is
// really enforced: in the schema (migration 10's partial UNIQUE index), not in a writer.
//
// A test through the adapter would only prove that the adapter remembers to look; this one
// proves the database cannot hold two owners even for a writer that never looks — which is
// the whole point of moving the invariant out of the read-then-write sequence.
func TestSingleOwnerInvariant(t *testing.T) {
	handle := openTempDB(t)

	mustExec(t, handle, `INSERT INTO accounts (id, email, role) VALUES (?, ?, 'owner')`,
		uuidLike(301), "primer-owner@example.com")

	// The same role again is refused whatever the other columns say: the index keys on the
	// role, so a different phone, e-mail and display name change nothing.
	mustFail(t, handle, "UNIQUE",
		`INSERT INTO accounts (id, email, role, phone, display_name) VALUES (?, ?, 'owner', ?, ?)`,
		uuidLike(302), "segundo-owner@example.com", "+5491100000302", "Otro")

	// Every other role stays free: the index is partial on purpose, and admin/staff are
	// roles the panel's settings unit will create.
	mustExec(t, handle, `INSERT INTO accounts (id, email, role) VALUES (?, ?, 'admin')`,
		uuidLike(303), "admin@example.com")

	// Deactivating the first owner does not widen the invariant: RF18 counts owner rows,
	// and a disabled owner is still the owner (the schema never rewrites the row on its
	// own, and the bootstrap must not be able to slip a second one in beside it).
	mustExec(t, handle, `UPDATE accounts SET is_active = 0 WHERE role = 'owner'`)
	mustFail(t, handle, "UNIQUE", `INSERT INTO accounts (id, email, role) VALUES (?, ?, 'owner')`,
		uuidLike(304), "tercero@example.com")
}
