package domain

import (
	"context"
	"time"
)

// This file is the READ side of RF17's operational dashboard (PRD: "dashboard
// operativo (tickets abiertos/overdue por tipo, área y SLA, actividad de clientes,
// reincidencia, inactivos, ranking) + gráficos simples de tendencia semanal").
//
// F4 delivered the operational half — open tickets by type, overdue tickets by type and
// area, and the weekly trend of created and closed tickets — because the loyalty metrics of
// RF12 have their own priority (Should, F5) and are owned by another requirement
// (odd/tasks/internal-panel.md L55, decision 1). F5 adds that half at the bottom of this file
// (the loyalty report: recurrence, inactivity and the ranking of consumption) with its own
// port, for a reason the port states: it is a question about CLIENTS, not about tickets.
//
// Why ONE narrow port and not a query builder: the dashboard renders four fixed
// tables, and it asks for them with three purpose-named reads — the two overdue
// tables are ONE set with two labels (OverdueTickets) — so a port that names each
// answer in the type system is enough. A flexible "report" abstraction would be a
// query language the panel could aim anywhere, which is the opposite of a product
// that knows what a dashboard is.
//
// # What this port deliberately does NOT carry
//
//   - No visibility narrowing. The dashboard reports the BUSINESS's totals for
//     Owner and Admin (L55 decision 4), and the area narrowing of the board is not
//     inherited here. Who may call it is `auth.RequireRole` in the use case — an
//     adapter that filtered by caller would be a second, weaker owner of that rule.
//   - No rendering, no labels, no colors. The carriers below carry a name and a
//     count; the panel decides what a number looks like.
//   - No gap filling. WeeklyTicketActivity reports the weeks that HOLD a ticket;
//     filling the empty weeks of the chart belongs to the use case, which is the
//     layer that knows how many bars the screen draws.
//
// # The invariant: the weeks are cut in the BUSINESS timezone
//
// Every instant of this product is stored as canonical UTC text. A business,
// however, lives in a zone, and its week is the week of its own calendar: a ticket
// created Sunday 22:00 in America/Argentina/Buenos_Aires is stored as Monday
// 01:00Z, so bucketing those bytes in UTC would file it in the FOLLOWING ISO week
// and the trend would contradict the week the business actually had.
//
// The zone is therefore an explicit input of the query (WeeklyActivityQuery.Location)
// and never a default: `""`/UTC is a legal business choice, so reading an unset zone
// as UTC would silently move every week (the same reasoning BusinessTimezoneStore
// documents for appointments). An absent zone is a rejection, not an assumption.

// WeekDateLayout is the shape of a week's Monday in WeeklyActivity.WeekStart: the
// LOCAL calendar date, never an instant. A local date is what the chart labels and
// what the use case advances by seven calendar days, and it is DST-proof in a way a
// stored midnight is not (some zones shift at 00:00 and that wall time does not
// exist on the transition day).
const WeekDateLayout = "2006-01-02"

// MaxReportWeeks is the declared ceiling of one trend query: ten years of ISO
// weeks. It is a fail-closed bound, not a product limit — the screen draws a
// quarter — and it exists so an arithmetic error in the caller cannot ask the
// adapter to build an unbounded bucket list.
const MaxReportWeeks = 520

// CodeInvalidReportLimit rejects a bounded report read whose limit is not a positive number
// (backlog row R3-002 of review-2de1e4cc9f8d048f). The rejection is a BUSINESS answer of the
// report surface, not a store failure: the port presents it as a rule of the ranking, so it
// travels as a *domain.SemanticError with this code and its Spanish sentence crosses the
// application layer bare instead of collapsing into a generic 500 at the panel.
const CodeInvalidReportLimit ErrorCode = "invalid_report_limit"

