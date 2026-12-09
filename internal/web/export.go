package web

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is RF17's per-report CSV/JSON export (odd/tasks/loyalty-alerts.md, T4, specs S3 and S7):
// ONE GET that serves the seven tables that already exist — the dashboard's four and the loyalty
// report's three — as a file a spreadsheet opens.
//
// The boundaries that shape it, because each one moves by accident:
//
//   - It decides no business question. It reads with the SAME use cases the two screens use
//     (Reports.Dashboard and Loyalty.Report), with the same window constants and the same masking: the
//     loyalty identifiers arrive already masked from the use case, so this file has no way to write a
//     raw one.
//   - `reporte` is a strict ALLOWLIST of seven slugs and never a dispatch over the text that arrived:
//     each slug has its closed branch and its named read. A value outside the list is refused BEFORE
//     any use case runs, and that "before" is the contract the suite pins.
//   - The file is a DATA FILE, not a rendering surface: it carries the same columns the screen's table
//     carries and the value unphrased (the number, not "12 tickets abiertos"), because what a
//     spreadsheet sorts and sums is the number. The phrase belongs to the screen.
//   - A CSV is opened in a spreadsheet, and there a cell that looks like a formula is EXECUTED:
//     guardExportCell neutralizes the six ways of starting one (see its comment).
//   - Only a *domain.SemanticError reaches the person (AGENTS.md boundary contract 2), and its
//     sentence is rendered VERBATIM: the rule that phrased it has one owner, and the export is not it.

// pathReportsExport is the export's route. It hangs under the dashboard because the file IS the report
// the two screens read, delivered in the shape that is opened outside the panel.
const pathReportsExport = "/reportes/export"

// The two keys of the URL. `reporte` names the table and `formato` the encoding; `semanas` is the SAME
// key the dashboard reads (queryReportsWeeks), and this file does not re-declare it.
const (
	queryExportReport = "reporte"
	queryExportFormat = "formato"
)

// The seven slugs of the allowlist, in the order the two screens read their tables. They are the
// product's words (like pathReports and pathLoyaltyReports) and not a translation of the Go names.
const (
	exportSlugOpenByType    = "abiertos-por-tipo"
	exportSlugOverdueByType = "vencidos-por-tipo"
	exportSlugOverdueByArea = "vencidos-por-area"
	exportSlugWeekly        = "actividad-semanal"
	exportSlugRecurring     = "reincidentes"
	exportSlugInactive      = "inactivos"
	exportSlugRanking       = "ranking"
)

// The two formats. The comparison is by equality against these two constants: anything else — the
// empty value included — is the panel's refusal and not a default format.
const (
	exportFormatCSV  = "csv"
	exportFormatJSON = "json"
)

// The two `Content-Type` values. The charset is explicit because the file carries accents and the
// spreadsheet that opens it has to know that without guessing.
const (
	exportCSVContentType  = "text/csv; charset=utf-8"
	exportJSONContentType = "application/json; charset=utf-8"
)

// The two sentences of the allowlist. They belong to the TRANSPORT and not to the domain, for the
// reason msgReportsWeeksUnreadable documents: a name this file does not know is not a question any use
// case could refuse, because it is never asked. They say what to do, not what failed.
const (
	msgExportUnknownReport = "ese reporte no se exporta: elegí uno de los siete que el panel ofrece en los enlaces de cada tabla."
	msgExportUnknownFormat = "el formato del archivo tiene que ser «csv» o «json»."
)

// exportDateLayout is the shape of the date in the attachment's name (RF17: the download carries the
// date of the read, so two exports of the same day do not overwrite each other in the downloads folder).
const exportDateLayout = "20060102"

// exportReport is one entry of the allowlist: the slug the route accepts and whether the SCREEN that
// draws that report reads `?semanas`.
//
// The second field is not a matter of style: the dashboard accepts the trend's window and the loyalty
// screen accepts none (its window is a declared constant of the use case), so the export accepts
// exactly what its screen accepts and nothing more — with the SAME parser and the same refusal
// sentence (reportsWeeks), never a second parser.
type exportReport struct {
	slug       string
	readsWeeks bool
}

