// Package web is the panel's HTTP transport adapter (F4 T2 and T4 of
// odd/tasks/internal-panel.md): the login page, the board of tickets with its four actions,
// the static assets of the compiled design layer, and the middleware that decides C7's
// headers and the session of every document.
//
// Scope: the transport of C2 — the login page and its POST (C3's states, C4's order), logout,
// the CSRF verification of C6, the Spanish refusals — plus the board of B1 (one document at
// `/`, four POSTs per ticket, and the single-ticket document at `/tickets/{id}` of S4), the
// workflow editor (`/workflows`: its document and its save), the catalog screen of the business
// settings (`/settings/catalogo`: its list and search, and the form that creates and edits one
// item), the areas screen (`/settings/areas`), the team screen (`/settings/staff`: the listing and
// the two writes that create and edit an account), the schedules and profile screens of the same
// surface (`/settings/horarios`, `/settings/perfil`) and the clients screen (`/settings/clientes`:
// the merge of two duplicate rows), which are the settings screens the slices add here, plus the
// operational dashboard (pathReports) of RF17's F4 half — one read-only document with the counts of
// open and overdue tickets and the weekly trend — and, from F5 on, the loyalty report
// (pathLoyaltyReports): recurrence, inactive clients and the ranking of consumption, plus the export
// of the seven reports of the two screens (pathReportsExport, T4 of odd/tasks/loyalty-alerts.md) in
// CSV and JSON.
//
// The use cases those verbs need are wired at composition (C8 item 7): a missing dependency
// must refuse to start with a Spanish message, never panic on the first form submission.
//
// Boundary (AGENTS.md): handlers map the request to a use case and choose an HTTP status;
// no business rule lives here. Two rules that look like transport and are not: the
// session's activity test is domain.Session.ActiveAt, and the login sequence is
// usecase.Login. This package also owns every URL of the panel — including the /assets/
// mount point — which is why the embedded asset set carries a tree path and not a URL.
package web

import (
	"context"
	"errors"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/domain"
)

const (
	// AssetsPrefix is where the compiled design layer is mounted (C2). It lives here
	// because this package owns the panel's routes.
	AssetsPrefix = "/assets/"

	// The panel's cookies: the session of C5, the double-submit token of C6 and the one-shot
	// flash of B5.
	sessionCookieName = "crm_panel_session"
	csrfCookieName    = "crm_panel_csrf"
	flashCookieName   = "crm_panel_flash"
)

// The Spanish copy of the states that carry no field of their own (C3). They are
// sentences, not fragments: the panel tells the person what happened and what they can do,
// in voseo, and never leaks an internal error.
const (
	msgNotFound         = "no encontramos esa página."
	msgMethodNotAllowed = "esta página no acepta ese método; los cambios se envían con el formulario."
	msgInternal         = "no pudimos completar la operación. volvé a intentar."

	// msgUnknownAction answers a POST whose hidden `accion` field names no action of the route. It
	// is NOT a method problem — the verb is the one the route accepts — so the answer is the
	// document itself (200) with this sentence and nothing executed, and the 405 stays for a verb
	// the route does not accept. The two pages that dispatch on `accion` (the catalog screen and
	// the workflow editor) share this one sentence (advisory R2-001 of review-7b3bf86d7f351168, and
	// T5's R3-001): the same situation reads the same way in both.
	msgUnknownAction = "el formulario no dice qué acción querés hacer; volvé a enviarlo con uno de sus botones."
)

// LoginAuthenticator is the login use case as this transport needs it: one call per
// attempt, answering a business STATE (and, on success, the session it minted).
// *usecase.Login satisfies it. The interface is what keeps this package's tests free of
// argon2 and SQLite — they exercise the transport, and the sequence has its own suite.
type LoginAuthenticator interface {
	Authenticate(ctx context.Context, email, password string) (usecase.LoginResult, error)
}

// LockoutClearer is the operator's exit from the login gate (RF13: no permanent lock-out).
// *usecase.LockoutAdmin satisfies it, and C8 item 7 wires it together with the login.
//
// This slice does not CALL it: L16 gave the operator a working exit without the panel
// (`crm-ai-business setup --clear-login-attempts`), which is the one that still works when
// the panel is the thing that is blocked, and C9's sustained-denial line only REPORTS the
// episode. It stays wired because the composition root stops serving a panel it cannot
// complete, and because the unlock from inside the panel is the natural next caller.
type LockoutClearer interface {
	Clear(ctx context.Context, identifier string) (usecase.LockoutCleared, error)
}

