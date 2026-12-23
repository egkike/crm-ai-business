package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/mcp"
)

// This file pins the F2 T4 wire contract (odd/tasks/workflow-engine.md, S2/S3):
// the Owner's administration tools are announced to the Owner alone, the destructive
// delete passes the double gate over the wire (first call describes, second call
// executes), the decoders enforce the bounds the schemas declare, and the type
// discovery read answers the seeded pipelines.
//
// The tools run over the REAL use cases (their RBAC, their Spanish prose and their
// fail-closed rules) with only the persistence doubled — the SQL is pinned by the
// repository tests.

// The administration tool names, spelled here so the tests pin the wire names of
// RF6/RF7 independently of the constants the package uses.
const (
	saveWorkflowConfigTool = "save_workflow_config"
	getWorkflowConfigTool  = "get_workflow_config"
	listTicketTypesTool    = "list_ticket_types"
	createAreaTool         = "create_area"
	renameAreaTool         = "rename_area"
	deleteAreaTool         = "delete_area"
	assignAreaStaffTool    = "assign_area_staff"
	unassignAreaStaffTool  = "unassign_area_staff"
	listAreasTool          = "list_areas"
)

// adminToolNames is every tool the administration surface adds, used by the
// tools/list assertions.
var adminToolNames = []string{
	saveWorkflowConfigTool, getWorkflowConfigTool, listTicketTypesTool,
	createAreaTool, renameAreaTool, deleteAreaTool,
	assignAreaStaffTool, unassignAreaStaffTool, listAreasTool,
}

// fakeAdminWorkflows is the config store double behind the real use cases: the
// configs, the fail-closed save and the per-state ticket counts the R4-001 rule
// reads.
type fakeAdminWorkflows struct {
	mu      sync.Mutex
	configs map[string]domain.WorkflowConfig
	counts  map[string]map[string]int
	creates int
	upserts int
}

func newFakeAdminWorkflows(configs ...domain.WorkflowConfig) *fakeAdminWorkflows {
	workflows := &fakeAdminWorkflows{
		configs: map[string]domain.WorkflowConfig{},
		counts:  map[string]map[string]int{},
	}
	for _, config := range configs {
		workflows.configs[config.TypeName] = config
	}
	return workflows
}

func (f *fakeAdminWorkflows) LoadConfig(_ context.Context, typeName string) (domain.WorkflowConfig, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	config, found := f.configs[typeName]
	return config, found, nil
}

func (f *fakeAdminWorkflows) SaveConfig(ctx context.Context, cfg domain.WorkflowConfig) (bool, error) {
	created, err := f.UpsertConfig(ctx, cfg)
	return !created && err == nil, err
}

func (f *fakeAdminWorkflows) UpsertConfig(_ context.Context, cfg domain.WorkflowConfig) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, existed := f.configs[cfg.TypeName]
	f.configs[cfg.TypeName] = cfg
	f.upserts++
	return !existed, nil
}

// writes reports both write paths separately, the way the usecase and web
// doubles keep them: create and upsert are distinct operations on this port.
func (f *fakeAdminWorkflows) writes() (creates, upserts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.creates, f.upserts
}

// CreateConfig is the create-only write the administration port demands
// (domain.WorkflowConfigAdminStore): a name already held answers created=false and changes nothing,
// the way the adapter's pure INSERT on the UNIQUE name does. No tool of this surface creates a type
// today, so nothing here calls it — but the double must answer the PORT the use cases are built on,
// and the port is what makes that a compile-time requirement instead of a run-time assertion.
func (f *fakeAdminWorkflows) CreateConfig(_ context.Context, cfg domain.WorkflowConfig) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, existed := f.configs[cfg.TypeName]; existed {
		return false, nil
	}
	f.configs[cfg.TypeName] = cfg
	f.creates++
	return true, nil
}

func (f *fakeAdminWorkflows) ListConfigs(context.Context) ([]domain.WorkflowConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	configs := make([]domain.WorkflowConfig, 0, len(f.configs))
	for _, config := range f.configs {
		configs = append(configs, config)
	}
	sort.Slice(configs, func(i, j int) bool { return configs[i].TypeName < configs[j].TypeName })
	return configs, nil
}

