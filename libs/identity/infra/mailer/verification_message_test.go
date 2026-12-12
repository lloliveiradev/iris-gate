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
	testVerificationToken   = "fixture-verify-token"
	testVerificationURLBase = "https://app.example.test/verify-email"
)

func TestVerificationMessage(t *testing.T) {
	t.Parallel()

	verifyURL := testVerificationURLBase + "/" + testVerificationToken
	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(24 * time.Hour)
	msg, err := mailer.VerificationMessage(testRecipientAddress, testVerificationToken, expires, verifyURL)
	if err != nil {
		t.Fatalf("VerificationMessage: %v", err)
	}
	if msg.To != testRecipientAddress {
		t.Fatalf("To = %q", msg.To)
	}
	if msg.Subject != testSubject {
		t.Fatalf("Subject = %q, want %q", msg.Subject, testSubject)
	}
	if strings.Contains(msg.Subject, testVerificationToken) || strings.Contains(msg.Subject, testRecipientAddress) {
		t.Fatalf("subject %q carries the token or the address", msg.Subject)
	}
	for _, body := range []string{msg.Text, msg.HTML} {
		if !strings.Contains(body, testVerificationToken) || !strings.Contains(body, verifyURL) {
			t.Fatalf("body missing the link: %s", body)
		}
		if strings.Contains(body, testRecipientAddress) {
			t.Fatalf("body repeats the address: %s", body)
		}
	}
}

func TestVerificationMessage_RejectsMissingLink(t *testing.T) {
	t.Parallel()

	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(time.Hour)
	_, err := mailer.VerificationMessage(testRecipientAddress, "", expires, testVerificationURLBase)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if strings.Contains(err.Error(), testVerificationToken) || strings.Contains(err.Error(), testRecipientAddress) {
		t.Fatalf("error contains a secret: %v", err)
	}
}

func TestVerificationMessage_RejectsNonHTTPLink(t *testing.T) {
	t.Parallel()

	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(time.Hour)
	_, err := mailer.VerificationMessage(testRecipientAddress, testVerificationToken, expires, "javascript:"+testVerificationToken)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if strings.Contains(err.Error(), testVerificationToken) || strings.Contains(err.Error(), testRecipientAddress) {
		t.Fatalf("error contains a secret: %v", err)
	}
}

func TestVerificationMessage_AcceptsEncodedPathToken(t *testing.T) {
	t.Parallel()

	token := testVerificationToken + "/part"
	verifyURL := testVerificationURLBase + "/" + url.PathEscape(token)
	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(time.Hour)
	msg, err := mailer.VerificationMessage(testRecipientAddress, token, expires, verifyURL)
	if err != nil {
		t.Fatalf("VerificationMessage: %v", err)
	}
	if !strings.Contains(msg.Text, url.PathEscape(token)) || strings.Contains(msg.Text, "%252F") {
		t.Fatalf("text = %s", msg.Text)
	}
}
