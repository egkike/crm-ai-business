package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// This file owns the ONE way a password becomes a stored value and the ONE way a
// stored value is checked: Argon2id in the PHC string format.
//
// RF13 asks for it by name ("login email+contraseña contra `accounts` (argon2id)"),
// and so does the repository's security standard (AGENTS.md "Authentication &
// Authorization": "Passwords hashed with argon2id — never plaintext, never reversible
// hashes"). It is not an implementation detail that another KDF could replace: the
// memory-hardness is what makes a stolen `accounts.password_hash` column expensive to
// attack instead of merely slow.
//
// # The parameters, and why these
//
//	m=64*1024 KiB (64 MiB), t=3, p=2, key=32 bytes, salt=16 random bytes per hash
//
// The deployment is one small VPS (the PRD describes a single self-hosted business
// server, and the panel runs beside the MCP process), so the choices balance three
// forces:
//
//   - 64 MiB per hash is the OWASP Argon2id floor for a memory-constrained host: high
//     enough that parallel GPU attacks lose their advantage, low enough that several
//     concurrent logins fit in a 1 GB machine without swapping (the panel is a
//     single-owner interface, not a public login farm).
//   - t=3 is one pass more than the minimum, paying ~2x the CPU of t=2 for the same
//     memory: cheap on a 1 vCPU box (tens of milliseconds) and hostile to an attacker
//     who wants to try billions of candidates.
//   - p=2 uses the two threads a vCPU-sized host effectively schedules, without
//     inflating the memory (parallelism multiplies lanes, not cost per lane).
//
// The key is 32 bytes (256 bits) and the salt is 16 random bytes PER HASH: a shared or
// constant salt would let one precomputed table attack every row at once, which is the
// whole reason a salt exists.
//
// # What this file is NOT
//
// It does not phrase business rejections: the errors below are internal causes of
// internal/auth, never domain.SemanticError. The panel's login handler is the layer
// that reads them and answers the human ("el email o la contraseña no son correctos"),
// which is also the layer that decides that a mismatch counts as a failed attempt in
// the login gate (throttle.go) while an unreadable hash does not.

const (
	// passwordMemoryKiB is the Argon2id memory cost, in KiB (64 MiB).
	passwordMemoryKiB = 64 * 1024

	// passwordIterations is the Argon2id time cost (number of passes).
	passwordIterations = 3

	// passwordParallelism is the Argon2id lane count.
	passwordParallelism = 2

	// passwordKeyLen is the length of the derived key, in bytes (256 bits).
	passwordKeyLen = 32

	// passwordSaltLen is the length of the per-hash random salt, in bytes (128 bits).
	passwordSaltLen = 16

	// passwordAlgorithm is the PHC identifier of the algorithm this build writes and
	// the only one it verifies.
	passwordAlgorithm = "argon2id"
)

// MaxPasswordLen is the longest password this package will hash or verify: 1 KiB.
//
// It exists so a caller cannot hand the hasher a megabyte and turn one login request
// into an expensive allocation plus 64 MiB of Argon2id work — the cheapest denial of
// service there is against a login form. 1 KiB is far above any password a person
// types and below the size where the hashing cost dominates the request.
const MaxPasswordLen = 1 << 10

