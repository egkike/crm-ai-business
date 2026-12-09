package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application half of RF12's inactivity reminder
// (odd/tasks/loyalty-alerts.md, T1; S1, S2, S5, S12, S13).
//
// What is pinned here is the RULE the use case owns and nothing the adapter owns:
//
//   - the threshold comes from `business_profile.inactivity_days`, and its ABSENCE
//     (`NULL`, or a profile that was never created) means "the business wants no
//     reminder" — not a failure and not a zero-day threshold,
//   - the cutoff handed to the store is `now - days` in the column's own layout,
//     computed from ONE read of the clock,
//   - one alert per candidate, targeted at the CLIENT, born without a state (the
//     column defaults to 'pending': the sweep never sends anything, S13),
//   - and a failure aborts the pass reporting what it already created.
//
// The SQL those requests turn into is pinned by internal/repository/inactivity_test.go
// against a migrated database; the doubles here record what the use case asked for.

// fakeInactivityStore is the domain.InactivityStore double: it answers the scan from
// a fixed candidate list, records every cutoff it was asked about and every alert it
// was asked to enqueue, and can fail on demand.
type fakeInactivityStore struct {
	candidates []domain.InactiveClient
	cutoffs    []string
	inserted   []domain.Alert
	instants   []string

	// created is the answer InsertInactivityAlert gives: false is the adapter's
	// dedupe ("the reminder already exists").
	created bool

	// failOnInsert makes the Nth insert (1-based) fail, which is how a test pins
	// that a pass reports both the failure and the alerts it already created.
	failOnInsert int
	inserts      int

	listErr   error
	insertErr error
}

func newFakeInactivityStore() *fakeInactivityStore {
	return &fakeInactivityStore{created: true}
}

func (f *fakeInactivityStore) ListInactiveClients(_ context.Context, cutoff string) ([]domain.InactiveClient, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.cutoffs = append(f.cutoffs, cutoff)
	return append([]domain.InactiveClient(nil), f.candidates...), nil
}

func (f *fakeInactivityStore) InsertInactivityAlert(_ context.Context, alert domain.Alert, activityAt string) (bool, error) {
	f.inserts++
	if f.insertErr != nil {
		return false, f.insertErr
	}
	if f.failOnInsert > 0 && f.inserts == f.failOnInsert {
		return false, fmt.Errorf("sqlite: disco lleno")
	}
	f.inserted = append(f.inserted, alert)
	f.instants = append(f.instants, activityAt)
	return f.created, nil
}

// inactivitySweeper wires the use case over the two doubles and the fixture clock.
func inactivitySweeper(
	t *testing.T, store *fakeInactivityStore, profile *fakeBusinessProfile, clock *fakeClock,
) *usecase.InactivitySweeper {
	t.Helper()
	sweeper, err := usecase.NewInactivitySweeper(store, profile, usecase.WithClock(clock))
	if err != nil {
		t.Fatalf("NewInactivitySweeper() error inesperado: %v", err)
	}
	return sweeper
}

// thresholdProfile is a profile row with n days of inactivity configured.
func thresholdProfile(days int) *fakeBusinessProfile {
	return &fakeBusinessProfile{
		found:   true,
		profile: domain.BusinessProfile{Name: "Negocio", InactivityDays: &days},
	}
}

// TestNewInactivitySweeperRequiresItsPorts pins the fail-closed construction rule the
// overdue sweeper follows: no store means no scan, no profile means no threshold.
func TestNewInactivitySweeperRequiresItsPorts(t *testing.T) {
	store := newFakeInactivityStore()
	profile := thresholdProfile(30)

	if _, err := usecase.NewInactivitySweeper(nil, profile); err == nil {
		t.Fatal("NewInactivitySweeper(nil, profile) debía fallar (fail-closed)")
	}
	if _, err := usecase.NewInactivitySweeper(store, nil); err == nil {
		t.Fatal("NewInactivitySweeper(store, nil) debía fallar (fail-closed)")
	}

	// The sweep inserts in its own store, so a notification seam is refused instead of
	// silently ignored: accepting one would turn a wiring mistake into a no-op.
	if _, err := usecase.NewInactivitySweeper(store, profile, usecase.WithAlertWriter(newFakeAlerts())); err == nil {
		t.Fatal("NewInactivitySweeper(con AlertWriter) debía fallar: el barrido encola en su propio store")
	}
}

