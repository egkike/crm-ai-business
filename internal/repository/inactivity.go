package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of RF12's inactivity reminder (PRD §3.7
// `alerts`, kind 'inactividad'): the scan of the clients that have been absent for
// longer than the configured threshold, and the insert with its dedupe.
//
// It decides nothing about the RULE. How many days the threshold is, and whether
// there is a threshold at all, belongs to the application layer (the profile read);
// here the cutoff arrives already computed. What the adapter owns is what only SQL
// can answer safely:
//
//   - the DERIVED activity instant. There is no `last_activity` column and there is
//     not going to be one (a stored stamp has to be re-written by every writer that
//     touches a client's history, and one missed writer would resurrect a reminder
//     for a present client), so the instant is the GREATEST of the five sources the
//     port documents — registration as the floor, and a FUTURE 'activa' appointment
//     counting as engagement,
//   - the soft-merge exclusion: an absorbed client no longer resolves, so it must
//     never produce a reminder,
//   - the DEDUPE, because it has to be applied by the statement that writes the row
//     (a scan and an insert separated by a round trip can both observe "no alert
//     yet").

// # Costo del barrido a la escala declarada (backlog row R3-003, review-41a737441d4ac8aa)
//
// Medido el 2026-12-26 sobre la sonda de techo (internal/db/volume_test.go: 10k clientes, 100k
// tickets con sus 100k eventos): el barrido responde en ~445 ms crudos, 431 ms normalizados
// contra la máquina de referencia, contra el presupuesto declarado de 200 ms. La fila tenía una
// medición a 2k/4k/8k (~25,2 ms) que no era una compuerta; a la escala declarada NO entra en el
// techo sin índice, y un índice es una migración: este adaptador no crea esquema y su dueño es
// Migración 13 (T7).
//
// Lo que cuesta: las dos ramas de `tickets` (created_at y updated_at) lo recorren entero dos
// veces, la rama de `ticket_events` resuelve client_id con 100k búsquedas por clave primaria en
// `tickets` y el GROUP BY agrupa ~300k filas. Índices candidatos para T7 (ninguno existe hoy):
//
//   - `tickets (client_id, updated_at)` y `tickets (client_id, created_at)`: los dos MAX por
//     client_id se resuelven con recorridos de índice cubiertos, sin leer la tabla;
//   - `ticket_events (ticket_id, created_at)`: los instantes de evento quedan cubiertos por
//     ticket;
//   - `tickets (id, client_id)`: lookup por id cubierto si el planner conduce la rama de eventos
//     desde `ticket_events`.
//
// Hasta que Migración 13 los cree, el barrido sigue documentado sin compuerta propia; el probe
// «barrido de inactividad» de internal/db/volume_test.go se activa con los índices en la misma
// unidad que los cree y con el mismo presupuesto de 200 ms.

