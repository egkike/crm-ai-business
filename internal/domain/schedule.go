package domain

import (
	"fmt"
	"strings"
	"time"
)

// This file holds the availability facts RF10 is computed from: the weekly
// schedule of a bookable staff account, its exceptions in both directions, and
// the effective duration of one appointment.
//
// The slot arithmetic itself (RF10: `horario semanal ∪ ventanas extra −
// bloqueos`, the buffer between appointments, the overlap with active bookings)
// is the next work unit (T2). What lives here is the shape of its inputs and the
// rules that make them meaningful, so T2 never has to re-derive them: a schedule
// entry is a half-open minute window inside one weekday, an exception is either a
// block or an extra, and a missing class default is a rejection instead of a
// zero-minute appointment.

const (
	// WeekdaySunday and WeekdaySaturday are the inclusive bounds of the weekday
	// numbering: 0 = domingo … 6 = sábado. It is time.Weekday's own numbering, so
	// the domain never re-maps a date into a different scale than the one the
	// schema and the standard library use.
	WeekdaySunday   = 0
	WeekdaySaturday = 6

	// MinutesPerDay is the exclusive upper bound of a start minute and the
	// inclusive upper bound of an end minute: an entry may open at 23:59 and close
	// at 24:00 (1440), which is how "hasta las 24:00" is expressed.
	//
	// It is the ONE definition of "a day, in minutes" in the domain: the weekly
	// windows and the exception windows are measured with it, the duration bound of
	// a booking derives from it (MaxBookingDurationMin), the buffer bound of a staff
	// account uses it, and the schema's 1..1440 and 0..1440 CHECKs of
	// business_profile and accounts.buffer_min mirror it. Nothing restates 1440.
	MinutesPerDay = 24 * 60

	// exceptionDateLayout is the only accepted calendar-date shape (YYYY-MM-DD).
	// It is also the shape the schema's GLOB pins and the one that sorts
	// lexicographically in date order.
	exceptionDateLayout = "2006-01-02"
)

// The availability validation class. It is one code for the three input shapes
// (a weekly entry and an exception) because they are one concept for the caller:
// "la disponibilidad configurada no es válida". The Spanish message names the
// rule, so the Owner reads what to fix.
const (
	// CodeInvalidSchedule: a weekly entry or an exception violates a rule
	// (weekday out of 0..6, inverted or out-of-day minutes, malformed or
	// impossible date, an extra with no window, a half-declared window).
	CodeInvalidSchedule ErrorCode = "invalid_schedule"

	// CodeInvalidHoursException is the exception-specific variant of the same
	// class, kept separate because the administration tools of T5 report the two
	// surfaces apart (a weekly entry and an exception are edited in different
	// forms).
	CodeInvalidHoursException ErrorCode = "invalid_hours_exception"
)

// ScheduleEntry is one opening window of the weekly schedule of a bookable staff
// account (PRD §3.7 `schedules`, RF10).
//
// The window is half-open, [StartMin, EndMin): an appointment that ends at 13:00
// leaves the 13:00 slot free for the next one. Minutes are counted from midnight
// of that weekday, which is why an entry never crosses midnight — a night shift is
// two entries on two weekdays.
type ScheduleEntry struct {
	// Weekday is 0..6 (0 = domingo), the numbering of time.Weekday.
	Weekday int

	// StartMin and EndMin are minutes since midnight of Weekday.
	StartMin int
	EndMin   int
}

// Validate checks the entry against the two rules that make it storable and
// meaningful, in a fixed order (weekday, start, end), so the first rejection is
// deterministic.
func (e ScheduleEntry) Validate() error {
	if e.Weekday < WeekdaySunday || e.Weekday > WeekdaySaturday {
		return NewSemanticError(CodeInvalidSchedule, fmt.Sprintf(
			"el día de la semana %d no es válido: usá 0 (domingo) a 6 (sábado).", e.Weekday))
	}
	if e.StartMin < 0 || e.StartMin >= MinutesPerDay {
		return NewSemanticError(CodeInvalidSchedule, fmt.Sprintf(
			"la hora de inicio de un horario semanal (%d minutos) debe estar entre 0 y %d.",
			e.StartMin, MinutesPerDay-1))
	}
	if e.EndMin > MinutesPerDay {
		return NewSemanticError(CodeInvalidSchedule, fmt.Sprintf(
			"la hora de fin de un horario semanal (%d minutos) no puede superar las 24:00 (%d).",
			e.EndMin, MinutesPerDay))
	}
	if e.EndMin <= e.StartMin {
		return NewSemanticError(CodeInvalidSchedule, fmt.Sprintf(
			"la hora de fin de un horario semanal (%d minutos) debe ser posterior a la de inicio (%d).",
			e.EndMin, e.StartMin))
	}
	return nil
}

