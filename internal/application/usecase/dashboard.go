package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of RF17's operational dashboard (F4 T8 S2): the use
// case behind the panel's dashboard screen.
//
// # What it owns
//
// Four things, and the port (domain.DashboardStore) owns none of them:
//
//   - The window. The screen asks for a number of weeks, and this layer turns it into the
//     first local Monday the adapter demands plus the count it will draw. The window CLOSES at
//     the Monday of the week of `now` and runs BACKWARDS from there, so the last bar is the
//     current week; the port only knows `From + Weeks` forward, which is why the first Monday is
//     this week's Monday minus (weeks-1) weeks. Opening the window at the current week would draw
//     the future as a flat line of zeroes, which is the defect this contract exists to prevent.
//   - The gaps. The port answers only the weeks that HOLD a ticket; a chart that skipped an
//     empty week would join two distant weeks into one bar and lie about the trend, so every
//     week of the window is emitted here, in order, with zeroes where nothing happened.
//   - The zone. It is business data, read from the profile (domain.BusinessTimezoneStore) and
//     never defaulted to UTC: UTC is a legal business timezone, so an unset value read as UTC
//     would silently move every week of the chart.
//   - The one "now". Every table of one screen is compared against a single instant, read
//     once from the Clock port (clock.go), so the overdue numbers and the trend cannot
//     disagree about when "now" was.
//
// # What it does not own
//
// The aggregates. Which tickets are open is the configuration-derived rule the board and the
// alert sweep share, and the adapter applies it verbatim (domain.DashboardStore); the four
// answers arrive ordered and are rendered as they came. This layer also does not reconcile
// the two weekly series: created and closed come from two independent reads, and a ticket
// written between them appears in one and not the other (the accepted advisory
// reports-snapshot-not-atomic, odd/tasks/backlog.md). The dashboard reports the two reads it
// made — a snapshot of a moving system — instead of pretending to be one atomic photograph.
//
// # Visibility
//
// Owner and Admin, with the business's totals: odd/tasks/internal-panel.md L4 gives the
// dashboard to the two roles that configure the business and denies it to staff, and L55
// decision 4 says the numbers are the business's, without the area narrowing of the board.
// The assertion lives here as well as at the transport (AGENTS.md boundary contract 1): the
// panel filters the screen by role, and this is the independent barrier that still holds when
// the same use case is reached from another adapter.

// CodeInvalidDashboardQuery: the requested window is not a number of weeks the product can
// draw (fewer than one, or over domain.MaxReportWeeks). It is born here, next to the sentence
// that phrases it, for the reason CodeBookingSlotOffGrid gives: it names a request this use
// case could not even start.
const CodeInvalidDashboardQuery ErrorCode = "invalid_dashboard_query"

// CodeDashboardTimezoneNotConfigured: the business has no usable timezone, so there is no week
// to cut. Two stored states produce it — never configured, and a stored name this binary
// cannot load — and they share one sentence on purpose: the operator's next step is the same
// in both (configure the zone), and the startup log is what tells the two apart
// (cmd/server/main.go, resolveBusinessTimezone).
const CodeDashboardTimezoneNotConfigured ErrorCode = "dashboard_timezone_not_configured"

// Dashboard is the F4 T8 use case behind the panel's dashboard (RF17's operational half).
type Dashboard struct {
	store    domain.DashboardStore
	timezone domain.BusinessTimezoneStore
	wiring   *ticketOptions
}

// NewDashboard wires the use case. Both ports are required: a dashboard without a store has
// nothing to read, and one without the business zone cannot cut a single week, so each could
// only fail per request — the fail-closed construction of this package. The clock arrives
// through WithClock (the production default is SystemClock), which is also how a test holds
// one instant.
func NewDashboard(store domain.DashboardStore, timezone domain.BusinessTimezoneStore, options ...TicketOption) (*Dashboard, error) {
	if store == nil {
		return nil, errors.New("tablero: se requiere un DashboardStore para leer los agregados")
	}
	if timezone == nil {
		return nil, errors.New("tablero: se requiere la zona horaria del negocio para cortar la semana")
	}
	wiring, err := applyTicketOptions(options)
	if err != nil {
		return nil, err
	}
	return &Dashboard{store: store, timezone: timezone, wiring: wiring}, nil
}

