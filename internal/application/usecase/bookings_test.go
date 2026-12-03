package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file pins the application layer of RF10 (T3): creation, cancellation,
// rescheduling and availability of appointments on bookable staff, with the double
// RBAC of AGENTS.md and the semantic rejections the client reads.
//
// The doubles are answerable, not smart: the overlap guard is the adapter's
// (internal/repository/bookings.go pins it against a real file), so the fake store
// here only replays the verdict it is configured with and records what it was asked
// to write. What these tests decide is the orchestration — who may write, which
// staff is chosen, which duration wins and what the client reads on a rejection.

// The identities of the booking tests.
const (
	bookingClient = "aaaaaaaa-aaaa-4aaa-8aaa-0000000000a1"
	otherClient   = "bbbbbbbb-bbbb-4bbb-8bbb-0000000000b1"
	anaStaff      = "cccccccc-cccc-4ccc-8ccc-0000000000c1"
	betoStaff     = "dddddddd-dddd-4ddd-8ddd-0000000000d1"
	ownerAccount  = "eeeeeeee-eeee-4eee-8eee-0000000000e1"
	bookingArea   = "ffffffff-ffff-4fff-8fff-0000000000f1"
)

// The fixture day is 2026-03-02, a Monday (weekday 1). The business timezone is UTC
// in these tests: it is a wiring dependency (BookingDeps.Zone), not a fact of the use
// case. One test wires the fixture WITHOUT a zone, because that is the state of a
// business that has not run its bootstrap yet.

// at returns the canonical instant of a clock time on the fixture day.
func at(hour, minute int) string {
	return time.Date(2026, time.March, 2, hour, minute, 0, 0, time.UTC).Format(domain.InstantLayout)
}

// atTime returns the same instant as a time.Time (the availability query's window).
func atTime(hour, minute int) time.Time {
	return time.Date(2026, time.March, 2, hour, minute, 0, 0, time.UTC)
}

// bookingCaller builds a resolved caller.
func bookingCaller(id string, role auth.Role) auth.Caller {
	return auth.Caller{ID: id, Name: "Prueba", Role: role}
}

// --- doubles ---------------------------------------------------------------

// fakeBookingStore is the write side of the port: it stores what it is given and
// replays the overlap verdict it is configured with.
type fakeBookingStore struct {
	rows      map[string]domain.Booking
	insertErr error
	cancelErr error

	inserted    []domain.Booking
	cancelled   []string
	rescheduled []rescheduleCall
}

// rescheduleCall records one reschedule attempt.
type rescheduleCall struct {
	previousID string
	next       domain.Booking
}

func newFakeBookingStore() *fakeBookingStore {
	return &fakeBookingStore{rows: map[string]domain.Booking{}}
}

func (f *fakeBookingStore) InsertBooking(_ context.Context, booking domain.Booking) error {
	f.inserted = append(f.inserted, booking)
	if f.insertErr != nil {
		return f.insertErr
	}
	f.rows[booking.ID] = booking
	return nil
}

func (f *fakeBookingStore) CancelBooking(_ context.Context, id string) (domain.Booking, bool, error) {
	f.cancelled = append(f.cancelled, id)
	if f.cancelErr != nil {
		return domain.Booking{}, false, f.cancelErr
	}
	booking, found := f.rows[id]
	if !found {
		return domain.Booking{}, false, nil
	}
	if booking.State == domain.BookingStateActive {
		booking.State = domain.BookingStateCancelled
		f.rows[id] = booking
	}
	return booking, true, nil
}

func (f *fakeBookingStore) RescheduleBooking(_ context.Context, previousID string, next domain.Booking) (domain.Booking, bool, error) {
	f.rescheduled = append(f.rescheduled, rescheduleCall{previousID: previousID, next: next})
	if f.insertErr != nil {
		return domain.Booking{}, false, f.insertErr
	}
	previous, found := f.rows[previousID]
	if !found || previous.State != domain.BookingStateActive {
		return domain.Booking{}, false, nil
	}
	previous.State = domain.BookingStateRescheduled
	f.rows[previousID] = previous
	f.rows[next.ID] = next
	return next, true, nil
}

func (f *fakeBookingStore) BookingsByAccount(context.Context, string, domain.BookingRange) ([]domain.Booking, error) {
	return nil, nil
}

func (f *fakeBookingStore) BookingsByClient(context.Context, string, domain.BookingRange) ([]domain.Booking, error) {
	return nil, nil
}

// fakeBookingReader is the read side: the stored rows and the occupancy of a window.
type fakeBookingReader struct {
	byID    map[string]domain.Booking
	inRange []domain.Booking

	windows  []domain.BookingRange
	accounts [][]string
}

func newFakeBookingReader() *fakeBookingReader {
	return &fakeBookingReader{byID: map[string]domain.Booking{}}
}

func (f *fakeBookingReader) BookingByID(_ context.Context, id string) (domain.Booking, bool, error) {
	booking, found := f.byID[id]
	return booking, found, nil
}

func (f *fakeBookingReader) BookingsInRange(_ context.Context, accountIDs []string, window domain.BookingRange) ([]domain.Booking, error) {
	f.accounts = append(f.accounts, accountIDs)
	f.windows = append(f.windows, window)

	booked := map[string]bool{}
	for _, accountID := range accountIDs {
		booked[accountID] = true
	}
	matches := make([]domain.Booking, 0, len(f.inRange))
	for _, booking := range f.inRange {
		if booked[booking.AccountID] {
			matches = append(matches, booking)
		}
	}
	return matches, nil
}

// fakeSchedules is the ScheduleStore double: the week and the exceptions per account.
type fakeSchedules struct {
	schedule   map[string][]domain.ScheduleEntry
	exceptions map[string][]domain.HoursException

	dateRanges []domain.DateRange
}

func newFakeSchedules() *fakeSchedules {
	return &fakeSchedules{
		schedule:   map[string][]domain.ScheduleEntry{},
		exceptions: map[string][]domain.HoursException{},
	}
}

func (f *fakeSchedules) ListSchedule(_ context.Context, accountID string) ([]domain.ScheduleEntry, error) {
	return f.schedule[accountID], nil
}

func (f *fakeSchedules) ReplaceSchedule(context.Context, string, []domain.ScheduleEntry) error {
	return nil
}

func (f *fakeSchedules) ListExceptions(_ context.Context, accountID string, window domain.DateRange) ([]domain.HoursException, error) {
	f.dateRanges = append(f.dateRanges, window)
	return f.exceptions[accountID], nil
}

func (f *fakeSchedules) SaveException(_ context.Context, exception domain.HoursException) (domain.HoursException, error) {
	return exception, nil
}

func (f *fakeSchedules) DeleteException(context.Context, string, string) (bool, error) {
	return false, nil
}

