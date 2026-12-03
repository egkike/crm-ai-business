package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
)

// This file is the client's OWN place (RF10, T7): the address and coordinates a
// person shared over WhatsApp, which the registration seam stores and the
// appointment pre-fill reads.
//
// # Why it is a place and not a booking field
//
// RF10 books an appointment at "bookings.address con pre-carga opcional desde
// clients.default_address (+ coordenadas si el Cliente compartió su ubicación por
// WhatsApp; la live location nunca se almacena)". The client's address therefore
// has to exist BEFORE any appointment does, and it belongs to the person: one
// stored place serves every domicilio and every delivery, and it survives each of
// them. The booking row keeps a FROZEN copy (the address the staff was actually
// sent to), which is why the pre-fill copies instead of referencing.
//
// # Where the validation lives
//
// Here, and only here. The transport decodes types (a string where a number
// belongs is a protocol error) and the file rejects what it can reject, but the
// business rule — a coordinate pair, its ranges, and coordinates only together
// with an address — is phrased once, in Spanish, by Validate. The rules mirror
// domain.Booking's address rules on purpose: the same place must not be
// acceptable on a client row and unacceptable on the appointment it prefills.

// ClientAddress is a place a client shared: the address it can be reached at and,
// when the channel delivered them, its coordinates.
//
// The zero value means "no place at all", which is the state of a client that
// never shared one — never a place at (0,0), which would be a real coordinate in
// the Gulf of Guinea.
type ClientAddress struct {
	// Address is the address as the person wrote or dictated it. It is stored
	// verbatim: no normalization, no geocoding, no interpretation (the staff reads
	// it to travel there).
	Address string

	// Lat and Lng are the coordinates frozen from the shared location. They travel
	// as a pair and only together with an address.
	Lat *float64
	Lng *float64
}

// Absent reports whether nothing about a place was declared: no address and no
// coordinates. It is the "the request said nothing" case, which must keep the
// previous behaviour instead of entering the validation (a caller that sends no
// address at all is not sending a malformed one).
func (a ClientAddress) Absent() bool {
	return a.Address == "" && a.Lat == nil && a.Lng == nil
}

// Empty reports whether the address itself carries no text (empty or only
// spaces). A blank address with coordinates is NOT absent — it is a malformed
// place, and Validate rejects it.
func (a ClientAddress) Empty() bool {
	return strings.TrimSpace(a.Address) == ""
}

// CodeInvalidClientAddress: the place a client shared is malformed — a blank
// address, an unpaired coordinate, or a coordinate outside its range.
//
// It is one code for the three facts because they share one remedy (re-send a
// complete place or none at all) and one caller (Hermes, repeating the question),
// and because the fact itself is never the client's problem to classify. The
// Spanish message names which part is wrong.
const CodeInvalidClientAddress ErrorCode = "invalid_client_address"

// Validate checks the place against the RF10 invariants and rejects it with a
// semantic error, in Spanish, naming the offending part.
//
// The order is fixed (address, then the pair, then the ranges) so the first
// rejection is deterministic and the caller cannot learn about the coordinates of
// a place that has no address to belong to.
func (a ClientAddress) Validate() error {
	if a.Empty() {
		return newSemanticError(CodeInvalidClientAddress,
			"la dirección no puede estar vacía: si no querés compartirla, no la envíes.")
	}
	if a.Lat == nil && a.Lng == nil {
		return nil
	}
	if a.Lat == nil || a.Lng == nil {
		return newSemanticError(CodeInvalidClientAddress,
			"las coordenadas de la dirección deben indicarse juntas: latitud y longitud.")
	}
	// The same bounds the schema CHECKs and domain.Booking.Validate enforce. The
	// duplicate comparison is deliberate and documented: the domain helpers are
	// unexported, and widening the entity's surface for a two-comparison rule would
	// couple two aggregates that only share a pair of numbers.
	if *a.Lat < -90 || *a.Lat > 90 || *a.Lng < -180 || *a.Lng > 180 {
		return newSemanticError(CodeInvalidClientAddress,
			"las coordenadas de la dirección están fuera del rango válido (latitud -90..90, longitud -180..180).")
	}
	return nil
}

