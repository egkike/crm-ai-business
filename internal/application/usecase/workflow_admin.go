package usecase

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of RF6's administration surface: the Owner
// defines the ticket types, their states, transitions and declarative rules by
// conversation ("el Owner define por UI (panel) o conversacionalmente (Hermes, con
// confirmaciones de doble gate para operaciones destructivas)"), and the reads the
// team needs to operate the configured pipeline.
//
// The save is the fail-closed gate the domain's Validate documents, in the order
// the criteria demand:
//
//  1. RBAC: Owner only (AGENTS.md boundary contract 1, double RBAC — the transport
//     already hid the tool and this is the independent barrier).
//  2. The whole config crosses domain.WorkflowConfig.Validate BEFORE anything is
//     read or written. "Dada una config con transición a un estado inexistente,
//     cuando el Owner la guarda, entonces se rechaza la config completa y nada
//     queda parcialmente escrito" is executed here: a rejection on the shape leaves
//     the database untouched because nothing has been asked of it yet.
//  3. The default area NAME resolves to a row (the domain validates the shape of
//     the declaration; resolving it is the application's save-time invariant).
//  4. Rider R4-001 of review facf75c0a9cacc06: a config that would DROP a state
//     with tickets in it is rejected whole. Those tickets would otherwise sit in a
//     state their type no longer declares, which the engine reads as terminal
//     (domain.WorkflowConfig.IsTerminal) — a conversation closed by a
//     configuration edit, with no configured way back.
//  5. Only then the store writes: one transaction (WorkflowConfigStore.UpsertConfig),
//     so the config is replaced as a whole or not at all.
//
// Every mutating use case re-asserts its own authorization; the reads re-assert the
// internal-team rule (the pipeline is what staff and admins operate).

// requireWorkflowOwner re-asserts RF6's configuration authority: the workflow is
// the business's shape, and the Owner is the only role that defines it. An admin
// runs the pipeline; it does not redesign it.
func requireWorkflowOwner(caller auth.Caller) error {
	if caller.Role == auth.RoleOwner {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed,
		"solo el Owner puede configurar los workflows del negocio.")
}

// requireWorkflowReader re-asserts the read permission of the configured pipeline:
// every internal role operates it (RF9, RF8), so every internal role may see what
// it operates. A client never does: the pipeline is not the client's business.
func requireWorkflowReader(caller auth.Caller) error {
	if caller.Role.IsInternal() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed,
		"tu rol no permite consultar la configuración de workflows del negocio.")
}

// CodeWorkflowTypeExists rejects a create whose name a ticket type already carries. It is born here,
// beside the write that raises it, for the same reason the alert classes are: it is not a rejected
// DOMAIN invariant of a configuration (the config itself is valid) but the collision of a CREATE —
// the question of whether this name is free belongs to the store that owns the UNIQUE constraint.
const CodeWorkflowTypeExists ErrorCode = "workflow_type_exists"

// WorkflowTypeExistsSentenceFormat is the collision rejection of the NEW type form, as a format over
// the type name. The panel formats this same text for the read it takes BEFORE the form opens, so a
// person reads one sentence for one condition: this is the owner of the wording, and the panel's own
// constant is the same text named once.
const WorkflowTypeExistsSentenceFormat = "el tipo de ticket '%s' ya existe: abrilo desde el selector para editarlo, o elegí otro nombre para el tipo nuevo."

// SaveWorkflowConfig is the RF6 configuration use case behind save_workflow_config.
type SaveWorkflowConfig struct {
	workflows domain.WorkflowConfigAdminStore
	occupancy domain.StateOccupancyReader
	areas     domain.AreaStore
}