// fakeProfiles is the BookingProfileStore double.
type fakeProfiles struct {
	minutes map[domain.BookingKind]int
	err     error
}

func (f *fakeProfiles) LoadKindMinutes(context.Context) (map[domain.BookingKind]int, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.minutes, nil
}

func (f *fakeProfiles) SaveKindMinutes(context.Context, map[domain.BookingKind]int) error {
	return nil
}

// fakeStaff is the bookable-staff directory: the buffer per account and the area
// candidates in rotation order.
type fakeStaff struct {
	bookable map[string]int
	areas    map[string][]string

	areaLookups []string
	staffLookup []string
}

func newFakeStaff() *fakeStaff {
	return &fakeStaff{bookable: map[string]int{}, areas: map[string][]string{}}
}

func (f *fakeStaff) BookableStaff(_ context.Context, accountID string) (int, bool, error) {
	f.staffLookup = append(f.staffLookup, accountID)
	bufferMin, found := f.bookable[accountID]
	return bufferMin, found, nil
}

func (f *fakeStaff) BookableStaffOfArea(_ context.Context, areaID string) ([]string, error) {
	f.areaLookups = append(f.areaLookups, areaID)
	return f.areas[areaID], nil
}

// fakeItems is the ItemDurationReader double: only the catalog rows with a
// duration_min matter to a booking.
type fakeItems struct {
	items map[string]dto.CatalogItemRecord
}

func (f *fakeItems) GetCatalogItem(_ context.Context, id string) (dto.CatalogItemRecord, bool, error) {
	item, found := f.items[id]
	return item, found, nil
}

// bookingFixture wires one fully configured use case over fresh doubles.
type bookingFixture struct {
	bookings  *fakeBookingStore
	reader    *fakeBookingReader
	schedules *fakeSchedules
	profiles  *fakeProfiles
	staff     *fakeStaff
	areas     *fakeAreas
	clients   *fakeClientDirectory
	items     *fakeItems
	uc        *usecase.Bookings
}

// configuredZone is the business zone a wired business declares: the two fields of
// usecase.BusinessZone travel together, and the constructor refuses any pair that does
// not.
func configuredZone(location *time.Location) usecase.BusinessZone {
	return usecase.BusinessZone{Location: location, Configured: true}
}

// newBookingFixture wires the use case with the RF10 defaults: one area with Ana and
// Beto, service_min=30, the two clients known and the business working in UTC.
func newBookingFixture(t *testing.T) *bookingFixture {
	t.Helper()
	return newBookingFixtureWithZone(t, configuredZone(time.UTC))
}

// newBookingFixtureWithZone wires the same fixture with an explicit business zone, so a
// test can pin what the surface does while the business has none.
func newBookingFixtureWithZone(t *testing.T, zone usecase.BusinessZone) *bookingFixture {
	t.Helper()

	fixture := &bookingFixture{
		bookings:  newFakeBookingStore(),
		reader:    newFakeBookingReader(),
		schedules: newFakeSchedules(),
		profiles: &fakeProfiles{minutes: map[domain.BookingKind]int{
			domain.KindService: 30,
			domain.KindOnsite:  90,
		}},
		staff:   newFakeStaff(),
		areas:   newFakeAreas(domain.Area{ID: bookingArea, Name: "ventas"}),
		clients: newFakeClientDirectory(bookingClient, otherClient),
		items:   &fakeItems{items: map[string]dto.CatalogItemRecord{}},
	}
	fixture.staff.bookable[anaStaff] = 0
	fixture.staff.bookable[betoStaff] = 0
	fixture.staff.areas[bookingArea] = []string{anaStaff, betoStaff}
	fixture.schedules.schedule[anaStaff] = []domain.ScheduleEntry{
		{Weekday: 1, StartMin: 9 * 60, EndMin: 17 * 60},
	}
	fixture.schedules.schedule[betoStaff] = []domain.ScheduleEntry{
		{Weekday: 1, StartMin: 9 * 60, EndMin: 17 * 60},
	}

	// The reader and the store share one row map: the use case re-reads the row after
	// a write (a cancellation, a reschedule), and a double with two disagreeing copies
	// would hide exactly that.
	fixture.reader.byID = fixture.bookings.rows

	uc, err := usecase.NewBookings(usecase.BookingDeps{
		Bookings:  fixture.bookings,
		Reader:    fixture.reader,
		Schedules: fixture.schedules,
		Profiles:  fixture.profiles,
		Staff:     fixture.staff,
		Areas:     fixture.areas,
		Clients:   fixture.clients,
		Catalog:   fixture.items,
		Zone:      zone,
	})
	if err != nil {
		t.Fatalf("NewBookings() error inesperado: %v", err)
	}
	fixture.uc = uc
	return fixture
}

// --- construction ----------------------------------------------------------

// TestNewBookingsRejectsMissingDeps pins the fail-closed wiring: every port is
// required, so a use case constructed with a hole fails at construction instead of
// per request.
func TestNewBookingsRejectsMissingDeps(t *testing.T) {
	full := func() usecase.BookingDeps {
		return usecase.BookingDeps{
			Bookings:  newFakeBookingStore(),
			Reader:    newFakeBookingReader(),
			Schedules: newFakeSchedules(),
			Profiles:  &fakeProfiles{},
			Staff:     newFakeStaff(),
			Areas:     newFakeAreas(),
			Clients:   newFakeClientDirectory(),
			Catalog:   &fakeItems{},
			Zone:      configuredZone(time.UTC),
		}
	}

	cases := map[string]func(*usecase.BookingDeps){
		"sin repositorio de reservas": func(deps *usecase.BookingDeps) { deps.Bookings = nil },
		"sin lector de reservas":      func(deps *usecase.BookingDeps) { deps.Reader = nil },
		"sin horarios":                func(deps *usecase.BookingDeps) { deps.Schedules = nil },
		"sin perfil de duraciones":    func(deps *usecase.BookingDeps) { deps.Profiles = nil },
		"sin directorio de staff":     func(deps *usecase.BookingDeps) { deps.Staff = nil },
		"sin áreas":                   func(deps *usecase.BookingDeps) { deps.Areas = nil },
		"sin clientes":                func(deps *usecase.BookingDeps) { deps.Clients = nil },
		"sin catálogo":                func(deps *usecase.BookingDeps) { deps.Catalog = nil },
		// A zone is a PAIR of facts (the location and whether the business chose it), so
		// the two contradictory halves are refused while "no zone configured at all" is
		// a legitimate wire (T4a): the surface exists and rejects per operation.
		"zona marcada como configurada sin ubicación": func(deps *usecase.BookingDeps) { deps.Zone = usecase.BusinessZone{Configured: true} },
		"ubicación sin zona configurada declarada":    func(deps *usecase.BookingDeps) { deps.Zone = usecase.BusinessZone{Location: time.UTC} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			deps := full()
			mutate(&deps)
			if uc, err := usecase.NewBookings(deps); err == nil || uc != nil {
				t.Fatalf("NewBookings() = (%v, %v), se esperaba un rechazo fail-closed", uc, err)
			}
		})
	}
}

