package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application half of the business profile (RF16: "perfil del negocio y canales";
// T6 S5): the read the settings screen renders and the three section writes.
//
// The tests go through the use case over a double, so "a rejected section wrote nothing" is an
// observable fact (writes == 0) instead of an inference, and the section the use case would store is
// read verbatim — trimmed, folded and with its map built.
//
// The rules pinned here are the use case's own: who reads and who writes, the required name, the
// shapes it can prove (email, links, coordinates, the threshold), the pair rule of the coordinates
// and the fail-closed answer of the two sections that cannot create the row.

// fakeBusinessProfile is the domain.BusinessProfileStore double: the row it holds, what it was asked
// to write, and the failures a test scripts.
type fakeBusinessProfile struct {
	profile    domain.BusinessProfile
	found      bool
	readErr    error
	writeErr   error
	reads      int
	identities []domain.BusinessIdentity
	addresses  []domain.BusinessAddress
	loyalties  []domain.BusinessLoyalty
}

func (f *fakeBusinessProfile) LoadBusinessProfile(context.Context) (domain.BusinessProfile, bool, error) {
	f.reads++
	if f.readErr != nil {
		return domain.BusinessProfile{}, false, f.readErr
	}
	return f.profile, f.found, nil
}

func (f *fakeBusinessProfile) SaveBusinessIdentity(_ context.Context, identity domain.BusinessIdentity) error {
	f.identities = append(f.identities, identity)
	if f.writeErr != nil {
		return f.writeErr
	}
	f.profile = domain.BusinessProfile{
		Name:           identity.Name,
		Description:    identity.Description,
		Phone:          identity.Phone,
		Email:          identity.Email,
		WebsiteURL:     identity.WebsiteURL,
		OnlineStoreURL: identity.OnlineStoreURL,
		SocialLinks:    identity.SocialLinks,
		Address:        f.profile.Address,
		Lat:            f.profile.Lat,
		Lng:            f.profile.Lng,
		MapsURL:        f.profile.MapsURL,
		InactivityDays: f.profile.InactivityDays,
	}
	f.found = true
	return nil
}

func (f *fakeBusinessProfile) UpdateBusinessAddress(_ context.Context, address domain.BusinessAddress) (bool, error) {
	f.addresses = append(f.addresses, address)
	if f.writeErr != nil {
		return false, f.writeErr
	}
	if !f.found {
		return false, nil
	}
	f.profile.Address, f.profile.Lat, f.profile.Lng, f.profile.MapsURL =
		address.Address, address.Lat, address.Lng, address.MapsURL
	return true, nil
}

func (f *fakeBusinessProfile) UpdateBusinessLoyalty(_ context.Context, loyalty domain.BusinessLoyalty) (bool, error) {
	f.loyalties = append(f.loyalties, loyalty)
	if f.writeErr != nil {
		return false, f.writeErr
	}
	if !f.found {
		return false, nil
	}
	f.profile.InactivityDays = loyalty.InactivityDays
	f.profile.LeadFollowupDays = loyalty.LeadFollowupDays
	return true, nil
}

// fakeBookingProfiles is the domain.BookingProfileStore double: the class durations it holds, the
// writes it received (so "nothing was written" is an observable fact) and the failures a test
// scripts. SaveKindMinutes overwrites only the classes present, exactly as the port promises.
type fakeBookingProfiles struct {
	minutes  map[domain.BookingKind]int
	reads    int
	writes   []map[domain.BookingKind]int
	readErr  error
	writeErr error
}

func (f *fakeBookingProfiles) LoadKindMinutes(context.Context) (map[domain.BookingKind]int, error) {
	f.reads++
	if f.readErr != nil {
		return nil, f.readErr
	}
	copied := make(map[domain.BookingKind]int, len(f.minutes))
	for kind, minutes := range f.minutes {
		copied[kind] = minutes
	}
	return copied, nil
}

func (f *fakeBookingProfiles) SaveKindMinutes(_ context.Context, kindMinutes map[domain.BookingKind]int) error {
	copied := make(map[domain.BookingKind]int, len(kindMinutes))
	for kind, minutes := range kindMinutes {
		copied[kind] = minutes
	}
	f.writes = append(f.writes, copied)
	if f.writeErr != nil {
		return f.writeErr
	}
	if f.minutes == nil {
		f.minutes = map[domain.BookingKind]int{}
	}
	for kind, minutes := range kindMinutes {
		f.minutes[kind] = minutes
	}
	return nil
}

// profileFixture is the use case over the double, plus the double itself.
func profileFixture(t *testing.T) (*usecase.BusinessProfileAdmin, *fakeBusinessProfile) {
	t.Helper()
	admin, store, _ := profileFixtureWithDurations(t)
	return admin, store
}

// profileFixtureWithDurations is the same fixture exposing the BookingProfileStore double.
func profileFixtureWithDurations(t *testing.T) (*usecase.BusinessProfileAdmin, *fakeBusinessProfile, *fakeBookingProfiles) {
	t.Helper()
	store := &fakeBusinessProfile{}
	durations := &fakeBookingProfiles{}
	admin, err := usecase.NewBusinessProfileAdmin(store, durations)
	if err != nil {
		t.Fatalf("NewBusinessProfileAdmin() error inesperado: %v", err)
	}
	return admin, store, durations
}

// TestNewBusinessProfileAdminRequiresItsPorts pins the fail-closed construction rule: neither the
// profile store nor the class-duration store may be missing.
func TestNewBusinessProfileAdminRequiresItsPorts(t *testing.T) {
	if _, err := usecase.NewBusinessProfileAdmin(nil, &fakeBookingProfiles{}); err == nil {
		t.Fatal("NewBusinessProfileAdmin(nil, duraciones) = nil error, se espera el rechazo fail-closed")
	}
	if _, err := usecase.NewBusinessProfileAdmin(&fakeBusinessProfile{}, nil); err == nil {
		t.Fatal("NewBusinessProfileAdmin(perfil, nil) = nil error, se espera el rechazo fail-closed")
	}
}

// configuredProfile is the profile of the suite: the business's public face, with its two loyalty
// thresholds, one social link and a pair of coordinates.
func configuredProfile() domain.BusinessProfile {
	lat, lng := -34.6037, -58.3816
	days, followUp := 30, 7
	return domain.BusinessProfile{
		Name:             "Taller Kike",
		Description:      "Reparación de bicicletas.",
		Phone:            "+54 11 5555-1234",
		Email:            "hola@taller.example",
		WebsiteURL:       "https://taller.example",
		OnlineStoreURL:   "https://tienda.example",
		SocialLinks:      map[string]string{"instagram": "https://instagram.com/taller"},
		Address:          "Av. Siempre Viva 742",
		Lat:              &lat,
		Lng:              &lng,
		MapsURL:          "https://maps.example/taller",
		InactivityDays:   &days,
		LeadFollowupDays: &followUp,
	}
}

// floatPointerValue is a coordinate of a fixture.
func floatPointerValue(coordinate float64) *float64 { return &coordinate }

// --- the read -------------------------------------------------------------

// TestBusinessProfileReadAnswersTheStoredProfile pins the read: the Owner and the Admin see the
// stored row — identity, links ordered by network, address, coordinates and threshold — and a staff
// member or a client is refused with the role's sentence and no store call.
func TestBusinessProfileReadAnswersTheStoredProfile(t *testing.T) {
	for _, caller := range []auth.Caller{adminOwner(), adminAdmin()} {
		t.Run(string(caller.Role), func(t *testing.T) {
			admin, store := profileFixture(t)
			store.profile = configuredProfile()
			store.found = true
			store.profile.SocialLinks = map[string]string{
				"instagram": "https://instagram.com/taller",
				"facebook":  "https://facebook.com/taller",
			}

			record, err := admin.Read(context.Background(), caller)
			if err != nil {
				t.Fatalf("Read() como %s = %v, se esperaba el perfil", caller.Role, err)
			}
			if store.reads != 1 {
				t.Fatalf("lecturas del almacén = %d, se espera una", store.reads)
			}
			if !record.Configured {
				t.Fatal("el perfil configurado se contestó como no configurado")
			}
			if record.Name != "Taller Kike" || record.Email != "hola@taller.example" {
				t.Fatalf("identidad = %q / %q, se esperaba la guardada", record.Name, record.Email)
			}
			if record.Lat == nil || record.Lng == nil || *record.Lat != -34.6037 {
				t.Fatalf("coordenadas = %v / %v, se esperaba el par guardado", record.Lat, record.Lng)
			}
			if record.InactivityDays == nil || *record.InactivityDays != 30 {
				t.Fatalf("umbral = %v, se esperaba 30", record.InactivityDays)
			}
			if record.LeadFollowupDays == nil || *record.LeadFollowupDays != 7 {
				t.Fatalf("umbral de seguimiento = %v, se esperaba 7", record.LeadFollowupDays)
			}
			if len(record.Links) != 2 || record.Links[0].Network != "facebook" || record.Links[1].Network != "instagram" {
				t.Fatalf("enlaces = %+v, se esperaban los dos ordenados por red", record.Links)
			}
		})
	}
}

// TestBusinessProfileReadOfAnUnconfiguredInstallation pins the honest answer of a missing row: not
// configured, every field empty, an empty (not nil) link list — and no error, because a business
// that has not configured its profile is a state, not a failure.
func TestBusinessProfileReadOfAnUnconfiguredInstallation(t *testing.T) {
	admin, store := profileFixture(t)

	record, err := admin.Read(context.Background(), adminOwner())
	if err != nil {
		t.Fatalf("Read() sin fila = %v, se esperaba la respuesta vacía", err)
	}
	if record.Configured {
		t.Fatal("una instalación sin perfil se contestó como configurada")
	}
	if record.Name != "" || record.InactivityDays != nil || record.LeadFollowupDays != nil || record.Links == nil {
		t.Fatalf("registro vacío = %+v, se esperaba todo vacío y la lista no nula", record)
	}
	if store.reads != 1 {
		t.Fatalf("lecturas = %d, se espera una", store.reads)
	}
}

// TestBusinessProfileReadRefusesEveryRoleBelowAdmin pins the read rule: the profile is the business
// settings surface (Owner and Admin), so a staff member and a client are refused in the use case's
// own sentence and the store is never read.
func TestBusinessProfileReadRefusesEveryRoleBelowAdmin(t *testing.T) {
	for _, caller := range []auth.Caller{
		adminStaffCaller(),
		ticketCaller(clientA, auth.RoleClient),
		{ID: adminOwnerID, Role: auth.Role("fantasma")},
	} {
		t.Run(string(caller.Role), func(t *testing.T) {
			admin, store := profileFixture(t)
			store.profile, store.found = configuredProfile(), true

			_, err := admin.Read(context.Background(), caller)

			assertSemanticCode(t, err, usecase.CodeRoleNotAllowed)
			if store.reads != 0 {
				t.Fatalf("lecturas = %d, se esperaba ninguna: el rol no llega a la base", store.reads)
			}
		})
	}
}

// --- the per-class durations (RF10) ---------------------------------------

// TestBusinessProfileReadKindMinutesAnswersTheConfiguredClasses pins the read the catalog screen
// pre-fills: the Owner and the Admin see each class's stored minutes, a class the business never
// configured answers nil (the column's NULL) and not zero.
func TestBusinessProfileReadKindMinutesAnswersTheConfiguredClasses(t *testing.T) {
	for _, caller := range []auth.Caller{adminOwner(), adminAdmin()} {
		t.Run(string(caller.Role), func(t *testing.T) {
			admin, _, durations := profileFixtureWithDurations(t)
			durations.minutes = map[domain.BookingKind]int{
				domain.KindService:  30,
				domain.KindDelivery: 45,
			}

			record, err := admin.ReadKindMinutes(context.Background(), caller)
			if err != nil {
				t.Fatalf("ReadKindMinutes() como %s = %v, se esperaba la lectura", caller.Role, err)
			}
			if record.ServiceMin == nil || *record.ServiceMin != 30 {
				t.Fatalf("service_min = %v, se esperaba 30", record.ServiceMin)
			}
			if record.OnsiteMin != nil {
				t.Fatalf("onsite_min = %v, se esperaba nil para una clase no configurada", *record.OnsiteMin)
			}
			if record.DeliveryMin == nil || *record.DeliveryMin != 45 {
				t.Fatalf("delivery_min = %v, se esperaba 45", record.DeliveryMin)
			}
			if durations.reads != 1 {
				t.Fatalf("lecturas del puerto = %d, se espera una", durations.reads)
			}
		})
	}
}

// TestBusinessProfileReadKindMinutesRefusesRolesBelowAdmin pins the read rule on this section too:
// a staff member and a client read nothing from the store.
func TestBusinessProfileReadKindMinutesRefusesRolesBelowAdmin(t *testing.T) {
	for _, caller := range []auth.Caller{adminStaffCaller(), ticketCaller(clientA, auth.RoleClient)} {
		t.Run(string(caller.Role), func(t *testing.T) {
			admin, _, durations := profileFixtureWithDurations(t)
			durations.minutes = map[domain.BookingKind]int{domain.KindService: 30}

			_, err := admin.ReadKindMinutes(context.Background(), caller)

			assertSemanticCode(t, err, usecase.CodeRoleNotAllowed)
			if durations.reads != 0 {
				t.Fatalf("lecturas del puerto = %d, se esperaba ninguna", durations.reads)
			}
		})
	}
}

// TestBusinessProfileSaveKindMinutesWritesTheDeclaredClassesAndLeavesTheRest pins the section's
// accept path and the port's contract: an empty form field arrives as nil and its class is ABSENT
// from the map, so SaveKindMinutes leaves the stored duration of that class untouched, while a
// declared class is written verbatim.
func TestBusinessProfileSaveKindMinutesWritesTheDeclaredClassesAndLeavesTheRest(t *testing.T) {
	admin, store, durations := profileFixtureWithDurations(t)
	store.profile, store.found = configuredProfile(), true
	durations.minutes = map[domain.BookingKind]int{
		domain.KindService: 30,
		domain.KindOnsite:  60,
	}

	err := admin.SaveKindMinutes(context.Background(), adminOwner(), dto.BookingKindMinutesInput{
		ServiceMin:  intPointer(45),
		DeliveryMin: intPointer(20),
	})
	if err != nil {
		t.Fatalf("SaveKindMinutes() = %v, se esperaba el guardado", err)
	}
	if len(durations.writes) != 1 {
		t.Fatalf("escrituras = %d, se esperaba una", len(durations.writes))
	}
	written := durations.writes[0]
	if len(written) != 2 || written[domain.KindService] != 45 || written[domain.KindDelivery] != 20 {
		t.Fatalf("mapa escrito = %v, se esperaban sólo servicio 45 y delivery 20", written)
	}
	if _, present := written[domain.KindOnsite]; present {
		t.Fatal("la clase ausente viajó al puerto: SaveKindMinutes debe dejarla intacta")
	}
	if durations.minutes[domain.KindOnsite] != 60 {
		t.Fatalf("onsite_min = %d, se esperaba 60 (la clase no declarada queda como está)", durations.minutes[domain.KindOnsite])
	}

	record, err := admin.ReadKindMinutes(context.Background(), adminOwner())
	if err != nil {
		t.Fatalf("ReadKindMinutes() tras guardar = %v", err)
	}
	if record.ServiceMin == nil || *record.ServiceMin != 45 || record.DeliveryMin == nil || *record.DeliveryMin != 20 {
		t.Fatalf("lectura tras guardar = %+v, se esperaban las duraciones escritas", record)
	}
	if record.OnsiteMin == nil || *record.OnsiteMin != 60 {
		t.Fatalf("onsite_min tras guardar = %v, se esperaba 60 intacto", record.OnsiteMin)
	}
}

// TestBusinessProfileSaveKindMinutesWritesNothingWhenEveryFieldIsEmpty pins the empty submission:
// no class is declared, so the port is not asked to write anything.
func TestBusinessProfileSaveKindMinutesWritesNothingWhenEveryFieldIsEmpty(t *testing.T) {
	admin, store, durations := profileFixtureWithDurations(t)
	store.profile, store.found = configuredProfile(), true
	durations.minutes = map[domain.BookingKind]int{domain.KindService: 30}

	if err := admin.SaveKindMinutes(context.Background(), adminOwner(), dto.BookingKindMinutesInput{}); err != nil {
		t.Fatalf("SaveKindMinutes(vacío) = %v, se esperaba aceptado", err)
	}
	if len(durations.writes) != 0 {
		t.Fatalf("escrituras = %v, un envío sin clases no escribe nada", durations.writes)
	}
	if durations.minutes[domain.KindService] != 30 {
		t.Fatalf("service_min = %d, se esperaba 30 intacto", durations.minutes[domain.KindService])
	}
}

// TestBusinessProfileSaveKindMinutesRefusesDurationsOutsideTheRange pins the 1..1440 rule of the
// durations, with the Spanish sentence that names the class and NOTHING written.
func TestBusinessProfileSaveKindMinutesRefusesDurationsOutsideTheRange(t *testing.T) {
	cases := []struct {
		name  string
		input dto.BookingKindMinutesInput
		want  string
	}{
		{
			name:  "servicio en cero",
			input: dto.BookingKindMinutesInput{ServiceMin: intPointer(0)},
			want:  "la duración de la clase servicio presencial tiene que ser mayor que cero minutos.",
		},
		{
			name:  "domicilio negativo",
			input: dto.BookingKindMinutesInput{OnsiteMin: intPointer(-5)},
			want:  "la duración de la clase asistencia a domicilio tiene que ser mayor que cero minutos.",
		},
		{
			name:  "delivery sobre un día",
			input: dto.BookingKindMinutesInput{DeliveryMin: intPointer(1441)},
			want:  "la duración de la clase delivery (entrega a domicilio) no puede superar los 1440 minutos (un día).",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			admin, store, durations := profileFixtureWithDurations(t)
			store.profile, store.found = configuredProfile(), true
			durations.minutes = map[domain.BookingKind]int{domain.KindService: 30}

			err := admin.SaveKindMinutes(context.Background(), adminOwner(), tc.input)

			assertSemanticCode(t, err, usecase.CodeInvalidBusinessProfile)
			if got := err.Error(); !strings.Contains(got, tc.want) {
				t.Fatalf("sentencia = %q, se esperaba que contenga %q", got, tc.want)
			}
			if len(durations.writes) != 0 {
				t.Fatalf("escrituras = %v, un valor rechazado no escribe nada", durations.writes)
			}
			if durations.minutes[domain.KindService] != 30 {
				t.Fatalf("service_min = %d, se esperaba 30 intacto", durations.minutes[domain.KindService])
			}
		})
	}
}

