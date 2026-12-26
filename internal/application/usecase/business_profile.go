package usecase

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of the business profile (RF16: "perfil del negocio y canales";
// PRD §3.7 `business_profile`): the read the settings screen shows and the three SECTION writes the
// owner's decision split it into (odd/tasks/internal-panel.md L36 — "el perfil se edita por
// secciones (datos, canales, dirección, fidelización) para que un rechazo no arrastre el resto").
//
// # Why the profile is a use case and not a pair of handlers
//
// Until this unit the row had ONE writer in code — the timezone bootstrap of RF10 — and no reader at
// all. Its columns are the business's public face: Hermes quotes the phone, the address, the web and
// the social links to a client who asks for them, and RF12's scheduler reads the inactivity
// threshold. A value that reaches a client over WhatsApp is a business decision, so it is validated
// here, in Spanish, with a code the transport branches on — never by the form and never by SQL.
//
// # The row, and the three sections
//
// business_profile is ONE row (the schema pins id = 1). The read is one; the writes are three, each
// naming only the columns its section owns (domain.BusinessProfileStore documents why a partial
// UPDATE is the safe choice and a read-modify-write is not). The consequence the person sees is the
// one L36 asked for: a rejected address leaves the identity and the threshold exactly as they were,
// because the address write never touched them.
//
// The identity section is the one that CREATES the row, because `name` is the only NOT NULL text
// column it declares. The other two therefore fail closed on an installation whose profile does not
// exist yet, with a sentence that says which section to complete first — inventing a business name
// to make an address storable is not this use case's job (the same rule SaveTimezone follows).
//
// # What is NOT here, and why
//
//   - the timezone: `setup --timezone` owns it (RF10, BusinessTimezoneStore). Two writers of one
//     column are two owners of the business's zone.
//   - the per-class durations are a SECTION of their own (ReadKindMinutes/SaveKindMinutes) that
//     writes through BookingProfileStore: the catalog screen edits them beside the items, they are
//     validated here with the 1..1440 rule, and the Owner-only rule is the profile's own.
//   - messenger_platform / messenger_id: the schema deferred those columns on purpose
//     (ddlBusinessProfile: the channel pairing lives in Hermes' runtime configuration), so there is
//     nothing to edit.
//   - The loyalty section carries the business's TWO scheduler thresholds (RF12's inactivity reminder
//     and RF23's lead follow-up) and nothing else; both are read by their own sweep and neither is
//     stored anywhere but `business_profile`.

const (
	// maxBusinessNameLen bounds the business name. The column has no CHECK, so this is the only
	// bound the value has, and a name is rendered in the panel, quoted by Hermes and stored once.
	maxBusinessNameLen = 120

	// maxBusinessTextLen bounds the description, which is prose Hermes quotes to a client.
	maxBusinessTextLen = 2000

	// maxBusinessPhoneLen bounds the phone. Its SHAPE is deliberately not validated: a phone is a
	// channel's business, the column is TEXT, and a format this product invented would reject legal
	// numbers (the same reasoning the client's verbatim phone follows).
	maxBusinessPhoneLen = 40

	// maxBusinessEmailLen is the RFC 5321 ceiling, the same bound the login and the accounts use.
	maxBusinessEmailLen = 320

	// maxBusinessURLLen bounds every published link (web, store, map, one per social network).
	maxBusinessURLLen = 500

	// maxBusinessAddressLen bounds the address. It is longer than a street name because the address
	// is what a client is told when they ask where the business is.
	maxBusinessAddressLen = 500

	// maxSocialNetworkLen bounds one social key. The schema treats the map as an open vocabulary
	// ("so the contact matrix can grow without a migration"), so the bound is a storage decision,
	// not a list of networks this product knows.
	maxSocialNetworkLen = 32

	// maxSocialLinks bounds how many networks one profile publishes. The schema declares no bound;
	// this one exists because an unbounded form is an unbounded JSON document in a single row, and
	// no real business publishes more than this many.
	maxSocialLinks = 20
)

// requireProfileReader re-asserts who may READ the profile: the business settings surface is the
// Owner and the Admin one (odd/tasks/internal-panel.md L36 fixes that gate for the whole screen, and
// RF16 puts the profile inside it). A staff member reads the business's public data through Hermes,
// never from the panel, and a client never sees this surface at all.
func requireProfileReader(caller auth.Caller) error {
	if caller.Role.CanManageWorkflows() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed, "tu rol no permite consultar el perfil del negocio.")
}

