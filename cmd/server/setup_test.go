package main

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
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

// seedLoginFailures records n failures for identifier through the real adapter, so
// the fixture is the same write path the gate uses and the counts are the ones the
// command must report.
func seedLoginFailures(t *testing.T, handle *sql.DB, identifier string, n int) {
	t.Helper()

	store, err := repository.NewLoginAttemptsRepo(handle)
	if err != nil {
		t.Fatalf("abrir el almacén de intentos: %v", err)
	}
	now := time.Now().UTC().Format(domain.InstantLayout)
	for i := 1; i <= n; i++ {
		if _, err := store.RegisterLoginFailure(context.Background(), identifier, now, auth.LoginFailureThreshold); err != nil {
			t.Fatalf("registrar el fallo %d de %q: %v", i, identifier, err)
		}
	}
}

// loginFailures reads the counter the gate keeps for identifier, 0 when the row is
// gone: the observable effect of a clear is that this number changed.
func loginFailures(t *testing.T, handle *sql.DB, identifier string) int {
	t.Helper()

	var count int
	query := `SELECT COALESCE((SELECT failures FROM login_attempts WHERE identifier = ?), 0)`
	if err := handle.QueryRow(query, identifier).Scan(&count); err != nil {
		t.Fatalf("leer los intentos de %q: %v", identifier, err)
	}
	return count
}

// TestClearLoginAttempts pins the operator's exit from a sustained denial
// (`setup --clear-login-attempts=<identificador>`): the wiring the feature doc only
// covered with a manual run. It deletes exactly the state of the key the gate uses,
// reports how many failures it forgot, and refuses every invocation that must not
// write.
func TestClearLoginAttempts(t *testing.T) {
	cases := []struct {
		name string

		args []string
		// seed is the number of failures the account carries before the command.
		seed int

		wantErr    bool
		wantOutput string
		// wantRemaining is the counter the row must hold afterwards (0 when the row
		// must be gone).
		wantRemaining int
	}{
		{
			name:       "borra los intentos y dice cuántos olvidó",
			args:       []string{"--clear-login-attempts=cleared@example.com"},
			seed:       6,
			wantOutput: "se borraron 6 intentos fallidos",
		},
		{
			name:       "una cuenta sin intentos no es un error",
			args:       []string{"--clear-login-attempts=cleared@example.com"},
			wantOutput: "no tenía intentos de login registrados",
		},
		{
			name:          "un identificador vacío se rechaza",
			args:          []string{"--clear-login-attempts="},
			seed:          6,
			wantErr:       true,
			wantRemaining: 6,
		},
		{
			name:          "el uso combinado con --business-name se rechaza sin tocar la base",
			args:          []string{"--clear-login-attempts=cleared@example.com", "--business-name", "Taller Kike"},
			seed:          6,
			wantErr:       true,
			wantRemaining: 6,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "crm.db")
			t.Setenv(db.EnvPath, path)
			handle := openSetupDB(t, path)
			if tc.seed > 0 {
				seedLoginFailures(t, handle, "cleared@example.com", tc.seed)
			}

			var out strings.Builder
			err := runSetup(tc.args, &out)
			if tc.wantErr && err == nil {
				t.Fatalf("runSetup(%v) = nil error; se esperaba el rechazo", tc.args)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("runSetup(%v) error inesperado: %v", tc.args, err)
			}
			if tc.wantOutput != "" && !strings.Contains(out.String(), tc.wantOutput) {
				t.Fatalf("la salida no contiene %q:\n%s", tc.wantOutput, out.String())
			}
			if got := loginFailures(t, handle, "cleared@example.com"); got != tc.wantRemaining {
				t.Fatalf("intentos restantes de la cuenta = %d, se esperaban %d", got, tc.wantRemaining)
			}
		})
	}
}

// TestClearLoginAttemptsUsesTheSameSpellingAsTheGate pins the single-key invariant:
// the unlock folds the submitted spelling exactly like the gate does, clears only
// that account, and reports the normalized key — the same one the operator must
// later search for.
func TestClearLoginAttemptsUsesTheSameSpellingAsTheGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crm.db")
	t.Setenv(db.EnvPath, path)
	handle := openSetupDB(t, path)
	seedLoginFailures(t, handle, "cleared@example.com", 6)
	seedLoginFailures(t, handle, "other@example.com", 3)

	var out strings.Builder
	err := runSetup([]string{"--clear-login-attempts", "  CLEARED@Example.COM  "}, &out)
	if err != nil {
		t.Fatalf("runSetup() error inesperado: %v", err)
	}

	if got := loginFailures(t, handle, "cleared@example.com"); got != 0 {
		t.Fatalf("intentos de cleared@example.com = %d, se esperaba 0", got)
	}
	if got := loginFailures(t, handle, "other@example.com"); got != 3 {
		t.Fatalf("intentos de other@example.com = %d, se esperaba 3 (no se toca otra cuenta)", got)
	}
	if !strings.Contains(out.String(), "cleared@example.com") {
		t.Fatalf("la confirmación no nombra la clave normalizada:\n%s", out.String())
	}
}

// TestClearLoginAttemptsRefusesAMissingDatabase pins R4-002: a mistyped path must
// not become a brand-new migrated database that reports "nothing to clear". The
// command fails closed and leaves the filesystem exactly as it found it.
func TestClearLoginAttemptsRefusesAMissingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crm.db")
	t.Setenv(db.EnvPath, path)

	err := runSetup([]string{"--clear-login-attempts=cleared@example.com"}, io.Discard)
	if err == nil {
		t.Fatal("runSetup() = nil; un path sin base debe fallar cerrado")
	}
	if !strings.Contains(err.Error(), path) {
		t.Fatalf("el error no nombra el path que se intentó usar: %v", err)
	}
	if !strings.Contains(err.Error(), db.EnvPath) {
		t.Fatalf("el error no nombra %s, la variable que resuelve el path: %v", db.EnvPath, err)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("se creó una base en %q: el flag debía fallar antes de abrirla (stat: %v)", path, statErr)
	}
}