// TestBusinessProfileSaveKindMinutesRefusesEveryRoleButTheOwner pins the write rule on this section:
// the Admin reads it, only the Owner writes it.
func TestBusinessProfileSaveKindMinutesRefusesEveryRoleButTheOwner(t *testing.T) {
	for _, caller := range []auth.Caller{adminAdmin(), adminStaffCaller(), ticketCaller(clientA, auth.RoleClient)} {
		t.Run(string(caller.Role), func(t *testing.T) {
			admin, store, durations := profileFixtureWithDurations(t)
			store.profile, store.found = configuredProfile(), true

			err := admin.SaveKindMinutes(context.Background(), caller, dto.BookingKindMinutesInput{ServiceMin: intPointer(30)})

			assertSemantic(t, err, usecase.CodeRoleNotAllowed,
				"solo el Owner puede configurar el perfil del negocio.")
			if len(durations.writes) != 0 {
				t.Fatalf("escrituras = %v, se esperaba ninguna", durations.writes)
			}
		})
	}
}

// TestBusinessProfileSaveKindMinutesFailsClosedWithoutTheRow pins the section that needs the profile
// row: an installation without one answers the configure-the-data-section sentence and writes nothing.
func TestBusinessProfileSaveKindMinutesFailsClosedWithoutTheRow(t *testing.T) {
	admin, _, durations := profileFixtureWithDurations(t)

	err := admin.SaveKindMinutes(context.Background(), adminOwner(), dto.BookingKindMinutesInput{ServiceMin: intPointer(30)})

	assertSemanticCode(t, err, usecase.CodeBusinessProfileNotConfigured)
	if len(durations.writes) != 0 {
		t.Fatalf("escrituras = %v, se esperaba ninguna", durations.writes)
	}
}

