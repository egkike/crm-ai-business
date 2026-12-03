package domain

import (
	"fmt"
	"sort"
	"time"
)

// This file is the slot arithmetic of RF10 (T2): the pure function that answers
// "what start instants are available for an appointment of N minutes?".
//
// It is pure in the strict sense: no clock read, no store call, no I/O, no
// mutation of its input. Everything the answer depends on arrives in the query —
// including "now", which the caller injects as the window's From. That is what
// makes the table of edge cases in slots_test.go a proof instead of an
// integration test.
//
// The rule it implements is RF10's, verbatim: el disponible de un día es
// `horario semanal ∪ ventanas extra − bloqueos`, y ante solapamiento EL BLOQUEO
// GANA. The buffer of the staff account and the active bookings subtract from that
// availability; the block is subtracted AFTER the union, which is exactly why it
// wins over any extra that overlaps it.

// CodeInvalidSlotQuery: the query itself is unusable (no timezone, an inverted
// window, a negative buffer, or a booking whose stored instant cannot be read).
// It is a separate class from the duration codes because it names the CALLER's
// mistake, not the configuration's.
const CodeInvalidSlotQuery ErrorCode = "invalid_slot_query"

// CodeInvalidBufferMin: the staff's buffer between appointments (accounts.buffer_min)
// is rejected at SAVE time because it leaves no usable slot. It is its own class and
// not CodeInvalidSlotQuery: the save is a configuration write, so the rejection has to
// name the value the Owner configured, and the administration surface reports it apart
// from a read that could not be computed.
const CodeInvalidBufferMin ErrorCode = "invalid_buffer_min"

// ValidateBufferMin refuses a buffer between appointments that would make a day
// unreachable (RF10: `buffer_min` optional, "traslado/preparación entre reservas").
//
// The schema accepts 0..1440 minutes (ddlAccountsBufferMin), which is an honest COLUMN
// bound and a dishonest CONFIGURATION bound: the buffer inflates every appointment on
// BOTH ends, so the smallest appointment the business can schedule needs
// 2·buffer + duration minutes of continuous availability. A buffer of 720 minutes
// leaves nothing for a 30-minute service in a whole day, and 1440 leaves nothing for
// anything. The guard therefore keeps ONE slot of the SHORTEST configured appointment
// inside the widest possible day (MinutesPerDay).
//
// shortestDurationMin is the shortest duration the business configured for an appointment
// class. Zero (or negative) means "no class is configured yet": the shortest appointment
// that could exist is one minute, which still refuses the extreme values instead of
// accepting anything just because the profile is empty.
//
// The slot arithmetic is NOT changed by this rule: it already accepts 0..1440 and refuses
// the rest (validateSlotQuery). What the guard adds is the save-time rejection, so the
// value that reaches the arithmetic is one a day can actually hold.
func ValidateBufferMin(bufferMin, shortestDurationMin int) error {
	if bufferMin < 0 || bufferMin > MinutesPerDay {
		return NewSemanticError(CodeInvalidBufferMin, fmt.Sprintf(
			"el buffer entre reservas (%d minutos) debe estar entre 0 y %d.",
			bufferMin, MinutesPerDay))
	}

	shortest := shortestDurationMin
	if shortest < 1 {
		shortest = 1
	}
	maxBuffer := (MinutesPerDay - shortest) / 2
	if bufferMin > maxBuffer {
		return NewSemanticError(CodeInvalidBufferMin, fmt.Sprintf(
			"el buffer entre reservas (%d minutos) no deja lugar a un turno de %d minutos en un día completo (%d minutos): el máximo es %d minutos.",
			bufferMin, shortest, MinutesPerDay, maxBuffer))
	}
	return nil
}

