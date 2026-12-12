package domain

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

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

// maxUserNameRunes is the longest display name a user may set, counted in
// runes so a multibyte character counts as one. It matches the signup
// contract (SignUpRequest name maxLength).
const maxUserNameRunes = 120

// SetName stores a display name of 1 to 120 runes, with surrounding space
// removed. A blank name or one past the limit is ErrValidation. The error
// text does not contain the name, and the user is left unchanged.
func (u *User) SetName(raw string) error {
	name := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(name)
	if n < 1 || n > maxUserNameRunes {
		return fmt.Errorf("%w: name length %d", ErrValidation, n)
	}
	u.Name = name
	return nil
}

// VerifyEmail records that the email was verified at now. A zero now is
// ErrValidation and changes nothing. A second call keeps the original time:
// verification is a fact, not a clock that moves.
func (u *User) VerifyEmail(now time.Time) error {
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrValidation)
	}
	if u.EmailVerifiedAt != nil {
		return nil
	}
	verifiedAt := now
	u.EmailVerifiedAt = &verifiedAt
	return nil
}

// argon2idHashPrefix is the PHC opening of an Argon2id hash.
const argon2idHashPrefix = "$argon2id$"

// ChangePassword stores hash, an Argon2id PHC string, and sets
// PasswordChangedAt to now. A zero now, or a hash that does not start with
// "$argon2id$", is ErrValidation. The message does not contain the hash, and
// the user is left unchanged. The plaintext password never reaches this method.
func (u *User) ChangePassword(hash string, now time.Time) error {
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrValidation)
	}
	if !strings.HasPrefix(hash, argon2idHashPrefix) {
		return fmt.Errorf("%w: password_hash must be an argon2id PHC string", ErrValidation)
	}
	changedAt := now
	u.PasswordHash = hash
	u.PasswordChangedAt = &changedAt
	return nil
}
