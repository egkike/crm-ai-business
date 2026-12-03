package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file declares the four RF10 tools of the appointment surface (T4b):
// `get_availability`, `create_booking`, `cancel_booking` and `reschedule_booking`.
// `list_agenda` is deliberately absent — it is T4c, and it needs a use case this
// slice does not have.
//
// # Who may call what
//
// All four declare every RESOLVED role, because RF10's matrix is not a single role:
// a client books, cancels and reschedules its own appointments, the staff works the
// agenda it works, and admin/owner act on any of them. The narrowing is the use
// case's (`authorizeBooking`), and these tools deliberately do not re-implement it:
// the transport announces a surface, the use case decides who may touch a row.
//
// # What the wire does NOT carry
//
// No tool accepts a role, a caller id or an owner flag: the identity travels in
// X-Caller-Id and is resolved by the middleware, so the decoders refuse every key they
// do not declare. `client_id` exists for the internal roles (the staff books on behalf
// of a client who called); a client caller may omit it — its own identity is the
// answer — and the use case rejects an attempt to name somebody else.
//
// # The window is the tool's job
//
// The use case never reads the clock (domain.AvailableSlots takes "now" as an input),
// so `get_availability` produces the window: the requested `from`/`to`, or a bounded
// horizon from now. The day bucketing that follows is the DOMAIN's and it happens in
// the business zone the use case carries — never in UTC, which would shift every
// offered slot of a business that does not work on UTC.

const (
	// getAvailabilityToolName is the RF10 availability read ("Búsqueda de disponibilidad
	// por staff específico o por área").
	getAvailabilityToolName = "get_availability"

	// createBookingToolName is the RF10 creation ("Crear ... desde chat (cliente) o
	// panel").
	createBookingToolName = "create_booking"

	// cancelBookingToolName is the RF10 cancellation ("cuando pide cancelarla por
	// WhatsApp, entonces queda cancelada y el slot vuelve a estar disponible").
	cancelBookingToolName = "cancel_booking"

	// rescheduleBookingToolName is the RF10 reschedule ("reprogramar").
	rescheduleBookingToolName = "reschedule_booking"
)

// The argument names of the four tools, shared by the schemas and the decoders so a
// rename cannot desynchronize them. The keys the catalog, ticket and administration
// tools already declare (kind, client_id, area, from, to) are reused: one wire
// vocabulary is what keeps the agent's mental model stable.
const (
	argStaffID       = "staff_id"
	argSelection     = "selection"
	argCatalogItemID = "catalog_item_id"
	argAddress       = "address"
	argLat           = "lat"
	argLng           = "lng"
	argNotes         = "notes"
	argStartsAt      = "starts_at"
	argBookingID     = "booking_id"
	argHorizonDays   = "horizon_days"
)

const (
	// defaultAvailabilityHorizonDays is the window searched when the caller names none:
	// a week is what a conversation asks about ("¿qué tenés la semana que viene?").
	defaultAvailabilityHorizonDays = 7

	// maxAvailabilityHorizonDays bounds the horizon so a caller cannot ask the slot
	// arithmetic for a year of increments.
	maxAvailabilityHorizonDays = 60
)

