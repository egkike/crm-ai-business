package usecase_test

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application half of RF12's loyalty report (F5 T2, specs S1/S3/S7): the use
// case behind the panel's `/reportes/fidelizacion` screen — recurrence, inactive clients and
// the ranking of consumption, with the two measures of decision L7.
//
// What is pinned here is the use case's own contract and not the adapter's (the repository
// suite owns the SQL): who may read it, the window it asks for and that it costs ONE read of
// the clock, the masking of the identifier before the view ever sees it, and the two states
// the inactive section has to survive — no threshold configured, and a store that fails.

const (
	// loyaltyNow is the instant this suite's clock holds: a Thursday in the business zone, so
	// the local Monday of its week is neither "today" nor "yesterday" and cannot be right by
	// accident.
	loyaltyNow = "2026-03-12T15:00:00.000Z"

	// loyaltyZone is the business timezone the window is cut in, three hours behind UTC: a real
	// zone, which is what makes the local Monday differ from the UTC one at the edges of a day.
	loyaltyZone = "America/Argentina/Buenos_Aires"

	// loyaltyRoleRefusal is the sentence the use case phrases for a role that may not read the
	// report (usecase.requireDashboardReader). It is asserted verbatim: the rule has one owner.
	loyaltyRoleRefusal = "solo el Owner y el Admin pueden ver el tablero operativo del negocio."

	// loyaltyUnnamed is the Spanish label an unnamed client reads as, instead of an empty cell.
	loyaltyUnnamed = "cliente sin nombre"
)

// fakeLoyaltyStore is the domain.LoyaltyStore double: the two answers it was scripted with,
// their failures, and the queries and limits it actually received.
type fakeLoyaltyStore struct {
	recurring []domain.ClientActivity
	ranking   []domain.ClientActivity

	recurringErr error
	rankingErr   error

	calls   []string
	queries []domain.WeeklyActivityQuery
	limits  []int
}

func (f *fakeLoyaltyStore) ListRecurringClients(_ context.Context, query domain.WeeklyActivityQuery) ([]domain.ClientActivity, error) {
	f.calls = append(f.calls, "recurrentes")
	f.queries = append(f.queries, query)
	return f.recurring, f.recurringErr
}

func (f *fakeLoyaltyStore) ListTopConsumers(_ context.Context, query domain.WeeklyActivityQuery, limit int) ([]domain.ClientActivity, error) {
	f.calls = append(f.calls, "ranking")
	f.queries = append(f.queries, query)
	f.limits = append(f.limits, limit)
	return f.ranking, f.rankingErr
}

// fakeLoyaltyInactivity is the domain.InactivityStore double the inactive section consumes. It
// records the cutoff it was asked with, which is the whole assertion of the threshold rule.
type fakeLoyaltyInactivity struct {
	clients []domain.InactiveClient
	err     error

	cutoffs []string
}

func (f *fakeLoyaltyInactivity) ListInactiveClients(_ context.Context, cutoff string) ([]domain.InactiveClient, error) {
	f.cutoffs = append(f.cutoffs, cutoff)
	return f.clients, f.err
}

// InsertInactivityAlert satisfies the port and refuses: the report is a read surface, and an
// alert written from a screen would be a second producer of the reminder.
func (f *fakeLoyaltyInactivity) InsertInactivityAlert(context.Context, domain.Alert, string) (bool, error) {
	return false, errors.New("el reporte de fidelización no encola recordatorios")
}

// loyaltyFixture is one loyalty report wired over the doubles: the two reads, the inactivity
// scan, the business profile that carries the threshold, the stored zone and a held clock.
type loyaltyFixture struct {
	store      *fakeLoyaltyStore
	inactivity *fakeLoyaltyInactivity
	profile    *fakeBusinessProfile
	zone       *fakeDashboardZone
	clock      *fakeClock
	uc         *usecase.LoyaltyReports
}

