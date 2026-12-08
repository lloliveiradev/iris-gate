package application

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// RevokeInvitationInput withdraws one pending invitation of the merchant.
// An id of another merchant is not found.
type RevokeInvitationInput struct {
	MerchantID   uuid.UUID
	InvitationID uuid.UUID
	Actor        actor.Actor
}

// RevokeInvitationDeps are the collaborators of RevokeInvitationUseCase.
type RevokeInvitationDeps struct {
	Transactor InvitationTransactor
	Audit      AuditLog
	IDs        IDGen
	Clock      Clock
}

// RevokeInvitationUseCase revokes a pending invitation and appends
// invitation.revoked in the same transaction. RevokeByMerchant keeps another
// merchant's id as not found.
type RevokeInvitationUseCase struct {
	tx    InvitationTransactor
	audit AuditLog
	ids   IDGen
	clock Clock
}

// NewRevokeInvitationUseCase wires the use case.
func NewRevokeInvitationUseCase(deps RevokeInvitationDeps) *RevokeInvitationUseCase {
	return &RevokeInvitationUseCase{tx: deps.Transactor, audit: deps.Audit, ids: deps.IDs, clock: deps.Clock}
}

// Execute revokes the invitation and writes the audit row. A missing id, or
// one of another merchant, is domain.ErrInvitationNotFound. An invitation that
// is expired, already revoked or accepted is domain.ErrInvitationUnavailable.
// Neither writes an audit row.
func (uc *RevokeInvitationUseCase) Execute(ctx context.Context, in RevokeInvitationInput) (InvitationSummary, error) {
	if in.MerchantID == uuid.Nil || in.InvitationID == uuid.Nil {
		return InvitationSummary{}, fmt.Errorf("%w: merchant_id and invitation id required", domain.ErrValidation)
	}
	acted, err := actor.New(in.Actor.Type, in.Actor.ID, in.Actor.RequestID)
	if err != nil {
		return InvitationSummary{}, fmt.Errorf("%w: actor: %w", domain.ErrValidation, err)
	}
	now := uc.clock.Now()
	var revoked domain.Invitation
	err = uc.tx.InInvitationTx(ctx, func(ctx context.Context, tx InvitationTx) error {
		inv, err := tx.Revoker.RevokeByMerchant(ctx, in.MerchantID, in.InvitationID, now)
		if err != nil {
			return err
		}
		if inv.MerchantID != in.MerchantID || inv.ID != in.InvitationID {
			return fmt.Errorf("%w: invitation does not match the request", domain.ErrInvitationNotFound)
		}
		merchantID := inv.MerchantID
		event, err := domain.NewAuditEvent(
			uc.ids.NewUUID(), &merchantID, ActionInvitationRevoked, InvitationEntityType, inv.ID.String(),
			acted, map[string]any{"role": string(inv.Role)}, now,
		)
		if err != nil {
			return err
		}
		if _, err := uc.audit.Append(ctx, tx.Raw, event); err != nil {
			return fmt.Errorf("audit invitation: %w", err)
		}
		revoked = inv
		return nil
	})
	if err != nil {
		return InvitationSummary{}, err
	}
	return SummarizeInvitation(revoked, now), nil
}