// TestBusinessProfileKindMinutesStoreFailuresAreNotBusinessAnswers pins the layer boundary on the
// durations section: a broken BookingProfileStore is wrapped as an internal error, never as a sentence.
func TestBusinessProfileKindMinutesStoreFailuresAreNotBusinessAnswers(t *testing.T) {
	broken := errors.New("disco lleno")

	t.Run("lectura", func(t *testing.T) {
		admin, _, durations := profileFixtureWithDurations(t)
		durations.readErr = broken

		_, err := admin.ReadKindMinutes(context.Background(), adminOwner())

		assertProfileStoreFailure(t, err, broken)
	})

	t.Run("escritura", func(t *testing.T) {
		admin, store, durations := profileFixtureWithDurations(t)
		store.profile, store.found = configuredProfile(), true
		durations.writeErr = broken

		err := admin.SaveKindMinutes(context.Background(), adminOwner(), dto.BookingKindMinutesInput{ServiceMin: intPointer(30)})

		assertProfileStoreFailure(t, err, broken)
	})
}

// --- the identity section -------------------------------------------------

// TestBusinessProfileSaveIdentityWritesTheNormalizedSection pins the accept path of the biggest
// section: the texts are trimmed, the network keys are folded and the map is built, and the record
// answered is the one re-read from the store.
func TestBusinessProfileSaveIdentityWritesTheNormalizedSection(t *testing.T) {
	admin, store := profileFixture(t)

	record, err := admin.SaveIdentity(context.Background(), adminOwner(), dto.BusinessIdentityInput{
		Name:           "  Taller Kike  ",
		Description:    "  Reparación de bicicletas.  ",
		Phone:          "+54 11 5555-1234",
		Email:          "hola@taller.example",
		WebsiteURL:     "https://taller.example",
		OnlineStoreURL: "https://tienda.example",
		Links: []dto.BusinessLinkInput{
			{Network: "Instagram", URL: " https://instagram.com/taller "},
			// La fila vacía que el formulario siempre renderiza no es un enlace.
			{Network: "   ", URL: ""},
			{Network: "facebook", URL: "https://facebook.com/taller"},
		},
	})
	if err != nil {
		t.Fatalf("SaveIdentity() = %v, se esperaba el guardado", err)
	}

	if len(store.identities) != 1 {
		t.Fatalf("escrituras = %d, se esperaba exactamente una", len(store.identities))
	}
	stored := store.identities[0]
	if stored.Name != "Taller Kike" || stored.Description != "Reparación de bicicletas." {
		t.Fatalf("los textos no se recortaron: %+v", stored)
	}
	if len(stored.SocialLinks) != 2 {
		t.Fatalf("enlaces = %+v, se esperaban dos (la fila vacía se descarta)", stored.SocialLinks)
	}
	if stored.SocialLinks["instagram"] != "https://instagram.com/taller" {
		t.Fatalf("la red se guardó como %q, se esperaba la clave en minúsculas y el enlace recortado",
			stored.SocialLinks["instagram"])
	}
	if !record.Configured || record.Name != "Taller Kike" {
		t.Fatalf("el registro contestado = %+v, se esperaba el releído", record)
	}
}