// SlotQuery is the complete input of AvailableSlots: one bookable staff account,
// one requested window, and the appointment being scheduled.
//
// It carries no account id and no booking state machine: the caller (T3) resolves
// WHICH account and WHICH duration, and this struct asks only what the arithmetic
// needs.
type SlotQuery struct {
	// Schedule is the weekly availability of the account (ListSchedule). Entries
	// are matched by Weekday; an account with no entry for a day is not available
	// that day.
	Schedule []ScheduleEntry

	// Exceptions are the exceptions of the account that touch the range
	// (ListExceptions): both directions in one slice, because the kind decides
	// whether the window is added (extra) or subtracted (bloqueo).
	Exceptions []HoursException

	// Bookings are the bookings of the account that intersect the window. Only an
	// ACTIVE booking occupies its window (see busyIntervals for the fail-closed
	// treatment of an unknown state); the caller may pass every state and let this
	// function apply RF10's rule.
	Bookings []Booking

	// DurationMin is how long the appointment lasts, in minutes, already resolved
	// by EffectiveDuration (the item's duration_min when it is set, otherwise the
	// class default of the business profile). The calculation does not re-derive
	// it: whether the class is configured is a different rule with its own
	// rejection.
	DurationMin int

	// BufferMin is the staff's buffer between appointments
	// (accounts.buffer_min): traslado/preparación. It is applied on BOTH ends of
	// every booking — see busyIntervals.
	BufferMin int

	// From is the inclusive start of the requested window and To its exclusive
	// end. Both are instants (not local minutes), because the caller composes them
	// from "now" and its own horizon; From is where this function receives "now".
	From time.Time
	To   time.Time

	// Location is the business timezone the weekly minutes and the exception
	// windows are expressed in. It is required: availability is local wall-clock
	// time, and a nil Location would silently mean UTC.
	Location *time.Location
}

// AvailableSlots returns the start instants at which an appointment of
// DurationMin minutes can be scheduled for the account behind the query, in
// ascending order, as canonical stored instants (InstantLayout).
//
// THE RULE, in the order it is applied:
//
//  1. Per local day, availability is `horario semanal ∪ ventanas extra −
//     bloqueos`: the weekly entries of that weekday and the extra windows opening
//     that date are UNIONED first, then every block of that date is SUBTRACTED.
//     A block therefore wins over an extra that overlaps it, and a block with no
//     window closes the whole day. Touching windows are merged, so the day is a
//     set of maximal available fragments and not a list of sources.
//  2. Only ACTIVE bookings occupy their window (RF10: "dos reservas activas no
//     pueden solaparse"). A cancelled booking frees its slot and a rescheduled
//     row is history.
//  3. The buffer widens each active booking on BOTH ends: the forbidden window is
//     [starts_at − buffer_min, ends_at + buffer_min). Both ends and not only the
//     one after the appointment, because "traslado/preparación entre reservas" is
//     symmetric: the staff needs the gap whichever appointment comes second. Two
//     windows that merely TOUCH do not conflict (half-open intervals), so a
//     booking ending at 10:00 with buffer 30 frees exactly the 10:30 slot — and no
//     slot before it.
//  4. A slot is offered only when the whole appointment fits inside ONE available
//     fragment and inside the requested window: the start must be >= From and the
//     end <= To. A slot that starts inside the window but ends after it is not
//     offered, because the appointment would run past what the caller asked for.
//  5. The step is the appointment duration itself, counted from the START OF THE
//     AVAILABILITY FRAGMENT: slots start at fragmentStart + k·DurationMin while
//     they still fit. "Slots de 30 min" in the PRD is exactly this with
//     service_min=30. The fragment — not the requested From — anchors the grid, so
//     two callers asking overlapping windows of the same day see the same slots,
//     and each fragment left by a block restarts the grid at its own start.
//
// The answer is an EMPTY list, not an error, when nothing fits: an account with no
// schedule, a fully blocked day or a window smaller than the appointment is "no
// hay disponibilidad", not a failure.
//
// A query that cannot be answered is rejected with a Spanish semantic error: a
// missing timezone, an empty or inverted window, a buffer outside 0..1440 or a
// duration outside 1..1440 (CodeInvalidSlotQuery / CodeInvalidBookingDuration),
// and a booking whose stored instant cannot be read (CodeInvalidSlotQuery) — that
// last one fails closed instead of silently offering a slot a stored row may
// occupy.
//
// The entries of Schedule and Exceptions are NOT re-validated: the ports document
// that the write validated them (ScheduleEntry.Validate, HoursException.Validate),
// and a malformed window that nevertheless arrives is skipped rather than trusted
// to produce an inverted fragment.
func AvailableSlots(query SlotQuery) ([]string, error) {
	if err := validateSlotQuery(query); err != nil {
		return nil, err
	}

	busy, err := busyIntervals(query.Bookings, query.BufferMin)
	if err != nil {
		return nil, err
	}

	duration := time.Duration(query.DurationMin) * time.Minute
	slots := make([]string, 0, 8)

	// Walk the local days that intersect [From, To). The upper bound uses the last
	// instant of the window, so a window ending exactly at local midnight does not
	// include an extra empty day.
	firstLocal := query.From.In(query.Location)
	lastLocal := query.To.Add(-time.Nanosecond).In(query.Location)
	for day := localMidnight(firstLocal); !day.After(localMidnight(lastLocal)); day = nextLocalDay(day) {
		for _, free := range dayAvailability(day, query) {
			slots = appendFragmentSlots(slots, free, query, duration, busy)
		}
	}

	// The walk is already ascending; sorting keeps the contract ("ascending") true
	// even if a future change to the day loop stops guaranteeing it, and the dedupe
	// covers the ambiguous wall times of a DST fall-back day.
	sort.Strings(slots)
	return dedupeSorted(slots), nil
}

