package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file declares the RF10 appointment surface. Two families live here:
//
//   - the five tools of the BOOKING surface: `get_availability`, `create_booking`,
//     `cancel_booking`, `reschedule_booking` (T4b) and `list_agenda` (T4c);
//   - the four tools of the SCHEDULE ADMINISTRATION (T5): `set_staff_schedule`,
//     `add_hours_exception`, `remove_hours_exception` and `list_staff_schedule`.
//
// They are one file and one feature (RF10) but TWO access declarations, and that is the
// point: a booking is a conversation (every resolved role books or reads its own
// agenda), while the hours themselves are configuration (owner and admin only).
//
// # Who may call what
//
// All five declare every RESOLVED role, because RF10's matrix is not a single role:
// a client books, cancels and reschedules its own appointments, the staff works the
// agenda it works, and admin/owner act on any of them. The narrowing is the use
// case's (`authorizeBooking` for one row, `agendaScope` for an agenda), and these tools
// deliberately do not re-implement it: the transport announces a surface, the use case
// decides who may touch a row and whose agenda may be read.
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
// so `get_availability` and `list_agenda` produce their window: the requested `from`/`to`,
// or a bounded horizon from now. The day bucketing that follows is the DOMAIN's (the slot
// arithmetic) or the use case's (the agenda window), and it happens in the business zone the
// use case carries — never in UTC, which would shift every offered slot and label every
// appointment near midnight with the wrong day for a business that does not work on UTC.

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

	// listAgendaToolName is the RF10 agenda read ("agenda legible por el propio staff").
	listAgendaToolName = "list_agenda"
)

// The argument names of the five tools, shared by the schemas and the decoders so a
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

// maxBookingNotesLength is the length the create_booking schema PUBLISHES for notes.
//
// The number lives here so the decoder can enforce what the schema announces (advisory
// R1-notes-schema-length, review-a7ca1b824b88fd06): a maxLength declared on the wire and
// unchecked at the boundary lets a caller store a note the contract said was too long.
// It is counted in CHARACTERS — the unit JSON Schema's maxLength is defined in — never in
// bytes, so a note of accented Spanish is not cut at a third of the announced size.
const maxBookingNotesLength = 2000

// The RF10 wire schemas.
//
// additionalProperties is false in all five for the reason every other tool states:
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

	// bookingOutputProperties is the property block of ONE appointment on the wire, shared
	// by the single-booking answer and by each entry of the agenda, so the two shapes cannot
	// drift into two vocabularies for the same row.
	bookingOutputProperties = `    "id": {"type": "string", "description": "Identificador interno (UUID) de la reserva."},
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
    "duration_min": {"type": "integer", "description": "Duración del turno en minutos."}`

	bookingRequiredProperties = `"id", "client_id", "account_id", "kind", "starts_at", "ends_at",
               "state", "address", "lat", "lng", "catalog_item_id", "notes", "duration_min"`

	bookingOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
` + bookingOutputProperties + `
  },
  "required": [` + bookingRequiredProperties + `]
}`)

	// agendaOutputSchema is the answer of list_agenda: the window that was READ plus one
	// entry per appointment, each carrying the business day it belongs to.
	agendaOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "from": {"type": "string", "description": "Inicio de la ventana leída, en ISO-8601 UTC: la medianoche del primer día del negocio."},
    "to": {"type": "string", "description": "Fin (exclusivo) de la ventana leída, en ISO-8601 UTC: la medianoche que abre el día siguiente al último."},
    "entries": {
      "type": "array",
      "description": "Reservas dentro de la ventana, ordenadas por inicio.",
      "items": {
        "type": "object",
        "properties": {
` + bookingOutputProperties + `,
          "day": {"type": "string", "description": "Fecha (YYYY-MM-DD) del inicio en la zona horaria del negocio, que no siempre es la fecha UTC."}
        },
        "required": [` + bookingRequiredProperties + `, "day"]
      }
    }
  },
  "required": ["from", "to", "entries"]
}`)

	agendaInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "client_id": {
      "type": "string",
      "description": "Cliente cuya agenda se quiere. Solo para el equipo: un cliente ve siempre la suya."
    },
    "staff_id": {
      "type": "string",
      "description": "Staff agendable cuya agenda se quiere. Solo para el equipo: un staff ve siempre la suya."
    },
    "from": {
      "type": "string",
      "description": "Inicio de la ventana, en ISO-8601 con zona horaria. La ventana se abre en la medianoche del primer día del negocio. Por defecto, el instante actual."
    },
    "to": {
      "type": "string",
      "description": "Fin (exclusivo) de la ventana, en ISO-8601 con zona horaria. Si lo indicás, no envíes horizon_days."
    },
    "horizon_days": {
      "type": "integer",
      "minimum": 1,
      "maximum": 60,
      "description": "Cuántos días desde el inicio listar cuando no se indica 'to'. Por defecto 7."
    }
  },
  "additionalProperties": false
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

// agendaEntryOutput is one appointment as list_agenda lists it: the appointment itself plus
// the day it belongs to in the business. The embedded carrier is inlined on the wire, so an
// entry has exactly the fields of a booking plus `day` — one shape, not a second vocabulary.
type agendaEntryOutput struct {
	bookingOutput

	Day string `json:"day"`
}

