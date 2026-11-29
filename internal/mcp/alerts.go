package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
)

// This file declares the two RF11 tools of the Hermes side of the queue:
// `get_pending_alerts` and `mark_alert_as_sent` ("Hermes las recoge con
// `get_pending_alerts` y las marca con `mark_alert_as_sent`. El backend jamás envía
// mensajes por sí mismo").
//
// # Why these tools belong to the internal team
//
// The queue is the BUSINESS's worklist: a deadline expired for the area, a ticket
// entered a state that has an on-enter rule, a new ticket arrived in an area. None of
// that is the client's business to see, and RF8's rule ("admin/owner ven todo; staff
// ve lo suyo") is the same rule the page follows. Both tools therefore declare the
// three internal roles, and the use cases re-assert it independently (AGENTS.md
// double RBAC): the registry decides what is announced, the use case decides what may
// happen.
//
// # What the wire does NOT carry
//
// Neither tool accepts a role, a viewer id or any narrowing argument: the page of a
// staff caller is computed by the use case from the identity the middleware resolved
// out of X-Caller-Id. The decoders refuse any key they do not declare, so a client —
// or a staff member trying to read another area — has no field through which to ask
// for more.

const (
	// getPendingAlertsToolName is the RF11 read: the pending queue, oldest first.
	getPendingAlertsToolName = "get_pending_alerts"

	// markAlertAsSentToolName is the RF11 delivery report: Hermes tells the backend
	// that an alert was delivered, so it is not delivered twice.
	markAlertAsSentToolName = "mark_alert_as_sent"

	// argAlertID is the id of the alert a delivery report names.
	argAlertID = "alert_id"
)

// The RF11 wire schemas.
//
// additionalProperties is false in both (an unknown key is a second contract), the
// page bounds are the ones the ticket list announces (1..50, offset >= 0), and the
// numbers are DERIVED from the use case constants so the promise and the enforcement
// cannot drift.
var (
	getPendingAlertsInputSchema = json.RawMessage(fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": %d,
      "description": "Cuántas alertas devolver como máximo. Por defecto %d."
    },
    "offset": {
      "type": "integer",
      "minimum": 0,
      "description": "Cuántas alertas saltear, para pedir la página siguiente. Por defecto 0."
    }
  },
  "additionalProperties": false
}`, usecase.MaxAlertListLimit, usecase.DefaultAlertListLimit))

	markAlertAsSentInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "alert_id": {
      "type": "string",
      "description": "Identificador de la alerta que acabás de entregar, tal como lo devolvió get_pending_alerts."
    }
  },
  "required": ["alert_id"],
  "additionalProperties": false
}`)

	alertOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": {"type": "string", "description": "Identificador interno (UUID) de la alerta."},
    "kind": {"type": "string", "description": "Tipo de alerta: overdue, on-enter, on-exit, nuevo-ticket, inactividad, posible-duplicado o seguimiento-lead."},
    "client_id": {"type": "string", "description": "Cliente al que se refiere la alerta, si lo hay."},
    "account_id": {"type": "string", "description": "Cuenta del equipo a la que se dirige la alerta, si se dirigió a una."},
    "area_id": {"type": "string", "description": "Área a la que se dirige la alerta, si se dirigió a un área."},
    "state": {"type": "string", "description": "pending hasta que se entrega; sent después."},
    "payload": {"type": "object", "description": "Datos de la alerta (el ticket, su estado, el deadline vencido)."},
    "created_at": {"type": "string", "description": "Cuándo se generó, en ISO-8601 UTC."},
    "sent_at": {"type": "string", "description": "Cuándo se entregó, en ISO-8601 UTC; vacío mientras siga pendiente."}
  },
  "required": ["id", "kind", "client_id", "account_id", "area_id", "state", "payload", "created_at", "sent_at"]
}`)

	alertListOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "alerts": {
      "type": "array",
      "description": "Alertas pendientes, de la más vieja a la más nueva.",
      "items": ` + string(alertOutputSchema) + `
    },
    "limit": {"type": "integer", "description": "Tamaño de página aplicado."},
    "offset": {"type": "integer", "description": "Alertas salteadas."}
  },
  "required": ["alerts", "limit", "offset"]
}`)
)

