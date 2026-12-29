package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Named fake fixtures and codes for the API key HTTP handler tests. None is a
// real credential, key, token or hash.
const (
	keyRouteSecretPrefix      = "keysecprefix0001" // gitleaks:allow fixture: not a real API key
	keyRouteRestrictedPrefix  = "keyrstprefix0001" // gitleaks:allow fixture: not a real API key
	keyRoutePublishablePrefix = "keypubprefix0001" // gitleaks:allow fixture: not a real API key
	keyRouteForeignPrefix     = "keyforprefix0001" // gitleaks:allow fixture: not a real API key
	keyRouteSeededSecret      = "fixture-seeded-key-material"
	keyRouteIssuedPrefix      = "keynewprefix"
	keyRouteIssuedSecret      = "fixture-issued-key-material-"

	keyRouteName        = "checkout backend"
	keyRouteForeignName = "foreign backend"

	keyRouteDocActive    = "60000000000001"
	keyRouteDocForeign   = "60000000000002"
	keyRouteDocPending   = "60000000000003"
	keyRouteDocSuspended = "60000000000004"

	keyRouteListPath = "/v1/api-keys"

	keyRouteCodeValidationError   = "validation_error"
	keyRouteCodeMissingCreds      = "missing_credentials"
	keyRouteCodeInsufficientScope = "insufficient_scope"
	keyRouteCodeWrongAudience     = "wrong_audience"
	keyRouteCodeMerchantNotActive = "merchant_not_active"
	keyRouteCodeReauthentication  = "reauthentication_required"
	keyRouteCodeNotFound          = "not_found"
	keyRouteCodeInvalidTransition = "invalid_status_transition"
	keyRouteCodeInternal          = "internal"

	keyRouteNoStore      = "no-store"
	keyRouteMaxBodyBytes = 4 << 10
	keyRouteCreateSecret = `{"kind":"secret","name":"` + keyRouteName + `"}`
)

var (
	keyRouteNow          = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	errKeyRouteStoreDown = errors.New("api key store unavailable")
)

func keyRouteRollPath(id uuid.UUID) string { return keyRouteListPath + "/" + id.String() + "/roll" }

func keyRouteRevokePath(id uuid.UUID) string { return keyRouteListPath + "/" + id.String() + "/revoke" }

// ---------- keyRoute-prefixed fakes ----------

// keyRouteStore adds the listing and the transactions of the API key use cases
// to fakeAPIKeyRepo, which also authenticates the keys. A failed transaction
// restores the keys, as a rollback does.
type keyRouteStore struct {
	*fakeAPIKeyRepo
	merchants *fakeMerchantRepo

	listErr   error
	createErr error
	revokeErr error
}

func (s *keyRouteStore) snapshot() map[uuid.UUID]domain.APIKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.byID)
}

func (s *keyRouteStore) inTx(fn func() error) error {
	before := s.snapshot()
	if err := fn(); err != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.byID = before
		return err
	}
	return nil
}

func (s *keyRouteStore) Create(ctx context.Context, k domain.APIKey) error {
	if s.createErr != nil {
		return s.createErr
	}
	return s.fakeAPIKeyRepo.Create(ctx, k)
}

func (s *keyRouteStore) Revoke(ctx context.Context, merchantID, id uuid.UUID, at time.Time) (domain.APIKey, error) {
	if s.revokeErr != nil {
		return domain.APIKey{}, s.revokeErr
	}
	return s.fakeAPIKeyRepo.Revoke(ctx, merchantID, id, at)
}

func (s *keyRouteStore) LockByID(ctx context.Context, merchantID, id uuid.UUID) (domain.APIKey, error) {
	return s.GetByID(ctx, merchantID, id)
}

func (s *keyRouteStore) SaveExpiry(_ context.Context, merchantID, id uuid.UUID, expiresAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.byID[id]
	if !ok || k.MerchantID != merchantID {
		return domain.ErrAPIKeyNotFound
	}
	k.ExpiresAt = &expiresAt
	s.byID[id] = k
	return nil
}

