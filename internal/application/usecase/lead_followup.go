package usecase

import (
	"context"
	"errors"
	"fmt"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of RF23's lead follow-up alert (PRD §7 Fase 5 / RF23:
// "Seguimiento: sin compra confirmada tras el umbral configurable, alerta `seguimiento-lead` al
// vendedor asignado (sin repetir hasta nueva actividad)"; specs S6, S9, S10, S12, S13 of the feature
// doc).
//
// It owns the RULE and nothing else:
//
//   - WHETHER there is a follow-up at all. The threshold is `business_profile.lead_followup_days`, and
//     its NULL is the schema's "no follow-up configured" — an unconfigured rule is a business
//     decision, never an outage, so the pass answers zero instead of failing.
//   - The INSTANT: one read of the clock per pass, minus the configured days, formatted in the
//     column's own layout so it sorts against the stored activity.
//   - The alert itself: kind 'seguimiento-lead', target the ACCOUNT the ticket is assigned to, and the
//     payload that carries the dedupe pair.
//
// What it does NOT own: which tickets are stale (the port derives that from the ticket's history and
// the workflow configuration) and whether the alert already exists (the insert's statement decides
// it, so two ticks cannot race the same ticket into two alerts). And it sends nothing, ever: every
// alert is born in the queue, pending, and the delivery is Hermes's report (S13, "El backend jamás
// envía mensajes por sí mismo").

// leadFollowUpAlertPayload is the payload of a 'seguimiento-lead' alert, and the DEDUPE KEY of its
// kind: the adapter matches (ticket_id, activity_at) against the stored documents, so the two fields
// are a contract, not decoration.
//
// The activity instant travels in the payload — instead of only in some column the schema does not
// have — because it is what makes the alert re-arm: a ticket that stays quiet keeps the same instant
// and is never re-alerted, while a ticket that sees activity and later crosses the threshold again
// carries a NEW instant and earns a new alert (S9: "sin repetir hasta nueva actividad").
type leadFollowUpAlertPayload struct {
	TicketID   string `json:"ticket_id"`
	ActivityAt string `json:"activity_at"`
}

// newLeadFollowUpAlert builds one follow-up alert with a fresh identity: the application layer
// generates the id (the same convention every entity of this product follows).
//
// The TARGET is the assigned ACCOUNT, and that is the whole point of this kind: RF23 asks for the
// alert "al vendedor asignado". The client is the SUBJECT of the sale, not the recipient of an
// internal alert, and the area is a team — addressing either would notify the wrong person. A ticket
// with no assignee therefore produces nothing (see Sweep), which is the fail-closed answer the schema
// enforces by refusing an untargeted row.
func newLeadFollowUpAlert(accountID, payload string) (domain.Alert, error) {
	id, err := newUUID()
	if err != nil {
		return domain.Alert{}, fmt.Errorf("seguimiento de leads: generar el identificador: %w", err)
	}
	return domain.Alert{
		ID:        id,
		Kind:      domain.AlertKindLeadFollowUp,
		AccountID: accountID,
		Payload:   payload,
	}, nil
}

// LeadFollowUpSweeper is the tick-driven job of RF23: one pass over the sale tickets that went quiet
// after a link was sent, enqueueing one follow-up each.
//
// It runs inside the same tick as the overdue sweep and the inactivity reminder
// (internal/scheduler.MultiSweeper), and the three are different jobs on purpose: this one reads a
// ticket's own HISTORY (which sale went quiet), the overdue one reads the CONFIGURED deadlines (what
// is late) and the inactivity one reads the CLIENT's history (who has not been seen). They share the
// loop, the clock and the panic recovery — never the rule.
type LeadFollowUpSweeper struct {
	tickets domain.LeadFollowUpStore
	profile domain.BusinessProfileStore
	wiring  *ticketOptions
}

// NewLeadFollowUpSweeper wires the sweeper. Both ports are fail-closed: without the store there is no
// ticket to scan and nowhere to enqueue, and without the profile there is no threshold to apply (a
// missing ROW is a different thing, and it is handled by the pass, not by the wiring).
//
// It takes the ticket engine's option set (TicketOption) because the sweep shares the one wiring that
// time depends on: the clock. A notification seam passed here is REFUSED — the sweep enqueues its
// alerts in its own store, it never re-notifies through the engine's writer, and accepting one would
// turn a wiring mistake into a silent no-op.
func NewLeadFollowUpSweeper(
	tickets domain.LeadFollowUpStore,
	profile domain.BusinessProfileStore,
	options ...TicketOption,
) (*LeadFollowUpSweeper, error) {
	if tickets == nil {
		return nil, errors.New("seguimiento de leads: se requiere un LeadFollowUpStore para barrer los tickets de venta")
	}
	if profile == nil {
		return nil, errors.New("seguimiento de leads: se requiere el perfil del negocio para leer el umbral")
	}
	wiring, err := applyTicketOptions(options)
	if err != nil {
		return nil, err
	}
	if wiring.writer != nil {
		return nil, errors.New(
			"seguimiento de leads: el barrido no acepta un AlertWriter: encola las alertas en su propio store")
	}
	return &LeadFollowUpSweeper{tickets: tickets, profile: profile, wiring: wiring}, nil
}

// Sweep is one tick: it returns how many follow-up alerts it CREATED, which is what a log line and a
// test need (a deduped candidate is not news).
//
// The threshold is read ONCE, from the profile; its absence ends the pass with zero and no error,
// because a NULL there means the business asked for no follow-up. A failure aborts the pass and
// reports what was already enqueued: the alerts before it are real, and pretending the pass was
// atomic would be worse than saying how far it got. The scheduler treats the error as "record and
// keep ticking".
func (uc *LeadFollowUpSweeper) Sweep(ctx context.Context) (int, error) {
	// One read of the profile: the threshold is the business's configuration of the moment, and
	// reading it twice could apply two different thresholds to one pass.
	profile, found, err := uc.profile.LoadBusinessProfile(ctx)
	if err != nil {
		return 0, fmt.Errorf("seguimiento de leads: leer el perfil del negocio: %w", err)
	}
	if !found || profile.LeadFollowupDays == nil {
		// No profile row, or a profile that declares no threshold: the schema's NULL is "no follow-up
		// configured", so this pass has nothing to do. It is NOT a failure — an installation that never
		// wanted lead follow-ups must not fill its log with one error per tick.
		return 0, nil
	}

	// One read of the clock for the whole pass: every candidate is judged against the same instant,
	// formatted in the ticket column's layout so it sorts against the stored activity instants.
	now := uc.wiring.clock.Now().UTC()
	cutoff := now.AddDate(0, 0, -*profile.LeadFollowupDays).Format(ticketTimestampLayout)

	candidates, err := uc.tickets.ListStaleSaleTickets(ctx, cutoff)
	if err != nil {
		return 0, fmt.Errorf("seguimiento de leads: listar los tickets de venta sin seguimiento: %w", err)
	}

	created := 0
	for _, candidate := range candidates {
		// The scan already excludes the unassigned pool; the rule is repeated here so the sweeper
		// cannot enqueue an untargeted alert even if a future statement forgets that clause (the
		// schema would refuse the row, and a refused row would abort a pass the business needs).
		if candidate.AccountID == "" {
			continue
		}

		payload, err := encodeAlertPayload(leadFollowUpAlertPayload{
			TicketID:   candidate.TicketID,
			ActivityAt: candidate.ActivityAt,
		})
		if err != nil {
			return created, fmt.Errorf(
				"seguimiento de leads: preparar la alerta del ticket %s: %w", candidate.TicketID, err)
		}

		alert, err := newLeadFollowUpAlert(candidate.AccountID, payload)
		if err != nil {
			return created, err
		}

		wasCreated, err := uc.tickets.InsertLeadFollowUpAlert(ctx, alert, candidate.TicketID, candidate.ActivityAt)
		if err != nil {
			return created, fmt.Errorf(
				"seguimiento de leads: encolar la alerta del ticket %s: %w", candidate.TicketID, err)
		}
		if wasCreated {
			created++
		}
	}
	return created, nil
}