// Assets is the static asset set the panel serves at /assets — the compiled design layer
// as a VALUE, not as a package global.
//
// It is a value so a test injects a fake tree and never depends on whether `web/dist` was
// built on the machine running the suite; the composition root injects the embedded one
// (internal/webassets).
type Assets struct {
	// Files is the root of the tree: an fs.FS whose paths are the ones the browser asks
	// for after the /assets/ prefix.
	Files fs.FS

	// Stylesheet is the path INSIDE Files of the CSS bundle Astro emitted
	// (`_astro/<name>.<hash>.css`), or empty when no build was copied in. The URL is
	// composed by the handler: this value is a fact of the build, not of the routing.
	Stylesheet string
}

// Dependencies is the panel's wiring. Every field is required: a nil here is a fail-closed
// startup error, because the alternative is a handler that panics on the request that
// needed the missing piece.
type Dependencies struct {
	// Sessions resolves the cookie of a document request (C5/C7).
	Sessions domain.SessionStore

	// Login is the authentication use case (C4): C2's POST /login is its only caller.
	Login LoginAuthenticator

	// Lockout is the operator's exit from the gate (C9/L16), wired here and not yet called by
	// a route of this slice — see LockoutClearer.
	Lockout LockoutClearer

	// Assets is the embedded design layer, plus the stylesheet resolved for it.
	Assets Assets

	// Board is the board of tickets (B1 of odd/tasks/internal-panel.md): the filtered list,
	// the ticket detail B6's confirmation reads, and the four actions. It is one value
	// instead of eight fields so the wiring that must arrive together is validated together.
	Board *BoardDependencies

	// Workflow is the workflow editor (T5 of odd/tasks/internal-panel.md). It is one value for
	// the same reason Board is: the pieces that make one document arrive together and are
	// validated together — WorkflowDependencies (workflows.go) documents each of them, and the
	// transport file is the one owner of that rationale.
	Workflow *WorkflowDependencies

	// Settings is the business settings surface (T6 of odd/tasks/internal-panel.md). One value for
	// the whole surface, validated together, and extended by each of its slices: S1 wires the
	// catalog's three use cases, S2 the four of the areas, S3a/S3b the team's read and its two writes,
	// and S4 the four of the schedules (SettingsDependencies, settings.go). The screens that follow add
	// their own ports to the same struct instead of one field per screen here.
	Settings *SettingsDependencies

	// Clients is the clients screen (T7 of odd/tasks/internal-panel.md): the merge of two duplicate
	// rows. One value for the same reason Board and Settings are — the pieces that make the document
	// arrive together and are validated together — and ClientsDependencies (clients_merge.go)
	// documents each of them. It is required like every other surface: a panel that cannot serve a
	// screen its own navigation offers is a panel composed wrong, and it is refused at startup.
	Clients *ClientsDependencies

	// Reports is the operational dashboard (T8 of odd/tasks/internal-panel.md, RF17's F4 half): the
	// counts of open and overdue tickets by type and area, and the weekly trend. One value for the same
	// reason Board, Workflow, Settings and Clients are one — the pieces that make the document arrive
	// together and are validated together, and the export of F5 joins this struct instead of a new field
	// of Dependencies. Required like the rest, for the same reason.
	Reports *ReportsDependencies

	// Loyalty is the loyalty report (F5 T2/T3 of odd/tasks/loyalty-alerts.md, RF12): the recurrence
	// table, the inactive clients and the ranking of consumption, with the two measures decision L7
	// declares. It is a surface of its own and not a field of Reports — a second document, with its own
	// route, its own use case and its own two ports — and it is required like every other one: a panel
	// that cannot serve a screen its own navigation offers is composed wrong, and it is refused at
	// startup instead of answering a Spanish 404 there.
	Loyalty *LoyaltyDependencies

	// MintCSRF mints the token that ROTATES the double-submit after an authenticated login
	// (C6). It is an injectable seam, not a configuration knob: crypto/rand cannot be asked to
	// fail, and the failure of exactly this mint is the one that must be provable — the
	// response that hands a session to the browser must not be able to keep half of it
	// (advisories R1-session-cookie-before-csrf-rotation-failure and
	// R3-login-partial-cookie-on-csrf-mint-failure). Nil means the real minter, so the
	// composition root wires nothing and production behaviour is unchanged.
	MintCSRF func() (string, error)
}

