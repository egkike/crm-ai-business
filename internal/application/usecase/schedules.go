package usecase

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of the bookable staff's availability (RF10, T5):
// the weekly schedule as ONE aggregate, the exceptions in both directions and the buffer
// that separates appointments.
//
// # Why it is a use case of its own
//
// The booking surface (bookings.go) READS availability to offer slots; this surface
// WRITES the configuration that availability is computed from. They share the ports
// (domain.ScheduleStore, BookableStaffDirectory, domain.BookingProfileStore) and nothing
// else: a booking never edits hours, and an hour edit never books. Keeping them apart is
// what lets the write carry a rule the read must not have (the payload is validated as a
// whole and the buffer is narrowed at save time).
//
// # The double RBAC, and the non-goal
//
// Only owner and admin administer a schedule (auth.Role.CanManageWorkflows), re-asserted
// here because the MCP transport's Access is the FIRST barrier and the panel of F4 will
// be another one. A staff member managing its OWN hours is the explicit non-goal of this
// slice (odd/tasks/bookings.md, T5): it is refused with a message that names that limit,
// never silently allowed by an ownership shortcut that the ticket visibility rules would
// then have to be squared with.
//
// # The order of the barriers
//
// Every method decides in the same order — role, then the staff account, then the
// payload — for the reason the booking surface does: an unauthorized caller must not
// learn anything about the business's configuration, and a payload must not be validated
// against an account that does not exist.
//
// # The whole payload or nothing
//
// The weekly schedule is saved as a week (the port's ReplaceSchedule is one transaction)
// and validated as a week: a payload with ONE bad window is rejected before any write, and
// the previous week, the previous exceptions and the previous buffer stay exactly as they
// were. "Antes de cualquier escritura" includes the buffer: its guard reads the configured
// class durations and can refuse the save, so it runs with the payload validations.

// CodeHoursExceptionNotFound: the removal names an exception no row of that staff member
// carries. It is a semantic class of its own because the caller's remedy is different
// from "la disponibilidad no es válida": the id is wrong or already gone, and a retry
// cannot fix it.
const CodeHoursExceptionNotFound ErrorCode = "hours_exception_not_found"

// StaffCalendarStore writes the staff calendar aggregate — the weekly windows and the buffer
// that belongs to the same account — in ONE transaction (rider R1-buffer-week-non-atomic,
// review-70e4bdf3dfdd4d1b).
//
// The buffer lives on `accounts` and the week on `schedules`, so two separate writes could leave
// the account with a new buffer and the old week if the second failed; a caller retrying without a
// buffer (nil means "leave it as it is") would then keep the mismatch forever. It is a port of its
// own, not a domain.ScheduleStore method, because the schedule port is the week's aggregate and
// nothing about the buffer belongs to it.
type StaffCalendarStore interface {
	// ReplaceWeekAndBuffer stores the week and, when bufferMin is not nil, the buffer, inside one
	// transaction. found=false means NOTHING was written: the buffer's own guard re-proves the
	// account is still bookable inside that same transaction, so an account deactivated in
	// between cannot receive either half.
	//
	// The buffer value is NOT re-validated here: domain.ValidateBufferMin is the use case's rule,
	// and the adapter persists what it is given (the schema's 0..1440 CHECK remains the last
	// barrier).
	ReplaceWeekAndBuffer(ctx context.Context, accountID string, entries []domain.ScheduleEntry, bufferMin *int) (bool, error)
}

// ScheduleAdminDeps is the wiring of the schedule administration: the two reads of the
// booking surface (the week and the bookable-staff directory), the class durations the
// buffer guard is measured against, and the buffer write.
//
// It is one named set instead of four positional parameters because the four operations
// share all four ports, and a missing port has to fail at construction (fail-closed)
// instead of per request.
type ScheduleAdminDeps struct {
	// Schedules is the weekly availability and the exceptions (domain.ScheduleStore).
	Schedules domain.ScheduleStore

	// Staff resolves bookable staff accounts and their buffer.
	Staff BookableStaffDirectory

	// Profiles is the per-class durations of the business profile: the SHORTEST configured
	// class is what the buffer guard must leave room for.
	Profiles domain.BookingProfileStore

	// Calendar writes the week and the buffer as one aggregate.
	Calendar StaffCalendarStore
}

