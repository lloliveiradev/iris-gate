package mailer_test

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
)

const (
	testResetToken   = "fixture-reset-token"
	testResetURLBase = "https://app.example.test/password-reset"
)

func TestPasswordResetMessage(t *testing.T) {
	t.Parallel()

	resetURL := testResetURLBase + "/" + testResetToken
	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(time.Hour)
	msg, err := mailer.PasswordResetMessage(testRecipientAddress, testResetToken, expires, resetURL)
	if err != nil {
		t.Fatalf("PasswordResetMessage: %v", err)
	}
	if msg.To != testRecipientAddress {
		t.Fatalf("To = %q", msg.To)
	}
	if strings.Contains(msg.Subject, testResetToken) || strings.Contains(msg.Subject, testRecipientAddress) {
		t.Fatalf("subject %q carries the token or the address", msg.Subject)
	}
	for _, body := range []string{msg.Text, msg.HTML} {
		if !strings.Contains(body, testResetToken) || !strings.Contains(body, resetURL) {
			t.Fatalf("body missing the link: %s", body)
		}
		if strings.Contains(body, testRecipientAddress) {
			t.Fatalf("body repeats the address: %s", body)
		}
	}
	if !strings.Contains(msg.Text, expires.UTC().Format(time.RFC3339)) {
		t.Fatalf("text %q missing the expiry", msg.Text)
	}
}

func TestPasswordResetMessage_RejectsMissingLink(t *testing.T) {
	t.Parallel()

	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(time.Hour)
	_, err := mailer.PasswordResetMessage(testRecipientAddress, "", expires, testResetURLBase)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if strings.Contains(err.Error(), testResetToken) || strings.Contains(err.Error(), testRecipientAddress) {
		t.Fatalf("error contains a secret: %v", err)
	}
}

func TestPasswordResetMessage_RejectsNonHTTPLink(t *testing.T) {
	t.Parallel()

	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(time.Hour)
	_, err := mailer.PasswordResetMessage(testRecipientAddress, testResetToken, expires, "javascript:"+testResetToken)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if strings.Contains(err.Error(), testResetToken) || strings.Contains(err.Error(), testRecipientAddress) {
		t.Fatalf("error contains a secret: %v", err)
	}
}

func TestPasswordResetMessage_RejectsAZeroExpiry(t *testing.T) {
	t.Parallel()

	resetURL := testResetURLBase + "/" + testResetToken
	_, err := mailer.PasswordResetMessage(testRecipientAddress, testResetToken, time.Time{}, resetURL)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if strings.Contains(err.Error(), testResetToken) || strings.Contains(err.Error(), testRecipientAddress) {
		t.Fatalf("error contains a secret: %v", err)
	}
}

func TestPasswordResetMessage_AcceptsEncodedPathToken(t *testing.T) {
	t.Parallel()

	token := testResetToken + "/part"
	resetURL := testResetURLBase + "/" + url.PathEscape(token)
	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(time.Hour)
	msg, err := mailer.PasswordResetMessage(testRecipientAddress, token, expires, resetURL)
	if err != nil {
		t.Fatalf("PasswordResetMessage: %v", err)
	}
	if !strings.Contains(msg.Text, url.PathEscape(token)) || strings.Contains(msg.Text, "%252F") {
		t.Fatalf("text = %s", msg.Text)
	}
}
