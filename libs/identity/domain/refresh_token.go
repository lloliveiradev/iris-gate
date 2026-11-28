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
	ID        uuid.UUID
	UserID    uuid.UUID
	FamilyID  uuid.UUID
	Audience  Audience
	TokenHash string
	// ReplacedBy is the id of the token this one was rotated into; nil until rotated.
	ReplacedBy *uuid.UUID
	RotatedAt  *time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	CreatedAt  time.Time
}

// NewRefreshToken validates its input and returns an unrotated token of the
// family that expires at expiresAt. The caller hashes the token.
func NewRefreshToken(
	id, userID, familyID uuid.UUID,
	audience Audience,
	tokenHash string,
	expiresAt, now time.Time,
) (RefreshToken, error) {
	if err := requireID("id", id); err != nil {
		return RefreshToken{}, err
	}
	if err := requireID("user_id", userID); err != nil {
		return RefreshToken{}, err
	}
	if err := requireID("family_id", familyID); err != nil {
		return RefreshToken{}, err
	}
	if !audience.Valid() {
		return RefreshToken{}, fmt.Errorf("%w: audience %q", ErrValidation, audience)
	}
	if err := requireText("token_hash", tokenHash); err != nil {
		return RefreshToken{}, err
	}
	if err := requireFuture("expires_at", expiresAt, now); err != nil {
		return RefreshToken{}, err
	}
	return RefreshToken{
		ID:        id,
		UserID:    userID,
		FamilyID:  familyID,
		Audience:  audience,
		TokenHash: tokenHash,
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}, nil
}
