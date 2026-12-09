package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the loyalty report of RF12/F5 (odd/tasks/loyalty-alerts.md, T2 read + T3 screen): ONE
// read-only document that draws the three sections the requirement names — recurrence, inactive
// clients and the ranking of consumption — with the TWO measures decision L7 declares: tickets
// (every contact, a pure enquiry included) and turnos (actual use of the service).
//
// The boundaries that shape it, because each one is easy to move by accident:
//
//   - Nothing here decides a business question. Who may read the report (the same Owner/Admin rule
//     as the dashboard, re-asserted inside the use case), how long the window is, which local Monday
//     it closes on, the ranking's limit, the inactive cutoff and the MASKING of every identifier are
//     ALL the use case's (usecase.LoyaltyReports). This file maps an answer to a document.
//   - A GET and nothing else: no form, no POST, no CSRF verification, and not even the query key the
//     dashboard's trend reads — the loyalty window is a declared constant of the application layer,
//     so there is no number in the URL for this screen to pass along.
//   - Only a *domain.SemanticError reaches the person; every other failure is the panel's generic 500
//     (AGENTS.md boundary contract 2). The refusal is rendered VERBATIM: the rule that phrased it has
//     one owner, and a second copy here would be a second owner of a sentence the operator reads.
//   - The identifiers arrive MASKED (auth.MaskIdentifier, applied in the use case) and this document
//     prints the field as it came. There is no raw phone or raw e-mail in the view at all, which is
//     what makes "the template never leaks one" a property of the data instead of a promise.

// pathLoyaltyReports is the loyalty screen's route. It sits UNDER the dashboard's path on purpose:
// the two are the reporting surface of RF17, and the panel's navigation reads the hierarchy from the
// URL. The literal is the product's own Spanish word, like pathReports.
const pathLoyaltyReports = "/reportes/fidelizacion"

// LoyaltyReporter is the loyalty use case as this transport needs it: one read, answering the
// carrier of the whole screen or a business refusal. *usecase.LoyaltyReports satisfies it, and the
// narrow interface is what keeps this package's tests free of SQLite.
//
// The query travels as NO parameter: the window and the ranking's limit are declared constants of
// the use case, so a screen that wanted a different period would be a decision, not a request.
type LoyaltyReporter interface {
	Execute(ctx context.Context, caller auth.Caller) (usecase.LoyaltyReport, error)
}

// LoyaltyDependencies is the wiring of the loyalty screen. One value, validated together at
// composition like every other surface (Board, Workflow, Settings, Clients, Reports), so the pieces
// that make the document arrive together — and a panel that cannot compose it refuses to start
// instead of answering a Spanish 404 on a route its own navigation offers.
type LoyaltyDependencies struct {
	// Report is the read of the whole screen: the recurrence table, the ranking, the inactive
	// section and the masking, authorized by its own role rule and cut in the business zone.
	Report LoyaltyReporter
}

// validate refuses partial wiring, one missing port per message: a screen missing one could only
// fail on the request that needed it.
func (d *LoyaltyDependencies) validate() error {
	if d.Report == nil {
		return errors.New("panel web: se requiere el caso de uso del reporte de fidelización")
	}
	return nil
}

// loyaltyView is everything the loyalty document renders. It is built by the handler and read by the
// template: it carries no use case and no store, so nothing in it can reach past the transport's own
// decisions.
type loyaltyView struct {
	// GeneratedAt is the canonical instant the whole read was taken against, TimeZone the IANA zone
	// the window was cut in, and Weeks the length of the window. All three are rendered: a recurrence
	// table whose period is invisible is a number nobody can check.
	GeneratedAt string
	TimeZone    string
	Weeks       int

	// The three sections, in the order the screen reads them and in the order the use case answered.
	Recurring    []loyaltyRow
	Inactive     []loyaltyInactiveRow
	TopConsumers []loyaltyRow

	// InactiveNotice is the sentence of an inactive section that was NOT measured — today, no
	// threshold configured — and it is empty when the section carries rows or an honest empty state.
	InactiveNotice string

	// RecurringMax and RankingMax are the ranges the bars of each table are drawn against: the
	// largest of the two measures of THAT table, with a floor of 1 (a report where nothing happened
	// draws empty bars, and a range of zero would be no range at all).
	//
	// They are two ranges and not one, decided here: the recurrence table and the ranking are two
	// different populations and two different orders — recurrence gathers the clients who came back,
	// the ranking is cut by consumption — so a client who only wrote (many tickets, no booking) can
	// sit in the first table and NOT in the ranking, and a single range would then draw the leader of
	// the ranking at a fraction of the bar it owns (review-2de1e4cc9f8d048f, R3-003). A bar means
	// "relative to the biggest row of THIS table", which is the only comparison the two tables make
	// internally; the counts travel printed beside every bar, so no number is lost by not being
	// comparable across tables.
	RecurringMax int
	RankingMax   int

	// Notice is the sentence of a read that was refused — the role, or the unset business zone — and
	// it replaces the report entirely: a refusal is not an empty business, so no table is drawn next
	// to it. Empty when the read succeeded.
	Notice string
}

// loyaltyRow is one client row of the recurrence table or of the ranking: the two facts that name the
// client and the two measures of decision L7, each count WITH its noun.
type loyaltyRow struct {
	// DisplayName is the client's name, or the use case's Spanish label for a client whose row holds
	// none. It is never empty.
	DisplayName string

	// Identifier is the MASKED natural identifier (auth.MaskIdentifier). The raw value does not
	// exist in this struct, so no template, no attribute and no link can print it.
	Identifier string

	// Tickets and Bookings are the measures as the use case reported them, and the values the bars
	// are drawn with. The Text fields are the same numbers with their noun ("3 tickets", "2 turnos"):
	// design/system.md — a count never travels alone.
	Tickets      int
	Bookings     int
	TicketsText  string
	BookingsText string
}