func (f *fakeAdminWorkflows) TicketCountsByState(_ context.Context, typeName string) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	counts := make(map[string]int, 4)
	for state, count := range f.counts[typeName] {
		counts[state] = count
	}
	return counts, nil
}

// fakeAdminAreas is the area store double behind the real use cases.
type fakeAdminAreas struct {
	mu      sync.Mutex
	areas   map[string]domain.Area
	members map[string][]domain.AreaMember
	usage   map[string]domain.AreaUsage
	deletes int
}

func newFakeAdminAreas(areas ...domain.Area) *fakeAdminAreas {
	store := &fakeAdminAreas{
		areas:   map[string]domain.Area{},
		members: map[string][]domain.AreaMember{},
		usage:   map[string]domain.AreaUsage{},
	}
	for _, area := range areas {
		store.areas[area.ID] = area
	}
	return store
}

func (f *fakeAdminAreas) CreateArea(_ context.Context, area domain.Area) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.areas[area.ID]; exists {
		return errFakeDriver
	}
	f.areas[area.ID] = area
	return nil
}

func (f *fakeAdminAreas) RenameArea(_ context.Context, id, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	area, found := f.areas[id]
	if !found {
		return false, nil
	}
	area.Name = name
	f.areas[id] = area
	return true, nil
}

func (f *fakeAdminAreas) DeleteArea(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, found := f.areas[id]; !found {
		return false, nil
	}
	delete(f.areas, id)
	f.deletes++
	return true, nil
}

func (f *fakeAdminAreas) ListAreas(context.Context) ([]domain.Area, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	areas := make([]domain.Area, 0, len(f.areas))
	for _, area := range f.areas {
		areas = append(areas, area)
	}
	sort.Slice(areas, func(i, j int) bool {
		return strings.ToLower(areas[i].Name) < strings.ToLower(areas[j].Name)
	})
	return areas, nil
}

func (f *fakeAdminAreas) AreaByName(_ context.Context, name string) (domain.Area, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, area := range f.areas {
		if area.Name == name {
			return area, true, nil
		}
	}
	for _, area := range f.areas {
		if strings.EqualFold(area.Name, name) {
			return area, true, nil
		}
	}
	return domain.Area{}, false, nil
}

func (f *fakeAdminAreas) AreaUsage(_ context.Context, id string) (domain.AreaUsage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.usage[id], nil
}

func (f *fakeAdminAreas) AssignStaff(_ context.Context, areaID, accountID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, member := range f.members[areaID] {
		if member.AccountID == accountID {
			return nil
		}
	}
	f.members[areaID] = append(f.members[areaID], domain.AreaMember{AccountID: accountID})
	return nil
}

func (f *fakeAdminAreas) UnassignStaff(_ context.Context, areaID, accountID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	members := make([]domain.AreaMember, 0, len(f.members[areaID]))
	removed := false
	for _, member := range f.members[areaID] {
		if member.AccountID == accountID {
			removed = true
			continue
		}
		members = append(members, member)
	}
	f.members[areaID] = members
	return removed, nil
}

func (f *fakeAdminAreas) ListAreaMembers(_ context.Context, areaID string) ([]domain.AreaMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.AreaMember(nil), f.members[areaID]...), nil
}

func (f *fakeAdminAreas) ListAreasByAccount(context.Context, string) ([]domain.Area, error) {
	return nil, nil
}

// fakeAccountDirectory is the AccountDirectory double.
type fakeAccountDirectory struct{ known map[string]bool }

func (f *fakeAccountDirectory) AccountExistsByID(_ context.Context, id string) (bool, error) {
	return f.known[id], nil
}

// adminFixture is the transport over the real administration use cases.
type adminFixture struct {
	*ports
	handler   http.Handler
	workflows *fakeAdminWorkflows
	areas     *fakeAdminAreas
}

