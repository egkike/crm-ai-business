package usecase_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/repository"
)

func newLockout(t *testing.T) (*usecase.LockoutAdmin, *repository.LoginAttemptsRepo) {
	t.Helper()
	handle, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "crm.db"))
	if err != nil {
		t.Fatalf("db.Open(): %v", err)
	}
	t.Cleanup(func() { _ = handle.Close() })
	store, err := repository.NewLoginAttemptsRepo(handle)
	if err != nil {
		t.Fatalf("NewLoginAttemptsRepo(): %v", err)
	}
	admin, err := usecase.NewLockoutAdmin(store)
	if err != nil {
		t.Fatalf("NewLockoutAdmin(): %v", err)
	}
	return admin, store
}

func seed(t *testing.T, store *repository.LoginAttemptsRepo, identifier string, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		if _, err := store.RegisterLoginFailure(context.Background(), identifier, "2026-01-01T12:00:00.000Z", 5); err != nil {
			t.Fatalf("RegisterLoginFailure(): %v", err)
		}
	}
}

// TestLockoutAdminClear pins the operator's exit (RF13) against a real migrated file.
func TestLockoutAdminClear(t *testing.T) {
	admin, store := newLockout(t)
	ctx := context.Background()
	seed(t, store, "duenia@example.com", 9)
	seed(t, store, "staff@example.com", 4)

	for _, blank := range []string{"", "   "} {
		var semantic *domain.SemanticError
		if _, err := admin.Clear(ctx, blank); !errors.As(err, &semantic) {
			t.Fatalf("Clear(%q) = %v; se esperaba *domain.SemanticError", blank, err)
		}
	}

	cleared, err := admin.Clear(ctx, "  Duenia@Example.COM  ")
	if err != nil || !cleared.Found || cleared.Failures != 9 || cleared.Identifier != "duenia@example.com" {
		t.Fatalf("Clear() = %+v, %v; se esperaba la clave del gate con 9 fallos (y el blanco sin escribir)", cleared, err)
	}
	if attempts, found, err := store.LoadLoginAttempts(ctx, "duenia@example.com"); err != nil || found || attempts.Failures != 0 {
		t.Fatalf("el estado borrado sigue leyéndose: %+v found=%v err=%v", attempts, found, err)
	}
	if again, err := admin.Clear(ctx, "duenia@example.com"); err != nil || again.Found || again.Failures != 0 {
		t.Fatalf("Clear() sin estado = %+v, %v; debía ser inocuo", again, err)
	}
	if other, found, err := store.LoadLoginAttempts(ctx, "staff@example.com"); err != nil || !found || other.Failures != 4 {
		t.Fatalf("el estado de otro identificador = %+v found=%v err=%v; debía seguir con 4 fallos", other, found, err)
	}
}
