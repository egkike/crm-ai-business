package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the catalog screen's transport suite (T6 S1): the list with RF4's own read, the
// Owner/Admin gate of the document, the search that travels as the query it claims, and the save
// that maps a form to dto.CatalogItemInput and lets the use case decide.
//
// Every test runs against DOUBLES: no SQLite, no catalog use case. What is pinned here is the
// transport's own decisions — who may see the page, which carrier reaches the use case, which status
// an answer becomes, and what the flash is allowed to say. The catalog's rules (the editor refusal,
// the kind vocabulary, the duration of a product) have their own suites in
// internal/application/usecase and internal/mcp; here they arrive as the *domain.SemanticError the
// use case would have written.

// --- doubles --------------------------------------------------------------

// stubCatalogSearch is RF4's read: it records the query and the caller of every call and answers the
// items a test scripts. An empty items list is the browse path of an empty catalog, which is a valid
// answer and never an error.
type stubCatalogSearch struct {
	queries []dto.SearchCatalogQuery
	callers []auth.Caller
	items   []dto.CatalogItemRecord
	err     error
}

func (s *stubCatalogSearch) Execute(_ context.Context, caller auth.Caller, query dto.SearchCatalogQuery) (dto.CatalogSearchResult, error) {
	s.queries = append(s.queries, query)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.CatalogSearchResult{}, s.err
	}
	return dto.CatalogSearchResult{Items: s.items, Limit: query.Limit, Offset: query.Offset}, nil
}

// stubCatalogCreate is RF4's creation: the CARRIER the transport built is what the suite reads, and a
// scripted error is the use case refusing.
type stubCatalogCreate struct {
	inputs  []dto.CatalogItemInput
	callers []auth.Caller
	result  dto.CatalogItemRecord
	err     error
}

func (s *stubCatalogCreate) Execute(_ context.Context, caller auth.Caller, item dto.CatalogItemInput) (dto.CatalogItemRecord, error) {
	s.inputs = append(s.inputs, item)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.CatalogItemRecord{}, s.err
	}
	return s.result, nil
}

// stubCatalogUpdate is RF4's edition: the id and the carrier, both recorded, because the id is the
// one thing that tells the two writes apart.
type stubCatalogUpdate struct {
	ids     []string
	inputs  []dto.CatalogItemInput
	callers []auth.Caller
	result  dto.CatalogItemRecord
	err     error
}

func (s *stubCatalogUpdate) Execute(_ context.Context, caller auth.Caller, id string, item dto.CatalogItemInput) (dto.CatalogItemRecord, error) {
	s.ids = append(s.ids, id)
	s.inputs = append(s.inputs, item)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.CatalogItemRecord{}, s.err
	}
	return s.result, nil
}

// stubKindMinutesRead is the per-class durations read of the catalog screen: it records the caller
// and answers the record a test scripts.
type stubKindMinutesRead struct {
	callers []auth.Caller
	record  dto.BookingKindMinutesRecord
	err     error
}

func (s *stubKindMinutesRead) ReadKindMinutes(_ context.Context, caller auth.Caller) (dto.BookingKindMinutesRecord, error) {
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.BookingKindMinutesRecord{}, s.err
	}
	return s.record, nil
}

// stubKindMinutesSave is the per-class durations write of the catalog screen: the CARRIER the
// transport built is what the suite reads, and a scripted error is the use case refusing.
type stubKindMinutesSave struct {
	callers []auth.Caller
	inputs  []dto.BookingKindMinutesInput
	err     error
}

func (s *stubKindMinutesSave) SaveKindMinutes(_ context.Context, caller auth.Caller, input dto.BookingKindMinutesInput) error {
	s.callers = append(s.callers, caller)
	s.inputs = append(s.inputs, input)
	return s.err
}

// panelSettingsFakes is the zero-value settings wiring every panel literal starts from: a catalog
// that reads nothing, creates nothing and edits nothing, and the areas screen's four ports. A test
// scripts the field it needs.
func panelSettingsFakes() *SettingsDependencies {
	return &SettingsDependencies{
		CatalogSearch:           &stubCatalogSearch{},
		CatalogCreate:           &stubCatalogCreate{},
		CatalogUpdate:           &stubCatalogUpdate{},
		CatalogDurationsRead:    &stubKindMinutesRead{},
		CatalogDurationsWrite:   &stubKindMinutesSave{},
		AreaList:                &stubAreaList{},
		AreaCreate:              &stubAreaCreate{},
		AreaRename:              &stubAreaRename{},
		AreaDelete:              &stubAreaDelete{},
		InternalAccounts:        &stubInternalAccounts{},
		InternalAccountCreate:   &stubInternalAccountCreate{},
		InternalAccountUpdate:   &stubInternalAccountUpdate{},
		ScheduleRead:            &stubScheduleRead{},
		ScheduleSet:             &stubScheduleSet{},
		ScheduleExceptionAdd:    &stubScheduleExceptionAdd{},
		ScheduleExceptionRemove: &stubScheduleExceptionRemove{},
		ProfileRead:             &stubBusinessProfileRead{},
		ProfileIdentity:         &stubBusinessIdentitySave{},
		ProfileAddress:          &stubBusinessAddressSave{},
		ProfileLoyalty:          &stubBusinessLoyaltySave{},
	}
}

// catalogSettings is the settings wiring of the catalog suite: the three doubles, addressable by the
// test that scripts them. The area ports keep their zero-value doubles: the catalog screen never
// calls them, and NewHandler refuses a partial surface.
func catalogSettings() (*SettingsDependencies, *stubCatalogSearch, *stubCatalogCreate, *stubCatalogUpdate) {
	search, create, update := &stubCatalogSearch{}, &stubCatalogCreate{}, &stubCatalogUpdate{}
	settings := panelSettingsFakes()
	settings.CatalogSearch, settings.CatalogCreate, settings.CatalogUpdate = search, create, update
	return settings, search, create, update
}

// catalogDurationsSettings is the settings wiring of the class-durations section: the two doubles,
// addressable by the test that scripts them. The item's three doubles keep their zero values.
func catalogDurationsSettings() (*SettingsDependencies, *stubKindMinutesRead, *stubKindMinutesSave) {
	read, save := &stubKindMinutesRead{}, &stubKindMinutesSave{}
	settings := panelSettingsFakes()
	settings.CatalogDurationsRead, settings.CatalogDurationsWrite = read, save
	return settings, read, save
}

// catalogDurationsSubmission is the durations form as a browser submits it: the hidden action, the
// search it was reading and the three class fields. An empty string is a field left empty.
func catalogDurationsSubmission(service, onsite, delivery string) url.Values {
	form := boardForm(map[string]string{
		formCatalogServiceMin:  service,
		formCatalogOnsiteMin:   onsite,
		formCatalogDeliveryMin: delivery,
	})
	form.Set(formCatalogAction, actionSaveCatalogDurations)
	return form
}

// buildCatalogPanel wires a panel over the settings wiring and the ANSWER of the identity read — the
// whole dto.AccountEligibility, so a test can also prove the branches an ineligible account takes.
// The role travels through the panel's real chain (session → Accounts.AccountEligibility →
// auth.Caller), which is the one RF13 protects.
func buildCatalogPanel(t *testing.T, settings *SettingsDependencies, standing dto.AccountEligibility) *Handler {
	t.Helper()
	board := panelBoardFakes()
	board.Accounts = &stubStanding{standing: standing}
	return buildBoardPanelWith(t, Dependencies{
		Sessions: signedIn(t),
		Login:    stubLogin{},
		Lockout:  stubLockout{},
		Assets:   Assets{},
		Board:    board,
		Workflow: panelWorkflowFakes(),
		Settings: settings,
		Clients:  panelClientsFakes(),
		Reports:  panelReportsFakes(),
		Loyalty:  panelLoyaltyFakes(),
	})
}

// buildCatalogPanelForRole is the same wiring for the account of a known role.
func buildCatalogPanelForRole(t *testing.T, settings *SettingsDependencies, role auth.Role) *Handler {
	t.Helper()
	return buildCatalogPanel(t, settings, dto.AccountEligibility{
		Exists:  true,
		Enabled: true,
		Role:    string(role),
	})
}

// --- fixtures -------------------------------------------------------------

const (
	catalogServiceID = "3f0f0c1e-1111-4111-8111-aaaaaaaaaaaa"
	catalogProductID = "3f0f0c1e-2222-4222-8222-bbbbbbbbbbbb"
)

// catalogServiceRecord is one bookable service: the kind that carries a duration, a published price
// and the v1.11 agent knowledge the list must show.
func catalogServiceRecord() dto.CatalogItemRecord {
	price := int64(150000)
	minutes := 30
	return dto.CatalogItemRecord{
		ID:          catalogServiceID,
		Kind:        dto.CatalogKindServicio,
		Name:        "Corte de pelo",
		Description: "Corte con lavado.",
		UseCases:    "quien quiere un cambio de look",
		Limitations: "no incluye color",
		PriceCents:  &price,
		SalesURL:    "https://example.com/corte",
		DurationMin: &minutes,
	}
}

// catalogProductRecord is one sellable product: never bookable, and with no price published.
func catalogProductRecord() dto.CatalogItemRecord {
	return dto.CatalogItemRecord{
		ID:   catalogProductID,
		Kind: dto.CatalogKindProducto,
		Name: "Shampoo de coco",
	}
}

// catalogRejection is a semantic failure with the given sentence, built through the domain's own
// constructor: the transport's rule is "whatever the use case wrote, verbatim", and a test of it has
// to carry the same TYPE the use case returns (a plain error would take the 500 branch).
func catalogRejection(sentence string) error {
	return domain.NewSemanticError(domain.CodeInvalidCatalogKind, sentence)
}

// catalogSaveForm is the editor's form as a browser submits it, with the token attached unless a test
// removes it. It names the item's fields exactly as the DTO does.
func catalogSaveForm() url.Values {
	form := url.Values{}
	form.Set(formFieldCSRF, testCSRFToken)
	form.Set(formCatalogAction, actionSaveCatalogItem)
	form.Set(formCatalogKind, string(dto.CatalogKindServicio))
	form.Set(formCatalogName, "Corte de pelo")
	form.Set(formCatalogDescription, "Corte con lavado.")
	form.Set(formCatalogUseCases, "quien quiere un cambio de look")
	form.Set(formCatalogLimitations, "no incluye color")
	form.Set(formCatalogPriceCents, "150000")
	form.Set(formCatalogSalesURL, "https://example.com/corte")
	form.Set(formCatalogDurationMin, "30")
	return form
}

// --- doubles and fixtures of the areas screen (T6 S2) ---------------------

// stubAreaList is RF7's areas read: it records the caller of every call and answers the areas a test
// scripts. An empty list is a business with no areas yet, which is a valid answer and never an error.
//
// ListPage is the bounded read the document consumes: it records the limit and offset it was asked
// with and slices the scripted catalogue the way the real adapter slices the table (total is
// PAGELESS, so a page past the end still carries the real total).
type stubAreaList struct {
	callers []auth.Caller
	areas   []dto.AreaRecord
	err     error

	limits  []int
	offsets []int
}

func (s *stubAreaList) List(_ context.Context, caller auth.Caller) (dto.AreaListResult, error) {
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.AreaListResult{}, s.err
	}
	return dto.AreaListResult{Areas: s.areas}, nil
}

func (s *stubAreaList) ListPage(_ context.Context, caller auth.Caller, limit, offset int) (usecase.AreaPage, error) {
	s.callers = append(s.callers, caller)
	s.limits = append(s.limits, limit)
	s.offsets = append(s.offsets, offset)
	if s.err != nil {
		return usecase.AreaPage{}, s.err
	}
	total := len(s.areas)
	if offset >= total {
		return usecase.AreaPage{Total: total}, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return usecase.AreaPage{Areas: s.areas[offset:end], Total: total}, nil
}

// stubAreaCreate is RF7's creation: the NAME the transport built is what the suite reads, verbatim,
// because the trimming and the idempotence by name are the use case's.
type stubAreaCreate struct {
	names   []string
	callers []auth.Caller
	result  dto.AreaRecord
	err     error
}

func (s *stubAreaCreate) Create(_ context.Context, caller auth.Caller, name string) (dto.AreaRecord, error) {
	s.names = append(s.names, name)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.AreaRecord{}, s.err
	}
	return s.result, nil
}

// stubAreaRename is RF7's rename: the two names are recorded apart, because the old one resolves the
// row and the new one is what gets written.
type stubAreaRename struct {
	names    []string
	newNames []string
	callers  []auth.Caller
	result   dto.AreaRecord
	err      error
}

func (s *stubAreaRename) Rename(_ context.Context, caller auth.Caller, name, newName string) (dto.AreaRecord, error) {
	s.names = append(s.names, name)
	s.newNames = append(s.newNames, newName)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.AreaRecord{}, s.err
	}
	return s.result, nil
}

// stubAreaDelete is RF7's delete BEHIND its double gate. The gate is the use case's, so the double has
// to reproduce it: an unconfirmed call writes nothing and answers the `confirmation_required`
// rejection with the consequence sentence, and only a confirmed one answers the deletion. A test that
// scripted the gate away would pin nothing about the transport.
type stubAreaDelete struct {
	names    []string
	confirms []bool
	callers  []auth.Caller
	result   dto.AreaDeletion
	// err, when set, is the store failing on EVERY call.
	err error
}

func (s *stubAreaDelete) Delete(_ context.Context, caller auth.Caller, name string, confirm bool) (dto.AreaDeletion, error) {
	s.names = append(s.names, name)
	s.confirms = append(s.confirms, confirm)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.AreaDeletion{}, s.err
	}
	if !confirm {
		return dto.AreaDeletion{}, domain.NewSemanticError(usecase.CodeConfirmationRequired, areaDeletionPending(name))
	}
	return s.result, nil
}

// areaDeletionPending is the sentence the real use case composes for the first gate, in the shape that
// matters here: it NAMES the area and its consequence, it asks for the confirmation, and it uses no tool
// vocabulary — the panel prints it verbatim to the Owner (R3-confirmation-sentence-speaks-agent-copy).
func areaDeletionPending(name string) string {
	return "eliminar el área '" + name + "' afecta lo siguiente: 3 ticket(s) quedarán sin área " +
		"(los tickets no se eliminan). Si querés seguir adelante, confirmá la eliminación: no se borra nada hasta que la confirmes."
}

// areasSettings is the settings wiring of the areas suite: the four doubles, addressable by the test
// that scripts them. The catalog keeps its zero-value doubles for the same reason as above.
func areasSettings() (*SettingsDependencies, *stubAreaList, *stubAreaCreate, *stubAreaRename, *stubAreaDelete) {
	list, create, rename, remove := &stubAreaList{}, &stubAreaCreate{}, &stubAreaRename{}, &stubAreaDelete{}
	settings := panelSettingsFakes()
	settings.AreaList, settings.AreaCreate = list, create
	settings.AreaRename, settings.AreaDelete = rename, remove
	return settings, list, create, rename, remove
}

// buildAreasPanelForRole is the areas suite's panel: the panel's real identity chain (session →
// Accounts.AccountEligibility → auth.Caller) with the settings wiring of the screen.
func buildAreasPanelForRole(t *testing.T, settings *SettingsDependencies, role auth.Role) *Handler {
	t.Helper()
	return buildCatalogPanelForRole(t, settings, role)
}

// areaRecord is one area with its membership, built from the display names the suite then asserts.
func areaRecord(name string, members ...string) dto.AreaRecord {
	record := dto.AreaRecord{Area: domain.Area{ID: "area-" + name, Name: name}}
	for _, member := range members {
		record.Members = append(record.Members, domain.AreaMember{
			AccountID:   "cuenta-" + member,
			DisplayName: member,
		})
	}
	return record
}

// areaRejection is a semantic failure of the areas use case, built through the domain's own
// constructor: the transport's rule is "whatever the use case wrote, verbatim", so a test of it has to
// carry the same TYPE the use case returns (a plain error would take the 500 branch).
func areaRejection(sentence string) error {
	return domain.NewSemanticError(domain.CodeInvalidArea, sentence)
}

// areaForm is one of the screen's submissions, with the double-submit token attached unless a test
// removes it.
func areaForm(action string) url.Values {
	form := url.Values{}
	form.Set(formFieldCSRF, testCSRFToken)
	if action != "" {
		form.Set(formAreaAction, action)
	}
	return form
}

// --- GET /settings/catalogo: who reads it and what it shows ----------------

// TestCatalogListRendersForOwnerAndAdmin pins the document of RF16's settings surface: the Owner and
// the Admin see the catalog, the search box, one row per item with its kind, its price, the duration
// of a service, the agent knowledge the item states, and the link that opens the item in the form.
// A product shows no duration, because a product is never booked.
func TestCatalogListRendersForOwnerAndAdmin(t *testing.T) {
	for _, role := range []auth.Role{auth.RoleOwner, auth.RoleAdmin} {
		t.Run(string(role), func(t *testing.T) {
			settings, search, _, _ := catalogSettings()
			search.items = []dto.CatalogItemRecord{catalogServiceRecord(), catalogProductRecord()}
			panel := buildCatalogPanelForRole(t, settings, role)

			rec := get(panel, pathSettingsCatalog, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s como %s = %d, se espera 200", pathSettingsCatalog, role, rec.Code)
			}
			body := rec.Body.String()
			for _, want := range []string{
				// El buscador: un GET con el nombre que la página dice.
				`name="q"`,
				// El servicio: nombre, tipo, precio, duración y los dos textos largos.
				"Corte de pelo", "servicio", "150000 centavos", "30 min",
				"quien quiere un cambio de look", "no incluye color",
				// El producto: sin duración y sin precio publicado.
				"Shampoo de coco", "producto", "a consultar", "no se reserva",
				// El enlace que abre el ítem en el formulario.
				`href="/settings/catalogo?id=` + catalogServiceID + `"`,
			} {
				if !strings.Contains(body, want) {
					t.Fatalf("el documento no muestra %q; el cuerpo es\n%s", want, body)
				}
			}
			if len(search.queries) != 1 {
				t.Fatalf("lecturas = %d, se espera una", len(search.queries))
			}
			if search.callers[0].Role != role {
				t.Fatalf("la lectura viajó con el rol %q, se espera %q", search.callers[0].Role, role)
			}
		})
	}
}

// TestCatalogRefusesEveryRoleBelowOwnerAndAdmin pins the gate of the document: a staff member reads
// the catalog through Hermes, not from the panel, and an account that may no longer act (a client, an
// unrecognized role, a row that no longer exists) answers the same way — the login — with NO use case
// called, because a refused page has nothing to read.
func TestCatalogRefusesEveryRoleBelowOwnerAndAdmin(t *testing.T) {
	cases := []struct {
		name     string
		standing dto.AccountEligibility
	}{
		{name: "staff", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleStaff)}},
		{name: "cliente", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleClient)}},
		{name: "rol desconocido", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: "fantasma"}},
		{name: "la cuenta ya no existe", standing: dto.AccountEligibility{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, search, create, update := catalogSettings()
			panel := buildCatalogPanel(t, settings, tc.standing)

			rec := get(panel, pathSettingsCatalog, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Fatalf("GET %s = %d → %q, se espera 303 /login",
					pathSettingsCatalog, rec.Code, rec.Header().Get("Location"))
			}
			if len(search.queries) != 0 || len(create.inputs) != 0 || len(update.ids) != 0 {
				t.Fatalf("un rol sin permiso llegó a un caso de uso: %d lecturas, %d altas, %d ediciones",
					len(search.queries), len(create.inputs), len(update.ids))
			}
		})
	}
}

// TestCatalogSearchTravelsAsTheQuery pins the search box: `q` reaches RF4's read as the text the
// person typed, the screen asks for the largest page the product serves (it LISTS the catalog), and
// the box echoes the term it was read with.
func TestCatalogSearchTravelsAsTheQuery(t *testing.T) {
	settings, search, _, _ := catalogSettings()
	search.items = []dto.CatalogItemRecord{catalogServiceRecord()}
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsCatalog+"?q=corte+de+pelo", "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET con búsqueda = %d, se espera 200", rec.Code)
	}
	if len(search.queries) != 1 {
		t.Fatalf("lecturas = %d, se espera una", len(search.queries))
	}
	if got := search.queries[0].Text; got != "corte de pelo" {
		t.Fatalf("el texto de la búsqueda = %q, se espera %q", got, "corte de pelo")
	}
	if got := search.queries[0].Limit; got != usecase.MaxCatalogSearchLimit {
		t.Fatalf("limit = %d, se espera la página más grande del producto (%d)", got, usecase.MaxCatalogSearchLimit)
	}
	if got := search.queries[0].Offset; got != 0 {
		t.Fatalf("offset = %d, se espera 0: no hay paginador en este slice", got)
	}
	if body := rec.Body.String(); !strings.Contains(body, `value="corte de pelo"`) {
		t.Fatalf("el buscador no devuelve el término con el que se leyó; el cuerpo es\n%s", body)
	}
}

// TestCatalogEditLinkPrefillsTheFormFromTheSameRead pins requirement 3's pre-fill: the edit link
// names the item, and the SAME read answers it — a dto.CatalogItemRecord carries every field the form
// needs, so no second read is invented. The form arrives with the id, the stored text and the two
// optional numbers as the digits the save will post back.
func TestCatalogEditLinkPrefillsTheFormFromTheSameRead(t *testing.T) {
	settings, search, _, _ := catalogSettings()
	search.items = []dto.CatalogItemRecord{catalogServiceRecord(), catalogProductRecord()}
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsCatalog+"?id="+catalogServiceID, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET con id = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`name="id" value="` + catalogServiceID + `"`,
		`value="Corte de pelo"`,
		`name="price_cents"`,
		`value="150000"`,
		`name="duration_min"`,
		`value="30"`,
		`<option value="servicio" selected>servicio</option>`,
		"Editar el ítem",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el formulario no viene precargado con %q; el cuerpo es\n%s", want, body)
		}
	}
	if len(search.queries) != 1 {
		t.Fatalf("lecturas = %d, se espera una sola: la edición no inventa una lectura nueva", len(search.queries))
	}
}

// TestCatalogEditOfAnItemThePageDidNotAnswer pins the honest answer of a paginated read: an id the
// list did not answer greets the person with the notice and an EMPTY form WITHOUT the id, so saving
// it creates an item instead of overwriting a row whose stored values nobody saw.
func TestCatalogEditOfAnItemThePageDidNotAnswer(t *testing.T) {
	const unknownID = "99999999-9999-4999-8999-999999999999"

	settings, search, _, _ := catalogSettings()
	search.items = []dto.CatalogItemRecord{catalogProductRecord()}
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsCatalog+"?id="+unknownID, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET con un id que la página no trajo = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, msgCatalogItemNotListed) {
		t.Fatalf("el documento no avisa que el ítem no está en esta página; el cuerpo es\n%s", body)
	}
	if strings.Contains(body, `name="id" value="`+unknownID) {
		t.Fatalf("el formulario conservó el id de un ítem que nadie vio: guardarlo lo sobrescribiría")
	}
	if !strings.Contains(body, "Ítem nuevo") {
		t.Fatalf("el formulario no volvió al alta; el cuerpo es\n%s", body)
	}
}

// TestCatalogReadRefusalBecomesTheNotice pins the read's business answer: a *domain.SemanticError is
// the use case's sentence in the page's notice (never a 500, never a silent empty list), and the form
// stays available so the person can keep working.
func TestCatalogReadRefusalBecomesTheNotice(t *testing.T) {
	const sentence = "el texto de búsqueda es demasiado largo."

	settings, search, _, _ := catalogSettings()
	search.err = catalogRejection(sentence)
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsCatalog+"?q="+url.QueryEscape(strings.Repeat("a", 600)), "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("una lectura rechazada = %d, se espera 200 con el aviso", rec.Code)
	}
	if count := strings.Count(rec.Body.String(), sentence); count != 1 {
		t.Fatalf("la sentencia del caso de uso aparece %d veces, se espera una", count)
	}
}