// Handler is the panel's HTTP surface. It implements http.Handler.
type Handler struct {
	deps      Dependencies
	templates *template.Template
	mux       *http.ServeMux

	// flash is B5's store of server-authored sentences, addressable only by the opaque token
	// the browser was handed. It lives in the Handler (never in a package variable) so two
	// handlers in one process cannot redeem each other's tokens.
	//
	// It is an interface because the two failures the store can have are the ones the riders
	// name: a mint that cannot draw bytes (crypto/rand offers no injectable failure, same seam
	// as Dependencies.MintCSRF) and a redeem of an unknown token.
	flash flashAnnouncer
}

// NewHandler builds the panel. It refuses to be built incomplete: each dependency answers
// a question no other layer can, and a handler missing one could only fail at the request
// that needs it.
func NewHandler(deps Dependencies) (*Handler, error) {
	switch {
	case deps.Sessions == nil:
		return nil, errors.New("panel web: se requiere el almacén de sesiones")
	case deps.Login == nil:
		return nil, errors.New("panel web: se requiere el caso de uso de login")
	case deps.Lockout == nil:
		return nil, errors.New("panel web: se requiere el desbloqueo de intentos")
	case deps.Assets.Stylesheet != "" && deps.Assets.Files == nil:
		// A resolved stylesheet without a tree cannot be served: the document would link a
		// URL that answers 404 forever. Fail closed at composition, not at first paint.
		return nil, errors.New("panel web: hay una hoja de estilo resuelta sin árbol de recursos embebido")
	case deps.Board == nil:
		return nil, errors.New("panel web: se requieren los casos de uso del board de tickets")
	case deps.Workflow == nil:
		return nil, errors.New("panel web: se requieren los casos de uso del editor de workflows")
	case deps.Settings == nil:
		return nil, errors.New("panel web: se requieren los casos de uso de los settings del negocio")
	case deps.Clients == nil:
		return nil, errors.New("panel web: se requieren los casos de uso de la pantalla de clientes")
	case deps.Reports == nil:
		return nil, errors.New("panel web: se requieren los casos de uso del tablero operativo")
	case deps.Loyalty == nil:
		return nil, errors.New("panel web: se requieren los casos de uso del reporte de fidelización")
	}
	if err := deps.Board.validate(); err != nil {
		return nil, err
	}
	if err := deps.Workflow.validate(); err != nil {
		return nil, err
	}
	if err := deps.Settings.validate(); err != nil {
		return nil, err
	}
	if err := deps.Clients.validate(); err != nil {
		return nil, err
	}
	if err := deps.Reports.validate(); err != nil {
		return nil, err
	}
	if err := deps.Loyalty.validate(); err != nil {
		return nil, err
	}

	templates, err := parseTemplates()
	if err != nil {
		return nil, err
	}

	// The default is applied here, once, so every handler has a minter: a nil seam would be a
	// panic on the request that rotates the token, which is the login that just succeeded.
	if deps.MintCSRF == nil {
		deps.MintCSRF = mintCSRFToken
	}

	handler := &Handler{deps: deps, templates: templates, flash: newFlashStore()}
	handler.mux = handler.routes()
	return handler, nil
}

