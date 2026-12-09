package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of RF10's appointments (PRD §3.7
// `bookings`) plus the two supporting reads the booking use cases need: the
// bookable staff of an account or of an area, and the per-class durations the
// business configured in business_profile.
//
// # The no-overbooking invariant is the write
//
// RF10: "dos reservas activas no pueden solaparse para el mismo staff agendable; el
// intento se rechaza con error semántico y no escribe nada". The adapter enforces it
// in the statement that inserts the row: the INSERT is a conditional insert whose
// WHERE NOT EXISTS clause IS the overlap check. There is no prior read to race
// against, so two concurrent callers cannot both observe a free window and both
// write — one statement, one write lock, one verdict (SQLite serializes the write,
// and busy_timeout=5000 makes the loser wait instead of failing).
//
// A transaction around a single statement would add nothing, and a
// read-then-insert transaction would NOT close the race: in WAL mode two deferred
// transactions can both take a read snapshot, and the second one's write fails with
// SQLITE_BUSY_SNAPSHOT instead of seeing the first one's row. Keeping the check
// inside the write is what makes the verdict deterministic: the loser reads
// domain.ErrBookingOverlap, never a driver error.
//
// RescheduleBooking is the one multi-statement operation and it is wrapped in one
// transaction whose FIRST statement is the write (the supersede), for the same
// reason: an update that acquires the write lock up front waits for the competitor
// instead of hitting a snapshot conflict.

