package repository_test

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"testing"

	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the availability persistence adapter (RF10, PRD §3.7 `schedules`
// and `hours_exceptions`): the weekly schedule as an aggregate, the exceptions in
// both directions by account and date range.

// The adapter implements the availability port of F3, pinned here so a signature
// change breaks the build instead of the wiring.
var _ domain.ScheduleStore = (*repository.SchedulesRepo)(nil)

// newSchedulesOf wires the adapter over handle.
func newSchedulesOf(t *testing.T, handle *sql.DB) *repository.SchedulesRepo {
	t.Helper()
	repo, err := repository.NewSchedulesRepo(handle)
	if err != nil {
		t.Fatalf("NewSchedulesRepo() error inesperado: %v", err)
	}
	return repo
}

// minutesOf renders the entries of a week as "weekday:start-end" strings, which is
// what the ordering assertions compare.
func minutesOf(entries []domain.ScheduleEntry) []string {
	rendered := make([]string, 0, len(entries))
	for _, entry := range entries {
		rendered = append(rendered, fmt.Sprintf("%d:%d-%d", entry.Weekday, entry.StartMin, entry.EndMin))
	}
	return rendered
}

// exceptionWindow renders the window of an exception as "start-end", or
// "todo-el-día" when it covers the whole day.
func exceptionWindow(exception domain.HoursException) string {
	if exception.StartMin == nil || exception.EndMin == nil {
		return "todo-el-día"
	}
	return fmt.Sprintf("%d-%d", *exception.StartMin, *exception.EndMin)
}

// TestNewSchedulesRepoRejectsNilHandle pins the fail-closed construction rule.
func TestNewSchedulesRepoRejectsNilHandle(t *testing.T) {
	repo, err := repository.NewSchedulesRepo(nil)
	if err == nil {
		t.Fatal("NewSchedulesRepo(nil) debía fallar (fail-closed)")
	}
	if repo != nil {
		t.Fatalf("NewSchedulesRepo(nil) devolvió un adaptador utilizable: %+v", repo)
	}
}

// TestReplaceScheduleIsAnAggregate pins the weekly schedule as a whole week: it is
// read ordered by weekday and start, replaced in one transaction, and an empty save
// clears it (RF10: a half-saved week is availability the business never declared).
func TestReplaceScheduleIsAnAggregate(t *testing.T) {
	handle := openDB(t)
	repo := newSchedulesOf(t, handle)
	ctx := context.Background()

	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
	seedBookableStaff(t, handle, staffFixture{id: uuid(61), name: "Beto", bookable: true})

	if week, err := repo.ListSchedule(ctx, uuid(60)); err != nil {
		t.Fatalf("ListSchedule() error inesperado: %v", err)
	} else if len(week) != 0 {
		t.Fatalf("semana inicial = %v, se esperaba vacía", minutesOf(week))
	}

	// Miércoles tarde, lunes mañana y lunes mediodía: el orden lo fija la lectura.
	week := []domain.ScheduleEntry{
		{Weekday: 3, StartMin: 9 * 60, EndMin: 13 * 60},
		{Weekday: 1, StartMin: 0, EndMin: 12 * 60},
		{Weekday: 1, StartMin: 14 * 60, EndMin: 18 * 60},
	}
	if err := repo.ReplaceSchedule(ctx, uuid(60), week); err != nil {
		t.Fatalf("ReplaceSchedule() error inesperado: %v", err)
	}
	if err := repo.ReplaceSchedule(ctx, uuid(61), week[:1]); err != nil {
		t.Fatalf("ReplaceSchedule() error inesperado: %v", err)
	}

	stored, err := repo.ListSchedule(ctx, uuid(60))
	if err != nil {
		t.Fatalf("ListSchedule() error inesperado: %v", err)
	}
	want := []string{"1:0-720", "1:840-1080", "3:540-780"}
	if got := minutesOf(stored); !reflect.DeepEqual(got, want) {
		t.Fatalf("semana = %v, se esperaba %v", got, want)
	}

	// Reemplazar deja la semana nueva y hace desaparecer la que no está.
	if err := repo.ReplaceSchedule(ctx, uuid(60), []domain.ScheduleEntry{
		{Weekday: 6, StartMin: 10 * 60, EndMin: 14 * 60},
	}); err != nil {
		t.Fatalf("ReplaceSchedule() error inesperado: %v", err)
	}
	stored, err = repo.ListSchedule(ctx, uuid(60))
	if err != nil {
		t.Fatalf("ListSchedule() error inesperado: %v", err)
	}
	if got, want := minutesOf(stored), []string{"6:600-840"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("semana = %v, se esperaba %v", got, want)
	}

	// La semana de otro staff no se toca.
	if other, err := repo.ListSchedule(ctx, uuid(61)); err != nil || len(other) != 1 {
		t.Fatalf("semana de Beto = %v (%v), se esperaba intacta", minutesOf(other), err)
	}

	if err := repo.ReplaceSchedule(ctx, uuid(60), nil); err != nil {
		t.Fatalf("ReplaceSchedule(nil) error inesperado: %v", err)
	}
	if stored, err = repo.ListSchedule(ctx, uuid(60)); err != nil || len(stored) != 0 {
		t.Fatalf("semana tras vaciar = %v (%v), se esperaba vacía", minutesOf(stored), err)
	}
}

// TestListExceptionsFiltersByDateRange pins the exception read: the range is
// inclusive on both ends, an exception that STARTS before the window or ENDS after
// it still touches it, both directions are returned together and the order is by
// start date and start minute.
func TestListExceptionsFiltersByDateRange(t *testing.T) {
	handle := openDB(t)
	repo := newSchedulesOf(t, handle)
	ctx := context.Background()

	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
	seedBookableStaff(t, handle, staffFixture{id: uuid(61), name: "Beto", bookable: true})

	exceptions := []domain.HoursException{
		{ID: uuid(400), AccountID: uuid(60), Kind: domain.ExceptionBlock, StartDate: "2026-03-01", EndDate: "2026-03-05"},
		{ID: uuid(401), AccountID: uuid(60), Kind: domain.ExceptionExtra, StartDate: "2026-03-10", EndDate: "2026-03-10", StartMin: intPtr(600), EndMin: intPtr(840)},
		{ID: uuid(402), AccountID: uuid(60), Kind: domain.ExceptionBlock, StartDate: "2026-04-01", EndDate: "2026-04-03"},
		{ID: uuid(403), AccountID: uuid(61), Kind: domain.ExceptionBlock, StartDate: "2026-03-09", EndDate: "2026-03-09"},
	}
	for _, exception := range exceptions {
		if _, err := repo.SaveException(ctx, exception); err != nil {
			t.Fatalf("SaveException() error inesperado: %v", err)
		}
	}

	window := domain.DateRange{From: "2026-03-03", To: "2026-03-10"}
	stored, err := repo.ListExceptions(ctx, uuid(60), window)
	if err != nil {
		t.Fatalf("ListExceptions() error inesperado: %v", err)
	}
	got := make([]string, 0, len(stored))
	for _, exception := range stored {
		got = append(got, exception.ID+"/"+exception.StartDate+"/"+string(exception.Kind))
	}
	// 400 entra porque termina dentro de la ventana; 401 entra porque cae dentro;
	// 402 queda fuera y 403 pertenece a otro staff.
	if len(stored) != 2 || stored[0].StartDate != "2026-03-01" || stored[1].StartDate != "2026-03-10" {
		t.Fatalf("excepciones = %v, se esperaba [400, 401]", got)
	}

	all, err := repo.ListExceptions(ctx, uuid(60), domain.DateRange{})
	if err != nil {
		t.Fatalf("ListExceptions(sin rango) error inesperado: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("excepciones sin rango = %d, se esperaba 3", len(all))
	}
}

// TestSaveExceptionUpserts pins the exception write: a new id is inserted, the same
// id is replaced in place (one row, created_at preserved), a whole-day block
// round-trips with both minute columns NULL, and the delete is scoped to the
// account that owns the row.
func TestSaveExceptionUpserts(t *testing.T) {
	handle := openDB(t)
	repo := newSchedulesOf(t, handle)
	ctx := context.Background()

	seedBookableStaff(t, handle, staffFixture{id: uuid(60), name: "Ana", bookable: true})
	seedBookableStaff(t, handle, staffFixture{id: uuid(61), name: "Beto", bookable: true})

	block := domain.HoursException{
		ID: uuid(400), AccountID: uuid(60), Kind: domain.ExceptionBlock,
		StartDate: "2026-03-24", EndDate: "2026-03-31",
	}
	saved, err := repo.SaveException(ctx, block)
	if err != nil {
		t.Fatalf("SaveException() error inesperado: %v", err)
	}
	if window := exceptionWindow(saved); window != "todo-el-día" {
		t.Fatalf("ventana del bloqueo = %q, se esperaba el día completo", window)
	}

	block.Kind = domain.ExceptionExtra
	block.EndDate = "2026-03-24"
	block.StartMin = intPtr(600)
	block.EndMin = intPtr(840)
	if saved, err = repo.SaveException(ctx, block); err != nil {
		t.Fatalf("SaveException() al reemplazar error inesperado: %v", err)
	}
	if window := exceptionWindow(saved); window != "600-840" {
		t.Fatalf("ventana tras reemplazar = %q, se esperaba 600-840", window)
	}

	stored, err := repo.ListExceptions(ctx, uuid(60), domain.DateRange{From: "2026-03-24", To: "2026-03-24"})
	if err != nil {
		t.Fatalf("ListExceptions() error inesperado: %v", err)
	}
	if len(stored) != 1 {
		t.Fatalf("excepciones = %d, se esperaba 1 (el reemplazo no duplica)", len(stored))
	}
	if stored[0].Kind != domain.ExceptionExtra || exceptionWindow(stored[0]) != "600-840" {
		t.Fatalf("excepción almacenada = %+v, se esperaba la ventana extra nueva", stored[0])
	}

	t.Run("borrar exige el staff dueño de la fila", func(t *testing.T) {
		removed, err := repo.DeleteException(ctx, uuid(61), uuid(400))
		if err != nil {
			t.Fatalf("DeleteException() error inesperado: %v", err)
		}
		if removed {
			t.Fatal("DeleteException() de otro staff debía devolver found=false")
		}
		if rows := countRows(t, handle, `SELECT COUNT(*) FROM hours_exceptions WHERE id = ?`, uuid(400)); rows != 1 {
			t.Fatalf("la excepción de otro staff se borró: filas = %d", rows)
		}

		removed, err = repo.DeleteException(ctx, uuid(60), uuid(400))
		if err != nil || !removed {
			t.Fatalf("DeleteException() = (%v, %v), se esperaba (true, nil)", removed, err)
		}
		if rows := countRows(t, handle, `SELECT COUNT(*) FROM hours_exceptions WHERE id = ?`, uuid(400)); rows != 0 {
			t.Fatalf("la excepción sigue almacenada: filas = %d", rows)
		}
	})
}

// intPtr builds the pointer the exception windows need.
func intPtr(value int) *int { return &value }

// TestReplaceWeekAndBufferIsOneTransaction pins rider R1-buffer-week-non-atomic
// (review-70e4bdf3dfdd4d1b): the buffer lives on `accounts` and the week on `schedules`, so the
// two-statement version could leave an account with a new buffer beside an old week, and a
// retry without a buffer (nil means "leave it") would keep the mismatch forever.
//
// The failure is injected with the schema itself instead of a fake: repeating a
// (weekday, start) pair breaks the schedules primary key, so the insert fails INSIDE the
// transaction, after the buffer statement already ran. If the write were not atomic, the buffer
// would survive the failure — that is exactly what the assertion looks for.
func TestReplaceWeekAndBufferIsOneTransaction(t *testing.T) {
	handle := openDB(t)
	schedules := newSchedulesOf(t, handle)
	bookings := newBookingsOf(t, handle)
	ctx := context.Background()

	previous := 5
	seedBookableStaff(t, handle, staffFixture{id: uuid(80), name: "Beto", bookable: true, bufferMin: &previous})

	duplicated := []domain.ScheduleEntry{
		{Weekday: 1, StartMin: 540, EndMin: 780},
		{Weekday: 1, StartMin: 540, EndMin: 1020},
	}
	wanted := 30
	if _, err := schedules.ReplaceWeekAndBuffer(ctx, uuid(80), duplicated, &wanted); err == nil {
		t.Fatal("ReplaceWeekAndBuffer() = nil error con una semana que el schema rechaza")
	}

	bufferMin, hasBuffer, found, err := bookings.BookableStaff(ctx, uuid(80))
	if err != nil || !found {
		t.Fatalf("BookableStaff() = (%v, %v), se esperaba encontrado", found, err)
	}
	if bufferMin != previous || !hasBuffer {
		t.Fatalf("buffer tras el fallo = (%d, hasBuffer=%v), se esperaba el previo %d (la transacción debe revertirlo)", bufferMin, hasBuffer, previous)
	}

	var rows int
	if err := handle.QueryRow(`SELECT COUNT(*) FROM schedules WHERE account_id = ?`, uuid(80)).Scan(&rows); err != nil {
		t.Fatalf("contar el horario guardado: %v", err)
	}
	if rows != 0 {
		t.Fatalf("filas de horario tras el fallo = %d, se esperaban 0", rows)
	}
}

// TestReplaceWeekAndBufferGuardsTheWeekWithoutABuffer pins rider R1-nil-buffer-no-guard
// (review-9acbf3ac9bdc06e4): the guarded buffer UPDATE was the only re-proof that the account
// is bookable, so the path WITHOUT a buffer wrote the week for any account id — including a
// deactivated one, while found=false promised nothing had been written.
func TestReplaceWeekAndBufferGuardsTheWeekWithoutABuffer(t *testing.T) {
	handle := openDB(t)
	schedules := newSchedulesOf(t, handle)
	ctx := context.Background()

	inactive := staffFixture{id: uuid(81), name: "Caro", bookable: true}
	seedBookableStaff(t, handle, inactive)
	if _, err := handle.Exec(`UPDATE accounts SET is_active = 0 WHERE id = ?`, uuid(81)); err != nil {
		t.Fatalf("desactivar la cuenta: %v", err)
	}

	week := []domain.ScheduleEntry{{Weekday: 1, StartMin: 540, EndMin: 780}}
	found, err := schedules.ReplaceWeekAndBuffer(ctx, uuid(81), week, nil)
	if err != nil {
		t.Fatalf("ReplaceWeekAndBuffer() error inesperado: %v", err)
	}
	if found {
		t.Fatal("ReplaceWeekAndBuffer() = found true para una cuenta desactivada")
	}

	var rows int
	if err := handle.QueryRow(`SELECT COUNT(*) FROM schedules WHERE account_id = ?`, uuid(81)).Scan(&rows); err != nil {
		t.Fatalf("contar el horario: %v", err)
	}
	if rows != 0 {
		t.Fatalf("filas de horario = %d, se esperaban 0: el guard debe correr también sin buffer", rows)
	}
}