// SetScheduleRequest is the input of SetSchedule: the staff, the whole week and the
// optional buffer.
//
// The week is the WHOLE week on purpose — an empty list clears it — because a half-saved
// week is availability the business never declared.
type SetScheduleRequest struct {
	// StaffID is the bookable staff account whose week is replaced.
	StaffID string

	// Entries are the opening windows of the week, in any order: the use case validates
	// them as a set and stores them in a canonical order.
	Entries []domain.ScheduleEntry

	// BufferMin is the optional buffer between appointments. Nil means "leave it as it
	// is" — configuring hours must not silently reset a buffer the Owner set earlier —
	// and a value is validated with domain.ValidateBufferMin before anything is written.
	BufferMin *int
}

// AddExceptionRequest is the input of AddException: one exception, with its direction
// declared explicitly.
//
// The kind is never inferred from the time of day (RF10: "excepciones en ambas
// direcciones"): the same 10:00–12:00 range CLOSES availability as a bloqueo and OPENS it
// as a ventana extra, so only the caller can say which one it means.
type AddExceptionRequest struct {
	// StaffID is the bookable staff account the exception belongs to.
	StaffID string

	// Kind is the direction: bloqueo (closes) or extra (opens).
	Kind domain.ExceptionKind

	// StartDate and EndDate are the inclusive calendar dates (YYYY-MM-DD).
	StartDate string
	EndDate   string

	// StartMin and EndMin are the optional window inside those days. Both nil means the
	// whole day, which only a bloqueo may be.
	StartMin *int
	EndMin   *int
}

// StaffSchedule is the answer of SetSchedule and ListSchedule: the whole calendar of one
// bookable staff account, as the administration surface reads it.
//
// The entries and the exceptions are the domain's own carriers — weekday 0..6 with
// 0 = domingo and minutes since midnight, dates as YYYY-MM-DD — which is the vocabulary
// the rest of the product uses (PRD §3.7, the schema's CHECKs and the slot arithmetic).
type StaffSchedule struct {
	// StaffID is the account the calendar belongs to.
	StaffID string

	// BufferMin is the buffer between appointments in minutes, and HasBuffer says whether
	// one is CONFIGURED at all. The column is nullable (RF10: "`buffer_min` opcional"), so
	// "no buffer configured" and "buffer 0" are two different facts about the account, and
	// a lone int would collapse them (rider R3-staffschedule-buffer-lossy). BufferMin is 0
	// whenever HasBuffer is false, so a caller that only cares about the gap reads the int
	// and one that configures the account reads the pair.
	BufferMin int
	HasBuffer bool

	// Entries are the weekly windows, ordered by weekday and start minute.
	Entries []domain.ScheduleEntry

	// Exceptions are the exceptions in both directions, ordered by start date and start
	// minute.
	Exceptions []domain.HoursException
}

// ScheduleAdmin is the administration use case of the bookable staff's availability: one
// method per operation, one port set and one permission rule (the AreaAdmin shape).
type ScheduleAdmin struct {
	deps ScheduleAdminDeps
}

// NewScheduleAdmin wires the use case. Every port is required: a schedule surface without
// one of them could only fail per request, so it refuses to exist (fail-closed
// configuration).
func NewScheduleAdmin(deps ScheduleAdminDeps) (*ScheduleAdmin, error) {
	if deps.Schedules == nil {
		return nil, errors.New("horarios: se requiere un ScheduleStore para leer y reemplazar el horario semanal")
	}
	if deps.Staff == nil {
		return nil, errors.New("horarios: se requiere un BookableStaffDirectory para verificar el staff agendable")
	}
	if deps.Profiles == nil {
		return nil, errors.New("horarios: se requiere un BookingProfileStore para medir el buffer contra la clase más corta")
	}
	if deps.Calendar == nil {
		return nil, errors.New("horarios: se requiere un StaffCalendarStore para guardar la semana y el buffer en una transacción")
	}
	return &ScheduleAdmin{deps: deps}, nil
}

