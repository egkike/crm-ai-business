package usecase

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of RF10 (reservas sobre staff agendable): the
// creation, cancellation and rescheduling of appointments, the availability read behind
// them, and the agenda those appointments are read from.
//
// # What lives here and what does not
//
// The arithmetic of the slots is the domain's (domain.AvailableSlots, T2); the
// no-overbooking invariant is the adapter's, enforced inside the write (T3,
// internal/repository/bookings.go); the entity's rules are domain.Booking.Validate.
// What this layer decides is the ORCHESTRATION: who may do what (double RBAC), which
// staff is chosen for an area, which duration sizes the appointment, and what the
// client reads when the write refuses.
//
// # Double RBAC
//
// Every operation re-asserts its own authorization (AGENTS.md boundary contract 1):
// the MCP transport already filtered the tool by role, and the re-assertion is the
// independent barrier that still holds when the same use case is reached from the
// internal panel of F4. The rules are hand-written helpers (require…) rather than a
// shared auth.RequireRole call, because the matrix is not a single role: a CLIENT
// acts only on its own appointments, a STAFF member only on the agenda it works, and
// admin/owner on any of them.
//
// # The business timezone
//
// RF10's availability is wall-clock time, so the slot calculation needs the business
// timezone (domain.SlotQuery.Location). It is business DATA (business_profile.timezone,
// T4a), resolved by the composition root and carried here as a WIRING dependency
// (BookingDeps.Zone): a silent UTC would move every appointment of a business that does
// not work on UTC.
//
// A business that never configured a zone is NOT a construction failure (T4a: the server
// still serves tickets, catalog and alerts). The booking surface exists and every
// operation rejects with ONE Spanish semantic error that names the missing
// configuration — see BusinessZone and Bookings.location.
//
// # The strategy of an area request
//
// RF10: "cualquier staff agendable del área; el sistema elige por earliest-slot o
// round-robin configurado". Two strategies, one command field:
//
//   - round-robin (SelectionRoundRobin) takes the rotation-first candidate that can
//     take the requested window. The rotation is derived, not stored: the directory
//     returns the area's bookable staff ordered by who has gone longest without
//     receiving an appointment (never-booked first, ties by account id), the same
//     derived rotation the ticket queue uses.
//   - earliest-slot (SelectionEarliestSlot, the default) takes the candidate whose day
//     OPENS earliest among those that can take the requested window: the staff with
//     the widest remaining agenda, which is the natural answer to "who can take you
//     soonest". Ties fall back to the rotation order.
//
// Neither strategy ever MOVES the appointment: the requested window is the one the
// client confirmed, so a window no candidate can take is a semantic rejection, not a
// silently different hour.

// The driven ports this layer needs on top of the domain's. The F3 ports live in
// internal/domain/ports.go; the four below are the application's own questions, the
// same way TicketStore and AreaRotator are (internal/application/usecase/tickets.go):
// declared where they are consumed, implemented structurally by the adapter.

// BookingReader is the read side of the appointments the use cases need on top of
// domain.BookingStore: one row by id (the lifecycle operations authorize against it)
// and the occupancy of several staff in one query (the availability of an area).
//
// The writes stay in domain.BookingStore because the no-overbooking invariant
// belongs to the write; this port is read-only on purpose, so a caller cannot reach a
// second, unguarded INSERT through it.
type BookingReader interface {
	// BookingByID returns one stored booking, or found=false.
	BookingByID(ctx context.Context, id string) (domain.Booking, bool, error)

	// BookingsInRange returns the bookings of the given staff that intersect the
	// window, ordered by account and start instant. An empty account list answers an
	// empty slice.
	BookingsInRange(ctx context.Context, accountIDs []string, window domain.BookingRange) ([]domain.Booking, error)

	// BookingsOfBusiness returns every booking of the BUSINESS that intersects the
	// window, ordered by start instant. It is the read of an owner/admin agenda that
	// names no staff and no client: asking it one query per bookable account would be
	// the same answer with N round trips, and it would silently miss the bookings of an
	// account that stopped being bookable.
	BookingsOfBusiness(ctx context.Context, window domain.BookingRange) ([]domain.Booking, error)
}

// BookableStaffDirectory answers the two questions the booking use cases ask about
// staff (RF10: "staff con `is_bookable` tiene horarios semanales, excepciones y
// `buffer_min` opcional").
//
// It is a dedicated port instead of a method of domain.AccountDirectory because the
// question is bookability, not existence: the account directory answers "does this
// account exist?" for the area assignment, and widening it would force every
// implementer to answer an agenda question it does not have.
type BookableStaffDirectory interface {
	// BookableStaff reports the buffer between appointments of a bookable, active
	// account and found=false when the account is unknown, is not bookable or is
	// inactive.
	//
	// The buffer travels as a PAIR on purpose, because `buffer_min` is a nullable column
	// and "no buffer configured" (the NULL) is a different fact from an explicit 0: the
	// slot arithmetic reads the NULL as zero minutes of gap, and the calendar the Owner
	// reads has to keep the two apart (rider R3-staffschedule-buffer-lossy). hasBuffer is
	// that presence bit; bufferMin is 0 whenever it is false.
	BookableStaff(ctx context.Context, accountID string) (bufferMin int, hasBuffer bool, found bool, err error)

	// BookableStaffOfArea returns the bookable, active members of the area in
	// ROTATION order (never-booked first, then the one who has gone longest without
	// receiving an appointment; ties by account id).
	BookableStaffOfArea(ctx context.Context, areaID string) ([]string, error)
}

// AreaDirectory is the only thing a booking needs from the areas: resolving the name
// the conversation used to the row that owns the staff.
type AreaDirectory interface {
	// AreaByName returns the area named name (case-insensitively, the way the seeded
	// 'Ventas' is spelled in conversation) or found=false. It reports
	// domain.ErrAreaNameAmbiguous when the name matches more than one row.
	AreaByName(ctx context.Context, name string) (domain.Area, bool, error)
}

// ItemDurationReader is the only thing a booking needs from the catalog: the
// duration_min the item may carry, which OVERRIDES the class default (RF10: "el ítem
// manda si está cargado; sin él, manda la clase").
//
// It is a one-method port instead of the whole CatalogStore because that is all the
// booking reads, and the catalog's own use cases must not be reachable from here.
type ItemDurationReader interface {
	// GetCatalogItem returns one stored catalog item, or found=false.
	GetCatalogItem(ctx context.Context, id string) (dto.CatalogItemRecord, bool, error)
}

// BookingSelection is how an AREA request chooses among the area's bookable staff
// (RF10). The zero value is selectionEarliestSlot: a caller that says nothing gets
// the soonest agenda, never a rotation rule it did not ask for.
type BookingSelection string

const (
	// SelectionEarliestSlot takes the candidate whose day opens earliest among those
	// that can take the requested window.
	SelectionEarliestSlot BookingSelection = "earliest-slot"

	// SelectionRoundRobin takes the rotation-first candidate that can take the
	// requested window.
	SelectionRoundRobin BookingSelection = "round-robin"
)

// selection resolves the requested strategy, defaulting to earliest-slot and
// rejecting anything outside the vocabulary.
func (s BookingSelection) selection() (BookingSelection, error) {
	switch s {
	case "":
		return SelectionEarliestSlot, nil
	case SelectionEarliestSlot, SelectionRoundRobin:
		return s, nil
	default:
		return "", newSemanticError(CodeUnknownBookingSelection, fmt.Sprintf(
			"la forma de elegir al staff %q no es válida: usá %q o %q.",
			string(s), SelectionEarliestSlot, SelectionRoundRobin))
	}
}