// The RF10 wire schemas.
//
// additionalProperties is false in all four for the reason every other tool states:
// an unknown key is a second contract smuggled into the call (a "role", an "active"
// flag, a "state") and is refused, never ignored. `kind` is the closed vocabulary of
// the schema; the class also decides which duration applies and whether an address is
// mandatory, and those rules stay in the domain (Booking.Validate,
// domain.EffectiveDuration), which phrases their Spanish rejections.
var (
	getAvailabilityInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "kind": {
      "type": "string",
      "enum": ["servicio", "domicilio", "delivery"],
      "description": "Clase del turno. servicio es en el local, domicilio es una asistencia técnica en la dirección del cliente y delivery es una entrega dentro de la ventana del negocio. La clase decide la duración que se aplica."
    },
    "staff_id": {
      "type": "string",
      "description": "Staff agendable con el que se quiere el turno, tal como lo devuelve el directorio. Indicá staff_id o area, nunca los dos."
    },
    "area": {
      "type": "string",
      "description": "Área donde buscar: se ofrecen los horarios de cualquier staff agendable del área. Indicá area o staff_id, nunca los dos."
    },
    "catalog_item_id": {
      "type": "string",
      "description": "Ítem del catálogo que da contexto al turno (por ejemplo el producto de un delivery). Si el ítem tiene duración, esa duración manda sobre la de su clase."
    },
    "selection": {
      "type": "string",
      "enum": ["earliest-slot", "round-robin"],
      "description": "Cómo elegir al staff cuando se busca por área: earliest-slot (por defecto) ordena por el turno más próximo; round-robin respeta la rotación configurada."
    },
    "from": {
      "type": "string",
      "description": "Inicio de la ventana a consultar, en ISO-8601 con zona horaria (por ejemplo 2026-01-31T14:00:00.000Z). Por defecto, el instante actual."
    },
    "to": {
      "type": "string",
      "description": "Fin (exclusivo) de la ventana a consultar, en ISO-8601 con zona horaria. Si lo indicás, no envíes horizon_days."
    },
    "horizon_days": {
      "type": "integer",
      "minimum": 1,
      "maximum": 60,
      "description": "Cuántos días desde el inicio buscar cuando no se indica 'to'. Por defecto 7."
    }
  },
  "required": ["kind"],
  "additionalProperties": false
}`)

	// bookingCreateProperties is the property block of create_booking. The reschedule does
	// not repeat it: a reschedule MOVES an appointment (client, staff, class, address, item
	// and notes travel from the stored row), so it takes only the new start.
	bookingCreateProperties = `    "kind": {
      "type": "string",
      "enum": ["servicio", "domicilio", "delivery"],
      "description": "Clase del turno. domicilio y delivery exigen dirección; servicio ocurre en el local del negocio."
    },
    "starts_at": {
      "type": "string",
      "description": "Inicio del turno, en ISO-8601 con zona horaria (por ejemplo 2026-01-31T14:00:00.000Z). El fin lo calcula el negocio según la duración configurada: no se envía."
    },
    "staff_id": {
      "type": "string",
      "description": "Staff agendable del turno. Indicá staff_id o area, nunca los dos."
    },
    "area": {
      "type": "string",
      "description": "Área del turno: se elige un staff agendable del área según 'selection'. Indicá area o staff_id, nunca los dos."
    },
    "selection": {
      "type": "string",
      "enum": ["earliest-slot", "round-robin"],
      "description": "Cómo elegir al staff cuando se agenda por área. Por defecto earliest-slot."
    },
    "client_id": {
      "type": "string",
      "description": "Cliente para el que se agenda, cuando quien escribe es del equipo. Un cliente no lo envía: su propio identificador es el de la reserva."
    },
    "catalog_item_id": {
      "type": "string",
      "description": "Ítem del catálogo que da contexto al turno. Su duración, si la tiene, manda sobre la de la clase."
    },
    "address": {
      "type": "string",
      "description": "Dirección donde el staff debe ir. Obligatoria para domicilio y delivery; no se envía en servicio."
    },
    "lat": {
      "type": ["number", "null"],
      "description": "Latitud de la ubicación que el cliente compartió, si la compartió. Viaja junto con lng."
    },
    "lng": {
      "type": ["number", "null"],
      "description": "Longitud de la ubicación que el cliente compartió, si la compartió. Viaja junto con lat."
    },
    "notes": {
      "type": "string",
      "maxLength": 2000,
      "description": "Nota libre para el staff."
    }`

	createBookingInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
` + bookingCreateProperties + `
  },
  "required": ["kind", "starts_at"],
  "additionalProperties": false
}`)

	cancelBookingInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "booking_id": {
      "type": "string",
      "description": "Identificador interno (UUID) de la reserva a cancelar, tal como lo devolvió create_booking o get_availability."
    }
  },
  "required": ["booking_id"],
  "additionalProperties": false
}`)

	rescheduleBookingInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "booking_id": {
      "type": "string",
      "description": "Identificador interno (UUID) de la reserva ACTIVA que se mueve."
    },
    "starts_at": {
      "type": "string",
      "description": "Nuevo inicio del turno, en ISO-8601 con zona horaria. La duración, la dirección y el ítem se conservan: se mueve el turno, no se lo redimensiona."
    }
  },
  "required": ["booking_id", "starts_at"],
  "additionalProperties": false
}`)

	availabilityOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "duration_min": {"type": "integer", "description": "Duración de los horarios ofrecidos, en minutos."},
    "from": {"type": "string", "description": "Inicio de la ventana consultada, en ISO-8601 UTC."},
    "to": {"type": "string", "description": "Fin (exclusivo) de la ventana consultada, en ISO-8601 UTC."},
    "staff": {
      "type": "array",
      "description": "Horarios libres por staff agendable, del más próximo al más lejano.",
      "items": {
        "type": "object",
        "properties": {
          "account_id": {"type": "string", "description": "Identificador del staff agendable."},
          "slots": {
            "type": "array",
            "description": "Inicios posibles del turno, en ISO-8601 UTC, en orden ascendente.",
            "items": {"type": "string"}
          }
        },
        "required": ["account_id", "slots"]
      }
    },
    "next_slot": {"type": "string", "description": "El horario libre más próximo entre todos los candidatos, o vacío si no hay ninguno."},
    "account_id": {"type": "string", "description": "Staff al que pertenece next_slot, o vacío si no hay ninguno."}
  },
  "required": ["duration_min", "from", "to", "staff", "next_slot", "account_id"]
}`)

	bookingOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": {"type": "string", "description": "Identificador interno (UUID) de la reserva."},
    "client_id": {"type": "string", "description": "Cliente para el que es el turno."},
    "account_id": {"type": "string", "description": "Staff agendable con el que es el turno."},
    "kind": {"type": "string", "enum": ["servicio", "domicilio", "delivery"]},
    "starts_at": {"type": "string", "description": "Inicio del turno, en ISO-8601 UTC."},
    "ends_at": {"type": "string", "description": "Fin (exclusivo) del turno, en ISO-8601 UTC."},
    "state": {"type": "string", "enum": ["activa", "cancelada", "reprogramada"], "description": "activa ocupa el horario; cancelada lo libera; reprogramada es la fila histórica de un turno que se movió."},
    "address": {"type": "string", "description": "Dirección donde el staff debe ir; vacía en un turno de clase servicio."},
    "lat": {"type": ["number", "null"], "description": "Latitud congelada de la ubicación que el cliente compartió, o null."},
    "lng": {"type": ["number", "null"], "description": "Longitud congelada de la ubicación que el cliente compartió, o null."},
    "catalog_item_id": {"type": "string", "description": "Ítem del catálogo que da contexto al turno, o vacío."},
    "notes": {"type": "string", "description": "Nota para el staff, o vacía."},
    "duration_min": {"type": "integer", "description": "Duración del turno en minutos."}
  },
  "required": ["id", "client_id", "account_id", "kind", "starts_at", "ends_at", "state",
               "address", "lat", "lng", "catalog_item_id", "notes", "duration_min"]
}`)
)

