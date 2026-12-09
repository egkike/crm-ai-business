package usecase_test

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the F2 T4 administration contract (odd/tasks/workflow-engine.md,
// S2/S3): the Owner configures the whole workflow by conversation (fail-closed),
// the destructive area delete passes a double gate that names its effects, the area
// creation is retry-safe, and every Owner-only operation refuses the roles below it.
//
// The tests go through the use cases only — never through internal storage — over
// doubles that record what they were asked to write, so "nothing was written" is an
// observable fact (writes == 0) and not an inference.

const (
	adminOwnerID = "00000000-0000-4000-8000-00000000a001"
	adminAdminID = "00000000-0000-4000-8000-00000000a002"
	adminAreaID  = "00000000-0000-4000-8000-00000000a101"
	staffAccount = "00000000-0000-4000-8000-00000000a201"
)

// adminOwner, adminAdmin and adminStaff are the resolved callers of the role gate.
func adminOwner() auth.Caller       { return ticketCaller(adminOwnerID, auth.RoleOwner) }
func adminAdmin() auth.Caller       { return ticketCaller(adminAdminID, auth.RoleAdmin) }
func adminStaffCaller() auth.Caller { return ticketCaller(staffAccount, auth.RoleStaff) }

// fakeAdminWorkflows is the domain.WorkflowConfigAdminStore double: the configs it
// holds, the writes it received and the create-or-replace answer.
type fakeAdminWorkflows struct {
	configs map[string]domain.WorkflowConfig
	upserts []domain.WorkflowConfig
	creates int
	err     error
}

func newFakeAdminWorkflows(configs ...domain.WorkflowConfig) *fakeAdminWorkflows {
	workflows := &fakeAdminWorkflows{configs: map[string]domain.WorkflowConfig{}}
	for _, config := range configs {
		workflows.configs[config.TypeName] = config
	}
	return workflows
}

func (f *fakeAdminWorkflows) LoadConfig(_ context.Context, typeName string) (domain.WorkflowConfig, bool, error) {
	if f.err != nil {
		return domain.WorkflowConfig{}, false, f.err
	}
	config, found := f.configs[typeName]
	return config, found, nil
}

func (f *fakeAdminWorkflows) SaveConfig(ctx context.Context, cfg domain.WorkflowConfig) (bool, error) {
	if _, found := f.configs[cfg.TypeName]; !found {
		return false, nil
	}
	created, err := f.UpsertConfig(ctx, cfg)
	return created == false && err == nil, err
}

func (f *fakeAdminWorkflows) UpsertConfig(_ context.Context, cfg domain.WorkflowConfig) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	_, existed := f.configs[cfg.TypeName]
	f.upserts = append(f.upserts, cfg)
	f.configs[cfg.TypeName] = cfg
	if !existed {
		f.creates++
	}
	return !existed, nil
}

func (f *fakeAdminWorkflows) ListConfigs(context.Context) ([]domain.WorkflowConfig, error) {
	if f.err != nil {
		return nil, f.err
	}
	configs := make([]domain.WorkflowConfig, 0, len(f.configs))
	for _, config := range f.configs {
		configs = append(configs, config)
	}
	sort.Slice(configs, func(i, j int) bool { return configs[i].TypeName < configs[j].TypeName })
	return configs, nil
}

// fakeOccupancy is the domain.StateOccupancyReader double: the ticket count per
// state of one type.
type fakeOccupancy struct {
	counts map[string]map[string]int
	err    error
}

func newFakeOccupancy(counts map[string]map[string]int) *fakeOccupancy {
	return &fakeOccupancy{counts: counts}
}

func (f *fakeOccupancy) TicketCountsByState(_ context.Context, typeName string) (map[string]int, error) {
	if f.err != nil {
		return nil, f.err
	}
	counts := make(map[string]int, 4)
	for state, count := range f.counts[typeName] {
		counts[state] = count
	}
	return counts, nil
}

// fakeAreas is the domain.AreaStore double: the areas, their membership, the usage
// the delete gate reports and the operations it recorded.
type fakeAreas struct {
	areas      map[string]domain.Area
	members    map[string][]domain.AreaMember
	usage      map[string]domain.AreaUsage
	creates    int
	deletes    int
	renames    int
	assigns    []string
	unassigns  []string
	ambiguous  bool
	err        error
	deletedIDs []string
}

func newFakeAreas(areas ...domain.Area) *fakeAreas {
	store := &fakeAreas{
		areas:   map[string]domain.Area{},
		members: map[string][]domain.AreaMember{},
		usage:   map[string]domain.AreaUsage{},
	}
	for _, area := range areas {
		store.areas[area.ID] = area
	}
	return store
}