// CountedGroup is one bucket of a dashboard aggregate: the label the panel renders
// and how many tickets fall in it. Concrete and closed on purpose — a map would
// lose the order the screen needs and force every caller to sort.
type CountedGroup struct {
	// Name is the ticket type name or the area name, verbatim from its row.
	//
	// The EMPTY name is meaningful and only the area aggregate produces it: the
	// schema keeps `tickets.area_id` NULL for a ticket in no queue, and dropping
	// those tickets from the area table would make it disagree with the type table
	// on the same screen. The panel renders the empty label as "sin área".
	//
	// A row of `areas` whose name is blank — impossible through the canonical schema,
	// possible in a hand-written or restored file — is NOT folded into that empty
	// label (backlog row reports-empty-area-name-collides): it is reported under its
	// own label ("área sin nombre") so the empty name stays exclusive to the ticket in
	// no queue.
	Name string

	// Count is how many tickets the group holds. It is never negative, and a group
	// the aggregate did not produce is absent rather than zero.
	Count int
}

// OverdueTickets is the answer of the dashboard's one overdue read: the SAME set of
// tickets — open, with a stored deadline that has already passed — grouped twice.
//
// It is one carrier for two tables and not two reads because the type table and the
// area table are one question with two labels: they share the predicate verbatim and
// differ only in the GROUP BY. Two reads of the same set is what the declared ceiling
// could not afford (internal/db/volume_test.go, T8 S4: 57.8 ms grouped by type plus
// 42.7 ms grouped by area over 100k tickets, each one paying the configuration-derived
// open-set membership over the whole table). The adapter groups by (type, area) in one
// pass and folds the cross-tab in memory — groups are tiny, tickets are not.
//
// Both groupings carry the same contract, so a caller never has to remember which
// table it is reading.
type OverdueTickets struct {
	// ByType is the overdue set grouped by ticket type name, ordered by count
	// descending and then by name ascending. Inactive types are NOT filtered out, for
	// the reason CountOpenTicketsByType gives.
	ByType []CountedGroup

	// ByArea is the same set grouped by area name, in the same order. A ticket in no
	// queue is reported with an empty Name (see CountedGroup), so the per-area numbers
	// add up to the business total.
	ByArea []CountedGroup
}

// WeeklyActivity is one ISO week of the trend: the tickets created in it and the
// tickets closed in it, cut in the business timezone.
type WeeklyActivity struct {
	// WeekStart is the Monday that opens the ISO week, in WeekDateLayout, in the
	// zone the query named. Two weeks in different zones can share this label and
	// still be different windows: it is a local calendar date, not an instant.
	WeekStart string

	// Created is how many tickets were created inside the week.
	Created int

	// Closed is how many tickets reached a terminal state of their type's config
	// inside the week. The instant is `tickets.closed_at` — the stamp a terminal
	// transition writes and never clears — and, for a ticket that is terminal by its
	// configuration but carries no stamp (the F1 rows migration 5 converted, or anything
	// closed outside that transition), the instant of its last 'transicion' event
	// (backlog row closed-series-ignores-null-closed-at). A terminal row with no history
	// at all has no instant to attribute and is not counted; a non-terminal ticket is
	// never counted as closed.
	Closed int
}

// WeeklyActivityQuery is the window and the zone of one trend read.
//
// The window is an inclusive sequence of whole ISO weeks, expressed by its first
// local Monday and how many weeks it spans: a partial week would make the first bar
// of the chart a smaller week and the trend would read as a drop.
type WeeklyActivityQuery struct {
	// From is the local Monday that opens the first week of the window, at 00:00 in
	// Location (domain.WeekStart produces it). Any representation of that same
	// instant is accepted — the adapter compares moments, not offsets — but a From
	// that is not a local Monday is a rejection: the adapter never silently widens
	// or shifts the window it was given.
	From time.Time

	// Weeks is how many consecutive ISO weeks the window covers, from 1 to
	// MaxReportWeeks.
	Weeks int

	// Location is the business timezone (BusinessTimezoneStore.LoadTimezone,
	// resolved by the caller). Nil is a rejection: this product has no default zone,
	// because UTC is a legal configuration and assuming it would erase the
	// difference between "the business works in UTC" and "nobody configured it".
	Location *time.Location
}

