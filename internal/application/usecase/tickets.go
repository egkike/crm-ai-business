package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of RF5 (tickets con historial auditable) as
// F2 left it: the creation and the transition EXECUTE the workflow the business
// configured for the ticket's type (RF5: "estados/deadlines computan desde la
// config del tipo"; RF6: transitions, roles and round-robin are configuration),
// and the two list views, the note and the re-engagement path derive "closed"
// from that same configuration instead of from a fixed vocabulary.
//
// The engine is thin on purpose. The questions it asks are the domain's
// (WorkflowConfig.State/Transition/IsTerminal, TransitionConfig.CanBeExecutedBy);
// what lives here is the orchestration: load the config of the ticket's type,
// map a resolved auth.Role onto the domain's transition vocabulary, compute the
// deadline of the state being entered, ask the area rotation who is next, build
// the audited event and hand the guarded write to the repository.
//
// Every use case re-asserts its own authorization (AGENTS.md boundary contract 1,
// double RBAC): the MCP transport already filtered the tool by role, and the
// re-assertion is the independent barrier that still holds when the same use case
// is reached from another adapter (the internal panel of F4) or when the
// transport's permission map is edited by mistake. On top of the role gate, the
// transition enforces the PER-TRANSITION minimum role the Owner configured (RF6).
//
// The AUDIT is the reason these carriers exist. RF5 requires that every
// transition, note, re-engagement message and assignment change lands in
// ticket_events with actor and timestamp, so every mutating use case builds its
// event in the same step that performs the change, and the repository writes both
// in one transaction. What the audit row carries, and what it deliberately does
// not:
//
//   - actor is the internal UUID of the accounts/clients row. Not the channel
//     identifier: the audit must never store raw PII (AGENTS.md masks phones to
//     their last 4 digits in every audit event) and the internal UUID is the
//     identity that survives a phone change, an e-mail claim and a merge
//     (PRD §3.7).
//   - payload is a JSON object; the free text a human wrote (the motive of the
//     contact, the body of a note) is masked by maskPhoneRuns before it is
//     stored, because a client routinely types their own phone into a message and
//     the audit is not the place it should be retained verbatim.

// TicketStore is the driven port of ticket persistence (RF5).
//
// It exposes the operations the use cases need and nothing else: no delete (the
// history is append-only and a ticket is the audit anchor of everything that
// references it). The two assignment writes (TakeTicket, AssignTicket) joined it in
// F4: the panel's board takes and assigns tickets (RF9:486,
// odd/tasks/internal-panel.md B2), and both writes are guarded statements over the
// same row, which is what keeps them from being a read-then-write race.
type TicketStore interface {
	// CreateTicket inserts the ticket and its opening event in one transaction.
	CreateTicket(ctx context.Context, ticket dto.NewTicket) error

	// GetTicket returns one stored ticket, or found=false.
	GetTicket(ctx context.Context, id string) (dto.TicketRecord, bool, error)

	// ListTicketsByClient returns the tickets of one client, most recently
	// active first. includeClosed=false keeps only the open conversations.
	// visibility is the RF8 narrowing of the caller (see ListTickets): an
	// internal caller filtering by client stays identity-bound.
	ListTicketsByClient(ctx context.Context, clientID string, includeClosed bool, visibility dto.TicketVisibility, limit, offset int) ([]dto.TicketRecord, error)

	// ListTickets returns the tickets of every client (the internal views),
	// most recently active first.
	ListTickets(ctx context.Context, query dto.TicketQuery) ([]dto.TicketRecord, error)

	// CountTickets returns how many tickets the query's predicate matches, with
	// the PAGE IGNORED: the same visibility narrowing, the same closed rule and
	// the same board filters as ListTickets, minus Limit and Offset.
	//
	// It exists because a page cannot answer it. The panel's board header
	// renders how many tickets the filter matches (odd/tasks/internal-panel.md
	// B4: "el conteo que muestra el encabezado es el total del mismo predicado,
	// no el de la página"), and `len(ListTickets(query))` is bounded by Limit, so
	// a board of 300 tickets would claim 25. It is part of THIS port instead of a
	// separate capability because a store that can page a predicate without being
	// able to count it lets the header lie about the page under it.
	//
	// The equality is a contract, not a coincidence: CountTickets(query) equals
	// the number of rows ListTickets would return for the same query with a
	// Limit large enough to cover them.
	CountTickets(ctx context.Context, query dto.TicketQuery) (int, error)

	// TransitionTicket applies the guarded state change and appends its event in
	// one transaction. It reports found=false when the row is no longer in
	// transition.From, which the use case renders as the "cambió mientras lo
	// operabas" rejection instead of overwriting another actor's work.
	TransitionTicket(ctx context.Context, transition dto.TicketTransition) (bool, error)

	// AddTicketNote appends a note to the history, moves the ticket's activity
	// and reads the ticket back, all in one transaction guarded by the ticket
	// still being open.
	//
	// It reports found=false when the guard refused (the ticket is gone or its
	// state is terminal in the type's configuration), in which case nothing was
	// written. It is one operation instead of append + touch + read because a
	// note that is audited while the ticket's activity stays put leaves the F2
	// inactivity clock stale, and a note that lands after a concurrent close
	// reopens a closed conversation.
	AddTicketNote(ctx context.Context, note dto.TicketNoteAppend) (dto.TicketRecord, bool, error)

	// TakeTicket applies the self-assignment of RF9 and appends its event in one
	// transaction, guarded by the ticket STILL BEING UNASSIGNED.
	//
	// The guard is the whole point of this method: `assigned_to IS NULL` is
	// decided inside the database, so two people pressing "tomar" on the same
	// ticket produce exactly one winner and one applied=false — never two
	// assignments, and never a read-then-write that could interleave. applied=false
	// writes nothing at all (no assignment and no event) and the use case phrases
	// it as "ya está tomado".
	TakeTicket(ctx context.Context, assignment dto.TicketAssignment) (bool, error)

	// AssignTicket applies the assignment an owner/admin chose and appends its
	// event in one transaction, guarded by the ticket still EXISTING.
	//
	// found=false means no ticket carries the id, in which case nothing was
	// written. There is no assignment-related predicate on purpose: reassigning a
	// ticket somebody already holds is a legitimate owner/admin action (B2), and
	// assigning it to the account that already holds it is a no-op that still
	// audits the call instead of an error.
	AssignTicket(ctx context.Context, assignment dto.TicketAssignment) (bool, error)

	// ListTicketEvents returns a ticket's history, oldest first.
	ListTicketEvents(ctx context.Context, ticketID string) ([]dto.TicketEventRecord, error)
}

// AreaRotator is the round-robin queue of one area (RF6: "auto-asignación
// round-robin del área").
//
// It is a port of its own instead of a method of the ticket store because the
// question ("who is next in this area?") and the queue it reads (membership
// plus past assignments) are not the ticket's: the engine asks once per
// transition that declares the rule, and a fake with three members is all a use
// case test needs to pin the wiring.
type AreaRotator interface {
	// NextAreaAssignee returns the account the next ticket of the area belongs
	// to, or "" when the area has no members (the ticket then stays in the
	// area's queue: an empty area is not an error).
	NextAreaAssignee(ctx context.Context, areaID string) (string, error)
}

// ClientDirectory is the only thing the ticket use cases need from clients: "does
// this client exist?".
//
// It is a dedicated port instead of a widened ClientStore because the two
// consumers are unrelated: the registration seam (RF3) admits rows by natural
// identifier, and the ticket creation (RF5) only has to reject an internal
// caller naming a client that does not exist. Widening ClientStore would force
// every future implementer of the registration port to answer a question it does
// not have.
type ClientDirectory interface {
	// ClientExistsByID reports whether a clients row carries this internal UUID.
	ClientExistsByID(ctx context.Context, id string) (bool, error)
}

// TicketAreaMembership is the one question the take use case asks about areas:
// which ones does this account belong to (RF9:486 — the staff takes "un ticket no
// asignado de su área").
//
// It is the EXISTING membership read of the area surface (domain.AreaStore.
// ListAreasByAccount), declared here as the narrow, one-method port this use case
// actually consumes instead of the whole area store: a ticket use case that could
// create, rename or delete an area would hold an authority it never uses. The
// adapter that already serves the question (repository.AreasRepo) satisfies it
// without a new statement and without a second dialect of the membership read.
type TicketAreaMembership interface {
	// ListAreasByAccount returns the areas accountID is a member of. An account
	// that belongs to none answers an empty list, never an error: "you are in no
	// area" is a business answer.
	ListAreasByAccount(ctx context.Context, accountID string) ([]domain.Area, error)
}

// TicketAssigneeDirectory answers "may this account receive a ticket?", the
// precondition the assignment enforces (odd/tasks/internal-panel.md B2: "asignar
// valida que la cuenta destino sea interna y esté activa ... nunca un cliente").
//
// It is a port of its own instead of a method of domain.AccountDirectory because
// the question is not existence but ASSIGNABILITY: the area assignment asks "is
// this account real?" and an answer of "yes, but it is deactivated, or it is a
// client role" would be a question it does not have, forced on every implementer
// of that port. It is the same reasoning ClientDirectory documents one port above.
type TicketAssigneeDirectory interface {
	// AccountEligibility reports the standing of the accounts row accountID for an
	// assignment. A row nobody carries answers dto.AccountEligibility{} (Exists
	// false), never an error: "no such account" is a business answer.
	AccountEligibility(ctx context.Context, accountID string) (dto.AccountEligibility, error)
}

// AlertWriter is the notification seam of the engine: the single write that turns a
// configured on-enter/on-exit rule or a newly opened ticket into a PENDING alert
// (RF11: "reglas on-enter/on-exit ... tickets nuevos por área").
//
// It is a one-method port instead of the whole domain.AlertStore because that is
// all the engine may do with the queue: it enqueues, and it never reads, delivers
// or marks anything. A use case reached from another adapter (the panel of F4)
// therefore cannot page the queue through the ticket engine.
//
// The engine writes alerts DEFENSIVELY where the schema would refuse them: an alert
// needs a target (the DDL's CHECK) and RF6 names the area, so a fact that has
// nobody to notify is skipped instead of failing the operation that caused it.
type AlertWriter interface {
	// InsertAlert enqueues one alert exactly as it is given (domain.AlertStore's
	// write, narrowed to the engine's need).
	InsertAlert(ctx context.Context, alert domain.Alert) error
}

