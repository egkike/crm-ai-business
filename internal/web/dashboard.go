package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the operational dashboard of RF17's F4 half (odd/tasks/internal-panel.md, T8 S3): ONE
// read-only document that draws the counts of open and overdue tickets by type and by area, and the
// weekly trend of created and closed tickets of a window.
//
// The boundaries that shape it, because each one is easy to move by accident:
//
//   - Nothing here decides a business question. Who may read the dashboard (Owner and Admin, with
//     the business's totals — L55 decision 4), how many weeks the window may cover, which local
//     Monday a ticket belongs to, and how many bars the window has are ALL the use case's
//     (usecase.Dashboard), re-asserted inside it. This file maps a query to dto.DashboardQuery and an
//     answer to a document.
//   - A GET and nothing else: no form, no POST, no CSRF verification. The panel's token is verified
//     only on writes (login.go, board.go), and this screen writes nothing — it also MINTS none,
//     because a token in a document with no form would be a secret with no reader.
//   - Only a *domain.SemanticError reaches the person; every other failure is the panel's generic
//     500 (AGENTS.md boundary contract 2). The refusal is rendered VERBATIM: the rule that phrased it
//     has one owner, and a second copy here would be a second owner of a sentence the operator reads.
//   - The counts never travel alone: every number of this document carries its noun
//     (design/system.md: "12 tickets · 3 vencidos", never a bare number), and the labels are the
//     port's — including the empty one, which means "no queue" and is read here as "sin área".

// pathReports is the dashboard's route.
//
// The literal is the product's own URL, not English prose: `reportes` is the Spanish word the
// panel's navigation already points at, and misspell reads it as a typo of "reporters". The false
// positive is declared ONCE, in .golangci.yml's misspell ignore-rules — the project's mechanism for
// it — so the route keeps its name and the exception lives in the lint config instead of at this
// call site.
const pathReports = "/reportes"

// The query key of the trend's window and the window the screen asks for when the URL does not say.
//
// Twelve is the documented default because it is the window a reader can still scan on one page and
// it covers a business quarter: shorter than a quarter hides a seasonal dip, longer stops being a
// trend and becomes an archive. It is a SCREEN default, not a product bound — the use case owns the
// legal range (1..domain.MaxReportWeeks), and the URL can ask for any of it.
const (
	queryReportsWeeks  = "semanas"
	defaultReportWeeks = 12
)

// msgReportsWeeksUnreadable is the ONE sentence of a value the use case cannot even be asked about:
// `semanas` carrying something that is not an integer. The BOUND stays the use case's sentence — this
// document never restates a product limit — because "not a number at all" cannot become the int the
// case takes, and inventing one would silently clamp the window the person asked for.
const msgReportsWeeksUnreadable = "el valor de «semanas» tiene que ser un número entero: la tendencia se mide en semanas completas."

// The label of the port's EMPTY group. dto.DashboardGroup documents that the empty label means "the
// ticket is in no queue" and that the SCREEN reads it as this literal; a real area a person named is
// never confused with it, because a row's name cannot be empty (RF7 validates it).
const reportsNoAreaLabel = "sin área"

// DashboardReporter is the dashboard use case as this transport needs it: one read, answering the
// carrier of the whole screen or a business refusal. *usecase.Dashboard satisfies it, and the narrow
// interface is what keeps this package's tests free of SQLite.
type DashboardReporter interface {
	Execute(ctx context.Context, caller auth.Caller, query dto.DashboardQuery) (dto.DashboardReport, error)
}

// ReportsDependencies is the wiring of the dashboard screen (T8). One value, validated together at
// composition like every other surface (Board, Workflow, Settings, Clients), so the pieces that make
// the document arrive together; the export of F5 joins this struct instead of a new field of
// Dependencies.
type ReportsDependencies struct {
	// Dashboard is the read of the whole screen: the three reads of RF17's operational half that
	// serve its four tables, and
	// the trend, cut in the business zone and authorized by its own role rule.
	Dashboard DashboardReporter
}

// validate refuses partial wiring, one missing port per message: a screen missing one could only
// fail on the request that needed it.
func (d *ReportsDependencies) validate() error {
	if d.Dashboard == nil {
		return errors.New("panel web: se requiere el caso de uso del tablero operativo")
	}
	return nil
}