// routes mounts the surface of C2 and B1.
//
// The method is checked INSIDE each handler instead of in the pattern (ServeMux's
// `GET /login`): a refusal must be a Spanish document, and the mux's own 405 is a bare
// English line with no body to style. The ticket routes DO use the wildcard pattern, which
// names the segment rather than parsing a URL: a path that is not one of the four is not a
// route at all, and falls to the document handler's Spanish 404.
func (h *Handler) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/login", h.withSession(h.handleLogin))
	mux.Handle("/logout", h.withSession(h.handleLogout))
	mux.Handle(AssetsPrefix, http.HandlerFunc(h.handleAssets))

	// B1's four actions, one POST each. Every one of them verifies the double-submit token
	// before it touches a use case, and every one of them answers a 303 back to the board it
	// came from.
	mux.Handle(pathTicketTransition, h.withSession(h.handleTransitionTicket))
	mux.Handle(pathTicketComment, h.withSession(h.handleCommentTicket))
	mux.Handle(pathTicketTake, h.withSession(h.handleTakeTicket))
	mux.Handle(pathTicketAssign, h.withSession(h.handleAssignTicket))

	// The single-ticket document (S4 of T5): ONE GET whose transition form is a `select` of the
	// transitions the server already offers for that ticket and caller. Its four actions keep
	// posting to the routes above, so this page adds one reading and no new write.
	mux.Handle(pathTicketDetail, h.withSession(h.handleTicketDetail))

	// T5's editor: one route, two methods. It answers its document (GET) and the save of the
	// configuration it shows (POST), and the method is decided INSIDE the handler, exactly as
	// the login's is — a refusal must be Spanish, and it must name both methods the route
	// accepts.
	mux.Handle(pathWorkflows, h.withSession(h.handleWorkflows))

	// T6's catalog screen (S1): ONE route, two methods — its document (GET) and the save of one item
	// (POST) — and the method is decided inside the handler, for the same reason the editor's is.
	mux.Handle(pathSettingsCatalog, h.withSession(h.handleSettingsCatalog))

	// T6's areas screen (S2): one route, two methods as well — its document (GET) and the single
	// dispatcher of its four actions (POST), for the same reason.
	mux.Handle(pathSettingsAreas, h.withSession(h.handleSettingsAreas))

	// T6's team screen (S3a/S3b): ONE route and two methods — the listing of the internal accounts,
	// and the dispatcher of its two writes (create an account with a password, edit one account's role,
	// flags and buffer). The method is decided inside the handler, as on every other settings route.
	mux.Handle(pathSettingsStaff, h.withSession(h.handleSettingsStaff))

	// T6's business profile (S5): ONE route and two methods — the three sections of the profile (identity and
	// channels, address, loyalty) and the dispatcher of the save of ONE of them. The method is decided inside
	// the handler, as on every other settings route.
	mux.Handle(pathSettingsProfile, h.withSession(h.handleSettingsProfile))

	// T6's schedules screen (S4): ONE route and two methods — the calendar of one bookable account, and the
	// dispatcher of its three writes (the whole week, one exception, the removal of one exception). The
	// method is decided inside the handler, as on every other settings route.
	mux.Handle(pathSettingsSchedules, h.withSession(h.handleSettingsSchedules))

	// T7's clients screen: the document that names the two rows, and the write route that resolves them
	// and fuses them behind the house's double gate. They are TWO routes because the read is a form and
	// the write is a destructive action — the board's shape.
	mux.Handle(pathSettingsClients, h.withSession(h.handleSettingsClients))
	mux.Handle(pathSettingsClientsMerge, h.withSession(h.handleSettingsClientsMerge))

	// T8's operational dashboard: ONE GET and nothing else — the read-only document of RF17's F4
	// half. A method the route does not accept answers the panel's Spanish 405 (inside the handler,
	// which is where every document of this panel decides its methods), the session is required like
	// on any other document, and the role rule is the use case's OWN sentence rendered verbatim.
	mux.Handle(pathReports, h.withSession(h.handleReports))

	// T3's loyalty report: ONE GET and nothing else, mounted beside the dashboard it belongs with — the
	// same session requirement, the same GET-only rule checked inside the handler, and the same verbatim
	// rendering of the use case's own sentences. Its window is a declared constant of the application
	// layer, so this route reads no query parameter at all.
	mux.Handle(pathLoyaltyReports, h.withSession(h.handleLoyaltyReports))

	// El export CSV/JSON (T4 de odd/tasks/loyalty-alerts.md): UN GET más de la superficie de reportes,
	// montado junto a las dos pantallas que sirve. Sin sesión contesta el 303 de siempre, un método
	// distinto el 405 español del panel, y la lista blanca de `reporte` se resuelve dentro del handler
	// ANTES de cualquier caso de uso — la ruta no despacha sobre el texto que llegó.
	mux.Handle(pathReportsExport, h.withSession(h.handleReportExport))

	mux.Handle("/", h.withSession(h.handleDocument))
	return mux
}

// handleDocument is the document catch-all: "/" is the BOARD (B1), every other path is the
// Spanish 404, and an unauthenticated document is a 303 to the login.
func (h *Handler) handleDocument(w http.ResponseWriter, r *http.Request, session sessionState) {
	if !h.requireMethod(w, r, http.MethodGet) {
		return
	}
	if r.URL.Path != "/" {
		h.renderError(w, http.StatusNotFound, msgNotFound)
		return
	}
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	h.renderBoard(w, r, session)
}