// TicketOption is the wiring option of the ticket engine's use cases: the two that
// produce event-driven alerts out of the operation that causes them (CreateTicket,
// TransitionTicket) and the tick-driven sweep over the tickets' deadlines
// (AlertSweeper).
//
// It is ONE option set for the three of them because both things it wires are
// engine-wide decisions rather than per-operation ones: the RF11 notification seam
// and the Clock every one of them reads (clock.go). The sweep takes this option set
// too and REFUSES a notification seam it would never use — see NewAlertSweeper.
//
// The notification seam is an OPTION and not a constructor parameter because it is a
// NOTIFICATION seam, not a port the engine's decisions depend on: a use case built
// without it executes the same workflow, applies the same guards and audits the
// same way — it simply enqueues nothing. The tests that pin those decisions are
// built over doubles that have no queue, and cmd/server (the production
// composition root) is the one that wires it.
type TicketOption func(*ticketOptions)

// ticketOptions holds what a ticket-engine use case keeps from its wiring. It is one
// struct instead of one field per use case so the three of them read the same option.
type ticketOptions struct {
	// writer is the RF11 notification seam. nil is a legitimate wiring: the
	// operation executes and notifies nobody (see emitAlert).
	writer AlertWriter

	// clock is the instant every time-dependent value of the use case comes from.
	// It is never nil: applyTicketOptions gives it the SystemClock default and
	// refuses a nil one.
	clock Clock
}

// WithAlertWriter returns the option that attaches the RF11 notification seam to a
// ticket use case. It is the only way to give one a queue, and it lives beside the
// ports because it wires one.
func WithAlertWriter(writer AlertWriter) TicketOption {
	return func(options *ticketOptions) { options.writer = writer }
}

// WithClock returns the option that gives a use case the clock it reads.
//
// Tests use it to hold one instant and advance it (no sleeping); production does not
// pass it, because the default of applyTicketOptions IS the production clock
// (SystemClock) — an option passed by every deployment would only restate it.
func WithClock(clock Clock) TicketOption {
	return func(options *ticketOptions) { options.clock = clock }
}

// applyTicketOptions folds the options into the wiring a use case holds.
//
// The clock gets an explicit DEFAULT and the notification seam a nil one, and the
// asymmetry is the decision of this unit:
//
//   - The seam defaults to nil because "no queue" is a legitimate configuration of
//     the engine (see TicketOption).
//   - The clock defaults to SystemClock because there is no "unconfigured clock"
//     state to fail closed on: "what instant is it?" always has an answer, and the
//     wall clock is the one every deployment wants. The fail-closed treatment of the
//     other ports exists for a nil that means "this use case could only fail" (no
//     store, no configuration, no rotation); a nil clock means no such thing.
//
// What DOES fail closed is a clock that arrives nil, whichever way it arrives:
// WithClock(nil) is a wiring mistake of the same family as a nil store, and a use
// case carrying it would panic on its first operation instead of refusing to be
// built.
func applyTicketOptions(options []TicketOption) (*ticketOptions, error) {
	seam := &ticketOptions{clock: SystemClock{}}
	for _, option := range options {
		if option != nil {
			option(seam)
		}
	}
	if seam.clock == nil {
		return nil, errors.New("tickets: el reloj del caso de uso no puede ser nulo")
	}
	return seam, nil
}

const (
	// DefaultTicketListLimit is the page size when the caller sends none: a
	// small page keeps the agent's context short, and the list carries each
	// ticket's history.
	DefaultTicketListLimit = 20

	// MaxTicketListLimit bounds one page. The limit is an input, and an unbounded
	// page is a way to pull every ticket of the business into an LLM context.
	// The transport decoder enforces the same bound, so an oversized page is
	// refused there instead of travelling one hop to be capped here.
	MaxTicketListLimit = 50

	// MaxTicketMotiveLen bounds the motive of a contact. 120 runes is the
	// display-name precedent of this product (maxDisplayNameLen,
	// maxCatalogNameLen): a motive is the client's one-line statement of what they
	// need ("me duele la espalda desde el lunes"), not a transcript — the
	// transcript is the ticket's history, and a long text would travel into every
	// list view whose ticket carries it.
	MaxTicketMotiveLen = 120

	// MaxTicketNoteLen bounds a note or re-engagement message. 2000 runes is the
	// catalog's long-text bound: a paragraph is legitimate, a payload is not, and
	// this text is stored in the event payload that every history read returns.
	MaxTicketNoteLen = 2000

	// minMaskedDigitRun is the shortest run of digits maskPhoneRuns masks. A
	// phone is at least 7 digits even when dialled locally, so a shorter run
	// (a quantity, a price, an age) is left alone, and the masking does not turn
	// every number in a message into noise.
	minMaskedDigitRun = 7

	// MaxTicketTypeNameLen bounds the ticket type a creation may name. It is the
	// workflow name bound of the domain (domain.MaxWorkflowNameLen), which is
	// also the DDL's `length(name) BETWEEN 1 AND 50` of ticket_types.
	MaxTicketTypeNameLen = domain.MaxWorkflowNameLen

	// defaultTicketTypeName is the type a creation that names none opens: the
	// general consultation of the seed templates (dto.ConsultaTicketTypeName).
	//
	// It is a default for the INPUT (the agent does not always know the type),
	// never a fallback for the CONFIG: a type that is not configured is rejected
	// with a semantic error even when it is this one (fail-closed).
	defaultTicketTypeName = dto.ConsultaTicketTypeName

	// ticketTimestampLayout is the instant format of the ticket columns: ISO-8601
	// UTC with millisecond precision, exactly what the schema's DEFAULT writes
	// (`strftime('%Y-%m-%dT%H:%M:%fZ')`), so a value computed here sorts next to a
	// value computed by SQLite.
	ticketTimestampLayout = "2006-01-02T15:04:05.000Z"
)

// The semantic failures of this file that are shared by more than one use case.
// They are built with newSemanticError because the struct's fields are owned
// by internal/domain since F2.
var (
	// errTicketIDRequired rejects a call that names no ticket. It is returned
	// unwrapped so a caller can match it with errors.Is and render Message
	// verbatim.
	errTicketIDRequired error = newSemanticError(CodeInvalidTicket,
		"el identificador del ticket es obligatorio.")

	// errTicketNotFound rejects a ticket id no visible row carries.
	errTicketNotFound error = newSemanticError(CodeTicketNotFound,
		"no existe un ticket con ese identificador.")

	// errTicketClosed rejects any activity on a closed conversation. RF5 opens a
	// new ticket when the client comes back: writing into the closed history
	// would erase the boundary the re-engagement policy is built on.
	errTicketClosed error = newSemanticError(CodeTicketClosed,
		"el ticket está cerrado: una conversación cerrada no se reabre con una nota. "+
			"Si el cliente vuelve, se abre un ticket nuevo.")

	// errTicketTaken rejects a take whose ticket somebody else already holds. It
	// is the same rejection for the ticket the read found assigned and for the one
	// another actor took between the read and the guarded write: in both cases the
	// next step is the same (read the board again), so one code and one sentence
	// serve both.
	errTicketTaken error = newSemanticError(CodeTicketAlreadyAssigned,
		"el ticket ya está asignado a otra persona: volvé a leer el board y elegí otro.")
)

// requireTicketReader re-asserts the permission of the ticket surface every
// resolved caller has: opening a ticket, listing one's own and appending a note.
//
// A caller without a resolved role AND a caller without an internal id are both
// refused with the same rejection: a ticket needs an actor for its audit, and an
// identity that cannot be written as an actor cannot perform the action. The
// refusal carries no internal detail (fail-closed).
func requireTicketReader(caller auth.Caller) error {
	if caller.Role.Valid() && caller.ID != "" {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed, "tu rol no permite consultar tickets.")
}

// requireTicketLister re-asserts the permission of the internal list view
// (list_tickets): the tickets of every client are the team's working queue, not
// something a client may enumerate.
func requireTicketLister(caller auth.Caller) error {
	if caller.Role.IsInternal() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed, "tu rol no permite listar los tickets del negocio.")
}

// requireTicketOperator re-asserts the permission of the transition: moving a
// ticket through its states is an internal operation (RF9: "internos operan
// tickets"; RF6 will restrict it further per configured transition).
func requireTicketOperator(caller auth.Caller) error {
	if caller.Role.IsInternal() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed, "tu rol no permite cambiar el estado de un ticket.")
}

// The assignment classes of the ticket surface (F4 T4, odd/tasks/internal-panel.md
// B2/B8). They are BORN beside the use cases that phrase them instead of in
// internal/domain/errors.go, and the difference is the one the alert classes state
// there: what they reject is a CALL about a row (a ticket somebody already took, an
// account that may not receive one), not an invariant of an entity that could
// validate itself. The two are separate codes because the panel fixes them
// differently: the first sends the reader back to the board, the second sends the
// operator back to the account it picked.
// requireTicketTaker re-asserts the permission of taking a ticket: RF9:486 gives
// "tomar un ticket no asignado de su área" to the internal team, so a client — and
// a caller whose identity did not resolve, which cannot be written as the audit
// actor of the assignment — is refused with the same rejection (fail-closed).
func requireTicketTaker(caller auth.Caller) error {
	if caller.Role.IsInternal() && strings.TrimSpace(caller.ID) != "" {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed,
		"tu rol no permite tomar tickets: sólo el equipo interno toma tickets del pool.")
}

// requireTicketAssigner re-asserts the permission of assigning a ticket to somebody
// else: odd/tasks/internal-panel.md B2 reserves `asignar` to owner and admin, because
// choosing WHO works is people management (L4: the staff's board is "de su
// visibilidad", not gestión de personas).
func requireTicketAssigner(caller auth.Caller) error {
	if caller.Role.CanManageWorkflows() && strings.TrimSpace(caller.ID) != "" {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed,
		"tu rol no permite asignar el ticket a otra persona: pedíselo a un owner o a un admin.")
}

// ticketActor is the audit actor of a resolved caller: the internal UUID of its
// accounts or clients row (see the file comment for why it is not the channel
// identifier).
func ticketActor(caller auth.Caller) string {
	return caller.ID
}

