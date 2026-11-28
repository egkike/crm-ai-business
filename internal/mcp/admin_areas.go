package mcp

import (
	"context"
	"encoding/json"
	"errors"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file declares the RF7 administration tools: create_area, rename_area,
// delete_area, assign_area_staff, unassign_area_staff and list_areas ("el Owner
// crea/renombra/elimina áreas y les asigna staff").
//
// The areas are addressed by NAME, which is how the Owner names them in
// conversation and how the schema's UNIQUE constraint makes the name mean one row.
// The account side travels by internal UUID: the business names people by channel
// (phone, e-mail), and resolving those is the identity chain's job, not an area
// tool's.
//
// # The double gate on the wire (RF6)
//
// delete_area is the destructive operation of this surface, and the gate it passes
// is the shape every destructive tool of the product uses: an optional `confirm`
// boolean, where the ABSENCE of it is not a failure but the first gate. Without the
// confirmation the call writes nothing and answers a semantic rejection whose
// Spanish message states exactly what the delete would affect — the tickets that
// stay without an area, the ticket types that lose their default area, the staff
// that lose the membership — and asks to resend with confirm=true. The decision
// lives in the use case (see usecase.AreaAdmin.Delete); here the argument is only
// decoded, so the same gate protects a panel call that never passes through this
// transport.

const (
	// The RF7 area tools. The mutations are Owner-only (the Owner reshapes the
	// business); the read is for every internal role (RF8's visibility rule is per
	// area, so the team has to see the areas).
	createAreaToolName        = "create_area"
	renameAreaToolName        = "rename_area"
	deleteAreaToolName        = "delete_area"
	assignAreaStaffToolName   = "assign_area_staff"
	unassignAreaStaffToolName = "unassign_area_staff"
	listAreasToolName         = "list_areas"
)

// The argument names of the area tools, shared by the schemas and the decoders so a
// rename cannot desynchronize them.
const (
	argArea      = "area"
	argAreaName  = "name"
	argNewName   = "new_name"
	argAccountID = "account_id"
	argConfirm   = "confirm"
)

// The area wire schemas.
//
// additionalProperties is false everywhere (the same rule the F1 tools follow: an
// unknown key is a second contract), and the name bound is 50 runes — the
// domain.MaxWorkflowNameLen the areas.name CHECK enforces.
var (
	createAreaInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {
      "type": "string",
      "maxLength": 50,
      "description": "Nombre del área a crear (por ejemplo 'Soporte'). Si el área ya existe se devuelve la existente: podés repetir la llamada sin duplicarla."
    }
  },
  "required": ["name"],
  "additionalProperties": false
}`)

	renameAreaInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "area": {
      "type": "string",
      "maxLength": 50,
      "description": "Nombre actual del área a renombrar."
    },
    "new_name": {
      "type": "string",
      "maxLength": 50,
      "description": "Nombre nuevo del área."
    }
  },
  "required": ["area", "new_name"],
  "additionalProperties": false
}`)

	deleteAreaInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "area": {
      "type": "string",
      "maxLength": 50,
      "description": "Nombre del área a eliminar."
    },
    "confirm": {
      "type": "boolean",
      "description": "Confirmación del borrado. Omitilo en la primera llamada: la respuesta enumera exactamente qué se va a ver afectado y pide confirmar. Volvé a llamar con confirm=true para eliminar el área."
    }
  },
  "required": ["area"],
  "additionalProperties": false
}`)

	areaStaffInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "area": {
      "type": "string",
      "maxLength": 50,
      "description": "Nombre del área."
    },
    "account_id": {
      "type": "string",
      "description": "Identificador interno (UUID) de la cuenta del equipo."
    }
  },
  "required": ["area", "account_id"],
  "additionalProperties": false
}`)

	listAreasInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {},
  "additionalProperties": false
}`)

	areaOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": {"type": "string", "description": "Identificador interno (UUID) del área."},
    "name": {"type": "string", "description": "Nombre del área."},
    "members": {
      "type": "array",
      "description": "Cuentas del equipo que son miembros del área.",
      "items": {
        "type": "object",
        "properties": {
          "account_id": {"type": "string", "description": "Identificador interno (UUID) de la cuenta."},
          "name": {"type": "string", "description": "Nombre visible de la cuenta, si lo tiene."}
        },
        "required": ["account_id", "name"]
      }
    }
  },
  "required": ["id", "name", "members"]
}`)

	areaListOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "areas": {
      "type": "array",
      "description": "Áreas del negocio, ordenadas por nombre.",
      "items": ` + string(areaOutputSchema) + `
    }
  },
  "required": ["areas"]
}`)

	areaDeletionOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string", "description": "Nombre del área eliminada."},
    "detached_tickets": {"type": "integer", "description": "Tickets que quedaron sin área (no se eliminan)."},
    "unlinked_types": {
      "type": "array",
      "description": "Tipos de ticket que dejaron de tener esta área como área por defecto.",
      "items": {"type": "string"}
    }
  },
  "required": ["name", "detached_tickets", "unlinked_types"]
}`)
)