// --- RBAC ------------------------------------------------------------------

// requireScheduleAdmin re-asserts who may administer a schedule: owner or admin, the two
// roles that manage the business's configuration (auth.Role.CanManageWorkflows), and
// nobody else.
//
// The staff refusal says WHY instead of only that: a staff member reading "no podés" would
// reasonably assume a bug, because the agenda of RF10 IS readable by its own staff. What
// the message states is the limit of this slice — the schedule it works is configured by
// the team, and self-service hours are a product decision that has not been taken.
func requireScheduleAdmin(caller auth.Caller) error {
	if caller.Role.CanManageWorkflows() {
		return nil
	}
	if caller.Role.IsInternal() {
		return newSemanticError(CodeRoleNotAllowed,
			"solo el Owner o un Admin administran los horarios del staff: un staff no edita sus propios horarios.")
	}
	return newSemanticError(CodeRoleNotAllowed,
		"tu rol no permite administrar los horarios del staff.")
}

// --- weekly schedule -------------------------------------------------------

// SetSchedule replaces the weekly availability of a bookable staff account (RF10: "staff
// con is_bookable tiene horarios semanales"), and its buffer when the caller sends one.
//
// The steps, in the order the rejections must be deterministic:
//
//  1. authorization, then the staff account (an unknown or non-bookable account has no
//     week to replace);
//  2. the WHOLE payload: every window validated, the week ordered canonically, and no two
//     windows of the same weekday overlapping or touching;
//  3. the buffer, when one was sent: domain.ValidateBufferMin refuses a value that leaves
//     no room for a slot of the shortest configured class;
//  4. only then the write: the week and the buffer go through ONE store method, inside one
//     transaction;
//  5. the answer is read back from the store, so what the caller reads is what is
//     stored.
//
// A note on atomicity: the buffer is a column of `accounts` and the week rows live in
// `schedules`, so the two halves are written by one adapter method that owns a single
// transaction (rider R1-buffer-week-non-atomic). Either both land or neither does; a
// REJECTION touches nothing because every rule above runs before the write, and an internal
// failure rolls the pair back instead of leaving a new buffer beside an old week.
func (uc *ScheduleAdmin) SetSchedule(ctx context.Context, caller auth.Caller, request SetScheduleRequest) (StaffSchedule, error) {
	if err := requireScheduleAdmin(caller); err != nil {
		return StaffSchedule{}, err
	}
	staffID, err := uc.bookableStaff(ctx, request.StaffID)
	if err != nil {
		return StaffSchedule{}, err
	}

	entries, err := canonicalWeek(request.Entries)
	if err != nil {
		return StaffSchedule{}, err
	}

	if request.BufferMin != nil {
		shortest, err := uc.shortestDuration(ctx)
		if err != nil {
			return StaffSchedule{}, err
		}
		if err := domain.ValidateBufferMin(*request.BufferMin, shortest); err != nil {
			return StaffSchedule{}, err
		}
	}

	// One write, one transaction: the week and the buffer land together or not at all, so a
	// failure cannot leave the account with a new buffer and the old week.
	found, err := uc.deps.Calendar.ReplaceWeekAndBuffer(ctx, staffID, entries, request.BufferMin)
	if err != nil {
		return StaffSchedule{}, fmt.Errorf("horarios: guardar el horario semanal: %w", err)
	}
	if !found {
		return StaffSchedule{}, staffNotBookableError()
	}
	return uc.read(ctx, staffID)
}

