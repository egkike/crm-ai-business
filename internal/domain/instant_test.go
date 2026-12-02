package domain

import (
	"strings"
	"testing"
	"time"
)

// This file pins the ONE stored shape of an instant in this product and the
// single helper that produces it (advisory R3-mixed-instant-precision of the T1
// review): UTC, millisecond precision, trailing Z — exactly what the schema's
// strftime('%Y-%m-%dT%H:%M:%fZ') writes and what the overlap contract of
// BookingStore compares lexicographically.
//
// Every precision a caller can send (.5Z, .50Z, .500Z, .500000Z, no fraction) and
// every offset (+02:00, -03:00) must collapse into the same canonical string, so
// two instants that name the same moment are the same text.

// canonicalNoon is the canonical form of 2026-12-01T10:00:00Z. The fixtures of
// this file are all that same moment written differently.
const canonicalNoon = "2026-12-01T10:00:00.000Z"

func TestInstantLayoutMatchesTheStoredShape(t *testing.T) {
	// The layout IS the schema's format: millisecond precision and a trailing Z.
	// If it drifts, the domain writes text the schema and the overlap comparison
	// cannot read back.
	noon := time.Date(2026, time.December, 1, 10, 0, 0, 0, time.UTC)
	if got := noon.Format(InstantLayout); got != canonicalNoon {
		t.Fatalf("InstantLayout formatea %q, se esperaba %q", got, canonicalNoon)
	}
	if !strings.HasSuffix(InstantLayout, "Z") || !strings.Contains(InstantLayout, ".000") {
		t.Fatalf("InstantLayout debe ser UTC con milisegundos y Z: %q", InstantLayout)
	}
}

func TestNormalizeInstantCollapsesEveryFractionPrecision(t *testing.T) {
	want := "2026-12-01T10:00:00.500Z"
	for _, input := range []string{
		"2026-12-01T10:00:00.5Z",
		"2026-12-01T10:00:00.50Z",
		"2026-12-01T10:00:00.500Z",
		"2026-12-01T10:00:00.500000Z",
		"2026-12-01T10:00:00.500000000Z",
	} {
		got, err := NormalizeInstant(input)
		if err != nil {
			t.Fatalf("%q rechazado: %v", input, err)
		}
		if got != want {
			t.Fatalf("%q normalizó a %q, se esperaba %q", input, got, want)
		}
	}
}

func TestNormalizeInstantCompletesAMissingFraction(t *testing.T) {
	// No fraction at all is the same instant, and it also gets the canonical
	// millisecond shape: "sin fracción" is not a second storage format.
	got, err := NormalizeInstant("2026-12-01T10:00:00Z")
	if err != nil {
		t.Fatalf("instante sin fracción rechazado: %v", err)
	}
	if got != canonicalNoon {
		t.Fatalf("instante sin fracción normalizó a %q, se esperaba %q", got, canonicalNoon)
	}
}

func TestNormalizeInstantConvertsOffsetsToUTC(t *testing.T) {
	// Every one of these is the same moment as canonicalNoon, so every one must
	// normalize to the same text — otherwise the offsets would make two identical
	// instants compare unequal in the overlap guard.
	for _, input := range []string{
		"2026-12-01T12:00:00+02:00",
		"2026-12-01T12:00:00.000+02:00",
		"2026-12-01T07:00:00-03:00",
		"2026-12-01T07:00:00.00-03:00",
		"2026-12-01T10:00:00Z",
		canonicalNoon,
	} {
		got, err := NormalizeInstant(input)
		if err != nil {
			t.Fatalf("%q rechazado: %v", input, err)
		}
		if got != canonicalNoon {
			t.Fatalf("%q normalizó a %q, se esperaba %q", input, got, canonicalNoon)
		}
	}
}

func TestNormalizeInstantTruncatesSubMillisecondPrecision(t *testing.T) {
	// The schema stores milliseconds and nothing finer, so the extra digits are
	// truncated (never rounded): the canonical form is what the database can hold.
	for _, tc := range []struct{ input, want string }{
		{"2026-12-01T10:00:00.500999Z", "2026-12-01T10:00:00.500Z"},
		{"2026-12-01T10:00:00.0009Z", "2026-12-01T10:00:00.000Z"},
	} {
		got, err := NormalizeInstant(tc.input)
		if err != nil {
			t.Fatalf("%q rechazado: %v", tc.input, err)
		}
		if got != tc.want {
			t.Fatalf("%q normalizó a %q, se esperaba %q", tc.input, got, tc.want)
		}
	}
}

func TestNormalizeInstantIsIdempotent(t *testing.T) {
	once, err := NormalizeInstant("2026-12-01T12:00:00.5+02:00")
	if err != nil {
		t.Fatalf("instante con offset rechazado: %v", err)
	}
	twice, err := NormalizeInstant(once)
	if err != nil {
		t.Fatalf("forma canónica rechazada al normalizar de nuevo: %v", err)
	}
	if once != twice {
		t.Fatalf("normalizar dos veces cambió el instante: %q → %q", once, twice)
	}
	if once != "2026-12-01T10:00:00.500Z" {
		t.Fatalf("normalización inesperada: %q", once)
	}
}

func TestNormalizeInstantRejects(t *testing.T) {
	for _, input := range []string{
		"",                             // vacío
		"   ",                          // sólo espacios
		"2026-12-01",                   // fecha sin hora
		"2026-12-01T10:00:00",          // sin zona horaria
		"2026-12-01 10:00:00Z",         // separador inválido
		"01/12/2026 10:00",             // formato local
		"mañana",                       // sin forma
		"2026-13-01T10:00:00Z",         // mes imposible
		"2026-02-31T10:00:00Z",         // día imposible
		"2026-12-01T10:00:00.000+0200", // offset sin dos puntos
	} {
		got, err := NormalizeInstant(input)
		if err == nil {
			t.Fatalf("%q debe ser rechazado y normalizó a %q", input, got)
		}
		if got != "" {
			t.Fatalf("%q rechazado pero devolvió %q: una falla no devuelve un instante a medias", input, got)
		}
		rejectCode(t, err, CodeInvalidInstant)
	}
}

func TestNormalizeInstantMessageNamesTheExpectedForm(t *testing.T) {
	// The rejection is read by the agent and the panel, so it states the shape to
	// send instead of dumping the parser's error.
	_, err := NormalizeInstant("2026-12-01T10:00:00")
	if err == nil {
		t.Fatal("se esperaba un rechazo")
	}
	if !strings.Contains(err.Error(), "2026-01-31T14:00:00.000Z") {
		t.Fatalf("el rechazo debe mostrar el formato esperado, obtuve %q", err.Error())
	}
}