// ExceptionKind is the direction of an availability exception (RF10:
// "excepciones en ambas direcciones").
type ExceptionKind string

const (
	// ExceptionBlock CLOSES a range the weekly schedule opened: vacaciones, un
	// feriado. On overlap with an extra, the block wins.
	ExceptionBlock ExceptionKind = "bloqueo"

	// ExceptionExtra OPENS a range the weekly schedule did not cover: un sábado
	// especial.
	ExceptionExtra ExceptionKind = "extra"
)

// Valid reports whether the kind belongs to the vocabulary.
func (k ExceptionKind) Valid() bool {
	return k == ExceptionBlock || k == ExceptionExtra
}

// Label returns the Spanish, user-facing name of the direction, or the empty
// string for a value outside the vocabulary.
func (k ExceptionKind) Label() string {
	switch k {
	case ExceptionBlock:
		return "bloqueo"
	case ExceptionExtra:
		return "ventana extra"
	default:
		return ""
	}
}

// HoursException is one availability exception of a bookable staff account
// (PRD §3.7 `hours_exceptions`, RF10).
//
// It covers the inclusive date range [StartDate, EndDate] — a single day repeats
// the date in both fields, so no reader has to treat an empty end as "one day" —
// and, inside those days, the half-open minute window [StartMin, EndMin). Both
// minute fields absent means the WHOLE DAY, which only a block may be: an extra
// with no window would open nothing.
type HoursException struct {
	// ID is the internal UUID primary key, generated by the application layer.
	// Validate does not restate the column's shape (the schema checks it); an
	// empty ID means "a row the caller is about to create".
	ID string

	// AccountID is the staff account the exception belongs to.
	AccountID string

	// Kind is the direction: a block closes, an extra opens.
	Kind ExceptionKind

	// StartDate and EndDate are calendar dates (YYYY-MM-DD), inclusive on both
	// ends.
	StartDate string
	EndDate   string

	// StartMin and EndMin are the optional window inside those days. Both nil
	// means the whole day (blocks only).
	StartMin *int
	EndMin   *int
}

// Validate checks the exception against every rule of RF10 and the schema.
//
// The order is fixed (account, kind, dates, window) so the first rejection is
// deterministic. The date rule is stricter than the schema's GLOB: an impossible
// calendar date (2026-02-31) has the right shape but is rejected here, because
// the slot calculation turns these strings into days.
func (e HoursException) Validate() error {
	if strings.TrimSpace(e.AccountID) == "" {
		return NewSemanticError(CodeInvalidHoursException,
			"la excepción de horario debe indicar el staff al que pertenece.")
	}
	if !e.Kind.Valid() {
		return NewSemanticError(CodeInvalidHoursException, fmt.Sprintf(
			"el tipo de excepción %q no es válido: usá %q (cierra un rango) o %q (abre un rango).",
			string(e.Kind), ExceptionBlock, ExceptionExtra))
	}
	if err := e.validateDates(); err != nil {
		return err
	}
	return e.validateWindow()
}

// validateDates enforces the calendar range.
func (e HoursException) validateDates() error {
	start, err := parseExceptionDate(e.StartDate)
	if err != nil {
		return NewSemanticError(CodeInvalidHoursException,
			"la fecha de inicio de la excepción no es una fecha válida (formato esperado: 2026-01-31).")
	}
	end, err := parseExceptionDate(e.EndDate)
	if err != nil {
		return NewSemanticError(CodeInvalidHoursException,
			"la fecha de fin de la excepción no es una fecha válida (formato esperado: 2026-01-31).")
	}
	if end.Before(start) {
		return NewSemanticError(CodeInvalidHoursException,
			"la fecha de fin de la excepción no puede ser anterior a la de inicio.")
	}
	return nil
}