func (s *keyRouteStore) ListByMerchant(_ context.Context, merchantID uuid.UUID) ([]domain.APIKey, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	var out []domain.APIKey
	for _, k := range s.snapshot() {
		if k.MerchantID == merchantID {
			out = append(out, k)
		}
	}
	slices.SortFunc(out, func(a, b domain.APIKey) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out, nil
}

func (s *keyRouteStore) InIssueAPIKeyTx(ctx context.Context, fn func(context.Context, application.IssueAPIKeyTx) error) error {
	return s.inTx(func() error {
		return fn(ctx, application.IssueAPIKeyTx{Merchants: s.merchants, Keys: s})
	})
}

func (s *keyRouteStore) InAPIKeyLifecycleTx(ctx context.Context, fn func(context.Context, application.APIKeyLifecycleTx) error) error {
	return s.inTx(func() error {
		return fn(ctx, application.APIKeyLifecycleTx{Keys: s})
	})
}

// keyRouteSecrets issues recognizable key material, so a leak test can search
// for it.
type keyRouteSecrets struct {
	mu sync.Mutex
	n  int
}

func (g *keyRouteSecrets) NewToken() (string, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	return fmt.Sprintf("%s%04d", keyRouteIssuedPrefix, g.n), fmt.Sprintf("%s%04d", keyRouteIssuedSecret, g.n), nil
}

type keyRouteWorld struct {
	router    http.Handler
	store     *keyRouteStore
	people    *invRouteStore
	merchantA uuid.UUID
	merchantB uuid.UUID
	pendingID uuid.UUID
	ownerID   uuid.UUID
	tokens    map[string]string
	// Keys seeded for merchant A (secret, restricted, publishable) and for
	// merchant B (foreign).
	secret, restricted, publishable, foreign domain.APIKey
}

func newKeyRouteWorld(t *testing.T) *keyRouteWorld {
	t.Helper()

	merchants := newFakeMerchantRepo()
	w := &keyRouteWorld{
		store:     &keyRouteStore{fakeAPIKeyRepo: newFakeAPIKeyRepo(), merchants: merchants},
		people:    invRouteNewStore(),
		merchantA: uuid.New(),
		merchantB: uuid.New(),
		pendingID: uuid.New(),
		tokens:    map[string]string{},
	}
	suspendedID := uuid.New()
	for _, m := range []domain.Merchant{
		{ID: w.merchantA, Document: keyRouteDocActive, Status: domain.MerchantActive},
		{ID: w.merchantB, Document: keyRouteDocForeign, Status: domain.MerchantActive},
		{ID: w.pendingID, Document: keyRouteDocPending, Status: domain.MerchantPending},
		{ID: suspendedID, Document: keyRouteDocSuspended, Status: domain.MerchantSuspended},
	} {
		if err := merchants.Create(context.Background(), m); err != nil {
			t.Fatalf("seed merchant: %v", err)
		}
	}

	w.secret = w.seedKey(t, w.merchantA, domain.APIKeySecret, keyRouteSecretPrefix, keyRouteName, 3*time.Hour)
	w.restricted = w.seedKey(t, w.merchantA, domain.APIKeyRestricted, keyRouteRestrictedPrefix, "reports", 2*time.Hour)
	w.publishable = w.seedKey(t, w.merchantA, domain.APIKeyPublishable, keyRoutePublishablePrefix, "browser", time.Hour)
	w.foreign = w.seedKey(t, w.merchantB, domain.APIKeySecret, keyRouteForeignPrefix, keyRouteForeignName, time.Hour)
	w.tokens["secret_key"] = domain.FormatToken(keyRouteSecretPrefix, keyRouteSeededSecret)
	w.tokens["restricted_key"] = domain.RestrictedTokenScheme + "_" + keyRouteRestrictedPrefix + "." + keyRouteSeededSecret
	w.tokens["publishable_key"] = domain.PublishableTokenScheme + "_" + keyRoutePublishablePrefix

	verifier := invRouteVerifier{domain.AudienceDashboard: {}, domain.AudiencePlatform: {}}
	addUser := func(label string, merchantID uuid.UUID, role domain.Role) uuid.UUID {
		id := uuid.New()
		w.people.users[id] = domain.User{ID: id, Status: domain.UserActive}
		w.people.memberships[invRouteMemberKey{merchantID, id}] = domain.Membership{
			MerchantID: merchantID, UserID: id, Role: role, Status: domain.MembershipActive, CreatedAt: keyRouteNow.Add(-time.Hour),
		}
		for suffix, authTime := range map[string]time.Time{"": keyRouteNow, "_stale": keyRouteNow.Add(-10 * time.Minute)} {
			token := "jwt-key-" + label + suffix
			verifier[domain.AudienceDashboard][token] = application.AccessTokenClaims{
				UserID: id, MerchantID: merchantID, SessionID: "sid-" + label, AuthTime: authTime,
			}
			w.tokens[label+suffix] = token
		}
		return id
	}
	w.ownerID = addUser("owner", w.merchantA, domain.RoleOwner)
	addUser("admin", w.merchantA, domain.RoleAdmin)
	addUser("developer", w.merchantA, domain.RoleDeveloper)
	addUser("viewer", w.merchantA, domain.RoleViewer)
	addUser("pending_owner", w.pendingID, domain.RoleOwner)
	addUser("suspended_owner", suspendedID, domain.RoleOwner)

	staffID := uuid.New()
	w.people.users[staffID] = domain.User{ID: staffID, Status: domain.UserActive}
	staff := invRouteStaffRepo{byUser: map[uuid.UUID]domain.PlatformStaff{
		staffID: {UserID: staffID, Role: domain.PlatformAdmin},
	}}
	w.tokens["platform"] = "jwt-key-platform"
	verifier[domain.AudiencePlatform][w.tokens["platform"]] = application.AccessTokenClaims{
		UserID: staffID, SessionID: "sid-platform", AuthTime: keyRouteNow,
	}

	clock, ids, secrets := fixedClock{t: keyRouteNow}, application.UUIDGen{}, &keyRouteSecrets{}
	audit := invRouteAuditLog{s: w.people}
	create, err := application.NewIssueAPIKeyUseCase(application.IssueAPIKeyDeps{
		Tx: w.store, Audit: audit, Hasher: fakeHasher{}, Secrets: secrets, Clock: clock, IDs: ids,
	})
	if err != nil {
		t.Fatalf("NewIssueAPIKeyUseCase: %v", err)
	}
	auth := httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(w.store, merchants, fakeHasher{}, clock),
		application.NewAuthenticateAccessTokenUseCase(verifier, w.people, invRouteMembershipRepo{s: w.people}, staff, merchants),
		clock,
	)
	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess: auth.RequireAccess,
		ListAPIKeys:   application.NewListAPIKeysUseCase(w.store, clock),
		CreateAPIKey:  create,
		RollAPIKey: application.NewRollAPIKeyUseCase(application.RollAPIKeyDeps{
			Keys: w.store, Transactor: w.store, Audit: audit, Hasher: fakeHasher{}, Secrets: secrets, IDs: ids, Clock: clock,
		}),
		RevokeAPIKey: application.NewRevokeAPIKeyUseCase(application.RevokeAPIKeyDeps{
			Transactor: w.store, Audit: audit, IDs: ids, Clock: clock,
		}),
		Clock: clock,
	})
	w.router = r
	return w
}