// NewSaveWorkflowConfig wires the use case. Every port is fail-closed: without the
// store there is nothing to save, without the occupancy reader the save-time rule
// of R4-001 could not be enforced, and without the areas a default area name could
// never be resolved to its row.
func NewSaveWorkflowConfig(
	workflows domain.WorkflowConfigAdminStore,
	occupancy domain.StateOccupancyReader,
	areas domain.AreaStore,
) (*SaveWorkflowConfig, error) {
	if workflows == nil {
		return nil, errors.New("workflows: se requiere un WorkflowConfigStore para guardar la configuración")
	}
	if occupancy == nil {
		return nil, errors.New("workflows: se requiere un StateOccupancyReader para guardar la configuración")
	}
	if areas == nil {
		return nil, errors.New("workflows: se requiere un AreaStore para guardar la configuración")
	}
	return &SaveWorkflowConfig{workflows: workflows, occupancy: occupancy, areas: areas}, nil
}

// Execute validates the whole config, resolves its default area and stores it — the
// create-or-replace save of the MCP tools and of the panel's EDIT mode.
//
// The answer is the config the database holds (read back after the write), never an
// echo of the input: what the Owner sees is what the engine will execute.
func (uc *SaveWorkflowConfig) Execute(ctx context.Context, caller auth.Caller, input dto.WorkflowConfigInput) (dto.WorkflowConfigResult, error) {
	config, areaName, err := uc.prepare(ctx, caller, input)
	if err != nil {
		return dto.WorkflowConfigResult{}, err
	}

	created, err := uc.workflows.UpsertConfig(ctx, config)
	if err != nil {
		return dto.WorkflowConfigResult{}, fmt.Errorf("workflows: guardar la configuración del tipo %q: %w", config.TypeName, err)
	}
	return uc.stored(ctx, config, areaName, created)
}

// Create is the panel's NEW type save (S6): the same configuration, validated and resolved exactly
// like an edit, written by the create-ONLY write instead of the create-or-replace one.
//
// This is where the collision barrier lives now (backlog row R1-create-collision-toctou). The panel
// still refuses a name it can SEE already configured, because that answer belongs at the step where
// the person typed the name; but a read the caller takes before saving cannot be the barrier, since a
// type created between that read and the write would arrive here and be silently REPLACED — a whole
// pipeline gone, by somebody who only meant to define a new type. The definitive barrier is the
// UNIQUE name the store's INSERT hits, and its answer is the refusal below.
//
// Nothing is written when it refuses: the store's transaction rolls back, so the type, its states and
// its transitions that somebody else defined are intact.
//
// The write is part of the administration PORT (domain.WorkflowConfigAdminStore.CreateConfig), not a
// capability this use case asserts: a store that does not answer it does not compile where it is
// wired, which is what turns "the adapter lost the create-only write" into a build failure instead of
// a 500 on the first create.
func (uc *SaveWorkflowConfig) Create(ctx context.Context, caller auth.Caller, input dto.WorkflowConfigInput) (dto.WorkflowConfigResult, error) {
	config, areaName, err := uc.prepare(ctx, caller, input)
	if err != nil {
		return dto.WorkflowConfigResult{}, err
	}

	created, err := uc.workflows.CreateConfig(ctx, config)
	if err != nil {
		return dto.WorkflowConfigResult{}, fmt.Errorf("workflows: crear el tipo %q: %w", config.TypeName, err)
	}
	if !created {
		return dto.WorkflowConfigResult{}, newSemanticError(CodeWorkflowTypeExists,
			fmt.Sprintf(WorkflowTypeExistsSentenceFormat, config.TypeName))
	}
	return uc.stored(ctx, config, areaName, created)
}

