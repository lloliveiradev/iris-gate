package domain

import (
	"time"

	"github.com/google/uuid"
)

// UserStatus is the lifecycle state of a User. Users are disabled, never
// deleted, so audit history can still name them.
type UserStatus string

// User statuses.
const (
	UserActive   UserStatus = "active"
	UserDisabled UserStatus = "disabled"
)

// User is a person who signs in to the merchant dashboard or the platform
// console. A user is not tied to one merchant: memberships link it to
// merchants, and platform staff rows link it to the console.
type User struct {
	ID    uuid.UUID
	Email string
	// Name is empty until the user sets it; irisctl bootstrap-admin creates a
	// user from an email only.
	Name string
	// PasswordHash is the Argon2id PHC string of the password. It is empty
	// until the user sets a password.
	PasswordHash      string
	Status            UserStatus
	EmailVerifiedAt   *time.Time
	PasswordChangedAt *time.Time
	LastLoginAt       *time.Time
	CreatedAt         time.Time
}

// NewUser validates the email and returns an active user with no name, no
// password and an unverified email. The caller injects the id and the clock.
func NewUser(id uuid.UUID, email string, now time.Time) (User, error) {
	if err := requireID("id", id); err != nil {
		return User{}, err
	}
	if err := requireEmail("email", email); err != nil {
		return User{}, err
	}
	return User{
		ID:        id,
		Email:     email,
		Status:    UserActive,
		CreatedAt: now,
	}, nil
}

// VerifyEmail records that the email was verified at now. A second call keeps
// the original time: verification is a fact, not a clock that moves.
func (u *User) VerifyEmail(now time.Time) error {
	if u.EmailVerifiedAt != nil {
		return nil
	}
	verifiedAt := now
	u.EmailVerifiedAt = &verifiedAt
	return nil
}

// ChangePassword stores hash, the Argon2id PHC string of the new password, and
// sets PasswordChangedAt to now. The hash is opaque: only an empty hash is
// refused, with ErrValidation, and the user is left unchanged. The plaintext
// password never reaches this method.
func (u *User) ChangePassword(hash string, now time.Time) error {
	if err := requireText("password_hash", hash); err != nil {
		return err
	}
	changedAt := now
	u.PasswordHash = hash
	u.PasswordChangedAt = &changedAt
	return nil
}