// seedKey stores an active key created age before keyRouteNow.
func (w *keyRouteWorld) seedKey(t *testing.T, merchantID uuid.UUID, kind domain.APIKeyKind, prefix, name string, age time.Duration) domain.APIKey {
	t.Helper()
	k := domain.APIKey{
		ID: uuid.New(), MerchantID: merchantID, Kind: kind, Name: name, Prefix: prefix,
		Status: domain.APIKeyActive, Scopes: []string{}, CreatedAt: keyRouteNow.Add(-age),
	}
	if kind != domain.APIKeyPublishable {
		k.Hash, _ = fakeHasher{}.Hash(keyRouteSeededSecret)
	}
	if kind == domain.APIKeyRestricted {
		k.Scopes = []string{string(domain.PermPaymentsRead)}
	}
	if err := w.store.Create(context.Background(), k); err != nil {
		t.Fatalf("seed api key: %v", err)
	}
	return k
}

// update rewrites a stored key, for the states no route can produce directly.
func (w *keyRouteWorld) update(id uuid.UUID, change func(*domain.APIKey)) {
	w.store.mu.Lock()
	defer w.store.mu.Unlock()
	k := w.store.byID[id]
	change(&k)
	w.store.byID[id] = k
}

func (w *keyRouteWorld) do(method, path, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func keyRouteDecode[T any](t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) T {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, wantStatus, rec.Body)
	}
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body)
	}
	return out
}

// assertUnchanged fails when a refused request wrote a key or an audit event.
func (w *keyRouteWorld) assertUnchanged(t *testing.T, before map[uuid.UUID]domain.APIKey) {
	t.Helper()
	if after := w.store.snapshot(); !reflect.DeepEqual(after, before) {
		t.Fatalf("api keys changed:\nbefore %+v\nafter  %+v", before, after)
	}
	if len(w.people.audits) != 0 {
		t.Fatalf("audits = %+v, want none", w.people.audits)
	}
}

// ---------- declarations and access ----------

func TestAPIKeyRoutes_Declarations(t *testing.T) {
	t.Parallel()

	exported := httpapi.Routes()
	cases := []struct {
		spec    httproute.RouteSpec
		method  string
		pattern string
		stepUp  bool
	}{
		{httpapi.RouteListAPIKeys, http.MethodGet, "/v1/api-keys", false},
		{httpapi.RouteCreateAPIKey, http.MethodPost, "/v1/api-keys", true},
		{httpapi.RouteRollAPIKey, http.MethodPost, "/v1/api-keys/{id}/roll", true},
		{httpapi.RouteRevokeAPIKey, http.MethodPost, "/v1/api-keys/{id}/revoke", false},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.pattern, func(t *testing.T) {
			t.Parallel()
			want := httproute.RouteSpec{
				Method:               tc.method,
				Pattern:              tc.pattern,
				TenantScope:          httproute.ScopeTenant,
				Access:               httproute.Merchant("api_keys.manage"),
				AllowPendingMerchant: true,
				RequireStepUp:        tc.stepUp,
			}
			if tc.spec != want {
				t.Fatalf("spec = %+v, want %+v", tc.spec, want)
			}
			if !slices.Contains(exported, tc.spec) {
				t.Fatalf("%s is not exported in httpapi.Routes()", tc.spec.Key())
			}
		})
	}
}

