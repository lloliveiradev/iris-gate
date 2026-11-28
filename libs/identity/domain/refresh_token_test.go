package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// fixtureGraceWindow is the ADR-0005 default grace window.
const fixtureGraceWindow = 10 * time.Second

func validRefreshTokenParams() domain.RefreshTokenParams {
	return domain.RefreshTokenParams{
		ID:         uuid.New(),
		UserID:     uuid.New(),
		FamilyID:   uuid.New(),
		Audience:   domain.AudienceDashboard,
		MerchantID: uuid.New(),
		TokenHash:  fixtureTokenHash,
		AuthTime:   fixtureNow,
		ExpiresAt:  fixtureExpiry,
	}
}

func TestNewRefreshToken(t *testing.T) {
	t.Parallel()

	p := validRefreshTokenParams()
	rt, err := domain.NewRefreshToken(p, fixtureNow)
	if err != nil {
		t.Fatalf("NewRefreshToken err = %v", err)
	}
	if rt.ID != p.ID || rt.UserID != p.UserID || rt.FamilyID != p.FamilyID || rt.Audience != p.Audience ||
		rt.MerchantID != p.MerchantID || rt.TokenHash != p.TokenHash || !rt.AuthTime.Equal(p.AuthTime) ||
		!rt.ExpiresAt.Equal(p.ExpiresAt) || !rt.CreatedAt.Equal(fixtureNow) {
		t.Errorf("refresh token = %+v", rt)
	}
	if rt.ReplacedBy != nil || rt.RotatedAt != nil || rt.RevokedAt != nil {
		t.Errorf("new token replaced by %v, rotated at %v, revoked at %v; want none", rt.ReplacedBy, rt.RotatedAt, rt.RevokedAt)
	}
}

func TestNewRefreshToken_PlatformHasNoMerchant(t *testing.T) {
	t.Parallel()

	p := validRefreshTokenParams()
	p.Audience, p.MerchantID = domain.AudiencePlatform, uuid.Nil
	if _, err := domain.NewRefreshToken(p, fixtureNow); err != nil {
		t.Fatalf("NewRefreshToken err = %v", err)
	}
}

func TestNewRefreshToken_Invalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*domain.RefreshTokenParams)
	}{
		{"nil id", func(p *domain.RefreshTokenParams) { p.ID = uuid.Nil }},
		{"no user", func(p *domain.RefreshTokenParams) { p.UserID = uuid.Nil }},
		{"no family", func(p *domain.RefreshTokenParams) { p.FamilyID = uuid.Nil }},
		{"unknown audience", func(p *domain.RefreshTokenParams) { p.Audience = "iris-checkout" }},
		{"dashboard without merchant", func(p *domain.RefreshTokenParams) { p.MerchantID = uuid.Nil }},
		{"platform with merchant", func(p *domain.RefreshTokenParams) { p.Audience = domain.AudiencePlatform }},
		{"no token hash", func(p *domain.RefreshTokenParams) { p.TokenHash = "" }},
		{"no auth time", func(p *domain.RefreshTokenParams) { p.AuthTime = time.Time{} }},
		{"auth time in the future", func(p *domain.RefreshTokenParams) { p.AuthTime = fixtureNow.Add(time.Second) }},
		{"already expired", func(p *domain.RefreshTokenParams) { p.ExpiresAt = fixtureNow.Add(-time.Second) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := validRefreshTokenParams()
			tt.mutate(&p)
			if _, err := domain.NewRefreshToken(p, fixtureNow); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

func TestRefreshToken_State(t *testing.T) {
	t.Parallel()

	rotatedAt := fixtureNow
	replacement := uuid.New()
	rotated := func(rt *domain.RefreshToken) { rt.ReplacedBy, rt.RotatedAt = &replacement, &rotatedAt }

	tests := []struct {
		name   string
		mutate func(*domain.RefreshToken)
		at     time.Time
		want   domain.RefreshTokenState
	}{
		{"fresh", func(*domain.RefreshToken) {}, fixtureNow, domain.RefreshTokenFresh},
		{"expired", func(*domain.RefreshToken) {}, fixtureExpiry, domain.RefreshTokenExpired},
		{"rotated, inside the window", rotated, fixtureNow.Add(fixtureGraceWindow), domain.RefreshTokenInGrace},
		{"rotated, past the window", rotated, fixtureNow.Add(fixtureGraceWindow + time.Nanosecond), domain.RefreshTokenReused},
		{"rotated without a timestamp", func(rt *domain.RefreshToken) { rt.ReplacedBy = &replacement }, fixtureNow, domain.RefreshTokenReused},
		{"revoked", func(rt *domain.RefreshToken) { rt.RevokedAt = &rotatedAt }, fixtureNow, domain.RefreshTokenReused},
		{"rotated then revoked, inside the window", func(rt *domain.RefreshToken) {
			rotated(rt)
			rt.RevokedAt = &rotatedAt
		}, fixtureNow, domain.RefreshTokenReused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt, err := domain.NewRefreshToken(validRefreshTokenParams(), fixtureNow)
			if err != nil {
				t.Fatalf("NewRefreshToken: %v", err)
			}
			tt.mutate(&rt)
			if got := rt.State(tt.at, fixtureGraceWindow); got != tt.want {
				t.Errorf("State = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRefreshToken_Rotate(t *testing.T) {
	t.Parallel()

	current, err := domain.NewRefreshToken(validRefreshTokenParams(), fixtureNow)
	if err != nil {
		t.Fatalf("NewRefreshToken: %v", err)
	}
	at := fixtureNow.Add(time.Minute)
	nextID := uuid.New()
	next, err := current.Rotate(nextID, fixtureTokenHash+"-next", fixtureExpiry.Add(time.Hour), at)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if next.ID != nextID || next.FamilyID != current.FamilyID || next.UserID != current.UserID ||
		next.MerchantID != current.MerchantID || next.Audience != current.Audience || !next.AuthTime.Equal(current.AuthTime) {
		t.Errorf("successor = %+v", next)
	}
	if current.ReplacedBy == nil || *current.ReplacedBy != nextID || current.RotatedAt == nil || !current.RotatedAt.Equal(at) {
		t.Errorf("rotated token replaced by %v at %v", current.ReplacedBy, current.RotatedAt)
	}

	if _, err := current.Rotate(uuid.New(), fixtureTokenHash+"-again", fixtureExpiry.Add(time.Hour), at); !errors.Is(err, domain.ErrInvalidStatusTransition) {
		t.Fatalf("second Rotate err = %v, want ErrInvalidStatusTransition", err)
	}
}