// --- creation --------------------------------------------------------------

// TestCreateBookingResolvesTheDuration pins RF10's duration rule at the application
// layer: the class default sizes the appointment and the item's duration_min
// OVERRIDES it when the item carries one.
func TestCreateBookingResolvesTheDuration(t *testing.T) {
	fortyFive := 45

	cases := []struct {
		name        string
		itemID      string
		itemMinutes *int
		wantEndsAt  string
		wantMinutes int
	}{
		{name: "sin ítem manda la clase", wantEndsAt: at(10, 30), wantMinutes: 30},
		{name: "con ítem sin duración manda la clase", itemID: uuidItem(1), wantEndsAt: at(10, 30), wantMinutes: 30},
		{name: "el ítem con duración sobrescribe la clase", itemID: uuidItem(2), itemMinutes: &fortyFive, wantEndsAt: at(10, 45), wantMinutes: 45},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newBookingFixture(t)
			if tc.itemID != "" {
				fixture.items.items[tc.itemID] = dto.CatalogItemRecord{
					ID: tc.itemID, Kind: dto.CatalogKindServicio, Name: "Corte", DurationMin: tc.itemMinutes,
				}
			}

			created, err := fixture.uc.CreateBooking(context.Background(),
				bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
					Kind:          domain.KindService,
					StartsAt:      at(10, 0),
					StaffID:       anaStaff,
					CatalogItemID: tc.itemID,
				})
			if err != nil {
				t.Fatalf("CreateBooking() error inesperado: %v", err)
			}
			if created.EndsAt != tc.wantEndsAt {
				t.Fatalf("fin = %s, se esperaba %s", created.EndsAt, tc.wantEndsAt)
			}
			if created.DurationMin != tc.wantMinutes {
				t.Fatalf("duración = %d, se esperaba %d", created.DurationMin, tc.wantMinutes)
			}
			if len(fixture.bookings.inserted) != 1 {
				t.Fatalf("escrituras = %d, se esperaba 1", len(fixture.bookings.inserted))
			}
			stored := fixture.bookings.inserted[0]
			if stored.ClientID != bookingClient || stored.AccountID != anaStaff {
				t.Fatalf("referencias = (%q, %q), se esperaba (%q, %q)",
					stored.ClientID, stored.AccountID, bookingClient, anaStaff)
			}
			if stored.State != domain.BookingStateActive {
				t.Fatalf("estado = %q, se esperaba 'activa'", stored.State)
			}
		})
	}
}

// uuidBooking builds a UUID-shaped booking id for the lifecycle operations.
func uuidBooking(n int) string {
	return "77777777-7777-4777-8777-00000000000" + string(rune('0'+n))
}

// uuidItem builds a UUID-shaped catalog item id.
func uuidItem(n int) string {
	return "99999999-9999-4999-8999-00000000000" + string(rune('0'+n))
}

// TestCreateBookingMapsTheOverlapToItsSpanishRejection pins the mapping the client
// reads: the adapter's domain.ErrBookingOverlap becomes a semantic rejection that
// says the slot is taken, and the failure is not an internal error.
func TestCreateBookingMapsTheOverlapToItsSpanishRejection(t *testing.T) {
	fixture := newBookingFixture(t)
	fixture.bookings.insertErr = domain.ErrBookingOverlap

	_, err := fixture.uc.CreateBooking(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
			Kind:     domain.KindService,
			StartsAt: at(10, 0),
			StaffID:  anaStaff,
		})

	assertSemantic(t, err, usecase.CodeBookingSlotTaken,
		"ese horario ya está tomado: elegí otro horario disponible.")
	if len(fixture.bookings.rows) != 0 {
		t.Fatalf("reservas almacenadas = %d, se esperaba ninguna", len(fixture.bookings.rows))
	}
}

// TestCreateBookingNormalizesTheInstants pins T2's contract at the boundary: the
// caller's instant may arrive with any offset and precision, and what is stored is
// the canonical form the overlap comparison reads.
func TestCreateBookingNormalizesTheInstants(t *testing.T) {
	fixture := newBookingFixture(t)

	created, err := fixture.uc.CreateBooking(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
			Kind:     domain.KindService,
			StartsAt: "2026-03-02T11:00:00+01:00",
			StaffID:  anaStaff,
		})
	if err != nil {
		t.Fatalf("CreateBooking() error inesperado: %v", err)
	}
	if created.StartsAt != at(10, 0) || created.EndsAt != at(10, 30) {
		t.Fatalf("ventana = [%s, %s), se esperaba [%s, %s)",
			created.StartsAt, created.EndsAt, at(10, 0), at(10, 30))
	}
}

// TestCreateBookingResolvesTheClient pins who the appointment is for: a client books
// for itself and nobody else, and an internal caller must name a client that exists.
func TestCreateBookingResolvesTheClient(t *testing.T) {
	t.Run("un cliente reserva para sí mismo sin indicarlo", func(t *testing.T) {
		fixture := newBookingFixture(t)
		created, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:     domain.KindService,
				StartsAt: at(10, 0),
				StaffID:  anaStaff,
			})
		if err != nil {
			t.Fatalf("CreateBooking() error inesperado: %v", err)
		}
		if created.ClientID != bookingClient {
			t.Fatalf("cliente = %q, se esperaba %q", created.ClientID, bookingClient)
		}
	})

	t.Run("un cliente no puede reservar para otro", func(t *testing.T) {
		fixture := newBookingFixture(t)
		_, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				ClientID: otherClient,
				Kind:     domain.KindService,
				StartsAt: at(10, 0),
				StaffID:  anaStaff,
			})
		assertSemantic(t, err, usecase.CodeRoleNotAllowed,
			"un cliente solo puede reservar para sí mismo.")
		if len(fixture.bookings.inserted) != 0 {
			t.Fatalf("escrituras = %d, se esperaba ninguna", len(fixture.bookings.inserted))
		}
	})

	t.Run("el staff reserva para el cliente que indica", func(t *testing.T) {
		fixture := newBookingFixture(t)
		created, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(anaStaff, auth.RoleStaff), usecase.BookingRequest{
				ClientID: otherClient,
				Kind:     domain.KindService,
				StartsAt: at(10, 0),
				StaffID:  anaStaff,
			})
		if err != nil {
			t.Fatalf("CreateBooking() error inesperado: %v", err)
		}
		if created.ClientID != otherClient {
			t.Fatalf("cliente = %q, se esperaba %q", created.ClientID, otherClient)
		}
	})

	t.Run("el staff no puede reservar sin indicar el cliente", func(t *testing.T) {
		fixture := newBookingFixture(t)
		_, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(anaStaff, auth.RoleStaff), usecase.BookingRequest{
				Kind:     domain.KindService,
				StartsAt: at(10, 0),
				StaffID:  anaStaff,
			})
		assertSemantic(t, err, domain.CodeInvalidBookingReference,
			"indicá el cliente para el que se agenda el turno.")
	})

	t.Run("un cliente inexistente se rechaza", func(t *testing.T) {
		fixture := newBookingFixture(t)
		_, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(anaStaff, auth.RoleStaff), usecase.BookingRequest{
				ClientID: "77777777-7777-4777-8777-000000000007",
				Kind:     domain.KindService,
				StartsAt: at(10, 0),
				StaffID:  anaStaff,
			})
		assertSemantic(t, err, domain.CodeClientNotFound,
			"no existe un cliente con ese identificador.")
	})

	t.Run("un rol sin resolver no agenda", func(t *testing.T) {
		fixture := newBookingFixture(t)
		_, err := fixture.uc.CreateBooking(context.Background(), auth.Caller{}, usecase.BookingRequest{
			ClientID: bookingClient,
			Kind:     domain.KindService,
			StartsAt: at(10, 0),
			StaffID:  anaStaff,
		})
		assertSemantic(t, err, usecase.CodeRoleNotAllowed,
			"tu rol no permite agendar turnos.")
	})
}

