package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file holds the business settings screens (odd/tasks/internal-panel.md, T6): the catalog (S1)
// and the areas (S2). The first is the list of catalog items searched with RF4's own full-text read
// and the form that creates and edits one item; the second is RF7's areas with the four operations
// that reshape them. Each screen keeps its own section below, and the two share the panels of this
// file (the ports, the wiring and the Spanish sentences of the panel itself).
//
// The boundaries that shape it, because each one is easy to move by accident:
//
//   - Nothing here decides a catalog rule. Which kinds exist, which fields are mandatory, whether a
//     product may carry a duration, how long a text may be and whether the caller may write at all
//     live in internal/application/usecase/catalog.go, re-asserted inside the use cases. This file
//     maps a query to a read, a form to dto.CatalogItemInput, and an answer to a status.
//
//   - The page is Owner and Admin only: RF16 puts the business settings behind that surface, and the
//     catalog's editor rule is <auth.Role>.CanManageWorkflows. A staff member reads the catalog
//     through Hermes, not from the panel, so a staff, client or unrecognized role answers exactly
//     like an account that may no longer act — the login — and no use case is called.
//
//   - The SAVE carries no role gate of its own: usecase.CreateCatalogItem and
//     usecase.UpdateCatalogItem re-assert the editor rule and refuse in their own sentence, which
//     the page renders verbatim. A second copy of the rule here would be a second owner of a
//     decision that already exists one layer in.
//
//   - The duration belongs to a service, and the form's copy says so, but the transport never
//     decides it: a product submitted with a duration_min reaches the use case, which answers its
//     own sentence ("un producto no puede tener duración: solo los servicios son reservables.").
//
//   - A rejected save never discards what the person typed: the page comes back (200) with the
//     submitted values and the sentence above them. Only a real write redirects (Post/Redirect/Get),
//     and a broken store is the panel's one 500, never disguised as a redirect.

// pathSettingsCatalog is the screen's single route: GET answers the list and the form, POST saves
// one item. The method is decided INSIDE the handler, exactly as the login's and the editor's are —
// a refusal has to be a Spanish document that names both methods, and the mux's own 405 is a bare
// English line.
const pathSettingsCatalog = "/settings/catalogo"

// The two facts the page carries between its own requests, and the two names it addresses them by:
// the search the person typed, and the item an edit link names. One name each, because the search
// and the item are the same two facts whether the browser is reading (`q`, `id` in the query) or
// submitting them back (the same two names as hidden fields).
const (
	fieldCatalogSearch = "q"
	fieldCatalogItem   = "id"
)

// The one hidden field that makes this route a dispatcher, and the only action it has (S1).
const (
	formCatalogAction     = "accion"
	actionSaveCatalogItem = "guardar"
)

// The item's form fields, named exactly as the DTO's own wire vocabulary (the arg* constants of
// internal/mcp/catalog.go): the form posts the carrier the use cases take, so a rename cannot make
// the panel speak a dialect of its own.
const (
	formCatalogKind        = "kind"
	formCatalogName        = "name"
	formCatalogDescription = "description"
	formCatalogUseCases    = "use_cases"
	formCatalogLimitations = "limitations"
	formCatalogPriceCents  = "price_cents"
	formCatalogSalesURL    = "sales_url"
	formCatalogDurationMin = "duration_min"
)

// The copy of the TWO families of answer this transport owns: the form it could not read, and the
// item an edit link names that the read did not answer.
//
// Every catalog rule — a blank name, an unknown kind, a negative price, a duration on a product, a
// text over its bound, the editor rule itself — is the use case's sentence, and restating one here
// would be the second owner the panel forbids. What lives below is only what the FORM can get wrong
// before a catalog item exists at all: an integer field whose text is not an integer.
const (
	msgCatalogPriceInvalid    = "el precio tiene que ser un número entero de centavos, sin decimales ni separadores."
	msgCatalogDurationInvalid = "la duración tiene que ser un número entero de minutos, sin decimales."

	// The not-listed item is not a rejection of the person's work: it is the honest answer of a read
	// that returns one page. The form comes back EMPTY and WITHOUT the id, so saving it creates an
	// item instead of overwriting one whose stored values nobody saw.
	msgCatalogItemNotListed = "no encontramos ese ítem en esta página del catálogo: puede que ya no esté activo o que no entre en los resultados de esta búsqueda. probá buscarlo por su nombre, o creá uno nuevo con el formulario de abajo."
)

// The ports the catalog screen consumes: the narrow view of each use case, declared here so the
// panel's tests exercise the transport and never a use case's own suite (the precedent is
// LoginAuthenticator in handler.go).
type (
	// CatalogSearcher is RF4's catalog read: the free text of the person's own words, or the browse
	// path when it is empty. *usecase.SearchCatalog satisfies it.
	CatalogSearcher interface {
		Execute(ctx context.Context, caller auth.Caller, query dto.SearchCatalogQuery) (dto.CatalogSearchResult, error)
	}

	// CatalogCreator is RF4's creation: the validation, the internal UUID and the read-back are its
	// decisions, and its editor refusal is a *domain.SemanticError like any other business answer —
	// which is why the page carries no second role gate. *usecase.CreateCatalogItem satisfies it.
	CatalogCreator interface {
		Execute(ctx context.Context, caller auth.Caller, item dto.CatalogItemInput) (dto.CatalogItemRecord, error)
	}

	// CatalogUpdater is RF4's edition: a full replacement of the fields of one id, refused with its
	// own sentence when no row carries it. *usecase.UpdateCatalogItem satisfies it.
	CatalogUpdater interface {
		Execute(ctx context.Context, caller auth.Caller, id string, item dto.CatalogItemInput) (dto.CatalogItemRecord, error)
	}

	// AreaLister is RF7's read of the areas: each one with its staff membership, ordered by name.
	// *usecase.AreaAdmin satisfies it.
	AreaLister interface {
		List(ctx context.Context, caller auth.Caller) (dto.AreaListResult, error)
	}

	// AreaCreator is RF7's "el Owner crea áreas". Its idempotence by name and its validation are the
	// use case's, and so is its refusal — "solo el Owner puede administrar las áreas del negocio."
	// — which is why this page carries no second owner gate. *usecase.AreaAdmin satisfies it.
	AreaCreator interface {
		Create(ctx context.Context, caller auth.Caller, name string) (dto.AreaRecord, error)
	}

	// AreaRenamer is RF7's rename: the old name resolves the row and the new one is validated
	// before anything is written. *usecase.AreaAdmin satisfies it.
	AreaRenamer interface {
		Rename(ctx context.Context, caller auth.Caller, name, newName string) (dto.AreaRecord, error)
	}

	// AreaDeleter is RF7's delete WITH its double gate (RF6): confirm=false writes nothing and
	// answers the consequence of the deletion in the use case's own sentence, confirm=true executes.
	// *usecase.AreaAdmin satisfies it.
	AreaDeleter interface {
		Delete(ctx context.Context, caller auth.Caller, name string, confirm bool) (dto.AreaDeletion, error)
	}

	// InternalAccountsReader is RF16's team read: the internal accounts with their role, their active
	// flag, their bookable flag and their buffer. *usecase.AccountsAdmin satisfies it, and its role
	// rule (Owner and Admin) is re-asserted inside the use case — which is why this page carries no
	// second permission rule of its own for the read.
	InternalAccountsReader interface {
		List(ctx context.Context, caller auth.Caller) (dto.InternalAccountListResult, error)
	}
)

