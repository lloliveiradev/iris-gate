package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Audience is the client a session is issued for. A refresh token keeps the
// audience of the sign-in that created its family.
type Audience string

// Session audiences (to-be section 4.1).
const (
	AudienceDashboard Audience = "iris-dashboard"
	AudiencePlatform  Audience = "iris-platform"
)

// Valid reports whether a is one of the session audiences.
func (a Audience) Valid() bool {
	return a == AudienceDashboard || a == AudiencePlatform
}

// RefreshToken is one opaque refresh token of a session. Every token rotated
// from the same sign-in shares its FamilyID, so revoking a family ends the
// session. Only the hash of the token is stored.
type RefreshToken struct {
	ID       uuid.UUID
	UserID   uuid.UUID
	FamilyID uuid.UUID
	Audience Audience
	// MerchantID is the merchant a dashboard session is scoped to; uuid.Nil
	// for a platform session.
	MerchantID uuid.UUID
	TokenHash  string
	// AuthTime is when the user last proved the password for this session. A
	// rotation copies it, so a refresh never satisfies step-up.
	AuthTime time.Time
	// ReplacedBy is the id of the token this one was rotated into; nil until rotated.
	ReplacedBy *uuid.UUID
	RotatedAt  *time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	CreatedAt  time.Time
}

// RefreshTokenParams are the fields of a new refresh token.
type RefreshTokenParams struct {
	ID       uuid.UUID
	UserID   uuid.UUID
	FamilyID uuid.UUID
	Audience Audience
	// MerchantID is required for a dashboard token and must be uuid.Nil for a
	// platform token.
	MerchantID uuid.UUID
	TokenHash  string
	AuthTime   time.Time
	ExpiresAt  time.Time
}

// NewRefreshToken validates its input and returns an unrotated token of the
// family that expires at p.ExpiresAt. The caller hashes the token.
func NewRefreshToken(p RefreshTokenParams, now time.Time) (RefreshToken, error) {
	if err := requireID("id", p.ID); err != nil {
		return RefreshToken{}, err
	}
	if err := requireID("user_id", p.UserID); err != nil {
		return RefreshToken{}, err
	}
	if err := requireID("family_id", p.FamilyID); err != nil {
		return RefreshToken{}, err
	}
	if err := requireSessionMerchant(p.Audience, p.MerchantID); err != nil {
		return RefreshToken{}, err
	}
	if err := requireText("token_hash", p.TokenHash); err != nil {
		return RefreshToken{}, err
	}
	if p.AuthTime.IsZero() || p.AuthTime.After(now) {
		return RefreshToken{}, fmt.Errorf("%w: auth_time must be set and not in the future", ErrValidation)
	}
	if err := requireFuture("expires_at", p.ExpiresAt, now); err != nil {
		return RefreshToken{}, err
	}
	return RefreshToken{
		ID:         p.ID,
		UserID:     p.UserID,
		FamilyID:   p.FamilyID,
		Audience:   p.Audience,
		MerchantID: p.MerchantID,
		TokenHash:  p.TokenHash,
		AuthTime:   p.AuthTime,
		ExpiresAt:  p.ExpiresAt,
		CreatedAt:  now,
	}, nil
}

// requireSessionMerchant checks that a dashboard session names its merchant
// and a platform session names none.
func requireSessionMerchant(audience Audience, merchantID uuid.UUID) error {
	switch audience {
	case AudienceDashboard:
		return requireID("merchant_id", merchantID)
	case AudiencePlatform:
		if merchantID != uuid.Nil {
			return fmt.Errorf("%w: a platform session has no merchant", ErrValidation)
		}
		return nil
	default:
		return fmt.Errorf("%w: audience %q", ErrValidation, audience)
	}
}

// RefreshTokenState is how a presented refresh token must be treated
// (ADR-0005).
type RefreshTokenState int

// Refresh token states.
const (
	// RefreshTokenFresh is unrotated, unrevoked and unexpired: it may rotate.
	RefreshTokenFresh RefreshTokenState = iota + 1
	// RefreshTokenInGrace was rotated no longer than the grace window ago:
	// a parallel request of the same client, not a theft.
	RefreshTokenInGrace
	// RefreshTokenReused was revoked, or rotated longer than the grace window
	// ago: presenting it revokes the family.
	RefreshTokenReused
	// RefreshTokenExpired was never rotated and has expired: it is refused
	// without revoking anything.
	RefreshTokenExpired
)

// State classifies the token at now for a grace window of grace. A revoked
// token is reused whatever else holds.
func (t RefreshToken) State(now time.Time, grace time.Duration) RefreshTokenState {
	switch {
	case t.RevokedAt != nil:
		return RefreshTokenReused
	case t.ReplacedBy != nil:
		if t.RotatedAt != nil && now.Sub(*t.RotatedAt) <= grace {
			return RefreshTokenInGrace
		}
		return RefreshTokenReused
	case !now.Before(t.ExpiresAt):
		return RefreshTokenExpired
	default:
		return RefreshTokenFresh
	}
}

// Rotate returns the successor of a fresh token, in the same family, for the
// same user, audience, merchant and auth time, and marks t as replaced by it
// at now. A token that is not fresh answers ErrInvalidStatusTransition.
func (t *RefreshToken) Rotate(id uuid.UUID, tokenHash string, expiresAt, now time.Time) (RefreshToken, error) {
	if t.State(now, 0) != RefreshTokenFresh {
		return RefreshToken{}, fmt.Errorf("%w: refresh token is not fresh", ErrInvalidStatusTransition)
	}
	next, err := NewRefreshToken(RefreshTokenParams{
		ID:         id,
		UserID:     t.UserID,
		FamilyID:   t.FamilyID,
		Audience:   t.Audience,
		MerchantID: t.MerchantID,
		TokenHash:  tokenHash,
		AuthTime:   t.AuthTime,
		ExpiresAt:  expiresAt,
	}, now)
	if err != nil {
		return RefreshToken{}, err
	}
	rotatedAt := now
	t.ReplacedBy, t.RotatedAt = &next.ID, &rotatedAt
	return next, nil
}
