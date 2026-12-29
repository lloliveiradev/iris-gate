package domain

import (
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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

// IsDisallowedDisplayRune reports whether r is forbidden in display text:
// Unicode control characters (category Cc), line/paragraph separators
// (U+2028, U+2029), and bidirectional formatting controls (U+202A–U+202E,
// U+2066–U+2069). Other format characters such as ZWNJ (U+200C) and ZWJ
// (U+200D) stay allowed for scripts and ligatures that rely on them.
func IsDisallowedDisplayRune(r rune) bool {
	if unicode.IsControl(r) {
		return true
	}
	return r == '\u2028' || r == '\u2029' ||
		(r >= '\u202a' && r <= '\u202e') ||
		(r >= '\u2066' && r <= '\u2069')
}

// requireDisplayText checks that raw is valid UTF-8, contains no disallowed
// display runes (checked before trimming so leading or trailing controls and
// separators are rejected), and after trimming surrounding spaces has length
// in [1, maxRunes] counted in runes. The error names the field and never
// echoes the value.
func requireDisplayText(field, raw string, maxRunes int) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("%w: %s must be valid UTF-8", ErrValidation, field)
	}
	for _, r := range raw {
		if IsDisallowedDisplayRune(r) {
			return "", fmt.Errorf("%w: %s must not contain control characters", ErrValidation, field)
		}
	}
	value := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(value)
	if n < 1 || n > maxRunes {
		return "", fmt.Errorf("%w: %s length %d", ErrValidation, field, n)
	}
	return value, nil
}

// emailExcludedRunes mark an address that is not a bare addr-spec. Angle
// brackets carry a display name (Name <a@b.com>) and a quote marks a quoted
// local part ("a"@b.com). Each of those is a different citext string from the
// mailbox itself, so accepting one would register the same mailbox twice.
const emailExcludedRunes = "<>\""

// requireEmail rejects a value that is not a bare addr-spec. The error names
// the field and never the address.
func requireEmail(field, value string) error {
	if !isBareAddrSpec(value) {
		return fmt.Errorf("%w: %s", ErrValidation, field)
	}
	return nil
}

// CanonicalEmail trims surrounding space, keeps only a bare addr-spec, and
// lowercases the domain. The local part keeps its case. Display names, angle
// brackets, quoted local parts, control characters, whitespace and malformed
// addresses are rejected before any row is written. The error names the field
// and never the address.
func CanonicalEmail(raw string) (string, error) {
	email := strings.TrimSpace(raw)
	if err := requireEmail("email", email); err != nil {
		return "", err
	}
	local, host, _ := strings.Cut(email, "@")
	return local + "@" + strings.ToLower(host), nil
}

// isBareAddrSpec reports whether value is one addr-spec with nothing around
// it. Control characters and whitespace are refused here: the mailer will not
// send them, and a merchant row saved first would lock its document to an
// account that can never be verified.
func isBareAddrSpec(value string) bool {
	if value == "" || strings.ContainsAny(value, emailExcludedRunes) || strings.Count(value, "@") != 1 {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	addr, err := mail.ParseAddress(value)
	if err != nil || addr.Name != "" || addr.Address != value {
		return false
	}
	local, host, ok := strings.Cut(value, "@")
	if !ok || local == "" || host == "" {
		return false
	}
	// A dot in the domain is the shape this context already stored. A host
	// with no dot, a leading or trailing dot, or ".." is not that shape.
	if !strings.Contains(host, ".") || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return false
	}
	return true
}

// requireFuture rejects an expiry that is not after now.
func requireFuture(field string, at, now time.Time) error {
	if !at.After(now) {
		return fmt.Errorf("%w: %s must be after now", ErrValidation, field)
	}
	return nil
}
