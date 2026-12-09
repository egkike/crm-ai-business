package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
)

// This file is the persistence adapter of the anonymous registration seam
// (RF3): the identifier pre-checks and the insert of a new clients row. It
// decides nothing — it reports the row it found, the conflict it hit, or the
// failure of the database.

// The existence and insert statements. Each one is a constant, parameterized
// with '?', and matched exclusively on natural identifiers.
//
// The client queries used to BE the resolver's constants (callerlookup.go), so the
// registration pre-check and §3.8 resolution could not disagree about who a
// caller-id is. Since F4 T7 the two questions differ on purpose, and each keeps one
// owner: resolution asks "who is writing?" and must never answer with a client that
// was absorbed into another (callerlookup.go filters merged rows), while this
// pre-check asks "is this identifier stored on a client row already?" — a question
// the merge does not change, because the absorbed row still holds every identifier it
// could not hand over. Answering "free" for a value that is stored would let a
// registration reach the INSERT and come back as a raw UNIQUE violation instead of
// the Spanish sentence RF3 promises.
const (
	queryAccountExistsByPhone = `SELECT EXISTS (SELECT 1 FROM accounts WHERE phone = ?)`
	queryAccountExistsByEmail = `SELECT EXISTS (SELECT 1 FROM accounts WHERE lower(email) = lower(?))`

	insertClient = `INSERT INTO clients (id, phone, email, display_name) VALUES (?, ?, ?, ?)`

	// queryClientExists is the ticket creation's client check (RF5): an internal
	// caller opening a ticket on behalf of a client must name a row that exists.
	queryClientExists = `SELECT EXISTS (SELECT 1 FROM clients WHERE id = ?)`

	// The registration pre-check's own predicates. They are byte-identical to the
	// resolver's minus the merged filter: an absorbed row still stores its identifiers,
	// and RF3's answer to "that identifier belongs to a client" is the same either way.
	queryClientIdentifierStoredByPhone = `SELECT id, display_name FROM clients WHERE phone = ? LIMIT 2`
	queryClientIdentifierStoredByEmail = `SELECT id, display_name FROM clients WHERE lower(email) = lower(?) LIMIT 2`

	// saveClientAddress stores the place a client shared (RF10, T7), replacing
	// whatever the row carried. The columns are the three migration 8 added and the
	// schema's CHECKs are the last word on their shape: a half-stored place never
	// lands here, whatever the caller did.
	//
	// updated_at moves with the write because the row's content changed: the panel
	// (F4) orders clients by activity, and a client that shared its address today is
	// not the client that registered a year ago.
	saveClientAddress = `
UPDATE clients
SET default_address = ?, default_lat = ?, default_lng = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = ?`

	// queryClientAddress reads the place back for the booking pre-fill. The
	// coordinates are scanned through nullable floats, so an unset pair stays
	// unset instead of collapsing to (0,0).
	queryClientAddress = `
SELECT default_address, default_lat, default_lng FROM clients WHERE id = ?`
)

// SQLite result codes the insert classifier needs. modernc.org/sqlite reports
// extended result codes, so a UNIQUE violation is 2067 (SQLITE_CONSTRAINT |
// (8 << 8)) and a primary-key violation is 1555 (SQLITE_CONSTRAINT | (6 << 8)).
//
// They are matched structurally (sqliteResultCode, owner.go) instead of through an
// import of the driver: this adapter must not depend on which SQLite binding the
// composition root opened.
const (
	sqliteConstraintUnique     = 2067
	sqliteConstraintPrimaryKey = 1555
)

// ClientsRepo is the SQLite adapter of the registration seam: it answers the
// identifier existence checks and inserts the new clients row.
//
// It implements usecase.ClientStore and usecase.AccountIdentifierChecker; the
// interface declarations stay with the consumer (internal/application/usecase),
// and the compilation of the composition root is what proves the port is
// satisfied.
type ClientsRepo struct {
	db *sql.DB
}

