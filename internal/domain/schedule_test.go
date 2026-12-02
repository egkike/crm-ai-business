package domain

import (
	"strings"
	"testing"
)

// This file pins the RF10 availability facts the slot arithmetic of T2 consumes:
// one weekly entry per opening window, exceptions in both directions
// (bloqueos and ventanas extra), and the effective duration rule — the item's
// duration overrides its appointment class when it is set, otherwise the class
// default the business configured applies, and a class with no default is a
// rejection (a booking never silently lasts zero minutes).

// minutes is a pointer helper for the optional exception window.
func minutes(v int) *int { return &v }

// TestDurationBoundsAreOneDay pins the single source of the "one day, in
// minutes" bound (advisory R2-001 of the T1 review): the duration of a booking and
// the minute windows of a schedule are the SAME 1440 the schema's CHECKs pin, so
// the Go constant and the DDL cannot drift apart without this test failing. A
// refactor that reintroduces a second literal fails here even though both values
// happen to agree today.
func TestDurationBoundsAreOneDay(t *testing.T) {
	if MinutesPerDay != 1440 {
		t.Fatalf("MinutesPerDay = %d, el schema fija 1440 en sus CHECKs", MinutesPerDay)
	}
	if MaxBookingDurationMin != MinutesPerDay {
		t.Fatalf("MaxBookingDurationMin = %d debe ser la misma cota que MinutesPerDay = %d",
			MaxBookingDurationMin, MinutesPerDay)
	}
	// The rejection of the duration rule speaks in the same unit the DDL pins.
	err := validateDuration("la duración de prueba", MinutesPerDay+1)
	rejectCode(t, err, CodeInvalidBookingDuration)
}

// classMinutes is the configured default of every appointment class, as the
// profile store returns it.
func classMinutes() map[BookingKind]int {
	return map[BookingKind]int{
		KindService:  30,
		KindOnsite:   90,
		KindDelivery: 45,
	}
}

func TestScheduleEntryValidate(t *testing.T) {
	t.Run("horario de lunes 9-13 es aceptado", func(t *testing.T) {
		entry := ScheduleEntry{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60}
		if err := entry.Validate(); err != nil {
			t.Fatalf("horario válido rechazado: %v", err)
		}
	})

	t.Run("los límites de la semana y del día son válidos", func(t *testing.T) {
		for _, entry := range []ScheduleEntry{
			{Weekday: WeekdaySunday, StartMin: 0, EndMin: 1440},
			{Weekday: WeekdaySaturday, StartMin: 1439, EndMin: 1440},
			{Weekday: 3, StartMin: 0, EndMin: 1},
		} {
			if err := entry.Validate(); err != nil {
				t.Fatalf("horario límite %+v rechazado: %v", entry, err)
			}
		}
	})

	t.Run("weekday fuera de domingo-sábado es rechazado", func(t *testing.T) {
		for _, weekday := range []int{-1, 7, 42} {
			entry := ScheduleEntry{Weekday: weekday, StartMin: 540, EndMin: 780}
			rejectCode(t, entry.Validate(), CodeInvalidSchedule)
		}
	})

	t.Run("inicio fuera del día es rechazado", func(t *testing.T) {
		for _, start := range []int{-1, 1440, 2000} {
			entry := ScheduleEntry{Weekday: 1, StartMin: start, EndMin: 1440}
			rejectCode(t, entry.Validate(), CodeInvalidSchedule)
		}
	})

	t.Run("fin igual al inicio es rechazado", func(t *testing.T) {
		entry := ScheduleEntry{Weekday: 1, StartMin: 540, EndMin: 540}
		rejectCode(t, entry.Validate(), CodeInvalidSchedule)
	})

	t.Run("fin anterior al inicio es rechazado", func(t *testing.T) {
		entry := ScheduleEntry{Weekday: 1, StartMin: 780, EndMin: 540}
		rejectCode(t, entry.Validate(), CodeInvalidSchedule)
	})

	t.Run("fin de más de un día es rechazado", func(t *testing.T) {
		entry := ScheduleEntry{Weekday: 1, StartMin: 0, EndMin: 1441}
		rejectCode(t, entry.Validate(), CodeInvalidSchedule)
	})

	t.Run("el mensaje nombra el día en español", func(t *testing.T) {
		entry := ScheduleEntry{Weekday: 7, StartMin: 0, EndMin: 60}
		err := entry.Validate()
		if err == nil || !strings.Contains(err.Error(), "domingo") || !strings.Contains(err.Error(), "sábado") {
			t.Fatalf("el rechazo debe explicar la numeración 0=domingo a 6=sábado, obtuve %v", err)
		}
	})
}

