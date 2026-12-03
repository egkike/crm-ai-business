package db

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// mustExec runs a statement that is expected to succeed.
func mustExec(t *testing.T, handle *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := handle.Exec(query, args...); err != nil {
		t.Fatalf("ejecutar %q: %v", query, err)
	}
}

// mustFail runs a statement that the schema must reject, and asserts the
// rejection mentions want (so a different failure cannot masquerade as the
// invariant being tested).
func mustFail(t *testing.T, handle *sql.DB, want, query string, args ...any) {
	t.Helper()
	_, err := handle.Exec(query, args...)
	if err == nil {
		t.Fatalf("la sentencia %q debía ser rechazada por el esquema", query)
	}
	if !strings.Contains(strings.ToUpper(err.Error()), strings.ToUpper(want)) {
		t.Fatalf("error = %v, se esperaba una violación de %q", err, want)
	}
}

// TestSchemaTables pins the phase scope of the schema: the F1, F2 and F3 tables
// exist and later-phase tables do not, so a phase's schema cannot be created by
// accident before its own migration (and its own ODD work unit).
//
// F2 (migration 5) flips the four entries the F1 version of this test asserted
// absent: areas, ticket_states, ticket_transitions and alerts are the workflow
// engine's tables and now part of the product.
//
// F3 (migration 6, RF10) flips the three booking entries: schedules,
// hours_exceptions and bookings are part of the product now. `sessions` stays
// absent — it belongs to the panel of F4.
func TestSchemaTables(t *testing.T) {
	handle := openTempDB(t)

	present := []string{
		"accounts",
		"clients",
		"business_profile",
		"catalog_items",
		"ticket_types",
		"tickets",
		"ticket_events",
		"schema_migrations",
		// F2 (migration 5): the configurable workflow and the alert queue.
		"areas",
		"areas_accounts",
		"ticket_states",
		"ticket_transitions",
		"alerts",
		// F3 (migration 6): reservas sobre staff agendable.
		"schedules",
		"hours_exceptions",
		"bookings",
	}
	for _, table := range present {
		if got := queryValue(t, handle,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table); got != "1" {
			t.Errorf("falta la tabla %q del alcance F1/F2/F3", table)
		}
	}

	absent := []string{
		"sessions",
	}
	for _, table := range absent {
		if got := queryValue(t, handle,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table); got != "0" {
			t.Errorf("la tabla %q pertenece a una fase posterior y no debe existir todavía", table)
		}
	}
}

// TestTicketTypeSeed pins the seeded ticket types: the fixed F1 'consulta' with
// its documented identifier, the F2 'venta' template next to it, and their
// default area (PRD §3.7: 'venta' links the Ventas area, 'consulta' ships "sin
// área fija": NULL).
func TestTicketTypeSeed(t *testing.T) {
	handle := openTempDB(t)

	if got := queryValue(t, handle, `SELECT id FROM ticket_types WHERE name = ?`, TicketTypeConsultaName); got != TicketTypeConsultaID {
		t.Fatalf("id del tipo %q = %q, se esperaba %q", TicketTypeConsultaName, got, TicketTypeConsultaID)
	}
	if got := queryValue(t, handle, `SELECT id FROM ticket_types WHERE name = ?`, TicketTypeVentaName); got != TicketTypeVentaID {
		t.Fatalf("id del tipo %q = %q, se esperaba %q", TicketTypeVentaName, got, TicketTypeVentaID)
	}
	if got := queryValue(t, handle, `SELECT COUNT(*) FROM ticket_types`); got != "2" {
		t.Fatalf("tipos de ticket = %s, se esperaban los dos templates seed ('venta' y 'consulta')", got)
	}

	// PRD §3.7: la plantilla 'venta' declara el área Ventas; la 'consulta' no
	// tiene área fija, así que su columna queda NULL.
	if got := queryValue(t, handle, `SELECT default_area_id FROM ticket_types WHERE name = ?`, TicketTypeVentaName); got != AreaVentasID {
		t.Fatalf("área por defecto de 'venta' = %q, se esperaba el área Ventas %q", got, AreaVentasID)
	}
	if got := queryValue(t, handle, `SELECT COUNT(*) FROM ticket_types WHERE name = ? AND default_area_id IS NULL`, TicketTypeConsultaName); got != "1" {
		t.Fatalf("'consulta' debe quedar sin área fija (default_area_id NULL), count=%s", got)
	}
	if got := queryValue(t, handle, `SELECT name FROM areas WHERE id = ?`, AreaVentasID); got != AreaVentasName {
		t.Fatalf("área sembrada %q = %q, se esperaba %q", AreaVentasID, got, AreaVentasName)
	}

	// The owner account is NOT seeded: only F4's setup --create-owner creates
	// internal accounts, so a fresh database has none.
	if got := queryValue(t, handle, `SELECT COUNT(*) FROM accounts`); got != "0" {
		t.Fatalf("cuentas sembradas = %s, se esperaba 0 (setup --create-owner es F4)", got)
	}
}

