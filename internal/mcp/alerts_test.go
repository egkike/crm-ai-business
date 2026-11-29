package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/mcp"
)

// This file pins the RF11 tools at the transport: `get_pending_alerts` and
// `mark_alert_as_sent` ("Hermes las recoge con `get_pending_alerts` y las marca con
// `mark_alert_as_sent`").
//
// Three facts are asserted here and nowhere above: the tools are announced to the
// internal roles only (and REFUSED for a client before any handler runs), the page a
// caller receives is bounded by the identity the middleware resolved — never by an
// argument — and a delivery report is answered with the semantic class the caller
// branches on.

// The tool names of RF11.
const (
	getPendingAlertsToolName = "get_pending_alerts"
	markAlertToolName        = "mark_alert_as_sent"
)

// The ids the alert fixtures use.
const (
	alertIDDue     = "77777777-7777-4777-8777-000000007701"
	staffAreaID    = "88888888-8888-4888-8888-000000008801"
	alertAccountID = "22222222-2222-4222-8222-222222222222" // staffCaller's account
	unknownAlertID = "99999999-9999-4999-8999-000000009999"
)

// fakeAlertStore is the domain.AlertStore double of the transport tests: it answers
// the page, records the narrowing it was asked for and marks what the tool reports.
type fakeAlertStore struct {
	mu       sync.Mutex
	pending  []domain.Alert
	queries  []domain.PendingAlertQuery
	marked   []string
	failWith error
}

func (f *fakeAlertStore) InsertAlert(context.Context, domain.Alert) error {
	return errors.New("fakeAlertStore: el transporte no inserta alertas")
}

func (f *fakeAlertStore) ListOverdueTickets(context.Context, string) ([]domain.OverdueTicket, error) {
	return nil, errors.New("fakeAlertStore: el transporte no barre vencidos")
}

func (f *fakeAlertStore) InsertOverdueAlert(context.Context, domain.Alert) (bool, error) {
	return false, errors.New("fakeAlertStore: el transporte no inserta alertas")
}

func (f *fakeAlertStore) ListPendingAlerts(_ context.Context, query domain.PendingAlertQuery) ([]domain.Alert, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, query)
	if f.failWith != nil {
		return nil, f.failWith
	}
	return append([]domain.Alert(nil), f.pending...), nil
}

func (f *fakeAlertStore) MarkAlertSent(_ context.Context, id string) (domain.Alert, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.marked = append(f.marked, id)
	if f.failWith != nil {
		return domain.Alert{}, false, f.failWith
	}
	for _, alert := range f.pending {
		if alert.ID == id {
			alert.State = domain.AlertStateSent
			alert.SentAt = "2026-01-01T10:00:00.000Z"
			return alert, true, nil
		}
	}
	return domain.Alert{}, false, nil
}

func (f *fakeAlertStore) recordedQueries() []domain.PendingAlertQuery {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.PendingAlertQuery(nil), f.queries...)
}

func (f *fakeAlertStore) recordedMarks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.marked...)
}

// fakeAreaDirectory is the domain.AreaStore double: only the membership read is
// answerable (it is the seam RF8 and the alert queue share); every write refuses
// loudly instead of pretending.
type fakeAreaDirectory struct {
	byAccount map[string][]domain.Area
}

func newFakeAreaDirectory() *fakeAreaDirectory {
	return &fakeAreaDirectory{byAccount: map[string][]domain.Area{
		alertAccountID: {{ID: staffAreaID, Name: "Soporte"}},
	}}
}

func (f *fakeAreaDirectory) CreateArea(context.Context, domain.Area) error {
	return errors.New("fakeAreaDirectory: CreateArea no está implementado")
}

func (f *fakeAreaDirectory) RenameArea(context.Context, string, string) (bool, error) {
	return false, errors.New("fakeAreaDirectory: RenameArea no está implementado")
}

func (f *fakeAreaDirectory) DeleteArea(context.Context, string) (bool, error) {
	return false, errors.New("fakeAreaDirectory: DeleteArea no está implementado")
}