// exportReports is the allowlist. It is consulted by equality, in order: there is no map the request
// could compose and no function the request could choose.
var exportReports = []exportReport{
	{slug: exportSlugOpenByType, readsWeeks: true},
	{slug: exportSlugOverdueByType, readsWeeks: true},
	{slug: exportSlugOverdueByArea, readsWeeks: true},
	{slug: exportSlugWeekly, readsWeeks: true},
	{slug: exportSlugRecurring},
	{slug: exportSlugInactive},
	{slug: exportSlugRanking},
}

// findExportReport resolves a slug against the allowlist. A value that is not there — or that is
// missing — is not an empty report: it is a report that does not exist.
func findExportReport(raw string) (exportReport, bool) {
	for _, report := range exportReports {
		if report.slug == raw {
			return report, true
		}
	}
	return exportReport{}, false
}

// exportRequest is the validated request: which report, in which format, with which window.
type exportRequest struct {
	report exportReport
	format string

	// weeks is the window handed to the dashboard. It only means something for its four reports; for
	// the loyalty three it stays zero and is unused, because that window belongs to the use case.
	weeks int
}

// exportRequestFromQuery applies the route's two parameter rules and answers the refusal sentence when
// either one does not hold.
//
// The order matters: the report first (does it exist?), the format second (can it be encoded?) and only
// then the window, which is a parameter of ONE report. A request that fails the allowlist never gets to
// parse anything else.
func exportRequestFromQuery(query url.Values) (exportRequest, string) {
	report, known := findExportReport(query.Get(queryExportReport))
	if !known {
		return exportRequest{}, msgExportUnknownReport
	}

	format := query.Get(queryExportFormat)
	if format != exportFormatCSV && format != exportFormatJSON {
		return exportRequest{}, msgExportUnknownFormat
	}

	request := exportRequest{report: report, format: format}
	if !report.readsWeeks {
		// The loyalty screen does not read this key, so its export does not either: a window the report
		// does not measure is neither parsed nor refused.
		return request, ""
	}

	weeks, readable := reportsWeeks(query.Get(queryReportsWeeks))
	if !readable {
		return exportRequest{}, msgReportsWeeksUnreadable
	}
	request.weeks = weeks
	return request, ""
}

// exportTable is ONE report encoded both ways, so the two formats cannot disagree: the CSV cells and
// the JSON objects come out of the SAME walk of the SAME carrier.
type exportTable struct {
	// generatedAt is the canonical instant of the read, as the use case declared it. The date in the
	// attachment's name comes from here and not from a second clock read: the file is named after the
	// instant it reports.
	generatedAt string

	// header is the CSV header row: the Spanish labels the screen already shows.
	header []string

	// rows are the CSV cells, one entry per row of the screen and one cell per column.
	rows [][]string

	// payload is the body of the JSON format: the same rows with the field names of the carrier they
	// came from.
	payload []byte

	// refusal is the sentence of a section that was NOT measured (today, the inactive one with no
	// threshold configured) and it replaces the whole file, exactly as it replaces the table in the
	// document: a file with a header and no rows would assert "nobody is inactive", which is a
	// measurement nobody took.
	refusal string
}

// exportAnswer is the already encoded answer of one export: what goes on the wire.
type exportAnswer struct {
	contentType string

	// filename is the name of the attachment, and it is EMPTY for JSON: a JSON body is read in the
	// browser or consumed by a program, it is not saved as an attachment (the suite pins that the header
	// travels only with CSV).
	filename string

	body []byte
}

// The JSON carriers of the export: one concrete struct per report shape, with the field names of the
// carrier each row came from. Concrete and closed on purpose — a map would let the field names be
// composed at run time, which is exactly what a wire contract must not do.

