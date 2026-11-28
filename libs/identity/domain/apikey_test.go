package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

const (
	fixtureKeyPrefix = "abcdef0123456789"           // gitleaks:allow fixture: not a real API key
	fixtureKeySecret = "secret-payload-base64url-x" // gitleaks:allow fixture: not a real API key
)

func TestParseToken_RoundTrip(t *testing.T) {
	t.Parallel()

	got, err := domain.ParseToken(domain.FormatToken(fixtureKeyPrefix, fixtureKeySecret))
	if err != nil {
		t.Fatalf("ParseToken err = %v", err)
	}
	want := domain.APIKeyToken{Kind: domain.APIKeySecret, Prefix: fixtureKeyPrefix, Secret: fixtureKeySecret}
	if got != want {
		t.Fatalf("ParseToken = %+v, want %+v", got, want)
	}
}

func TestParseToken_Kinds(t *testing.T) {
	t.Parallel()

	cases := map[string]domain.APIKeyToken{
		"irk_" + fixtureKeyPrefix + "." + fixtureKeySecret: {
			Kind: domain.APIKeySecret, Prefix: fixtureKeyPrefix, Secret: fixtureKeySecret,
		},
		"irr_" + fixtureKeyPrefix + "." + fixtureKeySecret: {
			Kind: domain.APIKeyRestricted, Prefix: fixtureKeyPrefix, Secret: fixtureKeySecret,
		},
		"ipk_" + fixtureKeyPrefix: {Kind: domain.APIKeyPublishable, Prefix: fixtureKeyPrefix},
	}
	for token, want := range cases {
		t.Run(string(want.Kind), func(t *testing.T) {
			t.Parallel()
			got, err := domain.ParseToken(token)
			if err != nil {
				t.Fatalf("ParseToken err = %v", err)
			}
			if got != want {
				t.Fatalf("ParseToken = %+v, want %+v", got, want)
			}
			if !domain.HasAPIKeyScheme(token) {
				t.Fatal("HasAPIKeyScheme = false, want true")
			}
		})
	}
}

func TestParseToken_Invalid(t *testing.T) {
	t.Parallel()

	cases := []string{
		"",
		"plain-string",
		"irk_only-prefix",
		"irk_.empty-prefix",
		"irk_prefix.",
		"irr_only-prefix",
		"irr_.empty-prefix",
		"irr_prefix.",
		"ipk_",
		"ipk_prefix.secret",
		"wrong_prefix.secret",
		"IRK_prefix.secret",
	}
	for _, in := range cases {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			_, err := domain.ParseToken(in)
			if !errors.Is(err, domain.ErrAPIKeyInvalid) {
				t.Fatalf("ParseToken(%q) err = %v, want ErrAPIKeyInvalid", in, err)
			}
		})
	}
}

func TestHasAPIKeyScheme_RejectsOtherTokens(t *testing.T) {
	t.Parallel()

	for _, token := range []string{"", "irk", "header.payload.signature", "wrong_prefix.secret", "bearer_irk_x"} {
		if domain.HasAPIKeyScheme(token) {
			t.Errorf("HasAPIKeyScheme(%q) = true, want false", token)
		}
	}
}

func TestAPIKey_IsExpiredAt(t *testing.T) {
	t.Parallel()

	past, future := fixtureNow.Add(-time.Second), fixtureNow.Add(time.Second)
	cases := map[string]struct {
		expiresAt *time.Time
		want      bool
	}{
		"no expiry":         {nil, false},
		"expiry in future":  {&future, false},
		"expiry is now":     {&fixtureNow, true},
		"expiry has passed": {&past, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := (domain.APIKey{ExpiresAt: tc.expiresAt}).IsExpiredAt(fixtureNow); got != tc.want {
				t.Fatalf("IsExpiredAt = %v, want %v", got, tc.want)
			}
		})
	}
}