// requireProfileOwner re-asserts who may WRITE the profile. PRD §4.1's role matrix is the authority
// and it is explicit about the two roles: the Owner is "Configurar el negocio completo (perfil,
// catálogo, áreas, workflows) — por Telegram y panel" (PRD:331), while the Admin's row (PRD:330)
// describes the operation of the business and does NOT name the profile. The panel therefore draws the
// sections read-only for an Admin, and this rule is the one that decides it.
func requireProfileOwner(caller auth.Caller) error {
	if caller.Role == auth.RoleOwner {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed, "solo el Owner puede configurar el perfil del negocio.")
}

// BusinessProfileAdmin is the RF16 profile use case: one read and one write per section, plus the
// per-class durations section (RF10) that the catalog screen edits.
type BusinessProfileAdmin struct {
	profile   domain.BusinessProfileStore
	durations domain.BookingProfileStore
}

// NewBusinessProfileAdmin wires the use case. Both ports are fail-closed: without the profile store
// there is no profile to read and nothing to configure, and without the class-duration store the
// durations section could only fail on the request that needed it.
func NewBusinessProfileAdmin(profile domain.BusinessProfileStore, durations domain.BookingProfileStore) (*BusinessProfileAdmin, error) {
	if profile == nil {
		return nil, errors.New("perfil del negocio: se requiere un BusinessProfileStore para administrarlo")
	}
	if durations == nil {
		return nil, errors.New("perfil del negocio: se requiere un BookingProfileStore para administrar las duraciones por clase")
	}
	return &BusinessProfileAdmin{profile: profile, durations: durations}, nil
}

// ReadKindMinutes returns the per-class appointment durations the catalog screen pre-fills.
//
// The read rule is the profile's (Owner and Admin): the durations are part of the business
// settings the Admin may read. A class the business never configured answers nil, never zero.
func (uc *BusinessProfileAdmin) ReadKindMinutes(ctx context.Context, caller auth.Caller) (dto.BookingKindMinutesRecord, error) {
	if err := requireProfileReader(caller); err != nil {
		return dto.BookingKindMinutesRecord{}, err
	}
	minutes, err := uc.durations.LoadKindMinutes(ctx)
	if err != nil {
		return dto.BookingKindMinutesRecord{}, fmt.Errorf("perfil del negocio: leer las duraciones por clase: %w", err)
	}
	return bookingKindMinutesRecord(minutes), nil
}

// SaveKindMinutes writes the per-class durations the submission declared.
//
// The section is validated as a WHOLE before anything is written: every declared class must be
// 1..MaxBookingDurationMin, and a rejected value writes nothing at all — the port is never called.
// A class the form left empty arrives as nil and is ABSENT from the map, which the port leaves
// untouched (an empty field is "no declarar esta clase", not "borrarla").
//
// Like the address and loyalty sections it fails closed on an installation without a profile row:
// the durations live in business_profile, and creating that row is the identity section's job.
func (uc *BusinessProfileAdmin) SaveKindMinutes(ctx context.Context, caller auth.Caller, input dto.BookingKindMinutesInput) error {
	if err := requireProfileOwner(caller); err != nil {
		return err
	}

	kindMinutes, err := validateKindMinutes(input)
	if err != nil {
		return err
	}

	_, found, err := uc.profile.LoadBusinessProfile(ctx)
	if err != nil {
		return fmt.Errorf("perfil del negocio: verificar antes de guardar las duraciones por clase: %w", err)
	}
	if !found {
		return errProfileNotConfigured()
	}

	if len(kindMinutes) == 0 {
		return nil
	}
	if err := uc.durations.SaveKindMinutes(ctx, kindMinutes); err != nil {
		return fmt.Errorf("perfil del negocio: guardar las duraciones por clase: %w", err)
	}
	return nil
}

