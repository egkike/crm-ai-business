package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the clients screen (odd/tasks/internal-panel.md T7, RF3): the panel's merge of two
// client rows that turned out to be the same person. It is the FIRST screen of the panel about
// clients, and the merge is its only operation.
//
// # What it owns, and what it does not
//
// Three things: the form that names the two sides, the double gate a destructive act gets in this
// panel, and the sentence that renders what moved. Everything else is one layer in. Whether both
// rows exist, whether one of them was already absorbed, what exactly moved and whether the absorbed
// row kept an identifier are the store's answers (domain.ClientMergeStore, inside one transaction);
// who may order a merge is usecase.MergeClientsAdmin's own CodeRoleNotAllowed sentence, rendered
// here verbatim. This file adds no second copy of any of those rules.
//
// # Why the form asks for identifiers instead of listing clients
//
// The product has no client listing and no client search: the only client read that exists is
// ClientByIdentifier — one row by its natural identifier. A list built for this screen would be a
// second query with no owner and no requirement behind it, so the operator identifies each side the
// way the product itself identifies a client: the channel it arrived on, and the identifier (a phone
// byte-exact, an e-mail folded to lower case by the query). The GET resolves NOTHING: the document is
// the form, and every read happens on the submission that names the rows.
//
// # The two gates, and why the second one is a different action
//
// A merge is irreversible in practice — two histories become one and the absorbed row stops
// identifying anybody — so it takes the same double gate the areas' deletion takes. The first POST
// (`accion=fusionar`) resolves both sides and executes NOTHING; it renders the pair the operator
// named with the second POST's button. `accion=fusionar-confirmado` is its own action on purpose: the
// confirmation is a document a person saw, never the same submission sent twice (the
// `eliminar-confirmado` idiom of T6's areas screen).
//
// # Where the result goes, and why it is a sentence
//
// A completed merge does not answer its own POST. It redirects (Post/Redirect/Get, the panel's rule
// for a real write) and the counts travel as this transport's one-shot flash sentence, minted from
// dto.ClientMergeResult: a table of counts rendered by the document that also re-posts a merge would
// be a page whose reload asks for the same destructive act again.
//
// # The one warning only this screen can issue
//
// dto.ClientMergeResult documents it: a false PhoneTransferred/EmailTransferred flag means "nothing
// moved", which happens BOTH when the absorbed row had no such identifier and when the survivor
// already had one of its own. dto.ClientRecord carries no identifiers, so the only identifier this
// screen can PROVE was on the absorbed row is the one that resolved it — and only when the flag for
// that channel is false does the result say the value stayed behind. When nothing can be proven the
// screen says nothing, because a warning about an identifier nobody left is a false alarm attached
// to a destructive act.

// The clients screen's two routes: the document (GET) and the merge it submits (POST). They are two
// routes and not one with two methods because the read is a form and the write is an irreversible
// action — the board's shape (B1), where a document and its actions never share a pattern.
const (
	pathSettingsClients      = "/settings/clientes"
	pathSettingsClientsMerge = "/settings/clientes/fusionar"
)

// The hidden field that makes the write route a dispatcher — the panel's one name for it, shared with
// the catalog, the areas, the team and the workflow editor — and the two actions of this screen.
const (
	formClientAction = "accion"

	// actionMergeClients is the FIRST gate: it resolves both sides and executes nothing, so the page can
	// name the pair it is about to fuse and offer the second POST.
	actionMergeClients = "fusionar"

	// actionConfirmMergeClients is the second POST, and it is its own action: the merge runs here and
	// nowhere else.
	actionConfirmMergeClients = "fusionar-confirmado"
)

// The fields of the form: each side's channel and identifier, and the reason the operator gives.
//
// `canal_*` posts the DTO's own channel vocabulary (`phone`, `email`) because the select offers exactly
// those two values — the same choice the staff screen makes with the role vocabulary — so the handler
// receives what ClientByIdentifier takes and no translation table exists to drift.
const (
	formClientSurvivorChannel    = "canal_sobreviviente"
	formClientSurvivorIdentifier = "identificador_sobreviviente"
	formClientAbsorbedChannel    = "canal_absorbido"
	formClientAbsorbedIdentifier = "identificador_absorbido"
	formClientMergeReason        = "motivo"
)

