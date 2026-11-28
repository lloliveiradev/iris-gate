package tokens_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
)

const notAUUID = "not-a-uuid"

var _ application.TokenVerifier = (*tokens.AccessTokenVerifier)(nil)

// accessTokenRig issues real EdDSA tokens and verifies them through the port
// adapter.
type accessTokenRig struct {
	issuer   *tokens.Issuer
	verifier *tokens.AccessTokenVerifier
}

func newAccessTokenRig(t *testing.T) accessTokenRig {
	t.Helper()
	now := testNow
	keys := mustKeySet(t, testKIDOne, newTestKey(t, testKIDOne, nil))
	return accessTokenRig{
		issuer:   tokens.NewIssuer(keys, clockAt(&now)),
		verifier: tokens.NewAccessTokenVerifier(tokens.NewVerifier(keys, clockAt(&now))),
	}
}

func (r accessTokenRig) issue(t *testing.T, change func(*tokens.Claims)) string {
	t.Helper()
	claims := testClaims()
	change(&claims)
	token, err := r.issuer.Issue(claims)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	return token
}

// The audience names of the domain and of the token package are one contract.
func TestAudiences_MatchTheDomain(t *testing.T) {
	if tokens.AudienceDashboard != string(domain.AudienceDashboard) || tokens.AudiencePlatform != string(domain.AudiencePlatform) {
		t.Fatalf("token audiences %q/%q differ from the domain audiences %q/%q",
			tokens.AudienceDashboard, tokens.AudiencePlatform, domain.AudienceDashboard, domain.AudiencePlatform)
	}
}

func TestAccessTokenVerifier_TrustedClaims(t *testing.T) {
	rig := newAccessTokenRig(t)

	t.Run("dashboard", func(t *testing.T) {
		token := rig.issue(t, func(*tokens.Claims) {})
		got, err := rig.verifier.Verify(token, domain.AudienceDashboard)
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		want := application.AccessTokenClaims{
			UserID:     uuid.MustParse(testSubject),
			MerchantID: uuid.MustParse(testMerchantID),
			SessionID:  testSessionID,
			AuthTime:   testClaims().AuthTime,
		}
		if got.UserID != want.UserID || got.MerchantID != want.MerchantID || got.SessionID != want.SessionID ||
			!got.AuthTime.Equal(want.AuthTime) {
			t.Fatalf("claims = %+v, want %+v", got, want)
		}
	})

	t.Run("platform carries no merchant", func(t *testing.T) {
		token := rig.issue(t, func(c *tokens.Claims) {
			c.Audience = tokens.AudiencePlatform
			c.MerchantID = ""
		})
		got, err := rig.verifier.Verify(token, domain.AudiencePlatform)
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if got.UserID != uuid.MustParse(testSubject) || got.MerchantID != uuid.Nil {
			t.Fatalf("claims = %+v", got)
		}
	})
}

// P4: a token of one audience is rejected for the other.
func TestAccessTokenVerifier_AudienceIsolation(t *testing.T) {
	rig := newAccessTokenRig(t)
	dashboard := rig.issue(t, func(*tokens.Claims) {})
	platform := rig.issue(t, func(c *tokens.Claims) { c.Audience = tokens.AudiencePlatform })

	cases := map[string]struct {
		token    string
		audience domain.Audience
	}{
		"dashboard token on the platform audience": {dashboard, domain.AudiencePlatform},
		"platform token on the dashboard audience": {platform, domain.AudienceDashboard},
		"unknown audience":                         {dashboard, domain.Audience("iris-other")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := rig.verifier.Verify(tc.token, tc.audience)
			if !errors.Is(err, domain.ErrAccessTokenInvalid) {
				t.Fatalf("err = %v, want ErrAccessTokenInvalid", err)
			}
		})
	}
}

func TestAccessTokenVerifier_Rejects(t *testing.T) {
	rig := newAccessTokenRig(t)

	cases := map[string]string{
		"garbage":                "header.payload.signature",
		"empty":                  "",
		"sub is not a uuid":      rig.issue(t, func(c *tokens.Claims) { c.Subject = notAUUID }),
		"dashboard mid not uuid": rig.issue(t, func(c *tokens.Claims) { c.MerchantID = notAUUID }),
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := rig.verifier.Verify(token, domain.AudienceDashboard)
			if !errors.Is(err, domain.ErrAccessTokenInvalid) {
				t.Fatalf("err = %v, want ErrAccessTokenInvalid", err)
			}
		})
	}

	t.Run("nil verifier", func(t *testing.T) {
		token := rig.issue(t, func(*tokens.Claims) {})
		_, err := tokens.NewAccessTokenVerifier(nil).Verify(token, domain.AudienceDashboard)
		if !errors.Is(err, domain.ErrAccessTokenInvalid) || !errors.Is(err, tokens.ErrInvalidToken) {
			t.Fatalf("err = %v, want ErrAccessTokenInvalid wrapping ErrInvalidToken", err)
		}
	})
}