// TestCatalogReadFailureIs500 pins S-C2's rule on this screen: a broken store is the one 500, never an
// empty list dressed as "0 ítems" and never a redirect.
func TestCatalogReadFailureIs500(t *testing.T) {
	settings, search, _, _ := catalogSettings()
	search.err = errors.New("disco lleno")
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)
	logs := captureLog(t)

	rec := get(panel, pathSettingsCatalog, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET con el almacén roto = %d, se espera 500", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("un almacén roto redirigió a %q", got)
	}
	if !strings.Contains(rec.Body.String(), msgInternal) {
		t.Fatalf("el 500 no dice %q", msgInternal)
	}
	if !strings.Contains(logs.String(), "no se pudo leer el catálogo") {
		t.Fatalf("no se registró la causa; el log es %q", logs.String())
	}
}

// --- POST /settings/catalogo: the save ------------------------------------

// TestCatalogCreatePostsTheExactDTO pins the create half of `guardar`: an empty id reaches
// CreateCatalogItem with the carrier built from the form — every field of dto.CatalogItemInput, the
// two optional numbers as pointers and the text exactly as typed, because the use case is the one that
// trims — and the answer is a 303 back to the list with the confirmation parked as a token.
func TestCatalogCreatePostsTheExactDTO(t *testing.T) {
	settings, _, create, update := catalogSettings()
	panel := buildCatalogPanelForRole(t, settings, auth.RoleAdmin)

	form := catalogSaveForm()
	form.Set(fieldCatalogSearch, "corte")
	form.Set(fieldCatalogItem, "")
	form.Set(formCatalogName, "  Corte de pelo  ")

	rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de alta = %d, se espera 303", rec.Code)
	}
	if got, want := rec.Header().Get("Location"), "/settings/catalogo?q=corte"; got != want {
		t.Fatalf("Location = %q, se espera %q: la persona vuelve a la búsqueda que estaba viendo", got, want)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie == nil {
		t.Fatal("el alta no aparcó la confirmación")
	}
	if len(update.ids) != 0 {
		t.Fatalf("un alta sin id llamó a la edición: %v", update.ids)
	}
	if len(create.inputs) != 1 {
		t.Fatalf("altas = %d, se espera una", len(create.inputs))
	}

	got := create.inputs[0]
	if got.Kind != dto.CatalogKindServicio {
		t.Fatalf("kind = %q, se espera %q", got.Kind, dto.CatalogKindServicio)
	}
	if got.Name != "  Corte de pelo  " {
		t.Fatalf("name = %q: el transporte no recorta ni normaliza, eso es del caso de uso", got.Name)
	}
	if got.Description != "Corte con lavado." || got.UseCases != "quien quiere un cambio de look" ||
		got.Limitations != "no incluye color" || got.SalesURL != "https://example.com/corte" {
		t.Fatalf("los campos de texto viajaron distinto de lo tipeado: %+v", got)
	}
	if got.PriceCents == nil || *got.PriceCents != 150000 {
		t.Fatalf("price_cents = %v, se esperan 150000", got.PriceCents)
	}
	if got.DurationMin == nil || *got.DurationMin != 30 {
		t.Fatalf("duration_min = %v, se esperan 30", got.DurationMin)
	}
}

// TestCatalogUpdateCarriesTheID pins the update half: an id in the form is what makes the same button
// an edition, and the use case receives it together with the carrier. The create path is not touched.
func TestCatalogUpdateCarriesTheID(t *testing.T) {
	settings, _, create, update := catalogSettings()
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	form := catalogSaveForm()
	form.Set(fieldCatalogItem, catalogServiceID)

	rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de edición = %d, se espera 303", rec.Code)
	}
	if len(create.inputs) != 0 {
		t.Fatalf("una edición llamó al alta: %+v", create.inputs)
	}
	if len(update.ids) != 1 || update.ids[0] != catalogServiceID {
		t.Fatalf("ids = %v, se espera [%s]", update.ids, catalogServiceID)
	}
	if got := update.inputs[0].Name; got != "Corte de pelo" {
		t.Fatalf("name de la edición = %q", got)
	}
}

// TestCatalogProductDurationReachesTheUseCase pins requirement 5's boundary: the transport does not
// decide that a product cannot have a duration. The form says the rule in its copy, and the value
// travels anyway — the sentence "un producto no puede tener duración" belongs to the use case.
func TestCatalogProductDurationReachesTheUseCase(t *testing.T) {
	settings, _, create, _ := catalogSettings()
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	form := catalogSaveForm()
	form.Set(formCatalogKind, string(dto.CatalogKindProducto))
	form.Set(formCatalogPriceCents, "")
	form.Set(formCatalogDurationMin, "30")

	rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de un producto con duración = %d, se espera 303: el caso de uso decide", rec.Code)
	}
	got := create.inputs[0]
	if got.Kind != dto.CatalogKindProducto {
		t.Fatalf("kind = %q, se espera %q", got.Kind, dto.CatalogKindProducto)
	}
	if got.DurationMin == nil || *got.DurationMin != 30 {
		t.Fatalf("duration_min = %v: el transporte descartó una duración que el caso de uso tiene que juzgar", got.DurationMin)
	}
	if got.PriceCents != nil {
		t.Fatalf("price_cents = %v, se espera nil para un precio vacío (a consultar)", got.PriceCents)
	}
}

// TestCatalogSemanticRejectionRendersTheForm pins the rejection of a save the use case refused — the
// editor rule, the kind vocabulary, a duration on a product: the page comes back (200), the typed
// values stay in their fields with the id they carried, the sentence is the use case's, and nothing
// is redirected or parked as a confirmation.
func TestCatalogSemanticRejectionRendersTheForm(t *testing.T) {
	const sentence = `el tipo de ítem debe ser "producto" o "servicio".`

	settings, _, create, update := catalogSettings()
	create.err = catalogRejection(sentence)
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	form := catalogSaveForm()
	form.Set(formCatalogKind, "regalo")
	form.Set(formCatalogName, "Corte veraniego")
	form.Set(formCatalogDurationMin, "45")

	rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusOK {
		t.Fatalf("rechazo semántico = %d, se espera 200 con el formulario", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("un rechazo semántico redirigió a %q: el redirect descarta lo que la persona escribió", got)
	}
	// El documento escapa el texto: la sentencia es la misma, escrita para el navegador.
	body := rec.Body.String()
	if count := strings.Count(body, html.EscapeString(sentence)); count != 1 {
		t.Fatalf("la sentencia del caso de uso aparece %d veces, se espera una", count)
	}
	for _, want := range []string{
		`role="alert"`,
		`value="Corte veraniego"`,
		`value="45"`,
		`name="id" value=""`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el formulario no devuelve lo tipeado (%q); el cuerpo es\n%s", want, body)
		}
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatalf("un rechazo aparcó un aviso: %+v", cookie)
	}
	if len(create.inputs) != 1 {
		t.Fatalf("el alta llegó %d veces al caso de uso, se espera una", len(create.inputs))
	}
	if len(update.ids) != 0 {
		t.Fatalf("un rechazo del alta llegó a la edición: %v", update.ids)
	}
}

// TestCatalogUpdateRejectionKeepsTheID pins the same rejection on the other write: the id the person
// was editing survives the page, so the second attempt edits the same row instead of creating a new
// one.
func TestCatalogUpdateRejectionKeepsTheID(t *testing.T) {
	const sentence = "no existe un ítem del catálogo con ese identificador."

	settings, _, _, update := catalogSettings()
	update.err = catalogRejection(sentence)
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	form := catalogSaveForm()
	form.Set(fieldCatalogItem, catalogServiceID)

	rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusOK {
		t.Fatalf("rechazo de la edición = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, sentence) {
		t.Fatalf("el documento no lleva la sentencia del caso de uso; el cuerpo es\n%s", body)
	}
	if !strings.Contains(body, `name="id" value="`+catalogServiceID+`"`) {
		t.Fatalf("el formulario perdió el id que estaba editando; el cuerpo es\n%s", body)
	}
	if !strings.Contains(body, "Editar el ítem") {
		t.Fatalf("el formulario volvió a decir «ítem nuevo»; el cuerpo es\n%s", body)
	}
}

// TestCatalogRefusesUnreadableNumbers pins the ONE family of refusal this transport owns: the form it
// could not read. A price or a duration that is not an integer never reaches the use case — the
// carrier has no way to express a typo — the page comes back with the values and the sentence, and
// nothing is written or parked.
func TestCatalogRefusesUnreadableNumbers(t *testing.T) {
	cases := []struct {
		name   string
		field  string
		value  string
		wanted string
	}{
		{name: "precio con decimales", field: formCatalogPriceCents, value: "1500,00", wanted: msgCatalogPriceInvalid},
		{name: "precio con separadores", field: formCatalogPriceCents, value: "150.000", wanted: msgCatalogPriceInvalid},
		{name: "duración con texto", field: formCatalogDurationMin, value: "media hora", wanted: msgCatalogDurationInvalid},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, _, create, update := catalogSettings()
			panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

			form := catalogSaveForm()
			form.Set(tc.field, tc.value)

			rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), form)

			if rec.Code != http.StatusOK {
				t.Fatalf("un formulario que no se puede leer = %d, se espera 200 con la frase", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), tc.wanted) {
				t.Fatalf("el documento no dice %q; el cuerpo es\n%s", tc.wanted, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `value="`+tc.value+`"`) {
				t.Fatalf("el valor tipeado %q no volvió al formulario", tc.value)
			}
			if len(create.inputs) != 0 || len(update.ids) != 0 {
				t.Fatalf("un formulario ilegible llegó a un caso de uso: %d altas, %d ediciones",
					len(create.inputs), len(update.ids))
			}
		})
	}
}

// TestCatalogRendersTheClassDurationsAndTheirForm pins the section backlog row
// panel-does-not-edit-catalog-durations asked for: /settings/catalogo shows the per-class durations
// of business_profile with a form of its own for the Owner, and the same facts read-only for the
// Admin — never a form the use case would refuse. The search and the item form stay on the page.
func TestCatalogRendersTheClassDurationsAndTheirForm(t *testing.T) {
	t.Run("owner", func(t *testing.T) {
		settings, durations, _ := catalogDurationsSettings()
		service, onsite := 30, 90
		durations.record = dto.BookingKindMinutesRecord{ServiceMin: &service, OnsiteMin: &onsite}
		panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

		rec := get(panel, pathSettingsCatalog, "127.0.0.1:3002", authenticated())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, se espera 200", pathSettingsCatalog, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{
			`name="service_min"`,
			`name="onsite_min"`,
			`name="delivery_min"`,
			`value="30"`,
			`value="90"`,
			`value="guardar_duraciones"`,
			// la búsqueda y el formulario de ítems siguen intactos en la página.
			`name="q"`,
			`name="name"`,
			`value="guardar"`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("el documento no contiene %q; el cuerpo es\n%s", want, body)
			}
		}
		if len(durations.callers) != 1 || durations.callers[0].Role != auth.RoleOwner {
			t.Fatalf("lecturas = %+v, se espera una con el rol del owner", durations.callers)
		}
	})

	t.Run("admin lee sin editar", func(t *testing.T) {
		settings, durations, _ := catalogDurationsSettings()
		service, delivery := 30, 45
		durations.record = dto.BookingKindMinutesRecord{ServiceMin: &service, DeliveryMin: &delivery}
		panel := buildCatalogPanelForRole(t, settings, auth.RoleAdmin)

		rec := get(panel, pathSettingsCatalog, "127.0.0.1:3002", authenticated())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s como admin = %d, se espera 200", pathSettingsCatalog, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{"30 min", "45 min", "Solo el Owner configura las duraciones por clase"} {
			if !strings.Contains(body, want) {
				t.Fatalf("el documento del admin no contiene %q; el cuerpo es\n%s", want, body)
			}
		}
		for _, forbidden := range []string{`name="service_min"`, `name="onsite_min"`, `name="delivery_min"`, `value="guardar_duraciones"`} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("el documento del admin ofrece %q, que no puede usar", forbidden)
			}
		}
		if len(durations.callers) != 1 || durations.callers[0].Role != auth.RoleAdmin {
			t.Fatalf("lecturas = %+v, se espera una con el rol del admin", durations.callers)
		}
	})
}

// TestCatalogReadsAndWritesTheClassDurations pins the round trip of the section through the real use
// case: the first paint pre-fills the stored minutes, a save with an empty field sends nil for that
// class (the port leaves it untouched), typed values reach the use case verbatim, and the success is
// a 303 with the confirmation parked.
func TestCatalogReadsAndWritesTheClassDurations(t *testing.T) {
	settings, durations, save := catalogDurationsSettings()
	service, onsite := 30, 90
	durations.record = dto.BookingKindMinutesRecord{ServiceMin: &service, OnsiteMin: &onsite}
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	form := catalogDurationsSubmission("45", "", "20")
	form.Set(fieldCatalogSearch, "corte")

	rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de duraciones = %d, se espera 303", rec.Code)
	}
	if got, want := rec.Header().Get("Location"), "/settings/catalogo?q=corte"; got != want {
		t.Fatalf("Location = %q, se espera %q", got, want)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie == nil {
		t.Fatal("el guardado de duraciones no aparcó la confirmación")
	}
	if len(save.inputs) != 1 {
		t.Fatalf("escrituras = %d, se espera una", len(save.inputs))
	}
	saved := save.inputs[0]
	if saved.ServiceMin == nil || *saved.ServiceMin != 45 {
		t.Fatalf("service_min = %v, se espera 45", saved.ServiceMin)
	}
	if saved.OnsiteMin != nil {
		t.Fatalf("onsite_min = %v, un campo vacío se espera nil (clase no declarada)", *saved.OnsiteMin)
	}
	if saved.DeliveryMin == nil || *saved.DeliveryMin != 20 {
		t.Fatalf("delivery_min = %v, se espera 20", saved.DeliveryMin)
	}
	if save.callers[0].Role != auth.RoleOwner {
		t.Fatalf("el guardado viajó con el rol %q, se espera owner", save.callers[0].Role)
	}
}

// TestCatalogRefusesClassDurationsItCannotRead pins the transport's own refusal: a class field that
// is not an integer never reaches the use case, the page comes back with what the person typed in
// EVERY class field, and the sentence names the problem.
func TestCatalogRefusesClassDurationsItCannotRead(t *testing.T) {
	settings, _, save := catalogDurationsSettings()
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), catalogDurationsSubmission("media hora", "90", ""))

	if rec.Code != http.StatusOK {
		t.Fatalf("POST de duraciones ilegibles = %d, se espera 200 con la frase", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		msgCatalogClassDurationInvalid,
		`name="service_min"`,
		`value="media hora"`,
		`name="onsite_min"`,
		`value="90"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el documento no contiene %q; el cuerpo es\n%s", want, body)
		}
	}
	if len(save.inputs) != 0 {
		t.Fatalf("escrituras = %d, un texto ilegible no llega al caso de uso", len(save.inputs))
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatalf("un rechazo aparcó un aviso: %+v", cookie)
	}
}

// TestCatalogClassDurationRejectionEchoesTheTypedValues pins a rejection the use case wrote: the
// page comes back (200) with the use case's sentence verbatim, the typed values in their fields, no
// redirect and no parked confirmation.
func TestCatalogClassDurationRejectionEchoesTheTypedValues(t *testing.T) {
	const sentence = "la duración de la clase servicio presencial tiene que ser mayor que cero minutos."

	settings, _, save := catalogDurationsSettings()
	save.err = domain.NewSemanticError(usecase.CodeInvalidBusinessProfile, sentence)
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), catalogDurationsSubmission("0", "90", ""))

	if rec.Code != http.StatusOK {
		t.Fatalf("rechazo semántico de duraciones = %d, se espera 200 con la frase", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("un rechazo semántico redirigió a %q", got)
	}
	body := rec.Body.String()
	for _, want := range []string{
		sentence,
		`name="service_min"`,
		`value="0"`,
		`name="onsite_min"`,
		`value="90"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el documento no contiene %q; el cuerpo es\n%s", want, body)
		}
	}
	if len(save.inputs) != 1 {
		t.Fatalf("escrituras = %d, se espera una", len(save.inputs))
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatalf("un rechazo aparcó un aviso: %+v", cookie)
	}
}

// catalogDurationProfileStore is the domain.BusinessProfileStore double of the class-duration
// end-to-end test: the row exists and the sections this test does not exercise accept anything.
type catalogDurationProfileStore struct{}

func (catalogDurationProfileStore) LoadBusinessProfile(context.Context) (domain.BusinessProfile, bool, error) {
	return domain.BusinessProfile{Name: "Taller Kike"}, true, nil
}

func (catalogDurationProfileStore) SaveBusinessIdentity(context.Context, domain.BusinessIdentity) error {
	return nil
}

func (catalogDurationProfileStore) UpdateBusinessAddress(context.Context, domain.BusinessAddress) (bool, error) {
	return true, nil
}

func (catalogDurationProfileStore) UpdateBusinessLoyalty(context.Context, domain.BusinessLoyalty) (bool, error) {
	return true, nil
}

// catalogKindMinutesStore is the domain.BookingProfileStore double of that test: it keeps what was
// written so "el rechazo no escribió nada" is an observable fact.
type catalogKindMinutesStore struct {
	minutes map[domain.BookingKind]int
	writes  []map[domain.BookingKind]int
}

func (s *catalogKindMinutesStore) LoadKindMinutes(context.Context) (map[domain.BookingKind]int, error) {
	copied := make(map[domain.BookingKind]int, len(s.minutes))
	for kind, minutes := range s.minutes {
		copied[kind] = minutes
	}
	return copied, nil
}

func (s *catalogKindMinutesStore) SaveKindMinutes(_ context.Context, kindMinutes map[domain.BookingKind]int) error {
	copied := make(map[domain.BookingKind]int, len(kindMinutes))
	for kind, minutes := range kindMinutes {
		copied[kind] = minutes
	}
	s.writes = append(s.writes, copied)
	for kind, minutes := range kindMinutes {
		s.minutes[kind] = minutes
	}
	return nil
}

// TestCatalogClassDurationRejectionThroughTheUseCaseWritesNothing pins the panel-to-use-case path of
// a value the domain refuses: the first paint pre-fills the stored minutes, a zero comes back as the
// document (200) with the use case's Spanish sentence and the typed values echoed, and the stored
// durations are UNCHANGED — no write reached the store.
func TestCatalogClassDurationRejectionThroughTheUseCaseWritesNothing(t *testing.T) {
	kindStore := &catalogKindMinutesStore{minutes: map[domain.BookingKind]int{
		domain.KindService: 30,
		domain.KindOnsite:  60,
	}}
	admin, err := usecase.NewBusinessProfileAdmin(catalogDurationProfileStore{}, kindStore)
	if err != nil {
		t.Fatalf("NewBusinessProfileAdmin() error inesperado: %v", err)
	}
	settings, _, _ := catalogDurationsSettings()
	settings.CatalogDurationsRead, settings.CatalogDurationsWrite = admin, admin
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	prefilled := get(panel, pathSettingsCatalog, "127.0.0.1:3002", authenticated())
	if prefilled.Code != http.StatusOK {
		t.Fatalf("GET de duraciones = %d, se espera 200", prefilled.Code)
	}
	for _, want := range []string{
		`name="service_min"`,
		`value="30"`,
		`name="onsite_min"`,
		`value="60"`,
	} {
		if !strings.Contains(prefilled.Body.String(), want) {
			t.Fatalf("la carga inicial no prellena %q; el cuerpo es\n%s", want, prefilled.Body.String())
		}
	}

	rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), catalogDurationsSubmission("0", "90", ""))

	if rec.Code != http.StatusOK {
		t.Fatalf("POST con service_min=0 = %d, se espera 200 con la frase", rec.Code)
	}
	for _, want := range []string{
		"la duración de la clase servicio presencial tiene que ser mayor que cero minutos.",
		`name="service_min"`,
		`value="0"`,
		`name="onsite_min"`,
		`value="90"`,
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("el documento no contiene %q; el cuerpo es\n%s", want, rec.Body.String())
		}
	}
	if len(kindStore.writes) != 0 {
		t.Fatalf("escrituras = %+v, se esperaba ninguna: el rechazo no toca el almacén", kindStore.writes)
	}
	if kindStore.minutes[domain.KindService] != 30 || kindStore.minutes[domain.KindOnsite] != 60 {
		t.Fatalf("las duraciones guardadas cambiaron: %+v", kindStore.minutes)
	}
}

// TestCatalogSaveFailureIs500 pins S-C2's rule for the write: a broken store is a 500 with the generic
// sentence — never a redirect, never a parked confirmation (a flash about an operation that did not
// happen is a lie the person would act on).
func TestCatalogSaveFailureIs500(t *testing.T) {
	settings, _, create, _ := catalogSettings()
	create.err = errors.New("disco lleno")
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)
	logs := captureLog(t)

	rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), catalogSaveForm())

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST con el almacén roto = %d, se espera 500", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("un almacén roto redirigió a %q; no puede disfrazarse de 303", got)
	}
	if !strings.Contains(rec.Body.String(), msgInternal) {
		t.Fatalf("el 500 no dice %q", msgInternal)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatalf("un 500 aparcó un aviso: %+v", cookie)
	}
	if !strings.Contains(logs.String(), "no se pudo guardar el ítem del catálogo") {
		t.Fatalf("no se registró la causa; el log es %q", logs.String())
	}
}

// TestCatalogPostWithoutCSRFIs403 pins B1's "403 sin efectos": the double-submit is verified BEFORE any
// use case, so a submission with a missing or mismatched token cannot read, write or disclose
// anything.
func TestCatalogPostWithoutCSRFIs403(t *testing.T) {
	cases := []struct {
		name  string
		build func() (map[string]string, url.Values)
	}{
		{
			name: "sin token en el formulario",
			build: func() (map[string]string, url.Values) {
				form := catalogSaveForm()
				form.Del(formFieldCSRF)
				return boardCookies(), form
			},
		},
		{
			name: "token distinto del de la cookie",
			build: func() (map[string]string, url.Values) {
				form := catalogSaveForm()
				form.Set(formFieldCSRF, strings.Repeat("b", 43))
				return boardCookies(), form
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, search, create, update := catalogSettings()
			panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)
			cookies, form := tc.build()

			rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", cookies, form)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("POST sin CSRF válido = %d, se espera 403", rec.Code)
			}
			if got := rec.Header().Get("Location"); got != "" {
				t.Fatalf("el 403 redirigió a %q", got)
			}
			if len(create.inputs) != 0 || len(update.ids) != 0 || len(search.queries) != 0 {
				t.Fatalf("un POST sin token llegó a un caso de uso: %d lecturas, %d altas, %d ediciones",
					len(search.queries), len(create.inputs), len(update.ids))
			}
		})
	}
}

// TestCatalogRefusesAnotherVerb pins the Spanish 405 of the route: the method is decided inside the
// document's handler, and the refusal names BOTH methods the route accepts instead of the half a mux
// pattern happened to match.
func TestCatalogRefusesAnotherVerb(t *testing.T) {
	settings, _, create, update := catalogSettings()
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	rec := issue(panel, http.MethodPut, pathSettingsCatalog, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT %s = %d, se espera 405", pathSettingsCatalog, rec.Code)
	}
	if got, want := rec.Header().Get("Allow"), "POST, GET"; got != want {
		t.Fatalf("Allow = %q, se espera %q", got, want)
	}
	if !strings.Contains(rec.Body.String(), msgMethodNotAllowed) {
		t.Fatalf("el 405 no es un documento en español con la frase del panel; el cuerpo es\n%s", rec.Body.String())
	}
	if len(create.inputs) != 0 || len(update.ids) != 0 {
		t.Fatal("un método que la ruta no acepta llegó a un caso de uso")
	}
}