// TestCreateBookingSelectsTheStaffOfAnArea pins RF10's area selection: the explicit
// staff is taken as given (and must be bookable), and an area request is resolved
// against the bookable staff that can actually take the window, choosing by the
// configured strategy — round-robin (the rotation order) or earliest-slot (the staff
// whose day opens earlier).
func TestCreateBookingSelectsTheStaffOfAnArea(t *testing.T) {
	t.Run("el staff explícito debe ser agendable", func(t *testing.T) {
		fixture := newBookingFixture(t)
		_, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:     domain.KindService,
				StartsAt: at(10, 0),
				StaffID:  ownerAccount,
			})
		assertSemantic(t, err, usecase.CodeBookableStaffNotFound,
			"no existe un staff agendable con ese identificador.")
	})

	t.Run("round-robin elige al primero de la rotación", func(t *testing.T) {
		fixture := newBookingFixture(t)
		// Beto va primero en la rotación; Ana abre el día más temprano.
		fixture.staff.areas[bookingArea] = []string{betoStaff, anaStaff}
		fixture.schedules.schedule[betoStaff] = []domain.ScheduleEntry{{Weekday: 1, StartMin: 14 * 60, EndMin: 17 * 60}}

		created, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:      domain.KindService,
				StartsAt:  at(15, 0),
				Area:      "ventas",
				Selection: usecase.SelectionRoundRobin,
			})
		if err != nil {
			t.Fatalf("CreateBooking() error inesperado: %v", err)
		}
		if created.AccountID != betoStaff {
			t.Fatalf("staff = %q, se esperaba %q (primero de la rotación)", created.AccountID, betoStaff)
		}
	})

	t.Run("earliest-slot elige al que abre el día más temprano", func(t *testing.T) {
		fixture := newBookingFixture(t)
		fixture.staff.areas[bookingArea] = []string{betoStaff, anaStaff}
		fixture.schedules.schedule[betoStaff] = []domain.ScheduleEntry{{Weekday: 1, StartMin: 14 * 60, EndMin: 17 * 60}}

		created, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:      domain.KindService,
				StartsAt:  at(15, 0),
				Area:      "ventas",
				Selection: usecase.SelectionEarliestSlot,
			})
		if err != nil {
			t.Fatalf("CreateBooking() error inesperado: %v", err)
		}
		if created.AccountID != anaStaff {
			t.Fatalf("staff = %q, se esperaba %q (abre el día a las 9:00)", created.AccountID, anaStaff)
		}
	})

	t.Run("sin staff libre en el área el rechazo es semántico", func(t *testing.T) {
		fixture := newBookingFixture(t)
		// Ana ya tiene una reserva en la ventana y Beto no trabaja ese día.
		fixture.reader.inRange = []domain.Booking{{
			ID: "88888888-8888-4888-8888-000000000008", ClientID: otherClient, AccountID: anaStaff,
			Kind: domain.KindService, StartsAt: at(10, 0), EndsAt: at(10, 30),
			State: domain.BookingStateActive,
		}}
		delete(fixture.schedules.schedule, betoStaff)

		_, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:     domain.KindService,
				StartsAt: at(10, 0),
				Area:     "ventas",
			})
		assertSemantic(t, err, usecase.CodeBookingSlotTaken,
			`ese horario ya está tomado: ningún staff del área "ventas" está libre a esa hora.`)
		if len(fixture.bookings.inserted) != 0 {
			t.Fatalf("escrituras = %d, se esperaba ninguna", len(fixture.bookings.inserted))
		}
	})

	t.Run("un área sin staff agendable se rechaza", func(t *testing.T) {
		fixture := newBookingFixture(t)
		fixture.staff.areas[bookingArea] = nil

		_, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:     domain.KindService,
				StartsAt: at(10, 0),
				Area:     "ventas",
			})
		assertSemantic(t, err, usecase.CodeAreaNotBookable,
			`el área "ventas" no tiene staff agendable configurado.`)
	})

	t.Run("una forma de elegir desconocida se rechaza", func(t *testing.T) {
		fixture := newBookingFixture(t)
		_, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:      domain.KindService,
				StartsAt:  at(10, 0),
				Area:      "ventas",
				Selection: usecase.BookingSelection("primero-que-responda"),
			})
		assertSemantic(t, err, usecase.CodeUnknownBookingSelection,
			`la forma de elegir al staff "primero-que-responda" no es válida: usá "earliest-slot" o "round-robin".`)
	})
}

// TestCreateBookingValidatesTheClassAndTheAddress pins that the entity's rules still
// run at the application boundary: a domicilio without an address is refused with the
// domain's Spanish rejection and nothing is written.
func TestCreateBookingValidatesTheEntity(t *testing.T) {
	fixture := newBookingFixture(t)
	_, err := fixture.uc.CreateBooking(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
			Kind:     domain.KindOnsite,
			StartsAt: at(10, 0),
			StaffID:  anaStaff,
		})
	assertSemantic(t, err, domain.CodeInvalidBookingAddress,
		"la dirección es obligatoria para un turno de asistencia a domicilio.")
	if len(fixture.bookings.inserted) != 0 {
		t.Fatalf("escrituras = %d, se esperaba ninguna", len(fixture.bookings.inserted))
	}
}

// --- cancellation and rescheduling ----------------------------------------

