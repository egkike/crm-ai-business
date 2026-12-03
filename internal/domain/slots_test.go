package domain

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	// The DST case needs a real zone with a real transition. The embedded copy of
	// the IANA database keeps that test independent of whether the host or the CI
	// image ships /usr/share/zoneinfo.
	_ "time/tzdata"
)

// This file pins the slot calculation of RF10 (T2): the pure arithmetic behind
// "slots disponibles se calculan contra duración, horarios, excepciones, buffer y
// reservas activas", with
//
//	disponible del día = horario semanal ∪ ventanas extra − bloqueos
//
// and the block winning on overlap.
//
// Every fixture is named for the rule it protects, so a failure says which clause
// of RF10 broke instead of "the slice differed". The expectations are written as
// the LOCAL wall-clock slot of a business day in a fixed UTC-3 zone (Argentina has
// no DST), converted to the canonical stored instant by the slotAt helper: reading
// the table should feel like reading the business's calendar, while the assertion
// is on the exact canonical text the product stores.

// slotsZone is the business timezone of every fixture except the DST case: UTC-3,
// fixed so the expectations never depend on the host's tzdata.
var slotsZone = time.FixedZone("UTC-3", -3*60*60)

// slotAt names the canonical instant of one local fixture time in slotsZone, in
// December 2026 (2026-12-01 is a Tuesday). The conversion is the only arithmetic
// the expectations share with the implementation.
func slotAt(day, hour, minute int) string {
	return time.Date(2026, time.December, day, hour, minute, 0, 0, slotsZone).
		UTC().Format(InstantLayout)
}

// localDay is the local midnight that opens the day of the fixture month.
func localDay(day int) time.Time {
	return time.Date(2026, time.December, day, 0, 0, 0, 0, slotsZone)
}

// dayQuery is the base query of the table: one whole local day, the 30-minute
// service duration of RF10's first criterion, no buffer, no bookings, no
// availability. Each row adds only what its rule needs.
func dayQuery(day int) SlotQuery {
	return SlotQuery{
		DurationMin: 30,
		From:        localDay(day),
		To:          localDay(day).AddDate(0, 0, 1),
		Location:    slotsZone,
	}
}

// weekly is one opening window of the weekly schedule.
func weekly(weekday, startMin, endMin int) ScheduleEntry {
	return ScheduleEntry{Weekday: weekday, StartMin: startMin, EndMin: endMin}
}

// block and extra are the two directions of hours_exceptions, on one date, with
// the optional minute window (nil minutes = the whole day, blocks only).
func block(day, startMin, endMin int) HoursException {
	return HoursException{
		AccountID: "00000000-0000-4000-8000-000000000003",
		Kind:      ExceptionBlock,
		StartDate: dayDate(day),
		EndDate:   dayDate(day),
		StartMin:  minutes(startMin),
		EndMin:    minutes(endMin),
	}
}

func blockWholeDay(day int) HoursException {
	return HoursException{
		AccountID: "00000000-0000-4000-8000-000000000003",
		Kind:      ExceptionBlock,
		StartDate: dayDate(day),
		EndDate:   dayDate(day),
	}
}

func extra(day, startMin, endMin int) HoursException {
	return HoursException{
		AccountID: "00000000-0000-4000-8000-000000000003",
		Kind:      ExceptionExtra,
		StartDate: dayDate(day),
		EndDate:   dayDate(day),
		StartMin:  minutes(startMin),
		EndMin:    minutes(endMin),
	}
}

// dayDate formats the fixture date in the only accepted exception date shape.
func dayDate(day int) string {
	return time.Date(2026, time.December, day, 0, 0, 0, 0, time.UTC).Format(exceptionDateLayout)
}

// active is one booking of the fixture day, in the canonical stored form, in the
// state the no-overbooking rule cares about.
func active(day, startHour, startMin, endHour, endMin int) Booking {
	return Booking{
		State:    BookingStateActive,
		StartsAt: slotAt(day, startHour, startMin),
		EndsAt:   slotAt(day, endHour, endMin),
	}
}