// DashboardStore is the driven port of the dashboard's read model (RF17, the
// operational half of F4).
//
// Every read is an aggregate over `tickets`, the table every other flow of the
// product writes: nothing here takes a lock, changes a row or starts a
// transaction, and no read is expected to agree with another one taken at a
// different moment (a dashboard is a snapshot of a moving system, and pretending
// otherwise would need a transaction per screen).
//
// "Open" is the SAME configuration-derived rule the board and the alerts use — a
// ticket whose current state has at least one outgoing transition in its type's
// config, never `closed_at IS NULL`. The dashboard must not be able to contradict
// the `overdue` alert about the same ticket (L55 decision 3), and the F1 rows
// converted by migration 5 carry no closed_at at all, so that column would report
// them all as open.
type DashboardStore interface {
	// CountOpenTicketsByType returns the open tickets of the business grouped by
	// ticket type name, ordered by count descending and then by name ascending, so
	// the panel renders the same order every time without sorting.
	//
	// Inactive ticket types are NOT filtered out: the numbers are history, and a
	// type that was retired last month still explains the tickets it holds. An empty
	// database answers an empty slice, never an error.
	CountOpenTicketsByType(ctx context.Context) ([]CountedGroup, error)

	// CountOverdueTickets returns the OVERDUE open tickets — the SLA number of L55
	// decision 3, spelled exactly like the `overdue` alert ("open tickets whose stored
	// deadline is in the past") so the dashboard and the alerts cannot contradict each
	// other — grouped by ticket type name AND by area name, from ONE read.
	//
	// Both groupings describe the same set, so their totals agree; see
	// OverdueTickets for why this is one read and not two.
	//
	// now is the canonical instant the comparison is made against
	// (domain.InstantLayout); the domain never reads the clock, so the caller
	// injects the moment. A non-canonical instant is a rejection: the comparison is
	// over stored text and another spelling would name a different moment.
	//
	// Both groupings carry the order and the empty answer CountOpenTicketsByType
	// documents: count descending then name ascending, and an empty database answers
	// empty slices, never an error.
	CountOverdueTickets(ctx context.Context, now string) (OverdueTickets, error)

	// WeeklyTicketActivity returns the ISO weeks of the query's window that hold at
	// least one created or closed ticket, in ascending week order.
	//
	// The ISO week is Monday-based and cut in query.Location, never in UTC: the
	// whole reason the query carries a zone (see the header of this file). The
	// adapter returns only weeks with data — the use case fills the gaps of the
	// chart — and a week with tickets in one series only reports the other as zero.
	//
	// An invalid query (nil zone, a From that is not a local Monday, Weeks outside
	// 1..MaxReportWeeks) is rejected with an error and no result.
	WeeklyTicketActivity(ctx context.Context, query WeeklyActivityQuery) ([]WeeklyActivity, error)
}

// --- RF12: the loyalty report (F5 T2) --------------------------------------
//
// The loyalty metrics RF17 names next to the operational ones — "reincidencia, inactivos,
// ranking" — are a different question about different rows: the dashboard counts TICKETS,
// this report counts CLIENTS. It therefore gets its own port instead of three more methods on
// DashboardStore, and it reuses the trend's window carrier (WeeklyActivityQuery) because the
// window it reads is the same shape and the same rule: a local Monday plus a count of weeks.

// ClientActivity is one client row of the loyalty report: who the client is and how much they
// used the business inside the window.
//
// The TWO measures are decision L7 (odd/tasks/loyalty-alerts.md) and not a redundancy:
// Tickets counts CONTACT — every conversation of the product happens in a ticket, a pure
// enquiry included — while Bookings counts ACTUAL USE of the service. A report with one
// column alone cannot tell "asks a lot" from "buys a lot".
type ClientActivity struct {
	// ClientID is the internal UUID of the client, and the last term of every order this
	// report answers: two clients with the same measures still have one order.
	ClientID string

	// DisplayName is the client's stored name, verbatim. The EMPTY string is meaningful —
	// the schema defaults it to '' for a client that arrived through a channel that carried
	// no name — and the screen is the layer that decides what an unnamed client reads as.
	DisplayName string

	// Identifier is the client's RAW stored natural identifier: the phone, or the e-mail when
	// the row has no phone. Masking is the application layer's job (auth.MaskIdentifier), never
	// the adapter's: a store that masked would make the raw value unavailable to any other
	// reader, and one that formatted would turn a PII convention into a persistence contract.
	Identifier string

	// Tickets is how many tickets of the client were CREATED inside the window.
	Tickets int

	// Bookings is how many of the client's bookings START inside the window in state 'activa'.
	// A cancelled or rescheduled turn is not consumption and is not counted.
	Bookings int
}

