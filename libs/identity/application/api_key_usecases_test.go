package application_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Fake values shared by the API key use-case tests. None is a real credential.
const (
	apiKeyTestMerchantADoc   = "11111111000191"
	apiKeyTestMerchantBDoc   = "22222222000192"
	apiKeyTestMerchantAName  = "Merchant Alpha LTDA"
	apiKeyTestMerchantBName  = "Merchant Beta LTDA"
	apiKeyTestMerchantAEmail = "alpha@example.com"
	apiKeyTestMerchantBEmail = "beta@example.com"
	apiKeyTestUnknownKind    = domain.APIKeyKind("admin")
	apiKeyTestRawPrefix      = "prefix1"
	apiKeyTestRawSecret      = "secret1"
)

// spyHasher wraps fakeHasher and counts Hash calls so tests can assert that
// publishable keys never hash any secret material.
type spyHasher struct {
	fakeHasher
	hashCalls int
	lastInput string
}

func (s *spyHasher) Hash(secret string) (string, error) {
	s.hashCalls++
	s.lastInput = secret
	return s.fakeHasher.Hash(secret)
}

// spyAPIKeyRepo wraps fakeAPIKeyRepo to observe GetByID and Revoke calls.
type spyAPIKeyRepo struct {
	*fakeAPIKeyRepo
	getByIDCalls int
	revokeCalls  int
}

func (r *spyAPIKeyRepo) GetByID(ctx context.Context, merchantID, id uuid.UUID) (domain.APIKey, error) {
	r.getByIDCalls++
	return r.fakeAPIKeyRepo.GetByID(ctx, merchantID, id)
}

func (r *spyAPIKeyRepo) Revoke(ctx context.Context, merchantID, id uuid.UUID, at time.Time) (domain.APIKey, error) {
	r.revokeCalls++
	return r.fakeAPIKeyRepo.Revoke(ctx, merchantID, id, at)
}

// mismatchedOwnerKeyRepo simulates a buggy repository that ignores merchantID
// in GetByID so tests can prove RevokeAPIKeyUseCase fails closed.
type mismatchedOwnerKeyRepo struct {
	application.APIKeyRepo
	returned    domain.APIKey
	revokeCalls int
}

func (r *mismatchedOwnerKeyRepo) GetByID(context.Context, uuid.UUID, uuid.UUID) (domain.APIKey, error) {
	return r.returned, nil
}

func (r *mismatchedOwnerKeyRepo) Revoke(context.Context, uuid.UUID, uuid.UUID, time.Time) (domain.APIKey, error) {
	r.revokeCalls++
	return domain.APIKey{}, errors.New("unexpected revoke call")
}

// emptyHasher simulates a broken Hasher that returns an empty hash without
// error, so tests can prove IssueAPIKeyUseCase checks the kind/hash invariant
// before persisting.
type emptyHasher struct{ fakeHasher }

func (emptyHasher) Hash(string) (string, error) { return "", nil }

// mutableClock lets a test advance time between calls.
type mutableClock struct{ now time.Time }

func (c *mutableClock) Now() time.Time { return c.now }

func seedTwoMerchants(t *testing.T, h *harness) (domain.Merchant, domain.Merchant) {
	t.Helper()
	ctx := context.Background()
	createUC := application.NewCreateMerchantUseCase(h.merchants, h.clock, h.ids)
	merchantA, err := createUC.Execute(ctx, application.CreateMerchantInput{
		LegalName:    apiKeyTestMerchantAName,
		Document:     apiKeyTestMerchantADoc,
		ContactEmail: apiKeyTestMerchantAEmail,
		Active:       true,
	})
	if err != nil {
		t.Fatalf("create merchant A: %v", err)
	}
	merchantB, err := createUC.Execute(ctx, application.CreateMerchantInput{
		LegalName:    apiKeyTestMerchantBName,
		Document:     apiKeyTestMerchantBDoc,
		ContactEmail: apiKeyTestMerchantBEmail,
		Active:       true,
	})
	if err != nil {
		t.Fatalf("create merchant B: %v", err)
	}
	return merchantA, merchantB
}