// TestBusinessProfileSaveIdentityRefusesWhatItCanProve pins the rejections of the identity section:
// each one names its field, carries the invalid code and writes NOTHING — the store records no
// write, so "the rejected section left the row alone" is an observed fact.
func TestBusinessProfileSaveIdentityRefusesWhatItCanProve(t *testing.T) {
	longText := strings.Repeat("a", 2001)

	cases := []struct {
		name  string
		input dto.BusinessIdentityInput
		want  string
	}{
		{
			name:  "nombre vacío",
			input: dto.BusinessIdentityInput{Name: "   "},
			want:  "el nombre del negocio es obligatorio.",
		},
		{
			name:  "nombre demasiado largo",
			input: dto.BusinessIdentityInput{Name: strings.Repeat("n", 121)},
			want:  "el nombre del negocio no puede superar los 120 caracteres.",
		},
		{
			name:  "descripción demasiado larga",
			input: dto.BusinessIdentityInput{Name: "Taller", Description: longText},
			want:  "la descripción del negocio no puede superar los 2000 caracteres.",
		},
		{
			name:  "email con espacios",
			input: dto.BusinessIdentityInput{Name: "Taller", Email: "hola taller@example.com"},
			want:  "el email del negocio no puede tener espacios.",
		},
		{
			name:  "email con dos arrobas",
			input: dto.BusinessIdentityInput{Name: "Taller", Email: "hola@@example.com"},
			want:  "el email del negocio no es válido: escribí una dirección con una sola arroba.",
		},
		{
			name:  "email sin parte local",
			input: dto.BusinessIdentityInput{Name: "Taller", Email: "@example.com"},
			want:  "el email del negocio no es válido: faltan la parte anterior o la posterior a la arroba.",
		},
		{
			name:  "sitio web sin esquema",
			input: dto.BusinessIdentityInput{Name: "Taller", WebsiteURL: "taller.example"},
			want:  "el sitio web del negocio tiene que ser un enlace completo, con http:// o https://.",
		},
		{
			name:  "tienda online con esquema que no es web",
			input: dto.BusinessIdentityInput{Name: "Taller", OnlineStoreURL: "ftp://tienda.example"},
			want:  "la tienda online del negocio tiene que ser un enlace completo, con http:// o https://.",
		},
		{
			name: "red sin nombre",
			input: dto.BusinessIdentityInput{Name: "Taller", Links: []dto.BusinessLinkInput{
				{URL: "https://instagram.com/taller"},
			}},
			want: "cada red social necesita su nombre y su enlace: completá el nombre de la red.",
		},
		{
			name: "red sin enlace",
			input: dto.BusinessIdentityInput{Name: "Taller", Links: []dto.BusinessLinkInput{
				{Network: "instagram"},
			}},
			want: "cada red social necesita su nombre y su enlace: completá el enlace de la red.",
		},
		{
			name: "red con caracteres fuera del vocabulario",
			input: dto.BusinessIdentityInput{Name: "Taller", Links: []dto.BusinessLinkInput{
				{Network: "insta gram", URL: "https://instagram.com/taller"},
			}},
			want: "el nombre de la red social solo puede tener letras, números, guiones y guiones bajos.",
		},
		{
			name: "la misma red dos veces",
			input: dto.BusinessIdentityInput{Name: "Taller", Links: []dto.BusinessLinkInput{
				{Network: "instagram", URL: "https://instagram.com/taller"},
				{Network: "Instagram", URL: "https://instagram.com/otro"},
			}},
			want: "la red social 'instagram' está repetida: dejá una sola fila por red.",
		},
		{
			name: "enlace de red que no es un enlace",
			input: dto.BusinessIdentityInput{Name: "Taller", Links: []dto.BusinessLinkInput{
				{Network: "instagram", URL: "instagram.com/taller"},
			}},
			want: "el enlace de la red social tiene que ser un enlace completo, con http:// o https://.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			admin, store := profileFixture(t)
			store.profile, store.found = configuredProfile(), true

			_, err := admin.SaveIdentity(context.Background(), adminOwner(), tc.input)

			assertSemanticCode(t, err, usecase.CodeInvalidBusinessProfile)
			if got := err.Error(); !strings.Contains(got, tc.want) {
				t.Fatalf("sentencia = %q, se esperaba que contenga %q", got, tc.want)
			}
			if len(store.identities) != 0 {
				t.Fatalf("escrituras = %d, se esperaba ninguna: una sección rechazada no escribe", len(store.identities))
			}
		})
	}
}

