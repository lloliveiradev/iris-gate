// Package mailer implements the identity application.Mailer port over SMTP
// using the Go standard library.
package mailer

import (
	"strings"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// MaskEmail returns a privacy-safe representation of an email address suitable
// for structured logs. Valid addresses are masked as "<first-rune>***@<domain>"
// (or "***@<domain>" for single-character local parts). Invalid or empty inputs
// return "<redacted>" so raw input is never logged.
func MaskEmail(raw string) string { return application.MaskEmail(raw) }

// scrubSecrets strips sensitive substrings from text before logging or returning
// errors that may contain server-echoed data.
func scrubSecrets(text string, secrets ...string) string {
	out := text
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		out = strings.ReplaceAll(out, secret, "[redacted]")
	}
	return out
}
