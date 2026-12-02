package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Booking is one appointment between a client and a bookable staff account
// (PRD §3.7 `bookings`, RF10).
//
// It is a domain entity: internal identifiers, no wire tags, no SQL, and one
// Validate that states every rule the product refuses to guess. The class of the
// appointment is a closed vocabulary (RF10: "servicio", "domicilio", "delivery"),
// and the address rule is what distinguishes them: a domicilio and a delivery
// happen at the client's place, so they carry the address the staff has to
// travel to, while a service happens at the business and must NOT carry one.
//
// What this entity does NOT decide: the duration of the window (it is resolved
// from the class default or the item's override — EffectiveDuration), whether the
// window is free (the no-overbooking rule of T3, which needs the stored
// bookings), and whether the staff is bookable at all (a configuration fact).
type Booking struct {
	// ID is the internal UUID primary key. The application layer generates it
	// (the same convention tickets and alerts follow) and the schema enforces its
	// shape; Validate does not restate the column's contract.
	ID string

	// ClientID is the internal UUID of the client the appointment is for, and
	// AccountID the internal UUID of the bookable staff it is with. Both are
	// required: an appointment nobody is for, or nobody is with, is not an
	// appointment.
	ClientID  string
	AccountID string

	// Kind is the class of appointment (RF10). It decides the address rule and
	// which profile default applies.
	Kind BookingKind

	// StartsAt and EndsAt are the window of the appointment as ISO-8601 UTC
	// instants (the schema's format: millisecond precision, trailing Z). UTC is
	// enforced, not normalized: the overlap query compares the stored text, so
	// lexicographic order has to equal chronological order.
	StartsAt string
	EndsAt   string

	// State is the lifecycle state (RF10). A booking being created is
	// BookingStateActive — the schema default — and a reschedule supersedes the
	// row into BookingStateRescheduled instead of mutating it into a second
	// active appointment.
	State BookingState

	// Address is where the staff has to go: required for a domicilio and for a
	// delivery, and empty for a service (which happens at the business).
	Address string

	// Lat and Lng are the coordinates FROZEN from a location the client shared
	// over WhatsApp (RF10: "la live location nunca se almacena"). They travel as
	// a pair and only together with an address.
	Lat *float64
	Lng *float64

	// CatalogItemID is the optional catalog item that gives the appointment its
	// context (RF10: the item sold in a delivery) and, when it carries a
	// duration_min, its duration. Empty means no context item.
	CatalogItemID string

	// Notes is free text the business attached to the appointment. It is stored
	// as written: no trimming, no interpretation (it is read by the staff, not
	// parsed).
	Notes string
}

// BookingKind is the class of an appointment (RF10, PRD §3.7 `bookings.kind`).
type BookingKind string

const (
	// KindService is a face-to-face appointment at the business premises. It has
	// no address: the client comes to the business.
	KindService BookingKind = "servicio"

	// KindOnsite is technical assistance at the client's place ("domicilio"),
	// which is why the address is mandatory and the coordinates are optional.
	KindOnsite BookingKind = "domicilio"

	// KindDelivery is the delivery of a sold item inside a business window
	// (RF10: "ventana del negocio, ítem vendido como contexto, con address").
	KindDelivery BookingKind = "delivery"
)

// Valid reports whether the kind belongs to the closed vocabulary.
func (k BookingKind) Valid() bool {
	switch k {
	case KindService, KindOnsite, KindDelivery:
		return true
	default:
		return false
	}
}

// Label returns the Spanish, user-facing name of the class, or the empty string
// for a value outside the vocabulary.
//
// It is the text Hermes and the panel render ("asistencia a domicilio", not
// "domicilio"), and the empty answer is the fail-closed half: an unknown class
// never gets an invented name in front of a client.
func (k BookingKind) Label() string {
	switch k {
	case KindService:
		return "servicio presencial"
	case KindOnsite:
		return "asistencia a domicilio"
	case KindDelivery:
		return "delivery (entrega a domicilio)"
	default:
		return ""
	}
}

// BookingState is the lifecycle state of a booking (RF10: "estado
// (activa/cancelada/reprogramada)").
type BookingState string

const (
	// BookingStateActive is the state of a booking that occupies its window. Only
	// an active booking collides with another one for the same staff.
	BookingStateActive BookingState = "activa"

	// BookingStateCancelled is the state of a booking the client or the panel
	// cancelled. Cancelling frees the window: the slot is offered again.
	BookingStateCancelled BookingState = "cancelada"

	// BookingStateRescheduled marks the row a reschedule superseded. It keeps its
	// original window as history and is never active, so it does not block the
	// new appointment that replaced it.
	BookingStateRescheduled BookingState = "reprogramada"
)