// CreateTicket is the RF5 creation use case behind create_ticket.
//
// RF5: "todo contacto con motivo de negocio genera un ticket" — also a contact
// that neither buys nor requests anything. The use case asks for a motive and the
// type, and the type's CONFIGURATION decides the rest (RF5: "estados/deadlines
// computan desde la config del tipo"): the state the ticket is born in, the area
// it starts in, and the deadline that state declares.
type CreateTicket struct {
	tickets   TicketStore
	clients   ClientDirectory
	workflows domain.WorkflowConfigStore
	wiring    *ticketOptions
}

// NewCreateTicket wires the use case. A nil port is a fail-closed configuration
// error: without persistence the use case could only fail, without the client
// directory the internal "on behalf of" path could not tell a real client from a
// typo, and without the workflow store the creation could not know the initial
// state of the type it is opening. The notification seam and the clock arrive as
// options (see WithAlertWriter and WithClock): they change what the creation
// notifies and which instant it computes the deadline from, never what it decides.
func NewCreateTicket(tickets TicketStore, clients ClientDirectory, workflows domain.WorkflowConfigStore, options ...TicketOption) (*CreateTicket, error) {
	if tickets == nil {
		return nil, errors.New("tickets: se requiere un TicketStore para crear tickets")
	}
	if clients == nil {
		return nil, errors.New("tickets: se requiere un ClientDirectory para crear tickets")
	}
	if workflows == nil {
		return nil, errors.New("tickets: se requiere un WorkflowConfigStore para crear tickets")
	}
	wiring, err := applyTicketOptions(options)
	if err != nil {
		return nil, err
	}
	return &CreateTicket{tickets: tickets, clients: clients, workflows: workflows, wiring: wiring}, nil
}

// Execute opens a ticket for the caller, or for cmd.ClientID when the caller is
// internal.
//
// The two paths are deliberately different:
//
//   - client role: the ticket belongs to the caller. cmd.ClientID is IGNORED, not
//     validated against the caller — the identity travels in the request
//     context, and a body field never decides who a client is (PRD §3.8, "el
//     canal transporta una identidad, nunca un rol" is the same rule applied to
//     ownership).
//   - internal role: the caller names the client (a staff member opens the ticket
//     a phone call produced). An unknown client is the semantic "no existe un
//     cliente" rejection, never a foreign-key error.
func (uc *CreateTicket) Execute(ctx context.Context, caller auth.Caller, cmd dto.CreateTicketCommand) (dto.CreateTicketResult, error) {
	if err := requireTicketReader(caller); err != nil {
		return dto.CreateTicketResult{}, err
	}

	motive, err := validateTicketMotive(cmd.Motive)
	if err != nil {
		return dto.CreateTicketResult{}, err
	}

	clientID := ticketActor(caller)
	if caller.Role.IsInternal() {
		clientID = strings.TrimSpace(cmd.ClientID)
		if clientID == "" {
			return dto.CreateTicketResult{}, newSemanticError(CodeInvalidTicket,
				"indique el cliente para el que se abre el ticket.")
		}
		exists, err := uc.clients.ClientExistsByID(ctx, clientID)
		if err != nil {
			return dto.CreateTicketResult{}, fmt.Errorf("tickets: verificar el cliente del ticket: %w", err)
		}
		if !exists {
			return dto.CreateTicketResult{}, newSemanticError(CodeClientNotFound,
				"no existe un cliente con ese identificador.")
		}
	}

	// The type's configuration is the engine's first step: it answers where the
	// ticket starts, in which area and with which deadline. A type nobody
	// configured is a semantic rejection, never a fallback to a fixed pipeline.
	config, err := loadWorkflow(ctx, uc.workflows, cmd.TicketType)
	if err != nil {
		return dto.CreateTicketResult{}, err
	}

	initial, found := config.State(config.InitialState)
	if !found {
		// loadWorkflow validated the config, which rejects an undeclared initial
		// state; the branch keeps the invariant local instead of trusting it.
		return dto.CreateTicketResult{}, newSemanticError(CodeUnusableWorkflow, fmt.Sprintf(
			"el workflow del tipo '%s' no declara el estado inicial '%s'.",
			config.TypeName, config.InitialState))
	}

	id, err := newUUID()
	if err != nil {
		return dto.CreateTicketResult{}, fmt.Errorf("tickets: crear el ticket: %w", err)
	}

	payload, err := encodeTicketEventPayload(ticketCreatedPayload{
		TicketType: config.TypeName,
		State:      dto.TicketState(config.InitialState),
		Motive:     maskPhoneRuns(motive),
	})
	if err != nil {
		return dto.CreateTicketResult{}, fmt.Errorf("tickets: crear el ticket: %w", err)
	}

	// One clock read for the whole operation (clock.go): the deadline the ticket is
	// born with is computed from THIS instant, and it is the only instant this call
	// decides. The row's own created_at/updated_at are the adapter's stamps (the
	// column defaults of the DDL), which is the residual documented in clock.go.
	now := uc.wiring.clock.Now()

	row := dto.NewTicket{
		ID:         id,
		TicketType: config.TypeName,
		ClientID:   clientID,
		State:      dto.TicketState(config.InitialState),
		AreaID:     config.DefaultAreaID,
		At:         canonicalInstant(now),
		DeadlineAt: nextDeadline(initial, now),
		OpeningEvent: dto.NewTicketEvent{
			// The id below belongs to the ticket, not to the event: the event's
			// own id is the AUTOINCREMENT key the database assigns.
			TicketID: id,
			Actor:    ticketActor(caller),
			Kind:     dto.TicketEventKindCreated,
			Payload:  payload,
		},
	}
	if err := uc.tickets.CreateTicket(ctx, row); err != nil {
		return dto.CreateTicketResult{}, fmt.Errorf("tickets: crear el ticket: %w", err)
	}

	// RF11: "tickets nuevos por área". The notification is enqueued only after the
	// ticket exists (an alert about a ticket that was never written would be a lie)
	// and only when the type declares an area to notify (see notifyNewTicket).
	//
	// The order of the two writes is the decision, and it is not symmetric: the
	// ticket's own write (row + opening event) is one transaction owned by its
	// adapter, and this notification is a SECOND write through a different driven
	// port. They therefore cannot roll back together — the port that would have to
	// join the transaction is the ticket adapter, which the alert seam does not touch
	// — so the ticket lands first and the notification is the only thing a failure
	// can lose: the caller receives the internal error, and what was created stays
	// created. Losing a notification is recoverable (RF11 accumulates and Hermes
	// re-reads); un-creating a ticket the client already saw is not.
	// Alert-writer failures do NOT fail the use case (rider R3-001,
	// review-d3ae28018c6f28db): the ticket row is already committed, so returning an
	// error would tell the caller an operation failed whose durable effect happened —
	// a retrying client would create a duplicate ticket. The baseline order survives:
	// the ticket lands first, a notification may be lost (RF11 makes loss
	// recoverable), and the call reports what actually happened: the ticket.
	// The loss must be DIAGNOSABLE (review-ff3ee7303e140436 R3-...-001): a bare
	// discard would hide a production outage of the queue behind API success while
	// RF11's backlog grows unnoticed. Debug-grade here is right: the loud path is
	// the queue's own backlog, not the client call.
	if err := uc.notifyNewTicket(ctx, config, id); err != nil {
		log.Printf("crm-ai-business: alerta de creación no encolada para el ticket %s: %v", id, err)
	}

	created, found, err := uc.tickets.GetTicket(ctx, id)
	if err != nil {
		return dto.CreateTicketResult{}, fmt.Errorf("tickets: leer el ticket creado: %w", err)
	}
	if !found {
		return dto.CreateTicketResult{}, fmt.Errorf("tickets: el ticket %s no se encontró después de crearlo", id)
	}

	events, err := uc.events(ctx, id)
	if err != nil {
		return dto.CreateTicketResult{}, err
	}
	return dto.CreateTicketResult{Ticket: created, Events: events}, nil
}

// events reads the history of one ticket.
func (uc *CreateTicket) events(ctx context.Context, ticketID string) ([]dto.TicketEventRecord, error) {
	events, err := uc.tickets.ListTicketEvents(ctx, ticketID)
	if err != nil {
		return nil, fmt.Errorf("tickets: leer el historial del ticket: %w", err)
	}
	return events, nil
}

// ListMyTickets is the RF5 client view behind list_my_tickets: "my tickets".
//
// A client sees ONLY its own tickets, and the filter is not a request: the
// caller's internal UUID overwrites whatever client filter the body carried, so a
// cross-client query returns the caller's tickets (or none) and never somebody
// else's. An internal caller may filter by client, or list every ticket of the
// business when it does not.
type ListMyTickets struct {
	tickets TicketStore
}

// NewListMyTickets wires the use case.
func NewListMyTickets(tickets TicketStore) (*ListMyTickets, error) {
	if tickets == nil {
		return nil, errors.New("tickets: se requiere un TicketStore para listar tickets")
	}
	return &ListMyTickets{tickets: tickets}, nil
}

// Execute returns the page of tickets the caller may see.
func (uc *ListMyTickets) Execute(ctx context.Context, caller auth.Caller, query dto.TicketQuery) (dto.TicketListResult, error) {
	if err := requireTicketReader(caller); err != nil {
		return dto.TicketListResult{}, err
	}

	query = normalizeTicketQuery(query)
	if !caller.Role.IsInternal() {
		// The caller's own identity wins over the body field (see Execute's
		// sibling in CreateTicket). Their own page travels UNRESTRICTED: the
		// client filter already binds it to their identity, and the RF8
		// assignment clause must never hide the tickets THEY own that staff
		// took (baseline F1: the client sees all their tickets).
		query.ClientID = ticketActor(caller)
		query.Visibility = dto.TicketVisibility{Unrestricted: true}
	} else {
		// An internal caller listing "my tickets" without a client filter is
		// the same internal queue as list_tickets, so the same RF8 rule applies
		// to it ("la misma regla aplica a las tools MCP de listado"): staff see
		// their assignments and the pool, owner/admin the whole business.
		visibility, err := visibilityFor(caller)
		if err != nil {
			return dto.TicketListResult{}, err
		}
		query.Visibility = visibility
	}
	return listTickets(ctx, uc.tickets, query)
}

// ListTickets is the internal working queue behind list_tickets (RF8's "staff
// ve sus asignados + los no asignados de sus áreas; admin/owner ven todo" is the
// F2 refinement of this F1 list, which shows the open tickets of the business).
type ListTickets struct {
	tickets TicketStore
}

