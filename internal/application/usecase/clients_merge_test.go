package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application half of the client merge (RF3, F4 T7 S3): the use case the
// internal panel calls to fuse two rows of the same person.
//
// The tests go through the use case over the port double, so "a rejected merge wrote
// nothing" is an observable fact (calls == 0) instead of an inference, and the command the
// store received is read verbatim — including the actor, which must be the caller the use
// case was given and nothing else.
//
// What is pinned here is the use case's own contract: who may merge, the rules over the
// command it applies before any statement runs, that the adapter's business refusals cross
// this layer with their code, and that a database failure is never dressed up as one.

const (
	mergeOwnerID     = "00000000-0000-4000-8000-00000000b001"
	mergeAdminID     = "00000000-0000-4000-8000-00000000b002"
	mergeStaffID     = "00000000-0000-4000-8000-00000000b003"
	mergeClientID    = "00000000-0000-4000-8000-00000000b004"
	mergeSurvivorID  = "00000000-0000-4000-8000-00000000b101"
	mergeAbsorbedID  = "00000000-0000-4000-8000-00000000b102"
	mergeReasonText  = "mismo teléfono y mismo nombre: el cliente escribió dos veces"
	mergeTooLongText = 501
)

// fakeClientMerges is the domain.ClientMergeStore double: the answer it was scripted with
// and the commands it actually received.
type fakeClientMerges struct {
	outcome domain.ClientMergeOutcome
	err     error
	calls   []domain.ClientMerge
}

func (f *fakeClientMerges) MergeClients(_ context.Context, merge domain.ClientMerge) (domain.ClientMergeOutcome, error) {
	f.calls = append(f.calls, merge)
	if f.err != nil {
		return domain.ClientMergeOutcome{}, f.err
	}
	return f.outcome, nil
}

// mergeClientsUC wires the use case over the double.
func mergeClientsUC(t *testing.T, store *fakeClientMerges) *usecase.MergeClientsAdmin {
	t.Helper()
	uc, err := usecase.NewMergeClientsAdmin(store)
	if err != nil {
		t.Fatalf("NewMergeClientsAdmin() error = %v, se esperaba un caso de uso", err)
	}
	return uc
}

// validMergeCommand is the command of a merge that violates none of the use case's rules.
func validMergeCommand() dto.ClientMergeCommand {
	return dto.ClientMergeCommand{
		SurvivorID: mergeSurvivorID,
		AbsorbedID: mergeAbsorbedID,
		Reason:     mergeReasonText,
	}
}

// TestMergeClientsAdminRefusesEveryRoleBelowOwnerAndAdmin pins the RBAC re-assertion of
// AGENTS.md boundary contract 1: staff, a client and an unresolved caller are refused with
// the role code and the store is never reached.
func TestMergeClientsAdminRefusesEveryRoleBelowOwnerAndAdmin(t *testing.T) {
	callers := map[string]auth.Caller{
		"staff":      ticketCaller(mergeStaffID, auth.RoleStaff),
		"client":     ticketCaller(mergeClientID, auth.RoleClient),
		"unresolved": ticketCaller("", ""),
	}

	for name, caller := range callers {
		t.Run(name, func(t *testing.T) {
			store := &fakeClientMerges{}
			uc := mergeClientsUC(t, store)

			_, err := uc.Execute(context.Background(), caller, validMergeCommand())
			if err == nil {
				t.Fatalf("Execute() con un caller %s no falló", name)
			}
			var semantic *domain.SemanticError
			if !errors.As(err, &semantic) {
				t.Fatalf("Execute() error = %v, se esperaba un error semántico", err)
			}
			if semantic.Code() != usecase.CodeRoleNotAllowed {
				t.Fatalf("Execute() code = %v, se esperaba %v", semantic.Code(), usecase.CodeRoleNotAllowed)
			}
			if len(store.calls) != 0 {
				t.Fatalf("la fusión llegó al store %d vez/veces con un caller %s", len(store.calls), name)
			}
		})
	}
}

