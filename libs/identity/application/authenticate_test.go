package application_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Fake values shared by the authentication tests. None is a real credential.
const (
	fakeKeySecret         = "fixture-key-secret"
	fakeSecretPrefix      = "fixturesecretpfx"
	fakeRestrictedPrefix  = "fixturerestrpfx0"
	fakePublishablePrefix = "fixturepublicpfx"
	fakeDashboardToken    = "fixture-dashboard-access-token"
	fakePlatformToken     = "fixture-platform-access-token"
	fakeUnknownToken      = "fixture-unknown-access-token"
)

var (
	fakeMerchantID = uuid.MustParse("00000000-0000-4000-8000-0000000000b1")
	fakeUserID     = uuid.MustParse("00000000-0000-4000-8000-0000000000b2")
	fakeStaffID    = uuid.MustParse("00000000-0000-4000-8000-0000000000b3")
	errRepoDown    = errors.New("repository unavailable")
)

// ---------- API keys of every kind ----------

type keyAuthRig struct {
	harness *harness
	auth    *application.AuthenticateAPIKeyUseCase
}

// newKeyAuthRig stores one merchant with a secret, a restricted and a
// publishable key, all active.
func newKeyAuthRig(t *testing.T) *keyAuthRig {
	t.Helper()
	h := newHarness(t)
	ctx := context.Background()
	if err := h.merchants.Create(ctx, domain.Merchant{ID: fakeMerchantID, Document: "12345678000199", Status: domain.MerchantActive}); err != nil {
		t.Fatalf("seed merchant: %v", err)
	}
	hash, err := h.hasher.Hash(fakeKeySecret)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	keys := []domain.APIKey{
		{Kind: domain.APIKeySecret, Prefix: fakeSecretPrefix, Hash: hash},
		{Kind: domain.APIKeyRestricted, Prefix: fakeRestrictedPrefix, Hash: hash, Scopes: []string{"payments.read"}},
		{Kind: domain.APIKeyPublishable, Prefix: fakePublishablePrefix},
	}
	for _, key := range keys {
		key.ID, key.MerchantID, key.Status = h.ids.NewUUID(), fakeMerchantID, domain.APIKeyActive
		if err := h.keys.Create(ctx, key); err != nil {
			t.Fatalf("seed %s key: %v", key.Kind, err)
		}
	}
	return &keyAuthRig{
		harness: h,
		auth:    application.NewAuthenticateAPIKeyUseCase(h.keys, h.merchants, h.hasher, h.clock),
	}
}

func (r *keyAuthRig) updateKey(t *testing.T, prefix string, change func(*domain.APIKey)) {
	t.Helper()
	key, err := r.harness.keys.GetByPrefix(context.Background(), prefix)
	if err != nil {
		t.Fatalf("load key %s: %v", prefix, err)
	}
	change(&key)
	r.harness.keys.mu.Lock()
	defer r.harness.keys.mu.Unlock()
	r.harness.keys.byID[key.ID] = key
}

func TestAuthenticateAPIKey_Kinds(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		token string
		kind  domain.APIKeyKind
		want  []domain.Permission
	}{
		"secret": {
			token: "irk_" + fakeSecretPrefix + "." + fakeKeySecret,
			kind:  domain.APIKeySecret, want: domain.SecretKeyPermissions(),
		},
		"restricted": {
			token: "irr_" + fakeRestrictedPrefix + "." + fakeKeySecret,
			kind:  domain.APIKeyRestricted, want: []domain.Permission{domain.PermPaymentsRead},
		},
		"publishable": {
			token: "ipk_" + fakePublishablePrefix,
			kind:  domain.APIKeyPublishable, want: domain.PublishableKeyPermissions(),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := newKeyAuthRig(t).auth.Execute(context.Background(), tc.token)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if out.APIKey.Kind != tc.kind || out.Merchant.ID != fakeMerchantID {
				t.Fatalf("key kind = %q, merchant = %s", out.APIKey.Kind, out.Merchant.ID)
			}
			p := out.Principal
			if p.Type != domain.PrincipalAPIKey || p.ID != out.APIKey.ID || p.MerchantID != fakeMerchantID {
				t.Fatalf("principal = %+v", p)
			}
			if !slices.Equal(p.Permissions, tc.want) {
				t.Fatalf("permissions = %v, want %v", p.Permissions, tc.want)
			}
		})
	}
}

