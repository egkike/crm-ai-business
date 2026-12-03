package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
)

const (
	// registerClientToolName is the RF3 registration tool. It is the only F1
	// tool, and the only one visible to a caller the §3.8 chain could not
	// resolve.
	registerClientToolName = "register_client"

	// displayNameArg is the name the sender wants to be known by.
	displayNameArg = "display_name"

	// The three arguments of the client's OWN place (RF10, T7): the address it can
	// be reached at and, when the channel delivered them, the coordinates of the
	// location it shared. They describe the sender and grant nothing: the identity
	// is still the X-Caller-Id header, and a call that carried an identifier or a
	// role is still refused by the schema.
	addressArg = "address"
	latArg     = "lat"
	lngArg     = "lng"

	// maxDisplayNameLen bounds the display name before persistence (AGENTS.md:
	// validate every tool arg by type, length and format). 120 runes is far more
	// than a person's name and far less than a place to hide a payload.
	maxDisplayNameLen = 120

	// maxAddressLen bounds the address before persistence, on the same rule. 500
	// runes is far more than any address a person dictates and far less than a place
	// to hide a payload; the column itself is unbounded because a real address has no
	// fixed width.
	maxAddressLen = 500

	// The coordinate bounds the wire publishes and the decoder applies. They are ONE
	// statement: the input schema below is built from these four numbers, and
	// decodeRegisterClientArgs refuses anything outside them, so a published bound
	// cannot exist without being enforced (advisory R3-004, review-4752ce9307f33209).
	// Out of range is a PROTOCOL fact (-32602), not a business rejection: the value
	// could not be a latitude at all.
	minLatitude  = -90.0
	maxLatitude  = 90.0
	minLongitude = -180.0
	maxLongitude = 180.0
)

// The tool's wire schema. additionalProperties is false because an unknown key
// in this tool is an attempt to smuggle a second contract in — a "role",
// "client_id" or "verified" flag would be exactly the injection seam PRD §3.8
// forbids — and it is refused, not ignored.
//
// The coordinate bounds are interpolated from the constants the decoder enforces
// instead of being typed twice: a schema that advertises a range nobody applies is
// a promise the caller cannot rely on.
var (
	registerClientInputSchema = json.RawMessage(fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "display_name": {
      "type": "string",
      "maxLength": 120,
      "description": "Nombre con el que la persona quiere ser reconocida. Opcional; si no se envía, se usa el nombre por defecto enmascarado."
    },
    "address": {
      "type": "string",
      "maxLength": 500,
      "description": "Dirección donde el cliente quiere que lo visiten o le entreguen. Opcional; si no la envía, se usa la que ya tenga registrada."
    },
    "lat": {
      "type": "number",
      "minimum": %g,
      "maximum": %g,
      "description": "Latitud de la ubicación que el cliente compartió. Opcional, y sólo junto con lng y con una dirección."
    },
    "lng": {
      "type": "number",
      "minimum": %g,
      "maximum": %g,
      "description": "Longitud de la ubicación que el cliente compartió. Opcional, y sólo junto con lat y con una dirección."
    }
  },
  "additionalProperties": false
}`, minLatitude, maxLatitude, minLongitude, maxLongitude))

	registerClientOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "client_id": {"type": "string", "description": "Identificador interno (UUID) del cliente."},
    "display_name": {"type": "string", "description": "Nombre con el que quedó registrado."},
    "created": {"type": "boolean", "description": "true si el cliente se creó en esta llamada; false si el registro ya existía."}
  },
  "required": ["client_id", "display_name", "created"]
}`)
)

// registerClientOutput is the tool result. It is a carrier: no behavior, only
// the three facts the gateway and the agent need after a registration.
type registerClientOutput struct {
	// ClientID is the internal UUID primary key of the clients row.
	ClientID string `json:"client_id"`
	// DisplayName is the name stored on the row.
	DisplayName string `json:"display_name"`
	// Created distinguishes a first admission from an idempotent one.
	Created bool `json:"created"`
}