func TestFakeAPIKeyRepo_GetByID_ScopedToMerchant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	merchantA, merchantB := seedTwoMerchants(t, h)
	issueUC := issueKeyNewUseCase(t, h.merchants, h.keys, h.hasher, h.secrets, h.clock, h.ids)

	keyA, err := issueUC.Execute(ctx, application.IssueAPIKeyInput{
		MerchantID: merchantA.ID,
		Kind:       domain.APIKeySecret,
		Name:       domain.LegacyAPIKeyName,
		Actor:      issueKeyTestActor,
	})
	if err != nil {
		t.Fatalf("issue key A: %v", err)
	}
	keyB, err := issueUC.Execute(ctx, application.IssueAPIKeyInput{
		MerchantID: merchantB.ID,
		Kind:       domain.APIKeySecret,
		Name:       domain.LegacyAPIKeyName,
		Actor:      issueKeyTestActor,
	})
	if err != nil {
		t.Fatalf("issue key B: %v", err)
	}

	got, err := h.keys.GetByID(ctx, merchantA.ID, keyA.APIKey.ID)
	if err != nil {
		t.Fatalf("GetByID hit: %v", err)
	}
	if got.ID != keyA.APIKey.ID || got.MerchantID != merchantA.ID {
		t.Fatalf("GetByID hit = %+v, want key A", got)
	}

	for name, lookup := range map[string]struct {
		merchantID uuid.UUID
		keyID      uuid.UUID
	}{
		"missing id":            {merchantA.ID, uuid.New()},
		"key of B read under A": {merchantA.ID, keyB.APIKey.ID},
		"key of A read under B": {merchantB.ID, keyA.APIKey.ID},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := h.keys.GetByID(ctx, lookup.merchantID, lookup.keyID); !errors.Is(err, domain.ErrAPIKeyNotFound) {
				t.Fatalf("GetByID err = %v, want ErrAPIKeyNotFound", err)
			}
		})
	}

	// Revoke is also scoped by merchant: another merchant's id returns
	// ErrAPIKeyNotFound and leaves the key active.
	if _, err := h.keys.Revoke(ctx, merchantA.ID, keyB.APIKey.ID, h.clock.t.Add(time.Minute)); !errors.Is(err, domain.ErrAPIKeyNotFound) {
		t.Fatalf("cross-merchant Revoke err = %v, want ErrAPIKeyNotFound", err)
	}
	stillB, err := h.keys.GetByID(ctx, merchantB.ID, keyB.APIKey.ID)
	if err != nil || stillB.Status != domain.APIKeyActive {
		t.Fatalf("key B after cross-merchant Revoke = %+v, err=%v; want active", stillB, err)
	}

	// GetByPrefix stays pre-merchant so authentication can look up any key.
	byPrefix, err := h.keys.GetByPrefix(ctx, keyB.APIKey.Prefix)
	if err != nil {
		t.Fatalf("GetByPrefix: %v", err)
	}
	if byPrefix.ID != keyB.APIKey.ID || byPrefix.MerchantID != merchantB.ID {
		t.Fatalf("GetByPrefix = %+v, want key B", byPrefix)
	}
}

