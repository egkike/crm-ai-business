package db

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestApplyMigrationIsAtomic pins the runner's transaction boundary: a step
// that fails halfway (here, a statement that collides with an existing table)
// leaves neither its DDL nor its schema_migrations row behind, so a retry
// starts from the same version.
func TestApplyMigrationIsAtomic(t *testing.T) {
	handle := openTempDB(t)

	broken := migration{
		version: len(migrations) + 1,
		statements: []string{
			`CREATE TABLE prueba_atomica (id INTEGER PRIMARY KEY)`,
			`CREATE TABLE accounts (id TEXT)`,
		},
	}

	err := applyMigration(context.Background(), handle, broken)
	if err == nil {
		t.Fatal("applyMigration() debía fallar con la segunda sentencia inválida")
	}
	if strings.Contains(err.Error(), "CREATE TABLE accounts (id TEXT)") {
		t.Fatalf("err = %v, el mensaje no debe volcar la DDL completa", err)
	}
	if !strings.Contains(err.Error(), "CREATE TABLE accounts") {
		t.Fatalf("err = %v, se esperaba la etiqueta corta de la sentencia que falló", err)
	}

	if got := queryValue(t, handle, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, "prueba_atomica"); got != "0" {
		t.Fatalf("la tabla parcial de una migración fallida sobrevivió (count=%s): la transacción no revirtió", got)
	}
	if got := queryValue(t, handle, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, broken.version); got != "0" {
		t.Fatalf("la versión fallida quedó registrada (count=%s)", got)
	}
}

// TestStatementName pins the short DDL label used by migration errors.
func TestStatementName(t *testing.T) {
	cases := map[string]string{
		"":                                 "sentencia vacía",
		"   \n\t ":                         "sentencia vacía",
		"CREATE TABLE accounts (id TEXT)":  "CREATE TABLE accounts",
		"CREATE UNIQUE INDEX idx ON t (c)": "CREATE UNIQUE INDEX",
		"INSERT INTO ticket_types VALUES":  "INSERT",
		"DElEtE FROM schema_migrations":    "DElEtE",
	}
	for statement, want := range cases {
		if got := statementName(statement); got != want {
			t.Errorf("statementName(%q) = %q, se esperaba %q", statement, got, want)
		}
	}
}

// TestValidateMigrationsRejectsEmptyStep pins that a step with neither DDL nor
// data is a startup refusal: it would record a version that changed nothing.
func TestValidateMigrationsRejectsEmptyStep(t *testing.T) {
	if err := validateMigrations([]migration{{version: 1}}); err == nil {
		t.Fatal("una migración sin sentencias debía fallar")
	}
}

// TestValidateSeedsPinsPlaceholderArity pins the structural half of rider
// R2-004: a data statement must bind exactly one value per placeholder, so a
// seed can never interpolate a value into its SQL or forget an argument.
func TestValidateSeedsPinsPlaceholderArity(t *testing.T) {
	t.Run("mismo número de placeholders y valores", func(t *testing.T) {
		step := migration{version: 1, seeds: []seedStatement{{sql: `INSERT INTO t (a, b) VALUES (?, ?)`, args: []any{1, 2}}}}
		if err := validateMigrations([]migration{step}); err != nil {
			t.Fatalf("validateMigrations() error inesperado: %v", err)
		}
	})

	t.Run("falta un valor", func(t *testing.T) {
		step := migration{version: 1, seeds: []seedStatement{{sql: `INSERT INTO t (a, b) VALUES (?, ?)`, args: []any{1}}}}
		if err := validateMigrations([]migration{step}); err == nil {
			t.Fatal("una sentencia de datos con un placeholder sin valor debía fallar")
		}
	})

	t.Run("valor de más", func(t *testing.T) {
		step := migration{version: 1, seeds: []seedStatement{{sql: `INSERT INTO t (a) VALUES (?)`, args: []any{1, 2}}}}
		if err := validateMigrations([]migration{step}); err == nil {
			t.Fatal("una sentencia de datos con un valor sin placeholder debía fallar")
		}
	})

	t.Run("sentencia vacía", func(t *testing.T) {
		step := migration{version: 1, seeds: []seedStatement{{sql: "   "}}}
		if err := validateMigrations([]migration{step}); err == nil {
			t.Fatal("una sentencia de datos vacía debía fallar")
		}
	})
}