// NewListTickets wires the use case.
func NewListTickets(tickets TicketStore) (*ListTickets, error) {
	if tickets == nil {
		return nil, errors.New("tickets: se requiere un TicketStore para listar tickets")
	}
	return &ListTickets{tickets: tickets}, nil
}

// Execute returns the page of tickets matching the filter. The client role is
// refused by the use case even though the transport already hid the tool.
func (uc *ListTickets) Execute(ctx context.Context, caller auth.Caller, query dto.TicketQuery) (dto.TicketListResult, error) {
	if err := requireTicketLister(caller); err != nil {
		return dto.TicketListResult{}, err
	}
	visibility, err := visibilityFor(caller)
	if err != nil {
		return dto.TicketListResult{}, err
	}
	query.Visibility = visibility
	return listTickets(ctx, uc.tickets, normalizeTicketQuery(query))
}

// visibilityFor translates the resolved caller into the RF8 narrowing the
// store applies ("la misma regla aplica a las tools MCP de listado"). Owner and
// admin read the whole business; staff reads bound to their account: their own
// assignments plus the unassigned pool. The choice BELONGS to the application
// layer — it is derived from the caller, never transported — and it fails
// closed: a staff caller whose identity did not resolve is refused instead of
// widened to an unrestricted or empty-view read.
func visibilityFor(caller auth.Caller) (dto.TicketVisibility, error) {
	if caller.Role.CanManageWorkflows() {
		return dto.TicketVisibility{Unrestricted: true}, nil
	}
	if strings.TrimSpace(caller.ID) == "" {
		return dto.TicketVisibility{}, errors.New("tickets: el staff necesita una identidad resuelta para ver los tickets")
	}
	return dto.TicketVisibility{ViewerID: caller.ID}, nil
}

// listTickets runs the filtered read and attaches each ticket's history.
//
// The history is read per ticket: F1's page is bounded (MaxTicketListLimit) and a
// ticket's history is a single contact, so the read stays small, and the
// (ticket_id, id) index makes each one cheap. A caller that wants the whole
// history of a long-lived ticket asks for that ticket, not for the list.
//
// The board filters (area, state, assignee) travel through the query untouched:
// they are narrowing VALUES, and the narrowing VIEW already came from
// visibilityFor, so the store ANDs them onto it (odd/tasks/internal-panel.md B3:
// "el filtro compone con la visibilidad, nunca la reemplaza").
func listTickets(ctx context.Context, store TicketStore, query dto.TicketQuery) (dto.TicketListResult, error) {
	if err := validateTicketBoardFilters(query); err != nil {
		return dto.TicketListResult{}, err
	}

	var (
		rows []dto.TicketRecord
		err  error
	)
	if query.ClientID != "" {
		rows, err = store.ListTicketsByClient(ctx, query.ClientID, query.IncludeClosed, query.Visibility, query.Limit, query.Offset)
	} else {
		rows, err = store.ListTickets(ctx, query)
	}
	if err != nil {
		return dto.TicketListResult{}, fmt.Errorf("tickets: listar tickets: %w", err)
	}

	// The header's number is the total of the SAME predicate, read from the store
	// and never inferred from the page: len(rows) is bounded by Limit and would
	// report a page size as a business total (B4). It is read per request instead
	// of cached because it is the predicate's answer, and the predicate is the
	// caller's.
	total, err := store.CountTickets(ctx, query)
	if err != nil {
		return dto.TicketListResult{}, fmt.Errorf("tickets: contar tickets: %w", err)
	}

	views := make([]dto.TicketView, 0, len(rows))
	for _, ticket := range rows {
		events, err := store.ListTicketEvents(ctx, ticket.ID)
		if err != nil {
			return dto.TicketListResult{}, fmt.Errorf("tickets: leer el historial del ticket: %w", err)
		}
		views = append(views, dto.TicketView{Ticket: ticket, Events: events})
	}

	return dto.TicketListResult{Tickets: views, Total: total, Limit: query.Limit, Offset: query.Offset}, nil
}

// validateTicketBoardFilters rejects the one combination the board's assignee key
// cannot mean at once (odd/tasks/internal-panel.md B3). `assignee` carries one
// value — an account id, or the word `none` for the unassigned pool — so a query
// carrying both is a caller mistake, and it is refused with a semantic error
// instead of resolved by a silent precedence rule: either precedence would answer
// a question nobody asked with a board that looks authoritative.
//
// This is the ONLY place the rule is decided. The store's contradictory
// intersection is empty by construction (`assigned_to IS NULL` AND
// `assigned_to = ?`), so a caller that reached it anyway would read an empty
// board, never a wider one.
func validateTicketBoardFilters(query dto.TicketQuery) error {
	if query.UnassignedOnly && strings.TrimSpace(query.AssignedTo) != "" {
		return newSemanticError(CodeInvalidTicket,
			"no se puede filtrar a la vez por una persona y por los tickets sin asignar.")
	}
	return nil
}

// normalizeTicketQuery applies the page policy: absent (or nonsense) means the
// default, an oversized request is capped instead of refused, and a negative
// offset is zero.
func normalizeTicketQuery(query dto.TicketQuery) dto.TicketQuery {
	query.ClientID = strings.TrimSpace(query.ClientID)

	switch {
	case query.Limit <= 0:
		query.Limit = DefaultTicketListLimit
	case query.Limit > MaxTicketListLimit:
		query.Limit = MaxTicketListLimit
	}
	if query.Offset < 0 {
		query.Offset = 0
	}
	return query
}

// GetBoardTicket is the read behind the panel's ticket detail: ONE ticket with its
// history, plus the transitions its type declares from the state the ticket is in
// (odd/tasks/internal-panel.md B2 and B6).
//
// It exists because the panel cannot answer those two questions by itself. The
// ticket has to be resolved with the SAME visibility rule the board lists with, and
// that rule is derived from the resolved caller (visibilityFor), so it can only be
// applied inside this layer: a transport that resolved the ticket itself would
// either widen the view (any id answers) or have to re-implement RF8. And the
// transitions owe B6's flag — the extra confirmation a transition that notifies
// requires — which is a fact of the ticket's TYPE configuration: a form carrying
// `type`/`from` would let the client decide whether the gate applies.
//
// Both gates are re-asserted here (AGENTS.md boundary contract 1, double RBAC): the
// reader gate refuses a caller without a resolved identity, and the internal gate
// refuses a client role — the board is the team's queue, not the client's view of
// the business (list_my_tickets is where a client reads its own tickets).
type GetBoardTicket struct {
	tickets   TicketStore
	workflows domain.WorkflowConfigStore
	wiring    *ticketOptions
}

// NewGetBoardTicket wires the use case. Both ports are fail-closed: without the
// store there is no ticket to resolve, and without the workflow store the
// transitions — and the B6 flag they carry — could not be computed, which would
// answer a detail that silently skips the confirmation gate. The options arrive for
// the same reason every other ticket-engine use case takes them: one engine, one
// wiring.
func NewGetBoardTicket(tickets TicketStore, workflows domain.WorkflowConfigStore, options ...TicketOption) (*GetBoardTicket, error) {
	if tickets == nil {
		return nil, errors.New("tickets: se requiere un TicketStore para leer el detalle del board")
	}
	if workflows == nil {
		return nil, errors.New("tickets: se requiere un WorkflowConfigStore para leer el detalle del board")
	}
	wiring, err := applyTicketOptions(options)
	if err != nil {
		return nil, err
	}
	return &GetBoardTicket{tickets: tickets, workflows: workflows, wiring: wiring}, nil
}

// Execute returns the ticket with its history and its available transitions.
//
// The order of the decisions is the contract:
//
//  1. the gates (resolved reader, internal team) — a caller that may not read the
//     board reads nothing at all;
//  2. the identifier (an empty one is a semantic rejection, not a store query);
//  3. the ticket, where "does not exist" is the same rejection every other ticket
//     action uses;
//  4. the VISIBILITY (B2), which is the reason this read lives here: a ticket
//     outside the caller's RF8 view answers exactly like a missing one — same code,
//     same sentence — so the rejection never confirms that the id is a real ticket
//     of this business. The type configuration is read AFTER this step, so even an
//     invisible ticket with a broken configuration cannot answer a different error
//     and leak its existence;
//  5. the ticket's type configuration, read only to know which transitions exist
//     and which of them notify. A configuration that cannot be read is an INTERNAL
//     error, never a detail with no transitions: an empty list would let the panel
//     skip B6's confirmation silently for every transition of that ticket.
func (uc *GetBoardTicket) Execute(ctx context.Context, caller auth.Caller, ticketID string) (dto.BoardTicketDetail, error) {
	if err := requireTicketReader(caller); err != nil {
		return dto.BoardTicketDetail{}, err
	}
	if err := requireTicketLister(caller); err != nil {
		return dto.BoardTicketDetail{}, err
	}

	id := strings.TrimSpace(ticketID)
	if id == "" {
		return dto.BoardTicketDetail{}, errTicketIDRequired
	}

	ticket, found, err := uc.tickets.GetTicket(ctx, id)
	if err != nil {
		return dto.BoardTicketDetail{}, fmt.Errorf("tickets: leer el ticket: %w", err)
	}
	if !found {
		return dto.BoardTicketDetail{}, errTicketNotFound
	}

	// B2: the SAME rule the board listed the ticket with. An invisible ticket is
	// refused with the not-found rejection above, never with a message that
	// distinguishes "exists but is not yours" from "does not exist".
	visibility, err := visibilityFor(caller)
	if err != nil {
		return dto.BoardTicketDetail{}, err
	}
	if !ticketVisibleTo(visibility, ticket) {
		return dto.BoardTicketDetail{}, errTicketNotFound
	}

	config, err := boardWorkflow(ctx, uc.workflows, ticket)
	if err != nil {
		return dto.BoardTicketDetail{}, err
	}
	transitions, err := boardTransitions(config, ticket, caller)
	if err != nil {
		return dto.BoardTicketDetail{}, err
	}

	events, err := uc.tickets.ListTicketEvents(ctx, ticket.ID)
	if err != nil {
		return dto.BoardTicketDetail{}, fmt.Errorf("tickets: leer el historial del ticket: %w", err)
	}

	return dto.BoardTicketDetail{
		Ticket:      dto.TicketView{Ticket: ticket, Events: events},
		Transitions: transitions,
	}, nil
}