// A token authenticates only as the kind its scheme names: the prefix of a
// secret key is public, so `ipk_<prefix>` must never stand in for it.
func TestAuthenticateAPIKey_SchemeMustMatchTheKeyKind(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"publishable scheme with a secret key prefix":    "ipk_" + fakeSecretPrefix,
		"publishable scheme with a restricted prefix":    "ipk_" + fakeRestrictedPrefix,
		"restricted scheme with a secret key":            "irr_" + fakeSecretPrefix + "." + fakeKeySecret,
		"secret scheme with a restricted key":            "irk_" + fakeRestrictedPrefix + "." + fakeKeySecret,
		"secret scheme with a publishable prefix":        "irk_" + fakePublishablePrefix + "." + fakeKeySecret,
		"secret scheme, publishable prefix, empty hash":  "irk_" + fakePublishablePrefix + ".x",
		"restricted scheme with a wrong secret":          "irr_" + fakeRestrictedPrefix + ".wrong",
		"publishable scheme with an unknown prefix":      "ipk_unknownprefix0000",
		"publishable scheme carrying a secret":           "ipk_" + fakePublishablePrefix + "." + fakeKeySecret,
		"restricted scheme without a secret":             "irr_" + fakeRestrictedPrefix,
		"access token passed to the api key use case":    fakeDashboardToken,
		"publishable scheme with an empty prefix":        "ipk_",
		"secret scheme with an unknown prefix":           "irk_unknownprefix0000." + fakeKeySecret,
		"restricted scheme with an unknown prefix":       "irr_unknownprefix0000." + fakeKeySecret,
		"secret scheme with a wrong secret":              "irk_" + fakeSecretPrefix + ".wrong",
		"secret scheme with an empty secret":             "irk_" + fakeSecretPrefix + ".",
		"restricted scheme with the publishable prefix":  "irr_" + fakePublishablePrefix + "." + fakeKeySecret,
		"publishable scheme with surrounding whitespace": " ipk_" + fakePublishablePrefix,
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := newKeyAuthRig(t).auth.Execute(context.Background(), token)
			if !errors.Is(err, domain.ErrAPIKeyInvalid) {
				t.Fatalf("err = %v, want ErrAPIKeyInvalid", err)
			}
		})
	}
}

func TestAuthenticateAPIKey_RevokedPublishableKey(t *testing.T) {
	t.Parallel()

	rig := newKeyAuthRig(t)
	rig.updateKey(t, fakePublishablePrefix, func(k *domain.APIKey) { k.Status = domain.APIKeyRevoked })

	_, err := rig.auth.Execute(context.Background(), "ipk_"+fakePublishablePrefix)
	if !errors.Is(err, domain.ErrAPIKeyRevoked) {
		t.Fatalf("err = %v, want ErrAPIKeyRevoked", err)
	}
}

// A status that is neither active nor revoked fails closed as an invalid
// credential, for every key kind.
func TestAuthenticateAPIKey_StatusOtherThanActiveIsInvalid(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		prefix string
		token  string
		status domain.APIKeyStatus
	}{
		"secret, unknown status":      {fakeSecretPrefix, "irk_" + fakeSecretPrefix + "." + fakeKeySecret, "suspended"},
		"restricted, empty status":    {fakeRestrictedPrefix, "irr_" + fakeRestrictedPrefix + "." + fakeKeySecret, ""},
		"publishable, unknown status": {fakePublishablePrefix, "ipk_" + fakePublishablePrefix, "pending"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newKeyAuthRig(t)
			rig.updateKey(t, tc.prefix, func(k *domain.APIKey) { k.Status = tc.status })

			_, err := rig.auth.Execute(context.Background(), tc.token)
			if !errors.Is(err, domain.ErrAPIKeyInvalid) {
				t.Fatalf("err = %v, want ErrAPIKeyInvalid", err)
			}
		})
	}
}