// TestCancelBookingAuthorizesAndFreesTheWindow pins the cancel flow: a client cancels
// its own active booking and the window is freed (the row becomes 'cancelada'), the
// refusal of a foreign booking does not confirm it exists, and history is not
// cancelled.
func TestCancelBookingAuthorizesAndFreesTheWindow(t *testing.T) {
	// activeBookingOf stores one active booking of the fixture client with Ana.
	active := func(fixture *bookingFixture, id, clientID string) domain.Booking {
		booking := domain.Booking{
			ID: id, ClientID: clientID, AccountID: anaStaff, Kind: domain.KindService,
			StartsAt: at(10, 0), EndsAt: at(10, 30), State: domain.BookingStateActive,
		}
		fixture.reader.byID[id] = booking
		fixture.bookings.rows[id] = booking
		return booking
	}

	t.Run("el cliente cancela su propia reserva activa", func(t *testing.T) {
		fixture := newBookingFixture(t)
		active(fixture, "88888888-8888-4888-8888-000000000001", bookingClient)

		cancelled, err := fixture.uc.CancelBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient),
			"88888888-8888-4888-8888-000000000001")
		if err != nil {
			t.Fatalf("CancelBooking() error inesperado: %v", err)
		}
		if cancelled.State != domain.BookingStateCancelled {
			t.Fatalf("estado = %q, se esperaba 'cancelada'", cancelled.State)
		}
		if got := fixture.bookings.rows["88888888-8888-4888-8888-000000000001"].State; got != domain.BookingStateCancelled {
			t.Fatalf("estado almacenado = %q, se esperaba 'cancelada'", got)
		}
	})

	t.Run("cancelar dos veces es éxito y no reescribe", func(t *testing.T) {
		fixture := newBookingFixture(t)
		active(fixture, "88888888-8888-4888-8888-000000000002", bookingClient)
		if _, err := fixture.uc.CancelBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient),
			"88888888-8888-4888-8888-000000000002"); err != nil {
			t.Fatalf("CancelBooking() error inesperado: %v", err)
		}
		cancelled, err := fixture.uc.CancelBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient),
			"88888888-8888-4888-8888-000000000002")
		if err != nil {
			t.Fatalf("CancelBooking() repetido error inesperado: %v", err)
		}
		if cancelled.State != domain.BookingStateCancelled {
			t.Fatalf("estado = %q, se esperaba 'cancelada'", cancelled.State)
		}
		if len(fixture.bookings.cancelled) != 1 {
			t.Fatalf("escrituras de cancelación = %d, se esperaba 1", len(fixture.bookings.cancelled))
		}
	})

	t.Run("un cliente no puede cancelar la reserva de otro", func(t *testing.T) {
		fixture := newBookingFixture(t)
		active(fixture, "88888888-8888-4888-8888-000000000003", otherClient)

		_, err := fixture.uc.CancelBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient),
			"88888888-8888-4888-8888-000000000003")
		// El rechazo no confirma que la reserva exista (sin oráculo).
		assertSemantic(t, err, usecase.CodeBookingNotFound, "no existe una reserva con ese identificador.")
		if len(fixture.bookings.cancelled) != 0 {
			t.Fatalf("escrituras = %d, se esperaba ninguna", len(fixture.bookings.cancelled))
		}
	})

	t.Run("una reserva inexistente se rechaza", func(t *testing.T) {
		fixture := newBookingFixture(t)
		_, err := fixture.uc.CancelBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient),
			"88888888-8888-4888-8888-000000000004")
		assertSemantic(t, err, usecase.CodeBookingNotFound, "no existe una reserva con ese identificador.")
	})

	t.Run("el staff cancela su propia agenda pero no la de otro", func(t *testing.T) {
		fixture := newBookingFixture(t)
		active(fixture, "88888888-8888-4888-8888-000000000005", bookingClient)
		if _, err := fixture.uc.CancelBooking(context.Background(),
			bookingCaller(anaStaff, auth.RoleStaff),
			"88888888-8888-4888-8888-000000000005"); err != nil {
			t.Fatalf("CancelBooking() del propio staff error inesperado: %v", err)
		}

		foreign := domain.Booking{
			ID: "88888888-8888-4888-8888-000000000006", ClientID: bookingClient, AccountID: betoStaff,
			Kind: domain.KindService, StartsAt: at(11, 0), EndsAt: at(11, 30), State: domain.BookingStateActive,
		}
		fixture.reader.byID[foreign.ID] = foreign
		fixture.bookings.rows[foreign.ID] = foreign
		_, err := fixture.uc.CancelBooking(context.Background(),
			bookingCaller(anaStaff, auth.RoleStaff), foreign.ID)
		assertSemantic(t, err, usecase.CodeBookingNotFound, "no existe una reserva con ese identificador.")
	})

	t.Run("el Owner cancela cualquier reserva", func(t *testing.T) {
		fixture := newBookingFixture(t)
		foreign := domain.Booking{
			ID: "88888888-8888-4888-8888-000000000007", ClientID: otherClient, AccountID: betoStaff,
			Kind: domain.KindService, StartsAt: at(11, 0), EndsAt: at(11, 30), State: domain.BookingStateActive,
		}
		fixture.reader.byID[foreign.ID] = foreign
		fixture.bookings.rows[foreign.ID] = foreign
		if _, err := fixture.uc.CancelBooking(context.Background(),
			bookingCaller(ownerAccount, auth.RoleOwner), foreign.ID); err != nil {
			t.Fatalf("CancelBooking() del Owner error inesperado: %v", err)
		}
	})

	t.Run("una reserva reprogramada no se cancela", func(t *testing.T) {
		fixture := newBookingFixture(t)
		history := domain.Booking{
			ID: "88888888-8888-4888-8888-000000000009", ClientID: bookingClient, AccountID: anaStaff,
			Kind: domain.KindService, StartsAt: at(10, 0), EndsAt: at(10, 30), State: domain.BookingStateRescheduled,
		}
		fixture.reader.byID[history.ID] = history
		fixture.bookings.rows[history.ID] = history

		_, err := fixture.uc.CancelBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), history.ID)
		assertSemantic(t, err, usecase.CodeBookingNotActive,
			"esa reserva fue reprogramada: la reserva vigente es la nueva.")
		if len(fixture.bookings.cancelled) != 0 {
			t.Fatalf("escrituras = %d, se esperaba ninguna", len(fixture.bookings.cancelled))
		}
	})
}

