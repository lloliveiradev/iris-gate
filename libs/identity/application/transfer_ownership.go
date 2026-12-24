package application

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// TransferOwnershipInput asks the owner of the caller's merchant to hand it to
// another active member. The merchant comes from the principal, never from
// the request.
type TransferOwnershipInput struct {
	Principal    domain.Principal
	TargetUserID uuid.UUID
}

// TransferOwnershipDeps are the collaborators of TransferOwnershipUseCase.
type TransferOwnershipDeps struct {
	Transactor MembershipTransactor
	Audit      AuditLog
	IDs        IDGen
	Clock      Clock
}

// TransferOwnershipUseCase makes another active member the merchant's owner
// and the current owner an admin, under the merchant's membership row lock,
// and appends merchant.ownership_transferred in the same transaction.
type TransferOwnershipUseCase struct {
	tx    MembershipTransactor
	audit AuditLog
	ids   IDGen
	clock Clock
}

// NewTransferOwnershipUseCase wires the use case.
func NewTransferOwnershipUseCase(deps TransferOwnershipDeps) *TransferOwnershipUseCase {
	return &TransferOwnershipUseCase{tx: deps.Transactor, audit: deps.Audit, ids: deps.IDs, clock: deps.Clock}
}

// Execute transfers ownership. Only the owner may: the caller's role is read
// from the locked membership, not from the token, so an admin, who holds
// members.manage, answers ErrInsufficientRole (owner decision 14). A target
// that is not an active member of the merchant, or whose user record is missing
// or not active, answers domain.ErrMembershipNotFound. The target user is read
// on tx, the transaction's own connection, so a read failure rolls the
// transaction back. None of those refusals writes anything or appends an audit
// event. The owner naming itself as target changes nothing and appends no
// event.
func (uc *TransferOwnershipUseCase) Execute(ctx context.Context, in TransferOwnershipInput) error {
	caller, err := memberCallerOf(in.Principal)
	if err != nil {
		return err
	}
	if in.TargetUserID == uuid.Nil {
		return fmt.Errorf("%w: target_user_id required", domain.ErrValidation)
	}
	now := uc.clock.Now()
	return uc.tx.InMembershipTx(ctx, caller.merchantID, func(ctx context.Context, tx MembershipTx) error {
		if err := requireLockedRole(tx, caller.userID, isOwner); err != nil {
			return err
		}
		if _, err := lockedActiveMember(tx, in.TargetUserID); err != nil {
			return err
		}
		if in.TargetUserID == caller.userID {
			return nil
		}
		target, err := memberUser(ctx, tx, in.TargetUserID)
		if err != nil {
			return err
		}
		if target.Status != domain.UserActive {
			return fmt.Errorf("%w: target user is %s", domain.ErrMembershipNotFound, target.Status)
		}
		previous, current, err := tx.TransferOwnership(ctx, caller.userID, in.TargetUserID, now)
		if err != nil {
			return err
		}
		data := map[string]any{
			"previous_owner_user_id": previous.UserID.String(),
			"previous_owner_role":    string(previous.Role),
			"owner_user_id":          current.UserID.String(),
		}
		return appendMemberAudit(ctx, uc.audit, tx, uc.ids, caller,
			ActionOwnershipTransferred, MerchantEntityType, caller.merchantID.String(), data, now)
	})
}

func isOwner(role domain.Role) bool { return role == domain.RoleOwner }