// staffAvailabilityOutput is the wire carrier of one candidate's slots.
type staffAvailabilityOutput struct {
	AccountID string   `json:"account_id"`
	Slots     []string `json:"slots"`
}

// availabilityOutput is the wire carrier of the availability read. It echoes the
// window that was consulted, so the agent can say "no hay nada entre X e Y" instead of
// guessing which window the backend used.
type availabilityOutput struct {
	DurationMin int                       `json:"duration_min"`
	From        string                    `json:"from"`
	To          string                    `json:"to"`
	Staff       []staffAvailabilityOutput `json:"staff"`
	NextSlot    string                    `json:"next_slot"`
	AccountID   string                    `json:"account_id"`
}

// newAvailabilityOutput carries the result and the window to the wire.
func newAvailabilityOutput(result usecase.AvailabilityResult, from, to time.Time) availabilityOutput {
	output := availabilityOutput{
		DurationMin: result.DurationMin,
		From:        from.UTC().Format(domain.InstantLayout),
		To:          to.UTC().Format(domain.InstantLayout),
		Staff:       make([]staffAvailabilityOutput, 0, len(result.Staff)),
		NextSlot:    result.NextSlot,
		AccountID:   result.AccountID,
	}
	for _, staff := range result.Staff {
		slots := staff.Slots
		if slots == nil {
			// An empty array is the honest answer for a candidate with nothing free;
			// null would make the agent handle two shapes of "nothing".
			slots = []string{}
		}
		output.Staff = append(output.Staff, staffAvailabilityOutput{AccountID: staff.AccountID, Slots: slots})
	}
	return output
}