// The sides, as the copy names them. They are noun phrases because they land in the middle of a
// sentence ("el canal del cliente que sobrevive"), one per side, so a person reading a refusal knows
// which of the two fields to fix.
const (
	mergeSideSurvivor = "cliente que sobrevive"
	mergeSideAbsorbed = "cliente que se fusiona"
)

// The copy this transport owns. Every business refusal — the two rows cannot be the same client, the
// duplicate was already absorbed, the role may not merge — is the use case's or the store's sentence,
// and restating one here would be the second owner the panel forbids. What lives below is only what
// the FORM and the READ can get wrong before a merge exists at all.
const (
	// msgClientsMergeConfirm is the first gate's notice: the only thing a confirmation can promise
	// before the merge runs. The counts are NOT here (nobody knows them yet) and the sentence says what
	// the act costs instead of hinting at it.
	msgClientsMergeConfirm = "vas a fusionar dos fichas de cliente en una sola: la absorbida deja de identificar a nadie y esto no se puede deshacer."

	// msgClientsMergeSameRow answers the two sides naming the same row. It is the FORM's observation —
	// two submitted identifiers arrived at one row — and not a restatement of
	// domain.ClientMerge.Validate's own "un cliente consigo mismo" rule, which still governs the command
	// the use case receives.
	msgClientsMergeSameRow = "los dos datos son del mismo cliente: una fusión necesita dos fichas distintas."
)

// The ports the clients screen consumes: the narrow view of each collaborator, declared here so the
// panel's tests exercise the transport and never a use case's or an adapter's own suite (the precedent
// is LoginAuthenticator in handler.go).
type (
	// ClientLookup is the only client read the product has: one row by its natural identifier on the
	// channel the operator named. *repository.ClientsRepo satisfies it.
	ClientLookup interface {
		ClientByIdentifier(ctx context.Context, channel dto.Channel, identifier string) (dto.ClientRecord, bool, error)
	}

	// ClientMerger is the merge itself: the use case that re-asserts the role, validates the command and
	// hands the domain's ClientMergeStore the transaction. *usecase.MergeClientsAdmin satisfies it.
	ClientMerger interface {
		Execute(ctx context.Context, caller auth.Caller, cmd dto.ClientMergeCommand) (dto.ClientMergeResult, error)
	}
)

// ClientsDependencies is the clients screen's wiring: one value instead of one field per handler, so the
// pieces that make the document arrive together and are validated together (Dependencies.Clients).
type ClientsDependencies struct {
	// Lookup resolves each side of the form. It is the store's read, never this layer's: a phone matches
	// byte-exact and an e-mail folds to lower case in the query, exactly as the §3.8 resolver does.
	Lookup ClientLookup

	// Merge is the merge use case. The panel does not call the store: the transaction, the audit row and
	// the Spanish refusals are the use case's and the adapter's.
	Merge ClientMerger
}

// validate refuses partial clients wiring, one missing port per message. A screen missing one could only
// fail on the request that needed it.
func (d *ClientsDependencies) validate() error {
	switch {
	case d.Lookup == nil:
		return errors.New("panel web: se requiere la lectura de clientes por identificador")
	case d.Merge == nil:
		return errors.New("panel web: se requiere el caso de uso de la fusión de clientes")
	}
	return nil
}

// clientsView is everything the clients document renders. It is built by the handler and read by the
// template, and it carries no container and no use case.
//
// The four left-hand fields are the form's state: empty on the first paint, exactly what the person
// typed when a submission was refused, and what the confirmation re-posts — the panel's rule that a
// rejection never discards a person's work, and that a confirmed act re-sends the values the person
// saw.
type clientsView struct {
	SurvivorChannel    string
	SurvivorIdentifier string
	AbsorbedChannel    string
	AbsorbedIdentifier string
	Reason             string

	// Confirm is the first gate's state: set only when both sides resolved and the merge has NOT run, so
	// the document names the two rows and offers the second POST. Nil for every other state.
	Confirm *clientsConfirm
}

// clientsConfirm is the confirmation of a merge: the two rows the first POST resolved, not fused.
type clientsConfirm struct {
	// SurvivorName and AbsorbedName are the resolved rows' display names — the facts a person needs to
	// recognise a client, and the only ones dto.ClientRecord carries.
	SurvivorName string
	AbsorbedName string

	// SurvivorKind/SurvivorIdentifier and AbsorbedKind/AbsorbedIdentifier are the channels and the
	// identifiers as they will be read, masked with the repository's PII convention: the panel never
	// echoes an identifier raw into a sentence.
	SurvivorKind       string
	SurvivorIdentifier string
	AbsorbedKind       string
	AbsorbedIdentifier string
}