func TestAvailableSlotsEdgeCases(t *testing.T) {
	cases := []struct {
		// name is the rule the row protects.
		name string
		// build returns the query of the row.
		build func() SlotQuery
		// want is the exact list of available start instants, ascending.
		want []string
	}{
		{
			// A bookable staff member with no weekly entry that day is not
			// available: the calculation fails closed instead of inventing hours.
			name: "día sin horario semanal no ofrece ningún slot",
			build: func() SlotQuery {
				return dayQuery(1)
			},
			want: nil,
		},
		{
			// RF10's first acceptance criterion, verbatim: horario 9–13,
			// service_min=30 y una reserva existente 10–10:30 ⇒ 10:00 no aparece
			// y 10:30 sí.
			name: "una reserva en el medio deja 10:00 fuera y 10:30 disponible",
			build: func() SlotQuery {
				query := dayQuery(1)
				query.Schedule = []ScheduleEntry{weekly(2, 9*60, 13*60)}
				query.Bookings = []Booking{active(1, 10, 0, 10, 30)}
				return query
			},
			// 10:00 está ocupado; 10:30 vuelve a estar libre (la reserva termina
			// justo ahí y las ventanas son semiabiertas).
			want: []string{
				slotAt(1, 9, 0), slotAt(1, 9, 30), slotAt(1, 10, 30),
				slotAt(1, 11, 0), slotAt(1, 11, 30),
				slotAt(1, 12, 0), slotAt(1, 12, 30),
			},
		},
		{
			// RF10's second criterion: the buffer widens what the slot calculation
			// offers, so a booking that ends at 10:00 with buffer_min=30 makes the
			// 10:00 slot unavailable and the first offered slot 10:30.
			name: "el buffer de 30 tras una reserva hasta las 10:00 empuja el primer slot a las 10:30",
			build: func() SlotQuery {
				query := dayQuery(1)
				query.Schedule = []ScheduleEntry{weekly(2, 9*60, 13*60)}
				query.BufferMin = 30
				query.Bookings = []Booking{active(1, 9, 0, 10, 0)}
				return query
			},
			want: []string{
				slotAt(1, 10, 30), slotAt(1, 11, 0), slotAt(1, 11, 30),
				slotAt(1, 12, 0), slotAt(1, 12, 30),
			},
		},
		{
			// The buffer inflates the booking on BOTH ends, so it also protects the
			// appointment that comes before: with buffer 20 a booking starting at
			// 13:00 closes the slots that would end after 12:40.
			name: "el buffer también aplica antes de una reserva",
			build: func() SlotQuery {
				query := dayQuery(1)
				query.Schedule = []ScheduleEntry{weekly(2, 11*60, 13*60)}
				query.BufferMin = 20
				query.Bookings = []Booking{active(1, 13, 0, 14, 0)}
				return query
			},
			want: []string{
				slotAt(1, 11, 0), slotAt(1, 11, 30), slotAt(1, 12, 0),
			},
		},
		{
			// "el buffer se come el primer slot": with buffer 20 and a booking ending
			// at 9:10, the 9:00 slot is gone and 9:30 is the first one that fits.
			name: "el buffer se come el primer slot de la jornada",
			build: func() SlotQuery {
				query := dayQuery(1)
				query.Schedule = []ScheduleEntry{weekly(2, 9*60, 11*60)}
				query.BufferMin = 20
				query.Bookings = []Booking{active(1, 8, 0, 9, 10)}
				return query
			},
			want: []string{
				slotAt(1, 9, 30), slotAt(1, 10, 0), slotAt(1, 10, 30),
			},
		},
		{
			// A block subtracts from the day's availability, and the surviving
			// fragments each restart the duration grid at their own start.
			name: "un bloqueo parte una jornada larga en dos fragmentos",
			build: func() SlotQuery {
				query := dayQuery(1)
				query.Schedule = []ScheduleEntry{weekly(2, 9*60, 13*60)}
				query.Exceptions = []HoursException{block(1, 10*60+30, 11*60+30)}
				return query
			},
			want: []string{
				slotAt(1, 9, 0), slotAt(1, 9, 30), slotAt(1, 10, 0),
				slotAt(1, 11, 30), slotAt(1, 12, 0), slotAt(1, 12, 30),
			},
		},
		{
			// RF10's fourth criterion, the "sábado 10–14" case: the weekly schedule
			// does not cover Saturday, an extra window opens it and nothing outside
			// that window is offered.
			name: "una ventana extra abre el sábado 10–14 sin horario semanal",
			build: func() SlotQuery {
				query := dayQuery(5)
				query.DurationMin = 60
				query.Schedule = []ScheduleEntry{weekly(1, 9*60, 13*60)}
				query.Exceptions = []HoursException{extra(5, 10*60, 14*60)}
				return query
			},
			want: []string{
				slotAt(5, 10, 0), slotAt(5, 11, 0), slotAt(5, 12, 0), slotAt(5, 13, 0),
			},
		},
		{
			// "una ventana extra solapada con un bloqueo no ofrece slots": the block
			// covers the whole extra, and the block wins.
			name: "una ventana extra totalmente cubierta por un bloqueo no ofrece nada",
			build: func() SlotQuery {
				query := dayQuery(5)
				query.DurationMin = 60
				query.Exceptions = []HoursException{
					extra(5, 10*60, 14*60),
					block(5, 9*60, 15*60),
				}
				return query
			},
			want: nil,
		},
		{
			// Partial overlap: only the fragment the block leaves alive offers
			// slots, and the block's edge is not a slot boundary of its own.
			name: "una ventana extra parcialmente bloqueada sólo ofrece el fragmento que sobrevive",
			build: func() SlotQuery {
				query := dayQuery(5)
				query.DurationMin = 60
				query.Exceptions = []HoursException{
					extra(5, 10*60, 14*60),
					block(5, 12*60, 15*60),
				}
				return query
			},
			want: []string{slotAt(5, 10, 0), slotAt(5, 11, 0)},
		},
		{
			// A block with no window closes the whole day (vacaciones, feriado).
			name: "un bloqueo sin ventana cierra el día completo",
			build: func() SlotQuery {
				query := dayQuery(1)
				query.Schedule = []ScheduleEntry{weekly(2, 9*60, 13*60)}
				query.Exceptions = []HoursException{blockWholeDay(1)}
				return query
			},
			want: nil,
		},
		{
			// A booking that started before the requested window still occupies its
			// part of it: the caller's window is a view, not a reset.
			name: "una reserva que empieza antes de la ventana pedida y termina dentro bloquea su parte",
			build: func() SlotQuery {
				query := dayQuery(1)
				query.From = time.Date(2026, time.December, 1, 10, 0, 0, 0, slotsZone)
				query.Schedule = []ScheduleEntry{weekly(2, 9*60, 13*60)}
				query.Bookings = []Booking{active(1, 9, 30, 10, 45)}
				return query
			},
			want: []string{
				slotAt(1, 11, 0), slotAt(1, 11, 30), slotAt(1, 12, 0), slotAt(1, 12, 30),
			},
		},
		{
			// A booking overlapping a block edge must not resurrect the slot the
			// block freed: the two constraints are independent.
			name: "una reserva que solapa el borde de un bloqueo no revive el slot liberado",
			build: func() SlotQuery {
				query := dayQuery(1)
				query.Schedule = []ScheduleEntry{weekly(2, 9*60, 13*60)}
				query.Exceptions = []HoursException{block(1, 10*60+30, 12*60)}
				query.Bookings = []Booking{active(1, 10, 0, 11, 0)}
				return query
			},
			want: []string{
				slotAt(1, 9, 0), slotAt(1, 9, 30),
				slotAt(1, 12, 0), slotAt(1, 12, 30),
			},
		},
		{
			// Only an ACTIVE booking occupies its window: a cancelled booking frees
			// the slot (RF10 criterion) and a rescheduled row is history.
			name: "una reserva cancelada o reprogramada no bloquea su franja",
			build: func() SlotQuery {
				query := dayQuery(1)
				query.Schedule = []ScheduleEntry{weekly(2, 9*60, 10*60)}
				cancelled := active(1, 9, 0, 9, 30)
				cancelled.State = BookingStateCancelled
				rescheduled := active(1, 9, 30, 10, 0)
				rescheduled.State = BookingStateRescheduled
				query.Bookings = []Booking{cancelled, rescheduled}
				return query
			},
			want: []string{slotAt(1, 9, 0), slotAt(1, 9, 30)},
		},
		{
			// The exception date range is inclusive on both ends, so one extra row
			// opens every day it covers — a weekend special is one row, not two.
			name: "una ventana extra que cubre dos fechas abre los dos días",
			build: func() SlotQuery {
				query := SlotQuery{
					DurationMin: 60,
					From:        localDay(5),
					To:          localDay(7),
					Location:    slotsZone,
					Exceptions: []HoursException{{
						AccountID: "00000000-0000-4000-8000-000000000003",
						Kind:      ExceptionExtra,
						StartDate: dayDate(5),
						EndDate:   dayDate(6),
						StartMin:  minutes(10 * 60),
						EndMin:    minutes(12 * 60),
					}},
				}
				return query
			},
			want: []string{
				slotAt(5, 10, 0), slotAt(5, 11, 0),
				slotAt(6, 10, 0), slotAt(6, 11, 0),
			},
		},
		{
			// The window's end is exclusive, but the APPOINTMENT may end exactly
			// there: the last offered slot is the one that finishes at To.
			name: "un slot que termina justo en el fin de la ventana se ofrece",
			build: func() SlotQuery {
				query := dayQuery(1)
				query.DurationMin = 60
				query.From = time.Date(2026, time.December, 1, 10, 0, 0, 0, slotsZone)
				query.To = time.Date(2026, time.December, 1, 11, 0, 0, 0, slotsZone)
				query.Schedule = []ScheduleEntry{weekly(2, 9*60, 13*60)}
				return query
			},
			want: []string{slotAt(1, 10, 0)},
		},
		{
			// The duration grid is anchored at the START OF THE AVAILABILITY, not at
			// the requested from: two callers asking overlapping windows see the
			// same slots. The last slot must also END inside the requested window.
			name: "la grilla arranca en la disponibilidad y el slot entero debe caer en la ventana pedida",
			build: func() SlotQuery {
				query := dayQuery(1)
				query.From = time.Date(2026, time.December, 1, 10, 10, 0, 0, slotsZone)
				query.To = time.Date(2026, time.December, 1, 12, 15, 0, 0, slotsZone)
				query.Schedule = []ScheduleEntry{weekly(2, 9*60, 13*60)}
				return query
			},
			want: []string{slotAt(1, 10, 30), slotAt(1, 11, 0), slotAt(1, 11, 30)},
		},
		{
			// Several days in one range: every day is computed with its own weekday
			// availability and the result stays ascending across midnight.
			name: "un rango de varios días usa el horario semanal de cada día",
			build: func() SlotQuery {
				query := SlotQuery{
					DurationMin: 60,
					From:        localDay(6),
					To:          localDay(9),
					Location:    slotsZone,
					Schedule:    []ScheduleEntry{weekly(1, 9*60, 10*60), weekly(2, 9*60, 10*60)},
				}
				return query
			},
			want: []string{slotAt(7, 9, 0), slotAt(8, 9, 0)},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := AvailableSlots(tc.build())
			if err != nil {
				t.Fatalf("cálculo rechazado: %v", err)
			}
			// "Sin disponibilidad" is an empty answer, never a failure: both the
			// nil slice and the empty slice mean the same thing.
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("slots = %v, se esperaba %v", got, tc.want)
			}
		})
	}
}