// bookingOutput is the wire carrier of one appointment. It is a carrier: no behavior.
type bookingOutput struct {
	ID            string   `json:"id"`
	ClientID      string   `json:"client_id"`
	AccountID     string   `json:"account_id"`
	Kind          string   `json:"kind"`
	StartsAt      string   `json:"starts_at"`
	EndsAt        string   `json:"ends_at"`
	State         string   `json:"state"`
	Address       string   `json:"address"`
	Lat           *float64 `json:"lat"`
	Lng           *float64 `json:"lng"`
	CatalogItemID string   `json:"catalog_item_id"`
	Notes         string   `json:"notes"`
	DurationMin   int      `json:"duration_min"`
}

// newBookingOutput carries one stored appointment to the wire.
func newBookingOutput(record usecase.BookingRecord) bookingOutput {
	return bookingOutput{
		ID:            record.ID,
		ClientID:      record.ClientID,
		AccountID:     record.AccountID,
		Kind:          string(record.Kind),
		StartsAt:      record.StartsAt,
		EndsAt:        record.EndsAt,
		State:         string(record.State),
		Address:       record.Address,
		Lat:           record.Lat,
		Lng:           record.Lng,
		CatalogItemID: record.CatalogItemID,
		Notes:         record.Notes,
		DurationMin:   record.DurationMin,
	}
}

// bookingAccess is the access declaration the four tools share: every RESOLVED role may
// ask, and the use case narrows what each one may touch (RF10's matrix is not a single
// role). An anonymous caller is never admitted — it registers first (RF3).
func bookingAccess() Access {
	return Access{Roles: []auth.Role{auth.RoleOwner, auth.RoleAdmin, auth.RoleStaff, auth.RoleClient}}
}

// bookingAvailabilityTool declares the RF10 availability read.
func bookingAvailabilityTool(availability BookingAvailability) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: getAvailabilityToolName,
			Description: "Devuelve los horarios libres para un turno, por staff agendable o por área. " +
				"Respetá la clase del turno: domicilio y delivery necesitan dirección y una ventana distinta a la de un servicio en el local. " +
				"Los horarios salen de los horarios semanales del staff, sus excepciones, su buffer entre turnos y las reservas activas.",
			InputSchema:  getAvailabilityInputSchema,
			OutputSchema: availabilityOutputSchema,
		},
		Access: bookingAccess(),
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, getAvailabilityToolName)
			if err != nil {
				return nil, err
			}

			args, err := decodeAvailabilityArgs(rawArguments(req))
			if err != nil {
				return nil, err
			}

			query := args.query
			query.From, query.To = availabilityWindow(args, time.Now())

			result, err := availability.GetAvailability(ctx, caller, query)
			if err != nil {
				return nil, err
			}
			return encodedResult(newAvailabilityOutput(result, query.From, query.To))
		},
	}
}

// bookingCreateTool declares the RF10 creation.
func bookingCreateTool(create BookingCreate) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: createBookingToolName,
			Description: "Agenda un turno para un cliente con un staff agendable (o con el staff que corresponda a un área). " +
				"Para domicilio y delivery cargá la dirección; si el cliente compartió su ubicación, mandá también lat y lng: quedan congeladas en la reserva. " +
				"Un horario ya ocupado se rechaza sin crear nada.",
			InputSchema:  createBookingInputSchema,
			OutputSchema: bookingOutputSchema,
		},
		Access:  bookingAccess(),
		Handler: bookingCreateHandler(create),
	}
}