func TestAPIKeyRoutes_AccessControl(t *testing.T) {
	t.Parallel()

	type outcome struct {
		status int
		code   string
	}
	denied := func(code string) outcome { return outcome{http.StatusForbidden, code} }
	routes := []struct {
		name   string
		method string
		path   func(w *keyRouteWorld) string
		body   string
		okCode int
		stepUp bool
	}{
		{"list", http.MethodGet, func(*keyRouteWorld) string { return keyRouteListPath }, "", http.StatusOK, false},
		{"create", http.MethodPost, func(*keyRouteWorld) string { return keyRouteListPath }, keyRouteCreateSecret, http.StatusCreated, true},
		{"roll", http.MethodPost, func(w *keyRouteWorld) string { return keyRouteRollPath(w.publishable.ID) }, "", http.StatusCreated, true},
		{"revoke", http.MethodPost, func(w *keyRouteWorld) string { return keyRouteRevokePath(w.publishable.ID) }, "", http.StatusOK, false},
	}
	for _, route := range routes {
		allowed := outcome{status: route.okCode}
		// Without a recent auth_time, only the step-up routes refuse. An API key
		// has no auth_time, so it never passes step-up.
		stale := allowed
		if route.stepUp {
			stale = denied(keyRouteCodeReauthentication)
		}
		for caller, want := range map[string]outcome{
			"":                {http.StatusUnauthorized, keyRouteCodeMissingCreds},
			"owner":           allowed,
			"admin":           allowed,
			"developer":       allowed,
			"owner_stale":     stale,
			"secret_key":      stale,
			"viewer":          denied(keyRouteCodeInsufficientScope),
			"restricted_key":  denied(keyRouteCodeInsufficientScope),
			"publishable_key": denied(keyRouteCodeInsufficientScope),
			"platform":        denied(keyRouteCodeWrongAudience),
			"suspended_owner": denied(keyRouteCodeMerchantNotActive),
		} {
			t.Run(route.name+"/"+caller, func(t *testing.T) {
				t.Parallel()
				w := newKeyRouteWorld(t)
				before := len(w.store.snapshot())
				rec := w.do(route.method, route.path(w), w.tokens[caller], route.body)
				if want.code != "" {
					invRouteAssertProblem(t, rec, want.status, want.code)
					if len(w.store.snapshot()) != before || len(w.people.audits) != 0 {
						t.Fatal("a refused request wrote a key or an audit event")
					}
					return
				}
				if rec.Code != want.status {
					t.Fatalf("status = %d, want %d; body=%s", rec.Code, want.status, rec.Body)
				}
			})
		}
	}
}

func TestAPIKeyRoutes_PendingMerchantManagesItsKeys(t *testing.T) {
	t.Parallel()

	w := newKeyRouteWorld(t)
	owner := w.tokens["pending_owner"]
	created := keyRouteDecode[contracts.IssuedApiKey](t, w.do(http.MethodPost, keyRouteListPath, owner, keyRouteCreateSecret), http.StatusCreated)
	rolled := keyRouteDecode[contracts.IssuedApiKey](t, w.do(http.MethodPost, keyRouteRollPath(uuid.UUID(created.Id)), owner, ""), http.StatusCreated)
	keyRouteDecode[contracts.ApiKey](t, w.do(http.MethodPost, keyRouteRevokePath(uuid.UUID(rolled.Id)), owner, ""), http.StatusOK)
	list := keyRouteDecode[contracts.ApiKeyList](t, w.do(http.MethodGet, keyRouteListPath, owner, ""), http.StatusOK)
	if len(list.Data) != 2 {
		t.Fatalf("len(data) = %d, want 2", len(list.Data))
	}
}

// ---------- GET /v1/api-keys ----------

func TestListAPIKeys_ReturnsOnlyTheMerchantsMetadata(t *testing.T) {
	t.Parallel()

	w := newKeyRouteWorld(t)
	expiredAt, revokedAt := keyRouteNow, keyRouteNow.Add(-time.Minute)
	w.update(w.secret.ID, func(k *domain.APIKey) { k.Status, k.RevokedAt = domain.APIKeyRevoked, &revokedAt })
	w.update(w.restricted.ID, func(k *domain.APIKey) { k.ExpiresAt = &expiredAt })

	rec := w.do(http.MethodGet, keyRouteListPath, w.tokens["owner"], "")
	out := keyRouteDecode[contracts.ApiKeyList](t, rec, http.StatusOK)

	publishableKey := w.tokens["publishable_key"]
	want := []contracts.ApiKey{
		{
			Id: w.publishable.ID, Kind: contracts.Publishable, Name: w.publishable.Name, Prefix: w.publishable.Prefix,
			PublishableKey: &publishableKey, Scopes: []string{}, Status: contracts.ApiKeyStatusActive, CreatedAt: w.publishable.CreatedAt,
		},
		{
			Id: w.restricted.ID, Kind: contracts.Restricted, Name: w.restricted.Name, Prefix: w.restricted.Prefix,
			Scopes: []string{"payments.read"}, Status: contracts.ApiKeyStatusExpired, CreatedAt: w.restricted.CreatedAt, ExpiresAt: &expiredAt,
		},
		{
			Id: w.secret.ID, Kind: contracts.Secret, Name: w.secret.Name, Prefix: w.secret.Prefix,
			Scopes: []string{}, Status: contracts.ApiKeyStatusRevoked, CreatedAt: w.secret.CreatedAt, RevokedAt: &revokedAt,
		},
	}
	if !reflect.DeepEqual(out.Data, want) {
		t.Fatalf("data = %+v\nwant   %+v", out.Data, want)
	}
	for name, leaked := range map[string]string{
		"foreign key id":     w.foreign.ID.String(),
		"foreign key prefix": w.foreign.Prefix,
		"foreign key name":   w.foreign.Name,
		"hash":               w.secret.Hash,
		"secret":             `"secret":"`,
	} {
		if strings.Contains(rec.Body.String(), leaked) {
			t.Errorf("listing leaked %s: %s", name, rec.Body)
		}
	}
}

