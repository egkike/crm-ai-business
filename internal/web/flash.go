package web

import (
	"log"
	"net/http"
)

// This file is B5 (odd/tasks/internal-panel.md): the ONE-SHOT feedback the panel shows after
// a redirect — the expired session of C3 and, from the board's POSTs, the result of an action.
// It closes the `flash-caducidad` backlog row.
//
// Two rules shape it, and both are structural rather than checks a handler must remember:
//
//   - The cookie carries a KIND, never a sentence. The kind vocabulary is closed and the
//     sentence of each kind is a constant of this transport, so no request — no query
//     parameter, no form field, no hand-written cookie — can name the text the person reads.
//     B5 rejects a `?expirada=1` flag for exactly that reason (it lands in the history, travels
//     in the referrers and is trivial to forge); a cookie carrying free text would only move
//     the forging one hop, because the value would still be the client's. Here the worst a
//     forged cookie can do is fail the lookup: an unknown kind renders NOTHING.
//   - It is shown EXACTLY ONCE. The document that renders it deletes it in the SAME response
//     (takeFlash), so the next load no longer sees it and a reload never repeats the sentence.
//
// The attributes are the session cookie's minus the 12 h window — B5 fixes 60 s — and the
// Secure decision is L3's loopback rule, untouched (newFlashCookie, cookies.go).

// flashKind is the closed vocabulary of the flash vocabulary. A value outside this set is not
// a panel flash: it is discarded silently (B5: "malformed or unknown value is discarded
// silently").
type flashKind string

const (
	// flashKindExpired is C3's expired-or-revoked session notice. It rides the 303 to /login
	// that every document needing a session answers (B1's "sin sesión" column), which is the
	// transport mechanism C3 was missing (`flash-caducidad`).
	flashKindExpired flashKind = "expired"

	// flashKindDone is an action of the board that completed (B1: "303 `/` con flash").
	flashKindDone flashKind = "done"

	// flashKindRejected is an action of the board refused with a business answer (B1: "todo
	// rechazo semántico es 303 + flash, nunca un 500 y nunca una página de error seca").
	flashKindRejected flashKind = "rejected"
)

// The sentences of the kinds: one per kind, voseo, lowercase — the register of the rest of the
// panel's copy. This transport owns them for the same reason login.go owns C3's three state
// sentences: the sentence of a state the panel decides is copy of the state, not a value
// assembled from anything the request carried.
const (
	// msgSessionExpired is C3's row "sesión vencida o revocada", verbatim. It is not a lie on a
	// first visit: C3's trigger for that row is "la lectura activa no devuelve fila", which is
	// the same outcome — and resolveSession keeps the three reclusions indistinguishable on
	// purpose (C5), so the transport has no fourth state to offer.
	msgSessionExpired = "tu sesión venció. volvé a iniciar sesión."

	// msgOperationDone is the confirmation of a board action that completed. It names no ticket
	// and no identifier: B5 forbids echoing input into the flash, and a masked identifier is
	// only worth adding when the board can name the action (the next slice's decision).
	msgOperationDone = "listo, la operación se completó."

	// msgOperationRejected is the generic answer to a refused action. A kind that can name its
	// reason (RF5's refusals, each with its own sentence) is a new entry in this closed
	// vocabulary, never a string travelling through the browser.
	msgOperationRejected = "no se pudo completar la operación. volvé a intentar."
)

// flashMessage is one sentence the panel shows once. The zero value is "no flash", and an
// unknown kind answers an empty sentence, so a handler cannot turn it into content.
type flashMessage struct {
	kind flashKind
}

// sentence is the copy of this kind, or empty when the kind is outside B5's vocabulary.
func (m flashMessage) sentence() string {
	switch m.kind {
	case flashKindExpired:
		return msgSessionExpired
	case flashKindDone:
		return msgOperationDone
	case flashKindRejected:
		return msgOperationRejected
	}
	return ""
}

// expiredFlash is C3's session notice; the board's handlers take the other two.
func expiredFlash() flashMessage { return flashMessage{kind: flashKindExpired} }

// doneFlash confirms an action that completed.
func doneFlash() flashMessage { return flashMessage{kind: flashKindDone} }

// rejectedFlash answers an action that was refused.
func rejectedFlash() flashMessage { return flashMessage{kind: flashKindRejected} }

// setFlash writes B5's flash cookie for the NEXT document load.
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

// takeFlash reads the flash this request brought and DELETES it in the same response (B5: "el
// GET que la consume la borra en la misma respuesta que la muestra").
//
// The deletion is written before the caller renders, because a Set-Cookie after WriteHeader is
// ignored: every caller takes the flash before rendering, and the header travels with the very
// body that shows the sentence.
//
// A cookie that was presented is deleted even when its value is not one of ours. It can never
// be shown, and leaving it behind would keep it in the browser until its minute runs out — one
// more chance for a value the panel does not understand to be looked at again.
func takeFlash(w http.ResponseWriter, r *http.Request) (flashMessage, bool) {
	cookie, err := r.Cookie(flashCookieName)
	if err != nil {
		return flashMessage{}, false
	}
	clearPanelCookie(w, r, flashCookieName)

	message := flashMessage{kind: flashKind(cookie.Value)}
	if message.sentence() == "" {
		return flashMessage{}, false
	}
	return message, true
}