// TestBusinessProfileSaveIdentityRefusesMalformedURLShapes pins the URL rule of the profile: a
// published link is quoted to a client who is expected to open it, so the raw text cannot carry
// whitespace or control characters and the host must be a real one (DNS labels or an IP).
// url.Parse alone tolerates a space in the PATH and hosts that are not hosts at all; each of
// those used to pass and reach the business_profile row.
func TestBusinessProfileSaveIdentityRefusesMalformedURLShapes(t *testing.T) {
	cases := []struct {
		name string
		url  string
		want string
	}{
		{
			name: "espacio en el path",
			url:  "https://taller.example/mi taller",
			want: "el sitio web del negocio tiene que ser un enlace completo, con http:// o https://.",
		},
		{
			name: "espacio en el host",
			url:  "https://taller .example",
			want: "el sitio web del negocio tiene que ser un enlace completo, con http:// o https://.",
		},
		{
			name: "carácter de control en el enlace",
			url:  "https://taller.example/mi\ttaller",
			want: "el sitio web del negocio tiene que ser un enlace completo, con http:// o https://.",
		},
		{
			name: "host con etiqueta que empieza con guion",
			url:  "https://-taller.example",
			want: "el sitio web del negocio tiene que ser un enlace completo, con http:// o https://.",
		},
		{
			name: "host con guion bajo",
			url:  "https://taller_example.com",
			want: "el sitio web del negocio tiene que ser un enlace completo, con http:// o https://.",
		},
		{
			name: "host con etiqueta vacía",
			url:  "https://taller..example",
			want: "el sitio web del negocio tiene que ser un enlace completo, con http:// o https://.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			admin, store := profileFixture(t)
			store.profile, store.found = configuredProfile(), true

			_, err := admin.SaveIdentity(context.Background(), adminOwner(), dto.BusinessIdentityInput{
				Name:       "Taller",
				WebsiteURL: tc.url,
			})

			assertSemanticCode(t, err, usecase.CodeInvalidBusinessProfile)
			if got := err.Error(); !strings.Contains(got, tc.want) {
				t.Fatalf("sentencia = %q, se esperaba que contenga %q", got, tc.want)
			}
			if len(store.identities) != 0 {
				t.Fatalf("escrituras = %d, se esperaba ninguna: un enlace rechazado no escribe", len(store.identities))
			}
		})
	}
}

