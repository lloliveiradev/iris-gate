package application

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// RemoveMemberInput asks to remove a member of the caller's merchant. The
// merchant comes from the principal, never from the request.
type RemoveMemberInput struct {
	Principal domain.Principal
	UserID    uuid.UUID
}

// RemoveMemberDeps are the collaborators of RemoveMemberUseCase.
type RemoveMemberDeps struct {
	Transactor MembershipTransactor
	Audit      AuditLog
	IDs        IDGen
	Clock      Clock
}

// RemoveMemberUseCase marks a member removed under the merchant's membership
// row lock and appends member.removed in the same transaction.
type RemoveMemberUseCase struct {
	tx    MembershipTransactor
	audit AuditLog
	ids   IDGen
	clock Clock
}

// NewRemoveMemberUseCase wires the use case.
func NewRemoveMemberUseCase(deps RemoveMemberDeps) *RemoveMemberUseCase {
	return &RemoveMemberUseCase{tx: deps.Transactor, audit: deps.Audit, ids: deps.IDs, clock: deps.Clock}
}

// Execute removes the member. The answers, none of which writes anything:
//   - a caller whose locked membership is not active or lacks members.manage:
//     ErrInsufficientRole;
//   - a target that is not an active member of the merchant, including one
//     already removed: domain.ErrMembershipNotFound;
//   - the owner as target: domain.ErrCannotRemoveOwner, so a merchant never
//     loses its only owner.
func (uc *RemoveMemberUseCase) Execute(ctx context.Context, in RemoveMemberInput) error {
	caller, err := memberCallerOf(in.Principal)
	if err != nil {
		return err
	}
	if in.UserID == uuid.Nil {
		return fmt.Errorf("%w: user_id required", domain.ErrValidation)
	}
	now := uc.clock.Now()
	return uc.tx.InMembershipTx(ctx, caller.merchantID, func(ctx context.Context, tx MembershipTx) error {
		if err := requireLockedRole(tx, caller.userID, canManageMembers); err != nil {
			return err
		}
		if _, err := lockedActiveMember(tx, in.UserID); err != nil {
			return err
		}
		removed, err := tx.Remove(ctx, in.UserID, now)
		if err != nil {
			return err
		}
		data := map[string]any{"role": string(removed.Role)}
		return appendMemberAudit(ctx, uc.audit, tx, uc.ids, caller,
			ActionMemberRemoved, MembershipEntityType, in.UserID.String(), data, now)
	})
}