// newAdminFixture wires the administration tools into the handler's default set
// (the same way the composition root does) and adds a client-role identity, because
// the client must neither see nor reach them.
func newAdminFixture(t *testing.T) *adminFixture {
	t.Helper()

	ports := newPorts()
	ports.resolver.add(emailCaller, auth.Caller{
		ID:   "44444444-4444-4444-8444-444444444444",
		Name: "Cliente",
		Role: auth.RoleClient,
	})

	workflows := newFakeAdminWorkflows(domain.ConsultaTemplate(), ventaWorkflow())
	areas := newFakeAdminAreas(domain.Area{ID: ventasAreaID, Name: "Ventas"})
	accounts := &fakeAccountDirectory{known: map[string]bool{staffAccountID: true}}

	save, err := usecase.NewSaveWorkflowConfig(workflows, workflows, areas)
	if err != nil {
		t.Fatalf("NewSaveWorkflowConfig() error inesperado: %v", err)
	}
	get, err := usecase.NewGetWorkflowConfig(workflows, areas)
	if err != nil {
		t.Fatalf("NewGetWorkflowConfig() error inesperado: %v", err)
	}
	types, err := usecase.NewListTicketTypes(workflows, areas)
	if err != nil {
		t.Fatalf("NewListTicketTypes() error inesperado: %v", err)
	}
	admin, err := usecase.NewAreaAdmin(areas, accounts)
	if err != nil {
		t.Fatalf("NewAreaAdmin() error inesperado: %v", err)
	}

	handler, err := mcp.NewHandler(mcp.Dependencies{
		CallerResolver: ports.resolver,
		RegisterClient: ports.register,
		WorkflowAdmin: &mcp.WorkflowAdminDependencies{
			Save:  save,
			Get:   get,
			Types: types,
		},
		AreaAdmin: &mcp.AreaAdminDependencies{Admin: admin},
	})
	if err != nil {
		t.Fatalf("NewHandler() = %v, se espera un handler", err)
	}

	return &adminFixture{ports: ports, handler: handler, workflows: workflows, areas: areas}
}

// workflowWire is the configuration object as it appears on the wire.
type workflowWire struct {
	TicketType   string `json:"ticket_type"`
	DefaultArea  string `json:"default_area"`
	InitialState string `json:"initial_state"`
	States       []struct {
		Name          string `json:"name"`
		DeadlineHours *int   `json:"deadline_hours"`
		OnEnterAlert  bool   `json:"on_enter_alert"`
		OnExitAlert   bool   `json:"on_exit_alert"`
	} `json:"states"`
	Transitions []struct {
		From       string `json:"from"`
		To         string `json:"to"`
		MinRole    string `json:"min_role"`
		RoundRobin bool   `json:"round_robin"`
	} `json:"transitions"`
	Created bool `json:"created"`
}

// areaWire is the area object as it appears on the wire.
type areaWire struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Members []struct {
		AccountID string `json:"account_id"`
		Name      string `json:"name"`
	} `json:"members"`
}

// structuredContent decodes the structured payload of a successful call.
func structuredContent(t *testing.T, response rpcResponse, target any) {
	t.Helper()

	if response.Error != nil {
		t.Fatalf("la herramienta falló: %+v", response.Error)
	}
	var result callToolResult
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatalf("tools/call result ilegible: %v (%s)", err, response.Result)
	}
	if result.IsError {
		t.Fatalf("la herramienta devolvió isError: %+v", result.Content)
	}
	if err := json.Unmarshal(result.StructuredContent, target); err != nil {
		t.Fatalf("structuredContent ilegible: %v (%s)", err, result.StructuredContent)
	}
}