// LoyaltyStore is the driven port of RF12's loyalty report (F5 T2, specs S1/S3/S7).
//
// Both reads answer the same carriers, the same measures and the SAME order — bookings
// descending, then tickets descending, then client id ascending — because the recurrence table
// and the ranking are two views of one measurement, and two orders would let the same business
// read differently on two sections of one screen.
//
// # What the window is
//
// The window is the dashboard's (WeeklyActivityQuery): a local Monday plus a count of weeks,
// cut in the business timezone. The adapter reads it as the half-open interval
// [From, From + Weeks*7 days) — the same one the trend's statements bound — so the last
// instant the trend would place in its last week is the last instant this report counts.
//
// # What neither read answers
//
// The INACTIVE section of the screen is deliberately NOT a method here: which clients have
// been absent is InactivityStore.ListInactiveClients' question (F5 T1), derived from the whole
// history rather than from a window, and a second derivation in this adapter would be a second
// definition of "activity" that could disagree with the reminder's. The use case composes the
// three sections out of the two ports.
type LoyaltyStore interface {
	// ListRecurringClients returns the clients with AT LEAST TWO tickets OR AT LEAST TWO
	// bookings inside the window — the recurrence rule, filled with both counts.
	//
	// A client whose activity inside the window is one ticket and one booking is NOT
	// recurring: it came once. An absorbed client (merged_into NOT NULL) is never reported,
	// because it no longer resolves and the survivor carries its history.
	//
	// An empty database answers an empty slice, never an error, and an invalid window is
	// rejected with an error and no result.
	ListRecurringClients(ctx context.Context, query WeeklyActivityQuery) ([]ClientActivity, error)

	// ListTopConsumers returns the ranking of consumption: the same carriers, the same order,
	// bounded to limit rows.
	//
	// The ranking is every client with activity inside the window — a client with none is not a
	// consumer of the window and would only pad the table with zeroes — while the recurrence
	// threshold stays the recurrence read's: the ranking answers "who consumed most", not "who
	// came back".
	//
	// limit is a ceiling and not a suggestion: a non-positive limit is a *domain.SemanticError with
	// code CodeInvalidReportLimit (backlog row R3-002), and a limit above the population answers the
	// whole list.
	ListTopConsumers(ctx context.Context, query WeeklyActivityQuery, limit int) ([]ClientActivity, error)
}

// WeekStart returns the Monday that opens the ISO week of instant, as local
// midnight in loc.
//
// It exists so the bucket a stored instant belongs to has ONE definition in the
// product: the dashboard adapter buckets every row of the trend with it, and the
// use case fills the chart's empty weeks with it. Two implementations of "the
// week of this instant" would be two chances for the trend to disagree with
// itself.
//
// nil loc is a programming error and panics (time.In): this product has no default
// zone, and a silent fallback to UTC is exactly the bug this helper exists to
// prevent. Callers that read a business zone validate it first (the dashboard
// adapter returns an error for a nil Location before it gets here).
func WeekStart(instant time.Time, loc *time.Location) time.Time {
	local := instant.In(loc)
	// Monday-first offset: Sunday (0) is six days into the ISO week.
	offset := (int(local.Weekday()) + 6) % 7
	year, month, day := local.Date()
	// Built from the calendar fields instead of a subtraction of 24-hour steps, so
	// a DST transition inside the week never lands on the neighbouring date.
	return time.Date(year, month, day-offset, 0, 0, 0, 0, loc)
}
