package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file declares the RF6 administration tools: save_workflow_config and
// get_workflow_config (the pipeline of one ticket type) and list_ticket_types (the
// discovery read that lets the agent address create_ticket's optional ticket_type
// instead of guessing a type name).
//
// The registry is the single source of truth for both halves of RF2: what
// tools/list announces and what tools/call executes. Declaring Access here is
// therefore the whole authorization contract of the transport; the use cases
// re-assert it independently (AGENTS.md double RBAC), which is why the save is
// Owner-only in two places instead of one.
//
// The save is a WHOLE-config write on the wire too: the schema takes the type, its
// area, its initial state, every state and every transition, and the use case
// rejects the whole thing on the first violated rule (RF6: "La config inválida se
// rechaza con error semántico"). There is no "add a state" tool, because a partial
// config is exactly what the fail-closed rule refuses to store.
//
// Destructive operations of the configuration surface — today the area delete — are
// double-gated, and the gate lives in the use case. This file's sibling
// (admin_areas.go) carries that shape.

const (
	// saveWorkflowConfigToolName is the RF6 configuration write. Owner only.
	saveWorkflowConfigToolName = "save_workflow_config"

	// getWorkflowConfigToolName is the configuration read the operating team needs
	// (staff sees the pipeline it moves tickets through).
	getWorkflowConfigToolName = "get_workflow_config"

	// listTicketTypesToolName is the type-discovery read: the configured types and
	// their areas, so the agent knows what create_ticket's ticket_type may name.
	listTicketTypesToolName = "list_ticket_types"
)

// The argument names of the three tools, shared by the schemas and the decoders so
// a rename cannot desynchronize them. ticket_type is the same key create_ticket
// uses: the agent addresses a type the same way everywhere.
const (
	argDefaultArea   = "default_area"
	argInitialState  = "initial_state"
	argStates        = "states"
	argTransitions   = "transitions"
	argDeadlineHours = "deadline_hours"
	argOnEnterAlert  = "on_enter_alert"
	argOnExitAlert   = "on_exit_alert"
	argFrom          = "from"
	argTo            = "to"
	argMinRole       = "min_role"
	argRoundRobin    = "round_robin"
)

