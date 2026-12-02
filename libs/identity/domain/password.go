package domain

import (
	"fmt"
	"io"
	"log/slog"
	"unicode/utf8"
)

// Password length bounds (to-be section 4.1). Counted in runes, so a multibyte
// character counts as one. redactedPassword is the only text a password
// contributes to fmt or a log line.
const (
	passwordMinRunes = 12
	passwordMaxRunes = 128
	redactedPassword = "[REDACTED]"
)

// Password is a plaintext password of 12 to 128 runes.
//
// The characters are held by a closure. fmt's reflection dump skips String and
// Format while reporting a bad verb (including %w) and would print a stored
// string; a closure leaves nothing for it to print. String, GoString, Format
// and LogValue redact, and a validation error never includes the password.
type Password struct {
	plaintext func() string
}

// NewPassword returns a password of 12 to 128 runes. A length outside that
// range is ErrValidation, and the error text does not contain the password.
func NewPassword(raw string) (Password, error) {
	n := utf8.RuneCountInString(raw)
	if n < passwordMinRunes || n > passwordMaxRunes {
		return Password{}, fmt.Errorf(
			"%w: password length %d, want %d-%d runes",
			ErrValidation, n, passwordMinRunes, passwordMaxRunes,
		)
	}
	return Password{plaintext: func() string { return raw }}, nil
}

// Plaintext returns the password for hashing. Callers must not log, format or
// persist it; only the Argon2id hash is stored.
func (p Password) Plaintext() string {
	if p.plaintext == nil {
		return ""
	}
	return p.plaintext()
}

// String redacts the password.
func (p Password) String() string { return redactedPassword }

// GoString redacts the password under Go syntax.
func (p Password) GoString() string { return "domain.Password(" + redactedPassword + ")" }

// Format redacts every fmt verb. fmt prints %T and %p before calling Format.
func (p Password) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, redactedPassword)
}

// LogValue implements slog.LogValuer without the password.
func (p Password) LogValue() slog.Value { return slog.StringValue(redactedPassword) }
