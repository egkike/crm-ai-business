package scheduler_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/scheduler"
)

// This file pins the in-process tick loop of RF11 ("scheduler in-process (tick
// configurable)"): it runs the sweep on its own goroutine, it stops with the
// context the composition root cancels on SIGINT/SIGTERM, and a panic inside one
// pass is recorded instead of killing the process — RF11's whole promise is that
// alerts accumulate while Hermes is away, which a dead process cannot keep.

// fakeSweeper is the scheduling double: it counts the passes, signals each one and
// can fail or panic on demand.
type fakeSweeper struct {
	mu       sync.Mutex
	calls    int
	signal   chan struct{}
	failWith error
	panics   int
	created  int

	// hurdle makes every pass wait for it (once the panic budget is spent), which is
	// how a test observes the loop's state between two passes instead of racing it.
	hurdle chan struct{}
}

func newFakeSweeper() *fakeSweeper {
	return &fakeSweeper{signal: make(chan struct{}, 64), created: 1}
}

func (f *fakeSweeper) Sweep(context.Context) (int, error) {
	f.mu.Lock()
	f.calls++
	shouldPanic := f.panics > 0
	if shouldPanic {
		f.panics--
	}
	failWith := f.failWith
	hurdle := f.hurdle
	f.mu.Unlock()

	select {
	case f.signal <- struct{}{}:
	default:
	}

	if shouldPanic {
		panic("falla simulada del barrido")
	}
	if hurdle != nil {
		<-hurdle
	}
	if failWith != nil {
		return 0, failWith
	}
	return f.created, nil
}

func (f *fakeSweeper) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// waitForTicks blocks until the sweeper has been called at least n times.
func waitForTicks(t *testing.T, sweeper *fakeSweeper, n int) {
	t.Helper()

	deadline := time.After(5 * time.Second)
	for sweeper.count() < n {
		select {
		case <-sweeper.signal:
		case <-deadline:
			t.Fatalf("barridos = %d, se esperaban al menos %d", sweeper.count(), n)
		}
	}
}

// TestNewAlertSweeperRejectsInvalidConfiguration pins the fail-closed construction:
// a loop without a job or without a positive interval is a wiring error, not a
// process that silently never sweeps.
func TestNewAlertSweeperRejectsInvalidConfiguration(t *testing.T) {
	if _, err := scheduler.NewAlertSweeper(nil, time.Minute); err == nil {
		t.Fatal("NewAlertSweeper(sin barrido) debía fallar")
	}
	for _, interval := range []time.Duration{0, -time.Second} {
		if _, err := scheduler.NewAlertSweeper(newFakeSweeper(), interval); err == nil {
			t.Fatalf("NewAlertSweeper(intervalo %s) debía fallar", interval)
		}
	}
}

// TestRunAlertSweeperTicksAndStops pins the two halves of the loop's contract: it
// sweeps on its own goroutine before the first interval elapses (a restart must
// catch what expired while the process was down) and it stops when the context the
// composition root cancels is done.
func TestRunAlertSweeperTicksAndStops(t *testing.T) {
	sweeper := newFakeSweeper()
	ctx, cancel := context.WithCancel(context.Background())

	loop, err := scheduler.RunAlertSweeper(ctx, time.Millisecond, sweeper)
	if err != nil {
		t.Fatalf("RunAlertSweeper() error inesperado: %v", err)
	}

	waitForTicks(t, sweeper, 2)
	done := make(chan struct{})
	go func() {
		loop.Wait()
		close(done)
	}()

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("el lazo no terminó al cancelar su contexto")
	}
	if loop.LastError() != nil {
		t.Fatalf("LastError() = %v, un barrido correcto no deja error", loop.LastError())
	}
	if loop.Swept() == 0 {
		t.Fatal("Swept() = 0, el lazo no registró lo que crearon sus barridos")
	}
}

