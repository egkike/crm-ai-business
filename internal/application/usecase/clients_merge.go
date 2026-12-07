package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of the client merge (RF3, F4 T7): the use case the
// internal panel calls to fuse two rows that turned out to be the same person.
//
// # What it owns
//
// Three things, and nothing else. The authorization, re-asserted here because AGENTS.md
// boundary contract 1 demands the double gate: the panel filters the screen by role, and
// this assertion is the independent barrier that still holds when the same use case is
// reached from another adapter. The command's own rules, in Spanish, before any
// statement runs. And the answer the screen renders.
//
// # What it does not own
//
// The merge itself. Whether both rows exist, whether the duplicate was already absorbed,
// and what exactly moved are facts of the store: the adapter reads them inside the
// transaction that writes, and reports every business refusal as *domain.SemanticError.
// This layer passes those refusals through untouched instead of guessing a cause from
// their text.
//
// # The actor, and the advisory that closes here
//
// The command carries no actor, and the use case fills domain.ClientMerge.ActorID from
// the caller it was given. With the panel, that caller is the session's row, resolved
// against `accounts` by the identity chain before the use case runs; a merge ordered by
// an account that does not exist is therefore not reachable, and the audit row names a
// real person by construction. Adding an existence read here would be a second reader of
// a fact the resolver already settled. That is the disposition of the accepted advisory
// R1-merge-actor-existence-unverified (odd/tasks/backlog.md): the actor comes from the
// resolved caller and from nowhere else.
//
// # Where Validate lives, and why it is not repeated
//
// The rules over the command's own fields (both ids present and different, an actor, a
// reason that says something) belong to domain.ClientMerge and are enforced by its
// Validate. This file adds only what the domain has no opinion about: the trim the panel
// form makes necessary and the length bound of the reason. Duplicating the domain's
// rules here would be a second wording that can disagree with the one the adapter
// applies.

// maxClientMergeReasonLen bounds the operator's reason. The audit column has no CHECK, so
// this is the only bound the text has: it is a sentence a person types about why two rows
// are the same human, so the bound is a paragraph, not a page — what needs more than this
// is a case file, not a reason.
const maxClientMergeReasonLen = 500

// requireClientMerger re-asserts the authority of the merge: the product decision of
// odd/tasks/internal-panel.md L46 makes it Owner and Admin (auth.CanManageWorkflows), the
// two roles that configure the business, against the partial wording of the PRD's
// acceptance criterion.
//
// The message names the two roles instead of saying "tu rol no permite": a staff member
// who reads only "no podés" reasonably assumes a bug, and the sentence that names who can
// tells them who to ask.
func requireClientMerger(caller auth.Caller) error {
	if caller.Role.CanManageWorkflows() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed,
		"solo el Owner y el Admin pueden fusionar clientes.")
}

// MergeClientsAdmin is the F4 T7 use case behind the panel's merge of two client rows
// (RF3: "fusiona duplicados preservando historia (tickets, reservas, eventos)").
type MergeClientsAdmin struct {
	store domain.ClientMergeStore
}

// NewMergeClientsAdmin wires the use case. A nil store is a fail-closed wiring error:
// without persistence there is no merge to order.
func NewMergeClientsAdmin(store domain.ClientMergeStore) (*MergeClientsAdmin, error) {
	if store == nil {
		return nil, errors.New("clientes: se requiere un ClientMergeStore para fusionarlos")
	}
	return &MergeClientsAdmin{store: store}, nil
}

// Execute merges the absorbed client into the survivor and reports what moved.
//
// The order is the one every administration use case of this package follows:
// authorization, then the command's own rules, then the store. A rejection in the first
// two steps writes nothing, which is what the panel promises when it shows the sentence.
func (uc *MergeClientsAdmin) Execute(ctx context.Context, caller auth.Caller, cmd dto.ClientMergeCommand) (dto.ClientMergeResult, error) {
	if err := requireClientMerger(caller); err != nil {
		return dto.ClientMergeResult{}, err
	}

	merge, err := mergeCommand(caller, cmd)
	if err != nil {
		return dto.ClientMergeResult{}, err
	}

	outcome, err := uc.store.MergeClients(ctx, merge)
	if err != nil {
		return dto.ClientMergeResult{}, mergeStoreError(err)
	}

	return dto.ClientMergeResult{
		SurvivorID: merge.SurvivorID,
		AbsorbedID: merge.AbsorbedID,
		Outcome:    outcome,
	}, nil
}

// mergeCommand turns the panel's command into the domain's, with the actor taken from the
// resolved caller and the text trimmed.
//
// The trim is the form's, not the domain's: a textarea sends the trailing newline a
// person left behind, and a reason of only whitespace must not reach the store as a
// stored " " that the CHECK would reject with a driver error.
func mergeCommand(caller auth.Caller, cmd dto.ClientMergeCommand) (domain.ClientMerge, error) {
	merge := domain.ClientMerge{
		SurvivorID: strings.TrimSpace(cmd.SurvivorID),
		AbsorbedID: strings.TrimSpace(cmd.AbsorbedID),
		ActorID:    caller.ID,
		Reason:     strings.TrimSpace(cmd.Reason),
	}

	// The domain's own rules, in the domain's own words: they are the same ones the
	// adapter applies before opening its transaction, so the caller reads one sentence
	// whichever layer happens to catch it.
	if err := merge.Validate(); err != nil {
		return domain.ClientMerge{}, err
	}

	if utf8.RuneCountInString(merge.Reason) > maxClientMergeReasonLen {
		return domain.ClientMerge{}, newSemanticError(domain.CodeInvalidClientMerge, fmt.Sprintf(
			"el motivo de la fusión no puede superar los %d caracteres.", maxClientMergeReasonLen))
	}

	return merge, nil
}

// mergeStoreError separates the two answers a failed merge can have.
//
// A *domain.SemanticError is a business refusal the adapter already phrased in Spanish
// (the duplicate was absorbed before, one of the rows does not exist), and it is returned
// bare so nothing internal — a wrapped prefix, a statement, an id — can ride along into
// the answer the operator reads. Everything else is an internal failure and stays one:
// it is wrapped for the log and must collapse to a generic error at the transport's
// sanitization boundary, never be dressed up as a business rejection.
func mergeStoreError(err error) error {
	var semantic *domain.SemanticError
	if errors.As(err, &semantic) {
		return semantic
	}
	return fmt.Errorf("clientes: fusionar: %w", err)
}