func TestAvailableSlotsOnDSTSpringForwardDay(t *testing.T) {
	// America/New_York, 2026-03-08: at 02:00 the clocks jump to 03:00, so that
	// wall time does not exist and the local day lasts 23 hours. The window is
	// declared in wall-clock minutes (01:00–05:00 of a SUNDAY), which is THREE real
	// hours that day: six 30-minute slots, and the 02:00 wall time never appears
	// because there is no such instant.
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("no se pudo cargar la zona del caso DST: %v", err)
	}

	query := SlotQuery{
		Schedule:    []ScheduleEntry{weekly(WeekdaySunday, 60, 5*60)},
		DurationMin: 30,
		From:        time.Date(2026, time.March, 8, 0, 0, 0, 0, loc),
		To:          time.Date(2026, time.March, 9, 0, 0, 0, 0, loc),
		Location:    loc,
	}

	got, err := AvailableSlots(query)
	if err != nil {
		t.Fatalf("cálculo rechazado en el día del cambio de hora: %v", err)
	}
	want := []string{
		"2026-03-08T06:00:00.000Z", // 01:00 EST
		"2026-03-08T06:30:00.000Z", // 01:30 EST
		"2026-03-08T07:00:00.000Z", // 03:00 EDT: las 02:00 no existen
		"2026-03-08T07:30:00.000Z", // 03:30 EDT
		"2026-03-08T08:00:00.000Z", // 04:00 EDT
		"2026-03-08T08:30:00.000Z", // 04:30 EDT, termina a las 05:00 EDT
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("slots del día DST = %v, se esperaba %v", got, want)
	}
}

