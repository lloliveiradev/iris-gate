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
	//
	// The claim is atomic only inside the transaction it runs in; on a pool it
	// commits at the end of the statement. The accept use case must call it on
	// the repo built on the same pgx.Tx that writes the membership and the
	// audit event, and roll back on any error, so a failed write does not leave
	// the token spent. It must use only this method, never GetByTokenHash
	// before it: that read answers ErrInvitationNotFound for an unknown token
	// and returns the invitee email, which would reopen an existence oracle.
	// A database error comes back wrapped ("claim invitation: ...") and is
	// distinct from the sentinel, so the handler answers 500, not 410.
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