// boardWorkflow reads the configuration of the ticket's type for the board's read.
//
// It does NOT reuse loadWorkflow, and the difference is deliberate: that helper is the
// engine's fail-closed gate for configurations it is about to EXECUTE (it phrases
// "no existe el tipo de ticket" as a semantic rejection, which is right when a human
// named the type). Here nobody chose the type — it is the stored type of a ticket that
// exists — so a missing or unreadable configuration is not a caller mistake, it is a
// broken database, and the honest answer is the internal error the panel renders as a
// failure. Returning the semantic rejection instead would tell the operator to fix a
// type they never named, and returning a detail with no transitions would skip B6's
// gate.
func boardWorkflow(ctx context.Context, workflows domain.WorkflowConfigStore, ticket dto.TicketRecord) (domain.WorkflowConfig, error) {
	config, found, err := workflows.LoadConfig(ctx, strings.TrimSpace(ticket.TicketType))
	if err != nil {
		return domain.WorkflowConfig{}, fmt.Errorf(
			"tickets: leer el workflow del tipo %q del ticket %s: %w", ticket.TicketType, ticket.ID, err)
	}
	if !found {
		return domain.WorkflowConfig{}, fmt.Errorf(
			"tickets: el tipo %q del ticket %s no tiene un workflow configurado", ticket.TicketType, ticket.ID)
	}
	return config, nil
}

// boardTransitions computes the transitions offered for one ticket, with B6's flag.
//
// The rule is B6's verbatim: a transition notifies when the DESTINATION state has
// OnEnterAlert or the ORIGIN state (the state the ticket is in) has OnExitAlert. The
// two flags are read from the same configuration that declares the transition, so the
// answer can never disagree with what the transition will actually do when executed.
// An empty result is a real answer: the ticket's state declares no outgoing
// transition, so it is terminal and the board offers nothing.
//
// Only the transitions the CALLER may execute are offered (rider
// R1-board-transitions-no-role-filter). The predicate is the one the execute path
// already enforces (TransitionConfig.CanBeExecutedBy, the "rol autorizado por
// transición" of RF6), read here from the same config: a panel that rendered a
// transition the role cannot perform would show a button that always fails, and it
// would disclose the restricted shape of the workflow to a role that may not run it.
// The execution path still re-asserts it, so this list is a filter and never an
// authorization.
//
// A state the configuration does not declare is refused as an internal error instead
// of being treated as "does not notify": that case means the ticket (or a transition
// of its type) points at a state the type no longer declares, and answering
// Notifies=false for it would be a silent authorization of an unconfirmed action.
func boardTransitions(config domain.WorkflowConfig, ticket dto.TicketRecord, caller auth.Caller) ([]dto.BoardTransition, error) {
	from := string(ticket.State)
	source, declared := config.State(from)
	if !declared {
		return nil, fmt.Errorf(
			"tickets: el ticket %s está en el estado %q, que el workflow del tipo %q no declara",
			ticket.ID, from, config.TypeName)
	}

	// One mapping for the whole list: the caller's resolved role, in the transition
	// vocabulary of the domain (a client or an unknown role ranks 0 and executes
	// nothing, which is the same fail-closed answer CanBeExecutedBy gives).
	role := transitionRoleOf(caller.Role)

	transitions := make([]dto.BoardTransition, 0, len(config.Transitions))
	for _, transition := range config.Transitions {
		if transition.From != from {
			continue
		}
		target, declared := config.State(transition.To)
		if !declared {
			return nil, fmt.Errorf(
				"tickets: el workflow del tipo %q declara la transición %q → %q hacia un estado que no declara",
				config.TypeName, transition.From, transition.To)
		}
		// The role filter comes AFTER the config-integrity checks: a broken config is a
		// broken database for every caller, not only for the ones allowed to run that
		// edge.
		if !transition.CanBeExecutedBy(role) {
			continue
		}
		transitions = append(transitions, dto.BoardTransition{
			State:    transition.To,
			Notifies: source.OnExitAlert || target.OnEnterAlert,
		})
	}
	return transitions, nil
}

// AddTicketNote is the re-engagement base of RF5 behind add_ticket_note: "si el
// Cliente vuelve sobre lo mismo con un ticket abierto de ese tipo, sus mensajes
// se agregan como eventos al ticket existente y no se crea uno nuevo".
//
// The use case appends the message as an event of the existing ticket and moves
// its activity in ONE repository operation, so it is that one open ticket that
// grows instead of the funnel counter. Finding "the open ticket of that type" is
// the caller's loop (Hermes lists the client's tickets with list_my_tickets and
// appends here); F1 does not guess which conversation a message belongs to.
//
// A CLOSED ticket rejects the note: "ticket nuevo solo cuando el anterior está
// cerrado" (RF5). Reopening a closed conversation by writing into it would erase
// the very boundary the re-engagement policy is built on, so the client is told
// to open a new ticket instead.
//
// "Closed" is CONFIGURATION since F2 (rider R3-001): a state is terminal when the
// ticket's type declares no transition out of it (domain.WorkflowConfig.
// IsTerminal), and the fixed 'cerrado' value is gone. The rule is enforced TWICE:
// read here for the readable rejection, and again by the guard inside the
// repository transaction — derived from the same configured transitions — which
// is what makes it hold under concurrency.
type AddTicketNote struct {
	tickets   TicketStore
	workflows domain.WorkflowConfigStore
}

// NewAddTicketNote wires the use case. The workflow store is required because the
// closed rule is read from the ticket's type configuration, not from a fixed
// state name.
func NewAddTicketNote(tickets TicketStore, workflows domain.WorkflowConfigStore) (*AddTicketNote, error) {
	if tickets == nil {
		return nil, errors.New("tickets: se requiere un TicketStore para anotar tickets")
	}
	if workflows == nil {
		return nil, errors.New("tickets: se requiere un WorkflowConfigStore para anotar tickets")
	}
	return &AddTicketNote{tickets: tickets, workflows: workflows}, nil
}

// Execute appends the note and returns the ticket with its updated history.
//
// The authorization (ownership, caller identity) and the readable rejections are
// decided here; the ATOMICITY belongs to the repository, which writes the event,
// the activity of the ticket and the readback in one transaction under the
// open-state guard. The read below is what phrases "not found" and "closed" for
// a human, and the guard is what still holds when another actor closes the
// ticket between that read and the write.
func (uc *AddTicketNote) Execute(ctx context.Context, caller auth.Caller, note dto.TicketNote) (dto.TicketNoteResult, error) {
	if err := requireTicketReader(caller); err != nil {
		return dto.TicketNoteResult{}, err
	}

	text, err := validateTicketNoteText(note.Text)
	if err != nil {
		return dto.TicketNoteResult{}, err
	}

	ticketID := strings.TrimSpace(note.TicketID)
	if ticketID == "" {
		return dto.TicketNoteResult{}, errTicketIDRequired
	}

	ticket, found, err := uc.tickets.GetTicket(ctx, ticketID)
	if err != nil {
		return dto.TicketNoteResult{}, fmt.Errorf("tickets: leer el ticket: %w", err)
	}
	if !found {
		return dto.TicketNoteResult{}, errTicketNotFound
	}

	if !caller.Role.IsInternal() && ticket.ClientID != ticketActor(caller) {
		// A client naming somebody else's ticket gets the SAME rejection as a
		// ticket that does not exist: the answer must not confirm which ids are
		// tickets of this business (no oracle).
		return dto.TicketNoteResult{}, errTicketNotFound
	}

	config, err := loadWorkflow(ctx, uc.workflows, ticket.TicketType)
	if err != nil {
		return dto.TicketNoteResult{}, err
	}
	if config.IsTerminal(string(ticket.State)) {
		return dto.TicketNoteResult{}, errTicketClosed
	}

	payload, err := encodeTicketEventPayload(ticketNotePayload{Text: maskPhoneRuns(text)})
	if err != nil {
		return dto.TicketNoteResult{}, fmt.Errorf("tickets: anotar el ticket: %w", err)
	}

	updated, applied, err := uc.tickets.AddTicketNote(ctx, dto.TicketNoteAppend{
		TicketID: ticket.ID,
		Event: dto.NewTicketEvent{
			TicketID: ticket.ID,
			Actor:    ticketActor(caller),
			Kind:     dto.TicketEventKindNote,
			Payload:  payload,
		},
	})
	if err != nil {
		return dto.TicketNoteResult{}, fmt.Errorf("tickets: anotar el ticket: %w", err)
	}
	if !applied {
		// The open-state guard refused the write: another actor closed (or removed)
		// the ticket between the read above and the write. The rejection is the one
		// that path already owns, never a silent insertion into a closed history.
		return dto.TicketNoteResult{}, uc.rejectStaleNote(ctx, ticket.ID)
	}

	events, err := uc.tickets.ListTicketEvents(ctx, ticket.ID)
	if err != nil {
		return dto.TicketNoteResult{}, fmt.Errorf("tickets: leer el historial del ticket: %w", err)
	}
	return dto.TicketNoteResult{Ticket: updated, Events: events}, nil
}

// rejectStaleNote phrases the rejection of a note the open-state guard refused.
//
// The guard is binary (the row is open or it is not), so one more read tells
// "closed meanwhile" apart from "gone", which is what lets the caller receive
// the same error the pre-write check would have produced.
func (uc *AddTicketNote) rejectStaleNote(ctx context.Context, ticketID string) error {
	ticket, found, err := uc.tickets.GetTicket(ctx, ticketID)
	if err != nil {
		return fmt.Errorf("tickets: leer el ticket: %w", err)
	}
	if !found {
		return errTicketNotFound
	}
	config, err := loadWorkflow(ctx, uc.workflows, ticket.TicketType)
	if err != nil {
		return err
	}
	if config.IsTerminal(string(ticket.State)) {
		return errTicketClosed
	}
	// Unreachable while the guard and IsTerminal are the same rule (the guard
	// refused because the state is terminal); kept as the honest fallback of a
	// guard whose reason we cannot name.
	return newSemanticError(CodeTicketStateChanged,
		"el ticket cambió mientras lo operabas: volvé a leerlo e intentá de nuevo.")
}