func (f *fakeAreas) CreateArea(_ context.Context, area domain.Area) error {
	if f.err != nil {
		return f.err
	}
	f.creates++
	f.areas[area.ID] = area
	return nil
}

func (f *fakeAreas) RenameArea(_ context.Context, id, name string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	area, found := f.areas[id]
	if !found {
		return false, nil
	}
	area.Name = name
	f.areas[id] = area
	f.renames++
	return true, nil
}

func (f *fakeAreas) DeleteArea(_ context.Context, id string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	if _, found := f.areas[id]; !found {
		return false, nil
	}
	delete(f.areas, id)
	f.deletes++
	f.deletedIDs = append(f.deletedIDs, id)
	return true, nil
}

func (f *fakeAreas) ListAreas(context.Context) ([]domain.Area, error) {
	if f.err != nil {
		return nil, f.err
	}
	areas := make([]domain.Area, 0, len(f.areas))
	for _, area := range f.areas {
		areas = append(areas, area)
	}
	sort.Slice(areas, func(i, j int) bool {
		return strings.ToLower(areas[i].Name) < strings.ToLower(areas[j].Name)
	})
	return areas, nil
}

func (f *fakeAreas) AreaByName(_ context.Context, name string) (domain.Area, bool, error) {
	if f.err != nil {
		return domain.Area{}, false, f.err
	}
	if f.ambiguous {
		return domain.Area{}, false, domain.ErrAreaNameAmbiguous
	}
	// The adapter tries the exact match first and the folded one second; the double
	// answers the same way so the use case's two branches are both reachable.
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

func (f *fakeAreas) AreaUsage(_ context.Context, id string) (domain.AreaUsage, error) {
	if f.err != nil {
		return domain.AreaUsage{}, f.err
	}
	return f.usage[id], nil
}

func (f *fakeAreas) AssignStaff(_ context.Context, areaID, accountID string) error {
	if f.err != nil {
		return f.err
	}
	f.assigns = append(f.assigns, areaID+"/"+accountID)
	for _, member := range f.members[areaID] {
		if member.AccountID == accountID {
			// The pair is the primary key of areas_accounts: the double is a set
			// too.
			return nil
		}
	}
	f.members[areaID] = append(f.members[areaID], domain.AreaMember{AccountID: accountID})
	return nil
}

func (f *fakeAreas) UnassignStaff(_ context.Context, areaID, accountID string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	f.unassigns = append(f.unassigns, areaID+"/"+accountID)
	return true, nil
}

func (f *fakeAreas) ListAreaMembers(_ context.Context, areaID string) ([]domain.AreaMember, error) {
	if f.err != nil {
		return nil, f.err
	}
	return append([]domain.AreaMember(nil), f.members[areaID]...), nil
}

func (f *fakeAreas) ListAreasByAccount(_ context.Context, accountID string) ([]domain.Area, error) {
	if f.err != nil {
		return nil, f.err
	}
	areas := make([]domain.Area, 0, 1)
	for areaID, members := range f.members {
		for _, member := range members {
			if member.AccountID == accountID {
				areas = append(areas, f.areas[areaID])
			}
		}
	}
	return areas, nil
}

// fakeAccountDirectory is the domain.AccountDirectory double.
type fakeAccountDirectory struct{ known map[string]bool }

func newFakeAccountDirectory(ids ...string) *fakeAccountDirectory {
	accounts := &fakeAccountDirectory{known: map[string]bool{}}
	for _, id := range ids {
		accounts.known[id] = true
	}
	return accounts
}

func (f *fakeAccountDirectory) AccountExistsByID(_ context.Context, id string) (bool, error) {
	return f.known[id], nil
}

// adminFixture wires the three administration use cases over these doubles.
type adminFixture struct {
	workflows *fakeAdminWorkflows
	occupancy *fakeOccupancy
	areas     *fakeAreas
	accounts  *fakeAccountDirectory
	save      *usecase.SaveWorkflowConfig
	get       *usecase.GetWorkflowConfig
	types     *usecase.ListTicketTypes
	admin     *usecase.AreaAdmin
}

func newAdminFixture(t *testing.T) *adminFixture {
	t.Helper()

	workflows := newFakeAdminWorkflows(domain.ConsultaTemplate(), ventaWorkflow())
	occupancy := newFakeOccupancy(map[string]map[string]int{})
	areas := newFakeAreas(domain.Area{ID: ventasArea, Name: "Ventas"})
	accounts := newFakeAccountDirectory(staffAccount)

	save, err := usecase.NewSaveWorkflowConfig(workflows, occupancy, areas)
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
	return &adminFixture{
		workflows: workflows, occupancy: occupancy, areas: areas, accounts: accounts,
		save: save, get: get, types: types, admin: admin,
	}
}

// configInput is the carrier form of a domain config, which is what a tool sends.
func configInput(config domain.WorkflowConfig, areaName string) dto.WorkflowConfigInput {
	input := dto.WorkflowConfigInput{
		TypeName:        config.TypeName,
		DefaultAreaName: areaName,
		InitialState:    config.InitialState,
	}
	for _, state := range config.States {
		input.States = append(input.States, dto.WorkflowStateInput{
			Name:          state.Name,
			DeadlineHours: state.DeadlineHours,
			OnEnterAlert:  state.OnEnterAlert,
			OnExitAlert:   state.OnExitAlert,
		})
	}
	for _, transition := range config.Transitions {
		input.Transitions = append(input.Transitions, dto.WorkflowTransitionInput{
			From:       transition.From,
			To:         transition.To,
			MinRole:    string(transition.MinRole),
			RoundRobin: transition.RoundRobin,
		})
	}
	return input
}

// TestNewAdminUseCasesRequireTheirPorts pins the fail-closed construction rule: a
// nil port is a wiring error, never a degraded administration.
func TestNewAdminUseCasesRequireTheirPorts(t *testing.T) {
	workflows := newFakeAdminWorkflows()
	occupancy := newFakeOccupancy(nil)
	areas := newFakeAreas()

	if _, err := usecase.NewSaveWorkflowConfig(nil, occupancy, areas); err == nil {
		t.Fatal("NewSaveWorkflowConfig(sin store) debía fallar")
	}
	if _, err := usecase.NewSaveWorkflowConfig(workflows, nil, areas); err == nil {
		t.Fatal("NewSaveWorkflowConfig(sin ocupación) debía fallar")
	}
	if _, err := usecase.NewSaveWorkflowConfig(workflows, occupancy, nil); err == nil {
		t.Fatal("NewSaveWorkflowConfig(sin áreas) debía fallar")
	}
	if _, err := usecase.NewGetWorkflowConfig(nil, areas); err == nil {
		t.Fatal("NewGetWorkflowConfig(sin store) debía fallar")
	}
	if _, err := usecase.NewListTicketTypes(workflows, nil); err == nil {
		t.Fatal("NewListTicketTypes(sin áreas) debía fallar")
	}
	if _, err := usecase.NewAreaAdmin(nil, newFakeAccountDirectory()); err == nil {
		t.Fatal("NewAreaAdmin(sin store) debía fallar")
	}
	if _, err := usecase.NewAreaAdmin(areas, nil); err == nil {
		t.Fatal("NewAreaAdmin(sin cuentas) debía fallar")
	}
}

// TestSaveWorkflowConfigRejectsTheWholeInvalidConfig pins the RF6 criterion: "Dada
// una config con transición a un estado inexistente, cuando el Owner la guarda,
// entonces se rechaza la config completa y nada queda parcialmente escrito".
//
// The assertion has two halves: the domain's exact Spanish rejection, and the record
// of the store — a rejected config never reaches it, so the previous config is still
// the stored one.
func TestSaveWorkflowConfigRejectsTheWholeInvalidConfig(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*dto.WorkflowConfigInput)
		code    usecase.ErrorCode
		message string
	}{
		{
			name: "transición hacia un estado inexistente",
			mutate: func(input *dto.WorkflowConfigInput) {
				input.Transitions = append(input.Transitions, dto.WorkflowTransitionInput{
					From: "nuevo", To: "no-existe", MinRole: "staff",
				})
			},
			code:    usecase.CodeInvalidWorkflowTransition,
			message: "el estado de destino 'no-existe' no existe en el workflow.",
		},
		{
			name: "estado inicial no declarado",
			mutate: func(input *dto.WorkflowConfigInput) {
				input.InitialState = "perdido"
			},
			code:    usecase.CodeInvalidWorkflowInitial,
			message: "el estado inicial 'perdido' no existe en el workflow.",
		},
		{
			name: "rol de transición fuera del vocabulario",
			mutate: func(input *dto.WorkflowConfigInput) {
				input.Transitions[0].MinRole = "client"
			},
			code:    usecase.CodeInvalidWorkflowTransition,
			message: "la transición de 'nuevo' hacia 'atendido' declara un rol autorizado inválido.",
		},
		{
			name: "deadline fuera del máximo",
			mutate: func(input *dto.WorkflowConfigInput) {
				input.States[0].DeadlineHours = hours(domain.MaxDeadlineHours + 1)
			},
			code:    usecase.CodeInvalidWorkflowState,
			message: "el deadline del estado 'nuevo' supera el máximo de 8760 horas (un año).",
		},
		{
			name: "tipo sin estados",
			mutate: func(input *dto.WorkflowConfigInput) {
				input.States = nil
				input.Transitions = nil
			},
			code:    usecase.CodeInvalidWorkflowState,
			message: "el workflow necesita al menos un estado.",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newAdminFixture(t)
			before := fixture.workflows.configs[domain.ConsultaTemplate().TypeName]

			input := configInput(domain.ConsultaTemplate(), "")
			testCase.mutate(&input)

			_, err := fixture.save.Execute(context.Background(), adminOwner(), input)
			assertSemantic(t, err, testCase.code, testCase.message)

			if len(fixture.workflows.upserts) != 0 {
				t.Fatalf("escrituras = %d, una config inválida no debe escribir nada", len(fixture.workflows.upserts))
			}
			if got := fixture.workflows.configs[before.TypeName]; !equalConfig(got, before) {
				t.Fatalf("la config guardada cambió con un guardado rechazado: %+v", got)
			}
		})
	}
}