// areaMemberOutput is the wire carrier of one membership.
type areaMemberOutput struct {
	AccountID string `json:"account_id"`
	Name      string `json:"name"`
}

// areaOutput is the wire carrier of one area and its membership.
type areaOutput struct {
	ID      string             `json:"id"`
	Name    string             `json:"name"`
	Members []areaMemberOutput `json:"members"`
}

// areaListOutput is the wire carrier of the areas read.
type areaListOutput struct {
	Areas []areaOutput `json:"areas"`
}

// areaDeletionOutput is the wire carrier of a confirmed delete.
type areaDeletionOutput struct {
	Name            string   `json:"name"`
	DetachedTickets int      `json:"detached_tickets"`
	UnlinkedTypes   []string `json:"unlinked_types"`
}

// newAreaOutput carries one area record to the wire.
func newAreaOutput(record dto.AreaRecord) areaOutput {
	output := areaOutput{
		ID:      record.Area.ID,
		Name:    record.Area.Name,
		Members: make([]areaMemberOutput, 0, len(record.Members)),
	}
	for _, member := range record.Members {
		output.Members = append(output.Members, areaMemberOutput{
			AccountID: member.AccountID,
			Name:      member.DisplayName,
		})
	}
	return output
}

// newAreaListOutput carries the areas to the wire.
func newAreaListOutput(result dto.AreaListResult) areaListOutput {
	output := areaListOutput{Areas: make([]areaOutput, 0, len(result.Areas))}
	for _, record := range result.Areas {
		output.Areas = append(output.Areas, newAreaOutput(record))
	}
	return output
}

// newAreaDeletionOutput carries a confirmed delete to the wire.
func newAreaDeletionOutput(deletion dto.AreaDeletion) areaDeletionOutput {
	types := deletion.UnlinkedTypes
	if types == nil {
		types = []string{}
	}
	return areaDeletionOutput{
		Name:            deletion.Name,
		DetachedTickets: deletion.DetachedTickets,
		UnlinkedTypes:   types,
	}
}

// areaCreateTool declares the RF7 creation.
//
// Access: Owner only. The tool is idempotent by name (rider R4-002): calling it
// twice with the same name answers the same row, so a retried instruction never
// duplicates the area and never fails.
func areaCreateTool(admin AreaAdmin) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: createAreaToolName,
			Description: "Crea un área de atención del negocio (por ejemplo 'Ventas' o 'Soporte'). " +
				"Si el área ya existe se devuelve la existente, así que repetir la llamada no la duplica.",
			InputSchema:  createAreaInputSchema,
			OutputSchema: areaOutputSchema,
		},
		Access: Access{Roles: []auth.Role{auth.RoleOwner}},
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, name, err := decodeAreaNameArgs(ctx, req, createAreaToolName)
			if err != nil {
				return nil, err
			}
			record, err := admin.Create(ctx, caller, name)
			if err != nil {
				return nil, err
			}
			return encodedResult(newAreaOutput(record))
		},
	}
}

// areaRenameTool declares the RF7 rename.
func areaRenameTool(admin AreaAdmin) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: renameAreaToolName,
			Description: "Renombra un área existente. Los tickets y los tipos de ticket que la usan quedan como están: " +
				"el área es la misma fila con otro nombre.",
			InputSchema:  renameAreaInputSchema,
			OutputSchema: areaOutputSchema,
		},
		Access: Access{Roles: []auth.Role{auth.RoleOwner}},
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, renameAreaToolName)
			if err != nil {
				return nil, err
			}
			area, newName, err := decodeAreaRenameArgs(rawArguments(req))
			if err != nil {
				return nil, err
			}
			record, err := admin.Rename(ctx, caller, area, newName)
			if err != nil {
				return nil, err
			}
			return encodedResult(newAreaOutput(record))
		},
	}
}

