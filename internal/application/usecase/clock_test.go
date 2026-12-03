package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the contract of the clock port (clock.go) and the double the sibling
// tests use, which is the point of the port: the use cases that read time are
// asserted against an instant a TEST chooses (R3-tickets-rotation-renamed,
// review-3541f9c38c60e2af) instead of inside a window around the wall clock.
//
// Two halves are pinned here:
//
//   - the double: one instant, advanced on demand and never with a sleep, counting
//     its reads so "one read per operation" is observable,
//   - the production clock and its wiring: SystemClock answers the wall clock, the
//     DEFAULT of the use cases is that same production clock, and a nil clock is
//     refused at construction (fail-closed) instead of panicking on first use.

// fixedInstant parses an instant in the ticket column's own layout
// (ticketTimestampLayout), so a fixture cannot drift from the columns it is
// compared against.
func fixedInstant(t *testing.T, value string) time.Time {
	t.Helper()
	instant, err := time.Parse("2006-01-02T15:04:05.000Z", value)
	if err != nil {
		t.Fatalf("el instante %q no es ISO-8601 UTC con milisegundos: %v", value, err)
	}
	return instant
}

// fakeClock is the test double of the clock port: it holds ONE instant and moves it
// on demand, so a test can make time pass without sleeping, and it counts its reads
// so "the operation read the clock once" is a fact instead of a promise.
type fakeClock struct {
	now   time.Time
	reads int
}

// newFakeClock returns a double pinned to instant.
func newFakeClock(t *testing.T, instant string) *fakeClock {
	t.Helper()
	return &fakeClock{now: fixedInstant(t, instant)}
}

// Now implements usecase.Clock.
func (f *fakeClock) Now() time.Time {
	f.reads++
	return f.now
}

// Advance moves the fake's instant forward. Advancing is enough: nothing in the
// application layer waits for time to pass, and no test sleeps.
func (f *fakeClock) Advance(duration time.Duration) {
	f.now = f.now.Add(duration)
}

// TestSystemClockAnswersTheWallClock pins the production adapter: it is the only
// place in the application layer that calls time.Now(), so the instant it answers is
// the host's — bracketed by two reads of the test's own clock, which is an exact
// assertion (an instant between two bounds) and not a tolerance.
func TestSystemClockAnswersTheWallClock(t *testing.T) {
	var clock usecase.Clock = usecase.SystemClock{}

	before := time.Now()
	got := clock.Now()
	after := time.Now()

	if got.Before(before) || got.After(after) {
		t.Fatalf("SystemClock.Now() = %s, fuera del intervalo [%s, %s] del reloj de pared", got, before, after)
	}
}

// TestFakeClockHoldsAndAdvancesItsInstant pins the double's own contract, which is
// what makes every determinism assertion in this package honest: the instant does not
// move on its own, advancing it is explicit, and each read is counted.
func TestFakeClockHoldsAndAdvancesItsInstant(t *testing.T) {
	clock := newFakeClock(t, "2026-03-01T10:00:00.000Z")
	want := fixedInstant(t, "2026-03-01T10:00:00.000Z")

	for read := 1; read <= 2; read++ {
		if got := clock.Now(); !got.Equal(want) {
			t.Fatalf("lectura %d = %s, se esperaba el instante fijo %s", read, got, want)
		}
		if clock.reads != read {
			t.Fatalf("lecturas = %d, se esperaban %d", clock.reads, read)
		}
	}

	clock.Advance(2 * time.Hour)
	if got, want := clock.Now(), want.Add(2*time.Hour); !got.Equal(want) {
		t.Fatalf("tras avanzar 2h el instante = %s, se esperaba %s", got, want)
	}
	if clock.reads != 3 {
		t.Fatalf("lecturas = %d, se esperaban 3", clock.reads)
	}
}

// TestTicketUseCaseDefaultsToTheProductionClock pins the wiring policy of the port
// (applyTicketOptions): the clock has an explicit DEFAULT — SystemClock — and does not
// need to be passed by the composition, so a use case built the way cmd/server builds
// it computes from the wall clock. The bounds are exact: the deadline is the initial
// state's 24 hours added to an instant that necessarily fell between the two reads of
// the test (both truncated to the column's millisecond precision).
func TestTicketUseCaseDefaultsToTheProductionClock(t *testing.T) {
	config := domain.WorkflowConfig{
		TypeName:     "instalacion",
		InitialState: "pedido",
		States: []domain.StateConfig{
			{Name: "pedido", DeadlineHours: hours(24)},
			{Name: "instalado"},
		},
		Transitions: []domain.TransitionConfig{
			{From: "pedido", To: "instalado", MinRole: domain.TransitionRoleStaff},
		},
	}
	store := engineStore(config)
	uc, err := usecase.NewCreateTicket(store, newFakeClientDirectory(clientA), store.workflows)
	if err != nil {
		t.Fatalf("NewCreateTicket() error inesperado: %v", err)
	}

	const window = 24 * time.Hour
	before := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := uc.Execute(context.Background(), ticketCaller(clientA, auth.RoleClient), dto.CreateTicketCommand{
		Motive:     "quiero instalar el equipo",
		TicketType: "instalacion",
	}); err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	after := time.Now().UTC().Truncate(time.Millisecond)

	if len(store.created) != 1 {
		t.Fatalf("tickets creados = %+v, se esperaba uno", store.created)
	}
	deadline := fixedInstant(t, store.created[0].DeadlineAt)
	if lower, upper := before.Add(window), after.Add(window); deadline.Before(lower) || deadline.After(upper) {
		t.Fatalf("deadline_at = %s, fuera de [%s, %s]: el reloj por defecto no es el de pared", deadline, lower, upper)
	}
}

// TestTheClockIsRefusedWhenNil pins the fail-closed half of the port's wiring: the
// clock has a default, but it is not allowed to be nil. A use case built with one
// would panic on its first operation instead of refusing to be assembled, which is
// exactly what the other ports refuse too.
func TestTheClockIsRefusedWhenNil(t *testing.T) {
	store := newFakeTickets()

	if _, err := usecase.NewCreateTicket(store, newFakeClientDirectory(), store.workflows, usecase.WithClock(nil)); err == nil {
		t.Fatal("NewCreateTicket(reloj nulo) debía fallar")
	}
	if _, err := usecase.NewTransitionTicket(store, store.workflows, store.rotation, usecase.WithClock(nil)); err == nil {
		t.Fatal("NewTransitionTicket(reloj nulo) debía fallar")
	}
	if _, err := usecase.NewAlertSweeper(newFakeAlerts(), usecase.WithClock(nil)); err == nil {
		t.Fatal("NewAlertSweeper(reloj nulo) debía fallar")
	}
}

// TestTheSweepRefusesANotificationSeam pins that the option set the sweep shares with
// the ticket use cases cannot silently disable the notification it was never meant to
// have: the sweep enqueues its overdue alerts in the store, so an AlertWriter wired to
// it is a wiring mistake and refuses the construction instead of doing nothing.
func TestTheSweepRefusesANotificationSeam(t *testing.T) {
	if _, err := usecase.NewAlertSweeper(newFakeAlerts(), usecase.WithAlertWriter(newFakeAlerts())); err == nil {
		t.Fatal("NewAlertSweeper(con AlertWriter) debía fallar")
	}
}
