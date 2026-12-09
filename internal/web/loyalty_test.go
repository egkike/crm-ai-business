package web

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the loyalty screen (odd/tasks/loyalty-alerts.md, T3, specs S3/S7) as the
// TRANSPORT sees it: one read-only GET, the three sections it draws with the TWO measures of
// decision L7, the empty states, the notice of an unconfigured threshold, and the refusals.
//
// Everything goes through httptest against a DOUBLE. No SQLite is opened and no use case of the
// application layer runs: the counts, the window and the masking have their own suites, and a
// second copy here would drift. What the double models is the part the transport is responsible
// for — the caller it resolves and the carrier it maps onto a document.

// --- the doubles -----------------------------------------------------------

// loyaltyRoleRefusal is the sentence the use case phrases when the caller's role may not read the
// report (usecase.requireDashboardReader). The double answers with it and this suite asserts the
// document shows it VERBATIM: the rule has one owner, and the transport neither re-decides nor
// rewrites it.
const loyaltyRoleRefusal = "solo el Owner y el Admin pueden ver el tablero operativo del negocio."

// loyaltyInstant and loyaltyZone are the instant and the business zone the double answers in the
// carrier. The zone is a real one whose offset is not zero: a document that printed "UTC" instead
// of the business's own name would be describing a different business.
const (
	loyaltyInstant = "2026-03-12T15:00:00.000Z"
	loyaltyZone    = "America/Argentina/Buenos_Aires"
)

// fakeLoyaltyReport is usecase.LoyaltyReports as this transport consumes it: the carrier it was
// scripted with, the refusal its guard phrases, or any other failure of the read.
type fakeLoyaltyReport struct {
	report usecase.LoyaltyReport

	guard func(auth.Caller) error
	err   error

	callers []auth.Caller
}

func (f *fakeLoyaltyReport) Execute(_ context.Context, caller auth.Caller) (usecase.LoyaltyReport, error) {
	f.callers = append(f.callers, caller)
	if f.guard != nil {
		if err := f.guard(caller); err != nil {
			return usecase.LoyaltyReport{}, err
		}
	}
	if f.err != nil {
		return usecase.LoyaltyReport{}, f.err
	}
	return f.report, nil
}

// loyaltyGuard is the role rule the use case re-asserts: Owner and Admin read the report, and
// everybody else is refused with its own sentence.
func loyaltyGuard(caller auth.Caller) error {
	if caller.Role.CanManageWorkflows() {
		return nil
	}
	return domain.NewSemanticError(domain.CodeRoleNotAllowed, loyaltyRoleRefusal)
}

// panelLoyaltyFakes is the zero-value loyalty wiring the rest of the suite starts from: a read
// that answers an empty report. Every suite that builds its own Dependencies{} literal needs it,
// because the screen is a required part of the panel (Dependencies.Loyalty).
func panelLoyaltyFakes() *LoyaltyDependencies {
	return &LoyaltyDependencies{Report: &fakeLoyaltyReport{}}
}

// buildLoyaltyPanel wires a panel over a loyalty double and the role the session's account holds.
func buildLoyaltyPanel(t *testing.T, report *fakeLoyaltyReport, role auth.Role) *Handler {
	t.Helper()
	board := panelBoardFakes()
	board.Accounts = &stubStanding{standing: dto.AccountEligibility{Exists: true, Role: string(role), Enabled: true}}
	return buildBoardPanelWith(t, Dependencies{
		Sessions: signedIn(t),
		Login:    stubLogin{},
		Lockout:  stubLockout{},
		Assets:   Assets{},
		Board:    board,
		Workflow: panelWorkflowFakes(),
		Settings: panelSettingsFakes(),
		Clients:  panelClientsFakes(),
		Reports:  panelReportsFakes(),
		Loyalty:  &LoyaltyDependencies{Report: report},
	})
}

// --- the route -------------------------------------------------------------

