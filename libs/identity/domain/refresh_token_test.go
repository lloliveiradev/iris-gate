package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// refreshTokenArgs are the NewRefreshToken arguments a test case changes.
type refreshTokenArgs struct {
	id        uuid.UUID
	userID    uuid.UUID
	familyID  uuid.UUID
	audience  domain.Audience
	tokenHash string
	expiresAt time.Time
}

func validRefreshTokenArgs() refreshTokenArgs {
	return refreshTokenArgs{
		id:        uuid.New(),
		userID:    uuid.New(),
		familyID:  uuid.New(),
		audience:  domain.AudienceDashboard,
		tokenHash: fixtureTokenHash,
		expiresAt: fixtureExpiry,
	}
}

func newRefreshToken(id uuid.UUID, a refreshTokenArgs) (domain.RefreshToken, error) {
	return domain.NewRefreshToken(id, a.userID, a.familyID, a.audience, a.tokenHash, a.expiresAt, fixtureNow)
}

func TestNewRefreshToken(t *testing.T) {
	t.Parallel()

	args := validRefreshTokenArgs()
	id := args.id
	rt, err := newRefreshToken(id, args)
	if err != nil {
		t.Fatalf("NewRefreshToken err = %v", err)
	}
	if rt.ID != id || rt.UserID != args.userID || rt.FamilyID != args.familyID || rt.Audience != args.audience ||
		rt.TokenHash != args.tokenHash || !rt.ExpiresAt.Equal(args.expiresAt) || !rt.CreatedAt.Equal(fixtureNow) {
		t.Errorf("refresh token = %+v", rt)
	}
	if rt.ReplacedBy != nil || rt.RotatedAt != nil || rt.RevokedAt != nil {
		t.Errorf("new token replaced by %v, rotated at %v, revoked at %v; want none", rt.ReplacedBy, rt.RotatedAt, rt.RevokedAt)
	}
}

func TestNewRefreshToken_Invalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*refreshTokenArgs)
	}{
		{"nil id", func(a *refreshTokenArgs) { a.id = uuid.Nil }},
		{"no user", func(a *refreshTokenArgs) { a.userID = uuid.Nil }},
		{"no family", func(a *refreshTokenArgs) { a.familyID = uuid.Nil }},
		{"unknown audience", func(a *refreshTokenArgs) { a.audience = "iris-checkout" }},
		{"no token hash", func(a *refreshTokenArgs) { a.tokenHash = "" }},
		{"already expired", func(a *refreshTokenArgs) { a.expiresAt = fixtureNow.Add(-time.Second) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			args := validRefreshTokenArgs()
			tt.mutate(&args)
			if _, err := newRefreshToken(args.id, args); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}
