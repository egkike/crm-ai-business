package dto

// This file is the cross-layer contract of RF17's operational dashboard (F4 T8 S2): the
// window the panel asks for and the carrier it renders. Carriers only — every decision
// (who may read it, which week the trend of an instant belongs to, whether an empty week
// is drawn) lives in internal/application/usecase and every statement in
// internal/repository (AGENTS.md boundary contract 4).
//
// The shape follows one rule the screen needs and a map would lose: a label and its count
// travel TOGETHER. The dashboard is read as sentences ("consulta · 12 abiertos · 3
// vencidos"), so two parallel slices — one of names, one of numbers — would let a caller
// pair the wrong label with the wrong number, and the mistake would be invisible in the
// type system.
//
// The counts arrive ordered by count descending and then by name ascending, which is the
// port's contract (domain.DashboardStore): the panel renders them as they come and never
// sorts, so two screens of the same business cannot disagree about the order.

// DashboardQuery is one read of the operational dashboard as the panel asks it.
//
// The zone of the trend is NOT here on purpose: it is business configuration, read from
// the profile by the use case (domain.BusinessTimezoneStore), never something a caller
// could name. A request that could choose its own zone could file the same ticket in two
// different weeks.
type DashboardQuery struct {
	// Weeks is how many consecutive ISO weeks the trend covers, from 1 to
	// domain.MaxReportWeeks. The window CLOSES at the ISO week of the instant the read happens
	// and runs BACKWARDS from it: the last bar is the current week and the earlier bars are the
	// weeks before it. A trend records what happened; opening the window at the current week and
	// running forward would draw the future as a flat line of zeroes.
	Weeks int
}

// DashboardGroup is one labelled count of a dashboard table: the ticket type name or the
// area name, and how many tickets the aggregate found in it.
type DashboardGroup struct {
	// Label is the name of the type or the area, verbatim from its row.
	//
	// The EMPTY label is meaningful and only the area table produces it: the ticket is in
	// no queue. The screen renders it as "sin área"; the empty string is the port's and is
	// kept here instead of being rewritten, so a real area named by a person is never
	// confused with the absence of one.
	Label string

	// Count is how many tickets the group holds. A group no ticket falls in is ABSENT, not
	// zero: the table states what happened, and a row of zeroes would claim the business
	// had a type with nothing in it.
	Count int
}

// DashboardWeek is one week of the trend: the Monday that opens it (in the business zone)
// and the tickets created and closed inside it.
type DashboardWeek struct {
	// WeekStart is the ISO week's Monday in domain.WeekDateLayout ("2006-01-02"), in the
	// business timezone. It is a LOCAL CALENDAR DATE, not an instant: it is what the chart
	// labels, and the screen never converts it again.
	WeekStart string

	// Created is how many tickets were created inside the week.
	Created int

	// Closed is how many tickets reached a terminal state inside the week.
	//
	// It is reported exactly as the store answered, so a week can legitimately show more
	// closed than created tickets: the two series come from two independent reads of a
	// moving table (domain.DashboardStore), and a ticket written between them appears in one
	// and not the other. The dashboard reports the two reads it made; it does not balance
	// them.
	Closed int
}

// DashboardReport is the operational dashboard of the business as the panel renders it: the
// four tables of RF17's F4 half and the weekly trend, in one carrier so a screen draws one
// snapshot instead of four reads at four moments.
type DashboardReport struct {
	// GeneratedAt is the canonical instant (domain.InstantLayout) the reads were taken
	// against: it is the "now" the overdue tables were compared with and the instant the
	// trend's weeks are counted back from. One instant for the whole screen, read once.
	GeneratedAt string

	// TimeZone is the IANA name of the business zone the weeks were cut in
	// (domain.BusinessTimezoneStore). It travels with the report because the labels do: a
	// "week of 2026-03-02" is only unambiguous next to the zone it was cut in.
	TimeZone string

	// OpenByType is every open ticket of the business, grouped by ticket type name (RF17:
	// "tickets abiertos ... por tipo"). "Open" is the configuration-derived rule the board
	// and the alert sweep use, never `closed_at IS NULL`.
	OpenByType []DashboardGroup

	// OverdueByType is the OPEN tickets whose stored deadline is already past, grouped by
	// ticket type name. It is the SLA number of the dashboard, spelled exactly like the
	// `overdue` alert so the screen cannot contradict the alerts about the same ticket.
	OverdueByType []DashboardGroup

	// OverdueByArea is the same overdue set grouped by area name, with the empty label for
	// the tickets that are in no area.
	OverdueByArea []DashboardGroup

	// Weekly is EVERY week of the requested window, in ascending order, with zeroes for the
	// weeks nothing happened in: a chart that skipped an empty week would join two distant
	// weeks into one bar and lie about the trend. Its length is the requested number of
	// weeks.
	Weekly []DashboardWeek
}
