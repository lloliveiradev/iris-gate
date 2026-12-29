package main

import (
	"errors"
	"testing"
	"time"

	"github.com/iris-gate/iris-gate/apps/api/internal/config"
	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
)

// Fixture values for loadKeySet. None is key material.
const (
	fixtureActiveKID     = "fixture-kid"
	fixtureMalformedKeys = "not-json"
)

// jwksPublisherAt is the instant passed to JWKS. An empty set does not depend on it.
var jwksPublisherAt = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func TestJWKSPublisher_NilKeySetIsANonNilEmptyPublisher(t *testing.T) {
	t.Parallel()

	// Compare the concrete pointer. A nil *KeySet stored in JWKSPublisher is
	// not == nil, so an interface check would miss the bug this guards.
	var unset *tokens.KeySet
	got := jwksPublisher(unset)
	if got == nil {
		t.Fatal("nil key set became a nil publisher")
	}
	var publisher identityhttp.JWKSPublisher = got
	raw, err := publisher.JWKS(jwksPublisherAt)
	if !errors.Is(err, tokens.ErrNoSigningKeys) || raw != nil {
		t.Fatalf("JWKS() = %q, %v; want ErrNoSigningKeys", raw, err)
	}
}

func TestJWKSPublisher_PassesThroughAConfiguredKeySet(t *testing.T) {
	t.Parallel()

	configured := &tokens.KeySet{}
	if got := jwksPublisher(configured); got != configured {
		t.Fatalf("jwksPublisher = %p, want the configured set %p", got, configured)
	}
}

func TestLoadKeySet_BothUnsetReturnsNil(t *testing.T) {
	t.Parallel()

	set, err := loadKeySet(config.Config{}, identityapp.SystemClock{})
	if err != nil || set != nil {
		t.Fatalf("loadKeySet() = (%v, %v), want (nil, nil)", set, err)
	}
}

func TestLoadKeySet_PartialOrMalformedConfigFailsClosed(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		cfg  config.Config
		want error
	}{
		"active kid without keys": {
			cfg:  config.Config{JWTActiveKID: fixtureActiveKID},
			want: tokens.ErrNoSigningKeys,
		},
		"malformed keys": {
			cfg: config.Config{
				JWTSigningKeys: config.SecretString(fixtureMalformedKeys),
				JWTActiveKID:   fixtureActiveKID,
			},
			want: tokens.ErrMalformedSigningKeys,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			set, err := loadKeySet(tc.cfg, identityapp.SystemClock{})
			if set != nil || !errors.Is(err, tc.want) {
				t.Fatalf("loadKeySet() = (%v, %v), want nil and %v", set, err, tc.want)
			}
		})
	}
}

const (
	credentialTestPublicWebURL = "https://app.example.test"
	credentialTestMailerHost   = "localhost"
	credentialTestMailerPort   = 11025
	credentialTestMailerFrom   = "no-reply@iris-gate.local"
)

func credentialValidConfig() config.Config {
	return config.Config{
		Mailer: config.MailerConfig{
			Host:    credentialTestMailerHost,
			Port:    credentialTestMailerPort,
			From:    credentialTestMailerFrom,
			TLSMode: config.MailerTLSNone,
		},
		PublicWebURL:       credentialTestPublicWebURL,
		RefreshTokenTTL:    7 * 24 * time.Hour,
		RefreshGraceWindow: 10 * time.Second,
	}
}

func TestCredentialMailURLs(t *testing.T) {
	t.Parallel()

	verify, reset := credentialMailURLs(credentialTestPublicWebURL + "/")
	if verify != credentialTestPublicWebURL+verifyEmailLinkPath {
		t.Errorf("verify = %q, want %q", verify, credentialTestPublicWebURL+verifyEmailLinkPath)
	}
	if reset != credentialTestPublicWebURL+passwordResetLinkPath {
		t.Errorf("reset = %q, want %q", reset, credentialTestPublicWebURL+passwordResetLinkPath)
	}

	emptyVerify, emptyReset := credentialMailURLs("   ")
	if emptyVerify != "" || emptyReset != "" {
		t.Errorf("empty origin returned (%q, %q), want empty", emptyVerify, emptyReset)
	}

	if got := invitationMailURLBase(credentialTestPublicWebURL + "/"); got != credentialTestPublicWebURL+invitationLinkPath {
		t.Errorf("invitation base = %q, want %q", got, credentialTestPublicWebURL+invitationLinkPath)
	}
	if got := invitationMailURLBase("   "); got != "" {
		t.Errorf("empty origin returned %q, want empty", got)
	}
}

func TestNewIdentityDeps_WiresCredentialUseCases(t *testing.T) {
	t.Parallel()

	deps, err := newIdentityDeps(credentialValidConfig(), nil)
	if err != nil {
		t.Fatalf("newIdentityDeps: %v", err)
	}
	if deps.SignUp == nil || deps.VerifyEmail == nil || deps.RequestPasswordReset == nil ||
		deps.ConfirmPasswordReset == nil || deps.ChangePassword == nil || deps.SwitchMerchant == nil ||
		deps.ListInvitations == nil || deps.CreateInvitation == nil || deps.RevokeInvitation == nil ||
		deps.AcceptInvitation == nil || deps.InvitationSessions == nil ||
		deps.ListAPIKeys == nil || deps.CreateAPIKey == nil || deps.RollAPIKey == nil || deps.RevokeAPIKey == nil {
		t.Fatalf("identity use cases not all wired: %+v", deps)
	}
}

func TestNewIdentityDeps_RejectsInvalidMailerOrPublicWebURL(t *testing.T) {
	t.Parallel()

	cases := map[string]func(*config.Config){
		"empty mailer host": func(c *config.Config) { c.Mailer.Host = "" },
		"empty public web url": func(c *config.Config) {
			c.PublicWebURL = ""
		},
		"public web url with query": func(c *config.Config) {
			c.PublicWebURL = credentialTestPublicWebURL + "?next=1"
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := credentialValidConfig()
			mutate(&cfg)
			if _, err := newIdentityDeps(cfg, nil); err == nil {
				t.Fatalf("newIdentityDeps succeeded for %s, want error", name)
			}
		})
	}
}