// TestSaveWorkflowConfigRejectsDroppingAStateInUse pins rider R4-001: a save that
// would leave tickets in a state the new config does not declare is refused WHOLE,
// with a message that names the states and how many tickets each holds, and with
// zero writes.
func TestSaveWorkflowConfigRejectsDroppingAStateInUse(t *testing.T) {
	fixture := newAdminFixture(t)
	fixture.occupancy.counts[domain.ConsultaTemplate().TypeName] = map[string]int{
		"nuevo":    3,
		"atendido": 0,
	}

	// The new pipeline of 'consulta' no longer declares 'nuevo'.
	config := domain.WorkflowConfig{
		TypeName:     domain.ConsultaTemplate().TypeName,
		InitialState: "atendido",
		States:       []domain.StateConfig{{Name: "atendido"}, {Name: "resuelto"}},
		Transitions: []domain.TransitionConfig{
			{From: "atendido", To: "resuelto", MinRole: domain.TransitionRoleStaff},
		},
	}
	if err := config.Validate(); err != nil {
		t.Fatalf("la config de prueba debe ser válida para llegar a la regla R4-001: %v", err)
	}

	_, err := fixture.save.Execute(context.Background(), adminOwner(), configInput(config, ""))
	assertSemantic(t, err, usecase.CodeInvalidWorkflowState,
		"no se puede guardar el workflow del tipo 'consulta': tiene tickets en estados que la nueva config no declara: 'nuevo' (3). "+
			"Movelos a un estado del nuevo workflow y volvé a guardarla.")

	if len(fixture.workflows.upserts) != 0 {
		t.Fatalf("escrituras = %d, el rechazo de R4-001 no debe escribir nada", len(fixture.workflows.upserts))
	}

	// The same save is accepted once the state it drops is empty: the rule is about
	// tickets, not about states.
	fixture.occupancy.counts[config.TypeName] = map[string]int{"atendido": 2}
	if _, err := fixture.save.Execute(context.Background(), adminOwner(), configInput(config, "")); err != nil {
		t.Fatalf("guardar una config que descarta un estado vacío = %v, se esperaba aceptarla", err)
	}
}