// The booking statements. Each one is a constant, parameterized with '?', and no
// caller value ever reaches the SQL text.
const (
	// bookingColumns is the projection every booking read shares, so the entity is
	// filled by one scan helper and cannot drift between queries.
	bookingColumns = `id, client_id, account_id, kind, starts_at, ends_at, state, ` +
		`address, lat, lng, catalog_item_id, notes`

	// insertBookingGuarded inserts one booking only when no ACTIVE booking of the
	// same staff intersects its window (half-open: an appointment ending exactly
	// when the new one starts does not collide).
	//
	// RowsAffected==0 is therefore the overlap verdict, and it is unambiguous
	// because every other way the statement could insert nothing (a foreign key
	// violation, a CHECK) surfaces as an error instead of as zero rows.
	insertBookingGuarded = `
INSERT INTO bookings (id, client_id, account_id, kind, starts_at, ends_at, state,
                      address, lat, lng, catalog_item_id, notes)
SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
WHERE NOT EXISTS (
    SELECT 1 FROM bookings
    WHERE account_id = ?
      AND state = 'activa'
      AND starts_at < ?
      AND ends_at > ?
)`

	// selectBookingByID is the read the lifecycle use cases need before they can
	// authorize an operation (a client may only touch its own booking).
	selectBookingByID = `SELECT ` + bookingColumns + ` FROM bookings WHERE id = ?`

	// cancelBookingCancelled moves an ACTIVE booking to 'cancelada', frees its
	// window and RETURNS the row the write produced. The `state = 'activa'`
	// predicate is the guard the port demands: a 'reprogramada' row is history and is
	// NEVER rewritten into a cancellation (a superseded row cannot be resurrected,
	// not even to be cancelled), and an already-cancelled row is left as it is.
	//
	// RETURNING is what makes the answer atomic (rider R3-cancel-readback-race,
	// review-69e9947ad3130528): the row the caller is told it cancelled is emitted by
	// the statement that cancelled it, so no concurrent reschedule can slip between
	// the write and the read and hand the caller somebody else's row. Reading it back
	// with a second statement — inside a transaction or not — answers "the row as it is
	// NOW", which is a different question; a transaction would only shrink the window,
	// never close it (RescheduleBooking's own transaction can still land right after
	// the commit).
	cancelBookingCancelled = `
UPDATE bookings
SET state = 'cancelada', updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ? AND state = 'activa'
RETURNING ` + bookingColumns

	// supersedeBooking moves the ACTIVE row to 'reprogramada' keeping its original
	// window. Guarded for the same reason: history is not rescheduled twice.
	supersedeBooking = `
UPDATE bookings
SET state = 'reprogramada', updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ? AND state = 'activa'`

	// selectBookingsByAccount is the agenda and occupancy read. The two bounded
	// disjuncts are the INTERSECT semantics of the port, bound instead of built: an
	// empty bound means unbounded on that side.
	selectBookingsByAccount = `
SELECT ` + bookingColumns + `
FROM bookings
WHERE account_id = ?
  AND (? = '' OR ends_at > ?)
  AND (? = '' OR starts_at < ?)
ORDER BY starts_at, id`

	// selectBookingsByClient is the client history read.
	selectBookingsByClient = `
SELECT ` + bookingColumns + `
FROM bookings
WHERE client_id = ?
  AND (? = '' OR ends_at > ?)
  AND (? = '' OR starts_at < ?)
ORDER BY starts_at, id`

	// selectBookingsInWindow is the business-wide agenda read: every appointment that
	// intersects the window, whichever staff works it. It is the same bounded
	// intersection as the two reads above with no owner predicate, because the owner of
	// the question ("¿qué hay agendado?") is the business itself.
	selectBookingsInWindow = `
SELECT ` + bookingColumns + `
FROM bookings
WHERE (? = '' OR ends_at > ?)
  AND (? = '' OR starts_at < ?)
ORDER BY starts_at, id`

	// bookableStaffPredicate is the last line of the two statements below. It is ONE constant so the
	// read that answers the buffer and the guard that only asks "is this account bookable?" cannot
	// disagree about who is bookable.
	bookableStaffPredicate = `id = ? AND is_bookable = 1 AND is_active = 1`

	// selectBookableStaff answers "can this account take appointments?" for the calendar write's
	// guard, which re-proves the predicate inside its transaction. It projects a constant and not
	// `buffer_min` on purpose: the guard never reads the buffer, and a NULL scanned into an int
	// would turn an existence check into a scan error for exactly the accounts that have no buffer.
	selectBookableStaff = `
SELECT 1
FROM accounts
WHERE ` + bookableStaffPredicate

	// selectBookableStaffBuffer answers "is this account bookable, and how much buffer does it
	// declare?" with the column's NULL PRESERVED (rider R3-staffschedule-buffer-lossy): the adapter
	// reports the value AND its presence, because "no buffer configured" is a different fact from
	// "buffer 0" — the slot arithmetic reads both as zero minutes of gap, the calendar does not.
	selectBookableStaffBuffer = `
SELECT buffer_min
FROM accounts
WHERE ` + bookableStaffPredicate

	// selectBookableStaffOfArea returns the bookable members of one area in
	// ROTATION order. There is no stored cursor: the rotation is derived from the
	// bookings themselves — the member who has gone longest without receiving an
	// appointment is next, and a member who never received one goes first — exactly
	// the derived-rotation rule the ticket queue uses (internal/repository/roundrobin.go).
	// The tiebreaker is account_id, so two never-booked members always resolve in
	// the same order instead of "whatever the planner returned".
	//
	// Only an 'activa' booking counts as having received an appointment (rider
	// R3-rotation-counts-cancelled, review-13c4be7caf94a3e0). A cancelled appointment
	// freed its window and a 'reprogramada' row is the history of a move: counting
	// either as load would push a member whose whole agenda was cancelled to the BACK
	// while holding no work at all, which is the opposite of what a rotation is for.
	selectBookableStaffOfArea = `
SELECT aa.account_id
FROM areas_accounts aa
JOIN accounts a ON a.id = aa.account_id AND a.is_bookable = 1 AND a.is_active = 1
LEFT JOIN (
    SELECT b.account_id AS account_id, MAX(b.created_at) AS last_booking
    FROM bookings b
    WHERE b.state = 'activa'
    GROUP BY b.account_id
) rotation ON rotation.account_id = aa.account_id
WHERE aa.area_id = ?
ORDER BY (rotation.last_booking IS NULL) DESC, rotation.last_booking ASC, aa.account_id ASC`

	// selectKindMinutes reads the per-class defaults of RF10. delivery_min is read
	// together with its compatibility alias: the alias answers ONLY when
	// delivery_min is NULL (PRD §3.7: "default_delivery_min queda como alias de
	// compatibilidad de delivery_min").
	selectKindMinutes = `
SELECT service_min, onsite_min, delivery_min, default_delivery_min
FROM business_profile WHERE id = 1`

	// selectProfileExists makes a durations save fail closed BEFORE it writes:
	// without the profile row every update would silently touch nothing, and the
	// Owner would read a success that configured nothing.
	selectProfileExists = `SELECT EXISTS (SELECT 1 FROM business_profile WHERE id = 1)`

	// selectTimezone reads the business timezone of RF10 (T4a). A NULL column and a
	// missing row are both "not configured": the profile row itself may not exist,
	// and the reader reports "" instead of inventing UTC.
	selectTimezone = `SELECT timezone FROM business_profile WHERE id = 1`

	// saveTimezone upserts the single profile row: T4a is the only writer that can
	// create it, because nothing else in the product does (the panel that will own
	// the profile is F4). The bound parameters are the business name and the IANA
	// name; the column names are literals of this statement.
	//
	// Creating the row and configuring an existing one are the same statement on
	// purpose: the alternative (an INSERT guarded by "if missing" from the caller)
	// is a read-then-write race, and the row it would create is the same either way.
	//
	// A blank excluded.name on an EXISTING row leaves the stored name untouched (the
	// CASE reads the row being updated): "configure only the zone" must not erase the
	// business name. On a missing row the adapter never gets here with a blank name —
	// it refuses first, see SaveTimezone.
	// saveBufferMin stores the buffer between appointments of a bookable staff account
	// (T5). The guard is the statement: an account that is not bookable, not active or not
	// there matches no row, so the write is a no-op the caller reads as found=false instead
	// of a silently narrowed update. The value's own bound (0..1440) is the schema's CHECK;
	// the narrower rule — still room for a slot of the shortest configured class — is the
	// use case's (domain.ValidateBufferMin), so the adapter persists what a validated call
	// gives it.
	saveBufferMin = `
UPDATE accounts
SET buffer_min = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ? AND is_bookable = 1 AND is_active = 1`

	saveTimezone = `
INSERT INTO business_profile (id, name, timezone, updated_at)
VALUES (1, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
ON CONFLICT(id) DO UPDATE SET
    timezone = excluded.timezone,
    name = CASE WHEN excluded.name = '' THEN business_profile.name ELSE excluded.name END,
    updated_at = excluded.updated_at`
)

