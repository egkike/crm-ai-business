package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of RF12's loyalty report (F5 T2 + T3, specs S1/S3/S7 of
// odd/tasks/loyalty-alerts.md): the use case behind the panel's `/reportes/fidelizacion` screen —
// recurrence, inactive clients and the ranking of consumption.
//
// # What it owns
//
//   - The window. It is the DASHBOARD's rule (usecase.Dashboard, and the reason its header gives):
//     the window CLOSES at the Monday of the week of `now` and runs BACKWARDS from there, so the
//     last week is the current one. Opening it at the current week and running forward would
//     report a period the business has not lived yet. The carrier it travels in is the trend's own
//     (domain.WeeklyActivityQuery), and the day the week starts is domain.WeekStart's — this file
//     never derives a Monday of its own.
//   - The one "now". ONE read of the clock for the whole screen, so the window, the inactive
//     cutoff and the instant the report declares cannot disagree about when "now" was.
//   - The masking. The stored identifier is raw (domain.ClientActivity) and this layer is where it
//     becomes auth.MaskIdentifier's output: the view never holds a raw phone or a raw address, so
//     no template, no log line and no future reader can leak one by accident.
//   - The absent threshold. `business_profile.inactivity_days` NULL is the schema's "no reminder
//     configured" — a business decision, never an outage — so the inactive section renders EMPTY
//     with its reason instead of failing a screen whose other two sections have nothing to do with
//     it.
//
// # What it does not own
//
// The counts (domain.LoyaltyStore, and the order it documents), which clients are inactive
// (domain.InactivityStore.ListInactiveClients, the derivation F5 T1 already owns — a second copy
// here would be a second definition of "activity" that could disagree with the reminder's), and
// who may read the report: odd/tasks/internal-panel.md L4 gives the reporting surfaces to the two
// roles that configure the business, and requireDashboardReader phrases it once for both screens.

const (
	// LoyaltyWindowWeeks is the length of the loyalty window: a business quarter. It is a
	// DECLARED constant of this layer and not a request parameter, because "recurrence" is a
	// question about a period nobody configured, and letting a caller pick it would let the same
	// business read two different recurrence tables on two loads of one screen.
	//
	// Twelve is the window a person can still scan and it covers the four seasons of a year
	// once; the ceiling of the port (domain.MaxReportWeeks) is what bounds it, not this number.
	LoyaltyWindowWeeks = 12

	// LoyaltyTopLimit is how many rows the ranking answers: the panel draws ten.
	//
	// It is a constant of this layer, never a value the transport or a URL supplies — a limit is
	// a decision about what the screen is for ("the clients who consume most"), and a caller that
	// could raise it would get a client directory with an order.
	LoyaltyTopLimit = 10

	// loyaltyUnnamedClient is what a client with no stored name reads as. The schema defaults
	// display_name to '' for a client whose channel carried no name, and an empty cell in a
	// ranking is a row nobody can talk about.
	loyaltyUnnamedClient = "cliente sin nombre"
)

// The two sentences of the inactive section and of the zone, phrased here because they are
// business answers of this screen and not something a template or a store could compose.
const (
	// loyaltyInactiveUnconfigured is the ONE reason the inactive table is empty: the business
	// never chose a threshold. Without one there is no cutoff to compare against, so the section
	// says so instead of inventing a default — a default would alert about clients the business
	// never asked to be reminded of.
	loyaltyInactiveUnconfigured = "el negocio no configuró un umbral de inactividad, así que esta sección queda vacía. Configuralo en el perfil del negocio (Configuración › Perfil)."

	// loyaltyZoneRefusal is the sentence of a business with no usable timezone: the same state
	// the dashboard refuses, with the section this screen draws named instead of the trend. The
	// operator's next step is identical in both, and the startup log is what tells "never
	// configured" apart from "a stored name this binary cannot load".
	loyaltyZoneRefusal = "el negocio no tiene una zona horaria utilizable; configurala en el perfil del negocio (Configuración › Perfil) para ver el reporte de fidelización."
)

