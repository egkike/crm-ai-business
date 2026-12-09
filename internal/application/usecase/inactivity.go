package usecase

import (
	"context"
	"errors"
	"fmt"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of RF12's inactivity reminder (PRD §7 Fase 5:
// "Recordatorios automáticos de inactividad (umbral configurable) como alertas
// pendientes"; specs S1, S2, S5, S12, S13 of the feature doc).
//
// It owns the RULE and nothing else:
//
//   - WHETHER there is a reminder at all. The threshold is
//     `business_profile.inactivity_days`, and its NULL is the schema's "no reminder
//     configured" — an unconfigured rule is a business decision, never an outage, so
//     the pass answers zero instead of failing.
//   - The INSTANT: one read of the clock per pass, minus the configured days,
//     formatted in the column's own layout so it sorts against the stored activity.
//   - The alert itself: kind 'inactividad', target the CLIENT, and the payload that
//     carries the dedupe pair.
//
// What it does NOT own: which clients are inactive (the port derives that from the
// business's history) and whether the reminder already exists (the insert's
// statement decides it, so two ticks cannot race the same client into two alerts).
// And it sends nothing, ever: every reminder is born in the queue, pending, and the
// delivery is Hermes's report (S13, "El backend jamás envía mensajes por sí mismo").

// inactivityAlertPayload is the payload of an 'inactividad' alert, and the DEDUPE KEY
// of its kind: the adapter matches (client_id, activity_at) against the stored
// documents, so the two fields are a contract, not decoration.
//
// The activity instant travels in the payload — instead of only in some column the
// schema does not have — because it is what makes the reminder re-arm: a client that
// stays inactive keeps the same instant and is never re-alerted, while a client that
// comes back and later crosses the threshold again carries a NEW instant and earns a
// new reminder (S2: "no repite hasta que haya actividad nueva y vuelva a cruzar el
// umbral").
type inactivityAlertPayload struct {
	ClientID   string `json:"client_id"`
	ActivityAt string `json:"activity_at"`
}

// newInactivityAlert builds one reminder with a fresh identity: the application layer
// generates the id (the same convention every entity of this product follows).
//
// It mirrors newAlert instead of calling it, because the TARGET of this kind is the
// CLIENT. newAlert fills the area and the account — the targets the ticket-driven
// rules address, where the recipient is a team — while a reminder is about a client
// of the business; reusing it unchanged would either leave the alert untargeted (the
// schema refuses a row with no target) or smuggle the client id through a parameter
// named after an area or an account.
func newInactivityAlert(clientID, payload string) (domain.Alert, error) {
	id, err := newUUID()
	if err != nil {
		return domain.Alert{}, fmt.Errorf("inactividad: generar el identificador: %w", err)
	}
	return domain.Alert{
		ID:       id,
		Kind:     domain.AlertKindInactivity,
		ClientID: clientID,
		Payload:  payload,
	}, nil
}

// InactivitySweeper is the tick-driven job of RF12: one pass over the clients that
// have been absent for longer than the configured threshold, enqueueing one reminder
// each.
//
// It runs inside the same tick as the overdue sweep (internal/scheduler.MultiSweeper),
// and the two are different jobs on purpose: this one reads the business's HISTORY
// (who has not been seen), the other reads the CONFIGURED deadlines (what is late).
// They share the loop, the clock and the panic recovery — never the rule.
type InactivitySweeper struct {
	clients domain.InactivityStore
	profile domain.BusinessProfileStore
	wiring  *ticketOptions
}

// NewInactivitySweeper wires the sweeper. Both ports are fail-closed: without the
// store there is nobody to scan and nowhere to enqueue, and without the profile there
// is no threshold to apply (a missing ROW is a different thing, and it is handled by
// the pass, not by the wiring).
//
// It takes the ticket engine's option set (TicketOption) because the sweep shares the
// one wiring that time depends on: the clock. A notification seam passed here is
// REFUSED — the sweep enqueues its reminders in its own store, it never re-notifies
// through the engine's writer, and accepting one would turn a wiring mistake into a
// silent no-op.
func NewInactivitySweeper(
	clients domain.InactivityStore,
	profile domain.BusinessProfileStore,
	options ...TicketOption,
) (*InactivitySweeper, error) {
	if clients == nil {
		return nil, errors.New("inactividad: se requiere un InactivityStore para barrer a los clientes inactivos")
	}
	if profile == nil {
		return nil, errors.New("inactividad: se requiere el perfil del negocio para leer el umbral")
	}
	wiring, err := applyTicketOptions(options)
	if err != nil {
		return nil, err
	}
	if wiring.writer != nil {
		return nil, errors.New("inactividad: el barrido no acepta un AlertWriter: encola los recordatorios en su propio store")
	}
	return &InactivitySweeper{clients: clients, profile: profile, wiring: wiring}, nil
}

// Sweep is one tick: it returns how many reminders it CREATED, which is what a log
// line and a test need (a deduped candidate is not news).
//
// The threshold is read ONCE, from the profile; its absence ends the pass with zero
// and no error, because a NULL there means the business asked for no reminder. A
// failure aborts the pass and reports what was already enqueued: the reminders before
// it are real, and pretending the pass was atomic would be worse than saying how far
// it got. The scheduler treats the error as "record and keep ticking".
func (uc *InactivitySweeper) Sweep(ctx context.Context) (int, error) {
	// One read of the profile: the threshold is the business's configuration of the
	// moment, and reading it twice could apply two different thresholds to one pass.
	profile, found, err := uc.profile.LoadBusinessProfile(ctx)
	if err != nil {
		return 0, fmt.Errorf("inactividad: leer el perfil del negocio: %w", err)
	}
	if !found || profile.InactivityDays == nil {
		// No profile row, or a profile that declares no threshold: the schema's NULL is
		// "no reminder configured", so this pass has nothing to do. It is NOT a failure
		// — an installation that never wanted loyalty reminders must not fill its log
		// with one error per tick.
		return 0, nil
	}

	// One read of the clock for the whole pass: every candidate is judged against the
	// same instant, formatted in the ticket column's layout so it sorts against the
	// stored activity instants.
	now := uc.wiring.clock.Now().UTC()
	cutoff := now.AddDate(0, 0, -*profile.InactivityDays).Format(ticketTimestampLayout)

	candidates, err := uc.clients.ListInactiveClients(ctx, cutoff)
	if err != nil {
		return 0, fmt.Errorf("inactividad: listar los clientes inactivos: %w", err)
	}

	created := 0
	for _, candidate := range candidates {
		// The carrier grew a label (DisplayName, Identifier) for the loyalty report, and this
		// pass ignores it: the reminder's DEDUPE KEY is still the pair (client_id,
		// activity_at) — what happened to whom and when — and the payload below spells exactly
		// that pair. A name is neither an identity nor a fact about activity, so putting it in
		// the key would make a renamed client look like a new absence.
		payload, err := encodeAlertPayload(inactivityAlertPayload{
			ClientID:   candidate.ClientID,
			ActivityAt: candidate.ActivityAt,
		})
		if err != nil {
			return created, fmt.Errorf("inactividad: preparar el recordatorio del cliente %s: %w", candidate.ClientID, err)
		}

		alert, err := newInactivityAlert(candidate.ClientID, payload)
		if err != nil {
			return created, err
		}

		wasCreated, err := uc.clients.InsertInactivityAlert(ctx, alert, candidate.ActivityAt)
		if err != nil {
			return created, fmt.Errorf("inactividad: encolar el recordatorio del cliente %s: %w", candidate.ClientID, err)
		}
		if wasCreated {
			created++
		}
	}
	return created, nil
}
