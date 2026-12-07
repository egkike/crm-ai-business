package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/mcp"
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

// mcpEnvelope is the JSON-RPC reply the composition's handler produces.
type mcpEnvelope struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int64           `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	} `json:"error"`
}

// dataCode decodes error.data.code of a failed call.
func (e mcpEnvelope) dataCode(t *testing.T) string {
	t.Helper()
	if e.Error == nil || len(e.Error.Data) == 0 {
		return ""
	}
	var data struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(e.Error.Data, &data); err != nil {
		t.Fatalf("error.data no es JSON: %v (%s)", err, e.Error.Data)
	}
	return data.Code
}

// postMCP sends one JSON-RPC message through the COMPOSED handler, exactly as a gateway
// would: the identity travels in the header, never in the payload.
func postMCP(t *testing.T, handler http.Handler, callerID, body string) mcpEnvelope {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if callerID != "" {
		req.Header.Set(mcp.CallerIDHeader, callerID)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /mcp = %d, se espera 200 (cuerpo: %s)", rec.Code, rec.Body.String())
	}
	var envelope mcpEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("la respuesta no es JSON-RPC: %v (cuerpo: %s)", err, rec.Body.String())
	}
	return envelope
}

// callComposedTool posts a tools/call for name with the given raw arguments.
func callComposedTool(t *testing.T, handler http.Handler, callerID, name, arguments string) mcpEnvelope {
	t.Helper()

	return postMCP(t, handler, callerID,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"`+name+`","arguments":`+arguments+`}}`)
}

// The identifiers of the composed booking surface. The phone is the fake shape the rest of
// the suite uses (never a real identifier: the CI forbidden-identifiers scan covers the
// tracked tree).
const (
	composedOwnerPhone = "+5491100000001"
	composedOwnerID    = "11111111-1111-4111-8111-111111111111"
	composedStaffID    = "22222222-2222-4222-8222-222222222222"
	composedStaffPhone = "+5491100000002"
)

// seedBookingSurface creates the migrated file at path with the profile row (business zone
// and service_min when timezone is set) and one bookable staff account whose weekly
// schedule covers every day, so an availability query built from "now" always has
// something to offer.
func seedBookingSurface(t *testing.T, path, timezone string) {
	t.Helper()

	handle, err := db.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("db.Open(%q) error inesperado: %v", path, err)
	}
	defer func() {
		if err := handle.Close(); err != nil {
			t.Fatalf("cerrar la base sembrada: %v", err)
		}
	}()

	if timezone != "" {
		if _, err := handle.Exec(
			`INSERT INTO business_profile (id, name, timezone, service_min) VALUES (1, ?, ?, 30)`,
			"Taller Kike", timezone); err != nil {
			t.Fatalf("sembrar el perfil con zona %q: %v", timezone, err)
		}
	}
	for _, account := range []struct{ id, phone, role string }{
		{composedOwnerID, composedOwnerPhone, "owner"},
		{composedStaffID, composedStaffPhone, "staff"},
	} {
		if _, err := handle.Exec(
			`INSERT INTO accounts (id, phone, email, role, is_active, display_name, is_bookable)
			 VALUES (?, ?, ?, ?, 1, ?, 1)`,
			account.id, account.phone, account.id+"@ejemplo.com", account.role, account.role); err != nil {
			t.Fatalf("sembrar la cuenta %s: %v", account.role, err)
		}
	}
	for weekday := 0; weekday <= 6; weekday++ {
		if _, err := handle.Exec(
			`INSERT INTO schedules (account_id, weekday, start_min, end_min) VALUES (?, ?, 0, 1440)`,
			composedStaffID, weekday); err != nil {
			t.Fatalf("sembrar el horario del día %d: %v", weekday, err)
		}
	}
}