// TestLoyaltyDocumentNeedsASession pins B1's first rule on the new document: a browser without a
// session is sent to the form with the panel's own 303 and reads no client row at all.
func TestLoyaltyDocumentNeedsASession(t *testing.T) {
	report := &fakeLoyaltyReport{guard: loyaltyGuard}
	panel := buildLoyaltyPanel(t, report, auth.RoleOwner)

	rec := get(panel, pathLoyaltyReports, "127.0.0.1:3002", nil)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET %s sin sesión = %d, se espera 303", pathLoyaltyReports, rec.Code)
	}
	if location := rec.Header().Get("Location"); location != "/login" {
		t.Fatalf("Location = %q, se espera /login", location)
	}
	if len(report.callers) != 0 {
		t.Fatalf("la pantalla leyó el reporte sin sesión: %v", report.callers)
	}
}

// TestLoyaltyDocumentRefusesEveryMethodButGet pins the GET-only contract of a read-only screen: the
// refusal is the panel's Spanish 405, it declares `Allow: GET`, and it reaches no use case at all.
func TestLoyaltyDocumentRefusesEveryMethodButGet(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			report := &fakeLoyaltyReport{guard: loyaltyGuard}
			panel := buildLoyaltyPanel(t, report, auth.RoleOwner)

			rec := issue(panel, method, pathLoyaltyReports, "127.0.0.1:3002", boardCookies())

			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s = %d, se espera 405", method, pathLoyaltyReports, rec.Code)
			}
			if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
				t.Fatalf("Allow = %q, se espera GET", allow)
			}
			if !strings.Contains(rec.Body.String(), msgMethodNotAllowed) {
				t.Fatalf("%s no responde la sentencia del panel; el cuerpo es\n%s", method, rec.Body.String())
			}
			if len(report.callers) != 0 {
				t.Fatalf("%s %s alcanzó el caso de uso: %v", method, pathLoyaltyReports, report.callers)
			}
		})
	}
}

// --- the refusals ----------------------------------------------------------

// TestLoyaltyDocumentRendersTheRoleRefusalVerbatim pins boundary contract 1 from the transport's
// side: a staff session REACHES the use case, so the refusal is the use case's own sentence
// rendered as it was written — never a rule the page decided, and never a wording it composed.
func TestLoyaltyDocumentRendersTheRoleRefusalVerbatim(t *testing.T) {
	report := &fakeLoyaltyReport{guard: loyaltyGuard}
	panel := buildLoyaltyPanel(t, report, auth.RoleStaff)

	rec := get(panel, pathLoyaltyReports, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s de un staff = %d, se espera 200 con la sentencia", pathLoyaltyReports, rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, loyaltyRoleRefusal) {
		t.Fatalf("el documento no muestra la sentencia del caso de uso; el cuerpo es\n%s", body)
	}
	if len(report.callers) != 1 || report.callers[0].Role != auth.RoleStaff {
		t.Fatalf("los callers que llegaron al caso de uso = %v, se espera uno con rol staff", report.callers)
	}
	// A refusal is not an empty business: the tables of a report nobody may read are not drawn.
	for _, unwanted := range []string{"Clientes recurrentes", "Ranking de consumo", "<meter"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("el documento dibuja %q para un rol rechazado", unwanted)
		}
	}
}

// TestLoyaltyDocumentCollapsesAStoreFailure pins the sanitization boundary (AGENTS.md contract 2):
// only a *domain.SemanticError reaches the person; anything else is the panel's generic 500.
func TestLoyaltyDocumentCollapsesAStoreFailure(t *testing.T) {
	report := &fakeLoyaltyReport{guard: loyaltyGuard, err: errors.New("SQLITE_BUSY: cuerpo interno del motor")}
	panel := buildLoyaltyPanel(t, report, auth.RoleOwner)

	rec := get(panel, pathLoyaltyReports, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET %s con el store roto = %d, se espera 500", pathLoyaltyReports, rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, msgInternal) {
		t.Fatalf("el documento no muestra el mensaje genérico; el cuerpo es\n%s", body)
	}
	if strings.Contains(body, "SQLITE_BUSY") {
		t.Fatalf("el documento filtró el error interno; el cuerpo es\n%s", body)
	}
}

// --- the document ---------------------------------------------------------

