package application

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Outbound ports.
//
// Identity tables have no row-level security (phase 08 plan section 2,
// Option B). Every read of a merchant-scoped table takes the merchant id and
// returns only that merchant's rows. The reads that run before a merchant is
// known (API key by prefix, invitation by token hash, memberships of a user)
// are named for that lookup.

// MerchantRepo persists merchants.
type MerchantRepo interface {
	Create(ctx context.Context, m domain.Merchant) error
	GetByID(ctx context.Context, id uuid.UUID) (domain.Merchant, error)
	GetByDocument(ctx context.Context, doc string) (domain.Merchant, error)
}

// APIKeyRepo persists API keys.
type APIKeyRepo interface {
	Create(ctx context.Context, k domain.APIKey) error
	GetByPrefix(ctx context.Context, prefix string) (domain.APIKey, error)
	GetByID(ctx context.Context, merchantID, id uuid.UUID) (domain.APIKey, error)
	Revoke(ctx context.Context, merchantID, id uuid.UUID, at time.Time) (domain.APIKey, error)
	TouchLastUsed(ctx context.Context, id uuid.UUID, at time.Time) error
}

// UserRepo persists users. Create returns domain.ErrUserEmailExists when the
// email is taken; the reads return domain.ErrUserNotFound.
type UserRepo interface {
	Create(ctx context.Context, u domain.User) error
	GetByID(ctx context.Context, id uuid.UUID) (domain.User, error)
	// GetByEmail matches the email case-insensitively.
	GetByEmail(ctx context.Context, email string) (domain.User, error)
}

// MembershipRepo persists merchant memberships. Create returns
// domain.ErrMembershipExists when the user already has a membership in the
// merchant and domain.ErrMerchantOwnerExists when the merchant already has an
// active owner. Get returns domain.ErrMembershipNotFound.
type MembershipRepo interface {
	Create(ctx context.Context, m domain.Membership) error
	// Get returns the membership whatever its status, so a removed member can
	// be reactivated.
	Get(ctx context.Context, merchantID, userID uuid.UUID) (domain.Membership, error)
	ListActiveByMerchant(ctx context.Context, merchantID uuid.UUID) ([]domain.Membership, error)
	// ListActiveByUser spans merchants: sign-in reads it before a merchant is chosen.
	ListActiveByUser(ctx context.Context, userID uuid.UUID) ([]domain.Membership, error)
}

// InvitationRepo persists invitations. The reads return
// domain.ErrInvitationNotFound.
type InvitationRepo interface {
	Create(ctx context.Context, inv domain.Invitation) error
	GetByID(ctx context.Context, merchantID, id uuid.UUID) (domain.Invitation, error)
	// GetByTokenHash spans merchants: accepting an invitation reads it before
	// a merchant is known.
	GetByTokenHash(ctx context.Context, tokenHash string) (domain.Invitation, error)
	// ListByMerchant returns the merchant's invitations, newest first.
	ListByMerchant(ctx context.Context, merchantID uuid.UUID) ([]domain.Invitation, error)
}

// PlatformStaffRepo persists platform staff. Create returns
// domain.ErrPlatformStaffExists when the user is already staff; GetByUserID
// returns domain.ErrPlatformStaffNotFound.
type PlatformStaffRepo interface {
	Create(ctx context.Context, s domain.PlatformStaff) error
	GetByUserID(ctx context.Context, userID uuid.UUID) (domain.PlatformStaff, error)
}

// RefreshTokenRepo persists refresh tokens. GetByTokenHash returns
// domain.ErrRefreshTokenNotFound.
type RefreshTokenRepo interface {
	Create(ctx context.Context, t domain.RefreshToken) error
	GetByTokenHash(ctx context.Context, tokenHash string) (domain.RefreshToken, error)
}

// UserTokenRepo persists single-use user tokens. GetByTokenHash matches the
// purpose as well as the hash, so a token never stands in for another
// purpose, and returns domain.ErrUserTokenNotFound.
type UserTokenRepo interface {
	Create(ctx context.Context, t domain.UserToken) error
	GetByTokenHash(ctx context.Context, purpose domain.UserTokenPurpose, tokenHash string) (domain.UserToken, error)
}

// AccessTokenClaims are the claims of a verified access token that
// authentication trusts: who the user is, the merchant the session is scoped
// to and when the password was last proved. The role claim is deliberately
// absent: roles and permissions are resolved from the database per request.
type AccessTokenClaims struct {
	UserID uuid.UUID
	// MerchantID is uuid.Nil for a platform token.
	MerchantID uuid.UUID
	// SessionID is the sid claim: the sign-in session the token belongs to.
	SessionID string
	AuthTime  time.Time
}

// TokenVerifier verifies access tokens (EdDSA JWTs in production). Verify
// accepts only a token issued for the given audience, and returns an error
// wrapping domain.ErrAccessTokenInvalid for any token that must not be
// trusted.
type TokenVerifier interface {
	Verify(token string, audience domain.Audience) (AccessTokenClaims, error)
}

// AccessTokenRequest is what a new access token says about its user.
type AccessTokenRequest struct {
	UserID   uuid.UUID
	Audience domain.Audience
	// MerchantID is uuid.Nil for a platform token.
	MerchantID uuid.UUID
	// Role is the membership role (dashboard) or the platform role. It is
	// informative only: authentication resolves permissions from the database.
	Role      string
	SessionID string
	AuthTime  time.Time
}

// IssuedAccessToken is a signed access token and how long it lives.
type IssuedAccessToken struct {
	Token     string
	ExpiresIn time.Duration
}

// AccessTokenIssuer signs access tokens (EdDSA JWTs in production).
type AccessTokenIssuer interface {
	Issue(req AccessTokenRequest) (IssuedAccessToken, error)
}

// Hasher hashes and verifies secrets (Argon2id in production).
type Hasher interface {
	Hash(secret string) (string, error)
	Verify(secret, hash string) (bool, error)
}

// SecretGen produces the public prefix and the random secret of a new token.
type SecretGen interface {
	NewToken() (prefix, secret string, err error)
}

// Clock tells the current time.
type Clock interface {
	Now() time.Time
}

// IDGen generates ids.
type IDGen interface {
	NewUUID() uuid.UUID
}

// Default implementations, built on the standard library and google/uuid.

// SystemClock is the Clock of the running process, in UTC.
type SystemClock struct{}

// Now returns the current time in UTC.
func (SystemClock) Now() time.Time { return time.Now().UTC() }

// UUIDGen generates random (version 4) UUIDs.
type UUIDGen struct{}

// NewUUID returns a new random UUID.
func (UUIDGen) NewUUID() uuid.UUID { return uuid.New() }
