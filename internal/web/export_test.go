package web

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
)

// This file is the per-report CSV/JSON export (odd/tasks/loyalty-alerts.md, T4, specs S3 and S7) as the
// TRANSPORT sees it: the seven slugs in both formats, the allowlist that refuses anything else BEFORE
// reading, the CSV's formula guard, RFC 4180 quoting, and the agreement with the two screens.
//
// Everything goes through httptest against the same DOUBLES the two screens' suites use (fakeDashboard,
// fakeLoyaltyReport): no SQLite is opened and no use case of the application layer runs. What the
// doubles model is the part the transport owns — the caller it resolves, the window it asks for and the
// carrier it encodes.

// buildExportPanel wires a panel over the TWO scripted reads and the role of the session's account: the
// export serves both screens, so its suite needs both.
func buildExportPanel(t *testing.T, dashboard *fakeDashboard, report *fakeLoyaltyReport, role auth.Role) *Handler {
	t.Helper()
	board := panelBoardFakes()
	board.Accounts = &stubStanding{standing: dto.AccountEligibility{
		Exists:  true,
		Role:    string(role),
		Enabled: true,
	}}
	return buildBoardPanelWith(t, Dependencies{
		Sessions: signedIn(t),
		Login:    stubLogin{},
		Lockout:  stubLockout{},
		Assets:   Assets{},
		Board:    board,
		Workflow: panelWorkflowFakes(),
		Settings: panelSettingsFakes(),
		Clients:  panelClientsFakes(),
		Reports:  &ReportsDependencies{Dashboard: dashboard},
		Loyalty:  &LoyaltyDependencies{Report: report},
	})
}

// exportPath composes the URL of one export. The slug and the format go in as they are because the cases
// of this file name them by constant, never as free text.
func exportPath(report, format string) string {
	return pathReportsExport + "?reporte=" + report + "&formato=" + format
}

// readCSV parses the body of an export with the SAME encoder it was written with: a value holding a
// comma or a quote only survives the round trip if the quoting is the correct one.
func readCSV(t *testing.T, body []byte) [][]string {
	t.Helper()
	records, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("el CSV del export no se puede parsear: %v\ncuerpo:\n%s", err, body)
	}
	return records
}

// decodeJSONObjects decodes the JSON body as objects of raw fields, which is what lets the suite assert
// the NAMES of the fields and not only the values.
func decodeJSONObjects(t *testing.T, body []byte) []map[string]json.RawMessage {
	t.Helper()
	var objects []map[string]json.RawMessage
	if err := json.Unmarshal(body, &objects); err != nil {
		t.Fatalf("el JSON del export no se puede decodificar: %v\ncuerpo:\n%s", err, body)
	}
	return objects
}

