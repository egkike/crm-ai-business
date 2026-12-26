package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file holds the business settings screens (odd/tasks/internal-panel.md, T6): the catalog (S1),
// the areas (S2), the team (S3a's read, S3b's writes), the schedules (S4) and the business profile (S5).
// The first is the list of catalog items searched with RF4's own full-text read and the form that
// creates and edits one item; the second is RF7's areas with the four operations that reshape them; the
// third is RF16's internal accounts — the listing, the account created with a password and the edit of
// one account's role and flags; the fourth is RF10's weekly calendar; and the fifth is RF16's profile,
// edited in three sections (identity and channels, address and loyalty), with the inactivity threshold of
// RF12. Each screen keeps its own section below, and they share the panels of this file (the ports, the
// wiring and the Spanish sentences of the panel itself).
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

// The one hidden field that makes this route a dispatcher, and its two actions: the item save of
// S1 and the per-class durations section (backlog row panel-does-not-edit-catalog-durations).
const (
	formCatalogAction          = "accion"
	actionSaveCatalogItem      = "guardar"
	actionSaveCatalogDurations = "guardar_duraciones"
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

	// The three per-class appointment durations (business_profile.service_min/onsite_min/
	// delivery_min). The names are the columns' own so no transport speaks a dialect of the
	// schema; an empty field is "no declarar esta clase", never a clear.
	formCatalogServiceMin  = "service_min"
	formCatalogOnsiteMin   = "onsite_min"
	formCatalogDeliveryMin = "delivery_min"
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

	// msgCatalogClassDurationInvalid is the same reading refusal for the per-class durations
	// section: the fields are text in the form and only an integer reaches the use case.
	msgCatalogClassDurationInvalid = "la duración de cada clase tiene que ser un número entero de minutos, sin decimales."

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

	// BookingKindMinutesReader is RF10's read of the per-class appointment durations of the business
	// profile, which the catalog screen pre-fills beside the items. *usecase.BusinessProfileAdmin
	// satisfies it, re-asserting its Owner/Admin read rule inside the use case.
	BookingKindMinutesReader interface {
		ReadKindMinutes(ctx context.Context, caller auth.Caller) (dto.BookingKindMinutesRecord, error)
	}

	// BookingKindMinutesWriter is the section's write: the Owner re-assertion, the 1..1440 range and
	// the leave-absent-classes-intact contract are the use case's, which is why this page carries no
	// copy of them. *usecase.BusinessProfileAdmin satisfies it.
	BookingKindMinutesWriter interface {
		SaveKindMinutes(ctx context.Context, caller auth.Caller, input dto.BookingKindMinutesInput) error
	}

	// AreaLister is RF7's read of the areas: each one with its staff membership, ordered by name.
	// *usecase.AreaAdmin satisfies it.
	//
	// ListPage is the bounded read the areas DOCUMENT consumes (backlog row R4-001 of
	// review-af9acf0e24312ecb): one page of records plus the pageless total, so the size of the
	// catalogue cannot grow the read nor the response without bound.
	AreaLister interface {
		List(ctx context.Context, caller auth.Caller) (dto.AreaListResult, error)
		ListPage(ctx context.Context, caller auth.Caller, limit, offset int) (usecase.AreaPage, error)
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

	// InternalAccountCreator is RF16's creation of a staff account: the address shape, the name, the
	// password floor, the internal-role vocabulary, the buffer range, the argon2id hash and every
	// collision sentence are the use case's, re-asserted inside it (S3b). *usecase.AccountsAdmin
	// satisfies it, and the record it answers has no field a credential could travel in.
	InternalAccountCreator interface {
		Create(ctx context.Context, caller auth.Caller, account dto.InternalAccountInput) (dto.InternalAccountRecord, error)
	}

	// InternalAccountUpdater is the edit of one account's role, active flag, bookable flag and buffer.
	// The last-owner refusal travels as the use case's sentence, which is why this page carries no
	// second copy of that rule. *usecase.AccountsAdmin satisfies it.
	InternalAccountUpdater interface {
		Update(ctx context.Context, caller auth.Caller, account dto.InternalAccountUpdateInput) error
	}

	// BusinessProfileReader is RF16's profile read: the single business_profile row as the settings screen
	// renders it. *usecase.BusinessProfileAdmin satisfies it, and its rule (the business-settings surface:
	// Owner and Admin) is re-asserted inside the use case — which is why this page carries no second
	// permission rule of its own for the read.
	BusinessProfileReader interface {
		Read(ctx context.Context, caller auth.Caller) (dto.BusinessProfileRecord, error)
	}

	// BusinessIdentityWriter is the identity-and-channels section (name, description, contact channels, web,
	// social links and online store). Every rule of the section — the required name, the e-mail and link
	// shapes, the folded network keys, the half-row rejection — and the Owner-only write rule are the use
	// case's, which is why this page carries no copy of them. *usecase.BusinessProfileAdmin satisfies it.
	BusinessIdentityWriter interface {
		SaveIdentity(ctx context.Context, caller auth.Caller, identity dto.BusinessIdentityInput) (dto.BusinessProfileRecord, error)
	}

	// BusinessAddressWriter is the address section: the place, its optional coordinate pair and the map
	// link. Its pair and range rules travel as the use case's sentence. *usecase.BusinessProfileAdmin
	// satisfies it.
	BusinessAddressWriter interface {
		SaveAddress(ctx context.Context, caller auth.Caller, address dto.BusinessAddressInput) (dto.BusinessProfileRecord, error)
	}

	// BusinessLoyaltyWriter is the loyalty section: RF12's inactivity threshold and RF23's lead
	// follow-up one, which travel together because the store writes both columns in one statement. The
	// empty value CLEARS its threshold, so "no reminders" is a state the Owner can choose.
	// *usecase.BusinessProfileAdmin satisfies it.
	BusinessLoyaltyWriter interface {
		SaveLoyalty(ctx context.Context, caller auth.Caller, loyalty dto.BusinessLoyaltyInput) (dto.BusinessProfileRecord, error)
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

	// CatalogDurationsRead and CatalogDurationsWrite are the per-class appointment durations section
	// (RF10) the same catalog screen edits: the read Owner and Admin share, and the Owner-only write.
	CatalogDurationsRead  BookingKindMinutesReader
	CatalogDurationsWrite BookingKindMinutesWriter

	// AreaList, AreaCreate, AreaRename and AreaDelete are RF7's area administration (S2). All four
	// are answered by the SAME usecase.AreaAdmin the MCP tools already use: a second instance would
	// be a second wiring of one set of ports and of one permission rule.
	AreaList   AreaLister
	AreaCreate AreaCreator
	AreaRename AreaRenamer
	AreaDelete AreaDeleter

	// InternalAccounts is RF16's team read (S3a): the internal accounts the staff screen lists.
	InternalAccounts InternalAccountsReader

	// InternalAccountCreate and InternalAccountUpdate are the team's WRITES (S3b): the account created
	// with a password, and the edit of its role, its active flag, its bookable flag and its buffer. Both
	// are answered by the same usecase.AccountsAdmin the read is: one use case owns the surface and its
	// permission rule, and the panel never decides either.
	InternalAccountCreate InternalAccountCreator
	InternalAccountUpdate InternalAccountUpdater

	// ScheduleRead, ScheduleSet, ScheduleExceptionAdd and ScheduleExceptionRemove are RF10's availability
	// administration (S4): the week a bookable account works, the save that replaces it as one aggregate,
	// and the exceptions in both directions. All four are answered by the SAME usecase.ScheduleAdmin the
	// MCP tools of RF10 already use — one use case owns the surface and its permission rule, and the panel
	// never decides either.
	ScheduleRead            StaffScheduleReader
	ScheduleSet             StaffScheduleSetter
	ScheduleExceptionAdd    StaffScheduleExceptionAdder
	ScheduleExceptionRemove StaffScheduleExceptionRemover

	// ProfileRead, ProfileIdentity, ProfileAddress and ProfileLoyalty are the business profile (S5): the read
	// of the single business_profile row and its three SECTION writes. All four are answered by the same
	// usecase.BusinessProfileAdmin — one use case owns the surface, its validation and its role rule — and
	// the sections are separate fields because a section is a separate submission with its own columns.
	ProfileRead     BusinessProfileReader
	ProfileIdentity BusinessIdentityWriter
	ProfileAddress  BusinessAddressWriter
	ProfileLoyalty  BusinessLoyaltyWriter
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
	case d.CatalogDurationsRead == nil:
		return errors.New("panel web: se requiere la lectura de las duraciones por clase de cita")
	case d.CatalogDurationsWrite == nil:
		return errors.New("panel web: se requiere el guardado de las duraciones por clase de cita")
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
	case d.InternalAccountCreate == nil:
		return errors.New("panel web: se requiere la creación de cuentas internas")
	case d.InternalAccountUpdate == nil:
		return errors.New("panel web: se requiere la edición de cuentas internas")
	case d.ScheduleRead == nil:
		return errors.New("panel web: se requiere la lectura de los horarios del staff")
	case d.ScheduleSet == nil:
		return errors.New("panel web: se requiere el guardado del horario semanal")
	case d.ScheduleExceptionAdd == nil:
		return errors.New("panel web: se requiere el alta de excepciones de horario")
	case d.ScheduleExceptionRemove == nil:
		return errors.New("panel web: se requiere la baja de excepciones de horario")
	case d.ProfileRead == nil:
		return errors.New("panel web: se requiere la lectura del perfil del negocio")
	case d.ProfileIdentity == nil:
		return errors.New("panel web: se requiere el guardado de los datos y canales del negocio")
	case d.ProfileAddress == nil:
		return errors.New("panel web: se requiere el guardado de la dirección del negocio")
	case d.ProfileLoyalty == nil:
		return errors.New("panel web: se requiere el guardado del umbral de fidelización")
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

	// Durations is the per-class appointment durations section (RF10): the stored minutes on the
	// first paint, or exactly what the person typed when that section was refused.
	Durations catalogDurationsForm

	// CanEditDurations reports that the document renders the Owner's durations form. It authorizes
	// NOTHING: it is how the page is drawn, and every write is refused by the use case in its own
	// sentence.
	CanEditDurations bool

	// Notice is the sentence of a read the use case refused — the item is not in this page, the
	// search was refused — rendered above the list. Empty when there is nothing to say.
	Notice string
}

// catalogDurationsForm is the per-class durations section's state: each field is the page's TEXT,
// so a typo is echoed back exactly as it was typed and an empty field is "no declarar esta clase".
type catalogDurationsForm struct {
	ServiceMin  string
	OnsiteMin   string
	DeliveryMin string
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

	durations, durationsNotice, ok := h.readCatalogDurations(w, r, caller)
	if !ok {
		return
	}
	if notice == "" {
		notice = durationsNotice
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
		Query:            search,
		Rows:             catalogRowsOf(items, search),
		Form:             form,
		NewURL:           catalogLocation(search),
		Durations:        durations,
		CanEditDurations: caller.Role == auth.RoleOwner,
		Notice:           notice,
	}, "")
}

// readCatalogDurations is the durations section's read: the stored minutes of each class, which
// prefill the Owner's form and feed the Admin's read-only list. A *domain.SemanticError is the
// business answer (the page's notice); anything else is the store failing and the panel's 500.
func (h *Handler) readCatalogDurations(w http.ResponseWriter, r *http.Request, caller auth.Caller) (catalogDurationsForm, string, bool) {
	record, err := h.deps.Settings.CatalogDurationsRead.ReadKindMinutes(r.Context(), caller)
	if err != nil {
		var semantic *domain.SemanticError
		if errors.As(err, &semantic) {
			return catalogDurationsForm{}, semantic.Message(), true
		}
		log.Printf("panel: no se pudieron leer las duraciones por clase: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return catalogDurationsForm{}, "", false
	}
	return catalogDurationsOf(record), "", true
}

// catalogDurationsOf maps the read onto the section's form: a class the business never configured
// is an empty field (nil), never a zero.
func catalogDurationsOf(record dto.BookingKindMinutesRecord) catalogDurationsForm {
	return catalogDurationsForm{
		ServiceMin:  catalogMinutesValue(record.ServiceMin),
		OnsiteMin:   catalogMinutesValue(record.OnsiteMin),
		DeliveryMin: catalogMinutesValue(record.DeliveryMin),
	}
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

	switch strings.TrimSpace(r.PostForm.Get(formCatalogAction)) {
	case actionSaveCatalogItem:
		h.saveCatalogItem(w, r, caller)
	case actionSaveCatalogDurations:
		h.saveCatalogDurations(w, r, caller)
	default:
		// The document comes back with the sentence over the values this request submitted, exactly
		// as a refused save does. The list is read again because the page's body IS that list: an
		// empty one under this sentence would answer «el catálogo está vacío», which is a different
		// — and false — answer to a malformed request.
		h.showCatalogSubmission(w, r, caller, msgUnknownAction)
	}
}

// saveCatalogDurations saves the per-class appointment durations section. The transport only reads
// the three numeric texts; the range (1..1440) and the Owner rule are the use case's sentences, and
// a rejected section writes nothing.
func (h *Handler) saveCatalogDurations(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	input, draft, refusal := catalogClassMinutesFromForm(r.PostForm)
	if refusal != "" {
		h.showCatalogSubmissionWithDurations(w, r, caller, &draft, refusal)
		return
	}

	if err := h.deps.Settings.CatalogDurationsWrite.SaveKindMinutes(r.Context(), caller, input); err != nil {
		var semantic *domain.SemanticError
		if errors.As(err, &semantic) {
			h.showCatalogSubmissionWithDurations(w, r, caller, &draft, semantic.Message())
			return
		}
		log.Printf("panel: no se pudieron guardar las duraciones por clase: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.catalogSaved(w, r, caller)
}

// catalogClassMinutesFromForm reads the section's three optional integers. Empty is nil — the class
// is not declared and the port leaves its stored value as it is — and a text that is not an integer
// never reaches the use case (the carrier has no way to express a typo).
func catalogClassMinutesFromForm(form url.Values) (dto.BookingKindMinutesInput, catalogDurationsForm, string) {
	draft := catalogDurationsForm{
		ServiceMin:  form.Get(formCatalogServiceMin),
		OnsiteMin:   form.Get(formCatalogOnsiteMin),
		DeliveryMin: form.Get(formCatalogDeliveryMin),
	}
	input := dto.BookingKindMinutesInput{}
	fields := []struct {
		raw    string
		target **int
	}{
		{draft.ServiceMin, &input.ServiceMin},
		{draft.OnsiteMin, &input.OnsiteMin},
		{draft.DeliveryMin, &input.DeliveryMin},
	}
	for _, field := range fields {
		value, refusal := catalogIntegerField(field.raw, msgCatalogClassDurationInvalid)
		if refusal != "" {
			return dto.BookingKindMinutesInput{}, draft, refusal
		}
		if value != nil {
			minutes := int(*value)
			*field.target = &minutes
		}
	}
	return input, draft, ""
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
	h.showCatalogSubmissionWithDurations(w, r, caller, nil, sentence)
}

// showCatalogSubmissionWithDurations is the same page with an optional draft of the durations
// section: a refused durations submission brings the values the person typed, while a refused item
// save keeps showing the stored durations (draft nil).
func (h *Handler) showCatalogSubmissionWithDurations(w http.ResponseWriter, r *http.Request, caller auth.Caller, durationDraft *catalogDurationsForm, sentence string) {
	form := catalogFormFromForm(r.PostForm)

	items, notice, ok := h.readCatalog(w, r, caller, form.Query)
	if !ok {
		return
	}
	durations, durationsNotice, ok := h.readCatalogDurations(w, r, caller)
	if !ok {
		return
	}
	if notice == "" {
		notice = durationsNotice
	}
	if durationDraft != nil {
		durations = *durationDraft
	}

	h.renderCatalogPage(w, r, &catalogView{
		Query:            form.Query,
		Rows:             catalogRowsOf(items, form.Query),
		Form:             form,
		NewURL:           catalogLocation(form.Query),
		Durations:        durations,
		CanEditDurations: caller.Role == auth.RoleOwner,
		Notice:           notice,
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

// areasPageSize is the document's fixed page size, the board's rule (backlog row R4-001 of
// review-af9acf0e24312ecb): a page size a request could choose is a way to pull the whole areas
// catalogue into one response, so it is a constant of the transport and never a parameter.
const areasPageSize = 25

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
	// Rows are the areas the CURRENT PAGE answered, in the read's own order (by name).
	Rows []areaRow

	// Page, PageCount and Total are the pagination the document states (the board's line
	// «página X de Y»): the page it rendered, how many pages the catalogue has and the PAGELESS
	// total of areas. PrevURL and NextURL are empty when there is no page on that side.
	Page      int
	PageCount int
	Total     int
	PrevURL   string
	NextURL   string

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

// showAreas reads the page and renders the document. Every path that answers the page comes through
// here — the GET, a refused action and a confirmation that could not be parked — so the list a person
// sees is always the store's, never an echo of the submission.
//
// The read is BOUNDED (backlog row R4-001 of review-af9acf0e24312ecb): one page of a fixed size
// plus the pageless total, the board's rule. The page is a view and not an input to validate —
// anything the URL cannot name is the first page, capped so page*areasPageSize stays exact.
//
// alert is the sentence THIS request produced: the use case's rejection, the confirmation of a delete
// it could not park, or the refusal of a submission that named no action. It is never set by the GET,
// whose sentence comes from the cookie.
func (h *Handler) showAreas(w http.ResponseWriter, r *http.Request, caller auth.Caller, view areasView, alert string) {
	// The role decides how the page is DRAWN, never what is allowed: the Owner gets the forms and the
	// admin gets the same list without them, the shape the workflow editor uses for CannotEdit.
	view.CanEdit = caller.Role == auth.RoleOwner

	page := boardPage(r.URL.Query().Get(queryPage))
	view.Page = page
	view.PageCount = 1

	result, err := h.deps.Settings.AreaList.ListPage(r.Context(), caller, areasPageSize, (page-1)*areasPageSize)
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
		view.Total = result.Total
		if result.Total > 0 {
			view.PageCount = (result.Total + areasPageSize - 1) / areasPageSize
		}
		if page > 1 {
			view.PrevURL = areasPageURL(page - 1)
		}
		if result.Total > page*areasPageSize {
			view.NextURL = areasPageURL(page + 1)
		}
	}

	h.renderAreasPage(w, r, &view, alert)
}

// areasPageURL is the document one page away: the first page is the bare route and every other page
// travels as the board's `page` query key.
func areasPageURL(page int) string {
	if page <= 1 {
		return pathSettingsAreas
	}
	return pathSettingsAreas + "?" + queryPage + "=" + strconv.Itoa(page)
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

// --- T6 S3a/S3b: the team screen (GET and POST /settings/staff) ------------

// The team screen is the third slice of the business settings. S3a delivered the READ — the internal
// accounts with their role, their active flag, their bookable flag and their buffer — and S3b makes it
// WRITABLE: one account can be created with a password, and the role, the two flags and the buffer of
// any account can be edited.
//
// What the screen decides and what it does NOT:
//
//   - It does not decide who may configure the team, nor what a write may contain. The password rules,
//     the address shape, the role vocabulary, the buffer range and the role gate are
//     usecase.AccountsAdmin's, which re-asserts them; this file maps a form to a carrier and an answer
//     to a status, and renders the use case's sentence verbatim when it refuses.
//   - It does not hash, echo or store a credential. The password reaches the use case inside its
//     carrier and comes back in no shape at all: the create form's echo has no password field, so a
//     rejection cannot re-render it (an echo of a secret in the document is a leak, not a convenience).
//   - It does not restate the last-owner invariant either. Editing the Owner row into an inactive
//     account or into another role answers the use case's sentence, and the page says up front that it
//     cannot be done — a page that hid the control would leave a person unable to understand the rule.
//   - What it CANNOT do, it says in its own words: there is no password reset (the PRD defines no such
//     flow) and no delete (deactivating is the operation RF13 gives the product).
//
// The gate of the document is the settings surface's: RF16 puts "staff (roles, `is_bookable`,
// horarios)" in the panel, and PRD §4.1 gives that surface to the Owner and the Admin — the same two
// roles the use case admits to write. A staff member reads tickets, not the team, and a client reads
// neither: both answer the login, with no use case called.

// pathSettingsStaff is the screen's single route: GET answers the list and the forms, POST is the
// dispatcher of its two actions. The method is decided inside the handler, exactly as the catalog's
// and the areas' are, because a refusal has to be a Spanish document with its `Allow`.
const pathSettingsStaff = "/settings/staff"

// The hidden field that makes the route a dispatcher — the panel's one name for it, shared with the
// catalog, the areas and the workflow editor — and the two actions of this screen.
const (
	formStaffAction = "accion"

	// actionCreateAccount mints one account with the password the person typed. It is the only place
	// the product writes a staff credential, and it is the reason S3b was flagged for an independent
	// verifier.
	actionCreateAccount = "crear"

	// actionEditAccount replaces the role, the active flag, the bookable flag and the buffer of one
	// account. Deactivating is the operation RF13 asks for ("cuando el Owner/Admin ... desactiva al
	// usuario, entonces la sesión queda revocada en el próximo request"), and it is a flag, not a
	// delete: the row keeps naming the person the tickets and bookings already point at.
	actionEditAccount = "editar"
)

// The fields of the two forms: the row being edited, the identity of the new account, the credential,
// and the three facts RF16 and RF10 configure.
//
// The names are the panel's own. There is no MCP tool that speaks this vocabulary yet, so there is no
// DTO wire vocabulary to borrow — contrary to the catalog, whose form posts the carrier the use cases
// take. `contrasena` is spelled without the eñe because a form field name travels in a URL body.
const (
	formAccountID       = "id"
	formAccountEmail    = "email"
	formAccountName     = "nombre"
	formAccountPassword = "contrasena"
	formAccountRole     = "rol"
	formAccountActive   = "activa"
	formAccountBookable = "agendable"
	formAccountBuffer   = "buffer"
)

// The sentences of the two fields this transport has to READ before any use case exists: an integer
// cell whose text is not an integer, and the two flag selects whose value is neither "1" nor "0".
//
// An unreadable integer never becomes a carrier (dto.InternalAccountInput has no way to express a
// typo), so the sentence is this file's own; the RANGE of the buffer stays the use case's rule
// (domain.ValidateBufferMin), and restating it here would be a second owner of it.
const (
	msgStaffBufferInvalid = "el buffer tiene que ser un número entero de minutos, sin decimales ni separadores; dejalo vacío si esa persona no necesita espacio entre un turno y el siguiente."

	// A flag select that says neither "1" nor "0" is a submission this form did not produce. It is
	// not a 405 — the verb is the one the route accepts — and it is not a business rejection either:
	// the panel could not read the request, and it says so instead of guessing "inactiva" (guessing
	// would deactivate an account on a malformed form).
	msgStaffFlagInvalid = "el formulario de la cuenta no dice si queda activa y si su agenda se puede reservar: volvé a enviarlo con sus propios botones."
)

// staffView is everything the team document renders. It is built by the handler and read by the
// template, and it carries no container and no use case.
type staffView struct {
	// Rows are the internal accounts the read answered, in the read's own order, each one with the
	// values its edit form shows.
	Rows []staffRow

	// Notice is the sentence of a read the use case refused, rendered above the list. Empty when there
	// is nothing to say.
	Notice string

	// Create is the creation form's state: the defaults on a first paint, or exactly what the person
	// submitted when the use case refused it. It has NO password field on purpose: the credential is
	// never echoed back into a document.
	Create staffCreateForm

	// Edited is the row whose edit was refused, with the values that were typed. The handler applies it
	// to the matching row after the read, so the template only ever reads one set of values per row.
	Edited *staffEditForm
}

// staffCreateForm is the creation form's state. Every field is the page's TEXT, so a typo is echoed
// back exactly as it was typed instead of being dropped by a parse — except the password, which has no
// field at all.
type staffCreateForm struct {
	Email string
	Name  string

	// Role is the role value the select shows selected. On the first paint it is `staff`: the least
	// privilege the vocabulary has, so a form submitted without looking does not mint an admin.
	Role string

	// Bookable is the bookable select's value ("1"/"0"). The first paint is "0", which is the schema's
	// own default: a new account has no agenda until somebody configures one.
	Bookable string

	// Buffer is the digits of the optional buffer, or empty for "not stated" (the column's NULL).
	Buffer string
}

// staffEditForm is the state of one row's edit as it was submitted, with its own name so the handler
// can put it on the row it belongs to.
type staffEditForm struct {
	ID       string
	Role     string
	Active   string
	Bookable string
	Buffer   string
}

// staffRow is one account of the list: the facts the business configured, read the way a person reads
// them, plus the values its edit form shows.
type staffRow struct {
	// ID is the internal UUID. It is not rendered: it is the hidden field that says which row an edit
	// belongs to, which is exactly the one thing a person cannot type.
	ID string

	// Name is the human-facing name, or the answer for a row that carries none — never the UUID.
	Name string

	// Email is the account's identity in the panel and in the login, and the fallback identity when
	// the row has no name (the schema's display_name defaults to the empty string).
	Email string

	// Role, Active, Bookable and Buffer are the stored facts as the table reads them.
	Role     string
	Active   string
	Bookable string
	Buffer   string

	// RoleValue, ActiveValue, BookableValue and BufferValue are the same facts as the EDIT FORM shows
	// them: the stored role value, "1"/"0" for the two flags and the digits of the buffer (empty for
	// the schema's NULL). The label and the value are two renderings of one stored fact, and both
	// exist because a label is Spanish prose and a value is the vocabulary the use case parses.
	RoleValue     string
	ActiveValue   string
	BookableValue string
	BufferValue   string
}

// handleSettingsStaff answers the screen's ONE route, and the METHOD decides which half runs: POST is
// the dispatcher, GET is the document.
//
// The method is checked inside the handler and never as two mux patterns, and the refusal names both
// methods: a PUT or a DELETE is answered with `Allow: POST, GET`, not with the half of the route a
// pattern happened to match.
func (h *Handler) handleSettingsStaff(w http.ResponseWriter, r *http.Request, session sessionState) {
	if r.Method == http.MethodPost {
		h.handleStaffAction(w, r, session)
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
	// who may see the screen, never who may read or write the team from another adapter.
	if !ok || !caller.Role.CanManageWorkflows() {
		redirectToLogin(w, r)
		return
	}

	h.showStaff(w, r, caller, staffView{Create: staffCreateDefaults()}, "")
}

// handleStaffAction answers POST /settings/staff. It is a DISPATCHER: the form's hidden `accion` field
// says which of the page's submissions it is.
//
// The prologue is the board's POST prologue, reused rather than copied (beginBoardAction): the session
// first, because "sin sesión → 303 /login" holds for every POST of the panel; the double-submit token
// second, BEFORE any use case, so a request without it cannot read, write or disclose anything; the
// caller last, whose role the rows answer. Every action goes through it, and re-rendering the values
// the person typed is only safe because of it.
//
// A submission that names no action — or one this route does not have — is a malformed submission, not
// a method problem: the verb is the one the route accepts, so it answers this same document with the
// panel's sentence and executes nothing (advisory R2-001 of review-7b3bf86d7f351168, closed for this
// screen by the areas' S2).
func (h *Handler) handleStaffAction(w http.ResponseWriter, r *http.Request, session sessionState) {
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}

	switch strings.TrimSpace(r.PostForm.Get(formStaffAction)) {
	case actionCreateAccount:
		h.createAccount(w, r, caller)
	case actionEditAccount:
		h.editAccount(w, r, caller)
	default:
		// The document comes back with the sentence over a form nobody submitted: the defaults, because
		// a submission that names no action carries no values this page can trust.
		h.showStaff(w, r, caller, staffView{Create: staffCreateDefaults()}, msgUnknownAction)
	}
}

// createAccount maps the form to the carrier and lets the use case decide. The transport reads, the
// use case validates, hashes and writes or refuses, and the answer becomes a status.
//
// A refusal renders the same document (200) with the sentence over the values the person submitted —
// the address, the name, the role, the flags and the buffer come back exactly as typed, and the
// password does not come back at all: the form is empty there, so the person retypes the secret instead
// of finding it in the page.
func (h *Handler) createAccount(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	input, echo, refusal := staffCreateInputFromForm(r.PostForm)
	if refusal != "" {
		h.showStaff(w, r, caller, staffView{Create: echo}, refusal)
		return
	}

	// El registro que el caso de uso devuelve no se guarda: la escritura ya pasó y la confirmación es la
	// frase del panel, nunca el registro. Lo que importa es que el registro no lleva credencial alguna.
	if _, err := h.deps.Settings.InternalAccountCreate.Create(r.Context(), caller, input); err != nil {
		h.staffActionError(w, r, caller, staffView{Create: echo}, err)
		return
	}
	h.staffSaved(w, r, caller)
}

// editAccount maps one row's form to the carrier of the edit. The id is the hidden field the row
// carries — the one fact a person cannot type — and the use case refuses an empty one.
func (h *Handler) editAccount(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	input, echo, refusal := staffEditInputFromForm(r.PostForm)
	if refusal != "" {
		h.showStaff(w, r, caller, staffView{Create: staffCreateDefaults(), Edited: &echo}, refusal)
		return
	}

	if err := h.deps.Settings.InternalAccountUpdate.Update(r.Context(), caller, input); err != nil {
		// The use case's refusals — the last owner, a role another account already holds, an account
		// that no longer exists — arrive with the values the person submitted, in the row they named.
		h.staffActionError(w, r, caller, staffView{Create: staffCreateDefaults(), Edited: &echo}, err)
		return
	}
	h.staffSaved(w, r, caller)
}

// showStaff reads the team and renders the document. Every path that answers the page comes through
// here — the GET, a refused write and a malformed submission — so the list a person sees is always the
// store's, never an echo of the submission.
//
// alert is the sentence THIS request produced: the use case's rejection or the refusal of a form this
// transport could not read. It is never set by the GET, whose sentence comes from the cookie.
func (h *Handler) showStaff(w http.ResponseWriter, r *http.Request, caller auth.Caller, view staffView, alert string) {
	result, err := h.deps.Settings.InternalAccounts.List(r.Context(), caller)
	if err != nil {
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			// A broken store is the panel's one 500: an empty list dressed as "no hay cuentas" would be a
			// different and false answer (S-C2's rule).
			log.Printf("panel: no se pudieron leer las cuentas del equipo: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		view.Notice = semantic.Message()
	} else {
		view.Rows = staffRowsOf(result.Accounts)
		// The refused row's form shows what the person typed; the row's LABELS keep showing what the
		// store holds, because the list is the store's answer and the sentence above it is what explains
		// why the submission did not change it.
		applyStaffEdit(view.Rows, view.Edited)
	}

	h.renderStaffPage(w, r, &view, alert)
}

// renderStaffPage writes the document: the flash of a previous load and the sentence of this one, both
// decided BEFORE the body — a Set-Cookie after WriteHeader is ignored, and the deletion of a flash must
// travel with the very body that shows it (B5).
func (h *Handler) renderStaffPage(w http.ResponseWriter, r *http.Request, view *staffView, alert string) {
	flash := h.staffFlash(w, r, view, alert)

	// The token is minted after the reads and before the body: every form of this document repeats it,
	// and a Set-Cookie written after WriteHeader is ignored.
	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		log.Printf("panel: no se pudo emitir el token CSRF de las cuentas del equipo: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, http.StatusOK, templateSettingsStaff, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
		Flash:      flash,
		Alert:      alert,
		Staff:      view,
	})
}

// staffFlash answers the sentence a PREVIOUS load parked, and only when the page has nothing of its own
// to say: an alert belongs to this request and a notice to a read this request ran, while the flash
// belongs to the load before, so the two never share the document. A refused read does not consume it
// either (the board's rider R3-001 rule).
func (h *Handler) staffFlash(w http.ResponseWriter, r *http.Request, view *staffView, alert string) string {
	if alert != "" || view.Notice != "" {
		return ""
	}
	return h.takeFlashSentence(w, r)
}

// staffSaved is the shape of a write: the confirmation travels as an opaque token and the browser is
// sent back to the list (Post/Redirect/Get), so a reload never repeats it.
//
// A store that cannot mint the token does NOT lose the confirmation (the rider the board, the editor,
// the catalog and the areas already follow): it is rendered on the document this request answers
// instead.
func (h *Handler) staffSaved(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	if h.setFlashText(w, r, msgOperationDone) {
		seeOther(w, r, pathSettingsStaff)
		return
	}
	h.showStaff(w, r, caller, staffView{Create: staffCreateDefaults()}, msgOperationDone)
}

// staffActionError maps a failed write onto this page's answer. A *domain.SemanticError is the business
// answer and becomes the page's alert with the sentence the use case wrote — never a copy of it here —
// and the values the person submitted come back with it. Anything else is the store failing: the
// panel's generic 500, never a redirect that would disguise it.
func (h *Handler) staffActionError(w http.ResponseWriter, r *http.Request, caller auth.Caller, view staffView, err error) {
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		// Nothing was written: the use case validates before it hashes, and its refusals (the role gate,
		// a blank name, a short password, an address another account holds, the last owner) all come
		// before the store is touched.
		h.showStaff(w, r, caller, view, semantic.Message())
		return
	}
	log.Printf("panel: la escritura sobre las cuentas del equipo falló: %v", err)
	h.renderError(w, http.StatusInternalServerError, msgInternal)
}

// staffCreateInputFromForm maps the creation form onto the carrier the use case takes, and answers the
// form's own echo so a refusal can come back to it.
//
// It decides TWO things, and both are about the FORM rather than about an account: an empty buffer is
// the DTO's nil ("not stated"), and a text that is not an integer never reaches the use case (the
// carrier has no way to express a typo). Every other value crosses exactly as the person wrote it — a
// blank name, a short password or a role the vocabulary does not have are the use case's sentences.
func staffCreateInputFromForm(form url.Values) (dto.InternalAccountInput, staffCreateForm, string) {
	echo := staffCreateForm{
		Email:    form.Get(formAccountEmail),
		Name:     form.Get(formAccountName),
		Role:     form.Get(formAccountRole),
		Bookable: form.Get(formAccountBookable),
		Buffer:   form.Get(formAccountBuffer),
	}

	bookable, ok := staffFlagField(form.Get(formAccountBookable))
	if !ok {
		return dto.InternalAccountInput{}, echo, msgStaffFlagInvalid
	}
	buffer, refusal := staffBufferField(form.Get(formAccountBuffer))
	if refusal != "" {
		return dto.InternalAccountInput{}, echo, refusal
	}

	return dto.InternalAccountInput{
		Email:         echo.Email,
		DisplayName:   echo.Name,
		Password:      form.Get(formAccountPassword),
		Role:          echo.Role,
		IsBookable:    bookable,
		BufferMinutes: buffer,
	}, echo, ""
}

// staffEditInputFromForm maps one row's form onto the carrier of the edit, with the same two
// form-reading decisions and the same echo.
func staffEditInputFromForm(form url.Values) (dto.InternalAccountUpdateInput, staffEditForm, string) {
	echo := staffEditForm{
		ID:       strings.TrimSpace(form.Get(formAccountID)),
		Role:     form.Get(formAccountRole),
		Active:   form.Get(formAccountActive),
		Bookable: form.Get(formAccountBookable),
		Buffer:   form.Get(formAccountBuffer),
	}

	active, ok := staffFlagField(form.Get(formAccountActive))
	if !ok {
		return dto.InternalAccountUpdateInput{}, echo, msgStaffFlagInvalid
	}
	bookable, ok := staffFlagField(form.Get(formAccountBookable))
	if !ok {
		return dto.InternalAccountUpdateInput{}, echo, msgStaffFlagInvalid
	}
	buffer, refusal := staffBufferField(form.Get(formAccountBuffer))
	if refusal != "" {
		return dto.InternalAccountUpdateInput{}, echo, refusal
	}

	return dto.InternalAccountUpdateInput{
		ID:            echo.ID,
		Role:          echo.Role,
		IsActive:      active,
		IsBookable:    bookable,
		BufferMinutes: buffer,
	}, echo, ""
}

// staffFlagField reads one of the two flag selects. "1" and "0" are the only values the document emits;
// anything else — including the missing field of a hand-written submission — is a form this transport
// cannot read, and answering it with a guess would flip a flag nobody asked to change.
func staffFlagField(raw string) (value, ok bool) {
	switch strings.TrimSpace(raw) {
	case "1":
		return true, true
	case "0":
		return false, true
	}
	return false, false
}

// staffBufferField reads the optional buffer cell. Empty is the DTO's nil (the column's NULL); anything
// that is not an integer is a typo, and the sentence that says so is this transport's. The value
// crosses SIGNED on purpose: the range is domain.ValidateBufferMin's rule, applied by the use case.
func staffBufferField(raw string) (*int, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil, ""
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return nil, msgStaffBufferInvalid
	}
	return &parsed, ""
}

// staffCreateDefaults is the creation form on a fresh paint: the least privilege the role vocabulary
// has, no agenda, and no buffer.
func staffCreateDefaults() staffCreateForm {
	return staffCreateForm{
		Role:     string(auth.RoleStaff),
		Bookable: staffFlagValue(false),
	}
}

// applyStaffEdit puts a refused submission on the row it named, in the form values only. It is a no-op
// when nothing was refused, and a row the read no longer answers stays as the store told it.
func applyStaffEdit(rows []staffRow, edited *staffEditForm) {
	if edited == nil {
		return
	}
	for i := range rows {
		if rows[i].ID != edited.ID {
			continue
		}
		rows[i].RoleValue = edited.Role
		rows[i].ActiveValue = edited.Active
		rows[i].BookableValue = edited.Bookable
		rows[i].BufferValue = edited.Buffer
		return
	}
}

// staffFlagValue is the form value of a boolean flag: the "1"/"0" the two selects post.
func staffFlagValue(flag bool) string {
	if flag {
		return "1"
	}
	return "0"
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
			ID:            account.ID,
			Name:          name,
			Email:         account.Email,
			Role:          staffRoleLabel(account.Role),
			Active:        staffFlagLabel(account.IsActive, "activa", "desactivada"),
			Bookable:      staffFlagLabel(account.IsBookable, "agendable", "no agendable"),
			Buffer:        staffBufferLabel(account.BufferMinutes),
			RoleValue:     account.Role,
			ActiveValue:   staffFlagValue(account.IsActive),
			BookableValue: staffFlagValue(account.IsBookable),
			BufferValue:   staffBufferValue(account.BufferMinutes),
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

// staffBufferValue is the edit form's echo of the optional buffer: the digits, or empty for the
// column's NULL (which is what an empty cell submits).
func staffBufferValue(minutes *int) string {
	if minutes == nil {
		return ""
	}
	return strconv.Itoa(*minutes)
}

// --- T6 S4: the schedules screen (GET and POST /settings/horarios) ---------

// The schedules screen is the fourth slice of the business settings, and it is the ONLY screen of the
// panel that WRITES a staff member's availability (RF10: "staff con `is_bookable` tiene horarios
// semanales, excepciones y `buffer_min` opcional").
//
// Three decisions shape it, and each one is easy to move by accident:
//
//   - WHO is configured comes from the team read of S3a, never from a typed id. The page lists the
//     bookable accounts of the team and carries the chosen one in a hidden field and in a link; an id
//     that is not among them is not answered with a calendar — the page falls back to the first
//     bookable account and says so, because a hand-written id must not point the screen at a stranger.
//
//   - NOTHING here decides what a week or an exception may contain. The whole-week rule (no two windows
//     of a day overlapping or touching), the buffer guard, the exception vocabulary and its dates are
//     usecase.ScheduleAdmin's, re-asserted inside it; this file reads a form into the use case's own
//     carriers and renders the answer. It refuses only what it cannot READ: a clock that is not HH:MM,
//     and a field that names a day or a slot the page does not have.
//
//   - The role gate of the document is the settings surface's (Owner and Admin, the same two roles the
//     use case admits). It adds no rule of its own: a mutation a role cannot run is refused by the use
//     case with its own sentence, which the page renders verbatim.
//
// What it deliberately does NOT edit: the buffer. RF10's `buffer_min` is a column of the account and
// S3b's team screen already has the field, with the use case's own rule behind it; a second write path
// here would be a second owner of one number — and SetSchedule's nil already means "leave it as it is",
// so a buffer cell on this form would silently mean the opposite of what a person reads. The calendar
// shows the buffer, and says where it is configured.

// pathSettingsSchedules is the screen's single route: GET answers the calendar of one account, POST is
// the dispatcher of its three actions. The method is decided inside the handler, exactly as the
// catalog's, the areas' and the team's are, because a refusal must be a Spanish document with its
// `Allow`.
const pathSettingsSchedules = "/settings/horarios"

// The hidden field that makes the route a dispatcher — the panel's one name for it — and the three
// actions of this screen.
const (
	formScheduleAction = "accion"

	// actionSaveWeek replaces the WHOLE week in one submission, which is the shape the use case takes:
	// a half-saved week is availability the business never declared.
	actionSaveWeek = "semana"

	// actionAddScheduleException adds one exception, with its direction declared by the select.
	actionAddScheduleException = "excepcion"

	// actionRemoveScheduleException removes one exception the list rendered. It is not destructive in
	// the sense B6 protects (the weekly schedule is untouched), and the row it names is right above the
	// button, so it needs no second gate.
	actionRemoveScheduleException = "quitar-excepcion"
)

// The fields of the three submissions: the account every action names, the exception being removed, and
// the four facts of an exception (its direction, its two dates and its optional window).
//
// They are the panel's own names rather than a DTO's wire vocabulary because no DTO carries this form:
// usecase.AddExceptionRequest is the carrier, and it is not a wire shape. `excepcion_id` is the hidden
// field the list fills in — the one thing a person cannot type.
const (
	formScheduleStaff         = "staff"
	formScheduleExceptionID   = "excepcion_id"
	formScheduleExceptionKind = "tipo"
	formScheduleExceptionFrom = "fecha_desde"
	formScheduleExceptionTo   = "fecha_hasta"
	formScheduleExceptionOpen = "desde"
	formScheduleExceptionShut = "hasta"
)

// The two prefixes of the week's cells: a window of a day is the pair `abre_<día>_<tramo>` and
// `cierra_<día>_<tramo>`, with the day in the DOMAIN's numbering (0 = domingo … 6 = sábado) and the
// slot a number the document chose.
//
// The day travels as a number instead of a name on purpose: the numbering is what domain.ScheduleEntry
// carries and what the schema checks, so there is one scale and not a translation table that could
// disagree with it. A day outside that vocabulary is a submission this transport cannot read and is
// refused with its own sentence — never dropped, because a dropped window would be saved as a week the
// person never declared.
const (
	scheduleOpenPrefix  = "abre_"
	scheduleClosePrefix = "cierra_"
)

// minScheduleSlotsPerDay is how many windows a day's row offers before the document has to grow: the
// usual day has one (a morning or an afternoon block), and a row that offered only what is stored would
// leave the person nowhere to add the second.
const minScheduleSlotsPerDay = 3

// The copy of the THREE families of answer this transport owns, and of the one selection notice: the
// form it could not read, and the account a request named that the team read did not offer.
//
// Every schedule rule — a window that ends before it starts, two windows that touch, a date that does
// not exist, an `extra` that covers a whole day, the role itself — is the use case's sentence, and
// restating one here would be the second owner the panel forbids.
const (
	// msgScheduleSlotInvalid: the submission names a day or a slot the document does not have.
	msgScheduleSlotInvalid = "el formulario de horarios nombra un día o un tramo que esta página no tiene: volvé a enviarlo con sus propios campos."

	// msgScheduleClockInvalid: a cell that is not a clock. The value never becomes a minute, so no use
	// case rule was skipped; the RANGE of the clock is still the domain's, which is why 07:00–06:00
	// travels and is refused by its own sentence.
	msgScheduleClockInvalid = "las horas del horario se escriben como HH:MM, por ejemplo 09:30: revisá las que tipeaste."

	// msgScheduleWindowIncomplete: one end of a window without the other. Guessing — closing at the end
	// of the day, or dropping the half — would store a week nobody declared.
	msgScheduleWindowIncomplete = "un tramo del horario tiene una sola punta: si abrís una ventana, cerrala; si ese tramo no se usa, dejá las dos horas vacías."

	// msgSchedulesStaffNotBookable is the honest answer of a request that named an account the team read
	// does not offer as bookable: the page shows a calendar, and it must not show one for an account a
	// hand-written id invented.
	msgSchedulesStaffNotBookable = "esa cuenta no está entre el staff agendable del negocio: abajo ves a otra persona. elegí a quién querés configurarle los horarios."
)

// The four ports of the schedules screen: the week's read, the week's write and the two exception
// writes. All four are answered by the SAME usecase.ScheduleAdmin the MCP tools of RF10 already use —
// a second instance would be a second wiring of one set of ports and of one permission rule.
type (
	// StaffScheduleReader is RF10's calendar read: the week and the exceptions of one bookable account.
	// *usecase.ScheduleAdmin satisfies it.
	StaffScheduleReader interface {
		ListSchedule(ctx context.Context, caller auth.Caller, staffID string) (usecase.StaffSchedule, error)
	}

	// StaffScheduleSetter is RF10's whole-week save: the payload is validated as a week before anything
	// is written, and the answer is the calendar read back. *usecase.ScheduleAdmin satisfies it.
	StaffScheduleSetter interface {
		SetSchedule(ctx context.Context, caller auth.Caller, request usecase.SetScheduleRequest) (usecase.StaffSchedule, error)
	}

	// StaffScheduleExceptionAdder adds one exception in either direction. The vocabulary, the dates and
	// the window are the use case's rules. *usecase.ScheduleAdmin satisfies it.
	StaffScheduleExceptionAdder interface {
		AddException(ctx context.Context, caller auth.Caller, request usecase.AddExceptionRequest) (domain.HoursException, error)
	}

	// StaffScheduleExceptionRemover removes one exception of one account. The account travels with the
	// id because the port's own rule is that an id from another staff member's calendar must not be
	// removable by naming it. *usecase.ScheduleAdmin satisfies it.
	StaffScheduleExceptionRemover interface {
		RemoveException(ctx context.Context, caller auth.Caller, staffID, exceptionID string) error
	}
)

// schedulesView is everything the schedules document renders. It is built by the handler and read by
// the template, and it carries no container and no use case.
type schedulesView struct {
	// Staff are the bookable accounts the page offers, each one with the link that reads its calendar.
	Staff []scheduleStaffOption

	// Selected is the account whose calendar is rendered and SelectedName the name a person reads for
	// it — never the UUID, which is only the hidden field of every form.
	Selected     string
	SelectedName string

	// Buffer is the stored buffer as the page reads it, taken from the team read — the row the page
	// already loads to render the chooser — so the label does not depend on the calendar read
	// succeeding. That row carries the column as a *int, so the NULL ("no buffer configured") stays
	// distinguishable from an explicit 0; the calendar carrier answers the same pair now
	// (usecase.StaffSchedule.HasBuffer), and the two agree because both read the same column. The
	// value is edited on the team screen, and this page says so.
	Buffer string

	// Days are the seven days of the week with the windows each one has. Every day is present, because
	// a week the business never configured is a week with no windows and not a missing day.
	Days []scheduleDay

	// Exceptions are the exceptions in both directions, in the read's own order.
	Exceptions []scheduleExceptionRow

	// Exception is the form's state: the defaults on a first paint, or exactly what the person
	// submitted when the use case refused it.
	Exception scheduleExceptionForm

	// HasStaff reports that the page found a bookable account to work on. False means the document has
	// no form at all — there is no calendar to edit — and it says why.
	HasStaff bool

	// Notice is the sentence of a read the use case refused, or of a request that named an account the
	// team read does not offer. Empty when there is nothing to say.
	Notice string
}

// scheduleStaffOption is one account the page offers to configure.
type scheduleStaffOption struct {
	// ID is the internal UUID. It travels in the link and in the hidden fields, and it is never
	// rendered as text.
	ID string

	// Name is the human-facing name, with the address as the fallback identity of a row that carries
	// none — the team screen's own rule.
	Name string

	// URL reads this account's calendar without a script: a GET of the same page naming the account.
	URL string
}

// scheduleDay is one day of the week and the windows it offers.
type scheduleDay struct {
	// Weekday is the domain's numbering (0 = domingo … 6 = sábado).
	Weekday int

	// Name is the Spanish label of that day, the one the person reads.
	Name string

	// Slots are the window cells, in slot order. Every slot is rendered, including the empty ones: they
	// are where a new window is typed.
	Slots []scheduleSlot
}

// scheduleSlot is one pair of cells: when a window opens and when it closes.
type scheduleSlot struct {
	// OpenField and CloseField are the names this pair posts, and OpenID and CloseID the ids its labels
	// point at. They are composed here so the template never builds a field name.
	OpenField  string
	CloseField string
	OpenID     string
	CloseID    string

	// OpenValue and CloseValue are the values the cells carry: the stored window as HH:MM, or the
	// submission's own text when a save was refused.
	OpenValue  string
	CloseValue string
}

// scheduleExceptionRow is one exception of the list.
type scheduleExceptionRow struct {
	// ID is the hidden field the removal posts.
	ID string

	// Kind is the direction in the page's words, Dates the calendar range and Window the hours — or the
	// whole day, which only a block may be.
	Kind   string
	Dates  string
	Window string
}

// scheduleExceptionForm is the exception form's state. Every field is the page's TEXT, so a typo is
// echoed back exactly as it was typed instead of being dropped by a parse.
type scheduleExceptionForm struct {
	Kind  string
	From  string
	To    string
	Start string
	End   string
}

// scheduleDraft is what a submission carries back to the document when its action is refused: the
// account it named, the week it typed (or nil when the request never submitted one) and the exception
// form's values. It is the echo, not the store: what the page shows for the rows that were NOT
// submitted is still the read's.
type scheduleDraft struct {
	Requested string
	Week      []domain.ScheduleEntry
	Exception scheduleExceptionForm
}

// handleSettingsSchedules answers the screen's ONE route, and the METHOD decides which half runs: POST
// is the dispatcher, GET is the document.
//
// The method is checked inside the handler and never as two mux patterns, and the refusal names both
// methods: a PUT or a DELETE is answered with `Allow: POST, GET`, not with the half of the route a
// pattern happened to match.
func (h *Handler) handleSettingsSchedules(w http.ResponseWriter, r *http.Request, session sessionState) {
	if r.Method == http.MethodPost {
		h.handleScheduleAction(w, r, session)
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
	//     staff member, a client or an account that may no longer act answers the login, because there
	//     is nothing to tell apart for the person — and no use case is called, because a refused page
	//     has nothing to read;
	//  3. the calendar, which is showSchedules.
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller de los horarios: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	// CanManageWorkflows is owner and admin, and it answers false for an unrecognized role: the gate
	// fails closed. What a mutation is allowed to contain, and who may run it, is the use case's — this
	// gate only decides who may see the screen.
	if !ok || !caller.Role.CanManageWorkflows() {
		redirectToLogin(w, r)
		return
	}

	h.showSchedules(w, r, caller, &scheduleDraft{
		Requested: strings.TrimSpace(r.URL.Query().Get(formScheduleStaff)),
		Exception: scheduleExceptionDefaults(),
	}, "")
}

// handleScheduleAction answers POST /settings/horarios. It is a DISPATCHER: the form's hidden `accion`
// field says which of the page's submissions it is.
//
// The prologue is the board's POST prologue, reused rather than copied (beginBoardAction): the session
// first, because "sin sesión → 303 /login" holds for every POST of the panel; the double-submit token
// second, BEFORE any use case, so a request without it cannot read, write or disclose anything; the
// caller last, whose role the rows answer.
//
// A submission that names no action — or one this route does not have — is a malformed submission, not a
// method problem: the verb is the one the route accepts, so it answers this same document with the
// panel's sentence and executes nothing (the catalog's, the areas' and the team's rule, advisory R2-001
// of review-7b3bf86d7f351168).
func (h *Handler) handleScheduleAction(w http.ResponseWriter, r *http.Request, session sessionState) {
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}

	draft := &scheduleDraft{
		Requested: strings.TrimSpace(r.PostForm.Get(formScheduleStaff)),
		Exception: scheduleExceptionFromForm(r.PostForm),
	}
	switch strings.TrimSpace(r.PostForm.Get(formScheduleAction)) {
	case actionSaveWeek:
		h.saveScheduleWeek(w, r, caller, draft)
	case actionAddScheduleException:
		h.addScheduleException(w, r, caller, draft)
	case actionRemoveScheduleException:
		h.removeScheduleException(w, r, caller, draft)
	default:
		h.showSchedules(w, r, caller, draft, msgUnknownAction)
	}
}

// saveScheduleWeek maps the week's cells onto usecase.SetScheduleRequest and lets the use case decide:
// the transport reads, the use case validates the week as a week and writes it in one transaction, and
// the answer becomes a status.
//
// A week the form could not be read from is this transport's refusal and it keeps every cell the person
// typed; a week the use case refuses keeps them too, because the echo travels in the draft. Nothing
// reaches the store in either case: the use case validates the whole payload before it writes.
func (h *Handler) saveScheduleWeek(w http.ResponseWriter, r *http.Request, caller auth.Caller, draft *scheduleDraft) {
	entries, refusal := scheduleWeekFromForm(r.PostForm)
	draft.Week = entries
	if refusal != "" {
		h.showSchedules(w, r, caller, draft, refusal)
		return
	}

	if _, err := h.deps.Settings.ScheduleSet.SetSchedule(r.Context(), caller, usecase.SetScheduleRequest{
		StaffID: draft.Requested,
		Entries: entries,
		// nil is the use case's "leave the buffer as it is": the buffer is configured on the team
		// screen, and a calendar save must not reset a number this form does not own.
		BufferMin: nil,
	}); err != nil {
		h.scheduleActionError(w, r, caller, draft, err)
		return
	}
	h.schedulesSaved(w, r, caller, draft.Requested)
}

// addScheduleException maps the exception form onto usecase.AddExceptionRequest and lets the use case
// decide. The dates cross VERBATIM — the use case trims and validates them — and the two clock cells
// become the optional window, with both empty meaning the whole day (which only a block may be).
func (h *Handler) addScheduleException(w http.ResponseWriter, r *http.Request, caller auth.Caller, draft *scheduleDraft) {
	request, blocker := scheduleExceptionRequest(r.PostForm, draft.Requested)
	if blocker != "" {
		h.showSchedules(w, r, caller, draft, blocker)
		return
	}

	if _, err := h.deps.Settings.ScheduleExceptionAdd.AddException(r.Context(), caller, request); err != nil {
		h.scheduleActionError(w, r, caller, draft, err)
		return
	}
	h.schedulesSaved(w, r, caller, draft.Requested)
}

// removeScheduleException removes one exception of the account the request names. The account travels
// with the id, so a hand-written submission cannot remove somebody else's row by naming it: the port
// answers the same semantic refusal as an id that does not exist.
func (h *Handler) removeScheduleException(w http.ResponseWriter, r *http.Request, caller auth.Caller, draft *scheduleDraft) {
	exceptionID := strings.TrimSpace(r.PostForm.Get(formScheduleExceptionID))
	if err := h.deps.Settings.ScheduleExceptionRemove.RemoveException(
		r.Context(), caller, draft.Requested, exceptionID); err != nil {
		h.scheduleActionError(w, r, caller, draft, err)
		return
	}
	h.schedulesSaved(w, r, caller, draft.Requested)
}

// showSchedules reads the team, resolves the account to work on, reads its calendar and renders the
// document. Every path that answers the page comes through here — the GET, a refused action and a
// malformed submission — so the rows a person sees are always the store's, never an echo of the
// submission.
//
// alert is the sentence THIS request produced: the use case's rejection or the refusal of a form this
// transport could not read. It is never set by the GET, whose sentence comes from the cookie.
func (h *Handler) showSchedules(w http.ResponseWriter, r *http.Request, caller auth.Caller, draft *scheduleDraft, alert string) {
	view := schedulesView{Exception: draft.Exception}

	// The account is chosen from the team read and never from a typed id: this is the S3a read the staff
	// screen already renders, filtered to the accounts that can carry a calendar.
	team, err := h.deps.Settings.InternalAccounts.List(r.Context(), caller)
	if err != nil {
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			// A broken store is the panel's one 500: an empty list dressed as "no hay staff agendable"
			// would be a different and false answer (S-C2's rule).
			log.Printf("panel: no se pudieron leer las cuentas para los horarios: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		view.Notice = semantic.Message()
		h.renderSchedulesPage(w, r, &view, alert)
		return
	}

	bookable := scheduleBookableAccounts(team.Accounts)
	view.Staff = scheduleStaffOptions(bookable)
	selected, found := schedulePickAccount(bookable, draft.Requested)
	view.Selected, view.HasStaff = selected.ID, found
	view.SelectedName = scheduleAccountName(selected)
	view.Buffer = scheduleBufferLabel(selected.BufferMinutes)
	if draft.Requested != "" && draft.Requested != view.Selected && view.Notice == "" {
		// The request named an account this page does not offer. The calendar below is another person's,
		// and the document says so instead of silently answering a different question.
		view.Notice = msgSchedulesStaffNotBookable
	}

	if view.HasStaff {
		schedule, err := h.deps.Settings.ScheduleRead.ListSchedule(r.Context(), caller, view.Selected)
		if err != nil {
			var semantic *domain.SemanticError
			if !errors.As(err, &semantic) {
				log.Printf("panel: no se pudo leer el horario del staff: %v", err)
				h.renderError(w, http.StatusInternalServerError, msgInternal)
				return
			}
			if view.Notice == "" {
				view.Notice = semantic.Message()
			}
		} else {
			view.Exceptions = scheduleExceptionRows(schedule.Exceptions)
			// A refused week save shows the week the person TYPED: the read's rows are the store's,
			// and echoing them would hide the very values the sentence above is about. A nil
			// draft.Week is every other request, the GET included.
			week := schedule.Entries
			if draft.Week != nil {
				week = draft.Week
			}
			view.Days = scheduleDays(week)
		}
	}

	h.renderSchedulesPage(w, r, &view, alert)
}

// renderSchedulesPage writes the document: the flash of a previous load and the sentence of this one,
// both decided BEFORE the body — a Set-Cookie after WriteHeader is ignored, and the deletion of a flash
// must travel with the very body that shows it (B5).
func (h *Handler) renderSchedulesPage(w http.ResponseWriter, r *http.Request, view *schedulesView, alert string) {
	flash := h.schedulesFlash(w, r, view, alert)

	// The token is minted after the reads and before the body: every form of this document repeats it,
	// and a Set-Cookie written after WriteHeader is ignored.
	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		log.Printf("panel: no se pudo emitir el token CSRF de los horarios: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, http.StatusOK, templateSettingsSchedules, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
		Flash:      flash,
		Alert:      alert,
		Schedules:  view,
	})
}

// schedulesFlash answers the sentence a PREVIOUS load parked, and only when the page has nothing of its
// own to say: an alert belongs to this request and a notice to a read this request ran, while the flash
// belongs to the load before, so the two never share the document. A refused read does not consume it
// either (the board's rider R3-001 rule).
func (h *Handler) schedulesFlash(w http.ResponseWriter, r *http.Request, view *schedulesView, alert string) string {
	if alert != "" || view.Notice != "" {
		return ""
	}
	return h.takeFlashSentence(w, r)
}

// schedulesSaved is the shape of a write: the confirmation travels as an opaque token and the browser is
// sent back to the SAME account's calendar (Post/Redirect/Get), so a reload never repeats it and the
// person keeps their place instead of landing on whoever the read answers first.
//
// A store that cannot mint the token does NOT lose the confirmation (the rider the board, the editor, the
// catalog, the areas and the team already follow): it is rendered on the document this request answers
// instead.
func (h *Handler) schedulesSaved(w http.ResponseWriter, r *http.Request, caller auth.Caller, staffID string) {
	location := scheduleLocation(staffID)
	if h.setFlashText(w, r, msgOperationDone) {
		seeOther(w, r, location)
		return
	}
	h.showSchedules(w, r, caller, &scheduleDraft{
		Requested: staffID,
		Exception: scheduleExceptionDefaults(),
	}, msgOperationDone)
}

// scheduleActionError maps a failed action onto this page's answer. A *domain.SemanticError is the
// business answer and becomes the page's alert with the sentence the use case wrote — never a copy of it
// here — and the values the person submitted come back with it. Anything else is the store failing: the
// panel's generic 500, never a redirect that would disguise it.
func (h *Handler) scheduleActionError(w http.ResponseWriter, r *http.Request, caller auth.Caller, draft *scheduleDraft, err error) {
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		// Nothing was written: the use case validates the whole payload before it persists.
		h.showSchedules(w, r, caller, draft, semantic.Message())
		return
	}
	log.Printf("panel: la escritura sobre los horarios falló: %v", err)
	h.renderError(w, http.StatusInternalServerError, msgInternal)
}

// --- the week's cells ------------------------------------------------------

// scheduleWeekFromForm reads the submitted cells into the week's entries, and answers the sentence of a
// form this transport could not read.
//
// Three decisions worth keeping:
//
//   - the cells are visited in a SORTED order of field name, so a submission with two unreadable values
//     always produces the same sentence instead of whichever the map happened to yield first;
//   - an unreadable day or slot is a REFUSAL and not a skip: dropping it would save a week that silently
//     lacks a window the person typed. The same is true of a half-written pair;
//   - the entries it COULD read are returned WITH the refusal, and reading continues past a bad cell, so
//     the document echoes the whole week the person typed: a typo in one window must not erase the other
//     six days, and stopping at the first error would erase the ones after it.
func scheduleWeekFromForm(form url.Values) ([]domain.ScheduleEntry, string) {
	entries := make([]domain.ScheduleEntry, 0, len(form))
	keys := make([]string, 0, len(form))
	for key := range form {
		if strings.HasPrefix(key, scheduleOpenPrefix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)

	refusal := ""
	for _, key := range keys {
		suffix := strings.TrimPrefix(key, scheduleOpenPrefix)
		weekday, slot, ok := scheduleSlotOf(suffix)
		if !ok || weekday < 0 || weekday > 6 || slot < 0 {
			refusal = firstRefusal(refusal, msgScheduleSlotInvalid)
			continue
		}

		openMin, openSet, problem := scheduleClockField(form.Get(key))
		if problem != "" {
			refusal = firstRefusal(refusal, problem)
			continue
		}
		closeMin, closeSet, problem := scheduleClockField(form.Get(scheduleClosePrefix + suffix))
		if problem != "" {
			refusal = firstRefusal(refusal, problem)
			continue
		}
		switch {
		case !openSet && !closeSet:
			// An empty pair is an unused slot: that is what a day with no second window looks like.
			continue
		case openSet != closeSet:
			refusal = firstRefusal(refusal, msgScheduleWindowIncomplete)
			continue
		}
		entries = append(entries, domain.ScheduleEntry{Weekday: weekday, StartMin: openMin, EndMin: closeMin})
	}
	return entries, refusal
}

// firstRefusal keeps the FIRST sentence of a submission with more than one unreadable cell, so the
// document says one thing: the feed is a page, not a list of complaints.
func firstRefusal(current, found string) string {
	if current != "" {
		return current
	}
	return found
}

// scheduleSlotOf reads the `<día>_<tramo>` suffix of a week cell. Both halves are numbers: the day in the
// domain's numbering and the slot the document chose.
func scheduleSlotOf(suffix string) (weekday, slot int, ok bool) {
	parts := strings.Split(suffix, "_")
	if len(parts) != 2 {
		return 0, 0, false
	}
	day, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	index, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, false
	}
	return day, index, true
}

// scheduleClockField reads one clock cell as minutes since midnight.
//
// Empty is "not stated" (the caller decides what the pair means); anything that is not a clock is the
// transport's refusal, because the carrier has no way to express a typo. The VALUE crosses as minutes
// without clamping: 07:00–06:00 and 25:00 are read and then refused by domain.ScheduleEntry.Validate,
// whose sentences are the business's. Only the minute half is bounded here — 10:75 is not a clock, and
// turning it into 11:15 would be normalizing a value the person did not write.
func scheduleClockField(raw string) (int, bool, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, false, ""
	}
	parts := strings.Split(value, ":")
	if len(parts) != 2 {
		return 0, false, msgScheduleClockInvalid
	}
	hours, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, false, msgScheduleClockInvalid
	}
	minutes, err := strconv.Atoi(parts[1])
	if err != nil || minutes < 0 || minutes > 59 {
		return 0, false, msgScheduleClockInvalid
	}
	return hours*60 + minutes, true, ""
}

// --- the exceptions --------------------------------------------------------

// scheduleExceptionDefaults is the exception form on a fresh paint: a block, because it is the direction
// a business declares most often, with every other cell empty.
func scheduleExceptionDefaults() scheduleExceptionForm {
	return scheduleExceptionForm{Kind: string(domain.ExceptionBlock)}
}

// scheduleExceptionFromForm reads the form's values verbatim. It applies no rule: this is the page's
// echo, not the carrier.
func scheduleExceptionFromForm(form url.Values) scheduleExceptionForm {
	return scheduleExceptionForm{
		Kind:  form.Get(formScheduleExceptionKind),
		From:  form.Get(formScheduleExceptionFrom),
		To:    form.Get(formScheduleExceptionTo),
		Start: form.Get(formScheduleExceptionOpen),
		End:   form.Get(formScheduleExceptionShut),
	}
}

// scheduleExceptionRequest maps the exception form onto the use case's carrier. The dates and the
// direction cross VERBATIM — the use case trims and validates them, and its sentence names the field it
// refused — while the two optional clocks become the window, with both empty meaning the whole day.
//
// The second answer is this transport's own refusal, empty when the form could be read: it exists only
// for a clock cell that is not a clock.
func scheduleExceptionRequest(form url.Values, staffID string) (usecase.AddExceptionRequest, string) {
	start, startSet, refusal := scheduleClockField(form.Get(formScheduleExceptionOpen))
	if refusal != "" {
		return usecase.AddExceptionRequest{}, refusal
	}
	end, endSet, refusal := scheduleClockField(form.Get(formScheduleExceptionShut))
	if refusal != "" {
		return usecase.AddExceptionRequest{}, refusal
	}

	request := usecase.AddExceptionRequest{
		StaffID:   staffID,
		Kind:      domain.ExceptionKind(form.Get(formScheduleExceptionKind)),
		StartDate: form.Get(formScheduleExceptionFrom),
		EndDate:   form.Get(formScheduleExceptionTo),
	}
	// One end without the other is not a window the domain can phrase better: it is a form the transport
	// could not read. The same sentence the week uses says it, because it is the same mistake.
	if startSet != endSet {
		return usecase.AddExceptionRequest{}, msgScheduleWindowIncomplete
	}
	if startSet {
		request.StartMin, request.EndMin = &start, &end
	}
	return request, ""
}

// --- rendering helpers -----------------------------------------------------

// scheduleBookableAccounts filters the team read to the accounts that can carry a calendar: bookable and
// active, which is the pair BookableStaffDirectory documents as the meaning of "bookable staff". The
// filter is the SELECTION's, not a rule: the use case re-proves the same fact when it writes.
func scheduleBookableAccounts(accounts []domain.InternalAccount) []domain.InternalAccount {
	bookable := make([]domain.InternalAccount, 0, len(accounts))
	for _, account := range accounts {
		if account.IsBookable && account.IsActive {
			bookable = append(bookable, account)
		}
	}
	return bookable
}

// scheduleStaffOptions renders the chooser. Each option links to the same page naming the account, so
// switching people needs no script and no second route.
func scheduleStaffOptions(accounts []domain.InternalAccount) []scheduleStaffOption {
	options := make([]scheduleStaffOption, 0, len(accounts))
	for _, account := range accounts {
		options = append(options, scheduleStaffOption{
			ID:   account.ID,
			Name: scheduleAccountName(account),
			URL:  scheduleLocation(account.ID),
		})
	}
	return options
}

// scheduleAccountName is the team screen's own rule for naming a row: the display name, and the address
// as the fallback identity — never the UUID.
func scheduleAccountName(account domain.InternalAccount) string {
	if name := strings.TrimSpace(account.DisplayName); name != "" {
		return name
	}
	return account.Email
}

// schedulePickAccount resolves the account the calendar belongs to: the one the request named when the
// team read offers it, and otherwise the first bookable account. found=false means there is nobody to
// configure, and the document then has no calendar at all.
func schedulePickAccount(accounts []domain.InternalAccount, requested string) (domain.InternalAccount, bool) {
	if len(accounts) == 0 {
		return domain.InternalAccount{}, false
	}
	for _, account := range accounts {
		if requested != "" && account.ID == requested {
			return account, true
		}
	}
	return accounts[0], true
}

// scheduleDays renders the seven days of the week with their windows.
//
// The number of cells per day grows with the stored week: a day with three windows keeps one more empty
// cell below them, because a row that offered only what is stored would leave the person nowhere to add
// the next one — and the save REPLACES the whole week, so a truncated row would silently delete it.
func scheduleDays(entries []domain.ScheduleEntry) []scheduleDay {
	perDay := minScheduleSlotsPerDay
	for weekday := 0; weekday < 7; weekday++ {
		if count := scheduleEntriesOfDay(entries, weekday) + 1; count > perDay {
			perDay = count
		}
	}

	days := make([]scheduleDay, 0, 7)
	for weekday := 0; weekday < 7; weekday++ {
		slots := make([]scheduleSlot, 0, perDay)
		windows := scheduleEntriesOnDay(entries, weekday)
		for index := 0; index < perDay; index++ {
			suffix := strconv.Itoa(weekday) + "_" + strconv.Itoa(index+1)
			slot := scheduleSlot{
				OpenField:  scheduleOpenPrefix + suffix,
				CloseField: scheduleClosePrefix + suffix,
				OpenID:     "horario-" + strconv.Itoa(weekday) + "-" + strconv.Itoa(index+1) + "-abre",
				CloseID:    "horario-" + strconv.Itoa(weekday) + "-" + strconv.Itoa(index+1) + "-cierra",
			}
			if index < len(windows) {
				slot.OpenValue = scheduleClockLabel(windows[index].StartMin)
				slot.CloseValue = scheduleClockLabel(windows[index].EndMin)
			}
			slots = append(slots, slot)
		}
		days = append(days, scheduleDay{Weekday: weekday, Name: scheduleWeekdayName(weekday), Slots: slots})
	}
	return days
}

// scheduleEntriesOfDay counts the windows of one day.
func scheduleEntriesOfDay(entries []domain.ScheduleEntry, weekday int) int {
	count := 0
	for _, entry := range entries {
		if entry.Weekday == weekday {
			count++
		}
	}
	return count
}

// scheduleEntriesOnDay returns the windows of one day in the order they were given: the use case reads
// the week back sorted by (weekday, start), and the draft of a refused save keeps the submission's order,
// which is the order the person typed their cells in.
func scheduleEntriesOnDay(entries []domain.ScheduleEntry, weekday int) []domain.ScheduleEntry {
	windows := make([]domain.ScheduleEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.Weekday == weekday {
			windows = append(windows, entry)
		}
	}
	return windows
}

// scheduleExceptionRows maps the read's exceptions onto the list, in the read's own order.
func scheduleExceptionRows(exceptions []domain.HoursException) []scheduleExceptionRow {
	rows := make([]scheduleExceptionRow, 0, len(exceptions))
	for _, exception := range exceptions {
		rows = append(rows, scheduleExceptionRow{
			ID:     exception.ID,
			Kind:   exception.Kind.Label(),
			Dates:  scheduleExceptionDates(exception),
			Window: scheduleExceptionWindow(exception),
		})
	}
	return rows
}

// scheduleExceptionDates reads the calendar range: one date when the exception covers one day, and the
// two ends when it covers a holiday or a season.
func scheduleExceptionDates(exception domain.HoursException) string {
	if exception.StartDate == exception.EndDate {
		return exception.StartDate
	}
	return "del " + exception.StartDate + " al " + exception.EndDate
}

// scheduleExceptionWindow reads the hours of an exception: the window it names, or the whole day when it
// names none — which the schema allows for a block alone.
func scheduleExceptionWindow(exception domain.HoursException) string {
	if exception.StartMin == nil || exception.EndMin == nil {
		return "todo el día"
	}
	return scheduleClockLabel(*exception.StartMin) + "–" + scheduleClockLabel(*exception.EndMin)
}

// scheduleWeekdayName names a weekday in the Owner's vocabulary. The numbering is the domain's
// (0 = domingo … 6 = sábado), so this map is a LABEL and never a second scale.
func scheduleWeekdayName(weekday int) string {
	switch weekday {
	case 0:
		return "domingo"
	case 1:
		return "lunes"
	case 2:
		return "martes"
	case 3:
		return "miércoles"
	case 4:
		return "jueves"
	case 5:
		return "viernes"
	case 6:
		return "sábado"
	}
	return "día " + strconv.Itoa(weekday)
}

// scheduleClockLabel renders minutes since midnight as HH:MM. Minute 1440 is "24:00", the way the domain
// documents the exclusive upper bound of a day.
func scheduleClockLabel(minutes int) string {
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

// scheduleBufferLabel reads the stored buffer the way the team screen reads it: the NULL of the column
// ("no buffer configured") says a different thing from an explicit 0, and the page keeps them apart.
func scheduleBufferLabel(minutes *int) string {
	if minutes == nil {
		return "sin buffer configurado"
	}
	return strconv.Itoa(*minutes) + " min"
}

// scheduleLocation is the calendar of one account: the link of the chooser and the target of the
// redirect after a write. The id is user data only in the sense that the request carried it, so it
// travels escaped in the query.
func scheduleLocation(staffID string) string {
	if staffID == "" {
		return pathSettingsSchedules
	}
	query := url.Values{}
	query.Set(formScheduleStaff, staffID)
	return pathSettingsSchedules + "?" + query.Encode()
}

// --- the business profile (T6 S5, RF16) ------------------------------------
//
// The screen is `/settings/perfil`: the business's public face and the loyalty threshold, edited in
// SECTIONS (odd/tasks/internal-panel.md L36: "el perfil se edita por secciones (datos, canales,
// dirección, fidelización) para que un rechazo no arrastre el resto").
//
// The boundaries that shape it, each one easy to move by accident:
//
//   - Nothing here decides a profile rule. The required name, the e-mail and link shapes, the folded
//     network keys, the coordinate pair and its ranges, the threshold's bound and the Owner-only write
//     rule all live in usecase.BusinessProfileAdmin, which re-asserts them. This file maps a form to the
//     section's dto, an answer to a status, and a `*domain.SemanticError` to the sentence the page shows.
//
//   - The page is Owner and Admin, and the OWNER is the one whose forms are drawn: PRD §4.1 gives the
//     Owner "configurar el negocio completo (perfil, catálogo, áreas, workflows)" (PRD:331) and gives the
//     Admin the operation of the business (PRD:330), without the profile. CanEdit decides how the
//     document is DRAWN and authorizes nothing: an admin submission still reaches the use case and reads
//     its refusal.
//
//   - A SECTION is a submission of its own. It carries three consequences: a refusal re-renders the
//     typed values of THAT section and shows the other two from the store, the store writes only that
//     section's columns (domain.BusinessProfileStore documents why that is the safe shape), and the
//     POST/Redirect/Get after a save keeps a reload from repeating it.
//
//   - The two things this transport parses and the use case cannot: a coordinate is TEXT in the form and
//     becomes a number here (with its own sentence, because "not a number" is not a business rule), and
//     the threshold's digits become an integer. Everything else crosses verbatim.

// pathSettingsProfile is the screen's single route: GET answers the three sections, POST saves ONE of
// them. The method is decided inside the handler, as on every other settings route, because a refusal
// must be a Spanish document that names both methods.
const pathSettingsProfile = "/settings/perfil"

// The hidden field that makes the route a dispatcher and the three actions it has: one per section, and
// the value IS the section's name, so a submission says which of the three forms it is.
const (
	formProfileAction = "accion"

	// actionSaveIdentity is the identity-and-channels section: the one that creates the profile row.
	actionSaveIdentity = "identidad"

	// actionSaveAddress is the address section: the place, its optional coordinates and the map link.
	actionSaveAddress = "direccion"

	// actionSaveLoyalty is the loyalty section: RF12's inactivity threshold and RF23's lead follow-up
	// one.
	actionSaveLoyalty = "fidelidad"
)

// The fields the three sections post. The identity ones are named in the panel's Spanish vocabulary
// (there is no DTO wire shape for a form, the same as the areas and the schedules); the coordinate and
// threshold fields are TEXT because that is what a browser sends, and the transport is what reads them.
const (
	formProfileName           = "nombre"
	formProfileDescription    = "detalle"
	formProfilePhone          = "telefono"
	formProfileEmail          = "email"
	formProfileWebsite        = "sitio_web"
	formProfileOnlineStore    = "tienda_online"
	formProfileLinkNetwork    = "red"
	formProfileLinkURL        = "red_url"
	formProfileAddress        = "direccion"
	formProfileLat            = "lat"
	formProfileLng            = "lng"
	formProfileMapsURL        = "mapa_url"
	formProfileInactivityDays = "dias_inactividad"

	// formProfileLeadFollowupDays is the second threshold of the same section: the days after which a
	// sale ticket that went quiet earns a follow-up for its seller.
	formProfileLeadFollowupDays = "dias_seguimiento_lead"
)

// The refusals this transport owns, because they are about the FORM and not about the business: a
// coordinate whose text is not a number and a threshold whose text is not an integer (one sentence per
// threshold, so the person knows which field to fix). Every rule about the VALUE (the ranges, the pair,
// `> 0`) is the use case's sentence and is not restated here.
const (
	msgProfileLatitudeInvalid  = "la latitud tiene que ser un número decimal con punto, por ejemplo -34.6037."
	msgProfileLongitudeInvalid = "la longitud tiene que ser un número decimal con punto, por ejemplo -58.3816."
	msgProfileDaysInvalid      = "el umbral de inactividad tiene que ser un número entero de días, sin decimales."

	msgProfileLeadFollowupDaysInvalid = "el umbral de seguimiento de leads tiene que ser un número entero de días, sin decimales."
)

// profileView is everything the profile document renders. It is built by the handler and read by the
// template, and it carries no container and no use case.
//
// The three forms hold the page's TEXT for their section: the store's values on the first paint, or
// exactly what the person typed when THAT section was refused. The one that was refused is replaced and
// the other two keep the store's values — that is how a rejection does not drag the rest with it.
type profileView struct {
	// Configured reports whether the business_profile row exists. False means the identity section is
	// the one that creates it, and the document says so instead of presenting empty fields as stored
	// values.
	Configured bool

	// CanEdit reports that the document renders the Owner's forms. It authorizes NOTHING: it is how the
	// page is drawn, and every write is refused by the use case in its own sentence.
	CanEdit bool

	// Notice is the sentence of a read the use case refused, rendered above the sections. Empty when
	// there is nothing to say.
	Notice string

	Identity profileIdentityForm
	Address  profileAddressForm
	Loyalty  profileLoyaltyForm
}

// profileIdentityForm is the identity-and-channels section's state: the seven texts and the social rows,
// all of them the page's text so a typo is echoed back exactly as it was typed.
type profileIdentityForm struct {
	Name           string
	Description    string
	Phone          string
	Email          string
	WebsiteURL     string
	OnlineStoreURL string

	// Links are the social rows. The stored ones come first (ordered by network, the read's order) and
	// the page always keeps ONE empty row at the end, so a new network can be added without a script.
	Links []profileLinkForm
}

// profileLinkForm is one social row: the network's name and its URL, as the input shows them.
type profileLinkForm struct {
	Network string
	URL     string
}

// profileAddressForm is the address section's state. Lat and Lng are the digits the person typed (or the
// stored number rendered back), and empty is "no coordinates": the pair rule is the use case's.
type profileAddressForm struct {
	Address string
	Lat     string
	Lng     string
	MapsURL string
}

// profileLoyaltyForm is the loyalty section's state: each threshold's digits, or empty for "no reminder
// configured" — the column's NULL.
type profileLoyaltyForm struct {
	InactivityDays   string
	LeadFollowupDays string
}

// profileDraft is the section a submission typed, on its way back into the document after a refusal. A
// nil field is a section this request did not touch, and the page shows it from the store: that is the
// whole mechanism behind "a rejection does not drag the rest with it".
type profileDraft struct {
	Identity *profileIdentityForm
	Address  *profileAddressForm
	Loyalty  *profileLoyaltyForm
}

// handleSettingsProfile answers the screen's ONE route, and the METHOD decides which half runs: POST is
// the section dispatcher, GET is the document.
//
// The method is checked inside the handler and never as two mux patterns, and the refusal names both
// methods: a PUT or a DELETE is answered with `Allow: POST, GET`.
func (h *Handler) handleSettingsProfile(w http.ResponseWriter, r *http.Request, session sessionState) {
	if r.Method == http.MethodPost {
		h.handleProfileAction(w, r, session)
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
	//     staff member, a client or an account that may no longer act answers the login, because there
	//     is nothing to tell apart for the person — and no use case is called, because a refused page
	//     has nothing to read;
	//  3. the read, which is showProfile.
	if !session.Active {
		redirectToLogin(w, r)
		return
	}

	caller, ok, err := h.panelCaller(r.Context(), session)
	if err != nil {
		log.Printf("panel: no se pudo resolver el caller del perfil: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}
	// CanManageWorkflows is owner and admin, and it answers false for an unrecognized role: the gate
	// fails closed. Who may WRITE, and what a section may contain, is the use case's — this gate only
	// decides who may see the screen.
	if !ok || !caller.Role.CanManageWorkflows() {
		redirectToLogin(w, r)
		return
	}

	h.showProfile(w, r, caller, profileDraft{}, "")
}

// showProfile reads the profile and renders the document. Every path that answers the page comes through
// here — the GET, a refused section and a malformed submission — so the sections a person sees are the
// store's, except the one this request typed.
//
// alert is the sentence THIS request produced: the use case's rejection, or the refusal of a form this
// transport could not read. It is never set by the GET, whose sentence comes from the cookie.
func (h *Handler) showProfile(w http.ResponseWriter, r *http.Request, caller auth.Caller, draft profileDraft, alert string) {
	view := profileView{}

	record, err := h.deps.Settings.ProfileRead.Read(r.Context(), caller)
	if err != nil {
		var semantic *domain.SemanticError
		if !errors.As(err, &semantic) {
			// A broken store is the panel's one 500: three empty sections dressed as "nothing configured
			// yet" would be a different and false answer (S-C2's rule).
			log.Printf("panel: no se pudo leer el perfil del negocio: %v", err)
			h.renderError(w, http.StatusInternalServerError, msgInternal)
			return
		}
		view.Notice = semantic.Message()
	} else {
		view.Configured = record.Configured
		view.Identity = profileIdentityOf(record)
		view.Address = profileAddressOf(record)
		view.Loyalty = profileLoyaltyOf(record)
	}

	// The role decides how the page is DRAWN, never what is allowed (the areas screen's shape).
	view.CanEdit = caller.Role == auth.RoleOwner

	// The typed section wins over the store's, and only that one.
	if draft.Identity != nil {
		view.Identity = *draft.Identity
	}
	if draft.Address != nil {
		view.Address = *draft.Address
	}
	if draft.Loyalty != nil {
		view.Loyalty = *draft.Loyalty
	}
	// The empty social row is part of the FORM, not of the profile: it is added after the echo so a
	// refused submission keeps the rows the person wrote and still offers one more.
	view.Identity.Links = profileWithEmptyLinkRow(view.Identity.Links)

	h.renderProfilePage(w, r, &view, alert)
}

// renderProfilePage writes the document: the flash of a previous load and the sentence of this one, both
// decided BEFORE the body — a Set-Cookie after WriteHeader is ignored, and the deletion of a flash must
// travel with the very body that shows it (B5).
func (h *Handler) renderProfilePage(w http.ResponseWriter, r *http.Request, view *profileView, alert string) {
	flash := h.profileFlash(w, r, view, alert)

	// The token is minted after the read and before the body: every form of this document repeats it,
	// and a Set-Cookie written after WriteHeader is ignored.
	csrfValue, err := h.ensureCSRF(w, r)
	if err != nil {
		log.Printf("panel: no se pudo emitir el token CSRF del perfil: %v", err)
		h.renderError(w, http.StatusInternalServerError, msgInternal)
		return
	}

	h.render(w, http.StatusOK, templateSettingsProfile, pageData{
		Stylesheet: h.stylesheetURL(),
		CSRF:       csrfValue,
		Flash:      flash,
		Alert:      alert,
		Profile:    view,
	})
}

// profileFlash answers the sentence a PREVIOUS load parked, and only when the page has nothing of its
// own to say: an alert belongs to this request and a notice to a read this request ran, while the flash
// belongs to the load before. A refused read does not consume it either (the board's rider R3-001 rule).
func (h *Handler) profileFlash(w http.ResponseWriter, r *http.Request, view *profileView, alert string) string {
	if alert != "" || view.Notice != "" {
		return ""
	}
	return h.takeFlashSentence(w, r)
}

// handleProfileAction answers POST /settings/perfil. It is a DISPATCHER: the hidden `accion` field says
// which of the three section forms sent it.
//
// The prologue is the board's POST prologue, reused rather than copied (beginBoardAction): the session
// first, the double-submit token second — BEFORE any use case, so a request without it cannot read,
// write or disclose anything — and the caller last, whose role the rows answer.
//
// There is NO Owner gate here on purpose: the write authority and its sentence are the use case's, so an
// admin who submits a section reads exactly the refusal the use case writes instead of a copy of it in
// this file.
//
// A submission that names no action — or one this route does not have — is a malformed submission and
// not a method problem: the answer is this document (200) with the panel's sentence and nothing
// executed, which is the rule every settings screen of T6 follows (advisory R2-001).
func (h *Handler) handleProfileAction(w http.ResponseWriter, r *http.Request, session sessionState) {
	caller, ok := h.beginBoardAction(w, r, session)
	if !ok {
		return
	}

	switch strings.TrimSpace(r.PostForm.Get(formProfileAction)) {
	case actionSaveIdentity:
		h.saveProfileIdentity(w, r, caller)
	case actionSaveAddress:
		h.saveProfileAddress(w, r, caller)
	case actionSaveLoyalty:
		h.saveProfileLoyalty(w, r, caller)
	default:
		// The document is read and rendered like any other: the body IS the three sections, and an empty
		// one under this sentence would claim the business has no profile.
		h.showProfile(w, r, caller, profileDraft{}, msgUnknownAction)
	}
}

// saveProfileIdentity maps the section's form onto dto.BusinessIdentityInput and lets the use case decide.
// Nothing here is parsed: every field is text, and the section's rules (including which rows are links)
// are the use case's.
func (h *Handler) saveProfileIdentity(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	typed, input := profileIdentityFromForm(r.PostForm)

	if _, err := h.deps.Settings.ProfileIdentity.SaveIdentity(r.Context(), caller, input); err != nil {
		h.profileActionError(w, r, caller, profileDraft{Identity: &typed}, err)
		return
	}
	h.profileSaved(w, r, caller)
}

// saveProfileAddress maps the address section onto dto.BusinessAddressInput. The two coordinates are the
// only fields this transport reads, and a text it cannot read is ITS refusal — with the whole section
// echoed, so the place the person typed is not lost over a typo in a digit.
func (h *Handler) saveProfileAddress(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	typed, input, refusal := profileAddressFromForm(r.PostForm)
	draft := profileDraft{Address: &typed}
	if refusal != "" {
		h.showProfile(w, r, caller, draft, refusal)
		return
	}

	if _, err := h.deps.Settings.ProfileAddress.SaveAddress(r.Context(), caller, input); err != nil {
		h.profileActionError(w, r, caller, draft, err)
		return
	}
	h.profileSaved(w, r, caller)
}

// saveProfileLoyalty maps the threshold. An empty field is nil — the column's NULL, "no reminder
// configured" — and the value's bound (the schema's `> 0`) is the use case's sentence.
func (h *Handler) saveProfileLoyalty(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	typed, input, refusal := profileLoyaltyFromForm(r.PostForm)
	draft := profileDraft{Loyalty: &typed}
	if refusal != "" {
		h.showProfile(w, r, caller, draft, refusal)
		return
	}

	if _, err := h.deps.Settings.ProfileLoyalty.SaveLoyalty(r.Context(), caller, input); err != nil {
		h.profileActionError(w, r, caller, draft, err)
		return
	}
	h.profileSaved(w, r, caller)
}

// profileSaved is the shape of a write that destroys nothing: the confirmation travels as an opaque token
// and the browser is sent back to the same page (Post/Redirect/Get), so a reload never repeats a save.
//
// A store that cannot mint the token does NOT lose the confirmation (the rider every other settings
// screen follows): it is rendered on the document this request answers instead.
func (h *Handler) profileSaved(w http.ResponseWriter, r *http.Request, caller auth.Caller) {
	if h.setFlashText(w, r, msgOperationDone) {
		seeOther(w, r, pathSettingsProfile)
		return
	}
	h.showProfile(w, r, caller, profileDraft{}, msgOperationDone)
}

// profileActionError maps a failed section onto this page's answer. A *domain.SemanticError is the
// business answer and becomes the page's alert with the sentence the use case wrote — never a copy of it
// here — and the values of THAT section come back with it. Anything else is the store failing: the
// panel's generic 500, never a redirect that would disguise it.
func (h *Handler) profileActionError(w http.ResponseWriter, r *http.Request, caller auth.Caller, draft profileDraft, err error) {
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		// Nothing was written: the use case validates the whole section before it persists.
		h.showProfile(w, r, caller, draft, semantic.Message())
		return
	}
	log.Printf("panel: la escritura sobre el perfil del negocio falló: %v", err)
	h.renderError(w, http.StatusInternalServerError, msgInternal)
}

// profileIdentityOf seeds the identity form from the store's record.
func profileIdentityOf(record dto.BusinessProfileRecord) profileIdentityForm {
	form := profileIdentityForm{
		Name:           record.Name,
		Description:    record.Description,
		Phone:          record.Phone,
		Email:          record.Email,
		WebsiteURL:     record.WebsiteURL,
		OnlineStoreURL: record.OnlineStoreURL,
	}
	for _, link := range record.Links {
		form.Links = append(form.Links, profileLinkForm{Network: link.Network, URL: link.URL})
	}
	return form
}

// profileAddressOf seeds the address form from the store's record. The coordinates are rendered back as
// the shortest text that reads as the same number, so a saved -34.6037 is not shown as -34.603700.
func profileAddressOf(record dto.BusinessProfileRecord) profileAddressForm {
	return profileAddressForm{
		Address: record.Address,
		Lat:     profileCoordinateText(record.Lat),
		Lng:     profileCoordinateText(record.Lng),
		MapsURL: record.MapsURL,
	}
}

// profileLoyaltyOf seeds the loyalty form: the NULL of each column is an empty field.
func profileLoyaltyOf(record dto.BusinessProfileRecord) profileLoyaltyForm {
	return profileLoyaltyForm{
		InactivityDays:   profileDaysText(record.InactivityDays),
		LeadFollowupDays: profileDaysText(record.LeadFollowupDays),
	}
}

// profileDaysText renders one optional threshold for the form: nil (the column's NULL) is the empty
// field, which is also how the person CLEARS it.
func profileDaysText(days *int) string {
	if days == nil {
		return ""
	}
	return strconv.Itoa(*days)
}

// profileCoordinateText renders an optional coordinate for the form.
func profileCoordinateText(coordinate *float64) string {
	if coordinate == nil {
		return ""
	}
	return strconv.FormatFloat(*coordinate, 'f', -1, 64)
}

// profileWithEmptyLinkRow appends one empty social row when the section has none: the page keeps a blank
// row so a network can be added without a script, and a submission that filled every row gets it back.
func profileWithEmptyLinkRow(rows []profileLinkForm) []profileLinkForm {
	for _, row := range rows {
		if strings.TrimSpace(row.Network) == "" && strings.TrimSpace(row.URL) == "" {
			return rows
		}
	}
	return append(rows, profileLinkForm{})
}

// profileIdentityFromForm reads the identity section into both the page's form and the carrier. The
// social rows arrive as two PARALLEL lists (`red` and `red_url`), which is how an HTML form repeats a
// pair without a script and without inventing an indexed field name; the two are zipped by position.
//
// A list shorter than the other is not a transport refusal: the missing cell is empty, and HALF a row is
// the use case's rejection with its own sentence ("cada red social necesita su nombre y su enlace").
func profileIdentityFromForm(form url.Values) (profileIdentityForm, dto.BusinessIdentityInput) {
	networks, addresses := form[formProfileLinkNetwork], form[formProfileLinkURL]
	rows := max(len(networks), len(addresses))

	typed := profileIdentityForm{
		Name:           form.Get(formProfileName),
		Description:    form.Get(formProfileDescription),
		Phone:          form.Get(formProfilePhone),
		Email:          form.Get(formProfileEmail),
		WebsiteURL:     form.Get(formProfileWebsite),
		OnlineStoreURL: form.Get(formProfileOnlineStore),
		Links:          make([]profileLinkForm, 0, rows),
	}
	input := dto.BusinessIdentityInput{
		Name:           typed.Name,
		Description:    typed.Description,
		Phone:          typed.Phone,
		Email:          typed.Email,
		WebsiteURL:     typed.WebsiteURL,
		OnlineStoreURL: typed.OnlineStoreURL,
		Links:          make([]dto.BusinessLinkInput, 0, rows),
	}
	for index := 0; index < rows; index++ {
		network, address := profileCell(networks, index), profileCell(addresses, index)
		typed.Links = append(typed.Links, profileLinkForm{Network: network, URL: address})
		input.Links = append(input.Links, dto.BusinessLinkInput{Network: network, URL: address})
	}
	return typed, input
}

// profileCell reads one value of a repeated form field, or the empty string when the list is shorter.
func profileCell(values []string, index int) string {
	if index >= len(values) {
		return ""
	}
	return values[index]
}

// profileAddressFromForm reads the address section: the page's form, the carrier and the sentence of a
// coordinate this transport could not read. Empty coordinates are nil — "no coordinates" — and the pair
// rule is the use case's, never this file's.
func profileAddressFromForm(form url.Values) (profileAddressForm, dto.BusinessAddressInput, string) {
	typed := profileAddressForm{
		Address: form.Get(formProfileAddress),
		Lat:     form.Get(formProfileLat),
		Lng:     form.Get(formProfileLng),
		MapsURL: form.Get(formProfileMapsURL),
	}

	lat, refusal := profileDecimalField(typed.Lat, msgProfileLatitudeInvalid)
	if refusal != "" {
		return typed, dto.BusinessAddressInput{}, refusal
	}
	lng, refusal := profileDecimalField(typed.Lng, msgProfileLongitudeInvalid)
	if refusal != "" {
		return typed, dto.BusinessAddressInput{}, refusal
	}

	return typed, dto.BusinessAddressInput{
		Address: typed.Address,
		Lat:     lat,
		Lng:     lng,
		MapsURL: typed.MapsURL,
	}, ""
}

// profileLoyaltyFromForm reads the loyalty section: the page's form, the carrier and the sentence of a
// text that is not an integer. An empty field is nil — the column's NULL — which is how each threshold
// is CLEARED.
//
// The two fields are read independently, and a refusal names which one failed: the section is one
// submission, so echoing it back with the wrong sentence would leave the person guessing.
func profileLoyaltyFromForm(form url.Values) (profileLoyaltyForm, dto.BusinessLoyaltyInput, string) {
	typed := profileLoyaltyForm{
		InactivityDays:   form.Get(formProfileInactivityDays),
		LeadFollowupDays: form.Get(formProfileLeadFollowupDays),
	}

	inactivity, refusal := profileDaysField(typed.InactivityDays, msgProfileDaysInvalid)
	if refusal != "" {
		return typed, dto.BusinessLoyaltyInput{}, refusal
	}
	followUp, refusal := profileDaysField(typed.LeadFollowupDays, msgProfileLeadFollowupDaysInvalid)
	if refusal != "" {
		return typed, dto.BusinessLoyaltyInput{}, refusal
	}

	return typed, dto.BusinessLoyaltyInput{
		InactivityDays:   inactivity,
		LeadFollowupDays: followUp,
	}, ""
}

// profileDaysField reads one optional threshold. It refuses the text that is not an integer and nothing
// else: the bound (`> 0`) is the use case's rule, and restating it here would be a second owner of the
// same decision.
func profileDaysField(raw, refusal string) (*int, string) {
	digits := strings.TrimSpace(raw)
	if digits == "" {
		return nil, ""
	}
	days, err := strconv.Atoi(digits)
	if err != nil {
		return nil, refusal
	}
	return &days, ""
}

// profileDecimalField reads one optional decimal. It refuses the text that is not a number and nothing
// else: the range and the pair are the use case's rules, and restating them here would be a second owner
// of the same decision.
func profileDecimalField(raw, refusal string) (*float64, string) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, ""
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, refusal
	}
	// "NaN" e "Inf" los parsea ParseFloat y después NINGUNA comparación de rango los
	// atrapa (`NaN < -90` y `NaN > 90` son las dos falsas), así que la validación del caso
	// de uso los dejaría pasar, SQLite los guardaría como NULL y el Owner leería "listo"
	// con las coordenadas borradas. Se rechazan donde ya vive "no es un número".
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil, refusal
	}
	return &value, ""
}