// handleTicketDetail is the single-ticket document: `GET /tickets/{id}`.
//
// The method is checked HERE and not in the mux pattern, exactly as the board's is: a refusal has
// to be a Spanish document with its `Allow` header, and the mux's own 405 is a bare English line.
// A non-GET therefore answers like every other document of the panel — and the four actions keep
// their own routes, untouched.
//
// The order is the board's: the session first (B1: "sin sesión → 303 /login"), the caller, whose
// role is read from the rows on every request, and then the read.
func (h *Handler) handleTicketDetail(w http.ResponseWriter, r *http.Request, session sessionState) {
	if !h.requireMethod(w, r, http.MethodGet) {
		return
	}
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller del ticket: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	if !ok {
		// The session resolved, but the account behind it may no longer act: the same answer an
		// unauthenticated document gets, because there is nothing to tell apart for the person.
		redirectToLogin(w, r)
		return
	}

	h.renderTicket(w, r, caller, r.PathValue(pathTicketID))
}

// handleAssets serves the compiled design layer (C2). It requires NO session: the tokens
// and the stylesheet of the login must reach a browser that has not authenticated yet. It
// also never touches the session store — an asset request is not activity (C5).
func (h *Handler) handleAssets(w http.ResponseWriter, r *http.Request) {
	if !h.requireMethod(w, r, http.MethodGet) {
		return
	}

	name := strings.TrimPrefix(r.URL.Path, AssetsPrefix)
	if h.deps.Assets.Files == nil || name == "" || !fs.ValidPath(name) {
		h.assetNotFound(w, r)
		return
	}
	// Directories are not listings: the tree is public, its shape is not an endpoint.
	if info, err := fs.Stat(h.deps.Assets.Files, name); err != nil || info.IsDir() {
		h.assetNotFound(w, r)
		return
	}

	http.ServeFileFS(w, r, h.deps.Assets.Files, name)
}

// assetNotFound answers a missing asset. It downgrades the cache directive on purpose: the
// immutable policy of C7 describes a CONTENT-HASHED file, and a 404 cached for a year is
// the one response a browser would refuse to forget.
func (h *Handler) assetNotFound(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", documentsCacheControl)
	http.Error(w, "no encontramos ese recurso.", http.StatusNotFound)
}

// requireMethod enforces the single method of a route. A mismatch is a Spanish 405 with the
// allowed method declared, never an English default.
func (h *Handler) requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	h.methodNotAllowed(w, method)
	return false
}

// methodNotAllowed answers the Spanish 405 of C2, declaring every method the route accepts:
// /login takes GET and POST, and a refusal that named only one of them would be wrong.
func (h *Handler) methodNotAllowed(w http.ResponseWriter, allowed ...string) {
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	h.renderError(w, http.StatusMethodNotAllowed, msgMethodNotAllowed)
}