// TestInactivitySweepWithoutThresholdDoesNothing pins S12's absence semantics: a NULL
// threshold is the schema's "no reminder configured", so the pass answers zero
// without scanning anything. An unconfigured rule is not an outage.
func TestInactivitySweepWithoutThresholdDoesNothing(t *testing.T) {
	cases := map[string]*fakeBusinessProfile{
		"perfil sin umbral":  {found: true, profile: domain.BusinessProfile{Name: "Negocio"}},
		"perfil inexistente": {found: false},
		"perfil vacío":       {},
	}

	for name, profile := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeInactivityStore()
			store.candidates = []domain.InactiveClient{{ClientID: "cliente-a", ActivityAt: "2025-01-01T00:00:00.000Z"}}
			clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")

			created, err := inactivitySweeper(t, store, profile, clock).Sweep(context.Background())
			if err != nil {
				t.Fatalf("Sweep() error inesperado: %v", err)
			}
			if created != 0 {
				t.Fatalf("creadas = %d, sin umbral configurado el negocio no pidió recordatorios", created)
			}
			if len(store.cutoffs) != 0 || len(store.inserted) != 0 {
				t.Fatalf("el barrido tocó el store (cortes=%v, alertas=%v) sin umbral configurado",
					store.cutoffs, store.inserted)
			}
		})
	}
}

// TestInactivitySweepEnqueuesOneReminderPerCandidate pins the alert the rule produces:
// kind 'inactividad', target the CLIENT (no area, no account), the payload carrying
// the dedupe pair, and NO state — the column defaults to 'pending' and the sweep never
// sends (S13). The cutoff it hands the store is `now - days` in the column's layout,
// from ONE read of the clock.
func TestInactivitySweepEnqueuesOneReminderPerCandidate(t *testing.T) {
	store := newFakeInactivityStore()
	store.candidates = []domain.InactiveClient{
		{ClientID: "cliente-a", ActivityAt: "2025-11-01T08:00:00.000Z"},
		{ClientID: "cliente-b", ActivityAt: "2025-12-15T21:30:00.000Z"},
	}
	clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")

	created, err := inactivitySweeper(t, store, thresholdProfile(30), clock).Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}
	if created != 2 || len(store.inserted) != 2 {
		t.Fatalf("creadas = %d (%+v), se esperaba un recordatorio por candidato", created, store.inserted)
	}

	for index, alert := range store.inserted {
		candidate := store.candidates[index]
		if alert.Kind != domain.AlertKindInactivity {
			t.Fatalf("alerta %d: kind = %q, se esperaba %q", index, alert.Kind, domain.AlertKindInactivity)
		}
		if alert.ClientID != candidate.ClientID {
			t.Fatalf("alerta %d: cliente = %q, se esperaba %q", index, alert.ClientID, candidate.ClientID)
		}
		if alert.AreaID != "" || alert.AccountID != "" {
			t.Fatalf("alerta %d: destinos = área %q / cuenta %q, el recordatorio apunta al cliente",
				index, alert.AreaID, alert.AccountID)
		}
		if alert.State != "" {
			t.Fatalf("alerta %d: estado = %q, el barrido inserta sin estado (la columna queda 'pending') y no envía nada",
				index, alert.State)
		}
		if len(alert.ID) != 36 {
			t.Fatalf("alerta %d: id = %q, la identidad la genera la capa de aplicación (UUID)", index, alert.ID)
		}
		payload := alertPayloadOf(t, alert.Payload)
		if payload["client_id"] != candidate.ClientID || payload["activity_at"] != candidate.ActivityAt {
			t.Fatalf("alerta %d: payload = %v, la clave de dedupe es (cliente, instante de actividad)", index, payload)
		}
		if store.instants[index] != candidate.ActivityAt {
			t.Fatalf("alerta %d: instante entregado al store = %q, se esperaba %q",
				index, store.instants[index], candidate.ActivityAt)
		}
	}

	// The cutoff is `now - 30 días`, formatted like the stored instants so it sorts
	// against them, and the clock was read exactly once for the whole pass.
	want := []string{"2026-01-30T10:00:00.000Z"}
	if fmt.Sprint(store.cutoffs) != fmt.Sprint(want) {
		t.Fatalf("cortes = %v, se esperaba %v (ahora menos el umbral, en el formato de las columnas)",
			store.cutoffs, want)
	}
	if clock.reads != 1 {
		t.Fatalf("lecturas del reloj = %d, la pasada entera se juzga contra un solo instante", clock.reads)
	}
}

