package repository_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file pins the persistence half of the business profile (RF16, T6 S5): the read of the single
// business_profile row and the three SECTION writes the panel performs.
//
// Everything runs against the product schema in a real SQLite file (openDB), because what the adapter
// must prove is exactly what the schema stores: name NOT NULL, the nullable contact columns, the
// json_valid CHECK of social_links, the two coordinate ranges and the threshold's `NULL OR > 0`.
//
// The claim the section design rests on — "a section write is a partial UPDATE, so it cannot revert a
// column another surface owns" — is pinned as a fact here: after each section save, the columns of
// the other sections (and of the timezone the bootstrap owns) keep their stored values.

// newProfileOf wires the adapter over handle.
func newProfileOf(t *testing.T, handle *sql.DB) *repository.ProfileRepo {
	t.Helper()
	repo, err := repository.NewProfileRepo(handle)
	if err != nil {
		t.Fatalf("NewProfileRepo() error inesperado: %v", err)
	}
	return repo
}

// seedProfileRow inserts the single profile row with the given name, so a section write has a row to
// update instead of one to create.
func seedProfileRow(t *testing.T, handle *sql.DB, name string) {
	t.Helper()
	if _, err := handle.Exec(`INSERT INTO business_profile (id, name) VALUES (1, ?)`, name); err != nil {
		t.Fatalf("sembrar el perfil: %v", err)
	}
}

// TestNewProfileRepoRejectsNilHandle pins the fail-closed construction rule.
func TestNewProfileRepoRejectsNilHandle(t *testing.T) {
	if _, err := repository.NewProfileRepo(nil); err == nil {
		t.Fatal("NewProfileRepo(nil) debía fallar (fail-closed)")
	}
}

// TestProfileRepoReadOfAMissingRow pins the honest answer of an installation whose profile was never
// configured: found=false and no error — the state is not a failure, and the panel renders its empty
// sections from it.
func TestProfileRepoReadOfAMissingRow(t *testing.T) {
	handle := openDB(t)
	repo := newProfileOf(t, handle)

	profile, found, err := repo.LoadBusinessProfile(context.Background())
	if err != nil {
		t.Fatalf("LoadBusinessProfile() sin fila error inesperado: %v", err)
	}
	if found {
		t.Fatalf("found = true sobre una base sin perfil; perfil = %+v", profile)
	}
}