// bookingCancelTool declares the RF10 cancellation.
func bookingCancelTool(cancel BookingCancel) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: cancelBookingToolName,
			Description: "Cancela una reserva y libera su horario. " +
				"Cancelar una reserva ya cancelada es inofensivo (la respuesta es la misma reserva). " +
				"Un cliente solo puede cancelar las suyas.",
			InputSchema:  cancelBookingInputSchema,
			OutputSchema: bookingOutputSchema,
		},
		Access:  bookingAccess(),
		Handler: bookingCancelHandler(cancel),
	}
}

// bookingRescheduleTool declares the RF10 reschedule.
func bookingRescheduleTool(reschedule BookingReschedule) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: rescheduleBookingToolName,
			Description: "Mueve una reserva activa a un nuevo inicio. " +
				"Se conservan la duración, la dirección, el ítem y las notas: se mueve el turno, no se lo redimensiona. " +
				"El horario anterior vuelve a quedar disponible.",
			InputSchema:  rescheduleBookingInputSchema,
			OutputSchema: bookingOutputSchema,
		},
		Access:  bookingAccess(),
		Handler: bookingRescheduleHandler(reschedule),
	}
}

// bookingCreateHandler adapts the creation use case to the tool handler.
func bookingCreateHandler(create BookingCreate) gomcp.ToolHandler {
	return func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		caller, err := resolvedCaller(ctx, createBookingToolName)
		if err != nil {
			return nil, err
		}

		request, err := decodeBookingRequestArgs(rawArguments(req))
		if err != nil {
			return nil, err
		}

		record, err := create.CreateBooking(ctx, caller, request)
		if err != nil {
			return nil, err
		}
		return encodedResult(newBookingOutput(record))
	}
}

// bookingCancelHandler adapts the cancellation use case to the tool handler.
//
// The tool does not re-implement the ownership check: `authorizeBooking` inside the use
// case is the barrier, and it answers the same text for "does not exist" and "is not
// yours" so a client cannot probe somebody else's agenda.
func bookingCancelHandler(cancel BookingCancel) gomcp.ToolHandler {
	return func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		caller, err := resolvedCaller(ctx, cancelBookingToolName)
		if err != nil {
			return nil, err
		}

		bookingID, err := decodeBookingIDArgs(rawArguments(req), cancelBookingToolName)
		if err != nil {
			return nil, err
		}

		record, err := cancel.CancelBooking(ctx, caller, bookingID)
		if err != nil {
			return nil, err
		}
		return encodedResult(newBookingOutput(record))
	}
}

// bookingRescheduleHandler adapts the reschedule use case to the tool handler.
func bookingRescheduleHandler(reschedule BookingReschedule) gomcp.ToolHandler {
	return func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		caller, err := resolvedCaller(ctx, rescheduleBookingToolName)
		if err != nil {
			return nil, err
		}

		request, err := decodeRescheduleArgs(rawArguments(req))
		if err != nil {
			return nil, err
		}

		record, err := reschedule.RescheduleBooking(ctx, caller, request)
		if err != nil {
			return nil, err
		}
		return encodedResult(newBookingOutput(record))
	}
}

// availabilityArgs is the decoded payload of get_availability: the query the use case
// consumes plus the WINDOW inputs, which are the tool's own business (the use case never
// reads the clock).
type availabilityArgs struct {
	query       usecase.AvailabilityQuery
	from        *time.Time
	to          *time.Time
	horizonDays int
}