// CodeBusinessTimezoneMissing: the business never configured its timezone (or the stored
// name cannot be loaded), so no appointment can be computed. It is NOT a domain code:
// the rule is not about an entity's shape but about the CONFIGURATION the whole surface
// needs, and the remedy it names (the bootstrap subcommand) belongs to the product, not
// to the appointment.
const CodeBusinessTimezoneMissing ErrorCode = "business_timezone_missing"

// CodeBookingSlotOffGrid: the requested start does not fall on any slot the staff (or the
// area's staff) offers — 10:15 when the grid runs 9:00, 9:30, 10:00, 10:30.
//
// It is declared here, next to the surface that phrases it, and NOT folded into
// CodeBookingSlotTaken (usecase/errors.go): the two are different FACTS with different
// remedies. A taken slot is occupied by an active booking — the client books another
// hour. An off-grid start is occupied by nothing at all — the client was about to invent
// an hour the business never offers, and the answer has to point at the availability read
// (rider R3-area-off-grid-false-slot-taken, T5).
const CodeBookingSlotOffGrid ErrorCode = "booking_slot_off_grid"

// BusinessZone is the business timezone as the product knows it: a CONFIGURED zone, or
// the explicit absence of one (RF10, T4a).
//
// It is a value rather than a bare *time.Location because the product must tell "the
// business works in UTC" apart from "the business never chose a zone". T4a fixed the
// startup contract: a server without a zone still starts — tickets, catalog and alerts
// have nothing to do with it — and the booking surface is what rejects, with ONE Spanish
// semantic error naming the remedy. A nil location alone could not carry that
// distinction, and a placeholder UTC would move every appointment of a business that
// does not work on UTC.
//
// The zero value is "not configured", which is the state of every business until the
// bootstrap subcommand runs.
type BusinessZone struct {
	// Location is the zone the wall-clock arithmetic is expressed in. It is nil while the
	// business has no zone configured.
	Location *time.Location

	// Configured reports that Location is the business's OWN choice. The two fields are
	// checked together at construction, so they cannot disagree.
	Configured bool
}

// BookingDeps is the wiring of the booking use cases: the three domain ports of F3 plus
// the four application ports above and the business timezone.
//
// It is one named set instead of a long positional constructor because the same eight
// dependencies serve five operations, and a missing port has to fail at construction
// (fail-closed) rather than per request.
type BookingDeps struct {
	// Bookings is the guarded write side (domain.BookingStore).
	Bookings domain.BookingStore

	// Reader is the read side of the appointments.
	Reader BookingReader

	// Schedules is the weekly availability and the exceptions (domain.ScheduleStore).
	Schedules domain.ScheduleStore

	// Profiles is the per-class durations of the business profile.
	Profiles domain.BookingProfileStore

	// Staff resolves bookable staff accounts and their buffer.
	Staff BookableStaffDirectory

	// Areas resolves the area a conversation names.
	Areas AreaDirectory

	// Clients answers whether the client an internal caller names exists.
	Clients ClientDirectory

	// Addresses reads the place a client shared over WhatsApp, which is what the
	// address pre-fill of a domicilio or a delivery completes from (RF10: "Dirección:
	// bookings.address con pre-carga opcional desde clients.default_address (+
	// coordenadas si el Cliente compartió su ubicación por WhatsApp)").
	//
	// It is REQUIRED, like every other port of this set, and the reason is the one they
	// all share: an optional reader would let a wiring mistake disable the pre-fill in
	// silence — a domicilio would simply stop inheriting the client's address and nobody
	// would see why. NewBookings refuses a nil. The pre-fill can only ADD a place the
	// client itself declared, so no wiring of this port can widen a permission or
	// weaken Booking.Validate.
	Addresses ClientAddressReader

	// Catalog reads the item that may override the class duration.
	Catalog ItemDurationReader

	// Zone is the business timezone the weekly minutes are expressed in, WITH the fact of
	// whether the business configured one (BusinessZone). An unconfigured zone is a
	// legitimate wiring: the operations reject per call with their one Spanish
	// rejection.
	Zone BusinessZone
}

// Bookings is the RF10 use case of the appointments: one method per operation, one
// port set and one RBAC family. It follows the AreaAdmin shape (one type, one
// constructor, one method per operation) because the boundary is the BOOKING SURFACE,
// not four unrelated flows.
type Bookings struct {
	deps BookingDeps
}

// NewBookings wires the use case. Every port is required: a booking surface without
// one of them could only fail per request, so it refuses to exist (fail-closed
// configuration).
func NewBookings(deps BookingDeps) (*Bookings, error) {
	if deps.Bookings == nil {
		return nil, errors.New("reservas: se requiere un BookingStore para escribir los turnos")
	}
	if deps.Reader == nil {
		return nil, errors.New("reservas: se requiere un BookingReader para leer los turnos")
	}
	if deps.Schedules == nil {
		return nil, errors.New("reservas: se requiere un ScheduleStore para el cálculo de la disponibilidad")
	}
	if deps.Profiles == nil {
		return nil, errors.New("reservas: se requiere un BookingProfileStore para resolver la duración de cada clase")
	}
	if deps.Staff == nil {
		return nil, errors.New("reservas: se requiere un BookableStaffDirectory para elegir al staff")
	}
	if deps.Areas == nil {
		return nil, errors.New("reservas: se requiere un AreaDirectory para resolver el área")
	}
	if deps.Clients == nil {
		return nil, errors.New("reservas: se requiere un ClientDirectory para verificar el cliente")
	}
	if deps.Catalog == nil {
		return nil, errors.New("reservas: se requiere un ItemDurationReader para la duración del ítem")
	}
	if deps.Addresses == nil {
		return nil, errors.New("reservas: se requiere un ClientAddressReader para la pre-carga de la dirección")
	}
	// The zone is a pair of facts, so the two halves are checked against each other: a
	// location nobody marked as configured, and a configured zone with nothing loaded,
	// are both wiring bugs. "No zone at all" (the zero value) is NOT one of them — that is
	// a business that has not configured its timezone yet, and T4a makes it a startup-safe
	// state.
	switch {
	case deps.Zone.Configured && deps.Zone.Location == nil:
		return nil, errors.New("reservas: la zona horaria del negocio está marcada como configurada pero no se cargó su ubicación")
	case !deps.Zone.Configured && deps.Zone.Location != nil:
		return nil, errors.New("reservas: se recibió una ubicación horaria que el negocio no tiene configurada")
	}
	return &Bookings{deps: deps}, nil
}

// location returns the business zone the slot arithmetic is expressed in, or the ONE
// rejection this surface gives while the business has no usable zone (T4a).
//
// It is the single place that phrases that rejection, so the five operations cannot drift
// into five different texts, and it is what keeps a nil zone away from the arithmetic:
// every public operation asks for the location before it computes anything.
func (uc *Bookings) location() (*time.Location, error) {
	if !uc.deps.Zone.Configured || uc.deps.Zone.Location == nil {
		return nil, businessTimezoneMissingError()
	}
	return uc.deps.Zone.Location, nil
}

// businessTimezoneMissingError is the Spanish rejection of a business without a usable
// zone. It names the remedy because the operator's only other signal is this answer.
func businessTimezoneMissingError() error {
	return newSemanticError(CodeBusinessTimezoneMissing,
		"el negocio no tiene configurada una zona horaria válida: ejecutá `crm-ai-business setup --timezone=<IANA>` para configurarla y volvé a intentar.")
}