// bookingKindMinutesRecord maps the port's map onto the cross-layer record: an absent class is nil.
func bookingKindMinutesRecord(minutes map[domain.BookingKind]int) dto.BookingKindMinutesRecord {
	record := dto.BookingKindMinutesRecord{}
	if value, ok := minutes[domain.KindService]; ok {
		minutes := value
		record.ServiceMin = &minutes
	}
	if value, ok := minutes[domain.KindOnsite]; ok {
		minutes := value
		record.OnsiteMin = &minutes
	}
	if value, ok := minutes[domain.KindDelivery]; ok {
		minutes := value
		record.DeliveryMin = &minutes
	}
	return record
}

// validateKindMinutes applies the 1..MaxBookingDurationMin rule to every declared class and answers
// the map the port takes. An empty field is absent, never a zero.
func validateKindMinutes(input dto.BookingKindMinutesInput) (map[domain.BookingKind]int, error) {
	kindMinutes := make(map[domain.BookingKind]int, 3)
	for _, field := range []struct {
		kind  domain.BookingKind
		value *int
	}{
		{domain.KindService, input.ServiceMin},
		{domain.KindOnsite, input.OnsiteMin},
		{domain.KindDelivery, input.DeliveryMin},
	} {
		if field.value == nil {
			continue
		}
		if err := validateClassDuration(field.kind, *field.value); err != nil {
			return nil, err
		}
		kindMinutes[field.kind] = *field.value
	}
	return kindMinutes, nil
}

// validateClassDuration is the duration range rule (1..MaxBookingDurationMin) phrased for the class
// the person is editing: the sentence names the class so the fix is obvious.
func validateClassDuration(kind domain.BookingKind, minutes int) error {
	if minutes < 1 {
		return invalidBusinessProfileError(fmt.Sprintf(
			"la duración de la clase %s tiene que ser mayor que cero minutos.", kind.Label()))
	}
	if minutes > domain.MaxBookingDurationMin {
		return invalidBusinessProfileError(fmt.Sprintf(
			"la duración de la clase %s no puede superar los %d minutos (un día).",
			kind.Label(), domain.MaxBookingDurationMin))
	}
	return nil
}

// Read returns the profile the settings screen renders.
//
// A missing row is NOT an error and not an invented profile: the record answers Configured=false and
// every field empty, which is the database's honest state. The panel says so and offers the identity
// section, which is the one that creates the row.
func (uc *BusinessProfileAdmin) Read(ctx context.Context, caller auth.Caller) (dto.BusinessProfileRecord, error) {
	if err := requireProfileReader(caller); err != nil {
		return dto.BusinessProfileRecord{}, err
	}

	profile, found, err := uc.profile.LoadBusinessProfile(ctx)
	if err != nil {
		return dto.BusinessProfileRecord{}, fmt.Errorf("perfil del negocio: leer: %w", err)
	}
	if !found {
		return dto.BusinessProfileRecord{Links: []dto.BusinessLink{}}, nil
	}
	return profileRecord(profile), nil
}

// SaveIdentity writes the identity-and-channels section, creating the profile row when it does not
// exist yet, and answers the profile as it is stored afterwards.
//
// The section is validated as a whole before anything is written: a blank name, an address-shaped
// typo in the email, a link without http(s), a half-filled social row or the same network twice
// rejects the section and writes nothing at all.
func (uc *BusinessProfileAdmin) SaveIdentity(ctx context.Context, caller auth.Caller, input dto.BusinessIdentityInput) (dto.BusinessProfileRecord, error) {
	if err := requireProfileOwner(caller); err != nil {
		return dto.BusinessProfileRecord{}, err
	}

	identity, err := validateBusinessIdentity(input)
	if err != nil {
		return dto.BusinessProfileRecord{}, err
	}
	if err := uc.profile.SaveBusinessIdentity(ctx, identity); err != nil {
		return dto.BusinessProfileRecord{}, fmt.Errorf("perfil del negocio: guardar los datos y canales: %w", err)
	}
	return uc.reload(ctx)
}