// TestTickRecordsTheErrorAndKeepsTicking pins the failure discipline: one bad pass
// records the error and the loop keeps ticking — the next pass may well succeed, and
// a scheduler that stopped on the first database hiccup would silently stop
// delivering every alert this process will ever produce.
func TestTickRecordsTheErrorAndKeepsTicking(t *testing.T) {
	sweeper := newFakeSweeper()
	sweeper.failWith = errors.New("sqlite: base bloqueada")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	loop, err := scheduler.RunAlertSweeper(ctx, time.Millisecond, sweeper)
	if err != nil {
		t.Fatalf("RunAlertSweeper() error inesperado: %v", err)
	}
	waitForTicks(t, sweeper, 3)

	if loop.LastError() == nil {
		t.Fatal("LastError() = nil, un barrido fallido debe quedar registrado")
	}

	// The loop recovered: a later pass succeeds and clears the recorded failure.
	sweeper.mu.Lock()
	sweeper.failWith = nil
	sweeper.mu.Unlock()

	deadline := time.Now().Add(5 * time.Second)
	for loop.LastError() != nil {
		if time.Now().After(deadline) {
			t.Fatalf("LastError() = %v, el lazo no se recuperó de un fallo pasajero", loop.LastError())
		}
		time.Sleep(time.Millisecond)
	}
}