// agendaOutput is the wire carrier of the agenda read: the window that was read (in the
// business's own days) and the appointments inside it. It echoes the window so the agent can
// say "no hay nada entre X e Y" without guessing which days the answer covers.
type agendaOutput struct {
	From    string              `json:"from"`
	To      string              `json:"to"`
	Entries []agendaEntryOutput `json:"entries"`
}

// newAgendaOutput carries the agenda to the wire.
func newAgendaOutput(result usecase.AgendaResult) agendaOutput {
	output := agendaOutput{
		From:    result.From,
		To:      result.To,
		Entries: make([]agendaEntryOutput, 0, len(result.Entries)),
	}
	for _, entry := range result.Entries {
		output.Entries = append(output.Entries, agendaEntryOutput{
			bookingOutput: newBookingOutput(entry.BookingRecord),
			Day:           entry.Day,
		})
	}
	return output
}

// bookingAccess is the access declaration the five tools share: every RESOLVED role may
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
			query.From, query.To = args.window.resolve(time.Now())

			result, err := availability.GetAvailability(ctx, caller, query)
			if err != nil {
				return nil, err
			}
			return encodedResult(newAvailabilityOutput(result, query.From, query.To))
		},
	}
}

// bookingAgendaTool declares the RF10 agenda read.
func bookingAgendaTool(agenda BookingAgenda) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: listAgendaToolName,
			Description: "Lista las reservas de una agenda: un cliente ve las suyas, un staff ve la suya y el equipo ve la del negocio, con filtro opcional por staff, por cliente y por ventana. " +
				"La ventana se abre y se cierra en las medianoches del negocio, y cada reserva trae el día al que pertenece en la zona horaria del negocio.",
			InputSchema:  agendaInputSchema,
			OutputSchema: agendaOutputSchema,
		},
		Access:  bookingAccess(),
		Handler: bookingAgendaHandler(agenda),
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

// bookingAgendaHandler adapts the agenda use case to the tool handler.
//
// The handler produces the WINDOW (the use case never reads the clock, the same way
// get_availability does) and the use case snaps it onto the business's own days: a window
// bucketed here, in UTC, would answer a different set of appointments for a business that
// does not work on UTC.
func bookingAgendaHandler(agenda BookingAgenda) gomcp.ToolHandler {
	return func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		caller, err := resolvedCaller(ctx, listAgendaToolName)
		if err != nil {
			return nil, err
		}

		args, err := decodeAgendaArgs(rawArguments(req))
		if err != nil {
			return nil, err
		}

		query := args.query
		query.From, query.To = args.window.resolve(time.Now())

		result, err := agenda.ListAgenda(ctx, caller, query)
		if err != nil {
			return nil, err
		}
		return encodedResult(newAgendaOutput(result))
	}
}

// availabilityArgs is the decoded payload of get_availability: the query the use case
// consumes plus the WINDOW inputs, which are the tool's own business (the use case never
// reads the clock).
type availabilityArgs struct {
	query  usecase.AvailabilityQuery
	window windowArgs
}

// agendaQueryArgs is the decoded payload of list_agenda: whose agenda (both optional, the
// role decides what they may name) plus the window inputs.
type agendaQueryArgs struct {
	query  usecase.AgendaQuery
	window windowArgs
}

// windowArgs is the window half of a query payload: the explicit bounds, the horizon and
// whether the caller named the horizon at all (a 0 day horizon means "not sent").
type windowArgs struct {
	from        *time.Time
	to          *time.Time
	horizonDays int
	horizonSet  bool
}

// resolve produces the window the handler runs on: the requested bounds, or a bounded
// horizon from now. It is the only place this surface reads the clock.
func (w windowArgs) resolve(now time.Time) (time.Time, time.Time) {
	from := now.UTC()
	if w.from != nil {
		from = w.from.UTC()
	}

	days := w.horizonDays
	if days == 0 {
		days = defaultAvailabilityHorizonDays
	}
	to := from.Add(time.Duration(days) * 24 * time.Hour)
	if w.to != nil {
		to = w.to.UTC()
	}
	return from, to
}

// validate refuses two explicit windows at once. Two cannot both be honoured, and silently
// picking one would answer a question the caller did not ask (the same rule the staff/area
// pair follows).
func (w windowArgs) validate() error {
	if w.horizonSet && w.to != nil {
		return invalidArguments("indicá 'to' o 'horizon_days', no los dos: elegí una sola forma de acotar la ventana.")
	}
	return nil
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
			args.window.from = &instant
		case argTo:
			instant, err := decodeInstant(value, argTo)
			if err != nil {
				return availabilityArgs{}, err
			}
			args.window.to = &instant
		case argHorizonDays:
			horizon, err := decodeHorizonDays(value)
			if err != nil {
				return availabilityArgs{}, err
			}
			args.window.horizonDays = horizon
			args.window.horizonSet = true
		default:
			return availabilityArgs{}, invalidArguments(getAvailabilityToolName + " no acepta parámetros adicionales.")
		}
	}

	if _, present := arguments[argKind]; !present {
		return availabilityArgs{}, invalidArguments("get_availability requiere la clase del turno (kind).")
	}
	if err := args.window.validate(); err != nil {
		return availabilityArgs{}, err
	}
	return args, nil
}