// TestSaveWorkflowConfigResolvesTheDefaultArea pins the save-time invariant of the
// application layer: the config declares the area by NAME, the stored config carries
// its row id, and the answer echoes the canonical name.
func TestSaveWorkflowConfigResolvesTheDefaultArea(t *testing.T) {
	fixture := newAdminFixture(t)

	result, err := fixture.save.Execute(context.Background(), adminOwner(),
		configInput(domain.ConsultaTemplate(), "ventas"))
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if result.Config.DefaultAreaID != ventasArea {
		t.Fatalf("default_area_id = %q, se esperaba el id del área 'Ventas'", result.Config.DefaultAreaID)
	}
	if result.DefaultAreaName != "Ventas" {
		t.Fatalf("default_area = %q, se esperaba el nombre canónico del área", result.DefaultAreaName)
	}
	if result.Created {
		t.Fatal("Created = true al reemplazar un tipo existente")
	}
	if got := fixture.workflows.configs[domain.ConsultaTemplate().TypeName]; got.DefaultAreaID != ventasArea {
		t.Fatalf("lo guardado = %+v, se esperaba el área resuelta", got)
	}
}

// TestSaveWorkflowConfigCreatesANewType pins the create-or-replace semantics: a save
// of a type nobody configured creates it (RF6's Owner defines the types themselves).
func TestSaveWorkflowConfigCreatesANewType(t *testing.T) {
	fixture := newAdminFixture(t)

	config := domain.WorkflowConfig{
		TypeName:     "postventa",
		InitialState: "abierto",
		States:       []domain.StateConfig{{Name: "abierto"}, {Name: "cerrado"}},
		Transitions: []domain.TransitionConfig{
			{From: "abierto", To: "cerrado", MinRole: domain.TransitionRoleStaff},
		},
	}

	result, err := fixture.save.Execute(context.Background(), adminOwner(), configInput(config, ""))
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if !result.Created {
		t.Fatal("Created = false al crear un tipo nuevo")
	}
	if got := fixture.workflows.configs["postventa"]; !equalConfig(got, config) {
		t.Fatalf("config guardada = %+v\nse esperaba %+v", got, config)
	}
}

