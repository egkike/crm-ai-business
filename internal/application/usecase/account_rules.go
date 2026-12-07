package usecase

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/egkike/crm-ai-business/internal/auth"
)

// This file owns the rules a CREDENTIAL has to satisfy, because the product writes one in two
// places and they must not drift: `crm-ai-business setup --create-owner` (RF18, owner_bootstrap.go)
// and the staff account the panel creates (RF16, accounts_admin.go).
//
// Why the rules live here and not in the hasher: auth.HashPassword deliberately accepts anything it
// is given, including the empty string, because password POLICY is a business decision and a storage
// primitive that silently enforced one would be deciding it by accident (internal/auth/password.go
// documents this). Why they live here and not in the panel: the same account can be created from
// another adapter later (an MCP tool of a later slice), and a rule that only the browser enforces is
// not a rule.
//
// The sentences take the SUBJECT as a parameter ("del Owner" / "de la cuenta") so the two callers
// phrase their own case with one string of truth per rule. The subject is always a literal of this
// package — never input — so the formatted text cannot carry anything a person typed.

const (
	// maxAccountEmailLen is the RFC 5321 ceiling for an address, the same bound the login and the
	// gate use: no legal login identifier is refused and no unbounded value is stored.
	maxAccountEmailLen = 320

	// minAccountPasswordLen is the floor every internal credential shares. It is LENGTH alone —
	// no composition rule — because composition rules push people toward predictable substitutions.
	//
	// The Owner's own justification (owner_bootstrap.go) is that it is the single credential of the
	// installation; a staff password is not, and the floor still applies to it: the panel is the
	// front door of the business either way, and a second, weaker floor would be a policy nobody
	// decided.
	minAccountPasswordLen = 12

	// maxAccountNameLen bounds the human-facing name stored in accounts.display_name. The column has
	// no CHECK, so this is the only bound the value has: a name is read in a table cell and in the
	// board, and unbounded text in a column nobody bounds is a storage decision taken by accident.
	maxAccountNameLen = 120
)

// validateAccountEmail refuses every address the login cannot use or the schema cannot index, in
// the caller's own code and with the caller's subject.
//
// The shape check is deliberately conservative (one `@`, both sides non-empty, no whitespace): the
// login folds with SQLite's lower(), which folds ASCII only, so an address with anything exotic in
// it would be stored but not reliably matched. Refusing it at the form — where the person is
// looking — is better than storing an identifier that silently never logs in.
func validateAccountEmail(email, subject string, code ErrorCode) error {
	address := strings.TrimSpace(email)
	switch {
	case address == "":
		return newSemanticError(code,
			fmt.Sprintf("indicá el email %s: es el identificador con el que va a entrar al panel.", subject))
	case utf8.RuneCountInString(address) > maxAccountEmailLen:
		return newSemanticError(code,
			fmt.Sprintf("el email %s es demasiado largo.", subject))
	case strings.ContainsAny(address, " \t\r\n"):
		return newSemanticError(code,
			fmt.Sprintf("el email %s no puede tener espacios.", subject))
	case strings.Count(address, "@") != 1:
		return newSemanticError(code,
			fmt.Sprintf("el email %s no es válido: escribí una dirección con una sola arroba.", subject))
	default:
		parts := strings.SplitN(address, "@", 2)
		if parts[0] == "" || parts[1] == "" {
			return newSemanticError(code,
				fmt.Sprintf("el email %s no es válido: faltan la parte anterior o la posterior a la arroba.", subject))
		}
	}
	return nil
}

// validateAccountPassword refuses the four credentials the hasher cannot store or the policy does
// not accept: empty, only whitespace, over auth.MaxPasswordLen, and under minAccountPasswordLen.
//
// The whitespace-only case is its own rule and not a length rule: minAccountPasswordLen counts
// CHARACTERS, and twelve spaces satisfy it while being no secret at all — a credential nobody can
// remember and anybody can guess from the shape of the account. It is checked before the length
// cases so one sentence answers a blank credential of any size, and it does not touch the other
// three: the messages and their order are the ones the Owner bootstrap and its tests already pin.
//
// reason is the caller's own justification for the floor ("es la única credencial de la
// instalación" for the Owner), and empty when the caller has none: a sentence that justifies the
// rule in the wrong place is worse than a sentence that just states it.
func validateAccountPassword(password, subject, reason string, code ErrorCode) error {
	switch {
	case password == "":
		return newSemanticError(code,
			fmt.Sprintf("la contraseña %s no puede estar vacía.", subject))
	case strings.TrimSpace(password) == "":
		return newSemanticError(code,
			fmt.Sprintf("la contraseña %s no puede ser solo espacios.", subject))
	case len(password) > auth.MaxPasswordLen:
		return newSemanticError(code,
			fmt.Sprintf("la contraseña %s no puede superar %d caracteres.", subject, auth.MaxPasswordLen))
	case utf8.RuneCountInString(password) < minAccountPasswordLen:
		sentence := fmt.Sprintf("la contraseña %s necesita al menos %d caracteres", subject, minAccountPasswordLen)
		if reason != "" {
			sentence += ": " + reason
		}
		return newSemanticError(code, sentence+".")
	}
	return nil
}

// validateAccountName refuses the display name the panel cannot store: empty, or over its bound.
//
// It is applied where a name is REQUIRED (an account created from the panel). The Owner bootstrap
// does not call it: there the name is optional, and the column's default ” is the schema's honest
// answer for a row nobody named.
func validateAccountName(name, subject string, code ErrorCode) error {
	trimmed := strings.TrimSpace(name)
	switch {
	case trimmed == "":
		return newSemanticError(code,
			fmt.Sprintf("indicá el nombre %s: es lo que el equipo lee en el panel.", subject))
	case utf8.RuneCountInString(trimmed) > maxAccountNameLen:
		return newSemanticError(code,
			fmt.Sprintf("el nombre %s no puede superar %d caracteres.", subject, maxAccountNameLen))
	}
	return nil
}

// internalAccountRole reads the role text of an account write and refuses anything outside the
// business team.
//
// auth.Role.IsInternal is the predicate, not a local list: it accepts owner, admin and staff and
// answers false for a client AND for an unrecognized value, so a corrupt row or a forged form cannot
// become a team account. A client is not created here at all — a client is a customer, whose row is
// the registration seam's (RF8) — which is why the sentence says so instead of listing an option
// that does not exist.
func internalAccountRole(raw string) (auth.Role, error) {
	role := auth.Role(strings.TrimSpace(raw))
	if !role.IsInternal() {
		return "", newSemanticError(CodeInvalidInternalAccount,
			"el rol de la cuenta tiene que ser Owner, Admin o Staff: un cliente no es parte del equipo del negocio.")
	}
	return role, nil
}
