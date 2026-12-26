package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/egkike/crm-ai-business/internal/application/dto"
	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/domain"
)

// This file is the application layer of RF16's staff settings: the internal accounts — role, active
// flag, bookable flag and buffer — that the panel's settings surface shows and configures.
//
// It owns three things and no others: WHO may touch the team (re-asserted here, never only in the
// transport), WHAT a write may contain (the shared rules of account_rules.go), and HOW a store
// refusal is phrased for a person. The hash is produced by auth.HashPassword, the last-owner
// invariant is decided by the adapter's guarded statement, and the single-owner rule is the
// schema's partial UNIQUE index: none of those is re-implemented here.
//
// # Who may read and who may write the team
//
// Owner and Admin (auth.Role.CanManageWorkflows): RF16 puts the whole post-bootstrap setup in the
// panel — "perfil del negocio y canales, catálogo, staff (roles, `is_bookable`, horarios), áreas" —
// and PRD §4.1 gives that business-wide configuration surface to the Owner and the Admin, whose
// Admin row says it in so many words: "administrar cuentas de staff".
//
// A staff member does NOT enumerate the accounts: it reads tickets, and the only name it needs from
// an account it did not name itself is the assignee of a ticket it may already see
// (domain.AccountNameReader). A client never sees the team at all.
//
// The refusal lives HERE rather than in the transport for the reason AGENTS.md gives for every
// authorization rule: the panel already filters what it draws, and a use case reached from another
// adapter — the MCP tools of a later slice — must enforce the same rule without inheriting the
// transport's decisions.
//
// # What this slice deliberately does NOT own
//
// A password RESET. Creating an account carries a credential because RF16 gives the panel the team,
// and a team member who cannot be given a password cannot work; a reset is a different flow — who
// may ask for it, how the new secret reaches the person, whether the sessions of the old credential
// die — and the PRD does not define one. Half of that flow would be worse than none: a reset that
// writes a new hash without the questions above answered is a credential path nobody specified. So
// the edit carries no password field at all (dto.InternalAccountUpdateInput), and the screen says so
// instead of offering a control that would not work.
//
// Deleting an account is out of this slice for the same reason: RF13's revocation-on-deactivate
// makes the active flag the operation the product actually needs, and a delete is a merge-shaped
// problem (what happens to the tickets and bookings that name the account).

// requireTeamReader re-asserts RF16's read authority: the business settings are the Owner's and the
// Admin's surface.
func requireTeamReader(caller auth.Caller) error {
	if caller.Role.CanManageWorkflows() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed,
		"solo el Owner y el Admin pueden ver las cuentas del equipo.")
}

// requireTeamWriter re-asserts the WRITE half of the same rule. It is its own function and its own
// sentence because reading the team and minting a credential are not the same permission, even when
// today the same two roles hold both: the day the panel lets a staff member see the team, the read
// gate moves and this one does not.
func requireTeamWriter(caller auth.Caller) error {
	if caller.Role.CanManageWorkflows() {
		return nil
	}
	return newSemanticError(CodeRoleNotAllowed,
		"solo el Owner y el Admin pueden administrar las cuentas del equipo.")
}

// AccountsAdmin is the team surface of RF16's settings: the read the screen lists and the two writes
// that configure it.
type AccountsAdmin struct {
	accounts domain.InternalAccountStore
	writer   domain.InternalAccountWriteStore
	profiles domain.BookingProfileStore
}

// NewAccountsAdmin wires the use case. Every port is fail-closed: without the read there is nothing
// to list, without the write the screen would promise a form that could only fail, and without the
// class durations the buffer guard could not measure a value against the shortest real class — none
// is degraded into a false answer ("no hay cuentas" / "no se puede guardar" / a ceiling the
// business did not configure).
func NewAccountsAdmin(accounts domain.InternalAccountStore, writer domain.InternalAccountWriteStore, profiles domain.BookingProfileStore) (*AccountsAdmin, error) {
	if accounts == nil {
		return nil, errors.New("cuentas del equipo: se requiere el listado de cuentas internas")
	}
	if writer == nil {
		return nil, errors.New("cuentas del equipo: se requiere la escritura de cuentas internas")
	}
	if profiles == nil {
		return nil, errors.New("cuentas del equipo: se requiere un BookingProfileStore para medir el buffer contra la clase más corta")
	}
	return &AccountsAdmin{accounts: accounts, writer: writer, profiles: profiles}, nil
}

// List returns the internal accounts of the business, in the read's own order.
//
// The caller's role is re-asserted before the read: a refused caller touches no store, so nothing is
// read for a person who may not see the team.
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