// NewClientsRepo wires the adapter to its database handle. A nil handle is a
// fail-closed configuration error, for the same reason NewCallerLookup refuses
// one: an adapter without a database can only fail, so it refuses to exist.
func NewClientsRepo(handle *sql.DB) (*ClientsRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio de clientes: se requiere una conexión a la base")
	}
	return &ClientsRepo{db: handle}, nil
}

// ClientExistsByID implements usecase.ClientDirectory: it reports whether a
// clients row carries this internal UUID.
//
// It answers for the internal primary key only, never for a natural identifier:
// the ticket use cases hold an id they resolved from the identity chain or from
// the arguments, and a natural identifier would drag the case-folding rules of
// RF3 into a question that has nothing to do with them.
func (r *ClientsRepo) ClientExistsByID(ctx context.Context, id string) (bool, error) {
	if id == "" {
		return false, errors.New("repositorio de clientes: se requiere el id del cliente")
	}

	var exists bool
	if err := r.db.QueryRowContext(ctx, queryClientExists, id).Scan(&exists); err != nil {
		return false, fmt.Errorf("repositorio de clientes: verificar el cliente: %w", err)
	}
	return exists, nil
}

// SaveClientAddress implements usecase.ClientAddressStore: it stores the place a
// client shared over WhatsApp (RF10: "pre-carga opcional desde
// clients.default_address (+ coordenadas si el Cliente compartió su ubicación por
// WhatsApp; la live location nunca se almacena)").
//
// An empty address is written as SQL NULL, which is what "the client no longer
// shares a place" means in the file; a coordinate pair travels only with an
// address, which the caller validates and the CHECKs re-assert.
//
// A row that does not exist is an ERROR, not a silent no-op: the only caller
// stores the place right after resolving the row, so finding nothing means the row
// vanished under it — a fact the caller must not read as "guardado".
func (r *ClientsRepo) SaveClientAddress(ctx context.Context, clientID string, place usecase.ClientAddress) error {
	if clientID == "" {
		return errors.New("repositorio de clientes: se requiere el id del cliente para guardar su dirección")
	}

	result, err := r.db.ExecContext(ctx, saveClientAddress,
		nullableAddress(place.Address), nullableCoordinate(place.Lat), nullableCoordinate(place.Lng), clientID)
	if err != nil {
		return fmt.Errorf("repositorio de clientes: guardar la dirección del cliente: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("repositorio de clientes: verificar la dirección guardada: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("repositorio de clientes: no existe el cliente %s", clientID)
	}
	return nil
}

// CreateClientWithAddress implements usecase.ClientPlaceRegistrar: it admits a NEW
// client row and stores the place it declared in ONE transaction.
//
// The advisory this closes (R4-001/R3-001 of the T7 review, review-4752ce9307f33209)
// was the two-statement shape: CreateClient committed the row and SaveClientAddress
// wrote the place after it, so a failure in between registered a client with no stored
// address — a state a reader cannot distinguish from a client that never shared a
// place, answered with an internal error. Here the second statement reuses the same
// saveClientAddress constant, and its failure rolls the insert back with it.
//
// The place is NOT re-validated here: the shape of a place (pair, ranges, address)
// belongs to usecase.ClientAddress.Validate, and the schema CHECKs are the last word on
// what the columns accept — the same division SaveClientAddress already documents. The
// conflict classification is the insert's: a UNIQUE violation on a natural identifier
// still surfaces as *dto.IdentifierTakenError, the type the registration chain renders
// as its Spanish rejection.
func (r *ClientsRepo) CreateClientWithAddress(ctx context.Context, client dto.NewClient, place usecase.ClientAddress) error {
	if err := validateNewClient(client); err != nil {
		return err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("repositorio de clientes: abrir el registro del cliente: %w", err)
	}
	// A returned error rolls back; an explicit commit is what makes the two statements
	// one unit, so the deferred rollback is the safety net and never the happy path.
	defer func() { _ = tx.Rollback() }()

	phone, email := identifierColumns(client)
	if _, err := tx.ExecContext(ctx, insertClient, client.ID, phone, email, client.DisplayName); err != nil {
		if taken, ok := identifierTaken(client.Channel, err); ok {
			return taken
		}
		return fmt.Errorf("repositorio de clientes: insertar el cliente: %w", err)
	}

	saved, err := tx.ExecContext(ctx, saveClientAddress,
		nullableAddress(place.Address), nullableCoordinate(place.Lat), nullableCoordinate(place.Lng), client.ID)
	if err != nil {
		return fmt.Errorf("repositorio de clientes: guardar la dirección del cliente: %w", err)
	}
	affected, err := saved.RowsAffected()
	if err != nil {
		return fmt.Errorf("repositorio de clientes: verificar la dirección guardada: %w", err)
	}
	if affected != 1 {
		// The row was inserted by this very transaction, so the UPDATE must have found
		// it. Zero rows means the write is not what this method believes it is, and
		// committing would store a client without its place.
		return fmt.Errorf("repositorio de clientes: la dirección del cliente %s no se escribió", client.ID)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("repositorio de clientes: confirmar el registro del cliente: %w", err)
	}
	return nil
}

// ClientAddressByID implements usecase.ClientAddressReader: it answers the place a
// client shared, or found=false when the row carries none.
//
// found=false is returned for BOTH "no such client" and "the client never shared a
// place": the only consumer is the appointment pre-fill, and for it both mean the
// same thing — there is nothing to pre-fill, so the booking keeps what it was
// given (and the domain still rejects a domicilio without address).
func (r *ClientsRepo) ClientAddressByID(ctx context.Context, clientID string) (usecase.ClientAddress, bool, error) {
	if clientID == "" {
		return usecase.ClientAddress{}, false, errors.New("repositorio de clientes: se requiere el id del cliente para leer su dirección")
	}

	var address sql.NullString
	var lat, lng sql.NullFloat64
	err := r.db.QueryRowContext(ctx, queryClientAddress, clientID).Scan(&address, &lat, &lng)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return usecase.ClientAddress{}, false, nil
	case err != nil:
		return usecase.ClientAddress{}, false, fmt.Errorf("repositorio de clientes: leer la dirección del cliente: %w", err)
	}

	place := usecase.ClientAddress{
		Address: address.String,
		Lat:     floatPointer(lat),
		Lng:     floatPointer(lng),
	}
	if place.Absent() {
		return usecase.ClientAddress{}, false, nil
	}
	return place, true, nil
}