// Valid reports whether the state belongs to the closed vocabulary.
func (s BookingState) Valid() bool {
	switch s {
	case BookingStateActive, BookingStateCancelled, BookingStateRescheduled:
		return true
	default:
		return false
	}
}

// Label returns the Spanish, user-facing name of the state, or the empty string
// for a value outside the vocabulary.
func (s BookingState) Label() string {
	switch s {
	case BookingStateActive:
		return "activa"
	case BookingStateCancelled:
		return "cancelada"
	case BookingStateRescheduled:
		return "reprogramada"
	default:
		return ""
	}
}

// MaxBookingDurationMin bounds the duration of one appointment: one day, in
// minutes. A booking is a day-shaped window (the slot calculation walks one day's
// availability), so a duration longer than a day cannot be scheduled anywhere —
// it is a typo, and accepting it would silently configure an appointment no slot
// can ever hold. The bound is inclusive on both ends: 1 and 1440 are valid.
const MaxBookingDurationMin = 24 * 60

// The booking validation classes. They are the machine-readable contract a
// transport (and the F4 panel) branches on; the Spanish prose travels in the
// message.
const (
	// CodeInvalidBookingKind: the class is outside the RF10 vocabulary
	// (servicio|domicilio|delivery).
	CodeInvalidBookingKind ErrorCode = "invalid_booking_kind"

	// CodeInvalidBookingState: the state is missing or outside the RF10
	// vocabulary (activa|cancelada|reprogramada).
	CodeInvalidBookingState ErrorCode = "invalid_booking_state"

	// CodeInvalidBookingTime: the window is not two UTC instants that end after
	// they start.
	CodeInvalidBookingTime ErrorCode = "invalid_booking_time"

	// CodeInvalidBookingAddress: the address rule of the class is violated (a
	// domicilio or a delivery without one, a service with one).
	CodeInvalidBookingAddress ErrorCode = "invalid_booking_address"

	// CodeInvalidBookingCoordinates: the frozen coordinates are unpaired or out
	// of range, or they arrived without an address to belong to.
	CodeInvalidBookingCoordinates ErrorCode = "invalid_booking_coordinates"

	// CodeInvalidBookingReference: a required reference (the client, the staff)
	// is missing, or the optional context item was given a value that cannot be
	// one.
	CodeInvalidBookingReference ErrorCode = "invalid_booking_reference"

	// CodeBookingDurationNotConfigured: the class of the appointment has no
	// default duration configured in the business profile, so the booking cannot
	// be sized (fail-closed instead of a zero-minute appointment).
	CodeBookingDurationNotConfigured ErrorCode = "booking_duration_not_configured"

	// CodeInvalidBookingDuration: a duration (the class default or the item's
	// override) is outside 1..MaxBookingDurationMin.
	CodeInvalidBookingDuration ErrorCode = "invalid_booking_duration"
)

// ErrBookingOverlap reports that the requested window collides with an active
// booking of the same staff account (RF10: "dos reservas activas no pueden
// solaparse para el mismo staff agendable").
//
// It is a plain sentinel, like ErrAreaNameAmbiguous: the persistence adapter
// reports the collision it found inside its transaction, and the use case phrases
// the Spanish rejection the client reads. The collision is a race, not a rule a
// caller can pre-check, which is why the verdict comes from the write.
var ErrBookingOverlap = errors.New("la franja ya está ocupada por otra reserva activa del mismo staff agendable")

// Validate checks the booking against the invariants of RF10 and rejects it with
// a semantic error if any rule is violated.
//
// Rules run in a fixed order (references, class and state, window, place) so the
// first rejection is deterministic — the same shape the workflow config uses.
// The validation is pure: nothing is persisted, and the Spanish message names the
// offending part so the caller (Hermes, the panel) can fix it.
func (b Booking) Validate() error {
	if err := b.validateReferences(); err != nil {
		return err
	}
	if err := b.validateKindAndState(); err != nil {
		return err
	}
	if err := b.validateWindow(); err != nil {
		return err
	}
	return b.validatePlace()
}

// validateReferences enforces the required and optional references.
func (b Booking) validateReferences() error {
	if strings.TrimSpace(b.ClientID) == "" {
		return NewSemanticError(CodeInvalidBookingReference,
			"la reserva debe indicar el cliente.")
	}
	if strings.TrimSpace(b.AccountID) == "" {
		return NewSemanticError(CodeInvalidBookingReference,
			"la reserva debe indicar el staff que la atiende.")
	}
	// The context item is optional, but a value that is only spaces is a caller
	// bug that would reach the foreign key as a missing row.
	if b.CatalogItemID != "" && strings.TrimSpace(b.CatalogItemID) != b.CatalogItemID {
		return NewSemanticError(CodeInvalidBookingReference,
			"el ítem de contexto de la reserva no es válido.")
	}
	return nil
}

