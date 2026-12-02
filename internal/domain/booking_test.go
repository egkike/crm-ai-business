package domain

import (
	"strings"
	"testing"
)

// This file pins the RF10 booking entity: the two closed vocabularies (kind,
// state), the window order, the address rule per appointment class, the frozen
// coordinates and the optional context item. The neighbours (slot arithmetic,
// overlap) belong to T2/T3.

// bookingAddress and bookingCoordinates keep the fixtures of this file short and
// identical to the values the schema tests use.
const (
	bookingStarts = "2026-12-01T10:00:00.000Z"
	bookingEnds   = "2026-12-01T11:00:00.000Z"
	bookingAddr   = "Av. Siempreviva 742"
)

// coords is a pointer-pair helper for the optional frozen coordinates.
func coords(lat, lng float64) (*float64, *float64) { return &lat, &lng }

// validBooking is the smallest booking the entity accepts: an in-house service
// with no address, no coordinates and no context item.
func validBooking() Booking {
	return Booking{
		ID:        "00000000-0000-4000-8000-000000000001",
		ClientID:  "00000000-0000-4000-8000-000000000002",
		AccountID: "00000000-0000-4000-8000-000000000003",
		Kind:      KindService,
		StartsAt:  bookingStarts,
		EndsAt:    bookingEnds,
		State:     BookingStateActive,
	}
}

func TestBookingKindVocabulary(t *testing.T) {
	cases := []struct {
		kind  BookingKind
		label string
	}{
		{KindService, "servicio presencial"},
		{KindOnsite, "asistencia a domicilio"},
		{KindDelivery, "delivery (entrega a domicilio)"},
	}
	for _, tc := range cases {
		if !tc.kind.Valid() {
			t.Errorf("%q debe ser una clase válida", tc.kind)
		}
		if got := tc.kind.Label(); got != tc.label {
			t.Errorf("Label() de %q = %q, se esperaba %q", tc.kind, got, tc.label)
		}
	}

	for _, kind := range []BookingKind{"", "visita", "Servicio", "presencial"} {
		if kind.Valid() {
			t.Errorf("%q no debe ser una clase válida", kind)
		}
		// An unknown class has no Spanish label: the caller must never render an
		// invented class name to a client.
		if got := kind.Label(); got != "" {
			t.Errorf("Label() de la clase desconocida %q = %q, se esperaba vacío", kind, got)
		}
	}
}

func TestBookingStateVocabulary(t *testing.T) {
	for _, state := range []BookingState{BookingStateActive, BookingStateCancelled, BookingStateRescheduled} {
		if !state.Valid() {
			t.Errorf("%q debe ser un estado válido", state)
		}
		if state.Label() == "" {
			t.Errorf("Label() de %q no puede ser vacío", state)
		}
	}

	for _, state := range []BookingState{"", "cancelado", "activa ", "reprogramada/cancelada"} {
		if state.Valid() {
			t.Errorf("%q no debe ser un estado válido", state)
		}
		if got := state.Label(); got != "" {
			t.Errorf("Label() del estado desconocido %q = %q, se esperaba vacío", state, got)
		}
	}
}

func TestBookingValidateAccepts(t *testing.T) {
	t.Run("servicio presencial sin dirección", func(t *testing.T) {
		if err := validBooking().Validate(); err != nil {
			t.Fatalf("reserva mínima válida rechazada: %v", err)
		}
	})

	t.Run("domicilio con dirección y coordenadas", func(t *testing.T) {
		booking := validBooking()
		booking.Kind = KindOnsite
		booking.Address = bookingAddr
		booking.Lat, booking.Lng = coords(-34.6, -58.4)
		if err := booking.Validate(); err != nil {
			t.Fatalf("reserva de domicilio válida rechazada: %v", err)
		}
	})

	t.Run("delivery con ítem de contexto y notas", func(t *testing.T) {
		booking := validBooking()
		booking.Kind = KindDelivery
		booking.Address = bookingAddr
		booking.CatalogItemID = "00000000-0000-4000-8000-000000000004"
		booking.Notes = "dejar en portería"
		if err := booking.Validate(); err != nil {
			t.Fatalf("reserva de delivery válida rechazada: %v", err)
		}
	})

	t.Run("estado reprogramada es válido", func(t *testing.T) {
		booking := validBooking()
		booking.State = BookingStateRescheduled
		if err := booking.Validate(); err != nil {
			t.Fatalf("estado reprogramada rechazado: %v", err)
		}
	})
}

