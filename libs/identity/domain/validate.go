package domain

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// requireID rejects the nil UUID for a required reference.
func requireID(field string, id uuid.UUID) error {
	if id == uuid.Nil {
		return fmt.Errorf("%w: %s required", ErrValidation, field)
	}
	return nil
}

// requireText rejects an empty required text field.
func requireText(field, value string) error {
	if value == "" {
		return fmt.Errorf("%w: %s required", ErrValidation, field)
	}
	return nil
}

// requireEmail rejects a value that does not look like an email address.
func requireEmail(field, value string) error {
	if !emailRE.MatchString(value) {
		return fmt.Errorf("%w: %s", ErrValidation, field)
	}
	return nil
}

// CanonicalEmail trims surrounding space and checks the address shape shared
// by NewUser and NewInvitation. Case is preserved: those constructors do not
// fold it, and citext compares case-insensitively. The error names the field,
// never the address.
func CanonicalEmail(raw string) (string, error) {
	email := strings.TrimSpace(raw)
	if err := requireEmail("email", email); err != nil {
		return "", err
	}
	return email, nil
}

// requireFuture rejects an expiry that is not after now.
func requireFuture(field string, at, now time.Time) error {
	if !at.After(now) {
		return fmt.Errorf("%w: %s must be after now", ErrValidation, field)
	}
	return nil
}
