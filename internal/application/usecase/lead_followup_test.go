package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application half of RF23's lead follow-up alert
// (odd/tasks/loyalty-alerts.md, T5; S6, S9, S10, S12, S13).
//
// What is pinned here is the RULE the use case owns and nothing the adapter owns:
//
//   - the threshold comes from `business_profile.lead_followup_days`, and its ABSENCE
//     (NULL, or a profile that was never created) means "the business wants no
//     follow-up" — not a failure and not a zero-day threshold,
//   - the cutoff handed to the store is `now - days` in the column's own layout,
//     computed from ONE read of the clock,
//   - one alert per candidate, targeted at the ASSIGNED ACCOUNT (never the area and
//     never the client: the alert has to reach the seller), born without a state (the
//     column defaults to 'pending': the sweep never sends anything, S13),
//   - and a failure aborts the pass reporting what it already created.
//
// The SQL those requests turn into is pinned by
// internal/repository/lead_followup_test.go against a migrated database; the doubles
// here record what the use case asked for.

// fakeLeadFollowUpStore is the domain.LeadFollowUpStore double: it answers the scan
// from a fixed candidate list, records every cutoff it was asked about and every
// alert it was asked to enqueue, and can fail on demand.
type fakeLeadFollowUpStore struct {
	candidates []domain.StaleSaleTicket
	cutoffs    []string
	inserted   []domain.Alert
	tickets    []string
	instants   []string

	// created is the answer InsertLeadFollowUpAlert gives: false is the adapter's
	// dedupe ("the follow-up already exists").
	created bool

	// failOnInsert makes the Nth insert (1-based) fail, which is how a test pins that
	// a pass reports both the failure and the alerts it already created.
	failOnInsert int
	inserts      int

	listErr   error
	insertErr error
}

func newFakeLeadFollowUpStore() *fakeLeadFollowUpStore {
	return &fakeLeadFollowUpStore{created: true}
}

func (f *fakeLeadFollowUpStore) ListStaleSaleTickets(_ context.Context, cutoff string) ([]domain.StaleSaleTicket, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.cutoffs = append(f.cutoffs, cutoff)
	return append([]domain.StaleSaleTicket(nil), f.candidates...), nil
}

func (f *fakeLeadFollowUpStore) InsertLeadFollowUpAlert(
	_ context.Context, alert domain.Alert, ticketID, activityAt string,
) (bool, error) {
	f.inserts++
	if f.insertErr != nil {
		return false, f.insertErr
	}
	if f.failOnInsert > 0 && f.inserts == f.failOnInsert {
		return false, fmt.Errorf("sqlite: disco lleno")
	}
	f.inserted = append(f.inserted, alert)
	f.tickets = append(f.tickets, ticketID)
	f.instants = append(f.instants, activityAt)
	return f.created, nil
}

// leadFollowUpSweeper wires the use case over the two doubles and the fixture clock.
func leadFollowUpSweeper(
	t *testing.T, store *fakeLeadFollowUpStore, profile *fakeBusinessProfile, clock *fakeClock,
) *usecase.LeadFollowUpSweeper {
	t.Helper()
	sweeper, err := usecase.NewLeadFollowUpSweeper(store, profile, usecase.WithClock(clock))
	if err != nil {
		t.Fatalf("NewLeadFollowUpSweeper() error inesperado: %v", err)
	}
	return sweeper
}

// followUpProfile is a profile row with n days of lead follow-up configured.
func followUpProfile(days int) *fakeBusinessProfile {
	return &fakeBusinessProfile{
		found:   true,
		profile: domain.BusinessProfile{Name: "Negocio", LeadFollowupDays: &days},
	}
}