// exportCountRow is one row of a count table: the bucket and its number.
type exportCountRow struct {
	// Label is the ticket type, the area or "sin área": the bucket's label, verbatim from the dashboard.
	Label string `json:"label"`
	// Count is the bucket's number, unphrased: the datum a spreadsheet sums.
	Count int `json:"count"`
}

// exportWeekRow is one week of the trend: the Monday that names it and its two series.
type exportWeekRow struct {
	// WeekStart is the local Monday that names the week, in domain.WeekDateLayout.
	WeekStart string `json:"week_start"`
	// Created and Closed are the two series of the week, as the use case reported them.
	Created int `json:"created"`
	Closed  int `json:"closed"`
}

// exportClientRow is one row of the recurrence table or of the ranking: the client and decision L7's two
// measures.
type exportClientRow struct {
	// Client names the client the way the table names it: its name and its MASKED identifier in the same
	// cell (see exportClientCell).
	Client string `json:"client"`
	// Tickets counts every contact and Bookings the use of the service: the two measures of decision L7.
	Tickets  int `json:"tickets"`
	Bookings int `json:"bookings"`
}

// exportInactiveRow is one row of the inactive section.
type exportInactiveRow struct {
	// Client is the person, composed exactly as the ranking composes it: the display name and the
	// MASKED identifier in one cell (see exportClientCell). The internal UUID is not in the file — it
	// is the value this export used to answer, and it is not something the person reading the
	// spreadsheet can recognize.
	Client string `json:"client"`
	// ActivityAt is the derived last-activity instant, in the stored layout.
	ActivityAt string `json:"activity_at"`
}