// TestCatalogSaveFlashIsShownOnce pins B5's one-shot rule on this screen: the confirmation of a save is
// a server-authored sentence behind an opaque token, shown by exactly one load — the load that shows
// it also deletes the cookie, so the next one is silent.
func TestCatalogSaveFlashIsShownOnce(t *testing.T) {
	settings, _, _, _ := catalogSettings()
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

	saved := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), catalogSaveForm())

	if saved.Code != http.StatusSeeOther {
		t.Fatalf("POST de alta = %d, se espera 303", saved.Code)
	}
	cookie := responseCookie(t, saved, flashCookieName)
	if cookie == nil {
		t.Fatal("el 303 no aparcó la confirmación")
	}
	if strings.Contains(cookie.Value, " ") || strings.Contains(cookie.Value, msgOperationDone) {
		t.Fatalf("la cookie lleva el TEXTO del aviso (%q): el cliente nunca sostiene la frase", cookie.Value)
	}

	withFlash := map[string]string{
		sessionCookieName: "cookie-token",
		flashCookieName:   cookie.Value,
	}
	shown := get(panel, pathSettingsCatalog, "127.0.0.1:3002", withFlash)
	if shown.Code != http.StatusOK {
		t.Fatalf("GET con el aviso = %d, se espera 200", shown.Code)
	}
	if count := strings.Count(shown.Body.String(), msgOperationDone); count != 1 {
		t.Fatalf("la confirmación aparece %d veces, se espera una", count)
	}
	if deletion := responseCookie(t, shown, flashCookieName); deletion == nil || deletion.MaxAge >= 0 {
		t.Fatal("la carga que mostró el aviso no lo borró: se vería dos veces")
	}

	again := get(panel, pathSettingsCatalog, "127.0.0.1:3002", withFlash)
	if strings.Contains(again.Body.String(), msgOperationDone) {
		t.Fatal("el aviso se mostró dos veces: el token debe ser de un solo uso")
	}
}

// TestCatalogSaveRendersTheConfirmationWhenTheFlashCannotBeMinted pins the rider the board and the
// editor already follow (R1-flash-claim-loss-on-mint-failure): the save already WROTE, so a document
// that cannot carry the confirmation would tell the person their save produced nothing. The sentence
// is rendered on the response instead of being redirected away, and the write is not repeated.
func TestCatalogSaveRendersTheConfirmationWhenTheFlashCannotBeMinted(t *testing.T) {
	settings, _, create, _ := catalogSettings()
	panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)
	panel.flash = failingFlash{}

	rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), catalogSaveForm())

	if rec.Code != http.StatusOK {
		t.Fatalf("POST con el aviso imposible de emitir = %d, se espera 200 con la frase", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("sin poder aparcar la frase se redirigió a %q: la confirmación se pierde", got)
	}
	if len(create.inputs) != 1 {
		t.Fatalf("escrituras = %d, se espera una: la operación ya pasó y no se repite", len(create.inputs))
	}
	if !strings.Contains(rec.Body.String(), msgOperationDone) {
		t.Fatalf("el documento no lleva la frase %q; el cuerpo es\n%s", msgOperationDone, rec.Body.String())
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatalf("se aparcó un aviso que no se pudo emitir: %+v", cookie)
	}
}

// A submission that names no action is NOT a method problem: the catalog's dispatcher answers this
// same document (200) with the panel's sentence and executes nothing, and the 405 stays for a verb the
// route does not accept (advisory R2-001 of review-7b3bf86d7f351168).
func TestCatalogRefusesAnUnknownAction(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(url.Values)
	}{
		{name: "sin accion", mutate: func(form url.Values) { form.Del(formCatalogAction) }},
		{name: "una acción que no existe", mutate: func(form url.Values) { form.Set(formCatalogAction, "borrar_todo") }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, _, create, update := catalogSettings()
			panel := buildCatalogPanelForRole(t, settings, auth.RoleOwner)

			form := catalogSaveForm()
			tc.mutate(form)

			rec := post(panel, pathSettingsCatalog, "127.0.0.1:3002", boardCookies(), form)

			if rec.Code != http.StatusOK {
				t.Fatalf("POST %s = %d, se espera 200 con la frase del panel", tc.name, rec.Code)
			}
			if got := rec.Header().Get("Allow"); got != "" {
				t.Fatalf("Allow = %q, se espera vacío: el verbo es el que la ruta acepta", got)
			}
			if !strings.Contains(rec.Body.String(), msgUnknownAction) {
				t.Fatalf("el documento no dice %q; el cuerpo es\n%s", msgUnknownAction, rec.Body.String())
			}
			if len(create.inputs) != 0 || len(update.ids) != 0 {
				t.Fatalf("un envío sin acción llegó a un caso de uso: %d altas, %d ediciones",
					len(create.inputs), len(update.ids))
			}
		})
	}
}

// --- GET /settings/areas: who reads it and how it is drawn ----------------

// TestAreasListRendersForOwnerAndAdmin pins the document of RF7's areas: the Owner and the Admin see the
// list, one row per area with the area's members read through the use case, and the Owner — and only
// the Owner — gets the three controls. The admin's page carries no form, no token and no button, plus
// the sentence that says why: the page is drawn from the role and authorizes nothing.
func TestAreasListRendersForOwnerAndAdmin(t *testing.T) {
	t.Run(string(auth.RoleOwner), func(t *testing.T) {
		settings, list, _, _, _ := areasSettings()
		list.areas = []dto.AreaRecord{
			areaRecord("Ventas", "Ana Pérez", "Bruno Díaz"),
			areaRecord("Soporte"),
		}
		panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

		rec := get(panel, pathSettingsAreas, "127.0.0.1:3002", authenticated())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s como Owner = %d, se espera 200", pathSettingsAreas, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{
			// Las áreas y su membresía, leídas del caso de uso.
			"Ventas", "Ana Pérez", "Bruno Díaz", "Soporte",
			// Las tres acciones del Owner.
			`name="accion" value="crear"`,
			`name="accion" value="renombrar"`,
			`name="accion" value="eliminar"`,
			// El token de cada formulario.
			`name="csrf"`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("el documento no muestra %q; el cuerpo es\n%s", want, body)
			}
		}
		if strings.Contains(body, "Solo el Owner administra las áreas") {
			t.Fatalf("la página del Owner se anuncia como de solo lectura; el cuerpo es\n%s", body)
		}
		if len(list.callers) != 1 {
			t.Fatalf("lecturas = %d, se espera una", len(list.callers))
		}
		if list.callers[0].Role != auth.RoleOwner {
			t.Fatalf("la lectura viajó con el rol %q, se espera %q", list.callers[0].Role, auth.RoleOwner)
		}
	})

	t.Run(string(auth.RoleAdmin), func(t *testing.T) {
		settings, list, _, _, _ := areasSettings()
		list.areas = []dto.AreaRecord{areaRecord("Ventas", "Ana Pérez"), areaRecord("Soporte")}
		panel := buildAreasPanelForRole(t, settings, auth.RoleAdmin)

		rec := get(panel, pathSettingsAreas, "127.0.0.1:3002", authenticated())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s como Admin = %d, se espera 200", pathSettingsAreas, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{"Ventas", "Ana Pérez", "Soporte", "Solo el Owner administra las áreas"} {
			if !strings.Contains(body, want) {
				t.Fatalf("el documento del admin no muestra %q; el cuerpo es\n%s", want, body)
			}
		}
		// Sin formularios, sin token y sin un solo botón: el caso de uso le rechazaría cada escritura,
		// así que la página no le ofrece ninguna.
		for _, unwanted := range []string{`name="accion"`, `name="csrf"`, "<form", "<button"} {
			if strings.Contains(body, unwanted) {
				t.Fatalf("la página del admin ofrece %q; el cuerpo es\n%s", unwanted, body)
			}
		}
		if len(list.callers) != 1 || list.callers[0].Role != auth.RoleAdmin {
			t.Fatalf("la lectura del admin viajó como %+v, se espera una con su rol", list.callers)
		}
	})
}

// areaNameCell is the exact cell the areas table renders for one name: matching the whole span
// keeps «Área 0» from counting as a prefix of «Área 00».
func areaNameCell(name string) string {
	return `<span class="area-name">` + name + `</span>`
}

// TestAreasDocumentPaginatesCoversEveryRowOnce pins backlog row R4-001
// (review-af9acf0e24312ecb): the areas document reads and renders ONE page at a time with the
// board's fixed page size, states the page and the total, and walking the pages covers every area
// exactly once — no row lost, none repeated — while the read asked the store for exactly that page.
func TestAreasDocumentPaginatesCoversEveryRowOnce(t *testing.T) {
	settings, list, _, _, _ := areasSettings()
	const total = 30
	for i := 0; i < total; i++ {
		list.areas = append(list.areas, areaRecord(fmt.Sprintf("Área %02d", i)))
	}
	panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

	pages := []struct {
		query    string
		pageLine string
		wantPrev bool
		wantNext bool
		firstRow string
		lastRow  string
		excluded string
	}{
		{
			query: "", pageLine: "página 1 de 2", wantNext: true,
			firstRow: "Área 00", lastRow: "Área 24", excluded: "Área 25",
		},
		{
			query: "?page=2", pageLine: "página 2 de 2", wantPrev: true,
			firstRow: "Área 25", lastRow: "Área 29", excluded: "Área 00",
		},
	}

	seen := make(map[string]int, total)
	for _, page := range pages {
		rec := get(panel, pathSettingsAreas+page.query, "127.0.0.1:3002", authenticated())
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, se espera 200", pathSettingsAreas+page.query, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, page.pageLine) {
			t.Fatalf("el documento de %q no dice %q; el cuerpo es\n%s", page.query, page.pageLine, body)
		}
		if !strings.Contains(body, areaNameCell(page.firstRow)) || !strings.Contains(body, areaNameCell(page.lastRow)) {
			t.Fatalf("el documento de %q no trae las filas %q..%q", page.query, page.firstRow, page.lastRow)
		}
		if strings.Contains(body, areaNameCell(page.excluded)) {
			t.Fatalf("el documento de %q trae la fila ajena a esta página %q", page.query, page.excluded)
		}
		prev := strings.Contains(body, "← Página anterior")
		next := strings.Contains(body, "Página siguiente →")
		if prev != page.wantPrev || next != page.wantNext {
			t.Fatalf("paginación de %q = (anterior %v, siguiente %v), se esperaba (%v, %v)",
				page.query, prev, next, page.wantPrev, page.wantNext)
		}
		for i := 0; i < total; i++ {
			name := fmt.Sprintf("Área %02d", i)
			seen[name] += strings.Count(body, areaNameCell(name))
		}
	}

	for i := 0; i < total; i++ {
		name := fmt.Sprintf("Área %02d", i)
		if seen[name] != 1 {
			t.Fatalf("el área %q apareció %d veces entre las dos páginas, se esperaba exactamente 1", name, seen[name])
		}
	}

	// La lectura acotada: una página por carga, con el tamaño fijo y el desplazamiento correcto.
	if len(list.limits) != 2 || list.limits[0] != 25 || list.limits[1] != 25 {
		t.Fatalf("límites pedidos = %v, se esperaba el tamaño fijo 25 en cada carga", list.limits)
	}
	if len(list.offsets) != 2 || list.offsets[0] != 0 || list.offsets[1] != 25 {
		t.Fatalf("desplazamientos pedidos = %v, se esperaba 0 y 25", list.offsets)
	}
}

// TestAreasDocumentPageIsAViewAndARejectionWritesNothing pins the two bounds of the paginated
// document: a nonsense page is the first page (a page is a view, not an input to validate) and a
// page past the end still renders with the way back, and neither a bad page nor a semantically
// rejected action writes a single row.
func TestAreasDocumentPageIsAViewAndARejectionWritesNothing(t *testing.T) {
	t.Run("una página sin sentido es la primera y no escribe nada", func(t *testing.T) {
		for _, query := range []string{"?page=abc", "?page=0", "?page=-5"} {
			settings, list, create, rename, remove := areasSettings()
			list.areas = []dto.AreaRecord{areaRecord("Ventas"), areaRecord("Soporte"), areaRecord("Taller")}
			panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

			rec := get(panel, pathSettingsAreas+query, "127.0.0.1:3002", authenticated())
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s%s = %d, se espera 200", pathSettingsAreas, query, rec.Code)
			}
			body := rec.Body.String()
			for _, want := range []string{"Ventas", "Soporte", "Taller", "página 1"} {
				if !strings.Contains(body, want) {
					t.Fatalf("GET %s%s no muestra %q; el cuerpo es\n%s", pathSettingsAreas, query, want, body)
				}
			}
			if len(list.offsets) != 1 || list.offsets[0] != 0 {
				t.Fatalf("GET %s%s pidió el desplazamiento %v, se esperaba la primera página (0)", pathSettingsAreas, query, list.offsets)
			}
			if len(create.names) != 0 || len(rename.names) != 0 || len(remove.names) != 0 {
				t.Fatalf("una página sin sentido escribió: %d altas, %d renombrados, %d bajas",
					len(create.names), len(rename.names), len(remove.names))
			}
		}
	})

	t.Run("una página más allá del final rinde vacía con el enlace de vuelta", func(t *testing.T) {
		settings, list, _, _, _ := areasSettings()
		list.areas = []dto.AreaRecord{areaRecord("Ventas"), areaRecord("Soporte")}
		panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

		rec := get(panel, pathSettingsAreas+"?page=9", "127.0.0.1:3002", authenticated())
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s?page=9 = %d, se espera 200 con la página vacía", pathSettingsAreas, rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, areaNameCell("Ventas")) || strings.Contains(body, areaNameCell("Soporte")) {
			t.Fatalf("la página 9 trajo filas de la primera: el recorte no se aplicó; el cuerpo es\n%s", body)
		}
		if !strings.Contains(body, "← Página anterior") {
			t.Fatal("la página vacía no ofrece el enlace de vuelta")
		}
		if strings.Contains(body, "Página siguiente →") {
			t.Fatal("la página vacía ofreció «página siguiente»")
		}
	})

	t.Run("una acción rechazada re-renderiza la lista y no escribe nada", func(t *testing.T) {
		settings, list, create, rename, remove := areasSettings()
		list.areas = []dto.AreaRecord{areaRecord("Ventas"), areaRecord("Soporte")}
		rename.err = areaRejection("el nombre del área es obligatorio.")
		panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

		form := areaForm(actionRenameArea)
		form.Set(formAreaName, "Ventas")
		form.Set(formAreaNewName, "   ")
		rec := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), form)

		if rec.Code != http.StatusOK {
			t.Fatalf("POST de renombrado rechazado = %d, se espera 200 con la frase", rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{"el nombre del área es obligatorio.", "Ventas", "Soporte"} {
			if !strings.Contains(body, want) {
				t.Fatalf("el rechazo no muestra %q; el cuerpo es\n%s", want, body)
			}
		}
		if len(create.names) != 0 || len(remove.names) != 0 {
			t.Fatalf("el rechazo escribió: %d altas, %d bajas", len(create.names), len(remove.names))
		}
		if len(rename.names) != 1 {
			t.Fatalf("renombrados enviados = %d, se esperaba el intento rechazado y nada más", len(rename.names))
		}
	})
}

// TestAreasRefusesEveryRoleBelowOwnerAndAdmin pins the gate of the document: a staff member, a client,
// an unrecognized role and an account that may no longer act all answer the login, and NO use case is
// called, because a refused page has nothing to read.
func TestAreasRefusesEveryRoleBelowOwnerAndAdmin(t *testing.T) {
	cases := []struct {
		name     string
		standing dto.AccountEligibility
	}{
		{name: "staff", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleStaff)}},
		{name: "cliente", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleClient)}},
		{name: "rol desconocido", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: "fantasma"}},
		{name: "la cuenta ya no existe", standing: dto.AccountEligibility{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, list, create, rename, remove := areasSettings()
			panel := buildCatalogPanel(t, settings, tc.standing)

			rec := get(panel, pathSettingsAreas, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Fatalf("GET %s = %d → %q, se espera 303 /login",
					pathSettingsAreas, rec.Code, rec.Header().Get("Location"))
			}
			if len(list.callers) != 0 || len(create.names) != 0 || len(rename.names) != 0 || len(remove.names) != 0 {
				t.Fatalf("un rol sin permiso llegó a un caso de uso: %d lecturas, %d altas, %d renombrados, %d bajas",
					len(list.callers), len(create.names), len(rename.names), len(remove.names))
			}
		})
	}
}

// --- POST /settings/areas: the three actions ------------------------------

// TestAreasCreatePostsTheExactName pins the create half: the name reaches the use case EXACTLY as the
// person wrote it — the trimming and the idempotence by name are the use case's rules — and the answer
// is a 303 back to the list with the confirmation parked as an opaque token.
func TestAreasCreatePostsTheExactName(t *testing.T) {
	settings, _, create, rename, _ := areasSettings()
	panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

	form := areaForm(actionCreateArea)
	form.Set(formAreaName, "  Ventas  ")

	rec := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de alta = %d, se espera 303", rec.Code)
	}
	if got, want := rec.Header().Get("Location"), pathSettingsAreas; got != want {
		t.Fatalf("Location = %q, se espera %q", got, want)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie == nil {
		t.Fatal("el alta no aparcó la confirmación")
	}
	if len(create.names) != 1 || create.names[0] != "  Ventas  " {
		t.Fatalf("nombres = %q, se espera el texto tipeado sin recortar: el caso de uso es el que recorta", create.names)
	}
	if len(rename.names) != 0 {
		t.Fatalf("un alta llamó al renombrado: %v", rename.names)
	}
	if create.callers[0].Role != auth.RoleOwner {
		t.Fatalf("el alta viajó con el rol %q", create.callers[0].Role)
	}
}

// TestAreasRenameCarriesTheOldAndTheNewName pins the rename: the row's form posts the name it is
// renaming and the new one, and the use case receives both — the old name resolves the row, so the
// transport may not send the new one alone.
func TestAreasRenameCarriesTheOldAndTheNewName(t *testing.T) {
	settings, list, create, rename, _ := areasSettings()
	list.areas = []dto.AreaRecord{areaRecord("Ventas")}
	panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

	form := areaForm(actionRenameArea)
	form.Set(formAreaName, "Ventas")
	form.Set(formAreaNewName, "Comercial")

	rec := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de renombrado = %d, se espera 303", rec.Code)
	}
	if len(rename.names) != 1 || rename.names[0] != "Ventas" {
		t.Fatalf("nombres viejos = %q, se espera [Ventas]", rename.names)
	}
	if len(rename.newNames) != 1 || rename.newNames[0] != "Comercial" {
		t.Fatalf("nombres nuevos = %q, se espera [Comercial]", rename.newNames)
	}
	if len(create.names) != 0 {
		t.Fatalf("un renombrado llamó al alta: %v", create.names)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie == nil {
		t.Fatal("el renombrado no aparcó la confirmación")
	}
}

// TestAreasDeleteRendersTheConfirmationWithoutExecuting pins the first gate of the double gate (B6):
// the POST that names a deletion does NOT execute it — the use case is asked without its confirmation,
// writes nothing and answers what the deletion would affect — and the page renders that sentence with
// the area named and the second POST's button. A confirmation is never a redirect.
func TestAreasDeleteRendersTheConfirmationWithoutExecuting(t *testing.T) {
	settings, _, _, _, remove := areasSettings()
	panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

	form := areaForm(actionDeleteArea)
	form.Set(formAreaName, "Ventas")

	rec := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusOK {
		t.Fatalf("primer POST de eliminación = %d, se espera 200 con la confirmación", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("la confirmación redirigió a %q: un redirect descarta la consecuencia que hay que leer", got)
	}
	if len(remove.names) != 1 || remove.names[0] != "Ventas" {
		t.Fatalf("el área consultada = %q, se espera [Ventas]", remove.names)
	}
	if len(remove.confirms) != 1 || remove.confirms[0] {
		t.Fatalf("confirmaciones = %v, se espera [false]: el primer POST no ejecuta la baja", remove.confirms)
	}
	body := rec.Body.String()
	for _, want := range []string{
		html.EscapeString(areaDeletionPending("Ventas")),
		`value="eliminar-confirmado"`,
		`name="nombre" value="Ventas"`,
		"Eliminar «Ventas»",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("la confirmación no muestra %q; el cuerpo es\n%s", want, body)
		}
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatalf("la confirmación aparcó un aviso: %+v", cookie)
	}
}

// TestAreasDeleteExecutesOnTheSecondAction pins the second gate: its own action executes the deletion
// once — with the confirmation — and answers Post/Redirect/Get with the flash.
func TestAreasDeleteExecutesOnTheSecondAction(t *testing.T) {
	settings, _, _, _, remove := areasSettings()
	remove.result = dto.AreaDeletion{Name: "Ventas", DetachedTickets: 3}
	panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

	form := areaForm(actionConfirmDeleteArea)
	form.Set(formAreaName, "Ventas")

	rec := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("segundo POST de eliminación = %d, se espera 303", rec.Code)
	}
	if got, want := rec.Header().Get("Location"), pathSettingsAreas; got != want {
		t.Fatalf("Location = %q, se espera %q", got, want)
	}
	if len(remove.names) != 1 || remove.names[0] != "Ventas" {
		t.Fatalf("bajas = %q, se espera una sola de [Ventas]", remove.names)
	}
	if len(remove.confirms) != 1 || !remove.confirms[0] {
		t.Fatalf("confirmaciones = %v, se espera [true]", remove.confirms)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie == nil {
		t.Fatal("la baja no aparcó la confirmación")
	}
}

// TestAreasSemanticRejectionKeepsTheTypedValues pins the rejections the use case writes — the Owner
// rule, the ambiguous name, the not-found area — on the page: 200, the sentence verbatim, and the
// values the person typed back where they typed them, so a fix does not need retyping.
func TestAreasSemanticRejectionKeepsTheTypedValues(t *testing.T) {
	t.Run("alta", func(t *testing.T) {
		const sentence = "el nombre del área es obligatorio."

		settings, list, create, _, _ := areasSettings()
		list.areas = []dto.AreaRecord{areaRecord("Soporte")}
		create.err = areaRejection(sentence)
		panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

		form := areaForm(actionCreateArea)
		form.Set(formAreaName, "Ventas")

		rec := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), form)

		if rec.Code != http.StatusOK {
			t.Fatalf("rechazo semántico = %d, se espera 200", rec.Code)
		}
		body := rec.Body.String()
		if count := strings.Count(body, html.EscapeString(sentence)); count != 1 {
			t.Fatalf("la sentencia del caso de uso aparece %d veces, se espera una", count)
		}
		if !strings.Contains(body, `name="nombre" type="text" maxlength="50" value="Ventas"`) {
			t.Fatalf("el formulario no devuelve el nombre tipeado; el cuerpo es\n%s", body)
		}
		if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
			t.Fatalf("un rechazo aparcó un aviso: %+v", cookie)
		}
		if len(list.callers) != 1 {
			t.Fatalf("lecturas = %d, se espera una: el rechazo no reemplaza la lista", len(list.callers))
		}
	})

	t.Run("renombrado", func(t *testing.T) {
		const sentence = "hay más de un área que coincide con 'Ventas': usá el nombre exacto del área."

		settings, list, _, rename, _ := areasSettings()
		list.areas = []dto.AreaRecord{areaRecord("Ventas")}
		rename.err = areaRejection(sentence)
		panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

		form := areaForm(actionRenameArea)
		form.Set(formAreaName, "Ventas")
		form.Set(formAreaNewName, "Comercial")

		rec := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), form)

		if rec.Code != http.StatusOK {
			t.Fatalf("rechazo del renombrado = %d, se espera 200", rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, html.EscapeString(sentence)) {
			t.Fatalf("el documento no lleva la sentencia del caso de uso; el cuerpo es\n%s", body)
		}
		// El valor tipeado vuelve a la fila que se estaba renombrando, no a otra.
		if !strings.Contains(body, `value="Comercial"`) {
			t.Fatalf("el renombrado perdió el nombre nuevo tipeado; el cuerpo es\n%s", body)
		}
		if got := strings.Count(body, `name="nombre" value="Ventas"`); got != 2 {
			t.Fatalf("la fila «Ventas» tiene %d formularios, se esperan dos (renombrar y eliminar)", got)
		}
	})
}