// TestBusinessProfileSaveIdentityAcceptsTheValidLinkShapes pins the other half of the URL rule: the
// forms a real business publishes keep being accepted — a bare domain, a path with query, an IPv4
// with port and a bracketed IPv6.
func TestBusinessProfileSaveIdentityAcceptsTheValidLinkShapes(t *testing.T) {
	for _, link := range []string{
		"https://taller.example",
		"http://taller.example/tienda?categoria=cortes#inicio",
		"https://192.168.1.10:8080/reservas",
		"https://[::1]:8080/reservas",
		"https://instagram.com/taller",
	} {
		t.Run(link, func(t *testing.T) {
			admin, store := profileFixture(t)
			store.profile, store.found = configuredProfile(), true

			_, err := admin.SaveIdentity(context.Background(), adminOwner(), dto.BusinessIdentityInput{
				Name:       "Taller",
				WebsiteURL: link,
			})
			if err != nil {
				t.Fatalf("SaveIdentity(%q) = %v, se esperaba el enlace aceptado", link, err)
			}
			if len(store.identities) != 1 || store.identities[0].WebsiteURL != link {
				t.Fatalf("escrituras = %+v, se esperaba el enlace guardado verbatim", store.identities)
			}
		})
	}
}

// TestBusinessProfileSaveIdentityRefusesAnAdmin pins PRD §4.1's matrix: the Admin operates the
// business (merges, accounts, reports) and the profile is the Owner's row, so an admin submission
// reads the use case's sentence and writes nothing.
func TestBusinessProfileSaveIdentityRefusesAnAdmin(t *testing.T) {
	for _, caller := range []auth.Caller{adminAdmin(), adminStaffCaller(), ticketCaller(clientA, auth.RoleClient)} {
		t.Run(string(caller.Role), func(t *testing.T) {
			admin, store := profileFixture(t)
			store.profile, store.found = configuredProfile(), true

			_, err := admin.SaveIdentity(context.Background(), caller, dto.BusinessIdentityInput{Name: "Otro"})

			assertSemanticCode(t, err, usecase.CodeRoleNotAllowed)
			if want := "solo el Owner puede configurar el perfil del negocio."; err.Error() != want {
				t.Fatalf("sentencia = %q, se esperaba %q", err.Error(), want)
			}
			if len(store.identities) != 0 {
				t.Fatalf("escrituras = %d, se esperaba ninguna", len(store.identities))
			}
		})
	}
}

// --- the address section --------------------------------------------------

// TestBusinessProfileSaveAddressWritesThePlaceAndItsPair pins the accept path of the address: the
// place, the map link and the coordinate PAIR reach the store, and the record answered is the
// re-read one.
func TestBusinessProfileSaveAddressWritesThePlaceAndItsPair(t *testing.T) {
	admin, store := profileFixture(t)
	store.profile, store.found = configuredProfile(), true

	record, err := admin.SaveAddress(context.Background(), adminOwner(), dto.BusinessAddressInput{
		Address: "  Av. Siempre Viva 742  ",
		Lat:     floatPointerValue(-34.6037),
		Lng:     floatPointerValue(-58.3816),
		MapsURL: "https://maps.example/taller",
	})
	if err != nil {
		t.Fatalf("SaveAddress() = %v, se esperaba el guardado", err)
	}

	if len(store.addresses) != 1 {
		t.Fatalf("escrituras = %d, se esperaba una", len(store.addresses))
	}
	stored := store.addresses[0]
	if stored.Address != "Av. Siempre Viva 742" {
		t.Fatalf("dirección = %q, se esperaba recortada", stored.Address)
	}
	if stored.Lat == nil || stored.Lng == nil || *stored.Lat != -34.6037 || *stored.Lng != -58.3816 {
		t.Fatalf("coordenadas = %v / %v, se esperaba el par", stored.Lat, stored.Lng)
	}
	if !record.Configured || record.Address != "Av. Siempre Viva 742" {
		t.Fatalf("registro contestado = %+v, se esperaba el releído", record)
	}
	// La identidad no se toca: la sección escribe sólo sus columnas.
	if store.profile.Name != "Taller Kike" {
		t.Fatalf("el nombre quedó en %q, se esperaba intacto", store.profile.Name)
	}
}

// TestBusinessProfileSaveAddressRefusesTheCoordinatesItCannotStore pins the address rules, including
// the pair one the row does not declare: a lone coordinate, coordinates without an address and the
// schema's two ranges are all rejected with the section's code and nothing written.
func TestBusinessProfileSaveAddressRefusesTheCoordinatesItCannotStore(t *testing.T) {
	cases := []struct {
		name  string
		input dto.BusinessAddressInput
		want  string
	}{
		{
			name:  "una latitud sola",
			input: dto.BusinessAddressInput{Address: "Av. Siempre Viva 742", Lat: floatPointerValue(-34.6037)},
			want:  "las coordenadas van juntas: completá la latitud y la longitud, o dejá las dos vacías.",
		},
		{
			name:  "una longitud sola",
			input: dto.BusinessAddressInput{Address: "Av. Siempre Viva 742", Lng: floatPointerValue(-58.3816)},
			want:  "las coordenadas van juntas: completá la latitud y la longitud, o dejá las dos vacías.",
		},
		{
			name: "coordenadas sin dirección",
			input: dto.BusinessAddressInput{
				Lat: floatPointerValue(-34.6037),
				Lng: floatPointerValue(-58.3816),
			},
			want: "las coordenadas necesitan una dirección: sin ella, el cliente no sabe a dónde ir.",
		},
		{
			name: "latitud fuera de rango",
			input: dto.BusinessAddressInput{
				Address: "Av. Siempre Viva 742",
				Lat:     floatPointerValue(91),
				Lng:     floatPointerValue(-58.3816),
			},
			want: "la latitud tiene que estar entre -90 y 90.",
		},
		{
			name: "longitud fuera de rango",
			input: dto.BusinessAddressInput{
				Address: "Av. Siempre Viva 742",
				Lat:     floatPointerValue(-34.6037),
				Lng:     floatPointerValue(-181),
			},
			want: "la longitud tiene que estar entre -180 y 180.",
		},
		{
			name:  "enlace del mapa que no es un enlace",
			input: dto.BusinessAddressInput{Address: "Av. Siempre Viva 742", MapsURL: "maps.example"},
			want:  "el enlace del mapa tiene que ser un enlace completo, con http:// o https://.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			admin, store := profileFixture(t)
			store.profile, store.found = configuredProfile(), true

			_, err := admin.SaveAddress(context.Background(), adminOwner(), tc.input)

			assertSemanticCode(t, err, usecase.CodeInvalidBusinessProfile)
			if got := err.Error(); !strings.Contains(got, tc.want) {
				t.Fatalf("sentencia = %q, se esperaba que contenga %q", got, tc.want)
			}
			if len(store.addresses) != 0 {
				t.Fatalf("escrituras = %d, se esperaba ninguna", len(store.addresses))
			}
		})
	}
}