// nullableAddress maps the carrier's empty address to SQL NULL. A blank address is
// never stored: the column's CHECKs reject a blank one next to coordinates, and
// "no address" is a fact the file states as NULL.
func nullableAddress(address string) any {
	if strings.TrimSpace(address) == "" {
		return nil
	}
	return address
}

// nullableCoordinate maps an optional coordinate to the column: absent is NULL,
// never 0 (0 is a real latitude, the equator).
func nullableCoordinate(coordinate *float64) any {
	if coordinate == nil {
		return nil
	}
	return *coordinate
}

// floatPointer maps a nullable REAL column back to the carrier's optional
// coordinate.
func floatPointer(value sql.NullFloat64) *float64 {
	if !value.Valid {
		return nil
	}
	coordinate := value.Float64
	return &coordinate
}

// AccountIdentifierExists implements usecase.AccountIdentifierChecker: it
// reports whether an accounts row carries the identifier on the given channel,
// whether that account is active or not.
//
// is_active is deliberately absent from the predicate: an inactive account still
// owns its identifier, and a client registered on top of it would forge an
// identity the operator believes to be parked (PRD §3.8, "sin auto-registro de
// internos").
func (r *ClientsRepo) AccountIdentifierExists(ctx context.Context, channel dto.Channel, identifier string) (bool, error) {
	query, err := accountExistsQuery(channel)
	if err != nil {
		return false, err
	}
	if identifier == "" {
		return false, errors.New("repositorio de clientes: se requiere un identificador para verificar la cuenta")
	}

	var exists bool
	if err := r.db.QueryRowContext(ctx, query, identifier).Scan(&exists); err != nil {
		return false, fmt.Errorf("repositorio de clientes: verificar la cuenta: %w", err)
	}
	return exists, nil
}

