package scheduler_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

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