// loyaltyRawPhone and loyaltyRawEmail are the values the CARRIER no longer holds: the use case
// masks the identifier before it reaches this layer (usecase.LoyaltyReports), so the document is
// built from the masked form and this suite proves the raw one is nowhere in the body it answers —
// including the digit tail a naive template would print by slicing the stored phone.
const (
	loyaltyRawPhone = "+5491145678901"
	loyaltyRawEmail = "duenia.del.local@example.com"
)

// loyaltyInactiveID and loyaltyInactiveRawPhone are the pair the INACTIVE section must name the
// client by: the composed person (name plus masked identifier), never the internal UUID. The id is
// the real defect's shape — the same string the CSV of `inactivos` used to answer — so a template
// that falls back to it cannot pass by accident.
const (
	loyaltyInactiveID       = "450dd7b0-36e9-4b3b-9617-b06d38f2d337"
	loyaltyInactiveRawPhone = "+5491100020002"
	loyaltyInactiveName     = "Cliente Demo"
)

// scriptedLoyalty is the carrier this suite renders: two recurrence rows, one inactive client and
// two ranking rows, with the identifiers already masked — the shape the use case delivers.
func scriptedLoyalty() *fakeLoyaltyReport {
	return &fakeLoyaltyReport{
		report: usecase.LoyaltyReport{
			GeneratedAt: loyaltyInstant,
			TimeZone:    loyaltyZone,
			Weeks:       12,
			Recurring: []usecase.LoyaltyClient{
				{ClientID: "cliente-1", DisplayName: "Ana", Identifier: auth.MaskIdentifier(loyaltyRawPhone), Tickets: 3, Bookings: 2},
				{ClientID: "cliente-2", DisplayName: "cliente sin nombre", Identifier: auth.MaskIdentifier(loyaltyRawEmail), Tickets: 2, Bookings: 0},
			},
			Inactive: []usecase.LoyaltyInactive{
				{
					ClientID:    loyaltyInactiveID,
					DisplayName: loyaltyInactiveName,
					Identifier:  auth.MaskIdentifier(loyaltyInactiveRawPhone),
					ActivityAt:  "2026-01-05T10:00:00.000Z",
				},
			},
			TopConsumers: []usecase.LoyaltyClient{
				{ClientID: "cliente-1", DisplayName: "Ana", Identifier: auth.MaskIdentifier(loyaltyRawPhone), Tickets: 3, Bookings: 2},
			},
		},
		guard: loyaltyGuard,
	}
}

// TestLoyaltyDocumentDrawsTheThreeSections pins the document itself: the three tables, the TWO
// measure columns of decision L7 with the legend that says what each one measures (tickets =
// every contact, turnos = actual use of the service), the counts with their noun, and the instant
// and zone the report was cut in.
func TestLoyaltyDocumentDrawsTheThreeSections(t *testing.T) {
	panel := buildLoyaltyPanel(t, scriptedLoyalty(), auth.RoleOwner)

	rec := get(panel, pathLoyaltyReports, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, se espera 200", pathLoyaltyReports, rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Clientes recurrentes",
		"Clientes inactivos",
		"Ranking de consumo",
		// La leyenda de L7: las dos medidas dicen qué miden.
		"Tickets",
		"todo contacto",
		"Turnos",
		"uso del servicio",
		// Las filas, con su conteo junto a la etiqueta.
		"Ana",
		"3 tickets",
		"2 turnos",
		"cliente sin nombre",
		// La sección de inactivos nombra el último instante de actividad derivado.
		"2026-01-05T10:00:00.000Z",
		// El instante y la zona de la lectura: sin ellos el período es invisible.
		loyaltyZone,
		loyaltyInstant,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el documento no contiene %q; el cuerpo es\n%s", want, body)
		}
	}
	// Una barra por medida y por fila de las dos tablas de clientes: 2 filas × 2 medidas en
	// reincidencia y 1 fila × 2 medidas en el ranking.
	if bars := strings.Count(body, "<meter"); bars != 6 {
		t.Fatalf("el documento dibuja %d barras, se esperan 6", bars)
	}
	// El enlace de vuelta al tablero operativo, que es el hermano de esta pantalla.
	if !strings.Contains(body, `href="`+pathReports+`"`) {
		t.Fatalf("el documento no enlaza a %s; el cuerpo es\n%s", pathReports, body)
	}
}