// handleSettingsClients answers GET /settings/clientes: the document.
//
// The order is the settings surface's: the method, the session ("sin sesión → 303 /login"), the caller,
// whose role the rows answer on every request, and the Owner/Admin visibility gate RF16 puts on this
// surface. That gate decides who may SEE the screen and nothing else — the authority to merge is the use
// case's, re-asserted inside it (AGENTS.md boundary contract 1).
func (h *Handler) handleSettingsClients(w http.ResponseWriter, r *http.Request, session sessionState) {
	if !h.requireMethod(w, r, http.MethodGet) {
		return
	}
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller de los clientes: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	// CanManageWorkflows is owner and admin, and it answers false for an unrecognized role: the gate fails
	// closed. A staff member reads tickets through Hermes, not clients from the panel, so they answer
	// exactly like an account that may no longer act.
	if !ok || !caller.Role.CanManageWorkflows() {
		redirectToLogin(w, r)
		return
	}

	h.renderClientsPage(w, r, clientsView{}, "")
}

// handleSettingsClientsMerge answers POST /settings/clientes/fusionar. It is a DISPATCHER: the form's hidden
// `accion` field says which of the page's two buttons sent it.
//
// The prologue is the board's POST prologue, reused rather than copied (beginBoardAction): the session
// first, because "sin sesión → 303 /login" holds for every POST of the panel; the double-submit token
// second, BEFORE any read or use case, so a request without it cannot resolve, write or disclose
// anything; the caller last, whose role the rows answer.
func (h *Handler) handleSettingsClientsMerge(w http.ResponseWriter, r *http.Request, session sessionState) {
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}

	switch strings.TrimSpace(r.PostForm.Get(formClientAction)) {
	case actionMergeClients:
		h.askMergeClients(w, r)
	case actionConfirmMergeClients:
		h.mergeClients(w, r, caller)
	default:
		// A submission that names no action — or one this route does not have — is a malformed
		// submission and not a method problem: the answer is this document (200) with the panel's
		// sentence and nothing executed (the catalog's and the areas' rule).
		h.renderClientsPage(w, r, clientsViewOf(r.PostForm), msgUnknownAction)
	}
}