// newLoyaltyFixture wires the use case with the threshold days the test asks for (nil is the
// schema's NULL: no reminder configured) and the clock pinned to instant.
func newLoyaltyFixture(t *testing.T, instant string, inactivityDays *int) *loyaltyFixture {
	t.Helper()
	fixture := &loyaltyFixture{
		store:      &fakeLoyaltyStore{},
		inactivity: &fakeLoyaltyInactivity{},
		profile: &fakeBusinessProfile{
			profile: domain.BusinessProfile{InactivityDays: inactivityDays},
			found:   true,
		},
		zone:  &fakeDashboardZone{name: loyaltyZone},
		clock: newFakeClock(t, instant),
	}
	uc, err := usecase.NewLoyaltyReports(fixture.store, fixture.inactivity, fixture.profile, fixture.zone,
		usecase.WithClock(fixture.clock))
	if err != nil {
		t.Fatalf("NewLoyaltyReports() error inesperado: %v", err)
	}
	fixture.uc = uc
	return fixture
}

// loyaltyLocation is the location of the configured business zone.
func loyaltyLocation(t *testing.T) *time.Location {
	t.Helper()
	location, err := time.LoadLocation(loyaltyZone)
	if err != nil {
		t.Fatalf("cargar la zona %s: %v", loyaltyZone, err)
	}
	return location
}

// loyaltyOwner is the caller every authorized read uses.
func loyaltyOwner() auth.Caller {
	return auth.Caller{ID: dashboardOwnerID, Role: auth.RoleOwner}
}

// loyaltyCells renders the report's rows as "identifier tickets/bookings name", so a failure
// shows the two measures, the masking result and the label in one line.
func loyaltyCells(rows []usecase.LoyaltyClient) []string {
	cells := make([]string, 0, len(rows))
	for _, row := range rows {
		cells = append(cells, row.Identifier+" "+strconv.Itoa(row.Tickets)+"/"+strconv.Itoa(row.Bookings)+" "+row.DisplayName)
	}
	return cells
}

// TestNewLoyaltyReportsRequiresEveryPort pins the fail-closed construction of this package: a
// report missing a port could only fail on the request that needed it.
func TestNewLoyaltyReportsRequiresEveryPort(t *testing.T) {
	store := &fakeLoyaltyStore{}
	inactivity := &fakeLoyaltyInactivity{}
	profile := &fakeBusinessProfile{}
	zone := &fakeDashboardZone{name: loyaltyZone}

	cases := map[string]func() (*usecase.LoyaltyReports, error){
		"sin store": func() (*usecase.LoyaltyReports, error) {
			return usecase.NewLoyaltyReports(nil, inactivity, profile, zone)
		},
		"sin inactividad": func() (*usecase.LoyaltyReports, error) { return usecase.NewLoyaltyReports(store, nil, profile, zone) },
		"sin perfil": func() (*usecase.LoyaltyReports, error) {
			return usecase.NewLoyaltyReports(store, inactivity, nil, zone)
		},
		"sin zona": func() (*usecase.LoyaltyReports, error) {
			return usecase.NewLoyaltyReports(store, inactivity, profile, nil)
		},
		"con reloj nulo": func() (*usecase.LoyaltyReports, error) {
			return usecase.NewLoyaltyReports(store, inactivity, profile, zone, usecase.WithClock(nil))
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			uc, err := build()
			if err == nil {
				t.Fatalf("NewLoyaltyReports() con %s = %+v, se esperaba un rechazo", name, uc)
			}
			if uc != nil {
				t.Fatalf("NewLoyaltyReports() con %s devolvió un caso de uso utilizable", name)
			}
		})
	}
}