func TestAvailableSlotsRejects(t *testing.T) {
	t.Run("duración cero o negativa", func(t *testing.T) {
		for _, duration := range []int{0, -30} {
			query := dayQuery(1)
			query.DurationMin = duration
			got, err := AvailableSlots(query)
			if err == nil {
				t.Fatalf("duración %d aceptada con slots %v", duration, got)
			}
			rejectCode(t, err, CodeInvalidBookingDuration)
		}
	})

	t.Run("duración mayor a un día", func(t *testing.T) {
		query := dayQuery(1)
		query.DurationMin = MinutesPerDay + 1
		_, err := AvailableSlots(query)
		rejectCode(t, err, CodeInvalidBookingDuration)
	})

	t.Run("buffer negativo", func(t *testing.T) {
		query := dayQuery(1)
		query.BufferMin = -1
		_, err := AvailableSlots(query)
		rejectCode(t, err, CodeInvalidSlotQuery)
	})

	t.Run("zona horaria ausente", func(t *testing.T) {
		query := dayQuery(1)
		query.Location = nil
		_, err := AvailableSlots(query)
		rejectCode(t, err, CodeInvalidSlotQuery)
	})

	t.Run("rango vacío o invertido", func(t *testing.T) {
		for _, to := range []time.Time{localDay(1), localDay(1).Add(-time.Hour)} {
			query := dayQuery(1)
			query.To = to
			_, err := AvailableSlots(query)
			rejectCode(t, err, CodeInvalidSlotQuery)
		}
	})

	t.Run("una reserva activa con un instante ilegible", func(t *testing.T) {
		query := dayQuery(1)
		query.Schedule = []ScheduleEntry{weekly(2, 9*60, 13*60)}
		booking := active(1, 10, 0, 10, 30)
		booking.StartsAt = "mañana"
		query.Bookings = []Booking{booking}
		_, err := AvailableSlots(query)
		rejectCode(t, err, CodeInvalidSlotQuery)
	})
}

