package dto

import "github.com/egkike/crm-ai-business/internal/domain"

// This file is the cross-layer contract of the client merge (RF3, F4 T7): the command
// the panel sends and the statement it renders back. Carriers only — every decision
// lives in internal/application/usecase and every statement in internal/repository
// (AGENTS.md boundary contract 4).

// ClientMergeCommand is one merge as the panel form sends it: which row survives, which
// row is absorbed, and why.
//
// There is deliberately no actor field. The account that orders a merge is the caller
// the transport resolved, and a form that could name it would be an authorization seam:
// the audit row has to record who actually pressed the button, never who the payload
// claims to be.
type ClientMergeCommand struct {
	// SurvivorID is the internal UUID of the row that keeps its identity and receives
	// the history of the other one.
	SurvivorID string

	// AbsorbedID is the internal UUID of the row that is marked as merged and stops
	// being the answer for its own identifiers that could not move.
	AbsorbedID string

	// Reason is why the two rows are the same person. Required on purpose: a merge is
	// irreversible in practice — two histories become one — so the audit row is only
	// worth something if it says why the two rows were judged to be the same human.
	Reason string
}

// ClientMergeResult is what a merge did, as the panel renders it to the operator.
//
// Outcome is the domain's own statement of what moved, instead of a second copy of its
// six fields: a parallel carrier here would be a dialect that drifts on the next counter
// the merge learns to report (the same reason dto.AreaRecord carries domain.Area).
//
// The two transfer flags deserve one warning the panel must issue and this carrier
// cannot state on its own. A false flag means "nothing was transferred", which happens
// both when the absorbed row had no such identifier and when the survivor already had a
// value of its own. Only the client read tells the two apart, so the screen compares the
// false flag with the absorbed row and warns the operator when a phone or an email
// stayed behind on a row that no longer answers for it — the accepted advisory
// R1-enabled-shadow, in its merge form.
type ClientMergeResult struct {
	// SurvivorID and AbsorbedID echo the rows the command named, so a rendered answer
	// states which merge it describes.
	SurvivorID string
	AbsorbedID string

	// Outcome reports the rows that moved and the identifiers that could not.
	Outcome domain.ClientMergeOutcome
}