// prepare is the part both writes share, in the order the criteria demand: the Owner
// gate, the whole-config validation, the area resolution and the in-use-state rule.
// It reads and writes nothing.
func (uc *SaveWorkflowConfig) prepare(ctx context.Context, caller auth.Caller, input dto.WorkflowConfigInput) (domain.WorkflowConfig, string, error) {
	if err := requireWorkflowOwner(caller); err != nil {
		return domain.WorkflowConfig{}, "", err
	}

	config := workflowConfigFromInput(input)

	// Step 2: the whole config crosses the domain's fail-closed gate BEFORE any
	// read or write. The domain phrased the rejection in Spanish and named the
	// offending part; nothing has been written, so "nada queda parcialmente
	// escrito" holds by construction.
	if err := config.Validate(); err != nil {
		return domain.WorkflowConfig{}, "", err
	}

	// Step 3: the declaration names an area; the row is the application's problem.
	areaID, areaName, err := resolveDefaultArea(ctx, uc.areas, strings.TrimSpace(input.DefaultAreaName))
	if err != nil {
		return domain.WorkflowConfig{}, "", err
	}
	config.DefaultAreaID = areaID

	// Step 4: rider R4-001.
	if err := rejectStatesInUseDropped(ctx, uc.occupancy, config); err != nil {
		return domain.WorkflowConfig{}, "", err
	}
	return config, areaName, nil
}

// stored reads the configuration back and builds the answer. The result is what the database holds,
// never an echo of the input: what the Owner sees is what the engine will execute.
//
// The read-back can miss the type it just wrote when another actor deleted or renamed it between the
// write and this read (backlog row R3-create-readback-unverified). The durable effect is the WRITE
// and it landed: the loss is the reading, never a write failure, so the answer is the honest
// business rejection of that state — a *domain.SemanticError with the code the panel already maps
// to a redacted refusal — instead of a plain internal error that would collapse into a generic 500
// and leave the Owner without the reason. The log line is the diagnosis for the operator.
func (uc *SaveWorkflowConfig) stored(ctx context.Context, config domain.WorkflowConfig, areaName string, created bool) (dto.WorkflowConfigResult, error) {
	stored, found, err := uc.workflows.LoadConfig(ctx, config.TypeName)
	if err != nil {
		return dto.WorkflowConfigResult{}, fmt.Errorf("workflows: leer la configuración guardada: %w", err)
	}
	if !found {
		log.Printf("workflows: la configuración del tipo %q no se encontró al releerla después de guardarla", config.TypeName)
		return dto.WorkflowConfigResult{}, newSemanticError(CodeUnknownTicketType, fmt.Sprintf(
			"el tipo de ticket '%s' se guardó pero ya no se encontró al releerlo: alguien lo eliminó o lo renombró mientras se guardaba la configuración. Revisá los tipos configurados y volvé a intentarlo.",
			config.TypeName))
	}
	return dto.WorkflowConfigResult{Config: stored, DefaultAreaName: areaName, Created: created}, nil
}

// workflowConfigFromInput maps the carrier onto the domain aggregate. It decides
// nothing: every rule is the domain's, applied by Validate on the result.
func workflowConfigFromInput(input dto.WorkflowConfigInput) domain.WorkflowConfig {
	config := domain.WorkflowConfig{
		TypeName:      strings.TrimSpace(input.TypeName),
		InitialState:  strings.TrimSpace(input.InitialState),
		States:        make([]domain.StateConfig, 0, len(input.States)),
		Transitions:   make([]domain.TransitionConfig, 0, len(input.Transitions)),
		DefaultAreaID: strings.TrimSpace(input.DefaultAreaName),
	}
	for _, state := range input.States {
		config.States = append(config.States, domain.StateConfig{
			Name:          strings.TrimSpace(state.Name),
			DeadlineHours: state.DeadlineHours,
			OnEnterAlert:  state.OnEnterAlert,
			OnExitAlert:   state.OnExitAlert,
		})
	}
	for _, transition := range input.Transitions {
		config.Transitions = append(config.Transitions, domain.TransitionConfig{
			From:       strings.TrimSpace(transition.From),
			To:         strings.TrimSpace(transition.To),
			MinRole:    domain.TransitionRole(strings.TrimSpace(transition.MinRole)),
			RoundRobin: transition.RoundRobin,
		})
	}
	return config
}