// TestBusinessProfileAddressFailsClosedWithoutTheRow pins the section that cannot create the row: an
// installation with no profile answers the "configure the data section first" sentence with its own
// code, and nothing is written.
func TestBusinessProfileAddressFailsClosedWithoutTheRow(t *testing.T) {
	for _, save := range []struct {
		name string
		run  func(*usecase.BusinessProfileAdmin) error
	}{
		{
			name: "dirección",
			run: func(admin *usecase.BusinessProfileAdmin) error {
				_, err := admin.SaveAddress(context.Background(), adminOwner(), dto.BusinessAddressInput{
					Address: "Av. Siempre Viva 742",
				})
				return err
			},
		},
		{
			name: "fidelización",
			run: func(admin *usecase.BusinessProfileAdmin) error {
				_, err := admin.SaveLoyalty(context.Background(), adminOwner(), dto.BusinessLoyaltyInput{
					InactivityDays: intPointer(30),
				})
				return err
			},
		},
	} {
		t.Run(save.name, func(t *testing.T) {
			admin, store := profileFixture(t)

			err := save.run(admin)

			assertSemanticCode(t, err, usecase.CodeBusinessProfileNotConfigured)
			if got := err.Error(); !strings.Contains(got, "guardá primero la sección de datos y canales") {
				t.Fatalf("sentencia = %q, se esperaba nombrar la sección que crea el perfil", got)
			}
			// El puerto contestó found=false y no escribió: la fila no existe y la sección no la creó
			// (crearla es de la sección de datos, que es la única con el nombre obligatorio).
			if store.found {
				t.Fatal("la sección creó la fila del perfil, y eso sólo lo hace la de datos y canales")
			}
			if store.profile.Address != "" || store.profile.InactivityDays != nil {
				t.Fatalf("el rechazo dejó algo escrito: %+v", store.profile)
			}
		})
	}
}

// --- the loyalty section --------------------------------------------------

// TestBusinessProfileSaveLoyaltyWritesAndClearsTheThreshold pins RF12's threshold: a positive number
// is stored, and an EMPTY value clears it (nil, the column's NULL) — "no reminders" is a state the
// owner must be able to choose.
func TestBusinessProfileSaveLoyaltyWritesAndClearsTheThreshold(t *testing.T) {
	admin, store := profileFixture(t)
	store.profile, store.found = configuredProfile(), true

	record, err := admin.SaveLoyalty(context.Background(), adminOwner(), dto.BusinessLoyaltyInput{
		InactivityDays: intPointer(45),
	})
	if err != nil {
		t.Fatalf("SaveLoyalty(45) = %v, se esperaba el guardado", err)
	}
	if len(store.loyalties) != 1 || store.loyalties[0].InactivityDays == nil || *store.loyalties[0].InactivityDays != 45 {
		t.Fatalf("escrituras = %+v, se esperaba el umbral 45", store.loyalties)
	}
	if record.InactivityDays == nil || *record.InactivityDays != 45 {
		t.Fatalf("umbral contestado = %v, se esperaba 45", record.InactivityDays)
	}

	record, err = admin.SaveLoyalty(context.Background(), adminOwner(), dto.BusinessLoyaltyInput{})
	if err != nil {
		t.Fatalf("SaveLoyalty(vacío) = %v, se esperaba el borrado del umbral", err)
	}
	if store.loyalties[1].InactivityDays != nil {
		t.Fatalf("el umbral vacío se guardó como %v, se esperaba nil (NULL)", *store.loyalties[1].InactivityDays)
	}
	if record.InactivityDays != nil {
		t.Fatalf("umbral contestado = %v, se esperaba nil", *record.InactivityDays)
	}
}

// TestBusinessProfileSaveLoyaltyRefusesTheBoundsOfTheColumn pins the schema's own bound — `NULL OR
// > 0` — and nothing else: zero and a negative number are rejected with the section's code and write
// nothing.
func TestBusinessProfileSaveLoyaltyRefusesTheBoundsOfTheColumn(t *testing.T) {
	for _, days := range []int{0, -7} {
		t.Run(fmt.Sprintf("%d", days), func(t *testing.T) {
			admin, store := profileFixture(t)
			store.profile, store.found = configuredProfile(), true

			_, err := admin.SaveLoyalty(context.Background(), adminOwner(), dto.BusinessLoyaltyInput{
				InactivityDays: intPointer(days),
			})

			assertSemanticCode(t, err, usecase.CodeInvalidBusinessProfile)
			if got := err.Error(); !strings.Contains(got, "el umbral de inactividad tiene que ser un número entero de días mayor que cero") {
				t.Fatalf("sentencia = %q, se esperaba la del umbral", got)
			}
			if len(store.loyalties) != 0 {
				t.Fatalf("escrituras = %d, se esperaba ninguna", len(store.loyalties))
			}
		})
	}
}

