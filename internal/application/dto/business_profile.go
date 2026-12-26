package dto

// This file is the cross-layer contract of the business profile (RF16: "perfil del negocio y
// canales"). Carriers only: the field rules, the role re-assertion and the Spanish sentences live
// in usecase.BusinessProfileAdmin, and the SQL in internal/repository/profile.go.
//
// The surface is per SECTION (the owner's decision, odd/tasks/internal-panel.md L36): a read of the
// whole row and one input per section — identity and channels, address, loyalty. That is what keeps
// a rejected section from discarding the other two, and it is why there is no "profile input" that
// would carry all of them at once.

// BusinessLink is one social link of the profile: the network's key and its URL.
//
// The schema stores the map as one JSON object ("instagram" → "https://instagram.com/…"), and this
// record is the pair materialized so no transport has to parse JSON. The list a read answers is
// ordered by network, so a document renders the same way twice.
type BusinessLink struct {
	// Network is the stored key, folded to lowercase ASCII by the use case that validated it.
	Network string

	// URL is the stored URL, verbatim as the owner wrote it.
	URL string
}

// BusinessLinkInput is one link as a form submits it: the network the person typed and its URL.
type BusinessLinkInput struct {
	Network string
	URL     string
}

// BusinessProfileRecord is the profile as the settings surface reads it.
//
// Configured is the honest answer of a row that does not exist yet: an installation whose owner has
// not saved the identity section has NO profile, and every string below is empty because the
// database holds nothing — not because the business is called "". The panel uses it to say so
// instead of rendering a page of empty fields as if they were stored values.
type BusinessProfileRecord struct {
	// Configured reports whether the business_profile row exists.
	Configured bool

	Name           string
	Description    string
	Phone          string
	Email          string
	WebsiteURL     string
	OnlineStoreURL string

	// Links is the social map as an ordered list (by network). Never nil in an answer: an empty
	// profile answers an empty slice.
	Links []BusinessLink

	Address string

	// Lat and Lng are the optional coordinates; nil is the column's NULL.
	Lat *float64
	Lng *float64

	// MapsURL is the link to the place on a map service.
	MapsURL string

	// InactivityDays is RF12's threshold; nil is "no reminder configured".
	InactivityDays *int

	// LeadFollowupDays is RF23's threshold: a sale ticket whose seller sent the purchase link and
	// that has seen no activity for more days than this earns one follow-up alert for the assigned
	// account. Nil is the column's NULL — "no follow-up configured" — the same distinction
	// InactivityDays makes.
	LeadFollowupDays *int
}

// BusinessIdentityInput is the identity-and-channels section as the form submits it
// (RF16: name, description, contact channels, web, social links, online store).
//
// Every text arrives VERBATIM: the use case trims, folds the network keys and validates the
// shapes, and its sentence is what the person reads. The transport only reports what it could not
// read as a number, and nothing here is a number.
type BusinessIdentityInput struct {
	Name           string
	Description    string
	Phone          string
	Email          string
	WebsiteURL     string
	OnlineStoreURL string

	// Links are the social rows as the form submitted them, in the order it submitted them. A row
	// with both cells empty is not a link and the use case skips it; a row with one cell filled is
	// a rejection, never a silently dropped half.
	Links []BusinessLinkInput
}

// BusinessAddressInput is the address section: the place, its optional coordinates and the map
// link.
//
// Lat and Lng are typed numbers here because the transport is what reads the decimal text; their
// RANGE and the pair rule are the use case's (the schema constrains each range, and "both or
// neither, and only with an address" is a rule the row does not declare).
type BusinessAddressInput struct {
	Address string
	Lat     *float64
	Lng     *float64
	MapsURL string
}

// BookingKindMinutesRecord is the per-class appointment durations of RF10 as the catalog screen
// reads them: the stored minutes of each class, or nil for a class the business never configured
// (the column's NULL, never zero).
//
// It is a record and not the port's map so no transport parses a map keyed by class names, and it
// is the section the catalog screen shows beside the items because both are the business's
// bookable offering.
type BookingKindMinutesRecord struct {
	// ServiceMin is service_min: the minutes of a face-to-face appointment at the premises.
	ServiceMin *int

	// OnsiteMin is onsite_min: the minutes of technical assistance at the client's place.
	OnsiteMin *int

	// DeliveryMin is delivery_min: the minutes of a delivery inside the business window.
	DeliveryMin *int
}

// BookingKindMinutesInput is the per-class durations section as a form submits it.
//
// A nil field is a class the submission left EMPTY: it is NOT a request to clear the column.
// domain.BookingProfileStore.SaveKindMinutes writes only the classes present in the map and leaves
// an absent class as it is, so an empty field means "no declarar esta clase" and an already stored
// value survives the submission.
type BookingKindMinutesInput struct {
	ServiceMin  *int
	OnsiteMin   *int
	DeliveryMin *int
}

// BusinessLoyaltyInput is the loyalty section: RF12's inactivity threshold and RF23's lead
// follow-up threshold.
//
// Nil is the column's NULL and means "no reminder configured" / "no follow-up configured" — the
// same distinction the schema makes — so the form can CLEAR a threshold instead of being unable to
// unset one. The two thresholds travel together because they are ONE section and one submission:
// the store writes both columns in a single statement, so a carrier that named only one of them
// would silently clear the other on every save.
type BusinessLoyaltyInput struct {
	InactivityDays *int

	// LeadFollowupDays is RF23's lead follow-up threshold; nil is "no follow-up configured".
	LeadFollowupDays *int
}
