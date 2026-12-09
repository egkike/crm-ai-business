package web

import (
	"embed"
	"fmt"
	"html/template"
)

// The panel's documents are html/template files embedded in the binary, next to the
// handlers that render them (C8 item 4). They are NOT in web/: Astro compiles the design
// layer, Go renders every document (C1), and keeping the templates here is what lets a
// template change ship without a Node build.
//
// html/template is the reason there is no escaping to review: every interpolated value —
// the CSRF token, the stylesheet URL, a Spanish message — is contextually escaped for the
// place it lands in.

//go:embed templates/*.html
var templateFiles embed.FS

// The documents of the panel: the login, the board of tickets (B1: `/` IS the board, from F4
// T4 on), the single-ticket document (T5's S4), the workflow editor's read side (T5), the
// business settings screens (T6's S1 catalog, S2 areas, S3a/S3b team, S4 schedules and S5 profile),
// the clients screen (T7's merge of two duplicate rows), the operational dashboard (T8's read
// side: the counts of open and overdue tickets and the weekly trend) and the loyalty report (F5
// T2/T3: recurrence, inactive clients and the ranking of consumption with its two measures).
// The rest of the panel's screens add their own template to the same directory and one entry here.
const (
	templateLogin             = "login.html"
	templateBoard             = "board.html"
	templateTicket            = "ticket.html"
	templateWorkflows         = "workflows.html"
	templateSettingsCatalog   = "settings-catalog.html"
	templateSettingsAreas     = "settings-areas.html"
	templateSettingsStaff     = "settings-staff.html"
	templateSettingsSchedules = "settings-schedules.html"
	templateSettingsProfile   = "settings-profile.html"
	templateSettingsClients   = "clients-merge.html"
	templateDashboard         = "dashboard.html"
	templateLoyalty           = "loyalty.html"
	templateError             = "error.html"
)

// parseTemplates loads every document once, at composition. A broken template is a
// fail-closed startup error: the alternative is a panel that answers 200 with half a page.
func parseTemplates() (*template.Template, error) {
	templates, err := template.ParseFS(templateFiles, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("panel web: no se pudieron cargar las plantillas: %w", err)
	}
	return templates, nil
}