// The workflow administration schemas.
//
// additionalProperties is false everywhere, for the same reason as in the F1
// tools: an unknown key is a second contract smuggled into the request (an
// "is_active", a "created_by") and it is refused, never ignored.
//
// The bounds are declared twice on purpose and the decoders below re-enforce them
// (review R3-schema-decoder-bounds): maxLength 50 is domain.MaxWorkflowNameLen,
// maxItems 50/200 are domain.MaxWorkflowStates/MaxWorkflowTransitions, and
// 1..8760 are the deadline bounds of domain.Validate. The domain remains the
// authority — the transport refuses what the contract said it accepts, and the
// domain refuses what the business does not allow.
var (
	saveWorkflowConfigInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "ticket_type": {
      "type": "string",
      "maxLength": 50,
      "description": "Nombre del tipo de ticket a configurar (por ejemplo 'venta' o 'consulta'). Si no existe, se crea; si existe, su configuración se reemplaza por completo."
    },
    "default_area": {
      "type": "string",
      "maxLength": 50,
      "description": "Nombre del área por defecto de los tickets nuevos de este tipo (por ejemplo 'Ventas'). Omitilo si el tipo no tiene área fija."
    },
    "initial_state": {
      "type": "string",
      "maxLength": 50,
      "description": "Estado en el que nace un ticket nuevo de este tipo. Debe ser uno de los estados que declares."
    },
    "states": {
      "type": "array",
      "minItems": 1,
      "maxItems": 50,
      "description": "Los estados del pipeline, en el orden en que los querés ver.",
      "items": {
        "type": "object",
        "properties": {
          "name": {"type": "string", "maxLength": 50, "description": "Nombre del estado."},
          "deadline_hours": {
            "type": ["integer", "null"],
            "minimum": 1,
            "maximum": 8760,
            "description": "Horas que un ticket puede quedarse en este estado antes de que se genere una alerta de vencimiento. Omitilo si el estado no tiene deadline."
          },
          "on_enter_alert": {"type": "boolean", "description": "Generar una alerta cuando un ticket entra a este estado."},
          "on_exit_alert": {"type": "boolean", "description": "Generar una alerta cuando un ticket sale de este estado."}
        },
        "required": ["name"],
        "additionalProperties": false
      }
    },
    "transitions": {
      "type": "array",
      "maxItems": 200,
      "description": "Las transiciones válidas entre esos estados. Un par que no esté declarado no se puede ejecutar.",
      "items": {
        "type": "object",
        "properties": {
          "from": {"type": "string", "maxLength": 50, "description": "Estado de origen."},
          "to": {"type": "string", "maxLength": 50, "description": "Estado de destino."},
          "min_role": {
            "type": "string",
            "enum": ["staff", "admin", "owner"],
            "description": "Rol mínimo autorizado a ejecutar la transición."
          },
          "round_robin": {"type": "boolean", "description": "Asignar el ticket al siguiente miembro del área al ejecutarse."}
        },
        "required": ["from", "to", "min_role"],
        "additionalProperties": false
      }
    }
  },
  "required": ["ticket_type", "initial_state", "states"],
  "additionalProperties": false
}`)

	getWorkflowConfigInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "ticket_type": {
      "type": "string",
      "maxLength": 50,
      "description": "Nombre del tipo de ticket cuya configuración querés ver (por ejemplo 'venta')."
    }
  },
  "required": ["ticket_type"],
  "additionalProperties": false
}`)

	workflowStateOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string", "description": "Nombre del estado."},
    "deadline_hours": {"type": ["integer", "null"], "description": "Deadline del estado en horas, o null si no tiene."},
    "on_enter_alert": {"type": "boolean", "description": "Genera alerta al entrar."},
    "on_exit_alert": {"type": "boolean", "description": "Genera alerta al salir."}
  },
  "required": ["name", "deadline_hours", "on_enter_alert", "on_exit_alert"]
}`)

	workflowTransitionOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "from": {"type": "string", "description": "Estado de origen."},
    "to": {"type": "string", "description": "Estado de destino."},
    "min_role": {"type": "string", "enum": ["staff", "admin", "owner"], "description": "Rol mínimo autorizado a ejecutar la transición."},
    "round_robin": {"type": "boolean", "description": "Asigna el ticket al siguiente miembro del área."}
  },
  "required": ["from", "to", "min_role", "round_robin"]
}`)

	workflowConfigOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "ticket_type": {"type": "string", "description": "Nombre del tipo de ticket configurado."},
    "default_area": {"type": "string", "description": "Área por defecto de los tickets nuevos, o vacío si el tipo no tiene área fija."},
    "initial_state": {"type": "string", "description": "Estado en el que nacen los tickets nuevos."},
    "states": {
      "type": "array",
      "description": "Estados del pipeline, en el orden configurado.",
      "items": ` + string(workflowStateOutputSchema) + `
    },
    "transitions": {
      "type": "array",
      "description": "Transiciones válidas declaradas.",
      "items": ` + string(workflowTransitionOutputSchema) + `
    },
    "created": {"type": "boolean", "description": "true si la llamada creó el tipo de ticket; false si reemplazó una configuración existente."}
  },
  "required": ["ticket_type", "default_area", "initial_state", "states", "transitions", "created"]
}`)

	listTicketTypesOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "types": {
      "type": "array",
      "description": "Tipos de ticket configurados por el negocio, ordenados por nombre.",
      "items": {
        "type": "object",
        "properties": {
          "name": {"type": "string", "description": "Nombre del tipo, tal como lo espera create_ticket."},
          "default_area": {"type": "string", "description": "Área por defecto de los tickets nuevos, o vacío."},
          "initial_state": {"type": "string", "description": "Estado en el que nacen los tickets nuevos."},
          "state_count": {"type": "integer", "description": "Cantidad de estados del pipeline."}
        },
        "required": ["name", "default_area", "initial_state", "state_count"]
      }
    }
  },
  "required": ["types"]
}`)
)

// workflowStateOutput is the wire carrier of one state. It is a carrier: no
// behavior.
type workflowStateOutput struct {
	Name          string `json:"name"`
	DeadlineHours *int   `json:"deadline_hours"`
	OnEnterAlert  bool   `json:"on_enter_alert"`
	OnExitAlert   bool   `json:"on_exit_alert"`
}