// TestSaveWorkflowConfigRejectsAnUnknownArea pins the second save-time invariant: an
// area name no row carries is a Spanish rejection that tells the Owner how to create
// it, and nothing is written.
func TestSaveWorkflowConfigRejectsAnUnknownArea(t *testing.T) {
	fixture := newAdminFixture(t)

	_, err := fixture.save.Execute(context.Background(), adminOwner(),
		configInput(domain.ConsultaTemplate(), "Soporte"))
	assertSemantic(t, err, usecase.CodeWorkflowAreaNotFound,
		"no existe un área llamada 'Soporte': creala con create_area antes de usarla como área por defecto.")
	if len(fixture.workflows.upserts) != 0 {
		t.Fatalf("escrituras = %d, un área inexistente no debe guardar nada", len(fixture.workflows.upserts))
	}
}

// TestWorkflowAdministrationIsOwnerOnly pins the double RBAC of AGENTS.md boundary
// contract 1: the configuration is the Owner's (RF6), so admin, staff and client are
// refused by the use case even though the transport already hid the tool — and the
// refusal writes nothing.
func TestWorkflowAdministrationIsOwnerOnly(t *testing.T) {
	lower := []struct {
		name   string
		caller auth.Caller
	}{
		{name: "admin", caller: adminAdmin()},
		{name: "staff", caller: adminStaffCaller()},
		{name: "client", caller: ticketCaller(clientA, auth.RoleClient)},
		{name: "sin rol", caller: auth.Caller{}},
	}

	for _, role := range lower {
		t.Run(role.name, func(t *testing.T) {
			fixture := newAdminFixture(t)

			_, err := fixture.save.Execute(context.Background(), role.caller,
				configInput(domain.ConsultaTemplate(), ""))
			assertSemantic(t, err, usecase.CodeRoleNotAllowed,
				"solo el Owner puede configurar los workflows del negocio.")
			if len(fixture.workflows.upserts) != 0 {
				t.Fatalf("escrituras = %d, un rol sin permiso no debe escribir", len(fixture.workflows.upserts))
			}

			// The reads are internal-team reads: a client is refused, the team is not.
			if _, err := fixture.get.Execute(context.Background(), role.caller, "consulta"); err == nil && !role.caller.Role.IsInternal() {
				t.Fatal("un cliente no debe leer la configuración de workflows")
			}
			if _, err := fixture.types.Execute(context.Background(), role.caller); err == nil && !role.caller.Role.IsInternal() {
				t.Fatal("un cliente no debe listar los tipos de ticket")
			}
		})
	}

	// The internal team reads what it operates.
	fixture := newAdminFixture(t)
	for _, caller := range []auth.Caller{adminOwner(), adminAdmin(), adminStaffCaller()} {
		if _, err := fixture.get.Execute(context.Background(), caller, "consulta"); err != nil {
			t.Fatalf("get_workflow_config para %q = %v, se esperaba permitido", caller.Role, err)
		}
		if _, err := fixture.types.Execute(context.Background(), caller); err != nil {
			t.Fatalf("list_ticket_types para %q = %v, se esperaba permitido", caller.Role, err)
		}
	}
}

