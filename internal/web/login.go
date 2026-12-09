package web

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the state-changing half of C2: POST /login (the attempt, with the states of
// C3 and the order of C4) and POST /logout (C5's revocation). Every POST here verifies the
// double-submit token of C6 FIRST, and a token that does not match has no other effect — no
// gate call, no session read, no cookie change.
//
// Two boundaries are worth naming because they are easy to move by accident:
//
//   - The shape of the form is normalized HERE, once (C3/C4 step 3): the e-mail is trimmed
//     before Authenticate, which resolves exactly what it receives. Without that trim
//     ` owner@example.com ` would not resolve, would cost an attempt and would answer
//     "credenciales incorrectas" over a trailing space. The password is NOT trimmed: a
//     password is a byte string the person chose, and changing it silently is worse than
//     rejecting it.
//   - Nothing here decides whether an attempt is allowed, or how long a wait lasts: the
//     sequence is usecase.Login and the ladder is auth.LoginThrottle. This layer turns the
//     STATE it answers into an HTTP status and the sentence of C3.

// The C3 sentences this layer owns: the three states that carry no field of their own. The
// shape refusals travel as semantic errors from the use case, with their own exact text.
const (
	// msgBadCredentials is the single message for an unknown account, a wrong password and a
	// deactivated account: the panel is not an account oracle (C3).
	msgBadCredentials = "el email o la contraseña no son correctos."

	// msgCSRFRejected is the answer to a token that no longer matches its cookie (C3, C6).
	msgCSRFRejected = "la página venció. recargá e intentá de nuevo."

	// msgHashUnreadable is an OPERATOR fault, not a wrong password (C3, L13/L14): the person
	// can do nothing about it, so the message names who can.
	msgHashUnreadable = "no pudimos validar la contraseña guardada. avisá al dueño del negocio."
)

// The form's field names (C3/C6). They are constants because the handler reads them twice —
// the CSRF check and the credentials — and a typo would read as an empty field.
const (
	formFieldCSRF     = "csrf"
	formFieldEmail    = "email"
	formFieldPassword = "password"
)

// sustainedDenialPrefix is C9's distinguishable prefix: a sustained denial is an alert for
// the operator, and an operator greps for it. It is not a business message and never reaches
// the browser.
const sustainedDenialPrefix = "panel: ALERTA denegación sostenida"

// handleLogin is C2's /login: the form on GET, the attempt on POST, and the Spanish 405 for
// everything else (a state-changing verb that a link or a prefetch could fire is a defect).
func (h *Handler) handleLogin(w http.ResponseWriter, r *http.Request, session sessionState) {
	switch r.Method {
	case http.MethodGet:
		h.renderLoginPage(w, r, session)
	case http.MethodPost:
		h.submitLogin(w, r, session)
	default:
		h.methodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

// renderLoginPage is GET /login (C2): the form, with a CSRF cookie minted when the request
// arrives without a usable one; or a 303 to / when it already carries an active session.
//
// It renders NO alert on first paint (advisory R3-001): a message about a failure that did
// not happen is false content.
func (h *Handler) renderLoginPage(w http.ResponseWriter, r *http.Request, session sessionState) {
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

	// B5's one-shot flash (C3's expired session) is taken before rendering: its deletion header
	// must travel in the response that shows it.
	flash, _ := takeFlash(w, r)
	page := h.loginPage(csrfValue)
	page.Flash = flash.sentence()
	h.render(w, http.StatusOK, templateLogin, page)
}

// submitLogin is POST /login: C6's token, then C4's sequence, then the state of C3.
func (h *Handler) submitLogin(w http.ResponseWriter, r *http.Request, session sessionState) {
	// 1. The token, before anything else (C4 step 1). A mismatch renders the 403 and returns:
	// no gate call, no session write, no cookie is touched.
	csrfValue, ok := h.verifyCSRF(r)
	if !ok {
		h.renderError(w, http.StatusForbidden, msgCSRFRejected)
		return
	}
	if session.Active {
		// A tab that is already signed in posts nothing worth counting (C2: "con sesión →
		// 303 /"). The token was still required: no POST of this panel bypasses C6.
		seeOther(w, r, "/")
		return
	}

	// 2. The form's shape, normalized once, in this order: the transport trims the address
	// and hands the password verbatim (C3/C4 step 3).
	email := strings.TrimSpace(r.PostForm.Get(formFieldEmail))
	result, err := h.deps.Login.Authenticate(r.Context(), email, r.PostForm.Get(formFieldPassword))
	if err != nil {
		h.renderLoginError(w, csrfValue, err)
		return
	}

	h.renderLoginResult(w, r, csrfValue, email, result)
}

// renderLoginResult maps the four business states of C3 to their answer.
//
// Every one of them is the use case WORKING, so none of them is a 500. The body of a refused
// attempt is the form again — with the token it already had, never a new one — because the
// person's next move is to correct a field of that form.
func (h *Handler) renderLoginResult(w http.ResponseWriter, r *http.Request, csrfValue, email string, result usecase.LoginResult) {
	switch result.Status {
	case usecase.LoginAuthenticated:
		// The CSRF token is MINTED FIRST, before a single cookie is written, and the order is
		// the contract: minting is the only step of this branch that can fail, and a response
		// that had already set the session cookie would answer 500 while leaving a live
		// session in the browser (advisories R1-session-cookie-before-csrf-rotation-failure
		// and R3-login-partial-cookie-on-csrf-mint-failure). With the mint out of the way the
		// two Set-Cookie calls cannot fail, so the pair is written atomically or not at all.
		//
		// The session cookie carries the token in the clear, as C5 fixes; the row keeps only
		// its sha256. The CSRF token is rotated in the same response: without rotation a
		// leaked pre-login token would be valid for the session that just began (C6).
		rotated, err := h.deps.MintCSRF()
		if err != nil {
			log.Printf("panel: no se pudo rotar el token CSRF tras el login: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		http.SetCookie(w, newPanelCookie(r, sessionCookieName, result.Token))
		http.SetCookie(w, newPanelCookie(r, csrfCookieName, rotated))
		seeOther(w, r, "/")

	case usecase.LoginRejected:
		h.logSustainedDenial(email, result)
		page := h.loginPage(csrfValue)
		page.Alert = msgBadCredentials
		// C3's only use of the counter: the field's help, "intento 3 de 5".
		page.EmailHelp = attemptHelp(result.Failures)
		h.render(w, http.StatusOK, templateLogin, page)

	case usecase.LoginThrottled:
		h.logSustainedDenial(email, result)
		// The wait is advertised exactly as the copy says it: the same rounded-up second
		// count in the header and in the sentence, so a person reading "30 segundos" cannot
		// be told `Retry-After: 29` by the same response.
		seconds := retryAfterSeconds(result.RetryAfter)
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		page := h.loginPage(csrfValue)
		page.Alert = throttledMessage(seconds)
		h.render(w, http.StatusTooManyRequests, templateLogin, page)

	case usecase.LoginHashUnreadable:
		h.logSustainedDenial(email, result)
		// ONE line, and it names the address only through auth.MaskIdentifierForAudit: the stored
		// hash is an operator secret and the local part of an address is PII (AGENTS.md). The AUDIT
		// mask and not the display one, because a line is read for the event, not for the person: with
		// a domain it prints the domain (the business's, which makes the line attributable) and with
		// no domain it prints nothing of the value. No attempt was counted — this is the operator's
		// fault, not the person's (C3/L14).
		log.Printf("panel: hash de contraseña ilegible para %s: el login se rechazó sin consumir intento",
			auth.MaskIdentifierForAudit(email))
		page := h.loginPage(csrfValue)
		page.Alert = msgHashUnreadable
		h.render(w, http.StatusOK, templateLogin, page)

	default:
		// An unknown state is a bug in the vocabulary, not a business answer: fail closed with
		// the generic copy instead of rendering a form with no explanation.
		log.Printf("panel: el login devolvió un estado desconocido: %q", result.Status)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
	}
}

// renderLoginError answers the two families of error Authenticate can return.
//
// A *domain.SemanticError is a SHAPE refusal (C3's empty/oversized fields): it renders the
// form again with the message attached to the field it belongs to, at 200, because the person
// has a field to fix and the request was not refused as a whole. Anything else means the
// backend could not answer, which is the panel's generic internal error — never a sentence
// that claims the credentials were wrong.
func (h *Handler) renderLoginError(w http.ResponseWriter, csrfValue string, err error) {
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		page := h.loginPage(csrfValue)
		switch semantic.Code() {
		case usecase.CodeInvalidLoginEmail:
			page.EmailError = semantic.Message()
		case usecase.CodeInvalidLoginPassword:
			page.PasswordError = semantic.Message()
		default:
			// A shape refusal this form has no field for would be invisible copy: fail closed
			// instead of showing a message nobody can act on.
			log.Printf("panel: el login rechazó la forma con un código sin campo en el formulario: %s", semantic.Code())
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		h.render(w, http.StatusOK, templateLogin, page)
		return
	}

	log.Printf("panel: no se pudo completar el intento de acceso: %v", err)
	h.renderError(w, http.StatusInternalServerError, msgInternal)
}

// handleLogout is POST /logout (C2, C5): revoke the presented session and end both panel
// cookies, then 303 to the login.
//
// It is POST-only, and GET answers the Spanish 405: a state change an <img src> or a
// prefetch can fire is a defect. The CSRF token is required exactly when there is something
// to change — an ACTIVE session — because C2 fixes the no-session answer as an idempotent
// 303, and revoking nothing cannot be forged into. The moment a session is on the line, a
// missing token is a 403 with no effect.
func (h *Handler) handleLogout(w http.ResponseWriter, r *http.Request, session sessionState) {
	if !h.requireMethod(w, r, http.MethodPost) {
		return
	}

	if session.Active {
		if _, ok := h.verifyCSRF(r); !ok {
			h.renderError(w, http.StatusForbidden, msgCSRFRejected)
			return
		}
		// The canonical instant, never time.Now()'s own spelling: the adapter refuses any
		// other form instead of storing it (C5/R3-4).
		now := time.Now().UTC().Format(domain.InstantLayout)
		if _, err := h.deps.Sessions.RevokeSession(r.Context(), session.Session.ID, now); err != nil {
			// A store that cannot revoke is not a logout (advisory R3-002): telling the person
			// they left while the session is still valid is the one answer that is always wrong.
			log.Printf("panel: no se pudo revocar la sesión del logout: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
	}

	// Expired in every case, including the idempotent one: a stale cookie that no longer
	// authenticates anything must be removed, not kept until its 12 h run out.
	clearPanelCookie(w, r, sessionCookieName)
	clearPanelCookie(w, r, csrfCookieName)
	seeOther(w, r, "/login")
}

// verifyCSRF compares the form's hidden field with the cookie in constant time (C6).
//
// Only the BODY is read: a `?csrf=` in the query string must never satisfy the check, because
// the double-submit rests on both sides coming from the server — the cookie and the field the
// server wrote — and a query parameter is the half an attacker can choose.
func (h *Handler) verifyCSRF(r *http.Request) (string, bool) {
	if err := r.ParseForm(); err != nil {
		// A body that cannot be parsed carries no token we can trust. It is the same 403.
		return "", false
	}
	cookie, err := r.Cookie(csrfCookieName)
	if err != nil {
		return "", false
	}
	field := r.PostForm.Get(formFieldCSRF)
	if subtle.ConstantTimeCompare([]byte(field), []byte(cookie.Value)) != 1 {
		return "", false
	}
	return cookie.Value, true
}

// logSustainedDenial is C9's consumer of auth.LoginGate.SustainedThrottle: ONE line, with the
// distinguishable prefix, the MASKED identifier and the minutes of denial.
//
// It masks with auth.MaskIdentifierForAudit and not with the panel's display mask: a line is read for
// the event, so an identifier with no domain keeps nothing of itself — the display mask keeps the last
// four digits of a phone number for the Owner's screens, which is the client's PII in a log file
// (review-7bc5802b0956a50f, R3-mask-without-domain-weakened). With a domain the two masks agree: the
// domain is the business's, and it is what makes the line attributable without exposing who it was.
//
// It decides nothing — the ladder already did — and it never reaches the browser. The minutes
// are the PROVEN lower bound and are reported as such: the flag means the episode has lasted
// at least auth.LoginSustainedDenial, and the transport has no access to the anchor itself.
func (h *Handler) logSustainedDenial(email string, result usecase.LoginResult) {
	if !result.SustainedDenial {
		return
	}
	log.Printf("%s: %s lleva al menos %d minutos denegado (%s); el operador lo libera con "+
		"`crm-ai-business setup --clear-login-attempts`",
		sustainedDenialPrefix, auth.MaskIdentifierForAudit(email), int(auth.LoginSustainedDenial.Minutes()), result.Status)
}

// loginPage is the render carrier of the login form in every state: the design layer's
// stylesheet and the token the form must repeat.
func (h *Handler) loginPage(csrfValue string) pageData {
	return pageData{Stylesheet: h.stylesheetURL(), CSRF: csrfValue}
}

// retryAfterSeconds rounds the gate's remainder UP, never down (C3/L13): a gate that is still
// shut must not advertise "0 seconds", and 29.2 s of wait is 30 seconds of Retry-After.
func retryAfterSeconds(wait time.Duration) int {
	seconds := int(math.Ceil(wait.Seconds()))
	if seconds < 1 {
		// Only reachable from a non-positive remainder, which the gate never reports while it
		// is denying. The floor keeps the header and the sentence truthful if it ever is.
		return 1
	}
	return seconds
}

// throttledMessage is C3's sentence with its plural fixed: `en 1 segundo` / `en N segundos`,
// never `en 1 segundos`.
func throttledMessage(seconds int) string {
	if seconds == 1 {
		return "demasiados intentos seguidos. volvé a intentar en 1 segundo."
	}
	return fmt.Sprintf("demasiados intentos seguidos. volvé a intentar en %d segundos.", seconds)
}

// attemptHelp is C3's only use of the gate's counter: the field help of a rejected attempt.
func attemptHelp(failures int) string {
	return fmt.Sprintf("intento %d de %d", failures, auth.LoginFailureThreshold)
}