func TestAvailableSlotsAcceptsTolerantBookingInstants(t *testing.T) {
	// A stored row is canonical, but the reader tolerates the shapes
	// NormalizeInstant accepts: an offset-form booking of the same moment blocks
	// exactly the same slot, so tolerance at the boundary never invent a second
	// spelling of the same appointment.
	query := dayQuery(1)
	query.Schedule = []ScheduleEntry{weekly(2, 9*60, 13*60)}
	booking := active(1, 10, 0, 10, 30)
	booking.StartsAt = "2026-12-01T13:00:00+01:00" // 12:00Z = 09:00 local
	booking.EndsAt = "2026-12-01T09:30:00-04:00"   // 13:30Z = 10:30 local
	query.Bookings = []Booking{booking}

	got, err := AvailableSlots(query)
	if err != nil {
		t.Fatalf("cálculo rechazado: %v", err)
	}
	want := []string{
		slotAt(1, 10, 30), slotAt(1, 11, 0), slotAt(1, 11, 30),
		slotAt(1, 12, 0), slotAt(1, 12, 30),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("slots = %v, se esperaba %v", got, want)
	}
}

func TestAvailableSlotsUsesTheGivenTimezone(t *testing.T) {
	// The same local window in another zone is another instant: Location is what
	// turns wall-clock minutes into time, so it must reach the arithmetic instead of
	// being silently replaced by the UTC day.
	utcQuery := dayQuery(1)
	utcQuery.From = time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	utcQuery.To = time.Date(2026, time.December, 2, 0, 0, 0, 0, time.UTC)
	utcQuery.Location = time.UTC
	utcQuery.DurationMin = 60
	utcQuery.Schedule = []ScheduleEntry{weekly(2, 9*60, 10*60)}

	got, err := AvailableSlots(utcQuery)
	if err != nil {
		t.Fatalf("cálculo rechazado: %v", err)
	}
	want := []string{"2026-12-01T09:00:00.000Z"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("slots en UTC = %v, se esperaba %v (en UTC-3 los mismos minutos caen 3 horas más tarde)", got, want)
	}
}