// canonicalWeek validates the whole week and returns it in the stored order.
//
// The order is (weekday, start, end), the order ScheduleStore.ListSchedule reads with, so
// a re-read is deterministic and the stored rows carry the caller's intent instead of the
// array's arrival order.
//
// The same-weekday rule is stricter than "do not overlap": two windows that TOUCH
// (9–12 and 12–13) are the same continuous availability written two ways — the slot
// arithmetic merges them — so the ambiguous intent is refused and the message asks for the
// one window that says it. A business that wants a break declares a gap, which is what
// makes the payload mean what it says.
func canonicalWeek(entries []domain.ScheduleEntry) ([]domain.ScheduleEntry, error) {
	ordered := make([]domain.ScheduleEntry, len(entries))
	copy(ordered, entries)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Weekday != ordered[j].Weekday {
			return ordered[i].Weekday < ordered[j].Weekday
		}
		if ordered[i].StartMin != ordered[j].StartMin {
			return ordered[i].StartMin < ordered[j].StartMin
		}
		return ordered[i].EndMin < ordered[j].EndMin
	})

	// The entity rules first, in a fixed order per entry: a window outside its day is
	// reported as such instead of as an overlap with the neighbour it never had.
	for _, entry := range ordered {
		if err := entry.Validate(); err != nil {
			return nil, err
		}
	}

	// Sorted by start, checking adjacent pairs is enough: if two windows of a weekday
	// intersect, at least one adjacent pair does too.
	for i := 1; i < len(ordered); i++ {
		previous, current := ordered[i-1], ordered[i]
		if previous.Weekday != current.Weekday {
			continue
		}
		if current.StartMin <= previous.EndMin {
			return nil, overlappingWindowsError(previous, current)
		}
	}
	return ordered, nil
}

// overlappingWindowsError phrases the one refusal of an ambiguous week: two windows of the
// same day that overlap or touch. It names both windows and asks for the merge, because
// "horario inválido" alone would leave the Owner guessing which pair to fix.
func overlappingWindowsError(previous, current domain.ScheduleEntry) error {
	return newSemanticError(domain.CodeInvalidSchedule, fmt.Sprintf(
		"los horarios del %s se solapan o se tocan (%s y %s): uní las ventanas que se tocan en una sola y no superpongas horarios.",
		weekdayLabel(previous.Weekday), windowLabel(previous), windowLabel(current)))
}

// --- exceptions ------------------------------------------------------------

// AddException stores one availability exception of a bookable staff account (RF10:
// "horarios_exceptions declara bloqueos ... y ventanas extra").
//
// The entity owns the rules (a valid direction, real calendar dates, a window inside the
// day, an extra that actually opens something) and phrases their Spanish rejections; this
// method supplies the identity, resolves the staff and stores the row.
func (uc *ScheduleAdmin) AddException(ctx context.Context, caller auth.Caller, request AddExceptionRequest) (domain.HoursException, error) {
	if err := requireScheduleAdmin(caller); err != nil {
		return domain.HoursException{}, err
	}
	staffID, err := uc.bookableStaff(ctx, request.StaffID)
	if err != nil {
		return domain.HoursException{}, err
	}

	id, err := newUUID()
	if err != nil {
		return domain.HoursException{}, fmt.Errorf("horarios: crear la excepción: %w", err)
	}

	exception := domain.HoursException{
		ID:        id,
		AccountID: staffID,
		Kind:      request.Kind,
		StartDate: strings.TrimSpace(request.StartDate),
		EndDate:   strings.TrimSpace(request.EndDate),
		StartMin:  request.StartMin,
		EndMin:    request.EndMin,
	}
	if err := exception.Validate(); err != nil {
		return domain.HoursException{}, err
	}

	stored, err := uc.deps.Schedules.SaveException(ctx, exception)
	if err != nil {
		return domain.HoursException{}, fmt.Errorf("horarios: guardar la excepción: %w", err)
	}
	return stored, nil
}