func TestListAPIKeys_EmptyListIsAnArray(t *testing.T) {
	t.Parallel()

	w := newKeyRouteWorld(t)
	rec := w.do(http.MethodGet, keyRouteListPath, w.tokens["pending_owner"], "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"data":[]}` {
		t.Fatalf("empty list = %d %s, want 200 {\"data\":[]}", rec.Code, rec.Body)
	}
}

// ---------- POST /v1/api-keys ----------

func TestCreateAPIKey_IssuesEachKind(t *testing.T) {
	t.Parallel()

	expiresAt := keyRouteNow.Add(48 * time.Hour)
	cases := map[string]struct {
		body       string
		wantKind   contracts.ApiKeyKind
		wantScopes []string
		wantScheme string
		wantExpiry *time.Time
	}{
		"secret":      {keyRouteCreateSecret, contracts.Secret, []string{}, "irk_", nil},
		"publishable": {`{"kind":"publishable","name":"` + keyRouteName + `","scopes":[]}`, contracts.Publishable, []string{}, "ipk_", nil},
		"restricted with an expiry": {
			`{"kind":"restricted","name":"  ` + keyRouteName + ` ","scopes":["payments.read","logs.read"],"expires_at":"2026-12-24T09:00:00-03:00"}`,
			contracts.Restricted,
			[]string{"payments.read", "logs.read"},
			"irr_", &expiresAt,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newKeyRouteWorld(t)
			rec := w.do(http.MethodPost, keyRouteListPath, w.tokens["owner"], tc.body)
			out := keyRouteDecode[contracts.IssuedApiKey](t, rec, http.StatusCreated)
			if got := rec.Header().Get("Cache-Control"); got != keyRouteNoStore {
				t.Errorf("Cache-Control = %q, want %q", got, keyRouteNoStore)
			}
			if out.Kind != tc.wantKind || out.Name != keyRouteName || out.Status != contracts.ApiKeyStatusActive ||
				!slices.Equal(out.Scopes, tc.wantScopes) || !out.CreatedAt.Equal(keyRouteNow) {
				t.Errorf("unexpected key: %+v", out)
			}
			if !reflect.DeepEqual(out.ExpiresAt, tc.wantExpiry) {
				t.Errorf("expires_at = %v, want %v", out.ExpiresAt, tc.wantExpiry)
			}

			stored, ok := w.store.snapshot()[out.Id]
			if !ok || stored.MerchantID != w.merchantA {
				t.Fatalf("stored key = %+v, want one of merchant A", stored)
			}
			if stored.CreatedByActor != "user:"+w.ownerID.String() {
				t.Errorf("created_by_actor = %q, want the owner", stored.CreatedByActor)
			}
			if stored.Hash != "" && strings.Contains(rec.Body.String(), stored.Hash) {
				t.Errorf("response leaked the hash: %s", rec.Body)
			}
			if len(w.people.audits) != 1 || w.people.audits[0].Action != application.ActionAPIKeyCreated {
				t.Errorf("audits = %+v, want one api_key.created", w.people.audits)
			}

			token, absent := out.Secret, out.PublishableKey
			if tc.wantKind == contracts.Publishable {
				token, absent = out.PublishableKey, out.Secret
			}
			if absent != nil {
				t.Errorf("the response has both or the wrong one of secret and publishable_key: %+v", out)
			}
			if token == nil || !strings.HasPrefix(*token, tc.wantScheme+stored.Prefix) {
				t.Fatalf("token = %v, want %s%s...", token, tc.wantScheme, stored.Prefix)
			}
			// The returned token is a working credential: 403 for its permissions
			// or 200, never 401.
			if used := w.do(http.MethodGet, keyRouteListPath, *token, ""); used.Code == http.StatusUnauthorized {
				t.Errorf("the issued token does not authenticate: %s", used.Body)
			}
		})
	}
}