// decodeAgendaArgs validates the list_agenda arguments.
//
// Every key is optional: no filter means "the agenda my role can read", and no window means
// the default horizon from now. What is NOT optional is the vocabulary — an undeclared key
// (a role, a state, an owner flag) is refused, never ignored, and the window cannot be
// bounded twice at once.
func decodeAgendaArgs(raw json.RawMessage) (agendaQueryArgs, error) {
	arguments, err := argumentObject(raw, listAgendaToolName)
	if err != nil {
		return agendaQueryArgs{}, err
	}

	var args agendaQueryArgs
	for key, value := range arguments {
		switch key {
		case argClientID:
			if args.query.ClientID, err = decodeText(value, argClientID); err != nil {
				return agendaQueryArgs{}, err
			}
		case argStaffID:
			if args.query.StaffID, err = decodeText(value, argStaffID); err != nil {
				return agendaQueryArgs{}, err
			}
		case argFrom:
			instant, err := decodeInstant(value, argFrom)
			if err != nil {
				return agendaQueryArgs{}, err
			}
			args.window.from = &instant
		case argTo:
			instant, err := decodeInstant(value, argTo)
			if err != nil {
				return agendaQueryArgs{}, err
			}
			args.window.to = &instant
		case argHorizonDays:
			horizon, err := decodeHorizonDays(value)
			if err != nil {
				return agendaQueryArgs{}, err
			}
			args.window.horizonDays = horizon
			args.window.horizonSet = true
		default:
			return agendaQueryArgs{}, invalidArguments(listAgendaToolName + " no acepta parámetros adicionales.")
		}
	}

	if err := args.window.validate(); err != nil {
		return agendaQueryArgs{}, err
	}
	return args, nil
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
			notes, err := decodeText(value, argNotes)
			if err != nil {
				return usecase.BookingRequest{}, err
			}
			if utf8.RuneCountInString(notes) > maxBookingNotesLength {
				return usecase.BookingRequest{}, invalidArguments(fmt.Sprintf(
					"notes no puede superar los %d caracteres.", maxBookingNotesLength))
			}
			request.Notes = notes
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

	// BookingAgenda is the agenda read (list_agenda).
	BookingAgenda interface {
		ListAgenda(ctx context.Context, caller auth.Caller, query usecase.AgendaQuery) (usecase.AgendaResult, error)
	}
)

// BookingDependencies are the five RF10 ports, wired as a whole.
type BookingDependencies struct {
	// Availability backs get_availability.
	Availability BookingAvailability

	// Create backs create_booking.
	Create BookingCreate

	// Cancel backs cancel_booking.
	Cancel BookingCancel

	// Reschedule backs reschedule_booking.
	Reschedule BookingReschedule

	// Agenda backs list_agenda.
	Agenda BookingAgenda
}

// errBookingsPartiallyWired is the construction refusal of a partial booking surface: a
// caller that could search availability but never book, or book but never cancel, would
// announce a surface the composition root never intended, and the gap would only surface
// per request.
var errBookingsPartiallyWired = errors.New(
	"transporte MCP: las reservas se declaran completas: se requieren la disponibilidad, el alta, la cancelación, la reprogramación y la agenda")

// newBookingTools builds the RF10 tools from their ports. A nil BookingDependencies means
// the composition root did not wire the booking surface, which is a construction fact (no
// tools) and not an authorization rule.
func newBookingTools(deps *BookingDependencies) ([]Tool, error) {
	if deps == nil {
		return nil, nil
	}
	if deps.Availability == nil || deps.Create == nil || deps.Cancel == nil || deps.Reschedule == nil || deps.Agenda == nil {
		return nil, errBookingsPartiallyWired
	}
	return []Tool{
		bookingAvailabilityTool(deps.Availability),
		bookingCreateTool(deps.Create),
		bookingCancelTool(deps.Cancel),
		bookingRescheduleTool(deps.Reschedule),
		bookingAgendaTool(deps.Agenda),
	}, nil
}

// --- T5: the schedule administration surface -------------------------------

// This half of the file declares the four tools the business's team uses to configure the
// hours an appointment can be booked into (RF10: "staff con is_bookable tiene horarios
// semanales, excepciones y buffer_min opcional").
//
// # Who may call what
//
// Owner and admin, and nobody else — the FIRST barrier of the double RBAC (the use case
// re-asserts it). A staff member reading its own agenda is RF10's rule; a staff member
// EDITING its own hours is the explicit non-goal of this slice, so the tool is not
// announced to it and a call is refused before any handler runs.
//
// # The whole payload on the wire
//
// `set_staff_schedule` takes the WHOLE week, the way `save_workflow_config` takes the whole
// config: a partial save would be availability the business never declared. The schema
// declares the bounds (weekday 0..6, minutes 0..1440, at most 50 windows) and the use case
// decides meaning — a window inside its day, no two windows of one weekday overlapping or
// touching, and a buffer that still leaves room for a slot.