// TestLoyaltyReportsRefuseEveryRoleBelowOwnerAndAdmin pins the double RBAC of AGENTS.md boundary
// contract 1: staff and a client are refused with the role code and the sentence that names who
// may read it, and NOTHING is read — not the store, not the profile, not the zone.
func TestLoyaltyReportsRefuseEveryRoleBelowOwnerAndAdmin(t *testing.T) {
	days := 30
	for _, caller := range []auth.Caller{
		{ID: dashboardStaffID, Role: auth.RoleStaff},
		{ID: dashboardClientID, Role: auth.RoleClient},
		{ID: "", Role: ""},
	} {
		fixture := newLoyaltyFixture(t, loyaltyNow, &days)

		report, err := fixture.uc.Execute(context.Background(), caller)
		if err == nil {
			t.Fatalf("Execute(rol %q) = %+v, se esperaba un rechazo", caller.Role, report)
		}
		semantic, ok := err.(*domain.SemanticError)
		if !ok {
			t.Fatalf("Execute(rol %q) devolvió %T (%v), se esperaba un error semántico", caller.Role, err, err)
		}
		if semantic.Code() != domain.CodeRoleNotAllowed {
			t.Fatalf("Execute(rol %q) devolvió el código %q, se esperaba %q", caller.Role, semantic.Code(), domain.CodeRoleNotAllowed)
		}
		if semantic.Message() != loyaltyRoleRefusal {
			t.Fatalf("Execute(rol %q) = %q, se esperaba %q", caller.Role, semantic.Message(), loyaltyRoleRefusal)
		}
		if len(fixture.store.calls) != 0 {
			t.Fatalf("Execute(rol %q) leyó el store: %v", caller.Role, fixture.store.calls)
		}
		if len(fixture.profile.loyalties) != 0 || fixture.profile.reads != 0 {
			t.Fatalf("Execute(rol %q) leyó el perfil del negocio", caller.Role)
		}
		if fixture.zone.calls != 0 {
			t.Fatalf("Execute(rol %q) leyó la zona horaria", caller.Role)
		}
		if fixture.clock.reads != 0 {
			t.Fatalf("Execute(rol %q) leyó el reloj", caller.Role)
		}
	}
}

// TestLoyaltyReportsMaskTheIdentifier pins the PII rule of AGENTS.md as the screen depends on it:
// the identifier the view receives is the MASKED one, the raw value never leaves this layer, and
// a client with no stored name reads with the Spanish label instead of an empty cell.
func TestLoyaltyReportsMaskTheIdentifier(t *testing.T) {
	days := 30
	fixture := newLoyaltyFixture(t, loyaltyNow, &days)

	const (
		rawPhone = "+5491145678901"
		rawEmail = "duenia.del.local@example.com"
	)
	fixture.store.recurring = []domain.ClientActivity{
		{ClientID: dashboardOwnerID, DisplayName: "Ana", Identifier: rawPhone, Tickets: 3, Bookings: 2},
		{ClientID: dashboardStaffID, DisplayName: "", Identifier: rawEmail, Tickets: 2, Bookings: 0},
	}
	fixture.store.ranking = fixture.store.recurring

	report, err := fixture.uc.Execute(context.Background(), loyaltyOwner())
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	want := []string{auth.MaskIdentifier(rawPhone) + " 3/2 Ana", auth.MaskIdentifier(rawEmail) + " 2/0 " + loyaltyUnnamed}
	for name, rows := range map[string][]usecase.LoyaltyClient{
		"recurrentes": report.Recurring,
		"ranking":     report.TopConsumers,
	} {
		if got := loyaltyCells(rows); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s = %v, se esperaba %v", name, got, want)
		}
	}

	// The raw values are absent from EVERY string the view can render — the identifier is the
	// only field that carried them, and it now carries the mask.
	rendered := strings.Join(loyaltyCells(report.Recurring), "\n") + "\n" + strings.Join(loyaltyCells(report.TopConsumers), "\n")
	for _, raw := range []string{rawPhone, rawEmail, "duenia.del.local"} {
		if strings.Contains(rendered, raw) {
			t.Fatalf("el identificador crudo %q llegó a la vista: %v", raw, rendered)
		}
	}
}

