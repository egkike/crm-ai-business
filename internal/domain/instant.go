package domain

import (
	"fmt"
	"strings"
	"time"
)

// This file owns the ONE stored shape of an instant and the single helper that
// produces it.
//
// The product stores every instant as ISO-8601 UTC with millisecond precision and
// a trailing Z — that is what the schema's timestamp default writes
// (strftime('%Y-%m-%dT%H:%M:%fZ','now')) and what the overlap contract of
// BookingStore compares as text. Two consequences follow, and this file is the
// answer to both:
//
//   - Lexicographic order is chronological order ONLY if every writer normalized
//     the zone and the precision. A caller that sends 10:00:00.5+02:00 writes a
//     row that sorts before 08:30:00Z, which is the same morning.
//   - The domain therefore has exactly two readers: NormalizeInstant, for the
//     boundary (a caller's instant becomes the canonical text before it reaches an
//     entity), and parseCanonicalInstant, for the entities that must refuse
//     anything but the canonical text because they are a stored-row contract.
//
// The domain never reads the clock: the instants it compares arrive as arguments
// (a query window, a stored row, the "now" a use case injected). No Clock type is
// needed while that holds, and adding one would hide a side effect that the slot
// calculation in particular must not have.

// InstantLayout is the canonical stored shape of an instant: UTC, millisecond
// precision, trailing Z. It mirrors the schema's
// strftime('%Y-%m-%dT%H:%M:%fZ','now') exactly, so a value formatted with it is a
// value the columns and the overlap comparison read back unchanged.
//
// The shape is ENFORCED at the persistence boundary, not only produced here: the
// session adapter refuses any other spelling of an instant
// (internal/repository/sessions.go, requireCanonicalInstant) instead of storing it,
// because a '+02:00' offset or a fraction-less value would compare as a DIFFERENT
// moment in a text comparison and silently keep a session alive past its expiry.
// NormalizeInstant is the single gateway for a value that comes from outside; a writer
// that formats with any other layout gets an error, never a row.
const InstantLayout = "2006-01-02T15:04:05.000Z"

// CodeInvalidInstant: the value is not an instant the product can store (empty,
// not RFC 3339, or carrying no zone at all).
const CodeInvalidInstant ErrorCode = "invalid_instant"

// expectedInstantExample is the shape every Spanish rejection shows, so the
// caller learns what to send instead of reading a parser error.
const expectedInstantExample = "2026-01-31T14:00:00.000Z"

// NormalizeInstant converts any RFC 3339 instant into the canonical stored form:
// UTC, millisecond precision, trailing Z.
//
// It is the single entry point of the domain for an instant that comes from
// outside (a tool argument, a panel form, an upstream channel), and it is
// deliberately forgiving about the SHAPE the caller chose and strict about the
// ACTUAL moment:
//
//   - any fractional precision is accepted (.5Z, .50Z, .500Z, .500000Z) and
//     reduced to milliseconds — finer digits are TRUNCATED, never rounded,
//     because the schema cannot hold them and rounding would move an appointment
//     past a stored one;
//   - any offset (+02:00, -03:00) is converted to UTC, because converting is what
//     keeps lexicographic order equal to chronological order;
//   - no fraction at all is completed to .000Z.
//
// It rejects (with CodeInvalidInstant and a Spanish message) the values that are
// not instants: empty, a date without a time, a local format, or — the one that
// matters most — a timestamp WITHOUT a zone. A zone-less value would be read as
// UTC by time.Parse and silently stored as a moment nobody meant.
func NormalizeInstant(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", NewSemanticError(CodeInvalidInstant,
			"el instante no puede estar vacío.")
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return "", NewSemanticError(CodeInvalidInstant, fmt.Sprintf(
			"el instante %q no es un instante ISO-8601 válido con zona horaria (formato esperado: %s).",
			value, expectedInstantExample))
	}
	return parsed.UTC().Format(InstantLayout), nil
}

// IsCanonicalInstant reports whether value is ALREADY in the canonical stored
// form — the shape an entity accepts and a column holds.
//
// It is not a validation of the moment (a canonical text always names a valid
// moment); it answers "did the caller normalize before writing?".
func IsCanonicalInstant(value string) bool {
	normalized, err := NormalizeInstant(value)
	return err == nil && normalized == value
}

// parseCanonicalInstant parses an instant that must already be canonical and
// returns it as a UTC time.Time.
//
// It is the reader every entity uses: it accepts no offset and no other
// precision, so a row that reached an entity without passing NormalizeInstant is
// rejected instead of being silently rewritten (the entity is a stored-row
// contract, not a boundary: rewriting here would hide the caller's bug until the
// overlap guard compared two texts of the same moment as different).
func parseCanonicalInstant(value string) (time.Time, error) {
	if !IsCanonicalInstant(value) {
		return time.Time{}, fmt.Errorf("el instante %q no está en la forma canónica %q",
			value, expectedInstantExample)
	}
	return time.Parse(InstantLayout, value)
}

// parseInstant is the tolerant reader: it normalizes whatever the caller sent and
// returns the UTC instant. It is what the slot calculation uses on the bookings a
// store returned, so an offset-form row still blocks the slot it occupies.
func parseInstant(value string) (time.Time, error) {
	normalized, err := NormalizeInstant(value)
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(InstantLayout, normalized)
}