// objectKeys answers the field names of one object, sorted, so they can be compared with the expected
// list without depending on the order a map happens to iterate in.
func objectKeys(object map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// exportCase is one row of the seven-report matrix: what the file has to carry, whatever the format.
type exportCase struct {
	name string

	// report is the allowlist slug, by its constant.
	report string

	// header is the CSV header row: the SAME Spanish labels the screen's table carries, one per column
	// and not one more.
	header []string

	// rows is how many data rows the scripted carriers hold.
	rows int

	// keys are the JSON field names, sorted.
	keys []string

	// attachment is the name of the attachment without its extension: the allowlist slug and the date of
	// the double's read.
	attachment string
}

// exportCases is the whole matrix: the dashboard's four reports and the loyalty three, with the shape
// each table shows on its screen.
func exportCases() []exportCase {
	return []exportCase{
		{
			name:       "abiertos por tipo",
			report:     exportSlugOpenByType,
			header:     []string{"Tipo", "Abiertos"},
			rows:       2,
			keys:       []string{"count", "label"},
			attachment: "abiertos-por-tipo-20260309",
		},
		{
			name:       "vencidos por tipo",
			report:     exportSlugOverdueByType,
			header:     []string{"Tipo", "Vencidos"},
			rows:       1,
			keys:       []string{"count", "label"},
			attachment: "vencidos-por-tipo-20260309",
		},
		{
			name:       "vencidos por área",
			report:     exportSlugOverdueByArea,
			header:     []string{"Área", "Vencidos"},
			rows:       2,
			keys:       []string{"count", "label"},
			attachment: "vencidos-por-area-20260309",
		},
		{
			name:       "actividad semanal",
			report:     exportSlugWeekly,
			header:     []string{"Semana", "Creados", "Cerrados"},
			rows:       defaultReportWeeks,
			keys:       []string{"closed", "created", "week_start"},
			attachment: "actividad-semanal-20260309",
		},
		{
			name:       "reincidentes",
			report:     exportSlugRecurring,
			header:     []string{"Cliente", "Tickets · todo contacto", "Turnos · uso del servicio"},
			rows:       2,
			keys:       []string{"bookings", "client", "tickets"},
			attachment: "reincidentes-20260312",
		},
		{
			name:       "inactivos",
			report:     exportSlugInactive,
			header:     []string{"Cliente", "Última actividad"},
			rows:       1,
			keys:       []string{"activity_at", "client"},
			attachment: "inactivos-20260312",
		},
		{
			name:       "ranking",
			report:     exportSlugRanking,
			header:     []string{"Cliente", "Tickets · todo contacto", "Turnos · uso del servicio"},
			rows:       1,
			keys:       []string{"bookings", "client", "tickets"},
			attachment: "ranking-20260312",
		},
	}
}

// --- the matrix: seven reports by two formats ------------------------------

// TestExportServesEveryReportInBothFormats pins the whole route: each of the seven slugs answers 200 in
// both formats, with its `Content-Type`, with the attachment ONLY on CSV, with `no-store`, and with the
// shape of the table its screen draws — the header and one line per data row, with no column missing and
// none added.
func TestExportServesEveryReportInBothFormats(t *testing.T) {
	for _, tc := range exportCases() {
		t.Run(tc.name+"/csv", func(t *testing.T) {
			panel := buildExportPanel(t, scriptedDashboard(), scriptedLoyalty(), auth.RoleOwner)

			rec := get(panel, exportPath(tc.report, exportFormatCSV), "127.0.0.1:3002", boardCookies())

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d, se espera 200", exportPath(tc.report, exportFormatCSV), rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != exportCSVContentType {
				t.Fatalf("Content-Type = %q, se espera %q", got, exportCSVContentType)
			}
			want := `attachment; filename="` + tc.attachment + `.csv"`
			if got := rec.Header().Get("Content-Disposition"); got != want {
				t.Fatalf("Content-Disposition = %q, se espera %q", got, want)
			}
			if got := rec.Header().Get("Cache-Control"); got != documentsCacheControl {
				t.Fatalf("Cache-Control = %q, se espera %q", got, documentsCacheControl)
			}

			records := readCSV(t, rec.Body.Bytes())
			if len(records) != tc.rows+1 {
				t.Fatalf("el CSV tiene %d líneas, se esperan %d (encabezado + %d filas)",
					len(records), tc.rows+1, tc.rows)
			}
			if !slices.Equal(records[0], tc.header) {
				t.Fatalf("encabezado = %v, se espera %v", records[0], tc.header)
			}
			for i, record := range records {
				if len(record) != len(tc.header) {
					t.Fatalf("la línea %d tiene %d columnas, se esperan %d: %v",
						i, len(record), len(tc.header), record)
				}
			}
		})

		t.Run(tc.name+"/json", func(t *testing.T) {
			panel := buildExportPanel(t, scriptedDashboard(), scriptedLoyalty(), auth.RoleOwner)

			rec := get(panel, exportPath(tc.report, exportFormatJSON), "127.0.0.1:3002", boardCookies())

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d, se espera 200", exportPath(tc.report, exportFormatJSON), rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != exportJSONContentType {
				t.Fatalf("Content-Type = %q, se espera %q", got, exportJSONContentType)
			}
			// The JSON is read in the browser or consumed by a program: it is not an attachment.
			if got := rec.Header().Get("Content-Disposition"); got != "" {
				t.Fatalf("Content-Disposition = %q en JSON, se espera vacío", got)
			}
			if got := rec.Header().Get("Cache-Control"); got != documentsCacheControl {
				t.Fatalf("Cache-Control = %q, se espera %q", got, documentsCacheControl)
			}

			objects := decodeJSONObjects(t, rec.Body.Bytes())
			if len(objects) != tc.rows {
				t.Fatalf("el JSON tiene %d objetos, se esperan %d", len(objects), tc.rows)
			}
			for i, object := range objects {
				if keys := objectKeys(object); !slices.Equal(keys, tc.keys) {
					t.Fatalf("el objeto %d lleva los campos %v, se esperan %v", i, keys, tc.keys)
				}
			}
		})
	}
}