// ClientAddressStore is the driven port of the client's own place: write the one
// the client declared, read the one the pre-fill needs.
//
// It is declared where it is consumed (the same rule ClientStore follows) and it
// is implemented structurally by internal/repository.ClientsRepo. The port
// exposes no delete: a client that stops sharing a place is stored as an empty
// one, never as a vanished row.
type ClientAddressStore interface {
	// SaveClientAddress stores place on the clients row id, replacing whatever it
	// carried. It MUST reject a row that does not exist instead of writing nothing
	// silently: the only caller writes right after the row was resolved.
	SaveClientAddress(ctx context.Context, clientID string, place ClientAddress) error

	// ClientAddressByID returns the place the client shared, or found=false when
	// the row carries none — whether because the client never shared one or because
	// no such client exists. The pre-fill only ever adds an address, so the two
	// cases need no different answer.
	ClientAddressByID(ctx context.Context, clientID string) (ClientAddress, bool, error)
}

// ClientPlaceRegistrar is the atomic admission of the registration seam: a NEW
// client row and the place it declared, written as ONE unit.
//
// It is a capability of the store, REQUIRED at construction: the wrapper refuses to be
// built over a store that cannot admit the pair, so a wiring mistake fails at startup
// instead of degrading the registration to two statements per request without saying
// so. repository.ClientsRepo implements it.
type ClientPlaceRegistrar interface {
	// CreateClientWithAddress inserts the client row and stores place on it inside one
	// transaction: a failure of either statement leaves NEITHER — never a registered
	// client with no stored place, which the caller could not tell apart from a client
	// that never shared one.
	//
	// A natural identifier another row owns MUST be reported as
	// *dto.IdentifierTakenError, exactly like ClientStore.CreateClient: the registration
	// chain renders the Spanish rejection from that type.
	CreateClientWithAddress(ctx context.Context, client dto.NewClient, place ClientAddress) error
}

// ClientAddressReader is the read half of ClientAddressStore: the booking
// pre-fill only ever reads, and a port that could also write would hand the
// appointment surface a way to change a client's record.
type ClientAddressReader interface {
	ClientAddressByID(ctx context.Context, clientID string) (ClientAddress, bool, error)
}

// RegisterClientWithAddress is the RF3 registration seam WITH the client's own
// address (RF10, T7).
//
// It is the same anonymous seam — no role parameter, no permission-map entry, no
// in-use-case auth.RequireRole call — wrapped by ONE extra fact: the sender may
// describe where it lives. The exception of AGENTS.md boundary contract 1 covers
// the tool, and this type does not widen it: the address is the caller's own
// SELF-DESCRIPTION, never another client's, and the identity of the row is still
// the X-Caller-Id the request arrived with.
//
// Why a wrapper instead of a field on RegisterClient: the registration chain
// (rate limit, collision refusals, idempotent admission) is the F1 contract and
// stays untouched; what changes is the LAST step, which stores one more fact on
// the row the chain resolved. The wrapper is also what keeps register_client
// working for a deployment that carries no address store: Execute is the F1
// behaviour, byte for byte.
type RegisterClientWithAddress struct {
	register  *RegisterClient
	addresses ClientAddressStore
	registrar ClientPlaceRegistrar
}

// NewRegisterClientWithAddress wires the wrapper to the registration use case and
// the address store. Both are required: without the store the address could not be
// stored, and a registration seam that accepts an address it cannot keep would be
// lying to the client.
func NewRegisterClientWithAddress(register *RegisterClient, addresses ClientAddressStore) (*RegisterClientWithAddress, error) {
	if register == nil {
		return nil, errors.New("registro de clientes: se requiere el caso de uso RegisterClient")
	}
	if addresses == nil {
		return nil, errors.New("registro de clientes: se requiere un ClientAddressStore para la dirección del cliente")
	}
	registrar, atomic := addresses.(ClientPlaceRegistrar)
	if !atomic {
		return nil, errors.New("registro de clientes: el almacén de direcciones debe admitir el cliente y su lugar en una sola transacción")
	}
	return &RegisterClientWithAddress{register: register, addresses: addresses, registrar: registrar}, nil
}

// Execute is the F1 registration seam, unchanged: a caller that declares no place
// gets exactly the behaviour it had before this unit existed.
func (uc *RegisterClientWithAddress) Execute(ctx context.Context, cmd dto.RegisterClientCommand) (dto.RegisterClientResult, error) {
	return uc.register.Execute(ctx, cmd)
}

