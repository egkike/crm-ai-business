package usecase_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file pins the administration of the bookable staff's availability (RF10, T5):
// the weekly schedule as one aggregate, the exceptions in both directions and the
// buffer that sits between appointments.
//
// # What these tests decide
//
// The entity rules are the domain's (ScheduleEntry.Validate, HoursException.Validate,
// domain.ValidateBufferMin) and the transaction is the adapter's. What is decided here,
// and nowhere else, is the ORCHESTRATION:
//
//   - who may administer a schedule at all (owner/admin, at both barriers; a staff
//     member editing its OWN hours is the explicit non-goal of this slice);
//   - that the WHOLE payload is validated before ANY write, so a rejected save leaves
//     the previous week, the previous exceptions and the previous buffer exactly as
//     they were — asserted by reading them back, not by trusting the call;
//   - that the stored order is canonical, so a re-read is deterministic;
//   - the save-time buffer guard, which is the one place the 0..1440 column bound is
//     narrowed to something a day can actually hold.
//
// The doubles below store what they are given and answer what they were asked, so a
// "wrote nothing" assertion is a fact about the data and not about a spy's good will.

// The identities of the schedule administration tests. They reuse the booking
// fixture's accounts so "the same staff member" means the same id across both files.
const (
	scheduleOwner  = ownerAccount
	scheduleAdmin  = "12121212-1212-4212-8212-000000000121"
	scheduleStaff  = anaStaff
	scheduleOther  = betoStaff
	unknownStaffID = "abababab-abab-4bab-8bab-00000000abab"
)

// scheduleAdminCaller builds a resolved caller for the administration tests.
func scheduleAdminCaller(id string, role auth.Role) auth.Caller {
	return auth.Caller{ID: id, Name: "Prueba", Role: role}
}

// --- doubles ---------------------------------------------------------------

// scheduleReplaceCall records one weekly write, so "no escribió nada" is observable.
type scheduleReplaceCall struct {
	accountID string
	entries   []domain.ScheduleEntry
}

// scheduleAdminSchedules is the domain.ScheduleStore double: it keeps the week and the
// exceptions per account, stores exactly what a write hands it and answers reads
// verbatim. It deliberately does NOT sort: the canonical order is the use case's job, so
// a double that pre-sorted would hide a missing sort.
type scheduleAdminSchedules struct {
	week       map[string][]domain.ScheduleEntry
	exceptions map[string][]domain.HoursException

	replaces    []scheduleReplaceCall
	saved       []domain.HoursException
	deleted     []string
	listWindows []domain.DateRange
}

func newScheduleAdminSchedules() *scheduleAdminSchedules {
	return &scheduleAdminSchedules{
		week:       map[string][]domain.ScheduleEntry{},
		exceptions: map[string][]domain.HoursException{},
	}
}

func (f *scheduleAdminSchedules) ListSchedule(_ context.Context, accountID string) ([]domain.ScheduleEntry, error) {
	return append([]domain.ScheduleEntry(nil), f.week[accountID]...), nil
}

func (f *scheduleAdminSchedules) ReplaceSchedule(_ context.Context, accountID string, entries []domain.ScheduleEntry) error {
	stored := append([]domain.ScheduleEntry(nil), entries...)
	f.replaces = append(f.replaces, scheduleReplaceCall{accountID: accountID, entries: stored})
	f.week[accountID] = stored
	return nil
}

func (f *scheduleAdminSchedules) ListExceptions(_ context.Context, accountID string, window domain.DateRange) ([]domain.HoursException, error) {
	f.listWindows = append(f.listWindows, window)
	rows := make([]domain.HoursException, 0, len(f.exceptions[accountID]))
	for _, exception := range f.exceptions[accountID] {
		if window.From != "" && exception.EndDate < window.From {
			continue
		}
		if window.To != "" && exception.StartDate > window.To {
			continue
		}
		rows = append(rows, exception)
	}
	return rows, nil
}

func (f *scheduleAdminSchedules) SaveException(_ context.Context, exception domain.HoursException) (domain.HoursException, error) {
	f.saved = append(f.saved, exception)
	f.exceptions[exception.AccountID] = append(f.exceptions[exception.AccountID], exception)
	return exception, nil
}