// SettingsDependencies is the wiring of the business settings screens (T6). One value for the whole
// surface, validated at composition, so the pieces that must arrive together are validated
// together; each slice of T6 adds its own ports to this same struct (S1 the catalog, S2 the areas,
// and the screens that follow add theirs here instead of another field of Dependencies).
type SettingsDependencies struct {
	// CatalogSearch is the catalog's read: the list this screen shows and the item an edit link
	// names, because one record carries every field the form needs.
	CatalogSearch CatalogSearcher

	// CatalogCreate and CatalogUpdate are the catalog's two writes, told apart by whether the
	// submission carried an id.
	CatalogCreate CatalogCreator
	CatalogUpdate CatalogUpdater

	// AreaList, AreaCreate, AreaRename and AreaDelete are RF7's area administration (S2). All four
	// are answered by the SAME usecase.AreaAdmin the MCP tools already use: a second instance would
	// be a second wiring of one set of ports and of one permission rule.
	AreaList   AreaLister
	AreaCreate AreaCreator
	AreaRename AreaRenamer
	AreaDelete AreaDeleter

	// InternalAccounts is RF16's team read (S3a): the internal accounts the staff screen lists. It is
	// a read and only a read — creating an account with a password and editing its role are the
	// writes of the next slice, and they arrive as their own ports.
	InternalAccounts InternalAccountsReader
}

// validate refuses partial settings wiring, one missing port per message: a screen missing one
// could only fail on the request that needed it.
func (d *SettingsDependencies) validate() error {
	switch {
	case d.CatalogSearch == nil:
		return errors.New("panel web: se requiere la búsqueda del catálogo")
	case d.CatalogCreate == nil:
		return errors.New("panel web: se requiere la creación de ítems del catálogo")
	case d.CatalogUpdate == nil:
		return errors.New("panel web: se requiere la edición de ítems del catálogo")
	case d.AreaList == nil:
		return errors.New("panel web: se requiere el listado de las áreas")
	case d.AreaCreate == nil:
		return errors.New("panel web: se requiere la creación de áreas")
	case d.AreaRename == nil:
		return errors.New("panel web: se requiere el renombrado de áreas")
	case d.AreaDelete == nil:
		return errors.New("panel web: se requiere la eliminación de áreas")
	case d.InternalAccounts == nil:
		return errors.New("panel web: se requiere el listado de las cuentas internas")
	}
	return nil
}

// catalogView is everything the catalog document renders. It is built by the handler and read by
// the template, and it carries no container and no use case: nothing in it can reach past the
// transport's own decisions.
type catalogView struct {
	// Query is the search the list was read with, echoed into the box so the person sees what they
	// asked for (and the empty string when the page is the browse path).
	Query string

	// Rows are the items the read answered, in the read's own order.
	Rows []catalogRow

	// Form is the editor's state: empty for a new item, carrying the id and the stored values when
	// an edit link named one, or exactly what the person submitted when a save was refused.
	Form catalogForm

	// NewURL reopens this page without an id: the "ítem nuevo" affordance, which needs no script.
	NewURL string

	// Notice is the sentence of a read the use case refused — the item is not in this page, the
	// search was refused — rendered above the list. Empty when there is nothing to say.
	Notice string
}

// catalogRow is one item of the list: the facts the person needs to recognise it, and the link that
// opens it in the form.
type catalogRow struct {
	ID          string
	Kind        string
	Name        string
	Description string
	UseCases    string
	Limitations string

	// Price is how the page reads a stored price: the amount with the DTO's own unit, or the
	// literal for an item whose price is not published.
	Price string

	// Duration is the item's duration when it is a bookable service that states one, and empty
	// otherwise: a product has no duration to show.
	Duration string

	SalesURL string

	// EditURL reopens this page with the item in the form. It carries the id and the search, so the
	// person returns to the same view.
	EditURL string
}

// catalogForm is the editor's state: one field per catalog field, all of them the page's TEXT, so a
// typo is echoed back exactly as it was typed instead of being dropped by a parse.
type catalogForm struct {
	// ID is the item being edited, or empty for a new one. That single fact is what decides create
	// from update when the form is submitted.
	ID string

	// Query travels with the form so a save can come back to the same search.
	Query string

	Kind        string
	Name        string
	Description string
	UseCases    string
	Limitations string
	SalesURL    string

	// PriceCents and DurationMin are the digits of the optional numbers, or empty for "not stated".
	// They are NOT the DTO's pointers: the input has to round-trip the text the person typed.
	PriceCents  string
	DurationMin string
}