// --- the allowlist ---------------------------------------------------------

// TestExportRefusesEverythingOutsideTheAllowlist pins the route's two parameter rules: a `reporte` outside
// the list (or absent) and a `formato` that is neither `csv` nor `json` (or absent) are refused with a
// Spanish sentence of the panel, and NO port is called — the allowlist decides before reading.
func TestExportRefusesEverythingOutsideTheAllowlist(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		sentence string
	}{
		{
			name:     "un reporte desconocido",
			path:     pathReportsExport + "?reporte=ventas-del-mes&formato=csv",
			sentence: msgExportUnknownReport,
		},
		{
			name:     "un reporte ausente",
			path:     pathReportsExport + "?formato=csv",
			sentence: msgExportUnknownReport,
		},
		{
			// The slug is in the allowlist but the request carries something glued to it: the comparison
			// is by equality, not by prefix.
			name:     "un reporte con un sufijo",
			path:     pathReportsExport + "?reporte=ranking.csv&formato=csv",
			sentence: msgExportUnknownReport,
		},
		{
			name:     "un formato desconocido",
			path:     pathReportsExport + "?reporte=ranking&formato=xml",
			sentence: msgExportUnknownFormat,
		},
		{
			name:     "un formato ausente",
			path:     pathReportsExport + "?reporte=ranking",
			sentence: msgExportUnknownFormat,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dashboard := scriptedDashboard()
			report := scriptedLoyalty()
			panel := buildExportPanel(t, dashboard, report, auth.RoleOwner)

			rec := get(panel, tc.path, "127.0.0.1:3002", boardCookies())

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("GET %s = %d, se espera 400", tc.path, rec.Code)
			}
			if body := rec.Body.String(); !strings.Contains(body, tc.sentence) {
				t.Fatalf("el rechazo no es la sentencia del panel %q; el cuerpo es\n%s", tc.sentence, body)
			}
			if len(dashboard.queries) != 0 {
				t.Fatalf("un pedido fuera de la lista blanca leyó el tablero: %v", dashboard.queries)
			}
			if len(report.callers) != 0 {
				t.Fatalf("un pedido fuera de la lista blanca leyó la fidelización: %v", report.callers)
			}
		})
	}
}

// TestExportNeedsASession pins B1 on the new route: with no session the export answers the panel's 303,
// writes no file and reads no port.
func TestExportNeedsASession(t *testing.T) {
	dashboard := scriptedDashboard()
	report := scriptedLoyalty()
	panel := buildExportPanel(t, dashboard, report, auth.RoleOwner)

	rec := get(panel, exportPath(exportSlugOpenByType, exportFormatCSV), "127.0.0.1:3002", nil)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET %s sin sesión = %d, se espera 303", pathReportsExport, rec.Code)
	}
	if location := rec.Header().Get("Location"); location != "/login" {
		t.Fatalf("Location = %q, se espera /login", location)
	}
	if len(dashboard.queries) != 0 || len(report.callers) != 0 {
		t.Fatalf("el export leyó sin sesión: tablero %v, fidelización %v", dashboard.queries, report.callers)
	}
}

