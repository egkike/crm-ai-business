package usecase_test

import (
	"context"
	"errors"
	"reflect"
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

	// The agenda reads: where the use case looked (and with which window) and, when the
	// double is configured to fail, the internal error it replays.
	agendaAccounts []string
	agendaClients  []string
	agendaWindows  []domain.BookingRange
	agendaErr      error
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

func (f *fakeBookingStore) BookingsByAccount(_ context.Context, accountID string, window domain.BookingRange) ([]domain.Booking, error) {
	f.agendaAccounts = append(f.agendaAccounts, accountID)
	f.agendaWindows = append(f.agendaWindows, window)
	if f.agendaErr != nil {
		return nil, f.agendaErr
	}
	return f.agendaOf(func(booking domain.Booking) bool { return booking.AccountID == accountID }), nil
}

func (f *fakeBookingStore) BookingsByClient(_ context.Context, clientID string, window domain.BookingRange) ([]domain.Booking, error) {
	f.agendaClients = append(f.agendaClients, clientID)
	f.agendaWindows = append(f.agendaWindows, window)
	if f.agendaErr != nil {
		return nil, f.agendaErr
	}
	return f.agendaOf(func(booking domain.Booking) bool { return booking.ClientID == clientID }), nil
}

// agendaOf answers the stored rows that match filter. The map is read in Go's own order,
// which is arbitrary on purpose: ordering an agenda is the use case's job, so a double
// that pre-sorted the rows would hide a missing sort.
func (f *fakeBookingStore) agendaOf(filter func(domain.Booking) bool) []domain.Booking {
	rows := make([]domain.Booking, 0, len(f.rows))
	for _, booking := range f.rows {
		if filter(booking) {
			rows = append(rows, booking)
		}
	}
	return rows
}

// fakeBookingReader is the read side: the stored rows and the occupancy of a window.
type fakeBookingReader struct {
	byID    map[string]domain.Booking
	inRange []domain.Booking

	windows  []domain.BookingRange
	accounts [][]string

	// businessWindows records the business-wide agenda reads (the owner/admin agenda).
	businessWindows []domain.BookingRange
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

// BookingsOfBusiness answers the business-wide agenda read over the same rows the one-row
// read uses, in Go's own map order (the use case is what orders an agenda).
func (f *fakeBookingReader) BookingsOfBusiness(_ context.Context, window domain.BookingRange) ([]domain.Booking, error) {
	f.businessWindows = append(f.businessWindows, window)
	rows := make([]domain.Booking, 0, len(f.byID))
	for _, booking := range f.byID {
		rows = append(rows, booking)
	}
	return rows, nil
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

func (f *fakeStaff) BookableStaff(_ context.Context, accountID string) (int, bool, bool, error) {
	f.staffLookup = append(f.staffLookup, accountID)
	bufferMin, found := f.bookable[accountID]
	// A booking never reads the presence bit: the slot arithmetic treats "no buffer" and "buffer 0"
	// as the same zero minutes of gap. The calendar's double (schedules_test.go) models the NULL.
	return bufferMin, found, found, nil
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
	addresses *fakeClientPlaces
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
		staff:     newFakeStaff(),
		areas:     newFakeAreas(domain.Area{ID: bookingArea, Name: "ventas"}),
		clients:   newFakeClientDirectory(bookingClient, otherClient),
		addresses: newFakeClientPlaces(),
		items:     &fakeItems{items: map[string]dto.CatalogItemRecord{}},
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
		Addresses: fixture.addresses,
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
		"sin lector de direcciones":   func(deps *usecase.BookingDeps) { deps.Addresses = nil },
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

// TestItemDurationOverridesTheClassOnEveryKindPerRF10 pins RF10's duration rule
// VERBATIM (PRD 1.14, quoted in odd/tasks/bookings.md S1): “cuando el ítem del catálogo
// lleva `duration_min`, ese valor **sobrescribe** la duración de su clase (el ítem manda
// si está cargado; sin él, manda la clase)”.
//
// “El ítem manda” is KIND-BLIND by design, and that is what this test pins: the override
// is a property of the ITEM, not of the class the appointment takes. A *servicio* item
// carrying `duration_min=45` used as the context of a *delivery* appointment sizes that
// appointment at 45 minutes, even though the business configured `delivery_min=20` — the
// appointment keeps being a delivery, only its window follows the item. A future reader
// who finds this surprising should read RF10 before “fixing” it: the assertion below says
// so in the failure message, so the mistake cannot be mistaken for a bug.
//
// The second half is the negation that makes the first one an OVERRIDE and not a
// coincidence: with an item that states no duration, the same delivery lasts
// `delivery_min`. Both halves assert the STORED row, because the window is what the
// overlap guard and the agenda read.
func TestItemDurationOverridesTheClassOnEveryKindPerRF10(t *testing.T) {
	const address = "Av. Siempreviva 742"

	// deliveryFixture configures the class the item will override: delivery_min=20.
	deliveryFixture := func(t *testing.T) *bookingFixture {
		t.Helper()
		fixture := newBookingFixture(t)
		fixture.profiles.minutes[domain.KindDelivery] = 20
		return fixture
	}

	t.Run("el ítem de servicio manda sobre delivery_min", func(t *testing.T) {
		fortyFive := 45
		fixture := deliveryFixture(t)
		fixture.items.items[uuidItem(1)] = dto.CatalogItemRecord{
			ID: uuidItem(1), Kind: dto.CatalogKindServicio, Name: "Instalación de bomba",
			DurationMin: &fortyFive,
		}

		created, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:          domain.KindDelivery,
				StartsAt:      at(10, 0),
				StaffID:       anaStaff,
				Address:       address,
				CatalogItemID: uuidItem(1),
			})
		if err != nil {
			t.Fatalf("CreateBooking() error inesperado: %v", err)
		}

		// RF10: el ítem manda si está cargado, aunque su clase sea otra.
		if created.DurationMin != 45 {
			t.Fatalf("duración = %d, se esperaba 45 (RF10: el ítem manda si está cargado, aunque delivery_min sea 20)",
				created.DurationMin)
		}
		if created.EndsAt != at(10, 45) {
			t.Fatalf("fin = %s, se esperaba %s (45 minutos del ítem, no los 20 de delivery_min)",
				created.EndsAt, at(10, 45))
		}
		// The class is still the appointment's: the item gives context and duration, it
		// does not turn a delivery into a service.
		if created.Kind != domain.KindDelivery {
			t.Fatalf("clase = %q, se esperaba %q", created.Kind, domain.KindDelivery)
		}
		if len(fixture.bookings.inserted) != 1 {
			t.Fatalf("escrituras = %d, se esperaba 1", len(fixture.bookings.inserted))
		}
		stored := fixture.bookings.inserted[0]
		if stored.CatalogItemID != uuidItem(1) {
			t.Fatalf("ítem almacenado = %q, se esperaba %q", stored.CatalogItemID, uuidItem(1))
		}
		if stored.EndsAt != at(10, 45) {
			t.Fatalf("ventana almacenada termina en %s, se esperaba %s (RF10: el ítem manda si está cargado)",
				stored.EndsAt, at(10, 45))
		}
	})

	t.Run("sin duration_min manda la clase", func(t *testing.T) {
		fixture := deliveryFixture(t)
		fixture.items.items[uuidItem(2)] = dto.CatalogItemRecord{
			ID: uuidItem(2), Kind: dto.CatalogKindServicio, Name: "Instalación de bomba",
		}

		created, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:          domain.KindDelivery,
				StartsAt:      at(10, 0),
				StaffID:       anaStaff,
				Address:       address,
				CatalogItemID: uuidItem(2),
			})
		if err != nil {
			t.Fatalf("CreateBooking() error inesperado: %v", err)
		}
		if created.DurationMin != 20 {
			t.Fatalf("duración = %d, se esperaba 20 (delivery_min: el ítem no carga duración)",
				created.DurationMin)
		}
		if created.EndsAt != at(10, 20) {
			t.Fatalf("fin = %s, se esperaba %s (los 20 de delivery_min)", created.EndsAt, at(10, 20))
		}
	})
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

	t.Run("un horario fuera de la grilla no es un horario tomado", func(t *testing.T) {
		// Rider R3-area-off-grid-false-slot-taken (T5): 10:15 no existe en la grilla de
		// 30 minutos que abre a las 9:00, pero NADIE lo ocupa. Decir "ese horario ya está
		// tomado" manda al cliente a elegir otra hora de una lista que tampoco lo tiene,
		// así que el rechazo nombra la causa real: la grilla.
		fixture := newBookingFixture(t)

		_, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:     domain.KindService,
				StartsAt: at(10, 15),
				Area:     "ventas",
			})
		assertSemanticCode(t, err, usecase.CodeBookingSlotOffGrid)
		assertNotTaken(t, err)

		if len(fixture.bookings.inserted) != 0 {
			t.Fatalf("escrituras = %d, se esperaba ninguna", len(fixture.bookings.inserted))
		}
	})

	t.Run("la grilla del área es la que cada staff ofrece, no una del área entera", func(t *testing.T) {
		// El mismo 10:15 del caso anterior, pero Beto trabaja desde las 10:15: la grilla
		// del área es la unión de las grillas de sus miembros, así que ese horario SÍ se
		// puede agendar y el rechazo no debe aparecer.
		fixture := newBookingFixture(t)
		fixture.schedules.schedule[betoStaff] = []domain.ScheduleEntry{{Weekday: 1, StartMin: 10*60 + 15, EndMin: 17 * 60}}

		created, err := fixture.uc.CreateBooking(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
				Kind:     domain.KindService,
				StartsAt: at(10, 15),
				Area:     "ventas",
			})
		if err != nil {
			t.Fatalf("CreateBooking() error inesperado: %v", err)
		}
		if created.AccountID != betoStaff {
			t.Fatalf("staff = %q, se esperaba %q (el único cuya grilla abre a las 10:15)", created.AccountID, betoStaff)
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

// assertNotTaken pins the family of the off-grid rejection: it never claims the slot is
// occupied, because that is the sentence the rider fixed.
func assertNotTaken(t *testing.T, err error) {
	t.Helper()
	var semantic *usecase.SemanticError
	if !errors.As(err, &semantic) {
		t.Fatalf("err = %v (%T), se esperaba *usecase.SemanticError", err, err)
	}
	if strings.Contains(semantic.Message(), "tomado") {
		t.Fatalf("mensaje = %q, no debe decir que el horario está tomado", semantic.Message())
	}
	if !strings.Contains(semantic.Message(), "grilla") {
		t.Fatalf("mensaje = %q, debe nombrar la grilla como causa", semantic.Message())
	}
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
		"list_agenda": func() error {
			_, err := fixture.uc.ListAgenda(ctx, bookingCaller(ownerAccount, auth.RoleOwner), usecase.AgendaQuery{})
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

	// The agenda follows the same order, over the same unconfigured business: the role is
	// decided before the zone, so an unauthorized caller learns nothing about the
	// configuration from the rejection either.
	_, err = fixture.uc.ListAgenda(context.Background(), auth.Caller{}, usecase.AgendaQuery{})
	semantic, ok = err.(*usecase.SemanticError)
	if !ok {
		t.Fatalf("ListAgenda(sin rol) = %T (%v), se esperaba un rechazo semántico", err, err)
	}
	if semantic.Code() != usecase.CodeRoleNotAllowed {
		t.Fatalf("ListAgenda code = %q, se esperaba %q", semantic.Code(), usecase.CodeRoleNotAllowed)
	}
}

// --- agenda ----------------------------------------------------------------

// seedAgenda stores one appointment of the fixture and answers it, so the agenda tests
// read the same rows the lifecycle tests write.
func seedAgenda(
	fixture *bookingFixture,
	id, clientID, accountID, startsAt, endsAt string,
	state domain.BookingState,
) domain.Booking {
	booking := domain.Booking{
		ID:        id,
		ClientID:  clientID,
		AccountID: accountID,
		Kind:      domain.KindService,
		StartsAt:  startsAt,
		EndsAt:    endsAt,
		State:     state,
	}
	fixture.bookings.rows[id] = booking
	return booking
}

// agendaFixture is the three-appointment fixture of the agenda tests: one of the caller
// client with Ana, one of ANOTHER client with Ana and one of the caller client with Beto.
// Every combination of "whose" the narrowing has to tell apart is present.
func agendaFixture(t *testing.T) *bookingFixture {
	t.Helper()

	fixture := newBookingFixture(t)
	seedAgenda(fixture, uuidBooking(1), bookingClient, anaStaff, at(10, 0), at(10, 30), domain.BookingStateActive)
	seedAgenda(fixture, uuidBooking(2), otherClient, anaStaff, at(11, 0), at(11, 30), domain.BookingStateActive)
	seedAgenda(fixture, uuidBooking(3), bookingClient, betoStaff, at(12, 0), at(12, 30), domain.BookingStateCancelled)
	return fixture
}

// agendaIDs lists the ids of the entries in order.
func agendaIDs(result usecase.AgendaResult) []string {
	ids := make([]string, 0, len(result.Entries))
	for _, entry := range result.Entries {
		ids = append(ids, entry.ID)
	}
	return ids
}

// TestListAgendaNarrowsByRole pins the RF10 rule of the agenda ("agenda legible por el
// propio staff") and the double RBAC that carries it: the tool announces the surface, and
// the use case decides WHICH agenda each role may read — a client its own appointments, a
// staff member its own agenda, admin/owner the whole business with optional filters.
//
// The refusals are semantic rejections and not empty lists on purpose: an empty list would
// tell the caller "there is nothing there" about an agenda it may not read, and the
// caller would learn the same fact from a rejection that it learns from somebody else's
// agenda — nothing. A refusal also never reaches the adapter, which is asserted.
func TestListAgendaNarrowsByRole(t *testing.T) {
	cases := []struct {
		name     string
		caller   auth.Caller
		query    usecase.AgendaQuery
		wantIDs  []string
		wantCode usecase.ErrorCode
	}{
		{
			name:    "el cliente ve solo sus reservas",
			caller:  bookingCaller(bookingClient, auth.RoleClient),
			wantIDs: []string{uuidBooking(1), uuidBooking(3)},
		},
		{
			name:     "el cliente no puede pedir la agenda de otro cliente",
			caller:   bookingCaller(bookingClient, auth.RoleClient),
			query:    usecase.AgendaQuery{ClientID: otherClient},
			wantCode: usecase.CodeRoleNotAllowed,
		},
		{
			name:     "el cliente no puede pedir la agenda de un staff",
			caller:   bookingCaller(bookingClient, auth.RoleClient),
			query:    usecase.AgendaQuery{StaffID: anaStaff},
			wantCode: usecase.CodeRoleNotAllowed,
		},
		{
			name:    "el staff ve su propia agenda",
			caller:  bookingCaller(anaStaff, auth.RoleStaff),
			wantIDs: []string{uuidBooking(1), uuidBooking(2)},
		},
		{
			name:     "el staff no ve la agenda de otro staff",
			caller:   bookingCaller(anaStaff, auth.RoleStaff),
			query:    usecase.AgendaQuery{StaffID: betoStaff},
			wantCode: usecase.CodeRoleNotAllowed,
		},
		{
			name:     "el staff no filtra por cliente",
			caller:   bookingCaller(anaStaff, auth.RoleStaff),
			query:    usecase.AgendaQuery{ClientID: otherClient},
			wantCode: usecase.CodeRoleNotAllowed,
		},
		{
			name:    "el owner ve toda la agenda",
			caller:  bookingCaller(ownerAccount, auth.RoleOwner),
			wantIDs: []string{uuidBooking(1), uuidBooking(2), uuidBooking(3)},
		},
		{
			name:    "el admin ve toda la agenda",
			caller:  bookingCaller(ownerAccount, auth.RoleAdmin),
			wantIDs: []string{uuidBooking(1), uuidBooking(2), uuidBooking(3)},
		},
		{
			name:    "el owner filtra por staff",
			caller:  bookingCaller(ownerAccount, auth.RoleOwner),
			query:   usecase.AgendaQuery{StaffID: betoStaff},
			wantIDs: []string{uuidBooking(3)},
		},
		{
			name:    "el owner filtra por cliente",
			caller:  bookingCaller(ownerAccount, auth.RoleOwner),
			query:   usecase.AgendaQuery{ClientID: otherClient},
			wantIDs: []string{uuidBooking(2)},
		},
		{
			name:     "el owner no puede filtrar por staff y cliente a la vez",
			caller:   bookingCaller(ownerAccount, auth.RoleOwner),
			query:    usecase.AgendaQuery{ClientID: otherClient, StaffID: betoStaff},
			wantCode: domain.CodeInvalidBookingReference,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := agendaFixture(t)

			result, err := fixture.uc.ListAgenda(context.Background(), tc.caller, tc.query)
			if tc.wantCode != "" {
				if err == nil {
					t.Fatalf("ListAgenda() = %v, se esperaba el rechazo %q", agendaIDs(result), tc.wantCode)
				}
				semantic, ok := err.(*usecase.SemanticError)
				if !ok {
					t.Fatalf("ListAgenda() = %T (%v), se esperaba un rechazo semántico", err, err)
				}
				if semantic.Code() != tc.wantCode {
					t.Fatalf("code = %q, se esperaba %q", semantic.Code(), tc.wantCode)
				}
				if len(fixture.bookings.agendaAccounts) != 0 || len(fixture.bookings.agendaClients) != 0 ||
					len(fixture.reader.businessWindows) != 0 {
					t.Fatalf("el rechazo consultó la agenda: staff %v / clientes %v / negocio %d",
						fixture.bookings.agendaAccounts, fixture.bookings.agendaClients, len(fixture.reader.businessWindows))
				}
				return
			}

			if err != nil {
				t.Fatalf("ListAgenda() error inesperado: %v", err)
			}
			if got := agendaIDs(result); !reflect.DeepEqual(got, tc.wantIDs) {
				t.Fatalf("agenda = %v, se esperaba %v (ordenada por inicio)", got, tc.wantIDs)
			}
		})
	}
}

// TestListAgendaReadsTheRightAgenda pins WHICH read each narrowed caller produces: the
// client's history, the staff's agenda or the business-wide read — never a third one, and
// never a post-filter of the whole business over somebody else's rows.
func TestListAgendaReadsTheRightAgenda(t *testing.T) {
	t.Run("el cliente lee su historial", func(t *testing.T) {
		fixture := agendaFixture(t)
		if _, err := fixture.uc.ListAgenda(context.Background(),
			bookingCaller(bookingClient, auth.RoleClient), usecase.AgendaQuery{}); err != nil {
			t.Fatalf("ListAgenda() error inesperado: %v", err)
		}
		if !reflect.DeepEqual(fixture.bookings.agendaClients, []string{bookingClient}) {
			t.Fatalf("lecturas por cliente = %v, se esperaba solo la propia", fixture.bookings.agendaClients)
		}
		if len(fixture.bookings.agendaAccounts) != 0 || len(fixture.reader.businessWindows) != 0 {
			t.Fatalf("el cliente disparó una lectura de staff (%v) o del negocio (%d)",
				fixture.bookings.agendaAccounts, len(fixture.reader.businessWindows))
		}
	})

	t.Run("el staff lee su agenda", func(t *testing.T) {
		fixture := agendaFixture(t)
		if _, err := fixture.uc.ListAgenda(context.Background(),
			bookingCaller(anaStaff, auth.RoleStaff), usecase.AgendaQuery{}); err != nil {
			t.Fatalf("ListAgenda() error inesperado: %v", err)
		}
		if !reflect.DeepEqual(fixture.bookings.agendaAccounts, []string{anaStaff}) {
			t.Fatalf("lecturas por staff = %v, se esperaba la propia (%q)", fixture.bookings.agendaAccounts, anaStaff)
		}
		if len(fixture.bookings.agendaClients) != 0 || len(fixture.reader.businessWindows) != 0 {
			t.Fatalf("el staff disparó una lectura por cliente (%v) o del negocio (%d)",
				fixture.bookings.agendaClients, len(fixture.reader.businessWindows))
		}
	})

	t.Run("el owner lee el negocio entero", func(t *testing.T) {
		fixture := agendaFixture(t)
		result, err := fixture.uc.ListAgenda(context.Background(),
			bookingCaller(ownerAccount, auth.RoleOwner), usecase.AgendaQuery{})
		if err != nil {
			t.Fatalf("ListAgenda() error inesperado: %v", err)
		}
		if len(fixture.reader.businessWindows) != 1 {
			t.Fatalf("lecturas del negocio = %d, se esperaba 1", len(fixture.reader.businessWindows))
		}
		if len(fixture.bookings.agendaAccounts) != 0 || len(fixture.bookings.agendaClients) != 0 {
			t.Fatalf("el owner sin filtros leyó por staff (%v) o por cliente (%v)",
				fixture.bookings.agendaAccounts, fixture.bookings.agendaClients)
		}
		if len(result.Entries) == 0 {
			t.Fatal("la agenda del negocio llegó vacía con tres reservas almacenadas")
		}

		// The entry carries the resolved duration and the business-local day the booking
		// belongs to, which is what the agent reads out loud.
		first := result.Entries[0]
		if first.ID != uuidBooking(1) || first.StartsAt != at(10, 0) || first.EndsAt != at(10, 30) {
			t.Fatalf("primera entrada = %+v, se esperaba la reserva de las 10:00", first)
		}
		if first.DurationMin != 30 {
			t.Fatalf("duration_min = %d, se esperaba 30", first.DurationMin)
		}
		if first.Day != "2026-03-02" {
			t.Fatalf("día = %q, se esperaba 2026-03-02 (la fecha del negocio)", first.Day)
		}
	})
}

// TestListAgendaEvaluatesTheWindowInTheBusinessZone pins the other half of the timezone
// contract: the agenda is a set of BUSINESS days, so the requested instants are snapped to
// the local midnights of the business zone before the read. A window bucketed in UTC would
// answer a different set of appointments for a business that does not work on UTC.
//
// The business works at UTC-3: an instant at 00:00Z is still the previous day locally, so
// the read opens at the local midnight of that previous day (03:00Z) and closes at the
// midnight of the day after the last one (03:00Z two days later).
func TestListAgendaEvaluatesTheWindowInTheBusinessZone(t *testing.T) {
	utcMinusThree := time.FixedZone("UTC-3", -3*60*60)
	fixture := newBookingFixtureWithZone(t, configuredZone(utcMinusThree))

	result, err := fixture.uc.ListAgenda(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.AgendaQuery{
			From: time.Date(2026, time.March, 2, 0, 0, 0, 0, time.UTC),
			To:   time.Date(2026, time.March, 3, 0, 0, 0, 0, time.UTC),
		})
	if err != nil {
		t.Fatalf("ListAgenda() error inesperado: %v", err)
	}

	wantFrom := time.Date(2026, time.March, 1, 3, 0, 0, 0, time.UTC).Format(domain.InstantLayout)
	wantTo := time.Date(2026, time.March, 3, 3, 0, 0, 0, time.UTC).Format(domain.InstantLayout)
	if result.From != wantFrom || result.To != wantTo {
		t.Fatalf("ventana = (%s, %s), se esperaba (%s, %s) — las medianoches del negocio",
			result.From, result.To, wantFrom, wantTo)
	}
	if len(fixture.bookings.agendaClients) != 1 {
		t.Fatalf("lecturas por cliente = %d, se esperaba 1", len(fixture.bookings.agendaClients))
	}
	window := fixture.bookings.agendaWindows[0]
	if window.From != wantFrom || window.To != wantTo {
		t.Fatalf("la ventana consultada = (%s, %s), se esperaba (%s, %s) en instantes canónicos",
			window.From, window.To, wantFrom, wantTo)
	}
}

// TestListAgendaKeepsInternalFailuresInternal pins the sanitization boundary of the agenda:
// an adapter failure is not a business rejection and travels as an error the caller wraps,
// never as a Spanish rejection the agent would read to the client.
func TestListAgendaKeepsInternalFailuresInternal(t *testing.T) {
	fixture := agendaFixture(t)
	fixture.bookings.agendaErr = errFakeRepository

	_, err := fixture.uc.ListAgenda(context.Background(), bookingCaller(bookingClient, auth.RoleClient), usecase.AgendaQuery{})
	if err == nil {
		t.Fatal("ListAgenda() = nil error, se esperaba el fallo del adaptador")
	}
	if _, semantic := err.(*usecase.SemanticError); semantic {
		t.Fatalf("ListAgenda() = %v, un fallo interno no puede viajar como rechazo semántico", err)
	}
	if !errors.Is(err, errFakeRepository) {
		t.Fatalf("ListAgenda() = %v, se esperaba el error del adaptador envuelto", err)
	}
}

// errFakeRepository is the internal failure the agenda test injects.
var errFakeRepository = errors.New("sqlite: no such table: bookings (código 1)")

// --- the address pre-fill (RF10, T7) --------------------------------------

// fakeClientPlaces is the ClientAddressReader double: the place each client shared,
// by client id.
type fakeClientPlaces struct {
	places  map[string]usecase.ClientAddress
	readErr error

	readIDs []string
}

func newFakeClientPlaces() *fakeClientPlaces {
	return &fakeClientPlaces{places: map[string]usecase.ClientAddress{}}
}

func (f *fakeClientPlaces) ClientAddressByID(_ context.Context, clientID string) (usecase.ClientAddress, bool, error) {
	f.readIDs = append(f.readIDs, clientID)
	if f.readErr != nil {
		return usecase.ClientAddress{}, false, f.readErr
	}
	place, found := f.places[clientID]
	return place, found, nil
}

// TestCreateBookingPrefillsTheClientsAddress pins the RF10 pre-fill (T7): "Dirección:
// bookings.address con pre-carga opcional desde clients.default_address (+ coordenadas
// si el Cliente compartió su ubicación por WhatsApp)". A domicilio or a delivery booked
// WITHOUT an address is stored with the address the client shared at registration —
// frozen on the row, so a later change of the client's place does not move the
// appointment the staff was sent to.
func TestCreateBookingPrefillsTheClientsAddress(t *testing.T) {
	stored := usecase.ClientAddress{Address: "Av. Siempreviva 742", Lat: point(-34.6037), Lng: point(-58.3816)}

	for _, class := range []domain.BookingKind{domain.KindOnsite, domain.KindDelivery} {
		t.Run(string(class), func(t *testing.T) {
			fixture := newBookingFixture(t)
			fixture.addresses.places[bookingClient] = stored
			// The fixture configures service and onsite; a delivery is only sized when
			// the business configured its own window (RF10: the class default).
			fixture.profiles.minutes[domain.KindDelivery] = 20

			created, err := fixture.uc.CreateBooking(context.Background(),
				bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
					Kind:     class,
					StartsAt: at(9, 0),
					StaffID:  anaStaff,
				})
			if err != nil {
				t.Fatalf("CreateBooking() error inesperado: %v", err)
			}
			assertPlace(t, created.Booking, stored.Address, stored.Lat, stored.Lng)

			if len(fixture.bookings.inserted) != 1 {
				t.Fatalf("escrituras = %d, se esperaba una", len(fixture.bookings.inserted))
			}
			// The stored row is the frozen copy, not a reference to the client.
			assertPlace(t, fixture.bookings.inserted[0], stored.Address, stored.Lat, stored.Lng)

			for _, id := range fixture.addresses.readIDs {
				if id != bookingClient {
					t.Fatalf("dirección leída para %q, se esperaba la del cliente %q", id, bookingClient)
				}
			}
		})
	}
}

// TestCreateBookingWithoutStoredAddressIsRejectedAsToday pins the honesty half of the
// pre-fill: it can only ADD an address. A client that never shared one changes nothing,
// so the domain's rejection — and the fact that nothing is written — is exactly what it
// was before this unit existed.
func TestCreateBookingWithoutStoredAddressIsRejectedAsToday(t *testing.T) {
	fixture := newBookingFixture(t)

	_, err := fixture.uc.CreateBooking(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
			Kind:     domain.KindOnsite,
			StartsAt: at(9, 0),
			StaffID:  anaStaff,
		})
	assertSemantic(t, err, domain.CodeInvalidBookingAddress,
		"la dirección es obligatoria para un turno de asistencia a domicilio.")
	if len(fixture.bookings.inserted) != 0 {
		t.Fatalf("escrituras = %d, se esperaba ninguna", len(fixture.bookings.inserted))
	}
	if len(fixture.addresses.readIDs) != 1 {
		t.Fatalf("lecturas de dirección = %d, se esperaba 1 (la pre-carga consultó al cliente)", len(fixture.addresses.readIDs))
	}
}