// handleSettingsCatalog answers the screen's ONE route, and the METHOD decides which half runs: POST
// is the save, GET is the document.
//
// The method is checked inside the handler and never as two mux patterns, and the refusal names
// both: a PUT or a DELETE is answered with `Allow: POST, GET`, not with the half of the route a
// pattern happened to match.
func (h *Handler) handleSettingsCatalog(w http.ResponseWriter, r *http.Request, session sessionState) {
	if r.Method == http.MethodPost {
		h.handleSaveCatalogItem(w, r, session)
		return
	}
	if r.Method != http.MethodGet {
		h.methodNotAllowed(w, http.MethodPost, http.MethodGet)
		return
	}

	// The document's order is the panel's:
	//
	//  1. the session: without one, the login;
	//  2. the caller, whose ROLE is read from the rows on every request, and the Owner/Admin gate. A
	//     staff member, a client or an account that may no longer act answers the login, because
	//     there is nothing to tell apart for the person;
	//  3. the read, which is showCatalog.
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller del catálogo: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	// CanManageWorkflows is owner and admin, and it answers false for an unrecognized role: the gate
	// fails closed. The WRITE rule is the use case's, and this gate never replaces it — it only
	// decides who may see the screen.
	if !ok || !caller.Role.CanManageWorkflows() {
		redirectToLogin(w, r)
		return
	}

	h.showCatalog(w, r, caller)
}

// showCatalog answers the catalog document for a GET: the list read with the request's search and,
// when the request names an item, the same page with that item's form pre-filled.
func (h *Handler) showCatalog(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	query := r.URL.Query()
	search := strings.TrimSpace(query.Get(fieldCatalogSearch))
	editID := strings.TrimSpace(query.Get(fieldCatalogItem))

	items, notice, ok := h.readCatalog(w, r, caller, search)
	if !ok {
		return
	}

	form := catalogForm{Query: search}
	if editID != "" {
		// The edit page is pre-filled from the LIST read, and no second read is invented: a
		// dto.CatalogItemRecord carries every field the form needs (kind, name, description, use
		// cases, limitations, price, sales URL and duration) because it is the same shape creation
		// and update answer with. The price of that choice is one line of copy, not a hidden rule: an
		// item outside this page of results is not offered for editing, and the notice below says so
		// instead of showing an empty form that would overwrite the row on save.
		if record, found := catalogItemByID(items, editID); found {
			form = catalogFormOf(record, search)
		} else if notice == "" {
			notice = msgCatalogItemNotListed
		}
	}

	h.renderCatalogPage(w, r, &catalogView{
		Query:  search,
		Rows:   catalogRowsOf(items, search),
		Form:   form,
		NewURL: catalogLocation(search),
		Notice: notice,
	}, "")
}

// readCatalog is the page's ONE read: RF4's search, which is also the browse path when the text is
// empty. It returns the items, the sentence of a refusal and whether the request can still render.
//
// A *domain.SemanticError is the business answer and becomes the page's notice with the sentence the
// use case wrote (the sentence has one owner). Anything else is the store failing: the panel's
// generic 500, never an empty list dressed as "0 ítems".
func (h *Handler) readCatalog(w http.ResponseWriter, r *http.Request, caller auth.Caller, text string) ([]dto.CatalogItemRecord, string, bool) {
	result, err := h.deps.Settings.CatalogSearch.Execute(r.Context(), caller, dto.SearchCatalogQuery{
		Text: text,
		// The largest page the product serves (MaxCatalogSearchLimit). The screen LISTS the catalog,
		// so the agent's ten-result page would hide most of it; the limit is still the use case's to
		// normalize and cap, and the transport only states which page it asks for. A pager is not
		// part of this slice: when the catalog outgrows one page, the search is the way to reach the
		// rest.
		Limit: usecase.MaxCatalogSearchLimit,
	})
	if err != nil {
		var semantic *domain.SemanticError
		if errors.As(err, &semantic) {
			return nil, semantic.Message(), true
		}
		log.Printf("panel: no se pudo leer el catálogo: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return nil, "", false
	}
	return result.Items, "", true
}

// renderCatalogPage writes the document: the notices of the load, and the list with its form.
//
// Both sentences are decided BEFORE the body: a Set-Cookie after WriteHeader is ignored, and the
// deletion of a flash must travel with the very body that shows it (B5).
func (h *Handler) renderCatalogPage(w http.ResponseWriter, r *http.Request, view *catalogView, alert string) {
	flash := h.catalogFlash(w, r, view, alert)

	// The token is minted after the reads and before the body: the page's form repeats it, and a
	// Set-Cookie written after WriteHeader is ignored.
	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		log.Printf("panel: no se pudo emitir el token CSRF del catálogo: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, http.StatusOK, templateSettingsCatalog, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
		Flash:      flash,
		Alert:      alert,
		Catalog:    view,
	})
}

// catalogFlash answers the sentence a PREVIOUS load parked, and only when the page has nothing of
// its own to say: an alert belongs to this request and a notice to a read this request ran, while
// the flash belongs to the load before, so the two never share the document. A refused read does
// not consume it either — the sentence nobody saw is not eaten by a load that could not show the
// list it belongs to (the board's rider R3-001 rule).
func (h *Handler) catalogFlash(w http.ResponseWriter, r *http.Request, view *catalogView, alert string) string {
	if alert != "" || view.Notice != "" {
		return ""
	}
	return h.takeFlashSentence(w, r)
}

// handleSaveCatalogItem answers POST /settings/catalogo. It is a DISPATCHER: the form's hidden
// `accion` field says which button sent it, and `guardar` is the only one this slice has.
//
// The prologue is the board's POST prologue, reused rather than copied (beginBoardAction): the
// session first, because "sin sesión → 303 /login" holds for every POST of the panel; the
// double-submit token second, BEFORE any use case, so a request without it cannot read, write or
// disclose anything (403 sin efectos); the caller last, whose role the rows answer. Every action goes
// through it, and the form's echo of the submitted values is only safe because of it.
//
// A submission that names no action — or one this route does not have — is a malformed submission,
// not a method problem: the verb is the one the route accepts, so it answers this same document with
// the panel's sentence and executes nothing. The 405 stays for a verb the route does not accept
// (advisory R2-001 of review-7b3bf86d7f351168).
func (h *Handler) handleSaveCatalogItem(w http.ResponseWriter, r *http.Request, session sessionState) {
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}

	if action := strings.TrimSpace(r.PostForm.Get(formCatalogAction)); action != actionSaveCatalogItem {
		// The document comes back with the sentence over the values this request submitted, exactly
		// as a refused save does. The list is read again because the page's body IS that list: an
		// empty one under this sentence would answer «el catálogo está vacío», which is a different
		// — and false — answer to a malformed request.
		h.showCatalogSubmission(w, r, caller, msgUnknownAction)
		return
	}

	h.saveCatalogItem(w, r, caller)
}