// validateSlotQuery enforces the query's own invariants, in a fixed order
// (location, window, duration, buffer) so the first rejection is deterministic.
func validateSlotQuery(query SlotQuery) error {
	if query.Location == nil {
		return NewSemanticError(CodeInvalidSlotQuery,
			"el cálculo de disponibilidad necesita la zona horaria del negocio.")
	}
	if !query.To.After(query.From) {
		return NewSemanticError(CodeInvalidSlotQuery,
			"la búsqueda de disponibilidad debe pedir un rango que termine después de empezar.")
	}
	if err := validateDuration("la duración del turno a agendar", query.DurationMin); err != nil {
		return err
	}
	if query.BufferMin < 0 || query.BufferMin > MinutesPerDay {
		return NewSemanticError(CodeInvalidSlotQuery, fmt.Sprintf(
			"el buffer entre reservas (%d minutos) debe estar entre 0 y %d.",
			query.BufferMin, MinutesPerDay))
	}
	return nil
}

// localMidnight returns the local midnight of the day day belongs to, built from
// its calendar fields so a DST shift never lands on the previous or next date.
func localMidnight(instant time.Time) time.Time {
	return time.Date(instant.Year(), instant.Month(), instant.Day(), 0, 0, 0, 0, instant.Location())
}

// nextLocalDay advances one calendar day, again from the calendar fields: adding
// 24 hours would skip or repeat a date around a DST transition.
func nextLocalDay(day time.Time) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day()+1, 0, 0, 0, 0, day.Location())
}

// slotInterval is one half-open window of time, [start, end).
type slotInterval struct {
	start time.Time
	end   time.Time
}

// overlaps reports whether two half-open windows intersect. Windows that merely
// touch (one ends where the other starts) do not overlap, which is what makes the
// 10:30 slot available after a booking ends at 10:30.
func (i slotInterval) overlaps(other slotInterval) bool {
	return i.start.Before(other.end) && i.end.After(other.start)
}

