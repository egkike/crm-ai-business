// Package scheduler is the in-process tick loop of RF11: "scheduler in-process
// (tick configurable) inserta alertas pendientes por: deadlines vencidos (overdue)
// ... El backend jamás envía mensajes por sí mismo; si Hermes cae, las alertas se
// acumulan y se entregan a su vuelta".
//
// The package owns exactly three things, and they are the three a timer needs:
//
//   - the CLOCK: how often a pass runs, and the fact that the instant of a pass is
//     the same for everything it compares,
//   - the LIFETIME: one goroutine, stopped by the context the composition root
//     cancels on the same SIGINT/SIGTERM that shuts the HTTP server down,
//   - the RESILIENCE: a panic inside one pass is recovered, recorded and followed by
//     the next pass. A dead goroutine would silently stop delivering every alert
//     this process will ever produce, which is the opposite of what RF11 promises.
//
// It owns no business rule. What a pass DOES (the scan, the dedupe, the target
// precedence) is the application layer's (usecase.AlertSweeper), reached through the
// Sweeper port: the loop can be tested with a double that returns counts and errors,
// and the semantics can be tested without a timer.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"sync"
	"time"
)

// DefaultTick is the interval a deployment gets when it configures none: one minute
// ("tick configurable"). It is the pessimistic reading of RF6's overdue rule — a
// deadline is expressed in HOURS, so a sixty-second delay costs nothing — and it is
// short enough that an alert accumulated during a restart is delivered promptly.
const DefaultTick = time.Minute

// Sweeper is the one job a tick runs (satisfied by *usecase.AlertSweeper and
// *usecase.InactivitySweeper, and composed by MultiSweeper when the process runs more
// than one rule).
//
// It returns how many alerts the pass CREATED, which is what a log line needs (a
// deduped candidate is not news), and an error that stops neither the loop nor the
// process.
type Sweeper interface {
	// Sweep runs one full pass over everything the tick is responsible for.
	Sweep(ctx context.Context) (created int, err error)
}

// MultiSweeper is the composite of the tick: every rule the process runs, behind the
// one Sweeper the loop knows.
//
// It exists because F5 adds a second tick-driven rule (the inactivity reminder) beside
// the overdue sweep, and one broken rule must not silence the other: a database hiccup
// in one statement would otherwise stop the alerts the other rule still has to
// produce, which is the opposite of RF11's "las alertas se acumulan".
//
// Sweep therefore runs EVERY rule on every tick, in the order they were wired, sums
// the counts they created and returns errors.Join of their failures — every failure is
// reported (the log names all of them), and a rule that failed simply contributes
// what it created before failing.
//
// It lives here and not in internal/application/usecase for the dependency rule: the
// use cases must never import the scheduler, so the package that owns the loop owns
// the composition of its jobs too.
type MultiSweeper struct {
	sweepers []Sweeper
}

// NewMultiSweeper validates and composes the rules of one tick. No rule at all is a
// wiring error (a tick that runs nothing forever is not a configuration anyone wants),
// and so is a nil rule inside the list: both are caught where they are constructed,
// not on the first pass.
//
// "Nil" includes the typed nil an interface HIDES (backlog row R3-002,
// review-41a737441d4ac8aa): `(*usecase.InactivitySweeper)(nil)` is an interface value with
// a dynamic type, so it compares unequal to nil while its method set dereferences a nil
// receiver — the tick would panic once per pass. The check therefore inspects the value
// behind the interface, which is the only thing that knows whether a rule exists.
func NewMultiSweeper(sweepers ...Sweeper) (*MultiSweeper, error) {
	if len(sweepers) == 0 {
		return nil, errors.New("scheduler: el barrido compuesto requiere al menos una regla")
	}
	for index, sweeper := range sweepers {
		if sweeperIsNil(sweeper) {
			return nil, fmt.Errorf("scheduler: la regla %d del barrido compuesto es nula", index+1)
		}
	}
	// The slice is copied so a caller that keeps mutating its own cannot change which
	// rules a running loop executes.
	return &MultiSweeper{sweepers: append([]Sweeper(nil), sweepers...)}, nil
}