// saveCatalogItem maps the form to the carrier and lets the use case decide: the transport reads,
// the use case writes or refuses, the answer becomes a status.
//
// The id is the only thing that tells the two writes apart (empty means create), and it is the same
// hidden field an edit link filled in. The write authority is the use case's ON PURPOSE: it
// re-asserts the Owner/Admin rule and validates every field, and its refusal — including
// "tu rol no permite administrar el catálogo del negocio." — is the sentence the page shows.
func (h *Handler) saveCatalogItem(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	input, refusal := catalogItemInputFromForm(r.PostForm)
	if refusal != "" {
		// The form could not be READ, so nothing reached the use case and nothing was written. The
		// sentence is this transport's own (no catalog rule was consulted) and it is shown over the
		// values the person submitted.
		h.showCatalogSubmission(w, r, caller, refusal)
		return
	}

	id := strings.TrimSpace(r.PostForm.Get(fieldCatalogItem))
	var err error
	if id == "" {
		_, err = h.deps.Settings.CatalogCreate.Execute(r.Context(), caller, input)
	} else {
		_, err = h.deps.Settings.CatalogUpdate.Execute(r.Context(), caller, id, input)
	}
	if err != nil {
		var semantic *domain.SemanticError
		if errors.As(err, &semantic) {
			// Nothing was written: the use case validates before it persists, and its refusals (the
			// editor rule, an unknown kind, a duration on a product, an id no row carries) all come
			// before the store is touched. The values come back with the sentence.
			h.showCatalogSubmission(w, r, caller, semantic.Message())
			return
		}
		log.Printf("panel: no se pudo guardar el ítem del catálogo: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	// A real write: Post/Redirect/Get, so a reload never repeats it, and the confirmation travels as
	// an opaque token the next load shows once.
	h.catalogSaved(w, r, caller)
}

// showCatalogSubmission renders the document around the values THIS request submitted. It is the
// page a rejection returns to: the rows are the submission, read leniently, so a typo, a blank name
// or an unknown kind survives exactly as it was typed.
//
// The list is read again so the person keeps their bearings — the same read the GET runs, with the
// search the submission carried. A refused read only adds its notice: the form the person is looking
// at did not come from the store, so there is nothing to replace.
func (h *Handler) showCatalogSubmission(w http.ResponseWriter, r *http.Request, caller auth.Caller, sentence string) {
	form := catalogFormFromForm(r.PostForm)

	items, notice, ok := h.readCatalog(w, r, caller, form.Query)
	if !ok {
		return
	}

	h.renderCatalogPage(w, r, &catalogView{
		Query:  form.Query,
		Rows:   catalogRowsOf(items, form.Query),
		Form:   form,
		NewURL: catalogLocation(form.Query),
		Notice: notice,
	}, sentence)
}

// catalogSaved parks the confirmation and redirects to the list (Post/Redirect/Get).
//
// A store that cannot mint the token does NOT lose the confirmation (the rider the board and the
// editor already follow): it is rendered on the document this request answers instead, read exactly
// the way the GET reads it, with the same sentence in the page's alert slot.
func (h *Handler) catalogSaved(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	location := catalogLocation(strings.TrimSpace(r.PostForm.Get(fieldCatalogSearch)))
	if h.setFlashText(w, r, msgOperationDone) {
		seeOther(w, r, location)
		return
	}
	h.showCatalogSubmission(w, r, caller, msgOperationDone)
}

// catalogItemInputFromForm maps the editor's form onto the carrier the two writes take.
//
// It decides TWO things, and both are about the FORM rather than about a catalog item: an empty
// numeric field is the DTO's nil ("not stated"), and a text that is not an integer never reaches the
// use case (the carrier has no way to express a typo). Everything else crosses exactly as the
// person wrote it — including a negative price, a zero duration and a duration on a product, whose
// sentences already have an owner. No trimming and no normalization happens here either: the use
// case trims the text fields it validates, so the panel never disagrees with Hermes about what was
// stored.
func catalogItemInputFromForm(form url.Values) (dto.CatalogItemInput, string) {
	input := dto.CatalogItemInput{
		Kind:        dto.CatalogKind(form.Get(formCatalogKind)),
		Name:        form.Get(formCatalogName),
		Description: form.Get(formCatalogDescription),
		UseCases:    form.Get(formCatalogUseCases),
		Limitations: form.Get(formCatalogLimitations),
		SalesURL:    form.Get(formCatalogSalesURL),
	}

	price, refusal := catalogIntegerField(form.Get(formCatalogPriceCents), msgCatalogPriceInvalid)
	if refusal != "" {
		return input, refusal
	}
	input.PriceCents = price

	duration, refusal := catalogIntegerField(form.Get(formCatalogDurationMin), msgCatalogDurationInvalid)
	if refusal != "" {
		return input, refusal
	}
	if duration != nil {
		minutes := int(*duration)
		input.DurationMin = &minutes
	}

	return input, ""
}

// catalogIntegerField reads one optional integer cell. Empty is the DTO's nil; anything that is not
// an integer is a typo, and the sentence that says so is the transport's (the number never becomes a
// catalog item, so no use case rule was skipped). The value crosses SIGNED on purpose: "el precio no
// puede ser negativo" and the duration's range are the use case's rules, and refusing them here
// would move a business decision into the transport.
func catalogIntegerField(raw, refusal string) (*int64, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil, ""
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return nil, refusal
	}
	return &parsed, ""
}

// catalogFormFromForm rebuilds the editor from what the person submitted. It applies no rule and
// drops nothing: this is the page's echo, not the carrier.
func catalogFormFromForm(form url.Values) catalogForm {
	return catalogForm{
		ID:          strings.TrimSpace(form.Get(fieldCatalogItem)),
		Query:       strings.TrimSpace(form.Get(fieldCatalogSearch)),
		Kind:        form.Get(formCatalogKind),
		Name:        form.Get(formCatalogName),
		Description: form.Get(formCatalogDescription),
		UseCases:    form.Get(formCatalogUseCases),
		Limitations: form.Get(formCatalogLimitations),
		PriceCents:  form.Get(formCatalogPriceCents),
		SalesURL:    form.Get(formCatalogSalesURL),
		DurationMin: form.Get(formCatalogDurationMin),
	}
}

// catalogFormOf maps one stored item onto the editor. It decides nothing: every value is the row's.
func catalogFormOf(record dto.CatalogItemRecord, search string) catalogForm {
	return catalogForm{
		ID:          record.ID,
		Query:       search,
		Kind:        string(record.Kind),
		Name:        record.Name,
		Description: record.Description,
		UseCases:    record.UseCases,
		Limitations: record.Limitations,
		PriceCents:  catalogCentsValue(record.PriceCents),
		SalesURL:    record.SalesURL,
		DurationMin: catalogMinutesValue(record.DurationMin),
	}
}

// catalogItemByID finds the item an edit link named among the items the read answered.
func catalogItemByID(items []dto.CatalogItemRecord, id string) (dto.CatalogItemRecord, bool) {
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
	}
	return dto.CatalogItemRecord{}, false
}

