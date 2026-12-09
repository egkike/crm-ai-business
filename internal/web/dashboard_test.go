package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the operational dashboard screen (odd/tasks/internal-panel.md, T8 S3, RF17's F4
// half) as the TRANSPORT sees it: one read-only GET, the window it asks the use case for, the
// refusals it renders verbatim, and the document it draws for a business with data and for one
// without.
//
// Everything here goes through httptest against a DOUBLE. No SQLite is opened and no use case of
// the application layer runs: the aggregates and the week cutting have their own suites, and a
// second copy here would drift. What the double models is the part the transport is responsible
// for — the caller it resolves, the window it asks for, and the answer it maps onto a document.

// --- the doubles -----------------------------------------------------------

// reportsRoleRefusal is the sentence the use case phrases when the caller's role may not read the
// dashboard (usecase.requireDashboardReader). The double answers with it and this suite asserts
// the document shows it VERBATIM: the rule has one owner, and the transport neither re-decides nor
// rewrites it.
const reportsRoleRefusal = "solo el Owner y el Admin pueden ver el tablero operativo del negocio."

// reportsWindowRefusal is the sentence the use case phrases for a window it cannot draw
// (usecase.dashboardWindow). The transport passes the number through and never owns the bound, so
// the double is where the bound lives in this suite.
const reportsWindowRefusal = "la tendencia semanal tiene que cubrir entre 1 y 520 semanas."

// reportsZone is the business timezone the double answers in the carrier (IANA, verbatim). It is a
// zone whose UTC offset is not zero on purpose: a document that printed "UTC" instead of the
// business's own name would be describing a different business.
const reportsZone = "America/Argentina/Buenos_Aires"

// reportsInstant is the canonical instant the double answers as the read's "now".
const reportsInstant = "2026-03-09T01:00:00.000Z"

// fakeDashboard is usecase.Dashboard as this transport consumes it: the carrier it was scripted
// with, or the refusal its guard phrases. It records the query and the caller of every read, which
// is how the suite pins the WINDOW the page asked for and that the ROLE rule stayed inside the use
// case (the transport calls it even for a staff caller instead of deciding on its own).
type fakeDashboard struct {
	// report is the carrier the fake answers. Its Weekly is REPLACED by the window built below,
	// because filling every week of the window is the use case's job, not the screen's.
	report dto.DashboardReport

	// busy is the trend scripted by position inside the window; every week it does not name is
	// answered with zeroes, exactly as the use case reports a week where nothing happened.
	busy map[int]dto.DashboardWeek

	// guard phrases the refusals the use case owns (the role rule, the window bound).
	guard func(auth.Caller, dto.DashboardQuery) error

	// err is any other failure of the read: the store that could not be read, which is never a
	// business answer.
	err error

	queries []dto.DashboardQuery
	callers []auth.Caller
}

func (f *fakeDashboard) Execute(_ context.Context, caller auth.Caller, query dto.DashboardQuery) (dto.DashboardReport, error) {
	f.queries = append(f.queries, query)
	f.callers = append(f.callers, caller)
	if f.guard != nil {
		if err := f.guard(caller, query); err != nil {
			return dto.DashboardReport{}, err
		}
	}
	if f.err != nil {
		return dto.DashboardReport{}, f.err
	}

	report := f.report
	report.Weekly = f.window(query.Weeks)
	return report, nil
}

// window is the trend of the requested length: ascending Mondays from a fixed one, zero-filled
// except where the test scripted numbers. The dates are the fake's own — the transport never
// converts or generates them.
func (f *fakeDashboard) window(weeks int) []dto.DashboardWeek {
	if weeks < 0 {
		weeks = 0
	}
	first := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	drawn := make([]dto.DashboardWeek, 0, weeks)
	for offset := 0; offset < weeks; offset++ {
		week := f.busy[offset]
		week.WeekStart = first.AddDate(0, 0, 7*offset).Format(domain.WeekDateLayout)
		drawn = append(drawn, week)
	}
	return drawn
}

// reportsGuard is the role rule the use case re-asserts: Owner and Admin read the dashboard, and
// everybody else is refused with its own sentence.
func reportsGuard(caller auth.Caller, _ dto.DashboardQuery) error {
	if caller.Role.CanManageWorkflows() {
		return nil
	}
	return domain.NewSemanticError(domain.CodeRoleNotAllowed, reportsRoleRefusal)
}

// scripted groups, one per table the document draws.
func openByType() []dto.DashboardGroup {
	return []dto.DashboardGroup{
		{Label: "consulta", Count: 12},
		{Label: "reclamo", Count: 3},
	}
}

func overdueByType() []dto.DashboardGroup {
	return []dto.DashboardGroup{
		{Label: "consulta", Count: 5},
	}
}

// overdueByArea carries the EMPTY label of the no-queue bucket: the port answers "" and the screen
// is the one that reads it as "sin área".
func overdueByArea() []dto.DashboardGroup {
	return []dto.DashboardGroup{
		{Label: "Ventas", Count: 4},
		{Label: "", Count: 2},
	}
}

// buildReportsPanel wires a panel over a dashboard double and the role the session's account holds.
func buildReportsPanel(t *testing.T, dashboard *fakeDashboard, role auth.Role) *Handler {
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
		Loyalty:  panelLoyaltyFakes(),
	})
}

