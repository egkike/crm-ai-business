package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/mcp"
)

// This file pins the four RF10 tools at the transport (T4b): get_availability,
// create_booking, cancel_booking and reschedule_booking.
//
// Three facts are asserted here and nowhere above: the tools are announced to every
// role that may use them and refused before any handler runs for an identity the
// database does not know, the arguments are validated at the boundary (a malformed
// payload is a protocol rejection, never a business call), and a business rejection
// crosses the wire with its own data.code and the Spanish message the caller reads.
//
// The use case behind the wire is the REAL one (usecase.Bookings) over doubles for
// its ports, the way the alert fixture does it: the property this file has to prove —
// that the availability window is bucketed in the BUSINESS zone — only exists when the
// slot arithmetic actually runs.

// The tool names of RF10 (T4b, plus list_agenda in T4c).
const (
	bookingAvailabilityTool = "get_availability"
	bookingCreateTool       = "create_booking"
	bookingCancelTool       = "cancel_booking"
	bookingRescheduleTool   = "reschedule_booking"
	bookingAgendaTool       = "list_agenda"
)

// bookingToolNames is the whole surface this suite pins.
var bookingToolNames = []string{
	bookingAvailabilityTool,
	bookingCreateTool,
	bookingCancelTool,
	bookingRescheduleTool,
	bookingAgendaTool,
}

// The identities and fixtures of the booking transport tests. The staff account is the
// one staffCaller resolves to (helpers_test.go), so "a staff member acting on its own
// agenda" is expressible without a second table.
const (
	bookingAdminCaller  = "admin-reservas"
	bookingAdminID      = "55555555-5555-4555-8555-0000000005a1"
	bookingClientCaller = "cliente-reservas@ejemplo.com"
	bookingClientID     = "aaaaaaaa-aaaa-4aaa-8aaa-0000000000a1"
	otherBookingClient  = "bbbbbbbb-bbbb-4bbb-8bbb-0000000000b1"
	bookingStaffID      = "22222222-2222-4222-8222-222222222222" // staffCaller's account
	bookingAreaID       = "ffffffff-ffff-4fff-8fff-0000000000f1"
	bookingIDActive     = "77777777-7777-4777-8777-000000000701"
	bookingIDUnknown    = "99999999-9999-4999-8999-000000000999"
	bookingItemID       = "99999999-9999-4999-8999-000000000001"
)

// bookingDay is the fixture day: 2026-03-02 is a Monday (weekday 1).
func bookingInstant(hour, minute int) string {
	return time.Date(2026, time.March, 2, hour, minute, 0, 0, time.UTC).Format(domain.InstantLayout)
}

// fakeBookingStack is one double for every port the booking use case needs. They are
// one type because they answer one fixture: the use case asks the same small set of
// questions, and splitting it into nine structs would hide the one map they share.
type fakeBookingStack struct {
	bookings  map[string]domain.Booking
	insertErr error

	schedule   map[string][]domain.ScheduleEntry
	exceptions map[string][]domain.HoursException
	minutes    map[domain.BookingKind]int
	buffers    map[string]int
	areaStaff  map[string][]string
	areas      map[string]domain.Area
	clients    map[string]bool
	items      map[string]dto.CatalogItemRecord

	// clientPlaces is the address each client shared at registration (RF10 pre-fill, T7).
	clientPlaces map[string]usecase.ClientAddress

	// The observations: what reached the layer under the wire.
	writes       []domain.Booking
	cancels      []string
	reschedules  []string
	availability int

	// The administration observations (T5): the weekly writes and the exceptions that
	// reached the store, so "nothing was written" is a fact about the data.
	scheduleWrites  [][]domain.ScheduleEntry
	savedExceptions []domain.HoursException

	// The agenda observations: how many agenda reads happened and the last window they
	// were asked for.
	agendaReads  int
	agendaWindow domain.BookingRange
}

func newFakeBookingStack() *fakeBookingStack {
	return &fakeBookingStack{
		bookings:     map[string]domain.Booking{},
		schedule:     map[string][]domain.ScheduleEntry{},
		exceptions:   map[string][]domain.HoursException{},
		minutes:      map[domain.BookingKind]int{},
		buffers:      map[string]int{},
		areaStaff:    map[string][]string{},
		areas:        map[string]domain.Area{},
		clients:      map[string]bool{},
		items:        map[string]dto.CatalogItemRecord{},
		clientPlaces: map[string]usecase.ClientAddress{},
	}
}

// --- domain.BookingStore + usecase.BookingReader ---------------------------

func (f *fakeBookingStack) InsertBooking(_ context.Context, booking domain.Booking) error {
	f.writes = append(f.writes, booking)
	if f.insertErr != nil {
		return f.insertErr
	}
	f.bookings[booking.ID] = booking
	return nil
}

func (f *fakeBookingStack) CancelBooking(_ context.Context, id string) (domain.Booking, bool, error) {
	f.cancels = append(f.cancels, id)
	booking, found := f.bookings[id]
	if !found {
		return domain.Booking{}, false, nil
	}
	if booking.State == domain.BookingStateActive {
		booking.State = domain.BookingStateCancelled
		f.bookings[id] = booking
	}
	return booking, true, nil
}

func (f *fakeBookingStack) RescheduleBooking(_ context.Context, previousID string, next domain.Booking) (domain.Booking, bool, error) {
	f.reschedules = append(f.reschedules, previousID)
	previous, found := f.bookings[previousID]
	if !found || previous.State != domain.BookingStateActive {
		return domain.Booking{}, false, nil
	}
	previous.State = domain.BookingStateRescheduled
	f.bookings[previousID] = previous
	f.bookings[next.ID] = next
	return next, true, nil
}

func (f *fakeBookingStack) BookingsByAccount(_ context.Context, accountID string, window domain.BookingRange) ([]domain.Booking, error) {
	f.agendaReads++
	f.agendaWindow = window
	return f.bookingsWhere(func(booking domain.Booking) bool { return booking.AccountID == accountID }), nil
}

func (f *fakeBookingStack) BookingsByClient(_ context.Context, clientID string, window domain.BookingRange) ([]domain.Booking, error) {
	f.agendaReads++
	f.agendaWindow = window
	return f.bookingsWhere(func(booking domain.Booking) bool { return booking.ClientID == clientID }), nil
}

func (f *fakeBookingStack) BookingsOfBusiness(_ context.Context, window domain.BookingRange) ([]domain.Booking, error) {
	f.agendaReads++
	f.agendaWindow = window
	return f.bookingsWhere(func(domain.Booking) bool { return true }), nil
}

// bookingsWhere answers the stored rows that match filter, in Go's own map order: ordering
// an agenda is the use case's job, so the double must not pre-sort it.
func (f *fakeBookingStack) bookingsWhere(filter func(domain.Booking) bool) []domain.Booking {
	rows := make([]domain.Booking, 0, len(f.bookings))
	for _, booking := range f.bookings {
		if filter(booking) {
			rows = append(rows, booking)
		}
	}
	return rows
}

func (f *fakeBookingStack) BookingByID(_ context.Context, id string) (domain.Booking, bool, error) {
	booking, found := f.bookings[id]
	return booking, found, nil
}

func (f *fakeBookingStack) BookingsInRange(_ context.Context, accountIDs []string, _ domain.BookingRange) ([]domain.Booking, error) {
	occupancy := make([]domain.Booking, 0, len(f.bookings))
	for _, booking := range f.bookings {
		for _, accountID := range accountIDs {
			if booking.AccountID == accountID {
				occupancy = append(occupancy, booking)
			}
		}
	}
	return occupancy, nil
}

// --- domain.ScheduleStore --------------------------------------------------
//
// The schedule half of the stack is a REAL double and not a refusal: the T5
// administration surface (set_staff_schedule, add/remove_hours_exception,
// list_staff_schedule) writes through these four, and a fake that refused them would
// only prove the transport returns an internal error.

func (f *fakeBookingStack) ListSchedule(_ context.Context, accountID string) ([]domain.ScheduleEntry, error) {
	return append([]domain.ScheduleEntry(nil), f.schedule[accountID]...), nil
}

func (f *fakeBookingStack) ReplaceSchedule(_ context.Context, accountID string, entries []domain.ScheduleEntry) error {
	stored := append([]domain.ScheduleEntry(nil), entries...)
	f.scheduleWrites = append(f.scheduleWrites, stored)
	f.schedule[accountID] = stored
	return nil
}

func (f *fakeBookingStack) ListExceptions(_ context.Context, accountID string, _ domain.DateRange) ([]domain.HoursException, error) {
	return append([]domain.HoursException(nil), f.exceptions[accountID]...), nil
}

func (f *fakeBookingStack) SaveException(_ context.Context, exception domain.HoursException) (domain.HoursException, error) {
	f.savedExceptions = append(f.savedExceptions, exception)
	f.exceptions[exception.AccountID] = append(f.exceptions[exception.AccountID], exception)
	return exception, nil
}

