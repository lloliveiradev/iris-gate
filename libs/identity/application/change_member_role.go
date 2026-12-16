package application

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// ChangeMemberRoleInput asks to give a member of the caller's merchant another
// role. The merchant comes from the principal, never from the request.
type ChangeMemberRoleInput struct {
	Principal domain.Principal
	UserID    uuid.UUID
	Role      domain.Role
}

// ChangeMemberRoleDeps are the collaborators of ChangeMemberRoleUseCase.
type ChangeMemberRoleDeps struct {
	Transactor MembershipTransactor
	Audit      AuditLog
	IDs        IDGen
	Clock      Clock
}

// ChangeMemberRoleUseCase changes a member's role under the merchant's
// membership row lock and appends member.role_changed in the same
// transaction.
type ChangeMemberRoleUseCase struct {
	tx    MembershipTransactor
	audit AuditLog
	ids   IDGen
	clock Clock
}

// NewChangeMemberRoleUseCase wires the use case.
func NewChangeMemberRoleUseCase(deps ChangeMemberRoleDeps) *ChangeMemberRoleUseCase {
	return &ChangeMemberRoleUseCase{tx: deps.Transactor, audit: deps.Audit, ids: deps.IDs, clock: deps.Clock}
}

// Execute changes the role and returns the member. The answers, none of which
// writes anything:
//   - a caller whose locked membership is not active or lacks members.manage:
//     ErrInsufficientRole;
//   - a target that is not an active member of the merchant:
//     domain.ErrMembershipNotFound;
//   - the owner as target: domain.ErrCannotChangeOwner, so the only owner is
//     never demoted (ownership moves only through TransferOwnershipUseCase);
//   - owner or an unknown role as the new role: domain.ErrValidation.
//
// Setting the role the member already holds succeeds and appends no event.
func (uc *ChangeMemberRoleUseCase) Execute(ctx context.Context, in ChangeMemberRoleInput) (Member, error) {
	caller, err := memberCallerOf(in.Principal)
	if err != nil {
		return Member{}, err
	}
	if in.UserID == uuid.Nil {
		return Member{}, fmt.Errorf("%w: user_id required", domain.ErrValidation)
	}
	now := uc.clock.Now()
	var changed Member
	err = uc.tx.InMembershipTx(ctx, caller.merchantID, func(ctx context.Context, tx MembershipTx) error {
		if err := requireLockedRole(tx, caller.userID, canManageMembers); err != nil {
			return err
		}
		before, err := lockedActiveMember(tx, in.UserID)
		if err != nil {
			return err
		}
		after, err := tx.ChangeRole(ctx, in.UserID, in.Role, now)
		if err != nil {
			return err
		}
		// The user is read on the transaction's connection, after the change
		// is accepted: a pool read here would hold a second connection while
		// this one keeps the row locks.
		user, err := memberUser(ctx, tx, in.UserID)
		if err != nil {
			return err
		}
		changed = newMember(after, user)
		if before.Role == after.Role {
			return nil
		}
		data := map[string]any{"previous_role": string(before.Role), "role": string(after.Role)}
		return appendMemberAudit(ctx, uc.audit, tx, uc.ids, caller,
			ActionMemberRoleChanged, MembershipEntityType, in.UserID.String(), data, now)
	})
	if err != nil {
		return Member{}, err
	}
	return changed, nil
}