// TestAreasStoreFailuresAre500 pins S-C2's rule on this screen: a broken store is the one 500 — never
// an empty list dressed as "no hay áreas" and never a redirect that would disguise it.
func TestAreasStoreFailuresAre500(t *testing.T) {
	t.Run("la lectura", func(t *testing.T) {
		settings, list, _, _, _ := areasSettings()
		list.err = errors.New("disco lleno")
		panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)
		logs := captureLog(t)

		rec := get(panel, pathSettingsAreas, "127.0.0.1:3002", authenticated())

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET con el almacén roto = %d, se espera 500", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "" {
			t.Fatalf("un almacén roto redirigió a %q", got)
		}
		if !strings.Contains(rec.Body.String(), msgInternal) {
			t.Fatalf("el 500 no dice %q", msgInternal)
		}
		if !strings.Contains(logs.String(), "no se pudieron leer las áreas") {
			t.Fatalf("no se registró la causa; el log es %q", logs.String())
		}
	})

	cases := []struct {
		name   string
		action string
		build  func(*stubAreaCreate, *stubAreaRename, *stubAreaDelete)
	}{
		{
			name:   "el alta",
			action: actionCreateArea,
			build: func(create *stubAreaCreate, _ *stubAreaRename, _ *stubAreaDelete) {
				create.err = errors.New("disco lleno")
			},
		},
		{
			name:   "el renombrado",
			action: actionRenameArea,
			build: func(_ *stubAreaCreate, rename *stubAreaRename, _ *stubAreaDelete) {
				rename.err = errors.New("disco lleno")
			},
		},
		{
			name:   "la baja confirmada",
			action: actionConfirmDeleteArea,
			build: func(_ *stubAreaCreate, _ *stubAreaRename, remove *stubAreaDelete) {
				remove.err = errors.New("disco lleno")
			},
		},
		{
			name:   "la medición de la baja",
			action: actionDeleteArea,
			build: func(_ *stubAreaCreate, _ *stubAreaRename, remove *stubAreaDelete) {
				remove.err = errors.New("disco lleno")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, _, create, rename, remove := areasSettings()
			tc.build(create, rename, remove)
			panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)
			logs := captureLog(t)

			form := areaForm(tc.action)
			form.Set(formAreaName, "Ventas")
			form.Set(formAreaNewName, "Comercial")

			rec := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), form)

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("POST %s con el almacén roto = %d, se espera 500", tc.action, rec.Code)
			}
			if got := rec.Header().Get("Location"); got != "" {
				t.Fatalf("un almacén roto redirigió a %q; no puede disfrazarse de 303", got)
			}
			if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
				t.Fatalf("un 500 aparcó un aviso: %+v", cookie)
			}
			if !strings.Contains(logs.String(), "la acción sobre las áreas falló") &&
				!strings.Contains(logs.String(), "no se pudo medir la eliminación del área") {
				t.Fatalf("no se registró la causa; el log es %q", logs.String())
			}
		})
	}
}

// TestAreasPostWithoutCSRFIs403 pins B1's "403 sin efectos" on this screen: the double-submit is
// verified BEFORE any use case, so a submission with a missing or mismatched token cannot read, write
// or disclose anything.
func TestAreasPostWithoutCSRFIs403(t *testing.T) {
	cases := []struct {
		name  string
		build func() url.Values
	}{
		{
			name: "sin token en el formulario",
			build: func() url.Values {
				form := areaForm(actionDeleteArea)
				form.Del(formFieldCSRF)
				return form
			},
		},
		{
			name: "token distinto del de la cookie",
			build: func() url.Values {
				form := areaForm(actionConfirmDeleteArea)
				form.Set(formFieldCSRF, strings.Repeat("b", 43))
				return form
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, list, create, rename, remove := areasSettings()
			panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

			rec := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), tc.build())

			if rec.Code != http.StatusForbidden {
				t.Fatalf("POST sin CSRF válido = %d, se espera 403", rec.Code)
			}
			if got := rec.Header().Get("Location"); got != "" {
				t.Fatalf("el 403 redirigió a %q", got)
			}
			if len(list.callers) != 0 || len(create.names) != 0 || len(rename.names) != 0 || len(remove.names) != 0 {
				t.Fatalf("un POST sin token llegó a un caso de uso: %d lecturas, %d altas, %d renombrados, %d bajas",
					len(list.callers), len(create.names), len(rename.names), len(remove.names))
			}
		})
	}
}

// TestAreasRefusesAnotherVerb pins the Spanish 405 of the route: the method is decided inside the
// document's handler, and the refusal names BOTH methods the route accepts instead of the half a mux
// pattern happened to match.
func TestAreasRefusesAnotherVerb(t *testing.T) {
	settings, list, create, rename, remove := areasSettings()
	panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

	rec := issue(panel, http.MethodPut, pathSettingsAreas, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT %s = %d, se espera 405", pathSettingsAreas, rec.Code)
	}
	if got, want := rec.Header().Get("Allow"), "POST, GET"; got != want {
		t.Fatalf("Allow = %q, se espera %q", got, want)
	}
	if !strings.Contains(rec.Body.String(), msgMethodNotAllowed) {
		t.Fatalf("el 405 no es un documento en español con la frase del panel; el cuerpo es\n%s", rec.Body.String())
	}
	if len(list.callers) != 0 || len(create.names) != 0 || len(rename.names) != 0 || len(remove.names) != 0 {
		t.Fatal("un método que la ruta no acepta llegó a un caso de uso")
	}
}

// TestAreasRefusesAnUnknownAction pins the dispatcher's refusal: a POST that names no action — or one
// this route does not have — is NOT a method problem. It answers the document (200) with the panel's
// sentence and executes nothing; the 405 is reserved for a verb the route does not accept (advisory
// R2-001 of review-7b3bf86d7f351168).
func TestAreasRefusesAnUnknownAction(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(url.Values)
	}{
		{name: "sin accion", mutate: func(form url.Values) { form.Del(formAreaAction) }},
		{name: "una acción que no existe", mutate: func(form url.Values) { form.Set(formAreaAction, "borrar_todo") }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, list, create, rename, remove := areasSettings()
			list.areas = []dto.AreaRecord{areaRecord("Ventas")}
			panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

			form := areaForm(actionConfirmDeleteArea)
			tc.mutate(form)

			rec := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), form)

			if rec.Code != http.StatusOK {
				t.Fatalf("POST %s = %d, se espera 200 con la frase del panel", tc.name, rec.Code)
			}
			if got := rec.Header().Get("Allow"); got != "" {
				t.Fatalf("Allow = %q, se espera vacío: el verbo es el que la ruta acepta", got)
			}
			if !strings.Contains(rec.Body.String(), msgUnknownAction) {
				t.Fatalf("el documento no dice %q; el cuerpo es\n%s", msgUnknownAction, rec.Body.String())
			}
			// El documento se arma igual que cualquier otro —la lista es su cuerpo— pero no se ejecuta
			// ninguna operación.
			if len(list.callers) != 1 {
				t.Fatalf("lecturas = %d, se espera una: el documento muestra la lista del negocio", len(list.callers))
			}
			if len(create.names) != 0 || len(rename.names) != 0 || len(remove.names) != 0 {
				t.Fatalf("un envío sin acción ejecutó algo: %d altas, %d renombrados, %d bajas",
					len(create.names), len(rename.names), len(remove.names))
			}
		})
	}
}

// TestAreasAdminMutationIsRefusedByTheUseCase pins where the Owner rule lives: the transport has no
// second copy of it, so an admin's mutation REACHES the use case and the page renders the sentence the
// use case wrote — over a document with no forms, because the page is drawn for a reader.
func TestAreasAdminMutationIsRefusedByTheUseCase(t *testing.T) {
	const sentence = "solo el Owner puede administrar las áreas del negocio."

	settings, _, create, _, _ := areasSettings()
	create.err = domain.NewSemanticError(domain.CodeRoleNotAllowed, sentence)
	panel := buildAreasPanelForRole(t, settings, auth.RoleAdmin)

	form := areaForm(actionCreateArea)
	form.Set(formAreaName, "Ventas")

	rec := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusOK {
		t.Fatalf("un admin que intenta administrar = %d, se espera 200 con la sentencia", rec.Code)
	}
	if len(create.callers) != 1 || create.callers[0].Role != auth.RoleAdmin {
		t.Fatalf("la escritura del admin no llegó al caso de uso: %+v", create.callers)
	}
	body := rec.Body.String()
	if !strings.Contains(body, html.EscapeString(sentence)) {
		t.Fatalf("el documento no lleva la sentencia del caso de uso; el cuerpo es\n%s", body)
	}
	if strings.Contains(body, `name="accion"`) || strings.Contains(body, `name="csrf"`) {
		t.Fatalf("la página del admin devolvió formularios que el caso de uso rechaza; el cuerpo es\n%s", body)
	}
}

// TestAreasFlashIsShownOnce pins B5's one-shot rule on this screen: the confirmation is a
// server-authored sentence behind an opaque token, shown by exactly one load — the load that shows it
// also deletes the cookie, so the next one is silent.
func TestAreasFlashIsShownOnce(t *testing.T) {
	settings, _, _, _, remove := areasSettings()
	remove.result = dto.AreaDeletion{Name: "Ventas"}
	panel := buildAreasPanelForRole(t, settings, auth.RoleOwner)

	form := areaForm(actionConfirmDeleteArea)
	form.Set(formAreaName, "Ventas")

	saved := post(panel, pathSettingsAreas, "127.0.0.1:3002", boardCookies(), form)

	if saved.Code != http.StatusSeeOther {
		t.Fatalf("POST de baja = %d, se espera 303", saved.Code)
	}
	cookie := responseCookie(t, saved, flashCookieName)
	if cookie == nil {
		t.Fatal("el 303 no aparcó la confirmación")
	}
	if strings.Contains(cookie.Value, " ") || strings.Contains(cookie.Value, msgOperationDone) {
		t.Fatalf("la cookie lleva el TEXTO del aviso (%q): el cliente nunca sostiene la frase", cookie.Value)
	}

	withFlash := map[string]string{
		sessionCookieName: "cookie-token",
		flashCookieName:   cookie.Value,
	}
	shown := get(panel, pathSettingsAreas, "127.0.0.1:3002", withFlash)
	if shown.Code != http.StatusOK {
		t.Fatalf("GET con el aviso = %d, se espera 200", shown.Code)
	}
	if count := strings.Count(shown.Body.String(), msgOperationDone); count != 1 {
		t.Fatalf("la confirmación aparece %d veces, se espera una", count)
	}
	if deletion := responseCookie(t, shown, flashCookieName); deletion == nil || deletion.MaxAge >= 0 {
		t.Fatal("la carga que mostró el aviso no lo borró: se vería dos veces")
	}

	again := get(panel, pathSettingsAreas, "127.0.0.1:3002", withFlash)
	if strings.Contains(again.Body.String(), msgOperationDone) {
		t.Fatal("el aviso se mostró dos veces: el token debe ser de un solo uso")
	}
}

// --- composition ----------------------------------------------------------

// TestNewHandlerRefusesAnIncompleteSettingsSurface pins the fail-closed wiring: the settings surface
// must arrive complete, one message per missing port, because the alternative is a screen that panics
// on the request that needed the missing piece.
func TestNewHandlerRefusesAnIncompleteSettingsSurface(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*SettingsDependencies)
	}{
		{name: "sin búsqueda", mutate: func(d *SettingsDependencies) { d.CatalogSearch = nil }},
		{name: "sin alta", mutate: func(d *SettingsDependencies) { d.CatalogCreate = nil }},
		{name: "sin edición", mutate: func(d *SettingsDependencies) { d.CatalogUpdate = nil }},
		{name: "sin lectura de duraciones", mutate: func(d *SettingsDependencies) { d.CatalogDurationsRead = nil }},
		{name: "sin guardado de duraciones", mutate: func(d *SettingsDependencies) { d.CatalogDurationsWrite = nil }},
		{name: "sin listado de áreas", mutate: func(d *SettingsDependencies) { d.AreaList = nil }},
		{name: "sin alta de áreas", mutate: func(d *SettingsDependencies) { d.AreaCreate = nil }},
		{name: "sin renombrado de áreas", mutate: func(d *SettingsDependencies) { d.AreaRename = nil }},
		{name: "sin baja de áreas", mutate: func(d *SettingsDependencies) { d.AreaDelete = nil }},
		{name: "sin listado de cuentas internas", mutate: func(d *SettingsDependencies) { d.InternalAccounts = nil }},
		{name: "sin alta de cuentas internas", mutate: func(d *SettingsDependencies) { d.InternalAccountCreate = nil }},
		{name: "sin edición de cuentas internas", mutate: func(d *SettingsDependencies) { d.InternalAccountUpdate = nil }},
		{name: "sin lectura de horarios", mutate: func(d *SettingsDependencies) { d.ScheduleRead = nil }},
		{name: "sin guardado del horario semanal", mutate: func(d *SettingsDependencies) { d.ScheduleSet = nil }},
		{name: "sin alta de excepciones de horario", mutate: func(d *SettingsDependencies) { d.ScheduleExceptionAdd = nil }},
		{name: "sin baja de excepciones de horario", mutate: func(d *SettingsDependencies) { d.ScheduleExceptionRemove = nil }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := panelSettingsFakes()
			tc.mutate(settings)

			_, err := NewHandler(Dependencies{
				Sessions: &stubSessions{},
				Login:    stubLogin{},
				Lockout:  stubLockout{},
				Assets:   Assets{},
				Board:    panelBoardFakes(),
				Workflow: panelWorkflowFakes(),
				Settings: settings,
				Clients:  panelClientsFakes(),
				Reports:  panelReportsFakes(),
				Loyalty:  panelLoyaltyFakes(),
			})
			if err == nil {
				t.Fatal("NewHandler() = nil error, se espera el rechazo fail-closed")
			}
		})
	}

	t.Run("sin settings", func(t *testing.T) {
		_, err := NewHandler(Dependencies{
			Sessions: &stubSessions{},
			Login:    stubLogin{},
			Lockout:  stubLockout{},
			Assets:   Assets{},
			Board:    panelBoardFakes(),
			Workflow: panelWorkflowFakes(),
			Clients:  panelClientsFakes(),
			Reports:  panelReportsFakes(),
			Loyalty:  panelLoyaltyFakes(),
		})
		if err == nil {
			t.Fatal("NewHandler() = nil error, se espera el rechazo de un panel sin settings")
		}
	})
}

// --- doubles and fixtures of the team screen (T6 S3a/S3b) -------------------

// stubInternalAccounts is RF16's team read: it records the caller of every call and answers the
// accounts a test scripts. An empty list is a business with no internal accounts yet, which is a
// valid answer and never an error.
type stubInternalAccounts struct {
	callers  []auth.Caller
	accounts []domain.InternalAccount
	err      error
}

func (s *stubInternalAccounts) List(_ context.Context, caller auth.Caller) (dto.InternalAccountListResult, error) {
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.InternalAccountListResult{}, s.err
	}
	return dto.InternalAccountListResult{Accounts: s.accounts}, nil
}

// stubInternalAccountCreate is RF16's account creation: the CARRIER the transport built is what the
// suite reads — including that the plaintext password is the only place a credential appears — and a
// scripted error is the use case refusing.
type stubInternalAccountCreate struct {
	inputs  []dto.InternalAccountInput
	callers []auth.Caller
	record  dto.InternalAccountRecord
	err     error
}

func (s *stubInternalAccountCreate) Create(_ context.Context, caller auth.Caller, account dto.InternalAccountInput) (dto.InternalAccountRecord, error) {
	s.inputs = append(s.inputs, account)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.InternalAccountRecord{}, s.err
	}
	return s.record, nil
}

// stubInternalAccountUpdate is the edit of one account's role and flags.
type stubInternalAccountUpdate struct {
	inputs  []dto.InternalAccountUpdateInput
	callers []auth.Caller
	err     error
}

func (s *stubInternalAccountUpdate) Update(_ context.Context, caller auth.Caller, account dto.InternalAccountUpdateInput) error {
	s.inputs = append(s.inputs, account)
	s.callers = append(s.callers, caller)
	return s.err
}

// staffSettings is the settings wiring of the team suite: the team read and the two writes, all
// addressable by the test that scripts them. The catalog and the areas keep their zero-value doubles:
// the team screen never calls them, and NewHandler refuses a partial surface.
func staffSettings() (*SettingsDependencies, *stubInternalAccounts) {
	settings, team, _, _ := staffWritableSettings()
	return settings, team
}

// staffWritableSettings is the same wiring with the two write doubles exposed.
func staffWritableSettings() (*SettingsDependencies, *stubInternalAccounts, *stubInternalAccountCreate, *stubInternalAccountUpdate) {
	team, create, update := &stubInternalAccounts{}, &stubInternalAccountCreate{}, &stubInternalAccountUpdate{}
	settings := panelSettingsFakes()
	settings.InternalAccounts, settings.InternalAccountCreate, settings.InternalAccountUpdate = team, create, update
	return settings, team, create, update
}

// buildStaffPanelForRole is the team suite's panel: the panel's real identity chain (session →
// Accounts.AccountEligibility → auth.Caller) with the settings wiring of the screen.
func buildStaffPanelForRole(t *testing.T, settings *SettingsDependencies, role auth.Role) *Handler {
	t.Helper()
	return buildCatalogPanelForRole(t, settings, role)
}

// teamFixture is the team the screen lists: the Owner, a bookable staff member with an explicit zero
// buffer and a deactivated admin with the schema's NULL buffer.
func teamFixture() []domain.InternalAccount {
	zero := 0
	return []domain.InternalAccount{
		{
			ID:          "00000000-0000-4000-8000-000000000001",
			DisplayName: "Dueña del negocio",
			Email:       "owner@example.com",
			Role:        string(auth.RoleOwner),
			IsActive:    true,
		},
		{
			ID:            "00000000-0000-4000-8000-000000000002",
			DisplayName:   "Ana Pérez",
			Email:         "ana@example.com",
			Role:          string(auth.RoleStaff),
			IsActive:      true,
			IsBookable:    true,
			BufferMinutes: &zero,
		},
		{
			ID:          "00000000-0000-4000-8000-000000000003",
			DisplayName: "Beto Ruiz",
			Email:       "beto@example.com",
			Role:        string(auth.RoleAdmin),
			IsActive:    false,
		},
	}
}

const (
	// staffTypedPassword is the credential a test types into the creation form. It is a fake secret of
	// the suite and it must never appear in a body, a DTO or a log line — that is what the tests below
	// assert.
	staffTypedPassword = "clave-de-prueba-1234"

	ownerAccountID = "00000000-0000-4000-8000-000000000001"
	staffAccountID = "00000000-0000-4000-8000-000000000002"
)

// staffCreateSubmission is one creation submission: the five fields the form has, with the CSRF token.
func staffCreateSubmission(fields map[string]string) url.Values {
	complete := map[string]string{
		formAccountEmail:    "nueva@example.com",
		formAccountName:     "Carla Gómez",
		formAccountPassword: staffTypedPassword,
		formAccountRole:     string(auth.RoleStaff),
		formAccountBookable: "0",
		formAccountBuffer:   "",
	}
	for name, value := range fields {
		complete[name] = value
	}
	form := boardForm(complete)
	form.Set(formStaffAction, actionCreateAccount)
	return form
}

// staffEditSubmission is one row submission.
func staffEditSubmission(fields map[string]string) url.Values {
	complete := map[string]string{
		formAccountID:       staffAccountID,
		formAccountRole:     string(auth.RoleStaff),
		formAccountActive:   "1",
		formAccountBookable: "1",
		formAccountBuffer:   "15",
	}
	for name, value := range fields {
		complete[name] = value
	}
	form := boardForm(complete)
	form.Set(formStaffAction, actionEditAccount)
	return form
}

// --- GET /settings/staff: who reads it and what it shows --------------------

// TestStaffListRendersForOwnerAndAdmin pins the document of RF16's team screen: the Owner and the
// Admin see one row per internal account with its name, its identity, its role, its active flag, its
// bookable flag and its buffer — and a name configured nowhere falls back to the address, never to
// the UUID.
func TestStaffListRendersForOwnerAndAdmin(t *testing.T) {
	for _, role := range []auth.Role{auth.RoleOwner, auth.RoleAdmin} {
		t.Run(string(role), func(t *testing.T) {
			settings, team := staffSettings()
			team.accounts = teamFixture()
			panel := buildStaffPanelForRole(t, settings, role)

			rec := get(panel, pathSettingsStaff, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s como %s = %d, se espera 200", pathSettingsStaff, role, rec.Code)
			}
			body := rec.Body.String()
			for _, want := range []string{
				// El nombre humano y la identidad de la cuenta, en la misma columna.
				"Dueña del negocio", "owner@example.com",
				"Ana Pérez", "ana@example.com",
				"Beto Ruiz",
				// El rol que el panel nombra, y las dos banderas con sus palabras.
				"Owner", "Admin", "Staff",
				"activa", "desactivada",
				"agendable", "no agendable",
				// El buffer: el 0 explícito y el NULL del esquema se leen distinto.
				"0 min", "sin buffer configurado",
			} {
				if !strings.Contains(body, want) {
					t.Fatalf("el documento no muestra %q; el cuerpo es\n%s", want, body)
				}
			}
			if len(team.callers) != 1 {
				t.Fatalf("lecturas = %d, se espera una", len(team.callers))
			}
			if team.callers[0].Role != role {
				t.Fatalf("la lectura viajó con el rol %q, se espera %q", team.callers[0].Role, role)
			}
		})
	}
}

// TestStaffRefusesEveryRoleBelowOwnerAndAdmin pins the gate of the document: a staff member, a client,
// an unrecognized role and an account that may no longer act all answer the login, with NO use case
// called — a refused page has nothing to read, and the team is not enumerable from below.
func TestStaffRefusesEveryRoleBelowOwnerAndAdmin(t *testing.T) {
	cases := []struct {
		name     string
		standing dto.AccountEligibility
	}{
		{name: "staff", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleStaff)}},
		{name: "cliente", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleClient)}},
		{name: "rol desconocido", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: "fantasma"}},
		{name: "la cuenta ya no existe", standing: dto.AccountEligibility{}},
		// RF13: la cuenta desactivada no puede actuar. La sesión sigue en la base y esta es la carga que
		// la deja de valer — el panel no re-implementa la revocación, la lee de las filas.
		{name: "cuenta desactivada", standing: dto.AccountEligibility{Exists: true, Enabled: false, Role: string(auth.RoleStaff)}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team := staffSettings()
			team.accounts = teamFixture()
			panel := buildCatalogPanel(t, settings, tc.standing)

			rec := get(panel, pathSettingsStaff, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Fatalf("GET %s = %d → %q, se espera 303 /login",
					pathSettingsStaff, rec.Code, rec.Header().Get("Location"))
			}
			if len(team.callers) != 0 {
				t.Fatalf("un rol sin permiso llegó al caso de uso: %d lecturas", len(team.callers))
			}
		})
	}
}

// TestStaffWriteIsRefusedBeforeTheUseCase pins the identities the panel does not even hand to a use
// case: a client, an unrecognized role, a deactivated account (RF13: the session stops being valid on
// the next request) and an account that no longer exists. All four answer the login, and not one call
// reaches the team.
func TestStaffWriteIsRefusedBeforeTheUseCase(t *testing.T) {
	cases := []struct {
		name     string
		standing dto.AccountEligibility
	}{
		{name: "cliente", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleClient)}},
		{name: "rol desconocido", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: "fantasma"}},
		// La regla de RF13, con la sesión todavía en la base: la cuenta desactivada no escribe nada.
		{name: "cuenta desactivada", standing: dto.AccountEligibility{Exists: true, Enabled: false, Role: string(auth.RoleAdmin)}},
		{name: "la cuenta ya no existe", standing: dto.AccountEligibility{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team, create, update := staffWritableSettings()
			team.accounts = teamFixture()
			panel := buildCatalogPanel(t, settings, tc.standing)

			rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), staffCreateSubmission(nil))

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Fatalf("POST %s = %d → %q, se espera 303 /login",
					pathSettingsStaff, rec.Code, rec.Header().Get("Location"))
			}
			if len(create.inputs) != 0 || len(update.inputs) != 0 {
				t.Fatalf("una identidad que no puede actuar llegó a un caso de uso: %d altas, %d ediciones",
					len(create.inputs), len(update.inputs))
			}
		})
	}
}