// The canonical kind vocabulary of the DDL (PRD §3.7), kept as raw strings so
// every fixture uses the byte-identical value the CHECK constraint carries.
const (
	// Valor canónico del PRD — incluido en misspell ignore-rules del
	// .golangci.yml (no es una palabra inglesa mal escrita).
	kindProducto = `producto`
	kindServicio = `servicio`
)

// TestCatalogInvariants pins the RF4 rule at the file level: only services are
// bookable, so only services can carry a duration; the kind vocabulary and the
// price range are CHECK-constrained.
func TestCatalogInvariants(t *testing.T) {
	handle := openTempDB(t)
	const insert = `INSERT INTO catalog_items (id, kind, name, description, use_cases, limitations, price_cents, sales_url, duration_min) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`

	t.Run("ítem de venta con duración es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert,
			uuidLike(1), kindProducto, "Crema", "Pote de 100 g", "Piel seca", "No cubre psoriasis",
			int64(150000), "https://tienda.example/crema", int64(30))
	})

	t.Run("servicio con duración es aceptado", func(t *testing.T) {
		mustExec(t, handle, insert,
			uuidLike(2), kindServicio, "Consulta", "Una sesión", "Dolor lumbar", "No cirugías",
			int64(500000), nil, int64(45))
	})

	t.Run("servicio sin duración es aceptado (nullable)", func(t *testing.T) {
		mustExec(t, handle, insert,
			uuidLike(3), kindServicio, "Presupuesto", "Visita a domicilio", nil, nil, nil, nil, nil)
	})

	t.Run("ítem de venta sin precio es aceptado (precio a consultar)", func(t *testing.T) {
		mustExec(t, handle, insert,
			uuidLike(4), kindProducto, "Repuesto", "", nil, nil, nil, nil, nil)
	})

	t.Run("kind fuera del vocabulario es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert,
			uuidLike(5), "otro", "Algo", "", nil, nil, nil, nil, nil)
	})

	t.Run("precio negativo es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert,
			uuidLike(6), kindProducto, "Algo", "", nil, nil, int64(-1), nil, nil)
	})
}

// TestBusinessProfileIsSingleRow pins the pinned primary key: a second profile
// row cannot exist, and the JSON contact matrix must be a valid document.
func TestBusinessProfileIsSingleRow(t *testing.T) {
	handle := openTempDB(t)
	const insert = `INSERT INTO business_profile (id, name) VALUES (?, ?)`

	mustExec(t, handle, insert, 1, "Taller Kike")
	mustFail(t, handle, "CHECK", insert, 2, "Otra sucursal")
	mustFail(t, handle, "CHECK", `UPDATE business_profile SET social_links = ? WHERE id = 1`, "no-es-json")
	mustFail(t, handle, "CHECK", `UPDATE business_profile SET lat = ? WHERE id = 1`, 91.0)
	mustExec(t, handle, `UPDATE business_profile SET social_links = ?, lat = ?, lng = ? WHERE id = 1`,
		`{"instagram":"https://instagram.com/taller"}`, -34.6, -58.4)
}

// TestTicketEventsInvariants pins the audit row: a ticket event always carries
// a non-empty actor and kind and a parseable JSON payload.
func TestTicketEventsInvariants(t *testing.T) {
	handle := openTempDB(t)

	clientID, ticketID := uuidLike(10), uuidLike(11)
	mustExec(t, handle, `INSERT INTO clients (id, phone) VALUES (?, ?)`, clientID, "+5491100000010")
	mustExec(t, handle, `INSERT INTO tickets (id, ticket_type_id, client_id) VALUES (?, ?, ?)`,
		ticketID, TicketTypeConsultaID, clientID)

	// The initial state of a ticket is the seeded one, without an explicit value.
	if got := queryValue(t, handle, `SELECT state FROM tickets WHERE id = ?`, ticketID); got != TicketStateInitial {
		t.Fatalf("estado inicial = %q, se esperaba %q", got, TicketStateInitial)
	}

	mustExec(t, handle, `INSERT INTO ticket_events (ticket_id, actor, kind, payload) VALUES (?, ?, ?, ?)`,
		ticketID, "system", "creado", `{"motivo":"consulta"}`)

	mustFail(t, handle, "CHECK",
		`INSERT INTO ticket_events (ticket_id, actor, kind) VALUES (?, ?, ?)`, "revisar", ticketID, "", "nota")
	mustFail(t, handle, "CHECK",
		`INSERT INTO ticket_events (ticket_id, actor, kind, payload) VALUES (?, ?, ?, ?)`, "json_valid", ticketID, "+5491100000010", "nota", "{")
	mustFail(t, handle, "FOREIGN KEY",
		`INSERT INTO ticket_events (ticket_id, actor, kind) VALUES (?, ?, ?)`, "FOREIGN KEY", uuidLike(12), "system", "nota")

	// PII masking is the writer's job (T8); the column stores what it is given.
	mustExec(t, handle, `INSERT INTO ticket_events (ticket_id, actor, kind, payload) VALUES (?, ?, ?, ?)`,
		ticketID, "+5491100000010", "nota", `{"texto":"consulta"}`)
	if got := queryValue(t, handle, `SELECT COUNT(*) FROM ticket_events`); got != "2" {
		t.Fatalf("eventos = %s, se esperaban 2", got)
	}
}