// TestLoyaltyReportsLeaveTheInactiveSectionEmptyWithoutAThreshold pins the state the schema calls
// "no reminder configured": a NULL inactivity_days is NOT an error and does NOT fail the screen —
// the section renders empty with its reason — and no inactive scan is even attempted, because
// without a threshold there is no cutoff to compare against.
func TestLoyaltyReportsLeaveTheInactiveSectionEmptyWithoutAThreshold(t *testing.T) {
	fixture := newLoyaltyFixture(t, loyaltyNow, nil)
	fixture.store.recurring = []domain.ClientActivity{
		{ClientID: dashboardOwnerID, DisplayName: "Ana", Identifier: "+5491145678901", Tickets: 2, Bookings: 0},
	}

	report, err := fixture.uc.Execute(context.Background(), loyaltyOwner())
	if err != nil {
		t.Fatalf("Execute() con el umbral NULL devolvió error: %v", err)
	}

	if len(report.Inactive) != 0 {
		t.Fatalf("la sección de inactivos sin umbral = %v, se esperaba vacía", report.Inactive)
	}
	if strings.TrimSpace(report.InactiveNotice) == "" {
		t.Fatal("la sección de inactivos sin umbral no dice por qué está vacía")
	}
	if !strings.Contains(report.InactiveNotice, "umbral") {
		t.Fatalf("la razón de la sección vacía no nombra el umbral: %q", report.InactiveNotice)
	}
	if len(fixture.inactivity.cutoffs) != 0 {
		t.Fatalf("sin umbral se barrió la inactividad igual: %v", fixture.inactivity.cutoffs)
	}
	// The rest of the screen is untouched by the absent configuration: recurrence is still read.
	if len(report.Recurring) != 1 {
		t.Fatalf("la reincidencia sin umbral = %v, se esperaba la fila del negocio", loyaltyCells(report.Recurring))
	}
}

// TestLoyaltyReportsFindTheInactiveClientsWithTheConfiguredCutoff pins the derivation of the
// cutoff: one read of the clock for the whole screen, minus the configured days, in the canonical
// stored layout — the shape the stored activity instants sort against.
func TestLoyaltyReportsFindTheInactiveClientsWithTheConfiguredCutoff(t *testing.T) {
	days := 30
	fixture := newLoyaltyFixture(t, loyaltyNow, &days)
	fixture.inactivity.clients = []domain.InactiveClient{
		{ClientID: dashboardClientID, ActivityAt: "2026-01-05T10:00:00.000Z"},
	}

	report, err := fixture.uc.Execute(context.Background(), loyaltyOwner())
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	now := time.Date(2026, time.March, 12, 15, 0, 0, 0, time.UTC)
	want := now.AddDate(0, 0, -days).Format(domain.InstantLayout)
	if got := fixture.inactivity.cutoffs; !reflect.DeepEqual(got, []string{want}) {
		t.Fatalf("corte de inactividad = %v, se esperaba %q", got, want)
	}
	if len(report.Inactive) != 1 || report.Inactive[0].ClientID != dashboardClientID ||
		report.Inactive[0].ActivityAt != "2026-01-05T10:00:00.000Z" {
		t.Fatalf("la sección de inactivos = %+v, se esperaba el cliente con su último instante", report.Inactive)
	}
	if report.InactiveNotice != "" {
		t.Fatalf("una sección con umbral declara un aviso: %q", report.InactiveNotice)
	}
}