func (f *fakeAreaDirectory) ListAreas(context.Context) ([]domain.Area, error) {
	return nil, errors.New("fakeAreaDirectory: ListAreas no está implementado")
}

func (f *fakeAreaDirectory) AreaByName(context.Context, string) (domain.Area, bool, error) {
	return domain.Area{}, false, errors.New("fakeAreaDirectory: AreaByName no está implementado")
}

func (f *fakeAreaDirectory) AreaUsage(context.Context, string) (domain.AreaUsage, error) {
	return domain.AreaUsage{}, errors.New("fakeAreaDirectory: AreaUsage no está implementado")
}

func (f *fakeAreaDirectory) AssignStaff(context.Context, string, string) error {
	return errors.New("fakeAreaDirectory: AssignStaff no está implementado")
}

func (f *fakeAreaDirectory) UnassignStaff(context.Context, string, string) (bool, error) {
	return false, errors.New("fakeAreaDirectory: UnassignStaff no está implementado")
}

func (f *fakeAreaDirectory) ListAreaMembers(context.Context, string) ([]domain.AreaMember, error) {
	return nil, errors.New("fakeAreaDirectory: ListAreaMembers no está implementado")
}

func (f *fakeAreaDirectory) ListAreasByAccount(_ context.Context, accountID string) ([]domain.Area, error) {
	return append([]domain.Area(nil), f.byAccount[accountID]...), nil
}

// alertsFixture is the transport with the RF11 tools wired the way the composition
// root wires them: the REAL use cases over the doubles, so the wire sees the same
// decisions production sees.
type alertsFixture struct {
	*ports
	handler http.Handler
	alerts  *fakeAlertStore
}

// newAlertsFixture builds the handler with the two alert tools.
func newAlertsFixture(t *testing.T) *alertsFixture {
	t.Helper()

	ports := newPorts()
	ports.resolver.add(emailCaller, auth.Caller{
		ID:   "44444444-4444-4444-8444-444444444444",
		Name: "Cliente",
		Role: auth.RoleClient,
	})
	ports.resolver.add("adminCaller", auth.Caller{
		ID:   "55555555-5555-4555-8555-555555555501",
		Name: "Admin",
		Role: auth.RoleAdmin,
	})

	alerts := &fakeAlertStore{}
	pending, err := usecase.NewGetPendingAlerts(alerts, newFakeAreaDirectory())
	if err != nil {
		t.Fatalf("NewGetPendingAlerts() error inesperado: %v", err)
	}
	mark, err := usecase.NewMarkAlertAsSent(alerts)
	if err != nil {
		t.Fatalf("NewMarkAlertAsSent() error inesperado: %v", err)
	}

	handler, err := mcp.NewHandler(mcp.Dependencies{
		CallerResolver: ports.resolver,
		RegisterClient: ports.register,
		Alerts:         &mcp.AlertDependencies{Pending: pending, MarkSent: mark},
	})
	if err != nil {
		t.Fatalf("NewHandler() = %v, se espera un handler", err)
	}
	return &alertsFixture{ports: ports, handler: handler, alerts: alerts}
}