// pageData is the single render carrier of the panel's documents. One struct, because the
// templates share the head (the stylesheet link) and each one reads the fields its state
// has: the login its CSRF field and its refusals, an error its status and message.
type pageData struct {
	// Stylesheet is the URL of the compiled design layer, or empty when none was built.
	Stylesheet string

	// CSRF is the double-submit token rendered into the login form's hidden field (C6).
	CSRF string

	// Status is the HTTP status an error document reports, and Message the Spanish
	// sentence the person reads.
	Status  int
	Message string

	// Alert is the STATE-level sentence of C3, rendered with role="alert" above the form:
	// the credentials are wrong, the panel is throttled, or the stored hash cannot be read.
	// Empty on the first paint, because a message about a failure that did not happen is
	// false content (advisory R3-001).
	Alert string

	// Flash is B5's one-shot sentence of this load — C3's expired session, or the result of a
	// board action — and it is EMPTY unless the request brought a flash cookie, because that
	// cookie is deleted by the load that shows it. It carries the sentence, never the request:
	// the text is either the one the closed kind names in flash.go or the one a use case
	// authored and the server kept under an opaque token.
	Flash string

	// Board is the state of B1's document: the filter it was read with, the page it renders and
	// the actions it offers. It is nil for every other document.
	Board *boardView

	// Confirm is B6's confirmation state: a transition that notifies was submitted and NOT
	// executed, and the document asks for the second POST. It is nil for the board itself.
	Confirm *boardConfirm

	// Workflow is the state of the workflow editor's document (T5 S2): the types it offers, the
	// configuration it read and the notice of the read that was refused. It is nil for every
	// other document.
	Workflow *workflowView

	// Ticket is the state of the single-ticket document (S4 of T5): the facts of ONE ticket, the
	// transitions the server offers for it, and the filters of the board view it was opened from.
	// It is nil for every other document.
	Ticket *ticketView

	// Catalog is the state of the catalog screen (T6 S1): the search it was read with, the items it
	// lists, and the form of the item it edits. It is nil for every other document.
	Catalog *catalogView

	// Areas is the state of the areas screen (T6 S2): the areas it lists with their staff, the form
	// that creates one, the row form that renames one and the confirmation of a delete. It is nil
	// for every other document.
	Areas *areasView

	// Staff is the state of the team screen (T6 S3a's read, S3b's writes): the internal accounts it lists
	// with their role, their active and bookable flags and their buffer, plus the state of the account
	// being created. It is nil for every other document.
	Staff *staffView

	// Schedules is the state of the schedules screen (T6 S4): the bookable accounts it offers, the calendar
	// of the one it shows, and the state of the exception being added. It is nil for every other document.
	Schedules *schedulesView

	// Profile is the state of the business profile screen (T6 S5): its three sections — identity and
	// channels, address, loyalty — with the text each form holds, or the one a refused submission typed.
	// It is nil for every other document.
	Profile *profileView

	// Clients is the state of the clients screen (T7): the two sides of the merge form, and the
	// confirmation of a merge the first POST did not execute. It is nil for every other document.
	Clients *clientsView

	// Reports is the state of the operational dashboard (T8): the three count tables, the weekly
	// trend of every week of the window, the zone the weeks were cut in and the instant of the read —
	// or the sentence of a read that was refused. It is nil for every other document.
	Reports *reportsView

	// Loyalty is the state of the loyalty report (F5 T2/T3): the recurrence table, the inactive
	// clients, the ranking of consumption with its two measures, the window and the instant of the read
	// — or the sentence of a read that was refused. It is nil for every other document.
	Loyalty *loyaltyView

	// EmailError and PasswordError are the FIELD-level refusals of C3: a shape rejection
	// rendered next to the input that produced it, so the person knows which one to fix
	// without parsing the sentence.
	EmailError    string
	PasswordError string

	// EmailHelp replaces the email field's standing help when a state has something better
	// to say there. C3 uses it for the gate's counter after a rejection ("intento 3 de 5");
	// the password field keeps its own help, which is never replaced by an internal signal.
	EmailHelp string
}

// render writes one document. The status is flushed before the template runs, so a
// rendering failure cannot turn a 200 into a 500 mid-body; it is logged instead, because
// the only alternative — buffering every document — would hide the bug just as well.
func (h *Handler) render(w http.ResponseWriter, status int, name string, data pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := h.templates.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("panel: no se pudo renderizar %s: %v", name, err)
	}
}

func (h *Handler) renderError(w http.ResponseWriter, status int, message string) {
	h.render(w, status, templateError, pageData{
		Stylesheet: h.stylesheetURL(),
		Status:     status,
		Message:    message,
	})
}

// stylesheetURL composes the URL of the CSS bundle from the asset set. Empty stays empty:
// a document without a build renders without a <link> instead of pointing at nothing.
func (h *Handler) stylesheetURL() string {
	if h.deps.Assets.Stylesheet == "" {
		return ""
	}
	return AssetsPrefix + h.deps.Assets.Stylesheet
}

// seeOther is the 303 of C2. Post/Redirect/Get semantics: the browser re-issues the
// document request as a GET, so a reload never repeats the action.
func seeOther(w http.ResponseWriter, r *http.Request, location string) {
	http.Redirect(w, r, location, http.StatusSeeOther)
}

// redirectToLogin is B1's "sin sesión → 303 /login" for a document that needs a session.
//
// It is the ONLY place the expired-session flash is emitted, and the flash is emitted ONLY
// when the request ARRIVED with a session cookie (rider R3-flash-first-visit-copy): a first
// visit is not an expiry. A stranger who has never signed in is sent to the form with nothing
// said, while a person whose cookie no longer resolves is told what happened — the two cases
// share this redirect, and the incoming cookie is the only thing that tells them apart.
//
// It is one function rather than a line repeated per route because the board's four POSTs
// answer this exact 303 too (B1), and a flash that one route forgets is a person told nothing
// while the sentence they needed was sitting in the contract.
func redirectToLogin(w http.ResponseWriter, r *http.Request) {
	if _, err := r.Cookie(sessionCookieName); err == nil {
		setFlash(w, r, expiredFlash())
	}
	seeOther(w, r, "/login")
}

// compile-time proof that the panel is an http.Handler.
var _ http.Handler = (*Handler)(nil)