// TestGetWorkflowConfig pins the read: the stored config comes back with its states,
// transitions and the name of its default area, and an unknown type is the semantic
// "no existe el tipo de ticket" rejection.
func TestGetWorkflowConfig(t *testing.T) {
	fixture := newAdminFixture(t)

	result, err := fixture.get.Execute(context.Background(), adminStaffCaller(), "venta")
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if !equalConfig(result.Config, ventaWorkflow()) {
		t.Fatalf("config = %+v\nse esperaba %+v", result.Config, ventaWorkflow())
	}
	if result.DefaultAreaName != "Ventas" {
		t.Fatalf("default_area = %q, se esperaba 'Ventas'", result.DefaultAreaName)
	}

	_, err = fixture.get.Execute(context.Background(), adminStaffCaller(), "inventado")
	assertSemantic(t, err, usecase.CodeUnknownTicketType, "no existe el tipo de ticket 'inventado'.")
}

// TestListTicketTypesReportsTheConfiguredPipelines pins the discovery read that lets
// the agent address create_ticket's ticket_type: the seeded types with their area,
// their initial state and how many states each declares.
func TestListTicketTypesReportsTheConfiguredPipelines(t *testing.T) {
	fixture := newAdminFixture(t)

	result, err := fixture.types.Execute(context.Background(), adminStaffCaller())
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if len(result.Types) != 2 {
		t.Fatalf("tipos = %+v, se esperaban los dos sembrados", result.Types)
	}
	if result.Types[0].Name != "consulta" || result.Types[1].Name != "venta" {
		t.Fatalf("tipos = %+v, se esperaban 'consulta' y 'venta' en orden", result.Types)
	}

	venta := result.Types[1]
	if venta.DefaultAreaName != "Ventas" {
		t.Fatalf("área por defecto de 'venta' = %q, se esperaba 'Ventas'", venta.DefaultAreaName)
	}
	if venta.InitialState != "nuevo" {
		t.Fatalf("estado inicial de 'venta' = %q, se esperaba 'nuevo'", venta.InitialState)
	}
	if venta.StateCount != len(domain.VentaTemplate().States) {
		t.Fatalf("state_count = %d, se esperaba %d", venta.StateCount, len(domain.VentaTemplate().States))
	}
	if consulta := result.Types[0]; consulta.DefaultAreaName != "" {
		t.Fatalf("área por defecto de 'consulta' = %q, se esperaba sin área fija", consulta.DefaultAreaName)
	}
}

// TestAreaAdminIsOwnerOnly pins the RF7 authority: the areas are the Owner's, the
// reads are the team's, and a client reaches neither.
func TestAreaAdminIsOwnerOnly(t *testing.T) {
	mutations := map[string]func(uc *usecase.AreaAdmin, caller auth.Caller) error{
		"create": func(uc *usecase.AreaAdmin, caller auth.Caller) error {
			_, err := uc.Create(context.Background(), caller, "Soporte")
			return err
		},
		"rename": func(uc *usecase.AreaAdmin, caller auth.Caller) error {
			_, err := uc.Rename(context.Background(), caller, "Ventas", "Comercial")
			return err
		},
		"delete": func(uc *usecase.AreaAdmin, caller auth.Caller) error {
			_, err := uc.Delete(context.Background(), caller, "Ventas", true)
			return err
		},
		"assign": func(uc *usecase.AreaAdmin, caller auth.Caller) error {
			_, err := uc.AssignStaff(context.Background(), caller, dto.AreaStaffInput{AreaName: "Ventas", AccountID: staffAccount})
			return err
		},
		"unassign": func(uc *usecase.AreaAdmin, caller auth.Caller) error {
			_, err := uc.UnassignStaff(context.Background(), caller, dto.AreaStaffInput{AreaName: "Ventas", AccountID: staffAccount})
			return err
		},
	}

	for name, mutation := range mutations {
		t.Run(name, func(t *testing.T) {
			for _, caller := range []auth.Caller{adminAdmin(), adminStaffCaller(), ticketCaller(clientA, auth.RoleClient)} {
				fixture := newAdminFixture(t)
				err := mutation(fixture.admin, caller)
				assertSemantic(t, err, usecase.CodeRoleNotAllowed,
					"solo el Owner puede administrar las áreas del negocio.")
				if fixture.areas.creates+fixture.areas.deletes+fixture.areas.renames != 0 ||
					len(fixture.areas.assigns)+len(fixture.areas.unassigns) != 0 {
					t.Fatalf("un rol sin permiso escribió en las áreas: %+v", fixture.areas)
				}
			}
		})
	}

	// The team reads the areas; a client does not.
	fixture := newAdminFixture(t)
	if _, err := fixture.admin.List(context.Background(), adminStaffCaller()); err != nil {
		t.Fatalf("list_areas para staff = %v, se esperaba permitido", err)
	}
	_, err := fixture.admin.List(context.Background(), ticketCaller(clientA, auth.RoleClient))
	assertSemantic(t, err, usecase.CodeRoleNotAllowed, "tu rol no permite consultar las áreas del negocio.")
}