const (
	// selectInactiveClients is the sweep's scan, in ONE prepared statement: no
	// caller value ever reaches the SQL text (the cutoff travels as '?'), and the
	// aggregation cannot be split across round trips without changing what "the
	// activity of a client" means between two queries.
	//
	// client_activity folds the five sources into one instant per client with MAX
	// over a UNION ALL: registration is deliberately NOT a member of the union,
	// because it is the FLOOR (a client with no history at all is judged by
	// clients.created_at and nobody is born already inactive).
	//
	// Both ticket instants are members: `created_at` is the moment the client came in
	// and `updated_at` is the moment the business last worked on their ticket, which
	// is exactly the activity RF12 measures — leaving it out would call a client
	// inactive while the business is attending them.
	//
	// The outer CASE does two things a plain COALESCE could not:
	//
	//   - it applies the floor (an activity older than the registration is not
	//     activity), and
	//   - it fills the clients that have no history at all.
	//
	// The CASE is REPEATED in the WHERE instead of filtering on the alias because
	// SQLite does not accept a SELECT-list alias there; repeating the expression is
	// what keeps the two in lockstep, and the comparison is STRICT (`<`) so a client
	// whose activity lands exactly on the cutoff is NOT inactive.
	//
	// merged_into IS NOT NULL excludes the absorbed rows (RF3's soft merge): an
	// absorbed client cannot be delivered to, so the survivor carries the history.
	// The order (activity_at, id) makes two passes over the same data read alike,
	// which is what lets a sweep be re-run and compared.
	//
	// The two label columns are the LAST two, and they are projections of the row the
	// join already reads: `clients.display_name` verbatim (the empty string is a
	// client whose channel carried no name, which the screen phrases) and the natural
	// identifier the identity model resolves per channel — the phone, or the e-mail
	// when the row has no phone, and the empty string when it has neither. They are
	// RAW: masking is the application layer's job (auth.MaskIdentifier), never this
	// adapter's (see domain.ClientActivity.Identifier).
	//
	// The phone test strips the whitespace a channel can leave in the column and not a
	// bare `<> ''` (review R3-inline-1): a phone of only blanks names nobody, and
	// without the TRIM it would win the COALESCE over the e-mail and reach the report
	// as a cell of spaces. The character set is explicit because SQLite's one-argument
	// TRIM removes spaces only, and a tab or a newline is the same non-identifier.
	selectInactiveClients = `
WITH client_activity AS (
    SELECT client_id, MAX(at) AS at
    FROM (
        SELECT client_id, created_at AS at FROM tickets
        UNION ALL
        SELECT client_id, updated_at AS at FROM tickets
        UNION ALL
        SELECT t.client_id, e.created_at AS at FROM ticket_events e JOIN tickets t ON t.id = e.ticket_id
        UNION ALL
        SELECT client_id, created_at AS at FROM bookings
        UNION ALL
        SELECT client_id, starts_at AS at FROM bookings WHERE state = 'activa'
    )
    GROUP BY client_id
)
SELECT c.id,
       CASE WHEN a.at IS NULL OR a.at < c.created_at THEN c.created_at ELSE a.at END AS activity_at,
       c.display_name,
       COALESCE(NULLIF(TRIM(c.phone, ' ' || char(9) || char(10) || char(13)), ''), c.email, '')
FROM clients c
LEFT JOIN client_activity a ON a.client_id = c.id
WHERE c.merged_into IS NULL
  AND (CASE WHEN a.at IS NULL OR a.at < c.created_at THEN c.created_at ELSE a.at END) < ?
ORDER BY activity_at, c.id`

	// insertInactivityAlert is the reminder insert WITH its dedupe: it writes only
	// when no alert of the same kind already carries this (client, activity instant),
	// in state pending OR sent.
	//
	// The instant is read out of the payload with json_extract, whose two arguments
	// are BOUND: the client id and the instant are data, never SQL text. The pair is
	// the right key — and the client alone is not — because a client that STAYS
	// inactive never re-alerts (its derived instant does not move) while a client that
	// becomes active again and later crosses the threshold a SECOND time must be told
	// again (the new activity produced a new instant).
	//
	// 'inactividad' is spelled literally here, exactly like 'overdue' in the overdue
	// insert: it is the identity of this statement, not a value a caller supplies.
	insertInactivityAlert = `
INSERT INTO alerts (id, kind, client_id, payload)
SELECT ?, 'inactividad', ?, ?
WHERE NOT EXISTS (
    SELECT 1 FROM alerts
    WHERE kind = 'inactividad'
      AND client_id = ?
      AND json_extract(payload, '$.activity_at') = ?
)`
)

// InactivityRepo is the SQLite adapter of RF12's inactivity reminder (satisfied by
// domain.InactivityStore).
type InactivityRepo struct {
	db *sql.DB
}

// NewInactivityRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error: an adapter without a database can only fail.
func NewInactivityRepo(handle *sql.DB) (*InactivityRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de inactividad: se requiere una conexión a la base")
	}
	return &InactivityRepo{db: handle}, nil
}