// RemoveException removes one exception of a bookable staff account ("bloqueame el 25",
// then "sacalo").
//
// The account travels with the id on purpose (the port's own rule): an id from another
// staff member's calendar must not be removable by naming it, and the answer for that
// case is the same semantic rejection as an id that does not exist — a refusal never
// confirms that somebody else's row exists.
func (uc *ScheduleAdmin) RemoveException(ctx context.Context, caller auth.Caller, staffID, exceptionID string) error {
	if err := requireScheduleAdmin(caller); err != nil {
		return err
	}
	accountID, err := uc.bookableStaff(ctx, staffID)
	if err != nil {
		return err
	}

	id := strings.TrimSpace(exceptionID)
	if id == "" {
		return hoursExceptionNotFoundError()
	}
	found, err := uc.deps.Schedules.DeleteException(ctx, accountID, id)
	if err != nil {
		return fmt.Errorf("horarios: borrar la excepción: %w", err)
	}
	if !found {
		return hoursExceptionNotFoundError()
	}
	return nil
}

// hoursExceptionNotFoundError is the single refusal of a removal that matched nothing.
func hoursExceptionNotFoundError() error {
	return newSemanticError(CodeHoursExceptionNotFound,
		"no existe una excepción con ese identificador para ese staff.")
}

// --- read ------------------------------------------------------------------

// ListSchedule returns the whole calendar of one bookable staff account: the weekly
// windows and the exceptions in both directions, ordered.
//
// It reads the exceptions with no date bounds: the Owner edits ONE calendar, and a
// window-of-it read would silently hide the vacation month that is the reason the tool
// exists.
func (uc *ScheduleAdmin) ListSchedule(ctx context.Context, caller auth.Caller, staffID string) (StaffSchedule, error) {
	if err := requireScheduleAdmin(caller); err != nil {
		return StaffSchedule{}, err
	}
	accountID, err := uc.bookableStaff(ctx, staffID)
	if err != nil {
		return StaffSchedule{}, err
	}
	return uc.read(ctx, accountID)
}

// read assembles the calendar of an account from the two stores.
//
// The order the surface promises — the week by weekday and start minute, the exceptions by
// start date and start minute — is ASSERTED here instead of being trusted to the statement
// that produced the rows: this is the read an agent quotes out loud, and it must not depend
// on which adapter (or which of two statements across releases) answered. The adapters still
// order their own answers (their ports document it); this is the surface's promise, which is
// the same reason ListAgenda re-sorts its entries.
func (uc *ScheduleAdmin) read(ctx context.Context, staffID string) (StaffSchedule, error) {
	bufferMin, hasBuffer, found, err := uc.deps.Staff.BookableStaff(ctx, staffID)
	if err != nil {
		return StaffSchedule{}, fmt.Errorf("horarios: leer el staff agendable: %w", err)
	}
	if !found {
		return StaffSchedule{}, staffNotBookableError()
	}

	entries, err := uc.deps.Schedules.ListSchedule(ctx, staffID)
	if err != nil {
		return StaffSchedule{}, fmt.Errorf("horarios: leer el horario semanal: %w", err)
	}
	exceptions, err := uc.deps.Schedules.ListExceptions(ctx, staffID, domain.DateRange{})
	if err != nil {
		return StaffSchedule{}, fmt.Errorf("horarios: leer las excepciones de horario: %w", err)
	}

	schedule := StaffSchedule{
		StaffID:    staffID,
		BufferMin:  bufferMin,
		HasBuffer:  hasBuffer,
		Entries:    entries,
		Exceptions: exceptions,
	}
	if schedule.Entries == nil {
		// An empty week is the honest answer for a staff member with no hours; null would
		// make the agent handle two shapes of "nothing".
		schedule.Entries = []domain.ScheduleEntry{}
	}
	if schedule.Exceptions == nil {
		schedule.Exceptions = []domain.HoursException{}
	}
	sort.SliceStable(schedule.Entries, func(i, j int) bool {
		left, right := schedule.Entries[i], schedule.Entries[j]
		if left.Weekday != right.Weekday {
			return left.Weekday < right.Weekday
		}
		if left.StartMin != right.StartMin {
			return left.StartMin < right.StartMin
		}
		return left.EndMin < right.EndMin
	})
	sort.SliceStable(schedule.Exceptions, func(i, j int) bool {
		left, right := schedule.Exceptions[i], schedule.Exceptions[j]
		if left.StartDate != right.StartDate {
			return left.StartDate < right.StartDate
		}
		leftMin, rightMin := startMinute(left), startMinute(right)
		if leftMin != rightMin {
			return leftMin < rightMin
		}
		return left.ID < right.ID
	})
	return schedule, nil
}