// decodeAvailabilityArgs validates the availability arguments.
//
// Every rejection is a protocol-level -32602 with a Spanish message and no echo of the
// offending value, except the instant: an ISO-8601 value the product cannot read is the
// domain's own rejection (invalid_instant), so the caller learns the accepted shape from
// the layer that owns it instead of from a second copy of that vocabulary here.
func decodeAvailabilityArgs(raw json.RawMessage) (availabilityArgs, error) {
	arguments, err := argumentObject(raw, getAvailabilityToolName)
	if err != nil {
		return availabilityArgs{}, err
	}

	var args availabilityArgs
	horizonSet := false
	for key, value := range arguments {
		switch key {
		case argKind:
			kind, err := decodeKind(value)
			if err != nil {
				return availabilityArgs{}, err
			}
			args.query.Kind = kind
		case argStaffID:
			if args.query.StaffID, err = decodeText(value, argStaffID); err != nil {
				return availabilityArgs{}, err
			}
		case argArea:
			if args.query.Area, err = decodeText(value, argArea); err != nil {
				return availabilityArgs{}, err
			}
		case argCatalogItemID:
			if args.query.CatalogItemID, err = decodeText(value, argCatalogItemID); err != nil {
				return availabilityArgs{}, err
			}
		case argSelection:
			selection, err := decodeText(value, argSelection)
			if err != nil {
				return availabilityArgs{}, err
			}
			args.query.Selection = usecase.BookingSelection(selection)
		case argFrom:
			instant, err := decodeInstant(value, argFrom)
			if err != nil {
				return availabilityArgs{}, err
			}
			args.from = &instant
		case argTo:
			instant, err := decodeInstant(value, argTo)
			if err != nil {
				return availabilityArgs{}, err
			}
			args.to = &instant
		case argHorizonDays:
			horizon, err := decodeHorizonDays(value)
			if err != nil {
				return availabilityArgs{}, err
			}
			args.horizonDays = horizon
			horizonSet = true
		default:
			return availabilityArgs{}, invalidArguments(getAvailabilityToolName + " no acepta parámetros adicionales.")
		}
	}

	if _, present := arguments[argKind]; !present {
		return availabilityArgs{}, invalidArguments("get_availability requiere la clase del turno (kind).")
	}
	if horizonSet && args.to != nil {
		// Two explicit windows cannot both be honoured, and silently picking one would
		// answer a question the caller did not ask (the same rule the staff/area pair
		// follows).
		return availabilityArgs{}, invalidArguments("indicá 'to' o 'horizon_days', no los dos: elegí una sola forma de acotar la ventana.")
	}
	return args, nil
}

// availabilityWindow produces the window the arithmetic runs on: the requested bounds,
// or a bounded horizon from now. It is the only place this surface reads the clock.
func availabilityWindow(args availabilityArgs, now time.Time) (time.Time, time.Time) {
	from := now.UTC()
	if args.from != nil {
		from = args.from.UTC()
	}

	days := args.horizonDays
	if days == 0 {
		days = defaultAvailabilityHorizonDays
	}
	to := from.Add(time.Duration(days) * 24 * time.Hour)
	if args.to != nil {
		to = args.to.UTC()
	}
	return from, to
}

// decodeBookingRequestArgs validates the creation payload.
//
// The address rule (mandatory for domicilio and delivery, forbidden for servicio), the
// coordinates pair rule, the class vocabulary and the instant shape are the DOMAIN's and
// are not restated here: the transport decides types and presence, the entity decides
// meaning, and its Spanish rejections travel unchanged (AGENTS.md boundary contract 2).
func decodeBookingRequestArgs(raw json.RawMessage) (usecase.BookingRequest, error) {
	arguments, err := argumentObject(raw, createBookingToolName)
	if err != nil {
		return usecase.BookingRequest{}, err
	}

	var request usecase.BookingRequest
	for key, value := range arguments {
		switch key {
		case argKind:
			kind, err := decodeKind(value)
			if err != nil {
				return usecase.BookingRequest{}, err
			}
			request.Kind = kind
		case argStartsAt:
			if request.StartsAt, err = decodeText(value, argStartsAt); err != nil {
				return usecase.BookingRequest{}, err
			}
		case argStaffID:
			if request.StaffID, err = decodeText(value, argStaffID); err != nil {
				return usecase.BookingRequest{}, err
			}
		case argArea:
			if request.Area, err = decodeText(value, argArea); err != nil {
				return usecase.BookingRequest{}, err
			}
		case argSelection:
			selection, err := decodeText(value, argSelection)
			if err != nil {
				return usecase.BookingRequest{}, err
			}
			request.Selection = usecase.BookingSelection(selection)
		case argClientID:
			if request.ClientID, err = decodeText(value, argClientID); err != nil {
				return usecase.BookingRequest{}, err
			}
		case argCatalogItemID:
			if request.CatalogItemID, err = decodeText(value, argCatalogItemID); err != nil {
				return usecase.BookingRequest{}, err
			}
		case argAddress:
			if request.Address, err = decodeText(value, argAddress); err != nil {
				return usecase.BookingRequest{}, err
			}
		case argLat, argLng:
			coordinate, err := decodeOptionalCoordinate(value, key)
			if err != nil {
				return usecase.BookingRequest{}, err
			}
			if key == argLat {
				request.Lat = coordinate
			} else {
				request.Lng = coordinate
			}
		case argNotes:
			if request.Notes, err = decodeText(value, argNotes); err != nil {
				return usecase.BookingRequest{}, err
			}
		default:
			return usecase.BookingRequest{}, invalidArguments(createBookingToolName + " no acepta parámetros adicionales.")
		}
	}

	if _, present := arguments[argKind]; !present {
		return usecase.BookingRequest{}, invalidArguments("create_booking requiere la clase del turno (kind).")
	}
	if _, present := arguments[argStartsAt]; !present {
		return usecase.BookingRequest{}, invalidArguments("create_booking requiere el inicio del turno (starts_at).")
	}
	return request, nil
}