// TestRescheduleBookingSupersedes pins the reschedule flow: only an active booking
// moves, the new row keeps the appointment's identity (client, staff, class, address,
// item) and its duration, and an overlap is a semantic rejection that writes nothing.
func TestRescheduleBookingSupersedes(t *testing.T) {
	lat, lng := -34.6, -58.4
	seed := func(fixture *bookingFixture, state domain.BookingState) domain.Booking {
		booking := domain.Booking{
			ID: "88888888-8888-4888-8888-000000000010", ClientID: bookingClient, AccountID: anaStaff,
			Kind: domain.KindOnsite, StartsAt: at(10, 0), EndsAt: at(11, 0),
			State: state, Address: "Av. Siempreviva 742", Lat: &lat, Lng: &lng,
			CatalogItemID: "", Notes: "timbre roto",
		}
		fixture.reader.byID[booking.ID] = booking
		fixture.bookings.rows[booking.ID] = booking
		return booking
	}

	t.Run("la reserva nueva conserva la identidad y la duración", func(t *testing.T) {
		fixture := newBookingFixture(t)
		seed(fixture, domain.BookingStateActive)

		moved, err := fixture.uc.RescheduleBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.RescheduleRequest{
				BookingID: "88888888-8888-4888-8888-000000000010",
				StartsAt:  at(15, 0),
			})
		if err != nil {
			t.Fatalf("RescheduleBooking() error inesperado: %v", err)
		}
		if moved.ID == "88888888-8888-4888-8888-000000000010" {
			t.Fatal("la reserva reprogramada debía ser una fila nueva, no la vieja reescrita")
		}
		if moved.StartsAt != at(15, 0) || moved.EndsAt != at(16, 0) {
			t.Fatalf("ventana = [%s, %s), se esperaba [%s, %s)",
				moved.StartsAt, moved.EndsAt, at(15, 0), at(16, 0))
		}
		if moved.Kind != domain.KindOnsite || moved.Address != "Av. Siempreviva 742" || moved.Notes != "timbre roto" {
			t.Fatalf("la reserva nueva perdió su contexto: %+v", moved)
		}
		if moved.Lat == nil || *moved.Lat != lat {
			t.Fatalf("la reserva nueva perdió las coordenadas congeladas: %+v", moved.Lat)
		}
		if moved.ClientID != bookingClient || moved.AccountID != anaStaff {
			t.Fatalf("referencias = (%q, %q)", moved.ClientID, moved.AccountID)
		}
		if len(fixture.bookings.rescheduled) != 1 {
			t.Fatalf("reprogramaciones = %d, se esperaba 1", len(fixture.bookings.rescheduled))
		}
	})

	t.Run("una reserva que no está activa no se reprograma", func(t *testing.T) {
		fixture := newBookingFixture(t)
		seed(fixture, domain.BookingStateCancelled)

		_, err := fixture.uc.RescheduleBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.RescheduleRequest{
				BookingID: "88888888-8888-4888-8888-000000000010",
				StartsAt:  at(15, 0),
			})
		assertSemantic(t, err, usecase.CodeBookingNotActive,
			"esa reserva no está activa: solo se puede reprogramar una reserva activa.")
		if len(fixture.bookings.rescheduled) != 0 {
			t.Fatalf("escrituras = %d, se esperaba ninguna", len(fixture.bookings.rescheduled))
		}
	})

	t.Run("una ventana ocupada se rechaza y no escribe nada", func(t *testing.T) {
		fixture := newBookingFixture(t)
		seed(fixture, domain.BookingStateActive)
		fixture.bookings.insertErr = domain.ErrBookingOverlap
		before := len(fixture.bookings.rows)

		_, err := fixture.uc.RescheduleBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.RescheduleRequest{
				BookingID: "88888888-8888-4888-8888-000000000010",
				StartsAt:  at(15, 0),
			})
		assertSemantic(t, err, usecase.CodeBookingSlotTaken,
			"ese horario ya está tomado: elegí otro horario disponible.")
		if len(fixture.bookings.rows) != before {
			t.Fatalf("reservas = %d, se esperaba %d", len(fixture.bookings.rows), before)
		}
	})

	t.Run("un cliente no reprograma la reserva de otro", func(t *testing.T) {
		fixture := newBookingFixture(t)
		seed(fixture, domain.BookingStateActive)

		_, err := fixture.uc.RescheduleBooking(context.Background(),
			bookingCaller(otherClient, auth.RoleClient), usecase.RescheduleRequest{
				BookingID: "88888888-8888-4888-8888-000000000010",
				StartsAt:  at(15, 0),
			})
		assertSemantic(t, err, usecase.CodeBookingNotFound, "no existe una reserva con ese identificador.")
		if len(fixture.bookings.rescheduled) != 0 {
			t.Fatalf("escrituras = %d, se esperaba ninguna", len(fixture.bookings.rescheduled))
		}
	})
}

// --- availability ----------------------------------------------------------