// startMinute is the minute an exception opens at, with a whole-day block counted as
// midnight — the same folding the exception read orders by (COALESCE(start_min, 0)).
func startMinute(exception domain.HoursException) int {
	if exception.StartMin == nil {
		return 0
	}
	return *exception.StartMin
}

// --- shared helpers --------------------------------------------------------

// bookableStaff resolves the staff account an operation names, refusing an unknown, an
// inactive or a non-bookable account with the booking surface's own code so the agent
// reads one vocabulary for "that person does not take appointments".
func (uc *ScheduleAdmin) bookableStaff(ctx context.Context, staffID string) (string, error) {
	id := strings.TrimSpace(staffID)
	if id == "" {
		return "", staffNotBookableError()
	}
	if _, _, found, err := uc.deps.Staff.BookableStaff(ctx, id); err != nil {
		return "", fmt.Errorf("horarios: verificar el staff agendable: %w", err)
	} else if !found {
		return "", staffNotBookableError()
	}
	return id, nil
}

// shortestDuration returns the shortest duration the business configured for an
// appointment class, or 0 when no class is configured.
//
// "Shortest" is the right measure and not "the service class": the guard must leave room
// for the CHEAPEST appointment the business can schedule, which is the one that fits in
// the least time. Zero means "nothing configured" and the domain turns it into the
// shortest appointment that could exist (one minute), so an empty profile cannot be used
// to smuggle a 1440-minute buffer past the guard.
func (uc *ScheduleAdmin) shortestDuration(ctx context.Context) (int, error) {
	minutes, err := uc.deps.Profiles.LoadKindMinutes(ctx)
	if err != nil {
		return 0, fmt.Errorf("horarios: leer las duraciones configuradas: %w", err)
	}
	return shortestConfiguredDuration(minutes), nil
}

// shortestConfiguredDuration is the ONE measure of "the cheapest appointment the business can
// schedule" over a LoadKindMinutes answer: the smallest positive duration, or 0 when no class is
// configured. Both surfaces that guard a buffer (ScheduleAdmin and AccountsAdmin) share this
// calculation instead of each keeping a copy that could drift.
func shortestConfiguredDuration(minutes map[domain.BookingKind]int) int {
	shortest := 0
	for _, value := range minutes {
		if value <= 0 {
			continue
		}
		if shortest == 0 || value < shortest {
			shortest = value
		}
	}
	return shortest
}

// weekdayLabel names a weekday in the Owner's vocabulary. The numbering is the domain's
// (0 = domingo … 6 = sábado, time.Weekday's own), so this map is a LABEL and never a
// second scale.
func weekdayLabel(weekday int) string {
	switch weekday {
	case 0:
		return "domingo"
	case 1:
		return "lunes"
	case 2:
		return "martes"
	case 3:
		return "miércoles"
	case 4:
		return "jueves"
	case 5:
		return "viernes"
	case 6:
		return "sábado"
	default:
		return fmt.Sprintf("día %d", weekday)
	}
}

// windowLabel renders a weekly window as HH:MM–HH:MM for a rejection. Minute 1440 is
// "24:00", the way the domain documents the exclusive upper bound of a day.
func windowLabel(entry domain.ScheduleEntry) string {
	return fmt.Sprintf("%s–%s", clockLabel(entry.StartMin), clockLabel(entry.EndMin))
}

// clockLabel renders minutes since midnight as HH:MM.
func clockLabel(minutes int) string {
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}