// parseExceptionDate parses one calendar date in the only accepted shape.
//
// time.Parse rejects a day the month does not have (2026-02-31), which is the
// part the schema's GLOB cannot check.
func parseExceptionDate(value string) (time.Time, error) {
	return time.Parse(exceptionDateLayout, value)
}

// validateWindow enforces the optional minute window.
func (e HoursException) validateWindow() error {
	wholeDay := e.StartMin == nil && e.EndMin == nil
	if wholeDay {
		if e.Kind == ExceptionExtra {
			return NewSemanticError(CodeInvalidHoursException, fmt.Sprintf(
				"una %s necesita hora de inicio y de fin: solo un %s puede cubrir el día completo.",
				ExceptionExtra.Label(), ExceptionBlock.Label()))
		}
		return nil
	}
	if e.StartMin == nil || e.EndMin == nil {
		return NewSemanticError(CodeInvalidHoursException, fmt.Sprintf(
			"la excepción debe declarar hora de inicio y de fin, o ninguna de las dos para que un %s cubra el día completo.",
			ExceptionBlock.Label()))
	}

	start, end := *e.StartMin, *e.EndMin
	if start < 0 || start >= MinutesPerDay {
		return NewSemanticError(CodeInvalidHoursException, fmt.Sprintf(
			"la hora de inicio de la excepción (%d minutos) debe estar entre 0 y %d.",
			start, MinutesPerDay-1))
	}
	if end > MinutesPerDay {
		return NewSemanticError(CodeInvalidHoursException, fmt.Sprintf(
			"la hora de fin de la excepción (%d minutos) no puede superar las 24:00 (%d).",
			end, MinutesPerDay))
	}
	if end <= start {
		return NewSemanticError(CodeInvalidHoursException, fmt.Sprintf(
			"la hora de fin de la excepción (%d minutos) debe ser posterior a la de inicio (%d).",
			end, start))
	}
	return nil
}

// EffectiveDuration resolves how long an appointment of this class lasts, in
// minutes (RF10: "Duración del agendamiento").
//
// The rule, verbatim from the PRD: the item's duration_min OVERRIDES the class
// when it is set ("el ítem manda si está cargado; sin él, manda la clase"), and
// the class default comes from the business profile
// (service_min/onsite_min/delivery_min). So:
//
//   - itemDurationMin set → it is the duration, whatever the class says;
//   - itemDurationMin nil → classMinutes[kind];
//   - no class default (missing key, or a non-positive value) → rejection: an
//     appointment of a class the business never sized must not silently last zero
//     minutes.
//
// Every accepted duration is 1..MaxBookingDurationMin, on both paths: an item
// claiming a two-day appointment is as unusable as a class default claiming one.
func EffectiveDuration(kind BookingKind, classMinutes map[BookingKind]int, itemDurationMin *int) (int, error) {
	if !kind.Valid() {
		return 0, NewSemanticError(CodeInvalidBookingKind, fmt.Sprintf(
			"la clase de la reserva %q no es válida: usá %q, %q o %q.",
			string(kind), KindService, KindOnsite, KindDelivery))
	}

	if itemDurationMin != nil {
		if err := validateDuration("la duración del ítem", *itemDurationMin); err != nil {
			return 0, err
		}
		return *itemDurationMin, nil
	}

	minutes, configured := classMinutes[kind]
	if !configured || minutes <= 0 {
		return 0, NewSemanticError(CodeBookingDurationNotConfigured, fmt.Sprintf(
			"el negocio no configuró la duración de los turnos de %s. Configurala antes de agendar.",
			kind.Label()))
	}
	if err := validateDuration("la duración configurada", minutes); err != nil {
		return 0, err
	}
	return minutes, nil
}

// validateDuration enforces the 1..MaxBookingDurationMin range of one duration.
// The what argument names the source (the item or the configured class) so the
// rejection tells the Owner which of the two places to fix.
func validateDuration(what string, minutes int) error {
	if minutes < 1 {
		return NewSemanticError(CodeInvalidBookingDuration, fmt.Sprintf(
			"%s debe ser mayor que cero minutos.", what))
	}
	if minutes > MaxBookingDurationMin {
		return NewSemanticError(CodeInvalidBookingDuration, fmt.Sprintf(
			"%s supera el máximo de %d minutos (un día).", what, MaxBookingDurationMin))
	}
	return nil
}
