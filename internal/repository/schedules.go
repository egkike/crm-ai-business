package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of the availability a bookable staff account
// declares (RF10, PRD §3.7 `schedules` and `hours_exceptions`).
//
// The weekly schedule is an AGGREGATE: it is read as one week and saved as one week
// (ReplaceSchedule, inside one transaction), because a half-saved week is
// availability the business never declared. Exceptions are individual rows, because
// they are created and removed one at a time ("bloqueame el 25").
//
// The adapter decides nothing: ScheduleEntry.Validate and HoursException.Validate
// are the caller's (the domain owns the rules), and the DDL's CHECKs are the second
// barrier.

// The schedule and exception statements. Each one is a constant, parameterized with
// '?', and no caller value ever reaches the SQL text.
const (
	// scheduleColumns is the projection of a weekly entry. It has no id and no
	// timestamps: a row's whole content is the window it opens.
	scheduleColumns = `weekday, start_min, end_min`

	// listSchedule reads the whole week, ordered by weekday and start minute — the
	// order the slot calculation walks the days in.
	listSchedule = `
SELECT ` + scheduleColumns + `
FROM schedules
WHERE account_id = ?
ORDER BY weekday, start_min`

	// deleteSchedule clears the week of one account inside the replace transaction.
	deleteSchedule = `DELETE FROM schedules WHERE account_id = ?`

	// insertScheduleEntry writes one weekly entry.
	insertScheduleEntry = `
INSERT INTO schedules (account_id, weekday, start_min, end_min) VALUES (?, ?, ?, ?)`

	// exceptionColumns is the projection every exception read shares.
	exceptionColumns = `id, account_id, kind, start_date, end_date, start_min, end_min`

	// listExceptions reads the exceptions of one account that TOUCH the date window.
	// The date range of an exception is inclusive on both ends and an exception that
	// starts before the window or ends after it still touches it, which is why the
	// two bounds are compared against the opposite column.
	listExceptions = `
SELECT ` + exceptionColumns + `
FROM hours_exceptions
WHERE account_id = ?
  AND (? = '' OR end_date >= ?)
  AND (? = '' OR start_date <= ?)
ORDER BY start_date, COALESCE(start_min, 0), id`

	// upsertException inserts the exception when its id is new and replaces it when it
	// exists, refreshing updated_at. created_at is never rewritten: it is the instant
	// the exception was declared.
	//
	// The account travels in the insert only: an upsert of an existing id keeps the
	// row's account, because moving an exception between staff members is a delete
	// plus a save, not an edit.
	upsertException = `
INSERT INTO hours_exceptions (id, account_id, kind, start_date, end_date, start_min, end_min)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    kind = excluded.kind,
    start_date = excluded.start_date,
    end_date = excluded.end_date,
    start_min = excluded.start_min,
    end_min = excluded.end_min,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')`

	// deleteException removes one exception. The account is part of the predicate on
	// purpose: an id from another staff member's calendar must not be deletable by
	// naming it.
	deleteException = `DELETE FROM hours_exceptions WHERE id = ? AND account_id = ?`

	// selectExceptionByID reads one stored exception back, so the operation reports
	// the row as it is stored after the write.
	selectExceptionByID = `SELECT ` + exceptionColumns + ` FROM hours_exceptions WHERE id = ?`
)

// SchedulesRepo is the SQLite adapter of the weekly availability and the exceptions
// (satisfied by domain.ScheduleStore).
type SchedulesRepo struct {
	db *sql.DB
}

// NewSchedulesRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error.
func NewSchedulesRepo(handle *sql.DB) (*SchedulesRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de horarios: se requiere una conexión a la base")
	}
	return &SchedulesRepo{db: handle}, nil
}

