package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// UserTokenPurpose says what a single-use user token proves.
type UserTokenPurpose string

// User token purposes (to-be section 4.2). A token of one purpose never
// stands in for another.
const (
	UserTokenEmailVerification UserTokenPurpose = "email_verification"
	UserTokenPasswordReset     UserTokenPurpose = "password_reset"
	UserTokenPasswordSetup     UserTokenPurpose = "password_setup"
)

// EmailVerificationTTL is how long an email-verification token stays
// claimable after signup issues it.
const EmailVerificationTTL = 24 * time.Hour

// Valid reports whether p is one of the user token purposes.
func (p UserTokenPurpose) Valid() bool {
	switch p {
	case UserTokenEmailVerification, UserTokenPasswordReset, UserTokenPasswordSetup:
		return true
	default:
		return false
	}
}

// UserToken is a single-use token mailed to a user: email verification,
// password reset or password setup. Only the hash of the token is stored.
type UserToken struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	Purpose   UserTokenPurpose
	TokenHash string
	ExpiresAt time.Time
	// UsedAt is when the token was spent; nil while it is unused.
	UsedAt    *time.Time
	CreatedAt time.Time
}

// NewUserToken validates its input and returns an unused token that expires
// at expiresAt. The caller hashes the token.
func NewUserToken(
	id, userID uuid.UUID,
	purpose UserTokenPurpose,
	tokenHash string,
	expiresAt, now time.Time,
) (UserToken, error) {
	if err := requireID("id", id); err != nil {
		return UserToken{}, err
	}
	if err := requireID("user_id", userID); err != nil {
		return UserToken{}, err
	}
	if !purpose.Valid() {
		return UserToken{}, fmt.Errorf("%w: purpose %q", ErrValidation, purpose)
	}
	if err := requireText("token_hash", tokenHash); err != nil {
		return UserToken{}, err
	}
	if err := requireFuture("expires_at", expiresAt, now); err != nil {
		return UserToken{}, err
	}
	return UserToken{
		ID:        id,
		UserID:    userID,
		Purpose:   purpose,
		TokenHash: tokenHash,
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}, nil
}

// Consume reports that this value can be spent at now. It is an in-memory
// check on the same value and gives no concurrency guarantee. Single use is
// granted only by the conditional
// UPDATE ... WHERE used_at IS NULL AND expires_at > $now RETURNING
// in the repository (card 08.7b). Success in memory does not authorize the
// effect.
//
// A zero now is ErrValidation and changes nothing. Otherwise it succeeds
// exactly once, and only while now is strictly before ExpiresAt. A second
// call, or a call at or after ExpiresAt, returns ErrInvalidCredentials and
// leaves UsedAt unchanged. A spent token and an expired one share that error.
func (t *UserToken) Consume(now time.Time) error {
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrValidation)
	}
	if t.UsedAt != nil || !now.Before(t.ExpiresAt) {
		return fmt.Errorf("%w: user token cannot be consumed", ErrInvalidCredentials)
	}
	usedAt := now
	t.UsedAt = &usedAt
	return nil
}