// loyaltyBarsFixture is the shape the two ranges exist for: the recurrence table includes a client
// who only WROTE (20 tickets, no booking), while the ranking — ordered by bookings — is led by a
// client with 3 bookings and a single ticket. One range for the whole document would draw that
// leader at 3/20 of the bar it owns.
func loyaltyBarsFixture() *fakeLoyaltyReport {
	return &fakeLoyaltyReport{
		guard: loyaltyGuard,
		report: usecase.LoyaltyReport{
			GeneratedAt: loyaltyInstant,
			TimeZone:    loyaltyZone,
			Weeks:       12,
			Recurring: []usecase.LoyaltyClient{
				{ClientID: "cliente-1", DisplayName: "Ana", Identifier: auth.MaskIdentifier(loyaltyRawPhone), Tickets: 20, Bookings: 0},
				{ClientID: "cliente-2", DisplayName: "Beto", Identifier: auth.MaskIdentifier(loyaltyRawEmail), Tickets: 3, Bookings: 1},
			},
			TopConsumers: []usecase.LoyaltyClient{
				{ClientID: "cliente-3", DisplayName: "Caro", Identifier: auth.MaskIdentifier(loyaltyRawPhone), Tickets: 1, Bookings: 3},
			},
		},
	}
}

// meterMaxPins the `max` attribute of every `<meter>` in document order: one pin per bar, which is
// what makes a range that applies to the wrong table fail loudly instead of looking plausible.
var meterMaxPins = regexp.MustCompile(`<meter min="0" max="(\d+)"`)

// loyaltyTableMaxes returns the `max` of the bars of ONE table, found by splitting the document at
// its title and at the title of the section that follows it. The tables are pinned through their
// own headings on purpose: the range each bar is drawn against is a fact about that table.
func loyaltyTableMaxes(t *testing.T, document, title, next string) []string {
	t.Helper()
	start := strings.Index(document, title)
	if start < 0 {
		t.Fatalf("el documento no tiene la tabla %q; el cuerpo es\n%s", title, document)
	}
	section := document[start:]
	if next != "" {
		end := strings.Index(section, next)
		if end < 0 {
			t.Fatalf("el documento no tiene la sección %q que sigue a %q; el cuerpo es\n%s", next, title, document)
		}
		section = section[:end]
	}
	matches := meterMaxPins.FindAllStringSubmatch(section, -1)
	maxes := make([]string, 0, len(matches))
	for _, match := range matches {
		maxes = append(maxes, match[1])
	}
	return maxes
}

// TestLoyaltyBarsAreDrawnAgainstTheirOwnTable pins review-2de1e4cc9f8d048f R3-003: `newLoyaltyView` used
// to compute ONE `MeasureMax` across the recurrence table and the ranking, so a row that leads the
// ranking could be drawn against the recurrence table's biggest count and look almost empty. Each
// table now carries its own maximum, and both are pinned: a single range again fails on the ranking
// (it would answer 20 for a table whose leader has 3).
func TestLoyaltyBarsAreDrawnAgainstTheirOwnTable(t *testing.T) {
	panel := buildLoyaltyPanel(t, loyaltyBarsFixture(), auth.RoleOwner)

	rec := get(panel, pathLoyaltyReports, "127.0.0.1:3002", boardCookies())

	body := rec.Body.String()
	// La reincidencia se mide contra su propio máximo (20): dos filas, dos medidas cada una.
	recurring := loyaltyTableMaxes(t, body, "Clientes recurrentes", "Clientes inactivos")
	if want := []string{"20", "20", "20", "20"}; !slices.Equal(recurring, want) {
		t.Fatalf("máximos de las barras de reincidencia = %v, se esperan %v", recurring, want)
	}
	// El ranking se mide contra el SUYO (3): su líder llena la barra de su tabla.
	ranking := loyaltyTableMaxes(t, body, "Ranking de consumo", "")
	if want := []string{"3", "3"}; !slices.Equal(ranking, want) {
		t.Fatalf("máximos de las barras del ranking = %v, se esperan %v (el rango de la reincidencia no puede gobernar la barra del líder del ranking)", ranking, want)
	}
}