// loyaltyInactiveRow is one row of the inactive section: the person the reminder rule would reach,
// the identifier it is told apart by, and the derived instant it was judged by.
type loyaltyInactiveRow struct {
	// DisplayName is the client's name, or the use case's Spanish label for a client whose row holds
	// none. It is never empty.
	DisplayName string

	// Identifier is the MASKED natural identifier (auth.MaskIdentifier), exactly as loyaltyRow's is:
	// the raw value does not exist here, so this section cannot leak one either. It is EMPTY for a
	// client whose row carries no identifier, which the composed cell handles.
	Identifier string

	// ActivityAt is the derived last-activity instant, in the stored layout. It is rendered as it came:
	// it is part of the reminder's dedupe key, and reformatting it here would describe a different
	// moment than the one the alert was queued against.
	ActivityAt string
}

// handleLoyaltyReports answers the loyalty screen's ONE route: `GET /reportes/fidelizacion`.
//
// The method is checked HERE and not in the mux pattern, exactly as every other document of this
// panel does: a refusal has to be a Spanish document with its `Allow` header, and the mux's own 405 is
// a bare English line. The order is the panel's: the session, the caller whose role is read from the
// rows on every request, and then the read.
func (h *Handler) handleLoyaltyReports(w http.ResponseWriter, r *http.Request, session sessionState) {
	if !h.requireMethod(w, r, http.MethodGet) {
		return
	}
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller del reporte de fidelización: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	if !ok {
		// The session resolved, but the account behind it may no longer act: the same answer an
		// unauthenticated document gets, because there is nothing to tell apart for the person.
		redirectToLogin(w, r)
		return
	}

	report, err := h.deps.Loyalty.Report.Execute(r.Context(), caller)
	if err != nil {
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			// A broken read is the panel's one 500, never an empty report dressed as "nobody came
			// back" and never a store message shown to the person.
			log.Printf("panel: no se pudo leer el reporte de fidelización: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		h.renderLoyaltyPage(w, &loyaltyView{Notice: semantic.Message()})
		return
	}

	h.renderLoyaltyPage(w, newLoyaltyView(report))
}

// newLoyaltyView assembles the document from the report the use case answered.
//
// It converts nothing and computes no aggregate: the labels, the counts, the order and the masking are
// the carrier's. The three things it adds are presentational and cannot move a number — the noun each
// count is read with, and the range each of the two client tables is drawn against.
func newLoyaltyView(report usecase.LoyaltyReport) *loyaltyView {
	view := &loyaltyView{
		GeneratedAt:    report.GeneratedAt,
		TimeZone:       report.TimeZone,
		Weeks:          report.Weeks,
		Recurring:      loyaltyRows(report.Recurring),
		TopConsumers:   loyaltyRows(report.TopConsumers),
		Inactive:       make([]loyaltyInactiveRow, 0, len(report.Inactive)),
		InactiveNotice: report.InactiveNotice,
		// The floor of both ranges, for the same reason: a report where nothing happened draws empty
		// bars instead of a range of zero, which is no range.
		RecurringMax: 1,
		RankingMax:   1,
	}
	for _, client := range report.Inactive {
		view.Inactive = append(view.Inactive, loyaltyInactiveRow{
			DisplayName: client.DisplayName,
			Identifier:  client.Identifier,
			ActivityAt:  client.ActivityAt,
		})
	}
	// One range per table, each measured over its OWN rows: see loyaltyView's field docs for why the
	// document does not share one.
	for _, client := range report.Recurring {
		view.RecurringMax = max(view.RecurringMax, client.Tickets, client.Bookings)
	}
	for _, client := range report.TopConsumers {
		view.RankingMax = max(view.RankingMax, client.Tickets, client.Bookings)
	}
	return view
}

// loyaltyRows turns the carrier's clients into the rows of one table, phrasing each count with its
// noun. A nil slice stays an empty table: the document still draws its headings and its empty state.
func loyaltyRows(clients []usecase.LoyaltyClient) []loyaltyRow {
	rows := make([]loyaltyRow, 0, len(clients))
	for _, client := range clients {
		rows = append(rows, loyaltyRow{
			DisplayName:  client.DisplayName,
			Identifier:   client.Identifier,
			Tickets:      client.Tickets,
			Bookings:     client.Bookings,
			TicketsText:  loyaltyCountText(client.Tickets, "ticket", "tickets"),
			BookingsText: loyaltyCountText(client.Bookings, "turno", "turnos"),
		})
	}
	return rows
}

// loyaltyCountText phrases one count with its noun, in the product's voice: "1 turno" and "2 turnos".
// A count of zero is phrased too, because a client who only writes is a DRAWN client with no turn,
// and an empty cell would read as "unknown" instead of "none".
func loyaltyCountText(count int, one, many string) string {
	if count == 1 {
		return "1 " + one
	}
	return strconv.Itoa(count) + " " + many
}

// renderLoyaltyPage writes the loyalty document.
//
// The status is always 200 for a rendered answer: a refusal is the use case's sentence about a page
// that exists (the panel's idiom for a read, see renderReportsPage), not a status the person could act
// on differently. No CSRF token is minted — this document has no form.
func (h *Handler) renderLoyaltyPage(w http.ResponseWriter, view *loyaltyView) {
	h.render(w, http.StatusOK, templateLoyalty, pageData{
		Stylesheet: h.stylesheetURL(),
		Loyalty:    view,
	})
}