// TestCreateBookingExplicitAddressAlwaysWins pins the precedence rule: "An address the
// caller DID send always wins — the pre-fill never overrides". The stored place is not
// even read when the request carries one, and the coordinates of the request keep their
// precedence too.
func TestCreateBookingExplicitAddressAlwaysWins(t *testing.T) {
	fixture := newBookingFixture(t)
	fixture.addresses.places[bookingClient] = usecase.ClientAddress{
		Address: "Dirección vieja 1", Lat: point(-34.6037), Lng: point(-58.3816),
	}

	created, err := fixture.uc.CreateBooking(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
			Kind:     domain.KindOnsite,
			StartsAt: at(9, 0),
			StaffID:  anaStaff,
			Address:  "Dirección que confirmó 999",
			Lat:      point(-31.4167),
			Lng:      point(-64.1833),
		})
	if err != nil {
		t.Fatalf("CreateBooking() error inesperado: %v", err)
	}
	assertPlace(t, created.Booking, "Dirección que confirmó 999", point(-31.4167), point(-64.1833))
	if len(fixture.addresses.readIDs) != 0 {
		t.Fatalf("la dirección del cliente se leyó %d veces, se esperaba 0 (el request manda)", len(fixture.addresses.readIDs))
	}
}

// TestCreateBookingPrefillKeepsTheCallersCoordinates pins the field-by-field
// precedence: an address-less request that DOES carry coordinates (a location shared in
// the conversation) takes the address from the client and keeps its own point — the
// pre-fill never rewrites a fact the caller just sent.
func TestCreateBookingPrefillKeepsTheCallersCoordinates(t *testing.T) {
	fixture := newBookingFixture(t)
	fixture.addresses.places[bookingClient] = usecase.ClientAddress{
		Address: "Av. Siempreviva 742", Lat: point(-34.6037), Lng: point(-58.3816),
	}

	created, err := fixture.uc.CreateBooking(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
			Kind:     domain.KindOnsite,
			StartsAt: at(9, 0),
			StaffID:  anaStaff,
			Lat:      point(-31.4167),
			Lng:      point(-64.1833),
		})
	if err != nil {
		t.Fatalf("CreateBooking() error inesperado: %v", err)
	}
	assertPlace(t, created.Booking, "Av. Siempreviva 742", point(-31.4167), point(-64.1833))
}