// TestDeleteAreaDoubleGate pins the RF6 double gate on the destructive operation:
// the first call writes nothing and answers `confirmation_required` with a message
// that states exactly what the delete would affect; the second, confirmed call
// executes and reports the same facts.
func TestDeleteAreaDoubleGate(t *testing.T) {
	fixture := newAdminFixture(t)
	fixture.areas.usage[ventasArea] = domain.AreaUsage{
		TicketCount:     4,
		MemberCount:     2,
		DefaultForTypes: []string{"venta"},
	}

	_, err := fixture.admin.Delete(context.Background(), adminOwner(), "Ventas", false)
	assertSemantic(t, err, usecase.CodeConfirmationRequired,
		"eliminar el área 'Ventas' afecta lo siguiente: 4 ticket(s) quedarán sin área (los tickets no se eliminan); "+
			"el tipo de ticket 'venta' se quedará sin área por defecto; 2 miembro(s) del equipo perderán la membresía. "+
			"Si querés seguir adelante, confirmá la eliminación: no se borra nada hasta que la confirmes.")

	if fixture.areas.deletes != 0 {
		t.Fatalf("borrados = %d, el primer gate no debe borrar nada", fixture.areas.deletes)
	}
	if _, found := fixture.areas.areas[ventasArea]; !found {
		t.Fatal("el área desapareció con el primer gate")
	}

	deletion, err := fixture.admin.Delete(context.Background(), adminOwner(), "Ventas", true)
	if err != nil {
		t.Fatalf("el borrado confirmado = %v, se esperaba que ejecute", err)
	}
	if deletion.Name != "Ventas" || deletion.DetachedTickets != 4 {
		t.Fatalf("resultado = %+v, se esperaba el área y sus 4 tickets desvinculados", deletion)
	}
	if len(deletion.UnlinkedTypes) != 1 || deletion.UnlinkedTypes[0] != "venta" {
		t.Fatalf("tipos desvinculados = %v, se esperaba 'venta'", deletion.UnlinkedTypes)
	}
	if fixture.areas.deletes != 1 {
		t.Fatalf("borrados = %d, se esperaba exactamente uno", fixture.areas.deletes)
	}
}

// TestDeleteAreaFirstGateWithoutEffects pins the other half of the message: an area
// nothing references still says so instead of inventing consequences.
func TestDeleteAreaFirstGateWithoutEffects(t *testing.T) {
	fixture := newAdminFixture(t)

	_, err := fixture.admin.Delete(context.Background(), adminOwner(), "Ventas", false)
	assertSemantic(t, err, usecase.CodeConfirmationRequired,
		"eliminar el área 'Ventas' afecta lo siguiente: no hay tickets, tipos de ticket ni miembros asociados. "+
			"Si querés seguir adelante, confirmá la eliminación: no se borra nada hasta que la confirmes.")
}

// TestCreateAreaIsRetrySafe pins rider R4-002 without the workaround: the same call
// twice answers the same row and creates one area, because the name is the identity
// the Owner means ("exist an area called Soporte" is a state, not an event).
func TestCreateAreaIsRetrySafe(t *testing.T) {
	fixture := newAdminFixture(t)

	first, err := fixture.admin.Create(context.Background(), adminOwner(), "Soporte")
	if err != nil {
		t.Fatalf("primer Create() error inesperado: %v", err)
	}
	second, err := fixture.admin.Create(context.Background(), adminOwner(), "  soporte  ")
	if err != nil {
		t.Fatalf("Create() repetido error inesperado: %v", err)
	}

	if first.Area.ID != second.Area.ID {
		t.Fatalf("ids = %q / %q, la repetición debe devolver la misma área", first.Area.ID, second.Area.ID)
	}
	if fixture.areas.creates != 1 {
		t.Fatalf("altas = %d, se esperaba una sola área", fixture.areas.creates)
	}

	// A created area is addressed by name from then on.
	if _, err := fixture.admin.Create(context.Background(), adminOwner(), "SOPORTE"); err != nil {
		t.Fatalf("Create() con otra capitalización = %v, se esperaba la misma área", err)
	}
	if fixture.areas.creates != 1 {
		t.Fatalf("altas = %d, la capitalización no debe crear una segunda área", fixture.areas.creates)
	}
}