// BookingRequest is the input of CreateBooking.
type BookingRequest struct {
	// ClientID is the client the appointment is for. A client caller may omit it (its
	// own identity is the answer) but never point it at somebody else; an internal
	// caller must provide it.
	ClientID string

	// Kind is the class of the appointment (servicio, domicilio, delivery).
	Kind domain.BookingKind

	// StartsAt is the requested start, an RFC 3339 instant with a zone. It is
	// normalized to the canonical stored form; the END is derived from the resolved
	// duration, never sent by the caller.
	StartsAt string

	// StaffID is the explicit bookable staff account, or empty when Area is used.
	StaffID string

	// Area is the area name the appointment is requested in (RF10: "por staff
	// específico o por área"). It must be empty when StaffID is set.
	Area string

	// Selection is how an area request chooses its staff; the zero value means
	// earliest-slot.
	Selection BookingSelection

	// Address is where the staff has to go: required for domicilio and delivery,
	// forbidden for servicio.
	Address string

	// Lat and Lng are the coordinates frozen from a location the client shared
	// (RF10: "la live location nunca se almacena").
	Lat *float64
	Lng *float64

	// CatalogItemID is the optional context item (the item of a delivery).
	CatalogItemID string

	// Notes is free text for the staff.
	Notes string
}

// RescheduleRequest is the input of RescheduleBooking: the appointment that moves and
// its new start. Everything else (client, staff, class, address, item, duration) is
// the appointment's identity and travels from the stored row.
type RescheduleRequest struct {
	// BookingID is the active booking that moves.
	BookingID string

	// StartsAt is the new start, an RFC 3339 instant with a zone.
	StartsAt string
}

// AgendaQuery is the input of ListAgenda: whose agenda, and over which window.
//
// Both filters are OPTIONAL and the role decides what they may name (agendaScope): an
// internal caller may narrow the business agenda to one staff member or one client, while
// a client and a staff member only ever read their own — naming somebody else is a
// rejection, never a silently different answer.
type AgendaQuery struct {
	// ClientID narrows the agenda to one client. Only an internal role may name it.
	ClientID string

	// StaffID narrows the agenda to one staff account. Admin/owner may name any, a staff
	// member only itself.
	StaffID string

	// From is the inclusive lower bound of the requested window. The zero value leaves the
	// window open on that side.
	From time.Time

	// To is the exclusive upper bound. The zero value leaves the window open on that side.
	To time.Time
}

// AgendaEntry is one appointment as an agenda lists it: the stored booking, the duration
// the window was sized with and the day it belongs to in the business.
type AgendaEntry struct {
	BookingRecord

	// Day is the calendar date (YYYY-MM-DD) of the start in the BUSINESS zone — the day the
	// agent says out loud, which is not the UTC date of a booking near midnight. It is the
	// reason an agenda cannot be bucketed outside the business zone.
	Day string
}

// AgendaResult is ListAgenda's answer.
type AgendaResult struct {
	// From and To are the window that was actually read, as canonical stored instants:
	// both bounds are BUSINESS-local midnights, so the caller can say "no hay nada entre X
	// e Y" without guessing which days the answer covers. An empty bound means the window
	// is open on that side.
	From string
	To   string

	// Entries are the appointments that intersect the window, ascending by start instant.
	Entries []AgendaEntry
}

// AvailabilityQuery is the input of GetAvailability.
type AvailabilityQuery struct {
	// Kind is the class being scheduled (it decides which duration applies).
	Kind domain.BookingKind

	// CatalogItemID is the optional context item whose duration overrides the class.
	CatalogItemID string

	// StaffID is the explicit bookable staff account, or empty when Area is used.
	StaffID string

	// Area is the area name to search in.
	Area string

	// Selection is how the candidates are ordered; the zero value means
	// earliest-slot.
	Selection BookingSelection

	// From is the inclusive lower bound of the searched window ("now" belongs here,
	// the domain never reads the clock) and To its exclusive upper bound.
	From time.Time
	To   time.Time
}

// StaffAvailability is what one bookable staff account can offer inside the window.
type StaffAvailability struct {
	// AccountID is the internal UUID of the staff account.
	AccountID string

	// Slots are the start instants of the appointments that fit, in canonical stored
	// form and ascending order.
	Slots []string
}

// AvailabilityResult is GetAvailability's answer.
type AvailabilityResult struct {
	// DurationMin is the duration the slots were computed with.
	DurationMin int

	// Staff is the answer per candidate, in the order the strategy produced (one entry
	// for an explicit staff request, one per bookable member of an area).
	Staff []StaffAvailability

	// NextSlot is the earliest slot across every candidate, or empty when nothing fits.
	NextSlot string

	// AccountID is the staff that owns NextSlot, or empty when there is none.
	AccountID string
}

// BookingRecord is one stored appointment as the caller reads it.
type BookingRecord struct {
	domain.Booking

	// DurationMin is the resolved duration of the window (RF10: the item's
	// duration_min when it is set, otherwise the class default).
	DurationMin int
}

// --- RBAC ------------------------------------------------------------------

// requireBookingReader re-asserts the availability read permission: every RESOLVED
// role may search availability — a client asks what fits, the staff and the owner
// read their own agenda. The zero role is refused: an anonymous sender registers
// first (RF3).
func requireBookingReader(caller auth.Caller) error {
	if caller.Role.Valid() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed,
		"tu rol no permite consultar la disponibilidad de turnos.")
}

// requireBookingCreator re-asserts the creation permission: a client books for
// itself, an internal role for the client it names. The zero role is refused.
func requireBookingCreator(caller auth.Caller) error {
	if caller.Role.Valid() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed, "tu rol no permite agendar turnos.")
}

// requireAgendaReader re-asserts the permission to read an agenda. Every RESOLVED role may
// read ONE agenda — its own — and the zero role is refused before anything else is read,
// which is the order the whole surface follows (RBAC first, configuration second, data
// third).
func requireAgendaReader(caller auth.Caller) error {
	if caller.Role.Valid() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed, "tu rol no permite consultar la agenda de turnos.")
}

// agendaScope resolves WHICH agenda the caller may read, and therefore which read the
// operation performs. It answers at most one of clientID / staffID; neither means the whole
// business.
//
// The narrowing is the whole point of RF10's "agenda legible por el propio staff": a
// client reads its own appointments, a staff member the agenda it works, and admin/owner
// the business with optional filters. Asking for an agenda that is not the caller's is a
// SEMANTIC rejection and never an empty list: an empty answer would read as "you have
// nothing" to a caller who has plenty, and it would whisper that somebody else's agenda is
// empty.
func agendaScope(caller auth.Caller, query AgendaQuery) (clientID, staffID string, err error) {
	requestedClient := strings.TrimSpace(query.ClientID)
	requestedStaff := strings.TrimSpace(query.StaffID)

	switch caller.Role {
	case auth.RoleOwner, auth.RoleAdmin:
		// Two explicit filters cannot both be honoured by one read, and silently picking
		// one would discard an argument the caller sent without ever saying so (the same
		// rule the staff/area pair follows in CreateBooking).
		if requestedClient != "" && requestedStaff != "" {
			return "", "", newSemanticError(domain.CodeInvalidBookingReference,
				"indicá el staff o el cliente, no los dos: elegí un solo filtro para la agenda.")
		}
		return requestedClient, requestedStaff, nil
	case auth.RoleStaff:
		// The staff member's agenda is its own, so naming another staff account — or
		// filtering by a client, which would answer a different question about the same
		// rows — is refused instead of quietly resolved to something else.
		if (requestedStaff != "" && requestedStaff != caller.ID) || requestedClient != "" {
			return "", "", agendaNotYoursError()
		}
		return "", caller.ID, nil
	case auth.RoleClient:
		if requestedClient != "" && requestedClient != caller.ID {
			return "", "", agendaNotYoursError()
		}
		if requestedStaff != "" {
			return "", "", agendaNotYoursError()
		}
		return caller.ID, "", nil
	}
	// Unreachable today: requireAgendaReader refused every role outside this switch. Kept as
	// the fail-closed answer for the day a role is added and this switch is not.
	return "", "", requireAgendaReader(caller)
}