// TestPendingMigrationsPinsPrefix pins the arithmetic of the MAX/COUNT summary:
// a database that records versions 1..N resumes at N+1, and the applied set is
// never a subset.
func TestPendingMigrationsPinsPrefix(t *testing.T) {
	steps := []migration{{version: 1}, {version: 2}, {version: 3}}

	t.Run("base vacía aplica todo", func(t *testing.T) {
		pending, err := pendingMigrations(appliedState{}, steps)
		if err != nil {
			t.Fatalf("pendingMigrations() error inesperado: %v", err)
		}
		if len(pending) != len(steps) {
			t.Fatalf("pendientes = %d, se esperaban %d", len(pending), len(steps))
		}
	})

	t.Run("prefijo completo no aplica nada", func(t *testing.T) {
		pending, err := pendingMigrations(appliedState{count: 3, highest: 3}, steps)
		if err != nil {
			t.Fatalf("pendingMigrations() error inesperado: %v", err)
		}
		if len(pending) != 0 {
			t.Fatalf("pendientes = %d, se esperaba 0", len(pending))
		}
	})

	t.Run("prefijo parcial reanuda en la versión siguiente", func(t *testing.T) {
		pending, err := pendingMigrations(appliedState{count: 2, highest: 2}, steps)
		if err != nil {
			t.Fatalf("pendingMigrations() error inesperado: %v", err)
		}
		if len(pending) != 1 || pending[0].version != 3 {
			t.Fatalf("pendientes = %+v, se esperaba solo la versión 3", pending)
		}
	})

	t.Run("versión desconocida es rechazada", func(t *testing.T) {
		if _, err := pendingMigrations(appliedState{count: 4, highest: 4}, steps); err == nil {
			t.Fatal("una base migrada por un binario más nuevo debía rechazarse")
		}
	})

	t.Run("hueco es rechazado", func(t *testing.T) {
		if _, err := pendingMigrations(appliedState{count: 2, highest: 3}, steps); err == nil {
			t.Fatal("un hueco en la secuencia aplicada debía rechazarse")
		}
	})
}

// TestAppliedVersionsMatchesRows pins the equivalence rider R3-003 bets on: the
// MAX/COUNT summary must report exactly what the rows say, so the collapse from
// "load every version" to one aggregate changes nothing observable.
func TestAppliedVersionsMatchesRows(t *testing.T) {
	handle := openTempDB(t)

	state, err := appliedVersions(context.Background(), handle)
	if err != nil {
		t.Fatalf("appliedVersions() error inesperado: %v", err)
	}

	rows := queryValue(t, handle, `SELECT COUNT(*) FROM schema_migrations`)
	highest := queryValue(t, handle, `SELECT MAX(version) FROM schema_migrations`)
	if got := fmt.Sprint(state.count); got != rows {
		t.Fatalf("count = %s, las filas dicen %s", got, rows)
	}
	if got := fmt.Sprint(state.highest); got != highest {
		t.Fatalf("highest = %s, MAX(version) dice %s", got, highest)
	}
	if state.count != len(migrations) || state.highest != len(migrations) {
		t.Fatalf("estado = %+v, se esperaba 1..%d aplicado", state, len(migrations))
	}
}