// TestNewLeadFollowUpSweeperRequiresItsPorts pins the fail-closed construction rule
// the inactivity sweeper follows: no store means no scan, no profile means no
// threshold.
func TestNewLeadFollowUpSweeperRequiresItsPorts(t *testing.T) {
	store := newFakeLeadFollowUpStore()
	profile := followUpProfile(7)

	if _, err := usecase.NewLeadFollowUpSweeper(nil, profile); err == nil {
		t.Fatal("NewLeadFollowUpSweeper(nil, profile) debía fallar (fail-closed)")
	}
	if _, err := usecase.NewLeadFollowUpSweeper(store, nil); err == nil {
		t.Fatal("NewLeadFollowUpSweeper(store, nil) debía fallar (fail-closed)")
	}

	// The sweep inserts in its own store, so a notification seam is refused instead of
	// silently ignored: accepting one would turn a wiring mistake into a no-op.
	if _, err := usecase.NewLeadFollowUpSweeper(store, profile, usecase.WithAlertWriter(newFakeAlerts())); err == nil {
		t.Fatal("NewLeadFollowUpSweeper(con AlertWriter) debía fallar: el barrido encola en su propio store")
	}
}

// TestLeadFollowUpSweepWithoutThresholdDoesNothing pins S12's absence semantics: a
// NULL threshold is the schema's "no follow-up configured", so the pass answers zero
// without scanning anything. An unconfigured rule is not an outage.
func TestLeadFollowUpSweepWithoutThresholdDoesNothing(t *testing.T) {
	cases := map[string]*fakeBusinessProfile{
		"perfil sin umbral de seguimiento": {found: true, profile: domain.BusinessProfile{Name: "Negocio"}},
		"perfil inexistente":               {found: false},
		"perfil vacío":                     {},
	}

	for name, profile := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeLeadFollowUpStore()
			store.candidates = []domain.StaleSaleTicket{
				{TicketID: "ticket-a", AccountID: "cuenta-a", ActivityAt: "2025-01-01T00:00:00.000Z"},
			}
			clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")

			created, err := leadFollowUpSweeper(t, store, profile, clock).Sweep(context.Background())
			if err != nil {
				t.Fatalf("Sweep() error inesperado: %v", err)
			}
			if created != 0 {
				t.Fatalf("creadas = %d, sin umbral configurado el negocio no pidió seguimientos", created)
			}
			if len(store.cutoffs) != 0 || len(store.inserted) != 0 {
				t.Fatalf("el barrido tocó el store sin umbral: cortes=%v altas=%d", store.cutoffs, len(store.inserted))
			}
			// One profile read per pass, and no clock read: without a threshold there is
			// no cutoff to compute.
			if profile.reads > 1 {
				t.Fatalf("lecturas del perfil = %d, se esperaba una sola por pasada", profile.reads)
			}
			if clock.reads != 0 {
				t.Fatalf("lecturas del reloj = %d, sin umbral no hay corte que medir", clock.reads)
			}
		})
	}
}

