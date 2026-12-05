// Package web is the panel's HTTP transport adapter (F4 T2 of
// odd/tasks/internal-panel.md): the login page, the minimal session document, the static
// assets of the compiled design layer, and the middleware that decides C7's headers and
// the session of every document.
//
// Scope of this slice: the transport skeleton and the GET routes of C2. The login POST,
// logout, the CSRF verification and the forms' error states are S-C2. The use cases those
// verbs need are wired NOW anyway (C8 item 7): a missing dependency must refuse to start
// with a Spanish message, never panic on the first form submission.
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

	// The two panel cookies (C5, C6).
	sessionCookieName = "crm_panel_session"
	csrfCookieName    = "crm_panel_csrf"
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
// *usecase.LockoutAdmin satisfies it; S-C2's login state is its caller.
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

	// Login is the authentication use case (C4). S-C2 is its caller.
	Login LoginAuthenticator

	// Lockout is the operator's exit from the gate (C9/L16). S-C2 is its caller.
	Lockout LockoutClearer

	// Assets is the embedded design layer, plus the stylesheet resolved for it.
	Assets Assets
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

	handler := &Handler{deps: deps, templates: templates}
	handler.mux = handler.routes()
	return handler, nil
}

// routes mounts the GET surface of C2.
//
// The method is checked INSIDE each handler instead of in the pattern (ServeMux's
// `GET /login`): a refusal must be a Spanish document, and the mux's own 405 is a bare
// English line with no body to style.
func (h *Handler) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/login", h.withSession(h.handleLoginPage))
	mux.Handle("/logout", http.HandlerFunc(h.handleLogout))
	mux.Handle(AssetsPrefix, http.HandlerFunc(h.handleAssets))
	mux.Handle("/", h.withSession(h.handleDocument))
	return mux
}

// handleLoginPage is GET /login (C2): the form, with a CSRF cookie minted when the request
// arrives without one; or a 303 to / when it already carries an active session.
//
// It renders NO error alert on first paint (advisory R3-001): a message about a failure
// that did not happen is false content, and the state that produces one is S-C2's.
func (h *Handler) handleLoginPage(w http.ResponseWriter, r *http.Request, session sessionState) {
	if !h.requireMethod(w, r, http.MethodGet) {
		return
	}
	if session.Active {
		seeOther(w, r, "/")
		return
	}

	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		// The token is the form's security field: without it the page is not renderable.
		log.Printf("panel: no se pudo emitir el token CSRF: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, http.StatusOK, templateLogin, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
	})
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
		seeOther(w, r, "/login")
		return
	}

	h.render(w, http.StatusOK, templateSession, pageData{Stylesheet: h.stylesheetURL()})
}

// handleLogout answers 405 to every method in this slice. C2 fixes that answer for GET
// ("`/logout` es POST siempre: un cambio de estado que un enlace o un prefetch pueden
// disparar es un defecto"), and the POST that revokes the session is S-C2 — the state
// changing verbs are deliberately not in this unit.
func (h *Handler) handleLogout(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", http.MethodPost)
	h.renderError(w, http.StatusMethodNotAllowed, msgMethodNotAllowed)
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

// requireMethod enforces the method of a route. A mismatch is a Spanish 405 with the
// allowed method declared, never an English default.
func (h *Handler) requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	h.renderError(w, http.StatusMethodNotAllowed, msgMethodNotAllowed)
	return false
}

// pageData is the single render carrier of the panel's documents. One struct, because the
// templates share the head (the stylesheet link) and each one reads the fields its state
// has: the login its CSRF field, an error its status and message.
type pageData struct {
	// Stylesheet is the URL of the compiled design layer, or empty when none was built.
	Stylesheet string

	// CSRF is the double-submit token rendered into the login form's hidden field (C6).
	CSRF string

	// Status is the HTTP status an error document reports, and Message the Spanish
	// sentence the person reads.
	Status  int
	Message string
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

// compile-time proof that the panel is an http.Handler.
var _ http.Handler = (*Handler)(nil)