// The internal failures of password storage. They are NOT semantic errors: they
// describe what happened to this process, and each one has a different operational
// meaning, which is why they are three distinct values instead of one.
var (
	// ErrPasswordMismatch reports that the salted digest of the presented password is
	// not the stored one. It is the ordinary "wrong password" outcome: the login
	// handler must count it as a failed attempt (auth.LoginThrottle.RecordFailure) and
	// answer the same message it answers for an unknown account (never "this account
	// exists but the password is wrong").
	ErrPasswordMismatch = errors.New("la contraseña no coincide con el hash guardado")

	// ErrPasswordHashUnreadable reports that the STORED hash cannot be interpreted:
	// not a PHC string, an algorithm or version this build does not write, parameters
	// outside the declared set, or a salt/key of the wrong length.
	//
	// It is a data fault, not a credential rejection, and the two must never be
	// confused: a login handler that treated it as "wrong password" would report a
	// corrupt `accounts` row as a user mistake and would spend a throttle failure on
	// it, while a handler that treated it as "empty password accepted" would let
	// anyone in. Log it and refuse the login; the row needs an operator.
	ErrPasswordHashUnreadable = errors.New("el hash de la contraseña guardado no es legible")

	// ErrPasswordTooLong reports a password over MaxPasswordLen. Like the unreadable
	// hash it is not a credential failure: nothing was compared, so nothing was
	// learned about the password. Reject the request before hashing.
	ErrPasswordTooLong = errors.New("la contraseña supera el largo máximo permitido")
)

// HashPassword derives the PHC string of password:
//
//	$argon2id$v=19$m=65536,t=3,p=2$<salt-b64>$<hash-b64>
//
// with base64 (no padding) salt and key, as the PHC format specifies. A fresh random
// salt is drawn for every call, so hashing the same password twice yields two
// different strings and both verify.
//
// An EMPTY password is hashed like any other: password policy (minimum length, a
// dictionary check) belongs to the panel's forms, not to the storage primitive — and a
// hasher that silently refused an empty string would decide policy by accident.
func HashPassword(password string) (string, error) {
	if len(password) > MaxPasswordLen {
		return "", fmt.Errorf("%w (máximo %d bytes)", ErrPasswordTooLong, MaxPasswordLen)
	}

	salt := make([]byte, passwordSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: generar el salt de la contraseña: %w", err)
	}

	key := argon2.IDKey([]byte(password), salt, passwordIterations, passwordMemoryKiB, passwordParallelism, passwordKeyLen)
	return encodePasswordHash(salt, key), nil
}

// VerifyPassword reports whether password is the one encoded in the stored PHC string.
//
// It returns nil on a match, ErrPasswordMismatch when the password is simply not the
// right one, and ErrPasswordHashUnreadable when the stored value cannot be read at all;
// an over-long password is refused with ErrPasswordTooLong before any work happens.
//
// The comparison of the derived keys is constant time (crypto/subtle): a byte-by-byte
// `==` leaks, through its running time, how much of the digest a wrong guess matched,
// which is the one channel a memory-hard KDF cannot defend by itself.
//
// The derived key is recomputed with THIS build's parameters, never with the ones the
// string claims. The m/t/p triples in the string are validated by equality against the
// declared set and then ignored: a verifier that honoured them would let a stored row
// ask this process for an arbitrary amount of memory (a hash claiming m=4 GiB is a
// denial of service with a valid-looking header), and a row written by another
// parameter set is a data change that deserves an explicit migration step, not a
// silent code path.
func VerifyPassword(encoded, password string) error {
	if len(password) > MaxPasswordLen {
		return fmt.Errorf("%w (máximo %d bytes)", ErrPasswordTooLong, MaxPasswordLen)
	}

	salt, want, err := decodePasswordHash(encoded)
	if err != nil {
		return err
	}

	got := argon2.IDKey([]byte(password), salt, passwordIterations, passwordMemoryKiB, passwordParallelism, passwordKeyLen)
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrPasswordMismatch
	}
	return nil
}

// encodePasswordHash renders the PHC string of one derived key. The parameters travel
// in the string so a stored hash is self-describing, which is what makes a future
// parameter change a deliberate, auditable decision instead of a silent one.
func encodePasswordHash(salt, key []byte) string {
	return fmt.Sprintf("$%s$v=%d$m=%d,t=%d,p=%d$%s$%s",
		passwordAlgorithm,
		argon2.Version,
		passwordMemoryKiB,
		passwordIterations,
		passwordParallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	)
}