// TestMergeClientsAdminOwnerAndAdminMergeAndTheActorIsTheCaller pins the two authorized
// roles, the counters and flags arriving at the panel exactly as the store reported them,
// and — the advisory R1-merge-actor-existence-unverified closed in code — that the actor
// the store receives is the resolved caller, not a field of the command.
func TestMergeClientsAdminOwnerAndAdminMergeAndTheActorIsTheCaller(t *testing.T) {
	outcome := domain.ClientMergeOutcome{
		TicketsMoved:           7,
		BookingsMoved:          3,
		AlertsMoved:            11,
		DuplicateAlertsCleared: 2,
		PhoneTransferred:       false,
		EmailTransferred:       true,
	}

	callers := map[string]auth.Caller{
		"owner": ticketCaller(mergeOwnerID, auth.RoleOwner),
		"admin": ticketCaller(mergeAdminID, auth.RoleAdmin),
	}

	for name, caller := range callers {
		t.Run(name, func(t *testing.T) {
			store := &fakeClientMerges{outcome: outcome}
			uc := mergeClientsUC(t, store)

			result, err := uc.Execute(context.Background(), caller, validMergeCommand())
			if err != nil {
				t.Fatalf("Execute() error = %v, se esperaba una fusión", err)
			}

			if len(store.calls) != 1 {
				t.Fatalf("el store recibió %d fusión(es), se esperaba 1", len(store.calls))
			}
			received := store.calls[0]
			if received.ActorID != caller.ID {
				t.Fatalf("actor en el store = %q, se esperaba el caller %q", received.ActorID, caller.ID)
			}
			if received.SurvivorID != mergeSurvivorID || received.AbsorbedID != mergeAbsorbedID {
				t.Fatalf("el store recibió %q → %q, se esperaban %q → %q",
					received.SurvivorID, received.AbsorbedID, mergeSurvivorID, mergeAbsorbedID)
			}
			if received.Reason != mergeReasonText {
				t.Fatalf("motivo en el store = %q, se esperaba %q", received.Reason, mergeReasonText)
			}

			if result.SurvivorID != mergeSurvivorID || result.AbsorbedID != mergeAbsorbedID {
				t.Fatalf("el resultado nombra %q → %q", result.SurvivorID, result.AbsorbedID)
			}
			if result.Outcome != outcome {
				t.Fatalf("el resultado alteró el desenlace: %+v, se esperaba %+v", result.Outcome, outcome)
			}
		})
	}
}

// TestMergeClientsAdminRejectsCommandsThatCannotDescribeAMerge pins the rules the use case
// applies before any statement runs: an empty id, the same row on both sides, a reason of
// only whitespace and one over the bound. Every rejection carries the merge's own class and
// none of them reaches the store.
func TestMergeClientsAdminRejectsCommandsThatCannotDescribeAMerge(t *testing.T) {
	commands := map[string]dto.ClientMergeCommand{
		"sin sobreviviente": {
			AbsorbedID: mergeAbsorbedID,
			Reason:     mergeReasonText,
		},
		"sin absorbido": {
			SurvivorID: mergeSurvivorID,
			Reason:     mergeReasonText,
		},
		"la misma fila en los dos lados": {
			SurvivorID: mergeSurvivorID,
			AbsorbedID: mergeSurvivorID,
			Reason:     mergeReasonText,
		},
		"motivo en blanco": {
			SurvivorID: mergeSurvivorID,
			AbsorbedID: mergeAbsorbedID,
			Reason:     "   \n\t ",
		},
		"motivo demasiado largo": {
			SurvivorID: mergeSurvivorID,
			AbsorbedID: mergeAbsorbedID,
			Reason:     strings.Repeat("a", mergeTooLongText),
		},
	}

	for name, cmd := range commands {
		t.Run(name, func(t *testing.T) {
			store := &fakeClientMerges{}
			uc := mergeClientsUC(t, store)

			_, err := uc.Execute(context.Background(), ticketCaller(mergeOwnerID, auth.RoleOwner), cmd)
			if err == nil {
				t.Fatalf("Execute() no rechazó una fusión con %s", name)
			}
			var semantic *domain.SemanticError
			if !errors.As(err, &semantic) {
				t.Fatalf("Execute() error = %v, se esperaba un error semántico", err)
			}
			if semantic.Code() != domain.CodeInvalidClientMerge {
				t.Fatalf("Execute() code = %v, se esperaba %v", semantic.Code(), domain.CodeInvalidClientMerge)
			}
			if strings.TrimSpace(semantic.Message()) == "" {
				t.Fatalf("el rechazo de %s no trae frase para el operador", name)
			}
			if len(store.calls) != 0 {
				t.Fatalf("una fusión rechazada (%s) llegó al store %d vez/veces", name, len(store.calls))
			}
		})
	}
}