func TestBookingValidateKindAndState(t *testing.T) {
	t.Run("clase desconocida", func(t *testing.T) {
		booking := validBooking()
		booking.Kind = "visita"
		rejectCode(t, booking.Validate(), CodeInvalidBookingKind)
	})

	t.Run("clase vacía", func(t *testing.T) {
		booking := validBooking()
		booking.Kind = ""
		rejectCode(t, booking.Validate(), CodeInvalidBookingKind)
	})

	t.Run("estado vacío", func(t *testing.T) {
		booking := validBooking()
		booking.State = ""
		rejectCode(t, booking.Validate(), CodeInvalidBookingState)
	})

	t.Run("estado desconocido", func(t *testing.T) {
		booking := validBooking()
		booking.State = "olvidada"
		rejectCode(t, booking.Validate(), CodeInvalidBookingState)
	})
}

func TestBookingValidateWindow(t *testing.T) {
	t.Run("fin igual al inicio es rechazado", func(t *testing.T) {
		booking := validBooking()
		booking.EndsAt = booking.StartsAt
		rejectCode(t, booking.Validate(), CodeInvalidBookingTime)
	})

	t.Run("fin anterior al inicio es rechazado", func(t *testing.T) {
		booking := validBooking()
		booking.StartsAt, booking.EndsAt = bookingEnds, bookingStarts
		rejectCode(t, booking.Validate(), CodeInvalidBookingTime)
	})

	t.Run("inicio vacío o ilegible es rechazado", func(t *testing.T) {
		for _, value := range []string{"", "2026-12-01", "01/12/2026 10:00", "mañana"} {
			booking := validBooking()
			booking.StartsAt = value
			rejectCode(t, booking.Validate(), CodeInvalidBookingTime)
		}
	})

	t.Run("fin ilegible es rechazado", func(t *testing.T) {
		booking := validBooking()
		booking.EndsAt = "2026-12-01T11:00:00"
		rejectCode(t, booking.Validate(), CodeInvalidBookingTime)
	})

	t.Run("instante fuera de UTC es rechazado (el orden lexicográfico es el cronológico)", func(t *testing.T) {
		booking := validBooking()
		booking.StartsAt = "2026-12-01T10:00:00.000-03:00"
		booking.EndsAt = "2026-12-01T11:00:00.000-03:00"
		rejectCode(t, booking.Validate(), CodeInvalidBookingTime)
	})
}

// TestBookingValidateWindowRequiresCanonicalInstants pins the acceptance rule of
// the window after the T1 review (advisory R3-mixed-instant-precision): the entity
// is a STORED-ROW contract, so it accepts exactly the canonical form (UTC,
// millisecond precision, trailing Z) and rejects every other spelling of the same
// moment. The tolerance lives in NormalizeInstant, at the boundary, where the
// caller's value becomes the text the column will hold.
func TestBookingValidateWindowRequiresCanonicalInstants(t *testing.T) {
	// Each value names the canonical noon as a different text, so the rejection can
	// only be about the shape and never about the moment.
	nonCanonical := []struct {
		name  string
		value string
	}{
		{"sin fracción", "2026-12-01T10:00:00Z"},
		{"fracción de un dígito", "2026-12-01T10:00:00.5Z"},
		{"fracción de seis dígitos", "2026-12-01T10:00:00.500000Z"},
		{"offset, aunque el instante sea UTC", "2026-12-01T12:00:00.000+02:00"},
		{"offset negativo", "2026-12-01T07:00:00.000-03:00"},
	}

	for _, tc := range nonCanonical {
		t.Run("inicio "+tc.name+" es rechazado", func(t *testing.T) {
			booking := validBooking()
			booking.StartsAt = tc.value
			rejectCode(t, booking.Validate(), CodeInvalidBookingTime)
		})

		t.Run("fin "+tc.name+" es rechazado", func(t *testing.T) {
			booking := validBooking()
			// The start is canonical and earlier, so only the SHAPE of the end can
			// trigger the rejection (never the order of the window).
			booking.StartsAt = "2026-12-01T09:00:00.000Z"
			booking.EndsAt = tc.value
			rejectCode(t, booking.Validate(), CodeInvalidBookingTime)
		})
	}

	t.Run("la forma canónica con milisegundos es aceptada", func(t *testing.T) {
		booking := validBooking()
		booking.StartsAt = "2026-12-01T10:00:00.500Z"
		booking.EndsAt = "2026-12-01T11:00:00.000Z"
		if err := booking.Validate(); err != nil {
			t.Fatalf("una ventana canónica fue rechazada: %v", err)
		}
	})

	t.Run("el rechazo muestra la forma esperada", func(t *testing.T) {
		booking := validBooking()
		booking.StartsAt = "2026-12-01T10:00:00.5Z"
		err := booking.Validate()
		if err == nil || !strings.Contains(err.Error(), "2026-01-31T14:00:00.000Z") {
			t.Fatalf("el rechazo debe mostrar el formato canónico esperado, obtuve %v", err)
		}
	})
}