// --- C2: the route ---------------------------------------------------------

// TestDashboardDocumentNeedsASession pins B1's first rule on the dashboard: a browser without a
// session is sent to the form with the panel's own 303 and never reads a number.
func TestDashboardDocumentNeedsASession(t *testing.T) {
	dashboard := &fakeDashboard{guard: reportsGuard}
	panel := buildReportsPanel(t, dashboard, auth.RoleOwner)

	rec := get(panel, pathReports, "127.0.0.1:3002", nil)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET %s sin sesión = %d, se espera 303", pathReports, rec.Code)
	}
	if location := rec.Header().Get("Location"); location != "/login" {
		t.Fatalf("Location = %q, se espera /login", location)
	}
	if len(dashboard.queries) != 0 {
		t.Fatalf("la pantalla leyó el tablero sin sesión: %v", dashboard.queries)
	}
}

// TestDashboardRefusesEveryMethodButGet pins the GET-only contract of a read-only screen: the
// refusal is the panel's Spanish 405, it declares `Allow: GET`, and it reaches no use case at all.
func TestDashboardRefusesEveryMethodButGet(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			dashboard := &fakeDashboard{guard: reportsGuard}
			panel := buildReportsPanel(t, dashboard, auth.RoleOwner)

			rec := issue(panel, method, pathReports, "127.0.0.1:3002", boardCookies())

			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s = %d, se espera 405", method, pathReports, rec.Code)
			}
			if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
				t.Fatalf("Allow = %q, se espera GET", allow)
			}
			if !strings.Contains(rec.Body.String(), msgMethodNotAllowed) {
				t.Fatalf("%s no responde la sentencia del panel; el cuerpo es\n%s", method, rec.Body.String())
			}
			if len(dashboard.queries) != 0 {
				t.Fatalf("%s %s alcanzó el caso de uso: %v", method, pathReports, dashboard.queries)
			}
		})
	}
}

// --- the caller and the refusals ------------------------------------------

// TestDashboardRendersTheRoleRefusalVerbatim pins boundary contract 1 from the transport's side: a
// staff session REACHES the use case, so the refusal is the use case's own sentence rendered as it
// was written — never a rule the page decided, and never a wording the page composed.
func TestDashboardRendersTheRoleRefusalVerbatim(t *testing.T) {
	dashboard := &fakeDashboard{guard: reportsGuard}
	panel := buildReportsPanel(t, dashboard, auth.RoleStaff)

	rec := get(panel, pathReports, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s de un staff = %d, se espera 200 con la sentencia", pathReports, rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, reportsRoleRefusal) {
		t.Fatalf("el documento no muestra la sentencia del caso de uso; el cuerpo es\n%s", body)
	}
	if len(dashboard.callers) != 1 || dashboard.callers[0].Role != auth.RoleStaff {
		t.Fatalf("los callers que llegaron al caso de uso = %v, se espera uno con rol staff", dashboard.callers)
	}
	// A refusal is not an empty business: the tables of a report nobody may read are not drawn.
	for _, unwanted := range []string{"Tendencia semanal", "<meter"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("el documento dibuja %q para un rol rechazado", unwanted)
		}
	}
}