// workflowTransitionOutput is the wire carrier of one transition.
type workflowTransitionOutput struct {
	From       string `json:"from"`
	To         string `json:"to"`
	MinRole    string `json:"min_role"`
	RoundRobin bool   `json:"round_robin"`
}

// workflowConfigOutput is the wire carrier of a whole workflow config.
//
// default_area is a NAME, not the internal UUID the domain entity stores: the
// Owner configured the area by name and reads it back by name, and the use case
// resolved the row for it.
type workflowConfigOutput struct {
	TicketType   string                     `json:"ticket_type"`
	DefaultArea  string                     `json:"default_area"`
	InitialState string                     `json:"initial_state"`
	States       []workflowStateOutput      `json:"states"`
	Transitions  []workflowTransitionOutput `json:"transitions"`
	Created      bool                       `json:"created"`
}

// newWorkflowConfigOutput carries a stored config to the wire.
func newWorkflowConfigOutput(result dto.WorkflowConfigResult) workflowConfigOutput {
	output := workflowConfigOutput{
		TicketType:   result.Config.TypeName,
		DefaultArea:  result.DefaultAreaName,
		InitialState: result.Config.InitialState,
		States:       make([]workflowStateOutput, 0, len(result.Config.States)),
		Transitions:  make([]workflowTransitionOutput, 0, len(result.Config.Transitions)),
		Created:      result.Created,
	}
	for _, state := range result.Config.States {
		output.States = append(output.States, workflowStateOutput{
			Name:          state.Name,
			DeadlineHours: state.DeadlineHours,
			OnEnterAlert:  state.OnEnterAlert,
			OnExitAlert:   state.OnExitAlert,
		})
	}
	for _, transition := range result.Config.Transitions {
		output.Transitions = append(output.Transitions, workflowTransitionOutput{
			From:       transition.From,
			To:         transition.To,
			MinRole:    string(transition.MinRole),
			RoundRobin: transition.RoundRobin,
		})
	}
	return output
}

// ticketTypeSummaryOutput is the wire carrier of one type summary.
type ticketTypeSummaryOutput struct {
	Name         string `json:"name"`
	DefaultArea  string `json:"default_area"`
	InitialState string `json:"initial_state"`
	StateCount   int    `json:"state_count"`
}

// ticketTypeListOutput is the wire carrier of the type-discovery read.
type ticketTypeListOutput struct {
	Types []ticketTypeSummaryOutput `json:"types"`
}

// newTicketTypeListOutput carries the summaries to the wire.
func newTicketTypeListOutput(result dto.TicketTypeListResult) ticketTypeListOutput {
	output := ticketTypeListOutput{Types: make([]ticketTypeSummaryOutput, 0, len(result.Types))}
	for _, summary := range result.Types {
		output.Types = append(output.Types, ticketTypeSummaryOutput{
			Name:         summary.Name,
			DefaultArea:  summary.DefaultAreaName,
			InitialState: summary.InitialState,
			StateCount:   summary.StateCount,
		})
	}
	return output
}

// saveWorkflowConfigTool declares the RF6 configuration write.
//
// Access: Owner only. RF6 says "el Owner define ... tipos de ticket, estados,
// transiciones válidas y reglas declarativas"; an admin operates the pipeline but
// does not redesign the business's shape, so the tool is absent from its tools/list
// and its invocation is refused by the registry before a handler runs. The use case
// re-asserts the same rule.
func saveWorkflowConfigTool(save WorkflowSave) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: saveWorkflowConfigToolName,
			Description: "Configura el workflow completo de un tipo de ticket: sus estados, las transiciones válidas, el área por defecto, el estado inicial " +
				"y las reglas declarativas (deadline por estado, alertas on-enter/on-exit, rol mínimo por transición, round-robin del área). " +
				"Enviá SIEMPRE la configuración completa: reemplaza la anterior entera. Si una regla no se cumple se rechaza toda la configuración y no se guarda nada — " +
				"y si el cambio dejaría tickets en estados que ya no declarás, también se rechaza: primero movelos con transition_ticket.",
			InputSchema:  saveWorkflowConfigInputSchema,
			OutputSchema: workflowConfigOutputSchema,
		},
		Access: Access{Roles: []auth.Role{auth.RoleOwner}},
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, saveWorkflowConfigToolName)
			if err != nil {
				return nil, err
			}

			input, err := decodeSaveWorkflowConfigArgs(rawArguments(req))
			if err != nil {
				return nil, err
			}

			result, err := save.Execute(ctx, caller, input)
			if err != nil {
				return nil, err
			}
			return encodedResult(newWorkflowConfigOutput(result))
		},
	}
}