// TestLoyaltyReportsMaskTheInactiveIdentifier pins the same PII rule for the THIRD table: the
// inactive section names the client by its person, so the carrier receives the MASKED identifier
// and never the raw phone or address the store answered, and a row with neither name nor
// identifier falls back to the product's Spanish label instead of an empty cell.
func TestLoyaltyReportsMaskTheInactiveIdentifier(t *testing.T) {
	days := 30
	fixture := newLoyaltyFixture(t, loyaltyNow, &days)

	const (
		rawPhone = "+5491145678901"
		rawEmail = "duenia.del.local@example.com"
	)
	fixture.inactivity.clients = []domain.InactiveClient{
		{ClientID: dashboardClientID, DisplayName: "Ana", Identifier: rawPhone, ActivityAt: "2026-01-05T10:00:00.000Z"},
		{ClientID: dashboardStaffID, DisplayName: "", Identifier: rawEmail, ActivityAt: "2026-01-06T10:00:00.000Z"},
		{ClientID: dashboardOwnerID, DisplayName: "", Identifier: "", ActivityAt: "2026-01-07T10:00:00.000Z"},
	}

	report, err := fixture.uc.Execute(context.Background(), loyaltyOwner())
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	// The three rows as "name|identifier": the mask in the second field is the assertion, and the
	// third row has neither datum and therefore reads with the label the other two tables use.
	cells := make([]string, 0, len(report.Inactive))
	for _, row := range report.Inactive {
		cells = append(cells, row.DisplayName+"|"+row.Identifier)
	}
	want := []string{
		"Ana|" + auth.MaskIdentifier(rawPhone),
		loyaltyUnnamed + "|" + auth.MaskIdentifier(rawEmail),
		loyaltyUnnamed + "|",
	}
	if !reflect.DeepEqual(cells, want) {
		t.Fatalf("inactivos = %v, se esperaba %v", cells, want)
	}

	// The raw values are absent from EVERYTHING the carrier renders.
	rendered := strings.Join(cells, "\n")
	for _, raw := range []string{rawPhone, rawEmail, "duenia.del.local"} {
		if strings.Contains(rendered, raw) {
			t.Fatalf("el identificador crudo %q llegó a la vista: %v", raw, rendered)
		}
	}

	// The instants the section was judged by travel untouched: masking a label cannot move a fact
	// that is part of the reminder's key.
	for i, want := range []string{"2026-01-05T10:00:00.000Z", "2026-01-06T10:00:00.000Z", "2026-01-07T10:00:00.000Z"} {
		if got := report.Inactive[i].ActivityAt; got != want {
			t.Fatalf("el instante de la fila %d = %q, se esperaba %q", i, got, want)
		}
	}
}

// TestLoyaltyReportsAskForTheWindowTheClockDictates pins the window contract, which is the
// dashboard's rule applied to the loyalty reads: it CLOSES at the Monday of the week of `now` and
// runs BACKWARDS from it, so the last week is the current one; and the whole screen costs ONE
// read of the clock, so its three sections cannot disagree about when "now" was.
func TestLoyaltyReportsAskForTheWindowTheClockDictates(t *testing.T) {
	days := 30
	fixture := newLoyaltyFixture(t, loyaltyNow, &days)

	report, err := fixture.uc.Execute(context.Background(), loyaltyOwner())
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}

	location := loyaltyLocation(t)
	// The local Monday of 2026-03-12 is 2026-03-09; twelve weeks end there and start 77 days
	// earlier, on 2025-12-22. Both dates are written out so the assertion cannot agree with a
	// wrong implementation by re-deriving what it derives.
	opening := time.Date(2025, time.December, 22, 0, 0, 0, 0, location)

	if len(fixture.store.queries) != 2 {
		t.Fatalf("el store recibió %d consultas, se esperaban dos (recurrencia y ranking)", len(fixture.store.queries))
	}
	for _, query := range fixture.store.queries {
		if !query.From.Equal(opening) {
			t.Fatalf("la ventana abre en %s, se esperaba el lunes local %s",
				query.From.In(location).Format(time.RFC3339), opening.Format(time.RFC3339))
		}
		if query.Weeks != usecase.LoyaltyWindowWeeks {
			t.Fatalf("la ventana cubre %d semanas, se esperaban %d", query.Weeks, usecase.LoyaltyWindowWeeks)
		}
		if query.Location == nil || query.Location.String() != loyaltyZone {
			t.Fatalf("la ventana se corta en %v, se esperaba la zona del negocio %q", query.Location, loyaltyZone)
		}
	}
	if report.Weeks != usecase.LoyaltyWindowWeeks {
		t.Fatalf("el reporte declara %d semanas, se esperaban %d", report.Weeks, usecase.LoyaltyWindowWeeks)
	}

	// The ranking's ceiling is a declared constant of this layer, never a value a caller sends.
	if want := []int{usecase.LoyaltyTopLimit}; !reflect.DeepEqual(fixture.store.limits, want) {
		t.Fatalf("el límite del ranking = %v, se esperaba %v", fixture.store.limits, want)
	}

	// One clock read for the whole screen, and the instant it answered is the one the carrier
	// reports and the inactive cutoff is derived from.
	if fixture.clock.reads != 1 {
		t.Fatalf("el reloj se leyó %d veces, se esperaba una sola", fixture.clock.reads)
	}
	if report.GeneratedAt != loyaltyNow {
		t.Fatalf("el instante del reporte = %q, se esperaba %q", report.GeneratedAt, loyaltyNow)
	}
	if report.TimeZone != loyaltyZone {
		t.Fatalf("la zona del reporte = %q, se esperaba %q", report.TimeZone, loyaltyZone)
	}
}

