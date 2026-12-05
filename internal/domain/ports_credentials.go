package domain

import (
	"context"
	"errors"
)

// This file declares the driven port of the panel's CREDENTIAL read (RF13: login
// email+contraseña against `accounts`).
//
// It is a credentials read and NEVER a second identity path: the channel identity
// (`X-Caller-Id`, resolved per request by auth.CallerLookup) keeps being the only way a
// caller is recognized. This port exists so the panel can verify a password; the fact
// that it can also name an account authorizes nothing by itself. The entity is wire-free
// like every other domain type: no JSON tags, no SQL, no cookies.

// CredentialStore is the driven port of the credential verification step of the panel
// login (RF13): given the address the person typed, return the account that may
// authenticate with it and the hash to verify.
//
// The match is exact under one folding rule, and the rule is part of the contract because
// two layers spelling the same address differently is how a login identifier ends up with
// two keys:
//
//   - the comparison is `lower(email) = lower(?)`, i.e. SQLite's built-in lower(), which
//     folds ASCII only. Two spellings that differ in the case of a NON-ASCII character are
//     different identifiers here, and a caller folding with Go's strings.ToLower
//     (Unicode-aware) can name an address this read does not answer;
//   - anything that does not match under that expression falls closed: found=false, never
//     a best-effort row, never a prefix match, never a different column.
type CredentialStore interface {
	// FindCredentialsByEmail returns the account that logs in with email, with the hash the
	// caller verifies. found=false means "no account carries this address": the caller
	// reports failed credentials, never a failure of the backend.
	//
	// More than one matching row is ErrAmbiguousCredentials, never a pick: the schema's UNIQUE index
	// over lower(email) makes that state unreachable through normal writes, so seeing it
	// means the file was edited by hand or the index is gone — and resolving whichever row
	// came first would authenticate a caller as somebody they may not be (PRD §3.7).
	FindCredentialsByEmail(ctx context.Context, email string) (AccountCredentials, bool, error)
}

// ErrAmbiguousCredentials is what the adapter answers when MORE than one account matches
// the submitted address. It is a defect of the stored data — a hand-edited file or a
// dropped index — not a failed login and not a backend failure: the login must report
// failed credentials, log the condition, and never pick one of the rows
// (odd/tasks/internal-panel.md, C4 step 3). It is a sentinel so the use case can tell it
// apart from an infrastructure error without matching on text.
var ErrAmbiguousCredentials = errors.New("identidad ambigua: más de una cuenta responde al mismo email")

// AccountCredentials is the credential material of one internal account (PRD §3.7
// `accounts`): who it is, whether it may log in, and the hash to verify. The hash is here
// and nowhere else — the argon2id PHC string the schema stores, never a password and never
// a reversible form of one; a consumer compares it with auth.VerifyPassword and must not
// log it.
type AccountCredentials struct {
	// AccountID is the internal UUID of the accounts row. It is the identity the
	// session is created for; no natural identifier is ever used as a key.
	AccountID string

	// Email is the address the account was REGISTERED with, verbatim from the row — not
	// the spelling the caller submitted. It is the login identifier's one spelling, so a
	// gate keyed on it cannot accumulate a second key per casing.
	Email string

	// DisplayName is the human-facing name of the account, or the empty string when
	// the row does not carry one.
	DisplayName string

	// Role is the stored role text, verbatim (the same convention domain.AreaMember follows
	// with identifiers). It is NOT mapped to an authorization type here — the domain does
	// not import internal/auth — and a consumer that acts on it validates it through
	// auth.Role.Valid(), which rejects an unknown value instead of defaulting a role.
	Role string

	// IsActive is the row's is_active flag. A deactivated account is returned like any
	// other: "the account exists but may not log in" is a business answer the login use
	// case owns, and hiding the row would make it indistinguishable from "no such account".
	IsActive bool

	// PasswordHash is the stored argon2id hash, or the empty string when the column is
	// NULL.
	//
	// Empty means THE ACCOUNT CANNOT LOG IN YET, never "no password required": a NULL
	// hash is a failed credential and the login rejects it, so it can never be matched
	// by an empty submitted password (odd/tasks/internal-panel.md, C3/C4).
	PasswordHash string
}