// ListInactiveClients returns the clients whose derived activity instant is strictly
// before cutoff, oldest activity first.
func (r *InactivityRepo) ListInactiveClients(ctx context.Context, cutoff string) ([]domain.InactiveClient, error) {
	if strings.TrimSpace(cutoff) == "" {
		return nil, errors.New("repositorio de inactividad: se requiere el instante del barrido")
	}

	rows, err := r.db.QueryContext(ctx, selectInactiveClients, cutoff)
	if err != nil {
		return nil, fmt.Errorf("repositorio de inactividad: listar los clientes inactivos: %w", err)
	}
	defer func() { _ = rows.Close() }()

	clients := make([]domain.InactiveClient, 0, 8)
	for rows.Next() {
		var client domain.InactiveClient
		if err := rows.Scan(&client.ClientID, &client.ActivityAt, &client.DisplayName, &client.Identifier); err != nil {
			return nil, fmt.Errorf("repositorio de inactividad: leer un cliente inactivo: %w", err)
		}
		clients = append(clients, client)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repositorio de inactividad: leer los clientes inactivos: %w", err)
	}
	return clients, nil
}

// InsertInactivityAlert enqueues one reminder unless the same (client, activity
// instant) is already queued or already delivered.
//
// The INSERT ... WHERE NOT EXISTS is a single statement, so the decision and the
// write cannot interleave with another sweep: two ticks racing on the same client
// produce one reminder.
func (r *InactivityRepo) InsertInactivityAlert(ctx context.Context, alert domain.Alert, activityAt string) (bool, error) {
	if err := validateAlert(alert); err != nil {
		return false, err
	}
	// The statement spells 'inactividad' itself (it is the identity of this write, and
	// its dedupe is that kind's key), so a caller passing another kind is a programming
	// error, not a request this method can honour.
	if alert.Kind != domain.AlertKindInactivity {
		return false, fmt.Errorf("repositorio de inactividad: InsertInactivityAlert sólo encola inactividad (%q)", alert.Kind)
	}

	payload, err := eventPayload(alert.Payload)
	if err != nil {
		return false, fmt.Errorf("repositorio de inactividad: insertar el recordatorio: %w", err)
	}
	clientID, payloadInstant, err := inactivityKey(payload)
	if err != nil {
		return false, err
	}
	// The dedupe key is ONE fact, so it cannot be spelled twice and disagree: the
	// statement compares the stored instant with the argument while the row carries
	// the payload, and a mismatch would write a reminder the next pass could not
	// dedupe against. It is a programming error, never a semantic rejection.
	if clientID != alert.ClientID || payloadInstant != activityAt {
		return false, errors.New("repositorio de inactividad: la clave del recordatorio no coincide con su payload")
	}

	result, err := r.db.ExecContext(ctx, insertInactivityAlert,
		alert.ID,
		alert.ClientID,
		payload,
		alert.ClientID,
		activityAt,
	)
	if err != nil {
		return false, fmt.Errorf("repositorio de inactividad: insertar el recordatorio: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio de inactividad: confirmar el recordatorio: %w", err)
	}
	return affected > 0, nil
}

// inactivityKey reads the dedupe key out of the reminder payload. The two values are
// what the statement compares with json_extract, so they are extracted here once and
// bound — the adapter never searches the JSON text for them.
func inactivityKey(payload string) (clientID, activityAt string, err error) {
	var document struct {
		ClientID   string `json:"client_id"`
		ActivityAt string `json:"activity_at"`
	}
	if err := json.Unmarshal([]byte(payload), &document); err != nil {
		return "", "", fmt.Errorf("repositorio de inactividad: leer la clave del recordatorio: %w", err)
	}
	if document.ClientID == "" || document.ActivityAt == "" {
		return "", "", errors.New("repositorio de inactividad: el payload de un recordatorio requiere client_id y activity_at")
	}
	return document.ClientID, document.ActivityAt, nil
}