// TestComposedBookingToolsRejectWithoutABusinessTimezone pins T4b's half of T4a's
// contract on the REAL composition: a server with no business zone still starts, and the
// booking tools answer ONE Spanish semantic error naming the missing configuration —
// never a panic, never a nil dereference, never the generic internal error.
//
// Both shapes of "no usable zone" are pinned: a business that never configured one, and a
// stored name this binary cannot load.
func TestComposedBookingToolsRejectWithoutABusinessTimezone(t *testing.T) {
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
			seedBookingSurface(t, path, tc.timezone)
			t.Setenv(db.EnvPath, path)

			composed, err := buildMCPHandler(60 * time.Second)
			if err != nil {
				t.Fatalf("buildMCPHandler() = %v; la zona horaria del negocio no debe rehusar el arranque", err)
			}

			response := callComposedTool(t, composed.handler, composedOwnerPhone, "get_availability",
				`{"kind":"servicio","staff_id":"`+composedStaffID+`"}`)
			if response.Error == nil {
				t.Fatalf("get_availability sin zona = nil error; se esperaba el rechazo semántico")
			}
			if response.Error.Code != -32002 {
				t.Fatalf("code = %d, se esperaba -32002 (rechazo semántico)", response.Error.Code)
			}
			if code := response.dataCode(t); code != "business_timezone_missing" {
				t.Fatalf("data.code = %q, se esperaba business_timezone_missing", code)
			}
			if !strings.Contains(response.Error.Message, "setup --timezone") {
				t.Fatalf("mensaje = %q, debe nombrar la configuración que falta y su remedio", response.Error.Message)
			}
		})
	}
}