// resolveDefaultArea turns the area NAME the Owner said into the row id the config
// stores, and answers the stored name so the caller echoes the canonical spelling.
//
// An empty name is the documented "no fixed area" ('consulta' ships without one).
// A name no area carries is a semantic rejection that tells the Owner how to create
// it — the workflow is never saved pointing at an area that does not exist, and the
// schema's foreign key is the last barrier instead of the first explanation.
func resolveDefaultArea(ctx context.Context, areas domain.AreaStore, name string) (string, string, error) {
	if name == "" {
		return "", "", nil
	}

	area, found, err := areas.AreaByName(ctx, name)
	if err != nil {
		if errors.Is(err, domain.ErrAreaNameAmbiguous) {
			return "", "", newSemanticError(CodeWorkflowAreaNotFound, fmt.Sprintf(
				"hay más de un área que coincide con '%s': usá el nombre exacto del área.", name))
		}
		return "", "", fmt.Errorf("workflows: resolver el área por defecto: %w", err)
	}
	if !found {
		return "", "", newSemanticError(CodeWorkflowAreaNotFound, fmt.Sprintf(
			"no existe un área llamada '%s': creala con create_area antes de usarla como área por defecto.", name))
	}
	return area.ID, area.Name, nil
}

// rejectStatesInUseDropped is rider R4-001: the save is refused whole when the new
// config does not declare a state that still holds tickets of the type.
//
// Dropping such a state is not a configuration edit, it is data loss by omission:
// the tickets stay in a state the type no longer declares, and since an undeclared
// state has no outgoing transition the engine reads it as terminal — the history
// keeps the conversation and the pipeline can never move it again. The Owner fixes
// it by moving those tickets first, which is why the rejection names the states and
// their ticket counts.
func rejectStatesInUseDropped(ctx context.Context, occupancy domain.StateOccupancyReader, config domain.WorkflowConfig) error {
	counts, err := occupancy.TicketCountsByState(ctx, config.TypeName)
	if err != nil {
		return fmt.Errorf("workflows: contar los tickets por estado: %w", err)
	}

	dropped := make([]string, 0, len(counts))
	for state, count := range counts {
		if count == 0 {
			continue
		}
		if _, declared := config.State(state); declared {
			continue
		}
		dropped = append(dropped, fmt.Sprintf("'%s' (%d)", state, count))
	}
	if len(dropped) == 0 {
		return nil
	}
	// Ordered so the same config always produces the same message: a map iteration
	// would shuffle the list and make the rejection untestable.
	sort.Strings(dropped)

	return newSemanticError(CodeInvalidWorkflowState, fmt.Sprintf(
		"no se puede guardar el workflow del tipo '%s': tiene tickets en estados que la nueva config no declara: %s. "+
			"Movelos a un estado del nuevo workflow y volvé a guardarla.",
		config.TypeName, strings.Join(dropped, ", ")))
}

// GetWorkflowConfig is the RF6 read behind get_workflow_config: the configured
// pipeline of one type, as the team that operates it needs to see it.
type GetWorkflowConfig struct {
	workflows domain.WorkflowConfigStore
	areas     domain.AreaStore
}

// NewGetWorkflowConfig wires the use case.
func NewGetWorkflowConfig(workflows domain.WorkflowConfigStore, areas domain.AreaStore) (*GetWorkflowConfig, error) {
	if workflows == nil {
		return nil, errors.New("workflows: se requiere un WorkflowConfigStore para leer la configuración")
	}
	if areas == nil {
		return nil, errors.New("workflows: se requiere un AreaStore para leer la configuración")
	}
	return &GetWorkflowConfig{workflows: workflows, areas: areas}, nil
}