func TestCreateAPIKey_RejectsInvalidInput(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"empty body":                  "",
		"malformed json":              `{"kind":`,
		"json array":                  `[]`,
		"json null":                   `null`,
		"trailing object":             keyRouteCreateSecret + `{}`,
		"unknown field":               `{"kind":"secret","name":"x","color":"red"}`,
		"merchant_id":                 `{"kind":"secret","name":"x","merchant_id":"` + uuid.NewString() + `"}`,
		"invalid utf-8":               "{\"kind\":\"secret\",\"name\":\"\xff\"}",
		"oversized body":              `{"kind":"secret","name":"x"` + strings.Repeat(" ", keyRouteMaxBodyBytes) + `}`,
		"missing kind":                `{"name":"x"}`,
		"unknown kind":                `{"kind":"admin","name":"x"}`,
		"missing name":                `{"kind":"secret"}`,
		"blank name":                  `{"kind":"secret","name":"   "}`,
		"name too long":               `{"kind":"secret","name":"` + strings.Repeat("é", application.MaxAPIKeyNameRunes+1) + `"}`,
		"name with a control char":    `{"kind":"secret","name":"a\u0000b"}`,
		"name line separator":         `{"kind":"secret","name":"a\u2028b"}`,
		"name paragraph separator":    `{"kind":"secret","name":"a\u2029b"}`,
		"name bidi rlo":               `{"kind":"secret","name":"a\u202eb"}`,
		"name bidi lri":               `{"kind":"secret","name":"a\u2066b"}`,
		"secret with scopes":          `{"kind":"secret","name":"x","scopes":["payments.read"]}`,
		"publishable with scopes":     `{"kind":"publishable","name":"x","scopes":["payments.read"]}`,
		"restricted without scopes":   `{"kind":"restricted","name":"x"}`,
		"restricted with none":        `{"kind":"restricted","name":"x","scopes":[]}`,
		"unknown scope":               `{"kind":"restricted","name":"x","scopes":["payments.everything"]}`,
		"people-only scope":           `{"kind":"restricted","name":"x","scopes":["members.manage"]}`,
		"duplicate scope":             `{"kind":"restricted","name":"x","scopes":["payments.read","payments.read"]}`,
		"expires_at not a date":       `{"kind":"secret","name":"x","expires_at":"tomorrow"}`,
		"expires_at in the past":      `{"kind":"secret","name":"x","expires_at":"2020-01-01T00:00:00Z"}`,
		"expires_at equal to the now": `{"kind":"secret","name":"x","expires_at":"` + keyRouteNow.Format(time.RFC3339) + `"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newKeyRouteWorld(t)
			before := w.store.snapshot()
			invRouteAssertProblem(t, w.do(http.MethodPost, keyRouteListPath, w.tokens["owner"], body), http.StatusBadRequest, keyRouteCodeValidationError)
			w.assertUnchanged(t, before)
		})
	}
}

// ---------- POST /v1/api-keys/{id}/roll ----------

func TestRollAPIKey_IssuesASuccessor(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		body        string
		wantOverlap time.Duration
	}{
		"no body":         {"", domain.DefaultRollOverlap},
		"empty object":    {"{}", domain.DefaultRollOverlap},
		"one hour":        {`{"overlap_seconds":3600}`, time.Hour},
		"zero":            {`{"overlap_seconds":0}`, 0},
		"maximum overlap": {`{"overlap_seconds":604800}`, domain.MaxRollOverlap},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newKeyRouteWorld(t)
			rec := w.do(http.MethodPost, keyRouteRollPath(w.restricted.ID), w.tokens["owner"], tc.body)
			out := keyRouteDecode[contracts.IssuedApiKey](t, rec, http.StatusCreated)
			if got := rec.Header().Get("Cache-Control"); got != keyRouteNoStore {
				t.Errorf("Cache-Control = %q, want %q", got, keyRouteNoStore)
			}
			if out.Id == w.restricted.ID || out.Kind != contracts.Restricted || out.Name != w.restricted.Name ||
				!slices.Equal(out.Scopes, w.restricted.Scopes) || out.Status != contracts.ApiKeyStatusActive || out.ExpiresAt != nil {
				t.Errorf("unexpected successor: %+v", out)
			}
			if out.Secret == nil || !strings.HasPrefix(*out.Secret, "irr_"+out.Prefix+".") {
				t.Fatalf("secret = %v, want an irr_ token", out.Secret)
			}

			keys := w.store.snapshot()
			if successor := keys[out.Id]; successor.MerchantID != w.merchantA || strings.Contains(rec.Body.String(), successor.Hash) {
				t.Errorf("successor is not merchant A's or its hash leaked: %s", rec.Body)
			}
			old := keys[w.restricted.ID]
			if old.ExpiresAt == nil || !old.ExpiresAt.Equal(keyRouteNow.Add(tc.wantOverlap)) {
				t.Errorf("old key expires at %v, want now+%s", old.ExpiresAt, tc.wantOverlap)
			}
			if len(w.people.audits) != 1 || w.people.audits[0].Action != application.ActionAPIKeyRolled {
				t.Errorf("audits = %+v, want one api_key.rolled", w.people.audits)
			}

			// The new key works at once; the old one only within its overlap.
			if used := w.do(http.MethodGet, keyRouteListPath, *out.Secret, ""); used.Code != http.StatusForbidden {
				t.Errorf("new key: status = %d, want 403 for its scopes", used.Code)
			}
			wantOld := http.StatusForbidden
			if tc.wantOverlap == 0 {
				wantOld = http.StatusUnauthorized
			}
			if used := w.do(http.MethodGet, keyRouteListPath, w.tokens["restricted_key"], ""); used.Code != wantOld {
				t.Errorf("old key: status = %d, want %d; body=%s", used.Code, wantOld, used.Body)
			}
		})
	}
}

func TestRollAPIKey_PublishableKeyHasNoSecret(t *testing.T) {
	t.Parallel()

	w := newKeyRouteWorld(t)
	out := keyRouteDecode[contracts.IssuedApiKey](t, w.do(http.MethodPost, keyRouteRollPath(w.publishable.ID), w.tokens["owner"], ""), http.StatusCreated)
	if out.Secret != nil || out.PublishableKey == nil || *out.PublishableKey != "ipk_"+out.Prefix {
		t.Fatalf("unexpected publishable successor: %+v", out)
	}
}

func TestRollAPIKey_RejectsInvalidInput(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"negative":        `{"overlap_seconds":-1}`,
		"above seven day": `{"overlap_seconds":604801}`,
		// Seconds that wrap around to a fraction of a second as a time.Duration.
		"overflowing":     `{"overlap_seconds":18446744074}`,
		"fractional":      `{"overlap_seconds":1.5}`,
		"string":          `{"overlap_seconds":"60"}`,
		"unknown field":   `{"overlap":60}`,
		"merchant_id":     `{"merchant_id":"` + uuid.NewString() + `"}`,
		"json null":       `null`,
		"json array":      `[]`,
		"whitespace only": `   `,
		"invalid utf-8":   "\xff",
		"malformed json":  `{`,
		"trailing object": `{}{}`,
		"oversized body":  `{` + strings.Repeat(" ", keyRouteMaxBodyBytes) + `}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newKeyRouteWorld(t)
			before := w.store.snapshot()
			invRouteAssertProblem(t, w.do(http.MethodPost, keyRouteRollPath(w.secret.ID), w.tokens["owner"], body), http.StatusBadRequest, keyRouteCodeValidationError)
			w.assertUnchanged(t, before)
		})
	}
}

