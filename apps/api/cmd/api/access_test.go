package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/apps/api/internal/config"
	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	identitydomain "github.com/iris-gate/iris-gate/libs/identity/domain"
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

	rateLimitTestLoginPerMinute  = 3
	rateLimitTestSignUpPerMinute = 2
	rateLimitTestPeer            = "10.0.0.5:41000"
	rateLimitTestInvitationToken = "fixture-invitation-token-0001"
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
		LoginPerMinute:     rateLimitTestLoginPerMinute,
		SignUpPerMinute:    rateLimitTestSignUpPerMinute,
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

	deps, err := newIdentityDeps(credentialValidConfig(), nil, nil)
	if err != nil {
		t.Fatalf("newIdentityDeps: %v", err)
	}
	if deps.SignUp == nil || deps.VerifyEmail == nil || deps.ResendVerification == nil || deps.RequestPasswordReset == nil ||
		deps.ConfirmPasswordReset == nil || deps.ChangePassword == nil || deps.SwitchMerchant == nil ||
		deps.ChangeMyName == nil || deps.ListMyMemberships == nil ||
		deps.ListInvitations == nil || deps.CreateInvitation == nil || deps.RevokeInvitation == nil ||
		deps.AcceptInvitation == nil || deps.InvitationSessions == nil ||
		deps.ListAPIKeys == nil || deps.CreateAPIKey == nil || deps.RollAPIKey == nil || deps.RevokeAPIKey == nil ||
		deps.ListPlatformMerchants == nil || deps.CreatePlatformMerchant == nil || deps.ApproveMerchant == nil ||
		deps.SuspendMerchant == nil || deps.ReactivateMerchant == nil {
		t.Fatalf("identity use cases not all wired: %+v", deps)
	}
}

// rateLimitedRouter serves the identity routes with the production wiring and
// no database: the requests of these tests carry no body, so an allowed one
// answers 400 before it needs a connection.
func rateLimitedRouter(t *testing.T, trustedProxies ...netip.Prefix) http.Handler {
	t.Helper()
	cfg := credentialValidConfig()
	cfg.TrustedProxies = trustedProxies
	deps, err := newIdentityDeps(cfg, nil, nil)
	if err != nil {
		t.Fatalf("newIdentityDeps: %v", err)
	}
	r := chi.NewRouter()
	identityhttp.Mount(r, deps)
	return r
}

func postEmpty(router http.Handler, path, forwardedFor string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, http.NoBody)
	req.RemoteAddr = rateLimitTestPeer
	req.Header.Set("X-Forwarded-For", forwardedFor)
	req.Header.Set("X-Real-IP", forwardedFor)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// RL2: with TRUSTED_PROXIES empty, a new X-Forwarded-For on each request does
// not open a new allowance on any public credential route, and the refusal says
// when to retry.
func TestNewIdentityDeps_RL2_SpoofedForwardedForDoesNotBypassTheLimit(t *testing.T) {
	t.Parallel()
	router := rateLimitedRouter(t)

	for path, limit := range map[string]int{
		identityhttp.RouteSignUp.Pattern:                              rateLimitTestSignUpPerMinute,
		identityhttp.RouteResendVerification.Pattern:                  5,
		identityhttp.RouteLogin.Pattern:                               rateLimitTestLoginPerMinute,
		identityhttp.RouteRequestPasswordReset.Pattern:                5,
		identityhttp.RouteConfirmPasswordReset.Pattern:                10,
		"/v1/invitations/" + rateLimitTestInvitationToken + "/accept": 10,
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			for attempt := range limit {
				if rec := postEmpty(router, path, fmt.Sprintf("198.51.100.%d", attempt+1)); rec.Code != http.StatusBadRequest {
					t.Fatalf("attempt %d: status %d body=%s, want 400 from the handler", attempt+1, rec.Code, rec.Body)
				}
			}
			rec := postEmpty(router, path, "198.51.100.250")
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
				t.Fatalf("attempt %d: status %d Retry-After %q body=%s, want 429", limit+1, rec.Code, rec.Header().Get("Retry-After"), rec.Body)
			}
		})
	}
}