// catalogRowsOf maps the read's items onto the list. The edit link carries the id AND the search, so
// the person returns to the view they were reading.
func catalogRowsOf(items []dto.CatalogItemRecord, search string) []catalogRow {
	rows := make([]catalogRow, 0, len(items))
	for _, item := range items {
		rows = append(rows, catalogRow{
			ID:          item.ID,
			Kind:        string(item.Kind),
			Name:        item.Name,
			Description: item.Description,
			UseCases:    item.UseCases,
			Limitations: item.Limitations,
			Price:       catalogPriceLabel(item.PriceCents),
			Duration:    catalogDurationLabel(item.Kind, item.DurationMin),
			SalesURL:    item.SalesURL,
			EditURL:     catalogItemLocation(search, item.ID),
		})
	}
	return rows
}

// catalogPriceLabel is how the list reads a stored price: the amount with the DTO's own unit, or the
// literal for an item whose price is not published.
//
// The unit is the point. The business is single-currency by product decision (there is no currency
// column in the schema), so the panel has no symbol it could honestly print, and a made-up one would
// be a business fact this transport invented. The amount is shown in the same unit the form takes,
// which is also the unit Hermes receives.
func catalogPriceLabel(cents *int64) string {
	if cents == nil {
		return "a consultar"
	}
	return strconv.FormatInt(*cents, 10) + " centavos"
}

// catalogDurationLabel is how the list reads a duration: only a bookable service that states one has
// a duration to show, and everything else reads "no se reserva" — a product is never booked, so it
// never carries minutes.
func catalogDurationLabel(kind dto.CatalogKind, minutes *int) string {
	if !kind.Bookable() || minutes == nil {
		return "no se reserva"
	}
	return strconv.Itoa(*minutes) + " min"
}

// catalogCentsValue is the form's echo of the optional price: the digits, or empty for "not stated".
func catalogCentsValue(cents *int64) string {
	if cents == nil {
		return ""
	}
	return strconv.FormatInt(*cents, 10)
}

// catalogMinutesValue is the form's echo of the optional duration.
func catalogMinutesValue(minutes *int) string {
	if minutes == nil {
		return ""
	}
	return strconv.Itoa(*minutes)
}

// catalogLocation is the list document with its search: the redirect's target after a save and the
// "ítem nuevo" affordance. The text is user data, so it travels escaped.
func catalogLocation(search string) string {
	if search == "" {
		return pathSettingsCatalog
	}
	query := url.Values{}
	query.Set(fieldCatalogSearch, search)
	return pathSettingsCatalog + "?" + query.Encode()
}

// catalogItemLocation is the edit document of one item: the id it names, plus the search the person
// was reading, so the form and the redirect come back to the same list.
func catalogItemLocation(search, id string) string {
	query := url.Values{}
	if search != "" {
		query.Set(fieldCatalogSearch, search)
	}
	query.Set(fieldCatalogItem, id)
	return pathSettingsCatalog + "?" + query.Encode()
}

// --- T6 S2: the areas screen (GET and POST /settings/areas) ----------------

// The areas screen is the second slice of the business settings, and it follows the catalog's shape:
// ONE route, the method decided inside the handler, and a POST dispatcher on the form's hidden
// `accion` field.
//
// Two decisions shape it, and each one is easy to move by accident:
//
//   - Nothing here decides who may reshape the business. RF7 gives the areas to the Owner, and the
//     sentence that says so — "solo el Owner puede administrar las áreas del negocio." — is
//     usecase.AreaAdmin's own, re-asserted inside each of its methods. This file only decides how the
//     page is DRAWN: the Owner gets the forms, and an admin — who is admitted to read the screen —
//     gets the same list without a single control the use case would refuse.
//
//   - Deleting an area is destructive, so it travels the double gate the use case already owns (RF6).
//     The first POST asks the use case WITHOUT its confirmation: it writes nothing and answers what
//     the deletion would affect, and this page renders that sentence with the second POST's button. The
//     second POST executes. A confirmation is never a redirect, and a delete is never silent.
//
// What this screen does NOT do is hand out or take away staff (RF7's "les asigna staff"). That needs
// the internal-account read that names the people, which S5 builds; accepting a hand-typed account id
// here would be a second, weaker authority over the membership.

// pathSettingsAreas is the screen's single route: GET answers the list and the Owner's forms, POST is
// the dispatcher of its four actions. The method is decided inside the handler, exactly as the
// catalog's and the editor's are, because a refusal must be a Spanish document with its `Allow`.
const pathSettingsAreas = "/settings/areas"

// The hidden field that makes the route a dispatcher — the panel's one name for it, shared with the
// catalog screen and the workflow editor — and the four actions of this screen.
const (
	formAreaAction = "accion"

	// actionCreateArea and actionRenameArea are the two edits that execute on the POST that names
	// them: neither is destructive.
	actionCreateArea = "crear"
	actionRenameArea = "renombrar"

	// actionDeleteArea is the FIRST gate: it names the deletion and executes nothing, so the page can
	// state the consequence and offer the second POST. actionConfirmDeleteArea is that second POST, and
	// it is its own action on purpose — the confirmation is a document the person saw, never the same
	// submission sent twice.
	actionDeleteArea        = "eliminar"
	actionConfirmDeleteArea = "eliminar-confirmado"
)

// The two fields the area actions post: the area an action names (the old name of a rename, the name
// of a create or of a delete) and, for a rename only, the new name.
//
// They are the panel's own names rather than a DTO's wire vocabulary because no DTO carries an area
// form: dto.AreaStaffInput is the only area input and it belongs to the assignment S5 brings.
const (
	formAreaName    = "nombre"
	formAreaNewName = "nuevo_nombre"
)

