package main

import (
	"context"
	"database/sql"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/db"
)

// This file pins the T4a bootstrap surface (`crm-ai-business setup
// --timezone=<IANA> [--business-name=<nombre>`]): against a real migrated SQLite
// file, because the interesting half of the contract is what the command does to
// the single business_profile row — and what it does NOT do when it refuses.

// setupCase is one row of the bootstrap table: the arguments, the profile row that
// already exists (if any), and the state the file must be in afterwards.
type setupCase struct {
	name string

	args []string

	// seedProfileName, when set, seeds the single profile row before the command
	// runs — the "the business profile already exists" arm of every refusal.
	seedProfileName string
	// seedTimezone is the timezone that seeded row already carries ("not
	// configured" when empty).
	seedTimezone string

	wantErr bool
	// wantRows is the number of business_profile rows after the command: 0 when the
	// refusal must leave nothing behind, 1 when the row exists (created or seeded).
	wantRows int
	// wantName and wantTimezone are the values the single row must hold afterwards,
	// compared only when wantRows is 1.
	wantName     string
	wantTimezone string
}

// TestRunSetup pins the bootstrap subcommand: a valid pair writes the business
// timezone (and creates the single row when it does not exist yet, which requires
// the business name), and every invalid invocation fails with an error and no
// write at all.
func TestRunSetup(t *testing.T) {
	cases := []setupCase{
		{
			name:         "par válido crea la fila cuando falta",
			args:         []string{"--timezone", "America/Argentina/Buenos_Aires", "--business-name", "Taller Kike"},
			wantRows:     1,
			wantName:     "Taller Kike",
			wantTimezone: "America/Argentina/Buenos_Aires",
		},
		{
			name:            "par válido con --timezone=<IANA> escribe sobre un perfil existente sin tocar su nombre",
			args:            []string{"--timezone=UTC"},
			seedProfileName: "Taller Kike",
			wantRows:        1,
			wantName:        "Taller Kike",
			wantTimezone:    "UTC",
		},
		{
			name:     "una zona que no es IANA se rechaza y no escribe",
			args:     []string{"--timezone", "Marte/Olympus", "--business-name", "Taller Kike"},
			wantErr:  true,
			wantRows: 0,
		},
		{
			name:            "una zona inválida deja intacta la configuración previa",
			args:            []string{"--timezone", "Marte/Olympus"},
			seedProfileName: "Taller Kike",
			seedTimezone:    "UTC",
			wantErr:         true,
			wantRows:        1,
			wantName:        "Taller Kike",
			wantTimezone:    "UTC",
		},
		{
			name:     "falta --timezone",
			args:     []string{"--business-name", "Taller Kike"},
			wantErr:  true,
			wantRows: 0,
		},
		{
			name:     "--timezone vacío no es un nombre",
			args:     []string{"--timezone", "   ", "--business-name", "Taller Kike"},
			wantErr:  true,
			wantRows: 0,
		},
		{
			name:     "bandera desconocida se rechaza",
			args:     []string{"--timezone", "UTC", "--zona", "Marte/Olympus"},
			wantErr:  true,
			wantRows: 0,
		},
		{
			name:     "un argumento suelto se rechaza",
			args:     []string{"--timezone", "UTC", "extra"},
			wantErr:  true,
			wantRows: 0,
		},
		{
			name:     "perfil ausente sin --business-name se rechaza",
			args:     []string{"--timezone", "UTC"},
			wantErr:  true,
			wantRows: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "crm.db")
			t.Setenv(db.EnvPath, path)
			if tc.seedProfileName != "" {
				seedProfile(t, path, tc.seedProfileName, tc.seedTimezone)
			}

			err := runSetup(tc.args, io.Discard)
			if tc.wantErr && err == nil {
				t.Fatalf("runSetup(%v) = nil error; se esperaba el rechazo", tc.args)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("runSetup(%v) error inesperado: %v", tc.args, err)
			}

			handle := openSetupDB(t, path)
			if got := countSetupRows(t, handle); got != tc.wantRows {
				t.Fatalf("filas de business_profile = %d, se esperaban %d", got, tc.wantRows)
			}
			if tc.wantRows == 0 {
				return
			}
			if got := setupValue(t, handle, `SELECT name FROM business_profile WHERE id = 1`); got != tc.wantName {
				t.Fatalf("nombre del perfil = %q, se esperaba %q", got, tc.wantName)
			}
			if got := setupValue(t, handle, `SELECT COALESCE(timezone, '') FROM business_profile WHERE id = 1`); got != tc.wantTimezone {
				t.Fatalf("zona horaria = %q, se esperaba %q", got, tc.wantTimezone)
			}
		})
	}
}