// sweeperIsNil reports whether the rule is missing, in either of the two shapes it can take:
// the nil interface, and the interface whose dynamic value is a nil pointer (or a nil map,
// channel, function or slice — a rule implemented as one of those).
func sweeperIsNil(sweeper Sweeper) bool {
	if sweeper == nil {
		return true
	}
	value := reflect.ValueOf(sweeper)
	switch value.Kind() {
	case reflect.Pointer, reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

// Sweep runs every rule, sums what they created and joins their failures.
//
// A rule that fails does not abort the pass: the remaining rules still run, because the
// alerts they produce are unrelated to the failure and the business needs them. The
// joined error reaches AlertSweeper.record, which logs it and keeps the cadence.
func (m *MultiSweeper) Sweep(ctx context.Context) (created int, err error) {
	failures := make([]error, 0, len(m.sweepers))
	for _, sweeper := range m.sweepers {
		ruleCreated, ruleErr := sweeper.Sweep(ctx)
		created += ruleCreated
		if ruleErr != nil {
			failures = append(failures, ruleErr)
		}
	}
	return created, errors.Join(failures...)
}

// AlertSweeper is the loop itself: the interval, the job and the record of what the
// last pass answered.
type AlertSweeper struct {
	sweeper  Sweeper
	interval time.Duration

	mu      sync.Mutex
	lastErr error
	ticks   int
	swept   int

	// done is closed when Run returns, so the composition root (and a test) can wait
	// for the goroutine instead of guessing.
	done chan struct{}
}

// NewAlertSweeper validates and builds the loop. A nil job or a non-positive
// interval is a wiring error: a loop that cannot run must fail where it is
// constructed, not start a goroutine that quietly does nothing.
func NewAlertSweeper(sweeper Sweeper, interval time.Duration) (*AlertSweeper, error) {
	if sweeper == nil {
		return nil, errors.New("scheduler: se requiere un Sweeper para el lazo de alertas")
	}
	if interval <= 0 {
		return nil, fmt.Errorf("scheduler: el intervalo del lazo debe ser positivo (%s)", interval)
	}
	return &AlertSweeper{sweeper: sweeper, interval: interval, done: make(chan struct{})}, nil
}

// RunAlertSweeper builds the loop and starts it on its own goroutine — the shape the
// composition root expects: one goroutine beside the listener, sharing its lifetime.
//
// An invalid configuration does not start anything and says so in the log: the
// process keeps serving the MCP surface (which is where the alerts are READ from),
// and the tick knob is validated fail-closed in cmd/server before this is reached,
// so the branch is the defensive half of that rule rather than its enforcement.
func RunAlertSweeper(ctx context.Context, interval time.Duration, sweeper Sweeper) (*AlertSweeper, error) {
	loop, err := NewAlertSweeper(sweeper, interval)
	if err != nil {
		// Returning instead of logging (rider R3-003, review-d3ae28018c6f28db): a
		// caller that skips cmd/server's fail-closed validation must not silently
		// lose the entire overdue-alert producer — the refusal surfaces at the
		// composition root, where a bad cadence is a start-time condition.
		return nil, fmt.Errorf("scheduler: no se inicia el lazo de alertas: %w", err)
	}
	go loop.Run(ctx)
	return loop, nil
}

// Run is the loop. It returns when ctx is done, and it is meant to be called once,
// on its own goroutine.
//
// The FIRST pass runs immediately instead of waiting for the first interval: a
// restart must catch the deadlines that expired while the process was down (and the
// accumulation RF11 promises is exactly that backlog). Every later pass runs on the
// ticker.
func (s *AlertSweeper) Run(ctx context.Context) {
	defer close(s.done)

	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	s.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick(ctx)
		}
	}
}

// Wait blocks until Run has returned. A loop that was never started never returns,
// which is the honest behaviour of a method that waits for a goroutine: the
// composition root starts it before waiting, and a test does the same.
func (s *AlertSweeper) Wait() { <-s.done }

// LastError returns the error (or the recovered panic) of the last failing pass, nil
// once a pass succeeds again.
func (s *AlertSweeper) LastError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

// Ticks returns how many passes have started.
func (s *AlertSweeper) Ticks() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ticks
}

// Swept returns how many alerts the successful passes created in total.
func (s *AlertSweeper) Swept() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.swept
}

// tick runs one pass with the two guards a periodic job needs.
//
// The panic recovery is the RF11 requirement, not politeness: the loop is the only
// producer of overdue alerts, and a panic in the use case (a nil map, a bad type
// assertion) would otherwise take the whole process down — including the MCP surface
// Hermes is connected to. The recovered value is recorded as the last error and the
// loop keeps its cadence.
func (s *AlertSweeper) tick(ctx context.Context) {
	s.mu.Lock()
	s.ticks++
	s.mu.Unlock()

	defer func() {
		if recovered := recover(); recovered != nil {
			s.record(fmt.Errorf("el barrido de alertas entró en pánico: %v", recovered))
		}
	}()

	if err := ctx.Err(); err != nil {
		// The shutdown is already in progress: running one more pass would use a
		// cancelled context and report its cancellation as a failure.
		return
	}

	created, err := s.sweeper.Sweep(ctx)
	if err != nil {
		s.record(err)
		return
	}

	s.mu.Lock()
	s.lastErr = nil
	s.swept += created
	s.mu.Unlock()
}

// record stores the failure of a pass and logs it. The log is the only observability
// this process has (no metrics, no panel yet), and it is deliberately silent about
// the data: an error text from the repository names tables, never ticket ids or
// people (AGENTS.md: never log raw PII).
func (s *AlertSweeper) record(err error) {
	s.mu.Lock()
	s.lastErr = err
	s.mu.Unlock()
	log.Printf("scheduler: %v", err)
}