// areasView is everything the areas document renders. It is built by the handler and read by the
// template, and it carries no container and no use case.
type areasView struct {
	// Rows are the areas the read answered, in the read's own order (by name).
	Rows []areaRow

	// CanEdit reports that the page renders the Owner's forms. It authorizes NOTHING: it is how the
	// document is drawn, and every write is refused by the use case in its own sentence.
	CanEdit bool

	// Notice is the sentence of a read the use case refused, rendered above the list. Empty when there
	// is nothing to say.
	Notice string

	// Create is the "área nueva" form's state: the name the person typed, echoed when a create was
	// refused, and empty on the first paint.
	Create string

	// RenameTarget is the area a refused rename named, so the page can echo the typed new name in THAT
	// row, and RenameValue is the new name exactly as it was typed. Both are empty unless a rename was
	// refused.
	RenameTarget string
	RenameValue  string

	// Confirm is the delete's first gate: set only when the use case answered `confirmation_required`,
	// so the document names the area and offers the second POST. Nil for every other state.
	Confirm *areaConfirm
}

// areaRow is one area of the list: the facts a person needs to recognise it.
type areaRow struct {
	// Name is the stored name, and the name every action posts back.
	Name string

	// Members is the membership as the list reads it: the display names of the internal accounts, or
	// empty when nobody belongs to the area yet.
	Members string
}

// areaConfirm is the delete's confirmation state: the area the first POST named, not deleted.
type areaConfirm struct {
	Name string
}

// handleSettingsAreas answers the screen's ONE route, and the METHOD decides which half runs: POST is
// the dispatcher, GET is the document.
//
// The method is checked inside the handler and never as two mux patterns, and the refusal names both
// methods: a PUT or a DELETE is answered with `Allow: POST, GET`, not with the half of the route a
// pattern happened to match.
func (h *Handler) handleSettingsAreas(w http.ResponseWriter, r *http.Request, session sessionState) {
	if r.Method == http.MethodPost {
		h.handleAreaAction(w, r, session)
		return
	}
	if r.Method != http.MethodGet {
		h.methodNotAllowed(w, http.MethodPost, http.MethodGet)
		return
	}

	// The document's order is the panel's:
	//
	//  1. the session: without one, the login;
	//  2. the caller, whose ROLE is read from the rows on every request, and the Owner/Admin gate. A
	//     staff member, a client, an unrecognized role or an account that may no longer act answers the
	//     login, because there is nothing to tell apart for the person — and no use case is called,
	//     because a refused page has nothing to read;
	//  3. the read, which is showAreas.
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller de las áreas: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	// CanManageWorkflows is owner and admin, and it answers false for an unrecognized role: the gate
	// fails closed. What the AUTHORIZATION of a write is, and who may reshape the business, is the use
	// case's — this gate only decides who may see the screen.
	if !ok || !caller.Role.CanManageWorkflows() {
		redirectToLogin(w, r)
		return
	}

	h.showAreas(w, r, caller, areasView{}, "")
}

// showAreas reads the list and renders the document. Every path that answers the page comes through
// here — the GET, a refused action and a confirmation that could not be parked — so the list a person
// sees is always the store's, never an echo of the submission.
//
// alert is the sentence THIS request produced: the use case's rejection, the confirmation of a delete
// it could not park, or the refusal of a submission that named no action. It is never set by the GET,
// whose sentence comes from the cookie.
func (h *Handler) showAreas(w http.ResponseWriter, r *http.Request, caller auth.Caller, view areasView, alert string) {
	// The role decides how the page is DRAWN, never what is allowed: the Owner gets the forms and the
	// admin gets the same list without them, the shape the workflow editor uses for CannotEdit.
	view.CanEdit = caller.Role == auth.RoleOwner

	result, err := h.deps.Settings.AreaList.List(r.Context(), caller)
	if err != nil {
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			// A broken store is the panel's one 500: an empty list dressed as "no hay áreas" would be a
			// different and false answer (S-C2's rule).
			log.Printf("panel: no se pudieron leer las áreas: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		view.Notice = semantic.Message()
	} else {
		view.Rows = areaRowsOf(result.Areas)
	}

	h.renderAreasPage(w, r, &view, alert)
}

// renderAreasPage writes the document: the flash of a previous load and the sentence of this one, both
// decided BEFORE the body — a Set-Cookie after WriteHeader is ignored, and the deletion of a flash must
// travel with the very body that shows it (B5).
func (h *Handler) renderAreasPage(w http.ResponseWriter, r *http.Request, view *areasView, alert string) {
	flash := h.areasFlash(w, r, view, alert)

	// The token is minted after the reads and before the body: every form of this document repeats it,
	// and a Set-Cookie written after WriteHeader is ignored.
	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		log.Printf("panel: no se pudo emitir el token CSRF de las áreas: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, http.StatusOK, templateSettingsAreas, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
		Flash:      flash,
		Alert:      alert,
		Areas:      view,
	})
}

// areasFlash answers the sentence a PREVIOUS load parked, and only when the page has nothing of its own
// to say: an alert belongs to this request and a notice to a read this request ran, while the flash
// belongs to the load before, so the two never share the document. A refused read does not consume it
// either (the board's rider R3-001 rule).
func (h *Handler) areasFlash(w http.ResponseWriter, r *http.Request, view *areasView, alert string) string {
	if alert != "" || view.Notice != "" {
		return ""
	}
	return h.takeFlashSentence(w, r)
}