// SaveAddress writes the address section: the place, its optional coordinates and the map link.
//
// The section fails closed on a profile that does not exist yet (found=false from the store), which
// is the honest answer: the row is what the address lives in, and creating it needs the business
// name the identity section owns.
func (uc *BusinessProfileAdmin) SaveAddress(ctx context.Context, caller auth.Caller, input dto.BusinessAddressInput) (dto.BusinessProfileRecord, error) {
	if err := requireProfileOwner(caller); err != nil {
		return dto.BusinessProfileRecord{}, err
	}

	address, err := validateBusinessAddress(input)
	if err != nil {
		return dto.BusinessProfileRecord{}, err
	}

	found, err := uc.profile.UpdateBusinessAddress(ctx, address)
	if err != nil {
		return dto.BusinessProfileRecord{}, fmt.Errorf("perfil del negocio: guardar la dirección: %w", err)
	}
	if !found {
		return dto.BusinessProfileRecord{}, errProfileNotConfigured()
	}
	return uc.reload(ctx)
}

// SaveLoyalty writes the loyalty section: RF12's inactivity threshold and RF23's lead follow-up one.
//
// An empty field stores NULL and CLEARS that threshold — "no reminder configured" — which the schema
// keeps distinct from any positive number: a business that does not want one of the two reminders must
// be able to say so, and 0 would be a value the columns refuse. The two values travel together because
// the store writes both columns in ONE statement: a submission that carried only one of them would
// silently clear the other.
func (uc *BusinessProfileAdmin) SaveLoyalty(ctx context.Context, caller auth.Caller, input dto.BusinessLoyaltyInput) (dto.BusinessProfileRecord, error) {
	if err := requireProfileOwner(caller); err != nil {
		return dto.BusinessProfileRecord{}, err
	}

	loyalty, err := validateBusinessLoyalty(input)
	if err != nil {
		return dto.BusinessProfileRecord{}, err
	}

	found, err := uc.profile.UpdateBusinessLoyalty(ctx, loyalty)
	if err != nil {
		return dto.BusinessProfileRecord{}, fmt.Errorf("perfil del negocio: guardar el umbral de fidelización: %w", err)
	}
	if !found {
		return dto.BusinessProfileRecord{}, errProfileNotConfigured()
	}
	return uc.reload(ctx)
}

// reload answers the profile as it is stored after a write. It is a read and not an echo of the
// input: the record a screen renders is the database's answer, so a value the adapter normalized,
// a CHECK it accepted and a NULL it stored are what the person sees.
func (uc *BusinessProfileAdmin) reload(ctx context.Context) (dto.BusinessProfileRecord, error) {
	profile, found, err := uc.profile.LoadBusinessProfile(ctx)
	if err != nil {
		return dto.BusinessProfileRecord{}, fmt.Errorf("perfil del negocio: releer después de guardar: %w", err)
	}
	if !found {
		// The write just reported success, so a missing row here is a defect of the adapter, not a
		// state of the business.
		return dto.BusinessProfileRecord{}, errors.New("perfil del negocio: la fila no existe después de escribirla")
	}
	return profileRecord(profile), nil
}