// agendaNotYoursError is the ONE refusal of an agenda that is not the caller's own. It is a
// permission rejection (CodeRoleNotAllowed) because that is what it is: the caller is
// allowed to read an agenda, just not that one.
func agendaNotYoursError() error {
	return newSemanticError(CodeRoleNotAllowed, "solo podés consultar tu propia agenda.")
}

// authorizeBooking re-asserts the permission on ONE existing appointment:
//
//   - a client acts only on its own appointment;
//   - a staff member acts only on the agenda it works (its own appointments);
//   - admin and owner act on any appointment of the business.
//
// A refusal never confirms that the booking exists (the same no-oracle rule the
// ticket reads follow): the semantic answer is "no existe una reserva con ese
// identificador", so a client cannot probe somebody else's agenda.
func authorizeBooking(caller auth.Caller, booking domain.Booking) error {
	switch caller.Role {
	case auth.RoleOwner, auth.RoleAdmin:
		return nil
	case auth.RoleStaff:
		if booking.AccountID == caller.ID {
			return nil
		}
	case auth.RoleClient:
		if booking.ClientID == caller.ID {
			return nil
		}
	}
	return bookingNotFoundError()
}

// bookingNotFoundError phrases the single refusal the lifecycle operations return for
// an unknown OR unauthorized appointment.
func bookingNotFoundError() error {
	return newSemanticError(CodeBookingNotFound, "no existe una reserva con ese identificador.")
}

// --- creation --------------------------------------------------------------

// CreateBooking stores one appointment (RF10: "crear ... desde chat (cliente) o
// panel").
//
// The steps, in the order the rejections must be deterministic:
//
//  1. authorization, then the client and the class (references before semantics);
//  2. the duration — the item's duration_min overrides the class default, and the END
//     is derived from it (RF10: "el ítem manda si está cargado; sin él, manda la
//     clase");
//  3. the staff: explicit (and bookable), or chosen among the area's bookable staff
//     by the configured strategy;
//  4. the instants are NORMALIZED to the canonical stored form, the entity is
//     validated, and the guarded write decides the overlap.
//
// An explicit staff request is not re-checked against the schedule: the caller chose
// that person, and the schedule governs which slots are OFFERED. An area request does
// check it, because choosing is exactly what it asks for.
func (uc *Bookings) CreateBooking(ctx context.Context, caller auth.Caller, request BookingRequest) (BookingRecord, error) {
	if err := requireBookingCreator(caller); err != nil {
		return BookingRecord{}, err
	}
	location, err := uc.location()
	if err != nil {
		return BookingRecord{}, err
	}

	clientID, err := uc.resolveClient(ctx, caller, request.ClientID)
	if err != nil {
		return BookingRecord{}, err
	}

	durationMin, err := uc.effectiveDuration(ctx, request.Kind, request.CatalogItemID)
	if err != nil {
		return BookingRecord{}, err
	}

	startsAt, endsAt, err := bookingWindow(request.StartsAt, durationMin)
	if err != nil {
		return BookingRecord{}, err
	}

	accountID, err := uc.resolveStaff(ctx, request, startsAt, endsAt, durationMin, location)
	if err != nil {
		return BookingRecord{}, err
	}

	place, err := uc.bookingPlace(ctx, clientID, request)
	if err != nil {
		return BookingRecord{}, err
	}

	id, err := newUUID()
	if err != nil {
		return BookingRecord{}, fmt.Errorf("reservas: crear el turno: %w", err)
	}

	booking := domain.Booking{
		ID:            id,
		ClientID:      clientID,
		AccountID:     accountID,
		Kind:          request.Kind,
		StartsAt:      startsAt,
		EndsAt:        endsAt,
		State:         domain.BookingStateActive,
		Address:       place.Address,
		Lat:           place.Lat,
		Lng:           place.Lng,
		CatalogItemID: request.CatalogItemID,
		Notes:         request.Notes,
	}
	if err := booking.Validate(); err != nil {
		return BookingRecord{}, err
	}

	if err := uc.deps.Bookings.InsertBooking(ctx, booking); err != nil {
		if errors.Is(err, domain.ErrBookingOverlap) {
			return BookingRecord{}, slotTakenError()
		}
		return BookingRecord{}, fmt.Errorf("reservas: crear el turno: %w", err)
	}
	return BookingRecord{Booking: booking, DurationMin: durationMin}, nil
}

// resolveClient answers who the appointment is for.
func (uc *Bookings) resolveClient(ctx context.Context, caller auth.Caller, requested string) (string, error) {
	clientID := strings.TrimSpace(requested)

	if caller.Role == auth.RoleClient {
		if clientID != "" && clientID != caller.ID {
			return "", newSemanticError(CodeRoleNotAllowed,
				"un cliente solo puede reservar para sí mismo.")
		}
		return caller.ID, nil
	}

	if clientID == "" {
		return "", newSemanticError(domain.CodeInvalidBookingReference,
			"indicá el cliente para el que se agenda el turno.")
	}
	exists, err := uc.deps.Clients.ClientExistsByID(ctx, clientID)
	if err != nil {
		return "", fmt.Errorf("reservas: verificar el cliente: %w", err)
	}
	if !exists {
		return "", newSemanticError(domain.CodeClientNotFound,
			"no existe un cliente con ese identificador.")
	}
	return clientID, nil
}

// bookingPlace answers the place the appointment is stored with: the address and
// coordinates the request carried, or the ones the client shared when the request
// carried no address and the class happens at the client's place (RF10, T7).
//
// The rules, and the order they follow:
//
//   - An address the caller DID send always wins, and the client is not even read:
//     the pre-fill may never override what the conversation confirmed.
//   - Only 'domicilio' and 'delivery' pre-fill. A 'servicio' happens at the business,
//     and the entity forbids an address for it, so a pre-filled one would turn a
//     valid service appointment into a rejection.
//   - A client with no stored address changes nothing: the request is stored as it
//     came, and Booking.Validate keeps rejecting a domicilio without one. The
//     pre-fill only ever ADDS a fact; it cannot weaken the entity's rules.
//   - A FAILING read is neither of the above: it is an infrastructure failure, and it
//     deliberately stays one. "The client has no address" is a statement about the
//     data, and a broken read reports nothing about the data — reading it as "no stored
//     place" would answer the semantic rejection for a fact the repository never
//     confirmed, and the caller would re-ask the client forever instead of surfacing a
//     database it cannot reach. So the two outcomes are different error classes by
//     design: an empty place keeps the domain's invalid_booking_address, a failure keeps
//     an internal error (advisory R4-002, review-4752ce9307f33209).
//   - The coordinates follow the same field-by-field precedence: the address comes
//     from the client's place, but a point the request carried (a location shared in
//     the conversation) is kept as sent.
//
// The result is FROZEN on the booking row, which is the whole point of RF10's
// "congela dirección y coordenadas": a later change of the client's place does not
// move the appointment the staff was sent to.
func (uc *Bookings) bookingPlace(ctx context.Context, clientID string, request BookingRequest) (ClientAddress, error) {
	requested := ClientAddress{Address: request.Address, Lat: request.Lat, Lng: request.Lng}
	if requested.Address != "" || !classHappensAtTheClientsPlace(request.Kind) {
		return requested, nil
	}

	stored, found, err := uc.deps.Addresses.ClientAddressByID(ctx, clientID)
	if err != nil {
		// An unusable repository is NOT "the client has no address": reporting the
		// latter would be a claim about the data that nothing measured. The internal
		// error keeps the class (the sanitization boundary collapses it to the generic
		// message) and is pinned apart from the semantic rejection above.
		return ClientAddress{}, fmt.Errorf("reservas: leer la dirección del cliente: %w", err)
	}
	if !found {
		return requested, nil
	}

	place := ClientAddress{Address: stored.Address, Lat: requested.Lat, Lng: requested.Lng}
	if place.Lat == nil && place.Lng == nil {
		place.Lat, place.Lng = stored.Lat, stored.Lng
	}
	return place, nil
}