// TestBusinessProfileSaveLoyaltyWritesAndClearsTheLeadFollowUpThreshold pins RF23's threshold beside
// RF12's: the section carries BOTH, each travels as its own nil-able pointer, and an empty field clears
// only its own column — "no follow-up" must not turn off the inactivity reminder, and vice versa.
func TestBusinessProfileSaveLoyaltyWritesAndClearsTheLeadFollowUpThreshold(t *testing.T) {
	admin, store := profileFixture(t)
	store.profile, store.found = configuredProfile(), true

	record, err := admin.SaveLoyalty(context.Background(), adminOwner(), dto.BusinessLoyaltyInput{
		InactivityDays:   intPointer(45),
		LeadFollowupDays: intPointer(10),
	})
	if err != nil {
		t.Fatalf("SaveLoyalty(45, 10) = %v, se esperaba el guardado", err)
	}
	if len(store.loyalties) != 1 {
		t.Fatalf("escrituras = %d, se esperaba una", len(store.loyalties))
	}
	if stored := store.loyalties[0]; stored.InactivityDays == nil || *stored.InactivityDays != 45 {
		t.Fatalf("umbral de inactividad guardado = %v, se esperaba 45", stored.InactivityDays)
	}
	if stored := store.loyalties[0]; stored.LeadFollowupDays == nil || *stored.LeadFollowupDays != 10 {
		t.Fatalf("umbral de seguimiento guardado = %v, se esperaba 10", stored.LeadFollowupDays)
	}
	if record.LeadFollowupDays == nil || *record.LeadFollowupDays != 10 {
		t.Fatalf("umbral de seguimiento contestado = %v, se esperaba 10", record.LeadFollowupDays)
	}

	// An empty follow-up field clears that column and leaves the inactivity threshold exactly as the
	// same submission asked for it.
	record, err = admin.SaveLoyalty(context.Background(), adminOwner(), dto.BusinessLoyaltyInput{
		InactivityDays: intPointer(45),
	})
	if err != nil {
		t.Fatalf("SaveLoyalty(45, vacío) = %v, se esperaba el borrado del seguimiento", err)
	}
	if store.loyalties[1].LeadFollowupDays != nil {
		t.Fatalf("el seguimiento vacío se guardó como %d, se esperaba nil (NULL)", *store.loyalties[1].LeadFollowupDays)
	}
	if record.LeadFollowupDays != nil {
		t.Fatalf("seguimiento contestado = %d, se esperaba nil", *record.LeadFollowupDays)
	}
	if record.InactivityDays == nil || *record.InactivityDays != 45 {
		t.Fatalf("vaciar el seguimiento pisó el umbral de inactividad (%v)", record.InactivityDays)
	}
}

// TestBusinessProfileSaveLoyaltyRefusesTheLeadFollowUpBounds pins the mirror of the inactivity bound
// with its OWN sentence (the person has to know which of the two fields to fix), and the section's
// all-or-nothing rule: a rejected follow-up writes neither threshold.
func TestBusinessProfileSaveLoyaltyRefusesTheLeadFollowUpBounds(t *testing.T) {
	for _, days := range []int{0, -7} {
		t.Run(fmt.Sprintf("%d", days), func(t *testing.T) {
			admin, store := profileFixture(t)
			store.profile, store.found = configuredProfile(), true

			_, err := admin.SaveLoyalty(context.Background(), adminOwner(), dto.BusinessLoyaltyInput{
				InactivityDays:   intPointer(30),
				LeadFollowupDays: intPointer(days),
			})

			assertSemanticCode(t, err, usecase.CodeInvalidBusinessProfile)
			if got := err.Error(); !strings.Contains(got,
				"el umbral de seguimiento de leads tiene que ser un número entero de días mayor que cero") {
				t.Fatalf("sentencia = %q, se esperaba la del umbral de seguimiento", got)
			}
			if len(store.loyalties) != 0 {
				t.Fatalf("escrituras = %d, se esperaba ninguna: la sección se rechaza entera", len(store.loyalties))
			}
			// The stored row is untouched: the inactivity threshold is still the fixture's.
			if store.profile.InactivityDays == nil || *store.profile.InactivityDays != 30 {
				t.Fatalf("el rechazo escribió: el umbral de inactividad quedó en %v", store.profile.InactivityDays)
			}
		})
	}
}

// TestBusinessProfileLoyaltyRefusesEveryRoleButTheOwner pins the write rule on the third section too:
// the gate is one rule for the whole surface, and it is asserted here on the section a scheduler
// (not a person) consumes.
func TestBusinessProfileLoyaltyRefusesEveryRoleButTheOwner(t *testing.T) {
	admin, store := profileFixture(t)
	store.profile, store.found = configuredProfile(), true

	_, err := admin.SaveLoyalty(context.Background(), adminAdmin(), dto.BusinessLoyaltyInput{
		InactivityDays: intPointer(30),
	})

	assertSemanticCode(t, err, usecase.CodeRoleNotAllowed)
	if len(store.loyalties) != 0 {
		t.Fatalf("escrituras = %d, se esperaba ninguna", len(store.loyalties))
	}
}

// --- the store boundary ---------------------------------------------------

// TestBusinessProfileStoreFailuresAreNotBusinessAnswers pins the layer boundary: a broken store is
// not a semantic rejection. The read and every write answer the wrapped internal error, so the panel
// turns it into its generic 500 instead of showing the driver's text.
func TestBusinessProfileStoreFailuresAreNotBusinessAnswers(t *testing.T) {
	broken := errors.New("disco lleno")

	t.Run("lectura", func(t *testing.T) {
		admin, store := profileFixture(t)
		store.readErr = broken

		_, err := admin.Read(context.Background(), adminOwner())

		assertProfileStoreFailure(t, err, broken)
	})

	for _, tc := range []struct {
		name string
		run  func(*usecase.BusinessProfileAdmin) error
	}{
		{
			name: "identidad",
			run: func(admin *usecase.BusinessProfileAdmin) error {
				_, err := admin.SaveIdentity(context.Background(), adminOwner(), dto.BusinessIdentityInput{Name: "Taller"})
				return err
			},
		},
		{
			name: "dirección",
			run: func(admin *usecase.BusinessProfileAdmin) error {
				_, err := admin.SaveAddress(context.Background(), adminOwner(), dto.BusinessAddressInput{})
				return err
			},
		},
		{
			name: "fidelización",
			run: func(admin *usecase.BusinessProfileAdmin) error {
				_, err := admin.SaveLoyalty(context.Background(), adminOwner(), dto.BusinessLoyaltyInput{})
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admin, store := profileFixture(t)
			store.profile, store.found = configuredProfile(), true
			store.writeErr = broken

			assertProfileStoreFailure(t, tc.run(admin), broken)
		})
	}
}

// assertProfileStoreFailure pins that err is the wrapped store failure and not a *domain.SemanticError, so
// no driver text can reach a person as a business sentence.
func assertProfileStoreFailure(t *testing.T, err error, want error) {
	t.Helper()
	if err == nil {
		t.Fatal("err = nil, se esperaba el fallo del almacén")
	}
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		t.Fatalf("el fallo del almacén llegó como sentencia de negocio: %q", semantic.Message())
	}
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, se esperaba envolver %v", err, want)
	}
}