// Behind a configured proxy each forwarded client has its own allowance.
func TestNewIdentityDeps_TrustedProxiesSeparateTheClients(t *testing.T) {
	t.Parallel()
	router := rateLimitedRouter(t, netip.MustParsePrefix("10.0.0.0/24"))
	const clientA, clientB = "203.0.113.7", "203.0.113.8"

	for range rateLimitTestLoginPerMinute {
		postEmpty(router, identityhttp.RouteLogin.Pattern, clientA)
	}
	if rec := postEmpty(router, identityhttp.RouteLogin.Pattern, clientA); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("client A: status %d, want 429", rec.Code)
	}
	if rec := postEmpty(router, identityhttp.RouteLogin.Pattern, clientB); rec.Code != http.StatusBadRequest {
		t.Fatalf("client B: status %d, want 400 from the handler", rec.Code)
	}
}

func TestNewIdentityDeps_RejectsAnInvalidRateLimit(t *testing.T) {
	t.Parallel()
	cfg := credentialValidConfig()
	cfg.LoginPerMinute = 0

	if _, err := newIdentityDeps(cfg, nil, nil); !errors.Is(err, identityapp.ErrInvalidRateLimit) {
		t.Fatalf("err = %v, want ErrInvalidRateLimit", err)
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
			if _, err := newIdentityDeps(cfg, nil, nil); err == nil {
				t.Fatalf("newIdentityDeps succeeded for %s, want error", name)
			}
		})
	}
}

// Nothing listens on port 1, so both pools fail to connect and the error names
// the role that tried.
const (
	appRole                = "iris_app"
	platformRole           = "iris_platform"
	unreachableAppURL      = "postgres://" + appRole + "@127.0.0.1:1/iris?sslmode=disable"
	unreachablePlatformURL = "postgres://" + platformRole + "@127.0.0.1:1/iris?sslmode=disable"
	connectTestTimeout     = 5 * time.Second

	platformTestLegalName  = "Fixture Store"
	platformTestDocument   = "70000000000001"
	platformTestOwnerEmail = "owner.wiring@example.test"
)

func unreachablePool(t *testing.T, databaseURL string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// iris_platform holds SELECT only, so it backs the cross-tenant listing and
// nothing else: every platform write needs the grants of iris_app.
func TestNewIdentityDeps_PlatformPoolBacksOnlyTheMerchantListing(t *testing.T) {
	t.Parallel()

	deps, err := newIdentityDeps(credentialValidConfig(), unreachablePool(t, unreachableAppURL), unreachablePool(t, unreachablePlatformURL))
	if err != nil {
		t.Fatalf("newIdentityDeps: %v", err)
	}
	admin, err := identitydomain.NewPlatformPrincipal(
		identitydomain.PlatformStaff{UserID: uuid.New(), Role: identitydomain.PlatformAdmin}, jwksPublisherAt)
	if err != nil {
		t.Fatalf("NewPlatformPrincipal: %v", err)
	}
	merchantID := uuid.New()

	for name, tc := range map[string]struct {
		run      func(context.Context) error
		wantRole string
	}{
		"list": {wantRole: platformRole, run: func(ctx context.Context) error {
			_, err := deps.ListPlatformMerchants.Execute(ctx, identityapp.ListPlatformMerchantsInput{Principal: admin})
			return err
		}},
		"create": {wantRole: appRole, run: func(ctx context.Context) error {
			_, err := deps.CreatePlatformMerchant.Execute(ctx, identityapp.CreatePlatformMerchantInput{
				Principal: admin, LegalName: platformTestLegalName, Document: platformTestDocument, OwnerEmail: platformTestOwnerEmail,
			})
			return err
		}},
		"approve": {wantRole: appRole, run: func(ctx context.Context) error {
			_, err := deps.ApproveMerchant.Execute(ctx, identityapp.ApproveMerchantInput{Principal: admin, MerchantID: merchantID})
			return err
		}},
		"suspend": {wantRole: appRole, run: func(ctx context.Context) error {
			_, err := deps.SuspendMerchant.Execute(ctx, identityapp.SuspendMerchantInput{Principal: admin, MerchantID: merchantID})
			return err
		}},
		"reactivate": {wantRole: appRole, run: func(ctx context.Context) error {
			_, err := deps.ReactivateMerchant.Execute(ctx, identityapp.ReactivateMerchantInput{Principal: admin, MerchantID: merchantID})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), connectTestTimeout)
			defer cancel()

			err := tc.run(ctx)
			var connectErr *pgconn.ConnectError
			if !errors.As(err, &connectErr) {
				t.Fatalf("err = %v, want a connection error", err)
			}
			if got := connectErr.Config.User; got != tc.wantRole {
				t.Fatalf("connected as %q, want %q", got, tc.wantRole)
			}
		})
	}
}