// registerClientAddressExecutor is the OPTIONAL widening of RegisterClient: the same
// anonymous seam, also able to store the sender's own address (RF10, T7).
//
// It is discovered by type assertion instead of being part of the RegisterClient
// interface because the address is an ADDITION to a shipped contract: a wiring that
// predates it (a test double, an older composition) keeps working untouched, and the
// tool only asks for the widening when the call actually carries a place. The
// production composition always provides it (usecase.RegisterClientWithAddress).
type registerClientAddressExecutor interface {
	ExecuteWithAddress(ctx context.Context, cmd dto.RegisterClientCommand, place usecase.ClientAddress) (dto.RegisterClientResult, error)
}

// registerClientTool declares the RF3 registration seam as a tool.
//
// This is the sole documented exception to the double-RBAC contract of AGENTS.md
// (boundary contract 1): the sender by definition has no row yet, so the tool
// declares Access.Anonymous. Nothing here decides authorization — the use case
// owns the compensating controls (per-identifier rate limit, accounts collision
// refusal, fail-closed identifier collision, PII-masked default name).
func registerClientTool(register RegisterClient) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: registerClientToolName,
			Description: "Registra a la persona que está conversando como cliente del negocio, " +
				"usando el identificador del canal por el que llegó (teléfono o email). " +
				"Llamala solo cuando el sistema indique que no reconoce al cliente; repetirla no duplica el registro.",
			InputSchema:  registerClientInputSchema,
			OutputSchema: registerClientOutputSchema,
		},
		Access: Access{
			Anonymous: true,
			// A resolved caller may repeat the call: the use case answers
			// idempotently, which is exactly the gateway's retry-after-register
			// path of RF3.
			Roles: []auth.Role{auth.RoleOwner, auth.RoleAdmin, auth.RoleStaff, auth.RoleClient},
		},
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			// The identity comes from the request context, NEVER from the
			// arguments: the schema has no identity field, and a call that carried
			// one was already refused by decodeRegisterClientArgs.
			callerID, ok := CallerIDFromContext(ctx)
			if !ok {
				return nil, errors.New("transporte MCP: register_client sin identidad en el contexto")
			}

			var arguments json.RawMessage
			if req != nil && req.Params != nil {
				arguments = req.Params.Arguments
			}
			args, err := decodeRegisterClientArgs(arguments)
			if err != nil {
				return nil, err
			}

			command := dto.RegisterClientCommand{
				CallerID:    callerID,
				DisplayName: args.DisplayName,
			}

			// A call that declares no place is the F1 call, byte for byte; one that
			// does goes through the widened seam, which validates the place BEFORE
			// registering (so a malformed coordinate creates nothing).
			var result dto.RegisterClientResult
			if args.Address.Absent() {
				result, err = register.Execute(ctx, command)
			} else {
				executor, ok := register.(registerClientAddressExecutor)
				if !ok {
					// A caller that sent a place to a wiring that cannot store it must
					// never be told it was accepted. This is a composition bug, so it
					// collapses to the generic internal error.
					return nil, errors.New("transporte MCP: register_client recibió una dirección y el caso de uso configurado no la acepta")
				}
				result, err = executor.ExecuteWithAddress(ctx, command, args.Address)
			}
			if err != nil {
				// Semantic and identity failures keep their class (the
				// sanitizer maps them); an internal one collapses to the
				// generic message.
				return nil, err
			}

			output := registerClientOutput{
				ClientID:    result.ClientID,
				DisplayName: result.DisplayName,
				Created:     result.Created,
			}
			encoded, err := json.Marshal(output)
			if err != nil {
				return nil, fmt.Errorf("transporte MCP: serializar el resultado de register_client: %w", err)
			}

			return &gomcp.CallToolResult{
				Content:           []gomcp.Content{&gomcp.TextContent{Text: string(encoded)}},
				StructuredContent: output,
			}, nil
		},
	}
}

// registerClientArguments is the decoded payload of the tool: the name the sender
// chose and the place it declared, if any.
type registerClientArguments struct {
	// DisplayName is the requested name, empty for the product default.
	DisplayName string

	// Address is the place the sender shared. Its zero value (Absent) means "the
	// caller said nothing about where it lives", which is NOT the same as a malformed
	// place — the application layer validates the latter.
	Address usecase.ClientAddress
}

