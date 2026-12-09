package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the persistence adapter of the business profile (PRD §3.7 `business_profile`,
// RF16): the read the panel's settings screen renders and the three SECTION writes it owns.
//
// # One row, four owners, partial writes
//
// business_profile is a single row whose columns are written by four different surfaces: this
// adapter (identity, address, loyalty), BusinessTimezoneStore (`setup --timezone`, RF10),
// BookingProfileStore (the per-class durations, RF10) and nothing else. Every statement here names
// only the columns of its own section, which is what makes the four of them composable: a section
// save cannot carry a stale snapshot of a column another surface owns, so no edit silently reverts
// another one. A read-modify-write of the whole row would do exactly that.
//
// The identity write is the only one that can CREATE the row, because `name` is the schema's only
// NOT NULL text column. The other two answer found=false on a missing row and write nothing: a row
// with no business name is not a profile, and inventing one to make an address storable is not this
// adapter's job (the same refusal SaveTimezone makes).
//
// Every statement is a constant with `?` placeholders; no value ever reaches the SQL text, and the
// only column names in this file are literals of it.

// The profile statements. Every nullable column is bound as NULL when the entity's zero value means
// "not configured" (see profileNullable), so an empty field stored by this reader is a NULL column
// and not the empty string: the two read back differently.
const (
	// selectBusinessProfile reads the columns RF16's screen shows. The list is explicit — never
	// SELECT * — so a column added by a later migration cannot change what this reader answers.
	//
	// timezone and the three duration columns are deliberately ABSENT: they belong to other ports
	// (domain.BusinessProfile documents it). lead_followup_days IS here since F5 T5: RF23's follow-up
	// alert reads it, so it is a threshold this surface configures.
	selectBusinessProfile = `
SELECT name, description, phone, email, website_url, online_store_url, social_links,
       address, lat, lng, maps_url, inactivity_days, lead_followup_days
FROM business_profile WHERE id = 1`

	// saveBusinessIdentity upserts the identity-and-channels section: creating the row when it does
	// not exist (the schema's id is pinned to 1, so there is exactly one row to create) and
	// replacing those seven columns when it does. The other columns of the row are not named, so
	// they keep their stored values — that is the whole safety argument of the section write.
	saveBusinessIdentity = `
INSERT INTO business_profile (id, name, description, phone, email, website_url, online_store_url,
                              social_links, updated_at)
VALUES (1, ?, ?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
ON CONFLICT(id) DO UPDATE SET
    name = excluded.name,
    description = excluded.description,
    phone = excluded.phone,
    email = excluded.email,
    website_url = excluded.website_url,
    online_store_url = excluded.online_store_url,
    social_links = excluded.social_links,
    updated_at = excluded.updated_at`

	// updateBusinessAddress writes the address section. address/lat/lng/maps_url are the four
	// columns of it, and lat/lng travel in the SAME statement because they are a pair: a lone
	// coordinate is a state no statement of this adapter can leave behind.
	//
	// RowsAffected==0 is the "no profile row" answer, and it is unambiguous: the row's id is pinned
	// to 1, so either the row exists and this statement updates it, or it does not and nothing did.
	updateBusinessAddress = `
UPDATE business_profile
SET address = ?, lat = ?, lng = ?, maps_url = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = 1`

	// updateBusinessLoyalty writes the loyalty section: RF12's inactivity threshold AND RF23's lead
	// follow-up threshold, in ONE statement because they are one section and one submission. A nil
	// value of either is bound as NULL, which CLEARS that threshold — the schema's CHECK accepts
	// `NULL OR > 0`, so "no reminders" is a state the column can hold and no number can express —
	// while the other column keeps exactly what the same submission asked for.
	updateBusinessLoyalty = `
UPDATE business_profile
SET inactivity_days = ?, lead_followup_days = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE id = 1`
)

// ProfileRepo is the SQLite adapter of the business profile (satisfied by
// domain.BusinessProfileStore).
//
// It is its own type instead of a method set on BookingsRepo: that adapter owns RF10's appointments
// and the two booking-configuration ports, and the profile's contact data is not a booking rule. The
// two share the row and nothing else.
type ProfileRepo struct {
	db *sql.DB
}

// NewProfileRepo wires the adapter to its database handle. A nil handle is a fail-closed
// configuration error.
func NewProfileRepo(handle *sql.DB) (*ProfileRepo, error) {
	if handle == nil {
		return nil, errors.New("repositorio del perfil del negocio: se requiere una conexión a la base")
	}
	return &ProfileRepo{db: handle}, nil
}

// LoadBusinessProfile reads the single profile row, or reports found=false when the installation
// has not configured it yet.
//
// The nullable columns come back as NULL-aware values and the entity's zero value means "not
// configured": phone, email, both URLs, the address and the map link are empty strings, the two
// coordinates and the two loyalty thresholds are nil, and the social map is empty (never nil, so a
// caller can range over it).
func (r *ProfileRepo) LoadBusinessProfile(ctx context.Context) (domain.BusinessProfile, bool, error) {
	var (
		name, description          string
		phone, email               sql.NullString
		websiteURL, onlineStoreURL sql.NullString
		socialLinks                string
		address, mapsURL           sql.NullString
		lat, lng                   sql.NullFloat64
		inactivityDays             sql.NullInt64
		leadFollowupDays           sql.NullInt64
	)

	err := r.db.QueryRowContext(ctx, selectBusinessProfile).Scan(
		&name, &description, &phone, &email, &websiteURL, &onlineStoreURL, &socialLinks,
		&address, &lat, &lng, &mapsURL, &inactivityDays, &leadFollowupDays,
	)
	if errors.Is(err, sql.ErrNoRows) {
		// No profile row yet: the business never configured it, which is a state and not a failure.
		return domain.BusinessProfile{}, false, nil
	}
	if err != nil {
		return domain.BusinessProfile{}, false, fmt.Errorf("repositorio del perfil del negocio: leer: %w", err)
	}

	links, err := parseSocialLinks(socialLinks)
	if err != nil {
		return domain.BusinessProfile{}, false, err
	}

	profile := domain.BusinessProfile{
		Name:           name,
		Description:    description,
		Phone:          phone.String,
		Email:          email.String,
		WebsiteURL:     websiteURL.String,
		OnlineStoreURL: onlineStoreURL.String,
		SocialLinks:    links,
		Address:        address.String,
		MapsURL:        mapsURL.String,
	}
	// The two coordinates are read as a PAIR: business_profile constrains the range of each column but
	// NOT the pair, so a hand-edited row can carry one alone. A lone coordinate is discarded (the profile
	// is read as "no coordinates"), because half a pair says nothing about where the business is and the
	// form has one field per coordinate.
	if lat.Valid && lng.Valid {
		latitude, longitude := lat.Float64, lng.Float64
		profile.Lat, profile.Lng = &latitude, &longitude
	}
	if inactivityDays.Valid {
		days := int(inactivityDays.Int64)
		profile.InactivityDays = &days
	}
	if leadFollowupDays.Valid {
		days := int(leadFollowupDays.Int64)
		profile.LeadFollowupDays = &days
	}
	return profile, true, nil
}

// SaveBusinessIdentity writes the identity-and-channels section, creating the row when it is
// missing.
//
// It is one statement, so there is no partial section to undo: either the row carries the whole
// section or it carries the previous one. The social map is marshalled to the JSON object document
// the schema's json_valid CHECK expects (encoding/json sorts the keys, so the stored document is
// deterministic and two identical saves produce identical bytes).
func (r *ProfileRepo) SaveBusinessIdentity(ctx context.Context, identity domain.BusinessIdentity) error {
	links, err := marshalSocialLinks(identity.SocialLinks)
	if err != nil {
		return err
	}

	if _, err := r.db.ExecContext(ctx, saveBusinessIdentity,
		identity.Name,
		identity.Description,
		nullableText(identity.Phone),
		nullableText(identity.Email),
		nullableText(identity.WebsiteURL),
		nullableText(identity.OnlineStoreURL),
		links,
	); err != nil {
		return fmt.Errorf("repositorio del perfil del negocio: guardar los datos y canales: %w", err)
	}
	return nil
}

// UpdateBusinessAddress writes the address section, reporting found=false (and writing nothing) when
// the profile row does not exist yet.
//
// The bounds and the pair rule are the use case's (domain.BusinessProfileStore documents that split);
// what the schema enforces — the two ranges, and the CHECK of each column — is re-asserted by the
// file on the write, so an adapter called with coordinates out of range fails with the driver's
// constraint error and leaves the row untouched.
func (r *ProfileRepo) UpdateBusinessAddress(ctx context.Context, address domain.BusinessAddress) (bool, error) {
	lat, lng := nullableCoordinate(address.Lat), nullableCoordinate(address.Lng)

	result, err := r.db.ExecContext(ctx, updateBusinessAddress,
		nullableText(address.Address),
		lat,
		lng,
		nullableText(address.MapsURL),
	)
	if err != nil {
		return false, fmt.Errorf("repositorio del perfil del negocio: guardar la dirección: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio del perfil del negocio: contar la dirección escrita: %w", err)
	}
	return affected > 0, nil
}

// UpdateBusinessLoyalty writes the loyalty section — both thresholds, RF12's and RF23's — reporting
// found=false (and writing nothing) when the profile row does not exist yet. A nil value stores NULL
// and clears that threshold; the other column keeps the value the same submission carried.
func (r *ProfileRepo) UpdateBusinessLoyalty(ctx context.Context, loyalty domain.BusinessLoyalty) (bool, error) {
	inactivity, followUp := nullableDays(loyalty.InactivityDays), nullableDays(loyalty.LeadFollowupDays)

	result, err := r.db.ExecContext(ctx, updateBusinessLoyalty, inactivity, followUp)
	if err != nil {
		return false, fmt.Errorf("repositorio del perfil del negocio: guardar el umbral de fidelización: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("repositorio del perfil del negocio: contar el umbral escrito: %w", err)
	}
	return affected > 0, nil
}

// nullableDays maps an optional threshold onto its column: nil is NULL ("not configured"), never 0,
// which the schema's CHECK refuses.
func nullableDays(days *int) any {
	if days == nil {
		return nil
	}
	return *days
}

// parseSocialLinks reads the stored JSON object map. A document that is not an object of strings is
// an error and not an empty map: the schema's json_valid CHECK makes it unreachable from the product,
// so it means the file was edited by hand, and rendering "no links" over a document somebody wrote
// would silently hide their data.
func parseSocialLinks(stored string) (map[string]string, error) {
	links := make(map[string]string)
	if strings.TrimSpace(stored) == "" {
		// The column is NOT NULL DEFAULT '{}', so this is only reachable on a hand-written row.
		return links, nil
	}
	if err := json.Unmarshal([]byte(stored), &links); err != nil {
		return nil, fmt.Errorf("repositorio del perfil del negocio: las redes sociales guardadas no son un mapa de enlaces: %w", err)
	}
	return links, nil
}

// marshalSocialLinks serializes the map into the JSON object document the column stores. An empty
// (or nil) map is the schema's default '{}', never "" — a blank string would fail json_valid.
func marshalSocialLinks(links map[string]string) (string, error) {
	if len(links) == 0 {
		return "{}", nil
	}
	document, err := json.Marshal(links)
	if err != nil {
		return "", fmt.Errorf("repositorio del perfil del negocio: serializar las redes sociales: %w", err)
	}
	return string(document), nil
}
