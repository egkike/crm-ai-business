package repository_test

import (
	"context"
	"errors"
	"testing"

	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// TestLookupIgnoresMergedClients pins the resolution half of the merge (T7 S3).
//
// A merge is only worth something if the absorbed row STOPS resolving. The marker
// (clients.merged_into, migration 11) is what says so, and the two client lookup
// predicates are the only place where it can be honoured: every channel path — a
// WhatsApp message, an e-mail, the registration seam — resolves through them.
//
// The state seeded below is the one a real merge produces: the survivor claimed the
// phone the absorbed row released, the survivor already had its own e-mail, so the
// absorbed e-mail could not be transferred and stayed on the absorbed row. That
// leftover is the shadow the advisory R1-enabled-shadow describes, and resolving it
// to a row that no longer answers would be the bug this test exists for.
func TestLookupIgnoresMergedClients(t *testing.T) {
	handle := openDB(t)
	ctx := context.Background()

	survivor, absorbed := uuid(901), uuid(902)
	phoneMoved, emailKept := "+5491100000901", "absorbido@example.com"
	survivorEmail := "sobreviviente@example.com"

	seedClient(t, handle, client{id: survivor, email: survivorEmail, name: "Sobreviviente"})
	seedClient(t, handle, client{id: absorbed, phone: phoneMoved, email: emailKept, name: "Absorbido"})

	lookup, err := repository.NewCallerLookup(handle)
	if err != nil {
		t.Fatalf("NewCallerLookup() error inesperado: %v", err)
	}

	// Before the merge both rows answer, which is exactly the duplicate RF3 describes.
	if identity, err := lookup.LookupCaller(ctx, phoneMoved); err != nil || identity.ID != absorbed {
		t.Fatalf("antes de fusionar, el teléfono debía resolver al absorbido: id=%q err=%v", identity.ID, err)
	}

	// The merge: the survivor takes the released phone, the absorbed row keeps its own
	// e-mail because the survivor already had one, and the row is marked.
	if _, err := handle.ExecContext(ctx,
		`UPDATE clients SET phone = NULL, merged_into = ? WHERE id = ?`, survivor, absorbed); err != nil {
		t.Fatalf("marcar el cliente absorbido: %v", err)
	}
	if _, err := handle.ExecContext(ctx,
		`UPDATE clients SET phone = ? WHERE id = ?`, phoneMoved, survivor); err != nil {
		t.Fatalf("transferir el teléfono: %v", err)
	}

	t.Run("el teléfono transferido resuelve al sobreviviente", func(t *testing.T) {
		identity, err := lookup.LookupCaller(ctx, phoneMoved)
		if err != nil {
			t.Fatalf("LookupCaller(%q) error inesperado: %v", phoneMoved, err)
		}
		if identity.ID != survivor {
			t.Fatalf("el teléfono transferido resolvió a %q, se esperaba al sobreviviente %q", identity.ID, survivor)
		}
	})

	t.Run("el sobreviviente sigue resolviendo por su propio email", func(t *testing.T) {
		identity, err := lookup.LookupCaller(ctx, survivorEmail)
		if err != nil {
			t.Fatalf("LookupCaller(%q) error inesperado: %v", survivorEmail, err)
		}
		if identity.ID != survivor {
			t.Fatalf("el email del sobreviviente resolvió a %q, se esperaba %q", identity.ID, survivor)
		}
	})

	t.Run("el identificador que quedó en el absorbido no resuelve", func(t *testing.T) {
		if _, err := lookup.LookupCaller(ctx, emailKept); !errors.Is(err, auth.ErrCallerNotFound) {
			t.Fatalf("el email del cliente fusionado resolvió (err=%v); un absorbido no puede seguir respondiendo", err)
		}
	})
}