// TestDefaultTimestamps pins the timestamp representation: ISO-8601 UTC with a
// trailing Z, so ordering in SQL and parsing in Go agree.
func TestDefaultTimestamps(t *testing.T) {
	handle := openTempDB(t)

	mustExec(t, handle, `INSERT INTO clients (id) VALUES (?)`, uuidLike(20))
	row := handle.QueryRow(`SELECT created_at, updated_at FROM clients WHERE id = ?`, uuidLike(20))

	var createdAt, updatedAt string
	if err := row.Scan(&createdAt, &updatedAt); err != nil {
		t.Fatalf("leer timestamps: %v", err)
	}
	for name, value := range map[string]string{"created_at": createdAt, "updated_at": updatedAt} {
		if !looksLikeTimestamp(value) {
			t.Errorf("%s = %q, se esperaba ISO-8601 UTC con 'Z'", name, value)
		}
	}
}

// TestIdentifierUniqueness pins the two uniqueness promises the resolver
// relies on to answer "0 o 1, nunca ambiguo" (PRD §3.7): e-mail is UNIQUE
// case-insensitively in both tables, phone is UNIQUE verbatim, and a NULL
// natural identifier never collides with another NULL (an e-mail-first and a
// phone-first client must both be storable).
func TestIdentifierUniqueness(t *testing.T) {
	handle := openTempDB(t)

	mustExec(t, handle, `INSERT INTO accounts (id, email, role, phone) VALUES (?, ?, ?, ?)`,
		uuidLike(40), "Owner@Example.com", "owner", "+5491100000040")
	mustFail(t, handle, "UNIQUE", `INSERT INTO accounts (id, email, role) VALUES (?, ?, ?)`,
		uuidLike(41), "owner@example.com", "admin")
	mustFail(t, handle, "UNIQUE", `INSERT INTO accounts (id, email, role, phone) VALUES (?, ?, ?, ?)`,
		uuidLike(42), "otro@example.com", "staff", "+5491100000040")

	mustExec(t, handle, `INSERT INTO clients (id, email) VALUES (?, ?)`, uuidLike(43), "Cliente@Example.com")
	mustFail(t, handle, "UNIQUE", `INSERT INTO clients (id, email) VALUES (?, ?)`,
		uuidLike(44), "cliente@example.com")
	mustFail(t, handle, "UNIQUE", `INSERT INTO clients (id, email) VALUES (?, ?)`,
		uuidLike(45), "CLIENTE@EXAMPLE.COM")

	// NULL identifiers are distinct from each other: both registration paths of
	// RF3 must be able to coexist.
	mustExec(t, handle, `INSERT INTO clients (id) VALUES (?)`, uuidLike(46))
	mustExec(t, handle, `INSERT INTO clients (id, phone) VALUES (?, ?)`, uuidLike(47), "+5491100000047")
	mustFail(t, handle, "UNIQUE", `INSERT INTO clients (id, phone) VALUES (?, ?)`,
		uuidLike(48), "+5491100000047")
}

// --- F3: bookings on bookable staff (migration 6, RF10) ---------------------

// staffFixture inserts one internal staff account and one client and returns
// their identifiers, so the booking fixtures of this file share one seed.
func staffFixture(t *testing.T, handle *sql.DB, base int) (accountID, clientID string) {
	t.Helper()
	accountID, clientID = uuidLike(base), uuidLike(base+1)
	mustExec(t, handle, `INSERT INTO accounts (id, email, role) VALUES (?, ?, ?)`,
		accountID, fmt.Sprintf("staff%d@example.com", base), "staff")
	mustExec(t, handle, `INSERT INTO clients (id, phone) VALUES (?, ?)`,
		clientID, fmt.Sprintf("+5491100%06d", base))
	return accountID, clientID
}