// ExecuteWithAddress admits the sender and stores the place it declared.
//
// The order is the contract, and it is the reason this method exists at all:
//
//  1. an ABSENT place is the F1 call (nothing to validate, nothing to store);
//  2. a place that does not validate is rejected HERE, before the rate limit and
//     before any query, so a malformed coordinate creates nothing — not a row, not
//     a limiter hit, not an audit event;
//  3. the F1 chain runs untouched (identity, budget, account collision, idempotent
//     admission, fail-closed identifier collision);
//  4. the place lands on the row the chain resolved — created by this call or
//     already existing, because the client's latest statement about where it lives
//     is the one the next appointment should be pre-filled with.
//
// Step 4 is ONE write on a first admission — the store admits the row and its place
// together (ClientPlaceRegistrar, required at construction), so a failure can never
// leave a registered client with no stored place. An idempotent admission creates
// nothing, so there only the place moves.
//
// A failure in either write shape is an internal one, never a business rejection.
func (uc *RegisterClientWithAddress) ExecuteWithAddress(
	ctx context.Context,
	cmd dto.RegisterClientCommand,
	place ClientAddress,
) (dto.RegisterClientResult, error) {
	if place.Absent() {
		return uc.register.Execute(ctx, cmd)
	}
	if err := place.Validate(); err != nil {
		return dto.RegisterClientResult{}, err
	}

	result, err := uc.admitWithPlace(ctx, cmd, place, uc.registrar)
	if err != nil {
		return dto.RegisterClientResult{}, err
	}
	if result.Created {
		// One write: the row and its place are already stored.
		return result, nil
	}
	return uc.storePlace(ctx, result, place)
}

// admitWithPlace runs the F1 chain over a store whose single insert owns the place.
//
// The chain is NOT reimplemented: it is the same RegisterClient, sharing the same
// accounts checker, limiter and duplicate hook, with one collaborator swapped. That is
// why the substitution happens inside the same chain instead of a second admission path:
// the identity, the budget, the collision refusals and the idempotent read must stay byte
// for byte what they were, and the only thing this unit changes is what "create the
// client" means. Nothing is copied: the store travels as a parameter, so a future field of
// the chain cannot be silently snapshotted (rider R1-store-copy-of-register-chain).
func (uc *RegisterClientWithAddress) admitWithPlace(
	ctx context.Context,
	cmd dto.RegisterClientCommand,
	place ClientAddress,
	registrar ClientPlaceRegistrar,
) (dto.RegisterClientResult, error) {
	return uc.register.executeWith(ctx, cmd, placeAdmittingStore{
		ClientStore: uc.register.clients,
		place:       place,
		registrar:   registrar,
	})
}

// storePlace writes the place on a row that already exists: the idempotent admission,
// where there is no insert to widen.
// The idempotent path's failure class is deliberate: a failing place write on an EXISTING
// client is an internal error, and the row keeps the place it had. It is not reported as
// success because the caller asked for something that did not happen, and it cannot be
// atomic because there is no insert to widen — the only row involved already exists
// (rider R3-003/R4-001). The retry converges: the client is resolved again and the place is
// written then.
func (uc *RegisterClientWithAddress) storePlace(
	ctx context.Context,
	result dto.RegisterClientResult,
	place ClientAddress,
) (dto.RegisterClientResult, error) {
	if err := uc.addresses.SaveClientAddress(ctx, result.ClientID, place); err != nil {
		return dto.RegisterClientResult{}, fmt.Errorf("registro de clientes: guardar la dirección del cliente: %w", err)
	}
	return result, nil
}

// placeAdmittingStore is the ClientStore decorator that turns the chain's insert into
// the atomic admission of the row and its place. Everything else the chain asks of its
// store — the idempotent lookup — is delegated untouched.
type placeAdmittingStore struct {
	ClientStore
	place     ClientAddress
	registrar ClientPlaceRegistrar
}

// CreateClient implements ClientStore by admitting the row and the place together.
// The registrar keeps the conflict classification, so the chain's ErrIdentifierTaken
// branch is reached exactly as before.
func (s placeAdmittingStore) CreateClient(ctx context.Context, client dto.NewClient) error {
	return s.registrar.CreateClientWithAddress(ctx, client, s.place)
}
