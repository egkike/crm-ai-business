package web

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

// This file is the three riders T4's closing review left with a T5 owner
// (odd/tasks/backlog.md:23-25), each with the effect it names pinneable from the transport:
//
//	R1-transition-empty-state-skips-detail-gate + R3-002 — a blank `state` skipped B6's gate
//	R3-001                                            — a failed board read ate the flash token
//	R1-flash-claim-loss-on-mint-failure               — a mint failure lost the confirmation
//
// The three are transport defects, so each test asserts the effect the PERSON sees: which use
// cases ran, which cookie travelled, and which sentence arrived.

// failingFlash is B5's store when the token cannot be minted. crypto/rand offers no injectable
// failure (the same reason Dependencies.MintCSRF exists), so the store is the seam that makes
// the loss of the confirmation provable instead of theoretical.
type failingFlash struct{}

func (failingFlash) issue(string) (string, error) {
	return "", errors.New("no hay entropía disponible")
}

func (failingFlash) redeem(string) (string, bool) { return "", false }

// TestTransitionWithAnEmptyStateIsRejectedWithoutReadingTheDetail pins
// R1-transition-empty-state-skips-detail-gate + R3-002: B6's gate IS the detail read, so a
// submission that names no target must be refused BEFORE it — today `board.go` skips the read
// whenever the trimmed target is empty and hands the blank state to the use case, which means
// leaving a field blank is the way around the gate.
func TestTransitionWithAnEmptyStateIsRejectedWithoutReadingTheDetail(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	for _, target := range []string{"", "   "} {
		t.Run("target="+target, func(t *testing.T) {
			board := panelBoardFakes()
			detail := &stubBoardDetail{detail: notifyingDetail(ticket, "nuevo", "atendido")}
			transition := &stubTransition{}
			board.Detail, board.Transition = detail, transition
			panel := buildBoardPanel(t, signedIn(t), board)

			// `confirm=1` is NOT a bypass either: there is nothing to confirm.
			rec := post(panel, "/tickets/"+ticket+"/transicion", "127.0.0.1:3002", boardCookies(),
				boardForm(map[string]string{formFieldState: target, formFieldConfirm: confirmYes}))

			if rec.Code != http.StatusSeeOther {
				t.Fatalf("POST con el estado %q = %d, se espera 303 (rechazo)", target, rec.Code)
			}
			if len(transition.cmds) != 0 {
				t.Fatalf("un estado vacío llegó al caso de uso: %+v", transition.cmds)
			}
			if len(detail.ids) != 0 {
				t.Fatalf("un estado vacío leyó el detalle %v: el gate de B6 se salteó", detail.ids)
			}
			if cookie := responseCookie(t, rec, flashCookieName); cookie == nil {
				t.Fatal("el rechazo no lleva aviso: la persona no sabe por qué no pasó nada")
			}
		})
	}
}

// TestFlashIsNotConsumedWhenTheBoardReadFails pins R3-001: the token is redeemed before the
// board is read, so a store failure renders the 500 and the sentence that was parked for this
// load is gone — shown to nobody, recovered by nobody.
func TestFlashIsNotConsumedWhenTheBoardReadFails(t *testing.T) {
	const sentence = "listo, la operación se completó."

	board := panelBoardFakes()
	board.List = &visibilityBoard{err: errors.New("el almacén no responde")}
	panel := buildBoardPanel(t, signedIn(t), board)

	token, err := panel.flash.issue(sentence)
	if err != nil {
		t.Fatalf("issue() = %v", err)
	}
	cookies := boardCookies()
	cookies[flashCookieName] = token

	failed := get(panel, "/", "127.0.0.1:3002", cookies)
	if failed.Code != http.StatusInternalServerError {
		t.Fatalf("GET / con el almacén caído = %d, se espera 500", failed.Code)
	}
	if cookie := responseCookie(t, failed, flashCookieName); cookie != nil {
		t.Fatalf("el 500 consumió el aviso (%+v): la frase se pierde sin haberse mostrado", cookie)
	}

	// The recovery that matters: the SAME browser asks again once the store answers, and the
	// sentence it never saw is still there.
	panel.deps.Board.List = &visibilityBoard{}
	shown := get(panel, "/", "127.0.0.1:3002", cookies)
	if shown.Code != http.StatusOK {
		t.Fatalf("GET / con el almacén sano = %d, se espera 200", shown.Code)
	}
	if !strings.Contains(shown.Body.String(), sentence) {
		t.Fatal("la frase que el 500 no mostró no volvió a aparecer: el token se consumió igual")
	}
}

// TestTheActionConfirmationIsRenderedWhenTheFlashCannotBeMinted pins
// R1-flash-claim-loss-on-mint-failure: the action already executed, so a redirect to a board
// that cannot carry the sentence tells the person their operation produced nothing.
func TestTheActionConfirmationIsRenderedWhenTheFlashCannotBeMinted(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"

	board := panelBoardFakes()
	take := &stubTake{}
	board.Take = take
	panel := buildBoardPanel(t, signedIn(t), board)
	panel.flash = failingFlash{}

	rec := post(panel, "/tickets/"+ticket+"/tomar", "127.0.0.1:3002", boardCookies(), boardForm(nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("POST con el aviso imposible de emitir = %d, se espera 200 con la frase", rec.Code)
	}
	if len(take.cmds) != 1 {
		t.Fatalf("tomas ejecutadas = %d, se espera 1: la acción ya pasó y no se repite", len(take.cmds))
	}
	if !strings.Contains(rec.Body.String(), msgOperationDone) {
		t.Fatal("el board renderizado no lleva la frase de la operación completada")
	}
}

// TestTheRejectionSentenceIsRenderedWhenTheFlashCannotBeMinted is the same loss on the refusal
// path: a semantic rejection that cannot be parked must still be READ, or the person is told
// nothing about why their action did not happen.
func TestTheRejectionSentenceIsRenderedWhenTheFlashCannotBeMinted(t *testing.T) {
	const ticket = "11111111-1111-4111-8111-111111111111"
	const sentence = "ese ticket ya está asignado a otra persona."

	board := panelBoardFakes()
	board.Take = &stubTake{err: rejection(sentence)}
	panel := buildBoardPanel(t, signedIn(t), board)
	panel.flash = failingFlash{}

	rec := post(panel, "/tickets/"+ticket+"/tomar", "127.0.0.1:3002", boardCookies(), boardForm(nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("POST rechazado sin aviso posible = %d, se espera 200 con la frase", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), sentence) {
		t.Fatal("el rechazo semántico no se muestra: la persona no sabe por qué no se ejecutó")
	}
}
