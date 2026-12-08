package application

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Audit actions and the entity they describe. The names are the contract the
// audit log is queried by; they are not free text.
const (
	// InvitationEntityType is the audit entity_type of an invitation.
	InvitationEntityType = "invitation"
	// ActionMemberInvited is written when a member invitation is created.
	ActionMemberInvited = "member.invited"
	// ActionInvitationRevoked is written when an invitation is revoked.
	ActionInvitationRevoked = "invitation.revoked"
)

// InvitationStatus is the contract status of an invitation (pending, accepted,
// expired, revoked).
type InvitationStatus string

// Invitation statuses, in the precedence InvitationStatusAt applies.
const (
	InvitationStatusAccepted InvitationStatus = "accepted"
	InvitationStatusRevoked  InvitationStatus = "revoked"
	InvitationStatusExpired  InvitationStatus = "expired"
	InvitationStatusPending  InvitationStatus = "pending"
)

// InvitationSummary is the invitation a caller may return. It has the contract
// fields and never the token or its hash.
type InvitationSummary struct {
	ID        uuid.UUID
	Email     string
	Role      domain.Role
	Status    InvitationStatus
	ExpiresAt time.Time
	CreatedAt time.Time
}

// InvitationStatusAt maps an invitation to its contract status at now.
// Precedence is fixed: accepted when accepted_at is set, otherwise revoked
// when revoked_at is set, otherwise expired when expires_at is now or earlier,
// otherwise pending. An accepted invitation stays accepted after it would have
// expired, and a revoked one stays revoked.
func InvitationStatusAt(inv domain.Invitation, now time.Time) InvitationStatus {
	switch {
	case inv.AcceptedAt != nil:
		return InvitationStatusAccepted
	case inv.RevokedAt != nil:
		return InvitationStatusRevoked
	case !inv.ExpiresAt.After(now):
		return InvitationStatusExpired
	default:
		return InvitationStatusPending
	}
}

// SummarizeInvitation maps inv to the contract view at now.
func SummarizeInvitation(inv domain.Invitation, now time.Time) InvitationSummary {
	return InvitationSummary{
		ID:        inv.ID,
		Email:     inv.Email,
		Role:      inv.Role,
		Status:    InvitationStatusAt(inv, now),
		ExpiresAt: inv.ExpiresAt,
		CreatedAt: inv.CreatedAt,
	}
}

// ListInvitationsUseCase lists one merchant's invitations. Rows of another
// merchant are never returned.
type ListInvitationsUseCase struct {
	invitations InvitationLister
	clock       Clock
}

// NewListInvitationsUseCase wires the use case.
func NewListInvitationsUseCase(invitations InvitationLister, clock Clock) *ListInvitationsUseCase {
	return &ListInvitationsUseCase{invitations: invitations, clock: clock}
}

// Execute returns the merchant's invitations, newest first, with the contract
// status filled in. A row whose merchant id is not the caller's is a storage
// fault: the whole call fails closed and returns nothing.
func (uc *ListInvitationsUseCase) Execute(ctx context.Context, merchantID uuid.UUID) ([]InvitationSummary, error) {
	if merchantID == uuid.Nil {
		return nil, fmt.Errorf("%w: merchant_id required", domain.ErrValidation)
	}
	rows, err := uc.invitations.ListByMerchant(ctx, merchantID)
	if err != nil {
		return nil, fmt.Errorf("list invitations: %w", err)
	}
	now := uc.clock.Now()
	out := make([]InvitationSummary, 0, len(rows))
	for _, inv := range rows {
		if inv.MerchantID != merchantID {
			return nil, fmt.Errorf("list invitations: invitation %s is outside the merchant", inv.ID)
		}
		out = append(out, SummarizeInvitation(inv, now))
	}
	return out, nil
}