// dayAvailability returns the available fragments of one local day, ascending:
// `semanal ∪ extras − bloqueos`.
func dayAvailability(day time.Time, query SlotQuery) []slotInterval {
	date := day.Format(exceptionDateLayout)
	weekday := int(day.Weekday())

	open := make([]slotInterval, 0, len(query.Schedule)+len(query.Exceptions))
	for _, entry := range query.Schedule {
		if entry.Weekday != weekday {
			continue
		}
		if window, ok := dayWindow(day, entry.StartMin, entry.EndMin); ok {
			open = append(open, window)
		}
	}
	for _, exception := range query.Exceptions {
		if exception.Kind != ExceptionExtra || !coversDate(exception, date) {
			continue
		}
		if exception.StartMin == nil || exception.EndMin == nil {
			// An extra without a window opens nothing (HoursException rejects it at
			// write time); skipped instead of turning into a whole day.
			continue
		}
		if window, ok := dayWindow(day, *exception.StartMin, *exception.EndMin); ok {
			open = append(open, window)
		}
	}

	closed := make([]slotInterval, 0, len(query.Exceptions))
	for _, exception := range query.Exceptions {
		if exception.Kind != ExceptionBlock || !coversDate(exception, date) {
			continue
		}
		startMin, endMin := 0, MinutesPerDay
		if exception.StartMin != nil && exception.EndMin != nil {
			startMin, endMin = *exception.StartMin, *exception.EndMin
		}
		if window, ok := dayWindow(day, startMin, endMin); ok {
			closed = append(closed, window)
		}
	}

	return subtractIntervals(mergeIntervals(open), closed)
}

// coversDate reports whether the exception covers the calendar date, both ends
// inclusive (HoursException documents the inclusive range).
func coversDate(exception HoursException, date string) bool {
	return exception.StartDate <= date && date <= exception.EndDate
}

// dayWindow maps the minutes-since-midnight window of a local day to instants.
//
// The instants are built from the WALL CLOCK (time.Date with the day's fields),
// not by adding a duration to midnight: the weekly minutes are wall-clock time, so
// 09:00 means 09:00 to the business even on a DST day. Minute 1440 becomes the
// next local midnight, which Go normalizes.
//
// ok=false reports a window that cannot describe time in this day (inverted, or
// outside 0..1440). It cannot come from a validated write; skipping it keeps a
// malformed row from producing an inverted fragment.
func dayWindow(day time.Time, startMin, endMin int) (slotInterval, bool) {
	if startMin < 0 || endMin > MinutesPerDay || endMin <= startMin {
		return slotInterval{}, false
	}
	window := slotInterval{
		start: time.Date(day.Year(), day.Month(), day.Day(), startMin/60, startMin%60, 0, 0, day.Location()),
		end:   time.Date(day.Year(), day.Month(), day.Day(), endMin/60, endMin%60, 0, 0, day.Location()),
	}
	if !window.end.After(window.start) {
		return slotInterval{}, false
	}
	return window, true
}

// mergeIntervals sorts the windows and unions the overlapping AND touching ones,
// so the day is a set of maximal fragments (touching windows belong to one
// continuous availability, and the grid must not restart between them).
func mergeIntervals(windows []slotInterval) []slotInterval {
	if len(windows) < 2 {
		return windows
	}
	sorted := make([]slotInterval, len(windows))
	copy(sorted, windows)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].start.Before(sorted[j].start) })

	merged := make([]slotInterval, 0, len(sorted))
	current := sorted[0]
	for _, window := range sorted[1:] {
		if window.start.After(current.end) {
			merged = append(merged, current)
			current = window
			continue
		}
		if window.end.After(current.end) {
			current.end = window.end
		}
	}
	return append(merged, current)
}

// subtractIntervals removes every blocking window from the available ones. This is
// the "el bloqueo gana" half of RF10: subtraction happens after the union, so a
// block cuts through a weekly window, an extra, or the overlap of both.
func subtractIntervals(available, blocked []slotInterval) []slotInterval {
	if len(blocked) == 0 || len(available) == 0 {
		return available
	}
	free := available
	for _, block := range blocked {
		surviving := make([]slotInterval, 0, len(free)+1)
		for _, window := range free {
			if !window.overlaps(block) {
				surviving = append(surviving, window)
				continue
			}
			if block.start.After(window.start) {
				surviving = append(surviving, slotInterval{start: window.start, end: block.start})
			}
			if block.end.Before(window.end) {
				surviving = append(surviving, slotInterval{start: block.end, end: window.end})
			}
		}
		free = surviving
	}
	return free
}