// TransitionTicket is the transition of RF5 behind transition_ticket, executed by
// the configured workflow of the ticket's type (RF6).
//
// F1 validated the target state against a fixed vocabulary; F2 asks the type's
// configuration instead — is the destination a declared state? does the config
// declare this exact from→to transition? — and refuses anything else, so the
// engine can never move a ticket along an edge nobody configured. The audit is
// unchanged: the state change and its event (with actor, from and to) are written
// in one transaction, so the history can never show a transition that did not
// happen or miss one that did.
type TransitionTicket struct {
	tickets   TicketStore
	workflows domain.WorkflowConfigStore
	rotation  AreaRotator
	wiring    *ticketOptions
}

// NewTransitionTicket wires the use case. Every port is fail-closed: without the
// workflow store there is no engine (only a fixed vocabulary, which F2 retired),
// and without the rotation the round-robin rule of a configured transition could
// not resolve an assignee. The notification seam and the clock arrive as options
// (see WithAlertWriter and WithClock).
func NewTransitionTicket(tickets TicketStore, workflows domain.WorkflowConfigStore, rotation AreaRotator, options ...TicketOption) (*TransitionTicket, error) {
	if tickets == nil {
		return nil, errors.New("tickets: se requiere un TicketStore para transicionar tickets")
	}
	if workflows == nil {
		return nil, errors.New("tickets: se requiere un WorkflowConfigStore para transicionar tickets")
	}
	if rotation == nil {
		return nil, errors.New("tickets: se requiere un AreaRotator para transicionar tickets")
	}
	wiring, err := applyTicketOptions(options)
	if err != nil {
		return nil, err
	}
	return &TransitionTicket{tickets: tickets, workflows: workflows, rotation: rotation, wiring: wiring}, nil
}

// Execute moves the ticket through the transition the workflow declares.
func (uc *TransitionTicket) Execute(ctx context.Context, caller auth.Caller, cmd dto.TransitionCommand) (dto.TransitionTicketResult, error) {
	if err := requireTicketOperator(caller); err != nil {
		return dto.TransitionTicketResult{}, err
	}

	ticketID := strings.TrimSpace(cmd.TicketID)
	if ticketID == "" {
		return dto.TransitionTicketResult{}, errTicketIDRequired
	}

	ticket, found, err := uc.tickets.GetTicket(ctx, ticketID)
	if err != nil {
		return dto.TransitionTicketResult{}, fmt.Errorf("tickets: leer el ticket: %w", err)
	}
	if !found {
		return dto.TransitionTicketResult{}, errTicketNotFound
	}

	config, err := loadWorkflow(ctx, uc.workflows, ticket.TicketType)
	if err != nil {
		return dto.TransitionTicketResult{}, err
	}

	target := dto.TicketState(strings.TrimSpace(string(cmd.State)))
	if target == "" {
		return dto.TransitionTicketResult{}, invalidTicketStateError("indicá el estado destino del ticket.")
	}
	// One lookup answers both questions about the destination: does the type
	// declare it, and (when it does) what deadline does it carry.
	destination, declared := config.State(string(target))
	if !declared {
		return dto.TransitionTicketResult{}, invalidTicketStateError(fmt.Sprintf(
			"el estado '%s' no existe en el workflow del tipo '%s'.", target, config.TypeName))
	}
	if ticket.State == target {
		return dto.TransitionTicketResult{}, invalidTicketStateError(fmt.Sprintf(
			"el ticket ya está en el estado '%s'.", target))
	}

	transition, declared := config.Transition(string(ticket.State), string(target))
	if !declared {
		return dto.TransitionTicketResult{}, invalidTicketStateError(fmt.Sprintf(
			"no se puede pasar el ticket del estado '%s' al '%s': esa transición no está declarada en el workflow del tipo '%s'.",
			ticket.State, target, config.TypeName))
	}

	// RF6: "rol autorizado por transición". The transport and requireTicketOperator
	// already narrowed the caller to an internal role; this is the PER-TRANSITION
	// minimum the Owner configured, and a role below it is refused with the
	// semantic role rejection (a client never gets here: it is not a transition
	// role at all, so the same check would refuse it before this message).
	if !transition.CanBeExecutedBy(transitionRoleOf(caller.Role)) {
		return dto.TransitionTicketResult{}, newSemanticError(CodeRoleNotAllowed, fmt.Sprintf(
			"tu rol no permite pasar un ticket del estado '%s' al '%s': el workflow del tipo '%s' reserva esa transición al rol %s o superior.",
			ticket.State, target, config.TypeName, transition.MinRole))
	}

	// RF6: "auto-asignación round-robin del área". The rotation is asked only when
	// the transition declares it AND the ticket sits in an area; an area with no
	// members answers "" and the ticket stays in the queue.
	assignee := ""
	if transition.RoundRobin && ticket.AreaID != "" {
		assignee, err = uc.rotation.NextAreaAssignee(ctx, ticket.AreaID)
		if err != nil {
			return dto.TransitionTicketResult{}, fmt.Errorf("tickets: resolver el asignado del área: %w", err)
		}
	}

	payload, err := encodeTicketEventPayload(ticketTransitionPayload{
		From:       ticket.State,
		To:         target,
		AssignedTo: assignee,
	})
	if err != nil {
		return dto.TransitionTicketResult{}, fmt.Errorf("tickets: transicionar el ticket: %w", err)
	}

	// One clock read for the whole operation (clock.go): the deadline of the state
	// this call enters is computed from THIS instant and from no other. The row's
	// updated_at/closed_at of the same statement are the adapter's own stamps (SQL
	// strftime('now')), so they remain a second read of the host clock — the
	// residual clock.go names, closed by carrying this instant in the carrier (dto)
	// and binding it in the adapter instead of calling strftime.
	now := uc.wiring.clock.Now()

	applied, err := uc.tickets.TransitionTicket(ctx, dto.TicketTransition{
		TicketID: ticket.ID,
		From:     ticket.State,
		To:       target,
		// The three computed columns are configuration answers, decided here and
		// written by the adapter in the same guarded statement as the state.
		// One read for the whole operation: the deadline and the timestamps the adapter
		// writes come from `now`, never from SQL's own clock (row R3-tickets-rotation-renamed).
		At:         canonicalInstant(now),
		DeadlineAt: nextDeadline(destination, now),
		Closes:     config.IsTerminal(string(target)),
		AssignTo:   assignee,
		Event: dto.NewTicketEvent{
			TicketID: ticket.ID,
			Actor:    ticketActor(caller),
			Kind:     dto.TicketEventKindTransition,
			Payload:  payload,
		},
	})
	if err != nil {
		return dto.TransitionTicketResult{}, fmt.Errorf("tickets: transicionar el ticket: %w", err)
	}
	if !applied {
		// Another actor moved the ticket between the read and the guarded write.
		// The answer is a rejection, never a silent overwrite.
		return dto.TransitionTicketResult{}, newSemanticError(CodeTicketStateChanged,
			"el ticket cambió mientras lo operabas: volvé a leerlo e intentá de nuevo.")
	}

	updated, found, err := uc.tickets.GetTicket(ctx, ticket.ID)
	if err != nil {
		return dto.TransitionTicketResult{}, fmt.Errorf("tickets: leer el ticket transicionado: %w", err)
	}
	if !found {
		return dto.TransitionTicketResult{}, fmt.Errorf("tickets: el ticket %s no se encontró después de transicionarlo", ticket.ID)
	}

	// RF11: the on-exit/on-enter rules of the states this transition left and
	// entered, enqueued against the ticket as it is stored AFTER the guarded write
	// (so the round-robin assignee is the target). Same ordering rule and same reason
	// as the creation: the state change is committed first, and the notification is
	// the only thing a failure can lose.
	// Same non-fatal rule as the creation (rider R3-001): the transition is already
	// durable when this hook runs, and a caller retry on a phantom failure would
	// replay a state change the audit already recorded. The loss of one notification
	// is the accepted seam contract (rf11 re-reads make it recoverable).
	// Same diagnosable loss (R3-...-002): the transition audited its event, so a
	// log line is what turns "why did Hermes never get this?" into one grep.
	if err := uc.notifyStateAlerts(ctx, config, string(ticket.State), destination, updated); err != nil {
		log.Printf("crm-ai-business: alerta de estado no encolada para el ticket %s: %v", ticket.ID, err)
	}

	events, err := uc.tickets.ListTicketEvents(ctx, ticket.ID)
	if err != nil {
		return dto.TransitionTicketResult{}, fmt.Errorf("tickets: leer el historial del ticket: %w", err)
	}
	return dto.TransitionTicketResult{Ticket: updated, Events: events}, nil
}

// TakeTicket is the self-assignment of RF9:486 behind the panel's `tomar`:
// "tomar un ticket no asignado de su área".
//
// It is a SELF-assignment and never an assignment to a third party: RF9 gives the
// staff the ticket it takes for itself, and L4 gives it a board "de su
// visibilidad", not people management. That is why the carrier names no account and
// the assignee is always ticketActor(caller).
//
// The preconditions, in the order they are decided (odd/tasks/internal-panel.md B2
// "toda acción resuelve primero el ticket con la misma regla de visibilidad del
// listado"):
//
//   - the caller is internal (client and unresolved roles are refused);
//   - the ticket exists AND is inside the caller's view — a ticket assigned to
//     somebody else is invisible to a staff caller and answers exactly like a
//     ticket that does not exist, so the refusal never confirms it (no oracle);
//   - the ticket is UNASSIGNED (taking one that somebody else holds is the
//     semantic "ya está asignado" rejection);
//   - for a staff caller, the ticket's area is one of its areas (owner/admin are
//     not bound by membership: L4 makes them responsible for the whole business).
//     An area-less ticket has no membership to check and is the shared pool RF8
//     already treats as everybody's — the 'consulta' template declares no default
//     area, and refusing it would strand those tickets forever.
//
// The atomicity belongs to the repository: the assignment and its event are one
// transaction guarded by `assigned_to IS NULL`, so two people taking the same
// ticket at the same time produce exactly one winner. The read above is what
// phrases the rejections a person reads; the guard is what still holds when
// somebody else takes the ticket between that read and the write.
type TakeTicket struct {
	tickets TicketStore
	areas   TicketAreaMembership
	wiring  *ticketOptions
}