// profileRecord maps the domain entity onto the cross-layer record, with the social map
// materialized as a list ordered by network (a document must render the same way twice).
func profileRecord(profile domain.BusinessProfile) dto.BusinessProfileRecord {
	links := make([]dto.BusinessLink, 0, len(profile.SocialLinks))
	for network, address := range profile.SocialLinks {
		links = append(links, dto.BusinessLink{Network: network, URL: address})
	}
	sort.Slice(links, func(i, j int) bool { return links[i].Network < links[j].Network })

	return dto.BusinessProfileRecord{
		Configured:       true,
		Name:             profile.Name,
		Description:      profile.Description,
		Phone:            profile.Phone,
		Email:            profile.Email,
		WebsiteURL:       profile.WebsiteURL,
		OnlineStoreURL:   profile.OnlineStoreURL,
		Links:            links,
		Address:          profile.Address,
		Lat:              profile.Lat,
		Lng:              profile.Lng,
		MapsURL:          profile.MapsURL,
		InactivityDays:   profile.InactivityDays,
		LeadFollowupDays: profile.LeadFollowupDays,
	}
}

// errProfileNotConfigured is the rejection of the two sections that cannot create the row.
func errProfileNotConfigured() error {
	return newSemanticError(CodeBusinessProfileNotConfigured,
		"el perfil del negocio todavía no está configurado: guardá primero la sección de datos y canales, que es la que lo crea.")
}

// validateBusinessIdentity trims every text, folds the social keys and applies the section's rules,
// answering the entity the port stores. A rejected field names itself: the person has to know which
// one to fix without parsing the sentence.
func validateBusinessIdentity(input dto.BusinessIdentityInput) (domain.BusinessIdentity, error) {
	identity := domain.BusinessIdentity{
		Name:           trimText(input.Name),
		Description:    trimText(input.Description),
		Phone:          trimText(input.Phone),
		Email:          trimText(input.Email),
		WebsiteURL:     trimText(input.WebsiteURL),
		OnlineStoreURL: trimText(input.OnlineStoreURL),
	}

	if identity.Name == "" {
		return domain.BusinessIdentity{}, invalidBusinessProfileError("el nombre del negocio es obligatorio.")
	}

	lengths := []struct {
		label string
		value string
		limit int
	}{
		{"el nombre del negocio", identity.Name, maxBusinessNameLen},
		{"la descripción del negocio", identity.Description, maxBusinessTextLen},
		{"el teléfono del negocio", identity.Phone, maxBusinessPhoneLen},
		{"el email del negocio", identity.Email, maxBusinessEmailLen},
		{"el sitio web del negocio", identity.WebsiteURL, maxBusinessURLLen},
		{"la tienda online del negocio", identity.OnlineStoreURL, maxBusinessURLLen},
	}
	for _, field := range lengths {
		if err := checkBusinessTextLength(field.label, field.value, field.limit); err != nil {
			return domain.BusinessIdentity{}, err
		}
	}

	if err := validateBusinessEmail(identity.Email); err != nil {
		return domain.BusinessIdentity{}, err
	}
	if err := validateBusinessURL("el sitio web del negocio", identity.WebsiteURL); err != nil {
		return domain.BusinessIdentity{}, err
	}
	if err := validateBusinessURL("la tienda online del negocio", identity.OnlineStoreURL); err != nil {
		return domain.BusinessIdentity{}, err
	}

	links, err := validateSocialLinks(input.Links)
	if err != nil {
		return domain.BusinessIdentity{}, err
	}
	identity.SocialLinks = links
	return identity, nil
}

