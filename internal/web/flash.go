package web

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

// This file is B5 (odd/tasks/internal-panel.md): the ONE-SHOT feedback the panel shows after
// a redirect — the expired session of C3 and, from the board's POSTs, the result of an action.
// It closes the `flash-caducidad` backlog row.
//
// Two rules shape it, and both are structural rather than checks a handler must remember:
//
//   - The cookie carries a CLOSED KIND or an OPAQUE TOKEN, never a sentence. The kind
//     vocabulary is closed (today exactly one value, `expired`) and its sentence is a constant
//     of this transport. When the sentence is authored by a USE CASE — the rejection of an
//     action, whose text must have a single owner — the cookie carries an opaque token and the
//     server keeps the pair token→text for the cookie's own 60 s window. The client therefore
//     never holds the sentence, and the worst a forged cookie can do is fail a lookup: an
//     unknown value renders NOTHING.
//
//     The token half exists because a kind per refusal is forgeable: an authenticated person
//     can type `crm_panel_flash=done` into their own cookie jar, and a `done` kind would make
//     the board claim that an operation completed when nothing happened (rider
//     R1-flash-kind-forgeable). Only the transport's own notice keeps a kind, because that
//     sentence belongs to the transport and a forged `expired` claims nothing that happened.
//   - It is shown EXACTLY ONCE. The document that renders it deletes it in the SAME response
//     (takeFlashSentence / takeFlash), and a token is redeemed and dropped from the store, so
//     neither a reload nor a second tab can repeat the sentence.
//
// The attributes are the session cookie's minus the 12 h window — B5 fixes 60 s — and the
// Secure decision is L3's loopback rule, untouched (newFlashCookie, cookies.go).

// flashKind is the closed vocabulary of the flash kinds: the notices this TRANSPORT authors.
// A value outside this set is not a panel flash: it is discarded silently (B5: "malformed or
// unknown value is discarded silently").
type flashKind string

const (
	// flashKindExpired is C3's expired-or-revoked session notice. It rides the 303 to /login
	// a document answers when the session it presented no longer resolves (B1's "sin sesión"
	// column), which is the transport mechanism C3 was missing (`flash-caducidad`).
	//
	// It is the ONLY kind left, and deliberately so: the answer to a board action is authored
	// by the use case that decided it (a `*domain.SemanticError`'s message, or the transport's
	// confirmation of a completed operation), so it travels as a token (see setFlashText).
	flashKindExpired flashKind = "expired"
)

// The sentences of the states this transport owns. One per state, voseo, lowercase — the
// register of the rest of the panel's copy.
const (
	// msgSessionExpired is C3's row "sesión vencida o revocada", verbatim. It is emitted ONLY
	// when the request arrived with a session cookie that no longer resolves: a first visit is
	// not an expiry, and telling a stranger their session expired on their first navigation
	// was the defect this rule closes (rider R3-flash-first-visit-copy).
	msgSessionExpired = "tu sesión venció. volvé a iniciar sesión."

	// msgOperationDone is the confirmation of a board action that completed. It names no
	// ticket and no identifier: B5 forbids echoing input into the flash, and a masked
	// identifier is only worth adding when the board can name the action (the next slice's
	// decision). It is authored HERE — it is the transport confirming its own redirect — and it
	// travels to the board through the token store, never inside the cookie.
	msgOperationDone = "listo, la operación se completó."
)

// flashTokenBytes is the entropy of the token that carries a server-authored sentence: 24
// bytes, 32 base64url characters. It is not the CSRF token's size on purpose — the two are
// different secrets with different lifetimes, and no code should ever compare them.
const flashTokenBytes = 24

// flashWindow is how long a server-authored sentence stays redeemable. It is B5's window and
// the cookie's own Max-Age: a flash nobody consumed inside a minute cannot surface later.
const flashWindow = flashCookieMaxAge * time.Second

// flashMessage is one sentence the panel shows once, from the closed kind vocabulary. The zero
// value is "no flash", and an unknown kind answers an empty sentence, so a handler cannot turn
// it into content.
type flashMessage struct {
	kind flashKind
}

// sentence is the copy of this kind, or empty when the kind is outside B5's vocabulary.
func (m flashMessage) sentence() string {
	if m.kind == flashKindExpired {
		return msgSessionExpired
	}
	return ""
}

// expiredFlash is C3's session notice.
func expiredFlash() flashMessage { return flashMessage{kind: flashKindExpired} }

// flashStore holds the sentences a server-side author produced, addressable only by the
// opaque token that was handed to the browser.
//
// It is one mutex-guarded map with lazy cleanup instead of a goroutine: the panel's traffic is
// a handful of actions per minute, and a sweeper would be a second lifetime to test. Every
// issue and every redeem drops the entries whose window has passed, so the map is bounded by
// the sentences of the last minute — no growth without a consumer, and no shutdown to arrange.
//
// It lives in the Handler (never in a package variable): two handlers in one process — the
// panel and a test — must not be able to redeem each other's tokens.
// flashAnnouncer is B5's store as the handler needs it: one sentence parked under an opaque
// token, and the token redeemed back into that sentence. It is an interface so the two
// failures the store can have — a mint that cannot draw bytes, and an unknown or expired token
// — are provable in tests instead of argued.
type flashAnnouncer interface {
	issue(sentence string) (string, error)
	redeem(token string) (string, bool)
}

type flashStore struct {
	mu    sync.Mutex
	texts map[string]flashText

	// now is the clock of the window. It is the store's only injectable piece and exists so a
	// test can prove the expiry without sleeping for a minute.
	now func() time.Time
}