// Execute returns the stored config of one type.
//
// It reads what the database holds instead of calling the engine's loadWorkflow:
// this is the read the Owner uses to SEE the configuration, and refusing to show a
// config the engine would refuse to execute would leave the broken config invisible
// to the only person who can repair it. The engine keeps its own fail-closed gate
// for the configurations it executes.
func (uc *GetWorkflowConfig) Execute(ctx context.Context, caller auth.Caller, typeName string) (dto.WorkflowConfigResult, error) {
	if err := requireWorkflowReader(caller); err != nil {
		return dto.WorkflowConfigResult{}, err
	}

	typeName = strings.TrimSpace(typeName)
	if typeName == "" {
		return dto.WorkflowConfigResult{}, newSemanticError(CodeInvalidWorkflowName,
			"indicá el tipo de ticket cuya configuración querés ver.")
	}

	config, found, err := uc.workflows.LoadConfig(ctx, typeName)
	if err != nil {
		return dto.WorkflowConfigResult{}, fmt.Errorf("workflows: leer la configuración del tipo %q: %w", typeName, err)
	}
	if !found {
		return dto.WorkflowConfigResult{}, newSemanticError(CodeUnknownTicketType, fmt.Sprintf(
			"no existe el tipo de ticket '%s'.", typeName))
	}

	areaName, err := areaNameOf(ctx, uc.areas, config.DefaultAreaID)
	if err != nil {
		return dto.WorkflowConfigResult{}, err
	}
	return dto.WorkflowConfigResult{Config: config, DefaultAreaName: areaName}, nil
}

// ListTicketTypes is the type-discovery read behind list_ticket_types: the
// configured types, so the agent can address create_ticket's optional ticket_type
// instead of guessing a name.
type ListTicketTypes struct {
	workflows domain.WorkflowConfigAdminStore
	areas     domain.AreaStore
}

// NewListTicketTypes wires the use case.
func NewListTicketTypes(workflows domain.WorkflowConfigAdminStore, areas domain.AreaStore) (*ListTicketTypes, error) {
	if workflows == nil {
		return nil, errors.New("workflows: se requiere un WorkflowConfigStore para listar los tipos")
	}
	if areas == nil {
		return nil, errors.New("workflows: se requiere un AreaStore para listar los tipos")
	}
	return &ListTicketTypes{workflows: workflows, areas: areas}, nil
}

// Execute returns one summary per configured type, ordered by name.
func (uc *ListTicketTypes) Execute(ctx context.Context, caller auth.Caller) (dto.TicketTypeListResult, error) {
	if err := requireWorkflowReader(caller); err != nil {
		return dto.TicketTypeListResult{}, err
	}

	configs, err := uc.workflows.ListConfigs(ctx)
	if err != nil {
		return dto.TicketTypeListResult{}, fmt.Errorf("workflows: listar los tipos: %w", err)
	}

	// One read of the areas instead of one per type: the areas are a bounded
	// catalogue, and the summaries are built from a map so the N types do not cost
	// N queries.
	names, err := areaNamesByID(ctx, uc.areas)
	if err != nil {
		return dto.TicketTypeListResult{}, err
	}

	summaries := make([]dto.TicketTypeSummary, 0, len(configs))
	for _, config := range configs {
		summaries = append(summaries, dto.TicketTypeSummary{
			Name:            config.TypeName,
			DefaultAreaName: names[config.DefaultAreaID],
			InitialState:    config.InitialState,
			StateCount:      len(config.States),
		})
	}
	return dto.TicketTypeListResult{Types: summaries}, nil
}

// areaNamesByID reads the areas once and indexes them by internal id.
func areaNamesByID(ctx context.Context, areas domain.AreaStore) (map[string]string, error) {
	listed, err := areas.ListAreas(ctx)
	if err != nil {
		return nil, fmt.Errorf("workflows: listar las áreas: %w", err)
	}
	names := make(map[string]string, len(listed))
	for _, area := range listed {
		names[area.ID] = area.Name
	}
	return names, nil
}

// areaNameOf resolves the name of one area id, or "" when the id is empty (no
// fixed area). An id that no area carries is an empty name: the pointer is cleared
// by the schema when an area is deleted, so a dangling id is a stale read and the
// answer is "sin área" instead of an internal failure.
func areaNameOf(ctx context.Context, areas domain.AreaStore, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	names, err := areaNamesByID(ctx, areas)
	if err != nil {
		return "", err
	}
	return names[id], nil
}