// alertWire is one alert as the tools announce it.
type alertWire struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	ClientID  string          `json:"client_id"`
	AccountID string          `json:"account_id"`
	AreaID    string          `json:"area_id"`
	State     string          `json:"state"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt string          `json:"created_at"`
	SentAt    string          `json:"sent_at"`
}

// alertListResult decodes the page of `get_pending_alerts`.
func alertListResult(t *testing.T, response rpcResponse) ([]alertWire, int) {
	t.Helper()

	var result callToolResult
	if response.Error != nil {
		t.Fatalf("la herramienta falló: %+v", response.Error)
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatalf("tools/call result ilegible: %v (%s)", err, response.Result)
	}
	if result.IsError {
		t.Fatalf("la herramienta devolvió isError: %s", result.StructuredContent)
	}

	var page struct {
		Alerts []alertWire `json:"alerts"`
		Limit  int         `json:"limit"`
		Offset int         `json:"offset"`
	}
	if err := json.Unmarshal(result.StructuredContent, &page); err != nil {
		t.Fatalf("structuredContent ilegible: %v (%s)", err, result.StructuredContent)
	}
	return page.Alerts, page.Limit
}

// alertCallResult decodes the answer of `mark_alert_as_sent`.
func alertCallResult(t *testing.T, response rpcResponse) alertWire {
	t.Helper()

	var result callToolResult
	if response.Error != nil {
		t.Fatalf("la herramienta falló: %+v", response.Error)
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatalf("tools/call result ilegible: %v (%s)", err, response.Result)
	}
	if result.IsError {
		t.Fatalf("la herramienta devolvió isError: %s", result.StructuredContent)
	}

	var alert alertWire
	if err := json.Unmarshal(result.StructuredContent, &alert); err != nil {
		t.Fatalf("structuredContent ilegible: %v (%s)", err, result.StructuredContent)
	}
	return alert
}

// TestAlertToolsAreInternalOnly pins RF2's role-based tools/list for RF11: the two
// tools are announced to owner, admin and staff, and a client neither sees them nor
// can invoke them — the refusal happens before any handler runs.
func TestAlertToolsAreInternalOnly(t *testing.T) {
	fixture := newAlertsFixture(t)

	for _, callerID := range []string{ownerCaller, staffCaller, "adminCaller"} {
		names := listTools(t, fixture.handler, callerID)
		for _, want := range []string{getPendingAlertsToolName, markAlertToolName} {
			if !contains(names, want) {
				t.Fatalf("tools de %s = %v, falta %q", callerID, names, want)
			}
		}
	}

	names := listTools(t, fixture.handler, emailCaller)
	for _, hidden := range []string{getPendingAlertsToolName, markAlertToolName} {
		if contains(names, hidden) {
			t.Fatalf("tools del cliente = %v, %q no debe anunciarse", names, hidden)
		}
	}

	response := callTool(t, fixture.handler, emailCaller, getPendingAlertsToolName, `{}`)
	if response.Error == nil || response.Error.Code != -32000 {
		t.Fatalf("tools/call del cliente = %+v, se esperaba -32000", response.Error)
	}
	if code := response.dataCode(t); code != "role_not_allowed" {
		t.Fatalf("data.code = %q, se esperaba role_not_allowed", code)
	}
	if len(fixture.alerts.recordedQueries()) != 0 {
		t.Fatal("el cliente llegó al caso de uso: el gate del registro debía rechazarlo antes")
	}

	// The same for the delivery report: a client cannot mark anything.
	response = callTool(t, fixture.handler, emailCaller, markAlertToolName, `{"alert_id":"`+alertIDDue+`"}`)
	if response.Error == nil || response.Error.Code != -32000 {
		t.Fatalf("mark_alert_as_sent del cliente = %+v, se esperaba -32000", response.Error)
	}
	if len(fixture.alerts.recordedMarks()) != 0 {
		t.Fatal("el cliente llegó a marcar una alerta")
	}
}

// TestPendingAlertsAreNarrowedByTheResolvedCaller pins the RF8-style narrowing at
// the transport: the owner's page is the whole queue, the staff's page is bound to
// its areas and its account — and NO wire argument can widen either, because the
// tools accept none.
func TestPendingAlertsAreNarrowedByTheResolvedCaller(t *testing.T) {
	fixture := newAlertsFixture(t)
	fixture.alerts.pending = []domain.Alert{
		{ID: alertIDDue, Kind: domain.AlertKindOverdue, AreaID: staffAreaID, State: domain.AlertStatePending,
			Payload: `{"ticket_id":"ticket-a"}`, CreatedAt: "2026-01-01T00:00:00.000Z"},
	}

	t.Run("owner", func(t *testing.T) {
		alerts, limit := alertListResult(t, callTool(t, fixture.handler, ownerCaller, getPendingAlertsToolName, `{}`))
		if len(alerts) != 1 || alerts[0].ID != alertIDDue {
			t.Fatalf("alerts = %+v, se esperaba la alerta pendiente", alerts)
		}
		if alerts[0].Kind != string(domain.AlertKindOverdue) || alerts[0].State != domain.AlertStatePending {
			t.Fatalf("alerta = %+v, se esperaba el tipo y el estado guardados", alerts[0])
		}
		if string(alerts[0].Payload) != `{"ticket_id":"ticket-a"}` {
			t.Fatalf("payload = %s, el documento guardado viaja tal cual", alerts[0].Payload)
		}
		if limit != usecase.DefaultAlertListLimit {
			t.Fatalf("limit = %d, se esperaba el default", limit)
		}
		if query := fixture.alerts.recordedQueries()[0]; !query.Unrestricted {
			t.Fatalf("query = %+v, el owner lee la cola entera", query)
		}
	})

	t.Run("staff", func(t *testing.T) {
		fixture := newAlertsFixture(t)
		alertListResult(t, callTool(t, fixture.handler, staffCaller, getPendingAlertsToolName, `{"limit":5}`))
		query := fixture.alerts.recordedQueries()[0]
		if query.Unrestricted {
			t.Fatalf("query = %+v, un staff nunca lee la cola entera", query)
		}
		if query.ViewerID != alertAccountID {
			t.Fatalf("viewer = %q, se esperaba la cuenta resuelta del staff", query.ViewerID)
		}
		if len(query.AreaIDs) != 1 || query.AreaIDs[0] != staffAreaID {
			t.Fatalf("áreas = %v, se esperaban las áreas del staff", query.AreaIDs)
		}
		if query.Limit != 5 {
			t.Fatalf("limit = %d, se esperaba el pedido", query.Limit)
		}
	})
}

// TestGetPendingAlertsHonoursThePageBounds pins the bounds style of the ticket list:
// the schema announces 1..50 and the decoder refuses anything else as
// invalid_arguments instead of silently capping it.
func TestGetPendingAlertsHonoursThePageBounds(t *testing.T) {
	fixture := newAlertsFixture(t)

	for _, arguments := range []string{`{"limit":0}`, `{"limit":51}`, `{"offset":-1}`, `{"limit":"cinco"}`, `{"client_id":"x"}`} {
		response := callTool(t, fixture.handler, ownerCaller, getPendingAlertsToolName, arguments)
		if response.Error == nil {
			t.Fatalf("get_pending_alerts(%s) = nil error, se esperaba invalid_arguments", arguments)
		}
		if code := response.dataCode(t); code != "invalid_arguments" {
			t.Fatalf("get_pending_alerts(%s) data.code = %q, se esperaba invalid_arguments", arguments, code)
		}
	}
	if len(fixture.alerts.recordedQueries()) != 0 {
		t.Fatal("un argumento inválido llegó al caso de uso")
	}
}

// TestMarkAlertAsSentReportsTheDelivery pins the delivery report end to end: the
// first report marks the alert, a repeated one is SUCCESS (Hermes retrying must not
// see an error), and an unknown id is the Spanish semantic rejection with its class.
func TestMarkAlertAsSentReportsTheDelivery(t *testing.T) {
	fixture := newAlertsFixture(t)
	fixture.alerts.pending = []domain.Alert{
		{ID: alertIDDue, Kind: domain.AlertKindOverdue, AreaID: staffAreaID, State: domain.AlertStatePending},
	}

	first := alertCallResult(t, callTool(t, fixture.handler, staffCaller, markAlertToolName, `{"alert_id":"`+alertIDDue+`"}`))
	if first.ID != alertIDDue || first.State != string(domain.AlertStateSent) || first.SentAt == "" {
		t.Fatalf("alerta = %+v, se esperaba marcada como enviada con su instante", first)
	}

	second := alertCallResult(t, callTool(t, fixture.handler, staffCaller, markAlertToolName, `{"alert_id":"`+alertIDDue+`"}`))
	if second.State != string(domain.AlertStateSent) {
		t.Fatalf("segundo reporte = %+v, volver a marcarla es éxito", second)
	}
	if len(fixture.alerts.recordedMarks()) != 2 {
		t.Fatalf("marcadas = %v, los dos informes de envío llegan al store", fixture.alerts.recordedMarks())
	}

	response := callTool(t, fixture.handler, staffCaller, markAlertToolName, `{"alert_id":"`+unknownAlertID+`"}`)
	if response.Error == nil || response.Error.Code != -32002 {
		t.Fatalf("alerta desconocida = %+v, se esperaba -32002", response.Error)
	}
	if code := response.dataCode(t); code != string(usecase.CodeAlertNotFound) {
		t.Fatalf("data.code = %q, se esperaba %q", code, usecase.CodeAlertNotFound)
	}
	if response.Error.Message != "no existe una alerta con ese identificador." {
		t.Fatalf("mensaje = %q, se espera la frase semántica en español", response.Error.Message)
	}

	// The SHAPE of the call is validated by the transport (an unknown key is a second
	// contract, a missing id is a protocol error), and the VALUE is the use case's
	// (a padded id is trimmed there, which is where every other ticket tool validates
	// its ids too). Either way nothing malformed reaches the store.
	before := len(fixture.alerts.recordedMarks())
	rejections := []struct {
		arguments string
		wantCode  string
	}{
		{arguments: `{}`, wantCode: "invalid_arguments"},
		{arguments: `{"alert_id":"` + alertIDDue + `","force":true}`, wantCode: "invalid_arguments"},
		{arguments: `{"alert_id":"   "}`, wantCode: string(usecase.CodeInvalidAlert)},
	}
	for _, rejection := range rejections {
		response := callTool(t, fixture.handler, staffCaller, markAlertToolName, rejection.arguments)
		if response.Error == nil {
			t.Fatalf("mark_alert_as_sent(%s) = nil error, se esperaba un rechazo", rejection.arguments)
		}
		if code := response.dataCode(t); code != rejection.wantCode {
			t.Fatalf("mark_alert_as_sent(%s) data.code = %q, se esperaba %q",
				rejection.arguments, code, rejection.wantCode)
		}
	}
	if after := len(fixture.alerts.recordedMarks()); after != before {
		t.Fatalf("marcadas = %d → %d, las llamadas inválidas no llegan al store", before, after)
	}
}

// TestAlertToolsCollapseInternalFailures pins the sanitization boundary for the new
// tools: a driver failure is never rendered — the caller receives the generic
// internal error, exactly like every other tool of the product.
func TestAlertToolsCollapseInternalFailures(t *testing.T) {
	fixture := newAlertsFixture(t)
	fixture.alerts.failWith = errFakeDriver

	response := callTool(t, fixture.handler, ownerCaller, getPendingAlertsToolName, `{}`)
	if response.Error == nil {
		t.Fatal("get_pending_alerts() = nil error, un fallo interno debe responder un error")
	}
	if response.Error.Message != "error interno del servidor" {
		t.Fatalf("mensaje = %q, los internos se colapsan al genérico", response.Error.Message)
	}

	response = callTool(t, fixture.handler, ownerCaller, markAlertToolName, `{"alert_id":"`+alertIDDue+`"}`)
	if response.Error == nil || response.Error.Message != "error interno del servidor" {
		t.Fatalf("mark_alert_as_sent() = %+v, los internos se colapsan al genérico", response.Error)
	}
}

// TestAlertDependenciesAreWiredAsAWhole pins the construction rule: a partially
// wired alert surface is refused, never announced half-built.
func TestAlertDependenciesAreWiredAsAWhole(t *testing.T) {
	if _, err := mcp.NewHandler(mcp.Dependencies{
		CallerResolver: newFakeResolver(),
		RegisterClient: &fakeRegisterClient{resolver: newFakeResolver()},
		Alerts:         &mcp.AlertDependencies{},
	}); err == nil {
		t.Fatal("NewHandler(alertas a medias) = nil error, se esperaba el rechazo de construcción")
	}

	// A handler with no AlertDependencies at all is a valid handler without the tools
	// (the F1 composition), and keeps working.
	handler := newFixture(t).handler
	if names := listTools(t, handler, ownerCaller); contains(names, getPendingAlertsToolName) {
		t.Fatalf("tools = %v, la cola no se anuncia sin cablear", names)
	}
}