// --- the refusal's two statuses --------------------------------------------

// TestExportGivesEachRefusalOfTheReadItsStatus pins the two branches of renderExportRefusal that a
// read can reach (AGENTS.md boundary contract 2): the role refusal of the rule that phrased it is a
// 403 and travels with its own sentence, and any other failure of the read is the panel's one 500 —
// never an empty file dressed up as "nothing happened", and never the store's text.
//
// Both cases drive the ROUTE over the same doubles the rest of this file uses: the answer comes from
// the mapping under exportRefusalStatus, so a status that drifts is caught here and not in a unit
// test of the switch.
func TestExportGivesEachRefusalOfTheReadItsStatus(t *testing.T) {
	t.Run("un rechazo de rol es el 403 de su regla", func(t *testing.T) {
		dashboard := scriptedDashboard()
		report := scriptedLoyalty()
		// The session resolves as staff: the refusal is the use case's guard, kept wired in the double
		// so the sentence and the code are the ones the rule that refused actually produced.
		panel := buildExportPanel(t, dashboard, report, auth.RoleStaff)

		rec := get(panel, exportPath(exportSlugRanking, exportFormatCSV), "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusForbidden {
			t.Fatalf("GET %s con rol staff = %d, se espera 403", exportPath(exportSlugRanking, exportFormatCSV), rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, loyaltyRoleRefusal) {
			t.Fatalf("el rechazo no es la sentencia de la regla %q; el cuerpo es\n%s", loyaltyRoleRefusal, body)
		}
		// A refused read is not a file: no attachment, no content type of an export.
		if got := rec.Header().Get("Content-Disposition"); got != "" {
			t.Fatalf("un rechazo viaja como descarga: Content-Disposition = %q", got)
		}
		if got := rec.Header().Get("Content-Type"); got == exportCSVContentType || got == exportJSONContentType {
			t.Fatalf("un rechazo viaja con el Content-Type de un export: %q", got)
		}
		// The refusal is the READ's: the rule was asked and it answered.
		if len(report.callers) != 1 || report.callers[0].Role != auth.RoleStaff {
			t.Fatalf("los callers que llegaron al caso de uso = %v, se espera uno con rol staff", report.callers)
		}
	})

	t.Run("un fallo que no es semántico es el 500 del panel", func(t *testing.T) {
		report := scriptedLoyalty()
		// The read that could not be done: not a business answer, so the person gets the panel's
		// generic sentence and the store's text never leaves the log.
		report.err = errors.New("SQLITE_BUSY: cuerpo interno del motor")
		panel := buildExportPanel(t, scriptedDashboard(), report, auth.RoleOwner)

		rec := get(panel, exportPath(exportSlugRanking, exportFormatCSV), "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET %s con el store roto = %d, se espera 500", exportPath(exportSlugRanking, exportFormatCSV), rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, msgInternal) {
			t.Fatalf("el rechazo no es el mensaje genérico del panel; el cuerpo es\n%s", body)
		}
		if strings.Contains(body, "SQLITE_BUSY") {
			t.Fatalf("el rechazo filtró el error interno; el cuerpo es\n%s", body)
		}
	})
}

// --- the formula guard -----------------------------------------------------

// TestTheFormulaGuardNeutralizesEveryTrigger covers the six ways of starting a cell that a spreadsheet
// reads as a formula, and the benign cell that has to travel untouched.
func TestTheFormulaGuardNeutralizesEveryTrigger(t *testing.T) {
	for _, lead := range []string{"=", "+", "-", "@", "\t", "\r"} {
		cell := lead + "2+2"
		if got := guardExportCell(cell); got != "'"+cell {
			t.Fatalf("la celda %q sale como %q, se espera el apóstrofo delante", cell, got)
		}
	}
	for _, benign := range []string{"consulta", "sin área", "12", ""} {
		if got := guardExportCell(benign); got != benign {
			t.Fatalf("la celda benigna %q salió tocada como %q", benign, got)
		}
	}
}

// TestExportGuardsASeededFormula pins the guard end to end: a client whose name starts with `=` — a value
// this product accepts — comes out with the leading apostrophe, and the client next to it, with an
// ordinary name, comes out as it is.
func TestExportGuardsASeededFormula(t *testing.T) {
	report := scriptedLoyalty()
	report.report.Recurring[0].DisplayName = "=SUM(A1:A9)"
	panel := buildExportPanel(t, scriptedDashboard(), report, auth.RoleOwner)

	rec := get(panel, exportPath(exportSlugRecurring, exportFormatCSV), "127.0.0.1:3002", boardCookies())

	records := readCSV(t, rec.Body.Bytes())
	if len(records) != 3 {
		t.Fatalf("el CSV de reincidencia tiene %d líneas, se esperan 3", len(records))
	}
	if cell := records[1][0]; !strings.HasPrefix(cell, "'=") {
		t.Fatalf("la celda con fórmula salió como %q, se espera el apóstrofo delante", cell)
	}
	if cell := records[1][0]; !strings.Contains(cell, auth.MaskIdentifier(loyaltyRawPhone)) {
		t.Fatalf("la celda de fórmula perdió el identificador enmascarado: %q", cell)
	}
	if cell := records[2][0]; strings.HasPrefix(cell, "'") {
		t.Fatalf("la celda benigna %q salió con el apóstrofo de la guarda", cell)
	}
}

// --- RFC 4180 quoting ------------------------------------------------------

// TestExportQuotesTheFieldsThatNeedIt pins that the file is written with encoding/csv: a cell holding a
// comma and another holding quotes come back through the parser with their exact value, which a
// hand-concatenated line does not manage.
func TestExportQuotesTheFieldsThatNeedIt(t *testing.T) {
	dashboard := scriptedDashboard()
	dashboard.report.OverdueByArea = []dto.DashboardGroup{{Label: "Ventas, mostrador", Count: 4}}

	report := scriptedLoyalty()
	report.report.Recurring[0].DisplayName = `Ana "la jefa"`

	panel := buildExportPanel(t, dashboard, report, auth.RoleOwner)

	byArea := readCSV(t, get(panel,
		exportPath(exportSlugOverdueByArea, exportFormatCSV), "127.0.0.1:3002", boardCookies()).Body.Bytes())
	if got := byArea[1][0]; got != "Ventas, mostrador" {
		t.Fatalf("el área con coma volvió como %q", got)
	}

	clients := readCSV(t, get(panel,
		exportPath(exportSlugRecurring, exportFormatCSV), "127.0.0.1:3002", boardCookies()).Body.Bytes())
	want := `Ana "la jefa" (` + auth.MaskIdentifier(loyaltyRawPhone) + `)`
	if got := clients[1][0]; got != want {
		t.Fatalf("el nombre con comillas volvió como %q, se espera %q", got, want)
	}
}

// --- the inactive section names a person ----------------------------------

// TestExportInactiveCellNamesThePerson pins the defect F5 T6 fixed, in the two formats at once: the
// `inactivos` file carries the SAME composed cell the ranking carries — name plus masked
// identifier — instead of the internal UUID it used to answer, and the instant it was judged by
// travels unchanged next to it.
func TestExportInactiveCellNamesThePerson(t *testing.T) {
	want := loyaltyInactiveName + " (" + auth.MaskIdentifier(loyaltyInactiveRawPhone) + ")"
	panel := buildExportPanel(t, scriptedDashboard(), scriptedLoyalty(), auth.RoleOwner)

	csvBody := get(panel, exportPath(exportSlugInactive, exportFormatCSV), "127.0.0.1:3002", boardCookies()).Body.Bytes()
	if strings.Contains(string(csvBody), loyaltyInactiveID) {
		t.Fatalf("el CSV de inactivos sigue entregando el UUID interno %q; el cuerpo es\n%s", loyaltyInactiveID, csvBody)
	}
	records := readCSV(t, csvBody)
	if len(records) != 2 {
		t.Fatalf("el CSV de inactivos tiene %d líneas, se esperan 2 (encabezado + una fila)", len(records))
	}
	if got := records[1][0]; got != want {
		t.Fatalf("la celda del cliente inactivo = %q, se espera %q", got, want)
	}
	if got := records[1][1]; got != "2026-01-05T10:00:00.000Z" {
		t.Fatalf("la última actividad de la fila = %q, se espera el instante derivado", got)
	}

	jsonBody := get(panel, exportPath(exportSlugInactive, exportFormatJSON), "127.0.0.1:3002", boardCookies()).Body.Bytes()
	if strings.Contains(string(jsonBody), loyaltyInactiveID) {
		t.Fatalf("el JSON de inactivos sigue entregando el UUID interno %q; el cuerpo es\n%s", loyaltyInactiveID, jsonBody)
	}
	objects := decodeJSONObjects(t, jsonBody)
	if len(objects) != 1 {
		t.Fatalf("el JSON de inactivos tiene %d objetos, se espera uno", len(objects))
	}
	var client string
	if err := json.Unmarshal(objects[0]["client"], &client); err != nil {
		t.Fatalf("el campo client del JSON no es una cadena: %v", err)
	}
	if client != want {
		t.Fatalf("el cliente del JSON = %q, se espera %q", client, want)
	}
}

// --- the agreement with the screens ---------------------------------------

// TestExportAgreesWithTheScreens is the explicit pin of the agreement: the SAME scripted data gives the
// same numbers in the document and in the file, and each screen offers the export of its tables.
func TestExportAgreesWithTheScreens(t *testing.T) {
	panel := buildExportPanel(t, scriptedDashboard(), scriptedLoyalty(), auth.RoleOwner)

	board := get(panel, pathReports, "127.0.0.1:3002", boardCookies()).Body.String()
	for _, want := range []string{"12 tickets abiertos", "5 tickets vencidos", "3 tickets creados", "2 tickets cerrados"} {
		if !strings.Contains(board, want) {
			t.Fatalf("el tablero no muestra %q; el cuerpo es\n%s", want, board)
		}
	}

	counts := readCSV(t, get(panel,
		exportPath(exportSlugOpenByType, exportFormatCSV), "127.0.0.1:3002", boardCookies()).Body.Bytes())
	if counts[1][0] != "consulta" || counts[1][1] != "12" {
		t.Fatalf("el CSV de abiertos por tipo dice %v, se espera [consulta 12]", counts[1])
	}

	// The week with data of the double is the second one of the window (2026-01-12).
	weeks := readCSV(t, get(panel,
		exportPath(exportSlugWeekly, exportFormatCSV), "127.0.0.1:3002", boardCookies()).Body.Bytes())
	if weeks[2][0] != "2026-01-12" || weeks[2][1] != "3" || weeks[2][2] != "2" {
		t.Fatalf("la semana con datos del CSV es %v, se espera [2026-01-12 3 2]", weeks[2])
	}

	loyalty := get(panel, pathLoyaltyReports, "127.0.0.1:3002", boardCookies()).Body.String()
	for _, want := range []string{"3 tickets", "2 turnos", auth.MaskIdentifier(loyaltyRawPhone)} {
		if !strings.Contains(loyalty, want) {
			t.Fatalf("el reporte de fidelización no muestra %q; el cuerpo es\n%s", want, loyalty)
		}
	}

	clients := readCSV(t, get(panel,
		exportPath(exportSlugRecurring, exportFormatCSV), "127.0.0.1:3002", boardCookies()).Body.Bytes())
	want := "Ana (" + auth.MaskIdentifier(loyaltyRawPhone) + ")"
	if clients[1][0] != want || clients[1][1] != "3" || clients[1][2] != "2" {
		t.Fatalf("la fila de reincidencia del CSV es %v, se espera [%s 3 2]", clients[1], want)
	}

	// Every table offers its export: a file that exists only at its own URL is a file nobody downloads.
	for _, document := range []string{board, loyalty} {
		if !strings.Contains(document, `href="`+pathReportsExport+`?reporte=`) {
			t.Fatalf("una pantalla de reportes no enlaza al export de sus tablas")
		}
	}
}

// --- the window ------------------------------------------------------------

// TestExportReadsTheWindowWithTheSameParser pins that the export does not write a second `semanas` parser:
// the dashboard accepts the key and its export reads it with the SAME function and the SAME refusal
// sentence, while the loyalty report — whose screen does not read the key — ignores it.
func TestExportReadsTheWindowWithTheSameParser(t *testing.T) {
	t.Run("la ventana del tablero llega al caso de uso", func(t *testing.T) {
		dashboard := scriptedDashboard()
		panel := buildExportPanel(t, dashboard, scriptedLoyalty(), auth.RoleOwner)

		rec := get(panel, exportPath(exportSlugWeekly, exportFormatCSV)+"&semanas=4", "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, se espera 200", exportPath(exportSlugWeekly, exportFormatCSV)+"&semanas=4", rec.Code)
		}
		if len(dashboard.queries) != 1 || dashboard.queries[0].Weeks != 4 {
			t.Fatalf("la ventana pedida = %v, se espera una de 4 semanas", dashboard.queries)
		}
		if records := readCSV(t, rec.Body.Bytes()); len(records) != 5 {
			t.Fatalf("el CSV de una ventana de 4 semanas tiene %d líneas, se esperan 5", len(records))
		}
	})

	t.Run("un valor ilegible lo rechaza la sentencia del panel", func(t *testing.T) {
		dashboard := scriptedDashboard()
		panel := buildExportPanel(t, dashboard, scriptedLoyalty(), auth.RoleOwner)

		rec := get(panel, exportPath(exportSlugWeekly, exportFormatCSV)+"&semanas=doce", "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET con semanas=doce = %d, se espera 400", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), msgReportsWeeksUnreadable) {
			t.Fatalf("el rechazo no es la sentencia del panel; el cuerpo es\n%s", rec.Body.String())
		}
		if len(dashboard.queries) != 0 {
			t.Fatalf("un valor ilegible llegó al caso de uso: %v", dashboard.queries)
		}
	})

	t.Run("la fidelización ignora la clave, como su pantalla", func(t *testing.T) {
		report := scriptedLoyalty()
		panel := buildExportPanel(t, scriptedDashboard(), report, auth.RoleOwner)

		rec := get(panel, exportPath(exportSlugRanking, exportFormatCSV)+"&semanas=doce", "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET del ranking con semanas=doce = %d, se espera 200", rec.Code)
		}
		if len(report.callers) != 1 {
			t.Fatalf("el ranking no se leyó una vez: %v", report.callers)
		}
	})
}

// --- the section that was not measured ------------------------------------

// TestExportRefusesAnUnmeasuredInactiveSection pins the edge of the inactive section: with no threshold
// configured the use case measures nothing and answers its sentence, and the export shows it instead of
// writing a file with the header and no rows — such a file would assert "nobody is inactive", which is a
// measurement nobody took.
func TestExportRefusesAnUnmeasuredInactiveSection(t *testing.T) {
	const notice = "el negocio no configuró un umbral de inactividad, así que esta sección queda vacía."

	report := scriptedLoyalty()
	report.report.Inactive = nil
	report.report.InactiveNotice = notice
	panel := buildExportPanel(t, scriptedDashboard(), report, auth.RoleOwner)

	rec := get(panel, exportPath(exportSlugInactive, exportFormatCSV), "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusConflict {
		t.Fatalf("GET del export de inactivos sin umbral = %d, se espera 409", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, notice) {
		t.Fatalf("el rechazo no muestra la sentencia del caso de uso; el cuerpo es\n%s", body)
	}
}