// TestCreateBookingServiceNeverPrefills pins the class rule: a 'servicio' happens at the
// business, so it must not inherit the client's place — a pre-filled address would turn
// a valid service appointment into the domain's "un turno de servicio presencial no lleva
// dirección" rejection.
func TestCreateBookingServiceNeverPrefills(t *testing.T) {
	fixture := newBookingFixture(t)
	fixture.addresses.places[bookingClient] = usecase.ClientAddress{
		Address: "Av. Siempreviva 742", Lat: point(-34.6037), Lng: point(-58.3816),
	}

	created, err := fixture.uc.CreateBooking(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
			Kind:     domain.KindService,
			StartsAt: at(9, 0),
			StaffID:  anaStaff,
		})
	if err != nil {
		t.Fatalf("CreateBooking() error inesperado: %v", err)
	}
	assertPlace(t, created.Booking, "", nil, nil)
	if len(fixture.addresses.readIDs) != 0 {
		t.Fatalf("la dirección del cliente se leyó %d veces, se esperaba 0 (un servicio no lleva dirección)", len(fixture.addresses.readIDs))
	}
}

// TestCreateBookingKeepsAFailingAddressReadInternal pins the failure class: a repository
// error while reading the client's place is an internal failure (never a semantic one),
// so it cannot masquerade as "the client has no address".
func TestCreateBookingKeepsAFailingAddressReadInternal(t *testing.T) {
	fixture := newBookingFixture(t)
	fixture.addresses.readErr = errors.New("database is locked")

	_, err := fixture.uc.CreateBooking(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
			Kind:     domain.KindOnsite,
			StartsAt: at(9, 0),
			StaffID:  anaStaff,
		})
	if err == nil {
		t.Fatal("CreateBooking() debía fallar con la lectura de la dirección rota")
	}
	var semantic *usecase.SemanticError
	if errors.As(err, &semantic) {
		t.Fatalf("err = %v, un fallo de lectura no es un rechazo de negocio", err)
	}
	if len(fixture.bookings.inserted) != 0 {
		t.Fatalf("escrituras = %d, se esperaba ninguna", len(fixture.bookings.inserted))
	}
}