func TestHoursExceptionValidate(t *testing.T) {
	t.Run("bloqueo de día completo es aceptado", func(t *testing.T) {
		exception := HoursException{
			AccountID: "00000000-0000-4000-8000-000000000003",
			Kind:      ExceptionBlock,
			StartDate: "2026-12-25",
			EndDate:   "2026-12-25",
		}
		if err := exception.Validate(); err != nil {
			t.Fatalf("bloqueo de día completo rechazado: %v", err)
		}
	})

	t.Run("bloqueo de un rango de días con horario es aceptado", func(t *testing.T) {
		exception := HoursException{
			AccountID: "00000000-0000-4000-8000-000000000003",
			Kind:      ExceptionBlock,
			StartDate: "2026-12-24",
			EndDate:   "2026-12-31",
			StartMin:  minutes(9 * 60),
			EndMin:    minutes(13 * 60),
		}
		if err := exception.Validate(); err != nil {
			t.Fatalf("bloqueo con horario rechazado: %v", err)
		}
	})

	t.Run("ventana extra con horario es aceptada", func(t *testing.T) {
		exception := HoursException{
			AccountID: "00000000-0000-4000-8000-000000000003",
			Kind:      ExceptionExtra,
			StartDate: "2026-12-05",
			EndDate:   "2026-12-05",
			StartMin:  minutes(10 * 60),
			EndMin:    minutes(14 * 60),
		}
		if err := exception.Validate(); err != nil {
			t.Fatalf("ventana extra rechazada: %v", err)
		}
	})

	t.Run("kind fuera de bloqueo/extra es rechazado", func(t *testing.T) {
		exception := HoursException{AccountID: "cuenta", Kind: "feriado", StartDate: "2026-12-25", EndDate: "2026-12-25"}
		rejectCode(t, exception.Validate(), CodeInvalidHoursException)
	})

	t.Run("cuenta vacía es rechazada", func(t *testing.T) {
		exception := HoursException{Kind: ExceptionBlock, StartDate: "2026-12-25", EndDate: "2026-12-25"}
		rejectCode(t, exception.Validate(), CodeInvalidHoursException)
	})

	t.Run("fecha vacía o con forma inválida es rechazada", func(t *testing.T) {
		for _, value := range []string{"", "2026-1-5", "05/01/2026", "2026-01-05T00:00:00Z", "mañana"} {
			exception := HoursException{
				AccountID: "cuenta", Kind: ExceptionBlock, StartDate: value, EndDate: "2026-12-25",
			}
			rejectCode(t, exception.Validate(), CodeInvalidHoursException)
		}
	})

	t.Run("fecha de calendario imposible es rechazada", func(t *testing.T) {
		for _, value := range []string{"2026-02-31", "2026-13-01", "2026-00-10"} {
			exception := HoursException{
				AccountID: "cuenta", Kind: ExceptionBlock, StartDate: value, EndDate: value,
			}
			rejectCode(t, exception.Validate(), CodeInvalidHoursException)
		}
	})

	t.Run("fin anterior al inicio del rango es rechazado", func(t *testing.T) {
		exception := HoursException{
			AccountID: "cuenta", Kind: ExceptionBlock, StartDate: "2026-12-10", EndDate: "2026-12-09",
		}
		rejectCode(t, exception.Validate(), CodeInvalidHoursException)
	})

	t.Run("ventana extra de día completo es rechazada", func(t *testing.T) {
		exception := HoursException{
			AccountID: "cuenta", Kind: ExceptionExtra, StartDate: "2026-12-05", EndDate: "2026-12-05",
		}
		rejectCode(t, exception.Validate(), CodeInvalidHoursException)
	})

	t.Run("bloqueo con una sola de las dos horas es rechazado", func(t *testing.T) {
		exception := HoursException{
			AccountID: "cuenta", Kind: ExceptionBlock, StartDate: "2026-12-05", EndDate: "2026-12-05",
			StartMin: minutes(600),
		}
		rejectCode(t, exception.Validate(), CodeInvalidHoursException)
	})

	t.Run("rango de minutos inválido es rechazado", func(t *testing.T) {
		cases := []struct{ start, end int }{
			{840, 840},
			{840, 600},
			{-1, 600},
			{600, 1441},
			{1440, 1440},
		}
		for _, tc := range cases {
			exception := HoursException{
				AccountID: "cuenta", Kind: ExceptionExtra, StartDate: "2026-12-05", EndDate: "2026-12-05",
				StartMin: minutes(tc.start), EndMin: minutes(tc.end),
			}
			rejectCode(t, exception.Validate(), CodeInvalidHoursException)
		}
	})

	t.Run("el mensaje de la ventana extra no ofrece el día completo", func(t *testing.T) {
		exception := HoursException{
			AccountID: "cuenta", Kind: ExceptionExtra, StartDate: "2026-12-05", EndDate: "2026-12-05",
		}
		err := exception.Validate()
		if err == nil || !strings.Contains(err.Error(), "bloqueo") {
			t.Fatalf("el rechazo debe explicar que solo un bloqueo cubre el día completo, obtuve %v", err)
		}
	})
}