// TestGetAvailabilityWiresTheSlotCalculation pins RF10's availability read end to
// end at the application layer: the schedule, the exceptions, the buffer of the
// staff, the active bookings and the effective duration all reach
// domain.AvailableSlots, and an area query answers the earliest slot of any bookable
// member.
func TestGetAvailabilityWiresTheSlotCalculation(t *testing.T) {
	t.Run("el slot ocupado no se ofrece y el siguiente sí", func(t *testing.T) {
		fixture := newBookingFixture(t)
		fixture.schedules.schedule[anaStaff] = []domain.ScheduleEntry{{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60}}
		fixture.reader.inRange = []domain.Booking{{
			ID: "88888888-8888-4888-8888-000000000020", ClientID: otherClient, AccountID: anaStaff,
			Kind: domain.KindService, StartsAt: at(10, 0), EndsAt: at(10, 30),
			State: domain.BookingStateActive,
		}}

		result, err := fixture.uc.GetAvailability(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.AvailabilityQuery{
				Kind:    domain.KindService,
				StaffID: anaStaff,
				From:    atTime(9, 0),
				To:      atTime(13, 0),
			})
		if err != nil {
			t.Fatalf("GetAvailability() error inesperado: %v", err)
		}
		if len(result.Staff) != 1 || result.Staff[0].AccountID != anaStaff {
			t.Fatalf("staff = %+v, se esperaba solo a Ana", result.Staff)
		}
		want := []string{at(9, 0), at(9, 30), at(10, 30), at(11, 0), at(11, 30), at(12, 0), at(12, 30)}
		assertSlots(t, result.Staff[0].Slots, want)
		if result.NextSlot != at(9, 0) || result.AccountID != anaStaff {
			t.Fatalf("próximo slot = (%s, %q), se esperaba (%s, %q)",
				result.NextSlot, result.AccountID, at(9, 0), anaStaff)
		}
	})

	t.Run("el buffer corre el primer slot disponible", func(t *testing.T) {
		fixture := newBookingFixture(t)
		fixture.staff.bookable[anaStaff] = 30
		fixture.schedules.schedule[anaStaff] = []domain.ScheduleEntry{{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60}}
		fixture.reader.inRange = []domain.Booking{{
			ID: "88888888-8888-4888-8888-000000000021", ClientID: otherClient, AccountID: anaStaff,
			Kind: domain.KindService, StartsAt: at(9, 0), EndsAt: at(10, 0),
			State: domain.BookingStateActive,
		}}

		result, err := fixture.uc.GetAvailability(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.AvailabilityQuery{
				Kind:    domain.KindService,
				StaffID: anaStaff,
				From:    atTime(9, 0),
				To:      atTime(13, 0),
			})
		if err != nil {
			t.Fatalf("GetAvailability() error inesperado: %v", err)
		}
		if len(result.Staff[0].Slots) == 0 || result.Staff[0].Slots[0] != at(10, 30) {
			t.Fatalf("slots = %v, el primero debía ser %s", result.Staff[0].Slots, at(10, 30))
		}
		// La ventana que se le pidió al lector está ensanchada por el buffer a ambos
		// lados, que es lo que hace entrar una reserva que termina justo antes.
		if len(fixture.reader.windows) == 0 {
			t.Fatal("el lector de reservas no recibió ninguna ventana")
		}
		window := fixture.reader.windows[0]
		if window.From != at(8, 30) || window.To != at(13, 30) {
			t.Fatalf("ventana leída = [%s, %s), se esperaba [%s, %s)",
				window.From, window.To, at(8, 30), at(13, 30))
		}
	})

	t.Run("un ítem con duración cambia la grilla", func(t *testing.T) {
		fortyFive := 45
		fixture := newBookingFixture(t)
		fixture.schedules.schedule[anaStaff] = []domain.ScheduleEntry{{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60}}
		fixture.items.items[uuidItem(3)] = dto.CatalogItemRecord{
			ID: uuidItem(3), Kind: dto.CatalogKindServicio, Name: "Corte", DurationMin: &fortyFive,
		}

		result, err := fixture.uc.GetAvailability(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.AvailabilityQuery{
				Kind:          domain.KindService,
				CatalogItemID: uuidItem(3),
				StaffID:       anaStaff,
				From:          atTime(9, 0),
				To:            atTime(13, 0),
			})
		if err != nil {
			t.Fatalf("GetAvailability() error inesperado: %v", err)
		}
		want := []string{at(9, 0), at(9, 45), at(10, 30), at(11, 15), at(12, 0)}
		assertSlots(t, result.Staff[0].Slots, want)
		if result.DurationMin != 45 {
			t.Fatalf("duración = %d, se esperaba 45", result.DurationMin)
		}
	})

	t.Run("por área responde el próximo slot de cualquier staff agendable", func(t *testing.T) {
		fixture := newBookingFixture(t)
		fixture.schedules.schedule[anaStaff] = []domain.ScheduleEntry{{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60}}
		fixture.schedules.schedule[betoStaff] = []domain.ScheduleEntry{{Weekday: 1, StartMin: 10 * 60, EndMin: 14 * 60}}

		result, err := fixture.uc.GetAvailability(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.AvailabilityQuery{
				Kind: domain.KindService,
				Area: "ventas",
				From: atTime(9, 0),
				To:   atTime(14, 0),
			})
		if err != nil {
			t.Fatalf("GetAvailability() error inesperado: %v", err)
		}
		if len(result.Staff) != 2 {
			t.Fatalf("staff = %d, se esperaban los dos agendables del área", len(result.Staff))
		}
		if result.NextSlot != at(9, 0) || result.AccountID != anaStaff {
			t.Fatalf("próximo slot = (%s, %q), se esperaba (%s, %q)",
				result.NextSlot, result.AccountID, at(9, 0), anaStaff)
		}
	})

	t.Run("una excepción de bloqueo cierra el día", func(t *testing.T) {
		fixture := newBookingFixture(t)
		fixture.schedules.schedule[anaStaff] = []domain.ScheduleEntry{{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60}}
		fixture.schedules.exceptions[anaStaff] = []domain.HoursException{{
			ID: "88888888-8888-4888-8888-000000000030", AccountID: anaStaff,
			Kind: domain.ExceptionBlock, StartDate: "2026-03-02", EndDate: "2026-03-02",
		}}

		result, err := fixture.uc.GetAvailability(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.AvailabilityQuery{
				Kind:    domain.KindService,
				StaffID: anaStaff,
				From:    atTime(9, 0),
				To:      atTime(13, 0),
			})
		if err != nil {
			t.Fatalf("GetAvailability() error inesperado: %v", err)
		}
		if len(result.Staff[0].Slots) != 0 {
			t.Fatalf("slots = %v, se esperaba ninguno (el bloqueo gana)", result.Staff[0].Slots)
		}
		if result.NextSlot != "" {
			t.Fatalf("próximo slot = %q, se esperaba vacío", result.NextSlot)
		}
		// La excepción se pidió por la fecha local del día consultado, inclusiva.
		if len(fixture.schedules.dateRanges) == 0 {
			t.Fatal("el lector de excepciones no recibió ningún rango")
		}
	})

	t.Run("la clase sin duración configurada se rechaza", func(t *testing.T) {
		fixture := newBookingFixture(t)
		_, err := fixture.uc.GetAvailability(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.AvailabilityQuery{
				Kind:    domain.KindDelivery,
				StaffID: anaStaff,
				From:    atTime(9, 0),
				To:      atTime(13, 0),
			})
		assertSemantic(t, err, domain.CodeBookingDurationNotConfigured,
			"el negocio no configuró la duración de los turnos de delivery (entrega a domicilio). Configurala antes de agendar.")
	})

	t.Run("un rol sin resolver no consulta disponibilidad", func(t *testing.T) {
		fixture := newBookingFixture(t)
		_, err := fixture.uc.GetAvailability(context.Background(), auth.Caller{}, usecase.AvailabilityQuery{
			Kind:    domain.KindService,
			StaffID: anaStaff,
			From:    atTime(9, 0),
			To:      atTime(13, 0),
		})
		assertSemantic(t, err, usecase.CodeRoleNotAllowed,
			"tu rol no permite consultar la disponibilidad de turnos.")
	})
}

// TestCreateBookingKeepsInternalFailuresInternal pins the sanitization boundary: a
// store failure that is NOT the overlap verdict reaches the transport as an internal
// error, so it can never be rendered to a client as if it were business prose.
func TestCreateBookingKeepsInternalFailuresInternal(t *testing.T) {
	fixture := newBookingFixture(t)
	fixture.bookings.insertErr = errors.New("database is locked")

	_, err := fixture.uc.CreateBooking(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
			Kind:     domain.KindService,
			StartsAt: at(10, 0),
			StaffID:  anaStaff,
		})
	assertInternal(t, err, fixture.bookings.insertErr)
}