// getWorkflowConfigTool declares the configuration read.
//
// Access: the three internal roles. The pipeline is what the team operates (RF9
// moves tickets through it, RF8 shows the board), so reading it is not an
// administration privilege — changing it is.
func getWorkflowConfigTool(get WorkflowGet) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: getWorkflowConfigToolName,
			Description: "Devuelve la configuración del workflow de un tipo de ticket: estados, deadlines, reglas de alerta, transiciones y el rol mínimo de cada una. " +
				"Usala para saber a qué estados puede ir un ticket antes de llamar transition_ticket.",
			InputSchema:  getWorkflowConfigInputSchema,
			OutputSchema: workflowConfigOutputSchema,
		},
		Access: Access{Roles: []auth.Role{auth.RoleOwner, auth.RoleAdmin, auth.RoleStaff}},
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, getWorkflowConfigToolName)
			if err != nil {
				return nil, err
			}

			typeName, err := decodeWorkflowTypeArgs(rawArguments(req), getWorkflowConfigToolName)
			if err != nil {
				return nil, err
			}

			result, err := get.Execute(ctx, caller, typeName)
			if err != nil {
				return nil, err
			}
			return encodedResult(newWorkflowConfigOutput(result))
		},
	}
}

// listTicketTypesTool declares the type-discovery read.
//
// Access: the three internal roles. It is the companion of create_ticket's
// optional ticket_type argument (T3's accepted decision point): the agent asks
// which types exist instead of guessing a name that the engine would then reject
// with "no existe el tipo de ticket".
func listTicketTypesTool(types WorkflowTypes) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: listTicketTypesToolName,
			Description: "Lista los tipos de ticket que el negocio configuró, con su área por defecto, su estado inicial y cuántos estados tiene cada uno. " +
				"Usala antes de create_ticket cuando no sepas qué tipo corresponde al contacto.",
			InputSchema:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			OutputSchema: listTicketTypesOutputSchema,
		},
		Access: Access{Roles: []auth.Role{auth.RoleOwner, auth.RoleAdmin, auth.RoleStaff}},
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, listTicketTypesToolName)
			if err != nil {
				return nil, err
			}
			if err := requireNoArguments(rawArguments(req), listTicketTypesToolName); err != nil {
				return nil, err
			}

			result, err := types.Execute(ctx, caller)
			if err != nil {
				return nil, err
			}
			return encodedResult(newTicketTypeListOutput(result))
		},
	}
}

// requireNoArguments refuses any argument of a tool that declares none. The schema
// already says additionalProperties: false, and a tool that ignored a key would let
// the agent believe the key did something.
func requireNoArguments(raw json.RawMessage, toolName string) error {
	arguments, err := argumentObject(raw, toolName)
	if err != nil {
		return err
	}
	if len(arguments) != 0 {
		return invalidArguments(toolName + " no acepta parámetros.")
	}
	return nil
}

// decodeWorkflowTypeArgs decodes the single ticket_type argument of the read.
func decodeWorkflowTypeArgs(raw json.RawMessage, toolName string) (string, error) {
	arguments, err := argumentObject(raw, toolName)
	if err != nil {
		return "", err
	}

	var typeName string
	for key, value := range arguments {
		if key != argTicketType {
			return "", invalidArguments(toolName + " no acepta parámetros adicionales.")
		}
		typeName, err = decodeBoundedText(value, argTicketType, domain.MaxWorkflowNameLen)
		if err != nil {
			return "", err
		}
	}
	return typeName, nil
}