// TestAdminToolMapIsRoleFiltered pins the first barrier of the double RBAC on the
// wire: the Owner sees the administration, the team sees only the reads, and a
// client sees none of it. The refusal happens before the handler runs.
func TestAdminToolMapIsRoleFiltered(t *testing.T) {
	fixture := newAdminFixture(t)

	ownerTools := listTools(t, fixture.handler, ownerCaller)
	for _, name := range adminToolNames {
		if !contains(ownerTools, name) {
			t.Fatalf("tools/list del Owner = %v, se espera incluir %q", ownerTools, name)
		}
	}

	staffTools := listTools(t, fixture.handler, staffCaller)
	for _, name := range []string{getWorkflowConfigTool, listTicketTypesTool, listAreasTool} {
		if !contains(staffTools, name) {
			t.Fatalf("tools/list del staff = %v, se espera incluir %q", staffTools, name)
		}
	}
	for _, name := range []string{saveWorkflowConfigTool, createAreaTool, renameAreaTool, deleteAreaTool, assignAreaStaffTool, unassignAreaStaffTool} {
		if contains(staffTools, name) {
			t.Fatalf("tools/list del staff = %v, no debe incluir %q", staffTools, name)
		}
	}

	clientTools := listTools(t, fixture.handler, emailCaller)
	for _, name := range adminToolNames {
		if contains(clientTools, name) {
			t.Fatalf("tools/list del cliente = %v, no debe incluir %q", clientTools, name)
		}
	}

	// A staff member invoking the Owner's tool is refused by the registry, with the
	// transport's own class and without executing anything.
	response := callTool(t, fixture.handler, staffCaller, saveWorkflowConfigTool, `{
		"ticket_type":"consulta","initial_state":"nuevo","states":[{"name":"nuevo"}]}`)
	if response.Error == nil || response.Error.Code != -32000 {
		t.Fatalf("response = %+v, se esperaba el rechazo de autorización -32000", response.Error)
	}
	if got := response.dataCode(t); got != "role_not_allowed" {
		t.Fatalf("data.code = %q, se esperaba role_not_allowed", got)
	}
	if creates, upserts := fixture.workflows.writes(); creates != 0 || upserts != 0 {
		t.Fatalf("escrituras = %d creaciones + %d upserts, el rechazo no debe ejecutar la herramienta", creates, upserts)
	}
}

// TestSaveAndReadWorkflowConfigOverTheWire pins the whole-config save and its read:
// the config crosses the wire complete, the area travels by name and comes back
// resolved, and the read returns what the store holds.
func TestSaveAndReadWorkflowConfigOverTheWire(t *testing.T) {
	fixture := newAdminFixture(t)

	saved := callTool(t, fixture.handler, ownerCaller, saveWorkflowConfigTool, `{
  "ticket_type":"postventa",
  "default_area":"Ventas",
  "initial_state":"abierto",
  "states":[
    {"name":"abierto","deadline_hours":48,"on_enter_alert":true},
    {"name":"cerrado","on_exit_alert":true}
  ],
  "transitions":[{"from":"abierto","to":"cerrado","min_role":"staff","round_robin":true}]
}`)

	var config workflowWire
	structuredContent(t, saved, &config)
	if !config.Created {
		t.Fatal("created = false al guardar un tipo nuevo")
	}
	if config.TicketType != "postventa" || config.DefaultArea != "Ventas" || config.InitialState != "abierto" {
		t.Fatalf("config = %+v, se esperaba el tipo, el área y el estado inicial enviados", config)
	}
	if len(config.States) != 2 || config.States[0].DeadlineHours == nil || *config.States[0].DeadlineHours != 48 {
		t.Fatalf("estados = %+v, se esperaba el deadline de 48 horas", config.States)
	}
	if len(config.Transitions) != 1 || !config.Transitions[0].RoundRobin || config.Transitions[0].MinRole != "staff" {
		t.Fatalf("transiciones = %+v, se esperaba la regla enviada", config.Transitions)
	}

	// The stored config carries the area's row id, and the read resolves the name.
	if stored := fixture.workflows.configs["postventa"]; stored.DefaultAreaID != ventasAreaID {
		t.Fatalf("default_area_id guardado = %q, se esperaba el id del área 'Ventas'", stored.DefaultAreaID)
	}

	read := callTool(t, fixture.handler, staffCaller, getWorkflowConfigTool, `{"ticket_type":"postventa"}`)
	var reread workflowWire
	structuredContent(t, read, &reread)
	if reread.DefaultArea != "Ventas" || len(reread.States) != 2 || reread.Created {
		t.Fatalf("config leída = %+v, se esperaba la guardada", reread)
	}
}

