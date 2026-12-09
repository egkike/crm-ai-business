package usecase

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the PRODUCER of the 'link enviado' event (RF23: "comparte el link
// directo del ítem y registra el evento 'link enviado' en el ticket de venta").
//
// It exists because the follow-up rule of RF23 reads that event out of the history
// (internal/repository/lead_followup.go) and, until this producer landed, nothing in
// the product wrote it: the rule was inert — a seller could never receive a
// 'seguimiento-lead' alert — and no amount of correct SQL could change that. The
// event is the whole trigger, so it is written as an ordinary activity event of the
// ticket: the same append + activity write the note surface uses, with its own kind.
//
// Four decisions live here and nowhere else:
//
//   - WHO may record it: an internal caller, gated by its own role rule
//     (requireSaleLinkRecorder) and by the RF8 visibility of the ticket. It is NOT the
//     note's gate: the client writes notes about its own conversation, but it never
//     sends the business's purchase link, and an event it could write would let it
//     restart a seller's follow-up clock,
//   - the ticket must be of the SALE type. The expected type id arrives by
//     constructor (the composition root passes db.TicketTypeVentaID) because the
//     application layer must not import the persistence adapter, and a duplicated
//     literal would eventually disagree with the seeded row,
//   - the ticket must be OPEN, by the configuration-derived rule every ticket read
//     uses (domain.WorkflowConfig.IsTerminal), never by a fixed state name and never
//     by `closed_at IS NULL`,
//   - every call appends a NEW event, even when the seller sends the same link
//     again. This is an audit trail, not a flag: the follow-up rule keys its no-spam
//     on (ticket, activity instant), so a second send is a legitimate new fact that
//     restarts the clock.

// The semantic failures of this file.
var (
	// errTicketNotForSale rejects a ticket outside the sale type. Recording the link
	// on a consultation would be an event no rule reads, which is the inert state
	// this producer exists to end.
	errTicketNotForSale error = newSemanticError(CodeInvalidTicket,
		"el ticket no es de venta: el envío del link se registra sólo en un ticket de tipo venta.")

	// errSaleLinkTicketClosed rejects activity on a closed conversation. It carries
	// its own sentence instead of reusing the note's because the note's names the
	// operation that was refused ("no se reabre con una nota"), and a seller
	// registering a link was not writing a note.
	errSaleLinkTicketClosed error = newSemanticError(CodeTicketClosed,
		"el ticket está cerrado: no se registra actividad en una conversación cerrada. "+
			"Si el cliente vuelve, se abre un ticket nuevo.")
)

// requireSaleLinkRecorder re-asserts the permission of this producer: recording that
// the purchase link travelled is a step of the BUSINESS's sale flow (Hermes shares the
// business's own sales URL), so it belongs to the internal team — owner, admin and
// staff — and never to the client.
//
// It is deliberately NOT the note surface's gate (requireTicketReader, which admits a
// client on its own ticket). A note is something a client may legitimately write about
// its own conversation; a sale link is not, and the difference is not cosmetic: the
// event restarts the follow-up window of RF23, so a client able to record it could keep
// a seller's 'seguimiento-lead' from ever firing. The transport narrows the same way
// (mark_sale_link_sent is announced to the internal roles only), and this is the
// independent barrier of the double RBAC.
func requireSaleLinkRecorder(caller auth.Caller) error {
	if caller.Role.IsInternal() && strings.TrimSpace(caller.ID) != "" {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed,
		"tu rol no permite registrar el envío del link de venta: sólo el equipo interno comparte el link del ítem.")
}

// saleLinkEventPayload is the payload of the event: an empty JSON object. The
// document is required to be valid JSON by the schema's CHECK, and the empty object
// is the honest statement that this event carries no data beyond its kind, its actor
// and its timestamp.
const saleLinkEventPayload = "{}"

// RecordSaleLink is the producer of RF23's 'link enviado' event, behind the MCP tool
// mark_sale_link_sent.
//
// The flow it completes: Hermes shares the purchase link of an item with the client
// and records the fact on the sale ticket. From that event the follow-up rule
// measures its window, so the seller assigned to the ticket receives
// 'seguimiento-lead' once the lead goes quiet.
type RecordSaleLink struct {
	tickets   TicketStore
	workflows domain.WorkflowConfigStore
	// saleTicketTypeID is the internal UUID of the sale ticket type. It is an id and
	// not a name because the name is editable from the panel and a rename must not
	// silently stop this producer (the same reason the follow-up scan keys on the id).
	saleTicketTypeID string
}

// NewRecordSaleLink wires the producer. Every argument is fail-closed: without the
// ticket store there is nothing to append to, without the workflow store the open
// rule cannot be read (it is configuration, not a column), and without the sale type
// id the producer could not tell a sale ticket from any other.
func NewRecordSaleLink(
	tickets TicketStore, workflows domain.WorkflowConfigStore, saleTicketTypeID string,
) (*RecordSaleLink, error) {
	if tickets == nil {
		return nil, errors.New("tickets: se requiere un TicketStore para registrar el envío del link")
	}
	if workflows == nil {
		return nil, errors.New("tickets: se requiere un WorkflowConfigStore para registrar el envío del link")
	}
	saleTicketTypeID = strings.TrimSpace(saleTicketTypeID)
	if saleTicketTypeID == "" {
		return nil, errors.New("tickets: se requiere el identificador del tipo de ticket de venta")
	}
	return &RecordSaleLink{tickets: tickets, workflows: workflows, saleTicketTypeID: saleTicketTypeID}, nil
}

// Execute appends the 'link enviado' event and returns the ticket with its updated
// history.
//
// The history is the SECOND answer of this use case and not part of its durable
// effect: when the append applied but the read-back failed, the result carries the
// ticket and NO events, and its HistoryComplete flag is false (see the end of the
// method).
//
// The authorization is TWO rules, and they answer different questions:
//
//   - the ROLE: an internal caller (owner, admin or staff) — sharing the purchase
//     link is the business's step, never the client's (see requireSaleLinkRecorder),
//   - the VISIBILITY: the ticket is resolved with the same RF8 narrowing the board and
//     every other staff write use (visibilityFor + ticketVisibleTo): an owner/admin
//     reaches every ticket of the business, and a staff member reaches "sus asignados +
//     los no asignados de sus áreas" at the assignment level the ticket carries. An
//     invisible ticket answers exactly like one nobody carries — the not-found
//     rejection, which is what keeps the answer from confirming that the id is a real
//     ticket of this business (odd/tasks/internal-panel.md B2).
//
// The write itself is the note surface's atomic operation (TicketStore.AddTicketNote:
// append the event, move the ticket's activity, read the ticket back, guarded by the
// ticket still being open). It is reused instead of a second, link-only statement
// because the operation is the same one — an audited event that is also activity —
// and a second statement would be a second place for the open guard to drift. Only the
// kind differs, and the kind is what the follow-up rule reads.
func (uc *RecordSaleLink) Execute(
	ctx context.Context, caller auth.Caller, cmd dto.SaleLinkCommand,
) (dto.SaleLinkResult, error) {
	if err := requireSaleLinkRecorder(caller); err != nil {
		return dto.SaleLinkResult{}, err
	}

	ticketID := strings.TrimSpace(cmd.TicketID)
	if ticketID == "" {
		return dto.SaleLinkResult{}, errTicketIDRequired
	}

	ticket, found, err := uc.tickets.GetTicket(ctx, ticketID)
	if err != nil {
		return dto.SaleLinkResult{}, fmt.Errorf("tickets: leer el ticket: %w", err)
	}
	if !found {
		return dto.SaleLinkResult{}, errTicketNotFound
	}

	visibility, err := visibilityFor(caller)
	if err != nil {
		// Unreachable behind requireSaleLinkRecorder (it already demanded a resolved
		// id); kept as an internal failure instead of a silent pass.
		return dto.SaleLinkResult{}, fmt.Errorf("tickets: resolver la visibilidad del llamador: %w", err)
	}
	if !ticketVisibleTo(visibility, ticket) {
		return dto.SaleLinkResult{}, errTicketNotFound
	}

	if ticket.TicketTypeID != uc.saleTicketTypeID {
		return dto.SaleLinkResult{}, errTicketNotForSale
	}

	config, err := loadWorkflow(ctx, uc.workflows, ticket.TicketType)
	if err != nil {
		return dto.SaleLinkResult{}, err
	}
	if config.IsTerminal(string(ticket.State)) {
		return dto.SaleLinkResult{}, errSaleLinkTicketClosed
	}

	updated, applied, err := uc.tickets.AddTicketNote(ctx, dto.TicketNoteAppend{
		TicketID: ticket.ID,
		Event: dto.NewTicketEvent{
			TicketID: ticket.ID,
			Actor:    ticketActor(caller),
			Kind:     dto.TicketEventKindSaleLink,
			Payload:  saleLinkEventPayload,
		},
	})
	if err != nil {
		return dto.SaleLinkResult{}, fmt.Errorf("tickets: registrar el envío del link: %w", err)
	}
	if !applied {
		// The open-state guard refused the write: another actor closed (or removed)
		// the ticket between the read above and the write. The rejection is the one
		// that path already owns, never a silent insertion into a closed history.
		return dto.SaleLinkResult{}, uc.rejectStaleSaleLink(ctx, ticket.ID)
	}

	events, err := uc.tickets.ListTicketEvents(ctx, ticket.ID)
	if err != nil {
		// The append already applied: the event is in the history and the ticket's
		// activity moved with it. Answering an error here would tell the caller that a
		// WRITE FAILED which did happen, and a caller that retries appends a SECOND
		// 'link enviado' event — a legitimately new activity, so nothing dedupes it and
		// the seller's follow-up window of RF23 restarts (review R3-001). It is the
		// same non-fatal seam rule the creation and the transition already apply: the
		// durable effect lands first and the loss is the reading, not the write.
		//
		// The loss must stay DIAGNOSABLE, or a read outage would look like an empty
		// history in production: the log line is the trace, and the answer carries the
		// ticket the guarded write read — what the caller actually persisted — with no
		// events rather than an invented or partial history. HistoryComplete=false is
		// that state written down for the CALLER and not only for the log: the empty
		// slice means "not read", which `len(Events) == 0` alone cannot say (backlog row
		// R3-inline-1a).
		log.Printf("crm-ai-business: historial del ticket %s no releído tras el envío del link: %v", ticket.ID, err)
		return dto.SaleLinkResult{Ticket: updated, HistoryComplete: false}, nil
	}
	return dto.SaleLinkResult{Ticket: updated, Events: events, HistoryComplete: true}, nil
}

// rejectStaleSaleLink phrases the rejection of a link the open-state guard refused.
//
// The guard is binary (the row is open or it is not), so one more read tells "closed
// meanwhile" apart from "gone", which is what lets the caller receive the same error
// the pre-write check would have produced.
func (uc *RecordSaleLink) rejectStaleSaleLink(ctx context.Context, ticketID string) error {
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
		return errSaleLinkTicketClosed
	}
	// Unreachable while the guard and IsTerminal are the same rule (the guard refused
	// because the state is terminal); kept as the honest fallback of a guard whose
	// reason we cannot name.
	return newSemanticError(CodeTicketStateChanged,
		"el ticket cambió mientras lo operabas: volvé a leerlo e intentá de nuevo.")
}