// ListSchedule returns the weekly availability of the account, ordered by weekday
// and start minute. An account with no configured week answers an empty slice.
func (r *SchedulesRepo) ListSchedule(ctx context.Context, accountID string) ([]domain.ScheduleEntry, error) {
	if strings.TrimSpace(accountID) == "" {
		return nil, errors.New("repositorio de horarios: se requiere el id de la cuenta")
	}

	rows, err := r.db.QueryContext(ctx, listSchedule, accountID)
	if err != nil {
		return nil, fmt.Errorf("repositorio de horarios: listar el horario semanal: %w", err)
	}
	defer func() { _ = rows.Close() }()

	entries := make([]domain.ScheduleEntry, 0, 8)
	for rows.Next() {
		var entry domain.ScheduleEntry
		if err := rows.Scan(&entry.Weekday, &entry.StartMin, &entry.EndMin); err != nil {
			return nil, fmt.Errorf("repositorio de horarios: leer un horario semanal: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de horarios: leer el horario semanal: %w", err)
	}
	return entries, nil
}

// ReplaceSchedule replaces the whole weekly availability of the account in one
// transaction: the previous week disappears, every row that is not in the new one
// with it. An empty slice clears the week (the staff is then not available at all,
// which is fail-closed).
func (r *SchedulesRepo) ReplaceSchedule(ctx context.Context, accountID string, entries []domain.ScheduleEntry) error {
	if strings.TrimSpace(accountID) == "" {
		return errors.New("repositorio de horarios: se requiere el id de la cuenta")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("repositorio de horarios: abrir el reemplazo del horario: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// The delete is the first write, so the transaction takes the write lock up
	// front instead of upgrading a read snapshot later.
	if _, err := tx.ExecContext(ctx, deleteSchedule, accountID); err != nil {
		return fmt.Errorf("repositorio de horarios: vaciar el horario semanal: %w", err)
	}
	for _, entry := range entries {
		if _, err := tx.ExecContext(ctx, insertScheduleEntry, accountID, entry.Weekday, entry.StartMin, entry.EndMin); err != nil {
			return fmt.Errorf("repositorio de horarios: guardar el horario semanal: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("repositorio de horarios: confirmar el horario semanal: %w", err)
	}
	return nil
}

// ReplaceWeekAndBuffer writes the staff calendar aggregate in ONE transaction: the weekly
// windows and, when bufferMin is not nil, the buffer that lives on the same account (rider
// R1-buffer-week-non-atomic, review-70e4bdf3dfdd4d1b).
//
// found=false means NOTHING was written. The buffer's guarded UPDATE is the same re-proof
// BookableStaffDirectory.BookableStaff gives, and it now runs inside the transaction that
// writes the week, so an account deactivated in between can receive neither half — which is
// what the two-statement version could not promise.
func (r *SchedulesRepo) ReplaceWeekAndBuffer(ctx context.Context, accountID string, entries []domain.ScheduleEntry, bufferMin *int) (bool, error) {
	if strings.TrimSpace(accountID) == "" {
		return false, errors.New("repositorio de horarios: se requiere el id de la cuenta")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("repositorio de horarios: abrir el reemplazo del horario: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if bufferMin != nil {
		result, err := tx.ExecContext(ctx, saveBufferMin, *bufferMin, accountID)
		if err != nil {
			return false, fmt.Errorf("repositorio de horarios: guardar el buffer del staff: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return false, fmt.Errorf("repositorio de horarios: confirmar el buffer guardado: %w", err)
		}
		if affected == 0 {
			// The defer rolls the (empty) transaction back: the pair is all-or-nothing.
			return false, nil
		}
	} else {
		// No buffer to write, but the guard must still hold: without this read the week
		// would be written for ANY account id — an account that is deactivated or not
		// bookable received a calendar while found=false promised nothing was written
		// (rider R1-nil-buffer-no-guard). The read re-proves the same predicate the
		// guarded UPDATE proves, inside the same transaction.
		var declaredBuffer int
		err := tx.QueryRowContext(ctx, selectBookableStaff, accountID).Scan(&declaredBuffer)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("repositorio de horarios: verificar el staff agendable: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, deleteSchedule, accountID); err != nil {
		return false, fmt.Errorf("repositorio de horarios: vaciar el horario semanal: %w", err)
	}
	for _, entry := range entries {
		if _, err := tx.ExecContext(ctx, insertScheduleEntry, accountID, entry.Weekday, entry.StartMin, entry.EndMin); err != nil {
			return false, fmt.Errorf("repositorio de horarios: guardar el horario semanal: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("repositorio de horarios: confirmar el horario semanal: %w", err)
	}
	return true, nil
}

// ListExceptions returns the exceptions of the account that touch the date window,
// ordered by start date and start minute. Both directions travel together: the
// caller applies RF10's rule (`semanal ∪ extras − bloqueos`), which is why the kind
// is part of each row.
func (r *SchedulesRepo) ListExceptions(ctx context.Context, accountID string, window domain.DateRange) ([]domain.HoursException, error) {
	if strings.TrimSpace(accountID) == "" {
		return nil, errors.New("repositorio de horarios: se requiere el id de la cuenta")
	}

	rows, err := r.db.QueryContext(ctx, listExceptions, accountID,
		window.From, window.From, window.To, window.To)
	if err != nil {
		return nil, fmt.Errorf("repositorio de horarios: listar las excepciones: %w", err)
	}
	defer func() { _ = rows.Close() }()

	exceptions := make([]domain.HoursException, 0, 8)
	for rows.Next() {
		exception, err := scanException(rows)
		if err != nil {
			return nil, fmt.Errorf("repositorio de horarios: leer una excepción: %w", err)
		}
		exceptions = append(exceptions, exception)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de horarios: leer las excepciones: %w", err)
	}
	return exceptions, nil
}

// SaveException inserts the exception when its id is new and replaces it when it
// exists, returning the row as it is stored afterwards.
func (r *SchedulesRepo) SaveException(ctx context.Context, exception domain.HoursException) (domain.HoursException, error) {
	if strings.TrimSpace(exception.ID) == "" {
		return domain.HoursException{}, errors.New("repositorio de horarios: la excepción no tiene id interno")
	}
	if strings.TrimSpace(exception.AccountID) == "" {
		return domain.HoursException{}, errors.New("repositorio de horarios: la excepción no indica el staff")
	}

	if _, err := r.db.ExecContext(ctx, upsertException,
		exception.ID, exception.AccountID, string(exception.Kind),
		exception.StartDate, exception.EndDate,
		optionalInt(exception.StartMin), optionalInt(exception.EndMin),
	); err != nil {
		return domain.HoursException{}, fmt.Errorf("repositorio de horarios: guardar la excepción: %w", err)
	}

	stored, err := scanException(r.db.QueryRowContext(ctx, selectExceptionByID, exception.ID))
	if err != nil {
		return domain.HoursException{}, fmt.Errorf("repositorio de horarios: leer la excepción guardada: %w", err)
	}
	return stored, nil
}

// DeleteException removes the exception id of the account. The account is part of
// the predicate, so an id from another staff member's calendar is found=false
// instead of deleted.
func (r *SchedulesRepo) DeleteException(ctx context.Context, accountID, id string) (bool, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(id) == "" {
		return false, errors.New("repositorio de horarios: borrar una excepción requiere el staff y la excepción")
	}

	result, err := r.db.ExecContext(ctx, deleteException, id, accountID)
	if err != nil {
		return false, fmt.Errorf("repositorio de horarios: borrar la excepción: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de horarios: confirmar el borrado: %w", err)
	}
	return affected > 0, nil
}

// scanException fills the entity from one stored row. Both minute columns NULL means
// the whole day, which the entity represents with two nil pointers.
func scanException(row scanner) (domain.HoursException, error) {
	var (
		exception domain.HoursException
		kind      string
		startMin  sql.NullInt64
		endMin    sql.NullInt64
	)

	if err := row.Scan(
		&exception.ID, &exception.AccountID, &kind, &exception.StartDate, &exception.EndDate,
		&startMin, &endMin,
	); err != nil {
		return domain.HoursException{}, err
	}

	exception.Kind = domain.ExceptionKind(kind)
	if startMin.Valid {
		start := int(startMin.Int64)
		exception.StartMin = &start
	}
	if endMin.Valid {
		end := int(endMin.Int64)
		exception.EndMin = &end
	}
	return exception, nil
}