// TestInvalidConfigCrossesTheWireAsASemanticRejection pins the RF6 criterion end to
// end: the config with a transition to a state that does not exist is rejected whole
// with the domain's Spanish prose (the sanitization boundary keeps it intact) and
// nothing is written.
func TestInvalidConfigCrossesTheWireAsASemanticRejection(t *testing.T) {
	fixture := newAdminFixture(t)

	response := callTool(t, fixture.handler, ownerCaller, saveWorkflowConfigTool, `{
  "ticket_type":"consulta",
  "initial_state":"nuevo",
  "states":[{"name":"nuevo"}],
  "transitions":[{"from":"nuevo","to":"no-existe","min_role":"staff"}]
}`)
	assertSemanticWire(t, response, usecase.CodeInvalidWorkflowTransition,
		"el estado de destino 'no-existe' no existe en el workflow.")
	if creates, upserts := fixture.workflows.writes(); creates != 0 || upserts != 0 {
		t.Fatalf("escrituras = %d creaciones + %d upserts, la config inválida no debe guardarse", creates, upserts)
	}
}

// TestDeleteAreaDoubleGateOverTheWire pins the destructive operation as the agent
// experiences it: the first call writes nothing and answers `confirmation_required`
// with the exact effects, the second call executes and reports them.
func TestDeleteAreaDoubleGateOverTheWire(t *testing.T) {
	fixture := newAdminFixture(t)
	fixture.areas.usage[ventasAreaID] = domain.AreaUsage{
		TicketCount:     2,
		MemberCount:     1,
		DefaultForTypes: []string{"venta"},
	}

	first := callTool(t, fixture.handler, ownerCaller, deleteAreaTool, `{"area":"Ventas"}`)
	assertSemanticWire(t, first, usecase.CodeConfirmationRequired,
		"eliminar el área 'Ventas' afecta lo siguiente: 2 ticket(s) quedarán sin área (los tickets no se eliminan); "+
			"el tipo de ticket 'venta' se quedará sin área por defecto; 1 miembro(s) del equipo perderán la membresía. "+
			"Si querés seguir adelante, confirmá la eliminación: no se borra nada hasta que la confirmes.")
	if fixture.areas.deletes != 0 {
		t.Fatalf("borrados = %d, el primer gate no debe borrar nada", fixture.areas.deletes)
	}

	second := callTool(t, fixture.handler, ownerCaller, deleteAreaTool, `{"area":"Ventas","confirm":true}`)
	var deletion struct {
		Name            string   `json:"name"`
		DetachedTickets int      `json:"detached_tickets"`
		UnlinkedTypes   []string `json:"unlinked_types"`
	}
	structuredContent(t, second, &deletion)
	if deletion.Name != "Ventas" || deletion.DetachedTickets != 2 {
		t.Fatalf("resultado = %+v, se esperaba el área eliminada con sus tickets desvinculados", deletion)
	}
	if len(deletion.UnlinkedTypes) != 1 || deletion.UnlinkedTypes[0] != "venta" {
		t.Fatalf("tipos desvinculados = %v, se esperaba 'venta'", deletion.UnlinkedTypes)
	}
	if fixture.areas.deletes != 1 {
		t.Fatalf("borrados = %d, se esperaba exactamente uno", fixture.areas.deletes)
	}
}