// LoyaltyClient is one row of the recurrence table or of the ranking, as the panel renders it: the
// client, the MASKED identifier, the label to read it with, and the two measures of decision L7.
type LoyaltyClient struct {
	// ClientID is the internal UUID of the client. It is what a future link to the client's
	// history would use, and it is not PII.
	ClientID string

	// DisplayName is the client's stored name, or loyaltyUnnamedClient when the row holds none.
	DisplayName string

	// Identifier is the MASKED natural identifier (auth.MaskIdentifier). The raw value stops at
	// this layer: a phone keeps its last four digits and an e-mail keeps its domain, so the
	// document can tell two clients apart without carrying either one in clear.
	Identifier string

	// Tickets is how many contacts the client had inside the window, and Bookings how many turns
	// they actually took. They are reported as the store counted them: this layer phrases, it
	// never recalculates.
	Tickets  int
	Bookings int
}

// LoyaltyInactive is one row of the inactive section: the client the reminder rule would reach,
// the label it is named by, and the instants that make it so.
type LoyaltyInactive struct {
	// ClientID is the internal UUID of the client. It is NOT what the section names the client by
	// — the report shows a person, never an id — and it stays on the carrier for the same reason
	// LoyaltyClient.ClientID does: a future link to the client's history would use it, and it is
	// not PII.
	ClientID string

	// DisplayName is the client's stored name, or loyaltyUnnamedClient when the row holds none.
	DisplayName string

	// Identifier is the MASKED natural identifier (auth.MaskIdentifier), the same field the other
	// two tables carry and masked by the same call. The raw value stops at this layer: the
	// section can tell two clients apart without carrying a phone or an address in clear.
	Identifier string

	// ActivityAt is the DERIVED activity instant, in the stored layout: the last moment anything
	// happened with this client, which is what the threshold was compared against.
	ActivityAt string
}

// LoyaltyReport is the loyalty screen's carrier: the three sections of RF12's report for one
// window and one instant, so the document draws one snapshot instead of three reads at three
// moments.
//
// It is a carrier of this package and not a dto (the dashboard's shape) because the report is
// consumed by one transport — the panel — and every value it carries is already phrased for it:
// the identifiers are masked and the labels are the screen's. A dto would only restate them.
type LoyaltyReport struct {
	// GeneratedAt is the canonical instant the whole read was taken against (one clock read), and
	// TimeZone the IANA zone the window was cut in. Both are rendered: a recurrence table whose
	// period is invisible is a number nobody can check.
	GeneratedAt string
	TimeZone    string

	// Weeks is the length of the window the report covers, so the document can say what it
	// counted instead of assuming a number.
	Weeks int

	// Recurring is the recurrence table in the store's order (turnos descending, then tickets,
	// then client id), and TopConsumers the ranking in the SAME order, bounded by LoyaltyTopLimit.
	Recurring    []LoyaltyClient
	TopConsumers []LoyaltyClient

	// Inactive is the clients past the configured threshold, oldest activity first — the
	// domain.InactivityStore order, rendered as it came.
	Inactive []LoyaltyInactive

	// InactiveNotice is the sentence that explains an EMPTY Inactive section — today, the absent
	// threshold — and it is empty whenever the section was actually measured.
	InactiveNotice string
}

// LoyaltyReports is the F5 T2/T3 use case behind the panel's loyalty screen.
type LoyaltyReports struct {
	store      domain.LoyaltyStore
	inactivity domain.InactivityStore
	profile    domain.BusinessProfileStore
	timezone   domain.BusinessTimezoneStore
	wiring     *ticketOptions
}

// NewLoyaltyReports wires the use case. Every port is required and each one answers a question no
// other layer can: the two loyalty reads, the inactive scan the reminder rule already owns, the
// profile that carries the threshold, and the business zone the window is cut in. A report missing
// one could only fail per request, which is the fail-closed construction of this package.
//
// The clock arrives through WithClock (the production default is SystemClock), which is also how a
// test holds one instant.
func NewLoyaltyReports(
	store domain.LoyaltyStore,
	inactivity domain.InactivityStore,
	profile domain.BusinessProfileStore,
	timezone domain.BusinessTimezoneStore,
	options ...TicketOption,
) (*LoyaltyReports, error) {
	if store == nil {
		return nil, errors.New("fidelización: se requiere un LoyaltyStore para leer la reincidencia y el ranking")
	}
	if inactivity == nil {
		return nil, errors.New("fidelización: se requiere un InactivityStore para la sección de inactivos")
	}
	if profile == nil {
		return nil, errors.New("fidelización: se requiere el perfil del negocio para leer el umbral de inactividad")
	}
	if timezone == nil {
		return nil, errors.New("fidelización: se requiere la zona horaria del negocio para cortar la ventana")
	}
	wiring, err := applyTicketOptions(options)
	if err != nil {
		return nil, err
	}
	return &LoyaltyReports{store: store, inactivity: inactivity, profile: profile, timezone: timezone, wiring: wiring}, nil
}