// alertOutput is the wire carrier of one alert. It is a carrier: no behavior.
type alertOutput struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	ClientID  string `json:"client_id"`
	AccountID string `json:"account_id"`
	AreaID    string `json:"area_id"`
	State     string `json:"state"`
	// Payload is embedded as a JSON object, not as a string: the agent reads the
	// alert's data directly instead of parsing a second document out of a string (the
	// same choice the ticket event payloads make).
	Payload   json.RawMessage `json:"payload"`
	CreatedAt string          `json:"created_at"`
	SentAt    string          `json:"sent_at"`
}

// alertListOutput is the wire carrier of a page of the queue.
type alertListOutput struct {
	Alerts []alertOutput `json:"alerts"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}

// newAlertOutput carries one alert record to the wire.
func newAlertOutput(record dto.AlertRecord) alertOutput {
	return alertOutput{
		ID:        record.ID,
		Kind:      record.Kind,
		ClientID:  record.ClientID,
		AccountID: record.AccountID,
		AreaID:    record.AreaID,
		State:     record.State,
		Payload:   eventPayloadDocument(record.Payload),
		CreatedAt: record.CreatedAt,
		SentAt:    record.SentAt,
	}
}

// newAlertListOutput carries the page to the wire.
func newAlertListOutput(result dto.AlertListResult) alertListOutput {
	output := alertListOutput{
		Alerts: make([]alertOutput, 0, len(result.Alerts)),
		Limit:  result.Limit,
		Offset: result.Offset,
	}
	for _, record := range result.Alerts {
		output.Alerts = append(output.Alerts, newAlertOutput(record))
	}
	return output
}

// alertPendingTool declares the RF11 read.
//
// Access: the three internal roles. The description tells the agent the two facts
// that make the queue usable — deliver oldest first, and report each delivery — because
// a tool the model misuses is a product defect the description can prevent.
func alertPendingTool(pending AlertPending) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: getPendingAlertsToolName,
			Description: "Devuelve las alertas pendientes del negocio, de la más vieja a la más nueva. " +
				"Son avisos internos: deadlines vencidos de un ticket, tickets que entraron o salieron de un estado con regla, tickets nuevos de un área. " +
				"Entregalas en ese orden y reportá cada una con mark_alert_as_sent: una alerta entregada no se vuelve a entregar.",
			InputSchema:  getPendingAlertsInputSchema,
			OutputSchema: alertListOutputSchema,
		},
		Access: Access{Roles: []auth.Role{auth.RoleOwner, auth.RoleAdmin, auth.RoleStaff}},
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, getPendingAlertsToolName)
			if err != nil {
				return nil, err
			}

			query, err := decodeAlertQueryArgs(rawArguments(req))
			if err != nil {
				return nil, err
			}

			result, err := pending.Execute(ctx, caller, query)
			if err != nil {
				return nil, err
			}
			return encodedResult(newAlertListOutput(result))
		},
	}
}

// alertMarkSentTool declares the RF11 delivery report.
//
// Access: the three internal roles, the same ones that read the queue — a caller that
// cannot see an alert has no id to report, and the use case re-asserts the role.
func alertMarkSentTool(mark AlertMarkSent) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: markAlertAsSentToolName,
			Description: "Marca una alerta como entregada, con el identificador que devolvió get_pending_alerts. " +
				"Una alerta entregada no se vuelve a entregar; volver a marcarla es inofensivo (la respuesta es la misma alerta).",
			InputSchema:  markAlertAsSentInputSchema,
			OutputSchema: alertOutputSchema,
		},
		Access: Access{Roles: []auth.Role{auth.RoleOwner, auth.RoleAdmin, auth.RoleStaff}},
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, markAlertAsSentToolName)
			if err != nil {
				return nil, err
			}

			alertID, err := decodeAlertIDArgs(rawArguments(req))
			if err != nil {
				return nil, err
			}

			result, err := mark.Execute(ctx, caller, alertID)
			if err != nil {
				return nil, err
			}
			return encodedResult(newAlertOutput(result.Alert))
		},
	}
}

// decodeAlertQueryArgs validates the page arguments of the queue.
//
// The bounds are enforced here, not only announced: an oversized page is refused
// with -32602 and Spanish prose (the agent asked for something the contract does not
// offer), and an absent limit answers 0, which is "the caller sent none" and lets the
// use case apply its default — the same three rules the ticket list follows.
func decodeAlertQueryArgs(raw json.RawMessage) (dto.AlertQuery, error) {
	arguments, err := argumentObject(raw, getPendingAlertsToolName)
	if err != nil {
		return dto.AlertQuery{}, err
	}

	var query dto.AlertQuery
	for key, value := range arguments {
		switch key {
		case argLimit:
			limit, err := decodeAlertPageLimit(value)
			if err != nil {
				return dto.AlertQuery{}, err
			}
			query.Limit = limit
		case argOffset:
			offset, err := decodeOptionalInt(value, argOffset)
			if err != nil {
				return dto.AlertQuery{}, err
			}
			if offset != nil && *offset < 0 {
				return dto.AlertQuery{}, invalidArguments("offset no puede ser negativo.")
			}
			if offset != nil {
				query.Offset = *offset
			}
		default:
			return dto.AlertQuery{}, invalidArguments(getPendingAlertsToolName + " no acepta parámetros adicionales.")
		}
	}
	return query, nil
}

// decodeAlertPageLimit decodes and bounds the page size of the queue.
//
// It is NOT shared with decodePageLimit even though the two read alike today: that
// helper enforces the TICKET bound (usecase.MaxTicketListLimit) and this one the
// queue's (usecase.MaxAlertListLimit). The schema announces the queue's number, so a
// decoder that enforced the ticket's would drift from its own promise the day either
// page cap moved — the drift this seam exists to prevent.
func decodeAlertPageLimit(raw json.RawMessage) (int, error) {
	limit, err := decodeOptionalInt(raw, argLimit)
	if err != nil {
		return 0, err
	}
	if limit == nil {
		// Absent: "the caller sent none", so the use case applies its default.
		return 0, nil
	}
	if *limit < 1 {
		return 0, invalidArguments("limit debe ser un entero mayor que cero.")
	}
	if *limit > usecase.MaxAlertListLimit {
		return 0, invalidArguments(fmt.Sprintf("limit no puede superar las %d alertas por página.", usecase.MaxAlertListLimit))
	}
	return *limit, nil
}

// decodeAlertIDArgs validates the single required id of a delivery report.
func decodeAlertIDArgs(raw json.RawMessage) (string, error) {
	arguments, err := argumentObject(raw, markAlertAsSentToolName)
	if err != nil {
		return "", err
	}

	var alertID string
	for key, value := range arguments {
		if key != argAlertID {
			return "", invalidArguments(markAlertAsSentToolName + " no acepta parámetros adicionales.")
		}
		if err := json.Unmarshal(value, &alertID); err != nil {
			return "", invalidArguments("alert_id debe ser un texto.")
		}
	}
	if alertID == "" {
		return "", invalidArguments("alert_id es obligatorio.")
	}
	return alertID, nil
}

// The RF11 use case ports (satisfied by the *usecase types of the same name).
type (
	// AlertPending is the queue read (get_pending_alerts).
	AlertPending interface {
		Execute(ctx context.Context, caller auth.Caller, query dto.AlertQuery) (dto.AlertListResult, error)
	}

	// AlertMarkSent is the delivery report (mark_alert_as_sent).
	AlertMarkSent interface {
		Execute(ctx context.Context, caller auth.Caller, alertID string) (dto.AlertSentResult, error)
	}
)

// AlertDependencies are the two RF11 ports, wired as a whole.
type AlertDependencies struct {
	// Pending backs get_pending_alerts.
	Pending AlertPending

	// MarkSent backs mark_alert_as_sent.
	MarkSent AlertMarkSent
}

// errAlertsPartiallyWired is the construction refusal of a partial alert surface: a
// queue Hermes could read but never close would grow forever, and the gap would only
// surface per request.
var errAlertsPartiallyWired = errors.New(
	"transporte MCP: las alertas se declaran completas: se requieren el listado de pendientes y el reporte de envío")

// newAlertTools builds the RF11 tools from their ports. A nil AlertDependencies means
// the composition root did not wire the queue, which is a construction fact (no
// tools) and not an authorization rule.
func newAlertTools(deps *AlertDependencies) ([]Tool, error) {
	if deps == nil {
		return nil, nil
	}
	if deps.Pending == nil || deps.MarkSent == nil {
		return nil, errAlertsPartiallyWired
	}
	return []Tool{
		alertPendingTool(deps.Pending),
		alertMarkSentTool(deps.MarkSent),
	}, nil
}