// decodeRegisterClientArgs validates the arguments against the tool's schema.
//
// The SDK's raw tool path performs no validation (we use AddTool rather than the
// inferred AddTool[In, Out] so the schema stays a hand-written contract with
// additionalProperties:false), so the check is explicit here, in the order the
// schema lists the properties (so the first rejection is deterministic):
//
//   - no arguments, or JSON null → the default display name and no place
//   - an unknown key → refused (never ignored: ignoring it would let a caller
//     believe a role or identifier was accepted)
//   - display_name must be a JSON string of at most maxDisplayNameLen runes
//   - address must be a JSON string of at most maxAddressLen runes
//   - lat / lng must be JSON numbers (a string that looks like a coordinate is
//     refused: reading it would turn a caller's typo into a silent "no coordinate")
//   - lat / lng must fall inside the bounds the schema publishes
//
// The TYPES and the RANGES are the protocol's business, because the schema
// advertises both: an out-of-range coordinate is answered here with its own
// -32602 message and never reaches the application layer. What the transport does
// NOT decide is the shape of the place — that the coordinates travel as a pair and
// only with an address — which stays the business rule
// usecase.ClientAddress.Validate phrases in Spanish, so a value that passes
// decoding can still be refused semantically and the two layers agree instead of
// diverging.
//
// Every rejection is a protocol-level -32602 with a Spanish message and no echo of
// the offending value: attacker-controlled bytes have no business travelling back
// into the agent's context.
func decodeRegisterClientArgs(raw json.RawMessage) (registerClientArguments, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return registerClientArguments{}, nil
	}

	var arguments map[string]json.RawMessage
	if err := json.Unmarshal(raw, &arguments); err != nil {
		return registerClientArguments{}, invalidArguments("los argumentos de register_client no son un objeto JSON válido.")
	}

	var decoded registerClientArguments
	for key, value := range arguments {
		switch key {
		case displayNameArg:
			if err := json.Unmarshal(value, &decoded.DisplayName); err != nil {
				return registerClientArguments{}, invalidArguments("display_name debe ser un texto.")
			}
		case addressArg:
			if err := json.Unmarshal(value, &decoded.Address.Address); err != nil {
				return registerClientArguments{}, invalidArguments("address debe ser un texto.")
			}
		case latArg:
			if err := json.Unmarshal(value, &decoded.Address.Lat); err != nil {
				return registerClientArguments{}, invalidArguments("lat debe ser un número.")
			}
		case lngArg:
			if err := json.Unmarshal(value, &decoded.Address.Lng); err != nil {
				return registerClientArguments{}, invalidArguments("lng debe ser un número.")
			}
		default:
			return registerClientArguments{}, invalidArguments("register_client no acepta parámetros adicionales.")
		}
	}

	if utf8.RuneCountInString(decoded.DisplayName) > maxDisplayNameLen {
		return registerClientArguments{}, invalidArguments("display_name es demasiado largo (máximo 120 caracteres).")
	}
	if utf8.RuneCountInString(decoded.Address.Address) > maxAddressLen {
		return registerClientArguments{}, invalidArguments("address es demasiado larga (máximo 500 caracteres).")
	}
	// Coordinate bounds: the same four numbers the schema publishes (they are built
	// from these constants). Each coordinate names itself so the caller knows which
	// half to re-send, and neither is echoed: the message states the range, not the
	// value that missed it.
	if decoded.Address.Lat != nil && (*decoded.Address.Lat < minLatitude || *decoded.Address.Lat > maxLatitude) {
		return registerClientArguments{}, invalidArguments(fmt.Sprintf(
			"lat está fuera del rango válido (%g a %g).", minLatitude, maxLatitude))
	}
	if decoded.Address.Lng != nil && (*decoded.Address.Lng < minLongitude || *decoded.Address.Lng > maxLongitude) {
		return registerClientArguments{}, invalidArguments(fmt.Sprintf(
			"lng está fuera del rango válido (%g a %g).", minLongitude, maxLongitude))
	}

	return decoded, nil
}
