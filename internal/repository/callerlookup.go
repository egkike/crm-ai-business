// Package repository holds the persistence adapters of the product: the SQLite
// implementations of the domain ports (AGENTS.md layer map). It is the only
// package allowed to speak SQL, and it speaks it exclusively through
// parameterized statements.
//
// The package intentionally exposes carriers, not decisions: an adapter finds
// the row and maps its columns. Every authorization decision (valid role,
// present internal id, enabled account) belongs to internal/auth, which
// re-asserts it on top of whatever the adapter returned.
package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/egkike/crm-ai-business/internal/auth"
)

// The lookup statements. Each one is a constant, parameterized with '?', and
// matched exclusively on natural identifiers — never on a caller-supplied
// role, mode or hint, because there is no parameter that could carry one.
//
// Phone comparisons use the column's default BINARY collation: the caller-id
// must equal the stored value byte for byte (PRD §3.8, "sin normalización").
// E-mail comparisons fold with SQLite's built-in lower(), which is the same
// expression the UNIQUE index enforces, so "matches the index" and "matches at
// resolution" cannot diverge.
const (
	queryAccountByPhone = `SELECT id, display_name, role, is_active FROM accounts WHERE phone = ? LIMIT 2`
	queryAccountByEmail = `SELECT id, display_name, role, is_active FROM accounts WHERE lower(email) = lower(?) LIMIT 2`
	// The client predicates carry one condition the account ones do not:
	// `merged_into IS NULL`. A merged client (F4 T7) keeps its history and every
	// identifier it could not hand over, so without this filter a row that no longer
	// answers would still capture the messages written to it — the shadow the advisory
	// R1-enabled-shadow describes. Resolution asks "who is writing?", and the answer can
	// never be a row that was absorbed into another.
	queryClientByPhone = `SELECT id, display_name FROM clients WHERE phone = ? AND merged_into IS NULL LIMIT 2`
	queryClientByEmail = `SELECT id, display_name FROM clients WHERE lower(email) = lower(?) AND merged_into IS NULL LIMIT 2`

	// accountExistsByID is the existence probe of the area assignment (RF7: the
	// Owner "les asigna staff"). It reads one row of the primary key and decides
	// nothing: whether the account is the right one is the use case's question.
	accountExistsByID = `SELECT 1 FROM accounts WHERE id = ?`
)

// CallerLookup is the SQLite adapter of auth.CallerLookup: it resolves a
// verbatim caller-id to the row it belongs to (accounts or clients) and maps
// it to an auth.Identity.
//
// Precedence is accounts first, then clients. The internal team's rows are the
// privileged identities and the internal Telegram bot resolves them by the
// signal-verified phone the operator shares; a clients row carrying the same
// natural identifier is the same human seen as a customer — a merge candidate
// (the RF3 'posible-duplicado' alert), not a competing identity. Resolving the
// account first keeps an operator's own toolset reachable; the inverse would
// silently demote an operator to a client, and an internal phone is not a
// self-registrable identifier (PRD §3.8 forbids internal self-registration),
// so the clients row cannot shadow a real account.
type CallerLookup struct {
	db *sql.DB
}

// NewCallerLookup wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error: an identity adapter without a database can
// only reject, so it refuses to exist instead of pretending.
func NewCallerLookup(handle *sql.DB) (*CallerLookup, error) {
	if handle == nil {
		return nil, errors.New("repositorio de identidad: se requiere una conexión a la base")
	}
	return &CallerLookup{db: handle}, nil
}

// LookupCaller implements auth.CallerLookup.
//
// It returns auth.ErrCallerNotFound when neither table has the row, a wrapped
// internal error for any database failure, ambiguity or corrupt role, and the
// mapped identity otherwise. The adapter never decides whether the identity may
// act: CallerResolver owns that chain.
func (l *CallerLookup) LookupCaller(ctx context.Context, callerID string) (auth.Identity, error) {
	// Defense in depth: the resolver rejects an empty caller-id before it ever
	// queries, and an empty string must never match a malformed row that stored
	// '' instead of NULL.
	if callerID == "" {
		return auth.Identity{}, auth.ErrCallerNotFound
	}

	account, found, err := matchRow(ctx, l.db, accountLookup, callerID)
	if err != nil {
		return auth.Identity{}, err
	}
	if found {
		return accountIdentity(account)
	}

	client, found, err := matchRow(ctx, l.db, clientLookup, callerID)
	if err != nil {
		return auth.Identity{}, err
	}
	if found {
		// A clients row has no is_active flag: per the port's contract it is
		// reported as enabled, and the only role it can carry is client.
		return auth.Identity{ID: client.id, Name: client.name, Role: auth.RoleClient, Enabled: true}, nil
	}

	// Ninguna tabla respondió. Esta sentencia es el único lugar donde se produce
	// el centinela: el camino por consulta reporta "no hay fila" como
	// found == false, nunca como error, así que un fallo de lectura no puede
	// volverse "no encontrado".
	return auth.Identity{}, auth.ErrCallerNotFound
}

// AccountExistsByID reports whether an accounts row carries this internal UUID
// (domain.AccountDirectory).
//
// It is one existence probe on the primary key: the caller (the area assignment of
// RF7) needs to tell "that account does not exist" apart from "that account is not
// a member", and answering it here keeps a foreign-key violation from reaching the
// Owner as an internal error.
func (l *CallerLookup) AccountExistsByID(ctx context.Context, id string) (bool, error) {
	if id == "" {
		return false, errors.New("repositorio de identidad: se requiere el id de la cuenta")
	}

	var found int
	if err := l.db.QueryRowContext(ctx, accountExistsByID, id).Scan(&found); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("repositorio de identidad: verificar la cuenta: %w", err)
	}
	return true, nil
}

