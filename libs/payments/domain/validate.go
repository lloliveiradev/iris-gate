package domain

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// requireID rejects the nil UUID for a required reference.
func requireID(field string, id uuid.UUID) error {
	if id == uuid.Nil {
		return fmt.Errorf("%w: %s required", ErrValidation, field)
	}
	return nil
}

// requireActor rejects an actor that actor.New would not build.
func requireActor(by actor.Actor) error {
	if _, err := actor.New(by.Type, by.ID, by.RequestID); err != nil {
		return fmt.Errorf("%w: %w", ErrValidation, err)
	}
	return nil
}

// normalizeFreeText turns CRLF into LF, trims raw and accepts at most maxRunes
// runes; the result may be empty. It refuses invalid UTF-8 and the characters
// that could garble or disguise the text where it is shown. The error names the
// field and never echoes the text.
func normalizeFreeText(field, raw string, maxRunes int) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("%w: %s must be valid UTF-8", ErrValidation, field)
	}
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.ContainsFunc(text, isDisallowedTextRune) {
		return "", fmt.Errorf("%w: %s must not contain control characters", ErrValidation, field)
	}
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > maxRunes {
		return "", fmt.Errorf("%w: %s > %d chars", ErrValidation, field, maxRunes)
	}
	return text, nil
}

// isDisallowedTextRune reports control characters other than newline and tab,
// and the bidirectional formatting controls (U+202A–U+202E, U+2066–U+2069).
func isDisallowedTextRune(r rune) bool {
	if r == '\n' || r == '\t' {
		return false
	}
	return unicode.IsControl(r) ||
		(r >= '\u202a' && r <= '\u202e') ||
		(r >= '\u2066' && r <= '\u2069')
}