// Execute reads the loyalty report for one caller and assembles the carrier the panel renders.
//
// The order is the one every read use case of this package follows — authorization, the
// configuration the read depends on, the one instant, and then the reads — and the inactive
// section comes LAST on purpose: it is the only section that can be empty for a reason that is not
// an empty business, so a store that fails the recurrence read never spends a scan on it.
func (uc *LoyaltyReports) Execute(ctx context.Context, caller auth.Caller) (LoyaltyReport, error) {
	if err := requireDashboardReader(caller); err != nil {
		return LoyaltyReport{}, err
	}

	zone, location, err := uc.businessZone(ctx)
	if err != nil {
		return LoyaltyReport{}, err
	}

	// ONE read of the clock for the whole screen: the window, the inactive cutoff and the instant
	// the report declares all come from it, so the three sections describe the same moment.
	now := uc.wiring.clock.Now()
	instant := now.UTC().Format(domain.InstantLayout)

	// The window ENDS at the week `now` falls in and runs BACKWARDS, exactly as the dashboard's
	// does and for the same reason: a report records what happened, so the last week is this week
	// and the earlier ones are the weeks before it. Opening the window at this week would report
	// a period with no history in it.
	from := domain.WeekStart(now, location).AddDate(0, 0, -7*(LoyaltyWindowWeeks-1))
	query := domain.WeeklyActivityQuery{From: from, Weeks: LoyaltyWindowWeeks, Location: location}

	recurring, err := uc.store.ListRecurringClients(ctx, query)
	if err != nil {
		return LoyaltyReport{}, loyaltyStoreError("leer los clientes recurrentes", err)
	}

	ranking, err := uc.store.ListTopConsumers(ctx, query, LoyaltyTopLimit)
	if err != nil {
		return LoyaltyReport{}, loyaltyStoreError("leer el ranking de consumo", err)
	}

	inactive, notice, err := uc.inactiveSection(ctx, now)
	if err != nil {
		return LoyaltyReport{}, err
	}

	return LoyaltyReport{
		GeneratedAt:    instant,
		TimeZone:       zone,
		Weeks:          LoyaltyWindowWeeks,
		Recurring:      loyaltyClients(recurring),
		TopConsumers:   loyaltyClients(ranking),
		Inactive:       inactive,
		InactiveNotice: notice,
	}, nil
}

// inactiveSection assembles the inactive rows and, when there is nothing to measure, the sentence
// that explains why.
//
// The threshold is read from the profile on every request — it is business configuration the
// settings screen owns, and a report judged against the value the binary started with would keep
// describing the previous configuration. NULL (or a profile that does not exist yet) is NOT an
// error: the schema's CHECK admits only NULL or a positive number, so the two states are "no
// reminder configured" and "a threshold", and only the second one has a cutoff. Without it the
// section answers empty WITH ITS REASON and no scan happens: there is nothing to compare against.
//
// A failed READ of the profile, on the other hand, is an infrastructure failure and travels as
// one — it is not the configuration state the notice describes.
func (uc *LoyaltyReports) inactiveSection(ctx context.Context, now time.Time) ([]LoyaltyInactive, string, error) {
	profile, found, err := uc.profile.LoadBusinessProfile(ctx)
	if err != nil {
		return nil, "", loyaltyStoreError("leer el perfil del negocio", err)
	}
	if !found || profile.InactivityDays == nil {
		return make([]LoyaltyInactive, 0), loyaltyInactiveUnconfigured, nil
	}

	// The cutoff is the reminder's own rule (usecase.InactivitySweeper): `now` minus the
	// configured days, in the stored layout so it sorts against the derived activity instants.
	// An instant exactly ON the cutoff is not inactive — more than the configured days without
	// activity — and that boundary belongs to domain.InactivityStore.
	cutoff := now.AddDate(0, 0, -*profile.InactivityDays).UTC().Format(domain.InstantLayout)

	clients, err := uc.inactivity.ListInactiveClients(ctx, cutoff)
	if err != nil {
		return nil, "", loyaltyStoreError("listar los clientes inactivos", err)
	}

	inactive := make([]LoyaltyInactive, 0, len(clients))
	for _, client := range clients {
		inactive = append(inactive, LoyaltyInactive{
			ClientID:    client.ClientID,
			DisplayName: loyaltyDisplayName(client.DisplayName),
			// The raw identifier stops HERE, with the same call the other two tables use: from
			// this line on the section has nothing in clear to print, and a row with neither
			// name nor identifier reads with loyaltyDisplayName's label instead of a blank cell.
			Identifier: auth.MaskIdentifier(client.Identifier),
			ActivityAt: client.ActivityAt,
		})
	}
	return inactive, "", nil
}