// Create mints one internal account with the password the person typed.
//
// The order is the contract, and each step exists for a different reason:
//
//  1. the caller's role, before anything else — a refused caller reads no field and hashes nothing;
//  2. the address, the name, the password, the role and the buffer, validated with the rules the
//     Owner bootstrap already applies, so a rejected form writes nothing and costs no argon2 work;
//  3. the hash, produced ONCE by auth.HashPassword with the parameters that helper owns;
//  4. the insert, one statement, whose refusals (a second owner, an address another account holds)
//     become this use case's sentences.
//
// The answer carries the stored facts and no credential: the plaintext dies at the end of this
// method — it is never logged, never returned, and never travels below this layer.
func (uc *AccountsAdmin) Create(ctx context.Context, caller auth.Caller, in dto.InternalAccountInput) (dto.InternalAccountRecord, error) {
	if err := requireTeamWriter(caller); err != nil {
		return dto.InternalAccountRecord{}, err
	}

	email := strings.TrimSpace(in.Email)
	name := strings.TrimSpace(in.DisplayName)
	if err := validateAccountEmail(email, "de la cuenta", CodeInvalidInternalAccount); err != nil {
		return dto.InternalAccountRecord{}, err
	}
	if err := validateAccountName(name, "de la cuenta", CodeInvalidInternalAccount); err != nil {
		return dto.InternalAccountRecord{}, err
	}
	if err := validateAccountPassword(in.Password, "de la cuenta", "", CodeInvalidInternalAccount); err != nil {
		return dto.InternalAccountRecord{}, err
	}

	role, err := internalAccountRole(in.Role)
	if err != nil {
		return dto.InternalAccountRecord{}, err
	}
	if err := uc.validateAccountBuffer(ctx, in.BufferMinutes); err != nil {
		return dto.InternalAccountRecord{}, err
	}

	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		return dto.InternalAccountRecord{}, fmt.Errorf("cuentas del equipo: hashear la contraseña: %w", err)
	}
	id, err := newUUID()
	if err != nil {
		return dto.InternalAccountRecord{}, err
	}

	registration := domain.InternalAccountRegistration{
		ID:            id,
		Email:         email,
		DisplayName:   name,
		PasswordHash:  hash,
		Role:          string(role),
		IsBookable:    in.IsBookable,
		BufferMinutes: in.BufferMinutes,
	}
	if err := uc.writer.CreateInternalAccount(ctx, registration); err != nil {
		switch {
		case errors.Is(err, domain.ErrOwnerAlreadyExists):
			// RF18's invariant, decided by the schema's partial UNIQUE index: the business has one
			// Owner and the product mints it from the terminal.
			return dto.InternalAccountRecord{}, newSemanticError(CodeOwnerAlreadyExists,
				"el negocio ya tiene su cuenta Owner y es una sola: no se puede crear otra desde el panel. no se escribió nada.")
		case errors.Is(err, domain.ErrIdentifierInAccountEmail):
			return dto.InternalAccountRecord{}, newSemanticError(CodeInvalidInternalAccount,
				"ese email ya pertenece a otra cuenta del negocio. no se escribió nada.")
		}
		return dto.InternalAccountRecord{}, fmt.Errorf("cuentas del equipo: crear la cuenta: %w", err)
	}

	return dto.InternalAccountRecord{Account: domain.InternalAccount{
		ID:            id,
		DisplayName:   name,
		Email:         email,
		Role:          string(role),
		IsActive:      true,
		IsBookable:    in.IsBookable,
		BufferMinutes: in.BufferMinutes,
	}}, nil
}

// Update replaces the role, the active flag, the bookable flag and the buffer of one account.
//
// The last-owner guard is NOT restated here: it is the adapter's guarded statement, which answers
// domain.ErrLastOwnerProtected, and this use case only phrases that sentinel for a person. The reason
// is the one AGENTS.md gives every single-owner rule: a read-then-write in this layer would be a race
// between two edits, while one statement under SQLite's write lock decides it atomically.
func (uc *AccountsAdmin) Update(ctx context.Context, caller auth.Caller, in dto.InternalAccountUpdateInput) error {
	if err := requireTeamWriter(caller); err != nil {
		return err
	}

	id := strings.TrimSpace(in.ID)
	if id == "" {
		return newSemanticError(CodeInvalidInternalAccount,
			"no sabemos qué cuenta querés editar: elegí una fila de la lista y volvé a enviarla.")
	}
	role, err := internalAccountRole(in.Role)
	if err != nil {
		return err
	}
	if err := uc.validateAccountBuffer(ctx, in.BufferMinutes); err != nil {
		return err
	}

	err = uc.writer.UpdateInternalAccount(ctx, domain.InternalAccountUpdate{
		ID:            id,
		Role:          string(role),
		IsActive:      in.IsActive,
		IsBookable:    in.IsBookable,
		BufferMinutes: in.BufferMinutes,
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, domain.ErrInternalAccountNotFound):
		return newSemanticError(CodeAccountNotFound,
			"no encontramos esa cuenta en el equipo: puede que ya no exista. volvé a cargar la lista. no se escribió nada.")
	case errors.Is(err, domain.ErrLastOwnerProtected):
		return newSemanticError(CodeLastOwnerProtected,
			"el negocio tiene una sola cuenta Owner y no puede quedar sin dueño: no se puede desactivar ni cambiarle el rol. no se escribió nada.")
	case errors.Is(err, domain.ErrOwnerAlreadyExists):
		return newSemanticError(CodeOwnerAlreadyExists,
			"el negocio ya tiene su cuenta Owner y es una sola: otra cuenta no puede tomar ese rol. no se escribió nada.")
	}
	return fmt.Errorf("cuentas del equipo: actualizar la cuenta: %w", err)
}

// validateAccountBuffer applies RF10's save-time rule to the optional buffer of an account.
//
// domain.ValidateBufferMin is the rule the schedule save already uses, and it is reused instead of a
// second range check: a buffer inflates every appointment on both ends, so the value that matters is
// whether a day can still hold an appointment of the SHORTEST configured class. The class durations
// are read from the business profile the same way ScheduleAdmin reads them (shortestConfiguredDuration),
// so the two surfaces that configure a buffer answer the same ceiling; a profile with no class
// configured still passes 0 and keeps the conservative one-minute-class guard.
//
// A store failure is NOT a semantic rejection: the account is not written and the panel shows its
// generic internal answer, never a business sentence invented for a broken read.
func (uc *AccountsAdmin) validateAccountBuffer(ctx context.Context, minutes *int) error {
	if minutes == nil {
		return nil
	}
	classMinutes, err := uc.profiles.LoadKindMinutes(ctx)
	if err != nil {
		return fmt.Errorf("cuentas del equipo: leer las duraciones configuradas: %w", err)
	}
	return domain.ValidateBufferMin(*minutes, shortestConfiguredDuration(classMinutes))
}