// classHappensAtTheClientsPlace reports whether the class travels to the client
// (RF10: "domicilio" and "delivery"), which is the only case the address pre-fill
// applies to.
func classHappensAtTheClientsPlace(kind domain.BookingKind) bool {
	return kind == domain.KindOnsite || kind == domain.KindDelivery
}

// effectiveDuration resolves how long the appointment lasts: the item's duration_min
// when the item carries one, the class default of the business profile otherwise
// (domain.EffectiveDuration owns the rule and its Spanish rejections).
func (uc *Bookings) effectiveDuration(ctx context.Context, kind domain.BookingKind, catalogItemID string) (int, error) {
	var itemDurationMin *int
	if itemID := strings.TrimSpace(catalogItemID); itemID != "" {
		item, found, err := uc.deps.Catalog.GetCatalogItem(ctx, itemID)
		if err != nil {
			return 0, fmt.Errorf("reservas: leer el ítem del catálogo: %w", err)
		}
		if !found {
			return 0, newSemanticError(domain.CodeCatalogItemNotFound,
				"ese ítem no existe en el catálogo del negocio.")
		}
		itemDurationMin = item.DurationMin
	}

	classMinutes, err := uc.deps.Profiles.LoadKindMinutes(ctx)
	if err != nil {
		return 0, fmt.Errorf("reservas: leer las duraciones configuradas: %w", err)
	}
	return domain.EffectiveDuration(kind, classMinutes, itemDurationMin)
}

// staffAndAreaConflicting reports a request that names an explicit staff AND an area at
// once. The carrier documents "must be empty when StaffID is set"; without this guard the
// precedence would silently discard one of two explicit arguments and the caller could
// never learn which one won (review finding R3-silent-area-when-staff-set).
func staffAndAreaConflicting(staffID, area string) bool {
	return strings.TrimSpace(staffID) != "" && strings.TrimSpace(area) != ""
}

func conflictingSelectionError() error {
	return newSemanticError(CodeUnknownBookingSelection,
		"indicá el staff o el área, no los dos: elegí uno de los dos criterios para agendar.")
}

// resolveStaff answers WHICH bookable staff takes the appointment.
func (uc *Bookings) resolveStaff(
	ctx context.Context,
	request BookingRequest,
	startsAt, endsAt string,
	durationMin int,
	location *time.Location,
) (string, error) {
	if staffAndAreaConflicting(request.StaffID, request.Area) {
		return "", conflictingSelectionError()
	}
	if staffID := strings.TrimSpace(request.StaffID); staffID != "" {
		if _, _, found, err := uc.deps.Staff.BookableStaff(ctx, staffID); err != nil {
			return "", fmt.Errorf("reservas: verificar el staff agendable: %w", err)
		} else if !found {
			return "", staffNotBookableError()
		}
		return staffID, nil
	}

	selection, err := request.Selection.selection()
	if err != nil {
		return "", err
	}
	area, err := uc.areaByName(ctx, request.Area)
	if err != nil {
		return "", err
	}

	candidates, err := uc.deps.Staff.BookableStaffOfArea(ctx, area.ID)
	if err != nil {
		return "", fmt.Errorf("reservas: listar el staff agendable del área: %w", err)
	}
	if len(candidates) == 0 {
		return "", areaNotBookableError(area.Name)
	}

	starts, err := time.Parse(domain.InstantLayout, startsAt)
	if err != nil {
		return "", fmt.Errorf("reservas: interpretar el inicio del turno: %w", err)
	}
	dayFrom := localMidnight(starts, location)
	dayTo := dayFrom.Add(24 * time.Hour)

	// The candidates that can actually take the requested window, in rotation order.
	free, err := uc.freeCandidates(ctx, candidates, startsAt, durationMin, dayFrom, dayTo, location)
	if err != nil {
		return "", err
	}
	if len(free) == 0 {
		// Two different facts hide behind "nobody can take it", and the client's next
		// move depends on which one it is: an hour a booking occupies (pick another one)
		// or an hour the grid never offers (there is nothing to pick — read the
		// availability). The availability WITHOUT the bookings is what tells them apart,
		// so it is computed only on this branch (rider R3-area-off-grid-false-slot-taken).
		offGrid, err := uc.offGridInArea(ctx, candidates, startsAt, durationMin, dayFrom, dayTo, location)
		if err != nil {
			return "", err
		}
		if offGrid {
			return "", slotOffGridError(area.Name)
		}
		return "", slotTakenInAreaError(area.Name)
	}

	if selection == SelectionRoundRobin {
		return free[0].accountID, nil
	}
	// earliest-slot: the candidate whose day opens earliest; ties keep the rotation
	// order (sort.SliceStable over an already ordered slice).
	ordered := free
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].firstSlot < ordered[j].firstSlot
	})
	return ordered[0].accountID, nil
}

// candidate is one staff member that can take the requested window, with the first
// slot of its day (the earliest-slot tiebreaker).
type candidate struct {
	accountID string
	firstSlot string
}

// offGridInArea reports whether the requested start is outside the grid EVERY candidate
// offers, which is the fact CodeBookingSlotOffGrid names.
//
// The probe is the same slot arithmetic over the same week and the same exceptions, with
// the appointments left out: what is left is exactly "the hours this staff offers", and a
// start that is not in it was never bookable — whereas a start that IS in it but missing
// from the booked computation is occupied. It costs one schedule read and one exceptions
// read per candidate, and it runs only on the rejection branch.
func (uc *Bookings) offGridInArea(
	ctx context.Context,
	accountIDs []string,
	startsAt string,
	durationMin int,
	from, to time.Time,
	location *time.Location,
) (bool, error) {
	for _, accountID := range accountIDs {
		slots, err := uc.availabilitySlots(ctx, accountID, durationMin, 0, from, to, location, nil)
		if err != nil {
			return false, err
		}
		for _, slot := range slots {
			if slot == startsAt {
				// Somebody offers this hour: it is on a grid, so the reason nobody took it
				// is that an appointment holds it.
				return false, nil
			}
		}
	}
	return true, nil
}

