package db

import (
	"fmt"

	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the canonical schema of the product: the only place where DDL
// exists (AGENTS.md boundary contract 3). Everything here is append-only —
// a later phase adds a NEW numbered migration and never edits a step that
// production databases have already applied.

// The seeded, fixed F1 artifacts. They are constants rather than literals in
// the seed migration because later work (T8 creates the demo ticket) must be
// able to reference them without duplicating string literals, and because a
// stable identifier keeps independent databases comparable.
const (
	// TicketTypeConsultaID is the internal UUID of the single F1 ticket type.
	// It is a fixed synthetic UUID (not generated at seed time) so a row
	// reference stays valid across backups, restores and re-seeded databases.
	TicketTypeConsultaID = "00000000-0000-4000-8000-000000000001"

	// TicketTypeConsultaName is the fixed F1 ticket type: the demo contact
	// type ('consulta' of the PRD's seed templates).
	TicketTypeConsultaName = "consulta"

	// TicketStateInitial is the state a new ticket starts in. F1 has no
	// workflow engine (F2 owns ticket_states/ticket_transitions), so the
	// initial state is this column default.
	TicketStateInitial = "nuevo"

	// TicketTypeVentaID is the internal UUID of the F2 'venta' ticket type
	// (PRD §3.7: "'venta': nuevo → contactado → presupuestado →
	// cerrado/perdido, área Ventas con round-robin"). Like the F1 type, it is a
	// fixed synthetic UUID so a row reference stays valid across backups and
	// restores.
	TicketTypeVentaID = "00000000-0000-4000-8000-000000000002"

	// TicketTypeVentaName is the name of the F2 'venta' ticket type.
	TicketTypeVentaName = "venta"

	// AreaVentasID is the internal UUID of the seeded 'Ventas' area (RF7), the
	// area the 'venta' ticket type declares as its default. Fixed for the same
	// reason the seeded types are.
	AreaVentasID = "00000000-0000-4000-8000-000000000101"

	// AreaVentasName is the name of the seeded area.
	AreaVentasName = "Ventas"
)

// The F1 state vocabulary and its mapped F2 vocabulary, as used by the
// conversion of the existing 'consulta' tickets in migration 5.
//
// F1 had no workflow engine: `tickets.state` was free text carrying one of three
// values (dto.TicketState*), and the DDL never constrained them. F2 turns states
// into rows per type, so every stored value must name a declared state of its
// type's config. The 'consulta' template of PRD §3.7 ("'consulta': nuevo →
// atendido → resuelto") keeps two of the three F1 names and renames the
// terminal one, and that is the only data change the conversion needs:
//
//	nuevo    → nuevo     (same name, no row to touch)
//	atendido → atendido  (same name, no row to touch)
//	cerrado  → resuelto  (the terminal state of the template; one UPDATE)
//
// 'resuelto' is the template's terminal state and 'cerrado' was F1's, so the
// mapped ticket keeps its meaning: the conversation ended. Nothing else in the
// product keys on the old value — since F2 T3 the note guard and the listing
// filters derive "open/closed" from the type's configured transitions
// (internal/repository/tickets.go, ticketIsOpen), with zero state literals in
// SQL; no dto carries a closed state anymore.
const (
	// f1StateClosed is the F1 terminal state, the only F1 value with no
	// same-name state in the 'consulta' template.
	f1StateClosed = "cerrado"

	// consultaStateResolved is the terminal state of the 'consulta' template.
	consultaStateResolved = "resuelto"
)

// migration is one numbered, append-only step. Its DDL (statements) and its
// data writes (seeds) run in order inside a single transaction together with
// the schema_migrations row that records the step, so a database is never left
// at a half-applied version.
//
// The two lists exist so that product data can NEVER be interpolated into SQL
// text: a DDL statement is static (constants composed at compile time), while
// a seed carries its values as bound arguments. Rider R2-004 (review
// 31ae9e99067acc33) is the reason this split is structural instead of a
// convention — the F1 seed used to concatenate its identifiers straight into
// the INSERT, and the next migration author would have copied the pattern with
// genuinely dynamic data.
type migration struct {
	version int

	// statements are the static DDL statements of the step, run first.
	statements []string

	// seeds are the data statements of the step, run after the DDL: a seed may
	// reference a table created in the same step.
	seeds []seedStatement
}

// seedStatement is one data statement of a migration, with its values bound by
// placeholder. The values live in args, never in sql: there is no seam through
// which a future author could concatenate a dynamic value into the text.
type seedStatement struct {
	sql  string
	args []any
}

// migrations is the ordered sequence of schema steps this binary knows. The
// runner validates that versions are exactly 1..N with no gaps and refuses any
// database that reports a version outside this list (migrate.go).
//
// To extend the schema: append a new entry with the next version number. Do
// not reorder, renumber, or rewrite an existing entry, and do not add
// down-migrations (see migrate.go for the rationale).
var migrations = []migration{
	{
		version: 1,
		statements: []string{
			ddlAccounts,
			ddlAccountsEmailIndex,
			ddlClients,
			ddlClientsEmailIndex,
			ddlBusinessProfile,
			ddlCatalogItems,
			ddlTicketTypes,
			ddlTickets,
			ddlTicketsClientTypeIndex,
			ddlTicketsAssigneeIndex,
			ddlTicketEvents,
			ddlTicketEventsTicketIndex,
		},
	},
	{
		// Seed step: the single fixed ticket type of F1. It is separated from
		// the DDL step so a future phase can add its seed templates without
		// touching an applied migration.
		version: 2,
		seeds: []seedStatement{
			{sql: seedTicketTypeConsulta, args: []any{TicketTypeConsultaID, TicketTypeConsultaName}},
		},
	},
	{
		// RF4 catalog search (T7): the FTS5 index over every field Hermes needs
		// to answer "¿tenés X?" from a description of the problem rather than
		// from the item's name alone, plus the triggers that keep it in sync
		// with catalog_items.
		//
		// Additive only: the base table landed in step 1, the search surface is
		// an index on top of it, and catalog data is never seeded (the Owner
		// creates it through the RF4 tools).
		version: 3,
		statements: []string{
			ddlCatalogItemsFTS,
			ddlCatalogItemsFTSInsert,
			ddlCatalogItemsFTSUpdate,
			ddlCatalogItemsFTSDelete,
		},
	},
	{
		// Migration 4: the ticket activity index. The list views order by
		// updated_at DESC, id; without this index that order is a full scan plus a
		// sort over every ticket, which is fine at a few thousand rows and wrong at
		// the declared ceiling (100k). Measured at the ceiling with the index: 59ms
		// for either view, instrumented. Additive only.
		//
		// Known limit (R3-coverage-scope follow-up): the single list statement keeps
		// its `(? = '' OR client_id = ?)` disjunct, so SQLite cannot use the index
		// for the client view's seek — splitting the two views into two statements
		// measured 14ms/2.4ms. Deferred deliberately: one statement is the current
		// documented contract, and the index alone already clears the budget.
		version: 4,
		statements: []string{
			ddlTicketsActivityIndex,
		},
	},
	{
		// Migration 5: the configurable workflow of F2 (PRD §3.7, RF6/RF7) and the
		// alert queue (RF11).
		//
		// Additive only, in the order the foreign keys demand: the areas exist
		// before anything references them, the config tables accompany the columns
		// the F1 DDL reserved for them (ticket_types.default_area_id,
		// tickets.area_id/deadline_at/closed_at), and the alert queue arrives with
		// the scheduler skeleton of T6.
		//
		// The seeds are generated from the domain templates (domain.VentaTemplate,
		// domain.ConsultaTemplate) instead of restating the pipelines here: the seed
		// and the engine that executes the config are then the same data, so a
		// template edit cannot leave a shipped database behind. The 'consulta' type
		// already exists (migration 2) and is CONVERTED, not re-created; see
		// f1StateClosed for the state mapping of its existing tickets.
		version: 5,
		statements: []string{
			ddlAreas,
			ddlAreasAccounts,
			ddlTicketTypesDefaultArea,
			ddlTicketTypesInitialState,
			ddlTicketStates,
			ddlTicketTransitions,
			ddlAlerts,
			ddlAlertsPendingIndex,
			ddlTicketsAreaID,
			ddlTicketsDeadlineAt,
			ddlTicketsClosedAt,
		},
		seeds: workflowSeedStatements(),
	},
	{
		// Migration 6: bookings on bookable staff (RF10, PRD §3.7) — the F3 schema.
		//
		// Additive only: the two bookable-staff columns of accounts (is_bookable,
		// buffer_min), three new tables (weekly availability, exceptions in both
		// directions, and the appointments themselves) plus the four nullable
		// duration columns of business_profile. Every table references rows that
		// exist since migration 1 (accounts, clients, catalog_items), so the step has
		// no ordering constraint beyond its own creation order; the accounts ALTERs
		// still run first because the rest of the feature keys on "who is bookable"
		// and on the staff's buffer.
		//
		// What the file deliberately does NOT express: the no-overbooking rule ("dos
		// reservas activas no pueden solaparse para el mismo staff agendable"). It is
		// a range exclusion over a filtered subset — SQLite has no exclusion
		// constraint — so it is enforced by the insert of the booking store inside one
		// transaction (domain.BookingStore contract, T3), which reports the collision
		// and writes nothing. The file makes every input that check needs storable
		// and indexable.
		version: 6,
		statements: []string{
			ddlAccountsIsBookable,
			ddlAccountsBufferMin,
			ddlSchedules,
			ddlHoursExceptions,
			ddlHoursExceptionsAccountDateIndex,
			ddlBookings,
			ddlBookingsAccountStartIndex,
			ddlBookingsClientIndex,
			ddlBookingsStateIndex,
			ddlBusinessProfileServiceMin,
			ddlBusinessProfileOnsiteMin,
			ddlBusinessProfileDeliveryMin,
			ddlBusinessProfileDefaultDeliveryMin,
		},
	},
	{
		// Migration 7: the business timezone (RF10, T4a).
		//
		// One additive statement: a nullable column on the single-row profile. It is
		// a step of its own rather than an edit of migration 6 because migration 6 is
		// already applied in production files, and the sequence is append-only (a
		// later phase adds a new numbered step, never edits one that ran).
		//
		// Why the business, not the deployment: the appointments of RF10 are wall
		// times in the business's zone, and the installation describes one business.
		// The zone therefore travels with the data (backup, restore, migration)
		// instead of with the container's TZ, which is why the value is a column and
		// not an environment variable. NULL keeps "not configured" distinct from
		// UTC — see ddlBusinessProfileTimezone.
		//
		// Nothing reads it yet in production: T4a ships the storage, its port, the
		// bootstrap subcommand and the startup resolution. The booking tools that
		// reject on an unset zone arrive with T4b.
		version: 7,
		statements: []string{
			ddlBusinessProfileTimezone,
		},
	},
	{
		// Migration 8: the client's own address (RF10, T7).
		//
		// Three additive statements on clients, the columns the F1 comment deferred:
		// the place a client shared over WhatsApp, which the address pre-fill of
		// RF10 reads when a domicilio or a delivery is booked without one ("Dirección:
		// bookings.address con pre-carga opcional desde clients.default_address (+
		// coordenadas si el Cliente compartió su ubicación por WhatsApp; la live
		// location nunca se almacena)").
		//
		// It is a step of its own rather than an edit of migration 1 because that step
		// is applied in production files and the sequence is append-only. NULL means
		// "the client never shared one", which is what almost every row starts as: the
		// columns arrive without a value, and the pre-fill treats their absence as
		// "nothing to pre-fill" instead of as a place at (0,0).
		//
		// The three invariants of the bookings row travel with them (a coordinate pair,
		// its ranges, and coordinates only with an address), so a place is never half
		// stored wherever it is written from.
		version: 8,
		statements: []string{
			ddlClientsDefaultAddress,
			ddlClientsDefaultLat,
			ddlClientsDefaultLng,
		},
	},
	{
		// Migration 9: the panel's server-side session (F4, RF13) and the login
		// backoff state.
		//
		// Two additive tables, in the order their foreign keys demand: `sessions`
		// references accounts (migration 1) and `login_attempts` references nothing.
		// Both exist because RF13 asks for a login whose state survives the process:
		// "sesión en SQLite" for the first, and a rate-limit/backoff that a restart
		// must not reset for the second (in-memory state is exactly what an attacker
		// who exhausted the gate would pay for).
		//
		// What the file deliberately does NOT express: the inactivity rule. The table
		// stores `last_seen_at`; whether a session is still valid is
		// domain.Session's decision (last_seen_at plus SessionInactivityTTL), taken
		// from the value this step stores. Keeping the rule out of the DDL is what
		// leaves exactly one owner for each expiry.
		version: 9,
		statements: []string{
			ddlSessions,
			ddlSessionsAccountIndex,
			ddlLoginAttempts,
			ddlLoginAttemptsIdentifierIndex,
		},
	},
	{
		// Migration 10: RF18's single-owner invariant, as a constraint rather than a
		// convention. `setup --create-owner` (F4 T3) is the only writer of `accounts`, and
		// RF18 forbids a second owner; a partial UNIQUE index is the one form of that rule
		// no writer can interleave around.
		//
		// Additive only: an index over a table that migration 1 created, with no row to
		// rewrite and nothing to backfill — no database can carry two owners when it runs,
		// because before this step nothing in production wrote an accounts row at all.
		version: 10,
		statements: []string{
			ddlAccountsSingleOwnerIndex,
		},
	},
	{
		// Migration 11: the client merge (F4 T7, RF3).
		//
		// Additive on purpose: one nullable column and one new table, with no row to
		// rewrite and nothing to backfill. `merged_into` is NULL for every client this
		// database already has, which is exactly the truth — no merge has happened yet.
		//
		// The column could not be declared in ddlClients: that declaration is migration
		// 1, applied databases never re-read it, and an ALTER is the only way a
		// self-referencing foreign key reaches an existing file. The same reason
		// migration 8 added the client address by ALTER instead of editing it.
		version: 11,
		statements: []string{
			ddlClientsMergedInto,
			ddlClientsMergedIntoIndex,
			ddlClientMerges,
		},
	},
	{
		// Migration 12: the read model of RF17's operational dashboard (F4 T8).
		//
		// Three additive indexes, no row to rewrite and nothing to backfill: every
		// ticket this database already holds stays byte for byte as it was, and the
		// step only makes the four aggregates of the dashboard answerable without a
		// full table scan.
		//
		// Additive is not free, and the cost is the write side: each INSERT of a
		// ticket now maintains two more B-tree entries plus one only for the rows
		// its predicate covers. That is the price of not scanning 100k rows per
		// dashboard, and it is documented per index below.
		//
		// A FOURTH index on deadline_at was written first and removed after being
		// measured: EXPLAIN QUERY PLAN over a populated file (4k tickets, no
		// ANALYZE — this product never runs it) shows BOTH overdue aggregates
		// reading tickets_open_idx and filtering the deadline per row, so the extra
		// index was write cost with no reader. If the aggregate ever needs that
		// access path, the lever is the statement, not another index.
		version: 12,
		statements: []string{
			ddlTicketsOpenIndex,
			ddlTicketsCreatedIndex,
			ddlTicketsClosedIndex,
		},
	},
}

// Timestamps: ISO-8601 UTC with millisecond precision. Lexicographic order
// equals chronological order, and the explicit Z removes any ambiguity about
// the zone the value was written in.
const timestampDefault = `strftime('%Y-%m-%dT%H:%M:%fZ','now')`

// ddlAccounts is the single source of internal identity: panel login and MCP
// caller resolution (PRD §3.7, §3.8).
//
// Deferred columns, and why:
//   - telegram_pending — future Telegram binding by telegram_user_id with
//     Owner/Admin approval; F1 resolves the internal bot by phone.
//
// The two bookable-staff columns of RF10 (is_bookable, buffer_min) are NOT
// deferred any more: they arrived with migration 6 (F3) and are added by their
// own ALTERs in that step, never by editing this declaration.
//
// password_hash is nullable on purpose: the column exists in F1 so the schema
// is stable, but only F4's `setup --create-owner` writes an argon2id hash. A
// NULL hash means "cannot log in yet", never "no password required" — the
// panel (F4) must treat NULL as a failed credential, not as an empty one.
//
// The role CHECK mirrors auth.Role exactly (owner/admin/staff/client) so the
// database cannot drift from the Go enum. F1 only writes the internal roles;
// final clients are `clients` rows with the implicit role client.
const ddlAccounts = `
CREATE TABLE accounts (
    id            TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    phone         TEXT UNIQUE,
    email         TEXT NOT NULL UNIQUE,
    password_hash TEXT,
    role          TEXT NOT NULL CHECK (role IN ('owner','admin','staff','client')),
    is_active     INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    display_name  TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    updated_at    TEXT NOT NULL DEFAULT (` + timestampDefault + `)
)`

// ddlAccountsEmailIndex makes the login identifier UNIQUE case-insensitively.
// The plain UNIQUE on the column only folds at the BINARY collation, so
// 'Owner@Example.com' and 'owner@example.com' could both exist while the
// resolver matches e-mail case-insensitively — two rows would share one login.
// Case folding here is SQLite's built-in lower(), which folds ASCII only:
// non-ASCII local parts compare byte-exact after ASCII folding. That is
// deterministic (0 or 1 row, never ambiguous), which is the invariant that
// matters (PRD §3.7).
const ddlAccountsEmailIndex = `
CREATE UNIQUE INDEX accounts_email_lower_uniq ON accounts (lower(email))`

// ddlAccountsSingleOwnerIndex makes RF18's single-owner invariant structural: at most one
// accounts row may carry the owner role.
//
// Why a constraint and not a check in the writer: the only writer is
// `setup --create-owner`, and "count the owners, then insert" is a lost race between two
// concurrent bootstraps — the adapters of this project open deferred transactions
// (BeginTx), so both can read zero before either inserts. A partial UNIQUE index decides
// inside SQLite, whatever the interleaving, and cannot be forgotten by a future writer.
//
// The key is the role itself and the predicate pins it, so every row the index covers
// shares one key and UNIQUE admits exactly one. Additive, and safe on every existing file:
// migration 9 preceded this product's first accounts writer, so no database can already
// hold two owners when the step runs.
const ddlAccountsSingleOwnerIndex = `
CREATE UNIQUE INDEX accounts_single_owner_uniq ON accounts (role) WHERE role = 'owner'`

// ddlClients holds final clients. Internal UUID PK; natural identifiers are
// nullable UNIQUE columns, never foreign keys (PRD §3.7).
//
// phone is stored verbatim exactly as the WhatsApp channel delivered it: no
// trimming, no digit-only normalization, so the byte-exact resolver match is
// the same comparison the UNIQUE index enforces.
//
// Deferred columns, and why:
//   - notes — not read by any F1 consumer; arrives with the client profile
//     work of a later phase.
//   - default_address, default_lat, default_lng — arrived with migration 8 (T7):
//     they model the location a client shared over WhatsApp for bookings/delivery
//     (RF10) and are added by their own ALTERs in that step, never by editing this
//     one.
const ddlClients = `
CREATE TABLE clients (
    id           TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    phone        TEXT UNIQUE,
    email        TEXT,
    display_name TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    updated_at   TEXT NOT NULL DEFAULT (` + timestampDefault + `)
)`

// ddlClientsDefaultAddress is the address a client shared with the business
// (RF10, T7): the place a domicilio or a delivery is pre-filled with when the
// request carries none. It is a clients column and not a bookings one because it
// is the CLIENT's own statement about itself — it survives every appointment made
// at that address, which is exactly what the pre-fill needs.
//
// NULL means "the client never shared one", which is the state of every row this
// migration finds and of every client that only ever came to the business.
const ddlClientsDefaultAddress = `
ALTER TABLE clients ADD COLUMN default_address TEXT`

// ddlClientsDefaultLat is the latitude of that place, optional and frozen from a
// location the client shared over WhatsApp (RF10: "la live location nunca se
// almacena"). The range is the same one the bookings row enforces, so a
// coordinate that could not be stored on an appointment cannot sit on a client
// row either.
const ddlClientsDefaultLat = `
ALTER TABLE clients ADD COLUMN default_lat REAL CHECK (default_lat IS NULL OR (default_lat >= -90 AND default_lat <= 90))`

// ddlClientsDefaultLng is the longitude of that place, plus the two CROSS-COLUMN
// guards the column cannot express on its own: the coordinates travel as a pair,
// and they only belong to an address (a lone latitude cannot say where the staff
// has to go, and a pair without an address is a point nobody can be told about).
//
// The guards hang off this third column because SQLite adds one column per ALTER
// and an expression that names default_lat/default_address can only be written
// once they exist. They mirror, expression for expression, the CHECKs of
// ddlBookings — the same rules at both ends of the pre-fill.
const ddlClientsDefaultLng = `
ALTER TABLE clients ADD COLUMN default_lng REAL CHECK (
    (default_lng IS NULL OR (default_lng >= -180 AND default_lng <= 180))
    AND ((default_lat IS NULL) = (default_lng IS NULL))
    AND (default_lat IS NULL OR (default_address IS NOT NULL AND length(trim(default_address)) > 0))
)`

// ddlClientsEmailIndex enforces UNIQUE over lower(email). NULL emails are
// allowed and do not collide (an e-mail-first registration and a phone-first
// registration are both valid clients). Same ASCII-only folding note as
// accounts.
const ddlClientsEmailIndex = `
CREATE UNIQUE INDEX clients_email_lower_uniq ON clients (lower(email))`

// --- F4 T7: the client merge (migration 11) --------------------------------
//
// The schema has carried the merge doctrine in prose since F1 — "a client is
// merged (merge_clients), never deleted" — as the reason the receiving rows
// restrict their client foreign keys. Migration 11 turns that sentence into a
// fact of the file: nothing is deleted, the absorbed row is MARKED.

// ddlClientsMergedInto is the soft-merge marker (RF3): a client that another row
// absorbed points at the survivor, and keeps every byte of its own history.
//
// NULL is the only value that means "not merged", which is why the column has no
// default: a row is merged by an explicit write and by nothing else. The RESTRICT
// is the same clause tickets and bookings already declare — a client is never
// deleted — now enforced from this side too, because a survivor cannot vanish
// while a merge record or an absorbed row still names it.
//
// The marker is what keeps an absorbed row out of identity resolution. A merged
// client whose identifiers could not be transferred (they collided with another
// row) still holds them, so filtering on this column is the only thing standing
// between a merged duplicate and a second delivery of its messages.
const ddlClientsMergedInto = `
ALTER TABLE clients ADD COLUMN merged_into TEXT REFERENCES clients (id) ON DELETE RESTRICT`

// ddlClientsMergedIntoIndex answers the one read the panel and the resolver need:
// "which rows were absorbed into this client".
const ddlClientsMergedIntoIndex = `
CREATE INDEX clients_merged_into_idx ON clients (merged_into)`

// ddlClientMerges is the immutable record of a merge: who absorbed whom, who did
// it, why, and what actually moved (F4 T7, RF3). It is the audit anchor the
// feature could not do without — `ticket_events` follows a ticket, so a merge that
// touched no ticket would leave no trace anywhere.
//
// Why an INTEGER AUTOINCREMENT key and not an internal UUID: this row is an
// append-only log, the same shape as ticket_events, and nothing ever references
// it. Identity-shaped ids belong to the entities a caller talks about; an audit
// row is ordered by its own insertion.
//
// The two transfer columns are BOOLEANS, not identifiers. Recording which phone
// moved would write an unmasked phone into an audit table, and AGENTS.md masks
// identifiers in audit data to their last four digits; the flags describe the
// merge exactly as well, because the absorbed row itself still shows what it kept.
//
// absorbed_id is UNIQUE because a duplicate is absorbed once: a second record
// claiming the same absorbed row would describe a merge that cannot happen, and
// the median case (one suggestion, one merge) is what the uniqueness protects.
// The counters are the merge's own statement of scope, kept NOT NULL so a reader
// never has to guess whether zero means "none" or "not recorded".
const ddlClientMerges = `
CREATE TABLE client_merges (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    survivor_id       TEXT NOT NULL CHECK (length(survivor_id) = 36) REFERENCES clients (id) ON DELETE RESTRICT,
    absorbed_id       TEXT NOT NULL UNIQUE CHECK (length(absorbed_id) = 36) REFERENCES clients (id) ON DELETE RESTRICT,
    actor             TEXT NOT NULL CHECK (length(actor) > 0),
    reason            TEXT NOT NULL CHECK (length(trim(reason)) > 0),
    tickets_moved     INTEGER NOT NULL DEFAULT 0 CHECK (tickets_moved >= 0),
    bookings_moved    INTEGER NOT NULL DEFAULT 0 CHECK (bookings_moved >= 0),
    alerts_moved      INTEGER NOT NULL DEFAULT 0 CHECK (alerts_moved >= 0),
    phone_transferred INTEGER NOT NULL DEFAULT 0 CHECK (phone_transferred IN (0, 1)),
    email_transferred INTEGER NOT NULL DEFAULT 0 CHECK (email_transferred IN (0, 1)),
    created_at        TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    CHECK (survivor_id <> absorbed_id)
)`

// ddlBusinessProfile is the single-row business configuration Hermes reads to
// answer contact/location questions (PRD §3.7). The primary key is pinned to 1
// by CHECK, so a second profile row is rejected by the file.
//
// F1 stores the shape but no F1 code reads it: the profile is configured from
// the panel (F4) and consumed by the profile/contact tools of later phases. A
// missing row means "not configured yet", which tools must report honestly
// instead of inventing data.
//
// social_links is a JSON object map ("instagram" → URL) so the contact matrix
// can grow without a migration; json_valid keeps a malformed document from
// ever landing.
//
// Deferred columns, and why:
//   - messenger_platform, messenger_id — channel pairing config lives in
//     Hermes' runtime configuration; the F6 install documentation owns it, and
//     its CHECK enum would be dead weight until then.
//
// The per-class appointment durations (service_min/onsite_min/delivery_min) and
// their compatibility alias default_delivery_min arrived with migration 6 (F3,
// RF10): they are the default duration of each booking class and mean nothing
// before bookings exist. Like every later column of this table, they are added
// by their own ALTER and never by editing this step.
const ddlBusinessProfile = `
CREATE TABLE business_profile (
    id                 INTEGER PRIMARY KEY CHECK (id = 1),
    name               TEXT NOT NULL,
    description        TEXT NOT NULL DEFAULT '',
    phone              TEXT,
    email              TEXT,
    website_url        TEXT,
    online_store_url   TEXT,
    social_links       TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(social_links)),
    address            TEXT,
    lat                REAL CHECK (lat IS NULL OR (lat >= -90 AND lat <= 90)),
    lng                REAL CHECK (lng IS NULL OR (lng >= -180 AND lng <= 180)),
    maps_url           TEXT,
    inactivity_days    INTEGER CHECK (inactivity_days IS NULL OR inactivity_days > 0),
    lead_followup_days INTEGER CHECK (lead_followup_days IS NULL OR lead_followup_days > 0),
    created_at         TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    updated_at         TEXT NOT NULL DEFAULT (` + timestampDefault + `)
)`

// ddlCatalogItems is the unified catalog (PRD §3.7, RF4): products and
// services share one table, and only services are bookable.
//
//   - kind is restricted to the PRD vocabulary ('producto','servicio').
//   - use_cases / limitations are the v1.11 fields: what problems the item
//     solves and what it explicitly does not cover. Both nullable because an
//     incomplete entry must be storable (Hermes simply omits what it does not
//     know rather than inventing it).
//   - price_cents is INTEGER minor units, never a float: floating-point money
//     rounds, and the catalogue is a purchase surface. NULL means "price not
//     published" (Hermes then says the price is to be confirmed instead of
//     inventing a number).
//   - duration_min only exists for bookable items: the CHECK
//     (kind = 'servicio' OR duration_min IS NULL) makes "a product with a
//     duration" impossible, which is the RF4 invariant that only services are
//     bookable (F3 consumes it; F1 only stores and searches).
//
// Deferred columns, and why:
//   - currency — v1 is single-currency by product decision; a currency column
//     now would be a per-row value nobody validates.
//
// The FTS5 index over name/description/use_cases/limitations is migration 3
// (T7, search_catalog); it is an additive step on top of this table.
const ddlCatalogItems = `
CREATE TABLE catalog_items (
    id           TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    kind         TEXT NOT NULL CHECK (kind IN ('producto','servicio')),
    name         TEXT NOT NULL,
    description  TEXT NOT NULL DEFAULT '',
    use_cases    TEXT,
    limitations  TEXT,
    price_cents  INTEGER CHECK (price_cents IS NULL OR price_cents >= 0),
    sales_url    TEXT,
    duration_min INTEGER CHECK (duration_min IS NULL OR duration_min > 0),
    is_active    INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    created_at   TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    updated_at   TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    CHECK (kind = 'servicio' OR duration_min IS NULL)
)`

// ddlCatalogItemsFTS is the RF4 search index (T7) over the four fields that
// carry the item's meaning: name, description, use_cases and limitations.
//
// Shape choice: an EXTERNAL CONTENT FTS5 table (content='catalog_items'), not a
// standalone copy of the text. Rationale, in the order that decided it:
//
//   - One source of truth. catalog_items stays the only place the text lives,
//     so a panel edit and a search result can never diverge, and the index costs
//     only the inverted lists (no duplicate row per item).
//   - The rowid of catalog_items is stable: it is a TEXT-primary-key table, so
//     the implicit rowid survives name/price edits, which is exactly the handle
//     the 'delete' commands of the triggers need.
//   - Ranking with bm25() works identically on an external content table.
//
// tokenize: unicode61 with remove_diacritics 2. Hermes' callers write Spanish
// with or without accents ("corte" vs "corté"), and folding them to one token
// is the difference between a hit and a false negative; unicode61 also handles
// the words as words instead of as bytes (no Porter stemmer, because product
// names are nouns the stemming rules would mangle).
//
// The triggers below are the whole synchronization contract. They are AFTER
// triggers on the base table, so every writer — the RF4 tools today, the panel
// tomorrow — keeps the index correct without knowing the index exists. The
// update trigger fires only when indexed text changed: an is_active or price
// edit must not pay for a reindex of text that did not move.
const ddlCatalogItemsFTS = `
CREATE VIRTUAL TABLE catalog_items_fts USING fts5(
    name,
    description,
    use_cases,
    limitations,
    content='catalog_items',
    content_rowid='rowid',
    tokenize='unicode61 remove_diacritics 2'
)`

// ddlCatalogItemsFTSInsert indexes a new item. NULL use_cases/limitations are
// allowed by the base table and index as empty text, which is what they mean:
// the item says nothing about them.
const ddlCatalogItemsFTSInsert = `
CREATE TRIGGER catalog_items_fts_ai AFTER INSERT ON catalog_items BEGIN
    INSERT INTO catalog_items_fts (rowid, name, description, use_cases, limitations)
    VALUES (new.rowid, new.name, new.description, new.use_cases, new.limitations);
END`

// ddlCatalogItemsFTSUpdate replaces the indexed text of a row. For an external
// content table a re-index is a 'delete' command carrying the OLD values
// followed by the new row: FTS5 needs the old text to remove its tokens from the
// inverted lists, which is why the old values travel in the command instead of
// being read back from the (already overwritten) content table.
const ddlCatalogItemsFTSUpdate = `
CREATE TRIGGER catalog_items_fts_au AFTER UPDATE OF name, description, use_cases, limitations ON catalog_items BEGIN
    INSERT INTO catalog_items_fts (catalog_items_fts, rowid, name, description, use_cases, limitations)
    VALUES ('delete', old.rowid, old.name, old.description, old.use_cases, old.limitations);
    INSERT INTO catalog_items_fts (rowid, name, description, use_cases, limitations)
    VALUES (new.rowid, new.name, new.description, new.use_cases, new.limitations);
END`

// ddlCatalogItemsFTSDelete removes a row's tokens. Same 'delete' command as the
// update trigger: the values of the removed row are the only way FTS5 can drop
// its postings from an external content index.
const ddlCatalogItemsFTSDelete = `
CREATE TRIGGER catalog_items_fts_ad AFTER DELETE ON catalog_items BEGIN
    INSERT INTO catalog_items_fts (catalog_items_fts, rowid, name, description, use_cases, limitations)
    VALUES ('delete', old.rowid, old.name, old.description, old.use_cases, old.limitations);
END`

// ddlTicketTypes is the ticket-type catalogue. F1 seeds exactly one type (the
// seed migration below); F2 turns this into the configurable workflow catalogue
// and adds the 'venta' template.
//
// Columns added later (never by editing this step): default_area_id and
// initial_state, both in migration 5 (F2).
const ddlTicketTypes = `
CREATE TABLE ticket_types (
    id         TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    name       TEXT NOT NULL UNIQUE,
    is_active  INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    created_at TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    updated_at TEXT NOT NULL DEFAULT (` + timestampDefault + `)
)`

// ddlTickets is one contact instance (PRD §3.7, RF5).
//
// state has no CHECK on purpose: F1's fixed pipeline is 'nuevo' → 'atendido' →
// 'resuelto', but the states become rows in ticket_states (F2) and a CHECK
// here would force a migration per configured state. The DEFAULT carries the
// seeded initial state instead.
//
// Receiving rows treat a ticket as the audit anchor, so deletions of the rows
// it references are restricted: a client is merged (merge_clients), never
// deleted, and a ticket type that has tickets cannot vanish. assigned_to is
// nullable (unassigned pool of RF5) and clears if the account row is removed —
// the ticket survives its assignee.
//
// Deferred columns, and why (all three arrived in migration 5, F2):
//   - area_id — the configurable area of the ticket, nullable and cleared when
//     the area is deleted.
//   - deadline_at — the computed deadline of the current state (the scheduler
//     compares one stored instant instead of joining the config per ticket).
//   - closed_at — when the ticket reached a terminal state, which F1 could not
//     know because the vocabulary was fixed.
const ddlTickets = `
CREATE TABLE tickets (
    id             TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    ticket_type_id TEXT NOT NULL REFERENCES ticket_types (id) ON DELETE RESTRICT,
    client_id      TEXT NOT NULL REFERENCES clients (id) ON DELETE RESTRICT,
    state          TEXT NOT NULL DEFAULT '` + TicketStateInitial + `',
    assigned_to    TEXT REFERENCES accounts (id) ON DELETE SET NULL,
    created_at     TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    updated_at     TEXT NOT NULL DEFAULT (` + timestampDefault + `)
)`

// ddlTicketsClientTypeIndex serves the RF5 re-engagement lookup ("does this
// client already have an open ticket of this type?") without a table scan.
const ddlTicketsClientTypeIndex = `
CREATE INDEX tickets_client_type_idx ON tickets (client_id, ticket_type_id)`

// ddlTicketsAssigneeIndex serves the staff visibility rule of PRD §3.8 (Q30):
// "my tickets" and "unassigned tickets of my areas" are filtered by assignee
// and state.
const ddlTicketsAssigneeIndex = `
CREATE INDEX tickets_assignee_idx ON tickets (assigned_to, state)`

// ddlTicketsActivityIndex serves the list views: both order by
// (updated_at DESC, id), so the index carries exactly that pair. Without it the
// order is a full scan plus a sort, which the declared ceiling (100k tickets)
// turns into a measured regression — see migration 4.
const ddlTicketsActivityIndex = `
CREATE INDEX tickets_activity_idx ON tickets (updated_at, id)`

// ddlTicketEvents is the append-only audit history of RF5: every transition,
// note, re-engagement message and assignment change is a row with actor and
// timestamp.
//
//   - id is an INTEGER AUTOINCREMENT primary key rather than a UUID: the
//     history is ordered by insertion, and AUTOINCREMENT guarantees a deleted
//     event's id is never reused, so a reference to an event stays valid.
//   - actor is the verbatim caller-id of whoever acted, or 'system' for the
//     backend (scheduler, engine). It is a text value, not an FK, because the
//     historical actor must survive account deletion.
//   - kind has no CHECK: the vocabulary grows with the workflow engine (F2
//     adds on-enter/on-exit and template events like 'link enviado'), and a
//     CHECK would demand a migration per new kind.
//   - payload is a JSON object (possibly '{}'); json_valid rejects a malformed
//     document at write time so every reader can parse it.
//
// Deferred: PII masking at write time for the payload (AGENTS.md mandates
// masking phone numbers in audit logs) is the responsibility of the use case
// that writes the event (T8), which owns the masking helper; the column does
// not change.
const ddlTicketEvents = `
CREATE TABLE ticket_events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    ticket_id  TEXT NOT NULL REFERENCES tickets (id) ON DELETE RESTRICT,
    actor      TEXT NOT NULL CHECK (length(actor) > 0),
    kind       TEXT NOT NULL CHECK (length(kind) > 0),
    payload    TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(payload)),
    created_at TEXT NOT NULL DEFAULT (` + timestampDefault + `)
)`

// ddlTicketEventsTicketIndex orders a ticket's history (ticket_id, id), which
// is the only read pattern F1 and the panel need.
const ddlTicketEventsTicketIndex = `
CREATE INDEX ticket_events_ticket_idx ON ticket_events (ticket_id, id)`

// seedTicketTypeConsulta inserts the single F1 ticket type. The demo owner
// account is deliberately NOT seeded here: internal accounts are created by
// the Owner through `setup --create-owner` (F4), and a seeded account would be
// a shipped credential.
//
// Values are bound, not interpolated (R2-004): the step carries them in
// migration.seeds, so this constant is a plain placeholder statement.
const seedTicketTypeConsulta = `
INSERT INTO ticket_types (id, name) VALUES (?, ?)`

// --- F2: the configurable workflow (migration 5) ---------------------------
//
// The five tables of PRD §3.7 that turn the fixed F1 pipeline into configuration:
// areas (RF7), ticket_states and ticket_transitions (RF6) and the alert queue
// (RF11), plus the four columns F1's DDL reserved for them.
//
// The delete semantics are the §3.7 invariant, not a convenience: an area is
// referenced by links (areas_accounts) and by optional pointers
// (ticket_types.default_area_id, tickets.area_id), so removing an area removes
// its membership rows and clears the pointers — no ticket and no workflow is
// deleted because an area disappeared. The workflow rows (states, transitions)
// belong to their type and die with it: a type without states cannot be operated,
// so keeping orphan states would be a config that fails validation on every read.

// ddlAreas is the RF7 area catalogue: "Áreas de atención configurables —
// nombre, staff miembros (N:M con `accounts`)".
//
// name is UNIQUE because the Owner names areas in conversation ("pasá el ticket
// al área de Soporte") and two areas with one name make that instruction
// ambiguous — the resolver would have to guess, which the product never does.
// The 1..50 bound is length() over the TEXT, which for SQLite counts characters
// and not bytes, so it is the same bound domain.MaxWorkflowNameLen expresses in
// runes.
const ddlAreas = `
CREATE TABLE areas (
    id         TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    name       TEXT NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 50),
    created_at TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    updated_at TEXT NOT NULL DEFAULT (` + timestampDefault + `)
)`

// ddlAreasAccounts is the N:M membership of RF7 (staff belongs to many areas;
// an area has many staff). The composite primary key IS the set: a duplicate
// assignment cannot be stored, so the "assign" operation is idempotent without a
// read-then-write race.
//
// Both sides cascade: the link is meaningless once either endpoint is gone, and
// it is the only row whose whole content is the pair.
const ddlAreasAccounts = `
CREATE TABLE areas_accounts (
    area_id    TEXT NOT NULL REFERENCES areas (id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    PRIMARY KEY (area_id, account_id)
)`

// ddlTicketTypesDefaultArea adds the column F1 deferred to F2 (RF7: "cada tipo de
// ticket declara su área por defecto"). It is nullable because the 'consulta'
// template ships "sin área fija": every area is a queue someone must watch, and
// spreading general consultations over all of them is the documented seed
// behaviour, not a missing value.
//
// ON DELETE SET NULL: deleting an area must not delete the workflow of the type
// that pointed at it — the type simply has no fixed area again.
const ddlTicketTypesDefaultArea = `
ALTER TABLE ticket_types ADD COLUMN default_area_id TEXT REFERENCES areas (id) ON DELETE SET NULL`

// ddlTicketTypesInitialState adds the state a new ticket of the type is born in
// (RF5: "queda en el estado inicial del tipo").
//
// The §3.7 canon rows of ticket_types and ticket_states do not name this column,
// but the workflow entity does: `domain.WorkflowConfig.InitialState` must name a
// declared state, and a config read back from the file has to answer "where does a
// new ticket start?" without inferring it from the transition graph (a type may
// have several roots, and "the one with no incoming transition" is a convention
// nobody configured). It lives on the type, next to the default area, because it is
// a declaration OF THE TYPE — the very phrasing RF5 uses.
//
// Nullable: a type whose config was never saved has no initial state, and a NULL
// reads back as an empty InitialState, which Validate rejects (fail-closed) instead
// of silently starting tickets in a guessed state.
const ddlTicketTypesInitialState = `
ALTER TABLE ticket_types ADD COLUMN initial_state TEXT`

// ddlTicketStates is one state of a ticket type's pipeline (RF6: "Estados por
// tipo — nombre, `deadline_hours` opcional, reglas on-enter/on-exit
// declarativas").
//
//   - position is the declaration order of the state inside the workflow. The
//     domain carries States as an ordered slice and the seed templates are
//     ordered pipelines, so the row needs an explicit order column: relying on
//     rowid would make "the order the Owner declared" an implicit property of the
//     insertion history.
//   - deadline_hours is nullable (a state may have no deadline) and CHECKed as
//     NULL or >= 1, the inclusive lower bound of domain.Validate. The upper bound
//     (one year) is deliberately NOT duplicated here: it is
//     domain.MaxDeadlineHours, a rule with a Spanish rejection message, and a
//     second numeric copy in the DDL would drift silently the day the cap moves.
//   - on_enter_alert / on_exit_alert are the declarative notification rules as
//     integer flags: the engine turns them into pending alerts, it never sends
//     messages (RF11).
//   - UNIQUE (ticket_type_id, name) is the identity the Owner uses: transitions
//     name states by their name inside their type, so two states of one type
//     cannot share it.
const ddlTicketStates = `
CREATE TABLE ticket_states (
    id             TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    ticket_type_id TEXT NOT NULL REFERENCES ticket_types (id) ON DELETE CASCADE,
    name           TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 50),
    position       INTEGER NOT NULL DEFAULT 0 CHECK (position >= 0),
    deadline_hours INTEGER CHECK (deadline_hours IS NULL OR deadline_hours >= 1),
    on_enter_alert INTEGER NOT NULL DEFAULT 0 CHECK (on_enter_alert IN (0, 1)),
    on_exit_alert  INTEGER NOT NULL DEFAULT 0 CHECK (on_exit_alert IN (0, 1)),
    UNIQUE (ticket_type_id, name)
)`

// ddlTicketTransitions is one valid state change (RF6: "Transiciones válidas —
// estado origen → destino, rol autorizado, auto-assign round-robin opcional").
//
// from_state and to_state carry STATE NAMES, not foreign keys to ticket_states.id:
// the workflow is validated as a whole (WorkflowConfig.Validate rejects an origin
// or destination that is not declared), and a composite foreign key here would
// turn renaming a state into an implicit cascade decision the Owner never made.
// The pair is unique per type, which is what makes "the transition from A to B"
// a single answer, and from_state <> to_state rejects a self-loop at the file
// level because a self-loop is never a transition (Validate rejects it too).
//
// min_role mirrors domain.TransitionRole exactly (staff/admin/owner, ascending).
// 'client' is absent on purpose: a client never executes a transition (RF6
// criterion: a client attempt is rejected FORBIDDEN).
const ddlTicketTransitions = `
CREATE TABLE ticket_transitions (
    id             TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    ticket_type_id TEXT NOT NULL REFERENCES ticket_types (id) ON DELETE CASCADE,
    from_state     TEXT NOT NULL,
    to_state       TEXT NOT NULL,
    position       INTEGER NOT NULL DEFAULT 0 CHECK (position >= 0),
    min_role       TEXT NOT NULL CHECK (min_role IN ('staff','admin','owner')),
    round_robin    INTEGER NOT NULL DEFAULT 0 CHECK (round_robin IN (0, 1)),
    UNIQUE (ticket_type_id, from_state, to_state),
    CHECK (from_state <> to_state)
)`

// ddlAlerts is the pending-alert queue of RF11: "scheduler in-process ... inserta
// alertas pendientes ... Hermes las recoge con `get_pending_alerts` y las marca
// con `mark_alert_as_sent`. El backend jamás envía mensajes por sí mismo".
//
//   - kind is the closed PRD vocabulary of §3.7. Unlike ticket_events.kind it IS
//     CHECKed: the kinds are a product-level taxonomy (the panel groups them, the
//     PRD lists them) that does not grow with user configuration, so a new kind is
//     a product change and deserves the migration.
//   - client_id / account_id / area_id are the possible targets (§3.7: "target
//     (cliente o account)"; RF6 adds the area: "se genera una alerta `overdue`
//     pendiente para el área asignada"). At least one must be present — an alert
//     nobody can be told about could never be delivered and would sit in the
//     queue forever. All cascade: deleting the target row removes the alerts
//     about it, because an alert is a message TO someone about themselves.
//     (area_id is born with migration 5 instead of waiting for the scheduler:
//     relaxing a CHECK later means rebuilding the table in SQLite — a
//     preventive additive column is the cheap path.)
//   - state is 'pending' until Hermes reports delivery; sent_at records when.
//     "Se entrega una vez" is the pair (state, sent_at), not a delete: RF11 keeps
//     the trace of what was notified.
//   - payload is a JSON object (possibly '{}') carrying what the message needs
//     (ticket id, area name, masked identifier...), json_valid like every other
//     JSON column of the schema.
const ddlAlerts = `
CREATE TABLE alerts (
    id         TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    kind       TEXT NOT NULL CHECK (kind IN ('overdue','on-enter','on-exit','inactividad','nuevo-ticket','posible-duplicado','seguimiento-lead')),
    client_id  TEXT REFERENCES clients (id) ON DELETE CASCADE,
    account_id TEXT REFERENCES accounts (id) ON DELETE CASCADE,
    area_id    TEXT REFERENCES areas (id) ON DELETE CASCADE,
    state      TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','sent')),
    payload    TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(payload)),
    created_at TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    sent_at    TEXT,
    CHECK (client_id IS NOT NULL OR account_id IS NOT NULL OR area_id IS NOT NULL)
)`

// ddlAlertsPendingIndex serves the one read the queue exists for: "give me the
// pending alerts, oldest first" (RF11 criterion: alerts accumulated while Hermes
// was down arrive in order, without duplicates). Without it that read is a scan
// of every alert ever sent.
const ddlAlertsPendingIndex = `
CREATE INDEX alerts_pending_idx ON alerts (state, created_at, id)`

// ddlTicketsAreaID adds the area of a ticket (PRD §3.7: "`tickets`: Instancia de
// contacto — tipo, cliente, estado actual, área, asignado, deadlines
// computadas").
//
// Nullable: a ticket whose type declares no default area starts with no area, and
// the area can be assigned later. ON DELETE SET NULL for the same reason as the
// type's default: removing an area must never remove tickets.
const ddlTicketsAreaID = `
ALTER TABLE tickets ADD COLUMN area_id TEXT REFERENCES areas (id) ON DELETE SET NULL`

// ddlTicketsDeadlineAt is the computed deadline of the ticket in its current
// state (RF6: "`deadline` por estado con aviso overdue"). It is written when the
// state changes — computed from the state's deadline_hours — so the scheduler
// compares one stored instant instead of a join per ticket, and NULL means "the
// current state has no deadline".
const ddlTicketsDeadlineAt = `
ALTER TABLE tickets ADD COLUMN deadline_at TEXT`

// ddlTicketsClosedAt is when the ticket reached a terminal state. F1 could not
// have it (the vocabulary was fixed and `state` was the only signal); F2 marks
// terminality by configuration, so the instant has to be stored. NULL means the
// conversation is still open — the F1 rows keep it NULL until they move.
const ddlTicketsClosedAt = `
ALTER TABLE tickets ADD COLUMN closed_at TEXT`

// The data statements of migration 5. Every value travels as a bound argument in
// workflowSeedStatements (R2-004): no product data is ever pasted into SQL text.
const (
	seedAreaVentas = `
INSERT INTO areas (id, name) VALUES (?, ?)`

	seedTicketType = `
INSERT INTO ticket_types (id, name, default_area_id, initial_state) VALUES (?, ?, ?, ?)`

	// seedTicketTypeInitialState completes a type that already exists (the F1
	// 'consulta', created by migration 2 before the column existed).
	seedTicketTypeInitialState = `
UPDATE ticket_types SET initial_state = ? WHERE id = ?`

	seedTicketState = `
INSERT INTO ticket_states (id, ticket_type_id, name, position, deadline_hours, on_enter_alert, on_exit_alert)
VALUES (?, ?, ?, ?, ?, ?, ?)`

	seedTicketTransition = `
INSERT INTO ticket_transitions (id, ticket_type_id, from_state, to_state, position, min_role, round_robin)
VALUES (?, ?, ?, ?, ?, ?, ?)`

	// convertConsultaTicketState rewrites the single F1 state whose name the
	// 'consulta' template does not carry (see f1StateClosed).
	convertConsultaTicketState = `
UPDATE tickets SET state = ? WHERE ticket_type_id = ? AND state = ?`
)

// seededStateKind and seededTransitionKind namespace the fixed identifiers of the
// seeded configuration rows, so a state and a transition can never collide on an
// id while each keeps a readable name.
const (
	seededStateKind      = 1
	seededTransitionKind = 2
)

// seededConfigID builds the fixed id of the index-th seeded row of one kind.
//
// Fixed and deterministic on purpose: two databases seeded by the same binary hold
// byte-identical configuration rows, so a backup diff shows data changes and not
// id churn, and the ids stay valid across restore — the same property the F1 seed
// gets from TicketTypeConsultaID.
func seededConfigID(kind, index int) string {
	return fmt.Sprintf("00000000-0000-4000-8%03d-%012d", kind, index)
}

// ticketTypeSeed is one seeded template: the ticket type row it creates (if the
// step creates it at all) and the workflow taken from the domain.
type ticketTypeSeed struct {
	// typeID is the internal UUID of the ticket type.
	typeID string

	// config is the domain template: the single source of the states and
	// transitions this step writes.
	config domain.WorkflowConfig

	// defaultArea is the area the type declares by default, or "" for
	// "sin área fija" (stored as NULL).
	defaultArea string

	// createType tells the seed generator whether the type row itself has to be
	// inserted. The 'consulta' type arrives from migration 2 and is converted, so
	// its row already exists.
	createType bool
}

// seededWorkflowTemplates are the seed templates of PRD §3.7, built from the
// domain so the pipeline the product ships and the pipeline the engine executes
// are the same declaration.
//
// 'venta' links to the 'Ventas' area this migration creates (the domain template
// ships DefaultAreaID empty on purpose: the domain never knows row ids, the
// seeding migration owns the link). 'consulta' ships "sin área fija", which is
// the NULL default_area_id its existing row already carries.
var seededWorkflowTemplates = []ticketTypeSeed{
	{
		typeID:     TicketTypeConsultaID,
		config:     domain.ConsultaTemplate(),
		createType: false,
	},
	{
		typeID:      TicketTypeVentaID,
		config:      domain.VentaTemplate(),
		defaultArea: AreaVentasID,
		createType:  true,
	},
}

// workflowSeedStatements generates the data statements of migration 5 in
// dependency order: the area, the ticket type that points at it, then every
// state and transition of every seeded template, and last the conversion of the
// F1 'consulta' tickets.
//
// Generating the INSERTs from the templates instead of hand-writing one statement
// per row keeps the seed and the engine on one declaration. The generated text
// carries table and column names only — every value is a bound argument, and
// placeholder arity is derived from the argument list itself, so the structural
// check of validateSeeds holds by construction.
func workflowSeedStatements() []seedStatement {
	seeds := []seedStatement{
		{sql: seedAreaVentas, args: []any{AreaVentasID, AreaVentasName}},
	}

	stateIndex, transitionIndex := 0, 0
	for _, template := range seededWorkflowTemplates {
		if template.createType {
			seeds = append(seeds, seedStatement{
				sql: seedTicketType,
				args: []any{
					template.typeID,
					template.config.TypeName,
					nullableText(template.defaultArea),
					nullableText(template.config.InitialState),
				},
			})
		} else {
			// The type row predates this step: only its initial state is missing.
			seeds = append(seeds, seedStatement{
				sql:  seedTicketTypeInitialState,
				args: []any{nullableText(template.config.InitialState), template.typeID},
			})
		}

		for position, state := range template.config.States {
			seeds = append(seeds, seedStatement{
				sql: seedTicketState,
				args: []any{
					seededConfigID(seededStateKind, stateIndex),
					template.typeID,
					state.Name,
					position,
					optionalHours(state.DeadlineHours),
					flagInt(state.OnEnterAlert),
					flagInt(state.OnExitAlert),
				},
			})
			stateIndex++
		}

		for position, transition := range template.config.Transitions {
			seeds = append(seeds, seedStatement{
				sql: seedTicketTransition,
				args: []any{
					seededConfigID(seededTransitionKind, transitionIndex),
					template.typeID,
					transition.From,
					transition.To,
					position,
					string(transition.MinRole),
					flagInt(transition.RoundRobin),
				},
			})
			transitionIndex++
		}
	}

	seeds = append(seeds, seedStatement{
		sql:  convertConsultaTicketState,
		args: []any{consultaStateResolved, TicketTypeConsultaID, f1StateClosed},
	})
	return seeds
}

// nullableText maps the empty string of a carrier to SQL NULL. The two mean
// different things in the schema (” would be an area named nothing, NULL is "no
// area"), and the DDL default is NULL.
func nullableText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// optionalHours maps an optional deadline to the column: a state without a
// deadline stores NULL, not 0 (0 is rejected by the CHECK and would read as
// "expires immediately").
func optionalHours(deadline *int) any {
	if deadline == nil {
		return nil
	}
	return *deadline
}

// flagInt maps a declarative rule flag to the integer the DDL stores.
func flagInt(flag bool) any {
	if flag {
		return 1
	}
	return 0
}

// --- F3: bookings on bookable staff (migration 6, RF10) ---------------------
//
// RF10 (PRD §3.7) gives a bookable staff account weekly availability, exceptions
// in both directions and an optional buffer between appointments, and turns a
// client's appointment into a row. Three tables and four nullable profile
// columns; no seed data, because availability is configured by the business and
// never shipped with the binary.
//
// The slot arithmetic itself is domain code (T2: `semanal ∪ ventanas extra −
// bloqueos`): the file only has to make every fact it needs storable and every
// invariant it cannot compute checkable.

// ddlAccountsIsBookable adds the staff flag RF10 keys the whole feature on:
// "staff con `is_bookable` tiene horarios semanales, excepciones y `buffer_min`
// opcional". A non-bookable account (the default) can still be assigned tickets;
// it simply has no agenda, so no schedule, no exception and no booking names it.
//
// It is an integer flag with the schema's usual 0/1 CHECK rather than a nullable
// boolean, so every row has an answer: an account configured before F3 is not
// bookable until someone says so, which is the fail-closed direction of a
// migration that adds a capability to existing rows.
const ddlAccountsIsBookable = `
ALTER TABLE accounts ADD COLUMN is_bookable INTEGER NOT NULL DEFAULT 0 CHECK (is_bookable IN (0, 1))`

// ddlAccountsBufferMin adds the optional buffer between appointments (RF10:
// "traslado/preparación entre reservas"). NULL means "no buffer configured" and 0
// is an explicit "no gap needed", which is why the column is nullable instead of
// defaulted to zero.
//
// It belongs to the staff and not to a schedule window: the same person needs the
// same preparation time between any two appointments. The 1440-minute bound is one
// day — a longer buffer would make every slot of every day unreachable.
const ddlAccountsBufferMin = `
ALTER TABLE accounts ADD COLUMN buffer_min INTEGER CHECK (buffer_min IS NULL OR (buffer_min BETWEEN 0 AND 1440))`

// ddlSchedules is the weekly availability of one bookable staff account: one row
// per opening window, repeated for each weekday it applies to.
//
//   - weekday is 0..6 with 0 = DOMINGO — the numbering time.Weekday uses, so the
//     domain never re-maps it: 0 domingo, 1 lunes, … 6 sábado.
//   - start_min / end_min are minutes since midnight of that weekday, so one
//     window is the half-open interval [start_min, end_min). The start must fall
//     inside the day (< 1440) and the end may be 1440, which is how "hasta las
//     24:00" is stored. end_min > start_min makes a zero-length or inverted
//     window unstorable.
//   - The PRIMARY KEY (account_id, weekday, start_min) carries the set semantics
//     the membership table uses: one account cannot open the same weekday twice
//     at the same minute, so the weekly schedule is saved as a whole (delete +
//     insert inside one transaction) without a duplicated row surviving anywhere.
//     There is no surrogate id because nothing references a schedule row, and no
//     timestamps because a row's whole content is the window it opens.
//   - ON DELETE CASCADE: a schedule IS the account's availability, so it is
//     meaningless once the account is gone.
//
// The optional buffer between appointments (RF10) is NOT here: it belongs to the
// staff (accounts.buffer_min), not to one window.
const ddlSchedules = `
CREATE TABLE schedules (
    account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    weekday    INTEGER NOT NULL CHECK (weekday BETWEEN 0 AND 6),
    start_min  INTEGER NOT NULL CHECK (start_min >= 0 AND start_min < 1440),
    end_min    INTEGER NOT NULL CHECK (end_min <= 1440),
    PRIMARY KEY (account_id, weekday, start_min),
    CHECK (end_min > start_min)
)`

// ddlHoursExceptions is RF10's "excepciones en ambas direcciones":
//
//   - kind 'bloqueo' CLOSES a range the weekly schedule opened (vacaciones, un
//     feriado);
//   - kind 'extra' OPENS a range the weekly schedule did not cover (un sábado
//     especial).
//
// The available time of a day is `horario semanal ∪ ventanas extra − bloqueos`,
// and on overlap THE BLOCK WINS. The union/subtraction is the domain's job (T2);
// the file only has to keep every exception storable without inventing meaning,
// which is why both directions share one table and one range shape.
//
//   - start_date / end_date are inclusive calendar dates (YYYY-MM-DD). A
//     single-day exception repeats the date in both columns, so no reader has to
//     special-case a NULL end. The GLOB check pins the shape the lexicographic
//     range comparison and the domain's date arithmetic rely on; an impossible
//     but well-formed date (2026-02-31) is rejected by domain.HoursException
//     instead of by a second copy of the calendar here.
//   - start_min / end_min are the optional window, in the same minutes-since-
//     midnight scale as schedules. Both NULL means THE WHOLE DAY, which only a
//     block may be: an extra with no window would open nothing.
//   - ON DELETE CASCADE for the same reason as schedules.
//
// Blocks win by rule, not by storage order: two exceptions may legitimately
// overlap (an extra inside a blocked vacation), and the slot calculation resolves
// the conflict toward the block.
const ddlHoursExceptions = `
CREATE TABLE hours_exceptions (
    id         TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind IN ('bloqueo','extra')),
    start_date TEXT NOT NULL CHECK (start_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    end_date   TEXT NOT NULL CHECK (end_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    start_min  INTEGER CHECK (start_min IS NULL OR (start_min >= 0 AND start_min < 1440)),
    end_min    INTEGER CHECK (end_min IS NULL OR (end_min > 0 AND end_min <= 1440)),
    created_at TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    updated_at TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    CHECK (end_date >= start_date),
    CHECK ((start_min IS NULL) = (end_min IS NULL)),
    CHECK (start_min IS NULL OR end_min > start_min),
    CHECK (kind = 'bloqueo' OR (start_min IS NOT NULL AND end_min IS NOT NULL))
)`

// ddlHoursExceptionsAccountDateIndex serves the only exception read there is: the
// exceptions of one account that touch a date window (the day the slots of a
// booking request are computed for).
const ddlHoursExceptionsAccountDateIndex = `
CREATE INDEX hours_exceptions_account_date_idx ON hours_exceptions (account_id, start_date)`

// ddlBookings is one appointment (PRD §3.7 `bookings`, RF10).
//
//   - kind is the closed RF10 vocabulary: 'servicio' (presencial, at the
//     business), 'domicilio' (technical assistance at the client's place) and
//     'delivery' (a sold item delivered inside a business window).
//   - starts_at / ends_at are ISO-8601 UTC instants in the schema's own format
//     (millisecond precision, trailing Z), so lexicographic order equals
//     chronological order and the overlap query of the store compares text. The
//     domain rejects any instant that is not UTC for exactly that reason.
//   - state is the closed vocabulary of RF10: 'activa' occupies its window,
//     'cancelada' frees it again, and 'reprogramada' marks a row that was
//     superseded by a reschedule (it keeps its original window as history and
//     never blocks: only an active booking collides). A superseded row is never
//     reused — a later reschedule supersedes the current active row — so the
//     'reprogramada' rows of one appointment form its chain of history.
//   - address is mandatory for 'domicilio' and 'delivery' and FORBIDDEN for
//     'servicio', which happens at the business: a service appointment that
//     carried a client address would be a domicilio with the wrong kind. The
//     CHECK trims before comparing, so a blank string is not "an address".
//   - lat / lng are the optional coordinates FROZEN from a location the client
//     shared over WhatsApp (RF10: "la live location nunca se almacena"). They
//     travel as a pair and only with an address, because a lone latitude cannot
//     describe where the staff has to go.
//   - catalog_item_id is the optional context item (RF10: a delivery "ítem
//     vendido como contexto"). ON DELETE SET NULL: the item is context, so
//     removing it from the catalogue must never delete an appointment.
//   - client_id and account_id are ON DELETE RESTRICT, mirroring tickets: a
//     client is merged (merge_clients), never deleted, and the bookable staff an
//     appointment was made with is history that must not vanish under it.
//   - The duration of a booking is its [starts_at, ends_at) window; it is
//     resolved when the booking is created (RF10: the item's duration_min
//     overrides the class default of business_profile) and is therefore not a
//     column: storing it twice would let the two disagree.
//
// The no-overbooking rule is NOT a constraint of this table (see migration 6):
// it is a range exclusion over the active subset, enforced by the store's insert
// inside one transaction.
const ddlBookings = `
CREATE TABLE bookings (
    id              TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    client_id       TEXT NOT NULL REFERENCES clients (id) ON DELETE RESTRICT,
    account_id      TEXT NOT NULL REFERENCES accounts (id) ON DELETE RESTRICT,
    kind            TEXT NOT NULL CHECK (kind IN ('servicio','domicilio','delivery')),
    starts_at       TEXT NOT NULL,
    ends_at         TEXT NOT NULL,
    state           TEXT NOT NULL DEFAULT 'activa' CHECK (state IN ('activa','cancelada','reprogramada')),
    address         TEXT,
    lat             REAL CHECK (lat IS NULL OR (lat >= -90 AND lat <= 90)),
    lng             REAL CHECK (lng IS NULL OR (lng >= -180 AND lng <= 180)),
    catalog_item_id TEXT REFERENCES catalog_items (id) ON DELETE SET NULL,
    notes           TEXT,
    created_at      TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    updated_at      TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    CHECK (ends_at > starts_at),
    CHECK (kind <> 'servicio' OR address IS NULL),
    CHECK (kind = 'servicio' OR (address IS NOT NULL AND length(trim(address)) > 0)),
    CHECK ((lat IS NULL) = (lng IS NULL)),
    CHECK (lat IS NULL OR (address IS NOT NULL AND length(trim(address)) > 0))
)`

// ddlBookingsAccountStartIndex serves both reads the slot calculation performs:
// "the active bookings of this staff inside the window" (the overlap guard and
// the occupancy of a day) and "this staff's agenda, in time order" (RF10: "agenda
// legible por el propio staff").
const ddlBookingsAccountStartIndex = `
CREATE INDEX bookings_account_start_idx ON bookings (account_id, starts_at)`

// ddlBookingsClientIndex serves the client's own history and its agenda, in time
// order.
const ddlBookingsClientIndex = `
CREATE INDEX bookings_client_idx ON bookings (client_id, starts_at)`

// ddlBookingsStateIndex serves the state filter of every booking read: the
// occupancy query only looks at 'activa', and the lists separate cancelled and
// rescheduled history from what is still on the calendar.
const ddlBookingsStateIndex = `
CREATE INDEX bookings_state_idx ON bookings (state, starts_at)`

// The per-class appointment durations of RF10 (business_profile). Each class has
// its own default and the item may override it when the provider carries a
// duration, so the class default is configuration, not a constant.
//
// A missing (NULL) value means "this class is not configured", which the domain
// reports as a rejection when a booking of that class is attempted; it never
// means zero minutes. The upper bound is one day, the bound
// domain.MaxBookingDurationMin enforces in Go (a booking is a day-shaped window,
// so a class default longer than a day is a typo that could never fit).
const ddlBusinessProfileServiceMin = `
ALTER TABLE business_profile ADD COLUMN service_min INTEGER CHECK (service_min IS NULL OR (service_min BETWEEN 1 AND 1440))`

// ddlBusinessProfileOnsiteMin is the default duration of a 'domicilio' booking
// (technical assistance, which travels).
const ddlBusinessProfileOnsiteMin = `
ALTER TABLE business_profile ADD COLUMN onsite_min INTEGER CHECK (onsite_min IS NULL OR (onsite_min BETWEEN 1 AND 1440))`

// ddlBusinessProfileDeliveryMin is the default window of a 'delivery' booking.
const ddlBusinessProfileDeliveryMin = `
ALTER TABLE business_profile ADD COLUMN delivery_min INTEGER CHECK (delivery_min IS NULL OR (delivery_min BETWEEN 1 AND 1440))`

// ddlBusinessProfileDefaultDeliveryMin keeps the column name the pre-F3 data
// model reserved for the delivery window (PRD §3.7: "default_delivery_min queda
// como alias de compatibilidad de delivery_min").
//
// It is stored, never derived, and it is NOT a second source of truth: the read
// of the delivery default prefers delivery_min and falls back to this alias when
// delivery_min is NULL (domain.BookingProfileStore documents the fold). Writing
// the alias is only the compatibility path; a new configuration writes
// delivery_min.
const ddlBusinessProfileDefaultDeliveryMin = `
ALTER TABLE business_profile ADD COLUMN default_delivery_min INTEGER CHECK (default_delivery_min IS NULL OR (default_delivery_min BETWEEN 1 AND 1440))`

// ddlBusinessProfileTimezone is the business timezone of RF10 (T4a): the zone
// every appointment of the business is expressed in. It is business DATA, not
// deployment configuration — the installation describes one business, and its
// zone travels with that business (backup, restore, migration), not with the
// container it runs in.
//
// NULL means "the business never configured it", never UTC and never a zero
// value. The distinction is the whole point: UTC is a legal business timezone
// (a distributed team may well work in it), so a UTC default would silently
// answer for a business that never chose a zone — and the booking tools could
// not tell "configured as UTC" from "nobody configured anything". Those tools
// turn an empty answer into their Spanish rejection; the column being NULL is
// what keeps that answer honest.
//
// The CHECK is the storage half of the validation. The name is a plausible IANA
// identifier, bounded to 64 characters: every name in the tz database is far
// shorter (the longest is 32), so 64 is headroom against typos and junk, not a
// vocabulary — time.LoadLocation in the adapter is what decides whether a name
// is real. Whitespace is rejected at both ends and as the whole value: no IANA
// name contains a space, so " America/..." or "   " is never a value worth
// storing, and trim() with the four whitespace characters catches all of them.
const ddlBusinessProfileTimezone = `
ALTER TABLE business_profile ADD COLUMN timezone TEXT CHECK (timezone IS NULL OR (length(timezone) BETWEEN 1 AND 64 AND timezone = trim(timezone, char(32) || char(9) || char(10) || char(13))))`

// --- F4: the panel's session (migration 9, RF13) ----------------------------
//
// RF13 (PRD §3.7 `sessions`: "token hash, account, expiración, inactividad") gives
// the panel a server-side session in SQLite instead of a JWT: one server, so
// revocation wins over statelessness. Two tables: the sessions themselves and the
// per-identifier login backoff state.

// ddlSessions is one panel session.
//
//   - id is the internal UUID primary key, like every business entity. It is also
//     what the middleware carries once the token has been resolved, so revoking one
//     session never needs the token again.
//   - account_id is the only owner a session has. ON DELETE CASCADE is RF13's
//     acceptance criterion at the file level: "cuando el Owner/Admin borra la
//     cuenta ... la sesión queda revocada en el próximo request" — a session whose
//     account is gone cannot be read back, because the row is gone.
//   - token_hash is the ONLY form the credential is stored in: there is no token
//     column anywhere in this schema. It is the hex digest of the random token the
//     panel hands to the browser, UNIQUE because the read of every authenticated
//     request is "the session of this hash" and it must answer at most one row. The
//     32..128 bound accepts any digest from SHA-256 upward (a 64-character hex
//     SHA-256 digest is 64) and rejects a truncated or accidental value.
//   - created_at / expires_at are the ABSOLUTE window in the schema's canonical
//     instant format, so the read can compare the stored text (lexicographic order
//     equals chronological order) and a session past its expiry is not returned.
//     `expires_at > created_at` makes a session that expires before it exists — or
//     exactly when it starts — unstorable.
//   - last_seen_at is the INACTIVITY anchor, not a second expiry: the schema stores
//     when the session was last used, and the upper layer decides with it
//     (domain.Session.ActiveAt). Nothing here fires on it, because a rule the file
//     cannot compute (it needs "now") must not be half-expressed as a column
//     default.
//   - revoked_at NULL means active; a timestamp means the session stopped being
//     valid at that instant. Revocation is a timestamp and not a DELETE, the same
//     convention alerts follow: the trace of what happened survives. `revoked_at >=
//     created_at` pins that a session cannot be revoked before it exists; deletion
//     of the account is the one case that removes the row (cascade above).
//
// Note what is NOT here: no CSRF token, no user agent, no IP address. The CSRF
// double-submit token of RF13 is per-request material the transport owns, and the
// other two would be PII the product does not need to log.
const ddlSessions = `
CREATE TABLE sessions (
    id           TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    account_id   TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    token_hash   TEXT NOT NULL UNIQUE CHECK (length(token_hash) BETWEEN 32 AND 128),
    created_at   TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    expires_at   TEXT NOT NULL,
    last_seen_at TEXT NOT NULL DEFAULT (` + timestampDefault + `),
    revoked_at   TEXT,
    CHECK (expires_at > created_at),
    CHECK (last_seen_at >= created_at),
    CHECK (revoked_at IS NULL OR revoked_at >= created_at)
)`

// ddlSessionsAccountIndex serves the operation RF13 and L4 need when an account is
// deleted, deactivated or its owner changes the password: "revoke every session of
// this account". Without it that write is a scan of every session the business ever
// created.
const ddlSessionsAccountIndex = `
CREATE INDEX sessions_account_idx ON sessions (account_id)`

// ddlLoginAttempts is the persisted login backoff state (RF13: "rate-limit/backoff
// en intentos fallidos"). One row per login identifier, holding the consecutive
// failure count, when the last one happened, and when the current denial episode
// began.
//
// Why not in memory: the obligation is that the gate survives a restart. A backoff
// that lives in a map of the process is reset by a deploy — or by crashing it.
//
// Why no `blocked_until` column: the wait DERIVES from (failures, last_failed_at)
// through one documented rule (auth.LoginBackoff, the doubling 30s → 60s → … capped
// at 15 min). Storing the derived instant would be a second source of truth for the
// same fact, and the two would disagree the moment the rule is tuned.
//
//   - identifier is the login identifier the attempt was made for. The adapter and
//     the gate keep it normalized (trimmed and lowercased: `accounts` matches e-mail
//     over lower(email), so a throttle keyed on the raw spelling would be bypassed
//     by changing the case). 320 characters is the RFC 5321 maximum for an e-mail
//     address, so no legal login identifier is rejected and no unbounded value is
//     stored.
//   - failures is consecutive failures: it is reset by a successful login (the row
//     is deleted) and stays put on EVERY other path — it does not decay with time and
//     it is never restarted. That is deliberate: the wait grows with the count, and a
//     restart would hand an attacker a fresh ladder (more guesses per hour), which is
//     a brute-force regression. RF13's "sin lock-out permanente" is met by the
//     operator's explicit action (ClearLoginAttempts), never by shrinking this counter.
//   - last_failed_at is the canonical instant of the most recent failure; the wait
//     is anchored to it, so an expired wait lets the next attempt through.
//   - denied_since is the canonical instant the current DENIAL EPISODE began — the
//     failure that reached the gate's threshold — or NULL while there is none. The
//     adapter stamps it once, inside the same upsert that counts the failure, and
//     never moves it afterwards; only a successful login, which deletes the row,
//     clears it. Its reader is OBSERVABILITY, not permission: the gate allows
//     nothing above the ladder, and uses this anchor only to report that the denial
//     has been sustained (auth.LoginSustainedDenial) so the panel can alert the owner
//     — and the operator, in turn, can clear the state. It is not a second spelling
//     of the wait (see above): the wait is still derived from last_failed_at, and this
//     column records WHEN the denial started, a fact no other column holds.
const ddlLoginAttempts = `
CREATE TABLE login_attempts (
    identifier     TEXT NOT NULL CHECK (length(identifier) BETWEEN 1 AND 320),
    failures       INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0),
    first_failed_at TEXT NOT NULL,
    last_failed_at TEXT NOT NULL,
    denied_since   TEXT
)`

// ddlLoginAttemptsIdentifierIndex is the UNIQUE index the table's whole contract
// rests on: the identifier is the key (there is at most one state per login), and it
// is the conflict target of the upsert that counts a failure atomically. It has a
// name instead of being an inline PRIMARY KEY so the write's `ON CONFLICT
// (identifier)` and the read of a state both target a declared index, and so a
// reader of sqlite_master can name it.
const ddlLoginAttemptsIdentifierIndex = `
CREATE UNIQUE INDEX login_attempts_identifier_uniq ON login_attempts (identifier)`

// --- F4 T8: the dashboard read model (migration 12, RF17) -------------------
//
// RF17 asks for an operational dashboard — "tickets abiertos/overdue por tipo,
// área y SLA" plus the weekly trend — and every one of those numbers is an
// aggregate over `tickets`, the table every other flow of the product writes.
// Migration 12 adds exactly the three indexes the dashboard's four aggregates
// read, and no more: an index no shipped query uses is write cost with no reader.
//
// The dashboard never counts in UTC (see domain.DashboardStore and
// domain.WeeklyActivity): the instants are stored as UTC text, but the weeks are
// cut in the business timezone, which is why the two weekly indexes below serve a
// RANGE scan and the bucketing happens in Go.

// ddlTicketsOpenIndex serves the THREE dashboard aggregates that read open
// tickets: open by type, overdue by type and overdue by area
// (internal/repository/reports.go). They all share the predicate
//
//	(t.ticket_type_id, t.state) IN
//	    (SELECT ticket_type_id, from_state FROM ticket_transitions)
//
// which is exactly the membership key of (ticket_type_id, state): measured with
// EXPLAIN QUERY PLAN, the three statements answer with
//
//	SEARCH t USING INDEX tickets_open_idx (ticket_type_id=? AND state=?)
//
// so the "open" half is an index seek per configured (type, state) pair instead of
// a table scan — including the two overdue reads, whose deadline comparison is a
// filter over the rows the seek already selected.
//
// It is NOT partial, and that is not an omission: the open rule is a membership
// over ticket_transitions, a set another table decides at runtime. A partial
// index's WHERE has to be a boolean over the row itself (SQLite rejects a
// subquery there), so "only open tickets" cannot be written down in this file.
// The consequence is one B-tree entry per ticket row, like tickets_activity_idx.
const ddlTicketsOpenIndex = `
CREATE INDEX tickets_open_idx ON tickets (ticket_type_id, state)`

// ddlTicketsCreatedIndex serves the "created per week" half of the trend:
//
//	SELECT t.created_at FROM tickets t WHERE t.created_at >= ? AND t.created_at < ?
//
// A COVERING index — the statement reads no other column, so the range scan never
// touches the table. It cannot be partial: every ticket has a creation instant, so
// there is no smaller subset to declare.
const ddlTicketsCreatedIndex = `
CREATE INDEX tickets_created_idx ON tickets (created_at)`

// ddlTicketsClosedIndex serves the "closed per week" half of the trend:
//
//	SELECT t.closed_at FROM tickets t
//	WHERE t.closed_at IS NOT NULL AND t.closed_at >= ? AND t.closed_at < ?
//
// Partial, and this is the index that earns it most: closed_at is NULL for every
// open conversation, which is most of the table at any moment (a business closes
// tickets far slower than it receives them). Covering for the same reason as
// tickets_created_idx.
//
// The column is stamped by the transition write when a ticket reaches a terminal
// state of its type's config (internal/repository/tickets.go,
// updateTicketStateGuarded) and is never cleared, so a row that holds it is a
// conversation that ended.
const ddlTicketsClosedIndex = `
CREATE INDEX tickets_closed_idx ON tickets (closed_at) WHERE closed_at IS NOT NULL`
