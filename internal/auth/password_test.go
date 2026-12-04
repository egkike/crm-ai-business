package auth

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// This file pins the password primitive of RF13: Argon2id in the PHC format, one
// random salt per hash, a constant-time comparison, and the three internal outcomes a
// login handler has to tell apart (match, wrong password, unreadable stored hash).
//
// The assertions are on the observable contract — the string the hasher produces and
// the error the verifier returns — never on intermediate values: the salt and the key
// are compared by decoding the string, exactly as a reader of `accounts.password_hash`
// would.

// phcString builds a PHC string from its parts, so a test can craft the hashes this
// build REFUSES (a foreign parameter set, a broken base64 field, another algorithm).
func phcString(algorithm, version, params, saltB64, keyB64 string) string {
	return fmt.Sprintf("$%s$%s$%s$%s$%s", algorithm, version, params, saltB64, keyB64)
}

// realHash returns a hash produced by this build, split into the fields a crafted
// variant needs to keep (the salt and the key of a genuine hash).
func realHash(t *testing.T) (encoded, saltB64, keyB64 string) {
	t.Helper()
	encoded, err := HashPassword("contraseña-de-prueba")
	if err != nil {
		t.Fatalf("HashPassword() error inesperado: %v", err)
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 {
		t.Fatalf("el hash no tiene la forma PHC esperada: %q", encoded)
	}
	return encoded, parts[4], parts[5]
}

// TestHashPasswordRoundTrip pins the happy path and the shape of the stored value: the
// PHC header with the declared parameters, a 16-byte salt and a 32-byte key, and a
// verifier that accepts the password it was made from.
func TestHashPasswordRoundTrip(t *testing.T) {
	const password = "una-contraseña-larga-y-propia"

	encoded, err := HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword() error inesperado: %v", err)
	}

	const header = "$argon2id$v=19$m=65536,t=3,p=2$"
	if !strings.HasPrefix(encoded, header) {
		t.Fatalf("hash = %q, se esperaba el prefijo PHC %q", encoded, header)
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 {
		t.Fatalf("hash = %q, se esperaban los cinco campos PHC", encoded)
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		t.Fatalf("el salt no es base64 sin relleno: %v", err)
	}
	if len(salt) != 16 {
		t.Fatalf("el salt mide %d bytes, se esperaban 16", len(salt))
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		t.Fatalf("la clave no es base64 sin relleno: %v", err)
	}
	if len(key) != 32 {
		t.Fatalf("la clave mide %d bytes, se esperaban 32", len(key))
	}

	if err := VerifyPassword(encoded, password); err != nil {
		t.Fatalf("VerifyPassword() rechazó la contraseña correcta: %v", err)
	}
}

// TestVerifyPasswordWrongPassword pins the ordinary rejection: a wrong password is
// ErrPasswordMismatch, and NOT the unreadable-hash error. The two are different
// operational facts, so a handler can count the first as a failed login and must treat
// the second as a corrupt row.
func TestVerifyPasswordWrongPassword(t *testing.T) {
	encoded, err := HashPassword("la-correcta")
	if err != nil {
		t.Fatalf("HashPassword() error inesperado: %v", err)
	}

	for _, wrong := range []string{"la-correcta ", " La-correcta", "la-correct", "", "la-correctaa"} {
		err := VerifyPassword(encoded, wrong)
		if !errors.Is(err, ErrPasswordMismatch) {
			t.Fatalf("VerifyPassword(%q) = %v, se esperaba ErrPasswordMismatch", wrong, err)
		}
		if errors.Is(err, ErrPasswordHashUnreadable) {
			t.Fatalf("VerifyPassword(%q) informó un hash ilegible para una contraseña simplemente incorrecta", wrong)
		}
	}
}

// TestVerifyPasswordUnreadableHash pins the second, distinct failure: a stored value
// this build cannot interpret. Every case here is data corruption or a hash written by
// another implementation, and none of them may be reported as "wrong password".
func TestVerifyPasswordUnreadableHash(t *testing.T) {
	full, saltB64, keyB64 := realHash(t)

	cases := map[string]string{
		"vacío":                        "",
		"sin forma PHC":                "no-es-un-hash",
		"campos de menos (truncado)":   phcString("argon2id", "v=19", "m=65536,t=3,p=2", saltB64, ""),
		"campos de más":                phcString("argon2id", "v=19", "m=65536,t=3,p=2", saltB64, keyB64) + "$extra",
		"otro algoritmo":               phcString("argon2i", "v=19", "m=65536,t=3,p=2", saltB64, keyB64),
		"versión vieja":                phcString("argon2id", "v=16", "m=65536,t=3,p=2", saltB64, keyB64),
		"sin versión":                  phcString("argon2id", "19", "m=65536,t=3,p=2", saltB64, keyB64),
		"otra memoria":                 phcString("argon2id", "v=19", "m=131072,t=3,p=2", saltB64, keyB64),
		"otras iteraciones":            phcString("argon2id", "v=19", "m=65536,t=1,p=2", saltB64, keyB64),
		"otro paralelismo":             phcString("argon2id", "v=19", "m=65536,t=3,p=1", saltB64, keyB64),
		"parámetro de más":             phcString("argon2id", "v=19", "m=65536,t=3,p=2,k=1", saltB64, keyB64),
		"parámetro repetido":           phcString("argon2id", "v=19", "m=65536,m=65536,t=3,p=2", saltB64, keyB64),
		"parámetro que falta":          phcString("argon2id", "v=19", "m=65536,t=3", saltB64, keyB64),
		"parámetro no numérico":        phcString("argon2id", "v=19", "m=abc,t=3,p=2", saltB64, keyB64),
		"parámetro cero":               phcString("argon2id", "v=19", "m=0,t=3,p=2", saltB64, keyB64),
		"parámetro negativo":           phcString("argon2id", "v=19", "m=-1,t=3,p=2", saltB64, keyB64),
		"parámetro sin forma":          phcString("argon2id", "v=19", "m65536,t=3,p=2", saltB64, keyB64),
		"salt base64 roto":             phcString("argon2id", "v=19", "m=65536,t=3,p=2", "no*base64", keyB64),
		"clave base64 roto":            phcString("argon2id", "v=19", "m=65536,t=3,p=2", saltB64, "no*base64"),
		"salt de largo equivocado":     phcString("argon2id", "v=19", "m=65536,t=3,p=2", base64.RawStdEncoding.EncodeToString([]byte("corto")), keyB64),
		"clave de largo equivocado":    phcString("argon2id", "v=19", "m=65536,t=3,p=2", saltB64, base64.RawStdEncoding.EncodeToString([]byte("clave-corta"))),
		"hash legítimo pero recortado": strings.TrimSuffix(full, keyB64[len(keyB64)-4:]),
	}

	for name, encoded := range cases {
		t.Run(name, func(t *testing.T) {
			err := VerifyPassword(encoded, "contraseña-de-prueba")
			if !errors.Is(err, ErrPasswordHashUnreadable) {
				t.Fatalf("VerifyPassword() = %v, se esperaba ErrPasswordHashUnreadable", err)
			}
			if errors.Is(err, ErrPasswordMismatch) {
				t.Fatalf("VerifyPassword() informó 'no coincide' para un hash ilegible: %v", err)
			}
		})
	}
}

// TestHashPasswordRandomSalt pins the per-hash salt: the same password hashed twice
// yields two different strings (different salts, different keys) and BOTH verify. A
// shared salt would let one precomputed table attack every row at once.
func TestHashPasswordRandomSalt(t *testing.T) {
	const password = "la-misma-contraseña"

	first, err := HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword() error inesperado: %v", err)
	}
	second, err := HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword() error inesperado: %v", err)
	}

	if first == second {
		t.Fatalf("dos hashes de la misma contraseña son idénticos (%q): el salt no es aleatorio", first)
	}
	if err := VerifyPassword(first, password); err != nil {
		t.Fatalf("el primer hash no verifica: %v", err)
	}
	if err := VerifyPassword(second, password); err != nil {
		t.Fatalf("el segundo hash no verifica: %v", err)
	}

	// El salt distinto es la única diferencia de los valores derivados: el hash de la
	// misma contraseña con otro salt no verifica contra el original.
	if err := VerifyPassword(first, password+"x"); !errors.Is(err, ErrPasswordMismatch) {
		t.Fatalf("VerifyPassword() con otra contraseña = %v, se esperaba ErrPasswordMismatch", err)
	}
}