// TestDashboardCollapsesAStoreFailure pins the sanitization boundary (AGENTS.md contract 2): only a
// *domain.SemanticError reaches the person; anything else is the panel's generic 500.
func TestDashboardCollapsesAStoreFailure(t *testing.T) {
	dashboard := &fakeDashboard{guard: reportsGuard, err: errors.New("SQLITE_BUSY: cuerpo interno del motor")}
	panel := buildReportsPanel(t, dashboard, auth.RoleOwner)

	rec := get(panel, pathReports, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET %s con el store roto = %d, se espera 500", pathReports, rec.Code)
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

// scriptedDashboard is the carrier this suite renders: the three tables, the zone, the instant, and
// a window where one week holds numbers and the rest are the zeroes the use case fills.
func scriptedDashboard() *fakeDashboard {
	return &fakeDashboard{
		report: dto.DashboardReport{
			GeneratedAt:   reportsInstant,
			TimeZone:      reportsZone,
			OpenByType:    openByType(),
			OverdueByType: overdueByType(),
			OverdueByArea: overdueByArea(),
		},
		busy:  map[int]dto.DashboardWeek{1: {Created: 3, Closed: 2}},
		guard: reportsGuard,
	}
}

// TestDashboardRendersEveryGroupWithItsCount pins the three count tables: each label of the carrier
// reaches the document with its count, the count carries its noun (design/system.md: never a bare
// number), and the no-queue bucket of the area table is drawn as "sin área" — its own row, not a
// blank cell.
func TestDashboardRendersEveryGroupWithItsCount(t *testing.T) {
	panel := buildReportsPanel(t, scriptedDashboard(), auth.RoleOwner)

	rec := get(panel, pathReports, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, se espera 200", pathReports, rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Tickets abiertos por tipo",
		"Tickets vencidos por tipo",
		"Tickets vencidos por área",
		"consulta",            // el tipo del agregado, verbatim
		"12 tickets abiertos", // B4: el conteo con su etiqueta, nunca un número suelto
		"reclamo",
		"3 tickets abiertos",
		"5 tickets vencidos",
		"Ventas", // el área por su nombre
		"4 tickets vencidos",
		// El bucket sin cola: la cadena vacía se lee como lo que es, en su PROPIA fila y con su
		// conteo — el `td` es lo que lo pina, porque el texto de la leyenda de la tabla no prueba
		// que la fila exista.
		"<td>sin área</td>",
		"2 tickets vencidos",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el documento no contiene %q; el cuerpo es\n%s", want, body)
		}
	}
}

// TestDashboardDrawsEveryWeekOfTheWindow pins the trend: one bar per week of the window the use case
// was asked for — `domain.MaxReportWeeks` is not this document's business, the window the page
// requested is — and a week where nothing happened is DRAWN with its zeroes instead of skipped.
func TestDashboardDrawsEveryWeekOfTheWindow(t *testing.T) {
	dashboard := scriptedDashboard()
	panel := buildReportsPanel(t, dashboard, auth.RoleOwner)

	rec := get(panel, pathReports, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, se espera 200", pathReports, rec.Code)
	}
	if len(dashboard.queries) != 1 || dashboard.queries[0].Weeks != defaultReportWeeks {
		t.Fatalf("la ventana pedida = %v, se espera una sola de %d semanas", dashboard.queries, defaultReportWeeks)
	}
	body := rec.Body.String()
	// Two series per week (created and closed), one bar each.
	if bars := strings.Count(body, "<meter"); bars != 2*defaultReportWeeks {
		t.Fatalf("el documento dibuja %d barras, se esperan %d", bars, 2*defaultReportWeeks)
	}
	// The scripted week is drawn with its two counts and every other week with its zeroes.
	for _, want := range []string{"3 tickets creados", "2 tickets cerrados", "0 tickets creados"} {
		if !strings.Contains(body, want) {
			t.Fatalf("la tendencia no contiene %q; el cuerpo es\n%s", want, body)
		}
	}
	// The empty weeks are not collapsed: eleven of the twelve weeks hold nothing.
	if zeros := strings.Count(body, "0 tickets creados"); zeros != defaultReportWeeks-1 {
		t.Fatalf("el documento dibuja %d semanas vacías, se esperan %d", zeros, defaultReportWeeks-1)
	}
	// Every bar is labelled with the Monday it covers, as the carrier answered it.
	if !strings.Contains(body, `datetime="2026-01-05"`) {
		t.Fatalf("la primera semana no lleva su fecha; el cuerpo es\n%s", body)
	}
}

// TestDashboardRendersAnEmptyBusiness pins the empty state: a business with nothing yet still reads
// as a page — the three headings with their empty tables and the flat trend of the requested length
// — instead of a blank or a broken document.
func TestDashboardRendersAnEmptyBusiness(t *testing.T) {
	panel := buildReportsPanel(t, &fakeDashboard{guard: reportsGuard}, auth.RoleOwner)

	rec := get(panel, pathReports, "127.0.0.1:3002", boardCookies())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s de un negocio vacío = %d, se espera 200", pathReports, rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Tickets abiertos por tipo",
		"Tickets vencidos por tipo",
		"Tickets vencidos por área",
		"Todavía no hay tickets abiertos",
		"Todavía no hay tickets vencidos",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el documento vacío no contiene %q; el cuerpo es\n%s", want, body)
		}
	}
	if bars := strings.Count(body, "<meter"); bars != 2*defaultReportWeeks {
		t.Fatalf("la tendencia vacía dibuja %d barras, se esperan %d", bars, 2*defaultReportWeeks)
	}
	// The two OVERDUE tables are separate tables, so an empty business states it twice: one heading
	// with no table at all would hide that the area table exists.
	if stated := strings.Count(body, "Todavía no hay tickets vencidos"); stated != 2 {
		t.Fatalf("el documento dice %d veces que no hay vencidos, se esperan 2 (una por tabla)", stated)
	}
}