// requireDashboardReader re-asserts the authority of the dashboard: odd/tasks/internal-panel.md
// L4 gives it to the two roles that configure the business (auth.CanManageWorkflows, the same
// predicate requireClientMerger uses) and denies it to staff, whose board is narrowed to its
// own visibility anyway.
//
// The sentence names the two roles instead of saying "tu rol no permite": a staff member who
// reads only "no podés" reasonably assumes a bug, and the sentence that names who can tells
// them who to ask.
func requireDashboardReader(caller auth.Caller) error {
	if caller.Role.CanManageWorkflows() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed,
		"solo el Owner y el Admin pueden ver el tablero operativo del negocio.")
}

// dashboardWindow validates the requested length of the trend.
//
// The bound is enforced here and not left to the adapter's own check: the screen asks for a
// number of weeks, and a request this layer cannot satisfy is refused before any read
// happens, with a sentence the panel can show in Spanish.
func dashboardWindow(query dto.DashboardQuery) (int, error) {
	if query.Weeks < 1 || query.Weeks > domain.MaxReportWeeks {
		return 0, newSemanticError(CodeInvalidDashboardQuery, fmt.Sprintf(
			"la tendencia semanal tiene que cubrir entre 1 y %d semanas.", domain.MaxReportWeeks))
	}
	return query.Weeks, nil
}

// Execute reads the dashboard for one caller and assembles the carrier the panel renders.
//
// The order is the one every read use case of this package follows: authorization, then the
// request's own rules, then the configuration the read depends on, then the reads.
func (uc *Dashboard) Execute(ctx context.Context, caller auth.Caller, query dto.DashboardQuery) (dto.DashboardReport, error) {
	if err := requireDashboardReader(caller); err != nil {
		return dto.DashboardReport{}, err
	}

	weeks, err := dashboardWindow(query)
	if err != nil {
		return dto.DashboardReport{}, err
	}

	zone, location, err := uc.businessZone(ctx)
	if err != nil {
		return dto.DashboardReport{}, err
	}

	now := uc.wiring.clock.Now()
	instant := now.UTC().Format(domain.InstantLayout)

	// The window ENDS at the week `now` falls in, and runs backwards: a trend is a
	// record of what happened, so the last bar is this week and the earlier bars are
	// the weeks before it. Opening the window at this week and running forward (the
	// first shape this use case had) draws a chart of the future — the current week
	// followed by zeroes — which is not a smaller truth, it is no information at all.
	from := domain.WeekStart(now, location).AddDate(0, 0, -7*(weeks-1))

	openByType, err := uc.store.CountOpenTicketsByType(ctx)
	if err != nil {
		return dto.DashboardReport{}, dashboardStoreError("contar los tickets abiertos por tipo", err)
	}

	overdueByType, err := uc.store.CountOverdueTicketsByType(ctx, instant)
	if err != nil {
		return dto.DashboardReport{}, dashboardStoreError("contar los tickets vencidos por tipo", err)
	}

	overdueByArea, err := uc.store.CountOverdueTicketsByArea(ctx, instant)
	if err != nil {
		return dto.DashboardReport{}, dashboardStoreError("contar los tickets vencidos por área", err)
	}

	activity, err := uc.store.WeeklyTicketActivity(ctx, domain.WeeklyActivityQuery{
		From:     from,
		Weeks:    weeks,
		Location: location,
	})
	if err != nil {
		return dto.DashboardReport{}, dashboardStoreError("leer la tendencia semanal", err)
	}

	return dto.DashboardReport{
		GeneratedAt:   instant,
		TimeZone:      zone,
		OpenByType:    dashboardGroups(openByType),
		OverdueByType: dashboardGroups(overdueByType),
		OverdueByArea: dashboardGroups(overdueByArea),
		Weekly:        dashboardWeeks(activity, from, weeks),
	}, nil
}