// validateKindAndState enforces the two closed vocabularies.
func (b Booking) validateKindAndState() error {
	if !b.Kind.Valid() {
		return NewSemanticError(CodeInvalidBookingKind, fmt.Sprintf(
			"la clase de la reserva %q no es válida: usá %q, %q o %q.",
			string(b.Kind), KindService, KindOnsite, KindDelivery))
	}
	if b.State == "" {
		return NewSemanticError(CodeInvalidBookingState,
			"la reserva debe indicar su estado: usá 'activa', 'cancelada' o 'reprogramada'.")
	}
	if !b.State.Valid() {
		return NewSemanticError(CodeInvalidBookingState, fmt.Sprintf(
			"el estado de la reserva %q no es válido: usá 'activa', 'cancelada' o 'reprogramada'.",
			string(b.State)))
	}
	return nil
}

// validateWindow enforces that the window is two UTC instants that end after
// they start.
func (b Booking) validateWindow() error {
	starts, err := parseBookingInstant(b.StartsAt)
	if err != nil {
		return NewSemanticError(CodeInvalidBookingTime,
			"el inicio de la reserva no es un instante UTC válido (formato esperado: 2026-01-31T14:00:00.000Z).")
	}
	ends, err := parseBookingInstant(b.EndsAt)
	if err != nil {
		return NewSemanticError(CodeInvalidBookingTime,
			"el fin de la reserva no es un instante UTC válido (formato esperado: 2026-01-31T14:30:00.000Z).")
	}
	if !ends.After(starts) {
		return NewSemanticError(CodeInvalidBookingTime,
			"la reserva debe terminar después de empezar.")
	}
	return nil
}

// parseBookingInstant parses one stored instant and requires UTC.
//
// The UTC requirement is not cosmetic: the overlap guard compares the stored
// text, which is only chronological if every writer normalized the zone. An
// offset other than Z is rejected rather than converted, so a caller that forgot
// to normalize learns it now instead of at the first double booking.
func parseBookingInstant(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("instante inválido: %w", err)
	}
	if parsed.Location() != time.UTC {
		return time.Time{}, errors.New("el instante no está en UTC")
	}
	return parsed, nil
}

// validatePlace enforces the address and coordinate rules of the class.
//
// The service rule is a plain "no address" rather than a trimmed one, so the
// domain and the file's CHECK (kind <> 'servicio' OR address IS NULL) agree
// exactly: a caller that sends a blank string for a service appointment is
// rejected here, with a Spanish message, instead of reaching the CHECK as an
// internal error.
func (b Booking) validatePlace() error {
	address := strings.TrimSpace(b.Address)

	if b.Kind == KindService {
		if b.Address != "" {
			return NewSemanticError(CodeInvalidBookingAddress, fmt.Sprintf(
				"un turno de %s no lleva dirección: se atiende en el negocio.",
				KindService.Label()))
		}
	} else if address == "" {
		return NewSemanticError(CodeInvalidBookingAddress, fmt.Sprintf(
			"la dirección es obligatoria para un turno de %s.", b.Kind.Label()))
	}

	return b.validateCoordinates(address != "")
}

// validateCoordinates enforces that the frozen coordinates are a valid pair and
// that they belong to an address.
func (b Booking) validateCoordinates(hasAddress bool) error {
	if b.Lat == nil && b.Lng == nil {
		return nil
	}
	if b.Lat == nil || b.Lng == nil {
		return NewSemanticError(CodeInvalidBookingCoordinates,
			"las coordenadas de la reserva deben indicarse juntas: latitud y longitud.")
	}
	if !hasAddress {
		return NewSemanticError(CodeInvalidBookingCoordinates,
			"las coordenadas de la reserva requieren una dirección.")
	}
	if outsideLatitude(*b.Lat) || outsideLongitude(*b.Lng) {
		return NewSemanticError(CodeInvalidBookingCoordinates,
			"las coordenadas de la reserva están fuera del rango válido (latitud -90..90, longitud -180..180).")
	}
	return nil
}

// outsideLatitude reports whether the latitude is outside -90..90.
func outsideLatitude(lat float64) bool { return lat < -90 || lat > 90 }

// outsideLongitude reports whether the longitude is outside -180..180.
func outsideLongitude(lng float64) bool { return lng < -180 || lng > 180 }