// maxTimezoneLength is the bound of the stored IANA name, mirrored from the CHECK
// of ddlBusinessProfileTimezone (migration 7). Every name in the tz database is far
// shorter (the longest is 32), so 64 rejects typos and junk before they reach the
// file, where the CHECK would reject them anyway as a raw driver error.
const maxTimezoneLength = 64

// The duration columns of business_profile, as an ALLOWLIST. The column name is
// never derived from a value that reached the adapter: it is chosen from this table
// by the class, so no input can name a column.
var kindMinutesColumn = map[domain.BookingKind]string{
	domain.KindService:  "service_min",
	domain.KindOnsite:   "onsite_min",
	domain.KindDelivery: "delivery_min",
}

// BookingsRepo is the SQLite adapter of the bookings and their supporting reads
// (satisfied by domain.BookingStore, domain.BookingProfileStore and
// domain.BusinessTimezoneStore).
type BookingsRepo struct {
	db *sql.DB
}

// NewBookingsRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error.
func NewBookingsRepo(handle *sql.DB) (*BookingsRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de reservas: se requiere una conexión a la base")
	}
	return &BookingsRepo{db: handle}, nil
}

// InsertBooking stores one appointment, or reports domain.ErrBookingOverlap when an
// active booking of the same staff already occupies part of its window.
//
// The check and the insert are one statement (see the file comment): nothing can be
// separated by another writer, and a rejection writes nothing at all.
func (r *BookingsRepo) InsertBooking(ctx context.Context, booking domain.Booking) error {
	if strings.TrimSpace(booking.ID) == "" {
		return errors.New("repositorio de reservas: la reserva a crear no tiene id interno")
	}

	startsAt, endsAt, err := canonicalWindow(booking.StartsAt, booking.EndsAt)
	if err != nil {
		return err
	}

	result, err := r.db.ExecContext(ctx, insertBookingGuarded,
		booking.ID, booking.ClientID, booking.AccountID, string(booking.Kind),
		startsAt, endsAt, string(booking.State), nullText(booking.Address),
		optionalFloat(booking.Lat), optionalFloat(booking.Lng),
		nullText(booking.CatalogItemID), nullText(booking.Notes),
		// The guarded clause: same staff, active rows, half-open intersection.
		booking.AccountID, endsAt, startsAt,
	)
	if err != nil {
		return fmt.Errorf("repositorio de reservas: crear la reserva: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("repositorio de reservas: confirmar la reserva creada: %w", err)
	}
	if inserted == 0 {
		return domain.ErrBookingOverlap
	}
	return nil
}

// CancelBooking marks an ACTIVE booking as 'cancelada' and returns the row its own
// write produced, in ONE statement (rider R3-cancel-readback-race): the caller never
// learns about a row a competing reschedule changed after the cancellation.
//
// Cancelling an already-cancelled booking is success and changes nothing (a retry
// over a flaky channel must not read a failure); a 'reprogramada' row is history and
// is returned untouched, because the guard never rewrites it. found=false means no
// booking carries that id.
//
// When the guarded statement produces no row, nothing was written — the id is unknown
// or the row is not active — and the read that answers which one is safe precisely
// because this call wrote nothing. That branch is the only place this method reads
// after writing, and it decides an answer about a row it did not touch.
func (r *BookingsRepo) CancelBooking(ctx context.Context, id string) (domain.Booking, bool, error) {
	if strings.TrimSpace(id) == "" {
		return domain.Booking{}, false, errors.New("repositorio de reservas: se requiere el id de la reserva a cancelar")
	}

	cancelled, err := scanBooking(r.db.QueryRowContext(ctx, cancelBookingCancelled, id))
	if err == nil {
		return cancelled, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.Booking{}, false, fmt.Errorf("repositorio de reservas: cancelar la reserva: %w", err)
	}
	return r.BookingByID(ctx, id)
}

// RescheduleBooking supersedes previousID into 'reprogramada' and inserts next as a
// new active booking, in one all-or-nothing transaction.
//
// The supersede is the FIRST statement so the transaction takes the write lock up
// front; the insert is the same guarded statement InsertBooking uses, so a move into
// an occupied window rolls the whole transaction back — the previous row stays
// active and no partial history is written.
//
// found=false means no ACTIVE booking carries previousID (it is unknown, cancelled
// or already superseded). Reporting it instead of a state verdict keeps the
// lifecycle decision in the use case, as the port documents.
func (r *BookingsRepo) RescheduleBooking(ctx context.Context, previousID string, next domain.Booking) (domain.Booking, bool, error) {
	if strings.TrimSpace(previousID) == "" {
		return domain.Booking{}, false, errors.New("repositorio de reservas: se requiere el id de la reserva a reprogramar")
	}
	if strings.TrimSpace(next.ID) == "" {
		return domain.Booking{}, false, errors.New("repositorio de reservas: la reserva nueva no tiene id interno")
	}

	startsAt, endsAt, err := canonicalWindow(next.StartsAt, next.EndsAt)
	if err != nil {
		return domain.Booking{}, false, err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Booking{}, false, fmt.Errorf("repositorio de reservas: abrir la reprogramación: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	superseded, err := tx.ExecContext(ctx, supersedeBooking, previousID)
	if err != nil {
		return domain.Booking{}, false, fmt.Errorf("repositorio de reservas: reprogramar la reserva anterior: %w", err)
	}
	affected, err := superseded.RowsAffected()
	if err != nil {
		return domain.Booking{}, false, fmt.Errorf("repositorio de reservas: confirmar la reprogramación: %w", err)
	}
	if affected == 0 {
		// Nothing was written, so the transaction is simply rolled back and the
		// caller learns whether the id exists at all.
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			return domain.Booking{}, false, fmt.Errorf("repositorio de reservas: cerrar la reprogramación: %w", err)
		}
		if _, found, err := r.BookingByID(ctx, previousID); err != nil || !found {
			return domain.Booking{}, found, err
		}
		return domain.Booking{}, false, nil
	}

	inserted, err := tx.ExecContext(ctx, insertBookingGuarded,
		next.ID, next.ClientID, next.AccountID, string(next.Kind),
		startsAt, endsAt, string(next.State), nullText(next.Address),
		optionalFloat(next.Lat), optionalFloat(next.Lng),
		nullText(next.CatalogItemID), nullText(next.Notes),
		next.AccountID, endsAt, startsAt,
	)
	if err != nil {
		return domain.Booking{}, false, fmt.Errorf("repositorio de reservas: crear la reserva reprogramada: %w", err)
	}
	created, err := inserted.RowsAffected()
	if err != nil {
		return domain.Booking{}, false, fmt.Errorf("repositorio de reservas: confirmar la reserva reprogramada: %w", err)
	}
	if created == 0 {
		// The collision undoes the supersede too (the transaction rolls back), so the
		// previous booking is still the active one: found stays true and the caller
		// reads the overlap, not "a booking nobody found".
		return domain.Booking{}, true, domain.ErrBookingOverlap
	}

	booking, err := scanBooking(tx.QueryRowContext(ctx, selectBookingByID, next.ID))
	if err != nil {
		return domain.Booking{}, false, fmt.Errorf("repositorio de reservas: leer la reserva reprogramada: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.Booking{}, false, fmt.Errorf("repositorio de reservas: confirmar la reprogramación: %w", err)
	}
	return booking, true, nil
}

// BookingByID returns one stored booking, or found=false.
func (r *BookingsRepo) BookingByID(ctx context.Context, id string) (domain.Booking, bool, error) {
	if strings.TrimSpace(id) == "" {
		return domain.Booking{}, false, errors.New("repositorio de reservas: se requiere el id de la reserva")
	}

	booking, err := scanBooking(r.db.QueryRowContext(ctx, selectBookingByID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Booking{}, false, nil
	}
	if err != nil {
		return domain.Booking{}, false, fmt.Errorf("repositorio de reservas: leer la reserva: %w", err)
	}
	return booking, true, nil
}

// BookingsByAccount returns the bookings of one staff account that intersect the
// window, ordered by starts_at, in every state (the state is the caller's filter).
func (r *BookingsRepo) BookingsByAccount(ctx context.Context, accountID string, window domain.BookingRange) ([]domain.Booking, error) {
	if strings.TrimSpace(accountID) == "" {
		return nil, errors.New("repositorio de reservas: se requiere el id del staff")
	}
	from, to, err := canonicalRange(window)
	if err != nil {
		return nil, err
	}

	rows, err := r.db.QueryContext(ctx, selectBookingsByAccount, accountID, from, from, to, to)
	if err != nil {
		return nil, fmt.Errorf("repositorio de reservas: listar la agenda del staff: %w", err)
	}
	defer func() { _ = rows.Close() }()

	return scanBookings(rows)
}

// BookingsByClient returns the bookings of one client that intersect the window,
// ordered by starts_at, in every state.
func (r *BookingsRepo) BookingsByClient(ctx context.Context, clientID string, window domain.BookingRange) ([]domain.Booking, error) {
	if strings.TrimSpace(clientID) == "" {
		return nil, errors.New("repositorio de reservas: se requiere el id del cliente")
	}
	from, to, err := canonicalRange(window)
	if err != nil {
		return nil, err
	}

	rows, err := r.db.QueryContext(ctx, selectBookingsByClient, clientID, from, from, to, to)
	if err != nil {
		return nil, fmt.Errorf("repositorio de reservas: listar las reservas del cliente: %w", err)
	}
	defer func() { _ = rows.Close() }()

	return scanBookings(rows)
}

// BookingsOfBusiness returns every booking of the business that intersects the window,
// ordered by starts_at, in every state — the agenda an owner or an admin reads when it
// names no staff and no client.
func (r *BookingsRepo) BookingsOfBusiness(ctx context.Context, window domain.BookingRange) ([]domain.Booking, error) {
	from, to, err := canonicalRange(window)
	if err != nil {
		return nil, err
	}

	rows, err := r.db.QueryContext(ctx, selectBookingsInWindow, from, from, to, to)
	if err != nil {
		return nil, fmt.Errorf("repositorio de reservas: listar la agenda del negocio: %w", err)
	}
	defer func() { _ = rows.Close() }()

	return scanBookings(rows)
}

// BookingsInRange returns the bookings of several staff accounts that intersect the
// window, ordered by account_id and then starts_at.
//
// It is the occupancy read of an AREA availability query: one statement instead of
// one per candidate, and the order is what lets the caller group the rows by staff
// without a second index. An empty account list answers an empty slice without
// touching the database (an area with no bookable staff has no occupancy).
func (r *BookingsRepo) BookingsInRange(ctx context.Context, accountIDs []string, window domain.BookingRange) ([]domain.Booking, error) {
	if len(accountIDs) == 0 {
		return nil, nil
	}
	from, to, err := canonicalRange(window)
	if err != nil {
		return nil, err
	}

	// The placeholder list is built from the ARITY of the argument, never from its
	// content: every value still travels as a bound parameter.
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(accountIDs)), ",")
	query := `
SELECT ` + bookingColumns + `
FROM bookings
WHERE account_id IN (` + placeholders + `)
  AND (? = '' OR ends_at > ?)
  AND (? = '' OR starts_at < ?)
ORDER BY account_id, starts_at, id`

	args := make([]any, 0, len(accountIDs)+4)
	for _, accountID := range accountIDs {
		args = append(args, accountID)
	}
	args = append(args, from, from, to, to)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("repositorio de reservas: listar las reservas del área: %w", err)
	}
	defer func() { _ = rows.Close() }()

	return scanBookings(rows)
}

// BookableStaff reports the buffer of a bookable staff account, or found=false when
// the account does not exist, is not bookable or is inactive.
//
// The buffer travels as (minutes, present): present=false is the column's NULL — "no buffer
// configured" — which the calendar keeps apart from an explicit 0. The slot arithmetic ignores the
// second value and reads both as zero minutes of gap.
func (r *BookingsRepo) BookableStaff(ctx context.Context, accountID string) (int, bool, bool, error) {
	if strings.TrimSpace(accountID) == "" {
		return 0, false, false, errors.New("repositorio de reservas: se requiere el id del staff agendable")
	}

	var stored sql.NullInt64
	if err := r.db.QueryRowContext(ctx, selectBookableStaffBuffer, accountID).Scan(&stored); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, false, nil
		}
		return 0, false, false, fmt.Errorf("repositorio de reservas: leer el staff agendable: %w", err)
	}
	if !stored.Valid {
		return 0, false, true, nil
	}
	return int(stored.Int64), true, true, nil
}