// TestLeadFollowUpSweepTargetsTheAssignedAccount pins the alert the rule produces: one
// per candidate, kind 'seguimiento-lead', targeted at the ACCOUNT the ticket is
// assigned to — no area, no client, and no state (S13: a row is born 'pending' and the
// backend never sends) — with the dedupe pair in the payload and the cutoff the clock
// dictates.
func TestLeadFollowUpSweepTargetsTheAssignedAccount(t *testing.T) {
	store := newFakeLeadFollowUpStore()
	store.candidates = []domain.StaleSaleTicket{
		{TicketID: "ticket-a", AccountID: "cuenta-a", ActivityAt: "2026-02-01T09:00:00.000Z"},
		{TicketID: "ticket-b", AccountID: "cuenta-b", ActivityAt: "2026-02-02T09:00:00.000Z"},
	}
	clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")
	sweeper := leadFollowUpSweeper(t, store, followUpProfile(7), clock)
	if _, err := sweeper.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}

	// 2026-03-01T10:00:00.000Z minus 7 days, in the ticket column's layout.
	wantCutoff := "2026-02-22T10:00:00.000Z"
	if len(store.cutoffs) != 1 || store.cutoffs[0] != wantCutoff {
		t.Fatalf("cortes = %v, se esperaba uno solo en %q", store.cutoffs, wantCutoff)
	}
	if clock.reads != 1 {
		t.Fatalf("lecturas del reloj = %d, se esperaba una sola por pasada", clock.reads)
	}

	if len(store.inserted) != 2 {
		t.Fatalf("altas = %d, se esperaba una por candidato", len(store.inserted))
	}
	for index, alert := range store.inserted {
		candidate := store.candidates[index]
		if alert.Kind != domain.AlertKindLeadFollowUp {
			t.Fatalf("tipo = %q, se esperaba %q", alert.Kind, domain.AlertKindLeadFollowUp)
		}
		if alert.AccountID != candidate.AccountID {
			t.Fatalf("cuenta = %q, se esperaba el vendedor asignado %q", alert.AccountID, candidate.AccountID)
		}
		if alert.AreaID != "" || alert.ClientID != "" {
			t.Fatalf("destinos = área %q / cliente %q, el seguimiento apunta a la cuenta", alert.AreaID, alert.ClientID)
		}
		// S13: the sweep never sends anything, so the row is left for the column's
		// default ('pending').
		if alert.State != "" {
			t.Fatalf("estado = %q, una alerta se inserta sin estado (pendiente)", alert.State)
		}
		if alert.ID == "" {
			t.Fatalf("id vacío en la alerta %d, cada alerta necesita identidad propia", index)
		}
		if index == 1 && alert.ID == store.inserted[0].ID {
			t.Fatalf("id repetido (%q), cada alerta necesita identidad propia", alert.ID)
		}
		wantPayload := fmt.Sprintf(`{"ticket_id":%q,"activity_at":%q}`, candidate.TicketID, candidate.ActivityAt)
		if alert.Payload != wantPayload {
			t.Fatalf("payload = %q, se esperaba %q", alert.Payload, wantPayload)
		}
		if store.tickets[index] != candidate.TicketID || store.instants[index] != candidate.ActivityAt {
			t.Fatalf("clave = (%q, %q), se esperaba (%q, %q)",
				store.tickets[index], store.instants[index], candidate.TicketID, candidate.ActivityAt)
		}
	}
}

// TestLeadFollowUpSweepCountsOnlyWhatItCreated pins the meaning of the count: the
// pass answers how many reminders it INSERTED, so a candidate the adapter deduped is
// not news and is not counted.
func TestLeadFollowUpSweepCountsOnlyWhatItCreated(t *testing.T) {
	store := newFakeLeadFollowUpStore()
	store.candidates = []domain.StaleSaleTicket{
		{TicketID: "ticket-a", AccountID: "cuenta-a", ActivityAt: "2026-02-01T09:00:00.000Z"},
		{TicketID: "ticket-b", AccountID: "cuenta-b", ActivityAt: "2026-02-02T09:00:00.000Z"},
	}
	// The adapter deduped the first and created the second: a fake that flips its
	// answer per call is the only way to pin the arithmetic without the SQL.
	store.created = true
	dedupe := &flipCreatedStore{fakeLeadFollowUpStore: store, answers: []bool{false, true}}
	sweeper, err := usecase.NewLeadFollowUpSweeper(dedupe, followUpProfile(7), usecase.WithClock(
		newFakeClock(t, "2026-03-01T10:00:00.000Z")))
	if err != nil {
		t.Fatalf("NewLeadFollowUpSweeper() error inesperado: %v", err)
	}

	created, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}
	if created != 1 {
		t.Fatalf("creadas = %d, se esperaba una: un candidato deduplicado no es noticia", created)
	}
}

// flipCreatedStore answers the insert with a scripted sequence of created flags, which
// is what a mixed sweep looks like from the use case's side.
type flipCreatedStore struct {
	*fakeLeadFollowUpStore
	answers []bool
	calls   int
}

