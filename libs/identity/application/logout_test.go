package application_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// TestLogout_S6_RevokesTheSessionFamily covers S6: logout revokes every token
// of the current family, a later refresh is reuse, and the user's other
// sessions stand.
func TestLogout_S6_RevokesTheSessionFamily(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()
	s2, err := rig.refreshWith(s1.RefreshToken)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	other := rig.signIn()

	if err := rig.logout.Execute(context.Background(), application.LogoutInput{Principal: sessionPrincipal(t, s1)}); err != nil {
		t.Fatalf("logout: %v", err)
	}
	rig.requireFamilyRevoked(s1)
	rig.requireFamilyIntact(other)

	if _, err := rig.refreshWith(s2.RefreshToken); !errors.Is(err, domain.ErrRefreshTokenReused) {
		t.Fatalf("refresh after logout: err = %v, want ErrRefreshTokenReused", err)
	}
	// Logging out again succeeds.
	if err := rig.logout.Execute(context.Background(), application.LogoutInput{Principal: sessionPrincipal(t, s1)}); err != nil {
		t.Fatalf("second logout: %v", err)
	}
}

func TestLogout_RefusesAPrincipalWithoutASession(t *testing.T) {
	rig := newSessionRig(t)
	s := rig.signIn()
	apiKey, err := domain.NewAPIKeyPrincipal(domain.APIKey{
		ID: uuid.New(), MerchantID: fakeMerchantID, Kind: domain.APIKeySecret, Status: domain.APIKeyActive,
	})
	if err != nil {
		t.Fatalf("api key principal: %v", err)
	}

	for name, p := range map[string]domain.Principal{
		"api key":       apiKey,
		"no session id": sessionPrincipal(t, s).WithSessionID(""),
		"not a family":  sessionPrincipal(t, s).WithSessionID(fakeSessionID),
		"nil family id": sessionPrincipal(t, s).WithSessionID(uuid.Nil.String()),
	} {
		if err := rig.logout.Execute(context.Background(), application.LogoutInput{Principal: p}); !errors.Is(err, domain.ErrAccessTokenInvalid) {
			t.Errorf("%s: err = %v, want ErrAccessTokenInvalid", name, err)
		}
	}
	rig.requireFamilyIntact(s)
}

// sessionPrincipal is the principal the access middleware builds from the
// access token of s.
func sessionPrincipal(t *testing.T, s application.SessionTokens) domain.Principal {
	t.Helper()
	p, err := domain.NewUserPrincipal(domain.Membership{
		MerchantID: s.MerchantID, UserID: fakeUserID, Role: domain.RoleAdmin, Status: domain.MembershipActive,
	}, sessionNow)
	if err != nil {
		t.Fatalf("principal: %v", err)
	}
	return p.WithSessionID(s.SessionID)
}