// TestLoyaltyDocumentNeverPrintsARawIdentifier is the PII pin of this screen: the masked form is
// rendered, and neither the raw phone, nor the raw e-mail, nor the local part of that address is
// anywhere in the body. Masking is the use case's job and is pinned there; what this test holds is
// that the DOCUMENT carries nothing else that could leak the value — no cell, no attribute, no
// link that would slice a stored identifier.
func TestLoyaltyDocumentNeverPrintsARawIdentifier(t *testing.T) {
	panel := buildLoyaltyPanel(t, scriptedLoyalty(), auth.RoleOwner)

	rec := get(panel, pathLoyaltyReports, "127.0.0.1:3002", boardCookies())

	body := rec.Body.String()
	for _, masked := range []string{auth.MaskIdentifier(loyaltyRawPhone), auth.MaskIdentifier(loyaltyRawEmail)} {
		if !strings.Contains(body, masked) {
			t.Fatalf("el documento no muestra el identificador enmascarado %q; el cuerpo es\n%s", masked, body)
		}
	}
	for _, raw := range []string{
		loyaltyRawPhone,    // el teléfono completo
		loyaltyRawEmail,    // el email completo
		"duenia.del.local", // la parte local, que es la PII del email
		"+5491145678901",   // el mismo teléfono con el signo escapado por html/template
		"5491145678901",    // el teléfono sin el signo
	} {
		if strings.Contains(body, raw) {
			t.Fatalf("el documento filtró el identificador crudo %q; el cuerpo es\n%s", raw, body)
		}
	}
}

// TestLoyaltyDocumentNamesTheInactiveClientByItsPerson is the defect of F5 T6 pinned end to end: the
// inactive section used to print the client's internal UUID while every other table showed the
// person. The document now carries the display name and the MASKED identifier, and the bare UUID is
// nowhere in the body — an id is not something a person can recognize, and it is what the CSV of
// `inactivos` used to answer.
func TestLoyaltyDocumentNamesTheInactiveClientByItsPerson(t *testing.T) {
	panel := buildLoyaltyPanel(t, scriptedLoyalty(), auth.RoleOwner)

	rec := get(panel, pathLoyaltyReports, "127.0.0.1:3002", boardCookies())

	body := rec.Body.String()
	if strings.Contains(body, loyaltyInactiveID) {
		t.Fatalf("el documento sigue nombrando al inactivo por su UUID interno %q; el cuerpo es\n%s", loyaltyInactiveID, body)
	}
	for _, want := range []string{loyaltyInactiveName, auth.MaskIdentifier(loyaltyInactiveRawPhone)} {
		if !strings.Contains(body, want) {
			t.Fatalf("la sección de inactivos no muestra %q; el cuerpo es\n%s", want, body)
		}
	}
	// El identificador llega enmascarado del caso de uso: el crudo no puede estar en el documento.
	if strings.Contains(body, loyaltyInactiveRawPhone) {
		t.Fatalf("la sección de inactivos filtró el identificador crudo %q; el cuerpo es\n%s", loyaltyInactiveRawPhone, body)
	}
}

// TestLoyaltyDocumentOmitsTheIdentifierLineWhenThereIsNone pins the composition rule the two
// surfaces share (review R3-inline-2): a client that arrived through a channel with no phone and no
// e-mail has NO identifier, and the document must not draw its empty line. The export already
// composes the same cell without parentheses (see exportClientCell), so an empty `card-meta` line
// here would be the screen claiming a datum the file does not have.
func TestLoyaltyDocumentOmitsTheIdentifierLineWhenThereIsNone(t *testing.T) {
	report := scriptedLoyalty()
	// The second recurring client is the one whose channel carried no identifier at all.
	report.report.Recurring[1].Identifier = ""
	panel := buildLoyaltyPanel(t, report, auth.RoleOwner)

	rec := get(panel, pathLoyaltyReports, "127.0.0.1:3002", boardCookies())

	body := rec.Body.String()
	if strings.Contains(body, `<span class="card-meta"></span>`) {
		t.Fatalf("el documento dibuja la línea del identificador vacía; el cuerpo es\n%s", body)
	}
	// The identifier line is drawn for the three rows that HAVE one: the first recurring client,
	// the inactive one and the ranking row.
	if got := strings.Count(body, `<span class="card-meta">`); got != 3 {
		t.Fatalf("el documento dibuja %d líneas de identificador, se esperan 3 (las filas que sí tienen)", got)
	}
	// What is missing is the identifier, never the client.
	if !strings.Contains(body, "cliente sin nombre") {
		t.Fatalf("la fila del cliente sin identificador desapareció; el cuerpo es\n%s", body)
	}
}