// TestInactivitySweepCountsOnlyCreatedReminders pins the no-spam half of S2: the store
// decides whether the reminder already exists (the dedupe key is (client, instant)),
// and the pass reports what it actually CREATED — the candidate is still handed to the
// store, which is what lets the statement answer.
func TestInactivitySweepCountsOnlyCreatedReminders(t *testing.T) {
	store := newFakeInactivityStore()
	store.created = false
	store.candidates = []domain.InactiveClient{
		{ClientID: "cliente-a", ActivityAt: "2025-11-01T08:00:00.000Z"},
		{ClientID: "cliente-b", ActivityAt: "2025-12-15T21:30:00.000Z"},
	}
	clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")

	created, err := inactivitySweeper(t, store, thresholdProfile(30), clock).Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}
	if created != 0 {
		t.Fatalf("creadas = %d, un recordatorio que ya existía no se cuenta", created)
	}
	if store.inserts != 2 {
		t.Fatalf("intentos = %d, cada candidato se entrega al store para que su sentencia deduplique", store.inserts)
	}
}

// TestInactivitySweepReportsWhatItCreatedOnFailure pins the failure contract the
// overdue sweep follows: the reminders written before the failure are real, so the
// error is wrapped (naming the client) and returned WITH the count already created,
// and the scheduler treats it as "record and keep ticking".
func TestInactivitySweepReportsWhatItCreatedOnFailure(t *testing.T) {
	store := newFakeInactivityStore()
	store.candidates = []domain.InactiveClient{
		{ClientID: "cliente-a", ActivityAt: "2025-11-01T08:00:00.000Z"},
		{ClientID: "cliente-b", ActivityAt: "2025-12-15T21:30:00.000Z"},
	}
	store.failOnInsert = 2
	clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")

	created, err := inactivitySweeper(t, store, thresholdProfile(30), clock).Sweep(context.Background())
	if err == nil {
		t.Fatal("Sweep() = nil error, un fallo del store debe propagarse")
	}
	if created != 1 {
		t.Fatalf("creadas = %d, se esperaba el recordatorio ya escrito antes del fallo", created)
	}
	if !strings.Contains(err.Error(), "cliente-b") {
		t.Fatalf("error = %v, el fallo debe nombrar al cliente que lo causó", err)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "inactividad") {
		t.Fatalf("error = %v, el fallo debe viajar envuelto con el contexto del barrido", err)
	}

	// A scan that cannot read the candidates fails the pass with nothing created.
	broken := newFakeInactivityStore()
	broken.listErr = errors.New("sqlite: base bloqueada")
	created, err = inactivitySweeper(t, broken, thresholdProfile(30), clock).Sweep(context.Background())
	if err == nil || created != 0 {
		t.Fatalf("Sweep() con la lectura rota = (%d, %v), se esperaba (0, error)", created, err)
	}
}

// TestInactivitySweepSubticksTheConfiguredDays pins the arithmetic of the cutoff: the
// threshold is DAYS of the business's configuration, and one day of it must move the
// cutoff by exactly 24 hours (a calendar-month shortcut would drift and alert a client
// early).
func TestInactivitySweepSubticksTheConfiguredDays(t *testing.T) {
	store := newFakeInactivityStore()
	store.created = false
	clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")

	if _, err := inactivitySweeper(t, store, thresholdProfile(1), clock).Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}
	if _, err := inactivitySweeper(t, store, thresholdProfile(90), clock).Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}

	want := []string{
		fixedInstant(t, "2026-03-01T10:00:00.000Z").AddDate(0, 0, -1).Format("2006-01-02T15:04:05.000Z"),
		fixedInstant(t, "2026-03-01T10:00:00.000Z").AddDate(0, 0, -90).Format("2006-01-02T15:04:05.000Z"),
	}
	if fmt.Sprint(store.cutoffs) != fmt.Sprint(want) {
		t.Fatalf("cortes = %v, se esperaban %v", store.cutoffs, want)
	}
}