// decodeRescheduleArgs validates the reschedule payload: the appointment that moves and
// its new start. Everything else travels from the stored row.
func decodeRescheduleArgs(raw json.RawMessage) (usecase.RescheduleRequest, error) {
	arguments, err := argumentObject(raw, rescheduleBookingToolName)
	if err != nil {
		return usecase.RescheduleRequest{}, err
	}

	var request usecase.RescheduleRequest
	for key, value := range arguments {
		switch key {
		case argBookingID:
			if request.BookingID, err = decodeText(value, argBookingID); err != nil {
				return usecase.RescheduleRequest{}, err
			}
		case argStartsAt:
			if request.StartsAt, err = decodeText(value, argStartsAt); err != nil {
				return usecase.RescheduleRequest{}, err
			}
		default:
			return usecase.RescheduleRequest{}, invalidArguments(rescheduleBookingToolName + " no acepta parámetros adicionales.")
		}
	}

	if _, present := arguments[argBookingID]; !present {
		return usecase.RescheduleRequest{}, invalidArguments("reschedule_booking requiere el id de la reserva (booking_id).")
	}
	if _, present := arguments[argStartsAt]; !present {
		return usecase.RescheduleRequest{}, invalidArguments("reschedule_booking requiere el nuevo inicio del turno (starts_at).")
	}
	return request, nil
}

// decodeBookingIDArgs validates the single required id of a lifecycle operation.
func decodeBookingIDArgs(raw json.RawMessage, toolName string) (string, error) {
	arguments, err := argumentObject(raw, toolName)
	if err != nil {
		return "", err
	}

	var bookingID string
	for key, value := range arguments {
		if key != argBookingID {
			return "", invalidArguments(toolName + " no acepta parámetros adicionales.")
		}
		if bookingID, err = decodeText(value, argBookingID); err != nil {
			return "", err
		}
	}
	if _, present := arguments[argBookingID]; !present {
		return "", invalidArguments(toolName + " requiere el id de la reserva (booking_id).")
	}
	return bookingID, nil
}

// decodeKind reads the appointment class as text. The vocabulary is the domain's: an
// unknown class is refused by EffectiveDuration with its own Spanish rejection, which is
// why this decoder does not carry a second copy of the enum.
func decodeKind(raw json.RawMessage) (domain.BookingKind, error) {
	text, err := decodeText(raw, argKind)
	if err != nil {
		return "", err
	}
	return domain.BookingKind(text), nil
}

// decodeText reads one textual argument.
func decodeText(raw json.RawMessage, label string) (string, error) {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", invalidArguments(label + " debe ser un texto.")
	}
	return text, nil
}

// decodeInstant reads one instant argument as the time.Time the query window needs. The
// product's instant vocabulary is the domain's (NormalizeInstant): it accepts any RFC
// 3339 shape and refuses, in Spanish, the values that are not an instant.
func decodeInstant(raw json.RawMessage, label string) (time.Time, error) {
	text, err := decodeText(raw, label)
	if err != nil {
		return time.Time{}, err
	}
	canonical, err := domain.NormalizeInstant(text)
	if err != nil {
		return time.Time{}, err
	}
	instant, err := time.Parse(domain.InstantLayout, canonical)
	if err != nil {
		// Unreachable: NormalizeInstant emits exactly InstantLayout. A failure here is a
		// defect of this file, never the caller's input.
		return time.Time{}, fmt.Errorf("transporte MCP: interpretar el instante %q: %w", canonical, err)
	}
	return instant, nil
}