// dashboardZoneRefusal is the ONE sentence of CodeDashboardTimezoneNotConfigured: the unset
// value and the unloadable name share it because the operator's next step is the same in both
// (configure the zone), and the startup log is what tells the two states apart.
const dashboardZoneRefusal = "el negocio no tiene una zona horaria utilizable; configurala en el perfil del negocio (Configuración › Perfil) para ver la tendencia semanal."

// businessZone loads the business timezone and answers the name and the location the window
// is expressed in.
//
// It reads the port on EVERY request instead of taking a value at construction (the shape
// bookings.go uses, where the composition root resolves it once): the dashboard is a report
// of the present, and the zone is business data the settings surface owns — a report cut in a
// zone the binary started with would keep describing the business the previous configuration
// had. The cost is one row.
//
// A failed READ of the profile, on the other hand, is an infrastructure failure and travels as
// one: it is not the configuration state the sentence above describes.
func (uc *Dashboard) businessZone(ctx context.Context) (string, *time.Location, error) {
	stored, err := uc.timezone.LoadTimezone(ctx)
	if err != nil {
		return "", nil, dashboardStoreError("leer la zona horaria del negocio", err)
	}
	name := strings.TrimSpace(stored)
	if name == "" {
		return "", nil, newSemanticError(CodeDashboardTimezoneNotConfigured, dashboardZoneRefusal)
	}
	location, loadErr := time.LoadLocation(name)
	if loadErr != nil {
		return "", nil, newSemanticError(CodeDashboardTimezoneNotConfigured, dashboardZoneRefusal)
	}
	return name, location, nil
}

// dashboardGroups copies the port's buckets into the carrier, label and count together.
//
// It never returns nil: an empty business renders an empty table, and a nil slice and an
// empty one are the same table with a different amount of work for the screen.
func dashboardGroups(groups []domain.CountedGroup) []dto.DashboardGroup {
	counts := make([]dto.DashboardGroup, 0, len(groups))
	for _, group := range groups {
		counts = append(counts, dto.DashboardGroup{Label: group.Name, Count: group.Count})
	}
	return counts
}

// dashboardWeeks draws the trend of the whole window: every week from `from` (the local Monday
// that opens it) to `from + weeks`, in ascending order, with zeroes where nothing happened.
//
// The port answers only the weeks that HOLD a ticket (domain.WeeklyActivityQuery), and a chart
// that skipped an empty week would join two distant weeks into one bar and lie about the trend.
// So the window is the SCREEN's list here — one bar per week, always — and the store's answer is
// read into it by week label.
//
// The Mondays are advanced with AddDate over the calendar, never by adding 168-hour steps: a DST
// transition inside the window moves the wall clock with the business's own rules.
//
// Two answers cannot be drawn and are therefore not invented: a week the store did not name gets
// zeroes (what the port promises for an empty week), and a label outside the window is ignored
// because the window is the only definition of how many bars the chart has.
func dashboardWeeks(activity []domain.WeeklyActivity, from time.Time, weeks int) []dto.DashboardWeek {
	answered := make(map[string]domain.WeeklyActivity, len(activity))
	for _, week := range activity {
		answered[week.WeekStart] = week
	}

	drawn := make([]dto.DashboardWeek, 0, weeks)
	for offset := 0; offset < weeks; offset++ {
		start := from.AddDate(0, 0, 7*offset).Format(domain.WeekDateLayout)
		week := answered[start]
		drawn = append(drawn, dto.DashboardWeek{
			WeekStart: start,
			Created:   week.Created,
			Closed:    week.Closed,
		})
	}
	return drawn
}

// dashboardStoreError separates the two answers a failed read can have.
//
// A *domain.SemanticError is a business refusal the adapter already phrased in Spanish, and it
// crosses this layer bare so nothing internal — a wrapped prefix, a statement — can ride
// along into the sentence the operator reads. Everything else is an internal failure and stays
// one: it is wrapped for the log and must collapse to a generic error at the transport's
// sanitization boundary, never be dressed up as a business rejection.
func dashboardStoreError(step string, err error) error {
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		return semantic
	}
	return fmt.Errorf("tablero: %s: %w", step, err)
}