// TestTickSurvivesAPanic pins the resilience requirement verbatim: a panic inside a
// pass must not kill the process — it is recovered, recorded, and the loop keeps
// ticking.
func TestTickSurvivesAPanic(t *testing.T) {
	sweeper := newFakeSweeper()
	sweeper.panics = 1
	sweeper.hurdle = make(chan struct{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	loop, err := scheduler.RunAlertSweeper(ctx, time.Millisecond, sweeper)
	if err != nil {
		t.Fatalf("RunAlertSweeper() error inesperado: %v", err)
	}

	// The first pass panics; the second one is held at the hurdle, so the state of
	// the loop between them is observable instead of raced. Without the recovery the
	// panic would take the whole test binary down with it.
	waitForTicks(t, sweeper, 2)
	if loop.LastError() == nil {
		t.Fatal("LastError() = nil, el pánico debe quedar registrado como el último error")
	}

	// The loop kept its cadence: release the second pass and watch it succeed.
	close(sweeper.hurdle)
	sweeper.mu.Lock()
	sweeper.hurdle = nil
	sweeper.mu.Unlock()

	deadline := time.Now().Add(5 * time.Second)
	for loop.LastError() != nil {
		if time.Now().After(deadline) {
			t.Fatalf("barridos = %d, el lazo no siguió tras el pánico (último error %v)", sweeper.count(), loop.LastError())
		}
		time.Sleep(time.Millisecond)
	}
}

// This block pins the COMPOSITE tick (odd/tasks/loyalty-alerts.md, T1): the loop runs
// more than one rule since F5 — the overdue sweep and the inactivity reminder — and
// the composite is what keeps one broken rule from silencing the other. It owns no
// business rule either: the Sweeper port stays the only thing the loop knows.

// errBrokenRule is the failure a broken rule reports.
var errBrokenRule = errors.New("scheduler: regla rota")

// TestNewMultiSweeperRequiresAtLeastOneRule pins the wiring rule: a composite with no
// sweeper is a wiring error, not a tick that runs nothing forever.
func TestNewMultiSweeperRequiresAtLeastOneRule(t *testing.T) {
	composite, err := scheduler.NewMultiSweeper()
	if err == nil {
		t.Fatal("NewMultiSweeper() debía fallar (sin barridos no hay nada que correr)")
	}
	if composite != nil {
		t.Fatalf("NewMultiSweeper() devolvió un composite utilizable: %+v", composite)
	}
}

// TestNewMultiSweeperRefusesANilRule pins the wiring rule over the two shapes a nil rule
// takes: the nil interface, and the interface HOLDING a nil pointer.
//
// The second shape is the defect backlog row R3-002 (review-41a737441d4ac8aa) reported: an
// interface value compares unequal to nil as soon as its dynamic type is set, so
// `(*usecase.InactivitySweeper)(nil)` walked past a `sweeper == nil` check and panicked on the
// first tick — inside the loop, once per pass, instead of at composition. No rule this package
// runs is a real rule unless its VALUE is there, so the validation asks the value, not the
// interface.
func TestNewMultiSweeperRefusesANilRule(t *testing.T) {
	// Two of the three values below are non-nil interfaces HOLDING a nil pointer — the shape a
	// plain `== nil` cannot see; the first is the nil interface the check has always caught, kept
	// here so the pair cannot regress.
	cases := map[string]scheduler.Sweeper{
		"la interfaz nula":        nil,
		"el doble de prueba":      (*fakeSweeper)(nil),
		"la regla de inactividad": (*usecase.InactivitySweeper)(nil),
	}

	for name, rule := range cases {
		t.Run(name, func(t *testing.T) {
			if rule != nil && !reflect.ValueOf(rule).IsNil() {
				t.Fatalf("el caso no es un nulo tipado: %+v", rule)
			}

			composite, err := scheduler.NewMultiSweeper(rule)
			if err == nil {
				t.Fatalf("NewMultiSweeper() = %+v, nil; una regla que no existe debe rechazarse al componer, no paniquear en el tick", composite)
			}
			if composite != nil {
				t.Fatalf("NewMultiSweeper() devolvió un composite utilizable: %+v", composite)
			}
		})
	}
}

// TestMultiSweepRunsEveryRuleEvenWhenOneFails pins the whole point of the composite:
// every rule runs on every tick, the created counts are summed, and the failures come
// back JOINED — one broken rule must not silence the other, which is the RF11 promise
// that alerts keep accumulating while part of the system is unhappy.
func TestMultiSweepRunsEveryRuleEvenWhenOneFails(t *testing.T) {
	broken := newFakeSweeper()
	broken.created = 0
	broken.failWith = errBrokenRule

	overdue := newFakeSweeper()
	overdue.created = 3

	inactivity := newFakeSweeper()
	inactivity.created = 2

	composite, err := scheduler.NewMultiSweeper(broken, overdue, inactivity)
	if err != nil {
		t.Fatalf("NewMultiSweeper() error inesperado: %v", err)
	}

	created, err := composite.Sweep(context.Background())
	if err == nil {
		t.Fatal("Sweep() = nil error, el fallo de una regla debe reportarse")
	}
	if !errors.Is(err, errBrokenRule) {
		t.Fatalf("error = %v, se esperaba el fallo de la regla rota", err)
	}
	if created != 5 {
		t.Fatalf("creadas = %d, se esperaban las 5 de las reglas que sí corrieron", created)
	}
	for name, rule := range map[string]*fakeSweeper{"rota": broken, "vencidos": overdue, "inactividad": inactivity} {
		if rule.count() != 1 {
			t.Fatalf("la regla %q corrió %d veces, una regla rota no puede saltar a las demás", name, rule.count())
		}
	}
}

// TestMultiSweepJoinsEveryFailure pins the error shape: several broken rules report
// every failure (errors.Is finds each one), never just the first — "record and keep
// ticking" needs the log to name all of them.
func TestMultiSweepJoinsEveryFailure(t *testing.T) {
	first := newFakeSweeper()
	first.created = 0
	first.failWith = errBrokenRule

	secondFailure := errors.New("scheduler: segunda regla rota")
	second := newFakeSweeper()
	second.created = 0
	second.failWith = secondFailure

	composite, err := scheduler.NewMultiSweeper(first, second)
	if err != nil {
		t.Fatalf("NewMultiSweeper() error inesperado: %v", err)
	}

	created, err := composite.Sweep(context.Background())
	if created != 0 {
		t.Fatalf("creadas = %d, ninguna regla creó nada", created)
	}
	if !errors.Is(err, errBrokenRule) || !errors.Is(err, secondFailure) {
		t.Fatalf("error = %v, se esperaban los dos fallos unidos", err)
	}
}

// TestMultiSweeperSatisfiesThePort pins that the composite is itself a Sweeper, which
// is what lets the loop take it where it took the overdue sweep: the composite lives
// in this package precisely so internal/application/usecase never imports it.
func TestMultiSweeperSatisfiesThePort(t *testing.T) {
	rule := newFakeSweeper()
	composite, err := scheduler.NewMultiSweeper(rule)
	if err != nil {
		t.Fatalf("NewMultiSweeper() error inesperado: %v", err)
	}

	// Through the port only: this is what the loop does with it.
	var sweeper scheduler.Sweeper = composite
	created, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep() error inesperado: %v", err)
	}
	if created != rule.created {
		t.Fatalf("creadas = %d, se esperaba lo que creó su única regla (%d)", created, rule.created)
	}
}