// validateBusinessAddress trims the place and applies the coordinate rules the ROW does not declare:
// the schema constrains each range separately, while "the two travel as a pair, and only with an
// address" is a rule of the business's data (a lone latitude says nothing, and a point nobody can be
// told about is worse than no point).
func validateBusinessAddress(input dto.BusinessAddressInput) (domain.BusinessAddress, error) {
	address := domain.BusinessAddress{
		Address: trimText(input.Address),
		Lat:     input.Lat,
		Lng:     input.Lng,
		MapsURL: trimText(input.MapsURL),
	}

	if err := checkBusinessTextLength("la dirección del negocio", address.Address, maxBusinessAddressLen); err != nil {
		return domain.BusinessAddress{}, err
	}
	if err := validateBusinessURL("el enlace del mapa", address.MapsURL); err != nil {
		return domain.BusinessAddress{}, err
	}

	switch {
	case address.Lat == nil && address.Lng == nil:
		// Neither: the address is a place written in words, which is the common case.
	case address.Lat == nil || address.Lng == nil:
		return domain.BusinessAddress{}, invalidBusinessProfileError(
			"las coordenadas van juntas: completá la latitud y la longitud, o dejá las dos vacías.")
	case address.Address == "":
		return domain.BusinessAddress{}, invalidBusinessProfileError(
			"las coordenadas necesitan una dirección: sin ella, el cliente no sabe a dónde ir.")
	case *address.Lat < -90 || *address.Lat > 90:
		return domain.BusinessAddress{}, invalidBusinessProfileError(
			"la latitud tiene que estar entre -90 y 90.")
	case *address.Lng < -180 || *address.Lng > 180:
		return domain.BusinessAddress{}, invalidBusinessProfileError(
			"la longitud tiene que estar entre -180 y 180.")
	}
	return address, nil
}

// validateBusinessLoyalty applies the two thresholds' bound: the schema declares `NULL OR > 0` for both
// columns and nothing else, so a ceiling here would be a product decision nobody made. Nil (the empty
// field) means "not configured".
//
// Each threshold names itself in its own sentence: the person reading the section has to know which of
// the two fields to fix, and the two rules are independent — a valid inactivity threshold does not
// excuse a zero-day follow-up. A rejection refuses the SECTION, so neither column is written.
func validateBusinessLoyalty(input dto.BusinessLoyaltyInput) (domain.BusinessLoyalty, error) {
	if input.InactivityDays != nil && *input.InactivityDays <= 0 {
		return domain.BusinessLoyalty{}, invalidBusinessProfileError(
			"el umbral de inactividad tiene que ser un número entero de días mayor que cero; dejalo vacío para no enviar recordatorios.")
	}
	if input.LeadFollowupDays != nil && *input.LeadFollowupDays <= 0 {
		return domain.BusinessLoyalty{}, invalidBusinessProfileError(
			"el umbral de seguimiento de leads tiene que ser un número entero de días mayor que cero; dejalo vacío para no enviar seguimientos.")
	}
	return domain.BusinessLoyalty{
		InactivityDays:   input.InactivityDays,
		LeadFollowupDays: input.LeadFollowupDays,
	}, nil
}

// validateSocialLinks turns the submitted rows into the stored map. The empty row the form always
// renders is not a link and is skipped; HALF a row is a rejection, never a silently dropped value
// (the person would believe a link was saved). Keys are folded to lowercase ASCII, because
// "Instagram" and "instagram" are one network and the map has one slot per network.
func validateSocialLinks(inputs []dto.BusinessLinkInput) (map[string]string, error) {
	links := make(map[string]string, len(inputs))
	for _, input := range inputs {
		network := strings.ToLower(trimText(input.Network))
		address := trimText(input.URL)
		switch {
		case network == "" && address == "":
			continue
		case network == "":
			return nil, invalidBusinessProfileError(
				"cada red social necesita su nombre y su enlace: completá el nombre de la red.")
		case address == "":
			return nil, invalidBusinessProfileError(
				"cada red social necesita su nombre y su enlace: completá el enlace de la red.")
		}

		if err := checkBusinessTextLength("el nombre de la red social", network, maxSocialNetworkLen); err != nil {
			return nil, err
		}
		if !isSocialNetworkKey(network) {
			return nil, invalidBusinessProfileError(
				"el nombre de la red social solo puede tener letras, números, guiones y guiones bajos.")
		}
		if _, repeated := links[network]; repeated {
			return nil, invalidBusinessProfileError(fmt.Sprintf(
				"la red social '%s' está repetida: dejá una sola fila por red.", network))
		}
		if err := validateBusinessURL("el enlace de la red social", address); err != nil {
			return nil, err
		}
		links[network] = address
	}

	if len(links) > maxSocialLinks {
		return nil, invalidBusinessProfileError(fmt.Sprintf(
			"el perfil no puede publicar más de %d redes sociales.", maxSocialLinks))
	}
	return links, nil
}