// TestAreaToolsOverTheWire pins the RF7 area operations as the agent uses them: the
// creation is retry-safe (same area twice, no error), the staff assignment answers
// the membership, and the list shows the areas with their members.
func TestAreaToolsOverTheWire(t *testing.T) {
	fixture := newAdminFixture(t)

	created := callTool(t, fixture.handler, ownerCaller, createAreaTool, `{"name":"Soporte"}`)
	var area areaWire
	structuredContent(t, created, &area)
	if area.Name != "Soporte" || area.ID == "" {
		t.Fatalf("área = %+v, se esperaba el área creada con su id", area)
	}

	retried := callTool(t, fixture.handler, ownerCaller, createAreaTool, `{"name":"soporte"}`)
	var again areaWire
	structuredContent(t, retried, &again)
	if again.ID != area.ID {
		t.Fatalf("ids = %q / %q, la repetición debe devolver la misma área", area.ID, again.ID)
	}

	assigned := callTool(t, fixture.handler, ownerCaller, assignAreaStaffTool,
		`{"area":"Soporte","account_id":"`+staffAccountID+`"}`)
	var staffed areaWire
	structuredContent(t, assigned, &staffed)
	if len(staffed.Members) != 1 || staffed.Members[0].AccountID != staffAccountID {
		t.Fatalf("miembros = %+v, se esperaba la cuenta asignada", staffed.Members)
	}

	renamed := callTool(t, fixture.handler, ownerCaller, renameAreaTool,
		`{"area":"Soporte","new_name":"Soporte técnico"}`)
	var renamedArea areaWire
	structuredContent(t, renamed, &renamedArea)
	if renamedArea.Name != "Soporte técnico" || len(renamedArea.Members) != 1 {
		t.Fatalf("área renombrada = %+v, se esperaba el nombre nuevo y la membresía intacta", renamedArea)
	}

	listed := callTool(t, fixture.handler, staffCaller, listAreasTool, `{}`)
	var areas struct {
		Areas []areaWire `json:"areas"`
	}
	structuredContent(t, listed, &areas)
	if len(areas.Areas) != 2 || areas.Areas[0].Name != "Soporte técnico" || areas.Areas[1].Name != "Ventas" {
		t.Fatalf("áreas = %+v, se esperaban las dos ordenadas por nombre", areas.Areas)
	}

	unassigned := callTool(t, fixture.handler, ownerCaller, unassignAreaStaffTool,
		`{"area":"Soporte técnico","account_id":"`+staffAccountID+`"}`)
	var emptied areaWire
	structuredContent(t, unassigned, &emptied)
	if len(emptied.Members) != 0 {
		t.Fatalf("miembros tras quitar = %+v, se esperaba vacío", emptied.Members)
	}
}

// TestListTicketTypesOverTheWire pins the discovery read that makes create_ticket's
// optional ticket_type usable: the seeded 'venta' and 'consulta' with their areas and
// initial states.
func TestListTicketTypesOverTheWire(t *testing.T) {
	fixture := newAdminFixture(t)

	response := callTool(t, fixture.handler, staffCaller, listTicketTypesTool, `{}`)
	var types struct {
		Types []struct {
			Name         string `json:"name"`
			DefaultArea  string `json:"default_area"`
			InitialState string `json:"initial_state"`
			StateCount   int    `json:"state_count"`
		} `json:"types"`
	}
	structuredContent(t, response, &types)

	if len(types.Types) != 2 {
		t.Fatalf("tipos = %+v, se esperaban 'consulta' y 'venta'", types.Types)
	}
	if types.Types[0].Name != "consulta" || types.Types[0].DefaultArea != "" ||
		types.Types[0].InitialState != "nuevo" || types.Types[0].StateCount != 3 {
		t.Fatalf("consulta = %+v, se esperaba el template sin área fija", types.Types[0])
	}
	if types.Types[1].Name != "venta" || types.Types[1].DefaultArea != "Ventas" ||
		types.Types[1].InitialState != "nuevo" || types.Types[1].StateCount != 5 {
		t.Fatalf("venta = %+v, se esperaba el template con el área Ventas", types.Types[1])
	}
}