// TestLoyaltyDocumentRendersAnEmptyBusiness pins the empty state: a business with no loyalty data
// yet still reads as a page — the three headings with their empty tables and their honest reason —
// instead of a blank document or a broken one.
func TestLoyaltyDocumentRendersAnEmptyBusiness(t *testing.T) {
	panel := buildLoyaltyPanel(t, &fakeLoyaltyReport{guard: loyaltyGuard}, auth.RoleOwner)

	rec := get(panel, pathLoyaltyReports, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s de un negocio vacío = %d, se espera 200", pathLoyaltyReports, rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Clientes recurrentes",
		"Clientes inactivos",
		"Ranking de consumo",
		"Todavía no hay clientes recurrentes",
		"Nadie cruzó el umbral de inactividad",
		"Todavía no hay consumo registrado",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el documento vacío no contiene %q; el cuerpo es\n%s", want, body)
		}
	}
	// Ninguna tabla vacía dibuja filas ni barras: el estado vacío es una fila por tabla, no un
	// cero dibujado como si fuera un dato.
	if bars := strings.Count(body, "<meter"); bars != 0 {
		t.Fatalf("el documento vacío dibuja %d barras, se esperan 0", bars)
	}
	if rows := strings.Count(body, "<tr>"); rows != 3*2 {
		t.Fatalf("el documento vacío dibuja %d filas, se esperan 6 (encabezado + estado por tabla)", rows)
	}
}

// --- the absent threshold --------------------------------------------------

// TestLoyaltyDocumentExplainsAnEmptyInactiveSection pins the section that is empty for a reason and
// not because the business has nothing: with no threshold configured, the use case answers the
// sentence and this document RENDERS it — an empty table with no explanation reads as "nobody is
// inactive", which is a different and false statement.
func TestLoyaltyDocumentExplainsAnEmptyInactiveSection(t *testing.T) {
	const notice = "el negocio no configuró un umbral de inactividad, así que esta sección queda vacía."
	report := scriptedLoyalty()
	report.report.Inactive = nil
	report.report.InactiveNotice = notice

	panel := buildLoyaltyPanel(t, report, auth.RoleOwner)

	rec := get(panel, pathLoyaltyReports, "127.0.0.1:3002", boardCookies())

	body := rec.Body.String()
	if !strings.Contains(body, notice) {
		t.Fatalf("el documento no muestra la razón de la sección vacía; el cuerpo es\n%s", body)
	}
	// La sentencia reemplaza al estado vacío genérico: las dos a la vez dirían que se midió y que
	// no se midió.
	if strings.Contains(body, "Nadie cruzó el umbral de inactividad") {
		t.Fatalf("el documento dibuja el estado medido y la razón del umbral ausente; el cuerpo es\n%s", body)
	}
	// Las otras dos secciones se midieron igual: la configuración ausente no apaga el reporte.
	if !strings.Contains(body, "Ana") {
		t.Fatalf("la reincidencia se perdió al faltar el umbral; el cuerpo es\n%s", body)
	}
}

// --- the link from the dashboard ------------------------------------------

// TestDashboardLinksToTheLoyaltyScreen pins the navigation between the two report screens: the
// dashboard is where a reader arrives, and the loyalty report has to be reachable from it — a
// screen that only exists at its own URL is a screen nobody opens.
func TestDashboardLinksToTheLoyaltyScreen(t *testing.T) {
	panel := buildReportsPanel(t, scriptedDashboard(), auth.RoleOwner)

	rec := get(panel, pathReports, "127.0.0.1:3002", boardCookies())

	body := rec.Body.String()
	if !strings.Contains(body, `href="`+pathLoyaltyReports+`"`) {
		t.Fatalf("el tablero no enlaza a %s; el cuerpo es\n%s", pathLoyaltyReports, body)
	}
}