// TestPasswordLenBoundary pins the 1 KiB bound: an empty password and exactly
// MaxPasswordLen are handled (policy is the panel's business, not the hasher's), and
// MaxPasswordLen+1 is refused on BOTH sides — hashing and verifying — because a
// megabyte handed to Argon2id is a denial of service dressed as a login attempt.
func TestPasswordLenBoundary(t *testing.T) {
	const maxLen = MaxPasswordLen
	atLimit := strings.Repeat("a", maxLen)

	t.Run("una contraseña vacía se puede guardar y verificar", func(t *testing.T) {
		encoded, err := HashPassword("")
		if err != nil {
			t.Fatalf("HashPassword(\"\") error inesperado: %v", err)
		}
		if err := VerifyPassword(encoded, ""); err != nil {
			t.Fatalf("VerifyPassword(\"\") rechazó la contraseña vacía guardada: %v", err)
		}
		if err := VerifyPassword(encoded, "a"); !errors.Is(err, ErrPasswordMismatch) {
			t.Fatalf("VerifyPassword(\"a\") sobre una contraseña vacía = %v, se esperaba ErrPasswordMismatch", err)
		}
	})

	t.Run("la contraseña del límite exacto se acepta y verifica", func(t *testing.T) {
		encoded, err := HashPassword(atLimit)
		if err != nil {
			t.Fatalf("HashPassword() con %d bytes error inesperado: %v", maxLen, err)
		}
		if err := VerifyPassword(encoded, atLimit); err != nil {
			t.Fatalf("VerifyPassword() rechazó la contraseña del límite: %v", err)
		}
	})

	t.Run("un byte más que el límite se rechaza al hashear y al verificar", func(t *testing.T) {
		tooLong := atLimit + "a"
		if _, err := HashPassword(tooLong); !errors.Is(err, ErrPasswordTooLong) {
			t.Fatalf("HashPassword() con %d bytes = %v, se esperaba ErrPasswordTooLong", len(tooLong), err)
		}

		encoded, err := HashPassword(atLimit)
		if err != nil {
			t.Fatalf("HashPassword() error inesperado: %v", err)
		}
		if err := VerifyPassword(encoded, tooLong); !errors.Is(err, ErrPasswordTooLong) {
			t.Fatalf("VerifyPassword() con %d bytes = %v, se esperaba ErrPasswordTooLong", len(tooLong), err)
		}
	})
}

// TestVerifyRejectsForeignParameters pins the fail-closed reading of the PHC header: a
// hash that declares parameters this build does not write is REFUSED, never recomputed
// with its own numbers. Honouring a stored m=4 GiB would turn one row into a denial of
// service, and a row from another parameter set is a migration decision, not a silent
// code path.
func TestVerifyRejectsForeignParameters(t *testing.T) {
	_, saltB64, keyB64 := realHash(t)

	foreign := map[string]string{
		"memoria de 4 GiB":      "m=4194304,t=3,p=2",
		"una sola iteración":    "m=65536,t=1,p=2",
		"paralelismo de 64":     "m=65536,t=3,p=64",
		"parámetros por encima": "m=65536,t=10,p=2",
	}

	for name, params := range foreign {
		t.Run(name, func(t *testing.T) {
			encoded := phcString("argon2id", "v=19", params, saltB64, keyB64)
			err := VerifyPassword(encoded, "contraseña-de-prueba")
			if !errors.Is(err, ErrPasswordHashUnreadable) {
				t.Fatalf("VerifyPassword() con %s = %v, se esperaba ErrPasswordHashUnreadable", params, err)
			}
		})
	}
}