// TestAdminDecodersEnforceSchemaBounds pins review R3-schema-decoder-bounds for the
// new tools: every bound the schemas declare is enforced at the transport, so an
// outsized value is a protocol rejection (-32602 / invalid_arguments) instead of a
// business rejection one layer down.
func TestAdminDecodersEnforceSchemaBounds(t *testing.T) {
	fixture := newAdminFixture(t)

	longName := strings.Repeat("a", domain.MaxWorkflowNameLen+1)

	tooManyStates := make([]string, 0, domain.MaxWorkflowStates+1)
	for index := 0; index <= domain.MaxWorkflowStates; index++ {
		tooManyStates = append(tooManyStates, `{"name":"estado-`+strconv.Itoa(index)+`"}`)
	}

	tooManyTransitions := make([]string, 0, domain.MaxWorkflowTransitions+1)
	for index := 0; index <= domain.MaxWorkflowTransitions; index++ {
		tooManyTransitions = append(tooManyTransitions, `{"from":"a","to":"b","min_role":"staff"}`)
	}

	cases := []struct {
		name      string
		tool      string
		arguments string
	}{
		{
			name:      "nombre de área sobre el máximo",
			tool:      createAreaTool,
			arguments: `{"name":"` + longName + `"}`,
		},
		{
			name:      "nombre de tipo sobre el máximo",
			tool:      saveWorkflowConfigTool,
			arguments: `{"ticket_type":"` + longName + `","initial_state":"nuevo","states":[{"name":"nuevo"}]}`,
		},
		{
			name:      "más estados que el máximo",
			tool:      saveWorkflowConfigTool,
			arguments: `{"ticket_type":"x","initial_state":"estado-0","states":[` + strings.Join(tooManyStates, ",") + `]}`,
		},
		{
			name:      "más transiciones que el máximo",
			tool:      saveWorkflowConfigTool,
			arguments: `{"ticket_type":"x","initial_state":"a","states":[{"name":"a"},{"name":"b"}],"transitions":[` + strings.Join(tooManyTransitions, ",") + `]}`,
		},
		{
			name:      "deadline sobre el máximo",
			tool:      saveWorkflowConfigTool,
			arguments: `{"ticket_type":"x","initial_state":"a","states":[{"name":"a","deadline_hours":8761}]}`,
		},
		{
			name:      "deadline por debajo del mínimo",
			tool:      saveWorkflowConfigTool,
			arguments: `{"ticket_type":"x","initial_state":"a","states":[{"name":"a","deadline_hours":0}]}`,
		},
		{
			name:      "argumento adicional en el guardado",
			tool:      saveWorkflowConfigTool,
			arguments: `{"ticket_type":"x","initial_state":"a","states":[{"name":"a"}],"role":"owner"}`,
		},
		{
			name:      "clave adicional dentro de un estado",
			tool:      saveWorkflowConfigTool,
			arguments: `{"ticket_type":"x","initial_state":"a","states":[{"name":"a","position":1}]}`,
		},
		{
			name:      "clave adicional dentro de una transición",
			tool:      saveWorkflowConfigTool,
			arguments: `{"ticket_type":"x","initial_state":"a","states":[{"name":"a"}],"transitions":[{"from":"a","to":"b","min_role":"staff","id":"x"}]}`,
		},
		{
			name:      "confirm que no es booleano",
			tool:      deleteAreaTool,
			arguments: `{"area":"Ventas","confirm":"sí"}`,
		},
		{
			name:      "argumento adicional en el listado de áreas",
			tool:      listAreasTool,
			arguments: `{"limit":10}`,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			assertInvalidArguments(t, callTool(t, fixture.handler, ownerCaller, testCase.tool, testCase.arguments))
		})
	}

	// No refusal reached the store.
	if creates, upserts := fixture.workflows.writes(); creates != 0 || upserts != 0 || fixture.areas.deletes != 0 {
		t.Fatalf("escrituras: creaciones = %d, upserts = %d, borrados = %d; los rechazos de argumentos no deben escribir",
			creates, upserts, fixture.areas.deletes)
	}
}