// TestComposedBookingToolsServeWithAConfiguredTimezone pins the other half: once the
// business configured its zone, the same composed server answers availability with real
// slots. The schedule covers every day of the week, so the window the tool derives from
// "now" always has something to offer and the test does not depend on the calendar.
func TestComposedBookingToolsServeWithAConfiguredTimezone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wiring.db")
	seedBookingSurface(t, path, "America/Argentina/Buenos_Aires")
	t.Setenv(db.EnvPath, path)

	composed, err := buildMCPHandler(60 * time.Second)
	if err != nil {
		t.Fatalf("buildMCPHandler() = %v", err)
	}

	list := postMCP(t, composed.handler, composedOwnerPhone, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	if list.Error != nil {
		t.Fatalf("tools/list = %+v", list.Error)
	}
	var tools struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(list.Result, &tools); err != nil {
		t.Fatalf("tools/list ilegible: %v (%s)", err, list.Result)
	}
	announced := make(map[string]bool, len(tools.Tools))
	for _, tool := range tools.Tools {
		announced[tool.Name] = true
	}
	for _, want := range []string{"get_availability", "create_booking", "cancel_booking", "reschedule_booking", "list_agenda"} {
		if !announced[want] {
			t.Fatalf("tools/list = %v, falta %q", announced, want)
		}
	}

	response := callComposedTool(t, composed.handler, composedOwnerPhone, "get_availability",
		`{"kind":"servicio","staff_id":"`+composedStaffID+`"}`)
	if response.Error != nil {
		t.Fatalf("get_availability con zona configurada = %+v, se esperaba una respuesta", response.Error)
	}

	var result struct {
		StructuredContent struct {
			DurationMin int    `json:"duration_min"`
			From        string `json:"from"`
			To          string `json:"to"`
			Staff       []struct {
				AccountID string   `json:"account_id"`
				Slots     []string `json:"slots"`
			} `json:"staff"`
			NextSlot  string `json:"next_slot"`
			AccountID string `json:"account_id"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatalf("result ilegible: %v (%s)", err, response.Result)
	}
	availability := result.StructuredContent
	if availability.DurationMin != 30 {
		t.Fatalf("duration_min = %d, se esperaba 30 (service_min configurado)", availability.DurationMin)
	}
	if len(availability.Staff) != 1 || availability.Staff[0].AccountID != composedStaffID {
		t.Fatalf("staff = %+v, se esperaba el staff sembrado", availability.Staff)
	}
	if availability.NextSlot == "" || availability.AccountID != composedStaffID {
		t.Fatalf("próximo slot = (%q, %q), el horario cubre toda la semana y debía ofrecer horarios",
			availability.NextSlot, availability.AccountID)
	}

	// list_agenda is wired with the rest of the set: the composed server serves it for an
	// allowed role, over the real repository (no bookings seeded, so the agenda is empty but
	// the read ran), and answers the window it applied — the local midnights of
	// America/Argentina/Buenos_Aires, the zone this business configured.
	agenda := callComposedTool(t, composed.handler, composedOwnerPhone, "list_agenda",
		`{"from":"2026-03-02T00:00:00.000Z","to":"2026-03-03T00:00:00.000Z"}`)
	if agenda.Error != nil {
		t.Fatalf("list_agenda con zona configurada = %+v, se esperaba una respuesta", agenda.Error)
	}
	var agendaResult struct {
		StructuredContent struct {
			From    string            `json:"from"`
			To      string            `json:"to"`
			Entries []json.RawMessage `json:"entries"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(agenda.Result, &agendaResult); err != nil {
		t.Fatalf("result ilegible: %v (%s)", err, agenda.Result)
	}
	if agendaResult.StructuredContent.From != "2026-03-01T03:00:00.000Z" ||
		agendaResult.StructuredContent.To != "2026-03-03T03:00:00.000Z" {
		t.Fatalf("ventana de la agenda = (%q, %q), se esperaban las medianoches del negocio (UTC-3)",
			agendaResult.StructuredContent.From, agendaResult.StructuredContent.To)
	}
	if len(agendaResult.StructuredContent.Entries) != 0 {
		t.Fatalf("agenda = %d entradas, se esperaba ninguna (no hay reservas sembradas)", len(agendaResult.StructuredContent.Entries))
	}
}

// TestComposedScheduleAdminSurfaceIsOwnerOnly pins the RF10 administration surface on the
// REAL composition (T5): the four tools are announced to the owner, they work against the
// real repositories (a week with a buffer is stored and read back), and they are refused to
// the staff member whose own hours they configure — at the transport barrier, before the use
// case, and the refusal does not touch the schedule.
//
// The composed graph is the one the binary ships, which is the only place the four ports of
// usecase.ScheduleAdmin (schedule adapter, bookable-staff read, profile, buffer write) are
// wired together.
func TestComposedScheduleAdminSurfaceIsOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wiring.db")
	seedBookingSurface(t, path, "America/Argentina/Buenos_Aires")
	t.Setenv(db.EnvPath, path)

	composed, err := buildMCPHandler(60 * time.Second)
	if err != nil {
		t.Fatalf("buildMCPHandler() = %v", err)
	}

	list := postMCP(t, composed.handler, composedOwnerPhone, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	if list.Error != nil {
		t.Fatalf("tools/list = %+v", list.Error)
	}
	var tools struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(list.Result, &tools); err != nil {
		t.Fatalf("tools/list ilegible: %v (%s)", err, list.Result)
	}
	announced := make(map[string]bool, len(tools.Tools))
	for _, tool := range tools.Tools {
		announced[tool.Name] = true
	}
	for _, want := range []string{"set_staff_schedule", "add_hours_exception", "remove_hours_exception", "list_staff_schedule"} {
		if !announced[want] {
			t.Fatalf("tools/list = %v, falta %q", announced, want)
		}
	}

	// A week with a buffer, through the composed handler.
	set := callComposedTool(t, composed.handler, composedOwnerPhone, "set_staff_schedule",
		`{"staff_id":"`+composedStaffID+`","windows":[{"weekday":1,"start_min":540,"end_min":780}],"buffer_min":20}`)
	if set.Error != nil {
		t.Fatalf("set_staff_schedule = %+v, se esperaba una respuesta", set.Error)
	}
	var setResult struct {
		StructuredContent struct {
			BufferMin int `json:"buffer_min"`
			Windows   []struct {
				Weekday  int `json:"weekday"`
				StartMin int `json:"start_min"`
				EndMin   int `json:"end_min"`
			} `json:"windows"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(set.Result, &setResult); err != nil {
		t.Fatalf("result ilegible: %v (%s)", err, set.Result)
	}
	if setResult.StructuredContent.BufferMin != 20 || len(setResult.StructuredContent.Windows) != 1 {
		t.Fatalf("respuesta = %+v, se esperaba el buffer 20 y una ventana", setResult.StructuredContent)
	}

	// Read back through the composed handler: the week REPLACED the seeded one (the seed
	// covers all seven days, so one row left is only possible if the write happened).
	read := callComposedTool(t, composed.handler, composedOwnerPhone, "list_staff_schedule",
		`{"staff_id":"`+composedStaffID+`"}`)
	if read.Error != nil {
		t.Fatalf("list_staff_schedule = %+v, se esperaba una respuesta", read.Error)
	}
	var readResult struct {
		StructuredContent struct {
			BufferMin int `json:"buffer_min"`
			Windows   []struct {
				Weekday int `json:"weekday"`
			} `json:"windows"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(read.Result, &readResult); err != nil {
		t.Fatalf("result ilegible: %v (%s)", err, read.Result)
	}
	if readResult.StructuredContent.BufferMin != 20 || len(readResult.StructuredContent.Windows) != 1 {
		t.Fatalf("horario leído = %+v, se esperaba el buffer 20 y una única ventana", readResult.StructuredContent)
	}

	// The staff member whose hours those are: refused before the use case runs.
	refused := callComposedTool(t, composed.handler, composedStaffPhone, "set_staff_schedule",
		`{"staff_id":"`+composedStaffID+`","windows":[]}`)
	if refused.Error == nil || refused.Error.Code != -32000 {
		t.Fatalf("set_staff_schedule de un staff = %+v, se esperaba -32000", refused.Error)
	}
	if code := refused.dataCode(t); code != "role_not_allowed" {
		t.Fatalf("data.code = %q, se esperaba role_not_allowed", code)
	}

	after := callComposedTool(t, composed.handler, composedOwnerPhone, "list_staff_schedule",
		`{"staff_id":"`+composedStaffID+`"}`)
	if err := json.Unmarshal(after.Result, &readResult); err != nil {
		t.Fatalf("result ilegible: %v (%s)", err, after.Result)
	}
	if len(readResult.StructuredContent.Windows) != 1 {
		t.Fatalf("horario tras el intento del staff = %+v, el rechazo no debía tocarlo", readResult.StructuredContent)
	}
}

// The identifiers of the composed panel's fixture. The e-mail is the fake shape the rest of the
// suite uses (never a real identifier: the CI scan covers the tracked tree).
const (
	panelAccountID  = "99999999-9999-4999-8999-999999999999"
	panelSessionID  = "88888888-8888-4888-8888-888888888888"
	panelSessionKey = "sesion-del-panel-0123456789abcdefghijkl"
	panelEmail      = "panel@ejemplo.com"
)

// TestTheComposedPanelServesTheBoardOverTheRealRepositories pins the board's wiring at the
// composition root (F4 T4, B1).
//
// The proof has two halves. First, web.NewHandler REFUSES a panel missing any of the board's
// eight ports, so a composed app with a panel is already evidence that the eight arrived wired —
// a nil one would have failed buildMCPHandler with a Spanish message instead of returning.
// Second, the composed panel is exercised once over the REAL schema: the session resolves through
// the sessions adapter, the panel's identity read resolves the account's role from the accounts
// row, and the board read (list + count + areas) runs against the migrated file. An empty board
// is a real answer here: there are no tickets in this fixture, which is exactly what the header
// must say.
func TestTheComposedPanelServesTheBoardOverTheRealRepositories(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wiring.db")
	seedPanelSession(t, path)
	t.Setenv(db.EnvPath, path)

	composed, err := buildMCPHandler(60 * time.Second)
	if err != nil {
		t.Fatalf("buildMCPHandler() = %v; el panel se arma con el board o la composición se rehúsa", err)
	}
	if composed.panel == nil {
		t.Fatal("la composición no armó el panel")
	}

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Host = "127.0.0.1:3002"
	// The cookie name is spelled out: it is what the browser sends, not a value this test may
	// read off the panel's private constants.
	request.AddCookie(&http.Cookie{Name: "crm_panel_session", Value: panelSessionKey})
	rec := httptest.NewRecorder()

	composed.panel.ServeHTTP(rec, request)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / del panel compuesto = %d (cuerpo: %s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "board-table") {
		t.Fatalf("el panel compuesto no sirvió el board (B1): el cuerpo es\n%s", body)
	}
	if !strings.Contains(body, "0 tickets") {
		t.Fatalf("el board compuesto no muestra el conteo de su predicado: el cuerpo es\n%s", body)
	}
	if strings.Contains(body, "Tu sesión está activa") {
		t.Fatalf("el panel compuesto sigue sirviendo la página mínima que B1 reemplazó")
	}
}

// seedPanelSession creates the migrated file at path with one internal staff account and one
// active session whose token hash is the sha256 of panelSessionKey — exactly what the panel's
// authenticated read looks for.
func seedPanelSession(t *testing.T, path string) {
	t.Helper()

	handle, err := db.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("db.Open(%q) error inesperado: %v", path, err)
	}
	defer func() {
		if err := handle.Close(); err != nil {
			t.Fatalf("cerrar la base sembrada: %v", err)
		}
	}()

	if _, err := handle.Exec(
		`INSERT INTO accounts (id, email, role, is_active, display_name) VALUES (?, ?, 'staff', 1, ?)`,
		panelAccountID, panelEmail, "Panel"); err != nil {
		t.Fatalf("sembrar la cuenta del panel: %v", err)
	}

	now := time.Now().UTC()
	layout := "2006-01-02T15:04:05.000Z"
	digest := sha256.Sum256([]byte(panelSessionKey))
	if _, err := handle.Exec(
		`INSERT INTO sessions (id, account_id, token_hash, created_at, expires_at, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		panelSessionID,
		panelAccountID,
		hex.EncodeToString(digest[:]),
		now.Add(-time.Minute).Format(layout),
		now.Add(time.Hour).Format(layout),
		now.Add(-time.Second).Format(layout),
	); err != nil {
		t.Fatalf("sembrar la sesión del panel: %v", err)
	}
}
