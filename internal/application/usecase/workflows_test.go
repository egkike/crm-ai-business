package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the CREATE-ONLY half of the workflow configuration save (odd/tasks/internal-panel.md,
// S6), and the reason it is a separate write: the create-or-replace save means "this is the config of
// this type", which is correct for an edit and destructive for a create — a type created between the
// panel's read and this write would have its whole pipeline replaced by somebody who only meant to
// define a new one (backlog row R1-create-collision-toctou).
//
// So the collision stopped being a read the caller takes before saving and became a WRITE the store
// cannot fake: a pure INSERT whose UNIQUE name fails. These tests pin the use case's half of it —
// which write it reaches, what it answers when that write refuses, and that nothing is written when
// it does.

// CreateConfig is the create-only write the administration port demands
// (domain.WorkflowConfigAdminStore), and the double's half of the store's barrier: a name already
// held answers created=false and changes nothing, and a broken store answers its error.
//
// The method is declared HERE, beside the create-only suites, because the double's type lives in
// admin_test.go — a file this unit does not edit — and Go lets a method of a type be declared in any
// file of its package. `creates` is the same counter the create-or-replace write uses for a new type
// row, so "a type row was created" and "a type row was replaced" stay distinguishable: only the
// create-or-replace write appends to `upserts`.
func (f *fakeAdminWorkflows) CreateConfig(_ context.Context, cfg domain.WorkflowConfig) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	if _, existed := f.configs[cfg.TypeName]; existed {
		// The UNIQUE name of the pure INSERT: the type was taken, nothing is written.
		return false, nil
	}
	f.configs[cfg.TypeName] = cfg
	f.creates++
	return true, nil
}

// newCreateFixture wires the save use case over the administration double (which the PORT makes
// create-capable), with the areas and the occupancy reader the save already needs.
func newCreateFixture(t *testing.T, store *fakeAdminWorkflows) *usecase.SaveWorkflowConfig {
	t.Helper()

	save, err := usecase.NewSaveWorkflowConfig(store, newFakeOccupancy(map[string]map[string]int{}),
		newFakeAreas(domain.Area{ID: ventasArea, Name: "Ventas"}))
	if err != nil {
		t.Fatalf("NewSaveWorkflowConfig() error inesperado: %v", err)
	}
	return save
}

// postventaConfig is a valid pipeline of a type nobody configured yet.
func postventaConfig() domain.WorkflowConfig {
	return domain.WorkflowConfig{
		TypeName:     "postventa",
		InitialState: "abierto",
		States:       []domain.StateConfig{{Name: "abierto"}, {Name: "cerrado"}},
		Transitions: []domain.TransitionConfig{
			{From: "abierto", To: "cerrado", MinRole: domain.TransitionRoleStaff},
		},
	}
}

// TestCreateWorkflowTypeReachesTheCreateOnlyWrite pins the write the panel's create goes through:
// the create-only one, never the create-or-replace one, even though the store answers both.
func TestCreateWorkflowTypeReachesTheCreateOnlyWrite(t *testing.T) {
	store := newFakeAdminWorkflows(domain.ConsultaTemplate())
	save := newCreateFixture(t, store)
	config := postventaConfig()

	result, err := save.Create(context.Background(), adminOwner(), configInput(config, "ventas"))
	if err != nil {
		t.Fatalf("Create() error inesperado: %v", err)
	}
	if !result.Created {
		t.Fatal("Created = false en un alta que creó el tipo")
	}
	if len(store.upserts) != 0 {
		t.Fatalf("el alta pasó por el guardado create-or-replace: %+v", store.upserts)
	}
	if store.creates != 1 || len(store.upserts) != 0 {
		t.Fatalf("altas = %d, guardados create-or-replace = %d; se espera una alta y ningún reemplazo", store.creates, len(store.upserts))
	}
	// El área por defecto la resuelve el caso de uso, y la respuesta es lo que la base guarda.
	if got, want := store.configs["postventa"].DefaultAreaID, ventasArea; got != want {
		t.Fatalf("default_area_id escrita = %q, se espera %q", got, want)
	}
	if result.DefaultAreaName != "Ventas" {
		t.Fatalf("default_area = %q, se espera el nombre canónico del área", result.DefaultAreaName)
	}
	if got, want := result.Config.TypeName, config.TypeName; got != want {
		t.Fatalf("la respuesta es del tipo %q, se espera %q", got, want)
	}
}

// TestCreateWorkflowTypeRefusesANameTakenBeforeTheWrite pins the collision where it now lives: the
// store's INSERT could not create the type because a row already carried that name — a type created
// between the read the form trusted and this write. The answer is the semantic rejection the panel
// shows, and NOTHING was written: the pipeline that was there is intact.
func TestCreateWorkflowTypeRefusesANameTakenBeforeTheWrite(t *testing.T) {
	existing := domain.ConsultaTemplate()
	store := newFakeAdminWorkflows(existing)
	save := newCreateFixture(t, store)

	_, err := save.Create(context.Background(), adminOwner(), configInput(domain.ConsultaTemplate(), "Ventas"))

	assertSemantic(t, err, usecase.CodeWorkflowTypeExists,
		fmt.Sprintf(usecase.WorkflowTypeExistsSentenceFormat, domain.ConsultaTemplate().TypeName))
	if len(store.upserts) != 0 {
		t.Fatalf("un alta rechazada pasó por el guardado create-or-replace: %+v", store.upserts)
	}
	if got := store.configs[existing.TypeName]; !reflect.DeepEqual(got, existing) {
		t.Fatalf("la config del tipo existente quedó pisada:\nleída = %+v\nse esperaba = %+v", got, existing)
	}
}