// TestAdminDecodersAcceptTheBoundaries pins the other half of the bounds: exactly 50
// states and 8760 hours are INSIDE the declared schema and must be accepted, so the
// enforcement is a bound and not an off-by-one rejection.
func TestAdminDecodersAcceptTheBoundaries(t *testing.T) {
	fixture := newAdminFixture(t)

	states := make([]string, 0, domain.MaxWorkflowStates)
	for index := 0; index < domain.MaxWorkflowStates; index++ {
		states = append(states, `{"name":"estado-`+strconv.Itoa(index)+`"}`)
	}

	response := callTool(t, fixture.handler, ownerCaller, saveWorkflowConfigTool,
		`{"ticket_type":"limite","initial_state":"estado-0","states":[`+strings.Join(states, ",")+`]}`)

	var config workflowWire
	structuredContent(t, response, &config)
	if len(config.States) != domain.MaxWorkflowStates {
		t.Fatalf("estados = %d, se esperaban los %d del límite", len(config.States), domain.MaxWorkflowStates)
	}

	deadline := callTool(t, fixture.handler, ownerCaller, saveWorkflowConfigTool,
		`{"ticket_type":"deadline-limite","initial_state":"a","states":[{"name":"a","deadline_hours":8760}]}`)
	var bounded workflowWire
	structuredContent(t, deadline, &bounded)
	if bounded.States[0].DeadlineHours == nil || *bounded.States[0].DeadlineHours != domain.MaxDeadlineHours {
		t.Fatalf("deadline = %+v, se esperaba el máximo admitido", bounded.States[0].DeadlineHours)
	}
}

// TestAdminToolsRefusePartialWiring pins the construction rule: a partially wired
// administration refuses to build instead of announcing tools it cannot serve.
func TestAdminToolsRefusePartialWiring(t *testing.T) {
	ports := newPorts()

	if _, err := mcp.NewHandler(mcp.Dependencies{
		CallerResolver: ports.resolver,
		RegisterClient: ports.register,
		WorkflowAdmin:  &mcp.WorkflowAdminDependencies{},
	}); err == nil {
		t.Fatal("NewHandler() con la administración de workflows vacía debía fallar")
	}
	if _, err := mcp.NewHandler(mcp.Dependencies{
		CallerResolver: ports.resolver,
		RegisterClient: ports.register,
		AreaAdmin:      &mcp.AreaAdminDependencies{},
	}); err == nil {
		t.Fatal("NewHandler() con la administración de áreas vacía debía fallar")
	}

	// Nil means "no administration tools", which is a construction fact.
	handler, err := mcp.NewHandler(mcp.Dependencies{CallerResolver: ports.resolver, RegisterClient: ports.register})
	if err != nil {
		t.Fatalf("NewHandler() sin administración = %v, se espera un handler", err)
	}
	if names := listTools(t, handler, ownerCaller); contains(names, saveWorkflowConfigTool) || contains(names, listAreasTool) {
		t.Fatalf("tools/list = %v, no debe anunciar herramientas sin cablear", names)
	}
}

// TestAdminWorkflowsDoubleSeparatesCreatesFromUpserts pins R3-mcp-double-counts:
// CreateConfig and UpsertConfig are distinct writes on the admin port and the
// double must not fold them into one counter. A regression that increments the
// wrong field fails here instead of staying latent.
func TestAdminWorkflowsDoubleSeparatesCreatesFromUpserts(t *testing.T) {
	fake := newFakeAdminWorkflows()
	cfg := domain.WorkflowConfig{TypeName: "postventa"}

	created, err := fake.CreateConfig(context.Background(), cfg)
	if err != nil || !created {
		t.Fatalf("CreateConfig() = (%v, %v), se espera (true, nil)", created, err)
	}
	if creates, upserts := fake.writes(); creates != 1 || upserts != 0 {
		t.Fatalf("tras CreateConfig: creates=%d upserts=%d, se espera 1/0", creates, upserts)
	}

	upserted, err := fake.UpsertConfig(context.Background(), cfg)
	if err != nil || upserted {
		t.Fatalf("UpsertConfig() de un tipo existente = (%v, %v), se espera (false, nil)", upserted, err)
	}
	if creates, upserts := fake.writes(); creates != 1 || upserts != 1 {
		t.Fatalf("tras UpsertConfig: creates=%d upserts=%d, se espera 1/1", creates, upserts)
	}
}
