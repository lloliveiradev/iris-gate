package application_test

import (
	"encoding/base64"
	"testing"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// Bounds of the invitation token in the contract (InvitationToken).
const (
	invitationTokenMinLength = 16
	invitationTokenMaxLength = 256
	invitationTokenBytes     = 32
)

func TestHashInvitationToken_IsRefreshTokenDigest(t *testing.T) {
	t.Parallel()

	token, err := application.RandomOpaqueTokens{}.NewOpaqueToken()
	if err != nil {
		t.Fatalf("NewOpaqueToken err = %v", err)
	}
	if got, want := application.HashInvitationToken(token), application.HashRefreshToken(token); got != want {
		t.Fatalf("HashInvitationToken = %q, want the refresh-token digest %q", got, want)
	}
}

func TestRandomOpaqueTokens_FitInvitationContract(t *testing.T) {
	t.Parallel()

	token, err := application.RandomOpaqueTokens{}.NewOpaqueToken()
	if err != nil {
		t.Fatalf("NewOpaqueToken err = %v", err)
	}
	if n := len(token); n < invitationTokenMinLength || n > invitationTokenMaxLength {
		t.Fatalf("token length = %d, want %d..%d", n, invitationTokenMinLength, invitationTokenMaxLength)
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatalf("token is not base64url without padding: %v", err)
	}
	if len(raw) != invitationTokenBytes {
		t.Fatalf("token carries %d bytes, want %d", len(raw), invitationTokenBytes)
	}
}