func TestAvailableSlotsEmitsCanonicalInstants(t *testing.T) {
	// Every produced start is the canonical stored form and ascending: the slot
	// list is what a caller stores or shows, so it must not need normalizing.
	query := dayQuery(1)
	query.Schedule = []ScheduleEntry{weekly(2, 9*60, 13*60)}
	got, err := AvailableSlots(query)
	if err != nil {
		t.Fatalf("cálculo rechazado: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("se esperaban slots para un día con horario")
	}
	for i, value := range got {
		if !IsCanonicalInstant(value) {
			t.Fatalf("slot %q no está en la forma canónica %q", value, InstantLayout)
		}
		if i > 0 && got[i-1] >= value {
			t.Fatalf("los slots no están en orden ascendente: %q antes de %q", got[i-1], value)
		}
	}
}

// TestAvailableSlotsOnDSTFallBackDay pins the OTHER transition of the calendar
// (T5 rider 1, odd/tasks/bookings.md L10): the day the clocks fall back, where one
// wall-clock hour happens TWICE.
//
// America/New_York, 2026-11-01: at 02:00 EDT the clocks go back to 01:00 EST, so the
// local day lasts 25 hours and 01:00–02:00 is lived twice. The window is declared in
// wall-clock minutes (01:00–05:00 of a SUNDAY), which is FIVE real hours: both
// occurrences of the repeated hour are offered — they are two different instants a
// caller may book — and the answer is still strictly ascending with no duplicate
// instant. A wall-clock-arithmetic bug would emit the same canonical instant twice
// (or drop the second occurrence), which is what this test refuses.
func TestAvailableSlotsOnDSTFallBackDay(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("no se pudo cargar la zona del caso DST: %v", err)
	}

	query := SlotQuery{
		Schedule:    []ScheduleEntry{weekly(WeekdaySunday, 60, 5*60)},
		DurationMin: 30,
		From:        time.Date(2026, time.November, 1, 0, 0, 0, 0, loc),
		To:          time.Date(2026, time.November, 2, 0, 0, 0, 0, loc),
		Location:    loc,
	}

	got, err := AvailableSlots(query)
	if err != nil {
		t.Fatalf("cálculo rechazado en el día de la hora repetida: %v", err)
	}
	want := []string{
		"2026-11-01T05:00:00.000Z", // 01:00 EDT
		"2026-11-01T05:30:00.000Z", // 01:30 EDT
		"2026-11-01T06:00:00.000Z", // 01:00 EST: la hora repetida, otro instante
		"2026-11-01T06:30:00.000Z", // 01:30 EST
		"2026-11-01T07:00:00.000Z", // 02:00 EST
		"2026-11-01T07:30:00.000Z",
		"2026-11-01T08:00:00.000Z",
		"2026-11-01T08:30:00.000Z",
		"2026-11-01T09:00:00.000Z",
		"2026-11-01T09:30:00.000Z", // termina a las 05:00 EST
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("slots del día de la hora repetida = %v, se esperaba %v (ambas ocurrencias, ascendente y sin duplicados)", got, want)
	}
}