// decodeSaveWorkflowConfigArgs decodes the whole config and enforces every bound
// the schema declares BEFORE the use case sees it: the names (50 runes), the two
// collection sizes (50 states, 200 transitions) and the deadline window (1..8760).
//
// The deadline bound is checked here and in the domain on purpose: this is the
// promise the schema made to the agent, and the domain is the rule of the business.
func decodeSaveWorkflowConfigArgs(raw json.RawMessage) (dto.WorkflowConfigInput, error) {
	arguments, err := argumentObject(raw, saveWorkflowConfigToolName)
	if err != nil {
		return dto.WorkflowConfigInput{}, err
	}

	var input dto.WorkflowConfigInput
	for key, value := range arguments {
		switch key {
		case argTicketType:
			if input.TypeName, err = decodeBoundedText(value, argTicketType, domain.MaxWorkflowNameLen); err != nil {
				return dto.WorkflowConfigInput{}, err
			}
		case argDefaultArea:
			if input.DefaultAreaName, err = decodeBoundedText(value, argDefaultArea, domain.MaxWorkflowNameLen); err != nil {
				return dto.WorkflowConfigInput{}, err
			}
		case argInitialState:
			if input.InitialState, err = decodeBoundedText(value, argInitialState, domain.MaxWorkflowNameLen); err != nil {
				return dto.WorkflowConfigInput{}, err
			}
		case argStates:
			if input.States, err = decodeWorkflowStates(value); err != nil {
				return dto.WorkflowConfigInput{}, err
			}
		case argTransitions:
			if input.Transitions, err = decodeWorkflowTransitions(value); err != nil {
				return dto.WorkflowConfigInput{}, err
			}
		default:
			return dto.WorkflowConfigInput{}, invalidArguments(saveWorkflowConfigToolName + " no acepta parámetros adicionales.")
		}
	}
	return input, nil
}

// decodeWorkflowStates decodes the states array and its per-state rules.
func decodeWorkflowStates(raw json.RawMessage) ([]dto.WorkflowStateInput, error) {
	items, err := decodeArgumentArray(raw, argStates, domain.MaxWorkflowStates)
	if err != nil {
		return nil, err
	}

	states := make([]dto.WorkflowStateInput, 0, len(items))
	for _, item := range items {
		var state dto.WorkflowStateInput
		for key, value := range item {
			switch key {
			case argName:
				if state.Name, err = decodeBoundedText(value, "states[].name", domain.MaxWorkflowNameLen); err != nil {
					return nil, err
				}
			case argDeadlineHours:
				deadline, err := decodeDeadlineHours(value)
				if err != nil {
					return nil, err
				}
				state.DeadlineHours = deadline
			case argOnEnterAlert:
				flag, err := decodeOptionalBool(value, argOnEnterAlert)
				if err != nil {
					return nil, err
				}
				state.OnEnterAlert = flag != nil && *flag
			case argOnExitAlert:
				flag, err := decodeOptionalBool(value, argOnExitAlert)
				if err != nil {
					return nil, err
				}
				state.OnExitAlert = flag != nil && *flag
			default:
				return nil, invalidArguments("cada estado de " + argStates + " admite name, deadline_hours, on_enter_alert y on_exit_alert.")
			}
		}
		states = append(states, state)
	}
	return states, nil
}

// decodeWorkflowTransitions decodes the transitions array and its per-transition
// rules. The role is a bounded text here and a vocabulary in the domain: a value
// outside staff/admin/owner is refused by domain.Validate with the Spanish message
// that names the offending transition, which is the single authority on the
// vocabulary.
func decodeWorkflowTransitions(raw json.RawMessage) ([]dto.WorkflowTransitionInput, error) {
	items, err := decodeArgumentArray(raw, argTransitions, domain.MaxWorkflowTransitions)
	if err != nil {
		return nil, err
	}

	transitions := make([]dto.WorkflowTransitionInput, 0, len(items))
	for _, item := range items {
		var transition dto.WorkflowTransitionInput
		for key, value := range item {
			switch key {
			case argFrom:
				if transition.From, err = decodeBoundedText(value, "transitions[].from", domain.MaxWorkflowNameLen); err != nil {
					return nil, err
				}
			case argTo:
				if transition.To, err = decodeBoundedText(value, "transitions[].to", domain.MaxWorkflowNameLen); err != nil {
					return nil, err
				}
			case argMinRole:
				if transition.MinRole, err = decodeBoundedText(value, argMinRole, maxRoleNameLen); err != nil {
					return nil, err
				}
			case argRoundRobin:
				flag, err := decodeOptionalBool(value, argRoundRobin)
				if err != nil {
					return nil, err
				}
				transition.RoundRobin = flag != nil && *flag
			default:
				return nil, invalidArguments("cada transición de " + argTransitions + " admite from, to, min_role y round_robin.")
			}
		}
		transitions = append(transitions, transition)
	}
	return transitions, nil
}