// TestMergeClientsAdminStoresTheTrimmedCommand pins the trim the form makes necessary:
// a textarea sends the newline a person left behind, and what the audit row stores has to
// be the sentence the operator meant, not their whitespace.
func TestMergeClientsAdminStoresTheTrimmedCommand(t *testing.T) {
	store := &fakeClientMerges{}
	uc := mergeClientsUC(t, store)

	cmd := validMergeCommand()
	cmd.SurvivorID = "  " + mergeSurvivorID + " "
	cmd.Reason = "\n  " + mergeReasonText + "  \n"

	result, err := uc.Execute(context.Background(), ticketCaller(mergeOwnerID, auth.RoleOwner), cmd)
	if err != nil {
		t.Fatalf("Execute() error = %v, se esperaba una fusión", err)
	}
	if len(store.calls) != 1 {
		t.Fatalf("el store recibió %d fusión(es), se esperaba 1", len(store.calls))
	}
	if store.calls[0].SurvivorID != mergeSurvivorID {
		t.Fatalf("sobreviviente en el store = %q, se esperaba %q", store.calls[0].SurvivorID, mergeSurvivorID)
	}
	if store.calls[0].Reason != mergeReasonText {
		t.Fatalf("motivo en el store = %q, se esperaba %q", store.calls[0].Reason, mergeReasonText)
	}
	if result.SurvivorID != mergeSurvivorID {
		t.Fatalf("el resultado nombra %q, se esperaba %q", result.SurvivorID, mergeSurvivorID)
	}
}

// TestMergeClientsAdminPassesTheAdapterRefusalsThroughByCode pins that the adapter's three
// business refusals cross this layer untouched: same code, same sentence, and no internal
// prefix riding along on the text the operator reads.
func TestMergeClientsAdminPassesTheAdapterRefusalsThroughByCode(t *testing.T) {
	refusals := map[domain.ErrorCode]string{
		domain.CodeClientAlreadyMerged: "ese cliente ya fue fusionado en otro; no se puede fusionar dos veces",
		domain.CodeClientNotFound:      "no existe el cliente que se quiere fusionar",
		domain.CodeInvalidClientMerge:  "el cliente que sobrevive ya fue fusionado en otro: elegí la fila que quedó",
	}

	for code, sentence := range refusals {
		t.Run(string(code), func(t *testing.T) {
			store := &fakeClientMerges{err: domain.NewSemanticError(code, sentence)}
			uc := mergeClientsUC(t, store)

			_, err := uc.Execute(context.Background(), ticketCaller(mergeAdminID, auth.RoleAdmin), validMergeCommand())
			if err == nil {
				t.Fatalf("Execute() no propagó el rechazo %v del adaptador", code)
			}
			var semantic *domain.SemanticError
			if !errors.As(err, &semantic) {
				t.Fatalf("Execute() error = %v, se esperaba un error semántico", err)
			}
			if semantic.Code() != code {
				t.Fatalf("Execute() code = %v, se esperaba %v", semantic.Code(), code)
			}
			if semantic.Message() != sentence {
				t.Fatalf("Execute() message = %q, se esperaba %q", semantic.Message(), sentence)
			}
			if err.Error() != sentence {
				t.Fatalf("el rechazo llegó con texto agregado: %q", err.Error())
			}
		})
	}
}

// TestMergeClientsAdminKeepsStoreFailuresInternal pins the other half of the previous test:
// a database failure is not a business rejection, it keeps its cause for the log and it is
// left to the transport's sanitization boundary.
func TestMergeClientsAdminKeepsStoreFailuresInternal(t *testing.T) {
	cause := errors.New("database is locked")
	store := &fakeClientMerges{err: cause}
	uc := mergeClientsUC(t, store)

	_, err := uc.Execute(context.Background(), ticketCaller(mergeOwnerID, auth.RoleOwner), validMergeCommand())
	if err == nil {
		t.Fatalf("Execute() no propagó el fallo del store")
	}
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		t.Fatalf("un fallo de base se disfrazó de error semántico: %v", semantic.Message())
	}
	if !errors.Is(err, cause) {
		t.Fatalf("Execute() error = %v, se esperaba el fallo original envuelto", err)
	}
}

// TestNewMergeClientsAdminRequiresAStore pins the fail-closed wiring: without the port there
// is no merge to order, and the refusal happens at construction instead of per request.
func TestNewMergeClientsAdminRequiresAStore(t *testing.T) {
	if _, err := usecase.NewMergeClientsAdmin(nil); err == nil {
		t.Fatalf("NewMergeClientsAdmin(nil) no falló")
	}
}