func (f *fakeBookingStack) DeleteException(_ context.Context, accountID, id string) (bool, error) {
	rows := f.exceptions[accountID]
	for i, exception := range rows {
		if exception.ID == id {
			f.exceptions[accountID] = append(rows[:i:i], rows[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

// --- usecase.StaffBufferStore ----------------------------------------------

// ClientAddressByID is the RF10 pre-fill read: the place the client shared at
// registration, absent for a client that never shared one.
func (f *fakeBookingStack) ClientAddressByID(_ context.Context, clientID string) (usecase.ClientAddress, bool, error) {
	place, found := f.clientPlaces[clientID]
	return place, found, nil
}

func (f *fakeBookingStack) ReplaceWeekAndBuffer(_ context.Context, accountID string, entries []domain.ScheduleEntry, bufferMin *int) (bool, error) {
	if _, bookable := f.buffers[accountID]; !bookable {
		return false, nil
	}
	if bufferMin != nil {
		f.buffers[accountID] = *bufferMin
	}
	stored := append([]domain.ScheduleEntry(nil), entries...)
	f.scheduleWrites = append(f.scheduleWrites, stored)
	f.schedule[accountID] = stored
	return true, nil
}

// --- domain.BookingProfileStore --------------------------------------------

func (f *fakeBookingStack) LoadKindMinutes(context.Context) (map[domain.BookingKind]int, error) {
	minutes := make(map[domain.BookingKind]int, len(f.minutes))
	for kind, value := range f.minutes {
		minutes[kind] = value
	}
	return minutes, nil
}

func (f *fakeBookingStack) SaveKindMinutes(context.Context, map[domain.BookingKind]int) error {
	return errors.New("fakeBookingStack: el transporte no guarda duraciones")
}

// --- usecase.BookableStaffDirectory, AreaDirectory, ClientDirectory, ---------
// --- usecase.ItemDurationReader -------------------------------------------

func (f *fakeBookingStack) BookableStaff(_ context.Context, accountID string) (int, bool, bool, error) {
	buffer, bookable := f.buffers[accountID]
	// The slot arithmetic reads both "no buffer" and "buffer 0" as zero minutes of gap, so this
	// double reports the value it was given and its presence together.
	return buffer, bookable, bookable, nil
}

func (f *fakeBookingStack) BookableStaffOfArea(_ context.Context, areaID string) ([]string, error) {
	return append([]string(nil), f.areaStaff[areaID]...), nil
}

func (f *fakeBookingStack) AreaByName(_ context.Context, name string) (domain.Area, bool, error) {
	for _, area := range f.areas {
		if area.Name == name {
			return area, true, nil
		}
	}
	return domain.Area{}, false, nil
}

func (f *fakeBookingStack) ClientExistsByID(_ context.Context, id string) (bool, error) {
	return f.clients[id], nil
}

func (f *fakeBookingStack) GetCatalogItem(_ context.Context, id string) (dto.CatalogItemRecord, bool, error) {
	item, found := f.items[id]
	return item, found, nil
}

// bookingsFixture is the transport with the four booking tools wired the way the
// composition root wires them: the REAL use case over the doubles.
type bookingsFixture struct {
	*ports
	handler http.Handler
	stack   *fakeBookingStack
	uc      *usecase.Bookings
}

// configuredBookingZone is the business zone of a wired business.
func configuredBookingZone(location *time.Location) usecase.BusinessZone {
	return usecase.BusinessZone{Location: location, Configured: true}
}

// newBookingsFixture builds the handler with the booking tools, one bookable staff
// account working Monday 9-13, service_min=30, one area and one known client.
func newBookingsFixture(t *testing.T) *bookingsFixture {
	t.Helper()
	return newBookingsFixtureWithZone(t, configuredBookingZone(time.UTC))
}

// newBookingsFixtureWithZone is the same fixture with an explicit business zone.
func newBookingsFixtureWithZone(t *testing.T, zone usecase.BusinessZone) *bookingsFixture {
	t.Helper()

	ports := newPorts()
	ports.resolver.add(bookingAdminCaller, auth.Caller{ID: bookingAdminID, Name: "Admin", Role: auth.RoleAdmin})
	ports.resolver.add(bookingClientCaller, auth.Caller{ID: bookingClientID, Name: "Cliente", Role: auth.RoleClient})

	stack := newFakeBookingStack()
	stack.buffers[bookingStaffID] = 0
	stack.minutes[domain.KindService] = 30
	stack.minutes[domain.KindOnsite] = 90
	stack.minutes[domain.KindDelivery] = 45
	stack.schedule[bookingStaffID] = []domain.ScheduleEntry{
		{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60},
	}
	stack.areas[bookingAreaID] = domain.Area{ID: bookingAreaID, Name: "ventas"}
	stack.areaStaff[bookingAreaID] = []string{bookingStaffID}
	stack.clients[bookingClientID] = true

	uc, err := usecase.NewBookings(usecase.BookingDeps{
		Bookings:  stack,
		Reader:    stack,
		Schedules: stack,
		Profiles:  stack,
		Staff:     stack,
		Areas:     stack,
		Clients:   stack,
		Catalog:   stack,
		Addresses: stack,
		Zone:      zone,
	})
	if err != nil {
		t.Fatalf("NewBookings() error inesperado: %v", err)
	}

	handler, err := mcp.NewHandler(mcp.Dependencies{
		CallerResolver: ports.resolver,
		RegisterClient: ports.register,
		Bookings: &mcp.BookingDependencies{
			Availability: uc,
			Create:       uc,
			Cancel:       uc,
			Reschedule:   uc,
			Agenda:       uc,
		},
	})
	if err != nil {
		t.Fatalf("NewHandler() = %v, se espera un handler", err)
	}
	return &bookingsFixture{ports: ports, handler: handler, stack: stack, uc: uc}
}

// availabilityWire is the wire shape of get_availability.
type availabilityWire struct {
	DurationMin int    `json:"duration_min"`
	From        string `json:"from"`
	To          string `json:"to"`
	Staff       []struct {
		AccountID string   `json:"account_id"`
		Slots     []string `json:"slots"`
	} `json:"staff"`
	NextSlot  string `json:"next_slot"`
	AccountID string `json:"account_id"`
}

// bookingWire is the wire shape of one appointment.
type bookingWire struct {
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

// agendaWire is the wire shape of list_agenda.
type agendaWire struct {
	From    string            `json:"from"`
	To      string            `json:"to"`
	Entries []agendaEntryWire `json:"entries"`
}

// agendaEntryWire is one appointment as the agenda lists it.
type agendaEntryWire struct {
	bookingWire
	Day string `json:"day"`
}

// TestBookingToolsAreAnnouncedToTheRolesThatMayCallThem pins the first barrier of the
// double RBAC on the wire: every RESOLVED role sees the four tools — a client books its
// own appointment, the staff works its agenda, admin/owner act on any — and an identity
// the database does not know sees none of them and is refused before a handler runs.
//
// A zero Access declaration would remove a tool from every tools/list silently, which
// is exactly the wiring bug this test is here to catch.
func TestBookingToolsAreAnnouncedToTheRolesThatMayCallThem(t *testing.T) {
	fixture := newBookingsFixture(t)

	for _, callerID := range []string{ownerCaller, bookingAdminCaller, staffCaller, bookingClientCaller} {
		names := listTools(t, fixture.handler, callerID)
		for _, want := range bookingToolNames {
			if !contains(names, want) {
				t.Fatalf("tools de %q = %v, falta %q", callerID, names, want)
			}
		}
	}

	// The unknown sender: the §3.8 chain rejects it, so nothing may be announced and
	// nothing may be executed (RF2: -32000 sin ejecutar nada).
	const unknownCaller = "+5491100099999"
	names := listTools(t, fixture.handler, unknownCaller)
	for _, hidden := range bookingToolNames {
		if contains(names, hidden) {
			t.Fatalf("tools de un remitente desconocido = %v, %q no debe anunciarse", names, hidden)
		}
	}

	response := callTool(t, fixture.handler, unknownCaller, bookingAvailabilityTool,
		`{"kind":"servicio","staff_id":"`+bookingStaffID+`"}`)
	if response.Error == nil || response.Error.Code != -32000 {
		t.Fatalf("tools/call de un remitente desconocido = %+v, se esperaba -32000", response.Error)
	}
	if code := response.dataCode(t); code != "unknown_caller" {
		t.Fatalf("data.code = %q, se esperaba unknown_caller", code)
	}
	if fixture.stack.availability != 0 {
		t.Fatal("el remitente desconocido llegó al caso de uso: el gate del registro debía rechazarlo antes")
	}
}

// TestBookingDecodersRejectMalformedPayloads pins the argument contract of the four
// tools: a value of the wrong type, an undeclared key (a "role" nobody may claim), a
// missing required field and a contradictory pair are protocol rejections with the
// documented data.code — never a business call with a defaulted argument.
func TestBookingDecodersRejectMalformedPayloads(t *testing.T) {
	fixture := newBookingsFixture(t)
	validStart := bookingInstant(10, 0)

	cases := map[string]struct {
		tool      string
		arguments string
	}{
		"create sin clase":            {bookingCreateTool, `{"starts_at":"` + validStart + `","staff_id":"` + bookingStaffID + `"}`},
		"create sin inicio":           {bookingCreateTool, `{"kind":"servicio","staff_id":"` + bookingStaffID + `"}`},
		"create con staff no textual": {bookingCreateTool, `{"kind":"servicio","starts_at":"` + validStart + `","staff_id":7}`},
		"create con coordenada mala":  {bookingCreateTool, `{"kind":"domicilio","starts_at":"` + validStart + `","address":"Calle 1","lat":"-34.6"}`},
		"create con clave extra":      {bookingCreateTool, `{"kind":"servicio","starts_at":"` + validStart + `","role":"owner"}`},
		"create con cliente extra":    {bookingCreateTool, `{"kind":"servicio","starts_at":"` + validStart + `","cliente_id":"x"}`},
		"cancel sin id":               {bookingCancelTool, `{}`},
		"cancel con id no textual":    {bookingCancelTool, `{"booking_id":42}`},
		"reschedule sin inicio":       {bookingRescheduleTool, `{"booking_id":"` + bookingIDActive + `"}`},
		"reschedule con clave extra":  {bookingRescheduleTool, `{"booking_id":"` + bookingIDActive + `","starts_at":"` + validStart + `","staff_id":"x"}`},
		"availability sin clase":      {bookingAvailabilityTool, `{"staff_id":"` + bookingStaffID + `"}`},
		"availability con area+staff": {bookingAvailabilityTool, `{"kind":"servicio","staff_id":"` + bookingStaffID + `","area":"ventas","extra":1}`},
		"availability to y horizonte": {bookingAvailabilityTool, `{"kind":"servicio","staff_id":"` + bookingStaffID + `","to":"2026-03-03T00:00:00.000Z","horizon_days":2}`},
		"availability horizonte 0":    {bookingAvailabilityTool, `{"kind":"servicio","staff_id":"` + bookingStaffID + `","horizon_days":0}`},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			response := callTool(t, fixture.handler, ownerCaller, tc.tool, tc.arguments)
			if response.Error == nil {
				t.Fatalf("%s con argumentos inválidos = nil error, se esperaba un rechazo", tc.tool)
			}
			if response.Error.Code != -32602 {
				t.Fatalf("%s code = %d, se esperaba -32602 (invalid params)", tc.tool, response.Error.Code)
			}
			if code := response.dataCode(t); code != "invalid_arguments" {
				t.Fatalf("data.code = %q, se esperaba invalid_arguments", code)
			}
			if len(fixture.stack.writes) != 0 || len(fixture.stack.cancels) != 0 || len(fixture.stack.reschedules) != 0 {
				t.Fatalf("un payload inválido llegó al caso de uso: %+v / %+v / %+v",
					fixture.stack.writes, fixture.stack.cancels, fixture.stack.reschedules)
			}
		})
	}
}

// TestCreateBookingBoundsNotes pins the maxLength the create_booking schema PUBLISHES
// (advisory R1-notes-schema-length, review-a7ca1b824b88fd06): a contract announced in the
// input schema and not enforced by the decoder is not a contract, it is a suggestion the
// caller discovers is false after the note is already stored.
//
// The two arms are the boundary itself: 2000 characters are accepted and stored, 2001 are
// refused as invalid_arguments and nothing is written. The literal is the number the
// schema below declares, so the day one of the two moves this test is what notices.
func TestCreateBookingBoundsNotes(t *testing.T) {
	t.Run("2000 caracteres se aceptan", func(t *testing.T) {
		fixture := newBookingsFixture(t)
		notes := strings.Repeat("n", 2000)

		response := callTool(t, fixture.handler, bookingClientCaller, bookingCreateTool,
			`{"kind":"servicio","starts_at":"`+bookingInstant(10, 0)+`","staff_id":"`+bookingStaffID+`","notes":"`+notes+`"}`)
		if response.Error != nil {
			t.Fatalf("notes de 2000 caracteres = %+v, se esperaba que se acepte", response.Error)
		}
		if len(fixture.stack.writes) != 1 {
			t.Fatalf("escrituras = %d, se esperaba 1", len(fixture.stack.writes))
		}
		if stored := len(fixture.stack.writes[0].Notes); stored != 2000 {
			t.Fatalf("notes almacenadas = %d caracteres, se esperaban 2000", stored)
		}
	})

	t.Run("2001 caracteres se rechazan sin escribir", func(t *testing.T) {
		fixture := newBookingsFixture(t)
		notes := strings.Repeat("n", 2001)

		response := callTool(t, fixture.handler, bookingClientCaller, bookingCreateTool,
			`{"kind":"servicio","starts_at":"`+bookingInstant(10, 0)+`","staff_id":"`+bookingStaffID+`","notes":"`+notes+`"}`)
		if response.Error == nil || response.Error.Code != -32602 {
			t.Fatalf("notes de 2001 caracteres = %+v, se esperaba -32602 (invalid params)", response.Error)
		}
		if code := response.dataCode(t); code != "invalid_arguments" {
			t.Fatalf("data.code = %q, se esperaba invalid_arguments", code)
		}
		if response.Error.Message == "" {
			t.Fatal("el rechazo no trae el mensaje en español que el caller debe leer")
		}
		if len(fixture.stack.writes) != 0 {
			t.Fatalf("escrituras = %d, se esperaba 0 (un rechazo no escribe)", len(fixture.stack.writes))
		}
	})
}

// TestBookingToolsSurfaceSemanticRejections pins the second barrier over the wire: the
// business rejection the use case phrased arrives with its own data.code and its Spanish
// text, and an internal failure collapses to the generic error without leaking the
// driver's words.
func TestBookingToolsSurfaceSemanticRejections(t *testing.T) {
	t.Run("el solapamiento es un rechazo semántico y no escribe", func(t *testing.T) {
		fixture := newBookingsFixture(t)
		fixture.stack.insertErr = domain.ErrBookingOverlap

		response := callTool(t, fixture.handler, bookingClientCaller, bookingCreateTool,
			`{"kind":"servicio","starts_at":"`+bookingInstant(10, 0)+`","staff_id":"`+bookingStaffID+`"}`)
		if response.Error == nil || response.Error.Code != -32002 {
			t.Fatalf("solapamiento = %+v, se esperaba -32002", response.Error)
		}
		if code := response.dataCode(t); code != string(usecase.CodeBookingSlotTaken) {
			t.Fatalf("data.code = %q, se esperaba %q", code, usecase.CodeBookingSlotTaken)
		}
		if response.Error.Message == "" {
			t.Fatal("el rechazo no trae el mensaje en español que el cliente debe leer")
		}
		if len(fixture.stack.bookings) != 0 {
			t.Fatalf("reservas almacenadas = %d, se esperaba 0 (un rechazo no escribe)", len(fixture.stack.bookings))
		}
	})

	t.Run("un cliente no puede reservar para otro", func(t *testing.T) {
		fixture := newBookingsFixture(t)
		fixture.stack.clients[otherBookingClient] = true

		response := callTool(t, fixture.handler, bookingClientCaller, bookingCreateTool,
			`{"client_id":"`+otherBookingClient+`","kind":"servicio","starts_at":"`+bookingInstant(10, 0)+`","staff_id":"`+bookingStaffID+`"}`)
		if response.Error == nil || response.Error.Code != -32002 {
			t.Fatalf("reserva para otro cliente = %+v, se esperaba -32002", response.Error)
		}
		if code := response.dataCode(t); code != string(usecase.CodeRoleNotAllowed) {
			t.Fatalf("data.code = %q, se esperaba %q", code, usecase.CodeRoleNotAllowed)
		}
	})

	t.Run("una reserva ajena no confirma que exista", func(t *testing.T) {
		fixture := newBookingsFixture(t)
		fixture.stack.bookings[bookingIDActive] = domain.Booking{
			ID: bookingIDActive, ClientID: otherBookingClient, AccountID: bookingStaffID,
			Kind: domain.KindService, StartsAt: bookingInstant(10, 0), EndsAt: bookingInstant(10, 30),
			State: domain.BookingStateActive,
		}

		response := callTool(t, fixture.handler, bookingClientCaller, bookingCancelTool,
			`{"booking_id":"`+bookingIDActive+`"}`)
		if response.Error == nil || response.Error.Code != -32002 {
			t.Fatalf("cancelar una reserva ajena = %+v, se esperaba -32002", response.Error)
		}
		if code := response.dataCode(t); code != string(usecase.CodeBookingNotFound) {
			t.Fatalf("data.code = %q, se esperaba %q", code, usecase.CodeBookingNotFound)
		}
		if len(fixture.stack.cancels) != 0 {
			t.Fatal("el uso de la reserva ajena llegó al store")
		}
	})

	t.Run("un fallo interno se colapsa sin filtrar detalles", func(t *testing.T) {
		fixture := newBookingsFixture(t)
		fixture.stack.insertErr = errFakeDriver

		response := callTool(t, fixture.handler, ownerCaller, bookingCreateTool,
			`{"client_id":"`+bookingClientID+`","kind":"servicio","starts_at":"`+bookingInstant(10, 0)+`","staff_id":"`+bookingStaffID+`"}`)
		if response.Error == nil || response.Error.Code != -32603 {
			t.Fatalf("fallo interno = %+v, se esperaba -32603", response.Error)
		}
		if response.Error.Message != "error interno del servidor" {
			t.Fatalf("mensaje = %q, se esperaba el error interno genérico", response.Error.Message)
		}
	})
}

// TestAvailabilityWindowIsComputedInTheBusinessZone is the property that matters for the
// business timezone: the weekly minutes are WALL-CLOCK time in the business zone, so the
// same schedule of the same staff offers DIFFERENT instants in a zone three hours behind
// UTC than in UTC. A tool that bucketed the day in UTC would answer the second column.
func TestAvailabilityWindowIsComputedInTheBusinessZone(t *testing.T) {
	utcMinusThree := time.FixedZone("UTC-3", -3*60*60)

	call := func(t *testing.T, zone usecase.BusinessZone) []string {
		t.Helper()
		fixture := newBookingsFixtureWithZone(t, zone)
		response := callTool(t, fixture.handler, bookingClientCaller, bookingAvailabilityTool,
			`{"kind":"servicio","staff_id":"`+bookingStaffID+
				`","from":"2026-03-02T00:00:00.000Z","to":"2026-03-03T00:00:00.000Z"}`)

		var output availabilityWire
		structuredContent(t, response, &output)
		if output.From != "2026-03-02T00:00:00.000Z" || output.To != "2026-03-03T00:00:00.000Z" {
			t.Fatalf("ventana devuelta = (%s, %s), se esperaba la solicitada", output.From, output.To)
		}
		if len(output.Staff) != 1 || output.Staff[0].AccountID != bookingStaffID {
			t.Fatalf("staff = %+v, se esperaba el staff pedido", output.Staff)
		}
		return output.Staff[0].Slots
	}

	local := call(t, configuredBookingZone(utcMinusThree))
	wantLocal := []string{
		bookingInstant(12, 0), bookingInstant(12, 30), bookingInstant(13, 0), bookingInstant(13, 30),
		bookingInstant(14, 0), bookingInstant(14, 30), bookingInstant(15, 0), bookingInstant(15, 30),
	}
	assertBookingSlots(t, local, wantLocal)

	utc := call(t, configuredBookingZone(time.UTC))
	wantUTC := []string{
		bookingInstant(9, 0), bookingInstant(9, 30), bookingInstant(10, 0), bookingInstant(10, 30),
		bookingInstant(11, 0), bookingInstant(11, 30), bookingInstant(12, 0), bookingInstant(12, 30),
	}
	assertBookingSlots(t, utc, wantUTC)

	if len(local) == len(utc) && local[0] == utc[0] {
		t.Fatal("las dos zonas ofrecieron el mismo primer slot: el día se está agrupando fuera de la zona del negocio")
	}
}

// TestAvailabilityDefaultsToTheHorizon pins that the tool produces "now" and the horizon
// itself (the use case never reads the clock): with no window in the payload the answer
// is a bounded horizon that starts now.
func TestAvailabilityDefaultsToTheHorizon(t *testing.T) {
	fixture := newBookingsFixture(t)
	before := time.Now().UTC()

	response := callTool(t, fixture.handler, bookingClientCaller, bookingAvailabilityTool,
		`{"kind":"servicio","staff_id":"`+bookingStaffID+`"}`)
	var output availabilityWire
	structuredContent(t, response, &output)

	from, err := time.Parse(domain.InstantLayout, output.From)
	if err != nil {
		t.Fatalf("from ilegible: %v (%q)", err, output.From)
	}
	to, err := time.Parse(domain.InstantLayout, output.To)
	if err != nil {
		t.Fatalf("to ilegible: %v (%q)", err, output.To)
	}
	if from.Before(before.Add(-time.Minute)) || from.After(time.Now().UTC().Add(time.Minute)) {
		t.Fatalf("from = %s, se esperaba el instante de la llamada", output.From)
	}
	if horizon := to.Sub(from); horizon != 7*24*time.Hour {
		t.Fatalf("horizonte = %v, se esperaba 7 días por defecto", horizon)
	}
}

// TestAvailabilityRefusesBothCriteriaAndNeither pins RF10's staff-or-area exclusivity at
// the boundary the conversation reaches: naming both discards one of two explicit
// arguments silently, and naming neither leaves nobody to book with. Both are semantic
// rejections with their own code, and neither reaches the slot arithmetic.
func TestAvailabilityRefusesBothCriteriaAndNeither(t *testing.T) {
	fixture := newBookingsFixture(t)

	cases := map[string]struct {
		arguments string
		wantCode  usecase.ErrorCode
	}{
		"staff y área a la vez": {
			arguments: `{"kind":"servicio","staff_id":"` + bookingStaffID + `","area":"ventas"}`,
			wantCode:  usecase.CodeUnknownBookingSelection,
		},
		"ni staff ni área": {
			arguments: `{"kind":"servicio"}`,
			wantCode:  usecase.CodeBookableStaffNotFound,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			response := callTool(t, fixture.handler, bookingClientCaller, bookingAvailabilityTool, tc.arguments)
			if response.Error == nil || response.Error.Code != -32002 {
				t.Fatalf("respuesta = %+v, se esperaba -32002", response.Error)
			}
			if code := response.dataCode(t); code != string(tc.wantCode) {
				t.Fatalf("data.code = %q, se esperaba %q", code, tc.wantCode)
			}
		})
	}
}

// TestBookingLifecycleOverTheWire pins the three writes end to end: the created
// appointment carries the resolved window and the caller's own client, the cancellation
// answers the cancelled row, and the reschedule answers the NEW row while the previous
// one becomes history.
func TestBookingLifecycleOverTheWire(t *testing.T) {
	fixture := newBookingsFixture(t)

	created := callTool(t, fixture.handler, bookingClientCaller, bookingCreateTool,
		`{"kind":"servicio","starts_at":"`+bookingInstant(10, 0)+`","staff_id":"`+bookingStaffID+`"}`)
	var appointment bookingWire
	structuredContent(t, created, &appointment)
	if appointment.State != string(domain.BookingStateActive) {
		t.Fatalf("estado = %q, se esperaba 'activa'", appointment.State)
	}
	if appointment.ClientID != bookingClientID || appointment.AccountID != bookingStaffID {
		t.Fatalf("reserva = %+v, se esperaba el cliente propio y el staff pedido", appointment)
	}
	if appointment.StartsAt != bookingInstant(10, 0) || appointment.EndsAt != bookingInstant(10, 30) {
		t.Fatalf("ventana = (%s, %s), se esperaba 30 minutos desde las 10:00", appointment.StartsAt, appointment.EndsAt)
	}
	if appointment.DurationMin != 30 {
		t.Fatalf("duration_min = %d, se esperaba 30 (service_min)", appointment.DurationMin)
	}

	cancelled := callTool(t, fixture.handler, bookingClientCaller, bookingCancelTool,
		`{"booking_id":"`+appointment.ID+`"}`)
	var cancellation bookingWire
	structuredContent(t, cancelled, &cancellation)
	if cancellation.State != string(domain.BookingStateCancelled) {
		t.Fatalf("estado tras cancelar = %q, se esperaba 'cancelada'", cancellation.State)
	}
	if cancellation.ID != appointment.ID {
		t.Fatalf("id cancelado = %q, se esperaba %q", cancellation.ID, appointment.ID)
	}

	rescheduled := callTool(t, fixture.handler, ownerCaller, bookingCreateTool,
		`{"client_id":"`+bookingClientID+`","kind":"servicio","starts_at":"`+bookingInstant(11, 0)+`","staff_id":"`+bookingStaffID+`"}`)
	var second bookingWire
	structuredContent(t, rescheduled, &second)

	moved := callTool(t, fixture.handler, ownerCaller, bookingRescheduleTool,
		`{"booking_id":"`+second.ID+`","starts_at":"`+bookingInstant(12, 0)+`"}`)
	var rescheduledRow bookingWire
	structuredContent(t, moved, &rescheduledRow)
	if rescheduledRow.ID == second.ID {
		t.Fatal("la reprogramación devolvió la fila vieja: la reserva vigente es la nueva")
	}
	if rescheduledRow.StartsAt != bookingInstant(12, 0) || rescheduledRow.EndsAt != bookingInstant(12, 30) {
		t.Fatalf("ventana reprogramada = (%s, %s), se esperaba 30 minutos desde las 12:00",
			rescheduledRow.StartsAt, rescheduledRow.EndsAt)
	}
	if rescheduledRow.State != string(domain.BookingStateActive) {
		t.Fatalf("estado = %q, se esperaba 'activa'", rescheduledRow.State)
	}
}

// TestBookingDependenciesAreWiredAsAWhole pins the construction rule: a nil set means
// "this handler has no booking tools", a partially wired set refuses construction, and a
// nil use case inside a wired set is refused too — never a server that fails per request.
func TestBookingDependenciesAreWiredAsAWhole(t *testing.T) {
	ports := newPorts()
	stack := newFakeBookingStack()
	uc, err := usecase.NewBookings(usecase.BookingDeps{
		Bookings: stack, Reader: stack, Schedules: stack, Profiles: stack,
		Staff: stack, Areas: stack, Clients: stack, Catalog: stack, Addresses: stack,
		Zone: configuredBookingZone(time.UTC),
	})
	if err != nil {
		t.Fatalf("NewBookings() error inesperado: %v", err)
	}

	t.Run("sin reservas no hay tools", func(t *testing.T) {
		handler, err := mcp.NewHandler(mcp.Dependencies{CallerResolver: ports.resolver, RegisterClient: ports.register})
		if err != nil {
			t.Fatalf("NewHandler() error inesperado: %v", err)
		}
		names := listTools(t, handler, ownerCaller)
		for _, hidden := range bookingToolNames {
			if contains(names, hidden) {
				t.Fatalf("tools sin reservas cableadas = %v, %q no debe anunciarse", names, hidden)
			}
		}
	})

	partial := map[string]*mcp.BookingDependencies{
		"sin disponibilidad": {Create: uc, Cancel: uc, Reschedule: uc, Agenda: uc},
		"sin alta":           {Availability: uc, Cancel: uc, Reschedule: uc, Agenda: uc},
		"sin cancelación":    {Availability: uc, Create: uc, Reschedule: uc, Agenda: uc},
		"sin reprogramación": {Availability: uc, Create: uc, Cancel: uc, Agenda: uc},
		"sin agenda":         {Availability: uc, Create: uc, Cancel: uc, Reschedule: uc},
		"con un caso nil":    {Availability: uc, Create: uc, Cancel: uc, Agenda: nil},
	}
	for name, deps := range partial {
		t.Run(name, func(t *testing.T) {
			handler, err := mcp.NewHandler(mcp.Dependencies{
				CallerResolver: ports.resolver,
				RegisterClient: ports.register,
				Bookings:       deps,
			})
			if err == nil || handler != nil {
				t.Fatalf("NewHandler() = (%v, %v), una superficie de reservas parcial debe rehusarse", handler, err)
			}
		})
	}
}

// TestAgendaWindowIsAppliedInTheBusinessZone is the property of list_agenda that the
// business timezone decides: an agenda is a set of BUSINESS days, so both the window it
// reads and the day it labels each appointment with are expressed in the business zone.
//
// The same appointment (02:00Z) and the same requested range are sent to a business three
// hours behind UTC and to a business on UTC: the first one answers that it belongs to
// 2026-01-31 and reads from the local midnight of the previous day; the second one answers
// 2026-02-01. An agenda bucketed in UTC would give both businesses the second column.
func TestAgendaWindowIsAppliedInTheBusinessZone(t *testing.T) {
	utcMinusThree := time.FixedZone("UTC-3", -3*60*60)

	// 02:00Z: 23:00 of the previous day in a business three hours behind UTC.
	const nearMidnight = "2026-02-01T02:00:00.000Z"

	call := func(t *testing.T, zone usecase.BusinessZone) agendaWire {
		t.Helper()
		fixture := newBookingsFixtureWithZone(t, zone)
		fixture.stack.bookings[bookingIDActive] = domain.Booking{
			ID: bookingIDActive, ClientID: bookingClientID, AccountID: bookingStaffID,
			Kind:     domain.KindService,
			StartsAt: nearMidnight, EndsAt: "2026-02-01T02:30:00.000Z",
			State: domain.BookingStateActive,
		}

		response := callTool(t, fixture.handler, bookingClientCaller, bookingAgendaTool,
			`{"from":"2026-01-31T00:00:00.000Z","to":"2026-02-02T00:00:00.000Z"}`)
		var output agendaWire
		structuredContent(t, response, &output)
		if len(output.Entries) != 1 {
			t.Fatalf("entradas = %+v, se esperaba la reserva cerca de la medianoche", output.Entries)
		}
		return output
	}

	local := call(t, configuredBookingZone(utcMinusThree))
	if local.From != "2026-01-30T03:00:00.000Z" || local.To != "2026-02-02T03:00:00.000Z" {
		t.Fatalf("ventana de UTC-3 = (%s, %s), se esperaban las medianoches del negocio",
			local.From, local.To)
	}
	if local.Entries[0].Day != "2026-01-31" {
		t.Fatalf("día en UTC-3 = %q, se esperaba 2026-01-31 (23:00 del día anterior)", local.Entries[0].Day)
	}
	if local.Entries[0].StartsAt != nearMidnight {
		t.Fatalf("inicio = %q, se esperaba el instante canónico %q", local.Entries[0].StartsAt, nearMidnight)
	}
	if local.Entries[0].DurationMin != 30 {
		t.Fatalf("duration_min = %d, se esperaba 30", local.Entries[0].DurationMin)
	}

	utc := call(t, configuredBookingZone(time.UTC))
	if utc.From != "2026-01-31T00:00:00.000Z" || utc.To != "2026-02-02T00:00:00.000Z" {
		t.Fatalf("ventana de UTC = (%s, %s), se esperaban las medianoches UTC", utc.From, utc.To)
	}
	if utc.Entries[0].Day != "2026-02-01" {
		t.Fatalf("día en UTC = %q, se esperaba 2026-02-01", utc.Entries[0].Day)
	}

	if local.Entries[0].Day == utc.Entries[0].Day {
		t.Fatal("las dos zonas etiquetaron la reserva con el mismo día: la agenda se está agrupando fuera de la zona del negocio")
	}
}

// TestAgendaNarrowsByRoleOverTheWire pins the second barrier on the wire: the narrowing is
// the use case's (a client reads its own appointments, the staff its own agenda, admin/owner
// the business), and asking for somebody else's agenda is a semantic rejection with the
// permission code — never an empty list.
func TestAgendaNarrowsByRoleOverTheWire(t *testing.T) {
	otherClientBooking := "88888888-8888-4888-8888-000000000801"

	newFixture := func(t *testing.T) *bookingsFixture {
		t.Helper()
		fixture := newBookingsFixture(t)
		fixture.stack.bookings[bookingIDActive] = domain.Booking{
			ID: bookingIDActive, ClientID: bookingClientID, AccountID: bookingStaffID,
			Kind: domain.KindService, StartsAt: bookingInstant(10, 0), EndsAt: bookingInstant(10, 30),
			State: domain.BookingStateActive,
		}
		fixture.stack.bookings[otherClientBooking] = domain.Booking{
			ID: otherClientBooking, ClientID: otherBookingClient, AccountID: bookingStaffID,
			Kind: domain.KindService, StartsAt: bookingInstant(11, 0), EndsAt: bookingInstant(11, 30),
			State: domain.BookingStateActive,
		}
		return fixture
	}

	t.Run("el cliente ve solo lo suyo", func(t *testing.T) {
		fixture := newFixture(t)
		var output agendaWire
		structuredContent(t, callTool(t, fixture.handler, bookingClientCaller, bookingAgendaTool, `{}`), &output)
		if len(output.Entries) != 1 || output.Entries[0].ID != bookingIDActive {
			t.Fatalf("agenda del cliente = %+v, se esperaba solo su reserva", output.Entries)
		}
	})

	t.Run("el staff ve su agenda", func(t *testing.T) {
		fixture := newFixture(t)
		var output agendaWire
		structuredContent(t, callTool(t, fixture.handler, staffCaller, bookingAgendaTool, `{}`), &output)
		if len(output.Entries) != 2 {
			t.Fatalf("agenda del staff = %+v, se esperaban las dos reservas de su agenda", output.Entries)
		}
	})

	t.Run("el owner ve el negocio entero", func(t *testing.T) {
		fixture := newFixture(t)
		var output agendaWire
		structuredContent(t, callTool(t, fixture.handler, ownerCaller, bookingAgendaTool, `{}`), &output)
		if len(output.Entries) != 2 {
			t.Fatalf("agenda del owner = %+v, se esperaban las dos reservas", output.Entries)
		}
		if output.Entries[0].ID != bookingIDActive || output.Entries[1].ID != otherClientBooking {
			t.Fatalf("orden = %+v, se esperaba ascendente por inicio", output.Entries)
		}
	})

	t.Run("el cliente no puede pedir la agenda de un staff", func(t *testing.T) {
		fixture := newFixture(t)
		response := callTool(t, fixture.handler, bookingClientCaller, bookingAgendaTool,
			`{"staff_id":"`+bookingStaffID+`"}`)
		if response.Error == nil || response.Error.Code != -32002 {
			t.Fatalf("respuesta = %+v, se esperaba -32002", response.Error)
		}
		if code := response.dataCode(t); code != string(usecase.CodeRoleNotAllowed) {
			t.Fatalf("data.code = %q, se esperaba %q", code, usecase.CodeRoleNotAllowed)
		}
		if fixture.stack.agendaReads != 0 {
			t.Fatalf("lecturas de agenda = %d, se esperaba 0 (el rechazo no consulta)", fixture.stack.agendaReads)
		}
	})
}

// TestAgendaDecoderRejectsMalformedPayloads pins the argument contract of list_agenda: an
// undeclared key, a value of the wrong type, an unreadable window or two contradictory ways
// of bounding it are protocol rejections with the documented data.code, and none of them
// reaches the agenda read.
func TestAgendaDecoderRejectsMalformedPayloads(t *testing.T) {
	cases := map[string]string{
		"clave extra":          `{"staff_id":"` + bookingStaffID + `","role":"owner"}`,
		"cliente no textual":   `{"client_id":7}`,
		"ventana e horizonte":  `{"to":"2026-03-03T00:00:00.000Z","horizon_days":2}`,
		"horizonte cero":       `{"horizon_days":0}`,
		"horizonte no entero":  `{"horizon_days":"7"}`,
		"horizonte fuera tope": `{"horizon_days":61}`,
	}

	for name, arguments := range cases {
		t.Run(name, func(t *testing.T) {
			fixture := newBookingsFixture(t)
			response := callTool(t, fixture.handler, ownerCaller, bookingAgendaTool, arguments)
			if response.Error == nil || response.Error.Code != -32602 {
				t.Fatalf("list_agenda con argumentos inválidos = %+v, se esperaba -32602", response.Error)
			}
			if code := response.dataCode(t); code != "invalid_arguments" {
				t.Fatalf("data.code = %q, se esperaba invalid_arguments", code)
			}
			if fixture.stack.agendaReads != 0 {
				t.Fatalf("lecturas de agenda = %d, se esperaba 0 (un payload inválido no consulta)", fixture.stack.agendaReads)
			}
		})
	}
}

// TestAgendaRefusesWithoutABusinessTimezone pins the degradation T4a fixed on the fifth
// tool: a business that never configured its zone still serves every other surface, and the
// agenda rejects with the same Spanish semantic error as the other four tools — naming the
// configuration and its remedy — instead of answering in a silent UTC.
func TestAgendaRefusesWithoutABusinessTimezone(t *testing.T) {
	fixture := newBookingsFixtureWithZone(t, usecase.BusinessZone{})

	response := callTool(t, fixture.handler, ownerCaller, bookingAgendaTool, `{}`)
	if response.Error == nil || response.Error.Code != -32002 {
		t.Fatalf("list_agenda sin zona = %+v, se esperaba -32002", response.Error)
	}
	if code := response.dataCode(t); code != string(usecase.CodeBusinessTimezoneMissing) {
		t.Fatalf("data.code = %q, se esperaba %q", code, usecase.CodeBusinessTimezoneMissing)
	}
	if !strings.Contains(response.Error.Message, "setup --timezone") {
		t.Fatalf("mensaje = %q, debe nombrar la configuración que falta y su remedio", response.Error.Message)
	}
	if fixture.stack.agendaReads != 0 {
		t.Fatalf("lecturas de agenda = %d, se esperaba 0 sin zona configurada", fixture.stack.agendaReads)
	}
}

// assertBookingSlots compares the offered slots in order.
func assertBookingSlots(t *testing.T, got, want []string) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("slots = %v (%d), se esperaban %v (%d)", got, len(got), want, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("slot %d = %q, se esperaba %q (lista: %v)", i, got[i], want[i], got)
		}
	}
}

// --- T5: the schedule administration surface -------------------------------

// The four administration tools of the bookable staff's availability (RF10, T5).
const (
	setStaffScheduleTool    = "set_staff_schedule"
	addHoursExceptionTool   = "add_hours_exception"
	removeExceptionTool     = "remove_hours_exception"
	listStaffScheduleTool   = "list_staff_schedule"
	scheduleExceptionIDSeed = "77777777-7777-4777-8777-000000000901"
)

// scheduleAdminToolNames is the administration surface this suite pins.
var scheduleAdminToolNames = []string{
	setStaffScheduleTool,
	addHoursExceptionTool,
	removeExceptionTool,
	listStaffScheduleTool,
}

// scheduleAdminFixture wires the REAL administration use case over the booking doubles, the
// way the composition root wires it, and mounts it as its own dependency set.
type scheduleAdminFixture struct {
	*ports
	handler http.Handler
	stack   *fakeBookingStack
	admin   *usecase.ScheduleAdmin
}

// newScheduleAdminFixture builds a server whose only RF10 surface is the administration
// one: one bookable staff account (Ana, bookingStaffID) working Monday 9–13, service_min=30.
func newScheduleAdminFixture(t *testing.T) *scheduleAdminFixture {
	t.Helper()

	ports := newPorts()
	ports.resolver.add(bookingAdminCaller, auth.Caller{ID: bookingAdminID, Name: "Admin", Role: auth.RoleAdmin})
	ports.resolver.add(bookingClientCaller, auth.Caller{ID: bookingClientID, Name: "Cliente", Role: auth.RoleClient})

	stack := newFakeBookingStack()
	stack.buffers[bookingStaffID] = 0
	stack.minutes[domain.KindService] = 30
	stack.minutes[domain.KindOnsite] = 90
	stack.minutes[domain.KindDelivery] = 45
	stack.schedule[bookingStaffID] = []domain.ScheduleEntry{
		{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60},
	}

	admin, err := usecase.NewScheduleAdmin(usecase.ScheduleAdminDeps{
		Schedules: stack,
		Staff:     stack,
		Profiles:  stack,
		Calendar:  stack,
	})
	if err != nil {
		t.Fatalf("NewScheduleAdmin() error inesperado: %v", err)
	}

	handler, err := mcp.NewHandler(mcp.Dependencies{
		CallerResolver: ports.resolver,
		RegisterClient: ports.register,
		ScheduleAdmin: &mcp.ScheduleAdminDependencies{
			Set:             admin,
			AddException:    admin,
			RemoveException: admin,
			List:            admin,
		},
	})
	if err != nil {
		t.Fatalf("NewHandler() = %v, se espera un handler", err)
	}
	return &scheduleAdminFixture{ports: ports, handler: handler, stack: stack, admin: admin}
}

// scheduleWire is the wire shape of list_staff_schedule and set_staff_schedule.
type scheduleWire struct {
	StaffID   string `json:"staff_id"`
	BufferMin int    `json:"buffer_min"`
	Windows   []struct {
		Weekday  int `json:"weekday"`
		StartMin int `json:"start_min"`
		EndMin   int `json:"end_min"`
	} `json:"windows"`
	Exceptions []struct {
		ID        string `json:"id"`
		Kind      string `json:"kind"`
		StartDate string `json:"start_date"`
		EndDate   string `json:"end_date"`
		StartMin  *int   `json:"start_min"`
		EndMin    *int   `json:"end_min"`
	} `json:"exceptions"`
}

// TestScheduleAdminToolsAreAnnouncedOnlyToOwnerAndAdmin pins the FIRST barrier of the
// double RBAC on the wire: the four administration tools exist for owner and admin, and for
// nobody else. A staff member sees neither the tools nor a way in — invoking one answers the
// registry's refusal BEFORE the handler runs, so its own schedule cannot be edited through
// this surface (the explicit non-goal of T5).
func TestScheduleAdminToolsAreAnnouncedOnlyToOwnerAndAdmin(t *testing.T) {
	fixture := newScheduleAdminFixture(t)

	for _, callerID := range []string{ownerCaller, bookingAdminCaller} {
		names := listTools(t, fixture.handler, callerID)
		for _, want := range scheduleAdminToolNames {
			if !contains(names, want) {
				t.Fatalf("tools de %q = %v, falta %q", callerID, names, want)
			}
		}
	}

	for _, callerID := range []string{staffCaller, bookingClientCaller} {
		names := listTools(t, fixture.handler, callerID)
		for _, hidden := range scheduleAdminToolNames {
			if contains(names, hidden) {
				t.Fatalf("tools de %q = %v, %q no debe anunciarse", callerID, names, hidden)
			}
		}
	}

	// The gate refuses the CALL, not only the announcement. The staff member naming its own
	// account is the case that matters: the transport must not let it reach the use case. The
	// client is refused the same way, with the same class.
	for _, callerID := range []string{staffCaller, bookingClientCaller} {
		response := callTool(t, fixture.handler, callerID, setStaffScheduleTool,
			`{"staff_id":"`+bookingStaffID+`","windows":[]}`)
		if response.Error == nil || response.Error.Code != -32000 {
			t.Fatalf("set_staff_schedule de %q = %+v, se esperaba -32000", callerID, response.Error)
		}
		if code := response.dataCode(t); code != "role_not_allowed" {
			t.Fatalf("data.code = %q, se esperaba role_not_allowed", code)
		}
	}
	if got := fixture.stack.schedule[bookingStaffID]; len(got) != 1 {
		t.Fatalf("horario del staff = %v, el rechazo no debía tocar el horario", got)
	}
}

// TestScheduleAdminDecodersRejectMalformedPayloads pins the argument contract at the
// boundary: a payload with an undeclared key, a window that is not an object, a missing
// required argument or a non-integer minute is a protocol -32602 and never reaches the use
// case. The vocabulary of a KIND stays in the domain (see the next test).
func TestScheduleAdminDecodersRejectMalformedPayloads(t *testing.T) {
	cases := []struct {
		tool      string
		arguments string
	}{
		{setStaffScheduleTool, `{"windows":[]}`},
		{setStaffScheduleTool, `{"staff_id":"` + bookingStaffID + `","role":"owner"}`},
		{setStaffScheduleTool, `{"staff_id":"` + bookingStaffID + `","windows":"9-13"}`},
		{setStaffScheduleTool, `{"staff_id":"` + bookingStaffID + `","windows":[{"weekday":1,"start_min":540}]}`},
		{setStaffScheduleTool, `{"staff_id":"` + bookingStaffID + `","windows":[{"weekday":1,"start_min":"540","end_min":780}]}`},
		{setStaffScheduleTool, `{"staff_id":"` + bookingStaffID + `","buffer_min":"30"}`},
		{setStaffScheduleTool, `{"staff_id":"` + bookingStaffID + `","windows":[],"buffer_min":-1}`},
		{setStaffScheduleTool, `{"staff_id":"` + bookingStaffID + `","windows":[],"buffer_min":1441}`},
		{setStaffScheduleTool, `{"staff_id":"` + bookingStaffID + `","windows":[{"weekday":7,"start_min":540,"end_min":780}]}`},
		{setStaffScheduleTool, `{"staff_id":"` + bookingStaffID + `","windows":[{"weekday":1,"start_min":1440,"end_min":1500}]}`},
		{addHoursExceptionTool, `{"kind":"bloqueo","start_date":"2026-12-25","end_date":"2026-12-25"}`},
		{addHoursExceptionTool, `{"staff_id":"` + bookingStaffID + `","start_date":"2026-12-25","end_date":"2026-12-25"}`},
		{addHoursExceptionTool, `{"staff_id":"` + bookingStaffID + `","kind":"bloqueo","end_date":"2026-12-25"}`},
		{addHoursExceptionTool, `{"staff_id":"` + bookingStaffID + `","kind":"bloqueo","start_date":"2026-12-25","end_date":"2026-12-25","start_min":"600"}`},
		{removeExceptionTool, `{"staff_id":"` + bookingStaffID + `"}`},
		{removeExceptionTool, `{"exception_id":"` + scheduleExceptionIDSeed + `"}`},
		{listStaffScheduleTool, `{}`},
		{listStaffScheduleTool, `{"staff_id":"` + bookingStaffID + `","limit":7}`},
	}

	for _, tc := range cases {
		t.Run(tc.tool+" "+tc.arguments, func(t *testing.T) {
			fixture := newScheduleAdminFixture(t)
			response := callTool(t, fixture.handler, ownerCaller, tc.tool, tc.arguments)
			if response.Error == nil || response.Error.Code != -32602 {
				t.Fatalf("%s con argumentos inválidos = %+v, se esperaba -32602", tc.tool, response.Error)
			}
			if code := response.dataCode(t); code != "invalid_arguments" {
				t.Fatalf("data.code = %q, se esperaba invalid_arguments", code)
			}
			if len(fixture.stack.scheduleWrites) != 0 || len(fixture.stack.savedExceptions) != 0 {
				t.Fatal("un payload inválido escribió: los decoders debían rechazarlo antes")
			}
		})
	}
}

// TestScheduleAdminSemanticRejectionsCrossWithTheirCode pins the third fact of the wire:
// a business rejection keeps its own data.code, so the agent can branch on it without
// parsing Spanish prose. The four classes this surface can produce are covered: an invalid
// week, an invalid exception (its direction is the domain's vocabulary), a buffer that
// leaves no room for a slot, and a staff account that cannot take appointments.
func TestScheduleAdminSemanticRejectionsCrossWithTheirCode(t *testing.T) {
	cases := []struct {
		name      string
		tool      string
		arguments string
		wantCode  usecase.ErrorCode
	}{
		{
			name:      "una semana con dos ventanas solapadas",
			tool:      setStaffScheduleTool,
			arguments: `{"staff_id":"` + bookingStaffID + `","windows":[{"weekday":1,"start_min":540,"end_min":780},{"weekday":1,"start_min":700,"end_min":900}]}`,
			wantCode:  domain.CodeInvalidSchedule,
		},
		{
			name:      "un tipo de excepción fuera del vocabulario",
			tool:      addHoursExceptionTool,
			arguments: `{"staff_id":"` + bookingStaffID + `","kind":"vacaciones","start_date":"2026-12-25","end_date":"2026-12-25"}`,
			wantCode:  domain.CodeInvalidHoursException,
		},
		{
			name:      "un buffer que deja el día inalcanzable",
			tool:      setStaffScheduleTool,
			arguments: `{"staff_id":"` + bookingStaffID + `","windows":[],"buffer_min":1440}`,
			wantCode:  domain.CodeInvalidBufferMin,
		},
		{
			name:      "un staff que no es agendable",
			tool:      listStaffScheduleTool,
			arguments: `{"staff_id":"` + bookingClientID + `"}`,
			wantCode:  usecase.CodeBookableStaffNotFound,
		},
		{
			name:      "una excepción que no existe",
			tool:      removeExceptionTool,
			arguments: `{"staff_id":"` + bookingStaffID + `","exception_id":"` + scheduleExceptionIDSeed + `"}`,
			wantCode:  usecase.CodeHoursExceptionNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newScheduleAdminFixture(t)
			response := callTool(t, fixture.handler, ownerCaller, tc.tool, tc.arguments)
			if response.Error == nil || response.Error.Code != -32002 {
				t.Fatalf("%s = %+v, se esperaba -32002 (rechazo de negocio)", tc.tool, response.Error)
			}
			if code := response.dataCode(t); code != string(tc.wantCode) {
				t.Fatalf("data.code = %q, se esperaba %q", code, tc.wantCode)
			}
			if strings.TrimSpace(response.Error.Message) == "" {
				t.Fatal("el rechazo llegó sin mensaje: el caller tiene que poder leerlo")
			}
		})
	}
}