// maxRoleNameLen bounds the min_role text. The vocabulary is the domain's; this is
// only the width of the field, so an absurd string is a protocol error instead of
// travelling to the business layer.
const maxRoleNameLen = 16

// decodeDeadlineHours decodes the optional deadline and enforces the window the
// schema declares (1..MaxDeadlineHours).
func decodeDeadlineHours(raw json.RawMessage) (*int, error) {
	deadline, err := decodeOptionalInt(raw, argDeadlineHours)
	if err != nil {
		return nil, err
	}
	if deadline == nil {
		return nil, nil
	}
	if *deadline < 1 {
		return nil, invalidArguments(fmt.Sprintf("%s debe ser al menos 1 hora.", argDeadlineHours))
	}
	if *deadline > domain.MaxDeadlineHours {
		return nil, invalidArguments(fmt.Sprintf(
			"%s no puede superar las %d horas (un año).", argDeadlineHours, domain.MaxDeadlineHours))
	}
	return deadline, nil
}

// decodeArgumentArray decodes an array of JSON objects and enforces the declared
// size window: an array is an input, and an unbounded one is a way to make the
// engine walk a config nobody would write.
func decodeArgumentArray(raw json.RawMessage, label string, maxItems int) ([]map[string]json.RawMessage, error) {
	if isNull(raw) {
		return nil, nil
	}

	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, invalidArguments(label + " debe ser una lista de objetos.")
	}
	if len(items) > maxItems {
		return nil, invalidArguments(fmt.Sprintf("%s no puede tener más de %d elementos.", label, maxItems))
	}
	return items, nil
}

// The RF6 administration use case ports (satisfied by the *usecase types of the
// same names).
type (
	// WorkflowSave is the whole-config save port (save_workflow_config).
	WorkflowSave interface {
		Execute(ctx context.Context, caller auth.Caller, input dto.WorkflowConfigInput) (dto.WorkflowConfigResult, error)
	}

	// WorkflowGet is the configuration read port (get_workflow_config).
	WorkflowGet interface {
		Execute(ctx context.Context, caller auth.Caller, typeName string) (dto.WorkflowConfigResult, error)
	}

	// WorkflowTypes is the type-discovery port (list_ticket_types).
	WorkflowTypes interface {
		Execute(ctx context.Context, caller auth.Caller) (dto.TicketTypeListResult, error)
	}
)

// WorkflowAdminDependencies are the three RF6 administration ports, wired as a
// whole.
type WorkflowAdminDependencies struct {
	// Save backs save_workflow_config (Owner).
	Save WorkflowSave

	// Get backs get_workflow_config (internal roles).
	Get WorkflowGet

	// Types backs list_ticket_types (internal roles).
	Types WorkflowTypes
}

// errWorkflowAdminPartiallyWired is the construction refusal of a partial workflow
// administration: a handler that could save a config but not read it back would
// announce a tool set the composition root never intended.
var errWorkflowAdminPartiallyWired = errors.New(
	"transporte MCP: la administración de workflows se declara completa: se requieren guardar, leer y listar tipos")

// newWorkflowAdminTools builds the RF6 administration tools from their ports. A nil
// WorkflowAdminDependencies means the composition root did not wire them, which is a
// construction fact (no tools) and not an authorization rule.
func newWorkflowAdminTools(deps *WorkflowAdminDependencies) ([]Tool, error) {
	if deps == nil {
		return nil, nil
	}
	if deps.Save == nil || deps.Get == nil || deps.Types == nil {
		return nil, errWorkflowAdminPartiallyWired
	}

	return []Tool{
		saveWorkflowConfigTool(deps.Save),
		getWorkflowConfigTool(deps.Get),
		listTicketTypesTool(deps.Types),
	}, nil
}
