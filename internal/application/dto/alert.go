package dto

// This file is the cross-layer contract of RF11 (notificaciones como alertas
// pendientes): the shapes the alert use cases receive and return, and the shapes
// internal/repository implements against (AGENTS.md boundary contract 4).
// Carriers only — every decision (who may read the queue, how it is narrowed, what
// an unknown id means) lives in internal/application/usecase, and every SQL
// statement in internal/repository.
//
// The domain entity is domain.Alert. This file does NOT duplicate it: it carries the
// page the tools answer with (a record plus its stored lifecycle) and the query
// they accept, which are transport-facing facts the entity must not know about.

// AlertRecord is one stored alert as the `get_pending_alerts` page returns it.
//
// The payload travels as the stored JSON document (a string), not as a decoded
// map: the transport embeds it as a JSON object (the schema CHECKs json_valid, so
// every reader can parse it) and the application layer never rewrites what the
// engine wrote.
type AlertRecord struct {
	// ID is the internal UUID primary key.
	ID string

	// Kind is the alert kind: overdue, on-enter, on-exit, nuevo-ticket, and the
	// kinds later phases produce (inactividad, posible-duplicado,
	// seguimiento-lead). The vocabulary is domain.AlertKind.
	Kind string

	// ClientID, AccountID and AreaID are the targets. At least one is set; F2 sets
	// the area (or, when the ticket has none, the assigned account).
	ClientID  string
	AccountID string
	AreaID    string

	// State is the stored lifecycle state: pending until Hermes reports the
	// delivery, sent afterwards.
	State string

	// Payload is the stored JSON object document.
	Payload string

	// CreatedAt is when the alert was enqueued and SentAt when it was delivered
	// (empty while it is pending). Both are ISO-8601 UTC.
	CreatedAt string
	SentAt    string
}

// AlertQuery is the page filter of the pending queue: `limit` and `offset`, the
// same shape (and the same bounds) the ticket list uses. It carries NO role or
// visibility field: the narrowing is derived from the resolved caller by the use
// case, never from the request.
type AlertQuery struct {
	// Limit is the page size requested, or 0 for the default.
	Limit int

	// Offset is the number of alerts to skip.
	Offset int
}

// AlertListResult is a page of the pending queue plus the pagination the
// application layer applied.
type AlertListResult struct {
	// Alerts are the pending alerts, oldest first (the order Hermes delivers in).
	Alerts []AlertRecord

	// Limit is the page size applied.
	Limit int

	// Offset is the number of alerts skipped.
	Offset int
}

// AlertSentResult is the answer of a delivery report: the alert as it is stored
// after marking it, so Hermes can confirm what it reported without a second read.
type AlertSentResult struct {
	// Alert is the stored alert, with State='sent' and its SentAt.
	Alert AlertRecord
}
