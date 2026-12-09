package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
	_ "time/tzdata" // the zone database the adapter validates against, embedded so the tests never depend on the host's zoneinfo

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the RF10 persistence adapter (T3): the no-overbooking contract
// of the write, the supersede semantics of a reschedule and the range filtering of
// every booking read. The tests run against a real migrated SQLite file because
// the invariants they pin — the overlap guard inside the write, the all-or-nothing
// transaction of a reschedule — are properties of the SQL, not of a Go function.

// The adapter implements the two domain ports of F3 and the two application ports the
// booking use cases declare (structural satisfaction, which is what makes the wiring
// of T4 possible without the adapter importing the application layer). Pinned here so
// a signature change breaks the build instead of the wiring.
var (
	_ domain.BookingStore            = (*repository.BookingsRepo)(nil)
	_ domain.BookingProfileStore     = (*repository.BookingsRepo)(nil)
	_ domain.BusinessTimezoneStore   = (*repository.BookingsRepo)(nil)
	_ usecase.BookingReader          = (*repository.BookingsRepo)(nil)
	_ usecase.BookableStaffDirectory = (*repository.BookingsRepo)(nil)
)

// newBookingsOf wires the adapter over handle.
func newBookingsOf(t *testing.T, handle *sql.DB) *repository.BookingsRepo {
	t.Helper()
	repo, err := repository.NewBookingsRepo(handle)
	if err != nil {
		t.Fatalf("NewBookingsRepo() error inesperado: %v", err)
	}
	return repo
}

// instant builds the canonical stored shape of an instant (UTC, milliseconds, Z)
// from a clock time on the fixture day. The tests must hand the adapter canonical
// values: Booking.Validate enforces that form, so a fixture in another spelling
// would be pinned against a row no use case can produce.
func instant(hour, minute int) string {
	return time.Date(2026, time.March, 2, hour, minute, 0, 0, time.UTC).Format(domain.InstantLayout)
}

// staffFixture is the shape of a bookable (or not) accounts row.
type staffFixture struct {
	id         string
	name       string
	bookable   bool
	bufferMin  *int
	memberArea string
}

// seedBookableStaff inserts the accounts row and, when memberArea is set, its membership.
func seedBookableStaff(t *testing.T, handle *sql.DB, staff staffFixture) {
	t.Helper()
	bookable := 0
	if staff.bookable {
		bookable = 1
	}
	_, err := handle.Exec(
		`INSERT INTO accounts (id, email, role, is_active, display_name, is_bookable, buffer_min)
		 VALUES (?, ?, 'staff', 1, ?, ?, ?)`,
		staff.id, staff.id+"@example.com", staff.name, bookable, staff.bufferMin,
	)
	if err != nil {
		t.Fatalf("sembrar el staff %s: %v", staff.id, err)
	}
	if staff.memberArea != "" {
		if _, err := handle.Exec(
			`INSERT INTO areas_accounts (area_id, account_id) VALUES (?, ?)`,
			staff.memberArea, staff.id); err != nil {
			t.Fatalf("sembrar la membresía de %s: %v", staff.id, err)
		}
	}
}

// activeBooking is the fixture shape of one bookings row in a given state.
type activeBooking struct {
	id        string
	clientID  string
	accountID string
	kind      domain.BookingKind
	startsAt  string
	endsAt    string
	state     domain.BookingState
	createdAt string
}

