package web

import (
	"crypto/sha256"
	"encoding/hex"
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

	h.mux.ServeHTTP(w, r)
}

// documentHandler is a handler that already knows whether the request carries an active
// session — the state withSession resolves once per document request.
type documentHandler func(w http.ResponseWriter, r *http.Request, session sessionState)

// withSession is C7's document middleware: one authenticated read and at most one activity
// write per DOCUMENT request.
//
// It is deliberately NOT mounted on /assets/: a stylesheet load is not a person being
// active, and counting it would keep a session alive for a tab someone left open on a login
// page that polls nothing.
func (h *Handler) withSession(next documentHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next(w, r, h.resolveSession(r))
	})
}

// resolveSession answers the session of one document request.
//
// Every failure — no cookie, unknown token, revoked, expired, idle, a store that cannot
// answer, a session that died between the read and the activity write — is the SAME
// answer: not authenticated. The panel must not tell a stranger which of them happened (C5:
// "las tres reclusiones son indistinguibles a propósito"), and the documents that need a
// session already answer 303 to /login for all of them.
func (h *Handler) resolveSession(r *http.Request) sessionState {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return sessionState{}
	}

	// One clock read for the whole request: the read and the activity write must judge and
	// stamp the same instant, and it travels in the canonical stored form (InstantLayout).
	now := time.Now().UTC().Format(domain.InstantLayout)

	session, found, err := h.deps.Sessions.FindSessionByTokenHash(r.Context(), digestToken(cookie.Value), now)
	if err != nil {
		log.Printf("panel: no se pudo resolver la sesión presentada: %v", err)
		return sessionState{}
	}
	if !found || !session.ActiveAt(now) {
		return sessionState{}
	}

	// The activity write is monotonic (TouchSession never moves last_seen_at backwards) and
	// found=false means the session stopped being active between the read and the write:
	// the request is unauthenticated, not a warning.
	alive, err := h.deps.Sessions.TouchSession(r.Context(), session.ID, now)
	if err != nil {
		log.Printf("panel: no se pudo registrar la actividad de la sesión: %v", err)
		return sessionState{}
	}
	if !alive {
		return sessionState{}
	}

	return sessionState{Active: true, Session: session}
}

// digestToken is the stored form of the session token: sha256 in lowercase hex, the only
// shape the sessions table can hold (C5, `CHECK (length BETWEEN 32 AND 128)`).
func digestToken(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
