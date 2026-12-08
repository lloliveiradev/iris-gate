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
	testInvitationToken   = "fixture-invite-token"
	testInvitationURLBase = "https://app.example.test/invitations"
)

func TestInvitationMessage(t *testing.T) {
	t.Parallel()

	acceptURL := testInvitationURLBase + "/" + testInvitationToken
	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(72 * time.Hour)
	msg, err := mailer.InvitationMessage(testRecipientAddress, testInvitationToken, domain.RoleAdmin, expires, acceptURL)
	if err != nil {
		t.Fatalf("InvitationMessage: %v", err)
	}
	if msg.To != testRecipientAddress {
		t.Fatalf("To = %q", msg.To)
	}
	if strings.Contains(msg.Subject, testInvitationToken) || strings.Contains(msg.Subject, testRecipientAddress) {
		t.Fatalf("subject %q carries the token or the address", msg.Subject)
	}
	for _, body := range []string{msg.Text, msg.HTML} {
		if !strings.Contains(body, testInvitationToken) || !strings.Contains(body, acceptURL) {
			t.Fatalf("body missing the link: %s", body)
		}
		if strings.Contains(body, testRecipientAddress) {
			t.Fatalf("body repeats the address: %s", body)
		}
	}
	if !strings.Contains(msg.Text, string(domain.RoleAdmin)) {
		t.Fatalf("text %q missing the role", msg.Text)
	}
}

func TestInvitationMessage_RejectsMissingLink(t *testing.T) {
	t.Parallel()

	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(time.Hour)
	_, err := mailer.InvitationMessage(testRecipientAddress, "", domain.RoleAdmin, expires, testInvitationURLBase)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if strings.Contains(err.Error(), testInvitationToken) {
		t.Fatalf("error contains a token: %v", err)
	}
}

func TestInvitationMessage_RejectsNonHTTPLink(t *testing.T) {
	t.Parallel()

	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(time.Hour)
	_, err := mailer.InvitationMessage(testRecipientAddress, testInvitationToken, domain.RoleAdmin, expires, "javascript:"+testInvitationToken)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if strings.Contains(err.Error(), testInvitationToken) || strings.Contains(err.Error(), testRecipientAddress) {
		t.Fatalf("error contains a secret: %v", err)
	}
}

func TestInvitationMessage_AcceptsEncodedPathToken(t *testing.T) {
	t.Parallel()

	token := testInvitationToken + "/part"
	acceptURL := testInvitationURLBase + "/" + url.PathEscape(token)
	expires := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(time.Hour)
	msg, err := mailer.InvitationMessage(testRecipientAddress, token, domain.RoleAdmin, expires, acceptURL)
	if err != nil {
		t.Fatalf("InvitationMessage: %v", err)
	}
	if !strings.Contains(msg.Text, url.PathEscape(token)) || strings.Contains(msg.Text, "%252F") {
		t.Fatalf("text = %s", msg.Text)
	}
}