// seedBooking inserts one booking row directly, so a read test can build the
// stored state it needs without going through the write under test.
func seedBooking(t *testing.T, handle *sql.DB, booking activeBooking) {
	t.Helper()
	state := booking.state
	if state == "" {
		state = domain.BookingStateActive
	}
	createdAt := booking.createdAt
	if createdAt == "" {
		createdAt = instant(0, 0)
	}
	if _, err := handle.Exec(
		`INSERT INTO bookings (id, client_id, account_id, kind, starts_at, ends_at, state, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		booking.id, booking.clientID, booking.accountID, string(booking.kind),
		booking.startsAt, booking.endsAt, string(state), createdAt, createdAt,
	); err != nil {
		t.Fatalf("sembrar la reserva %s: %v", booking.id, err)
	}
}

// countRows counts the rows of one table: the assertion a rejected write needs
// ("nothing was written").
func countRows(t *testing.T, handle *sql.DB, query string, args ...any) int {
	t.Helper()
	var count int
	if err := handle.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("contar filas: %v", err)
	}
	return count
}

// bookingOf builds the service appointment the tests insert.
func bookingOf(id, clientID, accountID, startsAt, endsAt string) domain.Booking {
	return domain.Booking{
		ID:        id,
		ClientID:  clientID,
		AccountID: accountID,
		Kind:      domain.KindService,
		StartsAt:  startsAt,
		EndsAt:    endsAt,
		State:     domain.BookingStateActive,
	}
}

// TestNewBookingsRepoRejectsNilHandle pins the fail-closed construction rule.
func TestNewBookingsRepoRejectsNilHandle(t *testing.T) {
	repo, err := repository.NewBookingsRepo(nil)
	if err == nil {
		t.Fatal("NewBookingsRepo(nil) debía fallar (fail-closed)")
	}
	if repo != nil {
		t.Fatalf("NewBookingsRepo(nil) devolvió un adaptador utilizable: %+v", repo)
	}
}

// TestInsertBookingStoresTheRow pins the happy path through the port: the row is
// stored as given and read back with every field of the entity.
func TestInsertBookingStoresTheRow(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})

	lat, lng := -34.6, -58.4
	booking := bookingOf(uuid(900), uuid(1), uuid(60), instant(10, 0), instant(10, 30))
	booking.Kind = domain.KindOnsite
	booking.Address = "Av. Siempreviva 742"
	booking.Lat = &lat
	booking.Lng = &lng
	booking.Notes = "timbre roto"

	if err := repo.InsertBooking(ctx, booking); err != nil {
		t.Fatalf("InsertBooking() error inesperado: %v", err)
	}

	stored, found, err := repo.BookingByID(ctx, uuid(900))
	if err != nil {
		t.Fatalf("BookingByID() error inesperado: %v", err)
	}
	if !found {
		t.Fatal("BookingByID() no encontró la reserva recién escrita")
	}
	if stored.ClientID != booking.ClientID || stored.AccountID != booking.AccountID {
		t.Fatalf("referencias = (%q, %q), se esperaba (%q, %q)",
			stored.ClientID, stored.AccountID, booking.ClientID, booking.AccountID)
	}
	if stored.Kind != booking.Kind || stored.State != domain.BookingStateActive {
		t.Fatalf("clase/estado = (%q, %q), se esperaba (%q, %q)",
			stored.Kind, stored.State, booking.Kind, domain.BookingStateActive)
	}
	if stored.StartsAt != booking.StartsAt || stored.EndsAt != booking.EndsAt {
		t.Fatalf("ventana = [%s, %s), se esperaba [%s, %s)",
			stored.StartsAt, stored.EndsAt, booking.StartsAt, booking.EndsAt)
	}
	if stored.Address != booking.Address || stored.Notes != booking.Notes {
		t.Fatalf("dirección/notas = (%q, %q), se esperaba (%q, %q)",
			stored.Address, stored.Notes, booking.Address, booking.Notes)
	}
	if stored.Lat == nil || stored.Lng == nil || *stored.Lat != lat || *stored.Lng != lng {
		t.Fatalf("coordenadas = (%v, %v), se esperaba (%v, %v)", stored.Lat, stored.Lng, lat, lng)
	}
}

// TestBookingByIDReadsANonCanonicalRow pins the tolerant half of the instant contract:
// a row already on disk in another spelling of the same moment (an offset, finer
// precision) is read back in the canonical form, so it still compares textually
// against the rows the write produces.
func TestBookingByIDReadsANonCanonicalRow(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
	if _, err := handle.Exec(
		`INSERT INTO bookings (id, client_id, account_id, kind, starts_at, ends_at, state)
		 VALUES (?, ?, ?, 'servicio', '2026-03-02T12:00:00+02:00', '2026-03-02T12:30:00+02:00', 'activa')`,
		uuid(940), uuid(1), uuid(60)); err != nil {
		t.Fatalf("sembrar la reserva no canónica: %v", err)
	}

	booking, found, err := repo.BookingByID(ctx, uuid(940))
	if err != nil || !found {
		t.Fatalf("BookingByID() = (%v, %v), se esperaba encontrada", found, err)
	}
	if booking.StartsAt != instant(10, 0) || booking.EndsAt != instant(10, 30) {
		t.Fatalf("ventana leída = [%s, %s), se esperaba [%s, %s)",
			booking.StartsAt, booking.EndsAt, instant(10, 0), instant(10, 30))
	}
}

// TestInsertBookingRejectsOverlap pins RF10's no-overbooking rule from the write:
// a second active booking that intersects the window of an existing one is
// rejected with domain.ErrBookingOverlap and nothing is written.
func TestInsertBookingRejectsOverlap(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name     string
		prepare  func(t *testing.T, handle *sql.DB, repo *repository.BookingsRepo)
		booking  func() domain.Booking
		rejected bool
	}{
		{
			name:    "una reserva activa que empieza antes y termina dentro se rechaza",
			prepare: func(t *testing.T, handle *sql.DB, _ *repository.BookingsRepo) { seedExistingBookings(t, handle) },
			booking: func() domain.Booking {
				return bookingOf(uuid(910), uuid(1), uuid(60), instant(10, 15), instant(10, 45))
			},
			rejected: true,
		},
		{
			name:    "una reserva activa que contiene la ventana se rechaza",
			prepare: func(t *testing.T, handle *sql.DB, _ *repository.BookingsRepo) { seedExistingBookings(t, handle) },
			booking: func() domain.Booking {
				return bookingOf(uuid(911), uuid(1), uuid(60), instant(10, 0), instant(10, 30))
			},
			rejected: true,
		},
		{
			name:    "una reserva activa que empieza dentro y termina después se rechaza",
			prepare: func(t *testing.T, handle *sql.DB, _ *repository.BookingsRepo) { seedExistingBookings(t, handle) },
			booking: func() domain.Booking {
				return bookingOf(uuid(912), uuid(1), uuid(60), instant(9, 45), instant(10, 10))
			},
			rejected: true,
		},
		{
			name:    "una reserva que empieza donde la otra termina se acepta",
			prepare: func(t *testing.T, handle *sql.DB, _ *repository.BookingsRepo) { seedExistingBookings(t, handle) },
			booking: func() domain.Booking {
				return bookingOf(uuid(913), uuid(1), uuid(60), instant(10, 30), instant(11, 0))
			},
		},
		{
			name: "una reserva cancelada no bloquea su ventana",
			prepare: func(t *testing.T, handle *sql.DB, _ *repository.BookingsRepo) {
				seedBooking(t, handle, activeBooking{
					id: uuid(920), clientID: uuid(1), accountID: uuid(60),
					kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
					state: domain.BookingStateCancelled,
				})
			},
			booking: func() domain.Booking {
				return bookingOf(uuid(914), uuid(1), uuid(60), instant(10, 0), instant(10, 30))
			},
		},
		{
			name: "una reserva reprogramada no bloquea su ventana",
			prepare: func(t *testing.T, handle *sql.DB, _ *repository.BookingsRepo) {
				seedBooking(t, handle, activeBooking{
					id: uuid(921), clientID: uuid(1), accountID: uuid(60),
					kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
					state: domain.BookingStateRescheduled,
				})
			},
			booking: func() domain.Booking {
				return bookingOf(uuid(915), uuid(1), uuid(60), instant(10, 0), instant(10, 30))
			},
		},
		{
			name:    "la misma ventana de otro staff se acepta",
			prepare: func(t *testing.T, handle *sql.DB, _ *repository.BookingsRepo) { seedExistingBookings(t, handle) },
			booking: func() domain.Booking {
				return bookingOf(uuid(916), uuid(1), uuid(61), instant(10, 0), instant(10, 30))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handle := openDB(t)
			repo := newBookingsOf(t, handle)
			seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
			seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
			seedBookableStaff(t, handle, staffFixture{id: uuid(61), name: "Beto", bookable: true})
			tc.prepare(t, handle, repo)

			before := countRows(t, handle, `SELECT COUNT(*) FROM bookings`)
			err := repo.InsertBooking(ctx, tc.booking())
			after := countRows(t, handle, `SELECT COUNT(*) FROM bookings`)

			if tc.rejected {
				if !errors.Is(err, domain.ErrBookingOverlap) {
					t.Fatalf("InsertBooking() error = %v, se esperaba domain.ErrBookingOverlap", err)
				}
				if after != before {
					t.Fatalf("filas de bookings = %d, se esperaba %d (un rechazo no escribe nada)", after, before)
				}
				return
			}
			if err != nil {
				t.Fatalf("InsertBooking() error inesperado: %v", err)
			}
			if after != before+1 {
				t.Fatalf("filas de bookings = %d, se esperaba %d", after, before+1)
			}
		})
	}
}

// seedExistingBookings stores the account and the appointment the overlap
// subtests collide with: client uuid(1), staff uuid(60), window 10:00–10:30.
func seedExistingBookings(t *testing.T, handle *sql.DB) {
	t.Helper()
	seedBooking(t, handle, activeBooking{
		id: uuid(901), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
	})
}

// TestInsertBookingConcurrentSameSlot pins the race the rule exists to close: two
// callers inserting the same window of the same staff must produce exactly one row
// and exactly one semantic overlap rejection. The invariant lives in the write, so
// no interleaving of the two calls can produce two active bookings.
func TestInsertBookingConcurrentSameSlot(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})

	const attempts = 2
	errs := make([]error, attempts)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for index := 0; index < attempts; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			errs[index] = repo.InsertBooking(ctx, bookingOf(
				uuid(930+index), uuid(1), uuid(60), instant(10, 0), instant(10, 30)))
		}(index)
	}
	close(start)
	wg.Wait()

	var accepted, rejected int
	for _, err := range errs {
		switch {
		case err == nil:
			accepted++
		case errors.Is(err, domain.ErrBookingOverlap):
			rejected++
		default:
			t.Fatalf("InsertBooking() error inesperado: %v", err)
		}
	}
	if accepted != 1 || rejected != 1 {
		t.Fatalf("aceptadas/rechazadas = %d/%d, se esperaba 1/1 (errores: %v)", accepted, rejected, errs)
	}
	if rows := countRows(t, handle, `SELECT COUNT(*) FROM bookings`); rows != 1 {
		t.Fatalf("filas de bookings = %d, se esperaba 1", rows)
	}
}

// TestCancelBookingFreesTheWindow pins the cancel semantics of the port: the row
// becomes 'cancelada' (found=true), a second cancel is SUCCESS without touching the
// row, an unknown id is found=false, and a 'reprogramada' row is never rewritten —
// history is not resurrected into a cancellation.
func TestCancelBookingFreesTheWindow(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
	seedBooking(t, handle, activeBooking{
		id: uuid(901), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(902), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(11, 0), endsAt: instant(11, 30),
		state: domain.BookingStateRescheduled,
	})

	cancelled, found, err := repo.CancelBooking(ctx, uuid(901))
	if err != nil {
		t.Fatalf("CancelBooking() error inesperado: %v", err)
	}
	if !found || cancelled.State != domain.BookingStateCancelled {
		t.Fatalf("CancelBooking() = (%q, %v), se esperaba ('cancelada', true)", cancelled.State, found)
	}

	// La ventana quedó libre: la misma staff acepta una reserva nueva en ese horario.
	if err := repo.InsertBooking(ctx, bookingOf(uuid(903), uuid(1), uuid(60), instant(10, 0), instant(10, 30))); err != nil {
		t.Fatalf("InsertBooking() tras cancelar error inesperado: %v", err)
	}

	again, found, err := repo.CancelBooking(ctx, uuid(901))
	if err != nil || !found {
		t.Fatalf("CancelBooking() repetido = (%v, %v), se esperaba éxito", found, err)
	}
	if again.State != domain.BookingStateCancelled {
		t.Fatalf("estado tras cancelar dos veces = %q, se esperaba 'cancelada'", again.State)
	}

	if _, found, err := repo.CancelBooking(ctx, uuid(999)); err != nil || found {
		t.Fatalf("CancelBooking(desconocida) = (%v, %v), se esperaba (false, nil)", found, err)
	}

	history, found, err := repo.CancelBooking(ctx, uuid(902))
	if err != nil || !found {
		t.Fatalf("CancelBooking(reprogramada) = (%v, %v), se esperaba (true, nil)", found, err)
	}
	if history.State != domain.BookingStateRescheduled {
		t.Fatalf("estado de la reserva reprogramada = %q, se esperaba que no cambie", history.State)
	}
}

// TestRescheduleBookingSupersedesAndKeepsHistory pins the port's reschedule
// contract: the previous row becomes 'reprogramada' keeping its ORIGINAL window, a
// new 'activa' row carries the new one, and the whole move is all-or-nothing.
func TestRescheduleBookingSupersedesAndKeepsHistory(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
	seedBooking(t, handle, activeBooking{
		id: uuid(901), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
	})
	// La ventana destino está ocupada por otra reserva activa.
	seedClient(t, handle, client{id: uuid(2), phone: "+5491100000002", name: "Otro ****0002"})
	seedBooking(t, handle, activeBooking{
		id: uuid(902), clientID: uuid(2), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(12, 0), endsAt: instant(12, 30),
	})

	t.Run("reprogramar a una ventana ocupada no escribe nada", func(t *testing.T) {
		next := bookingOf(uuid(904), uuid(1), uuid(60), instant(12, 0), instant(12, 30))
		before := countRows(t, handle, `SELECT COUNT(*) FROM bookings`)
		if _, found, err := repo.RescheduleBooking(ctx, uuid(901), next); !errors.Is(err, domain.ErrBookingOverlap) || !found {
			t.Fatalf("RescheduleBooking() = (%v, %v), se esperaba (true, domain.ErrBookingOverlap)", found, err)
		}
		if after := countRows(t, handle, `SELECT COUNT(*) FROM bookings`); after != before {
			t.Fatalf("filas de bookings = %d, se esperaba %d (la transacción es todo o nada)", after, before)
		}
		previous, _, err := repo.BookingByID(ctx, uuid(901))
		if err != nil {
			t.Fatalf("BookingByID() error inesperado: %v", err)
		}
		if previous.State != domain.BookingStateActive {
			t.Fatalf("estado de la reserva original = %q, se esperaba 'activa' tras el rechazo", previous.State)
		}
	})

	t.Run("reprogramar supersede la fila vieja e inserta la nueva", func(t *testing.T) {
		next := bookingOf(uuid(905), uuid(1), uuid(60), instant(15, 0), instant(15, 30))
		created, found, err := repo.RescheduleBooking(ctx, uuid(901), next)
		if err != nil || !found {
			t.Fatalf("RescheduleBooking() = (%v, %v), se esperaba éxito", found, err)
		}
		if created.ID != uuid(905) || created.StartsAt != next.StartsAt {
			t.Fatalf("reserva nueva = (%q, %s), se esperaba (%q, %s)",
				created.ID, created.StartsAt, next.ID, next.StartsAt)
		}
		if created.State != domain.BookingStateActive {
			t.Fatalf("estado de la reserva nueva = %q, se esperaba 'activa'", created.State)
		}

		previous, _, err := repo.BookingByID(ctx, uuid(901))
		if err != nil {
			t.Fatalf("BookingByID() error inesperado: %v", err)
		}
		if previous.State != domain.BookingStateRescheduled {
			t.Fatalf("estado de la reserva original = %q, se esperaba 'reprogramada'", previous.State)
		}
		if previous.StartsAt != instant(10, 0) || previous.EndsAt != instant(10, 30) {
			t.Fatalf("la fila reprogramada conserva su ventana original, se obtuvo [%s, %s)",
				previous.StartsAt, previous.EndsAt)
		}

		// La fila reprogramada ya no bloquea su ventana original.
		if err := repo.InsertBooking(ctx, bookingOf(uuid(906), uuid(2), uuid(60), instant(10, 0), instant(10, 30))); err != nil {
			t.Fatalf("InsertBooking() en la ventana liberada error inesperado: %v", err)
		}
	})

	t.Run("reprogramar una reserva inexistente no escribe nada", func(t *testing.T) {
		next := bookingOf(uuid(907), uuid(1), uuid(60), instant(16, 0), instant(16, 30))
		before := countRows(t, handle, `SELECT COUNT(*) FROM bookings`)
		if _, found, err := repo.RescheduleBooking(ctx, uuid(999), next); err != nil || found {
			t.Fatalf("RescheduleBooking(desconocida) = (%v, %v), se esperaba (false, nil)", found, err)
		}
		if after := countRows(t, handle, `SELECT COUNT(*) FROM bookings`); after != before {
			t.Fatalf("filas de bookings = %d, se esperaba %d", after, before)
		}
	})
}

// TestBookingsByAccountFiltersByWindow pins the agenda read: only the bookings that
// INTERSECT the window are returned, ordered by starts_at and in every state (the
// state filter belongs to the caller).
func TestBookingsByAccountFiltersByWindow(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
	seedBookableStaff(t, handle, staffFixture{id: uuid(61), name: "Beto", bookable: true})
	seedBooking(t, handle, activeBooking{
		id: uuid(901), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(9, 0), endsAt: instant(9, 30),
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(902), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
		state: domain.BookingStateCancelled,
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(903), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(11, 0), endsAt: instant(11, 30),
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(904), clientID: uuid(1), accountID: uuid(61),
		kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
	})

	window := domain.BookingRange{From: instant(9, 45), To: instant(11, 15)}
	bookings, err := repo.BookingsByAccount(ctx, uuid(60), window)
	if err != nil {
		t.Fatalf("BookingsByAccount() error inesperado: %v", err)
	}
	got := make([]string, 0, len(bookings))
	for _, booking := range bookings {
		got = append(got, booking.ID)
		if booking.AccountID != uuid(60) {
			t.Fatalf("la lectura trajo una reserva de otro staff: %+v", booking)
		}
	}
	// 9:00–9:30 queda fuera (termina antes del inicio de la ventana), 10:00 entra
	// aunque esté cancelada (el estado es filtro del llamador) y 11:00 entra porque
	// intersecta.
	want := []string{uuid(902), uuid(903)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reservas = %v, se esperaba %v", got, want)
	}

	unbounded, err := repo.BookingsByAccount(ctx, uuid(60), domain.BookingRange{})
	if err != nil {
		t.Fatalf("BookingsByAccount(sin ventana) error inesperado: %v", err)
	}
	if len(unbounded) != 3 {
		t.Fatalf("reservas sin ventana = %d, se esperaba 3", len(unbounded))
	}
}

// TestBookingsOfBusinessFiltersByWindow pins the business-wide agenda read: EVERY
// appointment of the business that intersects the window, whatever staff works it and in
// every state, ordered by start. It is what an owner or an admin reads when the agenda it
// asks for names no staff and no client — the read `list_agenda` needs so "todas" is one
// statement instead of one query per bookable account.
func TestBookingsOfBusinessFiltersByWindow(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
	seedBookableStaff(t, handle, staffFixture{id: uuid(61), name: "Beto", bookable: true})
	seedBooking(t, handle, activeBooking{
		id: uuid(901), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(9, 0), endsAt: instant(9, 30),
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(902), clientID: uuid(1), accountID: uuid(61),
		kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
		state: domain.BookingStateCancelled,
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(903), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(13, 0), endsAt: instant(13, 30),
	})

	window := domain.BookingRange{From: instant(9, 45), To: instant(11, 15)}
	windowed, err := repo.BookingsOfBusiness(ctx, window)
	if err != nil {
		t.Fatalf("BookingsOfBusiness() error inesperado: %v", err)
	}
	got := make([]string, 0, len(windowed))
	for _, booking := range windowed {
		got = append(got, booking.ID)
	}
	// 9:00–9:30 termina antes del inicio de la ventana; 13:00 arranca después de su fin.
	// 10:00 entra aunque esté cancelada: el estado es filtro del llamador.
	if want := []string{uuid(902)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reservas de la ventana = %v, se esperaba %v", got, want)
	}

	all, err := repo.BookingsOfBusiness(ctx, domain.BookingRange{})
	if err != nil {
		t.Fatalf("BookingsOfBusiness(sin ventana) error inesperado: %v", err)
	}
	got = make([]string, 0, len(all))
	for _, booking := range all {
		got = append(got, booking.ID)
	}
	if want := []string{uuid(901), uuid(902), uuid(903)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reservas sin ventana = %v, se esperaba %v (todas, ordenadas por inicio)", got, want)
	}
}

// TestBookingsByClientFiltersByWindow pins the client history read.
func TestBookingsByClientFiltersByWindow(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedClient(t, handle, client{id: uuid(2), phone: "+5491100000002", name: "Otro ****0002"})
	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
	seedBookableStaff(t, handle, staffFixture{id: uuid(61), name: "Beto", bookable: true})
	seedBooking(t, handle, activeBooking{
		id: uuid(901), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(9, 0), endsAt: instant(9, 30),
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(902), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(13, 0), endsAt: instant(13, 30),
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(903), clientID: uuid(2), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(13, 0), endsAt: instant(13, 30),
	})

	bookings, err := repo.BookingsByClient(ctx, uuid(1), domain.BookingRange{From: instant(12, 0)})
	if err != nil {
		t.Fatalf("BookingsByClient() error inesperado: %v", err)
	}
	if len(bookings) != 1 || bookings[0].ID != uuid(902) {
		t.Fatalf("reservas del cliente = %+v, se esperaba solo %s", bookings, uuid(902))
	}
}

// TestBookingsInRangeGroupsTheAreaStaff pins the read the availability calculation
// uses for an area: the bookings of several staff in one query, ordered by staff and
// start, so the caller groups them without a second read.
func TestBookingsInRangeGroupsTheAreaStaff(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
	seedBookableStaff(t, handle, staffFixture{id: uuid(61), name: "Beto", bookable: true})
	seedBookableStaff(t, handle, staffFixture{id: uuid(62), name: "Caro", bookable: true})
	seedBooking(t, handle, activeBooking{
		id: uuid(901), clientID: uuid(1), accountID: uuid(61),
		kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(902), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(11, 0), endsAt: instant(11, 30),
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(903), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(9, 0), endsAt: instant(9, 30),
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(904), clientID: uuid(1), accountID: uuid(62),
		kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
	})

	bookings, err := repo.BookingsInRange(ctx, []string{uuid(60), uuid(61)}, domain.BookingRange{})
	if err != nil {
		t.Fatalf("BookingsInRange() error inesperado: %v", err)
	}
	got := make([]string, 0, len(bookings))
	for _, booking := range bookings {
		got = append(got, booking.ID)
	}
	want := []string{uuid(903), uuid(902), uuid(901)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reservas = %v, se esperaba %v (ordenadas por staff y luego por inicio)", got, want)
	}

	empty, err := repo.BookingsInRange(ctx, nil, domain.BookingRange{})
	if err != nil {
		t.Fatalf("BookingsInRange(nil) error inesperado: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("BookingsInRange(nil) = %d reservas, se esperaba ninguna", len(empty))
	}
}

// TestBookableStaffRotation pins the staff reads of the area queries: only bookable
// accounts are offered, the buffer travels with the answer, and the area order is
// the derived rotation the ticket queue uses — never-booked first, then the account
// that has gone longest without receiving an appointment.
func TestBookableStaffRotation(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	buffer := 15
	seedBookableStaff(t, handle, staffFixture{
		id: uuid(60), name: "Ana", bookable: true, bufferMin: &buffer, memberArea: db.AreaVentasID,
	})
	seedBookableStaff(t, handle, staffFixture{
		id: uuid(61), name: "Beto", bookable: true, memberArea: db.AreaVentasID,
	})
	seedBookableStaff(t, handle, staffFixture{
		id: uuid(62), name: "Caro", bookable: false, memberArea: db.AreaVentasID,
	})
	seedBookableStaff(t, handle, staffFixture{
		id: uuid(63), name: "Dani", bookable: true, memberArea: db.AreaVentasID,
	})

	t.Run("el staff explícito reporta su buffer", func(t *testing.T) {
		got, hasBuffer, found, err := repo.BookableStaff(ctx, uuid(60))
		if err != nil || !found {
			t.Fatalf("BookableStaff() = (%v, %v), se esperaba encontrado", found, err)
		}
		if got != buffer || !hasBuffer {
			t.Fatalf("buffer = (%d, hasBuffer=%v), se espera (%d, true)", got, hasBuffer, buffer)
		}
		if _, _, found, err := repo.BookableStaff(ctx, uuid(62)); err != nil || found {
			t.Fatalf("BookableStaff(no agendable) = (%v, %v), se esperaba (false, nil)", found, err)
		}
	})

	// The two states of the nullable column, pinned at the adapter: Dani carries the column's NULL
	// and Eva an explicit 0. Both answer 0 minutes of gap, and only the presence bit tells them apart
	// (rider R3-staffschedule-buffer-lossy). Eva has no area membership so the rotation assertions
	// below keep their exact lists.
	t.Run("el NULL y el 0 explícito se distinguen", func(t *testing.T) {
		zero := 0
		seedBookableStaff(t, handle, staffFixture{
			id: uuid(64), name: "Eva", bookable: true, bufferMin: &zero,
		})

		if bufferMin, hasBuffer, found, err := repo.BookableStaff(ctx, uuid(63)); err != nil || !found || hasBuffer || bufferMin != 0 {
			t.Fatalf("BookableStaff(sin buffer) = (%d, hasBuffer=%v, %v, %v), se esperaba (0, false, true, nil)",
				bufferMin, hasBuffer, found, err)
		}
		if bufferMin, hasBuffer, found, err := repo.BookableStaff(ctx, uuid(64)); err != nil || !found || !hasBuffer || bufferMin != 0 {
			t.Fatalf("BookableStaff(0 explícito) = (%d, hasBuffer=%v, %v, %v), se esperaba (0, true, true, nil)",
				bufferMin, hasBuffer, found, err)
		}
	})

	// Ana recibió una reserva después que las demás (o Dani nunca recibió): el
	// orden deriva de las reservas, no de un cursor almacenado.
	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedBooking(t, handle, activeBooking{
		id: uuid(901), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
		createdAt: instant(8, 0),
	})

	t.Run("el área ofrece solo staff agendable, en orden de rotación", func(t *testing.T) {
		staff, err := repo.BookableStaffOfArea(ctx, db.AreaVentasID)
		if err != nil {
			t.Fatalf("BookableStaffOfArea() error inesperado: %v", err)
		}
		// Beto y Dani nunca recibieron una reserva: van primero, ordenados por id;
		// Ana, con la reserva más reciente, va última. Caro no es agendable.
		want := []string{uuid(61), uuid(63), uuid(60)}
		if !reflect.DeepEqual(staff, want) {
			t.Fatalf("staff del área = %v, se esperaba %v", staff, want)
		}
	})

	// R3-rotation-counts-cancelled (T5, review-13c4be7caf94a3e0): only an 'activa' booking
	// counts as "having received an appointment". A cancelled appointment left the staff
	// free, so a member whose whole agenda was cancelled rotates to the FRONT — with the
	// count-every-state rotation it would be pushed to the back holding no load at all.
	seedBooking(t, handle, activeBooking{
		id: uuid(902), clientID: uuid(1), accountID: uuid(61),
		kind: domain.KindService, startsAt: instant(11, 0), endsAt: instant(11, 30),
		createdAt: instant(7, 0),
	})
	seedBooking(t, handle, activeBooking{
		id: uuid(903), clientID: uuid(1), accountID: uuid(63),
		kind: domain.KindService, startsAt: instant(12, 0), endsAt: instant(12, 30),
		state: domain.BookingStateCancelled, createdAt: instant(12, 0),
	})

	t.Run("una reserva cancelada no cuenta como recibida", func(t *testing.T) {
		staff, err := repo.BookableStaffOfArea(ctx, db.AreaVentasID)
		if err != nil {
			t.Fatalf("BookableStaffOfArea() error inesperado: %v", err)
		}
		// Dani solo tiene una reserva CANCELADA (la más nueva de todas): vuelve al frente
		// de la rotación. Después Beto (07:00) y Ana (08:00), del más antiguo al más nuevo.
		want := []string{uuid(63), uuid(61), uuid(60)}
		if !reflect.DeepEqual(staff, want) {
			t.Fatalf("staff del área = %v, se esperaba %v (una reserva cancelada no es carga)", staff, want)
		}
	})

	t.Run("un área sin membresías o inexistente responde vacío", func(t *testing.T) {
		staff, err := repo.BookableStaffOfArea(ctx, uuid(999))
		if err != nil {
			t.Fatalf("BookableStaffOfArea(inexistente) error inesperado: %v", err)
		}
		if len(staff) != 0 {
			t.Fatalf("staff = %v, se esperaba vacío", staff)
		}
	})
}

// TestKindMinutesRoundTrip pins the per-class durations of RF10 and the
// compatibility fold of the delivery alias: a class nobody configured is ABSENT
// from the map (never zero), the alias answers only when delivery_min is NULL, and a
// save writes delivery_min (never the alias).
func TestKindMinutesRoundTrip(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	t.Run("sin perfil configurado el mapa está vacío", func(t *testing.T) {
		minutes, err := repo.LoadKindMinutes(ctx)
		if err != nil {
			t.Fatalf("LoadKindMinutes() error inesperado: %v", err)
		}
		if len(minutes) != 0 {
			t.Fatalf("minutos = %v, se esperaba vacío", minutes)
		}
	})

	if _, err := handle.Exec(`INSERT INTO business_profile (id, name) VALUES (1, 'Taller')`); err != nil {
		t.Fatalf("sembrar el perfil: %v", err)
	}

	if err := repo.SaveKindMinutes(ctx, map[domain.BookingKind]int{
		domain.KindService:  30,
		domain.KindOnsite:   90,
		domain.KindDelivery: 45,
	}); err != nil {
		t.Fatalf("SaveKindMinutes() error inesperado: %v", err)
	}

	minutes, err := repo.LoadKindMinutes(ctx)
	if err != nil {
		t.Fatalf("LoadKindMinutes() error inesperado: %v", err)
	}
	want := map[domain.BookingKind]int{
		domain.KindService:  30,
		domain.KindOnsite:   90,
		domain.KindDelivery: 45,
	}
	if !reflect.DeepEqual(minutes, want) {
		t.Fatalf("minutos = %v, se esperaba %v", minutes, want)
	}

	t.Run("la clase ausente del mapa queda como está", func(t *testing.T) {
		if err := repo.SaveKindMinutes(ctx, map[domain.BookingKind]int{domain.KindService: 20}); err != nil {
			t.Fatalf("SaveKindMinutes() error inesperado: %v", err)
		}
		minutes, err := repo.LoadKindMinutes(ctx)
		if err != nil {
			t.Fatalf("LoadKindMinutes() error inesperado: %v", err)
		}
		if minutes[domain.KindService] != 20 || minutes[domain.KindOnsite] != 90 {
			t.Fatalf("minutos = %v, se esperaba service=20 y onsite=90 intacto", minutes)
		}
	})

	t.Run("el alias de delivery responde solo cuando delivery_min es NULL", func(t *testing.T) {
		if _, err := handle.Exec(
			`UPDATE business_profile SET delivery_min = NULL, default_delivery_min = 60 WHERE id = 1`); err != nil {
			t.Fatalf("preparar el alias: %v", err)
		}
		minutes, err := repo.LoadKindMinutes(ctx)
		if err != nil {
			t.Fatalf("LoadKindMinutes() error inesperado: %v", err)
		}
		if minutes[domain.KindDelivery] != 60 {
			t.Fatalf("delivery = %d, se esperaba 60 desde el alias", minutes[domain.KindDelivery])
		}

		// Una escritura siempre apunta a delivery_min, nunca al alias.
		if err := repo.SaveKindMinutes(ctx, map[domain.BookingKind]int{domain.KindDelivery: 50}); err != nil {
			t.Fatalf("SaveKindMinutes() error inesperado: %v", err)
		}
		if got := countRows(t, handle, `SELECT COUNT(*) FROM business_profile WHERE delivery_min = 50 AND default_delivery_min = 60`); got != 1 {
			t.Fatal("SaveKindMinutes() debía escribir delivery_min y dejar el alias intacto")
		}
	})
}

// TestBusinessTimezoneRoundTrip pins the T4a port contract of the business
// timezone: an empty answer means "not configured" (never an error for a missing
// row), the missing single profile row is created by the save because nothing else
// in the product creates it yet, and every refusal — an unloadable IANA name, an
// empty name — leaves the row exactly as it was.
//
// The zone database is embedded by the test binary (time/tzdata) so the assertions
// never depend on the host's zoneinfo: the production binary embeds it in
// cmd/server for the same reason.
func TestBusinessTimezoneRoundTrip(t *testing.T) {
	ctx := context.Background()

	t.Run("sin fila de perfil responde vacío y sin error", func(t *testing.T) {
		handle := openDB(t)
		repo := newBookingsOf(t, handle)

		zone, err := repo.LoadTimezone(ctx)
		if err != nil {
			t.Fatalf("LoadTimezone() sobre una base sin perfil error inesperado: %v", err)
		}
		if zone != "" {
			t.Fatalf("zona = %q, se esperaba vacío (sin configurar)", zone)
		}
	})

	t.Run("crear la fila cuando falta guarda nombre y zona", func(t *testing.T) {
		handle := openDB(t)
		repo := newBookingsOf(t, handle)

		if err := repo.SaveTimezone(ctx, "America/Argentina/Buenos_Aires", "Taller Kike"); err != nil {
			t.Fatalf("SaveTimezone() error inesperado: %v", err)
		}
		if got := countRows(t, handle,
			`SELECT COUNT(*) FROM business_profile WHERE id = 1 AND name = ? AND timezone = ?`,
			"Taller Kike", "America/Argentina/Buenos_Aires"); got != 1 {
			t.Fatalf("la fila creada no guardó nombre y zona (count=%d)", got)
		}
		zone, err := repo.LoadTimezone(ctx)
		if err != nil {
			t.Fatalf("LoadTimezone() error inesperado: %v", err)
		}
		if zone != "America/Argentina/Buenos_Aires" {
			t.Fatalf("zona = %q, se esperaba la guardada", zone)
		}
	})

	t.Run("nombre en blanco sin fila se rechaza y no escribe nada", func(t *testing.T) {
		handle := openDB(t)
		repo := newBookingsOf(t, handle)

		for _, blank := range []string{"", "   ", "\t"} {
			if err := repo.SaveTimezone(ctx, "UTC", blank); err == nil {
				t.Fatalf("SaveTimezone(UTC, %q) sin perfil = nil error; crear la fila exige un nombre", blank)
			}
		}
		if got := countRows(t, handle, `SELECT COUNT(*) FROM business_profile`); got != 0 {
			t.Fatalf("filas de business_profile = %d, se esperaba 0 (un rechazo no escribe)", got)
		}
	})

	t.Run("nombre en blanco sobre fila existente deja el nombre intacto", func(t *testing.T) {
		handle := openDB(t)
		repo := newBookingsOf(t, handle)
		if _, err := handle.Exec(`INSERT INTO business_profile (id, name) VALUES (1, ?)`, "Taller Kike"); err != nil {
			t.Fatalf("sembrar el perfil: %v", err)
		}

		if err := repo.SaveTimezone(ctx, "UTC", "   "); err != nil {
			t.Fatalf("SaveTimezone() error inesperado: %v", err)
		}
		if got := countRows(t, handle,
			`SELECT COUNT(*) FROM business_profile WHERE id = 1 AND name = 'Taller Kike' AND timezone = 'UTC'`); got != 1 {
			t.Fatalf("el nombre previo debía quedar intacto con la zona nueva (count=%d)", got)
		}
	})

	t.Run("un nombre nuevo sobre fila existente actualiza el nombre", func(t *testing.T) {
		handle := openDB(t)
		repo := newBookingsOf(t, handle)
		if _, err := handle.Exec(`INSERT INTO business_profile (id, name) VALUES (1, ?)`, "Taller"); err != nil {
			t.Fatalf("sembrar el perfil: %v", err)
		}

		if err := repo.SaveTimezone(ctx, "UTC", "Taller Kike"); err != nil {
			t.Fatalf("SaveTimezone() error inesperado: %v", err)
		}
		if got := countRows(t, handle,
			`SELECT COUNT(*) FROM business_profile WHERE id = 1 AND name = 'Taller Kike'`); got != 1 {
			t.Fatalf("el nombre no se actualizó (count=%d)", got)
		}
	})

	t.Run("una zona que el runtime no puede cargar se rechaza sin escribir", func(t *testing.T) {
		handle := openDB(t)
		repo := newBookingsOf(t, handle)
		if _, err := handle.Exec(
			`INSERT INTO business_profile (id, name, timezone) VALUES (1, ?, ?)`, "Taller Kike", "UTC"); err != nil {
			t.Fatalf("sembrar el perfil: %v", err)
		}

		for _, invalid := range []string{"Marte/Olympus", "UTC+3", "America/Argentina/NoExiste"} {
			if err := repo.SaveTimezone(ctx, invalid, "Otro Nombre"); err == nil {
				t.Fatalf("SaveTimezone(%q) = nil error; una zona no cargable debe rechazarse", invalid)
			}
		}

		// Nothing was written by any of the rejections: the stored value is still the
		// previous one and the name was not touched either.
		zone, err := repo.LoadTimezone(ctx)
		if err != nil {
			t.Fatalf("LoadTimezone() error inesperado: %v", err)
		}
		if zone != "UTC" {
			t.Fatalf("zona = %q, se esperaba UTC (el rechazo no escribe)", zone)
		}
		if got := countRows(t, handle, `SELECT COUNT(*) FROM business_profile WHERE id = 1 AND name = 'Taller Kike'`); got != 1 {
			t.Fatalf("el nombre se escribió pese al rechazo (count=%d)", got)
		}
	})

	t.Run("una zona vacía se rechaza sin escribir", func(t *testing.T) {
		handle := openDB(t)
		repo := newBookingsOf(t, handle)
		if _, err := handle.Exec(`INSERT INTO business_profile (id, name) VALUES (1, ?)`, "Taller Kike"); err != nil {
			t.Fatalf("sembrar el perfil: %v", err)
		}

		for _, empty := range []string{"", "   ", "\t"} {
			if err := repo.SaveTimezone(ctx, empty, "Taller Kike"); err == nil {
				t.Fatalf("SaveTimezone(%q) = nil error; una zona vacía no es un nombre IANA", empty)
			}
		}
		if got := countRows(t, handle, `SELECT COUNT(*) FROM business_profile WHERE id = 1 AND timezone IS NULL`); got != 1 {
			t.Fatalf("la fila quedó con una zona escrita pese al rechazo (count=%d)", got)
		}
	})

	t.Run("UTC es legal y distinguible de 'sin configurar'", func(t *testing.T) {
		handle := openDB(t)
		repo := newBookingsOf(t, handle)
		if _, err := handle.Exec(`INSERT INTO business_profile (id, name) VALUES (1, ?)`, "Taller Kike"); err != nil {
			t.Fatalf("sembrar el perfil: %v", err)
		}

		unset, err := repo.LoadTimezone(ctx)
		if err != nil {
			t.Fatalf("LoadTimezone() error inesperado: %v", err)
		}
		if unset != "" {
			t.Fatalf("zona sin configurar = %q, se esperaba vacío", unset)
		}

		if err := repo.SaveTimezone(ctx, "UTC", ""); err != nil {
			t.Fatalf("SaveTimezone(UTC) error inesperado: %v", err)
		}
		configured, err := repo.LoadTimezone(ctx)
		if err != nil {
			t.Fatalf("LoadTimezone() error inesperado: %v", err)
		}
		if configured != "UTC" {
			t.Fatalf("zona = %q, se esperaba UTC (una zona legal, no 'sin configurar')", configured)
		}
		if configured == unset {
			t.Fatal("UTC no debe confundirse con 'sin configurar'")
		}
	})
}

// seedSupersedeTrigger installs the "another writer superseded this row right after
// you touched it" trigger: whenever a row goes active → cancelada, the row is
// immediately rewritten as the history row a reschedule leaves behind (state
// 'reprogramada', the ORIGINAL window replaced by the new one). It is the effect a
// concurrent RescheduleBooking has on the row, reproduced inside the same
// connection.
//
// It models the interleaving and nothing else: SQLite triggers cannot open a second
// connection, and a goroutine-based test would only fail when the race happens to
// land — flaky evidence is not evidence. What this pins is the port's guarantee that
// the row the caller is told it cancelled is the row the cancel itself wrote.
func seedSupersedeTrigger(t *testing.T, handle *sql.DB, bookingID string) {
	t.Helper()

	statement := `
CREATE TRIGGER bookings_superseded_right_after_cancel
AFTER UPDATE ON bookings
FOR EACH ROW
WHEN NEW.id = '` + bookingID + `' AND NEW.state = 'cancelada' AND OLD.state = 'activa'
BEGIN
    UPDATE bookings
    SET state = 'reprogramada',
        starts_at = '2026-03-02T15:00:00.000Z',
        ends_at = '2026-03-02T15:30:00.000Z'
    WHERE id = NEW.id;
END`
	if _, err := handle.Exec(statement); err != nil {
		t.Fatalf("sembrar el disparador de la carrera: %v", err)
	}
}

// TestCancelBookingReadbackIsAtomic pins the backlog rider R3-cancel-readback-race
// (review-69e9947ad3130528): the guarded UPDATE and the readback that answers the
// caller must be one unit of work. With two statements, a concurrent reschedule that
// lands between them changes the row the caller is told it cancelled — the client
// reads "cancelled" and the payload says 'reprogramada' with somebody else's window.
func TestCancelBookingReadbackIsAtomic(t *testing.T) {
	handle := openDB(t)
	repo := newBookingsOf(t, handle)
	ctx := context.Background()

	seedClient(t, handle, client{id: uuid(1), phone: "+5491100000001", name: "Cliente ****0001"})
	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
	seedBooking(t, handle, activeBooking{
		id: uuid(901), clientID: uuid(1), accountID: uuid(60),
		kind: domain.KindService, startsAt: instant(10, 0), endsAt: instant(10, 30),
	})
	seedSupersedeTrigger(t, handle, uuid(901))

	cancelled, found, err := repo.CancelBooking(ctx, uuid(901))
	if err != nil {
		t.Fatalf("CancelBooking() error inesperado: %v", err)
	}
	if !found {
		t.Fatal("CancelBooking() = found=false, la reserva existe")
	}
	if cancelled.ID != uuid(901) {
		t.Fatalf("id devuelto = %q, se esperaba la reserva cancelada %q", cancelled.ID, uuid(901))
	}
	if cancelled.State != domain.BookingStateCancelled {
		t.Fatalf("estado devuelto = %q, se esperaba 'cancelada': el caller leyó una fila que no es la que su escritura produjo",
			cancelled.State)
	}
	if cancelled.StartsAt != instant(10, 0) || cancelled.EndsAt != instant(10, 30) {
		t.Fatalf("ventana devuelta = (%q, %q), se esperaba la ventana cancelada (%q, %q)",
			cancelled.StartsAt, cancelled.EndsAt, instant(10, 0), instant(10, 30))
	}
}

// TestReplaceWeekAndBufferWritesOnlyABookableAccount pins the write half of the staff's
// buffer through the aggregate method that replaced it (T5, rider R1-buffer-week-non-atomic):
// the guard is in the statement, so an account that is not bookable — or not active, or not
// there — receives nothing and the caller learns it through found=false. The value is read
// back from the file, not from the call.
func TestReplaceWeekAndBufferWritesOnlyABookableAccount(t *testing.T) {
	handle := openDB(t)
	schedules := newSchedulesOf(t, handle)
	bookings := newBookingsOf(t, handle)
	ctx := context.Background()

	seedBookableStaff(t, handle, staffFixture{id: uuid(70), name: "Ana", bookable: true})
	notBookable := 5
	seedBookableStaff(t, handle, staffFixture{id: uuid(71), name: "Caro", bookable: false, bufferMin: &notBookable})
	week := []domain.ScheduleEntry{{Weekday: 1, StartMin: 540, EndMin: 780}}

	t.Run("guarda el buffer de una cuenta agendable", func(t *testing.T) {
		twenty := 20
		found, err := schedules.ReplaceWeekAndBuffer(ctx, uuid(70), week, &twenty)
		if err != nil {
			t.Fatalf("ReplaceWeekAndBuffer() error inesperado: %v", err)
		}
		if !found {
			t.Fatal("ReplaceWeekAndBuffer() = found false para una cuenta agendable")
		}
		bufferMin, hasBuffer, found, err := bookings.BookableStaff(ctx, uuid(70))
		if err != nil || !found {
			t.Fatalf("BookableStaff() = (%v, %v), se esperaba encontrado", found, err)
		}
		if bufferMin != 20 || !hasBuffer {
			t.Fatalf("buffer guardado = (%d, hasBuffer=%v), se espera (20, true)", bufferMin, hasBuffer)
		}
	})

	t.Run("una cuenta no agendable no recibe buffer", func(t *testing.T) {
		thirty := 30
		found, err := schedules.ReplaceWeekAndBuffer(ctx, uuid(71), week, &thirty)
		if err != nil {
			t.Fatalf("ReplaceWeekAndBuffer() error inesperado: %v", err)
		}
		if found {
			t.Fatal("ReplaceWeekAndBuffer() = found true para una cuenta no agendable")
		}
		// The previous value survives: the guard rejected the write instead of narrowing it.
		var stored sql.NullInt64
		if err := handle.QueryRow(`SELECT buffer_min FROM accounts WHERE id = ?`, uuid(71)).Scan(&stored); err != nil {
			t.Fatalf("leer el buffer guardado: %v", err)
		}
		if !stored.Valid || stored.Int64 != int64(notBookable) {
			t.Fatalf("buffer de la cuenta no agendable = %v, se esperaba %d", stored, notBookable)
		}
	})
}