// handleAreaAction answers POST /settings/areas. It is a DISPATCHER: the form's hidden `accion` field
// says which of the page's buttons sent it.
//
// The prologue is the board's POST prologue, reused rather than copied (beginBoardAction): the session
// first, because "sin sesión → 303 /login" holds for every POST of the panel; the double-submit token
// second, BEFORE any use case, so a request without it cannot read, write or disclose anything; the
// caller last, whose role the rows answer.
//
// There is NO Owner gate here on purpose: the write authority and its sentence are the use case's, so an
// admin who submits a mutation reads exactly the refusal the use case writes instead of a copy of it in
// this file.
//
// A submission that names no action — or one this route does not have — is a malformed submission and not
// a method problem: the answer is this document (200) with the panel's sentence and nothing executed,
// which is the catalog's and the editor's rule (advisory R2-001 of review-7b3bf86d7f351168).
func (h *Handler) handleAreaAction(w http.ResponseWriter, r *http.Request, session sessionState) {
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}

	switch strings.TrimSpace(r.PostForm.Get(formAreaAction)) {
	case actionCreateArea:
		h.createArea(w, r, caller)
	case actionRenameArea:
		h.renameArea(w, r, caller)
	case actionDeleteArea:
		h.askDeleteArea(w, r, caller)
	case actionConfirmDeleteArea:
		h.deleteArea(w, r, caller)
	default:
		// The document is read and rendered like any other: the page's body IS the list, and an empty one
		// under this sentence would claim the business has no areas.
		h.showAreas(w, r, caller, areasView{}, msgUnknownAction)
	}
}

// createArea is RF7's "el Owner crea áreas". The name crosses exactly as the person wrote it: the use
// case trims and validates it, and its idempotence by name is its own rule (a repeated create answers
// the existing area).
func (h *Handler) createArea(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	name := r.PostForm.Get(formAreaName)
	if _, err := h.deps.Settings.AreaCreate.Create(r.Context(), caller, name); err != nil {
		h.areaActionError(w, r, caller, areasView{Create: name}, err)
		return
	}
	h.areasSaved(w, r, caller)
}

// renameArea is RF7's rename: the row's form posts the old name it is renaming and the new one the
// person typed, and both reach the use case — it resolves the row by the old name and validates the new
// one before anything is written.
func (h *Handler) renameArea(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	name := r.PostForm.Get(formAreaName)
	newName := r.PostForm.Get(formAreaNewName)

	if _, err := h.deps.Settings.AreaRename.Rename(r.Context(), caller, name, newName); err != nil {
		// The row is matched by the name the form carried, TRIMMED: it is the stored name the row renders,
		// and the echo belongs in that row. The typed new name is echoed verbatim.
		h.areaActionError(w, r, caller, areasView{
			RenameTarget: strings.TrimSpace(name),
			RenameValue:  newName,
		}, err)
		return
	}
	h.areasSaved(w, r, caller)
}