// reportsView is everything the dashboard document renders. It is built by the handler and read by
// the template: it carries no use case and no store, so nothing in it can reach past the transport's
// own decisions.
type reportsView struct {
	// GeneratedAt is the canonical instant the whole read was taken against, and TimeZone the IANA
	// zone the weeks were cut in. Both are rendered: a trend whose week boundary is invisible is a
	// number nobody can check, and "UTC" printed instead of the business's own zone would describe a
	// different business.
	GeneratedAt string
	TimeZone    string

	// Weeks is the length of the window the report covers: the number of bars the trend draws.
	Weeks int

	// The three count tables, in the port's order (count descending, then name ascending): the
	// document renders them as they came and never sorts.
	OpenByType    []reportsGroup
	OverdueByType []reportsGroup
	OverdueByArea []reportsGroup

	// Weekly is the trend: every week of the window, ascending, zero-filled by the use case.
	Weekly []reportsWeek

	// TrendMax is the largest value of the two series inside the window, and the range the bars are
	// drawn against. Its floor is 1: a window where nothing happened draws empty bars, and a range of
	// zero would be no range at all.
	TrendMax int

	// Notice is the sentence of a read that was refused — the role, the window, the unset zone, or a
	// value of `semanas` that is not a number — and it replaces the report entirely: a refusal is not
	// an empty business, so no table is drawn next to it. Empty when the read succeeded.
	Notice string
}

// reportsGroup is one row of a count table: the label the port answered and the count WITH its noun.
type reportsGroup struct {
	// Label is the type or the area name verbatim, or reportsNoAreaLabel for the no-queue bucket.
	Label string

	// Count is the count as the port answered it, and the value the export of T4 writes: the number
	// without its phrase, because a file is read by a spreadsheet and not by a person.
	Count int

	// Text is the count as the document reads it ("12 tickets abiertos"), never a bare number
	// (design/system.md: a count carries its label).
	Text string
}

// reportsWeek is one row of the trend: the Monday that names the week, the two counts as text, and
// the two values the bars are drawn with.
type reportsWeek struct {
	// WeekStart is the local Monday the use case answered, in domain.WeekDateLayout. It is a local
	// calendar date, not an instant: the document renders it as it came and never converts it again.
	WeekStart string

	// Created and Closed are the two series of the week, as the use case reported them. They are not
	// balanced against each other: the two reads are independent, and a ticket written between them
	// appears in one and not the other (the accepted advisory reports-snapshot-not-atomic).
	Created int
	Closed  int

	// CreatedText and ClosedText are the same numbers with their noun.
	CreatedText string
	ClosedText  string
}

// handleReports answers the dashboard's ONE route: `GET` with an optional `?semanas=N`.
//
// The method is checked HERE and not in the mux pattern, exactly as every other document of this
// panel does: a refusal has to be a Spanish document with its `Allow` header, and the mux's own 405
// is a bare English line. The order is the panel's: the session, the caller whose role is read from
// the rows on every request, the request's own window, and then the read.
func (h *Handler) handleReports(w http.ResponseWriter, r *http.Request, session sessionState) {
	if !h.requireMethod(w, r, http.MethodGet) {
		return
	}
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller del tablero: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	if !ok {
		// The session resolved, but the account behind it may no longer act: the same answer an
		// unauthenticated document gets, because there is nothing to tell apart for the person.
		redirectToLogin(w, r)
		return
	}

	weeks, read := reportsWeeks(r.URL.Query().Get(queryReportsWeeks))
	if !read {
		// Nothing is read for a window the screen cannot phrase as a number of weeks.
		h.renderReportsPage(w, &reportsView{Notice: msgReportsWeeksUnreadable})
		return
	}

	report, err := h.deps.Reports.Dashboard.Execute(r.Context(), caller, dto.DashboardQuery{Weeks: weeks})
	if err != nil {
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			// A broken read is the panel's one 500, never an empty dashboard dressed as "nothing
			// happened" and never a store message shown to the person.
			log.Printf("panel: no se pudo leer el tablero operativo: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		h.renderReportsPage(w, &reportsView{Notice: semantic.Message()})
		return
	}

	h.renderReportsPage(w, newReportsView(report, weeks))
}

// reportsWeeks reads the trend's window out of the query.
//
// The split is deliberate: a value that IS an integer travels to the use case untouched — the legal
// range and its Spanish sentence belong to the layer that can satisfy them, and re-implementing the
// bound here would be a second owner of a product limit — while a value that is not an integer is
// refused with the transport's own sentence, because it cannot become the int the use case takes.
//
// Only an ABSENT value (no key, or `semanas=`) is the documented default. The emptiness is decided on
// the raw value and the trimming happens for the parse, never for the decision: `?semanas=%20` is a
// value the person composed, and honouring it as the default would answer a request they never made
// (backlog reports-weeks-whitespace-defaults). Everything else is parsed after trimming — so
// `?semanas=%204%20` is still the four weeks it reads as — and a value that is not an integer, the
// whitespace-only one included, is the transport's refusal.
func reportsWeeks(raw string) (int, bool) {
	if raw == "" {
		return defaultReportWeeks, true
	}
	weeks, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, false
	}
	return weeks, true
}

