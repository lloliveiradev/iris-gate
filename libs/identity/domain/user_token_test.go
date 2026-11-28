package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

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