// decodePasswordHash reads a stored PHC string and returns the salt and the key it
// declares, refusing everything this build does not write.
//
// Every refusal is ErrPasswordHashUnreadable with a cause that says which part failed:
// the cause is for the log, never for the person at the login form.
func decodePasswordHash(encoded string) (salt, key []byte, err error) {
	// $argon2id$v=19$m=...,t=...,p=...$salt$key splits into a leading empty field
	// plus the five parts of the format.
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" {
		return nil, nil, unreadableHash("no tiene la forma PHC de cinco campos")
	}

	if parts[1] != passwordAlgorithm {
		return nil, nil, unreadableHash(fmt.Sprintf("el algoritmo %q no es %q", parts[1], passwordAlgorithm))
	}

	version, found := strings.CutPrefix(parts[2], "v=")
	if !found {
		return nil, nil, unreadableHash("no declara la versión del algoritmo")
	}
	if version != strconv.Itoa(argon2.Version) {
		return nil, nil, unreadableHash(fmt.Sprintf("la versión %q no es la %d", version, argon2.Version))
	}

	memory, iterations, parallelism, err := decodePasswordParams(parts[3])
	if err != nil {
		return nil, nil, err
	}
	if memory != passwordMemoryKiB || iterations != passwordIterations || parallelism != passwordParallelism {
		return nil, nil, unreadableHash(fmt.Sprintf(
			"los parámetros m=%d,t=%d,p=%d no son los declarados m=%d,t=%d,p=%d",
			memory, iterations, parallelism,
			passwordMemoryKiB, passwordIterations, passwordParallelism))
	}

	salt, err = base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return nil, nil, unreadableHash("el salt no es base64 válido")
	}
	if len(salt) != passwordSaltLen {
		return nil, nil, unreadableHash(fmt.Sprintf("el salt mide %d bytes, se esperaban %d", len(salt), passwordSaltLen))
	}

	key, err = base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return nil, nil, unreadableHash("la clave no es base64 válido")
	}
	if len(key) != passwordKeyLen {
		return nil, nil, unreadableHash(fmt.Sprintf("la clave mide %d bytes, se esperaban %d", len(key), passwordKeyLen))
	}
	return salt, key, nil
}

// decodePasswordParams reads the "m=...,t=...,p=..." field: exactly the three keys of
// the format, each a positive integer, each at most once. The values are returned for
// the equality check above; they never size a computation.
func decodePasswordParams(field string) (memory, iterations, parallelism int, err error) {
	const (
		hasMemory = 1 << iota
		hasIterations
		hasParallelism
		allParams = hasMemory | hasIterations | hasParallelism
	)

	seen := 0
	for _, pair := range strings.Split(field, ",") {
		name, raw, found := strings.Cut(pair, "=")
		if !found {
			return 0, 0, 0, unreadableHash(fmt.Sprintf("el parámetro %q no tiene la forma nombre=valor", pair))
		}
		value, convErr := strconv.Atoi(raw)
		if convErr != nil || value <= 0 {
			return 0, 0, 0, unreadableHash(fmt.Sprintf("el parámetro %q no es un entero positivo", pair))
		}

		var bit int
		switch name {
		case "m":
			bit, memory = hasMemory, value
		case "t":
			bit, iterations = hasIterations, value
		case "p":
			bit, parallelism = hasParallelism, value
		default:
			return 0, 0, 0, unreadableHash(fmt.Sprintf("el parámetro %q no pertenece al formato", name))
		}
		if seen&bit != 0 {
			return 0, 0, 0, unreadableHash(fmt.Sprintf("el parámetro %q está repetido", name))
		}
		seen |= bit
	}

	if seen != allParams {
		return 0, 0, 0, unreadableHash("faltan parámetros m, t o p")
	}
	return memory, iterations, parallelism, nil
}

// unreadableHash wraps a cause as ErrPasswordHashUnreadable, so callers branch with
// errors.Is while the log keeps the detail.
func unreadableHash(cause string) error {
	return fmt.Errorf("%w: %s", ErrPasswordHashUnreadable, cause)
}