// freeCandidates keeps the candidates whose availability contains the requested start.
func (uc *Bookings) freeCandidates(
	ctx context.Context,
	accountIDs []string,
	startsAt string,
	durationMin int,
	from, to time.Time,
	location *time.Location,
) ([]candidate, error) {
	free := make([]candidate, 0, len(accountIDs))
	for _, accountID := range accountIDs {
		// The calendar distinguishes a NULL buffer from an explicit 0; the slot arithmetic does
		// not — both mean zero minutes of gap — so the presence bit is dropped here on purpose.
		bufferMin, _, found, err := uc.deps.Staff.BookableStaff(ctx, accountID)
		if err != nil {
			return nil, fmt.Errorf("reservas: leer el buffer del staff: %w", err)
		}
		if !found {
			// The directory offered it and then did not find it: it stopped being
			// bookable between the two reads. Skipping it is the fail-closed answer (it
			// is not available), not an error of the caller.
			continue
		}
		slots, err := uc.slotsFor(ctx, accountID, durationMin, bufferMin, from, to, location)
		if err != nil {
			return nil, err
		}
		for _, slot := range slots {
			if slot == startsAt {
				free = append(free, candidate{accountID: accountID, firstSlot: slots[0]})
				break
			}
		}
	}
	return free, nil
}

// bookingWindow normalizes the requested start and derives the end from the resolved
// duration.
func bookingWindow(requestedStart string, durationMin int) (string, string, error) {
	startsAt, err := domain.NormalizeInstant(requestedStart)
	if err != nil {
		return "", "", err
	}
	starts, err := time.Parse(domain.InstantLayout, startsAt)
	if err != nil {
		return "", "", fmt.Errorf("reservas: interpretar el inicio del turno: %w", err)
	}
	endsAt := starts.Add(time.Duration(durationMin) * time.Minute).UTC().Format(domain.InstantLayout)
	return startsAt, endsAt, nil
}

// --- cancellation ----------------------------------------------------------

// CancelBooking cancels an appointment (RF10: "cuando pide cancelarla por WhatsApp,
// entonces queda `cancelada` y el slot vuelve a estar disponible").
//
// Cancelling an already-cancelled appointment is SUCCESS and changes nothing (a retry
// over a flaky channel must not read a failure). A superseded row is HISTORY: it is
// refused instead of being rewritten, because the appointment the client holds is the
// row a reschedule created.
func (uc *Bookings) CancelBooking(ctx context.Context, caller auth.Caller, bookingID string) (BookingRecord, error) {
	// The order is the contract: the role decides first (it must not be possible to learn
	// anything about the business's configuration without a role), then the configuration
	// the whole surface needs, then the row. bookingFor re-asserts the role on the row
	// itself, which is a different check (ownership) and stays where it is.
	if err := requireBookingReader(caller); err != nil {
		return BookingRecord{}, err
	}
	if _, err := uc.location(); err != nil {
		return BookingRecord{}, err
	}

	booking, err := uc.bookingFor(ctx, caller, bookingID)
	if err != nil {
		return BookingRecord{}, err
	}

	switch booking.State {
	case domain.BookingStateActive:
		cancelled, found, err := uc.deps.Bookings.CancelBooking(ctx, booking.ID)
		if err != nil {
			return BookingRecord{}, fmt.Errorf("reservas: cancelar el turno: %w", err)
		}
		if !found {
			// The row disappeared (or was superseded) between the read and the write.
			return BookingRecord{}, bookingNotFoundError()
		}
		return BookingRecord{Booking: cancelled}, nil
	case domain.BookingStateCancelled:
		return BookingRecord{Booking: booking}, nil
	default:
		return BookingRecord{}, newSemanticError(CodeBookingNotActive,
			"esa reserva fue reprogramada: la reserva vigente es la nueva.")
	}
}

// --- rescheduling ----------------------------------------------------------

// RescheduleBooking moves an active appointment to a new start (RF10:
// "reprogramar").
//
// The stored row is SUPERSEDED, not edited: the previous row keeps its original window
// as history and a new active row carries the new one (the port contract). The new row
// inherits the appointment's identity — client, staff, class, address, frozen
// coordinates, context item and notes — and its duration: a reschedule moves the
// appointment, it does not resize it.
func (uc *Bookings) RescheduleBooking(ctx context.Context, caller auth.Caller, request RescheduleRequest) (BookingRecord, error) {
	// Same order as CancelBooking: role, configuration, row.
	if err := requireBookingReader(caller); err != nil {
		return BookingRecord{}, err
	}
	if _, err := uc.location(); err != nil {
		return BookingRecord{}, err
	}

	previous, err := uc.bookingFor(ctx, caller, request.BookingID)
	if err != nil {
		return BookingRecord{}, err
	}
	if previous.State != domain.BookingStateActive {
		return BookingRecord{}, newSemanticError(CodeBookingNotActive,
			"esa reserva no está activa: solo se puede reprogramar una reserva activa.")
	}

	durationMin, err := durationOf(previous)
	if err != nil {
		return BookingRecord{}, err
	}
	startsAt, endsAt, err := bookingWindow(request.StartsAt, durationMin)
	if err != nil {
		return BookingRecord{}, err
	}

	id, err := newUUID()
	if err != nil {
		return BookingRecord{}, fmt.Errorf("reservas: reprogramar el turno: %w", err)
	}
	next := domain.Booking{
		ID:            id,
		ClientID:      previous.ClientID,
		AccountID:     previous.AccountID,
		Kind:          previous.Kind,
		StartsAt:      startsAt,
		EndsAt:        endsAt,
		State:         domain.BookingStateActive,
		Address:       previous.Address,
		Lat:           previous.Lat,
		Lng:           previous.Lng,
		CatalogItemID: previous.CatalogItemID,
		Notes:         previous.Notes,
	}
	if err := next.Validate(); err != nil {
		return BookingRecord{}, err
	}

	moved, found, err := uc.deps.Bookings.RescheduleBooking(ctx, previous.ID, next)
	if err != nil {
		if errors.Is(err, domain.ErrBookingOverlap) {
			return BookingRecord{}, slotTakenError()
		}
		return BookingRecord{}, fmt.Errorf("reservas: reprogramar el turno: %w", err)
	}
	if !found {
		return BookingRecord{}, newSemanticError(CodeBookingNotActive,
			"esa reserva no está activa: solo se puede reprogramar una reserva activa.")
	}
	return BookingRecord{Booking: moved, DurationMin: durationMin}, nil
}

// durationOf reads the duration of a stored appointment from its own window: the
// duration is not a column (PRD §3.7: storing it twice would let the two disagree).
func durationOf(booking domain.Booking) (int, error) {
	starts, err := time.Parse(domain.InstantLayout, booking.StartsAt)
	if err != nil {
		return 0, fmt.Errorf("reservas: interpretar el inicio de la reserva: %w", err)
	}
	ends, err := time.Parse(domain.InstantLayout, booking.EndsAt)
	if err != nil {
		return 0, fmt.Errorf("reservas: interpretar el fin de la reserva: %w", err)
	}
	minutes := int(ends.Sub(starts) / time.Minute)
	if minutes < 1 {
		return 0, newSemanticError(domain.CodeInvalidBookingDuration,
			"la reserva almacenada no tiene una duración válida.")
	}
	return minutes, nil
}

// --- availability ----------------------------------------------------------