// TestProfileRepoIdentityCreatesTheRowAndStoresEveryColumn pins the identity section end to end: it
// creates the missing row, the seven columns round-trip (including the social map as the stored JSON
// object and the optional contact columns as NULL when they are empty), and the columns the section
// does NOT own — the timezone of the bootstrap and the per-class durations of RF10 — keep their
// stored values on an existing row.
func TestProfileRepoIdentityCreatesTheRowAndStoresEveryColumn(t *testing.T) {
	handle := openDB(t)
	repo := newProfileOf(t, handle)
	ctx := context.Background()

	if err := repo.SaveBusinessIdentity(ctx, domain.BusinessIdentity{
		Name:           "Taller Kike",
		Description:    "Reparación de bicicletas.",
		Phone:          "+54 11 5555-1234",
		Email:          "hola@taller.example",
		WebsiteURL:     "https://taller.example",
		OnlineStoreURL: "https://tienda.example",
		SocialLinks: map[string]string{
			"instagram": "https://instagram.com/taller",
			"facebook":  "https://facebook.com/taller",
		},
	}); err != nil {
		t.Fatalf("SaveBusinessIdentity() error inesperado: %v", err)
	}

	profile, found, err := repo.LoadBusinessProfile(ctx)
	if err != nil {
		t.Fatalf("LoadBusinessProfile() error inesperado: %v", err)
	}
	if !found {
		t.Fatal("la fila no se creó al guardar la sección de datos")
	}
	if profile.Name != "Taller Kike" || profile.Description != "Reparación de bicicletas." {
		t.Fatalf("identidad = %+v, se esperaba la guardada", profile)
	}
	if profile.Phone != "+54 11 5555-1234" || profile.Email != "hola@taller.example" {
		t.Fatalf("canales = %q / %q, se esperaban los guardados", profile.Phone, profile.Email)
	}
	if profile.WebsiteURL != "https://taller.example" || profile.OnlineStoreURL != "https://tienda.example" {
		t.Fatalf("enlaces = %q / %q, se esperaban los guardados", profile.WebsiteURL, profile.OnlineStoreURL)
	}
	if len(profile.SocialLinks) != 2 || profile.SocialLinks["instagram"] != "https://instagram.com/taller" {
		t.Fatalf("redes = %+v, se esperaba el mapa guardado", profile.SocialLinks)
	}
	if profile.Lat != nil || profile.Lng != nil || profile.InactivityDays != nil {
		t.Fatalf("columnas de otras secciones = %+v, se esperaban NULL", profile)
	}
	if got := countRows(t, handle,
		`SELECT COUNT(*) FROM business_profile WHERE id = 1 AND json_valid(social_links)`); got != 1 {
		t.Fatalf("social_links no quedó como un documento JSON válido (count=%d)", got)
	}

	t.Run("una sección vacía guarda NULL y no la cadena vacía", func(t *testing.T) {
		handle := openDB(t)
		repo := newProfileOf(t, handle)

		if err := repo.SaveBusinessIdentity(context.Background(), domain.BusinessIdentity{Name: "Taller"}); err != nil {
			t.Fatalf("SaveBusinessIdentity() error inesperado: %v", err)
		}
		if got := countRows(t, handle,
			`SELECT COUNT(*) FROM business_profile
			 WHERE id = 1 AND phone IS NULL AND email IS NULL AND website_url IS NULL
			   AND online_store_url IS NULL AND description = '' AND social_links = '{}'`); got != 1 {
			t.Fatalf("las columnas opcionales vacías no quedaron en NULL/'{}' (count=%d)", got)
		}
	})

	t.Run("el guardado sobre una fila existente no toca las columnas ajenas", func(t *testing.T) {
		handle := openDB(t)
		repo := newProfileOf(t, handle)
		ctx := context.Background()
		if _, err := handle.Exec(
			`INSERT INTO business_profile (id, name, timezone, service_min, lead_followup_days, inactivity_days)
			 VALUES (1, 'Viejo Nombre', 'UTC', 30, 7, 45)`); err != nil {
			t.Fatalf("sembrar el perfil: %v", err)
		}

		if err := repo.SaveBusinessIdentity(ctx, domain.BusinessIdentity{
			Name:           "Taller Kike",
			Description:    "Reparación de bicicletas.",
			SocialLinks:    map[string]string{"instagram": "https://instagram.com/taller"},
			OnlineStoreURL: "https://tienda.example",
		}); err != nil {
			t.Fatalf("SaveBusinessIdentity() error inesperado: %v", err)
		}

		// Las columnas de la zona (RF10), de las duraciones (RF10) y de la fidelización de leads
		// (F5) no son de esta sección y siguen intactas.
		if got := countRows(t, handle,
			`SELECT COUNT(*) FROM business_profile
			 WHERE id = 1 AND name = 'Taller Kike' AND timezone = 'UTC'
			   AND service_min = 30 AND lead_followup_days = 7 AND inactivity_days = 45`); got != 1 {
			t.Fatalf("la sección de datos pisó columnas ajenas (count=%d)", got)
		}
	})
}