func TestIssueAPIKey_PublishablePersistsNoHashOrSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	merchantA, _ := seedTwoMerchants(t, h)
	spy := &spyHasher{}
	issueUC := issueKeyNewUseCase(t, h.merchants, h.keys, spy, h.secrets, h.clock, h.ids)

	out, err := issueUC.Execute(ctx, application.IssueAPIKeyInput{
		MerchantID: merchantA.ID,
		Kind:       domain.APIKeyPublishable,
		Name:       domain.LegacyAPIKeyName,
		Actor:      issueKeyTestActor,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if spy.hashCalls != 0 {
		t.Fatalf("hasher.Hash called %d times for a publishable key, want 0", spy.hashCalls)
	}
	if out.APIKey.Kind != domain.APIKeyPublishable {
		t.Errorf("kind = %q, want %q", out.APIKey.Kind, domain.APIKeyPublishable)
	}
	if out.APIKey.Hash != "" {
		t.Errorf("hash = %q, want empty (stored as NULL)", out.APIKey.Hash)
	}
	if len(out.APIKey.Scopes) != 0 {
		t.Errorf("scopes = %v, want empty for publishable key", out.APIKey.Scopes)
	}
	wantToken := domain.PublishableTokenScheme + "_" + apiKeyTestRawPrefix
	if out.Token != wantToken {
		t.Fatalf("token = %q, want %q", out.Token, wantToken)
	}
	if strings.Contains(out.Token, ".") || strings.Contains(out.Token, apiKeyTestRawSecret) {
		t.Fatalf("publishable token leaked secret material: %q", out.Token)
	}
	parsed, err := domain.ParseToken(out.Token)
	if err != nil {
		t.Fatalf("ParseToken: %v", err)
	}
	if parsed.Kind != domain.APIKeyPublishable || parsed.Prefix != out.APIKey.Prefix || parsed.Secret != "" {
		t.Fatalf("parsed token = %+v, want publishable with empty secret", parsed)
	}

	stored, err := h.keys.GetByID(ctx, merchantA.ID, out.APIKey.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if stored.Hash != "" || stored.Kind != domain.APIKeyPublishable {
		t.Fatalf("stored key = %+v, want publishable with empty hash", stored)
	}

	authUC := application.NewAuthenticateAPIKeyUseCase(h.keys, h.merchants, spy, h.clock)
	authOut, err := authUC.Execute(ctx, out.Token)
	if err != nil {
		t.Fatalf("authenticate publishable key: %v", err)
	}
	if !slices.Equal(authOut.Principal.Permissions, domain.PublishableKeyPermissions()) {
		t.Fatalf("permissions = %v, want %v", authOut.Principal.Permissions, domain.PublishableKeyPermissions())
	}
}

func TestIssueAPIKey_SecretAndRestrictedHashSecret(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		inputKind domain.APIKeyKind
		wantKind  domain.APIKeyKind
		scheme    string
		scopes    []string
		wantPerms []domain.Permission
	}{
		"explicit secret": {
			inputKind: domain.APIKeySecret,
			wantKind:  domain.APIKeySecret,
			scheme:    domain.TokenScheme,
			wantPerms: domain.SecretKeyPermissions(),
		},
		"restricted": {
			inputKind: domain.APIKeyRestricted,
			wantKind:  domain.APIKeyRestricted,
			scheme:    domain.RestrictedTokenScheme,
			scopes:    []string{string(domain.PermPaymentsRead)},
			wantPerms: []domain.Permission{domain.PermPaymentsRead},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			h := newHarness(t)
			merchantA, _ := seedTwoMerchants(t, h)
			spy := &spyHasher{}
			issueUC := issueKeyNewUseCase(t, h.merchants, h.keys, spy, h.secrets, h.clock, h.ids)

			inputScopes := slices.Clone(tc.scopes)
			out, err := issueUC.Execute(ctx, application.IssueAPIKeyInput{
				MerchantID: merchantA.ID,
				Kind:       tc.inputKind,
				Name:       domain.LegacyAPIKeyName,
				Scopes:     inputScopes,
				Actor:      issueKeyTestActor,
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if len(inputScopes) > 0 {
				inputScopes[0] = string(domain.PermPaymentsCapture)
			}

			if spy.hashCalls != 1 {
				t.Fatalf("hasher.Hash calls = %d, want 1", spy.hashCalls)
			}
			if out.APIKey.Kind != tc.wantKind {
				t.Errorf("kind = %q, want %q", out.APIKey.Kind, tc.wantKind)
			}
			if !strings.HasPrefix(out.Token, tc.scheme+"_") {
				t.Fatalf("token = %q, want prefix %q", out.Token, tc.scheme+"_")
			}
			parsed, err := domain.ParseToken(out.Token)
			if err != nil {
				t.Fatalf("ParseToken: %v", err)
			}
			if parsed.Kind != tc.wantKind || parsed.Prefix != out.APIKey.Prefix || parsed.Secret == "" {
				t.Fatalf("parsed token = %+v", parsed)
			}
			if out.APIKey.Hash == "" || out.APIKey.Hash == parsed.Secret {
				t.Fatalf("hash = %q, want hashed secret", out.APIKey.Hash)
			}
			if ok, err := spy.Verify(parsed.Secret, out.APIKey.Hash); err != nil || !ok {
				t.Fatalf("Verify = (%t, %v), want true", ok, err)
			}

			stored, err := h.keys.GetByID(ctx, merchantA.ID, out.APIKey.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if stored.Hash != out.APIKey.Hash {
				t.Fatalf("stored hash does not match issued hash")
			}
			if len(tc.scopes) > 0 && !slices.Equal(stored.Scopes, tc.scopes) {
				t.Fatalf("stored scopes = %v, want %v", stored.Scopes, tc.scopes)
			}

			authUC := application.NewAuthenticateAPIKeyUseCase(h.keys, h.merchants, spy, h.clock)
			authOut, err := authUC.Execute(ctx, out.Token)
			if err != nil {
				t.Fatalf("authenticate key: %v", err)
			}
			if !slices.Equal(authOut.Principal.Permissions, tc.wantPerms) {
				t.Fatalf("permissions = %v, want %v", authOut.Principal.Permissions, tc.wantPerms)
			}
		})
	}
}

func TestIssueAPIKey_RejectsInvalidKindOrScopes(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		kind   domain.APIKeyKind
		scopes []string
	}{
		"empty kind":              {kind: ""},
		"unknown kind":            {kind: apiKeyTestUnknownKind},
		"secret with scopes":      {kind: domain.APIKeySecret, scopes: []string{string(domain.PermPaymentsRead)}},
		"publishable with scopes": {kind: domain.APIKeyPublishable, scopes: []string{string(domain.PermPaymentsWrite)}},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			h := newHarness(t)
			merchantA, _ := seedTwoMerchants(t, h)
			spy := &spyHasher{}
			issueUC := issueKeyNewUseCase(t, h.merchants, h.keys, spy, h.secrets, h.clock, h.ids)

			_, err := issueUC.Execute(ctx, application.IssueAPIKeyInput{
				MerchantID: merchantA.ID,
				Kind:       tc.kind,
				Name:       domain.LegacyAPIKeyName,
				Scopes:     tc.scopes,
				Actor:      issueKeyTestActor,
			})
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
			if spy.hashCalls != 0 {
				t.Fatalf("hasher.Hash called %d times on invalid input, want 0", spy.hashCalls)
			}
		})
	}
}