// validateBusinessEmail refuses the addresses that cannot be one, and accepts every other shape: the
// business's contact address is quoted to a client, not used as a login, so the rules are the shape
// ones (one arroba, no whitespace, bounded) and nothing about deliverability.
func validateBusinessEmail(address string) error {
	if address == "" {
		// Optional: a business with no published e-mail is a valid business.
		return nil
	}
	switch {
	case strings.ContainsAny(address, " \t\r\n"):
		return invalidBusinessProfileError("el email del negocio no puede tener espacios.")
	case strings.Count(address, "@") != 1:
		return invalidBusinessProfileError(
			"el email del negocio no es válido: escribí una dirección con una sola arroba.")
	}
	parts := strings.SplitN(address, "@", 2)
	if parts[0] == "" || parts[1] == "" {
		return invalidBusinessProfileError(
			"el email del negocio no es válido: faltan la parte anterior o la posterior a la arroba.")
	}
	return nil
}

// validateBusinessURL refuses a published link that is not one: the scheme is http or https, the raw
// text carries no whitespace or control character, and the host is a real one (DNS labels or an IP),
// because the URL is handed to a client who is expected to open it. An empty value is "not published"
// and is left to the caller's optional rule.
//
// url.Parse alone is too permissive for a value quoted to a client: it accepts a space inside a PATH
// and hosts that are not hosts at all (a leading hyphen, an underscore, an empty label). The check
// below closes both shapes and keeps the same single sentence the person reads.
func validateBusinessURL(label, value string) error {
	if value == "" {
		return nil
	}
	if containsSpaceOrControl(value) {
		return invalidBusinessURLError(label)
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return invalidBusinessURLError(label)
	}
	if !validBusinessURLHost(parsed.Hostname()) {
		return invalidBusinessURLError(label)
	}
	return nil
}

// invalidBusinessURLError is the one sentence every malformed link answers, naming the field.
func invalidBusinessURLError(label string) error {
	return invalidBusinessProfileError(fmt.Sprintf(
		"%s tiene que ser un enlace completo, con http:// o https://.", label))
}

// containsSpaceOrControl reports whether the raw value carries a whitespace or control character
// anywhere: a URL that will be quoted verbatim to a client is one token, and a space in the path is
// as broken as one in the host.
func containsSpaceOrControl(value string) bool {
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// validBusinessURLHost reports whether a parsed host is a real one: an IPv4/IPv6 literal or a DNS
// name made of alphanumeric-and-hyphen labels that neither start nor end with a hyphen. An empty
// host, an empty label ("a..b") and characters outside that alphabet (an underscore, a space) are
// refused.
func validBusinessURLHost(host string) bool {
	if host == "" {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			switch {
			case c >= 'a' && c <= 'z':
			case c >= 'A' && c <= 'Z':
			case c >= '0' && c <= '9':
			case c == '-':
			default:
				return false
			}
		}
	}
	return true
}

// isSocialNetworkKey reports whether the folded key is one of the ASCII characters the stored map
// accepts: letters, digits, hyphens and underscores. Anything else (spaces inside, a slash, an
// accent) is a typo or an attempt to name something the contact matrix is not.
func isSocialNetworkKey(network string) bool {
	for _, r := range network {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '-' || r == '_':
		default:
			return false
		}
	}
	return network != ""
}

// checkBusinessTextLength rejects a section field over its bound, naming it in Spanish.
func checkBusinessTextLength(label, value string, limit int) error {
	if utf8.RuneCountInString(value) > limit {
		return invalidBusinessProfileError(fmt.Sprintf("%s no puede superar los %d caracteres.", label, limit))
	}
	return nil
}

// invalidBusinessProfileError builds a field-level rejection of the profile with its own class: the
// transport branches on the code, and a human reads the prose.
func invalidBusinessProfileError(message string) error {
	return newSemanticError(CodeInvalidBusinessProfile, message)
}