func TestBookingValidateAddress(t *testing.T) {
	t.Run("domicilio sin dirección es rechazado", func(t *testing.T) {
		booking := validBooking()
		booking.Kind = KindOnsite
		rejectCode(t, booking.Validate(), CodeInvalidBookingAddress)
	})

	t.Run("delivery con dirección en blanco es rechazado", func(t *testing.T) {
		booking := validBooking()
		booking.Kind = KindDelivery
		booking.Address = "   "
		rejectCode(t, booking.Validate(), CodeInvalidBookingAddress)
	})

	t.Run("servicio con dirección es rechazado", func(t *testing.T) {
		booking := validBooking()
		booking.Address = bookingAddr
		rejectCode(t, booking.Validate(), CodeInvalidBookingAddress)
	})

	t.Run("servicio con dirección en blanco es rechazado (no es una dirección ausente)", func(t *testing.T) {
		booking := validBooking()
		booking.Address = "  "
		rejectCode(t, booking.Validate(), CodeInvalidBookingAddress)
	})

	t.Run("el mensaje de la dirección nombra la clase", func(t *testing.T) {
		booking := validBooking()
		booking.Kind = KindDelivery
		err := booking.Validate()
		if err == nil || !strings.Contains(err.Error(), KindDelivery.Label()) {
			t.Fatalf("el rechazo debe nombrar la clase %q, obtuve %v", KindDelivery.Label(), err)
		}
	})
}

func TestBookingValidateCoordinates(t *testing.T) {
	t.Run("latitud sin longitud es rechazada", func(t *testing.T) {
		booking := validBooking()
		booking.Kind = KindOnsite
		booking.Address = bookingAddr
		lat, _ := coords(-34.6, -58.4)
		booking.Lat = lat
		rejectCode(t, booking.Validate(), CodeInvalidBookingCoordinates)
	})

	t.Run("longitud sin latitud es rechazada", func(t *testing.T) {
		booking := validBooking()
		booking.Kind = KindOnsite
		booking.Address = bookingAddr
		_, lng := coords(-34.6, -58.4)
		booking.Lng = lng
		rejectCode(t, booking.Validate(), CodeInvalidBookingCoordinates)
	})

	t.Run("coordenadas sin dirección son rechazadas", func(t *testing.T) {
		booking := validBooking()
		booking.Lat, booking.Lng = coords(-34.6, -58.4)
		rejectCode(t, booking.Validate(), CodeInvalidBookingCoordinates)
	})

	t.Run("coordenadas fuera de rango son rechazadas", func(t *testing.T) {
		cases := []struct{ lat, lng float64 }{
			{91, -58.4},
			{-91, -58.4},
			{-34.6, 181},
			{-34.6, -181},
		}
		for _, tc := range cases {
			booking := validBooking()
			booking.Kind = KindOnsite
			booking.Address = bookingAddr
			booking.Lat, booking.Lng = coords(tc.lat, tc.lng)
			rejectCode(t, booking.Validate(), CodeInvalidBookingCoordinates)
		}
	})

	t.Run("los límites del rango son válidos", func(t *testing.T) {
		for _, pair := range [][2]float64{{90, 180}, {-90, -180}, {0, 0}} {
			booking := validBooking()
			booking.Kind = KindOnsite
			booking.Address = bookingAddr
			booking.Lat, booking.Lng = coords(pair[0], pair[1])
			if err := booking.Validate(); err != nil {
				t.Fatalf("coordenadas %v rechazadas: %v", pair, err)
			}
		}
	})
}

func TestBookingValidateReferences(t *testing.T) {
	t.Run("cliente vacío es rechazado", func(t *testing.T) {
		booking := validBooking()
		booking.ClientID = "   "
		rejectCode(t, booking.Validate(), CodeInvalidBookingReference)
	})

	t.Run("staff vacío es rechazado", func(t *testing.T) {
		booking := validBooking()
		booking.AccountID = ""
		rejectCode(t, booking.Validate(), CodeInvalidBookingReference)
	})

	t.Run("ítem de contexto en blanco es rechazado", func(t *testing.T) {
		booking := validBooking()
		booking.CatalogItemID = "  "
		rejectCode(t, booking.Validate(), CodeInvalidBookingReference)
	})

	t.Run("ítem de contexto es opcional", func(t *testing.T) {
		booking := validBooking()
		booking.CatalogItemID = ""
		if err := booking.Validate(); err != nil {
			t.Fatalf("un servicio sin ítem de contexto no debe rechazarse: %v", err)
		}
	})
}