// areaDeleteTool declares the double-gated RF7 delete.
//
// Access: Owner only. The gate is the use case's: the handler passes the decoded
// confirm flag through and never decides whether the operation may run.
func areaDeleteTool(admin AreaAdmin) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: deleteAreaToolName,
			Description: "Elimina un área de atención. Es una operación destructiva, así que va con doble confirmación: " +
				"llamala primero SIN confirm para que la respuesta enumere exactamente qué se verá afectado " +
				"(tickets que quedan sin área, tipos de ticket que pierden su área por defecto, miembros que pierden la membresía) " +
				"y volvé a llamarla con confirm=true cuando el Owner lo confirme.",
			InputSchema:  deleteAreaInputSchema,
			OutputSchema: areaDeletionOutputSchema,
		},
		Access: Access{Roles: []auth.Role{auth.RoleOwner}},
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, deleteAreaToolName)
			if err != nil {
				return nil, err
			}
			area, confirm, err := decodeAreaDeleteArgs(rawArguments(req))
			if err != nil {
				return nil, err
			}
			deletion, err := admin.Delete(ctx, caller, area, confirm)
			if err != nil {
				return nil, err
			}
			return encodedResult(newAreaDeletionOutput(deletion))
		},
	}
}

// areaAssignStaffTool declares the RF7 assignment.
func areaAssignStaffTool(admin AreaAdmin) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name:         assignAreaStaffToolName,
			Description:  "Asigna una cuenta del equipo a un área. La asignación es un conjunto: asignar la misma cuenta al mismo área dos veces no duplica nada.",
			InputSchema:  areaStaffInputSchema,
			OutputSchema: areaOutputSchema,
		},
		Access:  Access{Roles: []auth.Role{auth.RoleOwner}},
		Handler: areaStaffHandler(assignAreaStaffToolName, admin.AssignStaff),
	}
}

// areaUnassignStaffTool declares the RF7 membership removal.
func areaUnassignStaffTool(admin AreaAdmin) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name:         unassignAreaStaffToolName,
			Description:  "Quita una cuenta del equipo de un área (no elimina la cuenta). Si la cuenta no era miembro, el área queda como está.",
			InputSchema:  areaStaffInputSchema,
			OutputSchema: areaOutputSchema,
		},
		Access:  Access{Roles: []auth.Role{auth.RoleOwner}},
		Handler: areaStaffHandler(unassignAreaStaffToolName, admin.UnassignStaff),
	}
}

// areaListTool declares the RF7 read.
//
// Access: the three internal roles. RF8's visibility rule is expressed per area
// ("los no asignados de sus áreas"), so the team has to be able to read the areas.
func areaListTool(admin AreaAdmin) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: listAreasToolName,
			Description: "Lista las áreas de atención del negocio con las cuentas que son sus miembros, ordenadas por nombre. " +
				"Usala para saber a qué área corresponde un ticket o a qué área asignar uno.",
			InputSchema:  listAreasInputSchema,
			OutputSchema: areaListOutputSchema,
		},
		Access: Access{Roles: []auth.Role{auth.RoleOwner, auth.RoleAdmin, auth.RoleStaff}},
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, listAreasToolName)
			if err != nil {
				return nil, err
			}
			if err := requireNoArguments(rawArguments(req), listAreasToolName); err != nil {
				return nil, err
			}
			result, err := admin.List(ctx, caller)
			if err != nil {
				return nil, err
			}
			return encodedResult(newAreaListOutput(result))
		},
	}
}

// areaStaffHandler adapts an assignment use case method to the tool handler.
func areaStaffHandler(
	toolName string,
	apply func(ctx context.Context, caller auth.Caller, input dto.AreaStaffInput) (dto.AreaRecord, error),
) gomcp.ToolHandler {
	return func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		caller, err := resolvedCaller(ctx, toolName)
		if err != nil {
			return nil, err
		}
		input, err := decodeAreaStaffArgs(rawArguments(req), toolName)
		if err != nil {
			return nil, err
		}
		record, err := apply(ctx, caller, input)
		if err != nil {
			return nil, err
		}
		return encodedResult(newAreaOutput(record))
	}
}

// decodeAreaNameArgs reads the caller and the required single name argument.
func decodeAreaNameArgs(ctx context.Context, req *gomcp.CallToolRequest, toolName string) (auth.Caller, string, error) {
	caller, err := resolvedCaller(ctx, toolName)
	if err != nil {
		return auth.Caller{}, "", err
	}

	arguments, err := argumentObject(rawArguments(req), toolName)
	if err != nil {
		return auth.Caller{}, "", err
	}

	var name string
	for key, value := range arguments {
		if key != argAreaName {
			return auth.Caller{}, "", invalidArguments(toolName + " no acepta parámetros adicionales.")
		}
		if name, err = decodeBoundedText(value, argAreaName, domain.MaxWorkflowNameLen); err != nil {
			return auth.Caller{}, "", err
		}
	}
	return caller, name, nil
}

