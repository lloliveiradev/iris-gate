package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestEmailVerificationTTL(t *testing.T) {
	t.Parallel()

	if domain.EmailVerificationTTL != 24*time.Hour {
		t.Fatalf("EmailVerificationTTL = %v, want 24h", domain.EmailVerificationTTL)
	}
}

func TestNewUserToken(t *testing.T) {
	t.Parallel()

	id, userID := uuid.New(), uuid.New()
	tests := []struct {
		name      string
		id        uuid.UUID
		userID    uuid.UUID
		purpose   domain.UserTokenPurpose
		tokenHash string
		expiresAt time.Time
		wantErr   bool
	}{
		{name: "email verification", id: id, userID: userID, purpose: domain.UserTokenEmailVerification, tokenHash: fixtureTokenHash, expiresAt: fixtureExpiry},
		{name: "password reset", id: id, userID: userID, purpose: domain.UserTokenPasswordReset, tokenHash: fixtureTokenHash, expiresAt: fixtureExpiry},
		{name: "password setup", id: id, userID: userID, purpose: domain.UserTokenPasswordSetup, tokenHash: fixtureTokenHash, expiresAt: fixtureExpiry},
		{name: "nil id", id: uuid.Nil, userID: userID, purpose: domain.UserTokenPasswordReset, tokenHash: fixtureTokenHash, expiresAt: fixtureExpiry, wantErr: true},
		{name: "unknown purpose", id: id, userID: userID, purpose: "invitation", tokenHash: fixtureTokenHash, expiresAt: fixtureExpiry, wantErr: true},
		{name: "no user", id: id, userID: uuid.Nil, purpose: domain.UserTokenPasswordReset, tokenHash: fixtureTokenHash, expiresAt: fixtureExpiry, wantErr: true},
		{name: "no token hash", id: id, userID: userID, purpose: domain.UserTokenPasswordReset, tokenHash: "", expiresAt: fixtureExpiry, wantErr: true},
		{name: "expires now", id: id, userID: userID, purpose: domain.UserTokenPasswordReset, tokenHash: fixtureTokenHash, expiresAt: fixtureNow, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ut, err := domain.NewUserToken(tt.id, tt.userID, tt.purpose, tt.tokenHash, tt.expiresAt, fixtureNow)
			if tt.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewUserToken err = %v", err)
			}
			if ut.ID != tt.id || ut.UserID != tt.userID || ut.Purpose != tt.purpose || ut.TokenHash != tt.tokenHash ||
				!ut.ExpiresAt.Equal(tt.expiresAt) || ut.UsedAt != nil || !ut.CreatedAt.Equal(fixtureNow) {
				t.Errorf("user token = %+v", ut)
			}
		})
	}
}

func TestUserToken_Consume(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		at      time.Time
		again   bool
		wantErr bool
	}{
		{name: "strictly before expiry", at: fixtureExpiry.Add(-time.Nanosecond)},
		{name: "exactly at expiry", at: fixtureExpiry, wantErr: true},
		{name: "after expiry", at: fixtureExpiry.Add(time.Nanosecond), wantErr: true},
		{name: "second call", at: fixtureNow, again: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tok := newTestUserToken(t)
			err := tok.Consume(tt.at)
			if tt.again {
				if err != nil {
					t.Fatalf("first Consume err = %v", err)
				}
				if tok.UsedAt == nil || !tok.UsedAt.Equal(tt.at) {
					t.Fatalf("UsedAt = %v, want %v", tok.UsedAt, tt.at)
				}
				spentAt := *tok.UsedAt
				// The second call stays strictly before expiry, so a consume that
				// checked only the clock would succeed and this assertion would fail.
				secondAt := tt.at.Add(time.Minute)
				if !secondAt.Before(tok.ExpiresAt) {
					t.Fatal("second call must stay before expiry")
				}
				if err := tok.Consume(secondAt); !errors.Is(err, domain.ErrInvalidCredentials) {
					t.Fatalf("second Consume err = %v, want ErrInvalidCredentials", err)
				}
				if tok.UsedAt == nil || !tok.UsedAt.Equal(spentAt) {
					t.Fatal("second Consume changed UsedAt")
				}
				return
			}
			if tt.wantErr {
				if !errors.Is(err, domain.ErrInvalidCredentials) {
					t.Fatalf("err = %v, want ErrInvalidCredentials", err)
				}
				if tok.UsedAt != nil {
					t.Fatal("failed Consume spent the token")
				}
				return
			}
			if err != nil {
				t.Fatalf("Consume err = %v", err)
			}
			if tok.UsedAt == nil || !tok.UsedAt.Equal(tt.at) {
				t.Fatalf("UsedAt = %v, want %v", tok.UsedAt, tt.at)
			}
		})
	}
}

func TestUserToken_Consume_ZeroNow(t *testing.T) {
	t.Parallel()

	tok := newTestUserToken(t)
	if err := tok.Consume(time.Time{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if tok.UsedAt != nil {
		t.Fatal("zero Consume spent the token")
	}

	if err := tok.Consume(fixtureNow); err != nil {
		t.Fatalf("Consume err = %v", err)
	}
	spentAt := *tok.UsedAt
	if err := tok.Consume(time.Time{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("second err = %v, want ErrValidation", err)
	}
	if tok.UsedAt == nil || !tok.UsedAt.Equal(spentAt) {
		t.Fatal("zero Consume changed UsedAt")
	}
}

func newTestUserToken(t *testing.T) domain.UserToken {
	t.Helper()

	tok, err := domain.NewUserToken(
		uuid.New(), uuid.New(), domain.UserTokenEmailVerification,
		fixtureTokenHash, fixtureExpiry, fixtureNow,
	)
	if err != nil {
		t.Fatalf("NewUserToken err = %v", err)
	}
	return tok
}