// handleReportExport is the export's ONE route: `GET /reportes/export?reporte=<slug>&formato=<csv|json>`.
//
// The order is the one the two screens follow — the session, the caller whose row is read on every
// request, and then the read — with one step of its own in front of the read: the allowlist. The method
// is checked HERE and not in the mux pattern, as on every document of this panel: a refusal has to be
// Spanish and carry its `Allow` header.
func (h *Handler) handleReportExport(w http.ResponseWriter, r *http.Request, session sessionState) {
	if !h.requireMethod(w, r, http.MethodGet) {
		return
	}
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller del export de reportes: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	if !ok {
		// The session resolved, but the account behind it may no longer act: the same answer an
		// unauthenticated document gets, because there is nothing to tell apart for the person.
		redirectToLogin(w, r)
		return
	}

	request, refusal := exportRequestFromQuery(r.URL.Query())
	if refusal != "" {
		// Nothing is read for a request the allowlist does not recognize: there is no use case to ask
		// about a report that does not exist.
		h.renderError(w, http.StatusBadRequest, refusal)
		return
	}

	table, err := h.exportTable(r.Context(), caller, request)
	if err != nil {
		h.renderExportRefusal(w, err)
		return
	}
	if table.refusal != "" {
		// The section was not measured: the sentence is the use case's and it is shown as it was written,
		// with the status that describes it (409: the request collides with the configuration the
		// business has today).
		h.renderError(w, http.StatusConflict, table.refusal)
		return
	}

	answer, err := encodeExport(request, table)
	if err != nil {
		log.Printf("panel: no se pudo codificar el export %q: %v", request.report.slug, err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	header := w.Header()
	header.Set("Content-Type", answer.contentType)
	if answer.filename != "" {
		// The name is composed ONLY of the allowlist slug and the date of the read: nothing of the
		// request's text reaches this header.
		header.Set("Content-Disposition", "attachment; filename="+strconv.Quote(answer.filename))
	}
	// ServeHTTP sets documentsCacheControl on every response that is not an asset; it is repeated here
	// because a downloaded file must not survive in a cache, and that guarantee has to be written where
	// the file is written.
	header.Set("Cache-Control", documentsCacheControl)

	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(answer.body); err != nil {
		// The response already left: there is no status to correct, only the log (render's criterion).
		log.Printf("panel: no se pudo escribir el export %q: %v", request.report.slug, err)
	}
}

// renderExportRefusal answers a refused read with the sentence of the layer that refused it — verbatim
// — and a status the person can act on.
func (h *Handler) renderExportRefusal(w http.ResponseWriter, err error) {
	var semantic *domain.SemanticError
	if !errors.As(err, &semantic) {
		// A broken read is the panel's one 500, never an empty file dressed up as "nothing happened" and
		// never a store message shown to the person.
		log.Printf("panel: no se pudo leer el reporte a exportar: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	h.renderError(w, exportRefusalStatus(semantic.Code()), semantic.Message())
}

// exportRefusalStatus gives each refusal the status of its owner: the role is a 403, a window this
// product cannot cut is a 400, and the rest — the business zone unset, the inactivity threshold absent —
// is a configuration state that today cannot produce the file (the same 409 as the unmeasured section).
func exportRefusalStatus(code domain.ErrorCode) int {
	switch code {
	case domain.CodeRoleNotAllowed:
		return http.StatusForbidden
	case usecase.CodeInvalidDashboardQuery:
		return http.StatusBadRequest
	default:
		return http.StatusConflict
	}
}

// exportTable reads the report the request names, with the use case that serves its screen, and encodes
// it both ways.
//
// The dispatch is a `switch` over a slug ALREADY validated against the allowlist: no interpolated table
// name, no map the request chooses, no reflection. Every branch names its read and its table.
func (h *Handler) exportTable(ctx context.Context, caller auth.Caller, request exportRequest) (exportTable, error) {
	switch request.report.slug {
	case exportSlugOpenByType, exportSlugOverdueByType, exportSlugOverdueByArea, exportSlugWeekly:
		report, err := h.deps.Reports.Dashboard.Execute(ctx, caller, dto.DashboardQuery{Weeks: request.weeks})
		if err != nil {
			return exportTable{}, err
		}
		// The SAME view the document renders: the labels, the no-queue bucket read as "sin área" and the
		// weeks of the window come from here, so the file cannot report something else.
		view := newReportsView(report, request.weeks)
		switch request.report.slug {
		case exportSlugOpenByType:
			return exportCountsTable(report.GeneratedAt, []string{"Tipo", "Abiertos"}, view.OpenByType)
		case exportSlugOverdueByType:
			return exportCountsTable(report.GeneratedAt, []string{"Tipo", "Vencidos"}, view.OverdueByType)
		case exportSlugOverdueByArea:
			return exportCountsTable(report.GeneratedAt, []string{"Área", "Vencidos"}, view.OverdueByArea)
		default:
			return exportWeeklyTable(report.GeneratedAt, view.Weekly)
		}

	case exportSlugRecurring, exportSlugInactive, exportSlugRanking:
		report, err := h.deps.Loyalty.Report.Execute(ctx, caller)
		if err != nil {
			return exportTable{}, err
		}
		// The SAME view the document renders: here the identifiers already arrive masked from the use
		// case, and the name of a nameless client is already the product's label.
		view := newLoyaltyView(report)
		switch request.report.slug {
		case exportSlugRecurring:
			return exportClientsTable(report.GeneratedAt, view.Recurring)
		case exportSlugInactive:
			return exportInactiveTable(report.GeneratedAt, view)
		default:
			return exportClientsTable(report.GeneratedAt, view.TopConsumers)
		}
	}

	// Unreachable: exportRequestFromQuery only lets allowlist slugs through. An error is returned instead
	// of an empty file so that a future miswired allowlist fails loudly.
	return exportTable{}, fmt.Errorf("export: slug sin lectura: %q", request.report.slug)
}

// exportCountsTable encodes one of the three count tables: the bucket's label and its number.
func exportCountsTable(instant string, header []string, groups []reportsGroup) (exportTable, error) {
	table := exportTable{generatedAt: instant, header: header, rows: make([][]string, 0, len(groups))}
	objects := make([]exportCountRow, 0, len(groups))
	for _, group := range groups {
		table.rows = append(table.rows, []string{group.Label, strconv.Itoa(group.Count)})
		objects = append(objects, exportCountRow{Label: group.Label, Count: group.Count})
	}
	payload, err := json.Marshal(objects)
	if err != nil {
		return exportTable{}, fmt.Errorf("codificar el reporte de conteos como JSON: %w", err)
	}
	table.payload = payload
	return table, nil
}

// exportWeeklyTable encodes the trend: one row per week of the window, with its two series.
func exportWeeklyTable(instant string, weeks []reportsWeek) (exportTable, error) {
	header := []string{"Semana", "Creados", "Cerrados"}
	table := exportTable{generatedAt: instant, header: header, rows: make([][]string, 0, len(weeks))}
	objects := make([]exportWeekRow, 0, len(weeks))
	for _, week := range weeks {
		table.rows = append(table.rows, []string{
			week.WeekStart,
			strconv.Itoa(week.Created),
			strconv.Itoa(week.Closed),
		})
		objects = append(objects, exportWeekRow{
			WeekStart: week.WeekStart,
			Created:   week.Created,
			Closed:    week.Closed,
		})
	}
	payload, err := json.Marshal(objects)
	if err != nil {
		return exportTable{}, fmt.Errorf("codificar la tendencia semanal como JSON: %w", err)
	}
	table.payload = payload
	return table, nil
}

// exportClientsTable encodes the recurrence table and the ranking: both share columns and carriers (the
// use case answers them with the same order and the same two measures of decision L7), so they share one
// builder and cannot drift apart.
func exportClientsTable(instant string, clients []loyaltyRow) (exportTable, error) {
	// The labels are the ones the document's two client tables carry, with the legend that says what each
	// measure measures.
	header := []string{"Cliente", "Tickets · todo contacto", "Turnos · uso del servicio"}
	table := exportTable{generatedAt: instant, header: header, rows: make([][]string, 0, len(clients))}
	objects := make([]exportClientRow, 0, len(clients))
	for _, client := range clients {
		name := exportClientCell(client.DisplayName, client.Identifier)
		table.rows = append(table.rows, []string{
			name,
			strconv.Itoa(client.Tickets),
			strconv.Itoa(client.Bookings),
		})
		objects = append(objects, exportClientRow{
			Client:   name,
			Tickets:  client.Tickets,
			Bookings: client.Bookings,
		})
	}
	payload, err := json.Marshal(objects)
	if err != nil {
		return exportTable{}, fmt.Errorf("codificar los clientes como JSON: %w", err)
	}
	table.payload = payload
	return table, nil
}

// exportInactiveTable encodes the inactive section, or the sentence of the section that was not measured.
//
// With no threshold configured there is no cutoff to compare against and the use case measures nothing:
// answering a file with the header and no rows would assert "nobody is inactive", which is a measurement
// nobody took — the exact confusion the screen's sentence exists to prevent.
func exportInactiveTable(instant string, view *loyaltyView) (exportTable, error) {
	if view.InactiveNotice != "" {
		return exportTable{generatedAt: instant, refusal: view.InactiveNotice}, nil
	}

	header := []string{"Cliente", "Última actividad"}
	table := exportTable{generatedAt: instant, header: header, rows: make([][]string, 0, len(view.Inactive))}
	objects := make([]exportInactiveRow, 0, len(view.Inactive))
	for _, client := range view.Inactive {
		// The SAME composition the two client tables use: the section names a person, and a second
		// helper would be a second shape of one cell the document also draws.
		name := exportClientCell(client.DisplayName, client.Identifier)
		table.rows = append(table.rows, []string{name, client.ActivityAt})
		objects = append(objects, exportInactiveRow{Client: name, ActivityAt: client.ActivityAt})
	}
	payload, err := json.Marshal(objects)
	if err != nil {
		return exportTable{}, fmt.Errorf("codificar los clientes inactivos como JSON: %w", err)
	}
	table.payload = payload
	return table, nil
}

// exportClientCell names a client the way its table names it: the display name and the MASKED identifier
// in one cell.
//
// The document's tables draw them together in the "Cliente" column (the name, and the identifier in the
// card's meta line below it), so the file carries the same cell: one more column — "Identificador" —
// would be a column the tables do not show. It takes the two fields instead of a row because the
// recurrence table, the ranking AND the inactive section all name a client this way, and three callers
// of one shape are what keeps the three files from drifting. The value already comes masked from the use
// case; here it is only composed.
func exportClientCell(displayName, identifier string) string {
	if identifier == "" {
		// The use case masks the stored identifier, and a client who arrived through a channel with no
		// identifier has none: empty parentheses would claim a datum that does not exist.
		return displayName
	}
	return fmt.Sprintf("%s (%s)", displayName, identifier)
}

// encodeExport encodes the table in the requested format.
func encodeExport(request exportRequest, table exportTable) (exportAnswer, error) {
	if request.format == exportFormatJSON {
		return exportAnswer{contentType: exportJSONContentType, body: table.payload}, nil
	}

	body, err := encodeExportCSV(table)
	if err != nil {
		return exportAnswer{}, err
	}
	return exportAnswer{
		contentType: exportCSVContentType,
		filename:    exportFilename(request.report.slug, table.generatedAt),
		body:        body,
	}, nil
}

// encodeExportCSV writes the whole file through encoding/csv and never by concatenating strings: RFC
// 4180 quoting (a cell holding a comma, a quote or a newline is quoted and its quotes doubled) is the
// encoder's job, and a hand-built line is the bug that breaks a client name with a comma in it.
func encodeExportCSV(table exportTable) ([]byte, error) {
	var buffer bytes.Buffer
	writer := csv.NewWriter(&buffer)

	if err := writer.Write(table.header); err != nil {
		return nil, fmt.Errorf("escribir el encabezado del CSV: %w", err)
	}
	for _, row := range table.rows {
		cells := make([]string, 0, len(row))
		for _, cell := range row {
			cells = append(cells, guardExportCell(cell))
		}
		if err := writer.Write(cells); err != nil {
			return nil, fmt.Errorf("escribir una fila del CSV: %w", err)
		}
	}

	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, fmt.Errorf("cerrar el CSV: %w", err)
	}
	return buffer.Bytes(), nil
}

// guardExportCell neutralizes the spreadsheet-formula hazard of one CSV cell.
//
// An exported file is opened in a spreadsheet, and there a cell whose first character is `=`, `+`, `-`,
// `@`, a tab or a carriage return is read as a FORMULA and executed on the machine of whoever opened the
// file. The export is a data file, never a rendering surface: a client name starting with `=` is a name,
// and it has to arrive as text. The leading apostrophe is the marker the spreadsheet itself uses for
// "this is text" and it is not shown in the cell.
//
// The first BYTE is checked rather than the first rune on purpose: the six dangerous characters are
// ASCII, and a multibyte first byte (an `ñ`, an emoji) cannot be any of them.
func guardExportCell(cell string) string {
	if cell == "" {
		return cell
	}
	switch cell[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + cell
	}
	return cell
}

// exportFilename composes the name of the attachment: the ALLOWLIST slug and the date of the read, and
// nothing else — not one byte of the request's text, which is what keeps a chosen name out of a response
// header.
//
// The date comes from the canonical instant the use case declared (not from a second clock read): the
// file is named after the instant it reports. An instant that cannot be read leaves the name without a
// date instead of inventing one.
func exportFilename(slug, instant string) string {
	moment, err := time.Parse(domain.InstantLayout, instant)
	if err != nil {
		return slug + ".csv"
	}
	return slug + "-" + moment.UTC().Format(exportDateLayout) + ".csv"
}
