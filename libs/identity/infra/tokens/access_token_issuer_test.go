package tokens_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
)

var _ application.AccessTokenIssuer = (*tokens.AccessTokenIssuer)(nil)

func TestAccessTokenIssuer_IssuesWhatTheVerifierReads(t *testing.T) {
	now := testNow
	keys := mustKeySet(t, testKIDOne, newTestKey(t, testKIDOne, nil))
	issuer := tokens.NewAccessTokenIssuer(tokens.NewIssuer(keys, clockAt(&now)))
	verifier := tokens.NewVerifier(keys, clockAt(&now))

	cases := map[string]struct {
		req          application.AccessTokenRequest
		wantMerchant string
	}{
		"dashboard": {
			req: application.AccessTokenRequest{
				UserID: uuid.MustParse(testSubject), Audience: domain.AudienceDashboard,
				MerchantID: uuid.MustParse(testMerchantID), Role: testRole, SessionID: testSessionID, AuthTime: now,
			},
			wantMerchant: testMerchantID,
		},
		"platform carries no mid": {
			req: application.AccessTokenRequest{
				UserID: uuid.MustParse(testSubject), Audience: domain.AudiencePlatform,
				Role: string(domain.PlatformAdmin), SessionID: testSessionID, AuthTime: now,
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			issued, err := issuer.Issue(tc.req)
			if err != nil {
				t.Fatalf("Issue: %v", err)
			}
			if issued.ExpiresIn != tokens.AccessTokenTTL {
				t.Fatalf("ExpiresIn = %v, want %v", issued.ExpiresIn, tokens.AccessTokenTTL)
			}
			claims, err := verifier.Verify(issued.Token, string(tc.req.Audience))
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if claims.Subject != tc.req.UserID.String() || claims.MerchantID != tc.wantMerchant ||
				claims.Role != tc.req.Role || claims.SessionID != tc.req.SessionID || !claims.AuthTime.Equal(now) {
				t.Fatalf("claims = %+v, want the request %+v", claims, tc.req)
			}
		})
	}
}

func TestAccessTokenIssuer_WithoutKeysFailsClosed(t *testing.T) {
	issuer := tokens.NewAccessTokenIssuer(tokens.NewIssuer(nil))
	_, err := issuer.Issue(application.AccessTokenRequest{
		UserID: uuid.MustParse(testSubject), Audience: domain.AudienceDashboard,
		MerchantID: uuid.MustParse(testMerchantID), Role: testRole, SessionID: testSessionID, AuthTime: testNow,
	})
	if !errors.Is(err, tokens.ErrNoSigningKeys) {
		t.Fatalf("err = %v, want ErrNoSigningKeys", err)
	}
}