// decodeAreaRenameArgs decodes the rename pair.
func decodeAreaRenameArgs(raw json.RawMessage) (string, string, error) {
	arguments, err := argumentObject(raw, renameAreaToolName)
	if err != nil {
		return "", "", err
	}

	var area, newName string
	for key, value := range arguments {
		switch key {
		case argArea:
			if area, err = decodeBoundedText(value, argArea, domain.MaxWorkflowNameLen); err != nil {
				return "", "", err
			}
		case argNewName:
			if newName, err = decodeBoundedText(value, argNewName, domain.MaxWorkflowNameLen); err != nil {
				return "", "", err
			}
		default:
			return "", "", invalidArguments(renameAreaToolName + " no acepta parámetros adicionales.")
		}
	}
	return area, newName, nil
}

// decodeAreaDeleteArgs decodes the area and the optional confirmation. An absent
// confirm is false — which is the FIRST gate, not an error of the decoder.
func decodeAreaDeleteArgs(raw json.RawMessage) (string, bool, error) {
	arguments, err := argumentObject(raw, deleteAreaToolName)
	if err != nil {
		return "", false, err
	}

	var (
		area    string
		confirm bool
	)
	for key, value := range arguments {
		switch key {
		case argArea:
			if area, err = decodeBoundedText(value, argArea, domain.MaxWorkflowNameLen); err != nil {
				return "", false, err
			}
		case argConfirm:
			flag, err := decodeOptionalBool(value, argConfirm)
			if err != nil {
				return "", false, err
			}
			confirm = flag != nil && *flag
		default:
			return "", false, invalidArguments(deleteAreaToolName + " no acepta parámetros adicionales.")
		}
	}
	return area, confirm, nil
}

// decodeAreaStaffArgs decodes the area/account pair of an assignment.
func decodeAreaStaffArgs(raw json.RawMessage, toolName string) (dto.AreaStaffInput, error) {
	arguments, err := argumentObject(raw, toolName)
	if err != nil {
		return dto.AreaStaffInput{}, err
	}

	var input dto.AreaStaffInput
	for key, value := range arguments {
		switch key {
		case argArea:
			if input.AreaName, err = decodeBoundedText(value, argArea, domain.MaxWorkflowNameLen); err != nil {
				return dto.AreaStaffInput{}, err
			}
		case argAccountID:
			if err := json.Unmarshal(value, &input.AccountID); err != nil {
				return dto.AreaStaffInput{}, invalidArguments("account_id debe ser un texto.")
			}
		default:
			return dto.AreaStaffInput{}, invalidArguments(toolName + " no acepta parámetros adicionales.")
		}
	}
	return input, nil
}

// AreaAdmin is the RF7 administration port (satisfied by *usecase.AreaAdmin).
//
// It is one port with six methods instead of six ports with one: the operations
// share the two driven ports and the same permission rule, and the boundary the
// transport sees is the area administration as a whole.
type AreaAdmin interface {
	Create(ctx context.Context, caller auth.Caller, name string) (dto.AreaRecord, error)
	Rename(ctx context.Context, caller auth.Caller, name, newName string) (dto.AreaRecord, error)
	Delete(ctx context.Context, caller auth.Caller, name string, confirm bool) (dto.AreaDeletion, error)
	AssignStaff(ctx context.Context, caller auth.Caller, input dto.AreaStaffInput) (dto.AreaRecord, error)
	UnassignStaff(ctx context.Context, caller auth.Caller, input dto.AreaStaffInput) (dto.AreaRecord, error)
	List(ctx context.Context, caller auth.Caller) (dto.AreaListResult, error)
}

// AreaAdminDependencies is the RF7 administration, wired as a whole.
type AreaAdminDependencies struct {
	// Admin backs the six area tools.
	Admin AreaAdmin
}

// newAreaAdminTools builds the RF7 tools from their port. A nil
// AreaAdminDependencies means the composition root did not wire the areas, which is
// a construction fact (no tools) and not an authorization rule.
func newAreaAdminTools(deps *AreaAdminDependencies) ([]Tool, error) {
	if deps == nil {
		return nil, nil
	}
	if deps.Admin == nil {
		return nil, errAreaAdminPartiallyWired
	}

	// The six tools are announced together: an administration that could create an
	// area but not staff it would be a surface the composition root never intended
	// (the same partial-wiring rule the catalog and ticket sets follow).
	return []Tool{
		areaCreateTool(deps.Admin),
		areaRenameTool(deps.Admin),
		areaDeleteTool(deps.Admin),
		areaAssignStaffTool(deps.Admin),
		areaUnassignStaffTool(deps.Admin),
		areaListTool(deps.Admin),
	}, nil
}

// errAreaAdminPartiallyWired is the construction refusal of a partially wired area
// administration.
var errAreaAdminPartiallyWired = errors.New(
	"transporte MCP: la administración de áreas se declara completa: se requieren crear, renombrar, eliminar, asignar, quitar y listar")
