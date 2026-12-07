package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of the client merge (RF3): the statements
// that move one client's history into another inside a single transaction, and the
// mark that keeps the absorbed row out of identity resolution.
//
// It decides nothing about who may merge: the use case re-asserts the role on top of
// the caller the transport resolved. What this adapter owns is the atomicity — the
// receiving rows, the audit row and the mark are one unit, or the database keeps the
// two clients apart.

// The merge statements. Every comparison is parameterized, and the write that marks
// the absorbed row carries the "still unmerged" predicate in its own WHERE: that
// makes the statement itself the barrier against two concurrent merges of the same
// duplicate, instead of trusting the read that happened a few lines earlier.
const (
	// queryClientsForMerge reads both ends of the merge in one round trip. merged_into
	// travels with the row because "already absorbed" is a fact of the row, not of a
	// second query that could disagree with it.
	queryClientsForMerge = `SELECT id, phone, email, merged_into FROM clients WHERE id IN (?, ?)`

	// closeAbsorbedDuplicateAlerts retires the pending 'posible-duplicado' alerts of
	// the absorbed row. It runs FIRST, while the alerts still belong to the absorbed
	// client: after the re-point they belong to the survivor, and a predicate on the
	// survivor would then start matching the survivor's own suggestions.
	//
	// A pending duplicate alert is deleted rather than marked sent. 'sent' means
	// Hermes delivered it (RF11 keeps that trace), and the merge is the opposite of a
	// delivery: it resolves the suggestion, so the row describes a message that must
	// never be sent. Already-sent ones stay, re-pointed, as the trace of what was
	// notified.
	closeAbsorbedDuplicateAlerts = `
DELETE FROM alerts
WHERE client_id = ? AND kind = 'posible-duplicado' AND state = 'pending'`

	// recordMergedTickets writes one audit event per ticket that is about to move.
	// It runs BEFORE the re-point, because the selection is "the tickets of the
	// absorbed client" and that is exactly what the re-point changes.
	recordMergedTickets = `
INSERT INTO ticket_events (ticket_id, actor, kind, payload)
SELECT id, ?, ?, ? FROM tickets WHERE client_id = ?`

	// The three receiving tables, each moved by the same client id. updated_at is
	// deliberately NOT touched on tickets and bookings: a merge changes who owns the
	// history, not what happened in it, and bumping the column would rewrite the
	// activity order the panel sorts by.
	moveTickets  = `UPDATE tickets SET client_id = ? WHERE client_id = ?`
	moveBookings = `UPDATE bookings SET client_id = ? WHERE client_id = ?`
	moveAlerts   = `UPDATE alerts SET client_id = ? WHERE client_id = ?`

	// markAbsorbedClient marks the row and hands over the identifiers that could move,
	// in one statement: the NULLs free the UNIQUE values before the survivor claims
	// them. `merged_into IS NULL` is the concurrency barrier described above; a zero
	// RowsAffected means somebody absorbed this row first.
	//
	// That predicate is defense in depth and NO test proves it: the sequential case is
	// already rejected by the read above, and reaching the guard needs a second merge
	// to commit inside the window between this transaction's read and this write. A
	// mutation that removes it leaves the whole suite green (measured), which is the
	// honest state of the seam rather than a claim of coverage.
	markAbsorbedClient = `
UPDATE clients
SET merged_into = ?, phone = ?, email = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ? AND merged_into IS NULL`

	// claimTransferredPhone / claimTransferredEmail give the survivor the values the
	// absorbed row released. They are conditional statements, not one COALESCE, so a
	// merge that transfers nothing runs no write at all.
	claimTransferredPhone = `
UPDATE clients
SET phone = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ?`

	claimTransferredEmail = `
UPDATE clients
SET email = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ?`

	// insertClientMerge is the audit row: who absorbed whom, who ordered it, why, and
	// what actually moved.
	insertClientMerge = `
INSERT INTO client_merges
    (survivor_id, absorbed_id, actor, reason, tickets_moved, bookings_moved,
     alerts_moved, phone_transferred, email_transferred)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
)

// ticketEventClientMerged is the kind of the audit event this adapter writes on
// every ticket it moves. The column has no vocabulary constraint (schema.go), and
// the value is the panel's and the reader's only way to tell why a ticket changed
// hands without anything about the ticket itself changing.
const ticketEventClientMerged = "cliente-fusionado"

// mergeRow is one end of the merge as the database has it.
type mergeRow struct {
	phone  string
	email  string
	merged string
}

// MergeClients implements domain.ClientMergeStore.
//
// Three dependencies fix the order, and only three: the alerts must close while they
// still belong to the absorbed row, the events must be written while the tickets still
// do, and the identifiers must be released by the mark before the survivor claims them.
// Between them the steps are independent — closing alerts, writing events and moving
// bookings is a partial order, not a total one — and the audit row is last because it
// reports counters that only exist once everything before it has run. Any failure
// returns without committing and the deferred rollback leaves both clients exactly as
// they were.
func (r *ClientsRepo) MergeClients(ctx context.Context, merge domain.ClientMerge) (domain.ClientMergeOutcome, error) {
	var outcome domain.ClientMergeOutcome

	if err := merge.Validate(); err != nil {
		return outcome, err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return outcome, fmt.Errorf("repositorio de clientes: abrir la fusión: %w", err)
	}
	// A returned error rolls back; the explicit commit is what makes this one unit, so
	// the deferred rollback is the safety net and never the happy path.
	defer func() { _ = tx.Rollback() }()

	survivor, absorbed, err := readMergeRows(ctx, tx, merge)
	if err != nil {
		return outcome, err
	}
	if absorbed.merged != "" {
		return outcome, domain.NewSemanticError(domain.CodeClientAlreadyMerged,
			"ese cliente ya fue fusionado en otro; no se puede fusionar dos veces")
	}
	if survivor.merged != "" {
		return outcome, domain.NewSemanticError(domain.CodeInvalidClientMerge,
			"el cliente que sobrevive ya fue fusionado en otro: elegí la fila que quedó")
	}

	// An identifier moves only when the survivor has nothing of its own in that column.
	// The value cannot be held by a third row — the absorbed row already has it, and the
	// column is UNIQUE — so the only obstacle is the survivor's own value, and that is
	// the case the operator is warned about instead of overwritten.
	phoneMoves := survivor.phone == "" && absorbed.phone != ""
	emailMoves := survivor.email == "" && absorbed.email != ""

	if outcome.DuplicateAlertsCleared, err = affected(ctx, tx, closeAbsorbedDuplicateAlerts, merge.AbsorbedID); err != nil {
		return outcome, fmt.Errorf("repositorio de clientes: cerrar las alertas de duplicado: %w", err)
	}

	payload, err := json.Marshal(map[string]string{"survivor": merge.SurvivorID})
	if err != nil {
		return outcome, fmt.Errorf("repositorio de clientes: describir el evento de fusión: %w", err)
	}
	if _, err := tx.ExecContext(ctx, recordMergedTickets, merge.ActorID, ticketEventClientMerged, string(payload), merge.AbsorbedID); err != nil {
		return outcome, fmt.Errorf("repositorio de clientes: registrar los tickets fusionados: %w", err)
	}

	if outcome.TicketsMoved, err = affected(ctx, tx, moveTickets, merge.SurvivorID, merge.AbsorbedID); err != nil {
		return outcome, fmt.Errorf("repositorio de clientes: mover los tickets del cliente: %w", err)
	}
	if outcome.BookingsMoved, err = affected(ctx, tx, moveBookings, merge.SurvivorID, merge.AbsorbedID); err != nil {
		return outcome, fmt.Errorf("repositorio de clientes: mover las reservas del cliente: %w", err)
	}
	if outcome.AlertsMoved, err = affected(ctx, tx, moveAlerts, merge.SurvivorID, merge.AbsorbedID); err != nil {
		return outcome, fmt.Errorf("repositorio de clientes: mover las alertas del cliente: %w", err)
	}

	marked, err := affected(ctx, tx, markAbsorbedClient,
		merge.SurvivorID, keptIdentifier(absorbed.phone, phoneMoves), keptIdentifier(absorbed.email, emailMoves),
		merge.AbsorbedID)
	if err != nil {
		return outcome, fmt.Errorf("repositorio de clientes: marcar el cliente fusionado: %w", err)
	}
	if marked != 1 {
		// The row was read unmerged inside this very transaction, so a zero here means the
		// statement is not what this method believes it is. Committing would move history
		// onto a mark that never landed.
		return outcome, fmt.Errorf("repositorio de clientes: el cliente %s no se marcó como fusionado", merge.AbsorbedID)
	}

	if phoneMoves {
		if _, err := tx.ExecContext(ctx, claimTransferredPhone, absorbed.phone, merge.SurvivorID); err != nil {
			return outcome, fmt.Errorf("repositorio de clientes: transferir el teléfono: %w", err)
		}
		outcome.PhoneTransferred = true
	}
	if emailMoves {
		if _, err := tx.ExecContext(ctx, claimTransferredEmail, absorbed.email, merge.SurvivorID); err != nil {
			return outcome, fmt.Errorf("repositorio de clientes: transferir el email: %w", err)
		}
		outcome.EmailTransferred = true
	}

	if _, err := tx.ExecContext(ctx, insertClientMerge,
		merge.SurvivorID, merge.AbsorbedID, merge.ActorID, merge.Reason,
		outcome.TicketsMoved, outcome.BookingsMoved, outcome.AlertsMoved,
		boolToInt(outcome.PhoneTransferred), boolToInt(outcome.EmailTransferred)); err != nil {
		return outcome, fmt.Errorf("repositorio de clientes: registrar la fusión: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return outcome, fmt.Errorf("repositorio de clientes: confirmar la fusión: %w", err)
	}
	return outcome, nil
}

// readMergeRows loads both ends of the merge and reports the absence of either as
// the semantic error the panel renders, never as a database failure.
func readMergeRows(ctx context.Context, tx *sql.Tx, merge domain.ClientMerge) (mergeRow, mergeRow, error) {
	rows, err := tx.QueryContext(ctx, queryClientsForMerge, merge.SurvivorID, merge.AbsorbedID)
	if err != nil {
		return mergeRow{}, mergeRow{}, fmt.Errorf("repositorio de clientes: leer los clientes de la fusión: %w", err)
	}
	defer func() { _ = rows.Close() }()

	found := map[string]mergeRow{}
	for rows.Next() {
		var id string
		var phone, email, merged sql.NullString
		if err := rows.Scan(&id, &phone, &email, &merged); err != nil {
			return mergeRow{}, mergeRow{}, fmt.Errorf("repositorio de clientes: leer los clientes de la fusión: %w", err)
		}
		found[id] = mergeRow{phone: phone.String, email: email.String, merged: merged.String}
	}
	if err := rows.Err(); err != nil {
		return mergeRow{}, mergeRow{}, fmt.Errorf("repositorio de clientes: leer los clientes de la fusión: %w", err)
	}

	survivor, ok := found[merge.SurvivorID]
	if !ok {
		return mergeRow{}, mergeRow{}, domain.NewSemanticError(domain.CodeClientNotFound,
			"no existe el cliente que tiene que sobrevivir a la fusión")
	}
	absorbed, ok := found[merge.AbsorbedID]
	if !ok {
		return mergeRow{}, mergeRow{}, domain.NewSemanticError(domain.CodeClientNotFound,
			"no existe el cliente que se quiere fusionar")
	}
	return survivor, absorbed, nil
}

// affected runs one write and reports how many rows it changed.
func affected(ctx context.Context, tx *sql.Tx, statement string, args ...any) (int, error) {
	result, err := tx.ExecContext(ctx, statement, args...)
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(count), nil
}

// keptIdentifier is the value the absorbed row keeps: its own when it could not move,
// NULL when it handed it to the survivor. Both are stored values, never a computed
// join, so the row stays readable on its own after the merge.
func keptIdentifier(value string, moved bool) any {
	if value == "" || moved {
		return nil
	}
	return value
}

// boolToInt maps the outcome flags onto the audit row's 0/1 CHECK columns.
func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