// assertPlace pins the address and coordinates of a booking.
func assertPlace(t *testing.T, booking domain.Booking, address string, lat, lng *float64) {
	t.Helper()
	if booking.Address != address {
		t.Fatalf("dirección = %q, se esperaba %q", booking.Address, address)
	}
	if (lat == nil) != (booking.Lat == nil) || (lng == nil) != (booking.Lng == nil) {
		t.Fatalf("coordenadas = (%v, %v), se esperaba (%v, %v)", booking.Lat, booking.Lng, lat, lng)
	}
	if lat != nil && (*booking.Lat != *lat || *booking.Lng != *lng) {
		t.Fatalf("coordenadas = (%v, %v), se esperaba (%v, %v)", *booking.Lat, *booking.Lng, *lat, *lng)
	}
}

// TestCreateBookingSeparatesAnEmptyPlaceFromAFailingRead pins advisory R4-002 of the T7
// review (review-4752ce9307f33209): the two answers a failing-or-empty read can give are
// DIFFERENT facts about the world and must stay different error classes.
//
//   - "the client has no stored place" is a fact about the DATA: the pre-fill adds
//     nothing, the request keeps what it came with, and the domain's own rejection
//     (invalid_booking_address) answers the domicilio that arrived without an address;
//   - a reader failure is an INFRASTRUCTURE failure: it says nothing about whether the
//     client shared a place, so answering the semantic rejection would state a fact the
//     repository never reported, and a caller would repeat a conversation that cannot fix
//     a locked database. It stays an internal error, which the sanitization boundary
//     collapses to the generic message.
//
// The distinction is asserted by class, never by message: both cases run over the same
// fixture and the same request, and only the reader's answer differs.
func TestCreateBookingSeparatesAnEmptyPlaceFromAFailingRead(t *testing.T) {
	emptyPlace := bookDomicilioWithoutAddress(t, false)
	brokenRead := bookDomicilioWithoutAddress(t, true)

	var emptySemantic *usecase.SemanticError
	if !errors.As(emptyPlace, &emptySemantic) {
		t.Fatalf("sin lugar guardado: err = %v (%T), se esperaba el rechazo semántico del dominio", emptyPlace, emptyPlace)
	}
	if emptySemantic.Code() != domain.CodeInvalidBookingAddress {
		t.Fatalf("sin lugar guardado: code = %q, se esperaba %q", emptySemantic.Code(), domain.CodeInvalidBookingAddress)
	}

	if brokenRead == nil {
		t.Fatal("lectura rota: se esperaba un error, y no el éxito de un turno sin dirección")
	}
	var brokenSemantic *usecase.SemanticError
	if errors.As(brokenRead, &brokenSemantic) {
		t.Fatalf("lectura rota: err = %v, un fallo de infraestructura no es un rechazo de negocio", brokenRead)
	}
}

// bookDomicilioWithoutAddress books a domicilio with no address over a fresh fixture,
// with the client-place reader either answering "no stored place" or failing.
func bookDomicilioWithoutAddress(t *testing.T, failRead bool) error {
	t.Helper()

	fixture := newBookingFixture(t)
	if failRead {
		fixture.addresses.readErr = errors.New("database is locked")
	}

	_, err := fixture.uc.CreateBooking(context.Background(),
		bookingCaller(bookingClient, auth.RoleClient), usecase.BookingRequest{
			Kind:     domain.KindOnsite,
			StartsAt: at(9, 0),
			StaffID:  anaStaff,
		})

	if len(fixture.addresses.readIDs) != 1 {
		t.Fatalf("lecturas de dirección = %d, se esperaba 1 (la pre-carga consultó al cliente)", len(fixture.addresses.readIDs))
	}
	if len(fixture.bookings.inserted) != 0 {
		t.Fatalf("escrituras = %d, se esperaba ninguna en ambos casos", len(fixture.bookings.inserted))
	}
	return err
}