func TestIssueAPIKey_RejectsEmptyHashForSecretAndRestricted(t *testing.T) {
	t.Parallel()

	for _, kind := range []domain.APIKeyKind{domain.APIKeySecret, domain.APIKeyRestricted} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			h := newHarness(t)
			merchantA, _ := seedTwoMerchants(t, h)
			issueUC := issueKeyNewUseCase(t, h.merchants, h.keys, emptyHasher{}, h.secrets, h.clock, h.ids)

			var scopes []string
			if kind == domain.APIKeyRestricted {
				scopes = []string{string(domain.PermPaymentsRead)}
			}
			_, err := issueUC.Execute(ctx, application.IssueAPIKeyInput{
				MerchantID: merchantA.ID,
				Kind:       kind,
				Name:       domain.LegacyAPIKeyName,
				Scopes:     scopes,
				Actor:      issueKeyTestActor,
			})
			if !errors.Is(err, domain.ErrAPIKeyInvalid) {
				t.Fatalf("err = %v, want ErrAPIKeyInvalid", err)
			}
			if _, lookupErr := h.keys.GetByPrefix(ctx, apiKeyTestRawPrefix); !errors.Is(lookupErr, domain.ErrAPIKeyNotFound) {
				t.Fatalf("key was persisted despite empty hash: err = %v", lookupErr)
			}
		})
	}
}