// ClientByIdentifier implements usecase.ClientStore: it returns the single
// clients row that carries the identifier on the given channel.
//
// Phone matching is byte-exact (the column's BINARY collation) and e-mail
// matching folds with SQLite's lower(), which is the same expression the UNIQUE
// index enforces — the same predicates internal/repository/callerlookup.go uses,
// so "resolves as this client" and "is this client's identifier" cannot diverge.
//
// Two matching rows are impossible under the UNIQUE indexes; detecting them
// anyway keeps a corrupted or hand-edited file from being read as whichever row
// SQLite returned first (PRD §3.7: "0 o 1, nunca ambiguo").
func (r *ClientsRepo) ClientByIdentifier(ctx context.Context, channel dto.Channel, identifier string) (dto.ClientRecord, bool, error) {
	query, err := clientByIdentifierQuery(channel)
	if err != nil {
		return dto.ClientRecord{}, false, err
	}
	if identifier == "" {
		return dto.ClientRecord{}, false, errors.New("repositorio de clientes: se requiere un identificador para buscar el cliente")
	}

	rows, err := r.db.QueryContext(ctx, query, identifier)
	if err != nil {
		return dto.ClientRecord{}, false, fmt.Errorf("repositorio de clientes: consultar clients: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var found []dto.ClientRecord
	for rows.Next() {
		var record dto.ClientRecord
		if err := rows.Scan(&record.ID, &record.DisplayName); err != nil {
			return dto.ClientRecord{}, false, fmt.Errorf("repositorio de clientes: leer clients: %w", err)
		}
		found = append(found, record)
	}
	if err := rows.Err(); err != nil {
		return dto.ClientRecord{}, false, fmt.Errorf("repositorio de clientes: leer clients: %w", err)
	}

	switch len(found) {
	case 0:
		return dto.ClientRecord{}, false, nil
	case 1:
		return found[0], true, nil
	default:
		return dto.ClientRecord{}, false, fmt.Errorf("clientes ambiguos: %d filas de clients para un identificador natural (se espera 0 o 1)", len(found))
	}
}

// CreateClient implements usecase.ClientStore. The row fills exactly one natural
// identifier column — the channel that admitted the client — and leaves the
// other NULL (PRD RF3: WhatsApp-first creates with phone, e-mail-first creates
// with email and phone NULL).
//
// A UNIQUE violation on a natural identifier is mapped to
// *dto.IdentifierTakenError, which is the application layer's signal to render
// the Spanish rejection and to fire the duplicate hook. Both uniqueness rules
// land there: the column UNIQUE (clients.phone, clients.email) and the
// lower(email) index (clients_email_lower_uniq) report the same result code, so
// the classifier maps by channel rather than by constraint name.
//
// A primary-key violation is NOT an identifier conflict and stays an internal
// error: it means the generated UUID collided, which is a defect of the ID
// generator, not a claim to reject semantically.
func (r *ClientsRepo) CreateClient(ctx context.Context, client dto.NewClient) error {
	if err := validateNewClient(client); err != nil {
		return err
	}

	phone, email := identifierColumns(client)
	if _, err := r.db.ExecContext(ctx, insertClient, client.ID, phone, email, client.DisplayName); err != nil {
		if taken, ok := identifierTaken(client.Channel, err); ok {
			return taken
		}
		return fmt.Errorf("repositorio de clientes: insertar el cliente: %w", err)
	}
	return nil
}

// identifierColumns maps the channel to the column pair of the insert: the
// identifier goes to its column and the other one stays SQL NULL (an empty
// string is not an identifier, so it is never written).
func identifierColumns(client dto.NewClient) (phone, email sql.NullString) {
	identifier := sql.NullString{String: client.Identifier, Valid: true}
	if client.Channel == dto.ChannelEmail {
		return sql.NullString{}, identifier
	}
	return identifier, sql.NullString{}
}

// validateNewClient rejects an incomplete row before it reaches the database.
// These are programming errors (the application layer builds the row), so they
// are internal and stay untranslated — except for the channel, whose validity
// decides which column would be written.
func validateNewClient(client dto.NewClient) error {
	if client.ID == "" {
		return errors.New("repositorio de clientes: el cliente a crear no tiene id interno")
	}
	if client.Identifier == "" {
		return errors.New("repositorio de clientes: el cliente a crear no tiene identificador")
	}
	if !client.Channel.Valid() {
		return fmt.Errorf("repositorio de clientes: canal desconocido %q", string(client.Channel))
	}
	return nil
}

// identifierTaken classifies a failed insert: it returns the typed conflict when
// a natural identifier is already taken, and ok=false when the failure is
// something else (which the caller must keep as an internal error).
func identifierTaken(channel dto.Channel, err error) (*dto.IdentifierTakenError, bool) {
	if !isUniqueViolation(err) {
		return nil, false
	}
	return &dto.IdentifierTakenError{Channel: channel, Constraint: constraintOf(channel)}, true
}

// sqliteCoder is the minimal surface of a driver error this adapter needs: the
// SQLite result code. Matching it structurally keeps the adapter free of a
// driver import while still classifying by code when the driver reports one.
type sqliteCoder interface {
	Code() int
}

// isUniqueViolation reports whether err is a UNIQUE constraint violation of a
// natural identifier, which is the only conflict the seam translates.
//
// The CLASS comes from the driver's extended result code and never from its text
// (backlog rows R3-error-text-coupling and R1-owner-unique-phrasing-coupling):
// 2067 is a uniqueness collision, 1555 is the primary key — the generated UUID,
// never an identifier claim — and everything else (a CHECK, a NOT NULL, a
// trigger's RAISE(ABORT) at 1811, a code a future driver adds) is not a collision
// at all, so the caller keeps it as an internal error. A driver that reported only
// the unextended SQLITE_CONSTRAINT would answer false here: the degradation is an
// internal error, never a wrong claim about an identifier.
//
// WHICH identifier collided is not a question this function has to answer, and no
// read is needed for it: the insert fills exactly ONE natural identifier column —
// the channel that admitted the client, whose other column stays NULL — so
// identifierTaken names the constraint from the channel, which is the caller's own
// input.
func isUniqueViolation(err error) bool {
	code, ok := sqliteResultCode(err)
	if !ok {
		return false
	}
	switch code {
	case sqliteConstraintUnique:
		return true
	case sqliteConstraintPrimaryKey:
		// The generated UUID collided: never an identifier claim.
		return false
	}
	return false
}

// constraintOf names the schema constraint a channel's uniqueness is enforced
// by. It is diagnostics for the internal error chain and never reaches a client.
func constraintOf(channel dto.Channel) string {
	if channel == dto.ChannelEmail {
		return "clients_email_lower_uniq"
	}
	return "clients.phone"
}

// accountExistsQuery returns the existence statement of a channel, or an error
// for a channel the product does not know (fail-closed).
func accountExistsQuery(channel dto.Channel) (string, error) {
	switch channel {
	case dto.ChannelPhone:
		return queryAccountExistsByPhone, nil
	case dto.ChannelEmail:
		return queryAccountExistsByEmail, nil
	default:
		return "", fmt.Errorf("repositorio de clientes: canal desconocido %q", string(channel))
	}
}

// clientByIdentifierQuery returns the existence probe of a channel: is this natural
// identifier stored on a client row, merged or not. See the file comment above for why
// this is no longer the resolver's predicate.
func clientByIdentifierQuery(channel dto.Channel) (string, error) {
	switch channel {
	case dto.ChannelPhone:
		return queryClientIdentifierStoredByPhone, nil
	case dto.ChannelEmail:
		return queryClientIdentifierStoredByEmail, nil
	default:
		return "", fmt.Errorf("repositorio de clientes: canal desconocido %q", string(channel))
	}
}