// NewTakeTicket wires the use case. Both ports are fail-closed: without the store
// there is nothing to assign, and without the membership read the RF9 area rule
// could not be decided for a staff caller (the alternative — trusting the ticket's
// area because it was visible — would let a staff take any unassigned ticket of any
// area, which is exactly what the rule restricts). The clock arrives as an option
// (see WithClock).
func NewTakeTicket(tickets TicketStore, areas TicketAreaMembership, options ...TicketOption) (*TakeTicket, error) {
	if tickets == nil {
		return nil, errors.New("tickets: se requiere un TicketStore para tomar tickets")
	}
	if areas == nil {
		return nil, errors.New("tickets: se requiere la pertenencia a áreas para tomar tickets")
	}
	wiring, err := applyTicketOptions(options)
	if err != nil {
		return nil, err
	}
	return &TakeTicket{tickets: tickets, areas: areas, wiring: wiring}, nil
}

// Execute assigns the ticket to the caller and returns it with its history.
func (uc *TakeTicket) Execute(ctx context.Context, caller auth.Caller, cmd dto.TakeCommand) (dto.TicketAssignmentResult, error) {
	if err := requireTicketTaker(caller); err != nil {
		return dto.TicketAssignmentResult{}, err
	}

	ticketID := strings.TrimSpace(cmd.TicketID)
	if ticketID == "" {
		return dto.TicketAssignmentResult{}, errTicketIDRequired
	}

	ticket, found, err := uc.tickets.GetTicket(ctx, ticketID)
	if err != nil {
		return dto.TicketAssignmentResult{}, fmt.Errorf("tickets: leer el ticket: %w", err)
	}
	if !found {
		return dto.TicketAssignmentResult{}, errTicketNotFound
	}

	// B2: the action resolves the ticket with the SAME rule the board lists with, and
	// an invisible ticket answers like an inexistent one. For a staff caller that rule
	// is "the unassigned pool plus my own assignments", so a ticket somebody else
	// already holds is refused here — with the not-found rejection, which is what keeps
	// the answer from confirming that the id is a real ticket of this business.
	visibility, err := visibilityFor(caller)
	if err != nil {
		return dto.TicketAssignmentResult{}, err
	}
	if !ticketVisibleTo(visibility, ticket) {
		return dto.TicketAssignmentResult{}, errTicketNotFound
	}

	if ticket.AssignedTo == ticketActor(caller) {
		// Taking what is already mine is a no-op, not an error — the same rule the
		// assignment follows when it names the account that already holds the ticket.
		// Reporting "ya está tomado" here would be false: nobody else took it.
		return ticketAssignmentResult(ctx, uc.tickets, ticket.ID)
	}
	if ticket.AssignedTo != "" {
		// Only an owner/admin reaches this branch (a staff's view excluded the ticket
		// above), so the message can state the fact instead of hiding it.
		return dto.TicketAssignmentResult{}, errTicketTaken
	}

	if err := uc.requireAreaMembership(ctx, caller, ticket); err != nil {
		return dto.TicketAssignmentResult{}, err
	}

	payload, err := encodeTicketEventPayload(ticketAssignmentPayload{AssignedTo: ticketActor(caller)})
	if err != nil {
		return dto.TicketAssignmentResult{}, fmt.Errorf("tickets: tomar el ticket: %w", err)
	}

	// One clock read for the whole operation (clock.go): the activity stamp the
	// adapter writes comes from THIS instant, never from SQL's own clock.
	now := uc.wiring.clock.Now()

	applied, err := uc.tickets.TakeTicket(ctx, dto.TicketAssignment{
		TicketID:   ticket.ID,
		AssigneeID: ticketActor(caller),
		At:         canonicalInstant(now),
		Event: dto.NewTicketEvent{
			TicketID: ticket.ID,
			Actor:    ticketActor(caller),
			Kind:     dto.TicketEventKindAssigned,
			Payload:  payload,
		},
	})
	if err != nil {
		return dto.TicketAssignmentResult{}, fmt.Errorf("tickets: tomar el ticket: %w", err)
	}
	if !applied {
		// The `assigned_to IS NULL` guard refused: another actor took the ticket
		// between the read and the write. Nothing was written.
		return dto.TicketAssignmentResult{}, errTicketTaken
	}

	return ticketAssignmentResult(ctx, uc.tickets, ticket.ID)
}

// requireAreaMembership enforces the area half of RF9's take precondition.
func (uc *TakeTicket) requireAreaMembership(ctx context.Context, caller auth.Caller, ticket dto.TicketRecord) error {
	if caller.Role.CanManageWorkflows() || ticket.AreaID == "" {
		// See the type comment: L4 leaves owner/admin responsible for the whole
		// business ("Owner todo"), and an area-less ticket belongs to no area a
		// membership could be checked against.
		return nil
	}

	areas, err := uc.areas.ListAreasByAccount(ctx, ticketActor(caller))
	if err != nil {
		return fmt.Errorf("tickets: leer las áreas del staff: %w", err)
	}
	for _, area := range areas {
		if area.ID == ticket.AreaID {
			return nil
		}
	}
	return newSemanticError(CodeRoleNotAllowed,
		"ese ticket es de un área de la que no sos miembro: pedile a un admin que te sume al área o que lo asigne.")
}

// AssignTicket is the assignment of odd/tasks/internal-panel.md B2 behind the
// panel's `asignar`: an owner/admin hands a ticket to any internal active account.
//
// The two preconditions B2 names are decided here, before anything is written: the
// caller manages the business (staff is refused with the semantic role rejection),
// and the target account exists, is internal and is active — a clients row, a
// client-role account or a deactivated one is refused instead of being stored as an
// assignee nobody can act as.
//
// Reassignment is allowed: an owner/admin may move a ticket from one account to
// another, and assigning it to the account that already holds it is a no-op that
// still audits the call (see TicketStore.AssignTicket).
type AssignTicket struct {
	tickets  TicketStore
	accounts TicketAssigneeDirectory
	wiring   *ticketOptions
}

// NewAssignTicket wires the use case. Both ports are fail-closed: without the store
// there is nothing to assign, and without the directory the target account could only
// be trusted by believing the caller, which is the one thing this product never does
// (PRD §3.8). The clock arrives as an option (see WithClock).
func NewAssignTicket(tickets TicketStore, accounts TicketAssigneeDirectory, options ...TicketOption) (*AssignTicket, error) {
	if tickets == nil {
		return nil, errors.New("tickets: se requiere un TicketStore para asignar tickets")
	}
	if accounts == nil {
		return nil, errors.New("tickets: se requiere un directorio de cuentas para asignar tickets")
	}
	wiring, err := applyTicketOptions(options)
	if err != nil {
		return nil, err
	}
	return &AssignTicket{tickets: tickets, accounts: accounts, wiring: wiring}, nil
}

// Execute assigns the ticket to the chosen account and returns it with its history.
func (uc *AssignTicket) Execute(ctx context.Context, caller auth.Caller, cmd dto.AssignCommand) (dto.TicketAssignmentResult, error) {
	if err := requireTicketAssigner(caller); err != nil {
		return dto.TicketAssignmentResult{}, err
	}

	ticketID := strings.TrimSpace(cmd.TicketID)
	if ticketID == "" {
		return dto.TicketAssignmentResult{}, errTicketIDRequired
	}

	accountID := strings.TrimSpace(cmd.AccountID)
	if accountID == "" {
		return dto.TicketAssignmentResult{}, newSemanticError(CodeInvalidTicket,
			"indicá la cuenta del equipo que va a recibir el ticket.")
	}

	eligibility, err := uc.accounts.AccountEligibility(ctx, accountID)
	if err != nil {
		return dto.TicketAssignmentResult{}, fmt.Errorf("tickets: verificar la cuenta destino: %w", err)
	}
	if !eligibility.Exists {
		return dto.TicketAssignmentResult{}, newSemanticError(CodeAccountNotFound,
			"no existe una cuenta con ese identificador.")
	}
	// The role is mapped here, at the boundary that knows auth: an unrecognized
	// stored value is not internal (fail-closed), and 'client' is refused with the
	// rest — a clients row can never be an assignee of the team's queue.
	if !auth.Role(eligibility.Role).IsInternal() || !eligibility.Enabled {
		return dto.TicketAssignmentResult{}, newSemanticError(CodeAccountNotAssignable,
			"esa cuenta no puede recibir el ticket: la cuenta destino tiene que ser interna y estar activa. Elegí otra de la lista.")
	}

	payload, err := encodeTicketEventPayload(ticketAssignmentPayload{AssignedTo: accountID})
	if err != nil {
		return dto.TicketAssignmentResult{}, fmt.Errorf("tickets: asignar el ticket: %w", err)
	}

	// One clock read for the whole operation (clock.go).
	now := uc.wiring.clock.Now()

	applied, err := uc.tickets.AssignTicket(ctx, dto.TicketAssignment{
		TicketID:   ticketID,
		AssigneeID: accountID,
		At:         canonicalInstant(now),
		Event: dto.NewTicketEvent{
			TicketID: ticketID,
			Actor:    ticketActor(caller),
			Kind:     dto.TicketEventKindAssigned,
			Payload:  payload,
		},
	})
	if err != nil {
		return dto.TicketAssignmentResult{}, fmt.Errorf("tickets: asignar el ticket: %w", err)
	}
	if !applied {
		// The write matched no row: no ticket carries the id. Nothing was written.
		return dto.TicketAssignmentResult{}, errTicketNotFound
	}

	return ticketAssignmentResult(ctx, uc.tickets, ticketID)
}

// ticketVisibleTo reports whether the caller's RF8 view includes one ticket. It is
// the use-case mirror of the predicate every ticket read binds
// (`? = 1 OR t.assigned_to IS NULL OR t.assigned_to = ?`): an unrestricted caller
// reads the whole business, a bound one reads the unassigned pool plus its own
// assignments. It exists so an action can resolve a ticket with the SAME rule the
// board listed it with (B2) without a second read that a concurrent write could
// make disagree.
func ticketVisibleTo(visibility dto.TicketVisibility, ticket dto.TicketRecord) bool {
	if visibility.Unrestricted {
		return true
	}
	return ticket.AssignedTo == "" || ticket.AssignedTo == visibility.ViewerID
}