// TestMigrationV6CreatesBookingSchema pins the F3 step on a real v5 file: the
// three booking tables land on a database that already holds product data, the
// new business_profile columns arrive nullable without disturbing the row that
// was already configured, and reopening the file applies nothing twice.
//
// It is the "works on an existing file, not just on a fresh one" evidence L3 of
// odd/tasks/bookings.md demands for migration 6.
func TestMigrationV6CreatesBookingSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crm.db")
	v5 := openAtVersion(t, path, 5)

	// Data that predates the step: a client, a bookable staff account and a
	// configured business profile with one of its own thresholds.
	mustExec(t, v5, `INSERT INTO clients (id, phone) VALUES (?, ?)`, uuidLike(700), "+5491100000700")
	mustExec(t, v5, `INSERT INTO accounts (id, email, role) VALUES (?, ?, ?)`, uuidLike(701), "staff@example.com", "staff")
	mustExec(t, v5, `INSERT INTO business_profile (id, name, inactivity_days) VALUES (?, ?, ?)`, 1, "Taller Kike", 30)
	if err := v5.Close(); err != nil {
		t.Fatalf("cerrar la base en v5: %v", err)
	}

	// The production entry point applies the pending step over the existing file.
	upgraded, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open() sobre una base en v5 error inesperado: %v", err)
	}

	// The head is compared against the last known step instead of the literal 6: a
	// newer migration (v7, T4a) also applies to a v5 file, and pinning the literal
	// here would make every later step look like a regression of this one. What the
	// step itself guarantees is asserted below, on the tables and columns it adds.
	if got, want := queryValue(t, upgraded, `SELECT MAX(version) FROM schema_migrations`), strconv.Itoa(migrations[len(migrations)-1].version); got != want {
		t.Fatalf("versión aplicada = %s, se esperaba %s (el head de la secuencia)", got, want)
	}

	for _, table := range []string{"schedules", "hours_exceptions", "bookings"} {
		if got := queryValue(t, upgraded,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table); got != "1" {
			t.Fatalf("la migración 6 no creó la tabla %q (count=%s)", table, got)
		}
	}

	// The pre-existing rows survive and the new columns are born NULL, which is
	// "not configured" — never zero minutes.
	if got := queryValue(t, upgraded, `SELECT name FROM business_profile WHERE id = 1`); got != "Taller Kike" {
		t.Fatalf("nombre del perfil = %q, se esperaba el valor previo a la migración", got)
	}
	if got := queryValue(t, upgraded, `SELECT inactivity_days FROM business_profile WHERE id = 1`); got != "30" {
		t.Fatalf("inactivity_days = %q, se esperaba 30 (el paso no toca la configuración previa)", got)
	}
	if got := queryValue(t, upgraded, `
SELECT COUNT(*) FROM business_profile
WHERE service_min IS NULL AND onsite_min IS NULL AND delivery_min IS NULL AND default_delivery_min IS NULL`); got != "1" {
		t.Fatalf("las duraciones por clase no nacieron NULL (count=%s)", got)
	}
	if got := queryValue(t, upgraded, `SELECT COUNT(*) FROM clients`); got != "1" {
		t.Fatalf("clientes tras la migración = %s, se esperaba 1", got)
	}

	// The accounts that predate the step are NOT bookable: the flag arrives with
	// the default 0 and the buffer stays NULL, so no existing staff member appears
	// on an agenda until someone declares them bookable.
	if got := queryValue(t, upgraded, `SELECT is_bookable FROM accounts WHERE id = ?`, uuidLike(701)); got != "0" {
		t.Fatalf("is_bookable de una cuenta previa = %s, se esperaba 0", got)
	}
	if got := queryValue(t, upgraded,
		`SELECT COUNT(*) FROM accounts WHERE id = ? AND buffer_min IS NULL`, uuidLike(701)); got != "1" {
		t.Fatalf("buffer_min de una cuenta previa debe quedar NULL, count=%s", got)
	}
	mustExec(t, upgraded, `UPDATE accounts SET is_bookable = ?, buffer_min = ? WHERE id = ?`, 1, 30, uuidLike(701))

	// The new schema is usable on the upgraded file, with the account and the
	// client that were already there.
	mustExec(t, upgraded, `INSERT INTO schedules (account_id, weekday, start_min, end_min) VALUES (?, ?, ?, ?)`,
		uuidLike(701), 1, 540, 780)
	mustExec(t, upgraded, `
INSERT INTO bookings (id, client_id, account_id, kind, starts_at, ends_at, address)
VALUES (?, ?, ?, ?, ?, ?, ?)`, uuidLike(702), uuidLike(700), uuidLike(701), "delivery",
		"2026-12-01T10:00:00.000Z", "2026-12-01T11:00:00.000Z", "Av. Siempreviva 742")
	if err := upgraded.Close(); err != nil {
		t.Fatalf("cerrar la base migrada: %v", err)
	}

	// Idempotency: reopening the same file applies nothing a second time.
	again, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("reabrir la base migrada error inesperado: %v", err)
	}
	t.Cleanup(func() { _ = again.Close() })

	if got, want := queryValue(t, again, `SELECT COUNT(*) FROM schema_migrations`), strconv.Itoa(len(migrations)); got != want {
		t.Fatalf("migraciones aplicadas tras reabrir = %s, se esperaban %s", got, want)
	}
	if got := queryValue(t, again, `SELECT COUNT(*) FROM bookings`); got != "1" {
		t.Fatalf("reservas tras reabrir = %s, se esperaba 1 (el paso no se reaplica)", got)
	}
}