func TestEffectiveDuration(t *testing.T) {
	t.Run("la duración del ítem sobrescribe la de su clase", func(t *testing.T) {
		got, err := EffectiveDuration(KindService, classMinutes(), minutes(45))
		if err != nil {
			t.Fatalf("duración efectiva con ítem: %v", err)
		}
		if got != 45 {
			t.Fatalf("duración efectiva = %d, se esperaba 45 (el ítem manda)", got)
		}
	})

	t.Run("sin duración en el ítem manda la clase", func(t *testing.T) {
		classes := classMinutes()
		for kind, want := range classes {
			got, err := EffectiveDuration(kind, classes, nil)
			if err != nil {
				t.Fatalf("duración efectiva de %q sin ítem: %v", kind, err)
			}
			if got != want {
				t.Fatalf("duración efectiva de %q = %d, se esperaba la clase %d", kind, got, want)
			}
		}
	})

	t.Run("la clase sin default es un error de dominio", func(t *testing.T) {
		classes := classMinutes()
		delete(classes, KindDelivery)
		rejectDuration(t, KindDelivery, classes, nil, CodeBookingDurationNotConfigured)
	})

	t.Run("un mapa vacío deja toda clase sin default", func(t *testing.T) {
		for _, kind := range []BookingKind{KindService, KindOnsite, KindDelivery} {
			rejectDuration(t, kind, map[BookingKind]int{}, nil, CodeBookingDurationNotConfigured)
		}
	})

	t.Run("un default de cero o negativo es un default ausente", func(t *testing.T) {
		for _, invalid := range []int{0, -30} {
			rejectDuration(t, KindService, map[BookingKind]int{KindService: invalid}, nil, CodeBookingDurationNotConfigured)
		}
	})

	t.Run("un default de más de un día es inválido", func(t *testing.T) {
		rejectDuration(t, KindService, map[BookingKind]int{KindService: 1441}, nil, CodeInvalidBookingDuration)
	})

	t.Run("una duración de ítem inválida es rechazada", func(t *testing.T) {
		for _, invalid := range []int{0, -45, 1441} {
			rejectDuration(t, KindService, classMinutes(), minutes(invalid), CodeInvalidBookingDuration)
		}
	})

	t.Run("los límites de un día son válidos", func(t *testing.T) {
		for _, valid := range []int{1, 1440} {
			got, err := EffectiveDuration(KindService, classMinutes(), minutes(valid))
			if err != nil {
				t.Fatalf("duración %d rechazada: %v", valid, err)
			}
			if got != valid {
				t.Fatalf("duración efectiva = %d, se esperaba %d", got, valid)
			}
		}
	})

	t.Run("clase desconocida es rechazada", func(t *testing.T) {
		rejectDuration(t, "visita", classMinutes(), minutes(30), CodeInvalidBookingKind)
	})

	t.Run("el mensaje de la clase sin configurar la nombra en español", func(t *testing.T) {
		_, err := EffectiveDuration(KindOnsite, map[BookingKind]int{}, nil)
		if err == nil || !strings.Contains(err.Error(), KindOnsite.Label()) {
			t.Fatalf("el rechazo debe nombrar la clase %q, obtuve %v", KindOnsite.Label(), err)
		}
	})
}

// rejectDuration asserts EffectiveDuration rejects the case with the exact
// machine-readable class, so a rejection of the right shape but the wrong rule
// cannot pass as the invariant under test.
func rejectDuration(t *testing.T, kind BookingKind, classes map[BookingKind]int, itemMin *int, want ErrorCode) {
	t.Helper()
	got, err := EffectiveDuration(kind, classes, itemMin)
	if err == nil {
		t.Fatalf("se esperaba un rechazo con código %q y la duración aceptada fue %d", want, got)
	}
	rejectCode(t, err, want)
}