// TestDashboardNamesTheZoneAndTheInstant pins what the reader needs to trust the numbers: the
// business zone the weeks were cut in (so the boundary of every bar is visible) and the instant the
// whole screen was read against.
func TestDashboardNamesTheZoneAndTheInstant(t *testing.T) {
	panel := buildReportsPanel(t, scriptedDashboard(), auth.RoleOwner)

	rec := get(panel, pathReports, "127.0.0.1:3002", boardCookies())

	body := rec.Body.String()
	if !strings.Contains(body, reportsZone) {
		t.Fatalf("el documento no nombra la zona del negocio %q; el cuerpo es\n%s", reportsZone, body)
	}
	if !strings.Contains(body, fmt.Sprintf(`datetime="%s"`, reportsInstant)) {
		t.Fatalf("el documento no fechan el instante de la lectura; el cuerpo es\n%s", body)
	}
}

// --- the window ------------------------------------------------------------

// TestDashboardPassesTheRequestedWindowThrough pins the ONE decision this document makes about the
// number: an integer the URL carries reaches the use case untouched (the bound is its sentence), a
// missing or empty value is the documented default, and a value that is not an integer at all is
// refused by the transport — it cannot become the `int` the use case takes, and inventing one would
// silently clamp the window the person asked for.
func TestDashboardPassesTheRequestedWindowThrough(t *testing.T) {
	t.Run("un valor del URL llega tal cual", func(t *testing.T) {
		dashboard := scriptedDashboard()
		panel := buildReportsPanel(t, dashboard, auth.RoleOwner)

		rec := get(panel, pathReports+"?semanas=4", "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET ?semanas=4 = %d, se espera 200", rec.Code)
		}
		if len(dashboard.queries) != 1 || dashboard.queries[0].Weeks != 4 {
			t.Fatalf("la ventana pedida = %v, se espera una de 4 semanas", dashboard.queries)
		}
		if bars := strings.Count(rec.Body.String(), "<meter"); bars != 8 {
			t.Fatalf("la tendencia dibuja %d barras, se esperan 8", bars)
		}
	})

	t.Run("sin valor es la ventana por omisión", func(t *testing.T) {
		for _, path := range []string{pathReports, pathReports + "?semanas="} {
			dashboard := scriptedDashboard()
			panel := buildReportsPanel(t, dashboard, auth.RoleOwner)

			if rec := get(panel, path, "127.0.0.1:3002", boardCookies()); rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d, se espera 200", path, rec.Code)
			}
			if len(dashboard.queries) != 1 || dashboard.queries[0].Weeks != defaultReportWeeks {
				t.Fatalf("GET %s pidió %v, se espera la ventana por omisión de %d semanas",
					path, dashboard.queries, defaultReportWeeks)
			}
		}
	})

	t.Run("un valor fuera del rango lo rechaza el caso de uso", func(t *testing.T) {
		dashboard := boundedDashboard()
		panel := buildReportsPanel(t, dashboard, auth.RoleOwner)

		rec := get(panel, pathReports+"?semanas=0", "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET ?semanas=0 = %d, se espera 200 con la sentencia", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), reportsWindowRefusal) {
			t.Fatalf("el documento no muestra la sentencia del caso de uso; el cuerpo es\n%s", rec.Body.String())
		}
		// The transport passed the number as it came: the bound was NOT re-implemented here.
		if len(dashboard.queries) != 1 || dashboard.queries[0].Weeks != 0 {
			t.Fatalf("la ventana pedida = %v, se espera la que pidió el URL (0)", dashboard.queries)
		}
		if bars := strings.Count(rec.Body.String(), "<meter"); bars != 0 {
			t.Fatalf("la tendencia de una ventana rechazada dibuja %d barras", bars)
		}
	})

	t.Run("un valor que no es un número lo rechaza el transporte", func(t *testing.T) {
		dashboard := scriptedDashboard()
		panel := buildReportsPanel(t, dashboard, auth.RoleOwner)

		rec := get(panel, pathReports+"?semanas=doce", "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET ?semanas=doce = %d, se espera 200 con la sentencia", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), msgReportsWeeksUnreadable) {
			t.Fatalf("el documento no muestra la sentencia del panel; el cuerpo es\n%s", rec.Body.String())
		}
		if len(dashboard.queries) != 0 {
			t.Fatalf("un valor que no es un número llegó al caso de uso: %v", dashboard.queries)
		}
	})

	// A URL that carries `semanas` with nothing but spaces is a value the person COMPOSED, not an
	// absent one: honouring it as the default would read a request they made as a request they
	// never made (backlog reports-weeks-whitespace-defaults).
	t.Run("un valor que es sólo espacios lo rechaza el transporte", func(t *testing.T) {
		dashboard := scriptedDashboard()
		panel := buildReportsPanel(t, dashboard, auth.RoleOwner)

		rec := get(panel, pathReports+"?semanas=%20", "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET ?semanas=%%20 = %d, se espera 200 con la sentencia", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), msgReportsWeeksUnreadable) {
			t.Fatalf("un valor de sólo espacios no se rechazó como ilegible; el cuerpo es\n%s", rec.Body.String())
		}
		if len(dashboard.queries) != 0 {
			t.Fatalf("un valor de sólo espacios llegó al caso de uso como la ventana por omisión: %v", dashboard.queries)
		}
	})

	// The other half of the trim: whitespace AROUND a number is still that number, so the fix that
	// refuses the whitespace-only value cannot be "refuse anything with a space in it".
	t.Run("un valor con espacios alrededor sigue siendo su número", func(t *testing.T) {
		dashboard := scriptedDashboard()
		panel := buildReportsPanel(t, dashboard, auth.RoleOwner)

		rec := get(panel, pathReports+"?semanas=%204%20", "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET ?semanas=%%204%%20 = %d, se espera 200", rec.Code)
		}
		if strings.Contains(rec.Body.String(), msgReportsWeeksUnreadable) {
			t.Fatalf("un valor con espacios alrededor se rechazó como ilegible; el cuerpo es\n%s", rec.Body.String())
		}
		if len(dashboard.queries) != 1 || dashboard.queries[0].Weeks != 4 {
			t.Fatalf("la ventana pedida = %v, se espera una de 4 semanas", dashboard.queries)
		}
	})

	// Any integer Atoi accepts travels to the use case untouched — including a negative one, which
	// the use case refuses with ITS sentence. The transport owns no bound, and this subtest is what
	// says so out loud instead of leaving the negative branch covered only by contract (backlog
	// reports-negative-weeks-transport-unproved).
	t.Run("un entero negativo lo rechaza el caso de uso, no el transporte", func(t *testing.T) {
		dashboard := boundedDashboard()
		panel := buildReportsPanel(t, dashboard, auth.RoleOwner)

		rec := get(panel, pathReports+"?semanas=-1", "127.0.0.1:3002", boardCookies())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET ?semanas=-1 = %d, se espera 200 con la sentencia", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), reportsWindowRefusal) {
			t.Fatalf("el documento no muestra la sentencia de la ventana del caso de uso; el cuerpo es\n%s", rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), msgReportsWeeksUnreadable) {
			t.Fatalf("el rechazo de -1 vino del transporte; se espera el del caso de uso")
		}
		// The number arrived as the URL carried it: a transport that clamped or refused it here
		// would be a second owner of a product limit.
		if len(dashboard.queries) != 1 || dashboard.queries[0].Weeks != -1 {
			t.Fatalf("la ventana pedida = %v, se espera la que pidió el URL (-1)", dashboard.queries)
		}
		if bars := strings.Count(rec.Body.String(), "<meter"); bars != 0 {
			t.Fatalf("la tendencia de una ventana rechazada dibuja %d barras", bars)
		}
	})
}

// boundedDashboard is the double whose guard applies the use case's OWN window bound (1..520), so
// a subtest can prove WHICH layer refused a value: the sentence the document shows names the owner
// of the rule.
func boundedDashboard() *fakeDashboard {
	dashboard := scriptedDashboard()
	dashboard.guard = func(caller auth.Caller, query dto.DashboardQuery) error {
		if err := reportsGuard(caller, query); err != nil {
			return err
		}
		if query.Weeks < 1 || query.Weeks > 520 {
			return domain.NewSemanticError(usecase.CodeInvalidDashboardQuery, reportsWindowRefusal)
		}
		return nil
	}
	return dashboard
}
