package domain

import (
	"context"
	"strings"
)

// This file is the domain of the client merge (RF3, F4 T7): the command, the
// statement of what a merge actually moved, and the port its adapter implements.
//
// The doctrine the schema enforces and this file has to respect: a client is
// merged, never deleted. The absorbed row keeps its tickets, its bookings, its
// events and every identifier that could not move; what changes is that it stops
// resolving, and that the survivor now answers for all of it.

const (
	// CodeInvalidClientMerge: the command violates its own rule — the same client
	// on both sides, a missing id, or a reason that says nothing.
	CodeInvalidClientMerge ErrorCode = "invalid_client_merge"

	// CodeClientAlreadyMerged: the row that must be absorbed was already absorbed
	// by another client. A duplicate is merged once; absorbing it again would
	// describe a merge that cannot happen and would split one history in two.
	CodeClientAlreadyMerged ErrorCode = "client_already_merged"
)

// clientIDLength is the length of an internal UUID primary key, the same CHECK
// ddlClients applies: an id that cannot be a row key is rejected before any
// statement runs, so the failure is a sentence and not a database error.
const clientIDLength = 36

// ClientMerge is one merge command: the row that survives, the row that is
// absorbed, the account that ordered it and the reason the operator gave.
//
// Reason is required on purpose. A merge is irreversible in practice — the
// history of two people becomes one — and the schema's audit row is only worth
// something if it says WHY the two rows were judged to be the same human.
type ClientMerge struct {
	SurvivorID string
	AbsorbedID string
	ActorID    string
	Reason     string
}

// Validate enforces the command's own rules before anything is written. It says
// nothing about whether the rows exist or are already merged: those are facts of
// the store, and the adapter reports them as its own semantic errors.
func (m ClientMerge) Validate() error {
	if len(m.SurvivorID) != clientIDLength {
		return NewSemanticError(CodeInvalidClientMerge, "indicá el cliente que sobrevive a la fusión")
	}
	if len(m.AbsorbedID) != clientIDLength {
		return NewSemanticError(CodeInvalidClientMerge, "indicá el cliente que se fusiona")
	}
	if m.SurvivorID == m.AbsorbedID {
		return NewSemanticError(CodeInvalidClientMerge, "no se puede fusionar un cliente consigo mismo")
	}
	if len(m.ActorID) != clientIDLength {
		return NewSemanticError(CodeInvalidClientMerge, "la fusión necesita la cuenta que la ejecuta")
	}
	if strings.TrimSpace(m.Reason) == "" {
		return NewSemanticError(CodeInvalidClientMerge, "explicá por qué estos dos clientes son la misma persona")
	}
	return nil
}

// ClientMergeOutcome reports what the merge did, which is what the panel shows
// back to the operator: how much history moved, and whether the absorbed row kept
// an identifier it could not hand over.
//
// PhoneTransferred and EmailTransferred are false in one situation that matters:
// the survivor already had a value of its own, so the absorbed row could not hand
// its own over without breaking the UNIQUE index on natural identifiers. The row
// keeps it — nothing is lost — but that value no longer resolves to anybody, and
// the operator has to be told, because the person behind it will keep writing
// from it. That is the advisory R1-enabled-shadow in its merge form.
// The client's own address (default_address/default_lat/default_lng, migration 8) is
// deliberately NOT part of this outcome and is not transferred: it stays on the
// absorbed row. Whose address wins when both rows have one is a product decision this
// feature was not asked to make, and guessing it — preferring the survivor's, or
// preferring the newest — would rewrite a place a person stated about themselves. The
// consequence is recorded in the feature document and the backlog: the survivor has no
// address to pre-fill from when only the absorbed row ever shared one.
type ClientMergeOutcome struct {
	TicketsMoved           int
	BookingsMoved          int
	AlertsMoved            int
	DuplicateAlertsCleared int
	PhoneTransferred       bool
	EmailTransferred       bool
}

// ClientMergeStore is the persistence contract of the merge (RF3).
//
// One call is ONE transaction: the receiving rows move, the absorbed row is
// marked, the audit row is written and the resolved alerts close — or the
// database is exactly as it was. A half-merge would leave tickets pointing at a
// row that no longer resolves, which is the one outcome this feature cannot
// produce.
type ClientMergeStore interface {
	MergeClients(ctx context.Context, merge ClientMerge) (ClientMergeOutcome, error)
}