// TestLoyaltyReportsRefuseWithoutABusinessZone pins the fail-closed configuration the dashboard
// shares: with no usable zone there is no Monday to close the window on, so the screen is refused
// with a Spanish sentence instead of being cut in an invented default.
func TestLoyaltyReportsRefuseWithoutABusinessZone(t *testing.T) {
	days := 30
	for name, stored := range map[string]string{"sin configurar": "", "con un nombre inválido": "Marte/Olympus"} {
		t.Run(name, func(t *testing.T) {
			fixture := newLoyaltyFixture(t, loyaltyNow, &days)
			fixture.zone.name = stored

			report, err := fixture.uc.Execute(context.Background(), loyaltyOwner())
			if err == nil {
				t.Fatalf("Execute() con la zona %s = %+v, se esperaba un rechazo", name, report)
			}
			semantic, ok := err.(*domain.SemanticError)
			if !ok {
				t.Fatalf("Execute() con la zona %s devolvió %T (%v), se esperaba un error semántico", name, err, err)
			}
			if !strings.Contains(semantic.Message(), "zona horaria") {
				t.Fatalf("Execute() con la zona %s = %q, se esperaba la sentencia de la zona", name, semantic.Message())
			}
			if len(fixture.store.calls) != 0 {
				t.Fatalf("Execute() con la zona %s leyó el store: %v", name, fixture.store.calls)
			}
		})
	}
}

// TestLoyaltyReportsCollapseAStoreFailure pins AGENTS.md boundary contract 2 from this layer's
// side: a failed read is an internal failure (it travels wrapped, so the transport collapses it
// to the panel's 500) while a business refusal the adapter phrased in Spanish crosses bare.
func TestLoyaltyReportsCollapseAStoreFailure(t *testing.T) {
	days := 30
	fixture := newLoyaltyFixture(t, loyaltyNow, &days)
	fixture.store.recurringErr = errors.New("SQLITE_BUSY: el motor no pudo tomar el lock")

	if _, err := fixture.uc.Execute(context.Background(), loyaltyOwner()); err == nil {
		t.Fatal("Execute() con el store roto no devolvió error")
	} else {
		var semantic *domain.SemanticError
		if errors.As(err, &semantic) {
			t.Fatalf("Execute() con el store roto devolvió un error semántico: %v", semantic)
		}
		if !strings.Contains(err.Error(), "SQLITE_BUSY") {
			t.Fatalf("Execute() perdió la causa interna: %v", err)
		}
	}

	// The other direction: a semantic refusal of the adapter is not wrapped into an internal one.
	// The limit rejection of ListTopConsumers is that shape (domain.CodeInvalidReportLimit, backlog
	// row R3-002 of review-2de1e4cc9f8d048f): a business refusal with its own code and sentence,
	// never the generic internal failure the panel would collapse into a 500.
	fixture = newLoyaltyFixture(t, loyaltyNow, &days)
	fixture.store.rankingErr = domain.NewSemanticError(domain.CodeInvalidReportLimit, "el ranking de consumo requiere un límite mayor que cero; se recibió 0.")

	if _, err := fixture.uc.Execute(context.Background(), loyaltyOwner()); err == nil {
		t.Fatal("Execute() con el ranking rechazado no devolvió error")
	} else {
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			t.Fatalf("Execute() devolvió %T (%v), se esperaba el error semántico del adaptador", err, err)
		}
		if semantic.Code() != domain.CodeInvalidReportLimit {
			t.Fatalf("Execute() code = %q, se esperaba %q", semantic.Code(), domain.CodeInvalidReportLimit)
		}
		if semantic.Message() != "el ranking de consumo requiere un límite mayor que cero; se recibió 0." {
			t.Fatalf("Execute() = %q, se esperaba la sentencia del adaptador", semantic.Message())
		}
	}
}