func TestRollAPIKey_RevokedOrExpiredKeyConflicts(t *testing.T) {
	t.Parallel()

	past := keyRouteNow.Add(-time.Minute)
	cases := map[string]func(*domain.APIKey){
		"revoked": func(k *domain.APIKey) { k.Status, k.RevokedAt = domain.APIKeyRevoked, &past },
		"expired": func(k *domain.APIKey) { k.ExpiresAt = &past },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newKeyRouteWorld(t)
			w.update(w.secret.ID, change)
			before := w.store.snapshot()
			invRouteAssertProblem(t, w.do(http.MethodPost, keyRouteRollPath(w.secret.ID), w.tokens["owner"], ""), http.StatusConflict, keyRouteCodeInvalidTransition)
			w.assertUnchanged(t, before)
		})
	}
}

// ---------- POST /v1/api-keys/{id}/revoke ----------

func TestRevokeAPIKey_IsIdempotent(t *testing.T) {
	t.Parallel()

	w := newKeyRouteWorld(t)
	first := w.do(http.MethodPost, keyRouteRevokePath(w.secret.ID), w.tokens["owner_stale"], "")
	out := keyRouteDecode[contracts.ApiKey](t, first, http.StatusOK)
	if out.Id != w.secret.ID || out.Status != contracts.ApiKeyStatusRevoked || out.RevokedAt == nil || !out.RevokedAt.Equal(keyRouteNow) {
		t.Fatalf("unexpected revoked key: %+v", out)
	}
	if strings.Contains(first.Body.String(), w.secret.Hash) {
		t.Fatalf("response leaked the hash: %s", first.Body)
	}
	if used := w.do(http.MethodGet, keyRouteListPath, w.tokens["secret_key"], ""); used.Code != http.StatusForbidden {
		t.Fatalf("revoked key: status = %d, want 403; body=%s", used.Code, used.Body)
	}

	second := w.do(http.MethodPost, keyRouteRevokePath(w.secret.ID), w.tokens["owner"], "")
	if second.Code != http.StatusOK || second.Body.String() != first.Body.String() {
		t.Fatalf("second revoke = %d %s, want the first answer %s", second.Code, second.Body, first.Body)
	}
	if len(w.people.audits) != 1 || w.people.audits[0].Action != application.ActionAPIKeyRevoked {
		t.Fatalf("audits = %+v, want one api_key.revoked", w.people.audits)
	}
}

// ---------- ids: malformed, missing and foreign ----------

