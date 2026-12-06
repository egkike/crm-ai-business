// Package web is the panel's HTTP transport adapter (F4 T2 of
// odd/tasks/internal-panel.md): the login page, the minimal session document, the static
// assets of the compiled design layer, and the middleware that decides C7's headers and
// the session of every document.
//
// Scope of this slice: the transport of C2 — the login page and its POST (C3's states, C4's
// order), logout, the CSRF verification of C6, the Spanish refusals and the middleware that
// decides C7's headers and the session of every document. The board and the settings screens
// (T4-T8) add their own handlers and templates here.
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

	handler := &Handler{deps: deps, templates: templates}
	handler.mux = handler.routes()
	return handler, nil
}

// routes mounts the surface of C2.
//
// The method is checked INSIDE each handler instead of in the pattern (ServeMux's
// `GET /login`): a refusal must be a Spanish document, and the mux's own 405 is a bare
// English line with no body to style.
func (h *Handler) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/login", h.withSession(h.handleLogin))
	mux.Handle("/logout", h.withSession(h.handleLogout))
	mux.Handle(AssetsPrefix, http.HandlerFunc(h.handleAssets))
	mux.Handle("/", h.withSession(h.handleDocument))
	return mux
}

// handleDocument is the document catch-all of C2: "/" is the session page, every other path
// is the Spanish 404, and an unauthenticated "/" is a 303 to the login.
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

	// The flash is taken BEFORE rendering: its deletion header has to travel with the very body
	// that shows the sentence (B5), and a Set-Cookie written after WriteHeader is ignored.
	flash, _ := takeFlash(w, r)
	h.render(w, http.StatusOK, templateSession, pageData{
		Stylesheet: h.stylesheetURL(),
		Flash:      flash.sentence(),
	})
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
	// the text is the one the kind names in flash.go.
	Flash string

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

// redirectToLogin is B1's "sin sesión → 303 /login" for a document that needs a session, and
// the ONLY place the expired-session flash is emitted: C3 promises the notice and, until this
// slice, no mechanism transported it (`flash-caducidad`).
//
// It is one function rather than a line repeated per route because the board's four POSTs
// answer this exact 303 too (B1), and a flash that one route forgets is a person told nothing
// while the sentence they needed was sitting in the contract.
func redirectToLogin(w http.ResponseWriter, r *http.Request) {
	setFlash(w, r, expiredFlash())
	seeOther(w, r, "/login")
}

// compile-time proof that the panel is an http.Handler.
var _ http.Handler = (*Handler)(nil)
