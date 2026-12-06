package web

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file owns the panel's cookies — the session of C5, the double-submit token of C6 and
// the one-shot flash of B5 — and the one rule that differs between the loopback deployment and
// a remote one (L3).

// csrfTokenBytes is the entropy of the CSRF token (C6): 32 bytes, rendered as 43 characters
// of base64url without padding, the same shape the session token has.
const csrfTokenBytes = 32

// flashCookieMaxAge is B5's window for the one-shot flash: a minute, longer than any redirect
// this panel issues and short enough that a flash nobody consumed cannot surface in a later
// session. It is NOT domain.SessionAbsoluteTTL: a flash expires by being shown, and the window
// only bounds how long an abandoned one may linger.
const flashCookieMaxAge = 60

// ensureCSRF answers this request's double-submit token, minting the cookie when the request
// arrives without a usable one (C6: "Se emite en el GET /login que no la trae").
//
// A cookie that is not one of our tokens — truncated, forged, empty — is not accepted as
// "the client has one": it is replaced. The form field is written from the value this
// function answers, so a replaced cookie and its field always agree.
func (h *Handler) ensureCSRF(w http.ResponseWriter, r *http.Request) (string, error) {
	if cookie, err := r.Cookie(csrfCookieName); err == nil && isCSRFToken(cookie.Value) {
		return cookie.Value, nil
	}

	minted, err := mintCSRFToken()
	if err != nil {
		return "", err
	}
	http.SetCookie(w, newPanelCookie(r, csrfCookieName, minted))
	return minted, nil
}

// mintCSRFToken draws one token from crypto/rand. math/rand would be predictable from a
// handful of outputs, which is the whole attack the token exists to prevent.
func mintCSRFToken() (string, error) {
	buffer := make([]byte, csrfTokenBytes)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("panel web: no se pudo generar el token CSRF: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

// isCSRFToken reports whether value has the shape this panel mints: base64url without
// padding over exactly csrfTokenBytes bytes.
func isCSRFToken(value string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(decoded) == csrfTokenBytes
}

// newPanelCookie builds a cookie with the attributes C5 and C6 fix for both of them:
// HttpOnly, SameSite=Strict, Path=/, a 12 h Max-Age and Secure EXCEPT over loopback.
//
// The Secure exception is the owner's decision L3, and the reason has to survive here:
// PRD:567 demands Secure while the panel lives on http://127.0.0.1:3002, and a browser
// never stores a Secure cookie received over plain http. The loopback origin cannot leak the
// cookie off the machine, and remote access arrives through a tunnel that already encrypts
// the transit; a remote deployment served in plain HTTP stops persisting the session
// VISIBLY, which is a misconfigured deployment, never a silent degradation.
//
// The 12 h Max-Age is domain.SessionAbsoluteTTL, not a second constant: C6 fixes the same
// window for the CSRF cookie, and the session's absolute window is what C5 already owns.
func newPanelCookie(r *http.Request, name, value string) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(domain.SessionAbsoluteTTL.Seconds()),
		HttpOnly: true,
		Secure:   !isLoopbackHost(r.Host),
		SameSite: http.SameSiteStrictMode,
	}
}

// newFlashCookie builds B5's flash cookie from the SAME decision the other two follow: HttpOnly,
// SameSite=Strict, Path=/ and Secure except over loopback (L3). Only the window differs — B5
// fixes 60 s where C6 fixes the session's 12 h — so the attributes live in one place and the
// loopback rule cannot be reinvented here.
func newFlashCookie(r *http.Request, value string) *http.Cookie {
	cookie := newPanelCookie(r, flashCookieName, value)
	cookie.MaxAge = flashCookieMaxAge
	return cookie
}

// clearPanelCookie expires one panel cookie in this response. The attributes are the ones
// newPanelCookie fixes (Path=/, HttpOnly, SameSite, Secure on loopback policy), because a
// browser only replaces a cookie that matches on name, path and domain: an expiry with a
// different Path would leave the old value alive.
func clearPanelCookie(w http.ResponseWriter, r *http.Request, name string) {
	cookie := newPanelCookie(r, name, "")
	cookie.MaxAge = -1
	cookie.Expires = time.Unix(0, 0).UTC()
	http.SetCookie(w, cookie)
}

// isLoopbackHost reports whether the request's Host is the loopback origin the panel is
// served from. The listener binds 127.0.0.1 (AGENTS.md), so these are the two spellings a
// browser can send on this deployment.
func isLoopbackHost(host string) bool {
	if hostOnly, _, err := net.SplitHostPort(host); err == nil {
		host = hostOnly
	}
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost":
		return true
	}
	return false
}