// TestScheduleInvariants pins the RF10 weekly availability: the weekday
// numbering (0 = domingo, the same order time.Weekday uses), the minute window
// of one day (0 inclusive, 1440 exclusive as a start and inclusive as an end,
// so "hasta las 24:00" is storable) and the uniqueness of the
// (account, weekday, start) triple that makes one opening time one row.
func TestScheduleInvariants(t *testing.T) {
	handle := openTempDB(t)
	accountID, _ := staffFixture(t, handle, 600)

	const insert = `INSERT INTO schedules (account_id, weekday, start_min, end_min) VALUES (?, ?, ?, ?)`

	t.Run("horario de lunes 9-13 es aceptado", func(t *testing.T) {
		mustExec(t, handle, insert, accountID, 1, 540, 780)
	})

	t.Run("ventana que termina a las 24:00 es aceptada", func(t *testing.T) {
		mustExec(t, handle, insert, accountID, 0, 0, 1440)
	})

	t.Run("weekday fuera de domingo-sábado es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, accountID, 7, 540, 780)
		mustFail(t, handle, "CHECK", insert, accountID, -1, 540, 780)
	})

	t.Run("inicio a las 24:00 es rechazado (no cabe en el día)", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, accountID, 2, 1440, 1440)
		mustFail(t, handle, "CHECK", insert, accountID, 2, -1, 780)
	})

	t.Run("fin anterior o igual al inicio es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, accountID, 3, 780, 780)
		mustFail(t, handle, "CHECK", insert, accountID, 3, 780, 540)
	})

	t.Run("fin de más de un día es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, accountID, 4, 0, 1441)
	})

	t.Run("mismo día y misma hora de inicio es rechazado (la terna es única)", func(t *testing.T) {
		mustFail(t, handle, "UNIQUE", insert, accountID, 1, 540, 900)
	})

	t.Run("cuenta inexistente es rechazada (FOREIGN KEY)", func(t *testing.T) {
		mustFail(t, handle, "FOREIGN KEY", insert, uuidLike(690), 1, 540, 780)
	})

	t.Run("borrar la cuenta borra su horario", func(t *testing.T) {
		mustExec(t, handle, `DELETE FROM accounts WHERE id = ?`, accountID)
		if got := queryValue(t, handle, `SELECT COUNT(*) FROM schedules`); got != "0" {
			t.Fatalf("horarios tras borrar la cuenta = %s, se esperaba 0 (ON DELETE CASCADE)", got)
		}
	})
}