// GetAvailability returns the slots an appointment can be scheduled at (RF10:
// "Slots disponibles se calculan contra duración, horarios, excepciones, buffer y
// reservas activas").
//
// It resolves exactly what CreateBooking resolves — duration, staff, strategy — and
// delegates the arithmetic to the domain. Nothing is written and nothing is reserved:
// the answer is a list of start instants the caller may then ask to book, and the
// guarded write is what decides the race.
func (uc *Bookings) GetAvailability(ctx context.Context, caller auth.Caller, query AvailabilityQuery) (AvailabilityResult, error) {
	if err := requireBookingReader(caller); err != nil {
		return AvailabilityResult{}, err
	}
	location, err := uc.location()
	if err != nil {
		return AvailabilityResult{}, err
	}

	durationMin, err := uc.effectiveDuration(ctx, query.Kind, query.CatalogItemID)
	if err != nil {
		return AvailabilityResult{}, err
	}
	selection, err := query.Selection.selection()
	if err != nil {
		return AvailabilityResult{}, err
	}

	candidates, err := uc.availabilityCandidates(ctx, query)
	if err != nil {
		return AvailabilityResult{}, err
	}

	result := AvailabilityResult{
		DurationMin: durationMin,
		Staff:       make([]StaffAvailability, 0, len(candidates)),
	}
	for _, accountID := range candidates {
		bufferMin, _, found, err := uc.deps.Staff.BookableStaff(ctx, accountID)
		if err != nil {
			return AvailabilityResult{}, fmt.Errorf("reservas: leer el buffer del staff: %w", err)
		}
		if !found {
			continue
		}
		slots, err := uc.slotsFor(ctx, accountID, durationMin, bufferMin, query.From, query.To, location)
		if err != nil {
			return AvailabilityResult{}, err
		}
		result.Staff = append(result.Staff, StaffAvailability{AccountID: accountID, Slots: slots})
	}

	// earliest-slot orders the answer by the soonest agenda; round-robin keeps the
	// rotation order the directory returned.
	if selection == SelectionEarliestSlot {
		ordered := result.Staff
		sort.SliceStable(ordered, func(i, j int) bool {
			if len(ordered[i].Slots) == 0 {
				return false
			}
			if len(ordered[j].Slots) == 0 {
				return true
			}
			return ordered[i].Slots[0] < ordered[j].Slots[0]
		})
		result.Staff = ordered
	}

	for _, staff := range result.Staff {
		if len(staff.Slots) == 0 {
			continue
		}
		if result.NextSlot == "" || staff.Slots[0] < result.NextSlot {
			result.NextSlot = staff.Slots[0]
			result.AccountID = staff.AccountID
		}
	}
	return result, nil
}

// availabilityCandidates resolves the staff the availability is computed for: the
// explicit bookable account, or the area's bookable members in rotation order.
func (uc *Bookings) availabilityCandidates(ctx context.Context, query AvailabilityQuery) ([]string, error) {
	if staffAndAreaConflicting(query.StaffID, query.Area) {
		return nil, conflictingSelectionError()
	}
	if staffID := strings.TrimSpace(query.StaffID); staffID != "" {
		if _, _, found, err := uc.deps.Staff.BookableStaff(ctx, staffID); err != nil {
			return nil, fmt.Errorf("reservas: verificar el staff agendable: %w", err)
		} else if !found {
			return nil, staffNotBookableError()
		}
		return []string{staffID}, nil
	}

	area, err := uc.areaByName(ctx, query.Area)
	if err != nil {
		return nil, err
	}
	candidates, err := uc.deps.Staff.BookableStaffOfArea(ctx, area.ID)
	if err != nil {
		return nil, fmt.Errorf("reservas: listar el staff agendable del área: %w", err)
	}
	if len(candidates) == 0 {
		return nil, areaNotBookableError(area.Name)
	}
	return candidates, nil
}

// slotsFor computes the slots of one staff account: it reads the three inputs the
// arithmetic needs (the week, the exceptions that touch the range and the bookings that
// intersect the window widened by the buffer) and delegates to the domain.
func (uc *Bookings) slotsFor(
	ctx context.Context,
	accountID string,
	durationMin, bufferMin int,
	from, to time.Time,
	location *time.Location,
) ([]string, error) {
	bookings, err := uc.deps.Reader.BookingsInRange(ctx, []string{accountID},
		bookingRangeOf(from, to, bufferMin))
	if err != nil {
		return nil, fmt.Errorf("reservas: leer las reservas del staff: %w", err)
	}
	return uc.availabilitySlots(ctx, accountID, durationMin, bufferMin, from, to, location, bookings)
}

// availabilitySlots computes the slots of one staff account from its week, the exceptions
// that touch the range and the appointments the caller already read.
//
// The appointments arrive as a parameter instead of being read here so the availability
// can also be asked for a day WITHOUT them — which is how the off-grid rejection tells
// "nobody offers that hour" from "somebody holds it" without a second copy of this
// arithmetic.
func (uc *Bookings) availabilitySlots(
	ctx context.Context,
	accountID string,
	durationMin, bufferMin int,
	from, to time.Time,
	location *time.Location,
	bookings []domain.Booking,
) ([]string, error) {
	schedule, err := uc.deps.Schedules.ListSchedule(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("reservas: leer el horario semanal: %w", err)
	}
	exceptions, err := uc.deps.Schedules.ListExceptions(ctx, accountID, dateRangeOf(from, to, location))
	if err != nil {
		return nil, fmt.Errorf("reservas: leer las excepciones de horario: %w", err)
	}

	slots, err := domain.AvailableSlots(domain.SlotQuery{
		Schedule:    schedule,
		Exceptions:  exceptions,
		Bookings:    bookings,
		DurationMin: durationMin,
		BufferMin:   bufferMin,
		From:        from,
		To:          to,
		Location:    location,
	})
	if err != nil {
		return nil, err
	}
	return slots, nil
}

// --- agenda ----------------------------------------------------------------

// ListAgenda answers the appointments of ONE agenda (RF10: "agenda legible por el propio
// staff"), narrowed by the caller's role.
//
// The order of the barriers is the contract: the role decides first (an unauthorized
// caller learns nothing about the business's configuration), then the business zone (the
// window is made of the business's own days), then the narrowing (whose agenda), and only
// then the data. The window travels into the read as CANONICAL instants — the shape the
// columns store — so no consumer has to interpret a second spelling of the same moment.
//
// Nothing is written and nothing is authorized per row: the read itself is already scoped
// by the narrowing, which is why this method never needs authorizeBooking. An "all"
// request is one statement, not a post-filter of rows the caller may not see.
func (uc *Bookings) ListAgenda(ctx context.Context, caller auth.Caller, query AgendaQuery) (AgendaResult, error) {
	if err := requireAgendaReader(caller); err != nil {
		return AgendaResult{}, err
	}
	location, err := uc.location()
	if err != nil {
		return AgendaResult{}, err
	}

	clientID, staffID, err := agendaScope(caller, query)
	if err != nil {
		return AgendaResult{}, err
	}

	window := agendaRange(query, location)

	var bookings []domain.Booking
	switch {
	case clientID != "":
		bookings, err = uc.deps.Bookings.BookingsByClient(ctx, clientID, window)
		if err != nil {
			return AgendaResult{}, fmt.Errorf("reservas: leer la agenda del cliente: %w", err)
		}
	case staffID != "":
		bookings, err = uc.deps.Bookings.BookingsByAccount(ctx, staffID, window)
		if err != nil {
			return AgendaResult{}, fmt.Errorf("reservas: leer la agenda del staff: %w", err)
		}
	default:
		bookings, err = uc.deps.Reader.BookingsOfBusiness(ctx, window)
		if err != nil {
			return AgendaResult{}, fmt.Errorf("reservas: leer la agenda del negocio: %w", err)
		}
	}

	entries := make([]AgendaEntry, 0, len(bookings))
	for _, booking := range bookings {
		durationMin, err := durationOf(booking)
		if err != nil {
			return AgendaResult{}, err
		}
		day, err := agendaDayOf(booking.StartsAt, location)
		if err != nil {
			return AgendaResult{}, err
		}
		entries = append(entries, AgendaEntry{
			BookingRecord: BookingRecord{Booking: booking, DurationMin: durationMin},
			Day:           day,
		})
	}
	// The adapters already order their answers, but the agenda is assembled from several
	// reads across releases, so the order is asserted here: an agenda the agent reads out
	// loud cannot depend on which statement produced it. The id breaks the tie so two
	// appointments at the same instant are always listed in the same order.
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].StartsAt != entries[j].StartsAt {
			return entries[i].StartsAt < entries[j].StartsAt
		}
		return entries[i].ID < entries[j].ID
	})

	return AgendaResult{From: window.From, To: window.To, Entries: entries}, nil
}