func TestAPIKeyRoutes_MalformedID(t *testing.T) {
	t.Parallel()

	w := newKeyRouteWorld(t)
	before := w.store.snapshot()
	for _, action := range []string{"roll", "revoke"} {
		for _, id := range []string{"not-a-uuid", uuid.Nil.String()} {
			rec := w.do(http.MethodPost, keyRouteListPath+"/"+id+"/"+action, w.tokens["owner"], "")
			invRouteAssertProblem(t, rec, http.StatusBadRequest, keyRouteCodeValidationError)
		}
	}
	w.assertUnchanged(t, before)
}

func TestAPIKeyRoutes_ForeignKeyIsNotFound(t *testing.T) {
	t.Parallel()

	for name, path := range map[string]func(uuid.UUID) string{"roll": keyRouteRollPath, "revoke": keyRouteRevokePath} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newKeyRouteWorld(t)
			before := w.store.snapshot()
			foreign := w.do(http.MethodPost, path(w.foreign.ID), w.tokens["owner"], "")
			missing := w.do(http.MethodPost, path(uuid.New()), w.tokens["owner"], "")
			invRouteAssertProblem(t, foreign, http.StatusNotFound, keyRouteCodeNotFound)
			if foreign.Code != missing.Code || foreign.Body.String() != missing.Body.String() {
				t.Fatalf("a foreign key answers differently from a missing one:\n%s\n%s", foreign.Body, missing.Body)
			}
			w.assertUnchanged(t, before)
		})
	}
}

// ---------- failures and logs ----------

// It replaces the default logger, so it does not run in parallel.
func TestAPIKeyRoutes_FailuresNeverExposeKeyMaterial(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	w := newKeyRouteWorld(t)
	w.store.listErr, w.store.createErr, w.store.revokeErr = errKeyRouteStoreDown, errKeyRouteStoreDown, errKeyRouteStoreDown
	before := w.store.snapshot()
	owner, pastedKey := w.tokens["owner"], w.tokens["secret_key"]

	cases := []struct {
		name, method, path, body string
		status                   int
		code                     string
	}{
		{"list 500", http.MethodGet, keyRouteListPath, "", http.StatusInternalServerError, keyRouteCodeInternal},
		{"create 500", http.MethodPost, keyRouteListPath, keyRouteCreateSecret, http.StatusInternalServerError, keyRouteCodeInternal},
		{"roll 500", http.MethodPost, keyRouteRollPath(w.secret.ID), "", http.StatusInternalServerError, keyRouteCodeInternal},
		{"revoke 500", http.MethodPost, keyRouteRevokePath(w.secret.ID), "", http.StatusInternalServerError, keyRouteCodeInternal},
		{"key pasted as kind", http.MethodPost, keyRouteListPath, `{"kind":"` + pastedKey + `","name":"x"}`, http.StatusBadRequest, keyRouteCodeValidationError},
		{"key pasted as scope", http.MethodPost, keyRouteListPath, `{"kind":"restricted","name":"x","scopes":["` + pastedKey + `"]}`, http.StatusBadRequest, keyRouteCodeValidationError},
		{"key pasted as id", http.MethodPost, keyRouteListPath + "/" + pastedKey + "/revoke", "", http.StatusBadRequest, keyRouteCodeValidationError},
	}
	issuedHash, _ := fakeHasher{}.Hash(keyRouteIssuedSecret + "0001")
	rolledHash, _ := fakeHasher{}.Hash(keyRouteIssuedSecret + "0002")
	material := []string{keyRouteIssuedSecret, keyRouteSeededSecret, w.secret.Hash, issuedHash, rolledHash}
	for _, tc := range cases {
		rec := w.do(tc.method, tc.path, owner, tc.body)
		invRouteAssertProblem(t, rec, tc.status, tc.code)
		for _, leaked := range append(slices.Clone(material), errKeyRouteStoreDown.Error()) {
			if strings.Contains(rec.Body.String(), leaked) {
				t.Errorf("%s: response exposed %q: %s", tc.name, leaked, rec.Body)
			}
		}
	}
	w.assertUnchanged(t, before)

	logged := logs.String()
	if strings.Count(logged, errKeyRouteStoreDown.Error()) != 4 {
		t.Errorf("each 500 must log its cause once: %s", logged)
	}
	for _, leaked := range material {
		if strings.Contains(logged, leaked) {
			t.Errorf("logs exposed %q: %s", leaked, logged)
		}
	}
}

func TestAPIKeyRoutes_SuccessNeverLogsKeyMaterial(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	w := newKeyRouteWorld(t)
	created := keyRouteDecode[contracts.IssuedApiKey](t, w.do(http.MethodPost, keyRouteListPath, w.tokens["owner"], keyRouteCreateSecret), http.StatusCreated)
	rolled := keyRouteDecode[contracts.IssuedApiKey](t, w.do(http.MethodPost, keyRouteRollPath(created.Id), w.tokens["owner"], ""), http.StatusCreated)
	keys := w.store.snapshot()
	for _, leaked := range []string{keyRouteIssuedSecret, keys[created.Id].Hash, keys[rolled.Id].Hash} {
		if strings.Contains(logs.String(), leaked) {
			t.Errorf("logs exposed %q: %s", leaked, logs.String())
		}
	}
}