// TestCreateWorkflowTypeRefusesTheWholeInvalidConfig pins that the create keeps the save's fail-closed
// order: the domain validates the WHOLE config before the write, so an invalid config never reaches
// the store — a create is not a second, laxer owner of the workflow rules.
func TestCreateWorkflowTypeRefusesTheWholeInvalidConfig(t *testing.T) {
	store := newFakeAdminWorkflows()
	save := newCreateFixture(t, store)

	config := postventaConfig()
	config.Transitions = append(config.Transitions, domain.TransitionConfig{
		From: "abierto", To: "no-existe", MinRole: domain.TransitionRoleStaff,
	})

	_, err := save.Create(context.Background(), adminOwner(), configInput(config, ""))
	assertSemantic(t, err, usecase.CodeInvalidWorkflowTransition,
		"el estado de destino 'no-existe' no existe en el workflow.")

	if store.creates != 0 || len(store.upserts) != 0 {
		t.Fatalf("una config inválida llegó a la escritura: %d altas, %d guardados", store.creates, len(store.upserts))
	}
}

// TestCreateWorkflowTypeIsTheOwnersWrite pins the role gate on the new write: an admin and a staff
// are refused by the use case's own sentence, and the refusal happens before the store is touched.
func TestCreateWorkflowTypeIsTheOwnersWrite(t *testing.T) {
	for _, caller := range []auth.Caller{adminAdmin(), adminStaffCaller()} {
		t.Run(string(caller.Role), func(t *testing.T) {
			store := newFakeAdminWorkflows()
			save := newCreateFixture(t, store)

			_, err := save.Create(context.Background(), caller, configInput(postventaConfig(), ""))

			assertSemantic(t, err, usecase.CodeRoleNotAllowed, "solo el Owner puede configurar los workflows del negocio.")
			if store.creates != 0 || len(store.upserts) != 0 {
				t.Fatalf("un %s llegó a la escritura: %d altas, %d guardados", caller.Role, store.creates, len(store.upserts))
			}
		})
	}
}

// TestCreateWorkflowTypeReportsAStoreFailure pins the one non-semantic branch left: a store that cannot
// write is an internal error, never a collision and never a creation. (The OTHER branch this suite used
// to pin — a store that does not answer the create-only write — is gone because it became unreachable:
// the write is part of the administration port, so such a store no longer compiles where it is wired.)
func TestCreateWorkflowTypeReportsAStoreFailure(t *testing.T) {
	store := newFakeAdminWorkflows()
	store.err = errors.New("disco lleno")
	save := newCreateFixture(t, store)

	_, err := save.Create(context.Background(), adminOwner(), configInput(postventaConfig(), ""))

	if err == nil {
		t.Fatal("Create() con el almacén roto = nil error")
	}
	if _, semantic := err.(*domain.SemanticError); semantic {
		t.Fatalf("el fallo del almacén salió como rechazo de negocio: %v", err)
	}
	if len(store.configs) != 0 {
		t.Fatalf("el almacén roto dejó configs: %+v", store.configs)
	}
}

// TestCreateWorkflowTypeDoesNotChangeTheSave is the other side of the same contract: the edit save
// keeps answering create-or-replace through its own write, so the two paths never converge.
func TestCreateWorkflowTypeDoesNotChangeTheSave(t *testing.T) {
	store := newFakeAdminWorkflows(domain.ConsultaTemplate())
	save := newCreateFixture(t, store)

	result, err := save.Execute(context.Background(), adminOwner(), configInput(domain.ConsultaTemplate(), "Ventas"))
	if err != nil {
		t.Fatalf("Execute() error inesperado: %v", err)
	}
	if result.Created {
		t.Fatal("Execute() Created = true sobre un tipo existente")
	}
	if store.creates != 0 {
		t.Fatalf("el guardado de edición creó un tipo: %d", store.creates)
	}
	if len(store.upserts) != 1 {
		t.Fatalf("escrituras del guardado = %d, se espera una", len(store.upserts))
	}
}

// TestTheAdminStorePortCarriesTheCreateOnlyWrite pins WHERE the create-only write lives: in the
// domain port the save use case already depends on (domain.WorkflowConfigAdminStore), not in a
// capability the use case asserts at run time.
//
// The difference is not stylistic. A method the PORT declares is a method every store must answer, so
// the composition root proves the adapter has it when it is compiled — a missing one is a build
// failure, not a 500 on the first create. The test is written against the PORT type, so it type-checks
// only when the port carries the method with the signature the use case relies on.
func TestTheAdminStorePortCarriesTheCreateOnlyWrite(t *testing.T) {
	var store domain.WorkflowConfigAdminStore = newFakeAdminWorkflows()
	config := postventaConfig()

	created, err := store.CreateConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("CreateConfig() por el puerto error inesperado: %v", err)
	}
	if !created {
		t.Fatal("CreateConfig() por el puerto = created false para un tipo que no existía")
	}
	// La segunda vez el INSERT del puerto no puede crear: es la barrera, no un fallo.
	created, err = store.CreateConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("CreateConfig() por el puerto, segunda vez, error inesperado: %v", err)
	}
	if created {
		t.Fatal("CreateConfig() por el puerto creó dos veces el mismo tipo")
	}
}
