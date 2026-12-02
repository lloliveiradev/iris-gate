package application

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// InvitationClaimer spends an invitation token exactly once. The plaintext
// token comes from RandomOpaqueTokens; only HashInvitationToken of it is
// stored and looked up.
type InvitationClaimer interface {
	// ClaimByTokenHash marks the pending invitation with this token hash
	// accepted at now and returns it, in one atomic step: of concurrent claims
	// of one hash, exactly one succeeds. An unknown hash and an expired,
	// revoked or already accepted invitation all answer
	// domain.ErrInvitationUnavailable, so a caller cannot tell whether the
	// token ever existed.
	ClaimByTokenHash(ctx context.Context, tokenHash string, now time.Time) (domain.Invitation, error)
}

// InvitationRevoker withdraws a pending invitation of one merchant.
type InvitationRevoker interface {
	// RevokeByMerchant marks the merchant's pending invitation revoked at now
	// and returns it, in one atomic step. A missing id, or one of another
	// merchant, answers domain.ErrInvitationNotFound; an invitation that is
	// expired, revoked or already accepted answers
	// domain.ErrInvitationUnavailable.
	RevokeByMerchant(ctx context.Context, merchantID, id uuid.UUID, now time.Time) (domain.Invitation, error)
}

// HashInvitationToken returns the digest stored for an invitation token. It
// is the refresh-token digest (SHA-256, hex): one hash for every opaque token.
func HashInvitationToken(token string) string { return HashRefreshToken(token) }