// BookableStaffOfArea returns the bookable members of the area in rotation order
// (see selectBookableStaffOfArea). An area with no bookable member answers an empty
// slice, which the use case renders as its Spanish rejection.
func (r *BookingsRepo) BookableStaffOfArea(ctx context.Context, areaID string) ([]string, error) {
	if strings.TrimSpace(areaID) == "" {
		return nil, errors.New("repositorio de reservas: se requiere el id del área")
	}

	rows, err := r.db.QueryContext(ctx, selectBookableStaffOfArea, areaID)
	if err != nil {
		return nil, fmt.Errorf("repositorio de reservas: listar el staff agendable del área: %w", err)
	}
	defer func() { _ = rows.Close() }()

	accounts := make([]string, 0, 4)
	for rows.Next() {
		var accountID string
		if err := rows.Scan(&accountID); err != nil {
			return nil, fmt.Errorf("repositorio de reservas: leer el staff agendable: %w", err)
		}
		accounts = append(accounts, accountID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de reservas: leer el staff agendable: %w", err)
	}
	return accounts, nil
}

// LoadKindMinutes returns the configured duration of each appointment class. A
// class the business never configured is ABSENT from the map, never zero, so
// domain.EffectiveDuration turns it into its Spanish rejection.
func (r *BookingsRepo) LoadKindMinutes(ctx context.Context) (map[domain.BookingKind]int, error) {
	var serviceMin, onsiteMin, deliveryMin, aliasDeliveryMin sql.NullInt64
	err := r.db.QueryRowContext(ctx, selectKindMinutes).
		Scan(&serviceMin, &onsiteMin, &deliveryMin, &aliasDeliveryMin)
	if errors.Is(err, sql.ErrNoRows) {
		// No profile row yet: nothing is configured, which is not a failure.
		return map[domain.BookingKind]int{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("repositorio de reservas: leer las duraciones configuradas: %w", err)
	}

	minutes := make(map[domain.BookingKind]int, 3)
	if serviceMin.Valid {
		minutes[domain.KindService] = int(serviceMin.Int64)
	}
	if onsiteMin.Valid {
		minutes[domain.KindOnsite] = int(onsiteMin.Int64)
	}
	// The alias is consulted ONLY when delivery_min is NULL: writing always targets
	// delivery_min, so the alias can never become a second source of truth.
	if deliveryMin.Valid {
		minutes[domain.KindDelivery] = int(deliveryMin.Int64)
	} else if aliasDeliveryMin.Valid {
		minutes[domain.KindDelivery] = int(aliasDeliveryMin.Int64)
	}
	return minutes, nil
}

// SaveKindMinutes writes the duration of every class present in kindMinutes, in one
// transaction: a rejected save leaves the previous configuration intact.
func (r *BookingsRepo) SaveKindMinutes(ctx context.Context, kindMinutes map[domain.BookingKind]int) error {
	if len(kindMinutes) == 0 {
		return nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("repositorio de reservas: abrir la configuración de duraciones: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var exists bool
	if err := tx.QueryRowContext(ctx, selectProfileExists).Scan(&exists); err != nil {
		return fmt.Errorf("repositorio de reservas: verificar el perfil del negocio: %w", err)
	}
	if !exists {
		return errors.New("repositorio de reservas: el perfil del negocio no existe")
	}

	for kind, minutes := range kindMinutes {
		column, known := kindMinutesColumn[kind]
		if !known {
			return fmt.Errorf("repositorio de reservas: la clase %q no tiene columna de duración", string(kind))
		}
		// The column comes from the allowlist above; the value is bound.
		statement := `UPDATE business_profile SET ` + column +
			` = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = 1`
		if _, err := tx.ExecContext(ctx, statement, minutes); err != nil {
			return fmt.Errorf("repositorio de reservas: guardar la duración de %q: %w", string(kind), err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("repositorio de reservas: confirmar las duraciones: %w", err)
	}
	return nil
}

// LoadTimezone returns the stored business timezone, or "" when the business never
// configured it (a NULL column, or no profile row at all — both are "not
// configured", never a failure).
//
// The value is returned as stored: the adapter does not translate it, and UTC is
// returned as "UTC" so the caller can distinguish it from unset.
func (r *BookingsRepo) LoadTimezone(ctx context.Context) (string, error) {
	var timezone sql.NullString
	err := r.db.QueryRowContext(ctx, selectTimezone).Scan(&timezone)
	if errors.Is(err, sql.ErrNoRows) {
		// No profile row yet: nothing is configured, which is not a failure.
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("repositorio de reservas: leer la zona horaria del negocio: %w", err)
	}
	return timezone.String, nil
}

// SaveTimezone stores the business timezone, creating the single profile row when
// it does not exist yet, in one transaction: a refused save leaves the row exactly
// as it was.
//
// The refusals, in the order they are decided:
//
//   - the name is empty (or whitespace only): there is no zone to store, and
//     storing an empty one would read back as "not configured" after a save the
//     operator saw succeed;
//   - the name is longer than the column's bound, or the runtime cannot load it
//     with time.LoadLocation: the vocabulary is the tz database, not a list this
//     product maintains, and a name nobody can load would break every booking of
//     the business later;
//   - the profile row is missing AND businessName is blank: the row is what the
//     zone is stored in, and creating it needs the business name. Nothing else in
//     the product creates that row yet (the panel is F4), so this is the seam the
//     bootstrap subcommand uses.
//
// A non-blank businessName updates the name of an existing row; a blank one leaves
// it untouched, so "configure the zone only" never renames the business.
func (r *BookingsRepo) SaveTimezone(ctx context.Context, iana string, businessName string) error {
	timezone, err := r.canonicalTimezone(iana)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(businessName)

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("repositorio de reservas: abrir la configuración de la zona horaria: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var exists bool
	if err := tx.QueryRowContext(ctx, selectProfileExists).Scan(&exists); err != nil {
		return fmt.Errorf("repositorio de reservas: verificar el perfil del negocio: %w", err)
	}
	if !exists && name == "" {
		return errors.New("repositorio de reservas: el perfil del negocio no existe y crear la zona horaria requiere el nombre del negocio")
	}

	if _, err := tx.ExecContext(ctx, saveTimezone, name, timezone); err != nil {
		return fmt.Errorf("repositorio de reservas: guardar la zona horaria del negocio: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("repositorio de reservas: confirmar la zona horaria: %w", err)
	}
	return nil
}

// canonicalTimezone normalizes and validates the IANA name a write carries: an
// empty answer and an unloadable name are refused before anything is written, so a
// rejection never depends on the file's CHECK (which would surface as a raw driver
// error) and never leaves a half-valid value behind.
//
// time.LoadLocation is the arbiter. It answers from the embedded/installed zone
// database, which is exactly what the booking arithmetic will use, so a name that
// loads here is a name that loads when an appointment is computed.
func (r *BookingsRepo) canonicalTimezone(iana string) (string, error) {
	timezone := strings.TrimSpace(iana)
	if timezone == "" {
		return "", errors.New("repositorio de reservas: la zona horaria del negocio no puede estar vacía")
	}
	if len(timezone) > maxTimezoneLength {
		return "", fmt.Errorf("repositorio de reservas: la zona horaria del negocio supera los %d caracteres", maxTimezoneLength)
	}
	if _, err := time.LoadLocation(timezone); err != nil {
		return "", fmt.Errorf("repositorio de reservas: %q no es un nombre de zona horaria IANA que este binario pueda cargar", timezone)
	}
	return timezone, nil
}

// optionalFloat maps an optional coordinate to its column: nil is NULL, never 0
// (latitude 0 is a real place, and the schema checks that lat and lng travel
// together).
func optionalFloat(value *float64) any {
	if value == nil {
		return nil
	}
	return *value
}

// canonicalWindow normalizes both bounds of a booking window to the stored shape
// (T2's contract: UTC, milliseconds, trailing Z) and rejects a value that is not an
// instant.
//
// Booking.Validate already enforces the canonical form, so for a validated entity
// this is an idempotent guard; it is here because the adapter is the last boundary
// before the file, and a row written in any other spelling would break the text
// comparison the overlap guard relies on.
func canonicalWindow(startsAt, endsAt string) (string, string, error) {
	canonicalStarts, err := domain.NormalizeInstant(startsAt)
	if err != nil {
		return "", "", fmt.Errorf("repositorio de reservas: el inicio de la reserva: %w", err)
	}
	canonicalEnds, err := domain.NormalizeInstant(endsAt)
	if err != nil {
		return "", "", fmt.Errorf("repositorio de reservas: el fin de la reserva: %w", err)
	}
	return canonicalStarts, canonicalEnds, nil
}

// canonicalRange normalizes the optional bounds of a read window. An empty bound
// stays empty: it is the unbounded side the statements test with `? = ”`.
func canonicalRange(window domain.BookingRange) (string, string, error) {
	from := ""
	to := ""
	if window.From != "" {
		canonical, err := domain.NormalizeInstant(window.From)
		if err != nil {
			return "", "", fmt.Errorf("repositorio de reservas: el inicio de la ventana: %w", err)
		}
		from = canonical
	}
	if window.To != "" {
		canonical, err := domain.NormalizeInstant(window.To)
		if err != nil {
			return "", "", fmt.Errorf("repositorio de reservas: el fin de la ventana: %w", err)
		}
		to = canonical
	}
	return from, to, nil
}

// canonicalOrRaw is the tolerant reader of a stored instant: it returns the
// canonical form when the value names one, and the value verbatim otherwise.
func canonicalOrRaw(value string) string {
	if canonical, err := domain.NormalizeInstant(value); err == nil {
		return canonical
	}
	return value
}

// scanBooking fills the entity from one stored row.
//
// The instants are read through the tolerant reader: the canonical form is what
// every writer stores, but a row that reached the file in another spelling of the
// same moment must still be readable (the domain's
// NormalizeInstant is the tolerant half T2 left for exactly this case). A value the
// reader cannot normalize is kept verbatim instead of breaking the whole read: the
// slot calculation has its own fail-closed handling for it.
func scanBooking(row scanner) (domain.Booking, error) {
	var (
		booking       domain.Booking
		kind          string
		state         string
		startsAt      string
		endsAt        string
		address       sql.NullString
		lat           sql.NullFloat64
		lng           sql.NullFloat64
		catalogItemID sql.NullString
		notes         sql.NullString
	)

	err := row.Scan(
		&booking.ID, &booking.ClientID, &booking.AccountID, &kind, &startsAt, &endsAt, &state,
		&address, &lat, &lng, &catalogItemID, &notes,
	)
	if err != nil {
		return domain.Booking{}, err
	}

	booking.Kind = domain.BookingKind(kind)
	booking.State = domain.BookingState(state)
	booking.StartsAt = canonicalOrRaw(startsAt)
	booking.EndsAt = canonicalOrRaw(endsAt)
	booking.Address = address.String
	booking.CatalogItemID = catalogItemID.String
	booking.Notes = notes.String
	if lat.Valid {
		latitude := lat.Float64
		booking.Lat = &latitude
	}
	if lng.Valid {
		longitude := lng.Float64
		booking.Lng = &longitude
	}
	return booking, nil
}

// scanBookings drains a result set of bookings.
func scanBookings(rows *sql.Rows) ([]domain.Booking, error) {
	bookings := make([]domain.Booking, 0, 8)
	for rows.Next() {
		booking, err := scanBooking(rows)
		if err != nil {
			return nil, fmt.Errorf("repositorio de reservas: leer una reserva: %w", err)
		}
		bookings = append(bookings, booking)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de reservas: leer las reservas: %w", err)
	}
	return bookings, nil
}
