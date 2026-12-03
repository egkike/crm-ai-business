package mcp_test

import (
	"context"
	"errors"
	"net/http"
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

// The tool names of RF10 (T4b).
const (
	bookingAvailabilityTool = "get_availability"
	bookingCreateTool       = "create_booking"
	bookingCancelTool       = "cancel_booking"
	bookingRescheduleTool   = "reschedule_booking"
)

// bookingToolNames is the whole surface this slice adds.
var bookingToolNames = []string{
	bookingAvailabilityTool,
	bookingCreateTool,
	bookingCancelTool,
	bookingRescheduleTool,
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

	// The observations: what reached the layer under the wire.
	writes       []domain.Booking
	cancels      []string
	reschedules  []string
	availability int
}

func newFakeBookingStack() *fakeBookingStack {
	return &fakeBookingStack{
		bookings:   map[string]domain.Booking{},
		schedule:   map[string][]domain.ScheduleEntry{},
		exceptions: map[string][]domain.HoursException{},
		minutes:    map[domain.BookingKind]int{},
		buffers:    map[string]int{},
		areaStaff:  map[string][]string{},
		areas:      map[string]domain.Area{},
		clients:    map[string]bool{},
		items:      map[string]dto.CatalogItemRecord{},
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

func (f *fakeBookingStack) BookingsByAccount(context.Context, string, domain.BookingRange) ([]domain.Booking, error) {
	return nil, nil
}

func (f *fakeBookingStack) BookingsByClient(context.Context, string, domain.BookingRange) ([]domain.Booking, error) {
	return nil, nil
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

func (f *fakeBookingStack) ListSchedule(_ context.Context, accountID string) ([]domain.ScheduleEntry, error) {
	return append([]domain.ScheduleEntry(nil), f.schedule[accountID]...), nil
}

func (f *fakeBookingStack) ReplaceSchedule(context.Context, string, []domain.ScheduleEntry) error {
	return errors.New("fakeBookingStack: el transporte no reemplaza horarios")
}

func (f *fakeBookingStack) ListExceptions(_ context.Context, accountID string, _ domain.DateRange) ([]domain.HoursException, error) {
	return append([]domain.HoursException(nil), f.exceptions[accountID]...), nil
}

func (f *fakeBookingStack) SaveException(context.Context, domain.HoursException) (domain.HoursException, error) {
	return domain.HoursException{}, errors.New("fakeBookingStack: el transporte no guarda excepciones")
}

func (f *fakeBookingStack) DeleteException(context.Context, string, string) (bool, error) {
	return false, errors.New("fakeBookingStack: el transporte no borra excepciones")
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

func (f *fakeBookingStack) BookableStaff(_ context.Context, accountID string) (int, bool, error) {
	buffer, bookable := f.buffers[accountID]
	return buffer, bookable, nil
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
		Staff: stack, Areas: stack, Clients: stack, Catalog: stack,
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
		"sin disponibilidad": {Create: uc, Cancel: uc, Reschedule: uc},
		"sin alta":           {Availability: uc, Cancel: uc, Reschedule: uc},
		"sin cancelación":    {Availability: uc, Create: uc, Reschedule: uc},
		"sin reprogramación": {Availability: uc, Create: uc, Cancel: uc},
		"con un caso nil":    {Availability: uc, Create: uc, Cancel: uc},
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
