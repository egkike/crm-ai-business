package usecase

import (
	"context"
	"errors"
	"fmt"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of RF16's staff settings: the read of the
// internal accounts — role, active flag, bookable flag and buffer — that the panel's
// settings surface needs to show the team.
//
// It is a read with a permission rule and nothing else. Creating an account with a
// password and editing its role are WRITES, and they belong to the slice that owns
// them: a password is never accepted by a use case that cannot hash it, and a role is
// never changed by an adapter that was given no rule for it.
//
// # Who may read the team
//
// Owner and Admin (auth.Role.CanManageWorkflows): RF16 puts the whole post-bootstrap
// setup in the panel — "perfil del negocio y canales, catálogo, staff (roles,
// `is_bookable`, horarios), áreas" — and PRD §4.1 gives that business-wide
// configuration surface to the Owner and the Admin, which is the same predicate the
// catalog, the workflows and the areas already answer for.
//
// A staff member does NOT enumerate the accounts: it reads tickets, and the only name
// it needs from an account it did not name itself is the assignee of a ticket it may
// already see (domain.AccountNameReader). A client never sees the team at all.
//
// The refusal lives HERE rather than in the transport for the reason AGENTS.md gives
// for every authorization rule: the panel already filters what it draws, and a use
// case reached from another adapter — the MCP tools of a later slice — must enforce
// the same rule without inheriting the transport's decisions.

// requireTeamReader re-asserts RF16's read authority: the business settings are the
// Owner's and the Admin's surface.
func requireTeamReader(caller auth.Caller) error {
	if caller.Role.CanManageWorkflows() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed,
		"solo el Owner y el Admin pueden ver las cuentas del equipo.")
}

// AccountsAdmin is the team read of RF16's settings surface.
type AccountsAdmin struct {
	accounts domain.InternalAccountStore
}

// NewAccountsAdmin wires the use case. The store is fail-closed: without it there is
// nothing to list, and a degraded answer ("no hay cuentas") would be a false statement
// about the business.
func NewAccountsAdmin(accounts domain.InternalAccountStore) (*AccountsAdmin, error) {
	if accounts == nil {
		return nil, errors.New("cuentas del equipo: se requiere el listado de cuentas internas")
	}
	return &AccountsAdmin{accounts: accounts}, nil
}

// List returns the internal accounts of the business, in the read's own order.
//
// The caller's role is re-asserted before the read: a refused caller touches no
// store, so nothing is read for a person who may not see the team.
func (uc *AccountsAdmin) List(ctx context.Context, caller auth.Caller) (dto.InternalAccountListResult, error) {
	if err := requireTeamReader(caller); err != nil {
		return dto.InternalAccountListResult{}, err
	}

	accounts, err := uc.accounts.ListInternalAccounts(ctx)
	if err != nil {
		return dto.InternalAccountListResult{}, fmt.Errorf("cuentas del equipo: listar: %w", err)
	}
	return dto.InternalAccountListResult{Accounts: accounts}, nil
}
