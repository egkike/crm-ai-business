package usecase

import "time"

// This file is the CLOCK of the application layer: the one port through which a use
// case asks "what time is it?".
//
// It exists because the instants this layer computes are PERSISTED and later
// COMPARED. A use case that read the wall clock on its own made both halves
// untestable: a deadline could only be asserted as "about N hours from a moment the
// test did not choose", and the instant a sweep compares could only be asserted
// inside a window around the test's own time.Now(). That is the rider
// R3-tickets-rotation-renamed (review-3541f9c38c60e2af): nextDeadline was already
// pure and already took its `now`; what was not deterministic was its CALLER.
//
// The port lives HERE, in the layer that consumes it. It is not a domain port: a
// Clock is not a business invariant of any entity, it is how an operation asks for
// the instant it computes from, and internal/domain imports nothing from outside its
// own rules (AGENTS.md layer map).
//
// # One read per operation
//
// Every use case reads the clock ONCE and derives everything it computes for that
// request from that single instant. Two reads of the same call are two different
// instants, and that is how the deadline of a transition and the row's activity
// timestamp end up disagreeing by fractions of a second.
//
// What this unit does NOT change, and why it is visible here: the row's OWN
// timestamps (tickets.created_at, updated_at, closed_at) are stamped by the
// persistence adapter with SQL `strftime('%Y-%m-%dT%H:%M:%fZ','now')`
// (internal/repository/tickets.go), so they remain a second read of the host clock —
// a different one from the instant this port answers. Collapsing those two into one
// needs the instant to travel in the write carriers (dto.NewTicket /
// dto.TicketTransition) and the adapter to bind it instead of calling strftime; until
// then, the deadline is the instant THIS layer chose and the activity stamp is the
// adapter's, which is the residual the backlog row names.

// Clock is the "now" of a use case.
//
// One method, because "what instant is it" is the only question this layer asks about
// time: the UTC conversion, the truncation and the column's layout belong to the
// consumer that knows the column (ticketTimestampLayout). A Clock that also formatted
// or converted would be a second, silent definition of that layout.
type Clock interface {
	// Now returns the current instant. It is never normalized here: a consumer that
	// writes a column converts with .UTC() and formats with the column's layout.
	Now() time.Time
}

// SystemClock is the production Clock: the host's wall clock.
//
// It is the DEFAULT of every use case that reads time (see applyTicketOptions and
// applySweeperOptions) and the only place in the application layer that calls
// time.Now(). A stateless value type with nothing to construct and nothing to fail
// closed on: the process has one clock, and every use case of a deployment that does
// not configure another one shares it.
type SystemClock struct{}

// SystemClock satisfies the port it implements. Asserted at compile time so a
// signature drift is a build failure instead of a surprise at a call site.
var _ Clock = SystemClock{}

// Now implements Clock with the wall clock.
func (SystemClock) Now() time.Time { return time.Now() }