// askMergeClients is the FIRST gate: the POST that names a merge and executes nothing.
//
// It resolves both sides, which is the point of asking at all: a typo in one of the two identifiers is
// caught BEFORE the person confirms an irreversible act, and the sentence names the field to fix. What the
// confirmation can promise is only what the operator typed plus the two rows it resolved — the counts
// belong to nobody until the merge runs.
func (h *Handler) askMergeClients(w http.ResponseWriter, r *http.Request) {
	view := clientsViewOf(r.PostForm)

	sides, problem, err := h.resolveClientSides(r.Context(), view)
	if err != nil {
		log.Printf("panel: no se pudieron leer los clientes de la fusión: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	if problem != "" {
		h.renderClientsPage(w, r, view, problem)
		return
	}

	view.Confirm = &clientsConfirm{
		SurvivorName:       clientMergeName(sides.Survivor),
		AbsorbedName:       clientMergeName(sides.Absorbed),
		SurvivorKind:       identifierKind(sides.SurvivorSide.Channel),
		SurvivorIdentifier: auth.MaskIdentifier(sides.SurvivorSide.Identifier),
		AbsorbedKind:       identifierKind(sides.AbsorbedSide.Channel),
		AbsorbedIdentifier: auth.MaskIdentifier(sides.AbsorbedSide.Identifier),
	}
	h.renderClientsPage(w, r, view, msgClientsMergeConfirm)
}

// mergeClients is the second gate: the POST that fuses the two rows.
//
// The order is the contract. Both sides are resolved again — the confirmation is a document the browser
// re-sends, and the rows it named are what must be read NOW — and only the RESOLVED ids reach the use
// case: a form that named ids directly would let a hand-written submission fuse two arbitrary clients
// without ever showing them to a person. The use case then re-asserts the role, validates the command and
// hands the store its transaction, and its Spanish refusals are rendered verbatim.
func (h *Handler) mergeClients(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	view := clientsViewOf(r.PostForm)

	sides, problem, err := h.resolveClientSides(r.Context(), view)
	if err != nil {
		log.Printf("panel: no se pudieron leer los clientes de la fusión: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	if problem != "" {
		h.renderClientsPage(w, r, view, problem)
		return
	}

	result, err := h.deps.Clients.Merge.Execute(r.Context(), caller, dto.ClientMergeCommand{
		SurvivorID: sides.Survivor.ID,
		AbsorbedID: sides.Absorbed.ID,
		Reason:     view.Reason,
	})
	if err != nil {
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			// A broken store is the panel's one 500, and never a redirect that would claim the merge
			// happened (S-C2's rule).
			log.Printf("panel: la fusión de clientes falló: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		// Nothing was written: the use case refuses the role and validates the command before the store
		// opens its transaction. The values the person typed come back with the sentence.
		h.renderClientsPage(w, r, view, semantic.Message())
		return
	}

	// A completed merge does not answer its own POST (see the file comment): the statement of what moved
	// is the flash of the load that follows.
	sentence := clientMergeResultSentence(result, sides.AbsorbedSide)
	if h.setFlashText(w, r, sentence) {
		seeOther(w, r, pathSettingsClients)
		return
	}
	// A store that cannot mint the token does not lose the statement (the rider the board, the editor,
	// the catalog and the areas already follow): it is rendered on the document this request answers, with
	// an empty form because there is nothing left to confirm.
	h.renderClientsPage(w, r, clientsView{}, sentence)
}

// mergeSides is the pair the form named, once both sides resolved, with the sides as they were read: the
// absorbed one is what tells the result which transfer flag to trust.
type mergeSides struct {
	Survivor     dto.ClientRecord
	Absorbed     dto.ClientRecord
	SurvivorSide clientSide
	AbsorbedSide clientSide
}

// clientSide is one side of the form as it will be read: the channel the operator chose and the identifier
// exactly as typed (trimmed once, in clientsViewOf).
type clientSide struct {
	Channel    dto.Channel
	Identifier string
}

// resolveClientSides resolves the two sides of the submitted form, the survivor first.
//
// It answers the sentence of the FIRST problem it finds, and a nil error means "this refusal is the form's".
// A missing or unknown channel and an empty identifier are the FORM's errors, so they are refused before
// any read; a pair of identifiers that names no row is the READ's, and that sentence names the side that
// did not answer.
func (h *Handler) resolveClientSides(ctx context.Context, view clientsView) (mergeSides, string, error) {
	survivorSide, problem, ok := parseClientSide(view.SurvivorChannel, view.SurvivorIdentifier, mergeSideSurvivor)
	if !ok {
		return mergeSides{}, problem, nil
	}
	absorbedSide, problem, ok := parseClientSide(view.AbsorbedChannel, view.AbsorbedIdentifier, mergeSideAbsorbed)
	if !ok {
		return mergeSides{}, problem, nil
	}

	survivor, problem, err := h.lookupClient(ctx, survivorSide, mergeSideSurvivor)
	if err != nil || problem != "" {
		return mergeSides{}, problem, err
	}
	absorbed, problem, err := h.lookupClient(ctx, absorbedSide, mergeSideAbsorbed)
	if err != nil || problem != "" {
		return mergeSides{}, problem, err
	}

	if survivor.ID == absorbed.ID {
		return mergeSides{}, msgClientsMergeSameRow, nil
	}

	return mergeSides{Survivor: survivor, Absorbed: absorbed, SurvivorSide: survivorSide, AbsorbedSide: absorbedSide}, "", nil
}

// parseClientSide reads one side of the submission. A channel that is not one of the two the product knows
// and a missing identifier are the two things a form can get wrong before anything is read, so both are
// refused here — a channel is a choice the document offers, never a free field.
func parseClientSide(rawChannel, rawIdentifier, side string) (clientSide, string, bool) {
	channel := dto.Channel(strings.TrimSpace(rawChannel))
	if !channel.Valid() {
		return clientSide{}, fmt.Sprintf("elegí el canal del %s: teléfono o email.", side), false
	}
	if strings.TrimSpace(rawIdentifier) == "" {
		return clientSide{}, fmt.Sprintf("escribí el teléfono o el email del %s.", side), false
	}
	return clientSide{Channel: channel, Identifier: strings.TrimSpace(rawIdentifier)}, "", true
}

// lookupClient resolves one side. A row that does not answer is a Spanish sentence about the field to fix,
// never an empty form: what does not resolve is a client the product does not have.
func (h *Handler) lookupClient(ctx context.Context, side clientSide, sideName string) (dto.ClientRecord, string, error) {
	record, found, err := h.deps.Clients.Lookup.ClientByIdentifier(ctx, side.Channel, side.Identifier)
	if err != nil {
		return dto.ClientRecord{}, "", err
	}
	if !found {
		return dto.ClientRecord{}, fmt.Sprintf("no encontramos ningún cliente con ese %s: revisá el dato del %s.",
			identifierKind(side.Channel), sideName), nil
	}
	return record, "", nil
}

// identifierKind is the Spanish name of the identifier a channel carries, for the sentences that name one.
func identifierKind(channel dto.Channel) string {
	if channel == dto.ChannelEmail {
		return "email"
	}
	return "teléfono"
}

// clientMergeName is how the screen names a resolved row. A row with no display name is still a client —
// the column has a default and older rows are not backfilled — and the panel says what it knows instead of
// showing a UUID nobody types.
func clientMergeName(record dto.ClientRecord) string {
	if name := strings.TrimSpace(record.DisplayName); name != "" {
		return name
	}
	return "cliente sin nombre"
}

// clientMergeResultSentence states what the merge moved and, when it can PROVE it, that an identifier stayed
// behind (the file comment explains why only one identifier can be proven and why a false flag alone is not
// enough for the warning).
func clientMergeResultSentence(result dto.ClientMergeResult, absorbedSide clientSide) string {
	sentence := fmt.Sprintf("listo: la fusión movió %s, %s y %s.",
		counted(result.Outcome.TicketsMoved, "ticket", "tickets"),
		counted(result.Outcome.BookingsMoved, "reserva", "reservas"),
		counted(result.Outcome.AlertsMoved, "alerta", "alertas"))

	// The identifier that resolved the absorbed row is the one this screen knows was on it, so the flag of
	// that same channel is the only one this sentence can contradict.
	stayed := (absorbedSide.Channel == dto.ChannelPhone && !result.Outcome.PhoneTransferred) ||
		(absorbedSide.Channel == dto.ChannelEmail && !result.Outcome.EmailTransferred)
	if !stayed {
		return sentence
	}

	return sentence + fmt.Sprintf(" el %s %s quedó en la ficha absorbida: la ficha que sobrevive ya tenía uno propio, así que ese dato ya no identifica a ningún cliente. avisale a la persona que escriba desde el que quedó.",
		identifierKind(absorbedSide.Channel), auth.MaskIdentifier(absorbedSide.Identifier))
}

// counted renders one count with its noun agreed, so the sentence never says "1 tickets".
func counted(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

// renderClientsPage writes the document: the flash of a previous load and the sentence of this one, both
// decided BEFORE the body — a Set-Cookie after WriteHeader is ignored, and the deletion of a flash must
// travel with the very body that shows it (B5).
func (h *Handler) renderClientsPage(w http.ResponseWriter, r *http.Request, view clientsView, alert string) {
	// The alert belongs to THIS request and the flash to the load before, so the two never share the
	// document (the board's and the areas' rule): a refused submission does not consume the flash.
	flash := ""
	if alert == "" {
		flash = h.takeFlashSentence(w, r)
	}

	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		log.Printf("panel: no se pudo emitir el token CSRF de los clientes: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, http.StatusOK, templateSettingsClients, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
		Flash:      flash,
		Alert:      alert,
		Clients:    &view,
	})
}

// clientsViewOf reads the form's state, so a refused submission comes back with what the person typed.
//
// The identifiers are TRIMMED here and nowhere else: the whitespace a form collects around a pasted value
// is the form's, and this read is a lookup — a row keeps its verbatim phone and its own casing, because
// nothing in this path writes an identifier.
func clientsViewOf(form url.Values) clientsView {
	return clientsView{
		SurvivorChannel:    strings.TrimSpace(form.Get(formClientSurvivorChannel)),
		SurvivorIdentifier: strings.TrimSpace(form.Get(formClientSurvivorIdentifier)),
		AbsorbedChannel:    strings.TrimSpace(form.Get(formClientAbsorbedChannel)),
		AbsorbedIdentifier: strings.TrimSpace(form.Get(formClientAbsorbedIdentifier)),
		Reason:             form.Get(formClientMergeReason),
	}
}