// TestHoursExceptionInvariants pins the RF10 exceptions in both directions: a
// bloqueo closes a range the weekly schedule opened, an extra abre one it did
// not cover, a bloqueo may cover a whole day (both minutes NULL) and an extra
// may not (an extra with no window opens nothing), and the date columns carry
// the YYYY-MM-DD shape a range comparison relies on.
func TestHoursExceptionInvariants(t *testing.T) {
	handle := openTempDB(t)
	accountID, _ := staffFixture(t, handle, 620)

	const insert = `
INSERT INTO hours_exceptions (id, account_id, kind, start_date, end_date, start_min, end_min)
VALUES (?, ?, ?, ?, ?, ?, ?)`

	t.Run("bloqueo de día completo es aceptado", func(t *testing.T) {
		mustExec(t, handle, insert, uuidLike(621), accountID, "bloqueo", "2026-12-25", "2026-12-25", nil, nil)
	})

	t.Run("bloqueo de un rango de varios días es aceptado", func(t *testing.T) {
		mustExec(t, handle, insert, uuidLike(622), accountID, "bloqueo", "2026-12-24", "2026-12-31", nil, nil)
	})

	t.Run("ventana extra con horario es aceptada", func(t *testing.T) {
		mustExec(t, handle, insert, uuidLike(623), accountID, "extra", "2026-12-05", "2026-12-05", 600, 840)
	})

	t.Run("ventana extra de día completo es rechazada (una extra necesita horario)", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(624), accountID, "extra", "2026-12-06", "2026-12-06", nil, nil)
	})

	t.Run("bloqueo con solo una de las dos horas es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(625), accountID, "bloqueo", "2026-12-07", "2026-12-07", 600, nil)
		mustFail(t, handle, "CHECK", insert, uuidLike(626), accountID, "bloqueo", "2026-12-07", "2026-12-07", nil, 840)
	})

	t.Run("kind fuera de bloqueo/extra es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(627), accountID, "feriado", "2026-12-08", "2026-12-08", 600, 840)
	})

	t.Run("fecha con forma distinta a YYYY-MM-DD es rechazada", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(628), accountID, "bloqueo", "2026-1-5", "2026-01-05", nil, nil)
		mustFail(t, handle, "CHECK", insert, uuidLike(629), accountID, "bloqueo", "2026-01-05", "05/01/2026", nil, nil)
	})

	t.Run("fin anterior al inicio del rango es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(630), accountID, "bloqueo", "2026-12-10", "2026-12-09", nil, nil)
	})

	t.Run("rango de minutos invertido o igual es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(631), accountID, "extra", "2026-12-11", "2026-12-11", 840, 840)
		mustFail(t, handle, "CHECK", insert, uuidLike(632), accountID, "extra", "2026-12-11", "2026-12-11", 840, 600)
	})

	t.Run("horario fuera de un día es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(633), accountID, "extra", "2026-12-12", "2026-12-12", 600, 1441)
		mustFail(t, handle, "CHECK", insert, uuidLike(634), accountID, "extra", "2026-12-12", "2026-12-12", -1, 600)
	})

	t.Run("cuenta inexistente es rechazada (FOREIGN KEY)", func(t *testing.T) {
		mustFail(t, handle, "FOREIGN KEY", insert, uuidLike(635), uuidLike(636), "bloqueo", "2026-12-13", "2026-12-13", nil, nil)
	})

	t.Run("el índice de excepciones por cuenta y fecha existe", func(t *testing.T) {
		if got := queryValue(t, handle,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`,
			"hours_exceptions_account_date_idx"); got != "1" {
			t.Fatalf("falta el índice de excepciones por cuenta y fecha (count=%s)", got)
		}
	})

	t.Run("borrar la cuenta borra sus excepciones", func(t *testing.T) {
		mustExec(t, handle, `DELETE FROM accounts WHERE id = ?`, accountID)
		if got := queryValue(t, handle, `SELECT COUNT(*) FROM hours_exceptions`); got != "0" {
			t.Fatalf("excepciones tras borrar la cuenta = %s, se esperaba 0 (ON DELETE CASCADE)", got)
		}
	})
}

// TestBookingInvariants pins the RF10 booking row at the file level: the two
// closed vocabularies (kind, state), the window order (an appointment that ends
// where it starts is not an appointment), the address rule per class (mandatory
// for domicilio/delivery, forbidden for the in-house service), the frozen
// coordinates (only with an address, and as a pair) and the reference
// semantics (the booking survives the loss of its context item and of nothing
// else).
func TestBookingInvariants(t *testing.T) {
	handle := openTempDB(t)
	accountID, clientID := staffFixture(t, handle, 640)
	itemID := uuidLike(650)
	mustExec(t, handle, `INSERT INTO catalog_items (id, kind, name, duration_min) VALUES (?, ?, ?, ?)`,
		itemID, kindServicio, "Visita técnica", int64(45))

	const insert = `
INSERT INTO bookings (id, client_id, account_id, kind, starts_at, ends_at, state, address, lat, lng, catalog_item_id, notes)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	const startsAt = "2026-12-01T10:00:00.000Z"

	t.Run("servicio sin dirección es aceptado y nace activa", func(t *testing.T) {
		mustExec(t, handle, insert, uuidLike(651), clientID, accountID, kindServicio,
			startsAt, "2026-12-01T10:30:00.000Z", "activa", nil, nil, nil, nil, nil)
		if got := queryValue(t, handle, `SELECT state FROM bookings WHERE id = ?`, uuidLike(651)); got != "activa" {
			t.Fatalf("estado inicial = %q, se esperaba activa", got)
		}
	})

	t.Run("domicilio con dirección y coordenadas congeladas es aceptado", func(t *testing.T) {
		mustExec(t, handle, insert, uuidLike(652), clientID, accountID, "domicilio",
			"2026-12-01T11:00:00.000Z", "2026-12-01T12:00:00.000Z", "activa",
			"Av. Siempreviva 742", -34.6, -58.4, nil, "timbre roto")
	})

	t.Run("delivery con dirección e ítem de contexto es aceptado", func(t *testing.T) {
		mustExec(t, handle, insert, uuidLike(653), clientID, accountID, "delivery",
			"2026-12-01T15:00:00.000Z", "2026-12-01T16:00:00.000Z", "activa",
			"Av. Siempreviva 742", nil, nil, itemID, nil)
	})

	t.Run("kind fuera de servicio/domicilio/delivery es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(654), clientID, accountID, "visita",
			startsAt, "2026-12-01T10:30:00.000Z", "activa", nil, nil, nil, nil, nil)
	})

	t.Run("state fuera de activa/cancelada/reprogramada es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(655), clientID, accountID, kindServicio,
			startsAt, "2026-12-01T10:30:00.000Z", "olvidada", nil, nil, nil, nil, nil)
	})

	t.Run("fin igual o anterior al inicio es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(656), clientID, accountID, kindServicio,
			startsAt, startsAt, "activa", nil, nil, nil, nil, nil)
		mustFail(t, handle, "CHECK", insert, uuidLike(657), clientID, accountID, kindServicio,
			"2026-12-01T11:00:00.000Z", startsAt, "activa", nil, nil, nil, nil, nil)
	})

	t.Run("domicilio o delivery sin dirección es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(658), clientID, accountID, "domicilio",
			startsAt, "2026-12-01T11:00:00.000Z", "activa", nil, nil, nil, nil, nil)
		mustFail(t, handle, "CHECK", insert, uuidLike(659), clientID, accountID, "delivery",
			startsAt, "2026-12-01T11:00:00.000Z", "activa", "   ", nil, nil, itemID, nil)
	})

	t.Run("servicio con dirección es rechazado (es presencial)", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(660), clientID, accountID, kindServicio,
			startsAt, "2026-12-01T10:30:00.000Z", "activa", "Av. Siempreviva 742", nil, nil, nil, nil)
	})

	t.Run("coordenadas sin dirección son rechazadas", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(661), clientID, accountID, kindServicio,
			startsAt, "2026-12-01T10:30:00.000Z", "activa", nil, -34.6, -58.4, nil, nil)
	})

	t.Run("coordenadas desparejadas son rechazadas", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(662), clientID, accountID, "domicilio",
			startsAt, "2026-12-01T11:00:00.000Z", "activa", "Av. Siempreviva 742", -34.6, nil, nil, nil)
	})

	t.Run("coordenadas fuera de rango son rechazadas", func(t *testing.T) {
		mustFail(t, handle, "CHECK", insert, uuidLike(663), clientID, accountID, "domicilio",
			startsAt, "2026-12-01T11:00:00.000Z", "activa", "Av. Siempreviva 742", 91.0, -58.4, nil, nil)
		mustFail(t, handle, "CHECK", insert, uuidLike(664), clientID, accountID, "domicilio",
			startsAt, "2026-12-01T11:00:00.000Z", "activa", "Av. Siempreviva 742", -34.6, 181.0, nil, nil)
	})

	t.Run("cliente, staff o ítem inexistentes son rechazados (FOREIGN KEY)", func(t *testing.T) {
		mustFail(t, handle, "FOREIGN KEY", insert, uuidLike(665), uuidLike(666), accountID, kindServicio,
			startsAt, "2026-12-01T10:30:00.000Z", "activa", nil, nil, nil, nil, nil)
		mustFail(t, handle, "FOREIGN KEY", insert, uuidLike(667), clientID, uuidLike(668), kindServicio,
			startsAt, "2026-12-01T10:30:00.000Z", "activa", nil, nil, nil, nil, nil)
		mustFail(t, handle, "FOREIGN KEY", insert, uuidLike(669), clientID, accountID, kindServicio,
			startsAt, "2026-12-01T10:30:00.000Z", "activa", nil, nil, nil, uuidLike(670), nil)
	})

	t.Run("borrar el ítem de contexto deja la reserva sin ítem", func(t *testing.T) {
		mustExec(t, handle, `DELETE FROM catalog_items WHERE id = ?`, itemID)
		if got := queryValue(t, handle,
			`SELECT COUNT(*) FROM bookings WHERE id = ? AND catalog_item_id IS NULL`, uuidLike(653)); got != "1" {
			t.Fatalf("la reserva no sobrevivió a su ítem de contexto con catalog_item_id NULL (count=%s)", got)
		}
	})

	t.Run("borrar un cliente con reservas es rechazado (RESTRICT)", func(t *testing.T) {
		mustFail(t, handle, "FOREIGN KEY", `DELETE FROM clients WHERE id = ?`, clientID)
	})

	t.Run("los índices de agenda, cliente y estado existen", func(t *testing.T) {
		for _, index := range []string{
			"bookings_account_start_idx", "bookings_client_idx", "bookings_state_idx",
		} {
			if got := queryValue(t, handle,
				`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, index); got != "1" {
				t.Fatalf("falta el índice %q del cálculo de slots", index)
			}
		}
	})
}

// TestBusinessProfileKindMinutes pins the RF10 per-class defaults: the three
// nullable minute columns are the default duration of each appointment class
// (a missing value is a class the business did not configure, never "zero
// minutes"), and default_delivery_min is kept as the compatibility alias of
// delivery_min.
func TestBusinessProfileKindMinutes(t *testing.T) {
	handle := openTempDB(t)
	mustExec(t, handle, `INSERT INTO business_profile (id, name) VALUES (?, ?)`, 1, "Taller Kike")

	if got := queryValue(t, handle, `
SELECT COUNT(*) FROM business_profile
WHERE service_min IS NULL AND onsite_min IS NULL AND delivery_min IS NULL AND default_delivery_min IS NULL`); got != "1" {
		t.Fatalf("las duraciones por clase deben nacer NULL (sin configurar), count=%s", got)
	}

	t.Run("duraciones válidas son aceptadas", func(t *testing.T) {
		mustExec(t, handle, `
UPDATE business_profile SET service_min = ?, onsite_min = ?, delivery_min = ? WHERE id = 1`, 30, 90, 45)
		if got := queryValue(t, handle, `SELECT service_min FROM business_profile WHERE id = 1`); got != "30" {
			t.Fatalf("service_min = %q, se esperaba 30", got)
		}
	})

	t.Run("duración de cero o negativa es rechazada", func(t *testing.T) {
		mustFail(t, handle, "CHECK", `UPDATE business_profile SET service_min = ? WHERE id = 1`, 0)
		mustFail(t, handle, "CHECK", `UPDATE business_profile SET onsite_min = ? WHERE id = 1`, -5)
	})

	t.Run("duración de más de un día es rechazada", func(t *testing.T) {
		mustFail(t, handle, "CHECK", `UPDATE business_profile SET delivery_min = ? WHERE id = 1`, 1441)
	})

	t.Run("el alias de delivery acepta su propio valor", func(t *testing.T) {
		mustExec(t, handle, `UPDATE business_profile SET default_delivery_min = ? WHERE id = 1`, 60)
		if got := queryValue(t, handle, `SELECT default_delivery_min FROM business_profile WHERE id = 1`); got != "60" {
			t.Fatalf("default_delivery_min = %q, se esperaba 60", got)
		}
	})
}

// TestBookableStaffColumns pins the two accounts columns migration 6 adds
// (RF10: "staff con `is_bookable` tiene horarios semanales, excepciones y
// `buffer_min` opcional"). The flag is not nullable and defaults to "not
// bookable", so an account that predates the feature has an answer and cannot
// appear on an agenda by accident; the buffer distinguishes "not configured"
// (NULL) from "configured as zero" (0).
func TestBookableStaffColumns(t *testing.T) {
	handle := openTempDB(t)

	t.Run("una cuenta nace no agendable y sin buffer", func(t *testing.T) {
		mustExec(t, handle, `INSERT INTO accounts (id, email, role) VALUES (?, ?, ?)`,
			uuidLike(680), "nuevo@example.com", "staff")
		if got := queryValue(t, handle, `SELECT is_bookable FROM accounts WHERE id = ?`, uuidLike(680)); got != "0" {
			t.Fatalf("is_bookable inicial = %s, se esperaba 0 (fail-closed)", got)
		}
		if got := queryValue(t, handle,
			`SELECT COUNT(*) FROM accounts WHERE id = ? AND buffer_min IS NULL`, uuidLike(680)); got != "1" {
			t.Fatalf("buffer_min inicial debe ser NULL (sin buffer), count=%s", got)
		}
	})

	t.Run("is_bookable acepta 0 y 1", func(t *testing.T) {
		mustExec(t, handle, `UPDATE accounts SET is_bookable = ? WHERE id = ?`, 1, uuidLike(680))
		mustExec(t, handle, `UPDATE accounts SET is_bookable = ? WHERE id = ?`, 0, uuidLike(680))
	})

	t.Run("is_bookable fuera de 0/1 es rechazado", func(t *testing.T) {
		for _, invalid := range []int{2, -1} {
			mustFail(t, handle, "CHECK", `UPDATE accounts SET is_bookable = ? WHERE id = ?`, invalid, uuidLike(680))
		}
	})

	t.Run("buffer_min acepta NULL, 0 y 1440", func(t *testing.T) {
		mustExec(t, handle, `UPDATE accounts SET buffer_min = ? WHERE id = ?`, 0, uuidLike(680))
		mustExec(t, handle, `UPDATE accounts SET buffer_min = ? WHERE id = ?`, 1440, uuidLike(680))
		mustExec(t, handle, `UPDATE accounts SET buffer_min = ? WHERE id = ?`, nil, uuidLike(680))
	})

	t.Run("buffer_min fuera de rango es rechazado", func(t *testing.T) {
		for _, invalid := range []int{-1, 1441} {
			mustFail(t, handle, "CHECK", `UPDATE accounts SET buffer_min = ? WHERE id = ?`, invalid, uuidLike(680))
		}
	})
}

// TestBusinessTimezoneColumn pins the migration-7 column of the business
// configuration (RF10, T4a): the timezone is a nullable business datum, so NULL
// is "the business never configured it" — never UTC and never a zero value — and
// UTC itself is a legal zone that must remain distinguishable from unset.
//
// The bound is 64 characters. Every IANA name is far shorter (the longest in the
// tz database is 32), so 64 is headroom against typos and junk, not a
// vocabulary: the real validation is time.LoadLocation in the adapter.
func TestBusinessTimezoneColumn(t *testing.T) {
	handle := openTempDB(t)
	mustExec(t, handle, `INSERT INTO business_profile (id, name) VALUES (?, ?)`, 1, "Taller Kike")

	t.Run("nace NULL, que es 'sin configurar'", func(t *testing.T) {
		if got := queryValue(t, handle,
			`SELECT COUNT(*) FROM business_profile WHERE id = 1 AND timezone IS NULL`); got != "1" {
			t.Fatalf("timezone debe nacer NULL (sin configurar), count=%s", got)
		}
	})

	t.Run("acepta un nombre IANA", func(t *testing.T) {
		mustExec(t, handle, `UPDATE business_profile SET timezone = ? WHERE id = 1`,
			"America/Argentina/Buenos_Aires")
		if got := queryValue(t, handle, `SELECT timezone FROM business_profile WHERE id = 1`); got != "America/Argentina/Buenos_Aires" {
			t.Fatalf("timezone = %q, se esperaba el nombre IANA guardado", got)
		}
	})

	t.Run("UTC es legal y distinto de NULL", func(t *testing.T) {
		mustExec(t, handle, `UPDATE business_profile SET timezone = ? WHERE id = 1`, "UTC")
		if got := queryValue(t, handle,
			`SELECT COUNT(*) FROM business_profile WHERE id = 1 AND timezone = 'UTC'`); got != "1" {
			t.Fatalf("UTC debe ser almacenable y distinguible de NULL, count=%s", got)
		}
	})

	t.Run("vacío, en blanco o con espacios alrededor es rechazado", func(t *testing.T) {
		for _, invalid := range []string{
			"", " ", "   ", "\t", "\n",
			" America/Argentina/Buenos_Aires", "America/Argentina/Buenos_Aires ",
		} {
			mustFail(t, handle, "CHECK", `UPDATE business_profile SET timezone = ? WHERE id = 1`, invalid)
		}
	})

	t.Run("más largo que el límite es rechazado", func(t *testing.T) {
		mustFail(t, handle, "CHECK", `UPDATE business_profile SET timezone = ? WHERE id = 1`,
			strings.Repeat("a", 65))
	})
}

// TestClientAddressColumns pins the migration-8 columns of `clients` (RF10, T7):
// the place a client shared over WhatsApp, which the booking pre-fill reads.
// They mirror the invariants the bookings row already enforces — the coordinates
// travel as a pair, inside their ranges, and only with an address — and NULL is
// "the client never shared one", never a zero coordinate (0,0 is the Gulf of
// Guinea, a real place nobody meant).
func TestClientAddressColumns(t *testing.T) {
	handle := openTempDB(t)
	clientID := uuidLike(810)
	mustExec(t, handle, `INSERT INTO clients (id, phone) VALUES (?, ?)`, clientID, "+5491100000810")

	t.Run("nacen NULL: el cliente no compartió dirección", func(t *testing.T) {
		if got := queryValue(t, handle, `
SELECT COUNT(*) FROM clients
WHERE id = ? AND default_address IS NULL AND default_lat IS NULL AND default_lng IS NULL`, clientID); got != "1" {
			t.Fatalf("la dirección debe nacer NULL (el cliente no la compartió), count=%s", got)
		}
	})

	t.Run("acepta dirección y coordenadas juntas", func(t *testing.T) {
		mustExec(t, handle, `
UPDATE clients SET default_address = ?, default_lat = ?, default_lng = ? WHERE id = ?`,
			"Av. Siempreviva 742", -34.6037, -58.3816, clientID)
	})

	t.Run("acepta dirección sin coordenadas", func(t *testing.T) {
		mustExec(t, handle, `
UPDATE clients SET default_address = ?, default_lat = NULL, default_lng = NULL WHERE id = ?`,
			"Av. Siempreviva 742", clientID)
	})

	t.Run("una coordenada sola es rechazada", func(t *testing.T) {
		mustFail(t, handle, "CHECK", `UPDATE clients SET default_lat = ? WHERE id = ?`, -34.6037, clientID)
		mustFail(t, handle, "CHECK", `UPDATE clients SET default_lng = ? WHERE id = ?`, -58.3816, clientID)
	})

	t.Run("coordenadas fuera de rango son rechazadas", func(t *testing.T) {
		mustFail(t, handle, "CHECK", `
UPDATE clients SET default_lat = ?, default_lng = ? WHERE id = ?`, 91.0, -58.3816, clientID)
		mustFail(t, handle, "CHECK", `
UPDATE clients SET default_lat = ?, default_lng = ? WHERE id = ?`, -34.6037, 181.0, clientID)
	})

	t.Run("coordenadas sin dirección son rechazadas", func(t *testing.T) {
		mustExec(t, handle, `UPDATE clients SET default_address = NULL WHERE id = ?`, clientID)
		mustFail(t, handle, "CHECK", `
UPDATE clients SET default_lat = ?, default_lng = ? WHERE id = ?`, -34.6037, -58.3816, clientID)
		mustFail(t, handle, "CHECK", `
UPDATE clients SET default_address = ?, default_lat = ?, default_lng = ? WHERE id = ?`,
			"  ", -34.6037, -58.3816, clientID)
	})
}