const (
	// setStaffScheduleToolName is the weekly-hours write ("horarios semanales").
	setStaffScheduleToolName = "set_staff_schedule"

	// addHoursExceptionToolName is the exception write, in both directions ("bloqueos" and
	// "ventanas extra").
	addHoursExceptionToolName = "add_hours_exception"

	// removeHoursExceptionToolName is the exception removal ("sacá el bloqueo del 25").
	removeHoursExceptionToolName = "remove_hours_exception"

	// listStaffScheduleToolName is the calendar read: the week, the exceptions and the
	// buffer of one staff member.
	listStaffScheduleToolName = "list_staff_schedule"
)

// The argument names of the four administration tools, shared by the schemas and the
// decoders so a rename cannot desynchronize them.
const (
	argWindows     = "windows"
	argWeekday     = "weekday"
	argStartMin    = "start_min"
	argEndMin      = "end_min"
	argBufferMin   = "buffer_min"
	argStartDate   = "start_date"
	argEndDate     = "end_date"
	argExceptionID = "exception_id"
)

// maxScheduleWindows bounds one weekly save. A week has seven days and a business that
// declares more than 50 windows in it is describing something other than a weekly schedule
// (shifts, one per hour), which the tool does not model.
const maxScheduleWindows = 50

// The administration wire schemas.
//
// additionalProperties is false everywhere, for the same reason as in every other tool: an
// unknown key is a second contract smuggled into the call (a "role", an "is_bookable") and
// is refused, never ignored. The minute bounds mirror the domain's 0..1440
// (domain.MinutesPerDay) and the weekday bound mirrors 0 = domingo … 6 = sábado.
var (
	setStaffScheduleInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "staff_id": {
      "type": "string",
      "description": "Cuenta del staff agendable cuyos horarios se reemplazan, tal como la devuelve el directorio."
    },
    "windows": {
      "type": "array",
      "maxItems": 50,
      "description": "El horario semanal COMPLETO: lo que no esté en esta lista se borra. Una ventana es un rango continuo dentro de un día; días distintos son ventanas distintas.",
      "items": {
        "type": "object",
        "properties": {
          "weekday": {"type": "integer", "minimum": 0, "maximum": 6, "description": "Día de la semana: 0 = domingo, 1 = lunes, … 6 = sábado."},
          "start_min": {"type": "integer", "minimum": 0, "maximum": 1439, "description": "Inicio en minutos desde la medianoche (9:00 = 540)."},
          "end_min": {"type": "integer", "minimum": 1, "maximum": 1440, "description": "Fin exclusivo en minutos desde la medianoche (13:00 = 780; 24:00 = 1440)."}
        },
        "required": ["weekday", "start_min", "end_min"],
        "additionalProperties": false
      }
    },
    "buffer_min": {
      "type": ["integer", "null"],
      "minimum": 0,
      "maximum": 1440,
      "description": "Buffer entre turnos, en minutos (traslado o preparación). Omitilo para no cambiarlo. Debe dejar lugar a por lo menos un turno de la clase más corta configurada."
    }
  },
  "required": ["staff_id", "windows"],
  "additionalProperties": false
}`)

	addHoursExceptionInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "staff_id": {
      "type": "string",
      "description": "Cuenta del staff agendable a la que pertenece la excepción."
    },
    "kind": {
      "type": "string",
      "enum": ["bloqueo", "extra"],
      "description": "Dirección de la excepción, SIEMPRE explícita: bloqueo cierra un rango que el horario semanal abría (vacaciones, feriado) y extra abre un rango que el semanal no cubría (un sábado especial). Ante solapamiento gana el bloqueo."
    },
    "start_date": {
      "type": "string",
      "description": "Primer día de la excepción, en formato YYYY-MM-DD."
    },
    "end_date": {
      "type": "string",
      "description": "Último día de la excepción, inclusive, en formato YYYY-MM-DD. Para un solo día, repetí la fecha."
    },
    "start_min": {
      "type": ["integer", "null"],
      "minimum": 0,
      "maximum": 1439,
      "description": "Inicio de la ventana, en minutos desde la medianoche. Omitelo junto con end_min solo si la excepción es un bloqueo de día completo."
    },
    "end_min": {
      "type": ["integer", "null"],
      "minimum": 1,
      "maximum": 1440,
      "description": "Fin exclusivo de la ventana, en minutos desde la medianoche."
    }
  },
  "required": ["staff_id", "kind", "start_date", "end_date"],
  "additionalProperties": false
}`)

	removeHoursExceptionInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "staff_id": {
      "type": "string",
      "description": "Cuenta del staff agendable dueña de la excepción."
    },
    "exception_id": {
      "type": "string",
      "description": "Identificador de la excepción a eliminar, tal como lo devolvió add_hours_exception o list_staff_schedule."
    }
  },
  "required": ["staff_id", "exception_id"],
  "additionalProperties": false
}`)

	listStaffScheduleInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "staff_id": {
      "type": "string",
      "description": "Cuenta del staff agendable cuyo calendario se quiere leer."
    }
  },
  "required": ["staff_id"],
  "additionalProperties": false
}`)

	// scheduleWindowProperties is the property block of ONE weekly window on the wire,
	// shared by the calendar read and the calendar write answer, so the two shapes cannot
	// drift into two vocabularies for the same window.
	scheduleWindowProperties = `    "weekday": {"type": "integer", "description": "Día de la semana: 0 = domingo … 6 = sábado."},
    "start_min": {"type": "integer", "description": "Inicio en minutos desde la medianoche (9:00 = 540)."},
    "end_min": {"type": "integer", "description": "Fin exclusivo en minutos desde la medianoche (13:00 = 780; 24:00 = 1440)."}`

	// hoursExceptionProperties is the property block of ONE exception on the wire.
	hoursExceptionProperties = `    "id": {"type": "string", "description": "Identificador de la excepción."},
    "kind": {"type": "string", "enum": ["bloqueo", "extra"], "description": "bloqueo cierra un rango; extra lo abre."},
    "start_date": {"type": "string", "description": "Primer día de la excepción (YYYY-MM-DD)."},
    "end_date": {"type": "string", "description": "Último día, inclusive (YYYY-MM-DD)."},
    "start_min": {"type": ["integer", "null"], "description": "Inicio de la ventana en minutos desde la medianoche, o null si el bloqueo cubre el día completo."},
    "end_min": {"type": ["integer", "null"], "description": "Fin exclusivo de la ventana en minutos desde la medianoche, o null si el bloqueo cubre el día completo."}`

	staffScheduleOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "staff_id": {"type": "string", "description": "Cuenta del staff agendable."},
    "buffer_min": {"type": "integer", "description": "Buffer entre turnos en minutos (0 si no hay ninguno configurado)."},
    "windows": {
      "type": "array",
      "description": "Horario semanal, ordenado por día y hora de inicio.",
      "items": {
        "type": "object",
        "properties": {
` + scheduleWindowProperties + `
        },
        "required": ["weekday", "start_min", "end_min"]
      }
    },
    "exceptions": {
      "type": "array",
      "description": "Excepciones en ambas direcciones, ordenadas por fecha de inicio.",
      "items": {
        "type": "object",
        "properties": {
` + hoursExceptionProperties + `
        },
        "required": ["id", "kind", "start_date", "end_date", "start_min", "end_min"]
      }
    }
  },
  "required": ["staff_id", "buffer_min", "windows", "exceptions"]
}`)

	hoursExceptionOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
` + hoursExceptionProperties + `
  },
  "required": ["id", "kind", "start_date", "end_date", "start_min", "end_min"]
}`)

	removedHoursExceptionOutputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "exception_id": {"type": "string", "description": "Identificador de la excepción eliminada."}
  },
  "required": ["exception_id"]
}`)
)

// scheduleWindowOutput is the wire carrier of one weekly window.
type scheduleWindowOutput struct {
	Weekday  int `json:"weekday"`
	StartMin int `json:"start_min"`
	EndMin   int `json:"end_min"`
}

// hoursExceptionOutput is the wire carrier of one availability exception. The minute pair
// travels as a nullable pair on purpose: both null means the whole day, and turning that
// into 0..1440 would say the same thing in a shape the caller has to guess.
type hoursExceptionOutput struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
	StartMin  *int   `json:"start_min"`
	EndMin    *int   `json:"end_min"`
}

// staffScheduleOutput is the wire carrier of a staff member's whole calendar.
type staffScheduleOutput struct {
	StaffID    string                 `json:"staff_id"`
	BufferMin  int                    `json:"buffer_min"`
	Windows    []scheduleWindowOutput `json:"windows"`
	Exceptions []hoursExceptionOutput `json:"exceptions"`
}

// removedHoursExceptionOutput is the wire carrier of the removal.
type removedHoursExceptionOutput struct {
	ExceptionID string `json:"exception_id"`
}

// newStaffScheduleOutput carries the calendar to the wire. Both collections are emitted as
// empty arrays instead of null: an empty week is the honest answer, and one shape of
// "nothing" is what the agent can handle.
func newStaffScheduleOutput(schedule usecase.StaffSchedule) staffScheduleOutput {
	output := staffScheduleOutput{
		StaffID:    schedule.StaffID,
		BufferMin:  schedule.BufferMin,
		Windows:    make([]scheduleWindowOutput, 0, len(schedule.Entries)),
		Exceptions: make([]hoursExceptionOutput, 0, len(schedule.Exceptions)),
	}
	for _, entry := range schedule.Entries {
		output.Windows = append(output.Windows, scheduleWindowOutput{
			Weekday: entry.Weekday, StartMin: entry.StartMin, EndMin: entry.EndMin,
		})
	}
	for _, exception := range schedule.Exceptions {
		output.Exceptions = append(output.Exceptions, newHoursExceptionOutput(exception))
	}
	return output
}

// newHoursExceptionOutput carries one exception to the wire.
func newHoursExceptionOutput(exception domain.HoursException) hoursExceptionOutput {
	return hoursExceptionOutput{
		ID:        exception.ID,
		Kind:      string(exception.Kind),
		StartDate: exception.StartDate,
		EndDate:   exception.EndDate,
		StartMin:  exception.StartMin,
		EndMin:    exception.EndMin,
	}
}

// scheduleAdminAccess is the access declaration of the four administration tools: the two
// roles that manage the business's configuration, and nobody else. The staff member that
// works the agenda is deliberately absent — see the section comment.
func scheduleAdminAccess() Access {
	return Access{Roles: []auth.Role{auth.RoleOwner, auth.RoleAdmin}}
}

// scheduleSetTool declares the weekly-hours write.
func scheduleSetTool(set ScheduleSet) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: setStaffScheduleToolName,
			Description: "Reemplaza el horario semanal completo de un staff agendable y, si se envía, su buffer entre turnos. " +
				"Lo que no esté en la lista de ventanas se borra: mandá la semana entera. " +
				"Se valida el payload completo antes de escribir, así que un horario inválido no cambia nada.",
			InputSchema:  setStaffScheduleInputSchema,
			OutputSchema: staffScheduleOutputSchema,
		},
		Access: scheduleAdminAccess(),
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, setStaffScheduleToolName)
			if err != nil {
				return nil, err
			}
			request, err := decodeSetScheduleArgs(rawArguments(req))
			if err != nil {
				return nil, err
			}
			schedule, err := set.SetSchedule(ctx, caller, request)
			if err != nil {
				return nil, err
			}
			return encodedResult(newStaffScheduleOutput(schedule))
		},
	}
}

// scheduleExceptionAddTool declares the exception write.
func scheduleExceptionAddTool(add ScheduleExceptionAdd) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: addHoursExceptionToolName,
			Description: "Agrega una excepción de horario a un staff agendable, con su dirección explícita: " +
				"bloqueo cierra un rango que el horario semanal abría (vacaciones, feriado) y extra abre un rango que no cubría (un sábado especial). " +
				"Ante solapamiento, el bloqueo gana.",
			InputSchema:  addHoursExceptionInputSchema,
			OutputSchema: hoursExceptionOutputSchema,
		},
		Access: scheduleAdminAccess(),
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, addHoursExceptionToolName)
			if err != nil {
				return nil, err
			}
			request, err := decodeAddExceptionArgs(rawArguments(req))
			if err != nil {
				return nil, err
			}
			stored, err := add.AddException(ctx, caller, request)
			if err != nil {
				return nil, err
			}
			return encodedResult(newHoursExceptionOutput(stored))
		},
	}
}

// scheduleExceptionRemoveTool declares the exception removal.
func scheduleExceptionRemoveTool(remove ScheduleExceptionRemove) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: removeHoursExceptionToolName,
			Description: "Elimina una excepción de horario de un staff agendable. " +
				"El staff y la excepción viajan juntos: un identificador de otro staff no se puede borrar nombrándolo.",
			InputSchema:  removeHoursExceptionInputSchema,
			OutputSchema: removedHoursExceptionOutputSchema,
		},
		Access: scheduleAdminAccess(),
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, removeHoursExceptionToolName)
			if err != nil {
				return nil, err
			}
			request, err := decodeRemoveExceptionArgs(rawArguments(req))
			if err != nil {
				return nil, err
			}
			if err := remove.RemoveException(ctx, caller, request.StaffID, request.ExceptionID); err != nil {
				return nil, err
			}
			return encodedResult(removedHoursExceptionOutput{ExceptionID: request.ExceptionID})
		},
	}
}

// scheduleListTool declares the calendar read.
func scheduleListTool(list ScheduleView) Tool {
	return Tool{
		Definition: &gomcp.Tool{
			Name: listStaffScheduleToolName,
			Description: "Devuelve el calendario de un staff agendable: sus ventanas semanales, sus excepciones en ambas direcciones y su buffer entre turnos. " +
				"Las ventanas viajan como día de la semana (0 = domingo) y minutos desde la medianoche; las excepciones, con sus fechas y su dirección.",
			InputSchema:  listStaffScheduleInputSchema,
			OutputSchema: staffScheduleOutputSchema,
		},
		Access: scheduleAdminAccess(),
		Handler: func(ctx context.Context, req *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			caller, err := resolvedCaller(ctx, listStaffScheduleToolName)
			if err != nil {
				return nil, err
			}
			staffID, err := decodeStaffScheduleArgs(rawArguments(req))
			if err != nil {
				return nil, err
			}
			schedule, err := list.ListSchedule(ctx, caller, staffID)
			if err != nil {
				return nil, err
			}
			return encodedResult(newStaffScheduleOutput(schedule))
		},
	}
}

// decodeSetScheduleArgs validates the weekly write payload: the staff, the whole week and
// the optional buffer.
//
// The MINUTE, WEEKDAY and buffer bounds are the schema's promise and are re-enforced here —
// a bounded contract the boundary does not check is a contract the caller cannot trust
// (review R3-schema-decoder-bounds). Everything else — a window inside its day, the week's
// overlaps and the buffer's room for a slot — is the use case's and the domain's, and their
// Spanish rejections travel unchanged. Note the two buffer bounds are different rules: 1440
// passes this one (the column's own range) and is then refused by domain.ValidateBufferMin,
// which is the one that knows the configured class durations.
func decodeSetScheduleArgs(raw json.RawMessage) (usecase.SetScheduleRequest, error) {
	arguments, err := argumentObject(raw, setStaffScheduleToolName)
	if err != nil {
		return usecase.SetScheduleRequest{}, err
	}

	var request usecase.SetScheduleRequest
	for key, value := range arguments {
		switch key {
		case argStaffID:
			if request.StaffID, err = decodeText(value, argStaffID); err != nil {
				return usecase.SetScheduleRequest{}, err
			}
		case argWindows:
			if request.Entries, err = decodeScheduleWindows(value); err != nil {
				return usecase.SetScheduleRequest{}, err
			}
		case argBufferMin:
			if request.BufferMin, err = decodeOptionalBoundedInt(value, argBufferMin, 0, domain.MinutesPerDay); err != nil {
				return usecase.SetScheduleRequest{}, err
			}
		default:
			return usecase.SetScheduleRequest{}, invalidArguments(setStaffScheduleToolName + " no acepta parámetros adicionales.")
		}
	}

	if _, present := arguments[argStaffID]; !present {
		return usecase.SetScheduleRequest{}, invalidArguments("set_staff_schedule requiere el staff (staff_id).")
	}
	if _, present := arguments[argWindows]; !present {
		return usecase.SetScheduleRequest{}, invalidArguments(
			"set_staff_schedule requiere la semana completa (windows); una lista vacía borra el horario del staff.")
	}
	return request, nil
}

// decodeScheduleWindows decodes the weekly array and enforces the bounds the schema
// declares: weekday 0..6, start 0..1439 and end 1..1440, three required fields and no
// undeclared one.
func decodeScheduleWindows(raw json.RawMessage) ([]domain.ScheduleEntry, error) {
	items, err := decodeArgumentArray(raw, argWindows, maxScheduleWindows)
	if err != nil {
		return nil, err
	}

	entries := make([]domain.ScheduleEntry, 0, len(items))
	for _, item := range items {
		var entry domain.ScheduleEntry
		var hasStart, hasEnd bool
		for key, value := range item {
			switch key {
			case argWeekday:
				weekday, err := decodeBoundedInt(value, argWeekday, domain.WeekdaySunday, domain.WeekdaySaturday)
				if err != nil {
					return nil, err
				}
				entry.Weekday = weekday
			case argStartMin:
				startMin, err := decodeBoundedInt(value, argStartMin, 0, domain.MinutesPerDay-1)
				if err != nil {
					return nil, err
				}
				entry.StartMin = startMin
				hasStart = true
			case argEndMin:
				endMin, err := decodeBoundedInt(value, argEndMin, 1, domain.MinutesPerDay)
				if err != nil {
					return nil, err
				}
				entry.EndMin = endMin
				hasEnd = true
			default:
				return nil, invalidArguments("cada ventana de " + argWindows + " admite weekday, start_min y end_min.")
			}
		}
		if _, present := item[argWeekday]; !present {
			return nil, invalidArguments("cada ventana de " + argWindows + " requiere weekday.")
		}
		if !hasStart || !hasEnd {
			return nil, invalidArguments("cada ventana de " + argWindows + " requiere start_min y end_min.")
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// decodeAddExceptionArgs validates the exception payload. The KIND is decoded as text and
// validated by the domain, which owns the vocabulary and phrases its rejection — the same
// shape decodeKind follows for the appointment class.
func decodeAddExceptionArgs(raw json.RawMessage) (usecase.AddExceptionRequest, error) {
	arguments, err := argumentObject(raw, addHoursExceptionToolName)
	if err != nil {
		return usecase.AddExceptionRequest{}, err
	}

	var request usecase.AddExceptionRequest
	for key, value := range arguments {
		switch key {
		case argStaffID:
			if request.StaffID, err = decodeText(value, argStaffID); err != nil {
				return usecase.AddExceptionRequest{}, err
			}
		case argKind:
			kind, err := decodeText(value, argKind)
			if err != nil {
				return usecase.AddExceptionRequest{}, err
			}
			request.Kind = domain.ExceptionKind(kind)
		case argStartDate:
			if request.StartDate, err = decodeText(value, argStartDate); err != nil {
				return usecase.AddExceptionRequest{}, err
			}
		case argEndDate:
			if request.EndDate, err = decodeText(value, argEndDate); err != nil {
				return usecase.AddExceptionRequest{}, err
			}
		case argStartMin:
			if request.StartMin, err = decodeOptionalBoundedInt(value, argStartMin, 0, domain.MinutesPerDay-1); err != nil {
				return usecase.AddExceptionRequest{}, err
			}
		case argEndMin:
			if request.EndMin, err = decodeOptionalBoundedInt(value, argEndMin, 1, domain.MinutesPerDay); err != nil {
				return usecase.AddExceptionRequest{}, err
			}
		default:
			return usecase.AddExceptionRequest{}, invalidArguments(addHoursExceptionToolName + " no acepta parámetros adicionales.")
		}
	}

	for _, required := range []string{argStaffID, argKind, argStartDate, argEndDate} {
		if _, present := arguments[required]; !present {
			return usecase.AddExceptionRequest{}, invalidArguments(
				addHoursExceptionToolName + " requiere staff_id, kind, start_date y end_date.")
		}
	}
	return request, nil
}

// removeExceptionRequest is the decoded removal payload: both halves travel, because the
// account is part of the delete's guard.
type removeExceptionRequest struct {
	StaffID     string
	ExceptionID string
}

// decodeRemoveExceptionArgs validates the removal payload.
func decodeRemoveExceptionArgs(raw json.RawMessage) (removeExceptionRequest, error) {
	arguments, err := argumentObject(raw, removeHoursExceptionToolName)
	if err != nil {
		return removeExceptionRequest{}, err
	}

	var request removeExceptionRequest
	for key, value := range arguments {
		switch key {
		case argStaffID:
			if request.StaffID, err = decodeText(value, argStaffID); err != nil {
				return removeExceptionRequest{}, err
			}
		case argExceptionID:
			if request.ExceptionID, err = decodeText(value, argExceptionID); err != nil {
				return removeExceptionRequest{}, err
			}
		default:
			return removeExceptionRequest{}, invalidArguments(removeHoursExceptionToolName + " no acepta parámetros adicionales.")
		}
	}
	if _, present := arguments[argStaffID]; !present {
		return removeExceptionRequest{}, invalidArguments("remove_hours_exception requiere el staff (staff_id).")
	}
	if _, present := arguments[argExceptionID]; !present {
		return removeExceptionRequest{}, invalidArguments("remove_hours_exception requiere la excepción (exception_id).")
	}
	return request, nil
}

// decodeStaffScheduleArgs validates the single staff argument of the calendar read.
func decodeStaffScheduleArgs(raw json.RawMessage) (string, error) {
	arguments, err := argumentObject(raw, listStaffScheduleToolName)
	if err != nil {
		return "", err
	}

	var staffID string
	for key, value := range arguments {
		if key != argStaffID {
			return "", invalidArguments(listStaffScheduleToolName + " no acepta parámetros adicionales.")
		}
		if staffID, err = decodeText(value, argStaffID); err != nil {
			return "", err
		}
	}
	if _, present := arguments[argStaffID]; !present {
		return "", invalidArguments("list_staff_schedule requiere el staff (staff_id).")
	}
	return staffID, nil
}

// decodeBoundedInt reads one integer argument and enforces its declared window. It decodes
// into a Go integer instead of json.Number, so a quoted "540" is refused instead of silently
// parsed.
func decodeBoundedInt(raw json.RawMessage, label string, min, max int) (int, error) {
	if isNull(raw) {
		return 0, invalidArguments(label + " debe ser un número entero.")
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, invalidArguments(label + " debe ser un número entero.")
	}
	if value < min || value > max {
		return 0, invalidArguments(fmt.Sprintf("%s debe estar entre %d y %d.", label, min, max))
	}
	return value, nil
}

// decodeOptionalBoundedInt reads an optional integer argument (null and absent are the same
// state for the exception window) and enforces its declared window.
func decodeOptionalBoundedInt(raw json.RawMessage, label string, min, max int) (*int, error) {
	if isNull(raw) {
		return nil, nil
	}
	value, err := decodeBoundedInt(raw, label, min, max)
	if err != nil {
		return nil, err
	}
	return &value, nil
}

// The schedule administration use case ports (satisfied by *usecase.ScheduleAdmin).
type (
	// ScheduleSet is the weekly write (set_staff_schedule).
	ScheduleSet interface {
		SetSchedule(ctx context.Context, caller auth.Caller, request usecase.SetScheduleRequest) (usecase.StaffSchedule, error)
	}

	// ScheduleExceptionAdd is the exception write (add_hours_exception).
	ScheduleExceptionAdd interface {
		AddException(ctx context.Context, caller auth.Caller, request usecase.AddExceptionRequest) (domain.HoursException, error)
	}

	// ScheduleExceptionRemove is the exception removal (remove_hours_exception).
	ScheduleExceptionRemove interface {
		RemoveException(ctx context.Context, caller auth.Caller, staffID, exceptionID string) error
	}

	// ScheduleView is the calendar read (list_staff_schedule).
	ScheduleView interface {
		ListSchedule(ctx context.Context, caller auth.Caller, staffID string) (usecase.StaffSchedule, error)
	}
)

// ScheduleAdminDependencies are the four schedule administration ports, wired as a whole.
//
// It is a SET and not four independent tools for the reason the booking dependencies are one:
// a surface that could replace a week but never read it back, or add an exception it can
// never remove, would announce a tool set the composition root never intended.
type ScheduleAdminDependencies struct {
	// Set backs set_staff_schedule.
	Set ScheduleSet

	// AddException backs add_hours_exception.
	AddException ScheduleExceptionAdd

	// RemoveException backs remove_hours_exception.
	RemoveException ScheduleExceptionRemove

	// List backs list_staff_schedule.
	List ScheduleView
}

// errScheduleAdminPartiallyWired is the construction refusal of a partial administration
// surface.
var errScheduleAdminPartiallyWired = errors.New(
	"transporte MCP: la administración de horarios se declara completa: se requieren el horario semanal, las excepciones en ambos sentidos y la lectura del calendario")

// newScheduleAdminTools builds the four administration tools from their ports. A nil
// ScheduleAdminDependencies means the composition root did not wire this surface, which is a
// construction fact (no tools) and not an authorization rule.
func newScheduleAdminTools(deps *ScheduleAdminDependencies) ([]Tool, error) {
	if deps == nil {
		return nil, nil
	}
	if deps.Set == nil || deps.AddException == nil || deps.RemoveException == nil || deps.List == nil {
		return nil, errScheduleAdminPartiallyWired
	}
	return []Tool{
		scheduleSetTool(deps.Set),
		scheduleExceptionAddTool(deps.AddException),
		scheduleExceptionRemoveTool(deps.RemoveException),
		scheduleListTool(deps.List),
	}, nil
}