// TestGetAvailabilityOrdersTheAreaCandidates pins the observable difference between the
// two strategies at the availability read: round-robin keeps the rotation order, and
// earliest-slot puts the soonest agenda first.
func TestGetAvailabilityOrdersTheAreaCandidates(t *testing.T) {
	fixture := newBookingFixture(t)
	fixture.staff.areas[bookingArea] = []string{betoStaff, anaStaff}
	fixture.schedules.schedule[betoStaff] = []domain.ScheduleEntry{{Weekday: 1, StartMin: 10 * 60, EndMin: 14 * 60}}
	fixture.schedules.schedule[anaStaff] = []domain.ScheduleEntry{{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60}}

	roundRobin, err := fixture.uc.GetAvailability(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.AvailabilityQuery{
			Kind:      domain.KindService,
			Area:      "ventas",
			Selection: usecase.SelectionRoundRobin,
			From:      atTime(9, 0),
			To:        atTime(14, 0),
		})
	if err != nil {
		t.Fatalf("GetAvailability() error inesperado: %v", err)
	}
	if len(roundRobin.Staff) != 2 || roundRobin.Staff[0].AccountID != betoStaff {
		t.Fatalf("orden round-robin = %+v, se esperaba Beto primero (rotación)", roundRobin.Staff)
	}

	earliest, err := fixture.uc.GetAvailability(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.AvailabilityQuery{
			Kind: domain.KindService,
			Area: "ventas",
			From: atTime(9, 0),
			To:   atTime(14, 0),
		})
	if err != nil {
		t.Fatalf("GetAvailability() error inesperado: %v", err)
	}
	if len(earliest.Staff) != 2 || earliest.Staff[0].AccountID != anaStaff {
		t.Fatalf("orden earliest-slot = %+v, se esperaba Ana primero (abre 9:00)", earliest.Staff)
	}
}

// assertSlots compares the slot list of an availability answer.
func assertSlots(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("slots = %v, se esperaba %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("slot %d = %s, se esperaba %s (lista: %v)", index, got[index], want[index], got)
		}
	}
}

// TestBookingSelectionRejectsStaffAndAreaTogether pins the review finding
// R3-silent-area-when-staff-set: the carrier documents that the area must be empty when
// the staff is set, so a request naming both is REFUSED instead of silently dropping one
// of two explicit arguments.
func TestBookingSelectionRejectsStaffAndAreaTogether(t *testing.T) {
	t.Run("create refuses both and writes nothing", func(t *testing.T) {
		fixture := newBookingFixture(t)

		_, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:     domain.KindService,
				StartsAt: at(10, 0),
				StaffID:  anaStaff,
				Area:     "ventas",
			})

		assertSemantic(t, err, usecase.CodeUnknownBookingSelection,
			"indicá el staff o el área, no los dos: elegí uno de los dos criterios para agendar.")
		if len(fixture.bookings.rows) != 0 {
			t.Fatalf("reservas almacenadas = %d, se esperaba ninguna", len(fixture.bookings.rows))
		}
	})

	t.Run("availability refuses both", func(t *testing.T) {
		fixture := newBookingFixture(t)

		_, err := fixture.uc.GetAvailability(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.AvailabilityQuery{
				Kind:    domain.KindService,
				StaffID: anaStaff,
				Area:    "ventas",
				From:    atTime(9, 0),
				To:      atTime(17, 0),
			})

		assertSemantic(t, err, usecase.CodeUnknownBookingSelection,
			"indicá el staff o el área, no los dos: elegí uno de los dos criterios para agendar.")
	})
}

// TestBookingOperationsRejectWithoutABusinessTimezone pins T4a's contract at the
// application layer (odd/tasks/bookings.md, L14): a business that never configured its
// timezone still gets a working server — tickets, catalog and alerts have nothing to do
// with the zone — so the booking use case MUST be constructible, and what rejects is
// each operation, with ONE Spanish semantic error that names the missing configuration
// and its remedy.
//
// The alternative shapes are both wrong and this test is what keeps them out: a nil
// location would be a construction failure (the server would not start), and a
// placeholder UTC would silently move every appointment of a business that does not
// work on UTC.
func TestBookingOperationsRejectWithoutABusinessTimezone(t *testing.T) {
	fixture := newBookingFixtureWithZone(t, usecase.BusinessZone{})
	ctx := context.Background()

	operations := map[string]func() error{
		"create_booking": func() error {
			_, err := fixture.uc.CreateBooking(ctx, bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:     domain.KindService,
				StartsAt: at(10, 0),
				StaffID:  anaStaff,
			})
			return err
		},
		"cancel_booking": func() error {
			_, err := fixture.uc.CancelBooking(ctx, bookingCaller(ownerAccount, auth.RoleOwner), uuidBooking(1))
			return err
		},
		"reschedule_booking": func() error {
			_, err := fixture.uc.RescheduleBooking(ctx, bookingCaller(ownerAccount, auth.RoleOwner), usecase.RescheduleRequest{
				BookingID: uuidBooking(1),
				StartsAt:  at(11, 0),
			})
			return err
		},
		"get_availability": func() error {
			_, err := fixture.uc.GetAvailability(ctx, bookingCaller(bookingClient, auth.RoleClient), usecase.AvailabilityQuery{
				Kind:    domain.KindService,
				StaffID: anaStaff,
				From:    atTime(9, 0),
				To:      atTime(13, 0),
			})
			return err
		},
	}

	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			err := operation()
			if err == nil {
				t.Fatalf("%s sin zona horaria = nil error; la operación debe rechazar", name)
			}
			semantic, ok := err.(*usecase.SemanticError)
			if !ok {
				t.Fatalf("%s sin zona horaria = %T (%v), se esperaba *usecase.SemanticError", name, err, err)
			}
			if semantic.Code() != usecase.CodeBusinessTimezoneMissing {
				t.Fatalf("%s code = %q, se esperaba %q", name, semantic.Code(), usecase.CodeBusinessTimezoneMissing)
			}
			if !strings.Contains(semantic.Message(), "setup --timezone") {
				t.Fatalf("%s mensaje = %q, debe nombrar la configuración que falta y su remedio", name, semantic.Message())
			}
		})
	}
}

// TestBookingRoleRefusalPrecedesTheTimezoneRefusal pins the order of the two barriers:
// RBAC is decided first, so a caller with no valid role cannot learn anything about the
// business's configuration from the answer.
func TestBookingRoleRefusalPrecedesTheTimezoneRefusal(t *testing.T) {
	fixture := newBookingFixtureWithZone(t, usecase.BusinessZone{})

	_, err := fixture.uc.GetAvailability(context.Background(), auth.Caller{}, usecase.AvailabilityQuery{
		Kind:    domain.KindService,
		StaffID: anaStaff,
		From:    atTime(9, 0),
		To:      atTime(13, 0),
	})
	semantic, ok := err.(*usecase.SemanticError)
	if !ok {
		t.Fatalf("GetAvailability(sin rol) = %T (%v), se esperaba un rechazo semántico", err, err)
	}
	if semantic.Code() != usecase.CodeRoleNotAllowed {
		t.Fatalf("code = %q, se esperaba %q (el RBAC decide antes que la configuración)",
			semantic.Code(), usecase.CodeRoleNotAllowed)
	}
}
