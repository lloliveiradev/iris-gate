package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// InvitationTTL is how long an invitation token stays claimable after it is
// sent (to-be section 4.2).
const InvitationTTL = 72 * time.Hour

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

// Pending reports whether the invitation can still be accepted or revoked at
// now: neither accepted nor revoked, and expiring strictly after now.
func (inv Invitation) Pending(now time.Time) bool {
	return inv.AcceptedAt == nil && inv.RevokedAt == nil && inv.ExpiresAt.After(now)
}

// MarkAccepted spends the invitation at now. An invitation that is not
// pending answers ErrInvitationUnavailable and is left unchanged; the error
// does not say whether it was accepted, revoked or expired.
func (inv *Invitation) MarkAccepted(now time.Time) error {
	if !inv.Pending(now) {
		return ErrInvitationUnavailable
	}
	acceptedAt := now
	inv.AcceptedAt = &acceptedAt
	return nil
}

// Revoke withdraws the invitation at now. An invitation that is not pending,
// expired ones included, answers ErrInvitationUnavailable and is left
// unchanged.
func (inv *Invitation) Revoke(now time.Time) error {
	if !inv.Pending(now) {
		return ErrInvitationUnavailable
	}
	revokedAt := now
	inv.RevokedAt = &revokedAt
	return nil
}