// askDeleteArea is B6's first gate on this screen: the POST that NAMES a deletion.
//
// It asks the use case WITHOUT its confirmation, and that is the whole point: the use case writes nothing
// and answers what the deletion would affect, in its own sentence. The page renders it with the second
// POST's button. A refusal of any other kind — the area does not exist, the caller is not the Owner — is
// a refusal with nothing to confirm, so the page shows the sentence alone.
func (h *Handler) askDeleteArea(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	name := r.PostForm.Get(formAreaName)

	deletion, err := h.deps.Settings.AreaDelete.Delete(r.Context(), caller, name, false)
	if err == nil {
		// The port answered a deletion nobody confirmed: it executed, and the honest answer is the one a
		// confirmed delete gets — the flash — never a second gate over a row that is gone.
		h.areasDeleted(w, r, caller, deletion)
		return
	}

	var semantic *domain.SemanticError
	if !errors.As(err, &semantic) {
		log.Printf("panel: no se pudo medir la eliminación del área: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	view := areasView{}
	if semantic.Code() == usecase.CodeConfirmationRequired {
		view.Confirm = &areaConfirm{Name: strings.TrimSpace(name)}
	}
	h.showAreas(w, r, caller, view, semantic.Message())
}

// deleteArea is the second gate. It executes ONCE and answers Post/Redirect/Get, so a reload never
// repeats a deletion.
func (h *Handler) deleteArea(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	deletion, err := h.deps.Settings.AreaDelete.Delete(r.Context(), caller, r.PostForm.Get(formAreaName), true)
	if err != nil {
		h.areaActionError(w, r, caller, areasView{}, err)
		return
	}
	h.areasDeleted(w, r, caller, deletion)
}

// areasSaved is the shape of a write that destroys nothing: the confirmation travels as an opaque token
// and the browser is sent back to the list (Post/Redirect/Get).
//
// A store that cannot mint the token does NOT lose the confirmation (the rider the board, the editor and
// the catalog already follow): it is rendered on the document this request answers instead.
func (h *Handler) areasSaved(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	if h.setFlashText(w, r, msgOperationDone) {
		seeOther(w, r, pathSettingsAreas)
		return
	}
	h.showAreas(w, r, caller, areasView{}, msgOperationDone)
}

// areasDeleted is areasSaved for the deletion: the use case already reported what the deletion would take
// with it at the first gate, so the confirmation of the second one is the panel's own sentence, exactly
// as the board's actions answer it.
func (h *Handler) areasDeleted(w http.ResponseWriter, r *http.Request, caller auth.Caller, _ dto.AreaDeletion) {
	if h.setFlashText(w, r, msgOperationDone) {
		seeOther(w, r, pathSettingsAreas)
		return
	}
	h.showAreas(w, r, caller, areasView{}, msgOperationDone)
}

// areaActionError maps a failed action onto this page's answer. A *domain.SemanticError is the business
// answer and becomes the page's alert with the sentence the use case wrote — never a copy of it here —
// and the values the person submitted come back with it. Anything else is the store failing: the panel's
// generic 500, never a redirect that would disguise it.
func (h *Handler) areaActionError(w http.ResponseWriter, r *http.Request, caller auth.Caller, view areasView, err error) {
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		// Nothing was written: the use case re-asserts the Owner rule and validates before it persists.
		h.showAreas(w, r, caller, view, semantic.Message())
		return
	}
	log.Printf("panel: la acción sobre las áreas falló: %v", err)
	h.renderError(w, http.StatusInternalServerError, msgInternal)
}

// areaRowsOf maps the read's areas onto the list. It decides nothing: every value is the row's.
func areaRowsOf(areas []dto.AreaRecord) []areaRow {
	rows := make([]areaRow, 0, len(areas))
	for _, area := range areas {
		rows = append(rows, areaRow{
			Name:    area.Area.Name,
			Members: areaMemberNames(area.Members),
		})
	}
	return rows
}

// areaMemberNames reads the membership as a list of people: the display names of the internal accounts,
// joined. An account with no display name is still a member, and the list says what it knows instead of
// showing the UUID it does not need.
func areaMemberNames(members []domain.AreaMember) string {
	names := make([]string, 0, len(members))
	for _, member := range members {
		name := strings.TrimSpace(member.DisplayName)
		if name == "" {
			name = "cuenta sin nombre"
		}
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

// --- T6 S3a: the team screen (GET /settings/staff) -------------------------

// The team screen is the third slice of the business settings and the first one that only READS: it
// lists the internal accounts with their role, their active flag, their bookable flag and their
// buffer, so the person configuring the business sees who is on the team without an account UUID in
// sight.
//
// What this slice deliberately does NOT do is write. Creating an account with a password and editing
// its role are the next slice's writes, and a form that could do half of either would be a second,
// weaker authority over the team: the password has to be hashed by a use case that owns that rule, and
// a role change is a permission decision. The page says, in its own words, that it is read-only.
//
// The gate is the settings surface's: RF16 puts "staff (roles, `is_bookable`, horarios)" in the panel,
// and PRD §4.1 gives that surface to the Owner and the Admin. A staff member reads tickets, not the
// team, and a client reads neither — both answer the login, with no use case called.

// pathSettingsStaff is the screen's single route. GET is its only method: there is nothing to submit.
const pathSettingsStaff = "/settings/staff"

// staffView is everything the team document renders. It is built by the handler and read by the
// template, and it carries no container and no use case.
type staffView struct {
	// Rows are the internal accounts the read answered, in the read's own order.
	Rows []staffRow

	// Notice is the sentence of a read the use case refused, rendered above the list. Empty when there
	// is nothing to say.
	Notice string
}

// staffRow is one account of the list: the facts the business configured, already read the way a
// person reads them.
type staffRow struct {
	// Name is the human-facing name, or the answer for a row that carries none — never the UUID.
	Name string

	// Email is the account's identity in the panel and in the login, and the fallback identity when
	// the row has no name (the schema's display_name defaults to the empty string).
	Email string

	// Role is the stored role, labeled the way the panel names it.
	Role string

	// Active and Bookable are the two flags, and Buffer the optional gap between appointments.
	Active   string
	Bookable string
	Buffer   string
}

// handleSettingsStaff answers GET /settings/staff. The method is checked inside the handler, exactly as
// every other panel route's is, so a refusal is a Spanish document with its `Allow: GET` instead of the
// mux's bare English line.
func (h *Handler) handleSettingsStaff(w http.ResponseWriter, r *http.Request, session sessionState) {
	if !h.requireMethod(w, r, http.MethodGet) {
		return
	}

	// The document's order is the panel's:
	//
	//  1. the session: without one, the login;
	//  2. the caller, whose ROLE is read from the rows on every request, and the Owner/Admin gate. A
	//     staff member, a client or an account that may no longer act answers the login, because there
	//     is nothing to tell apart for the person — and no use case is called, because a refused page
	//     has nothing to read;
	//  3. the read, which is showStaff.
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller de las cuentas del equipo: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	// CanManageWorkflows is owner and admin, and it answers false for an unrecognized role: the gate
	// fails closed. The use case re-asserts the same rule in its own sentence — this gate only decides
	// who may see the screen, never who may read the team from another adapter.
	if !ok || !caller.Role.CanManageWorkflows() {
		redirectToLogin(w, r)
		return
	}

	h.showStaff(w, r, caller, staffView{})
}

// showStaff reads the team and renders the document. The list a person sees is always the store's.
//
// A *domain.SemanticError is the business answer and becomes the page's notice with the sentence the
// use case wrote. Anything else is the store failing: the panel's generic 500, never an empty list
// dressed as "no hay cuentas" (S-C2's rule).
func (h *Handler) showStaff(w http.ResponseWriter, r *http.Request, caller auth.Caller, view staffView) {
	result, err := h.deps.Settings.InternalAccounts.List(r.Context(), caller)
	if err != nil {
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			log.Printf("panel: no se pudieron leer las cuentas del equipo: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		view.Notice = semantic.Message()
	} else {
		view.Rows = staffRowsOf(result.Accounts)
	}

	// No token is minted for this document: it carries no form, so there is no double-submit field to
	// fill (C6). A token nobody repeats would be a cookie set for nothing.
	h.render(w, http.StatusOK, templateSettingsStaff, pageData{
		Stylesheet: h.stylesheetURL(),
		Staff:      &view,
	})
}

// staffRowsOf maps the read's accounts onto the list. It decides no business fact: every value is the
// row's, read the way the panel names it.
func staffRowsOf(accounts []domain.InternalAccount) []staffRow {
	rows := make([]staffRow, 0, len(accounts))
	for _, account := range accounts {
		name := strings.TrimSpace(account.DisplayName)
		if name == "" {
			// The schema's display_name defaults to the empty string, so an account may genuinely have
			// no name. The screen says so and shows the address, which is the identity the row does
			// have — never the UUID, which names nothing a person recognizes.
			name = "sin nombre configurado"
		}
		rows = append(rows, staffRow{
			Name:     name,
			Email:    account.Email,
			Role:     staffRoleLabel(account.Role),
			Active:   staffFlagLabel(account.IsActive, "activa", "desactivada"),
			Bookable: staffFlagLabel(account.IsBookable, "agendable", "no agendable"),
			Buffer:   staffBufferLabel(account.BufferMinutes),
		})
	}
	return rows
}

// staffRoleLabel is the panel's word for a stored role. The three internal roles have a label of their
// own and anything else is shown verbatim: an unknown value is a fact about the stored row, and the
// screen must not invent a role by defaulting one.
func staffRoleLabel(role string) string {
	switch role {
	case string(auth.RoleOwner):
		return "Owner"
	case string(auth.RoleAdmin):
		return "Admin"
	case string(auth.RoleStaff):
		return "Staff"
	}
	return role
}

// staffFlagLabel reads one boolean column as the page's two words.
func staffFlagLabel(flag bool, yes, no string) string {
	if flag {
		return yes
	}
	return no
}

// staffBufferLabel reads the optional buffer of RF10. Nil is the schema's NULL — "no buffer configured"
// — which is a different fact from an explicit 0, so the page says each one in its own words.
func staffBufferLabel(minutes *int) string {
	if minutes == nil {
		return "sin buffer configurado"
	}
	return strconv.Itoa(*minutes) + " min"
}