func (f *flipCreatedStore) InsertLeadFollowUpAlert(
	ctx context.Context, alert domain.Alert, ticketID, activityAt string,
) (bool, error) {
	created, err := f.fakeLeadFollowUpStore.InsertLeadFollowUpAlert(ctx, alert, ticketID, activityAt)
	if err != nil {
		return false, err
	}
	answer := f.answers[f.calls%len(f.answers)]
	f.calls++
	return created && answer, nil
}

// TestLeadFollowUpSweepSkipsACandidateWithoutAssignee pins the fail-closed target rule the port and the
// scan already apply, restated where the alert is built: a candidate that reaches the pass with no
// account produces NOTHING (no row, no panic) instead of an untargeted alert the schema would refuse —
// and a refused row would abort a pass the business needs.
func TestLeadFollowUpSweepSkipsACandidateWithoutAssignee(t *testing.T) {
	store := newFakeLeadFollowUpStore()
	store.candidates = []domain.StaleSaleTicket{
		{TicketID: "ticket-a", ActivityAt: "2026-02-01T09:00:00.000Z"},
		{TicketID: "ticket-b", AccountID: "cuenta-b", ActivityAt: "2026-02-02T09:00:00.000Z"},
	}
	clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")

	created, err := leadFollowUpSweeper(t, store, followUpProfile(7), clock).Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}
	if created != 1 || len(store.inserted) != 1 {
		t.Fatalf("creadas = %d / altas = %d, se esperaba sólo el candidato con vendedor", created, len(store.inserted))
	}
	if store.tickets[0] != "ticket-b" {
		t.Fatalf("alta = %q, se esperaba el candidato asignado y ninguna alerta sin destino", store.tickets[0])
	}
}

// TestLeadFollowUpSweepReportsThePartialCountOnFailure pins the failure contract: a
// broken store is not a business answer, the pass aborts, and it reports the alerts it
// already enqueued because those are real — pretending the pass was atomic would be
// worse than saying how far it got.
func TestLeadFollowUpSweepReportsThePartialCountOnFailure(t *testing.T) {
	store := newFakeLeadFollowUpStore()
	store.candidates = []domain.StaleSaleTicket{
		{TicketID: "ticket-a", AccountID: "cuenta-a", ActivityAt: "2026-02-01T09:00:00.000Z"},
		{TicketID: "ticket-b", AccountID: "cuenta-b", ActivityAt: "2026-02-02T09:00:00.000Z"},
		{TicketID: "ticket-c", AccountID: "cuenta-c", ActivityAt: "2026-02-03T09:00:00.000Z"},
	}
	store.failOnInsert = 2
	clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")

	created, err := leadFollowUpSweeper(t, store, followUpProfile(7), clock).Sweep(context.Background())
	if err == nil {
		t.Fatal("Sweep() = nil error con un store que falla")
	}
	if created != 1 {
		t.Fatalf("creadas = %d, se esperaba la única anterior a la falla", created)
	}
	if len(store.inserted) != 1 {
		t.Fatalf("altas = %d, la pasada se detiene en la falla", len(store.inserted))
	}
}

// TestLeadFollowUpSweepFailsWhenTheScanDoes pins the other half of the failure
// contract: a scan that cannot answer is an error, and nothing is attempted.
func TestLeadFollowUpSweepFailsWhenTheScanDoes(t *testing.T) {
	store := newFakeLeadFollowUpStore()
	store.listErr = errors.New("base bloqueada")
	clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")

	created, err := leadFollowUpSweeper(t, store, followUpProfile(7), clock).Sweep(context.Background())
	if err == nil {
		t.Fatal("Sweep() = nil error con un listado que falla")
	}
	if created != 0 || len(store.inserted) != 0 {
		t.Fatalf("creadas = %d / altas = %d, un listado roto no intenta nada", created, len(store.inserted))
	}
}