// TestRunSetupHelp pins --help: the usage is printed in the same Spanish voice, it
// lists both options, and it is not a failure (a reader asking for help must not
// read a non-zero exit as "something broke").
func TestRunSetupHelp(t *testing.T) {
	var out strings.Builder

	if err := runSetup([]string{"--help"}, &out); err != nil {
		t.Fatalf("runSetup(--help) = %v, se esperaba nil (la ayuda no es un error)", err)
	}

	usage := out.String()
	for _, want := range []string{"Uso:", "--timezone", "--business-name", "IANA"} {
		if !strings.Contains(usage, want) {
			t.Fatalf("la ayuda no menciona %q:\n%s", want, usage)
		}
	}
	// No interactive prompt and no environment override for the zone: it is a
	// business datum, not a deployment knob (T4a, L14).
	for _, unwanted := range []string{"MCP_TIMEZONE", "TZ=", "Ingresá"} {
		if strings.Contains(usage, unwanted) {
			t.Fatalf("la ayuda no debe ofrecer %q:\n%s", unwanted, usage)
		}
	}
}

// TestRunSetupReportsTheStoredValue pins the read-back of the confirmation: the
// line the operator reads names the value that is actually stored, not the
// argument that was typed.
func TestRunSetupReportsTheStoredValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crm.db")
	t.Setenv(db.EnvPath, path)

	var out strings.Builder
	if err := runSetup([]string{"--timezone", "America/Argentina/Buenos_Aires", "--business-name", "Taller Kike"}, &out); err != nil {
		t.Fatalf("runSetup() error inesperado: %v", err)
	}

	confirmation := out.String()
	if !strings.Contains(confirmation, "America/Argentina/Buenos_Aires") {
		t.Fatalf("la confirmación no nombra la zona guardada:\n%s", confirmation)
	}
	if got := strings.Count(strings.TrimSpace(confirmation), "\n"); got != 0 {
		t.Fatalf("la confirmación debe ser una sola línea, tiene %d saltos:\n%s", got, confirmation)
	}
}

// seedProfile creates the single business_profile row the command must find, with
// the optional timezone it already carries.
func seedProfile(t *testing.T, path, name, timezone string) {
	t.Helper()

	handle := openSetupDB(t, path)
	if _, err := handle.Exec(
		`INSERT INTO business_profile (id, name, timezone) VALUES (1, ?, ?)`, name, nullable(timezone)); err != nil {
		t.Fatalf("sembrar el perfil del negocio: %v", err)
	}
}

// nullable maps the empty string to SQL NULL: "" is not a timezone, NULL is "not
// configured".
func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// openSetupDB opens the migrated file at path and closes it when the test ends.
func openSetupDB(t *testing.T, path string) *sql.DB {
	t.Helper()

	handle, err := db.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("db.Open(%q) error inesperado: %v", path, err)
	}
	t.Cleanup(func() { _ = handle.Close() })
	return handle
}

// countSetupRows counts the business_profile rows of the file.
func countSetupRows(t *testing.T, handle *sql.DB) int {
	t.Helper()

	var count int
	if err := handle.QueryRow(`SELECT COUNT(*) FROM business_profile`).Scan(&count); err != nil {
		t.Fatalf("contar las filas de business_profile: %v", err)
	}
	return count
}

// setupValue scans a single-column, single-row query into a string.
func setupValue(t *testing.T, handle *sql.DB, query string, args ...any) string {
	t.Helper()

	var value string
	if err := handle.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("consulta %q: %v", query, err)
	}
	return value
}