// TestStaffWriteOfAStaffCallerAnswersTheUseCaseSentence pins the panel's write convention on the one
// case where the transport DOES hand the request over: a staff member is an internal, active account, so
// it is a valid caller and the refusal is the USE CASE's — an admin-only rule downstream, phrased once.
// The transport adds no second gate and rewrites no sentence; it renders what the use case answered.
func TestStaffWriteOfAStaffCallerAnswersTheUseCaseSentence(t *testing.T) {
	settings, team, create, _ := staffWritableSettings()
	team.accounts = teamFixture()
	create.err = domain.NewSemanticError(usecase.CodeRoleNotAllowed,
		"solo el Owner y el Admin pueden administrar las cuentas del equipo.")
	panel := buildStaffPanelForRole(t, settings, auth.RoleStaff)

	rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), staffCreateSubmission(nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("POST de un staff = %d, se espera 200 con la sentencia del caso de uso", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("el rechazo redirigió a %q: la sentencia se perdería", got)
	}
	if !strings.Contains(rec.Body.String(), "solo el Owner y el Admin pueden administrar las cuentas del equipo.") {
		t.Fatalf("el documento no lleva la sentencia del caso de uso; el cuerpo es\n%s", rec.Body.String())
	}
	if len(create.inputs) != 1 {
		t.Fatalf("llamadas al alta = %d, se espera una: el rechazo es del caso de uso", len(create.inputs))
	}
}

// TestStaffEmptyListSaysSoWithoutATable pins the empty state: no rows is its own sentence, not an
// empty table with a header and nothing under it.
func TestStaffEmptyListSaysSoWithoutATable(t *testing.T) {
	settings, team := staffSettings()
	team.accounts = nil
	panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsStaff, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s sin cuentas = %d, se espera 200", pathSettingsStaff, rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "todavía no tiene cuentas internas") {
		t.Fatalf("el estado vacío no tiene su propia frase; el cuerpo es\n%s", body)
	}
	if strings.Contains(body, "<table") {
		t.Fatalf("el estado vacío renderiza una tabla sin filas; el cuerpo es\n%s", body)
	}
}

// TestStaffReadFailureIs500 pins the one 500: a broken store is never an empty list dressed as "no
// hay cuentas", which would be a different and false answer (S-C2's rule).
func TestStaffReadFailureIs500(t *testing.T) {
	settings, team := staffSettings()
	team.err = errors.New("disco lleno")
	panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsStaff, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET %s con el almacén roto = %d, se espera 500", pathSettingsStaff, rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, msgInternal) {
		t.Fatalf("el 500 no es el documento del panel; el cuerpo es\n%s", body)
	}
}

// TestStaffRefusesAnotherVerb pins the route's two methods: the 405 is the panel's Spanish document
// with `Allow: POST, GET`, and no use case is reached.
func TestStaffRefusesAnotherVerb(t *testing.T) {
	settings, team, create, update := staffWritableSettings()
	panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

	rec := issue(panel, http.MethodPut, pathSettingsStaff, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT %s = %d, se espera 405", pathSettingsStaff, rec.Code)
	}
	if got, want := rec.Header().Get("Allow"), "POST, GET"; got != want {
		t.Fatalf("Allow = %q, se espera %q", got, want)
	}
	if !strings.Contains(rec.Body.String(), msgMethodNotAllowed) {
		t.Fatalf("el 405 no es un documento en español con la frase del panel; el cuerpo es\n%s", rec.Body.String())
	}
	if len(team.callers) != 0 || len(create.inputs) != 0 || len(update.inputs) != 0 {
		t.Fatal("un método que la ruta no acepta llegó a un caso de uso")
	}
}

// TestStaffPageCarriesTheFormsAndSaysWhatItCannotDo pins the other half of S3b: the page is writable.
// It carries one creation form and one edit form per row, both with the CSRF field, and it states in
// its own words what it cannot do — no password reset, no delete, and the Owner row's role and active
// flag are not up for change.
func TestStaffPageCarriesTheFormsAndSaysWhatItCannotDo(t *testing.T) {
	settings, team := staffSettings()
	team.accounts = teamFixture()
	panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsStaff, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, se espera 200", pathSettingsStaff, rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<form method="post" action="/settings/staff"`,
		`name="csrf"`,
		// Una forma por fila, cada una atada a su cuenta por el id oculto.
		`name="id" value="` + ownerAccountID + `"`,
		`name="id" value="` + staffAccountID + `"`,
		`value="editar"`,
		`value="crear"`,
		`type="password"`,
		`autocomplete="new-password"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("el documento no trae %q; el cuerpo es\n%s", want, body)
		}
	}
	if got := rec.Header().Get("Set-Cookie"); !strings.Contains(got, csrfCookieName) {
		t.Fatalf("la pantalla con formularios no emitió el token CSRF: %q", got)
	}
	// Lo que no hace, dicho con sus palabras.
	for _, want := range []string{"reemplazar una contraseña", "borrar una cuenta", "sin dueño"} {
		if !strings.Contains(body, want) {
			t.Fatalf("la pantalla no dice que no puede %q; el cuerpo es\n%s", want, body)
		}
	}
}

// TestStaffSemanticRejectionBecomesTheNotice pins the other half of the read's answer: a business
// refusal is a 200 with the sentence the use case wrote — never a 500, and never an empty list that
// would claim the business has no team.
func TestStaffSemanticRejectionBecomesTheNotice(t *testing.T) {
	settings, team := staffSettings()
	team.err = domain.NewSemanticError(domain.CodeRoleNotAllowed,
		"solo el Owner y el Admin pueden ver las cuentas del equipo.")
	panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsStaff, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s con un rechazo semántico = %d, se espera 200 con el aviso", pathSettingsStaff, rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "solo el Owner y el Admin pueden ver las cuentas del equipo.") {
		t.Fatalf("el rechazo del caso de uso no llegó al documento; el cuerpo es\n%s", body)
	}
	if strings.Contains(body, "todavía no tiene cuentas internas") {
		t.Fatalf("un rechazo se renderizó como un equipo vacío; el cuerpo es\n%s", body)
	}
}

// --- POST /settings/staff: the two writes ----------------------------------

// TestStaffCreatePostsTheExactCarrier pins the creation path end to end: the form's five fields reach
// the use case as the carrier it takes, the caller travels with its role, the write redirects (303, so
// a reload never repeats it) and the confirmation travels as an opaque token.
func TestStaffCreatePostsTheExactCarrier(t *testing.T) {
	settings, _, create, update := staffWritableSettings()
	panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

	rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), staffCreateSubmission(map[string]string{
		formAccountEmail:    "carla@example.com",
		formAccountName:     "Carla Gómez",
		formAccountRole:     string(auth.RoleAdmin),
		formAccountBookable: "1",
		formAccountBuffer:   "15",
	}))

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != pathSettingsStaff {
		t.Fatalf("POST de alta = %d → %q, se espera 303 %s",
			rec.Code, rec.Header().Get("Location"), pathSettingsStaff)
	}
	if len(update.inputs) != 0 {
		t.Fatalf("una alta llegó a la edición: %d", len(update.inputs))
	}
	if len(create.inputs) != 1 {
		t.Fatalf("altas = %d, se espera una", len(create.inputs))
	}
	got := create.inputs[0]
	if got.Email != "carla@example.com" || got.DisplayName != "Carla Gómez" || got.Role != string(auth.RoleAdmin) {
		t.Fatalf("carrier = %+v, se esperaban los valores tipeados", got)
	}
	if !got.IsBookable {
		t.Fatalf("carrier = %+v, se esperaba agendable", got)
	}
	if got.BufferMinutes == nil || *got.BufferMinutes != 15 {
		t.Fatalf("buffer = %v, se esperaban 15 minutos", got.BufferMinutes)
	}
	if got.Password != staffTypedPassword {
		t.Fatal("el carrier no llevó la contraseña tipeada: el caso de uso no podría hashearla")
	}
	if create.callers[0].Role != auth.RoleOwner {
		t.Fatalf("el alta viajó con el rol %q, se espera el del que la hizo", create.callers[0].Role)
	}
	cookie := responseCookie(t, rec, flashCookieName)
	if cookie == nil {
		t.Fatal("el 303 no aparcó la confirmación")
	}
	if strings.Contains(cookie.Value, msgOperationDone) {
		t.Fatalf("la cookie lleva el TEXTO del aviso (%q)", cookie.Value)
	}
	// El alta no adelanta la contraseña en ninguna forma.
	if body := rec.Body.String(); strings.Contains(body, staffTypedPassword) {
		t.Fatalf("la respuesta del alta repite la contraseña; el cuerpo es\n%s", body)
	}
}

// TestStaffCreateAnEmptyBufferIsTheSchemaNull pins the one decision the transport makes about a value:
// an empty cell is the DTO's nil (the column's NULL, "no buffer configured"), never 0 — the two facts
// the schema keeps apart.
func TestStaffCreateAnEmptyBufferIsTheSchemaNull(t *testing.T) {
	settings, _, create, _ := staffWritableSettings()
	panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

	rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), staffCreateSubmission(map[string]string{
		formAccountBuffer: "",
	}))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de alta con el buffer vacío = %d, se espera 303", rec.Code)
	}
	if len(create.inputs) != 1 {
		t.Fatalf("altas = %d, se espera una", len(create.inputs))
	}
	if create.inputs[0].BufferMinutes != nil {
		t.Fatalf("buffer = %d, se esperaba el NULL del esquema", *create.inputs[0].BufferMinutes)
	}
}

// TestStaffCreateRejectionKeepsTheTypedValuesAndNeverThePassword pins the shape of a refusal the brief
// asks for: 200 with the use case's sentence and the OTHER typed values echoed — and the password nowhere,
// in any form, because a rejection that repeats a secret writes it into the document.
//
// The four sentences are the ones the use case writes for the four rejections a person can cause (an address
// another account holds, a role outside the vocabulary, a short password, a blank name); that NOTHING is
// written is pinned one layer down, in internal/application/usecase, where the store double counts writes.
func TestStaffCreateRejectionKeepsTheTypedValuesAndNeverThePassword(t *testing.T) {
	cases := []struct {
		name     string
		sentence string
		code     usecase.ErrorCode
		form     url.Values
	}{
		{
			name:     "email de otra cuenta",
			sentence: "ese email ya pertenece a otra cuenta del negocio. no se escribió nada.",
			code:     usecase.CodeInvalidInternalAccount,
			form:     staffCreateSubmission(map[string]string{formAccountEmail: "ana@example.com"}),
		},
		{
			name:     "rol fuera del vocabulario",
			sentence: "el rol de la cuenta tiene que ser Owner, Admin o Staff: un cliente no es parte del equipo del negocio.",
			code:     usecase.CodeInvalidInternalAccount,
			form:     staffCreateSubmission(map[string]string{formAccountRole: string(auth.RoleClient)}),
		},
		{
			name:     "contraseña demasiado corta",
			sentence: "la contraseña de la cuenta necesita al menos 12 caracteres.",
			code:     usecase.CodeInvalidInternalAccount,
			form:     staffCreateSubmission(map[string]string{formAccountPassword: "corta"}),
		},
		{
			name:     "nombre en blanco",
			sentence: "indicá el nombre de la cuenta: es lo que el equipo lee en el panel.",
			code:     usecase.CodeInvalidInternalAccount,
			form:     staffCreateSubmission(map[string]string{formAccountName: "   "}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, _, create, _ := staffWritableSettings()
			create.err = domain.NewSemanticError(tc.code, tc.sentence)
			panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

			rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), tc.form)

			if rec.Code != http.StatusOK {
				t.Fatalf("POST rechazado = %d, se espera 200 con la sentencia", rec.Code)
			}
			if got := rec.Header().Get("Location"); got != "" {
				t.Fatalf("un rechazo redirigió a %q: la sentencia se perdería", got)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.sentence) {
				t.Fatalf("el documento no lleva la sentencia del caso de uso; el cuerpo es\n%s", body)
			}
			// Lo tipeado vuelve, para no obligar a reescribirlo: el email y el nombre que ESTE envío llevó.
			for _, want := range []string{
				tc.form.Get(formAccountEmail),
				html.EscapeString(tc.form.Get(formAccountName)),
			} {
				if !strings.Contains(body, want) {
					t.Fatalf("el rechazo descartó %q; el cuerpo es\n%s", want, body)
				}
			}
			// La contraseña no vuelve en ninguna forma.
			if strings.Contains(body, staffTypedPassword) {
				t.Fatalf("el rechazo re-renderizó la contraseña; el cuerpo es\n%s", body)
			}
			if !strings.Contains(body, `type="password"`) || !strings.Contains(body, `autocomplete="new-password"`) {
				t.Fatal("el campo de la contraseña dejó de ser password/new-password")
			}
			if strings.Contains(body, `name="contrasena" type="password" value`) ||
				strings.Contains(body, `name="contrasena" value`) {
				t.Fatalf("el campo de la contraseña se renderizó con valor; el cuerpo es\n%s", body)
			}
		})
	}
}

// TestStaffEditPostsTheExactCarrier pins the row path: the hidden id, the role and the two flags reach
// the use case as its carrier, and the write redirects.
func TestStaffEditPostsTheExactCarrier(t *testing.T) {
	settings, _, create, update := staffWritableSettings()
	panel := buildStaffPanelForRole(t, settings, auth.RoleAdmin)

	rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), staffEditSubmission(map[string]string{
		formAccountID:       staffAccountID,
		formAccountRole:     string(auth.RoleStaff),
		formAccountActive:   "0",
		formAccountBookable: "1",
		formAccountBuffer:   "",
	}))

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != pathSettingsStaff {
		t.Fatalf("POST de edición = %d → %q, se espera 303 %s",
			rec.Code, rec.Header().Get("Location"), pathSettingsStaff)
	}
	if len(create.inputs) != 0 {
		t.Fatalf("una edición llegó al alta: %d", len(create.inputs))
	}
	if len(update.inputs) != 1 {
		t.Fatalf("ediciones = %d, se espera una", len(update.inputs))
	}
	got := update.inputs[0]
	if got.ID != staffAccountID || got.Role != string(auth.RoleStaff) || got.IsActive || !got.IsBookable {
		t.Fatalf("carrier = %+v, se esperaban los valores enviados", got)
	}
	if got.BufferMinutes != nil {
		t.Fatalf("buffer = %d, la celda vacía es el NULL del esquema", *got.BufferMinutes)
	}
	if update.callers[0].Role != auth.RoleAdmin {
		t.Fatalf("la edición viajó con el rol %q, se espera el del que la hizo", update.callers[0].Role)
	}
}

// TestStaffEditRejectionPutsTheValuesOnTheirRow pins the echo of a refused edit: the sentence is the
// use case's, the document is a 200, and the values come back in the row the id named — not in the
// creation form, and not in another row.
func TestStaffEditRejectionPutsTheValuesOnTheirRow(t *testing.T) {
	settings, team, _, update := staffWritableSettings()
	team.accounts = teamFixture()
	update.err = domain.NewSemanticError(usecase.CodeLastOwnerProtected,
		"el negocio tiene una sola cuenta Owner y no puede quedar sin dueño: no se puede desactivar ni cambiarle el rol. no se escribió nada.")
	panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

	rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), staffEditSubmission(map[string]string{
		formAccountID:       ownerAccountID,
		formAccountRole:     string(auth.RoleStaff),
		formAccountActive:   "0",
		formAccountBookable: "1",
		formAccountBuffer:   "30",
	}))

	if rec.Code != http.StatusOK {
		t.Fatalf("POST rechazado = %d, se espera 200 con la sentencia", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "no puede quedar sin dueño") {
		t.Fatalf("el documento no lleva la sentencia del caso de uso; el cuerpo es\n%s", body)
	}
	// El rol tipeado queda seleccionado en la fila del Owner, y su buffer tipeado en esa misma fila.
	if !strings.Contains(body, `value="staff" selected`) {
		t.Fatalf("la fila rechazada no re-renderizó el rol tipeado; el cuerpo es\n%s", body)
	}
	if !strings.Contains(body, `value="30"`) {
		t.Fatalf("la fila rechazada no re-renderizó el buffer tipeado; el cuerpo es\n%s", body)
	}
}

// TestStaffRefusesUnreadableFormValues pins the two values the transport has to READ before any use
// case exists: a flag that says neither "1" nor "0" and a buffer that is not an integer. Both answer
// the document with the panel's own sentence and reach no use case — guessing would flip a flag or
// store a number nobody typed.
func TestStaffRefusesUnreadableFormValues(t *testing.T) {
	cases := []struct {
		name string
		form url.Values
		want string
	}{
		{
			name: "agendable vacío",
			form: staffCreateSubmission(map[string]string{formAccountBookable: ""}),
			want: msgStaffFlagInvalid,
		},
		{
			name: "agendable inventado",
			form: staffCreateSubmission(map[string]string{formAccountBookable: "sí"}),
			want: msgStaffFlagInvalid,
		},
		{
			name: "buffer con decimales",
			form: staffCreateSubmission(map[string]string{formAccountBuffer: "15,5"}),
			want: msgStaffBufferInvalid,
		},
		{
			name: "activa inventada",
			form: staffEditSubmission(map[string]string{formAccountActive: "quizás"}),
			want: msgStaffFlagInvalid,
		},
		{
			name: "buffer de la edición no numérico",
			form: staffEditSubmission(map[string]string{formAccountBuffer: "media hora"}),
			want: msgStaffBufferInvalid,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, _, create, update := staffWritableSettings()
			panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

			rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), tc.form)

			if rec.Code != http.StatusOK {
				t.Fatalf("POST con un valor ilegible = %d, se espera 200 con la frase", rec.Code)
			}
			if got := rec.Header().Get("Allow"); got != "" {
				t.Fatalf("Allow = %q, se espera vacío: el verbo es el que la ruta acepta", got)
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("el documento no dice %q; el cuerpo es\n%s", tc.want, rec.Body.String())
			}
			if len(create.inputs) != 0 || len(update.inputs) != 0 {
				t.Fatalf("un valor ilegible llegó a un caso de uso: %d altas, %d ediciones",
					len(create.inputs), len(update.inputs))
			}
		})
	}
}

// TestStaffPostWithoutCSRFIs403 pins C6 on the two writes: without the token, or with one that does not
// match the cookie, the answer is a 403 with no redirect and no use case reached — the request cannot
// even reach the values it carries.
func TestStaffPostWithoutCSRFIs403(t *testing.T) {
	cases := []struct {
		name  string
		build func() (map[string]string, url.Values)
	}{
		{
			name: "sin token en el formulario",
			build: func() (map[string]string, url.Values) {
				form := staffCreateSubmission(nil)
				form.Del(formFieldCSRF)
				return boardCookies(), form
			},
		},
		{
			name: "token distinto del de la cookie",
			build: func() (map[string]string, url.Values) {
				form := staffEditSubmission(nil)
				form.Set(formFieldCSRF, strings.Repeat("b", 43))
				return boardCookies(), form
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team, create, update := staffWritableSettings()
			team.accounts = teamFixture()
			panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)
			cookies, form := tc.build()

			rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", cookies, form)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("POST sin CSRF válido = %d, se espera 403", rec.Code)
			}
			if got := rec.Header().Get("Location"); got != "" {
				t.Fatalf("el 403 redirigió a %q", got)
			}
			if len(create.inputs) != 0 || len(update.inputs) != 0 || len(team.callers) != 0 {
				t.Fatalf("un POST sin token llegó a un caso de uso: %d lecturas, %d altas, %d ediciones",
					len(team.callers), len(create.inputs), len(update.inputs))
			}
		})
	}
}

// TestStaffRefusesAnUnknownAction pins the dispatcher's malformed submission: a POST that names no
// action answers the document (200) with the panel's sentence and executes nothing. The 405 stays for
// a verb the route does not accept (advisory R2-001, closed for this screen by S2's rule).
func TestStaffRefusesAnUnknownAction(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(url.Values)
	}{
		{name: "sin accion", mutate: func(form url.Values) { form.Del(formStaffAction) }},
		{name: "una acción que no existe", mutate: func(form url.Values) { form.Set(formStaffAction, "borrar_todo") }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team, create, update := staffWritableSettings()
			team.accounts = teamFixture()
			panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

			form := staffCreateSubmission(nil)
			tc.mutate(form)

			rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), form)

			if rec.Code != http.StatusOK {
				t.Fatalf("POST sin acción = %d, se espera 200 con la frase", rec.Code)
			}
			if got := rec.Header().Get("Allow"); got != "" {
				t.Fatalf("Allow = %q, se espera vacío: el verbo es el que la ruta acepta", got)
			}
			if !strings.Contains(rec.Body.String(), msgUnknownAction) {
				t.Fatalf("el documento no dice %q; el cuerpo es\n%s", msgUnknownAction, rec.Body.String())
			}
			if len(create.inputs) != 0 || len(update.inputs) != 0 {
				t.Fatalf("un envío sin acción llegó a un caso de uso: %d altas, %d ediciones",
					len(create.inputs), len(update.inputs))
			}
			// La página vuelve completa: la lista se lee igual, porque el cuerpo ES la lista.
			if len(team.callers) != 1 {
				t.Fatalf("lecturas = %d, se espera una: el documento se renderiza entero", len(team.callers))
			}
		})
	}
}

// TestStaffWriteFailureIs500 pins the store boundary: a failure that is not a business sentence is the
// panel's generic 500, never a redirect that would disguise it and never a sentence invented here.
func TestStaffWriteFailureIs500(t *testing.T) {
	settings, _, create, _ := staffWritableSettings()
	create.err = errors.New("disco lleno")
	panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

	rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), staffCreateSubmission(nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST con el almacén roto = %d, se espera 500", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, msgInternal) {
		t.Fatalf("el 500 no es el documento del panel; el cuerpo es\n%s", body)
	}
	if strings.Contains(rec.Body.String(), "disco lleno") {
		t.Fatalf("el 500 filtró el error interno; el cuerpo es\n%s", rec.Body.String())
	}
}

// TestStaffPasswordNeverReachesALogLine pins the last surface a credential could leak through: the log.
// The panel logs its refusals (a broken store, a template that cannot render), so a handler that logged the
// submitted form "for debugging" would write the secret to the operator's journal — where it outlives the
// request, the session and the fix. Both paths are exercised: the write that succeeds and the one the use
// case refuses.
func TestStaffPasswordNeverReachesALogLine(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })

	settings, _, create, _ := staffWritableSettings()
	panel := buildStaffPanelForRole(t, settings, auth.RoleOwner)

	if rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), staffCreateSubmission(nil)); rec.Code != http.StatusSeeOther {
		t.Fatalf("el alta que se esperaba aceptada = %d, se espera 303", rec.Code)
	}

	create.err = domain.NewSemanticError(usecase.CodeInvalidInternalAccount,
		"ese email ya pertenece a otra cuenta del negocio. no se escribió nada.")
	if rec := post(panel, pathSettingsStaff, "127.0.0.1:3002", boardCookies(), staffCreateSubmission(nil)); rec.Code != http.StatusOK {
		t.Fatalf("el alta rechazada = %d, se espera 200 con la sentencia", rec.Code)
	}

	if strings.Contains(logged.String(), staffTypedPassword) {
		t.Fatalf("la contraseña tipeada llegó al log; la salida es\n%s", logged.String())
	}
}

// --- doubles and fixtures of the schedules screen (T6 S4) ------------------

// stubScheduleRead is RF10's calendar read: it records the caller and the account of every call, so
// "the page read the account the team read offered" is an observable fact, and answers the calendar a
// test scripts.
type stubScheduleRead struct {
	callers  []auth.Caller
	staffIDs []string
	schedule usecase.StaffSchedule
	err      error
}

func (s *stubScheduleRead) ListSchedule(_ context.Context, caller auth.Caller, staffID string) (usecase.StaffSchedule, error) {
	s.callers = append(s.callers, caller)
	s.staffIDs = append(s.staffIDs, staffID)
	if s.err != nil {
		return usecase.StaffSchedule{}, s.err
	}
	schedule := s.schedule
	if schedule.StaffID == "" {
		schedule.StaffID = staffID
	}
	return schedule, nil
}

// stubScheduleSet is RF10's whole-week save: the CARRIER the transport built is what the suite reads,
// and a scripted error is the use case refusing the payload as a week.
type stubScheduleSet struct {
	requests []usecase.SetScheduleRequest
	callers  []auth.Caller
	err      error
}

func (s *stubScheduleSet) SetSchedule(_ context.Context, caller auth.Caller, request usecase.SetScheduleRequest) (usecase.StaffSchedule, error) {
	s.requests = append(s.requests, request)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return usecase.StaffSchedule{}, s.err
	}
	return usecase.StaffSchedule{StaffID: request.StaffID, Entries: request.Entries}, nil
}

// stubScheduleExceptionAdd is RF10's exception creation.
type stubScheduleExceptionAdd struct {
	requests []usecase.AddExceptionRequest
	callers  []auth.Caller
	err      error
}

func (s *stubScheduleExceptionAdd) AddException(_ context.Context, caller auth.Caller, request usecase.AddExceptionRequest) (domain.HoursException, error) {
	s.requests = append(s.requests, request)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return domain.HoursException{}, s.err
	}
	return domain.HoursException{
		ID:        "3f0f0c1e-3333-4333-8333-cccccccccccc",
		AccountID: request.StaffID,
		Kind:      request.Kind,
		StartDate: request.StartDate,
		EndDate:   request.EndDate,
		StartMin:  request.StartMin,
		EndMin:    request.EndMin,
	}, nil
}

// stubScheduleExceptionRemove is RF10's exception removal: the account and the id travel together,
// because an id from another calendar must not be removable by naming it.
type stubScheduleExceptionRemove struct {
	staffIDs     []string
	exceptionIDs []string
	callers      []auth.Caller
	err          error
}

func (s *stubScheduleExceptionRemove) RemoveException(_ context.Context, caller auth.Caller, staffID, exceptionID string) error {
	s.staffIDs = append(s.staffIDs, staffID)
	s.exceptionIDs = append(s.exceptionIDs, exceptionID)
	s.callers = append(s.callers, caller)
	return s.err
}

// scheduleSettings is the settings wiring of the schedules suite: the team read and the four calendar
// ports, all addressable by the test that scripts them.
func scheduleSettings() (*SettingsDependencies, *stubInternalAccounts, *stubScheduleRead, *stubScheduleSet, *stubScheduleExceptionAdd, *stubScheduleExceptionRemove) {
	team, read := &stubInternalAccounts{}, &stubScheduleRead{}
	set, add, remove := &stubScheduleSet{}, &stubScheduleExceptionAdd{}, &stubScheduleExceptionRemove{}
	settings := panelSettingsFakes()
	settings.InternalAccounts, settings.ScheduleRead = team, read
	settings.ScheduleSet, settings.ScheduleExceptionAdd, settings.ScheduleExceptionRemove = set, add, remove
	return settings, team, read, set, add, remove
}

// buildSchedulePanelForRole is the schedules suite's panel: the panel's real identity chain (session →
// Accounts.AccountEligibility → auth.Caller) with the settings wiring of the screen.
func buildSchedulePanelForRole(t *testing.T, settings *SettingsDependencies, role auth.Role) *Handler {
	t.Helper()
	return buildCatalogPanelForRole(t, settings, role)
}

const (
	scheduleStaffID = "00000000-0000-4000-8000-0000000000a1"
	scheduleIdleID  = "00000000-0000-4000-8000-0000000000a2"
	scheduleBlockID = "3f0f0c1e-4444-4444-8444-dddddddddddd"
	scheduleExtraID = "3f0f0c1e-5555-4555-8555-eeeeeeeeeeee"
)

// scheduleTeam is the team the schedules screen reads: the Owner (not bookable), a bookable staff
// member with an explicit zero buffer, a bookable staff member with the schema's NULL buffer, a
// bookable but DEACTIVATED account, and an admin with no agenda.
func scheduleTeam() []domain.InternalAccount {
	zero := 0
	return []domain.InternalAccount{
		{
			ID:          ownerAccountID,
			DisplayName: "Dueña del negocio",
			Email:       "owner@example.com",
			Role:        string(auth.RoleOwner),
			IsActive:    true,
		},
		{
			ID:            scheduleStaffID,
			DisplayName:   "Ana Pérez",
			Email:         "ana@example.com",
			Role:          string(auth.RoleStaff),
			IsActive:      true,
			IsBookable:    true,
			BufferMinutes: &zero,
		},
		{
			ID:          scheduleIdleID,
			DisplayName: "Carla Gómez",
			Email:       "carla@example.com",
			Role:        string(auth.RoleStaff),
			IsActive:    true,
			IsBookable:  true,
		},
		{
			ID:          "00000000-0000-4000-8000-0000000000a3",
			DisplayName: "Beto Ruiz",
			Email:       "beto@example.com",
			Role:        string(auth.RoleAdmin),
			IsActive:    false,
			IsBookable:  true,
		},
		{
			ID:          "00000000-0000-4000-8000-0000000000a4",
			DisplayName: "Diego Sosa",
			Email:       "diego@example.com",
			Role:        string(auth.RoleAdmin),
			IsActive:    true,
		},
	}
}

// scheduleCalendar is the calendar the read answers for Ana: two windows on Monday, one on Saturday,
// a whole-day block and an extra with hours.
func scheduleCalendar() usecase.StaffSchedule {
	extraStart, extraEnd := 600, 720
	return usecase.StaffSchedule{
		StaffID: scheduleStaffID,
		Entries: []domain.ScheduleEntry{
			{Weekday: 1, StartMin: 540, EndMin: 720},
			{Weekday: 1, StartMin: 840, EndMin: 1080},
			{Weekday: 6, StartMin: 600, EndMin: 720},
		},
		Exceptions: []domain.HoursException{
			{ID: scheduleBlockID, AccountID: scheduleStaffID, Kind: domain.ExceptionBlock,
				StartDate: "2026-12-24", EndDate: "2026-12-24"},
			{ID: scheduleExtraID, AccountID: scheduleStaffID, Kind: domain.ExceptionExtra,
				StartDate: "2026-12-26", EndDate: "2026-12-27", StartMin: &extraStart, EndMin: &extraEnd},
		},
	}
}

// scheduleWeekSubmission is one week's cells: the given fields over an empty week, with the token and
// the account every action carries.
func scheduleWeekSubmission(fields map[string]string) url.Values {
	complete := map[string]string{formScheduleStaff: scheduleStaffID}
	for name, value := range fields {
		complete[name] = value
	}
	form := boardForm(complete)
	form.Set(formScheduleAction, actionSaveWeek)
	return form
}

// --- GET /settings/horarios: who reads it and what it shows ----------------

// TestSchedulesRendersTheWeekForOwnerAndAdmin pins the document of RF10's calendar: the Owner and the
// Admin see the bookable staff as a chooser, the seven days with their windows, the stored buffer, and
// the exceptions in both directions — a whole-day block and an extra with hours read differently.
func TestSchedulesRendersTheWeekForOwnerAndAdmin(t *testing.T) {
	for _, role := range []auth.Role{auth.RoleOwner, auth.RoleAdmin} {
		t.Run(string(role), func(t *testing.T) {
			settings, team, read, _, _, _ := scheduleSettings()
			team.accounts = scheduleTeam()
			read.schedule = scheduleCalendar()
			panel := buildSchedulePanelForRole(t, settings, role)

			rec := get(panel, pathSettingsSchedules, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s como %s = %d, se espera 200", pathSettingsSchedules, role, rec.Code)
			}
			body := rec.Body.String()
			for _, want := range []string{
				// El selector de persona, con el enlace que lee la agenda de cada cuenta.
				"Ana Pérez", "Carla Gómez",
				`href="/settings/horarios?staff=` + scheduleStaffID + `"`,
				// El día que se configura, por su nombre y no por un número.
				"Horario de", "lunes", "sábado",
				// Las ventanas de la semana tal como se guardan: minutos leídos como HH:MM.
				`value="09:00"`, `value="12:00"`, `value="14:00"`, `value="18:00"`,
				// Las celdas de cada día, con el día en la numeración del dominio y el tramo numerado; el
				// día que se repite abarca sus tramos en una sola celda de encabezado.
				`name="abre_1_1"`, `name="cierra_6_1"`, `rowspan="3"`,
				// El buffer del equipo, que esta pantalla sólo lee.
				"0 min", "Cuentas del equipo",
				// Las dos direcciones de excepción, y las dos formas de una: con horas y el día completo.
				"bloqueo", "ventana extra", "todo el día", "10:00–12:00",
				"2026-12-24", "del 2026-12-26 al 2026-12-27",
				// El alta de una excepción con su vocabulario.
				`name="tipo"`, "Agregar la excepción",
			} {
				if !strings.Contains(body, want) {
					t.Fatalf("el documento no muestra %q; el cuerpo es\n%s", want, body)
				}
			}
			// Las cuentas que no pueden llevar agenda no se ofrecen: ni la desactivada, ni la que no es
			// agendable, ni el Owner.
			for _, unwanted := range []string{"Beto Ruiz", "Diego Sosa", "Dueña del negocio"} {
				if strings.Contains(body, unwanted) {
					t.Fatalf("el documento ofrece la cuenta %q, que no es staff agendable", unwanted)
				}
			}
			if len(read.staffIDs) != 1 || read.staffIDs[0] != scheduleStaffID {
				t.Fatalf("calendarios leídos = %v, se espera el de la primera cuenta agendable (%s)",
					read.staffIDs, scheduleStaffID)
			}
			if read.callers[0].Role != role {
				t.Fatalf("la lectura viajó con el rol %q, se espera %q", read.callers[0].Role, role)
			}
			if len(team.callers) != 1 {
				t.Fatalf("lecturas del equipo = %d, se espera una: la persona se elige de esa lectura", len(team.callers))
			}
		})
	}
}

// TestSchedulesRefusesEveryRoleBelowOwnerAndAdmin pins the gate of the document: a staff member reads
// their agenda through Hermes, not from the panel, and an account that may no longer act (a client, an
// unrecognized role, a row that no longer exists) answers the same way — the login — with NO use case
// called, not even the team read the chooser needs.
func TestSchedulesRefusesEveryRoleBelowOwnerAndAdmin(t *testing.T) {
	cases := []struct {
		name     string
		standing dto.AccountEligibility
	}{
		{name: "staff", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleStaff)}},
		{name: "cliente", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleClient)}},
		{name: "rol desconocido", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: "fantasma"}},
		{name: "la cuenta ya no existe", standing: dto.AccountEligibility{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team, read, set, add, remove := scheduleSettings()
			panel := buildCatalogPanel(t, settings, tc.standing)

			rec := get(panel, pathSettingsSchedules, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Fatalf("GET %s = %d → %q, se espera 303 /login",
					pathSettingsSchedules, rec.Code, rec.Header().Get("Location"))
			}
			if len(team.callers) != 0 || len(read.callers) != 0 || len(set.requests) != 0 ||
				len(add.requests) != 0 || len(remove.staffIDs) != 0 {
				t.Fatalf("un rol sin permiso llegó a un caso de uso: %d lecturas de equipo, %d calendarios, %d semanas, %d excepciones",
					len(team.callers), len(read.callers), len(set.requests), len(add.requests))
			}
		})
	}
}

// TestSchedulesPicksTheAccountFromTheTeamRead pins the selection: the account comes from the team read
// and never from a typed id. A request that names a non-bookable, deactivated or unknown account falls
// back to the first bookable one AND says so — the page must not answer with a stranger's calendar
// silently, and it must not read a calendar for an account the read did not offer.
func TestSchedulesPicksTheAccountFromTheTeamRead(t *testing.T) {
	cases := []struct {
		name      string
		requested string
	}{
		{name: "no agendable", requested: ownerAccountID},
		{name: "desactivada y agendable", requested: "00000000-0000-4000-8000-0000000000a3"},
		{name: "un id que no existe", requested: "99999999-9999-4999-8999-999999999999"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team, read, _, _, _ := scheduleSettings()
			team.accounts = scheduleTeam()
			read.schedule = scheduleCalendar()
			panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

			rec := get(panel, pathSettingsSchedules+"?staff="+url.QueryEscape(tc.requested), "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusOK {
				t.Fatalf("GET con una cuenta que no se ofrece = %d, se espera 200", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), msgSchedulesStaffNotBookable) {
				t.Fatalf("el documento no avisa que la cuenta pedida no está entre el staff agendable; el cuerpo es\n%s",
					rec.Body.String())
			}
			if len(read.staffIDs) != 1 || read.staffIDs[0] != scheduleStaffID {
				t.Fatalf("calendarios leídos = %v, se espera el de la primera cuenta agendable (%s)",
					read.staffIDs, scheduleStaffID)
			}
		})
	}
}

// TestSchedulesShowsTheBufferOfTheSelectedAccount pins the buffer read: it comes from the team read,
// which is the row the page already loads for the chooser, and that row carries the column as a *int —
// a NULL ("no buffer configured") and an explicit 0 are different facts about the account. The
// calendar carrier answers the same pair (usecase.StaffSchedule.HasBuffer, pinned in
// schedules_test.go); this is the screen's own pin of the two labels.
func TestSchedulesShowsTheBufferOfTheSelectedAccount(t *testing.T) {
	cases := []struct {
		name     string
		staffID  string
		wanted   string
		unwanted string
	}{
		{name: "0 explícito", staffID: scheduleStaffID, wanted: "0 min"},
		{name: "sin configurar", staffID: scheduleIdleID, wanted: "sin buffer configurado", unwanted: "0 min"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team, read, _, _, _ := scheduleSettings()
			team.accounts = scheduleTeam()
			read.schedule = usecase.StaffSchedule{StaffID: tc.staffID}
			panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

			rec := get(panel, pathSettingsSchedules+"?staff="+tc.staffID, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusOK {
				t.Fatalf("GET = %d, se espera 200", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.wanted) {
				t.Fatalf("el documento no lee el buffer como %q; el cuerpo es\n%s", tc.wanted, body)
			}
			if tc.unwanted != "" && strings.Contains(body, tc.unwanted) {
				t.Fatalf("el documento lee el buffer como %q, que es otra cosa; el cuerpo es\n%s", tc.unwanted, body)
			}
			if len(read.staffIDs) != 1 || read.staffIDs[0] != tc.staffID {
				t.Fatalf("calendarios leídos = %v, se espera [%s]", read.staffIDs, tc.staffID)
			}
		})
	}
}

// TestSchedulesWithoutABookableAccountSaysSo pins the empty case: a business with no bookable, active
// account has no calendar to edit, so the page says how one is created and reads no calendar at all —
// a table of seven empty days would claim the business never works.
func TestSchedulesWithoutABookableAccountSaysSo(t *testing.T) {
	settings, team, read, _, _, _ := scheduleSettings()
	team.accounts = []domain.InternalAccount{{
		ID:          ownerAccountID,
		DisplayName: "Dueña del negocio",
		Email:       "owner@example.com",
		Role:        string(auth.RoleOwner),
		IsActive:    true,
	}}
	panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsSchedules, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET sin staff agendable = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "no tiene una cuenta agendable") {
		t.Fatalf("el documento no explica que no hay staff agendable; el cuerpo es\n%s", body)
	}
	if strings.Contains(body, `name="`+scheduleOpenPrefix) {
		t.Fatalf("el documento ofrece celdas de horario sin ninguna cuenta agendable; el cuerpo es\n%s", body)
	}
	if len(read.callers) != 0 {
		t.Fatalf("calendarios leídos = %d, se esperan 0: no hay a quién configurarle la semana", len(read.callers))
	}
}

