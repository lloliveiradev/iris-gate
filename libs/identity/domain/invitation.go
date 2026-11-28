package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Invitation asks someone, by email, to join a merchant with a role. The
// invitation token reaches the invitee once, by mail; only its hash is stored.
// The role may be owner: the sales-led path invites a merchant's first owner.
// Which roles a member may invite is a rule of the inviting use case.
type Invitation struct {
	ID         uuid.UUID
	MerchantID uuid.UUID
	Email      string
	Role       Role
	TokenHash  string
	// InvitedByActor records who sent the invitation.
	InvitedByActor string
	ExpiresAt      time.Time
	AcceptedAt     *time.Time
	RevokedAt      *time.Time
	CreatedAt      time.Time
}

// NewInvitation validates its input and returns a pending invitation that
// expires at expiresAt. The caller hashes the token and picks the expiry.
func NewInvitation(
	id, merchantID uuid.UUID,
	email string,
	role Role,
	tokenHash, invitedByActor string,
	expiresAt, now time.Time,
) (Invitation, error) {
	if err := requireID("id", id); err != nil {
		return Invitation{}, err
	}
	if err := requireID("merchant_id", merchantID); err != nil {
		return Invitation{}, err
	}
	if err := requireEmail("email", email); err != nil {
		return Invitation{}, err
	}
	if !role.Valid() {
		return Invitation{}, fmt.Errorf("%w: role %q", ErrValidation, role)
	}
	if err := requireText("token_hash", tokenHash); err != nil {
		return Invitation{}, err
	}
	if err := requireText("invited_by_actor", invitedByActor); err != nil {
		return Invitation{}, err
	}
	if err := requireFuture("expires_at", expiresAt, now); err != nil {
		return Invitation{}, err
	}
	return Invitation{
		ID:             id,
		MerchantID:     merchantID,
		Email:          email,
		Role:           role,
		TokenHash:      tokenHash,
		InvitedByActor: invitedByActor,
		ExpiresAt:      expiresAt,
		CreatedAt:      now,
	}, nil
}