// accountRow is the column carrier of an accounts match.
type accountRow struct {
	id     string
	name   string
	role   string
	active int64
}

// clientRow is the column carrier of a clients match.
type clientRow struct {
	id   string
	name string
}

// rowDecoder reads the columns a lookup query selects into its row carrier: the
// column set belongs to the statement, so the decoder is the only place that
// knows it.
type rowDecoder[T any] func(*sql.Rows) (T, error)

// decodeAccount scans the four columns of an accounts query.
func decodeAccount(rows *sql.Rows) (accountRow, error) {
	var row accountRow
	if err := rows.Scan(&row.id, &row.name, &row.role, &row.active); err != nil {
		return accountRow{}, err
	}
	return row, nil
}

// decodeClient scans the two columns of a clients query.
func decodeClient(rows *sql.Rows) (clientRow, error) {
	var row clientRow
	if err := rows.Scan(&row.id, &row.name); err != nil {
		return clientRow{}, err
	}
	return row, nil
}

// lookupTarget describes one table's resolution as data: the table it reads
// (diagnostics only, never part of a statement), the statements to try in order
// and the decoder of their columns.
//
// It groups the three facts in one value so a call site cannot swap the table
// with the caller-id when it invokes matchRow — both are strings, and a swap
// would compile while corrupting the diagnostics.
type lookupTarget[T any] struct {
	table   string
	queries []string
	decode  rowDecoder[T]
}

// accountLookup and clientLookup are the resolution order inside each table: the
// WhatsApp-style phone match first, the e-mail match second. Both columns are
// UNIQUE, so at most one of them can answer for a given caller-id.
var (
	accountLookup = lookupTarget[accountRow]{
		table:   "accounts",
		queries: []string{queryAccountByPhone, queryAccountByEmail},
		decode:  decodeAccount,
	}
	clientLookup = lookupTarget[clientRow]{
		table:   "clients",
		queries: []string{queryClientByPhone, queryClientByEmail},
		decode:  decodeClient,
	}
)

// matchRow is the single query path of identity resolution: it runs one table's
// statements in order against the verbatim caller-id and returns the row of the
// first statement that answers.
//
// The two outcomes a reader must never confuse are explicit in the return tuple
// instead of being reconstructed from the order in which the statements happen
// to be asked: err == nil with found == false is "ninguna fila coincide con este
// caller-id" — the semantic outcome the resolver turns into the registration
// loop — while a non-nil error means the statement could not run, or answered
// with more than one row, and is always internal. auth.ErrCallerNotFound is
// deliberately not a control signal on this path: the sentinel is produced
// exactly once, at the boundary in LookupCaller, so a failed read can never be
// read back as "no encontrado" (backlog R2-001/R3-002, review 31ae9e99067acc33).
//
// Two rows are impossible under the UNIQUE indexes; detecting them anyway keeps a
// corrupted or hand-edited file from being resolved to whichever row SQLite
// happened to return first (PRD §3.7: "0 o 1, nunca ambiguo").
func matchRow[T any](ctx context.Context, db *sql.DB, target lookupTarget[T], callerID string) (T, bool, error) {
	var zero T

	// scan runs one statement to completion and returns every row it answered
	// with. The rows are closed per statement, so a statement that failed does not
	// stay open while the next one runs.
	scan := func(query string) ([]T, error) {
		rows, err := db.QueryContext(ctx, query, callerID)
		if err != nil {
			return nil, fmt.Errorf("repositorio de identidad: consultar %s: %w", target.table, err)
		}
		defer func() { _ = rows.Close() }()

		var matched []T
		for rows.Next() {
			row, err := target.decode(rows)
			if err != nil {
				return nil, fmt.Errorf("repositorio de identidad: leer %s: %w", target.table, err)
			}
			matched = append(matched, row)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("repositorio de identidad: leer %s: %w", target.table, err)
		}
		return matched, nil
	}

	for _, query := range target.queries {
		matched, err := scan(query)
		if err != nil {
			return zero, false, err
		}
		switch len(matched) {
		case 0:
			// Esta consulta corrió y no respondió nada: la siguiente puede
			// responder. "No hay fila" es esta rama — el bucle continúa y nada se
			// reporta como fallo.
		case 1:
			return matched[0], true, nil
		default:
			return zero, false, fmt.Errorf("identidad ambigua: %d filas de %s para un identificador natural (se espera 0 o 1)", len(matched), target.table)
		}
	}

	return zero, false, nil
}

// accountIdentity maps an accounts row to an auth.Identity.
//
// The role is taken from the database verbatim and only accepted if auth.Role
// recognizes it (T3 advisory R1-lookup: the adapter is the last line of
// defense, so it never invents a role and never defaults one). The CHECK
// constraint of the DDL makes an unknown value unreachable through normal
// writes; a hand-edited file is caught here.
//
// is_active is mapped strictly: only the value 1 means enabled, so any other
// stored value fails closed into a disabled account instead of a grant.
func accountIdentity(row accountRow) (auth.Identity, error) {
	role := auth.Role(row.role)
	if !role.Valid() {
		return auth.Identity{}, fmt.Errorf("repositorio de identidad: la cuenta resuelta tiene un rol desconocido (%q)", row.role)
	}
	return auth.Identity{
		ID:      row.id,
		Name:    row.name,
		Role:    role,
		Enabled: row.active == 1,
	}, nil
}