// TestMigrationV7AddsBusinessTimezone pins the T4a step on a real v6 file: the
// business timezone column lands on a database that already holds a configured
// business profile, arrives NULL — which means "not configured", never UTC and
// never a zero value — and reopening the file applies nothing twice.
func TestMigrationV7AddsBusinessTimezone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crm.db")
	v6 := openAtVersion(t, path, 6)

	// Data that predates the step: a single-row business profile that is already
	// configured, so the new column must arrive beside a real row.
	mustExec(t, v6, `INSERT INTO business_profile (id, name) VALUES (?, ?)`, 1, "Taller Kike")
	mustExec(t, v6, `UPDATE business_profile SET service_min = ? WHERE id = 1`, 30)
	if err := v6.Close(); err != nil {
		t.Fatalf("cerrar la base en v6: %v", err)
	}

	upgraded, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open() sobre una base en v6 error inesperado: %v", err)
	}

	// The head is compared against the last known step instead of the literal 7:
	// a newer migration (v8, T7) also applies to a v6 file, and pinning the
	// literal here would make every later step look like a regression of this
	// one. What this step itself guarantees is asserted below, on the column it
	// adds. (Same rationale as TestMigrationV6CreatesBookingSchema.)
	if got, want := queryValue(t, upgraded, `SELECT MAX(version) FROM schema_migrations`), strconv.Itoa(migrations[len(migrations)-1].version); got != want {
		t.Fatalf("versión aplicada = %s, se esperaba %s (el head de la secuencia)", got, want)
	}

	// The column exists and the row that predates the step is untouched, with the
	// timezone NULL: "not configured", which the booking tools turn into their
	// Spanish rejection. A zero/UTC default would silently invent a business zone.
	if got := queryValue(t, upgraded, `SELECT name FROM business_profile WHERE id = 1`); got != "Taller Kike" {
		t.Fatalf("nombre del perfil = %q, se esperaba el valor previo a la migración", got)
	}
	if got := queryValue(t, upgraded, `SELECT service_min FROM business_profile WHERE id = 1`); got != "30" {
		t.Fatalf("service_min = %q, se esperaba 30 (el paso no toca la configuración previa)", got)
	}
	if got := queryValue(t, upgraded,
		`SELECT COUNT(*) FROM business_profile WHERE id = 1 AND timezone IS NULL`); got != "1" {
		t.Fatalf("la zona horaria no nació NULL (count=%s)", got)
	}

	// The column is usable on the upgraded file, and its constraint is the one the
	// step declares (a blank name can never be stored).
	mustExec(t, upgraded, `UPDATE business_profile SET timezone = ? WHERE id = 1`, "America/Argentina/Buenos_Aires")
	if got := queryValue(t, upgraded, `SELECT timezone FROM business_profile WHERE id = 1`); got != "America/Argentina/Buenos_Aires" {
		t.Fatalf("timezone = %q, se esperaba el nombre IANA guardado", got)
	}
	mustFail(t, upgraded, "CHECK", `UPDATE business_profile SET timezone = ? WHERE id = 1`, "   ")

	if err := upgraded.Close(); err != nil {
		t.Fatalf("cerrar la base migrada: %v", err)
	}

	// Idempotency: reopening the same file applies nothing a second time and keeps
	// the value the step made storable.
	again, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("reabrir la base migrada error inesperado: %v", err)
	}
	t.Cleanup(func() { _ = again.Close() })

	if got, want := queryValue(t, again, `SELECT COUNT(*) FROM schema_migrations`), strconv.Itoa(len(migrations)); got != want {
		t.Fatalf("migraciones aplicadas tras reabrir = %s, se esperaban %s", got, want)
	}
	if got := queryValue(t, again, `SELECT timezone FROM business_profile WHERE id = 1`); got != "America/Argentina/Buenos_Aires" {
		t.Fatalf("timezone tras reabrir = %q, se esperaba el valor guardado", got)
	}
}