// TestSchedulesReadRefusalBecomesTheNotice pins the read's business answer: a *domain.SemanticError is
// the use case's sentence in the page's notice (never a 500, never a silent empty week).
func TestSchedulesReadRefusalBecomesTheNotice(t *testing.T) {
	const sentence = "solo el Owner o un Admin administran los horarios del staff: un staff no edita sus propios horarios."

	settings, team, read, _, _, _ := scheduleSettings()
	team.accounts = scheduleTeam()
	read.err = domain.NewSemanticError(usecase.CodeRoleNotAllowed, sentence)
	panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsSchedules, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("una lectura rechazada = %d, se espera 200 con el aviso", rec.Code)
	}
	if count := strings.Count(rec.Body.String(), sentence); count != 1 {
		t.Fatalf("la sentencia del caso de uso aparece %d veces, se espera una", count)
	}
}

// TestSchedulesReadFailureIs500 pins S-C2's rule on this screen: a broken store is the one 500, both in
// the team read that chooses the person and in the calendar read that fills the week.
func TestSchedulesReadFailureIs500(t *testing.T) {
	cases := []struct {
		name   string
		break_ func(*stubInternalAccounts, *stubScheduleRead)
	}{
		{name: "la lectura del equipo", break_: func(team *stubInternalAccounts, _ *stubScheduleRead) {
			team.err = errors.New("disco lleno")
		}},
		{name: "la lectura del calendario", break_: func(_ *stubInternalAccounts, read *stubScheduleRead) {
			read.err = errors.New("disco lleno")
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team, read, _, _, _ := scheduleSettings()
			team.accounts = scheduleTeam()
			read.schedule = scheduleCalendar()
			tc.break_(team, read)
			panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)
			logs := captureLog(t)

			rec := get(panel, pathSettingsSchedules, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("GET con el almacén roto = %d, se espera 500", rec.Code)
			}
			if got := rec.Header().Get("Location"); got != "" {
				t.Fatalf("un almacén roto redirigió a %q", got)
			}
			if !strings.Contains(rec.Body.String(), msgInternal) {
				t.Fatalf("el 500 no dice %q", msgInternal)
			}
			if strings.Contains(rec.Body.String(), "disco lleno") {
				t.Fatalf("el 500 filtró el error interno; el cuerpo es\n%s", rec.Body.String())
			}
			if !strings.Contains(logs.String(), "horario") && !strings.Contains(logs.String(), "cuentas para los horarios") {
				t.Fatalf("no se registró la causa; el log es %q", logs.String())
			}
		})
	}
}

// --- POST /settings/horarios: the three actions ---------------------------

// TestSchedulesSavesTheWholeWeek pins the `semana` action: the cells become the week's entries in
// minutes, the account travels as the one the document offered, the buffer is NOT sent (nil is the use
// case's "leave it as it is"), and the answer is a 303 back to that same account's calendar.
func TestSchedulesSavesTheWholeWeek(t *testing.T) {
	settings, team, _, set, _, _ := scheduleSettings()
	team.accounts = scheduleTeam()
	panel := buildSchedulePanelForRole(t, settings, auth.RoleAdmin)

	form := scheduleWeekSubmission(map[string]string{
		scheduleOpenPrefix + "1_1":  "09:00",
		scheduleClosePrefix + "1_1": "12:00",
		// Un tramo con las dos horas vacías no es una ventana: es un tramo que no se usa.
		scheduleOpenPrefix + "1_2":  "",
		scheduleClosePrefix + "1_2": "",
		scheduleOpenPrefix + "3_1":  "14:00",
		scheduleClosePrefix + "3_1": "24:00",
	})

	rec := post(panel, pathSettingsSchedules, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST de la semana = %d, se espera 303", rec.Code)
	}
	if got, want := rec.Header().Get("Location"), "/settings/horarios?staff="+scheduleStaffID; got != want {
		t.Fatalf("Location = %q, se espera %q: la persona vuelve al calendario que estaba editando", got, want)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie == nil {
		t.Fatal("la semana guardada no aparcó la confirmación")
	}
	if len(set.requests) != 1 {
		t.Fatalf("guardados = %d, se espera uno", len(set.requests))
	}

	got := set.requests[0]
	if got.StaffID != scheduleStaffID {
		t.Fatalf("staff = %q, se espera %q", got.StaffID, scheduleStaffID)
	}
	if got.BufferMin != nil {
		t.Fatalf("buffer = %v: un guardado del calendario no puede tocar el buffer de la cuenta", got.BufferMin)
	}
	want := []domain.ScheduleEntry{
		{Weekday: 1, StartMin: 540, EndMin: 720},
		{Weekday: 3, StartMin: 840, EndMin: 1440},
	}
	if len(got.Entries) != len(want) {
		t.Fatalf("ventanas = %+v, se esperan %+v", got.Entries, want)
	}
	for i := range want {
		if got.Entries[i] != want[i] {
			t.Fatalf("ventana %d = %+v, se espera %+v", i, got.Entries[i], want[i])
		}
	}
}

// TestSchedulesRefusesTheClocksItCannotRead pins the ONE family of refusal this transport owns on the
// week: a cell that is not a clock, a half-written window and a field that names a day or a slot the
// document does not have. Nothing reaches the use case, the page comes back with every readable cell,
// and the sentence is the transport's — no schedule rule was consulted.
func TestSchedulesRefusesTheClocksItCannotRead(t *testing.T) {
	cases := []struct {
		name string
		cell map[string]string
		want string
	}{
		{
			name: "una hora que no es un número",
			cell: map[string]string{scheduleOpenPrefix + "1_1": "nueve", scheduleClosePrefix + "1_1": "12:00"},
			want: msgScheduleClockInvalid,
		},
		{
			name: "minutos que no existen en un reloj",
			cell: map[string]string{scheduleOpenPrefix + "1_1": "10:75", scheduleClosePrefix + "1_1": "12:00"},
			want: msgScheduleClockInvalid,
		},
		{
			name: "una sola punta de la ventana",
			cell: map[string]string{scheduleOpenPrefix + "1_1": "09:00", scheduleClosePrefix + "1_1": ""},
			want: msgScheduleWindowIncomplete,
		},
		{
			name: "un día fuera del vocabulario",
			cell: map[string]string{scheduleOpenPrefix + "9_1": "09:00", scheduleClosePrefix + "9_1": "10:00"},
			want: msgScheduleSlotInvalid,
		},
		{
			name: "una celda sin tramo",
			cell: map[string]string{scheduleOpenPrefix + "1": "09:00", scheduleClosePrefix + "1": "10:00"},
			want: msgScheduleSlotInvalid,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team, _, set, _, _ := scheduleSettings()
			team.accounts = scheduleTeam()
			panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

			fields := map[string]string{
				// Una ventana legible que el rechazo NO puede borrar: el eco devuelve lo tipeado.
				scheduleOpenPrefix + "2_1":  "08:00",
				scheduleClosePrefix + "2_1": "09:00",
			}
			for name, value := range tc.cell {
				fields[name] = value
			}

			rec := post(panel, pathSettingsSchedules, "127.0.0.1:3002", boardCookies(), scheduleWeekSubmission(fields))

			if rec.Code != http.StatusOK {
				t.Fatalf("POST con una celda ilegible = %d, se espera 200 con la frase", rec.Code)
			}
			if got := rec.Header().Get("Allow"); got != "" {
				t.Fatalf("Allow = %q, se espera vacío: el verbo es el que la ruta acepta", got)
			}
			body := rec.Body.String()
			if count := strings.Count(body, html.EscapeString(tc.want)); count != 1 {
				t.Fatalf("la frase del transporte aparece %d veces, se espera una; el cuerpo es\n%s", count, body)
			}
			if !strings.Contains(body, `value="08:00"`) {
				t.Fatalf("el rechazo perdió la ventana legible que la persona tipeó; el cuerpo es\n%s", body)
			}
			if len(set.requests) != 0 {
				t.Fatalf("una forma ilegible llegó al caso de uso: %+v", set.requests)
			}
			if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
				t.Fatalf("un rechazo aparcó un aviso: %+v", cookie)
			}
		})
	}
}