// TestValidateBufferMin pins the save-time guard of RF10's buffer (T5): the schema
// accepts 0..1440, and a buffer near that ceiling makes a whole day unreachable
// because every appointment is inflated by the buffer on both ends.
//
// The rule is the narrowest one that keeps the day usable: a slot of the SHORTEST
// configured appointment must still fit in the widest possible day, so
// 2·buffer + shortest <= 1440. With service_min=30 the ceiling is 705 minutes.
// "No configured class" is not a licence to accept everything: the shortest
// appointment that could exist is one minute, so the ceiling becomes 719.
func TestValidateBufferMin(t *testing.T) {
	cases := []struct {
		name       string
		buffer     int
		shortest   int
		wantCode   ErrorCode
		wantErrTxt string
	}{
		{name: "sin buffer", buffer: 0, shortest: 30},
		{name: "un buffer razonable", buffer: 15, shortest: 30},
		{name: "justo en el máximo del día para turnos de 30", buffer: 705, shortest: 30},
		{name: "un minuto de más para turnos de 30", buffer: 706, shortest: 30, wantCode: CodeInvalidBufferMin,
			wantErrTxt: "el máximo es 705 minutos."},
		{name: "el máximo del schema deja el día inalcanzable", buffer: MinutesPerDay, shortest: 30, wantCode: CodeInvalidBufferMin,
			wantErrTxt: "el máximo es 705 minutos."},
		{name: "sin clases configuradas el tope es el turno mínimo", buffer: 719, shortest: 0},
		{name: "sin clases configuradas un día entero de buffer se rechaza", buffer: MinutesPerDay, shortest: 0,
			wantCode: CodeInvalidBufferMin, wantErrTxt: "el máximo es 719 minutos."},
		{name: "un buffer negativo", buffer: -1, shortest: 30, wantCode: CodeInvalidBufferMin,
			wantErrTxt: "debe estar entre 0 y 1440."},
		{name: "un buffer fuera del rango del schema", buffer: MinutesPerDay + 1, shortest: 30, wantCode: CodeInvalidBufferMin,
			wantErrTxt: "debe estar entre 0 y 1440."},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBufferMin(tc.buffer, tc.shortest)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("ValidateBufferMin(%d, %d) = %v, se esperaba aceptado", tc.buffer, tc.shortest, err)
				}
				return
			}
			rejectCode(t, err, tc.wantCode)
			var semantic *SemanticError
			if !errors.As(err, &semantic) {
				t.Fatalf("se esperaba *SemanticError, obtuve %T", err)
			}
			if !strings.Contains(semantic.Message(), tc.wantErrTxt) {
				t.Fatalf("mensaje = %q, debía contener %q", semantic.Message(), tc.wantErrTxt)
			}
		})
	}
}