// TestMigrationV8AddsClientAddress pins the T7 step on a real v7 file: the three
// address columns of `clients` land on a database that already holds a client,
// arrive NULL — "the client never shared one", never a zero coordinate — and the
// invariants the bookings table already enforces (a coordinate pair, its ranges,
// and coordinates only with an address) reject at the file level.
//
// The end-to-end reason the step exists is the pre-fill of RF10: a client that
// shared its address once must be bookable at that address without retyping it.
func TestMigrationV8AddsClientAddress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crm.db")
	v7 := openAtVersion(t, path, 7)

	// Data that predates the step: a client the RF3 seam already admitted.
	mustExec(t, v7, `INSERT INTO clients (id, phone, display_name) VALUES (?, ?, ?)`,
		uuidLike(800), "+5491100000800", "Cliente previo")
	if err := v7.Close(); err != nil {
		t.Fatalf("cerrar la base en v7: %v", err)
	}

	upgraded, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open() sobre una base en v7 error inesperado: %v", err)
	}

	if got, want := queryValue(t, upgraded, `SELECT MAX(version) FROM schema_migrations`), strconv.Itoa(migrations[len(migrations)-1].version); got != want {
		t.Fatalf("versión aplicada = %s, se esperaba %s (el head de la secuencia)", got, want)
	}

	// The row that predates the step survives, with its own data untouched and the
	// three new columns born NULL.
	if got := queryValue(t, upgraded, `SELECT display_name FROM clients WHERE id = ?`, uuidLike(800)); got != "Cliente previo" {
		t.Fatalf("display_name = %q, se esperaba el valor previo a la migración", got)
	}
	if got := queryValue(t, upgraded, `
SELECT COUNT(*) FROM clients
WHERE default_address IS NULL AND default_lat IS NULL AND default_lng IS NULL`); got != "1" {
		t.Fatalf("la dirección del cliente no nació NULL (count=%s)", got)
	}

	// The columns are usable on the upgraded file, with the same invariants the
	// bookings table enforces.
	mustExec(t, upgraded, `
UPDATE clients SET default_address = ?, default_lat = ?, default_lng = ? WHERE id = ?`,
		"Av. Siempreviva 742", -34.6037, -58.3816, uuidLike(800))
	if got := queryValue(t, upgraded, `SELECT default_address FROM clients WHERE id = ?`, uuidLike(800)); got != "Av. Siempreviva 742" {
		t.Fatalf("default_address = %q, se esperaba la dirección guardada", got)
	}

	t.Run("una coordenada sola es rechazada", func(t *testing.T) {
		mustFail(t, upgraded, "CHECK",
			`UPDATE clients SET default_lat = ?, default_lng = NULL WHERE id = ?`, -34.6037, uuidLike(800))
		mustFail(t, upgraded, "CHECK",
			`UPDATE clients SET default_lat = NULL, default_lng = ? WHERE id = ?`, -58.3816, uuidLike(800))
	})

	t.Run("una coordenada fuera de rango es rechazada", func(t *testing.T) {
		mustFail(t, upgraded, "CHECK",
			`UPDATE clients SET default_lat = ? WHERE id = ?`, 91.0, uuidLike(800))
		mustFail(t, upgraded, "CHECK",
			`UPDATE clients SET default_lng = ? WHERE id = ?`, 181.0, uuidLike(800))
		mustFail(t, upgraded, "CHECK",
			`UPDATE clients SET default_lat = ? WHERE id = ?`, -90.5, uuidLike(800))
		mustFail(t, upgraded, "CHECK",
			`UPDATE clients SET default_lng = ? WHERE id = ?`, -180.5, uuidLike(800))
	})

	t.Run("coordenadas sin dirección son rechazadas", func(t *testing.T) {
		mustFail(t, upgraded, "CHECK",
			`UPDATE clients SET default_address = NULL WHERE id = ?`, uuidLike(800))
		mustFail(t, upgraded, "CHECK",
			`UPDATE clients SET default_address = ? WHERE id = ?`, "   ", uuidLike(800))
	})

	// Clearing the whole place back to NULL is legal: "the client stopped sharing
	// one" is storable again.
	mustExec(t, upgraded, `
UPDATE clients SET default_address = NULL, default_lat = NULL, default_lng = NULL WHERE id = ?`, uuidLike(800))

	if err := upgraded.Close(); err != nil {
		t.Fatalf("cerrar la base migrada: %v", err)
	}

	// Idempotency: reopening the same file applies nothing a second time.
	again, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("reabrir la base migrada error inesperado: %v", err)
	}
	t.Cleanup(func() { _ = again.Close() })

	if got, want := queryValue(t, again, `SELECT COUNT(*) FROM schema_migrations`), strconv.Itoa(len(migrations)); got != want {
		t.Fatalf("migraciones aplicadas tras reabrir = %s, se esperaban %s", got, want)
	}
	if got := queryValue(t, again, `SELECT COUNT(*) FROM clients`); got != "1" {
		t.Fatalf("clientes tras reabrir = %s, se esperaba 1 (el paso no se reaplica)", got)
	}
}