// TestProfileRepoSectionsArePartialWrites pins the composition of the three sections over one row:
// each save writes its own columns and leaves the other two exactly as they were, which is what lets
// the panel edit one section per submission without a read-modify-write of the whole row.
func TestProfileRepoSectionsArePartialWrites(t *testing.T) {
	handle := openDB(t)
	repo := newProfileOf(t, handle)
	ctx := context.Background()

	if err := repo.SaveBusinessIdentity(ctx, domain.BusinessIdentity{
		Name:        "Taller Kike",
		Email:       "hola@taller.example",
		SocialLinks: map[string]string{"instagram": "https://instagram.com/taller"},
	}); err != nil {
		t.Fatalf("SaveBusinessIdentity() error inesperado: %v", err)
	}

	lat, lng := -34.6037, -58.3816
	found, err := repo.UpdateBusinessAddress(ctx, domain.BusinessAddress{
		Address: "Av. Siempre Viva 742",
		Lat:     &lat,
		Lng:     &lng,
		MapsURL: "https://maps.example/taller",
	})
	if err != nil {
		t.Fatalf("UpdateBusinessAddress() error inesperado: %v", err)
	}
	if !found {
		t.Fatal("found = false sobre una fila existente")
	}

	days := 30
	found, err = repo.UpdateBusinessLoyalty(ctx, domain.BusinessLoyalty{InactivityDays: &days})
	if err != nil {
		t.Fatalf("UpdateBusinessLoyalty() error inesperado: %v", err)
	}
	if !found {
		t.Fatal("found = false sobre una fila existente")
	}

	profile, found, err := repo.LoadBusinessProfile(ctx)
	if err != nil {
		t.Fatalf("LoadBusinessProfile() error inesperado: %v", err)
	}
	if !found {
		t.Fatal("found = false después de las tres secciones")
	}
	// La dirección no tocó la identidad.
	if profile.Name != "Taller Kike" || profile.Email != "hola@taller.example" {
		t.Fatalf("la dirección pisó la identidad: %+v", profile)
	}
	if profile.SocialLinks["instagram"] != "https://instagram.com/taller" {
		t.Fatalf("la dirección pisó las redes: %+v", profile.SocialLinks)
	}
	// La fidelización no tocó la dirección ni la identidad.
	if profile.Address != "Av. Siempre Viva 742" || profile.Lat == nil || *profile.Lat != lat {
		t.Fatalf("el umbral pisó la dirección: %+v", profile)
	}
	if profile.InactivityDays == nil || *profile.InactivityDays != days {
		t.Fatalf("umbral = %v, se esperaba %d", profile.InactivityDays, days)
	}
}

// TestProfileRepoUpdateWithoutARowWritesNothing pins the fail-closed half of the two sections that
// cannot create the row: with no profile, both report found=false and the table stays empty.
func TestProfileRepoUpdateWithoutARowWritesNothing(t *testing.T) {
	handle := openDB(t)
	repo := newProfileOf(t, handle)
	ctx := context.Background()

	lat, lng := -34.6037, -58.3816
	found, err := repo.UpdateBusinessAddress(ctx, domain.BusinessAddress{
		Address: "Av. Siempre Viva 742", Lat: &lat, Lng: &lng,
	})
	if err != nil {
		t.Fatalf("UpdateBusinessAddress() sin fila error inesperado: %v", err)
	}
	if found {
		t.Fatal("UpdateBusinessAddress() informó found=true sin una fila que actualizar")
	}

	days := 30
	found, err = repo.UpdateBusinessLoyalty(ctx, domain.BusinessLoyalty{InactivityDays: &days})
	if err != nil {
		t.Fatalf("UpdateBusinessLoyalty() sin fila error inesperado: %v", err)
	}
	if found {
		t.Fatal("UpdateBusinessLoyalty() informó found=true sin una fila que actualizar")
	}

	if got := countRows(t, handle, `SELECT COUNT(*) FROM business_profile`); got != 0 {
		t.Fatalf("filas = %d, se esperaba 0: ninguna sección crea el perfil salvo la de datos", got)
	}
}