func (f *scheduleAdminSchedules) DeleteException(_ context.Context, accountID, id string) (bool, error) {
	f.deleted = append(f.deleted, id)
	rows := f.exceptions[accountID]
	for i, exception := range rows {
		if exception.ID == id {
			f.exceptions[accountID] = append(rows[:i:i], rows[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

// scheduleAdminStaff is the BookableStaffDirectory double: the bookable accounts and the
// buffer each one declares (the read half of the buffer rule). A key present with a nil value is the
// column's NULL — "no buffer configured" — and a key with a value is the explicit number, which is
// the distinction the use case's carrier has to keep (rider R3-staffschedule-buffer-lossy).
type scheduleAdminStaff struct {
	buffers map[string]*int
}

func newScheduleAdminStaff(accounts ...string) *scheduleAdminStaff {
	staff := &scheduleAdminStaff{buffers: map[string]*int{}}
	for _, accountID := range accounts {
		staff.buffers[accountID] = nil
	}
	return staff
}

func (f *scheduleAdminStaff) BookableStaff(_ context.Context, accountID string) (int, bool, bool, error) {
	declared, found := f.buffers[accountID]
	if declared == nil {
		return 0, false, found, nil
	}
	return *declared, true, found, nil
}

func (f *scheduleAdminStaff) BookableStaffOfArea(context.Context, string) ([]string, error) {
	return nil, nil
}

// scheduleAdminBuffers is the StaffBufferStore double: the write half of the buffer. It
// records the writes and applies them to the staff double, so a later read answers the
// stored value — which is what makes "el valor anterior sobrevive" a real assertion.
type scheduleAdminBuffers struct {
	staff   *scheduleAdminStaff
	week    *scheduleAdminSchedules
	written []int
}

// ReplaceWeekAndBuffer is the aggregate write the use case now performs: the fake keeps the
// same observable effects as the two calls it replaces (the buffer value, the week and the
// replace record), so the existing assertions still mean what they meant.
func (f *scheduleAdminBuffers) ReplaceWeekAndBuffer(_ context.Context, accountID string, entries []domain.ScheduleEntry, bufferMin *int) (bool, error) {
	if _, found := f.staff.buffers[accountID]; !found {
		return false, nil
	}
	if bufferMin != nil {
		f.written = append(f.written, *bufferMin)
		// A copy, not the caller's pointer: the fake stands in for the column, and a caller that
		// reused its int would otherwise rewrite stored history.
		stored := *bufferMin
		f.staff.buffers[accountID] = &stored
	}
	if f.week != nil {
		stored := append([]domain.ScheduleEntry(nil), entries...)
		f.week.replaces = append(f.week.replaces, scheduleReplaceCall{accountID: accountID, entries: stored})
		f.week.week[accountID] = stored
	}
	return true, nil
}

// scheduleFixture wires one fully configured administration use case.
type scheduleFixture struct {
	schedules *scheduleAdminSchedules
	staff     *scheduleAdminStaff
	profiles  *fakeProfiles
	buffers   *scheduleAdminBuffers
	uc        *usecase.ScheduleAdmin
}

func newScheduleFixture(t *testing.T) *scheduleFixture {
	t.Helper()

	fixture := &scheduleFixture{
		schedules: newScheduleAdminSchedules(),
		staff:     newScheduleAdminStaff(scheduleStaff, scheduleOther),
		// service_min=30 is RF10's first criterion: the shortest configured class is
		// what the buffer guard is measured against.
		profiles: &fakeProfiles{minutes: map[domain.BookingKind]int{
			domain.KindService:  30,
			domain.KindOnsite:   90,
			domain.KindDelivery: 45,
		}},
	}
	fixture.buffers = &scheduleAdminBuffers{staff: fixture.staff, week: fixture.schedules}

	uc, err := usecase.NewScheduleAdmin(usecase.ScheduleAdminDeps{
		Schedules: fixture.schedules,
		Staff:     fixture.staff,
		Profiles:  fixture.profiles,
		Calendar:  fixture.buffers,
	})
	if err != nil {
		t.Fatalf("NewScheduleAdmin() error inesperado: %v", err)
	}
	fixture.uc = uc
	return fixture
}

// owner is the caller of the happy paths.
func scheduleOwnerCaller() auth.Caller { return scheduleAdminCaller(scheduleOwner, auth.RoleOwner) }

// --- construction ----------------------------------------------------------

// TestNewScheduleAdminRejectsMissingDeps pins the fail-closed wiring: every port is
// required, so a hole fails at construction instead of per request.
func TestNewScheduleAdminRejectsMissingDeps(t *testing.T) {
	full := func() usecase.ScheduleAdminDeps {
		return usecase.ScheduleAdminDeps{
			Schedules: newScheduleAdminSchedules(),
			Staff:     newScheduleAdminStaff(),
			Profiles:  &fakeProfiles{},
			Calendar:  &scheduleAdminBuffers{staff: newScheduleAdminStaff()},
		}
	}

	cases := map[string]func(*usecase.ScheduleAdminDeps){
		"sin horarios":             func(deps *usecase.ScheduleAdminDeps) { deps.Schedules = nil },
		"sin directorio de staff":  func(deps *usecase.ScheduleAdminDeps) { deps.Staff = nil },
		"sin perfil de duraciones": func(deps *usecase.ScheduleAdminDeps) { deps.Profiles = nil },
		"sin calendario":           func(deps *usecase.ScheduleAdminDeps) { deps.Calendar = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			deps := full()
			mutate(&deps)
			if uc, err := usecase.NewScheduleAdmin(deps); err == nil || uc != nil {
				t.Fatalf("NewScheduleAdmin() = (%v, %v), se esperaba un rechazo fail-closed", uc, err)
			}
		})
	}
}

// --- weekly schedule: the whole payload or nothing -------------------------

// TestSetScheduleRejectsInvalidPayloadsAndWritesNothing pins the fail-closed rule of the
// weekly aggregate: a payload with ONE bad window is rejected as a whole and the previous
// week still reads back unchanged. Every case is one rule of RF10's availability:
// a window inside its day, an ordered range, a real weekday, and no two windows of the
// same weekday that overlap or touch (a touching pair is not ambiguous in its EFFECT but
// it is in its INTENT: a break at 12:00 and two adjacent windows are the same
// availability written two ways).
func TestSetScheduleRejectsInvalidPayloadsAndWritesNothing(t *testing.T) {
	previous := []domain.ScheduleEntry{{Weekday: 3, StartMin: 9 * 60, EndMin: 13 * 60}}

	cases := []struct {
		name    string
		entries []domain.ScheduleEntry
		code    usecase.ErrorCode
	}{
		{
			name: "dos ventanas del mismo día se solapan",
			entries: []domain.ScheduleEntry{
				{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60},
				{Weekday: 1, StartMin: 12 * 60, EndMin: 17 * 60},
			},
			code: domain.CodeInvalidSchedule,
		},
		{
			name: "dos ventanas del mismo día se tocan",
			entries: []domain.ScheduleEntry{
				{Weekday: 1, StartMin: 9 * 60, EndMin: 12 * 60},
				{Weekday: 1, StartMin: 12 * 60, EndMin: 17 * 60},
			},
			code: domain.CodeInvalidSchedule,
		},
		{
			name:    "el fin es anterior al inicio",
			entries: []domain.ScheduleEntry{{Weekday: 2, StartMin: 13 * 60, EndMin: 9 * 60}},
			code:    domain.CodeInvalidSchedule,
		},
		{
			name:    "la ventana sale del día",
			entries: []domain.ScheduleEntry{{Weekday: 2, StartMin: 9 * 60, EndMin: 25 * 60}},
			code:    domain.CodeInvalidSchedule,
		},
		{
			name:    "el día de la semana no existe",
			entries: []domain.ScheduleEntry{{Weekday: 7, StartMin: 9 * 60, EndMin: 13 * 60}},
			code:    domain.CodeInvalidSchedule,
		},
		{
			name: "una ventana mala entre dos buenas rechaza el payload entero",
			entries: []domain.ScheduleEntry{
				{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60},
				{Weekday: 2, StartMin: 13 * 60, EndMin: 9 * 60},
				{Weekday: 5, StartMin: 9 * 60, EndMin: 13 * 60},
			},
			code: domain.CodeInvalidSchedule,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newScheduleFixture(t)
			// The previous week is what a rejected save must leave intact.
			fixture.schedules.week[scheduleStaff] = previous

			_, err := fixture.uc.SetSchedule(context.Background(), scheduleOwnerCaller(),
				usecase.SetScheduleRequest{StaffID: scheduleStaff, Entries: tc.entries})
			assertSemanticCode(t, err, tc.code)

			if len(fixture.schedules.replaces) != 0 {
				t.Fatalf("escrituras del horario = %d, se esperaba ninguna", len(fixture.schedules.replaces))
			}
			if stored := fixture.schedules.week[scheduleStaff]; !reflect.DeepEqual(stored, previous) {
				t.Fatalf("horario guardado = %v, se esperaba el anterior %v", stored, previous)
			}
		})
	}
}

// TestSetScheduleRoundTripsInTheStoredOrder pins the two remaining halves of the weekly
// write: a valid payload is stored WHOLE (no silent dropping of a window) and in a
// canonical order — weekday, then start, then end — so a re-read is deterministic no
// matter how the caller ordered the array.
func TestSetScheduleRoundTripsInTheStoredOrder(t *testing.T) {
	fixture := newScheduleFixture(t)

	// Deliberately unordered: jueves, lunes tarde, lunes mañana. The stored order must
	// not depend on the caller's. The two Monday windows leave a gap (13:00–14:00) on
	// purpose: touching windows are refused by the validation test above.
	entries := []domain.ScheduleEntry{
		{Weekday: 4, StartMin: 14 * 60, EndMin: 18 * 60},
		{Weekday: 1, StartMin: 14 * 60, EndMin: 17 * 60},
		{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60},
	}

	stored, err := fixture.uc.SetSchedule(context.Background(), scheduleOwnerCaller(),
		usecase.SetScheduleRequest{StaffID: scheduleStaff, Entries: entries})
	if err != nil {
		t.Fatalf("SetSchedule() error inesperado: %v", err)
	}

	want := []domain.ScheduleEntry{
		{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60},
		{Weekday: 1, StartMin: 14 * 60, EndMin: 17 * 60},
		{Weekday: 4, StartMin: 14 * 60, EndMin: 18 * 60},
	}
	if !reflect.DeepEqual(stored.Entries, want) {
		t.Fatalf("horario devuelto = %v, se esperaba %v", stored.Entries, want)
	}
	// Read back through a fresh call: the aggregate is what the next reader sees.
	read, err := fixture.uc.ListSchedule(context.Background(), scheduleOwnerCaller(), scheduleStaff)
	if err != nil {
		t.Fatalf("ListSchedule() error inesperado: %v", err)
	}
	if !reflect.DeepEqual(read.Entries, want) {
		t.Fatalf("horario releído = %v, se esperaba %v", read.Entries, want)
	}
	if len(fixture.schedules.replaces) != 1 {
		t.Fatalf("escrituras del horario = %d, se esperaba exactamente 1", len(fixture.schedules.replaces))
	}
	if fixture.schedules.replaces[0].accountID != scheduleStaff {
		t.Fatalf("cuenta escrita = %q, se esperaba %q", fixture.schedules.replaces[0].accountID, scheduleStaff)
	}

	// An empty week is a legal save: it CLEARS the week (the staff is then not
	// available at all, which is fail-closed), never a no-op that leaves the old rows.
	if _, err := fixture.uc.SetSchedule(context.Background(), scheduleOwnerCaller(),
		usecase.SetScheduleRequest{StaffID: scheduleStaff}); err != nil {
		t.Fatalf("SetSchedule(vacío) error inesperado: %v", err)
	}
	if got := fixture.schedules.week[scheduleStaff]; len(got) != 0 {
		t.Fatalf("horario tras limpiarlo = %v, se esperaba vacío", got)
	}
}

// --- the buffer guard ------------------------------------------------------

// TestSetScheduleRefusesABufferWithNoRoomForASlot pins the save-time guard of RF10's
// buffer: the schema would accept 1440 minutes, which makes a whole day unreachable
// because every appointment is inflated by the buffer on both ends.
//
// The rejection is its own code, it names the ceiling for the SHORTEST configured class
// (service_min=30 → 705), and it writes NOTHING: the previous buffer still reads back as
// the previous value and the week was not touched.
func TestSetScheduleRefusesABufferWithNoRoomForASlot(t *testing.T) {
	fixture := newScheduleFixture(t)
	fixture.staff.buffers[scheduleStaff] = intPointer(30)
	week := []domain.ScheduleEntry{{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60}}
	if _, err := fixture.uc.SetSchedule(context.Background(), scheduleOwnerCaller(),
		usecase.SetScheduleRequest{StaffID: scheduleStaff, Entries: week, BufferMin: intPointer(10)}); err != nil {
		t.Fatalf("SetSchedule(buffer legal) error inesperado: %v", err)
	}
	previousBuffer := *fixture.staff.buffers[scheduleStaff]
	if previousBuffer != 10 {
		t.Fatalf("buffer guardado = %d, se esperaba 10", previousBuffer)
	}

	tooLong := domain.MinutesPerDay
	_, err := fixture.uc.SetSchedule(context.Background(), scheduleOwnerCaller(),
		usecase.SetScheduleRequest{
			StaffID:   scheduleStaff,
			Entries:   []domain.ScheduleEntry{{Weekday: 2, StartMin: 9 * 60, EndMin: 13 * 60}},
			BufferMin: &tooLong,
		})
	assertSemanticCode(t, err, domain.CodeInvalidBufferMin)
	var semantic *usecase.SemanticError
	if !errors.As(err, &semantic) {
		t.Fatalf("se esperaba *usecase.SemanticError, obtuve %T", err)
	}
	if !strings.Contains(semantic.Message(), "el máximo es 705 minutos") {
		t.Fatalf("mensaje = %q, debía nombrar el máximo del día para turnos de 30", semantic.Message())
	}

	if got := *fixture.staff.buffers[scheduleStaff]; got != previousBuffer {
		t.Fatalf("buffer tras el rechazo = %d, se esperaba el anterior %d", got, previousBuffer)
	}
	if got := fixture.schedules.week[scheduleStaff]; !reflect.DeepEqual(got, week) {
		t.Fatalf("horario tras el rechazo = %v, se esperaba el anterior %v", got, week)
	}

	// A buffer at the ceiling is legal and is stored: the guard refuses the impossible,
	// not the maximum a day can hold.
	atCeiling := 705
	stored, err := fixture.uc.SetSchedule(context.Background(), scheduleOwnerCaller(),
		usecase.SetScheduleRequest{StaffID: scheduleStaff, Entries: week, BufferMin: &atCeiling})
	if err != nil {
		t.Fatalf("SetSchedule(buffer en el tope) error inesperado: %v", err)
	}
	if stored.BufferMin != atCeiling || *fixture.staff.buffers[scheduleStaff] != atCeiling {
		t.Fatalf("buffer = %d (leído %d), se esperaba %d", stored.BufferMin, *fixture.staff.buffers[scheduleStaff], atCeiling)
	}
}

// --- the buffer's two states -------------------------------------------------

// TestScheduleReadKeepsNoBufferApartFromBufferZero pins rider R3-staffschedule-buffer-lossy
// (odd/tasks/bookings.md, T6 S4): `buffer_min` is a NULLABLE column, so "no buffer configured" and
// "buffer 0" are two different facts about an account — the distinction L38 fixed for the panel.
// The carrier used to be one `int`, which collapsed the NULL into 0 and left the panel reading the
// buffer from the team read to show it right; it now answers both facts: HasBuffer=false for the
// NULL, and HasBuffer=true with BufferMin=0 for the explicit zero.
//
// Both reads are pinned because both answer the same carrier: ListSchedule is the screen's read and
// SetSchedule's answer is assembled by the same helper.
func TestScheduleReadKeepsNoBufferApartFromBufferZero(t *testing.T) {
	fixture := newScheduleFixture(t)
	ctx := context.Background()
	zero := 0
	// scheduleStaff carries the explicit 0 of the column; scheduleOther carries its NULL.
	fixture.staff.buffers[scheduleStaff] = &zero
	fixture.staff.buffers[scheduleOther] = nil
	week := []domain.ScheduleEntry{{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60}}

	cases := []struct {
		name      string
		staffID   string
		buffer    int
		hasBuffer bool
	}{
		{name: "0 explícito", staffID: scheduleStaff, buffer: 0, hasBuffer: true},
		{name: "sin buffer configurado", staffID: scheduleOther, buffer: 0, hasBuffer: false},
	}

	for _, tc := range cases {
		t.Run("ListSchedule/"+tc.name, func(t *testing.T) {
			read, err := fixture.uc.ListSchedule(ctx, scheduleOwnerCaller(), tc.staffID)
			if err != nil {
				t.Fatalf("ListSchedule() error inesperado: %v", err)
			}
			if read.BufferMin != tc.buffer || read.HasBuffer != tc.hasBuffer {
				t.Fatalf("buffer leído = (%d, hasBuffer=%v), se espera (%d, hasBuffer=%v)",
					read.BufferMin, read.HasBuffer, tc.buffer, tc.hasBuffer)
			}
		})

		t.Run("SetSchedule/"+tc.name, func(t *testing.T) {
			stored, err := fixture.uc.SetSchedule(ctx, scheduleOwnerCaller(), usecase.SetScheduleRequest{
				StaffID: tc.staffID,
				Entries: week,
			})
			if err != nil {
				t.Fatalf("SetSchedule() error inesperado: %v", err)
			}
			if stored.BufferMin != tc.buffer || stored.HasBuffer != tc.hasBuffer {
				t.Fatalf("buffer de la respuesta = (%d, hasBuffer=%v), se espera (%d, hasBuffer=%v)",
					stored.BufferMin, stored.HasBuffer, tc.buffer, tc.hasBuffer)
			}
		})
	}
}

// --- exceptions ------------------------------------------------------------

// TestHoursExceptionsRoundTripInBothDirections pins the exception surface: an explicit
// kind (bloqueo closes, extra opens — never inferred from the time of day), both kinds
// stored and listed ordered, and the rule they exist for: on the SAME range the block
// wins, so the availability of that range is empty.
func TestHoursExceptionsRoundTripInBothDirections(t *testing.T) {
	fixture := newScheduleFixture(t)
	ctx := context.Background()

	block, err := fixture.uc.AddException(ctx, scheduleOwnerCaller(), usecase.AddExceptionRequest{
		StaffID:   scheduleStaff,
		Kind:      domain.ExceptionBlock,
		StartDate: "2026-12-24",
		EndDate:   "2026-12-31",
		StartMin:  intPointer(10 * 60),
		EndMin:    intPointer(12 * 60),
	})
	if err != nil {
		t.Fatalf("AddException(bloqueo) error inesperado: %v", err)
	}
	if block.Kind != domain.ExceptionBlock || block.AccountID != scheduleStaff || block.ID == "" {
		t.Fatalf("bloqueo guardado = %+v, se esperaba un bloqueo con id y cuenta", block)
	}

	extra, err := fixture.uc.AddException(ctx, scheduleOwnerCaller(), usecase.AddExceptionRequest{
		StaffID:   scheduleStaff,
		Kind:      domain.ExceptionExtra,
		StartDate: "2026-12-24",
		EndDate:   "2026-12-24",
		StartMin:  intPointer(10 * 60),
		EndMin:    intPointer(12 * 60),
	})
	if err != nil {
		t.Fatalf("AddException(extra) error inesperado: %v", err)
	}
	if extra.Kind != domain.ExceptionExtra {
		t.Fatalf("tipo guardado = %q, se esperaba %q", extra.Kind, domain.ExceptionExtra)
	}

	listed, err := fixture.uc.ListSchedule(ctx, scheduleOwnerCaller(), scheduleStaff)
	if err != nil {
		t.Fatalf("ListSchedule() error inesperado: %v", err)
	}
	if len(listed.Exceptions) != 2 {
		t.Fatalf("excepciones = %d, se esperaban las dos", len(listed.Exceptions))
	}
	// The read of a whole calendar passes no date bounds: the owner edits one calendar,
	// not one window of it.
	if window := fixture.schedules.listWindows[len(fixture.schedules.listWindows)-1]; window.From != "" || window.To != "" {
		t.Fatalf("ventana de lectura de excepciones = %+v, se esperaba sin límites", window)
	}

	// The rule the two directions exist for, on the availability surface: the same range
	// declared as extra and as bloqueo offers NOTHING — el bloqueo gana.
	slots, err := domain.AvailableSlots(domain.SlotQuery{
		Schedule:    []domain.ScheduleEntry{{Weekday: 4, StartMin: 9 * 60, EndMin: 17 * 60}}, // jueves
		Exceptions:  listed.Exceptions,
		DurationMin: 30,
		From:        time.Date(2026, time.December, 24, 0, 0, 0, 0, time.UTC),
		To:          time.Date(2026, time.December, 25, 0, 0, 0, 0, time.UTC),
		Location:    time.UTC,
	})
	if err != nil {
		t.Fatalf("AvailableSlots() error inesperado: %v", err)
	}
	for _, slot := range slots {
		if slot >= "2026-12-24T10:00:00.000Z" && slot < "2026-12-24T12:00:00.000Z" {
			t.Fatalf("slot %q ofrecido dentro del bloqueo: el bloqueo debe ganarle a la ventana extra", slot)
		}
	}
}

// TestAddHoursExceptionRejectsWithTheEntitiesVocabulary pins that the exception rules are
// the domain's: an empty kind, an inverted range and an extra with no window cross as the
// domain's own codes, and nothing is written.
func TestAddHoursExceptionRejectsWithTheEntitiesVocabulary(t *testing.T) {
	cases := []struct {
		name    string
		request usecase.AddExceptionRequest
		code    usecase.ErrorCode
	}{
		{
			name: "sin tipo explícito",
			request: usecase.AddExceptionRequest{
				StaffID: scheduleStaff, StartDate: "2026-12-24", EndDate: "2026-12-24",
				StartMin: intPointer(10 * 60), EndMin: intPointer(12 * 60),
			},
			code: domain.CodeInvalidHoursException,
		},
		{
			name: "un rango invertido",
			request: usecase.AddExceptionRequest{
				StaffID: scheduleStaff, Kind: domain.ExceptionBlock,
				StartDate: "2026-12-24", EndDate: "2026-12-20",
			},
			code: domain.CodeInvalidHoursException,
		},
		{
			name: "una ventana con un solo extremo",
			request: usecase.AddExceptionRequest{
				StaffID: scheduleStaff, Kind: domain.ExceptionBlock,
				StartDate: "2026-12-24", EndDate: "2026-12-24", StartMin: intPointer(10 * 60),
			},
			code: domain.CodeInvalidHoursException,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newScheduleFixture(t)
			_, err := fixture.uc.AddException(context.Background(), scheduleOwnerCaller(), tc.request)
			assertSemanticCode(t, err, tc.code)
			if len(fixture.schedules.saved) != 0 {
				t.Fatalf("excepciones escritas = %d, se esperaba ninguna", len(fixture.schedules.saved))
			}
		})
	}
}

// TestRemoveHoursException pins the removal: an id that belongs to the staff is removed,
// and an id nobody carries is a semantic rejection (never an internal error, never a
// silent success).
func TestRemoveHoursException(t *testing.T) {
	fixture := newScheduleFixture(t)
	ctx := context.Background()

	added, err := fixture.uc.AddException(ctx, scheduleOwnerCaller(), usecase.AddExceptionRequest{
		StaffID: scheduleStaff, Kind: domain.ExceptionBlock,
		StartDate: "2026-12-25", EndDate: "2026-12-25",
	})
	if err != nil {
		t.Fatalf("AddException() error inesperado: %v", err)
	}

	if err := fixture.uc.RemoveException(ctx, scheduleOwnerCaller(), scheduleStaff, added.ID); err != nil {
		t.Fatalf("RemoveException() error inesperado: %v", err)
	}
	if listed, err := fixture.uc.ListSchedule(ctx, scheduleOwnerCaller(), scheduleStaff); err != nil {
		t.Fatalf("ListSchedule() error inesperado: %v", err)
	} else if len(listed.Exceptions) != 0 {
		t.Fatalf("excepciones = %d, se esperaba ninguna", len(listed.Exceptions))
	}

	err = fixture.uc.RemoveException(ctx, scheduleOwnerCaller(), scheduleStaff, added.ID)
	assertSemanticCode(t, err, usecase.CodeHoursExceptionNotFound)
}

// --- RBAC ------------------------------------------------------------------

// TestScheduleAdminRefusesAnyoneButOwnerAndAdmin pins the second barrier of the double
// RBAC: a staff member administering its OWN hours is the explicit non-goal of this
// slice — it is refused, not silently allowed — and a client is refused as well. Nothing
// is written in any case.
func TestScheduleAdminRefusesAnyoneButOwnerAndAdmin(t *testing.T) {
	callers := map[string]auth.Caller{
		"un staff con su propio horario": scheduleAdminCaller(scheduleStaff, auth.RoleStaff),
		"un cliente":                     scheduleAdminCaller(bookingClient, auth.RoleClient),
		"sin rol resuelto":               {},
	}

	for name, caller := range callers {
		t.Run(name, func(t *testing.T) {
			fixture := newScheduleFixture(t)
			fixture.staff.buffers[scheduleStaff] = intPointer(15)
			ctx := context.Background()

			_, err := fixture.uc.SetSchedule(ctx, caller, usecase.SetScheduleRequest{
				StaffID:   scheduleStaff,
				Entries:   []domain.ScheduleEntry{{Weekday: 1, StartMin: 9 * 60, EndMin: 13 * 60}},
				BufferMin: intPointer(0),
			})
			assertSemanticCode(t, err, usecase.CodeRoleNotAllowed)

			_, err = fixture.uc.AddException(ctx, caller, usecase.AddExceptionRequest{
				StaffID: scheduleStaff, Kind: domain.ExceptionBlock,
				StartDate: "2026-12-25", EndDate: "2026-12-25",
			})
			assertSemanticCode(t, err, usecase.CodeRoleNotAllowed)

			err = fixture.uc.RemoveException(ctx, caller, scheduleStaff, "11111111-1111-4111-8111-111111111111")
			assertSemanticCode(t, err, usecase.CodeRoleNotAllowed)

			_, err = fixture.uc.ListSchedule(ctx, caller, scheduleStaff)
			assertSemanticCode(t, err, usecase.CodeRoleNotAllowed)

			if len(fixture.schedules.replaces) != 0 || len(fixture.schedules.saved) != 0 ||
				len(fixture.schedules.deleted) != 0 || len(fixture.buffers.written) != 0 {
				t.Fatal("un caller no autorizado escribió: el rechazo debía ocurrir antes de tocar nada")
			}
		})
	}

	// The staff message names the non-goal instead of pretending the tool does not exist.
	fixture := newScheduleFixture(t)
	_, err := fixture.uc.ListSchedule(context.Background(),
		scheduleAdminCaller(scheduleStaff, auth.RoleStaff), scheduleStaff)
	var semantic *usecase.SemanticError
	if !errors.As(err, &semantic) {
		t.Fatalf("se esperaba *usecase.SemanticError, obtuve %T", err)
	}
	if !strings.Contains(semantic.Message(), "no edita") {
		t.Fatalf("mensaje = %q, debía nombrar el límite (un staff no administra horarios)", semantic.Message())
	}

	// Owner AND admin are both admitted: the surface is the team's configuration, not
	// only the owner's.
	for _, caller := range []auth.Caller{
		scheduleAdminCaller(scheduleOwner, auth.RoleOwner),
		scheduleAdminCaller(scheduleAdmin, auth.RoleAdmin),
	} {
		if _, err := fixture.uc.ListSchedule(context.Background(), caller, scheduleStaff); err != nil {
			t.Fatalf("ListSchedule(%q) = %v, se esperaba admitido", caller.Role, err)
		}
	}
}

// TestScheduleAdminRefusesUnknownStaff pins that every operation resolves the staff
// first: a non-bookable or unknown account is refused with the booking surface's own
// code, so the agent reads one vocabulary for "that person does not take appointments".
func TestScheduleAdminRefusesUnknownStaff(t *testing.T) {
	cases := map[string]func(*scheduleFixture, context.Context, auth.Caller) error{
		"SetSchedule": func(f *scheduleFixture, ctx context.Context, caller auth.Caller) error {
			_, err := f.uc.SetSchedule(ctx, caller, usecase.SetScheduleRequest{StaffID: unknownStaffID})
			return err
		},
		"AddException": func(f *scheduleFixture, ctx context.Context, caller auth.Caller) error {
			_, err := f.uc.AddException(ctx, caller, usecase.AddExceptionRequest{
				StaffID: unknownStaffID, Kind: domain.ExceptionBlock,
				StartDate: "2026-12-25", EndDate: "2026-12-25",
			})
			return err
		},
		"RemoveException": func(f *scheduleFixture, ctx context.Context, caller auth.Caller) error {
			return f.uc.RemoveException(ctx, caller, unknownStaffID, "11111111-1111-4111-8111-111111111111")
		},
		"ListSchedule": func(f *scheduleFixture, ctx context.Context, caller auth.Caller) error {
			_, err := f.uc.ListSchedule(ctx, caller, unknownStaffID)
			return err
		},
	}

	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			fixture := newScheduleFixture(t)
			err := run(fixture, context.Background(), scheduleOwnerCaller())
			assertSemanticCode(t, err, usecase.CodeBookableStaffNotFound)
			if len(fixture.schedules.replaces) != 0 || len(fixture.schedules.saved) != 0 {
				t.Fatal("una cuenta no agendable recibió una escritura")
			}
		})
	}
}

// --- helpers ---------------------------------------------------------------

// assertSemanticCode pins the code of a semantic rejection without pinning its wording:
// the message is the layer's Spanish prose, and the code is the contract a caller
// branches on.
func assertSemanticCode(t *testing.T, err error, code usecase.ErrorCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("err = nil, se esperaba el rechazo semántico %q", code)
	}
	var semantic *usecase.SemanticError
	if !errors.As(err, &semantic) {
		t.Fatalf("err = %v (%T), se esperaba *usecase.SemanticError", err, err)
	}
	if semantic.Code() != code {
		t.Fatalf("código = %q (mensaje %q), se esperaba %q", semantic.Code(), semantic.Message(), code)
	}
}

// intPointer is the shared "the caller sent this optional number" helper: nil and a
// pointer to zero are different states (an exception's window absent vs midnight), so
// the fixtures never pass a bare 0 where an absent value is meant.
func intPointer(value int) *int { return &value }