func TestRevokeAPIKey_ScopedToMerchant(t *testing.T) {
	t.Parallel()

	t.Run("revokes own key for every kind", func(t *testing.T) {
		t.Parallel()
		for _, kind := range []domain.APIKeyKind{domain.APIKeySecret, domain.APIKeyRestricted, domain.APIKeyPublishable} {
			t.Run(string(kind), func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				h := newHarness(t)
				merchantA, _ := seedTwoMerchants(t, h)
				keys := &spyAPIKeyRepo{fakeAPIKeyRepo: h.keys}
				issueUC := issueKeyNewUseCase(t, h.merchants, keys, h.hasher, h.secrets, h.clock, h.ids)

				var scopes []string
				if kind == domain.APIKeyRestricted {
					scopes = []string{string(domain.PermPaymentsRead)}
				}
				out, err := issueUC.Execute(ctx, application.IssueAPIKeyInput{
					MerchantID: merchantA.ID,
					Kind:       kind,
					Name:       domain.LegacyAPIKeyName,
					Scopes:     scopes,
					Actor:      issueKeyTestActor,
				})
				if err != nil {
					t.Fatalf("issue: %v", err)
				}

				clock := &mutableClock{now: h.clock.t.Add(time.Minute)}
				revokeUC := rollKeyRevokeOver(keys, clock)
				revoked, err := revokeUC.Execute(ctx, rollKeyRevokeInput(merchantA.ID, out.APIKey.ID))
				if err != nil {
					t.Fatalf("revoke: %v", err)
				}
				if keys.getByIDCalls != 1 || keys.revokeCalls != 1 {
					t.Fatalf("calls: GetByID=%d Revoke=%d, want 1 and 1", keys.getByIDCalls, keys.revokeCalls)
				}
				if revoked.Status != domain.APIKeyRevoked || revoked.RevokedAt == nil || !revoked.RevokedAt.Equal(clock.now) {
					t.Fatalf("revoked = %+v, want revoked at %v", revoked, clock.now)
				}

				// Revoking an already-revoked key is idempotent and keeps its first RevokedAt.
				firstRevokedAt := clock.now
				clock.now = firstRevokedAt.Add(time.Hour)
				again, err := revokeUC.Execute(ctx, rollKeyRevokeInput(merchantA.ID, out.APIKey.ID))
				if err != nil {
					t.Fatalf("second revoke: %v", err)
				}
				if keys.revokeCalls != 1 {
					t.Fatalf("Revoke called %d times on idempotent repeat, want 1", keys.revokeCalls)
				}
				if again.RevokedAt == nil || !again.RevokedAt.Equal(firstRevokedAt) {
					t.Fatalf("second revoke RevokedAt = %v, want %v", again.RevokedAt, firstRevokedAt)
				}

				authUC := application.NewAuthenticateAPIKeyUseCase(keys, h.merchants, h.hasher, clock)
				if _, err := authUC.Execute(ctx, out.Token); !errors.Is(err, domain.ErrAPIKeyRevoked) {
					t.Fatalf("auth after revoke err = %v, want ErrAPIKeyRevoked", err)
				}
			})
		}
	})

	t.Run("missing id and another merchant id both return ErrAPIKeyNotFound without revoking", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		h := newHarness(t)
		merchantA, merchantB := seedTwoMerchants(t, h)
		keys := &spyAPIKeyRepo{fakeAPIKeyRepo: h.keys}
		issueUC := issueKeyNewUseCase(t, h.merchants, keys, h.hasher, h.secrets, h.clock, h.ids)

		keyB, err := issueUC.Execute(ctx, application.IssueAPIKeyInput{
			MerchantID: merchantB.ID,
			Kind:       domain.APIKeySecret,
			Name:       domain.LegacyAPIKeyName,
			Actor:      issueKeyTestActor,
		})
		if err != nil {
			t.Fatalf("issue key B: %v", err)
		}

		revokeUC := rollKeyRevokeOver(keys, h.clock)
		for name, id := range map[string]uuid.UUID{
			"missing id":       uuid.New(),
			"other merchant's": keyB.APIKey.ID,
		} {
			if _, err := revokeUC.Execute(ctx, rollKeyRevokeInput(merchantA.ID, id)); !errors.Is(err, domain.ErrAPIKeyNotFound) {
				t.Fatalf("%s: err = %v, want ErrAPIKeyNotFound", name, err)
			}
		}
		if keys.revokeCalls != 0 {
			t.Fatalf("Repo.Revoke called %d times, want 0", keys.revokeCalls)
		}

		// Merchant B's key stays active and still authenticates.
		authUC := application.NewAuthenticateAPIKeyUseCase(keys, h.merchants, h.hasher, h.clock)
		if _, err := authUC.Execute(ctx, keyB.Token); err != nil {
			t.Fatalf("merchant B key stopped working: %v", err)
		}
	})

	t.Run("fails closed if repository returns another merchant's key", func(t *testing.T) {
		t.Parallel()
		merchantA, merchantB, keyID := uuid.New(), uuid.New(), uuid.New()
		repo := &mismatchedOwnerKeyRepo{
			returned: domain.APIKey{ID: keyID, MerchantID: merchantB, Status: domain.APIKeyActive},
		}
		revokeUC := rollKeyRevokeOver(repo, fixedClock{t: time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)})
		if _, err := revokeUC.Execute(context.Background(), rollKeyRevokeInput(merchantA, keyID)); !errors.Is(err, domain.ErrAPIKeyNotFound) {
			t.Fatalf("err = %v, want ErrAPIKeyNotFound", err)
		}
		if repo.revokeCalls != 0 {
			t.Fatalf("Repo.Revoke called %d times, want 0", repo.revokeCalls)
		}
	})
}