// busyIntervals returns the windows the appointment must not touch, ascending and
// merged: every non-cancelled, non-rescheduled booking inflated by the buffer on
// both ends.
//
// The booking instants are read with the tolerant reader (NormalizeInstant), so a
// stored row in another spelling of the same moment still blocks the slot it
// occupies.
//
// The state filter is fail-closed: a booking is skipped ONLY when it is explicitly
// cancelada or reprogramada. An unknown or empty state blocks its window, because
// offering a slot a stored appointment might occupy is the single error this
// feature exists to prevent.
func busyIntervals(bookings []Booking, bufferMin int) ([]slotInterval, error) {
	buffer := time.Duration(bufferMin) * time.Minute
	busy := make([]slotInterval, 0, len(bookings))

	for _, booking := range bookings {
		if booking.State == BookingStateCancelled || booking.State == BookingStateRescheduled {
			continue
		}
		starts, err := parseInstant(booking.StartsAt)
		if err != nil {
			return nil, NewSemanticError(CodeInvalidSlotQuery,
				"hay una reserva con un inicio que no es un instante válido: la disponibilidad no se puede ofrecer.")
		}
		ends, err := parseInstant(booking.EndsAt)
		if err != nil {
			return nil, NewSemanticError(CodeInvalidSlotQuery,
				"hay una reserva con un fin que no es un instante válido: la disponibilidad no se puede ofrecer.")
		}
		if !ends.After(starts) {
			return nil, NewSemanticError(CodeInvalidSlotQuery,
				"hay una reserva que no termina después de empezar: la disponibilidad no se puede ofrecer.")
		}
		busy = append(busy, slotInterval{start: starts.Add(-buffer), end: ends.Add(buffer)})
	}

	return mergeIntervals(busy), nil
}

// appendFragmentSlots appends the slots of one available fragment: the grid starts
// at the fragment start and advances by the duration while the appointment fits
// inside the fragment, the requested window and the schedule's free time.
func appendFragmentSlots(
	slots []string,
	free slotInterval,
	query SlotQuery,
	duration time.Duration,
	busy []slotInterval,
) []string {
	// The head the window cannot offer is skipped in ONE step instead of walked
	// slot by slot. It only moves where the walk begins: the anchor stays the
	// fragment (rule 5 of AvailableSlots), so the grid of a fragment is the same
	// for every caller asking for it, and no grid point is invented before From
	// either — the first candidate is the first fragment-anchored slot at or
	// after From.
	start := free.start
	for start.Before(query.From) {
		start = start.Add(duration)
	}
	for ; !start.Add(duration).After(free.end); start = start.Add(duration) {
		end := start.Add(duration)
		// The appointment must sit inside the requested window, as a whole. The
		// start bound holds by the skip above and is kept as the fail-closed guard
		// of the window rule, next to the end bound that skip cannot decide.
		if start.Before(query.From) || end.After(query.To) {
			continue
		}
		if collides(start, end, busy) {
			continue
		}
		slots = append(slots, start.UTC().Format(InstantLayout))
	}
	return slots
}

// collides reports whether the appointment [start, end) touches any busy window.
// Busy windows are merged and ascending, but a linear scan is the clear answer
// here: a day holds few appointments and clarity beats a binary search.
func collides(start, end time.Time, busy []slotInterval) bool {
	slot := slotInterval{start: start, end: end}
	for _, window := range busy {
		if slot.overlaps(window) {
			return true
		}
	}
	return false
}

// dedupeSorted removes consecutive duplicates from an ascending slice.
func dedupeSorted(values []string) []string {
	if len(values) < 2 {
		return values
	}
	unique := values[:1]
	for _, value := range values[1:] {
		if value != unique[len(unique)-1] {
			unique = append(unique, value)
		}
	}
	return unique
}