// TestProfileRepoLoyaltyStoresAndClearsTheThreshold pins RF12's threshold at the storage boundary: a
// positive number is stored, nil CLEARS it to NULL (distinct from any number), and the schema's CHECK
// refuses zero and a negative value without touching the stored one.
func TestProfileRepoLoyaltyStoresAndClearsTheThreshold(t *testing.T) {
	handle := openDB(t)
	repo := newProfileOf(t, handle)
	ctx := context.Background()
	seedProfileRow(t, handle, "Taller Kike")

	days := 30
	if _, err := repo.UpdateBusinessLoyalty(ctx, domain.BusinessLoyalty{InactivityDays: &days}); err != nil {
		t.Fatalf("UpdateBusinessLoyalty(30) error inesperado: %v", err)
	}
	profile, _, err := repo.LoadBusinessProfile(ctx)
	if err != nil {
		t.Fatalf("LoadBusinessProfile() error inesperado: %v", err)
	}
	if profile.InactivityDays == nil || *profile.InactivityDays != 30 {
		t.Fatalf("umbral = %v, se esperaba 30", profile.InactivityDays)
	}

	if _, err := repo.UpdateBusinessLoyalty(ctx, domain.BusinessLoyalty{}); err != nil {
		t.Fatalf("UpdateBusinessLoyalty(nil) error inesperado: %v", err)
	}
	profile, _, err = repo.LoadBusinessProfile(ctx)
	if err != nil {
		t.Fatalf("LoadBusinessProfile() error inesperado: %v", err)
	}
	if profile.InactivityDays != nil {
		t.Fatalf("umbral = %v, se esperaba nil después de vaciarlo", *profile.InactivityDays)
	}

	t.Run("el esquema rechaza cero y negativos sin tocar el valor guardado", func(t *testing.T) {
		handle := openDB(t)
		repo := newProfileOf(t, handle)
		seedProfileRow(t, handle, "Taller Kike")
		stored := 30
		if _, err := repo.UpdateBusinessLoyalty(ctx, domain.BusinessLoyalty{InactivityDays: &stored}); err != nil {
			t.Fatalf("sembrar el umbral: %v", err)
		}

		for _, invalid := range []int{0, -7} {
			if _, err := repo.UpdateBusinessLoyalty(ctx, domain.BusinessLoyalty{InactivityDays: &invalid}); err == nil {
				t.Fatalf("UpdateBusinessLoyalty(%d) = nil error; el CHECK del esquema lo rechaza", invalid)
			}
		}
		if got := countRows(t, handle, `SELECT COUNT(*) FROM business_profile WHERE id = 1 AND inactivity_days = 30`); got != 1 {
			t.Fatalf("el rechazo escribió: inactivity_days dejó de ser 30 (count=%d)", got)
		}
	})
}

// TestProfileRepoLoyaltyOwnsBothThresholds pins the section's SECOND threshold: `lead_followup_days`
// is read and written beside the inactivity one (that is what makes RF23's follow-up rule
// configurable instead of a knob that lies), either can be cleared without dragging the other, and
// the schema's own `NULL OR > 0` CHECK guards it the same way.
func TestProfileRepoLoyaltyOwnsBothThresholds(t *testing.T) {
	handle := openDB(t)
	repo := newProfileOf(t, handle)
	ctx := context.Background()
	seedProfileRow(t, handle, "Taller Kike")

	inactivity, followUp := 30, 7
	if _, err := repo.UpdateBusinessLoyalty(ctx, domain.BusinessLoyalty{
		InactivityDays: &inactivity, LeadFollowupDays: &followUp,
	}); err != nil {
		t.Fatalf("UpdateBusinessLoyalty(30, 7) error inesperado: %v", err)
	}
	profile, _, err := repo.LoadBusinessProfile(ctx)
	if err != nil {
		t.Fatalf("LoadBusinessProfile() error inesperado: %v", err)
	}
	if profile.InactivityDays == nil || *profile.InactivityDays != inactivity {
		t.Fatalf("umbral de inactividad = %v, se esperaba %d", profile.InactivityDays, inactivity)
	}
	if profile.LeadFollowupDays == nil || *profile.LeadFollowupDays != followUp {
		t.Fatalf("umbral de seguimiento = %v, se esperaba %d", profile.LeadFollowupDays, followUp)
	}

	// Clearing ONE of the two leaves the other exactly as it was: the section names both columns,
	// so "no follow-up" must not take the inactivity reminder with it.
	if _, err := repo.UpdateBusinessLoyalty(ctx, domain.BusinessLoyalty{InactivityDays: &inactivity}); err != nil {
		t.Fatalf("UpdateBusinessLoyalty(30, nil) error inesperado: %v", err)
	}
	profile, _, err = repo.LoadBusinessProfile(ctx)
	if err != nil {
		t.Fatalf("LoadBusinessProfile() error inesperado: %v", err)
	}
	if profile.LeadFollowupDays != nil {
		t.Fatalf("umbral de seguimiento = %d, se esperaba nil después de vaciarlo", *profile.LeadFollowupDays)
	}
	if profile.InactivityDays == nil || *profile.InactivityDays != inactivity {
		t.Fatalf("vaciar el seguimiento pisó el umbral de inactividad (%v)", profile.InactivityDays)
	}

	// The new column carries the same bound, and a rejection writes nothing.
	for _, invalid := range []int{0, -3} {
		if _, err := repo.UpdateBusinessLoyalty(ctx, domain.BusinessLoyalty{
			InactivityDays: &inactivity, LeadFollowupDays: &invalid,
		}); err == nil {
			t.Fatalf("UpdateBusinessLoyalty(seguimiento %d) = nil error; el CHECK del esquema lo rechaza", invalid)
		}
	}
	if got := countRows(t, handle,
		`SELECT COUNT(*) FROM business_profile
		 WHERE id = 1 AND inactivity_days = 30 AND lead_followup_days IS NULL`); got != 1 {
		t.Fatalf("el rechazo escribió el umbral de seguimiento (count=%d)", got)
	}
}