// agendaRange turns the requested instants into the range the read uses: the window is
// made of the BUSINESS's days, so both bounds are snapped to local midnights of the
// business zone. A window bucketed in UTC would answer a different set of appointments for
// every business that does not work on UTC.
//
// The upper bound is exclusive and lands on the midnight that STARTS the day after the last
// requested instant, which is why the instant is first pulled back by a nanosecond: a
// window ending exactly at midnight must not swallow the next day.
func agendaRange(query AgendaQuery, location *time.Location) domain.BookingRange {
	window := domain.BookingRange{}
	if !query.From.IsZero() {
		window.From = localMidnight(query.From, location).UTC().Format(domain.InstantLayout)
	}
	if !query.To.IsZero() {
		window.To = nextLocalMidnight(query.To.Add(-time.Nanosecond), location).UTC().Format(domain.InstantLayout)
	}
	return window
}

// agendaDayOf is the business-local calendar date of a stored start instant, in the
// YYYY-MM-DD shape a conversation reads.
//
// A value the product cannot read is an internal failure, never a semantic one: the caller
// sent a window, not this row, so a rejection phrased for the caller would blame the wrong
// party.
func agendaDayOf(instant string, location *time.Location) (string, error) {
	parsed, err := time.Parse(domain.InstantLayout, instant)
	if err != nil {
		return "", fmt.Errorf("reservas: interpretar el inicio de la reserva: %w", err)
	}
	return parsed.In(location).Format("2006-01-02"), nil
}

// nextLocalMidnight returns the local midnight that STARTS the day after the one instant
// belongs to, built from its calendar fields so a DST shift never lands on another date.
func nextLocalMidnight(instant time.Time, location *time.Location) time.Time {
	local := instant.In(location)
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, location)
}

// --- shared helpers --------------------------------------------------------

// bookingFor loads one appointment and authorizes the caller against it.
func (uc *Bookings) bookingFor(ctx context.Context, caller auth.Caller, bookingID string) (domain.Booking, error) {
	if err := requireBookingReader(caller); err != nil {
		return domain.Booking{}, err
	}
	id := strings.TrimSpace(bookingID)
	if id == "" {
		return domain.Booking{}, bookingNotFoundError()
	}

	booking, found, err := uc.deps.Reader.BookingByID(ctx, id)
	if err != nil {
		return domain.Booking{}, fmt.Errorf("reservas: leer la reserva: %w", err)
	}
	if !found {
		return domain.Booking{}, bookingNotFoundError()
	}
	if err := authorizeBooking(caller, booking); err != nil {
		return domain.Booking{}, err
	}
	return booking, nil
}

// areaByName resolves the area a conversation named. The lookup ambiguity is the
// domain's sentinel and is rendered as its own Spanish rejection.
func (uc *Bookings) areaByName(ctx context.Context, name string) (domain.Area, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return domain.Area{}, newSemanticError(CodeBookableStaffNotFound,
			"indicá el staff o el área donde agendar el turno.")
	}

	area, found, err := uc.deps.Areas.AreaByName(ctx, trimmed)
	if errors.Is(err, domain.ErrAreaNameAmbiguous) {
		return domain.Area{}, newSemanticError(domain.CodeAreaNotFound, fmt.Sprintf(
			"el nombre del área %q coincide con más de un área: indicá el nombre exacto.", trimmed))
	}
	if err != nil {
		return domain.Area{}, fmt.Errorf("reservas: resolver el área: %w", err)
	}
	if !found {
		return domain.Area{}, newSemanticError(domain.CodeAreaNotFound, fmt.Sprintf(
			"no existe el área %q.", trimmed))
	}
	return area, nil
}

// localMidnight returns the business-local midnight of the day instant belongs to,
// built from its calendar fields so a DST shift never lands on another date.
func localMidnight(instant time.Time, location *time.Location) time.Time {
	local := instant.In(location)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, location)
}

// dateRangeOf converts an instant window into the inclusive calendar-date window the
// exception read uses (the port's YYYY-MM-DD shape).
func dateRangeOf(from, to time.Time, location *time.Location) domain.DateRange {
	const dateLayout = "2006-01-02"

	first := from.In(location).Format(dateLayout)
	last := to.Add(-time.Nanosecond).In(location).Format(dateLayout)
	if last < first {
		last = first
	}
	return domain.DateRange{From: first, To: last}
}

// bookingRangeOf widens an instant window by the staff's buffer on both sides, which is
// what makes the occupancy read return the appointment that ends just before the window
// but whose buffer reaches into it.
func bookingRangeOf(from, to time.Time, bufferMin int) domain.BookingRange {
	buffer := time.Duration(bufferMin) * time.Minute
	return domain.BookingRange{
		From: from.Add(-buffer).UTC().Format(domain.InstantLayout),
		To:   to.Add(buffer).UTC().Format(domain.InstantLayout),
	}
}

// slotTakenError is the Spanish rejection of a window an active booking already
// occupies (RF10: "el intento se rechaza con error semántico y no escribe nada").
func slotTakenError() error {
	return newSemanticError(CodeBookingSlotTaken,
		"ese horario ya está tomado: elegí otro horario disponible.")
}

// slotTakenInAreaError is the area variant: the caller asked for a window none of the
// bookable members can take.
func slotTakenInAreaError(areaName string) error {
	return newSemanticError(CodeBookingSlotTaken, fmt.Sprintf(
		"ese horario ya está tomado: ningún staff del área %q está libre a esa hora.", areaName))
}

// slotOffGridError is the rejection of a start no member of the area offers at all: the
// hour is free, it simply was never on the grid. It names where the real hours are read
// instead of asking for "another time", which is what the taken message does.
func slotOffGridError(areaName string) error {
	return newSemanticError(CodeBookingSlotOffGrid, fmt.Sprintf(
		"ese horario no está en la grilla de atención del área %q: no coincide con ningún horario que el staff ofrezca. Consultá get_availability para ver los horarios disponibles y elegí uno de esa lista.",
		areaName))
}

// staffNotBookableError phrases an explicit staff nobody configured as bookable.
func staffNotBookableError() error {
	return newSemanticError(CodeBookableStaffNotFound,
		"no existe un staff agendable con ese identificador.")
}

// areaNotBookableError phrases an area without bookable staff.
func areaNotBookableError(areaName string) error {
	return newSemanticError(CodeAreaNotBookable, fmt.Sprintf(
		"el área %q no tiene staff agendable configurado.", areaName))
}