// TestSchedulesSemanticRejectionKeepsTheTypedWeek pins the other half of requirement 4: a week the use
// case refuses comes back with ITS sentence and with the week the person typed — not with the stored
// one, which would hide the values the sentence is about.
func TestSchedulesSemanticRejectionKeepsTheTypedWeek(t *testing.T) {
	const sentence = "los horarios del lunes se solapan o se tocan (09:00–12:00 y 12:00–13:00): uní las ventanas que se tocan en una sola y no superpongas horarios."

	settings, team, read, set, _, _ := scheduleSettings()
	team.accounts = scheduleTeam()
	read.schedule = scheduleCalendar()
	set.err = domain.NewSemanticError(domain.CodeInvalidSchedule, sentence)
	panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

	rec := post(panel, pathSettingsSchedules, "127.0.0.1:3002", boardCookies(), scheduleWeekSubmission(map[string]string{
		scheduleOpenPrefix + "1_1":  "07:15",
		scheduleClosePrefix + "1_1": "13:45",
	}))

	if rec.Code != http.StatusOK {
		t.Fatalf("rechazo semántico = %d, se espera 200 con el documento", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("un rechazo semántico redirigió a %q: el redirect descarta lo que la persona escribió", got)
	}
	body := rec.Body.String()
	if count := strings.Count(body, html.EscapeString(sentence)); count != 1 {
		t.Fatalf("la sentencia del caso de uso aparece %d veces, se espera una", count)
	}
	for _, want := range []string{`value="07:15"`, `value="13:45"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("el documento no devuelve la semana tipeada (%q); el cuerpo es\n%s", want, body)
		}
	}
	// La semana guardada del fixture no se cuela en el documento: el eco es el envío.
	if strings.Contains(body, `value="09:00"`) {
		t.Fatalf("el rechazo mostró la semana guardada en vez de la tipeada; el cuerpo es\n%s", body)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatalf("un rechazo aparcó un aviso: %+v", cookie)
	}
	if len(read.staffIDs) != 1 {
		t.Fatalf("calendarios leídos = %d, se espera uno: el documento se renderiza entero", len(read.staffIDs))
	}
}

// TestSchedulesAddsAnException pins the `excepcion` action in both directions: the two dates cross
// VERBATIM (the use case trims and validates them), and the two clocks become the optional window —
// with both empty meaning the whole day, which only a block may cover.
func TestSchedulesAddsAnException(t *testing.T) {
	extraStart, extraEnd := 780, 900
	cases := []struct {
		name string
		form map[string]string
		want usecase.AddExceptionRequest
	}{
		{
			name: "ventana extra con horas",
			form: map[string]string{
				formScheduleExceptionKind: string(domain.ExceptionExtra),
				formScheduleExceptionFrom: "2026-12-26",
				formScheduleExceptionTo:   "2026-12-26",
				formScheduleExceptionOpen: "13:00",
				formScheduleExceptionShut: "15:00",
			},
			want: usecase.AddExceptionRequest{
				StaffID: scheduleStaffID, Kind: domain.ExceptionExtra,
				StartDate: "2026-12-26", EndDate: "2026-12-26",
				StartMin: &extraStart, EndMin: &extraEnd,
			},
		},
		{
			name: "bloqueo de día completo",
			form: map[string]string{
				formScheduleExceptionKind: string(domain.ExceptionBlock),
				formScheduleExceptionFrom: "2026-12-24",
				formScheduleExceptionTo:   "2026-12-24",
			},
			want: usecase.AddExceptionRequest{
				StaffID: scheduleStaffID, Kind: domain.ExceptionBlock,
				StartDate: "2026-12-24", EndDate: "2026-12-24",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team, _, _, add, _ := scheduleSettings()
			team.accounts = scheduleTeam()
			panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

			fields := map[string]string{formScheduleStaff: scheduleStaffID}
			for name, value := range tc.form {
				fields[name] = value
			}
			form := boardForm(fields)
			form.Set(formScheduleAction, actionAddScheduleException)

			rec := post(panel, pathSettingsSchedules, "127.0.0.1:3002", boardCookies(), form)

			if rec.Code != http.StatusSeeOther {
				t.Fatalf("POST de la excepción = %d, se espera 303", rec.Code)
			}
			if got, want := rec.Header().Get("Location"), "/settings/horarios?staff="+scheduleStaffID; got != want {
				t.Fatalf("Location = %q, se espera %q", got, want)
			}
			if cookie := responseCookie(t, rec, flashCookieName); cookie == nil {
				t.Fatal("la excepción guardada no aparcó la confirmación")
			}
			if len(add.requests) != 1 {
				t.Fatalf("altas = %d, se espera una", len(add.requests))
			}
			if !sameExceptionRequest(add.requests[0], tc.want) {
				t.Fatalf("request = %+v, se espera %+v", add.requests[0], tc.want)
			}
		})
	}
}

// sameExceptionRequest compares an exception carrier including its two optional minutes.
func sameExceptionRequest(got, want usecase.AddExceptionRequest) bool {
	if got.StaffID != want.StaffID || got.Kind != want.Kind ||
		got.StartDate != want.StartDate || got.EndDate != want.EndDate {
		return false
	}
	return sameOptionalInt(got.StartMin, want.StartMin) && sameOptionalInt(got.EndMin, want.EndMin)
}

// sameOptionalInt compares two optional minutes, with nil as its own value.
func sameOptionalInt(got, want *int) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return *got == *want
}

// TestSchedulesExceptionRejectionKeepsTheTypedValues pins the echo of a refused exception: the use
// case's sentence, the two dates exactly as they were typed (the transport neither trims nor
// normalises them — that is the use case's business), and the clock cells that were typed.
func TestSchedulesExceptionRejectionKeepsTheTypedValues(t *testing.T) {
	const sentence = "una ventana extra necesita hora de inicio y de fin: solo un bloqueo puede cubrir el día completo."

	settings, team, _, _, add, _ := scheduleSettings()
	team.accounts = scheduleTeam()
	add.err = domain.NewSemanticError(domain.CodeInvalidHoursException, sentence)
	panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

	form := boardForm(map[string]string{
		formScheduleStaff:         scheduleStaffID,
		formScheduleExceptionKind: string(domain.ExceptionExtra),
		formScheduleExceptionFrom: " 2026-12-26 ",
		formScheduleExceptionTo:   "2026-12-27",
	})
	form.Set(formScheduleAction, actionAddScheduleException)

	rec := post(panel, pathSettingsSchedules, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusOK {
		t.Fatalf("rechazo de la excepción = %d, se espera 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, html.EscapeString(sentence)) {
		t.Fatalf("el documento no lleva la sentencia del caso de uso; el cuerpo es\n%s", body)
	}
	if !strings.Contains(body, `value=" 2026-12-26 "`) {
		t.Fatalf("el documento recortó una fecha que el caso de uso tenía que juzgar; el cuerpo es\n%s", body)
	}
	if !strings.Contains(body, `value="extra"`) && !strings.Contains(body, `value="extra" selected`) {
		t.Fatalf("el documento no devuelve el tipo tipeado; el cuerpo es\n%s", body)
	}
	if len(add.requests) != 1 {
		t.Fatalf("altas = %d, se espera una", len(add.requests))
	}
	if add.requests[0].StartDate != " 2026-12-26 " {
		t.Fatalf("StartDate = %q, se espera la fecha tal como se tipeó: el transporte no recorta", add.requests[0].StartDate)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatalf("un rechazo aparcó un aviso: %+v", cookie)
	}
}

// TestSchedulesRemovesAnException pins the `quitar-excepcion` action: the account and the id travel
// together — the port's own rule, so an id from another calendar is not removable by naming it — and a
// refusal comes back as the page's sentence.
func TestSchedulesRemovesAnException(t *testing.T) {
	t.Run("se quita", func(t *testing.T) {
		settings, team, _, _, _, remove := scheduleSettings()
		team.accounts = scheduleTeam()
		panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

		form := boardForm(map[string]string{
			formScheduleStaff:       scheduleStaffID,
			formScheduleExceptionID: scheduleBlockID,
		})
		form.Set(formScheduleAction, actionRemoveScheduleException)

		rec := post(panel, pathSettingsSchedules, "127.0.0.1:3002", boardCookies(), form)

		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST de la baja = %d, se espera 303", rec.Code)
		}
		if len(remove.staffIDs) != 1 || remove.staffIDs[0] != scheduleStaffID {
			t.Fatalf("cuentas = %v, se espera [%s]", remove.staffIDs, scheduleStaffID)
		}
		if len(remove.exceptionIDs) != 1 || remove.exceptionIDs[0] != scheduleBlockID {
			t.Fatalf("excepciones = %v, se espera [%s]", remove.exceptionIDs, scheduleBlockID)
		}
	})

	t.Run("el caso de uso la rechaza", func(t *testing.T) {
		const sentence = "no existe una excepción con ese identificador para ese staff."

		settings, team, _, _, _, remove := scheduleSettings()
		team.accounts = scheduleTeam()
		remove.err = domain.NewSemanticError(usecase.CodeHoursExceptionNotFound, sentence)
		panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

		form := boardForm(map[string]string{
			formScheduleStaff:       scheduleStaffID,
			formScheduleExceptionID: scheduleBlockID,
		})
		form.Set(formScheduleAction, actionRemoveScheduleException)

		rec := post(panel, pathSettingsSchedules, "127.0.0.1:3002", boardCookies(), form)

		if rec.Code != http.StatusOK {
			t.Fatalf("baja rechazada = %d, se espera 200 con la sentencia", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), html.EscapeString(sentence)) {
			t.Fatalf("el documento no lleva la sentencia del caso de uso; el cuerpo es\n%s", rec.Body.String())
		}
		if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
			t.Fatalf("un rechazo aparcó un aviso: %+v", cookie)
		}
	})
}

// TestSchedulesRefusesAnUnknownAction pins the dispatcher: a submission that names no action, or one
// this route does not have, is a malformed submission and not a method problem — the document comes
// back (200, no `Allow`) with the panel's sentence and nothing executes.
func TestSchedulesRefusesAnUnknownAction(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(url.Values)
	}{
		{name: "sin accion", mutate: func(form url.Values) { form.Del(formScheduleAction) }},
		{name: "una acción que no existe", mutate: func(form url.Values) { form.Set(formScheduleAction, "borrar_todo") }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team, read, set, add, remove := scheduleSettings()
			team.accounts = scheduleTeam()
			read.schedule = scheduleCalendar()
			panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

			form := scheduleWeekSubmission(map[string]string{
				scheduleOpenPrefix + "1_1":  "09:00",
				scheduleClosePrefix + "1_1": "12:00",
			})
			tc.mutate(form)

			rec := post(panel, pathSettingsSchedules, "127.0.0.1:3002", boardCookies(), form)

			if rec.Code != http.StatusOK {
				t.Fatalf("POST sin acción = %d, se espera 200 con la frase", rec.Code)
			}
			if got := rec.Header().Get("Allow"); got != "" {
				t.Fatalf("Allow = %q, se espera vacío: el verbo es el que la ruta acepta", got)
			}
			if !strings.Contains(rec.Body.String(), msgUnknownAction) {
				t.Fatalf("el documento no dice %q; el cuerpo es\n%s", msgUnknownAction, rec.Body.String())
			}
			if len(set.requests) != 0 || len(add.requests) != 0 || len(remove.staffIDs) != 0 {
				t.Fatalf("un envío sin acción llegó a un caso de uso: %d semanas, %d excepciones, %d bajas",
					len(set.requests), len(add.requests), len(remove.staffIDs))
			}
			// La página vuelve completa: el calendario se lee igual, porque el cuerpo ES el calendario.
			if len(team.callers) != 1 || len(read.staffIDs) != 1 {
				t.Fatalf("lecturas = %d del equipo y %d del calendario, se espera una de cada una",
					len(team.callers), len(read.staffIDs))
			}
		})
	}
}

// TestSchedulesPostWithoutCSRFIs403 pins the prologue the screen reuses: a submission without the
// double-submit token is refused before any use case sees it.
func TestSchedulesPostWithoutCSRFIs403(t *testing.T) {
	settings, team, read, set, _, _ := scheduleSettings()
	team.accounts = scheduleTeam()
	read.schedule = scheduleCalendar()
	panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

	form := scheduleWeekSubmission(map[string]string{
		scheduleOpenPrefix + "1_1":  "09:00",
		scheduleClosePrefix + "1_1": "12:00",
	})
	form.Del(formFieldCSRF)

	rec := post(panel, pathSettingsSchedules, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST sin token = %d, se espera 403", rec.Code)
	}
	if len(set.requests) != 0 || len(read.callers) != 0 || len(team.callers) != 0 {
		t.Fatalf("una petición sin token llegó a un caso de uso: %d semanas, %d calendarios, %d equipos",
			len(set.requests), len(read.callers), len(team.callers))
	}
}

// TestSchedulesRefusesAnotherVerb pins the Spanish 405 of the route, with both methods it accepts: the
// method is decided inside the handler and never as a mux pattern.
func TestSchedulesRefusesAnotherVerb(t *testing.T) {
	settings, _, _, _, _, _ := scheduleSettings()
	panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

	rec := issue(panel, http.MethodPut, pathSettingsSchedules, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT %s = %d, se espera 405", pathSettingsSchedules, rec.Code)
	}
	if got, want := rec.Header().Get("Allow"), "POST, GET"; got != want {
		t.Fatalf("Allow = %q, se espera %q", got, want)
	}
}

// TestSchedulesWriteFailureIs500 pins the store boundary of the three actions: a failure that is not a
// business sentence is the panel's generic 500, never a redirect that would disguise it.
func TestSchedulesWriteFailureIs500(t *testing.T) {
	cases := []struct {
		name   string
		break_ func(*stubScheduleSet, *stubScheduleExceptionAdd, *stubScheduleExceptionRemove)
		form   url.Values
	}{
		{
			name: "la semana",
			break_: func(set *stubScheduleSet, _ *stubScheduleExceptionAdd, _ *stubScheduleExceptionRemove) {
				set.err = errors.New("disco lleno")
			},
			form: scheduleWeekSubmission(map[string]string{
				scheduleOpenPrefix + "1_1":  "09:00",
				scheduleClosePrefix + "1_1": "12:00",
			}),
		},
		{
			name: "la excepción",
			break_: func(_ *stubScheduleSet, add *stubScheduleExceptionAdd, _ *stubScheduleExceptionRemove) {
				add.err = errors.New("disco lleno")
			},
			form: scheduleExceptionSubmission(),
		},
		{
			name: "la baja",
			break_: func(_ *stubScheduleSet, _ *stubScheduleExceptionAdd, remove *stubScheduleExceptionRemove) {
				remove.err = errors.New("disco lleno")
			},
			form: scheduleRemovalSubmission(),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, team, _, set, add, remove := scheduleSettings()
			team.accounts = scheduleTeam()
			tc.break_(set, add, remove)
			panel := buildSchedulePanelForRole(t, settings, auth.RoleOwner)

			rec := post(panel, pathSettingsSchedules, "127.0.0.1:3002", boardCookies(), tc.form)

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("POST con el almacén roto = %d, se espera 500", rec.Code)
			}
			if strings.Contains(rec.Body.String(), "disco lleno") {
				t.Fatalf("el 500 filtró el error interno; el cuerpo es\n%s", rec.Body.String())
			}
		})
	}
}

// scheduleExceptionSubmission is one exception from the form, as a browser sends it.
func scheduleExceptionSubmission() url.Values {
	form := boardForm(map[string]string{
		formScheduleStaff:         scheduleStaffID,
		formScheduleExceptionKind: string(domain.ExceptionBlock),
		formScheduleExceptionFrom: "2026-12-24",
		formScheduleExceptionTo:   "2026-12-24",
	})
	form.Set(formScheduleAction, actionAddScheduleException)
	return form
}

// scheduleRemovalSubmission is one removal from the list, as a browser sends it.
func scheduleRemovalSubmission() url.Values {
	form := boardForm(map[string]string{
		formScheduleStaff:       scheduleStaffID,
		formScheduleExceptionID: scheduleBlockID,
	})
	form.Set(formScheduleAction, actionRemoveScheduleException)
	return form
}

// --- T6 S5: el perfil del negocio (RF16) -----------------------------------

// This section is the transport suite of the business profile: the read of the three sections, the
// Owner/Admin gate of the document, the three section submissions and the rule that a rejection comes
// back with the typed values of ONE section while the other two keep the store's.
//
// Everything runs against DOUBLES, so what is pinned is the transport's own decisions: who may see the
// page, which carrier reaches the use case, what this transport parses (a coordinate, the threshold),
// which status an answer becomes and what the flash may say. The section rules themselves — the required
// name, the link shapes, the coordinate pair, the threshold's bound, the Owner-only write — have their
// own suite in internal/application/usecase and arrive here as the *domain.SemanticError the use case
// would have written.

// stubBusinessProfileRead is RF16's profile read: it answers the record it holds and records the caller
// of every call, so "a refused page read nothing" is an observable fact.
type stubBusinessProfileRead struct {
	record  dto.BusinessProfileRecord
	callers []auth.Caller
	err     error
}

func (s *stubBusinessProfileRead) Read(_ context.Context, caller auth.Caller) (dto.BusinessProfileRecord, error) {
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.BusinessProfileRecord{}, s.err
	}
	return s.record, nil
}

// stubBusinessIdentitySave is the identity section's write: the CARRIER the transport built is what the
// suite reads, and a scripted error is the use case refusing.
type stubBusinessIdentitySave struct {
	inputs  []dto.BusinessIdentityInput
	callers []auth.Caller
	err     error
}

func (s *stubBusinessIdentitySave) SaveIdentity(_ context.Context, caller auth.Caller, identity dto.BusinessIdentityInput) (dto.BusinessProfileRecord, error) {
	s.inputs = append(s.inputs, identity)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.BusinessProfileRecord{}, s.err
	}
	return dto.BusinessProfileRecord{Configured: true}, nil
}

// stubBusinessAddressSave is the address section's write.
type stubBusinessAddressSave struct {
	inputs  []dto.BusinessAddressInput
	callers []auth.Caller
	err     error
}

func (s *stubBusinessAddressSave) SaveAddress(_ context.Context, caller auth.Caller, address dto.BusinessAddressInput) (dto.BusinessProfileRecord, error) {
	s.inputs = append(s.inputs, address)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.BusinessProfileRecord{}, s.err
	}
	return dto.BusinessProfileRecord{Configured: true}, nil
}

// stubBusinessLoyaltySave is the loyalty section's write.
type stubBusinessLoyaltySave struct {
	inputs  []dto.BusinessLoyaltyInput
	callers []auth.Caller
	err     error
}

func (s *stubBusinessLoyaltySave) SaveLoyalty(_ context.Context, caller auth.Caller, loyalty dto.BusinessLoyaltyInput) (dto.BusinessProfileRecord, error) {
	s.inputs = append(s.inputs, loyalty)
	s.callers = append(s.callers, caller)
	if s.err != nil {
		return dto.BusinessProfileRecord{}, s.err
	}
	return dto.BusinessProfileRecord{Configured: true}, nil
}

// profileSettings is the settings wiring of the profile suite: the four doubles, addressable by the test
// that scripts them.
func profileSettings() (*SettingsDependencies, *stubBusinessProfileRead, *stubBusinessIdentitySave, *stubBusinessAddressSave, *stubBusinessLoyaltySave) {
	read, identity := &stubBusinessProfileRead{}, &stubBusinessIdentitySave{}
	address, loyalty := &stubBusinessAddressSave{}, &stubBusinessLoyaltySave{}
	settings := panelSettingsFakes()
	settings.ProfileRead, settings.ProfileIdentity = read, identity
	settings.ProfileAddress, settings.ProfileLoyalty = address, loyalty
	return settings, read, identity, address, loyalty
}

// buildProfilePanelForRole wires the panel for the account of a known role.
func buildProfilePanelForRole(t *testing.T, settings *SettingsDependencies, role auth.Role) *Handler {
	t.Helper()
	return buildCatalogPanel(t, settings, dto.AccountEligibility{
		Exists:  true,
		Enabled: true,
		Role:    string(role),
	})
}

// profileRecordFixture is the configured profile the suite reads: the business's public face, with one
// social link, a pair of coordinates and the two loyalty thresholds.
func profileRecordFixture() dto.BusinessProfileRecord {
	lat, lng := -34.6037, -58.3816
	days, followUp := 30, 7
	return dto.BusinessProfileRecord{
		Configured:       true,
		Name:             "Taller Kike",
		Description:      "Reparación de bicicletas.",
		Phone:            "+54 11 5555-1234",
		Email:            "hola@taller.example",
		WebsiteURL:       "https://taller.example",
		OnlineStoreURL:   "https://tienda.example",
		Links:            []dto.BusinessLink{{Network: "instagram", URL: "https://instagram.com/taller"}},
		Address:          "Av. Siempre Viva 742",
		Lat:              &lat,
		Lng:              &lng,
		MapsURL:          "https://maps.example/taller",
		InactivityDays:   &days,
		LeadFollowupDays: &followUp,
	}
}

// profileIdentitySubmission is one identity section from the form, as a browser sends it.
func profileIdentitySubmission(fields map[string]string) url.Values {
	complete := map[string]string{
		formProfileName:        "Taller Kike",
		formProfileDescription: "Reparación de bicicletas.",
		formProfilePhone:       "+54 11 5555-1234",
		formProfileEmail:       "hola@taller.example",
		formProfileWebsite:     "https://taller.example",
		formProfileOnlineStore: "https://tienda.example",
	}
	for name, value := range fields {
		complete[name] = value
	}
	form := boardForm(complete)
	form.Add(formProfileLinkNetwork, "instagram")
	form.Add(formProfileLinkURL, "https://instagram.com/taller")
	// La fila vacía que el documento siempre deja al final para agregar una red.
	form.Add(formProfileLinkNetwork, "")
	form.Add(formProfileLinkURL, "")
	form.Set(formProfileAction, actionSaveIdentity)
	return form
}

// profileAddressSubmission is one address section from the form.
func profileAddressSubmission(fields map[string]string) url.Values {
	complete := map[string]string{
		formProfileAddress: "Av. Siempre Viva 742",
		formProfileLat:     "-34.6037",
		formProfileLng:     "-58.3816",
		formProfileMapsURL: "https://maps.example/taller",
	}
	for name, value := range fields {
		complete[name] = value
	}
	form := boardForm(complete)
	form.Set(formProfileAction, actionSaveAddress)
	return form
}

// profileLoyaltySubmission is one loyalty section from the form: the two thresholds, each as the digits
// the person typed. An empty string is a field left empty, which is how that column is CLEARED.
func profileLoyaltySubmission(inactivity, followUp string) url.Values {
	form := boardForm(map[string]string{
		formProfileInactivityDays:   inactivity,
		formProfileLeadFollowupDays: followUp,
	})
	form.Set(formProfileAction, actionSaveLoyalty)
	return form
}

// --- GET /settings/perfil: who reads it and what it shows ------------------

// TestProfileRendersTheThreeSections pins the document: the Owner sees the three section forms with the
// stored values — the identity, the coordinates rendered back as decimals, the social row and the
// threshold — and the Admin sees the same facts read-only, never a form the use case would refuse.
func TestProfileRendersTheThreeSections(t *testing.T) {
	t.Run("owner", func(t *testing.T) {
		settings, read, _, _, _ := profileSettings()
		read.record = profileRecordFixture()
		panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

		rec := get(panel, pathSettingsProfile, "127.0.0.1:3002", authenticated())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s como owner = %d, se espera 200", pathSettingsProfile, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{
			// Las tres secciones, por su nombre.
			"Datos y canales", "Dirección", "Fidelización",
			// Los valores guardados, en su campo.
			`value="Taller Kike"`, `value="hola@taller.example"`, `value="https://taller.example"`,
			"Reparación de bicicletas.",
			// La fila de la red social y el enlace del mapa.
			`value="instagram"`, `value="https://instagram.com/taller"`, `value="https://maps.example/taller"`,
			// Las coordenadas rendidas como el número que se guardó, no con ceros de relleno.
			`value="-34.6037"`, `value="-58.3816"`,
			// Los dos umbrales de la sección, cada uno en su campo, y una fila vacía para una red nueva.
			`value="30"`, `name="dias_seguimiento_lead"`, `value="7"`,
			// Los tres botones de la ruta, uno por sección.
			`value="identidad"`, `value="direccion"`, `value="fidelidad"`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("el documento no muestra %q; el cuerpo es\n%s", want, body)
			}
		}
		if len(read.callers) != 1 || read.callers[0].Role != auth.RoleOwner {
			t.Fatalf("lecturas = %+v, se espera una con el rol del owner", read.callers)
		}
	})

	t.Run("admin", func(t *testing.T) {
		settings, read, _, _, _ := profileSettings()
		read.record = profileRecordFixture()
		panel := buildProfilePanelForRole(t, settings, auth.RoleAdmin)

		rec := get(panel, pathSettingsProfile, "127.0.0.1:3002", authenticated())

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s como admin = %d, se espera 200", pathSettingsProfile, rec.Code)
		}
		body := rec.Body.String()
		// El admin lee el perfil: los valores están.
		for _, want := range []string{
			"Taller Kike", "hola@taller.example", "Av. Siempre Viva 742",
			"-34.6037, -58.3816", "cada 30 días sin actividad",
			"aviso al vendedor pasados 7 días sin actividad",
			"Solo el Owner configura el perfil del negocio",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("el documento del admin no muestra %q; el cuerpo es\n%s", want, body)
			}
		}
		// Y no hay un solo formulario de escritura: la página no le ofrece lo que el caso de uso le va a
		// rechazar.
		for _, unwanted := range []string{
			`action="/settings/perfil"`, `value="identidad"`, `name="dias_inactividad"`,
			`name="dias_seguimiento_lead"`,
		} {
			if strings.Contains(body, unwanted) {
				t.Fatalf("el documento del admin ofrece %q, que no puede usar", unwanted)
			}
		}
	})
}

// TestProfileRefusesEveryRoleBelowOwnerAndAdmin pins the gate of the document: a staff member reads the
// business's public data through Hermes, not from the panel, and an account that may no longer act
// answers the same way — the login — with no use case called.
func TestProfileRefusesEveryRoleBelowOwnerAndAdmin(t *testing.T) {
	cases := []struct {
		name     string
		standing dto.AccountEligibility
	}{
		{name: "staff", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleStaff)}},
		{name: "cliente", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: string(auth.RoleClient)}},
		{name: "rol desconocido", standing: dto.AccountEligibility{Exists: true, Enabled: true, Role: "fantasma"}},
		{name: "la cuenta ya no existe", standing: dto.AccountEligibility{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, read, _, _, _ := profileSettings()
			read.record = profileRecordFixture()
			panel := buildCatalogPanel(t, settings, tc.standing)

			rec := get(panel, pathSettingsProfile, "127.0.0.1:3002", authenticated())

			if rec.Code != http.StatusSeeOther {
				t.Fatalf("GET %s como %s = %d, se espera 303 al login", pathSettingsProfile, tc.name, rec.Code)
			}
			if got := rec.Header().Get("Location"); got != "/login" {
				t.Fatalf("Location = %q, se espera /login", got)
			}
			if len(read.callers) != 0 {
				t.Fatalf("lecturas = %d, se espera ninguna: la página se rechazó antes de leer", len(read.callers))
			}
		})
	}
}

// TestProfileUnconfiguredSaysWhichSectionCreatesTheRow pins the honest state of an installation whose
// profile does not exist: the document says so and names the section that creates it, instead of
// presenting empty fields as stored values.
func TestProfileUnconfiguredSaysWhichSectionCreatesTheRow(t *testing.T) {
	settings, read, _, _, _ := profileSettings()
	panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsProfile, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s sin perfil = %d, se espera 200", pathSettingsProfile, rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "todavía no está configurado") {
		t.Fatalf("el documento no dice que el perfil no está configurado; el cuerpo es\n%s", rec.Body.String())
	}
	if read.record.Configured {
		t.Fatal("el double contestó un perfil configurado en una prueba del estado vacío")
	}
}

// TestProfileReadRefusalBecomesTheNotice pins a read the use case refused: the sentence is the page's
// notice and the sections stay empty — there is no store answer to render.
func TestProfileReadRefusalBecomesTheNotice(t *testing.T) {
	settings, read, _, _, _ := profileSettings()
	sentence := "tu rol no permite consultar el perfil del negocio."
	read.err = domain.NewSemanticError(usecase.CodeRoleNotAllowed, sentence)
	panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsProfile, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s con la lectura rechazada = %d, se espera 200 con el aviso", pathSettingsProfile, rec.Code)
	}
	if !strings.Contains(rec.Body.String(), html.EscapeString(sentence)) {
		t.Fatalf("el documento no lleva la sentencia de la lectura; el cuerpo es\n%s", rec.Body.String())
	}
}

// TestProfileReadFailureIs500 pins the store boundary of the read: a failure that is not a business
// sentence is the panel's generic 500, never three empty sections dressed as "nothing configured".
func TestProfileReadFailureIs500(t *testing.T) {
	settings, read, _, _, _ := profileSettings()
	read.err = errors.New("disco lleno")
	panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsProfile, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET con el almacén roto = %d, se espera 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "disco lleno") {
		t.Fatalf("el 500 filtró el error interno; el cuerpo es\n%s", rec.Body.String())
	}
}

// --- POST /settings/perfil: the three sections -----------------------------

// TestProfileSavesTheIdentitySection pins the identity submission: every text crosses verbatim, the
// social rows arrive zipped as the parallel lists they are, the carrier reaches the use case with the
// caller's role, and a real write answers Post/Redirect/Get with the flash parked.
func TestProfileSavesTheIdentitySection(t *testing.T) {
	settings, read, identity, _, _ := profileSettings()
	read.record = profileRecordFixture()
	panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

	form := profileIdentitySubmission(map[string]string{formProfileName: "Taller Kike Nuevo"})
	rec := post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST identidad = %d, se espera 303", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != pathSettingsProfile {
		t.Fatalf("Location = %q, se espera %q", got, pathSettingsProfile)
	}
	if len(identity.inputs) != 1 {
		t.Fatalf("escrituras = %d, se esperaba una", len(identity.inputs))
	}
	saved := identity.inputs[0]
	if saved.Name != "Taller Kike Nuevo" || saved.Email != "hola@taller.example" {
		t.Fatalf("carrier de identidad = %+v, se esperaba el tipeado", saved)
	}
	if len(saved.Links) != 2 || saved.Links[0].Network != "instagram" || saved.Links[1].Network != "" {
		t.Fatalf("enlaces = %+v, se esperaban las dos filas del formulario en orden", saved.Links)
	}
	if identity.callers[0].Role != auth.RoleOwner {
		t.Fatalf("el rol del carrier = %q, se espera owner", identity.callers[0].Role)
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie == nil {
		t.Fatal("una escritura exitosa no aparcó el aviso")
	}
}

// TestProfileSavesTheAddressSection pins the one thing this transport parses besides the threshold: the
// two coordinates are TEXT in the form and reach the use case as a pair of numbers.
func TestProfileSavesTheAddressSection(t *testing.T) {
	settings, read, _, address, _ := profileSettings()
	read.record = profileRecordFixture()
	panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

	rec := post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), profileAddressSubmission(nil))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST dirección = %d, se espera 303", rec.Code)
	}
	if len(address.inputs) != 1 {
		t.Fatalf("escrituras = %d, se esperaba una", len(address.inputs))
	}
	saved := address.inputs[0]
	if saved.Address != "Av. Siempre Viva 742" || saved.MapsURL != "https://maps.example/taller" {
		t.Fatalf("carrier de dirección = %+v, se esperaba el tipeado", saved)
	}
	if saved.Lat == nil || saved.Lng == nil || *saved.Lat != -34.6037 || *saved.Lng != -58.3816 {
		t.Fatalf("coordenadas = %v / %v, se esperaba el par leído", saved.Lat, saved.Lng)
	}
}

// TestProfileSavesAndClearsTheLoyaltySection pins the threshold in both directions: the digits become an
// integer, and an EMPTY field reaches the use case as nil — the column's NULL, which is how the reminder
// is turned off.
func TestProfileSavesAndClearsTheLoyaltySection(t *testing.T) {
	settings, read, _, _, loyalty := profileSettings()
	read.record = profileRecordFixture()
	panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

	rec := post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), profileLoyaltySubmission("45", "7"))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST fidelización = %d, se espera 303", rec.Code)
	}
	if len(loyalty.inputs) != 1 || loyalty.inputs[0].InactivityDays == nil || *loyalty.inputs[0].InactivityDays != 45 {
		t.Fatalf("escrituras = %+v, se esperaba el umbral 45", loyalty.inputs)
	}

	rec = post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), profileLoyaltySubmission("", ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST fidelización vacío = %d, se espera 303", rec.Code)
	}
	if len(loyalty.inputs) != 2 || loyalty.inputs[1].InactivityDays != nil {
		t.Fatalf("escrituras = %+v, se esperaba nil para vaciar el umbral", loyalty.inputs)
	}
}

// TestProfileSavesTheLeadFollowUpThreshold pins the section's second field in both directions: the
// stored digits are rendered back into their own input, a submission carries BOTH thresholds (they are
// one section, so one save names the two columns), and an empty follow-up reaches the use case as nil —
// the column's NULL, which is how the follow-up rule is turned off without touching the reminder.
func TestProfileSavesTheLeadFollowUpThreshold(t *testing.T) {
	settings, read, _, _, loyalty := profileSettings()
	read.record = profileRecordFixture()
	panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

	rec := get(panel, pathSettingsProfile, "127.0.0.1:3002", authenticated())
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, se espera 200", pathSettingsProfile, rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, `name="dias_seguimiento_lead"`) {
		t.Fatalf("la sección no ofrece el umbral de seguimiento; el cuerpo es\n%s", body)
	}

	rec = post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), profileLoyaltySubmission("45", "10"))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST fidelización = %d, se espera 303", rec.Code)
	}
	if len(loyalty.inputs) != 1 {
		t.Fatalf("escrituras = %d, se esperaba una", len(loyalty.inputs))
	}
	if saved := loyalty.inputs[0]; saved.LeadFollowupDays == nil || *saved.LeadFollowupDays != 10 {
		t.Fatalf("carrier = %+v, se esperaba el umbral de seguimiento 10", saved)
	}
	if saved := loyalty.inputs[0]; saved.InactivityDays == nil || *saved.InactivityDays != 45 {
		t.Fatalf("carrier = %+v, se esperaba el umbral de inactividad 45 en la misma sección", saved)
	}

	rec = post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), profileLoyaltySubmission("45", ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST fidelización con el seguimiento vacío = %d, se espera 303", rec.Code)
	}
	if len(loyalty.inputs) != 2 || loyalty.inputs[1].LeadFollowupDays != nil {
		t.Fatalf("escrituras = %+v, se esperaba nil para vaciar el seguimiento", loyalty.inputs)
	}
	if loyalty.inputs[1].InactivityDays == nil || *loyalty.inputs[1].InactivityDays != 45 {
		t.Fatalf("vaciar el seguimiento arrastró el recordatorio: %+v", loyalty.inputs[1])
	}
}

// loyaltyThresholdStore is the domain.BusinessProfileStore double of the end-to-end loyalty test. It is
// the STORE and not the use case, because the rejection this test pins is the USE CASE's: the panel's
// form, the transport's parsing and the bound rule have to run together for "the stored row is
// unchanged" to mean anything.
type loyaltyThresholdStore struct {
	stored domain.BusinessProfile
	writes []domain.BusinessLoyalty
}

func (s *loyaltyThresholdStore) LoadBusinessProfile(context.Context) (domain.BusinessProfile, bool, error) {
	return s.stored, true, nil
}

func (s *loyaltyThresholdStore) SaveBusinessIdentity(context.Context, domain.BusinessIdentity) error {
	return nil
}

func (s *loyaltyThresholdStore) UpdateBusinessAddress(context.Context, domain.BusinessAddress) (bool, error) {
	return true, nil
}

func (s *loyaltyThresholdStore) UpdateBusinessLoyalty(_ context.Context, loyalty domain.BusinessLoyalty) (bool, error) {
	s.writes = append(s.writes, loyalty)
	s.stored.InactivityDays, s.stored.LeadFollowupDays = loyalty.InactivityDays, loyalty.LeadFollowupDays
	return true, nil
}

// profileKindMinutesStore is the domain.BookingProfileStore double the profile end-to-end tests need
// to satisfy the use case's fail-closed constructor: they exercise other sections and never touch
// the class durations.
type profileKindMinutesStore struct{}

func (profileKindMinutesStore) LoadKindMinutes(context.Context) (map[domain.BookingKind]int, error) {
	return map[domain.BookingKind]int{}, nil
}

func (profileKindMinutesStore) SaveKindMinutes(context.Context, map[domain.BookingKind]int) error {
	return nil
}

// TestProfileRefusesALeadFollowUpThresholdThatCannotBeZero pins the panel-to-use-case path of a value the
// schema refuses: zero and a negative number come back as the document (200) with the use case's own
// Spanish sentence, and the stored row keeps its thresholds because the section is rejected WHOLE.
func TestProfileRefusesALeadFollowUpThresholdThatCannotBeZero(t *testing.T) {
	for _, days := range []string{"0", "-2"} {
		t.Run(days, func(t *testing.T) {
			settings, read, _, _, _ := profileSettings()
			read.record = profileRecordFixture()
			inactivity, followUp := 30, 7
			store := &loyaltyThresholdStore{stored: domain.BusinessProfile{
				Name: "Taller Kike", InactivityDays: &inactivity, LeadFollowupDays: &followUp,
			}}
			admin, err := usecase.NewBusinessProfileAdmin(store, profileKindMinutesStore{})
			if err != nil {
				t.Fatalf("NewBusinessProfileAdmin() error inesperado: %v", err)
			}
			settings.ProfileLoyalty = admin
			panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

			rec := post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), profileLoyaltySubmission("40", days))
			if rec.Code != http.StatusOK {
				t.Fatalf("POST fidelización con %q = %d, se espera 200 con la frase", days, rec.Code)
			}
			want := "el umbral de seguimiento de leads tiene que ser un número entero de días mayor que cero"
			if !strings.Contains(rec.Body.String(), want) {
				t.Fatalf("el documento no dice %q; el cuerpo es\n%s", want, rec.Body.String())
			}
			if len(store.writes) != 0 {
				t.Fatalf("escrituras = %+v, se esperaba ninguna: la sección se rechaza entera", store.writes)
			}
			if store.stored.InactivityDays == nil || *store.stored.InactivityDays != 30 {
				t.Fatalf("el rechazo escribió: el recordatorio quedó en %v", store.stored.InactivityDays)
			}
			if store.stored.LeadFollowupDays == nil || *store.stored.LeadFollowupDays != 7 {
				t.Fatalf("el rechazo escribió: el seguimiento quedó en %v", store.stored.LeadFollowupDays)
			}
		})
	}
}

// TestProfileRefusesTheTextsItCannotRead pins the two refusals this transport owns, and the fact that they
// stop BEFORE the use case: a coordinate whose text is not a decimal and a threshold whose text is not an
// integer come back as the document (200) with the section echoed and no write.
func TestProfileRefusesTheTextsItCannotRead(t *testing.T) {
	cases := []struct {
		name   string
		form   url.Values
		want   string
		stored func(*stubBusinessAddressSave, *stubBusinessLoyaltySave) int
	}{
		{
			name: "latitud que no es un número",
			form: profileAddressSubmission(map[string]string{formProfileLat: "marte"}),
			want: msgProfileLatitudeInvalid,
			stored: func(address *stubBusinessAddressSave, _ *stubBusinessLoyaltySave) int {
				return len(address.inputs)
			},
		},
		{
			name: "longitud que no es un número",
			form: profileAddressSubmission(map[string]string{formProfileLng: "-58,3816"}),
			want: msgProfileLongitudeInvalid,
			stored: func(address *stubBusinessAddressSave, _ *stubBusinessLoyaltySave) int {
				return len(address.inputs)
			},
		},
		{
			// "NaN" lo parsea ParseFloat y después NINGUNA comparación de rango lo atrapa
			// (NaN < -90 y NaN > 90 son las dos falsas): sin esta guarda el caso de uso
			// dejaría pasar la coordenada, SQLite la guardaría como NULL y el Owner leería
			// "listo" con las coordenadas borradas.
			name: "latitud no finita",
			form: profileAddressSubmission(map[string]string{formProfileLat: "NaN"}),
			want: msgProfileLatitudeInvalid,
			stored: func(address *stubBusinessAddressSave, _ *stubBusinessLoyaltySave) int {
				return len(address.inputs)
			},
		},
		{
			name: "longitud infinita",
			form: profileAddressSubmission(map[string]string{formProfileLng: "+Inf"}),
			want: msgProfileLongitudeInvalid,
			stored: func(address *stubBusinessAddressSave, _ *stubBusinessLoyaltySave) int {
				return len(address.inputs)
			},
		},
		{
			name: "umbral que no es un entero",
			form: profileLoyaltySubmission("treinta", "7"),
			want: msgProfileDaysInvalid,
			stored: func(_ *stubBusinessAddressSave, loyalty *stubBusinessLoyaltySave) int {
				return len(loyalty.inputs)
			},
		},
		{
			name: "umbral de seguimiento que no es un entero",
			form: profileLoyaltySubmission("30", "una semana"),
			want: msgProfileLeadFollowupDaysInvalid,
			stored: func(_ *stubBusinessAddressSave, loyalty *stubBusinessLoyaltySave) int {
				return len(loyalty.inputs)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, read, _, address, loyalty := profileSettings()
			read.record = profileRecordFixture()
			panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

			rec := post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), tc.form)

			if rec.Code != http.StatusOK {
				t.Fatalf("POST con texto ilegible = %d, se espera 200 con la frase", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("el documento no dice %q; el cuerpo es\n%s", tc.want, rec.Body.String())
			}
			if got := tc.stored(address, loyalty); got != 0 {
				t.Fatalf("escrituras = %d, se esperaba ninguna: el texto no llegó a un caso de uso", got)
			}
			// La sección se ecoa: lo que la persona tipeó sigue en el documento.
			if !strings.Contains(rec.Body.String(), "Av. Siempre Viva 742") {
				t.Fatalf("el rechazo perdió lo tipeado; el cuerpo es\n%s", rec.Body.String())
			}
			if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
				t.Fatalf("un rechazo aparcó un aviso: %+v", cookie)
			}
		})
	}
}

// TestProfileSemanticRejectionKeepsTheTypedSectionOnly pins the whole point of the section split: the use
// case refuses the identity section, the document comes back with the values THAT section typed and the
// other two still showing the store's — a rejection never drags the rest with it.
func TestProfileSemanticRejectionKeepsTheTypedSectionOnly(t *testing.T) {
	settings, read, identity, _, _ := profileSettings()
	read.record = profileRecordFixture()
	sentence := "el sitio web del negocio tiene que ser un enlace completo, con http:// o https://."
	identity.err = domain.NewSemanticError(usecase.CodeInvalidBusinessProfile, sentence)
	panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

	form := profileIdentitySubmission(map[string]string{
		formProfileName:    "Taller Tipeado",
		formProfileWebsite: "taller.example",
	})
	rec := post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST rechazado = %d, se espera 200 con la sentencia", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, html.EscapeString(sentence)) {
		t.Fatalf("el documento no lleva la sentencia del caso de uso; el cuerpo es\n%s", body)
	}
	// La sección rechazada muestra lo tipeado.
	for _, want := range []string{`value="Taller Tipeado"`, `value="taller.example"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("el documento no conserva lo tipeado (%q); el cuerpo es\n%s", want, body)
		}
	}
	// Las otras dos secciones siguen mostrando la tienda.
	for _, want := range []string{`value="Av. Siempre Viva 742"`, `value="-34.6037"`, `value="30"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("el rechazo arrastró otra sección: falta %q; el cuerpo es\n%s", want, body)
		}
	}
	if cookie := responseCookie(t, rec, flashCookieName); cookie != nil {
		t.Fatalf("un rechazo aparcó un aviso: %+v", cookie)
	}
}

// TestProfileRefusesAnUnknownAction pins the dispatcher: a submission that names no action, or one this
// route does not have, is a malformed submission and not a method problem — the document comes back (200,
// no `Allow`) with the panel's sentence, no section is written and the page is still read.
func TestProfileRefusesAnUnknownAction(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(url.Values)
	}{
		{name: "sin accion", mutate: func(form url.Values) { form.Del(formProfileAction) }},
		{name: "una acción que no existe", mutate: func(form url.Values) { form.Set(formProfileAction, "guardar_todo") }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, read, identity, address, loyalty := profileSettings()
			read.record = profileRecordFixture()
			panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

			form := profileIdentitySubmission(nil)
			tc.mutate(form)
			rec := post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), form)

			if rec.Code != http.StatusOK {
				t.Fatalf("POST sin acción = %d, se espera 200 con la frase", rec.Code)
			}
			if got := rec.Header().Get("Allow"); got != "" {
				t.Fatalf("Allow = %q, se espera vacío: el verbo es el que la ruta acepta", got)
			}
			if !strings.Contains(rec.Body.String(), msgUnknownAction) {
				t.Fatalf("el documento no dice %q; el cuerpo es\n%s", msgUnknownAction, rec.Body.String())
			}
			if len(identity.inputs) != 0 || len(address.inputs) != 0 || len(loyalty.inputs) != 0 {
				t.Fatalf("un envío sin acción escribió: %d identidades, %d direcciones, %d umbrales",
					len(identity.inputs), len(address.inputs), len(loyalty.inputs))
			}
			if len(read.callers) != 1 {
				t.Fatalf("lecturas = %d, se espera una: el cuerpo ES el documento", len(read.callers))
			}
		})
	}
}

// TestProfilePostWithoutCSRFIs403 pins the prologue the screen reuses: a submission without the
// double-submit token is refused before any use case sees it.
func TestProfilePostWithoutCSRFIs403(t *testing.T) {
	settings, read, identity, _, _ := profileSettings()
	read.record = profileRecordFixture()
	panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

	form := profileIdentitySubmission(nil)
	form.Del(formFieldCSRF)
	rec := post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), form)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST sin token = %d, se espera 403", rec.Code)
	}
	if len(identity.inputs) != 0 || len(read.callers) != 0 {
		t.Fatalf("una petición sin token llegó a un caso de uso: %d escrituras, %d lecturas",
			len(identity.inputs), len(read.callers))
	}
}

// TestProfileRefusesAnotherVerb pins the Spanish 405 of the route, with both methods it accepts.
func TestProfileRefusesAnotherVerb(t *testing.T) {
	settings, _, _, _, _ := profileSettings()
	panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

	rec := issue(panel, http.MethodPut, pathSettingsProfile, "127.0.0.1:3002", authenticated())

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT %s = %d, se espera 405", pathSettingsProfile, rec.Code)
	}
	if got, want := rec.Header().Get("Allow"), "POST, GET"; got != want {
		t.Fatalf("Allow = %q, se espera %q", got, want)
	}
}

// TestProfileWriteFailureIs500 pins the store boundary of the three sections: a failure that is not a
// business sentence is the panel's generic 500, never a redirect that would disguise it.
func TestProfileWriteFailureIs500(t *testing.T) {
	cases := []struct {
		name   string
		form   url.Values
		break_ func(*stubBusinessIdentitySave, *stubBusinessAddressSave, *stubBusinessLoyaltySave)
	}{
		{
			name: "datos y canales",
			form: profileIdentitySubmission(nil),
			break_: func(identity *stubBusinessIdentitySave, _ *stubBusinessAddressSave, _ *stubBusinessLoyaltySave) {
				identity.err = errors.New("disco lleno")
			},
		},
		{
			name: "dirección",
			form: profileAddressSubmission(nil),
			break_: func(_ *stubBusinessIdentitySave, address *stubBusinessAddressSave, _ *stubBusinessLoyaltySave) {
				address.err = errors.New("disco lleno")
			},
		},
		{
			name: "fidelización",
			form: profileLoyaltySubmission("30", "7"),
			break_: func(_ *stubBusinessIdentitySave, _ *stubBusinessAddressSave, loyalty *stubBusinessLoyaltySave) {
				loyalty.err = errors.New("disco lleno")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, read, identity, address, loyalty := profileSettings()
			read.record = profileRecordFixture()
			tc.break_(identity, address, loyalty)
			panel := buildProfilePanelForRole(t, settings, auth.RoleOwner)

			rec := post(panel, pathSettingsProfile, "127.0.0.1:3002", boardCookies(), tc.form)

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("POST con el almacén roto = %d, se espera 500", rec.Code)
			}
			if strings.Contains(rec.Body.String(), "disco lleno") {
				t.Fatalf("el 500 filtró el error interno; el cuerpo es\n%s", rec.Body.String())
			}
		})
	}
}