// decodeOptionalCoordinate reads an optional latitude/longitude. A fractional number is
// the point of a coordinate, so it is accepted; a JSON string is refused instead of being
// coerced — decoding into float64 (not json.Number) is what makes "-34.6" an error
// instead of a silently parsed number, because a quoted coordinate means the caller is
// sending something else.
func decodeOptionalCoordinate(raw json.RawMessage, label string) (*float64, error) {
	if isNull(raw) {
		return nil, nil
	}

	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, invalidArguments(label + " debe ser un número decimal.")
	}
	return &value, nil
}

// decodeHorizonDays reads and bounds the horizon. Like the coordinate, it decodes into a
// Go integer instead of json.Number, so a quoted "7" is refused instead of parsed.
func decodeHorizonDays(raw json.RawMessage) (int, error) {
	if isNull(raw) {
		return 0, invalidArguments("horizon_days debe ser un número entero de días.")
	}

	var horizon int
	if err := json.Unmarshal(raw, &horizon); err != nil {
		return 0, invalidArguments("horizon_days debe ser un número entero de días.")
	}
	if horizon < 1 {
		return 0, invalidArguments("horizon_days debe ser al menos 1 día.")
	}
	if horizon > maxAvailabilityHorizonDays {
		return 0, invalidArguments(fmt.Sprintf("horizon_days no puede superar los %d días.", maxAvailabilityHorizonDays))
	}
	return horizon, nil
}

// The RF10 use case ports (satisfied by *usecase.Bookings).
type (
	// BookingAvailability is the availability read (get_availability).
	BookingAvailability interface {
		GetAvailability(ctx context.Context, caller auth.Caller, query usecase.AvailabilityQuery) (usecase.AvailabilityResult, error)
	}

	// BookingCreate is the creation (create_booking).
	BookingCreate interface {
		CreateBooking(ctx context.Context, caller auth.Caller, request usecase.BookingRequest) (usecase.BookingRecord, error)
	}

	// BookingCancel is the cancellation (cancel_booking).
	BookingCancel interface {
		CancelBooking(ctx context.Context, caller auth.Caller, bookingID string) (usecase.BookingRecord, error)
	}

	// BookingReschedule is the reschedule (reschedule_booking).
	BookingReschedule interface {
		RescheduleBooking(ctx context.Context, caller auth.Caller, request usecase.RescheduleRequest) (usecase.BookingRecord, error)
	}
)

// BookingDependencies are the four RF10 ports, wired as a whole.
type BookingDependencies struct {
	// Availability backs get_availability.
	Availability BookingAvailability

	// Create backs create_booking.
	Create BookingCreate

	// Cancel backs cancel_booking.
	Cancel BookingCancel

	// Reschedule backs reschedule_booking.
	Reschedule BookingReschedule
}

// errBookingsPartiallyWired is the construction refusal of a partial booking surface: a
// caller that could search availability but never book, or book but never cancel, would
// announce a surface the composition root never intended, and the gap would only surface
// per request.
var errBookingsPartiallyWired = errors.New(
	"transporte MCP: las reservas se declaran completas: se requieren la disponibilidad, el alta, la cancelación y la reprogramación")

// newBookingTools builds the RF10 tools from their ports. A nil BookingDependencies means
// the composition root did not wire the booking surface, which is a construction fact (no
// tools) and not an authorization rule.
func newBookingTools(deps *BookingDependencies) ([]Tool, error) {
	if deps == nil {
		return nil, nil
	}
	if deps.Availability == nil || deps.Create == nil || deps.Cancel == nil || deps.Reschedule == nil {
		return nil, errBookingsPartiallyWired
	}
	return []Tool{
		bookingAvailabilityTool(deps.Availability),
		bookingCreateTool(deps.Create),
		bookingCancelTool(deps.Cancel),
		bookingRescheduleTool(deps.Reschedule),
	}, nil
}