// TestScheduleAdminRoundTripsThroughTheWire pins the whole surface end to end: the owner
// sends a week with a buffer, reads it back, adds an exception of each direction, lists
// them ordered, and removes one. What the tool answers is what the next call reads.
func TestScheduleAdminRoundTripsThroughTheWire(t *testing.T) {
	fixture := newScheduleAdminFixture(t)

	set := callTool(t, fixture.handler, ownerCaller, setStaffScheduleTool,
		`{"staff_id":"`+bookingStaffID+`",`+
			`"windows":[{"weekday":2,"start_min":840,"end_min":1020},{"weekday":2,"start_min":540,"end_min":780}],`+
			`"buffer_min":15}`)
	if set.Error != nil {
		t.Fatalf("set_staff_schedule = %+v, se esperaba una respuesta", set.Error)
	}
	var setResult struct {
		StructuredContent scheduleWire `json:"structuredContent"`
	}
	if err := json.Unmarshal(set.Result, &setResult); err != nil {
		t.Fatalf("result ilegible: %v (%s)", err, set.Result)
	}
	stored := setResult.StructuredContent
	if stored.StaffID != bookingStaffID || stored.BufferMin != 15 {
		t.Fatalf("respuesta = (%q, %d), se esperaba (%q, 15)", stored.StaffID, stored.BufferMin, bookingStaffID)
	}
	if len(stored.Windows) != 2 {
		t.Fatalf("ventanas = %d, se esperaban 2", len(stored.Windows))
	}
	// Canonical order: weekday and then start minute, whatever the array said.
	if stored.Windows[0].StartMin != 540 || stored.Windows[1].StartMin != 840 {
		t.Fatalf("ventanas = %+v, se esperaba el orden canónico (540 y después 840)", stored.Windows)
	}

	block := callTool(t, fixture.handler, ownerCaller, addHoursExceptionTool,
		`{"staff_id":"`+bookingStaffID+`","kind":"bloqueo","start_date":"2026-12-24","end_date":"2026-12-31","start_min":600,"end_min":720}`)
	if block.Error != nil {
		t.Fatalf("add_hours_exception(bloqueo) = %+v, se esperaba una respuesta", block.Error)
	}
	var blockResult struct {
		StructuredContent struct {
			ID        string `json:"id"`
			Kind      string `json:"kind"`
			StartDate string `json:"start_date"`
			StartMin  *int   `json:"start_min"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(block.Result, &blockResult); err != nil {
		t.Fatalf("result ilegible: %v (%s)", err, block.Result)
	}
	if blockResult.StructuredContent.Kind != "bloqueo" || blockResult.StructuredContent.ID == "" {
		t.Fatalf("excepción guardada = %+v, se esperaba un bloqueo con id", blockResult.StructuredContent)
	}
	if blockResult.StructuredContent.StartMin == nil || *blockResult.StructuredContent.StartMin != 600 {
		t.Fatalf("start_min = %v, se esperaba 600", blockResult.StructuredContent.StartMin)
	}

	extra := callTool(t, fixture.handler, ownerCaller, addHoursExceptionTool,
		`{"staff_id":"`+bookingStaffID+`","kind":"extra","start_date":"2026-12-05","end_date":"2026-12-05","start_min":600,"end_min":840}`)
	if extra.Error != nil {
		t.Fatalf("add_hours_exception(extra) = %+v, se esperaba una respuesta", extra.Error)
	}

	list := callTool(t, fixture.handler, ownerCaller, listStaffScheduleTool,
		`{"staff_id":"`+bookingStaffID+`"}`)
	if list.Error != nil {
		t.Fatalf("list_staff_schedule = %+v, se esperaba una respuesta", list.Error)
	}
	var listResult struct {
		StructuredContent scheduleWire `json:"structuredContent"`
	}
	if err := json.Unmarshal(list.Result, &listResult); err != nil {
		t.Fatalf("result ilegible: %v (%s)", err, list.Result)
	}
	listed := listResult.StructuredContent
	if len(listed.Windows) != 2 || listed.BufferMin != 15 {
		t.Fatalf("horario listado = %+v, se esperaban las dos ventanas y el buffer 15", listed)
	}
	if len(listed.Exceptions) != 2 {
		t.Fatalf("excepciones listadas = %+v, se esperaban las dos", listed.Exceptions)
	}
	// Ordered by start date: the December 5th extra comes before the December 24th block.
	if listed.Exceptions[0].Kind != "extra" || listed.Exceptions[1].Kind != "bloqueo" {
		t.Fatalf("orden de excepciones = %+v, se esperaba extra y después bloqueo", listed.Exceptions)
	}

	remove := callTool(t, fixture.handler, ownerCaller, removeExceptionTool,
		`{"staff_id":"`+bookingStaffID+`","exception_id":"`+blockResult.StructuredContent.ID+`"}`)
	if remove.Error != nil {
		t.Fatalf("remove_hours_exception = %+v, se esperaba una respuesta", remove.Error)
	}

	list = callTool(t, fixture.handler, ownerCaller, listStaffScheduleTool,
		`{"staff_id":"`+bookingStaffID+`"}`)
	if err := json.Unmarshal(list.Result, &listResult); err != nil {
		t.Fatalf("result ilegible: %v (%s)", err, list.Result)
	}
	if len(listResult.StructuredContent.Exceptions) != 1 {
		t.Fatalf("excepciones tras borrar = %+v, se esperaba una", listResult.StructuredContent.Exceptions)
	}
}

// --- T6: the fused paths the DoD verified by halves -------------------------

// TestDeliveryBookingUsesTheBusinessWindowAndTheItemAsContext pins RF10's delivery
// criterion END TO END over the wire (odd/tasks/bookings.md S1, criterion 7): a delivery
// of a product the business sells without an online store is booked with kind=delivery,
// sized by the BUSINESS's delivery window (`delivery_min` of the business profile), and
// carrying the sold product as context.
//
// The three facts are asserted together because none of them alone is the criterion: the
// window is `delivery_min` and nothing else (40 minutes here, while service_min is 30 and
// onsite_min 90 — and a catalog PRODUCT cannot state a duration at all: catalog
// validation refuses it and the schema CHECK enforces `kind='servicio' OR duration_min IS
// NULL`), the `catalog_item_id` is stored AND echoed, and the address travels with the
// appointment. The negative arm asks the same question from the other side: with
// `delivery_min` unconfigured the SAME call is refused by the delivery-specific semantic
// rejection and nothing is written — the item is context, never the source of the window.
func TestDeliveryBookingUsesTheBusinessWindowAndTheItemAsContext(t *testing.T) {
	const (
		productID = "99999999-9999-4999-8999-0000000000c1"
		address   = "Av. Siempreviva 742, timbre 3"
	)

	// seedProduct stores the sold product: a 'producto' item that states no duration,
	// which is the only shape the catalog accepts for one.
	seedProduct := func(stack *fakeBookingStack) {
		stack.items[productID] = dto.CatalogItemRecord{
			ID: productID, Kind: dto.CatalogKindProducto, Name: "Repuesto de bomba de agua",
		}
	}
	arguments := `{"kind":"delivery","starts_at":"` + bookingInstant(10, 0) + `",` +
		`"staff_id":"` + bookingStaffID + `","address":"` + address + `",` +
		`"catalog_item_id":"` + productID + `"}`

	t.Run("con delivery_min la ventana es la del negocio", func(t *testing.T) {
		fixture := newBookingsFixture(t)
		fixture.stack.minutes[domain.KindDelivery] = 40
		seedProduct(fixture.stack)

		response := callTool(t, fixture.handler, bookingClientCaller, bookingCreateTool, arguments)
		var created bookingWire
		structuredContent(t, response, &created)

		if created.Kind != string(domain.KindDelivery) {
			t.Fatalf("clase = %q, se esperaba %q", created.Kind, domain.KindDelivery)
		}
		if created.StartsAt != bookingInstant(10, 0) || created.EndsAt != bookingInstant(10, 40) {
			t.Fatalf("ventana = (%s, %s), se esperaban 40 minutos desde las 10:00 (delivery_min), no otra duración",
				created.StartsAt, created.EndsAt)
		}
		if created.DurationMin != 40 {
			t.Fatalf("duration_min = %d, se esperaba 40 (delivery_min)", created.DurationMin)
		}
		if created.CatalogItemID != productID {
			t.Fatalf("catalog_item_id devuelto = %q, se esperaba el ítem vendido %q", created.CatalogItemID, productID)
		}
		if created.Address != address {
			t.Fatalf("dirección devuelta = %q, se esperaba %q", created.Address, address)
		}
		if created.ClientID != bookingClientID {
			t.Fatalf("cliente = %q, se esperaba el caller %q", created.ClientID, bookingClientID)
		}

		// The stored row is what the next read sees: a delivery with the item frozen as
		// context, the address it has to reach and the business window.
		if len(fixture.stack.writes) != 1 {
			t.Fatalf("escrituras = %d, se esperaba 1", len(fixture.stack.writes))
		}
		stored := fixture.stack.writes[0]
		if stored.Kind != domain.KindDelivery || stored.CatalogItemID != productID {
			t.Fatalf("fila almacenada = (clase %q, ítem %q), se esperaba (%q, %q)",
				stored.Kind, stored.CatalogItemID, domain.KindDelivery, productID)
		}
		if stored.Address != address {
			t.Fatalf("dirección almacenada = %q, se esperaba %q", stored.Address, address)
		}
		starts, err := time.Parse(domain.InstantLayout, stored.StartsAt)
		if err != nil {
			t.Fatalf("inicio almacenado ilegible: %v (%q)", err, stored.StartsAt)
		}
		ends, err := time.Parse(domain.InstantLayout, stored.EndsAt)
		if err != nil {
			t.Fatalf("fin almacenado ilegible: %v (%q)", err, stored.EndsAt)
		}
		if window := ends.Sub(starts); window != 40*time.Minute {
			t.Fatalf("ventana almacenada = %v, se esperaban 40 minutos (delivery_min)", window)
		}
	})

	t.Run("sin delivery_min el mismo delivery se rechaza y no escribe", func(t *testing.T) {
		fixture := newBookingsFixture(t)
		seedProduct(fixture.stack)
		delete(fixture.stack.minutes, domain.KindDelivery)

		response := callTool(t, fixture.handler, bookingClientCaller, bookingCreateTool, arguments)
		if response.Error == nil || response.Error.Code != -32002 {
			t.Fatalf("delivery sin delivery_min = %+v, se esperaba -32002 (rechazo de negocio)", response.Error)
		}
		if code := response.dataCode(t); code != string(domain.CodeBookingDurationNotConfigured) {
			t.Fatalf("data.code = %q, se esperaba %q", code, domain.CodeBookingDurationNotConfigured)
		}
		// The rejection has to name the class that is missing: the operator's only signal
		// about which of the three durations to configure is this sentence.
		if !strings.Contains(response.Error.Message, string(domain.KindDelivery)) {
			t.Fatalf("mensaje = %q, debe nombrar la clase %q que no está configurada",
				response.Error.Message, domain.KindDelivery)
		}
		if len(fixture.stack.writes) != 0 {
			t.Fatalf("escrituras = %d, se esperaba 0 (un rechazo no escribe; el ítem no aporta duración)",
				len(fixture.stack.writes))
		}
	})
}

// TestAreaAvailabilityAndDomicilioCreationFuseOnTheSameMember pins the FUSED path of
// RF10's domicilio criterion (criterion 6): the availability read by AREA answers the
// earliest slot of any bookable member, and the creation by the SAME area with
// kind=domicilio and the client's address lands on the member that OWNS that slot.
//
// The fixture is built for exactly the ambiguity that makes the fuse worth testing: the
// rotation-first member of the area (Beto) opens its day at 10:00, while Ana opens at
// 9:00 — so the earliest slot belongs to the SECOND member of the rotation. A creation
// that returned the rotation head, or that offered one agenda and booked another, would
// hand the client a technician who was never offered.
//
// The appointment itself must read as a domicilio: the class, the address the client
// sent, the 90 minutes of `onsite_min`, and the CALLER's own client.
func TestAreaAvailabilityAndDomicilioCreationFuseOnTheSameMember(t *testing.T) {
	const (
		rotationFirstStaff = "44444444-4444-4444-8444-0000000000c1"
		address            = "Calle Falsa 123, piso 2"
	)

	fixture := newBookingsFixture(t)
	fixture.stack.buffers[rotationFirstStaff] = 0
	fixture.stack.schedule[rotationFirstStaff] = []domain.ScheduleEntry{
		{Weekday: 1, StartMin: 10 * 60, EndMin: 14 * 60},
	}
	fixture.stack.areaStaff[bookingAreaID] = []string{rotationFirstStaff, bookingStaffID}

	offered := callTool(t, fixture.handler, bookingClientCaller, bookingAvailabilityTool,
		`{"kind":"domicilio","area":"ventas","from":"`+bookingInstant(9, 0)+`","to":"`+bookingInstant(14, 0)+`"}`)
	var availability availabilityWire
	structuredContent(t, offered, &availability)

	if availability.NextSlot != bookingInstant(9, 0) {
		t.Fatalf("próximo slot del área = %q, se esperaba %q (Ana abre a las 9:00)",
			availability.NextSlot, bookingInstant(9, 0))
	}
	if availability.AccountID != bookingStaffID {
		t.Fatalf("staff del próximo slot = %q, se esperaba %q (el dueño del horario ofrecido)",
			availability.AccountID, bookingStaffID)
	}

	created := callTool(t, fixture.handler, bookingClientCaller, bookingCreateTool,
		`{"kind":"domicilio","area":"ventas","starts_at":"`+availability.NextSlot+`",`+
			`"address":"`+address+`"}`)
	var appointment bookingWire
	structuredContent(t, created, &appointment)

	// The fuse: whoever the availability said owns the slot is the member the appointment
	// is assigned to — the two tools are one decision, not two.
	if appointment.AccountID != availability.AccountID {
		t.Fatalf("staff asignado = %q, se esperaba %q (el que ofreció el slot)",
			appointment.AccountID, availability.AccountID)
	}
	if appointment.AccountID != bookingStaffID {
		t.Fatalf("staff asignado = %q, se esperaba %q y no el primero de la rotación (%q)",
			appointment.AccountID, bookingStaffID, rotationFirstStaff)
	}
	if appointment.Kind != string(domain.KindOnsite) {
		t.Fatalf("clase = %q, se esperaba %q", appointment.Kind, domain.KindOnsite)
	}
	if appointment.Address != address {
		t.Fatalf("dirección devuelta = %q, se esperaba la del cliente %q", appointment.Address, address)
	}
	if appointment.StartsAt != availability.NextSlot {
		t.Fatalf("inicio = %q, se esperaba el slot ofrecido %q", appointment.StartsAt, availability.NextSlot)
	}
	if appointment.EndsAt != bookingInstant(10, 30) || appointment.DurationMin != 90 {
		t.Fatalf("ventana = (%s, duración %d), se esperaban 90 minutos desde las 9:00 (onsite_min)",
			appointment.EndsAt, appointment.DurationMin)
	}
	if appointment.ClientID != bookingClientID {
		t.Fatalf("cliente = %q, se esperaba el caller %q", appointment.ClientID, bookingClientID)
	}

	if len(fixture.stack.writes) != 1 {
		t.Fatalf("escrituras = %d, se esperaba 1", len(fixture.stack.writes))
	}
	stored := fixture.stack.writes[0]
	if stored.AccountID != bookingStaffID || stored.Kind != domain.KindOnsite || stored.Address != address {
		t.Fatalf("fila almacenada = (staff %q, clase %q, dirección %q), se esperaba (%q, %q, %q)",
			stored.AccountID, stored.Kind, stored.Address, bookingStaffID, domain.KindOnsite, address)
	}
	if stored.ClientID != bookingClientID {
		t.Fatalf("cliente almacenado = %q, se esperaba el caller %q", stored.ClientID, bookingClientID)
	}
}

// TestCreateBookingEchoesTheAddressAndTheCoordinates pins the repo side of RF10's
// criterion 8 ("la reserva congela dirección y coordenadas y confirma la dirección en
// texto"): confirming the address in text is Hermes reading it back to the client, so the
// answer of create_booking has to CARRY the address the caller sent — and the coordinates
// when it sent them — for BOTH classes that have a place. Without the echo the agent has
// nothing to read back and that step of the criterion is unverifiable from this product.
//
// The echo is asserted against what was WRITTEN as well: a response that echoed the
// request while storing something else would confirm an address nobody has.
func TestCreateBookingEchoesTheAddressAndTheCoordinates(t *testing.T) {
	const (
		address = "Av. Corrientes 1234, 5º B"
		lat     = -34.603684
		lng     = -58.411234
	)

	cases := []struct {
		name     string
		kind     domain.BookingKind
		wantEnds string
		wantMin  int
	}{
		{name: "domicilio", kind: domain.KindOnsite, wantEnds: bookingInstant(11, 30), wantMin: 90},
		{name: "delivery", kind: domain.KindDelivery, wantEnds: bookingInstant(10, 45), wantMin: 45},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newBookingsFixture(t)

			response := callTool(t, fixture.handler, bookingClientCaller, bookingCreateTool,
				`{"kind":"`+string(tc.kind)+`","starts_at":"`+bookingInstant(10, 0)+`",`+
					`"staff_id":"`+bookingStaffID+`","address":"`+address+`",`+
					`"lat":-34.603684,"lng":-58.411234}`)
			var created bookingWire
			structuredContent(t, response, &created)

			if created.Address != address {
				t.Fatalf("dirección devuelta = %q, se esperaba %q (es lo que el agente lee de vuelta al cliente)",
					created.Address, address)
			}
			if created.Lat == nil || created.Lng == nil {
				t.Fatalf("coordenadas devueltas = (%v, %v), se esperaban las que el cliente compartió",
					created.Lat, created.Lng)
			}
			if *created.Lat != lat || *created.Lng != lng {
				t.Fatalf("coordenadas devueltas = (%v, %v), se esperaban (%v, %v)",
					*created.Lat, *created.Lng, lat, lng)
			}
			if created.Kind != string(tc.kind) || created.DurationMin != tc.wantMin || created.EndsAt != tc.wantEnds {
				t.Fatalf("reserva devuelta = (clase %q, duración %d, fin %s), se esperaba (%q, %d, %s)",
					created.Kind, created.DurationMin, created.EndsAt, tc.kind, tc.wantMin, tc.wantEnds)
			}

			if len(fixture.stack.writes) != 1 {
				t.Fatalf("escrituras = %d, se esperaba 1", len(fixture.stack.writes))
			}
			stored := fixture.stack.writes[0]
			if stored.Address != address {
				t.Fatalf("dirección almacenada = %q, se esperaba %q", stored.Address, address)
			}
			if stored.Lat == nil || stored.Lng == nil || *stored.Lat != lat || *stored.Lng != lng {
				t.Fatalf("coordenadas almacenadas = (%v, %v), se esperaban (%v, %v) congeladas",
					stored.Lat, stored.Lng, lat, lng)
			}
		})
	}
}

// TestCreateBookingPreFillsTheAddressTheClientShared pins the RF10 pre-fill (T7) at the
// transport boundary: a `domicilio` booking that carries no address of its own is created
// with the place the client shared when it registered, and the answer echoes it — that echo
// is the verifiable base of the "confirma la dirección en texto" step.
//
// The precedence is asserted on the second arm: an address the caller sends always wins, so
// the pre-fill can never overwrite what the agent just read back from the client.
func TestCreateBookingPreFillsTheAddressTheClientShared(t *testing.T) {
	fixture := newBookingsFixture(t)
	lat, lng := -34.603684, -58.411234
	fixture.stack.clientPlaces[bookingClientID] = usecase.ClientAddress{
		Address: "Av. Corrientes 1234, 5º B",
		Lat:     &lat,
		Lng:     &lng,
	}

	t.Run("la reserva hereda la dirección del cliente", func(t *testing.T) {
		response := callTool(t, fixture.handler, bookingClientCaller, bookingCreateTool,
			`{"kind":"domicilio","starts_at":"`+bookingInstant(10, 0)+`","staff_id":"`+bookingStaffID+`"}`)
		var created bookingWire
		structuredContent(t, response, &created)

		if created.Address != "Av. Corrientes 1234, 5º B" {
			t.Fatalf("dirección devuelta = %q, se esperaba la que el cliente compartió al registrarse", created.Address)
		}
		if created.Lat == nil || *created.Lat != -34.603684 {
			t.Fatalf("latitud devuelta = %v, se esperaba la congelada del cliente", created.Lat)
		}
		if len(fixture.stack.writes) != 1 {
			t.Fatalf("reservas escritas = %d, se esperaba 1", len(fixture.stack.writes))
		}
		stored := fixture.stack.writes[0]
		if stored.Address != "Av. Corrientes 1234, 5º B" {
			t.Fatalf("dirección almacenada = %q, se esperaba la del cliente", stored.Address)
		}
	})

	t.Run("la dirección del request gana sobre la del cliente", func(t *testing.T) {
		response := callTool(t, fixture.handler, bookingClientCaller, bookingCreateTool,
			`{"kind":"domicilio","starts_at":"`+bookingInstant(12, 0)+`","staff_id":"`+bookingStaffID+`",`+
				`"address":"Otra calle 999"}`)
		var created bookingWire
		structuredContent(t, response, &created)
		if created.Address != "Otra calle 999" {
			t.Fatalf("dirección devuelta = %q, se esperaba la del request (la pre-carga no pisa lo que el caller manda)", created.Address)
		}
	})
}