// ticketAssignmentResult reads the ticket back after an assignment and attaches its
// history, which is the shape both assignment use cases answer with.
func ticketAssignmentResult(ctx context.Context, store TicketStore, ticketID string) (dto.TicketAssignmentResult, error) {
	updated, found, err := store.GetTicket(ctx, ticketID)
	if err != nil {
		return dto.TicketAssignmentResult{}, fmt.Errorf("tickets: leer el ticket asignado: %w", err)
	}
	if !found {
		return dto.TicketAssignmentResult{}, fmt.Errorf("tickets: el ticket %s no se encontró después de asignarlo", ticketID)
	}

	events, err := store.ListTicketEvents(ctx, ticketID)
	if err != nil {
		return dto.TicketAssignmentResult{}, fmt.Errorf("tickets: leer el historial del ticket: %w", err)
	}
	return dto.TicketAssignmentResult{Ticket: updated, Events: events}, nil
}

// The event payload documents. They are typed structs instead of maps so a
// payload key cannot be invented at a call site, and so the audit of a kind always
// has the same shape.
type (
	// ticketCreatedPayload is the opening event of a ticket. It names the type by
	// its configured NAME, not by its internal UUID: the type is what the engine
	// loads the config by, and the name survives a re-seeded row.
	ticketCreatedPayload struct {
		TicketType string          `json:"ticket_type"`
		State      dto.TicketState `json:"state"`
		Motive     string          `json:"motive"`
	}

	// ticketNotePayload is a note or re-engagement message.
	ticketNotePayload struct {
		Text string `json:"text"`
	}

	// ticketTransitionPayload is a state change. AssignedTo is present only when
	// the transition's round-robin rule assigned the ticket: RF5 audits every
	// assignment change, and the assignment happens as part of the transition.
	ticketTransitionPayload struct {
		From       dto.TicketState `json:"from"`
		To         dto.TicketState `json:"to"`
		AssignedTo string          `json:"assigned_to,omitempty"`
	}

	// ticketAssignmentPayload is an assignment outside a transition (the staff's
	// "tomar" and the owner/admin's "asignar"). It names the account the ticket now
	// belongs to; who held it before is already in the earlier events of the same
	// history, so the audit does not restate it.
	ticketAssignmentPayload struct {
		AssignedTo string `json:"assigned_to"`
	}
)

// encodeTicketEventPayload marshals one event payload document.
func encodeTicketEventPayload(payload any) (string, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("serializar el evento del ticket: %w", err)
	}
	return string(encoded), nil
}

// validateTicketMotive trims the motive and applies its rules.
func validateTicketMotive(motive string) (string, error) {
	trimmed := strings.TrimSpace(motive)
	if trimmed == "" {
		return "", newSemanticError(CodeInvalidTicket,
			"el motivo del ticket es obligatorio: un mensaje sin motivo de negocio no genera ticket.")
	}
	if utf8.RuneCountInString(trimmed) > MaxTicketMotiveLen {
		return "", newSemanticError(CodeInvalidTicket, fmt.Sprintf(
			"el motivo del ticket no puede superar los %d caracteres.", MaxTicketMotiveLen))
	}
	return trimmed, nil
}

// validateTicketNoteText trims the note and applies its rules.
func validateTicketNoteText(text string) (string, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", newSemanticError(CodeInvalidTicket, "el texto de la nota es obligatorio.")
	}
	if utf8.RuneCountInString(trimmed) > MaxTicketNoteLen {
		return "", newSemanticError(CodeInvalidTicket, fmt.Sprintf(
			"la nota no puede superar los %d caracteres.", MaxTicketNoteLen))
	}
	return trimmed, nil
}

// invalidTicketStateError builds a state-level rejection: the caller branches on
// the code, a human reads the prose.
func invalidTicketStateError(message string) error {
	return newSemanticError(CodeInvalidTicketState, message)
}

// maskPhoneRuns masks every digit cluster long enough to be a phone number,
// keeping its last maskedSuffixDigits digits ("+5491155550000" → "****0000").
//
// It exists because the free text a human writes lands in the audit (the motive of
// the contact, the body of a note) and AGENTS.md forbids retaining raw PII in an
// audit row. The rule is the product's masking rule — last 4 digits — and the
// caller-supplied text is never trusted to carry a mask of its own: whatever the
// client typed is re-masked here.
//
// It is a heuristic, and the honest limits are worth stating: masking works on
// digit CLUSTERS, not isolated runs — a phone split across separators
// ("9 11 5555-0000", runs of 1/2/4/4) is one cluster and is masked as a whole
// (correction R3-mask-split-run: per-run masking left separator-split phones
// verbatim). A cluster is a maximal span of digits interleaved with common phone
// separators (space, dash, dot, parentheses, slash, plus) whose TOTAL digit count
// reaches the threshold; its digits keep the last 4 and mask the rest, separators
// stay as written. A long number that is not a phone (a 12-digit reference) is
// masked too. Over-masking a number in an audit note is the safe direction;
// retaining a phone verbatim is not.
func maskPhoneRuns(text string) string {
	runes := []rune(text)
	var builder strings.Builder
	builder.Grow(len(text))

	for index := 0; index < len(runes); {
		if !unicode.IsDigit(runes[index]) {
			builder.WriteRune(runes[index])
			index++
			continue
		}
		// Grow the cluster: digits interleaved with common phone separators.
		end := index
		digits := 0
		for end < len(runes) {
			if unicode.IsDigit(runes[end]) {
				digits++
				end++
				continue
			}
			if end+1 < len(runes) && unicode.IsDigit(runes[end+1]) && isPhoneSeparator(runes[end]) {
				end++
				continue
			}
			break
		}
		if digits < minMaskedDigitRun {
			// Not phone-shaped as a whole: copy the cluster verbatim.
			builder.WriteString(string(runes[index:end]))
			index = end
			continue
		}
		// Mask the cluster keeping its LAST 4 digits; separators stay as written.
		digitIndex := 0
		var cluster strings.Builder
		for scan := index; scan < end; scan++ {
			if unicode.IsDigit(runes[scan]) {
				if digits-digitIndex <= maskedSuffixDigits {
					cluster.WriteRune(runes[scan])
				} else {
					cluster.WriteRune('*')
				}
				digitIndex++
			} else {
				cluster.WriteRune(runes[scan])
			}
		}
		builder.WriteString(cluster.String())
		index = end
	}
	return builder.String()
}

// isPhoneSeparator reports whether a rune commonly separates phone digit groups.
// Slash is deliberately absent: dates like 26/11/2026 are not phone clusters.
func isPhoneSeparator(r rune) bool {
	switch r {
	case ' ', '-', '.', '(', ')', '+':
		return true
	}
	return false
}

// --- The engine's boundary helpers -----------------------------------------

// loadWorkflow resolves the configuration of a ticket type and proves it is
// executable before anything is written.
//
// The two rejections are deliberately different:
//
//   - the type does not exist (found=false): no business configured it, so the
//     engine fails closed with "no existe el tipo de ticket" instead of falling
//     back to a fixed vocabulary (RF6 retired it).
//   - the type exists but its stored config does not validate: the engine refuses
//     to execute half a workflow, and the rejection carries the domain's own
//     Spanish message (which names the broken part) so the Owner can fix it.
//
// An empty name is the input default (the general consultation), never a
// fallback for a config that is missing.
func loadWorkflow(ctx context.Context, workflows domain.WorkflowConfigStore, typeName string) (domain.WorkflowConfig, error) {
	typeName = strings.TrimSpace(typeName)
	if typeName == "" {
		typeName = defaultTicketTypeName
	}

	config, found, err := workflows.LoadConfig(ctx, typeName)
	if err != nil {
		return domain.WorkflowConfig{}, fmt.Errorf("tickets: leer el workflow del tipo %q: %w", typeName, err)
	}
	if !found {
		return domain.WorkflowConfig{}, newSemanticError(CodeUnknownTicketType, fmt.Sprintf(
			"no existe el tipo de ticket '%s'.", typeName))
	}
	if err := config.Validate(); err != nil {
		return domain.WorkflowConfig{}, newSemanticError(CodeUnusableWorkflow, fmt.Sprintf(
			"el workflow del tipo '%s' no se puede ejecutar: %s", typeName, configErrorMessage(err)))
	}
	return config, nil
}

// configErrorMessage renders the domain's validation message. The error is always
// a semantic one (Validate phrases every rejection with NewSemanticError), and the
// fallback exists only so a future non-semantic cause cannot leak internals into
// the rejection.
func configErrorMessage(err error) string {
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		return semantic.Message()
	}
	return "la configuración no es válida."
}

// transitionRoleOf maps a resolved auth.Role onto the domain's transition-role
// vocabulary.
//
// The mapping lives here because the dependency rule forbids internal/domain from
// importing internal/auth: the domain names the roles a transition may require
// (staff < admin < owner) and this boundary names the roles a caller can hold. A
// client — and an unresolved caller — maps to the empty value, which is not a
// transition role at all, so TransitionConfig.CanBeExecutedBy refuses it without a
// special case. That is the RF6 criterion ("cuando un client intenta ejecutarla,
// entonces es rechazada con FORBIDDEN semántico") executed as a role comparison
// instead of as a role special case.
func transitionRoleOf(role auth.Role) domain.TransitionRole {
	switch role {
	case auth.RoleStaff:
		return domain.TransitionRoleStaff
	case auth.RoleAdmin:
		return domain.TransitionRoleAdmin
	case auth.RoleOwner:
		return domain.TransitionRoleOwner
	default:
		return ""
	}
}

// nextDeadline is the deadline of a ticket that enters state at now: the state's
// deadline_hours added to the instant of the transition (RF6: "`deadline` por
// estado con aviso overdue").
//
// It is pure on purpose: `now` is a parameter, so the only thing that can make the
// answer non-deterministic is the CALLER — and the caller reads it once from the
// Clock port (clock.go) and passes that one instant.
//
// An empty answer means the state declares no deadline, which the column stores as
// NULL — and which CLEARS the deadline of the previous state, so the scheduler
// never compares an instant that belongs to a state the ticket already left.
// canonicalInstant renders an instant in the exact form the schema stores
// (UTC, milliseconds, Z), so a value computed here and a value stored by the adapter are
// the same shape and can be compared.
func canonicalInstant(instant time.Time) string {
	return instant.UTC().Format(ticketTimestampLayout)
}

func nextDeadline(state domain.StateConfig, now time.Time) string {
	if state.DeadlineHours == nil {
		return ""
	}
	return now.UTC().Add(time.Duration(*state.DeadlineHours) * time.Hour).Format(ticketTimestampLayout)
}