// newReportsView assembles the document from the report the use case answered.
//
// It converts nothing and computes no aggregate: the labels, the counts, the order and the weeks are
// the carrier's. The two things it does add are presentational and cannot move a number — the noun
// each count is read with, and the range the bars of a window are drawn against.
func newReportsView(report dto.DashboardReport, weeks int) *reportsView {
	view := &reportsView{
		GeneratedAt:   report.GeneratedAt,
		TimeZone:      report.TimeZone,
		Weeks:         weeks,
		OpenByType:    reportsGroups(report.OpenByType, "ticket abierto", "tickets abiertos"),
		OverdueByType: reportsGroups(report.OverdueByType, "ticket vencido", "tickets vencidos"),
		OverdueByArea: reportsGroups(report.OverdueByArea, "ticket vencido", "tickets vencidos"),
		Weekly:        make([]reportsWeek, 0, len(report.Weekly)),
		// The floor of the bars' range: a window where nothing happened draws empty bars instead of
		// a range of zero, which is no range.
		TrendMax: 1,
	}

	for _, week := range report.Weekly {
		view.Weekly = append(view.Weekly, reportsWeek{
			WeekStart:   week.WeekStart,
			Created:     week.Created,
			Closed:      week.Closed,
			CreatedText: reportsCountText(week.Created, "ticket creado", "tickets creados"),
			ClosedText:  reportsCountText(week.Closed, "ticket cerrado", "tickets cerrados"),
		})
		view.TrendMax = max(view.TrendMax, week.Created, week.Closed)
	}
	return view
}

// reportsGroups turns the port's buckets into the rows of one table, reading the empty label as the
// no-queue bucket. A nil slice stays an empty table: the document still draws its headings.
func reportsGroups(groups []dto.DashboardGroup, one, many string) []reportsGroup {
	rows := make([]reportsGroup, 0, len(groups))
	for _, group := range groups {
		label := group.Label
		if label == "" {
			label = reportsNoAreaLabel
		}
		rows = append(rows, reportsGroup{
			Label: label,
			Count: group.Count,
			Text:  reportsCountText(group.Count, one, many),
		})
	}
	return rows
}

// reportsCountText phrases one count with its noun, in the product's voice: "1 ticket abierto" and
// "12 tickets abiertos". A count of zero is phrased too, because a week where nothing happened is a
// DRAWN week and not an absent one.
func reportsCountText(count int, one, many string) string {
	if count == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", count, many)
}

// renderReportsPage writes the dashboard's document.
//
// The status is always 200 for a rendered answer: a refusal is the use case's sentence about a page
// that exists (the panel's idiom for a read, see renderTicketPage), not a status the person could act
// on differently. No CSRF token is minted — see the file's header: this document has no form.
func (h *Handler) renderReportsPage(w http.ResponseWriter, view *reportsView) {
	h.render(w, http.StatusOK, templateDashboard, pageData{
		Stylesheet: h.stylesheetURL(),
		Reports:    view,
	})
}