// businessZone loads the business timezone and answers the name and the location the window is
// expressed in.
//
// The rule is the dashboard's (usecase.Dashboard.businessZone) and it is restated here instead of
// shared because that helper is a method of another use case: read on EVERY request rather than
// taken at construction, never defaulted to UTC — UTC is a legal business choice, so an unset
// value read as UTC would silently move the window — and one sentence for the two unusable states,
// because the operator's next step is the same in both (configure the zone).
func (uc *LoyaltyReports) businessZone(ctx context.Context) (string, *time.Location, error) {
	stored, err := uc.timezone.LoadTimezone(ctx)
	if err != nil {
		return "", nil, loyaltyStoreError("leer la zona horaria del negocio", err)
	}
	name := strings.TrimSpace(stored)
	if name == "" {
		return "", nil, newSemanticError(CodeDashboardTimezoneNotConfigured, loyaltyZoneRefusal)
	}
	location, loadErr := time.LoadLocation(name)
	if loadErr != nil {
		return "", nil, newSemanticError(CodeDashboardTimezoneNotConfigured, loyaltyZoneRefusal)
	}
	return name, location, nil
}

// loyaltyDisplayName names a client the way every table of this report names it: its stored name,
// or the product's Spanish label when the row holds none. One rule for the three tables — the row
// of the recurrence table, the row of the ranking and the row of the inactive section read alike,
// so a nameless client cannot read as a blank cell in one of them and as a label in the others.
//
// It trims, because a name of spaces is a name nobody has: the schema defaults display_name to ”
// but nothing stops a writer from storing blanks.
func loyaltyDisplayName(stored string) string {
	if name := strings.TrimSpace(stored); name != "" {
		return name
	}
	return loyaltyUnnamedClient
}

// loyaltyClients masks the identifier of every row and names the unnamed clients, in the order the
// store answered.
//
// It never returns nil: an empty business renders an empty table, and a nil slice and an empty one
// are the same table with a different amount of work for the screen.
func loyaltyClients(activity []domain.ClientActivity) []LoyaltyClient {
	rows := make([]LoyaltyClient, 0, len(activity))
	for _, client := range activity {
		rows = append(rows, LoyaltyClient{
			ClientID:    client.ClientID,
			DisplayName: loyaltyDisplayName(client.DisplayName),
			// The raw identifier stops HERE: from this line on the carrier holds the mask, so the
			// template has nothing in clear to print even if a future edit asks it to.
			Identifier: auth.MaskIdentifier(client.Identifier),
			Tickets:    client.Tickets,
			Bookings:   client.Bookings,
		})
	}
	return rows
}

// loyaltyStoreError separates the two answers a failed read can have, exactly as the dashboard's
// helper does: a *domain.SemanticError is a business refusal the adapter already phrased in
// Spanish and crosses this layer bare, while everything else is an internal failure that travels
// wrapped for the log and must collapse to a generic error at the transport's sanitization
// boundary.
func loyaltyStoreError(step string, err error) error {
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		return semantic
	}
	return fmt.Errorf("fidelización: %s: %w", step, err)
}