func TestAuthenticateAPIKey_Expiry(t *testing.T) {
	t.Parallel()

	token := "irk_" + fakeSecretPrefix + "." + fakeKeySecret
	cases := map[string]struct {
		offset  time.Duration
		wantErr error
	}{
		"expires later":   {time.Second, nil},
		"expires now":     {0, domain.ErrAPIKeyInvalid},
		"already expired": {-time.Second, domain.ErrAPIKeyInvalid},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newKeyAuthRig(t)
			expiresAt := rig.harness.clock.Now().Add(tc.offset)
			rig.updateKey(t, fakeSecretPrefix, func(k *domain.APIKey) { k.ExpiresAt = &expiresAt })

			_, err := rig.auth.Execute(context.Background(), token)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

type failingKeyRepo struct{ application.APIKeyRepo }

func (failingKeyRepo) GetByPrefix(context.Context, string) (domain.APIKey, error) {
	return domain.APIKey{}, errRepoDown
}

// A repository failure is not an invalid credential: the caller answers 500,
// not 401.
func TestAuthenticateAPIKey_RepositoryFailureIsNotInvalidCredentials(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	auth := application.NewAuthenticateAPIKeyUseCase(failingKeyRepo{}, h.merchants, h.hasher, h.clock)
	_, err := auth.Execute(context.Background(), "irk_"+fakeSecretPrefix+"."+fakeKeySecret)
	if !errors.Is(err, errRepoDown) || errors.Is(err, domain.ErrAPIKeyInvalid) {
		t.Fatalf("err = %v, want the repository error and not ErrAPIKeyInvalid", err)
	}
}

// ---------- access tokens ----------

// fakeTokenVerifier knows a fixed set of tokens per audience, as the EdDSA
// verifier knows the tokens it signed.
type fakeTokenVerifier struct {
	claims map[domain.Audience]map[string]application.AccessTokenClaims
	err    error
}

func (v fakeTokenVerifier) Verify(token string, audience domain.Audience) (application.AccessTokenClaims, error) {
	if v.err != nil {
		return application.AccessTokenClaims{}, v.err
	}
	claims, ok := v.claims[audience][token]
	if !ok {
		return application.AccessTokenClaims{}, domain.ErrAccessTokenInvalid
	}
	return claims, nil
}

type fakeUsers struct {
	application.UserRepo
	byID map[uuid.UUID]domain.User
	err  error
}

func (r fakeUsers) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	if r.err != nil {
		return domain.User{}, r.err
	}
	u, ok := r.byID[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

type membershipKey struct{ merchantID, userID uuid.UUID }

type fakeMemberships struct {
	application.MembershipRepo
	byKey map[membershipKey]domain.Membership
}

func (r fakeMemberships) Get(_ context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	m, ok := r.byKey[membershipKey{merchantID, userID}]
	if !ok {
		return domain.Membership{}, domain.ErrMembershipNotFound
	}
	return m, nil
}

type fakeStaff struct {
	application.PlatformStaffRepo
	byUser map[uuid.UUID]domain.PlatformStaff
}

func (r fakeStaff) GetByUserID(_ context.Context, userID uuid.UUID) (domain.PlatformStaff, error) {
	s, ok := r.byUser[userID]
	if !ok {
		return domain.PlatformStaff{}, domain.ErrPlatformStaffNotFound
	}
	return s, nil
}

type tokenAuthRig struct {
	verifier    fakeTokenVerifier
	users       fakeUsers
	memberships fakeMemberships
	staff       fakeStaff
	merchants   *fakeMerchantRepo
	authTime    time.Time
}

// newTokenAuthRig knows a developer of one merchant and a platform admin,
// each with a token of its own audience.
func newTokenAuthRig(t *testing.T) *tokenAuthRig {
	t.Helper()
	authTime := time.Date(2026, 11, 28, 11, 58, 0, 0, time.UTC)
	merchants := newFakeMerchantRepo()
	if err := merchants.Create(context.Background(), domain.Merchant{ID: fakeMerchantID, Document: "12345678000199", Status: domain.MerchantActive}); err != nil {
		t.Fatalf("seed merchant: %v", err)
	}
	return &tokenAuthRig{
		verifier: fakeTokenVerifier{claims: map[domain.Audience]map[string]application.AccessTokenClaims{
			domain.AudienceDashboard: {fakeDashboardToken: {UserID: fakeUserID, MerchantID: fakeMerchantID, AuthTime: authTime}},
			domain.AudiencePlatform:  {fakePlatformToken: {UserID: fakeStaffID, AuthTime: authTime}},
		}},
		users: fakeUsers{byID: map[uuid.UUID]domain.User{
			fakeUserID:  {ID: fakeUserID, Status: domain.UserActive},
			fakeStaffID: {ID: fakeStaffID, Status: domain.UserActive},
		}},
		memberships: fakeMemberships{byKey: map[membershipKey]domain.Membership{
			{fakeMerchantID, fakeUserID}: {
				MerchantID: fakeMerchantID, UserID: fakeUserID, Role: domain.RoleDeveloper, Status: domain.MembershipActive,
			},
		}},
		staff: fakeStaff{byUser: map[uuid.UUID]domain.PlatformStaff{
			fakeStaffID: {UserID: fakeStaffID, Role: domain.PlatformAdmin},
		}},
		merchants: merchants,
		authTime:  authTime,
	}
}

func (r *tokenAuthRig) useCase() *application.AuthenticateAccessTokenUseCase {
	return application.NewAuthenticateAccessTokenUseCase(r.verifier, r.users, r.memberships, r.staff, r.merchants)
}

func TestAuthenticateAccessToken_DashboardUser(t *testing.T) {
	t.Parallel()

	rig := newTokenAuthRig(t)
	out, err := rig.useCase().Execute(context.Background(), fakeDashboardToken)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	p := out.Principal
	if p.Type != domain.PrincipalUser || p.ID != fakeUserID || p.MerchantID != fakeMerchantID ||
		p.Audience != domain.AudienceDashboard || !p.AuthTime.Equal(rig.authTime) {
		t.Fatalf("principal = %+v", p)
	}
	if p.Role != domain.RoleDeveloper || !slices.Equal(p.Permissions, domain.RolePermissions(domain.RoleDeveloper)) {
		t.Fatalf("role = %q, permissions = %v; want the membership role", p.Role, p.Permissions)
	}
	if out.Merchant.ID != fakeMerchantID || out.User.ID != fakeUserID {
		t.Fatalf("merchant = %s, user = %s; want %s and %s", out.Merchant.ID, out.User.ID, fakeMerchantID, fakeUserID)
	}
}

// The role is read from the membership on every request, so a role change
// applies to a token issued before it (spec 08 guideline 2).
func TestAuthenticateAccessToken_RoleComesFromTheMembership(t *testing.T) {
	t.Parallel()

	rig := newTokenAuthRig(t)
	key := membershipKey{fakeMerchantID, fakeUserID}
	demoted := rig.memberships.byKey[key]
	demoted.Role = domain.RoleViewer
	rig.memberships.byKey[key] = demoted

	out, err := rig.useCase().Execute(context.Background(), fakeDashboardToken)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out.Principal.Role != domain.RoleViewer || out.Principal.Can(domain.PermPaymentsWrite) {
		t.Fatalf("principal kept the old role: %+v", out.Principal)
	}
}

func TestAuthenticateAccessToken_PlatformUser(t *testing.T) {
	t.Parallel()

	rig := newTokenAuthRig(t)
	out, err := rig.useCase().Execute(context.Background(), fakePlatformToken)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	p := out.Principal
	if p.Type != domain.PrincipalPlatformUser || p.ID != fakeStaffID || p.MerchantID != uuid.Nil ||
		p.Audience != domain.AudiencePlatform || p.PlatformRole != domain.PlatformAdmin {
		t.Fatalf("principal = %+v", p)
	}
	if out.Merchant.ID != uuid.Nil || out.User.ID != fakeStaffID {
		t.Fatalf("platform principal got merchant %s and user %s", out.Merchant.ID, out.User.ID)
	}
}

func TestAuthenticateAccessToken_Rejects(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		token  string
		change func(*tokenAuthRig)
	}{
		"unknown token": {fakeUnknownToken, func(*tokenAuthRig) {}},
		"user not found": {fakeDashboardToken, func(r *tokenAuthRig) {
			delete(r.users.byID, fakeUserID)
		}},
		"user disabled": {fakeDashboardToken, func(r *tokenAuthRig) {
			r.users.byID[fakeUserID] = domain.User{ID: fakeUserID, Status: domain.UserDisabled}
		}},
		"no membership in the merchant": {fakeDashboardToken, func(r *tokenAuthRig) {
			delete(r.memberships.byKey, membershipKey{fakeMerchantID, fakeUserID})
		}},
		"membership removed": {fakeDashboardToken, func(r *tokenAuthRig) {
			key := membershipKey{fakeMerchantID, fakeUserID}
			removed := r.memberships.byKey[key]
			removed.Status = domain.MembershipRemoved
			r.memberships.byKey[key] = removed
		}},
		"merchant not found": {fakeDashboardToken, func(r *tokenAuthRig) {
			r.merchants = newFakeMerchantRepo()
		}},
		"platform user disabled": {fakePlatformToken, func(r *tokenAuthRig) {
			r.users.byID[fakeStaffID] = domain.User{ID: fakeStaffID, Status: domain.UserDisabled}
		}},
		"platform user is no longer staff": {fakePlatformToken, func(r *tokenAuthRig) {
			delete(r.staff.byUser, fakeStaffID)
		}},
		// A member of a merchant holding a platform token is not staff, and a
		// staff user holding a dashboard token is not a member.
		"merchant user with a platform token": {fakePlatformToken, func(r *tokenAuthRig) {
			r.verifier.claims[domain.AudiencePlatform][fakePlatformToken] = application.AccessTokenClaims{UserID: fakeUserID, AuthTime: r.authTime}
		}},
		"staff user with a dashboard token": {fakeDashboardToken, func(r *tokenAuthRig) {
			r.verifier.claims[domain.AudienceDashboard][fakeDashboardToken] = application.AccessTokenClaims{
				UserID: fakeStaffID, MerchantID: fakeMerchantID, AuthTime: r.authTime,
			}
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newTokenAuthRig(t)
			tc.change(rig)
			_, err := rig.useCase().Execute(context.Background(), tc.token)
			if !errors.Is(err, domain.ErrAccessTokenInvalid) {
				t.Fatalf("err = %v, want ErrAccessTokenInvalid", err)
			}
		})
	}
}

// A repository or verifier failure is not an invalid token: the caller
// answers 500, not 401.
func TestAuthenticateAccessToken_FailuresAreNotInvalidTokens(t *testing.T) {
	t.Parallel()

	cases := map[string]func(*tokenAuthRig){
		"user repository down": func(r *tokenAuthRig) { r.users.err = errRepoDown },
		"verifier down":        func(r *tokenAuthRig) { r.verifier.err = errRepoDown },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newTokenAuthRig(t)
			change(rig)
			_, err := rig.useCase().Execute(context.Background(), fakeDashboardToken)
			if !errors.Is(err, errRepoDown) || errors.Is(err, domain.ErrAccessTokenInvalid) {
				t.Fatalf("err = %v, want the failure and not ErrAccessTokenInvalid", err)
			}
		})
	}
}