// TestAreaAdminValidatesItsInputs pins the semantic rules of the area inputs: an
// empty name, an oversized name, an unknown area and an unknown account are Spanish
// rejections with their own classes, never internal failures.
func TestAreaAdminValidatesItsInputs(t *testing.T) {
	fixture := newAdminFixture(t)

	_, err := fixture.admin.Create(context.Background(), adminOwner(), "   ")
	assertSemantic(t, err, usecase.CodeInvalidArea, "el nombre del área es obligatorio.")

	_, err = fixture.admin.Create(context.Background(), adminOwner(), strings.Repeat("a", 51))
	assertSemantic(t, err, usecase.CodeInvalidArea, "el nombre del área no puede superar los 50 caracteres.")

	_, err = fixture.admin.Rename(context.Background(), adminOwner(), "Fantasma", "Otro")
	assertSemantic(t, err, usecase.CodeAreaNotFound, "no existe un área llamada 'Fantasma'.")

	_, err = fixture.admin.AssignStaff(context.Background(), adminOwner(),
		dto.AreaStaffInput{AreaName: "Ventas", AccountID: "00000000-0000-4000-8000-00000000a9ff"})
	assertSemantic(t, err, usecase.CodeAccountNotFound, "no existe una cuenta interna con ese identificador.")

	fixture.areas.ambiguous = true
	_, err = fixture.admin.Rename(context.Background(), adminOwner(), "soporte", "Otro")
	assertSemantic(t, err, usecase.CodeInvalidArea,
		"hay más de un área que coincide con 'soporte': usá el nombre exacto del área.")
}

// TestAreaMembershipThroughTheUseCase pins the assignment round trip: assigning
// staff returns the area with the new membership, and unassigning an account that was
// not a member leaves the area as it is instead of failing.
func TestAreaMembershipThroughTheUseCase(t *testing.T) {
	fixture := newAdminFixture(t)
	fixture.areas.members[ventasArea] = []domain.AreaMember{{AccountID: staffAccount, DisplayName: "Prueba"}}

	record, err := fixture.admin.AssignStaff(context.Background(), adminOwner(),
		dto.AreaStaffInput{AreaName: "Ventas", AccountID: staffAccount})
	if err != nil {
		t.Fatalf("AssignStaff() error inesperado: %v", err)
	}
	if record.Area.Name != "Ventas" || len(record.Members) != 1 {
		t.Fatalf("registro = %+v, se esperaba el área con su membresía", record)
	}
	if len(fixture.areas.assigns) != 1 {
		t.Fatalf("asignaciones = %v, se esperaba una", fixture.areas.assigns)
	}

	if _, err := fixture.admin.UnassignStaff(context.Background(), adminOwner(),
		dto.AreaStaffInput{AreaName: "Ventas", AccountID: "00000000-0000-4000-8000-00000000a9ff"}); err != nil {
		t.Fatalf("UnassignStaff() de una cuenta que no era miembro = %v, se esperaba un no-op", err)
	}
}

// TestAreaAdminWrapsInternalFailures pins the fail-closed default of the layer: a
// driver-level failure is wrapped (and therefore collapses to the generic internal
// error at the transport), never phrased as a business rejection.
func TestAreaAdminWrapsInternalFailures(t *testing.T) {
	fixture := newAdminFixture(t)
	fixture.areas.err = errors.New("database is locked")

	_, err := fixture.admin.List(context.Background(), adminOwner())
	if err == nil {
		t.Fatal("List() con un fallo del repositorio debía fallar")
	}
	var semantic *usecase.SemanticError
	if errors.As(err, &semantic) {
		t.Fatalf("err = %v, un fallo interno no debe ser semántico", err)
	}
}

// equalConfig compares two configs field by field (the deadline pointers included).
func equalConfig(a, b domain.WorkflowConfig) bool {
	if a.TypeName != b.TypeName || a.DefaultAreaID != b.DefaultAreaID || a.InitialState != b.InitialState {
		return false
	}
	if len(a.States) != len(b.States) || len(a.Transitions) != len(b.Transitions) {
		return false
	}
	for index, state := range a.States {
		other := b.States[index]
		if state.Name != other.Name || state.OnEnterAlert != other.OnEnterAlert || state.OnExitAlert != other.OnExitAlert {
			return false
		}
		switch {
		case state.DeadlineHours == nil && other.DeadlineHours == nil:
		case state.DeadlineHours == nil || other.DeadlineHours == nil:
			return false
		case *state.DeadlineHours != *other.DeadlineHours:
			return false
		}
	}
	for index, transition := range a.Transitions {
		if transition != b.Transitions[index] {
			return false
		}
	}
	return true
}