// TestProfileRepoAddressRefusesTheRangesOfTheSchemaWithoutWriting pins the schema as the second
// barrier of the coordinates: a value the use case would never send still fails at the write, and the
// previously stored place is intact.
func TestProfileRepoAddressRefusesTheRangesOfTheSchemaWithoutWriting(t *testing.T) {
	handle := openDB(t)
	repo := newProfileOf(t, handle)
	ctx := context.Background()
	seedProfileRow(t, handle, "Taller Kike")

	lat, lng := -34.6037, -58.3816
	if _, err := repo.UpdateBusinessAddress(ctx, domain.BusinessAddress{
		Address: "Av. Siempre Viva 742", Lat: &lat, Lng: &lng,
	}); err != nil {
		t.Fatalf("UpdateBusinessAddress() error inesperado: %v", err)
	}

	for _, out := range []domain.BusinessAddress{
		{Address: "Otra", Lat: pointerTo(91.0), Lng: &lng},
		{Address: "Otra", Lat: &lat, Lng: pointerTo(-181.0)},
	} {
		if _, err := repo.UpdateBusinessAddress(ctx, out); err == nil {
			t.Fatalf("UpdateBusinessAddress(%v) = nil error; el rango del esquema lo rechaza", out)
		}
	}

	if got := countRows(t, handle,
		`SELECT COUNT(*) FROM business_profile WHERE id = 1 AND address = 'Av. Siempre Viva 742' AND lat = -34.6037`); got != 1 {
		t.Fatalf("el rechazo escribió: la dirección guardada cambió (count=%d)", got)
	}
}

// TestProfileRepoReadRefusesAMalformedSocialMap pins the read's one error: the schema CHECKs
// json_valid, so a non-map document means the file was edited outside the product, and rendering "no
// links" over data somebody wrote by hand would hide it.
func TestProfileRepoReadRefusesAMalformedSocialMap(t *testing.T) {
	handle := openDB(t)
	repo := newProfileOf(t, handle)
	// '[]' es un documento JSON válido para el CHECK y no un mapa de enlaces.
	if _, err := handle.Exec(
		`INSERT INTO business_profile (id, name, social_links) VALUES (1, 'Taller Kike', '[]')`); err != nil {
		t.Fatalf("sembrar un mapa inválido: %v", err)
	}

	if _, _, err := repo.LoadBusinessProfile(context.Background()); err == nil {
		t.Fatal("LoadBusinessProfile() con un documento que no es un mapa = nil error; debe rechazarse")
	} else if !strings.Contains(err.Error(), "no son un mapa de enlaces") {
		t.Fatalf("error = %v, se esperaba nombrar el documento inválido", err)
	}
}

// pointerTo is a fixture coordinate.
func pointerTo(coordinate float64) *float64 { return &coordinate }