// flashText is one stored sentence and the instant its window closes.
type flashText struct {
	sentence string
	expires  time.Time
}

// newFlashStore builds an empty store on the real clock.
func newFlashStore() *flashStore {
	return &flashStore{texts: make(map[string]flashText), now: time.Now}
}

// issue mints a token for sentence and stores the pair for one window.
func (s *flashStore) issue(sentence string) (string, error) {
	token, err := mintFlashToken()
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	s.sweep(now)
	s.texts[token] = flashText{sentence: sentence, expires: now.Add(flashWindow)}
	return token, nil
}

// redeem answers the sentence token names and drops it: a flash is shown EXACTLY once, so a
// token presented twice shows nothing the second time. An unknown or expired token answers "",
// false and renders nothing.
func (s *flashStore) redeem(token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	s.sweep(now)

	text, found := s.texts[token]
	if !found {
		return "", false
	}
	delete(s.texts, token)
	if !now.Before(text.expires) {
		return "", false
	}
	return text.sentence, true
}

// sweep drops every entry whose window has closed. The caller holds the lock.
func (s *flashStore) sweep(now time.Time) {
	for token, text := range s.texts {
		if !now.Before(text.expires) {
			delete(s.texts, token)
		}
	}
}

// mintFlashToken draws one token from crypto/rand. math/rand would let a sibling guess a
// pending sentence, which is the whole reason the text does not travel in the cookie.
func mintFlashToken() (string, error) {
	buffer := make([]byte, flashTokenBytes)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("panel web: no se pudo generar el token del aviso: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

// setFlash writes B5's flash cookie for the NEXT document load, carrying a KIND of the closed
// vocabulary. It is the transport authoring its own notice (today: the expired session).
//
// It takes the request because the cookie's Secure attribute is L3's decision on the request's
// Host — the same decision the session and CSRF cookies already follow — and inventing a second
// rule here is how the two would drift.
func setFlash(w http.ResponseWriter, r *http.Request, m flashMessage) {
	if m.sentence() == "" {
		// A kind outside the vocabulary would park a cookie no load could ever show. Logged and
		// not written: a flash the panel cannot render is a bug of the caller, and one line in
		// the operator's log is how it stops being silent.
		log.Printf("panel: flash de un tipo desconocido %q: no se escribe la cookie", m.kind)
		return
	}
	http.SetCookie(w, newFlashCookie(r, string(m.kind)))
}

// setFlashText parks a SERVER-AUTHORED sentence and hands the browser an opaque token
// (rider R1-flash-kind-forgeable): the cookie never carries the text, so a hand-written cookie
// cannot make the board claim an operation that did not happen, and the sentence keeps a single
// owner — the use case that decided it, or this transport's own confirmation.
//
// A store that cannot mint is not fatal, and it is not silent either: it answers false and the
// caller renders the board that carries the sentence instead of redirecting to one that would
// show nothing (rider R1-flash-claim-loss-on-mint-failure).
func (h *Handler) setFlashText(w http.ResponseWriter, r *http.Request, sentence string) bool {
	if sentence == "" {
		log.Printf("panel: se intentó publicar un aviso vacío: no se escribe la cookie")
		return false
	}
	if h.flash == nil {
		log.Printf("panel: el panel no tiene almacén de avisos: no se escribe la cookie")
		return false
	}
	token, err := h.flash.issue(sentence)
	if err != nil {
		log.Printf("panel: no se pudo emitir el aviso de la acción: %v", err)
		return false
	}
	http.SetCookie(w, newFlashCookie(r, token))
	return true
}

// takeFlashCookie reads the flash this request brought and DELETES it in the same response
// (B5: "el GET que la consume la borra en la misma respuesta que la muestra").
//
// The deletion is written before the caller renders, because a Set-Cookie after WriteHeader is
// ignored: every caller takes the flash before rendering, and the header travels with the very
// body that shows the sentence.
//
// A cookie that was presented is deleted even when its value is not one of ours. It can never
// be shown, and leaving it behind would keep it in the browser until its minute runs out — one
// more chance for a value the panel does not understand to be looked at again.
func takeFlashCookie(w http.ResponseWriter, r *http.Request) (string, bool) {
	cookie, err := r.Cookie(flashCookieName)
	if err != nil {
		return "", false
	}
	clearPanelCookie(w, r, flashCookieName)
	return cookie.Value, true
}

// takeFlash reads the flash this request brought as a KIND of the closed vocabulary. It is the
// login's half of B5: the login page shows C3's notice and nothing else, so it never consults
// the token store (a board answer is shown by the board).
func takeFlash(w http.ResponseWriter, r *http.Request) (flashMessage, bool) {
	value, present := takeFlashCookie(w, r)
	if !present {
		return flashMessage{}, false
	}
	message := flashMessage{kind: flashKind(value)}
	if message.sentence() == "" {
		return flashMessage{}, false
	}
	return message, true
}

// takeFlashSentence answers the sentence THIS load shows, from the one flash cookie: the closed
// expired kind, or the text a board action parked under its opaque token. An unknown value of
// either family answers "" — it is deleted and never rendered, never echoed.
func (h *Handler) takeFlashSentence(w http.ResponseWriter, r *http.Request) string {
	value, present := takeFlashCookie(w, r)
	if !present {
		return ""
	}
	if message := (flashMessage{kind: flashKind(value)}); message.sentence() != "" {
		return message.sentence()
	}
	if h.flash == nil {
		return ""
	}
	sentence, ok := h.flash.redeem(value)
	if !ok {
		return ""
	}
	return sentence
}
