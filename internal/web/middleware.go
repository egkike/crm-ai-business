package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is C7: the headers of EVERY panel response and the session middleware of the
// documents.
//
// Two rules shape it:
//
//   - The headers are set before any handler runs, in ServeHTTP, so the Spanish 404 and the
//     405 carry the same protection as the login page. A CSP that only covers the happy path
//     is not a CSP.
//   - Nothing here decides whether a session is valid. The read is domain.SessionStore's
//     authenticated query (one statement, account active, not revoked, not expired) and the
//     inactivity rule is domain.Session.ActiveAt; this layer only asks and fails closed.

const (
	// contentSecurityPolicy is C7's policy, verbatim. It is the FIRST line of defense of the
	// double-submit token (C6: "un XSS derrota el double-submit"), which is why there is no
	// inline script, no inline style and no third-party origin in the panel's documents.
	contentSecurityPolicy = "default-src 'self'; img-src 'self' data:; style-src 'self'; " +
		"script-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

	// documentsCacheControl: a document carries a session and a CSRF token, and neither may
	// survive in a cache (C7).
	documentsCacheControl = "no-store"

	// assetsCacheControl: the design layer's file names carry the content hash Astro writes,
	// so a year of immutability is safe — a changed stylesheet is a changed URL (C7).
	assetsCacheControl = "public, max-age=31536000, immutable"
)

// sessionState is what a document request resolved about its session.
type sessionState struct {
	// Active is true only when the cookie named a session that authenticates as of this
	// request: found by the store AND active by domain.Session.ActiveAt.
	Active bool

	// Session is the resolved session; its ID is what a logout or a CSRF rotation of a
	// later slice needs.
	Session domain.Session
}

// ServeHTTP mounts the panel and applies C7's headers to every response, including the
// refusals, before any handler writes a byte.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Content-Security-Policy", contentSecurityPolicy)

	if strings.HasPrefix(r.URL.Path, AssetsPrefix) {
		header.Set("Cache-Control", assetsCacheControl)
	} else {
		header.Set("Cache-Control", documentsCacheControl)
	}

	if r.Method == http.MethodHead {
		h.serveHead(w, r)
		return
	}

	h.mux.ServeHTTP(w, r)
}

// serveHead answers a HEAD exactly like the GET of the same URL — same status, same
// headers, including the session and CSRF cookies — and discards the body (advisory
// R3-001: a HEAD of a document used to be the Spanish 405).
//
// It normalizes the method ONCE here and discards the body, instead of teaching every
// handler a second verb: a per-route HEAD twin would duplicate the state mapping of C3 and
// the two copies would drift the first time a sentence changes. RFC 9110 gives HEAD the
// same answer as GET with no body, which is exactly this alias.
func (h *Handler) serveHead(w http.ResponseWriter, r *http.Request) {
	get := r.Clone(r.Context())
	get.Method = http.MethodGet
	h.mux.ServeHTTP(&discardedBody{ResponseWriter: w}, get)
}

// discardedBody is a ResponseWriter that drops the body and keeps everything else: the
// status and the headers the handler set are the ones the browser receives.
type discardedBody struct {
	http.ResponseWriter
}

// Write accepts the bytes without storing them. Answering len(p) is honest for HEAD: the
// handler wrote them, there is simply no body on the wire.
func (d *discardedBody) Write(p []byte) (int, error) { return len(p), nil }

// documentHandler is a handler that already knows whether the request carries an active
// session — the state withSession resolves once per document request.
type documentHandler func(w http.ResponseWriter, r *http.Request, session sessionState)

// withSession is C7's document middleware: one authenticated read and at most one activity
// write per DOCUMENT request.
//
// It is deliberately NOT mounted on /assets/: a stylesheet load is not a person being
// active, and counting it would keep a session alive for a tab someone left open on a login
// page that polls nothing.
//
// A store that cannot answer is NOT a logout (advisory R3-002): it renders the panel's own
// internal-error document with a 500, because a 303 to /login would tell a person whose
// session is perfectly valid that it expired, and would hide a broken database behind the
// sentence of an ordinary sign-out.
func (h *Handler) withSession(next documentHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, err := h.resolveSession(r)
		if err != nil {
			log.Printf("panel: no se pudo resolver la sesión del documento: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		next(w, r, session)
	})
}

// resolveSession answers the session of one document request.
//
// It separates the two families of outcome C7 and C5 need apart:
//
//   - a session that does not authenticate — no cookie, unknown token, revoked, expired,
//     idle, or one that died between the read and the activity write — is sessionState{},
//     with NO error. The panel must not tell a stranger which of them happened (C5: "las
//     tres reclusiones son indistinguibles a propósito"), and the documents that need a
//     session answer 303 to /login for all of them.
//   - the store could not be read or written: that is an ERROR, not a verdict. It is an
//     operator problem (advisory R3-002), so withSession answers 500 instead of inventing a
//     logout.
func (h *Handler) resolveSession(r *http.Request) (sessionState, error) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return sessionState{}, nil
	}

	// One clock read for the whole request: the read and the activity write must judge and
	// stamp the same instant, and it travels in the canonical stored form (InstantLayout).
	now := time.Now().UTC().Format(domain.InstantLayout)

	session, found, err := h.deps.Sessions.FindSessionByTokenHash(r.Context(), digestToken(cookie.Value), now)
	if err != nil {
		return sessionState{}, fmt.Errorf("resolver la sesión presentada: %w", err)
	}
	if !found || !session.ActiveAt(now) {
		return sessionState{}, nil
	}

	// The activity write is monotonic (TouchSession never moves last_seen_at backwards) and
	// found=false means the session stopped being active between the read and the write:
	// the request is unauthenticated, not a warning.
	alive, err := h.deps.Sessions.TouchSession(r.Context(), session.ID, now)
	if err != nil {
		return sessionState{}, fmt.Errorf("registrar la actividad de la sesión: %w", err)
	}
	if !alive {
		return sessionState{}, nil
	}

	return sessionState{Active: true, Session: session}, nil
}

// digestToken is the stored form of the session token: sha256 in lowercase hex, the only
// shape the sessions table can hold (C5, `CHECK (length BETWEEN 32 AND 128)`).
func digestToken(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
