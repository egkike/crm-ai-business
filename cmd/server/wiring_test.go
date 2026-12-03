package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/db"
)

// procFDs is the kernel's table of this process's open file descriptors.
//
// It is the honest way (on Linux) to prove a handle was RELEASED: an open SQLite
// file can still be renamed or unlinked, so "the temp file is removable" would pass
// whether or not buildMCPHandler leaked the handle. Reading this table is
// read-only and needs no production hook, which keeps the fix under test exactly
// the code that ships.
const procFDs = "/proc/self/fd"

// TestBuildMCPHandlerClosesTheHandleOnFailure pins the committed-flag defer of
// buildMCPHandler (review R3-dbhandle-close-untested): the SQLite handle stays open
// only when the composition fully succeeds, and every intermediate refusal closes
// it.
//
// The failure is made reachable from outside the function: MCP_REGISTRATION_RATE_LIMIT
// is resolved AFTER the database is open and migrated, so an invalid value refuses
// the start with the handle open — which is exactly the leak the fix closes.
func TestBuildMCPHandlerClosesTheHandleOnFailure(t *testing.T) {
	if _, err := os.ReadDir(procFDs); err != nil {
		t.Skipf("%s no está disponible (%v): la liberación del handle no es observable en este sistema", procFDs, err)
	}

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wiring.db")

	// Control: the detector must SEE a handle that is open. Without it, the
	// assertion below could pass for the wrong reason (a detector that never
	// matches anything).
	controlPath := filepath.Join(dir, "control.db")
	control, err := db.Open(context.Background(), controlPath)
	if err != nil {
		t.Fatalf("db.Open(%q) error inesperado: %v", controlPath, err)
	}
	assertHandleOpen(t, controlPath, true)
	if err := control.Close(); err != nil {
		t.Fatalf("cerrar el handle de control: %v", err)
	}
	assertHandleOpen(t, controlPath, false)

	// NewAlertSweeper's own refusal (rider R3-003, review-d3ae28018c6f28db): an
	// unstartable scheduler must fail the composition BEFORE it commits, inside
	// buildMCPHandler, where the deferred close still cleans the handle.
	t.Setenv(db.EnvPath, dbPath)
	t.Setenv(tickEnv, "not-a-duration")
	if _, err := buildMCPHandler(0); err == nil {
		t.Fatalf("buildMCPHandler(0) = nil error, una cadencia no arrancable debe rehusar la composición")
	}

	t.Setenv(db.EnvPath, dbPath)
	t.Setenv(registrationLimitEnv, "no-numérico")

	if handler, err := buildMCPHandler(60 * time.Second); err == nil {
		t.Fatalf("buildMCPHandler(60 * time.Second) = %v, se esperaba el rechazo de %s inválido", handler, registrationLimitEnv)
	}

	// The composition reached the database, so a handle existed: the file and its
	// migrations are on disk. Without this check the close assertion could pass
	// because the composition failed before opening anything.
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("la base %q no existe: la composición no llegó a abrirla (%v)", dbPath, err)
	}
	assertHandleOpen(t, dbPath, false)
}

// assertHandleOpen pins whether this process holds an open descriptor on path or on
// one of its SQLite sidecars.
func assertHandleOpen(t *testing.T, path string, want bool) {
	t.Helper()

	targets := map[string]bool{path: true, path + "-wal": true, path + "-shm": true}
	entries, err := os.ReadDir(procFDs)
	if err != nil {
		t.Fatalf("leer %s: %v", procFDs, err)
	}
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(procFDs, entry.Name()))
		if err != nil {
			// A descriptor that is not a path (a socket, an anon inode) or one closed
			// while the table was read: neither is the handle under test.
			continue
		}
		if !targets[target] {
			continue
		}
		if !want {
			t.Fatalf("el handle de %q sigue abierto: fd %s → %s", path, entry.Name(), target)
		}
		return
	}
	if want {
		t.Fatalf("no se encontró un descriptor abierto de %q: el detector no encuentra handles y no sirve de prueba", path)
	}
}

// TestBuildMCPHandlerToleratesAnUnconfiguredTimezone pins the startup rule of T4a
// (odd/tasks/bookings.md, L14): the business timezone is NEVER a reason to refuse
// the start. Tickets, catalog and alerts keep working; the booking tools are the
// surface that rejects with a Spanish semantic error.
//
// Both arms are pinned against the real composition: "the business never configured
// a zone" (no profile row at all) and "a zone is stored that this binary cannot
// load" (Marte/Olympus passes the column's CHECK and fails time.LoadLocation). The
// handle belongs to the composed process — the server keeps it for its lifetime —
// so these subtests end with it open on purpose, exactly as the process does.
func TestBuildMCPHandlerToleratesAnUnconfiguredTimezone(t *testing.T) {
	cases := []struct {
		name     string
		timezone string
	}{
		{name: "sin zona configurada"},
		{name: "zona guardada que el binario no puede cargar", timezone: "Marte/Olympus"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wiring.db")
			seedBusinessTimezone(t, path, tc.timezone)
			t.Setenv(db.EnvPath, path)

			composed, err := buildMCPHandler(60 * time.Second)
			if err != nil {
				t.Fatalf("buildMCPHandler() = %v; la zona horaria del negocio no debe rehusar el arranque", err)
			}
			if composed.handler == nil || composed.sweeper == nil {
				t.Fatalf("composición incompleta: %+v", composed)
			}
		})
	}
}

// seedBusinessTimezone creates the migrated file at path with the profile row that
// carries timezone (no profile row at all when it is empty).
func seedBusinessTimezone(t *testing.T, path, timezone string) {
	t.Helper()

	handle, err := db.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("db.Open(%q) error inesperado: %v", path, err)
	}
	if timezone != "" {
		if _, err := handle.Exec(
			`INSERT INTO business_profile (id, name, timezone) VALUES (1, ?, ?)`, "Taller Kike", timezone); err != nil {
			t.Fatalf("sembrar el perfil con zona %q: %v", timezone, err)
		}
	}
	if err := handle.Close(); err != nil {
		t.Fatalf("cerrar la base sembrada: %v", err)
	}
}
