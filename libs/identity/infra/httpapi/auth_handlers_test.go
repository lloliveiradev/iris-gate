package httpapi_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/gracecache"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Fake values of the JWKS, login, refresh, logout and re-authentication tests.
// None is a real password, key or token; signing keys are generated per test.
const (
	authFakePassword        = "fixture-password-correct"
	authFakeWrongPassword   = "fixture-password-wrong"
	authFakeSessionID       = "fixture-session-0001"
	authFakeLoginEmail      = "member@example.test"
	authFakeStaffEmail      = "staff@example.test"
	authFakeUnknownEmail    = "nobody@example.test"
	authFakeUnverifiedEmail = "unverified@example.test"
	authFakeDisabledEmail   = "disabled@example.test"
	authFakeSuspendedEmail  = "suspended@example.test"
	authFakeAPIKeyPrefix    = "pfxlogoutkey0001" // gitleaks:allow fixture: not a real API key
	authFakeAPIKeySecret    = "fixture-logout-api-key-secret"
	authFakeUnknownRefresh  = "fixture-unknown-refresh-token-0001"
	authKIDExpired          = "fixture-kid-expired"
	authKIDPrevious         = "fixture-kid-previous"
	authKIDActive           = "fixture-kid-active"
	authPreviousAuthAge     = 10 * time.Minute
	authRefreshTTL          = 7 * 24 * time.Hour
	authGraceWindow         = 10 * time.Second
	codeInvalidPassword     = "invalid_credentials"
	codeInvalidBody         = "invalid_body"
	codeValidationError     = "validation_error"
	codeRefreshTokenReused  = "refresh_token_reused"
	codeConcurrentRefresh   = "concurrent_refresh"
	codeInsufficientScope   = "insufficient_scope"
	codeReauthRequired      = "reauthentication_required"
	jsonContentType         = "application/json"
	// authMaxBodyBytes mirrors maxAuthBodyBytes (4 KiB). Padding a valid
	// object with this many bytes pushes it past the decoder limit.
	authMaxBodyBytes = 4 << 10
)

var authTestNow = time.Date(2026, 11, 28, 15, 0, 0, 0, time.UTC)

// routeStepUp stands for a sensitive route (creating an API key): it proves
// the token from re-authentication satisfies RequireStepUp.
var routeStepUp = httproute.RouteSpec{
	Method: http.MethodPost, Pattern: "/test/step-up", TenantScope: httproute.ScopeTenant,
	Access: httproute.Merchant(string(domain.PermAPIKeysManage)), AllowPendingMerchant: true, RequireStepUp: true,
}

type signingKey struct {
	kid      string
	public   ed25519.PublicKey
	private  ed25519.PrivateKey
	notAfter *time.Time
}

func newSigningKey(t *testing.T, kid string, notAfter *time.Time) signingKey {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return signingKey{kid: kid, public: public, private: private, notAfter: notAfter}
}

// signingKeysJSON renders keys as JWT_SIGNING_KEYS.
func signingKeysJSON(t *testing.T, keys ...signingKey) string {
	t.Helper()
	type entry struct {
		KID           string     `json:"kid"`
		PrivateKeyB64 string     `json:"private_key_b64"`
		NotAfter      *time.Time `json:"not_after,omitempty"`
	}
	entries := make([]entry, 0, len(keys))
	for _, k := range keys {
		entries = append(entries, entry{k.kid, base64.RawURLEncoding.EncodeToString(k.private), k.notAfter})
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatalf("marshal keys: %v", err)
	}
	return string(raw)
}

// sessionWorld is the identity router with real EdDSA tokens: an expired key,
// the previous key still within its overlap, and the active key.
type sessionWorld struct {
	router     http.Handler
	issuer     *tokens.Issuer
	verifier   *tokens.Verifier
	previous   signingKey
	active     signingKey
	merchantID uuid.UUID
	userID     uuid.UUID
	staffID    uuid.UUID
}

func newSessionWorld(t *testing.T) *sessionWorld {
	t.Helper()
	return newSessionWorldWithLimits(t, unlimitedRateLimits())
}

func newSessionWorldWithLimits(t *testing.T, limits httpapi.RateLimits) *sessionWorld {
	t.Helper()
	expiredAt, overlapEnd := authTestNow.Add(-time.Hour), authTestNow.Add(time.Hour)
	expired := newSigningKey(t, authKIDExpired, &expiredAt)
	w := &sessionWorld{
		previous:   newSigningKey(t, authKIDPrevious, &overlapEnd),
		active:     newSigningKey(t, authKIDActive, nil),
		merchantID: uuid.New(),
		userID:     uuid.New(),
		staffID:    uuid.New(),
	}
	keySet, err := tokens.ParseKeySet(signingKeysJSON(t, expired, w.previous, w.active), authKIDActive, authTestNow)
	if err != nil {
		t.Fatalf("ParseKeySet: %v", err)
	}
	now := func() time.Time { return authTestNow }
	w.issuer = tokens.NewIssuer(keySet, tokens.WithClock(now))
	w.verifier = tokens.NewVerifier(keySet, tokens.WithClock(now))

	hash, err := fakeHasher{}.Hash(authFakePassword)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	merchants := newFakeMerchantRepo()
	if err := merchants.Create(context.Background(), domain.Merchant{ID: w.merchantID, Document: "10000000000009", Status: domain.MerchantActive}); err != nil {
		t.Fatalf("seed merchant: %v", err)
	}
	users := fakeUserRepo{byID: map[uuid.UUID]domain.User{
		w.userID:  {ID: w.userID, Status: domain.UserActive, PasswordHash: hash},
		w.staffID: {ID: w.staffID, Status: domain.UserActive, PasswordHash: hash},
	}}
	members := fakeMembershipRepo{byKey: map[membershipKey]domain.Membership{
		{w.merchantID, w.userID}: {MerchantID: w.merchantID, UserID: w.userID, Role: domain.RoleAdmin, Status: domain.MembershipActive},
	}}
	staff := fakeStaffRepo{byUser: map[uuid.UUID]domain.PlatformStaff{
		w.staffID: {UserID: w.staffID, Role: domain.PlatformSupport},
	}}

	clock := fixedClock{t: authTestNow}
	auth := httpapi.NewAuthenticator(nil,
		application.NewAuthenticateAccessTokenUseCase(tokens.NewAccessTokenVerifier(w.verifier), users, members, staff, merchants),
		clock)
	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess:  auth.RequireAccess,
		JWKS:           keySet,
		RateLimits:     limits,
		Reauthenticate: application.NewReauthenticateUseCase(users, fakeHasher{}, tokens.NewAccessTokenIssuer(w.issuer), clock),
		Clock:          clock,
	})
	r.With(auth.RequireAccess(routeStepUp)).Method(routeStepUp.Method, routeStepUp.Pattern, http.HandlerFunc(echoActor))
	w.router = r
	return w
}

// signIn issues the access token a login would have, proved authPreviousAuthAge ago.
func (w *sessionWorld) signIn(t *testing.T, audience string) string {
	t.Helper()
	claims := tokens.Claims{
		Subject: w.userID.String(), Audience: audience, MerchantID: w.merchantID.String(),
		Role: string(domain.RoleAdmin), SessionID: authFakeSessionID, AuthTime: authTestNow.Add(-authPreviousAuthAge),
	}
	if audience == tokens.AudiencePlatform {
		claims.Subject, claims.MerchantID, claims.Role = w.staffID.String(), "", string(domain.PlatformSupport)
	}
	token, err := w.issuer.Issue(claims)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	return token
}

func (w *sessionWorld) do(method, path, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", jsonContentType)
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func (w *sessionWorld) reauthenticate(bearer, password string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"password": password})
	return w.do(httpapi.RouteReauthenticate.Method, httpapi.RouteReauthenticate.Pattern, bearer, string(body))
}

// ---------- T5: JWKS ----------

func TestJWKS_IsPublicAndListsOnlyUnexpiredPublicKeys(t *testing.T) {
	t.Parallel()
	w := newSessionWorld(t)

	rec := w.do(httpapi.RouteJWKS.Method, httpapi.RouteJWKS.Pattern, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 without credentials; body=%s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != jsonContentType {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=300" {
		t.Errorf("Cache-Control = %q, want public, max-age=300", cc)
	}

	var doc struct {
		Keys []map[string]string `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body)
	}
	want := map[string]ed25519.PublicKey{authKIDPrevious: w.previous.public, authKIDActive: w.active.public}
	if len(doc.Keys) != len(want) {
		t.Fatalf("keys = %v, want the previous and the active key only", doc.Keys)
	}
	for _, jwk := range doc.Keys {
		if len(jwk) != 6 {
			t.Errorf("jwk %v has fields other than kty, crv, alg, use, kid and x", jwk)
		}
		if _, ok := jwk["d"]; ok {
			t.Errorf("jwk %s exposes the private key", jwk["kid"])
		}
		if jwk["kty"] != "OKP" || jwk["crv"] != "Ed25519" || jwk["alg"] != "EdDSA" || jwk["use"] != "sig" {
			t.Errorf("jwk %v is not a public Ed25519 signing key", jwk)
		}
		public, ok := want[jwk["kid"]]
		if !ok {
			t.Errorf("jwk kid %q should not be listed", jwk["kid"])
			continue
		}
		if jwk["x"] != base64.RawURLEncoding.EncodeToString(public) {
			t.Errorf("jwk %s: x does not match the public key", jwk["kid"])
		}
	}
	if strings.Contains(rec.Body.String(), `"d"`) {
		t.Fatalf("body carries a d member: %s", rec.Body)
	}
}

func TestJWKS_WithoutSigningKeysAnswersAnEmptySet(t *testing.T) {
	t.Parallel()

	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess: httpapi.NewAuthenticator(nil, nil, nil).RequireAccess,
		JWKS:          &tokens.KeySet{},
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(httpapi.RouteJWKS.Method, httpapi.RouteJWKS.Pattern, nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"keys":[]}` {
		t.Fatalf("status %d body %s, want 200 and an empty key set", rec.Code, rec.Body)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
}

// ---------- T6: re-authentication ----------

func TestReauthenticate_IssuesATokenWithAFreshAuthTime(t *testing.T) {
	t.Parallel()

	for _, audience := range []string{tokens.AudienceDashboard, tokens.AudiencePlatform} {
		t.Run(audience, func(t *testing.T) {
			t.Parallel()
			w := newSessionWorld(t)
			current := w.signIn(t, audience)
			before, err := w.verifier.Verify(current, audience)
			if err != nil {
				t.Fatalf("verify current token: %v", err)
			}

			rec := w.reauthenticate(current, authFakePassword)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
			}
			var out struct {
				AccessToken string    `json:"access_token"`
				TokenType   string    `json:"token_type"`
				ExpiresIn   int       `json:"expires_in"`
				AuthTime    time.Time `json:"auth_time"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode: %v body=%s", err, rec.Body)
			}
			if out.TokenType != "Bearer" || out.ExpiresIn != int(tokens.AccessTokenTTL/time.Second) || !out.AuthTime.Equal(authTestNow) {
				t.Fatalf("answer = %+v", out)
			}

			after, err := w.verifier.Verify(out.AccessToken, audience)
			if err != nil {
				t.Fatalf("verify new token: %v", err)
			}
			if !after.AuthTime.Equal(authTestNow) || !after.AuthTime.After(before.AuthTime) {
				t.Fatalf("auth_time = %v, want now (%v), after the previous %v", after.AuthTime, authTestNow, before.AuthTime)
			}
			if after.SessionID != before.SessionID || after.MerchantID != before.MerchantID ||
				after.Role != before.Role || after.Subject != before.Subject || after.Audience != before.Audience {
				t.Fatalf("new claims %+v do not keep sub, aud, sid, mid and role of %+v", after, before)
			}
			if after.TokenID == before.TokenID {
				t.Fatal("the new token reuses the jti of the current one")
			}
		})
	}
}

// The token from re-authentication opens the step-up routes the stale one
// could not.
func TestReauthenticate_SatisfiesStepUp(t *testing.T) {
	t.Parallel()
	w := newSessionWorld(t)
	current := w.signIn(t, tokens.AudienceDashboard)

	stale := w.do(routeStepUp.Method, routeStepUp.Pattern, current, "")
	if stale.Code != http.StatusForbidden || problemCode(t, stale) != codeReauthRequired {
		t.Fatalf("stale token on a step-up route: status %d body=%s, want 403 %s", stale.Code, stale.Body, codeReauthRequired)
	}

	rec := w.reauthenticate(current, authFakePassword)
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("reauthenticate: status %d body=%s", rec.Code, rec.Body)
	}
	if fresh := w.do(routeStepUp.Method, routeStepUp.Pattern, out.AccessToken, ""); fresh.Code != http.StatusOK {
		t.Fatalf("fresh token on a step-up route: status %d body=%s, want 200", fresh.Code, fresh.Body)
	}
}

func TestReauthenticate_Refusals(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		bearer   func(*sessionWorld, *testing.T) string
		body     string
		wantCode int
		problem  string
	}{
		"wrong password": {
			bearer:   func(w *sessionWorld, t *testing.T) string { return w.signIn(t, tokens.AudienceDashboard) },
			body:     `{"password":"` + authFakeWrongPassword + `"}`,
			wantCode: http.StatusUnauthorized, problem: codeInvalidPassword,
		},
		"no credentials": {
			bearer:   func(*sessionWorld, *testing.T) string { return "" },
			body:     `{"password":"` + authFakePassword + `"}`,
			wantCode: http.StatusUnauthorized, problem: codeMissingCredentials,
		},
		"invalid access token": {
			bearer:   func(*sessionWorld, *testing.T) string { return fakeUnknownAccessJWT },
			body:     `{"password":"` + authFakePassword + `"}`,
			wantCode: http.StatusUnauthorized, problem: codeInvalidToken,
		},
		"missing password": {
			bearer:   func(w *sessionWorld, t *testing.T) string { return w.signIn(t, tokens.AudienceDashboard) },
			body:     `{}`,
			wantCode: http.StatusBadRequest, problem: codeInvalidBody,
		},
		"unknown field": {
			bearer:   func(w *sessionWorld, t *testing.T) string { return w.signIn(t, tokens.AudienceDashboard) },
			body:     `{"password":"` + authFakePassword + `","auth_time":0}`,
			wantCode: http.StatusBadRequest, problem: codeInvalidBody,
		},
		"password too long": {
			bearer:   func(w *sessionWorld, t *testing.T) string { return w.signIn(t, tokens.AudienceDashboard) },
			body:     `{"password":"` + strings.Repeat("p", 129) + `"}`,
			wantCode: http.StatusBadRequest, problem: codeInvalidBody,
		},
		"empty password": {
			bearer:   func(w *sessionWorld, t *testing.T) string { return w.signIn(t, tokens.AudienceDashboard) },
			body:     `{"password":""}`,
			wantCode: http.StatusBadRequest, problem: codeInvalidBody,
		},
		// decoder.More treats a trailing '}' as the end of the value. Strict
		// decoding must still refuse it, and the answer must not echo the password.
		"trailing junk": {
			bearer:   func(w *sessionWorld, t *testing.T) string { return w.signIn(t, tokens.AudienceDashboard) },
			body:     `{"password":"` + authFakePassword + `"} }`,
			wantCode: http.StatusBadRequest, problem: codeInvalidBody,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newSessionWorld(t)
			rec := w.do(httpapi.RouteReauthenticate.Method, httpapi.RouteReauthenticate.Pattern, tc.bearer(w, t), tc.body)
			if rec.Code != tc.wantCode || problemCode(t, rec) != tc.problem {
				t.Fatalf("status %d body=%s, want %d %s", rec.Code, rec.Body, tc.wantCode, tc.problem)
			}
			if strings.Contains(rec.Body.String(), authFakePassword) || strings.Contains(rec.Body.String(), authFakeWrongPassword) {
				t.Fatalf("the answer echoes the password: %s", rec.Body)
			}
			if strings.Contains(rec.Body.String(), "access_token") {
				t.Fatalf("a refused re-authentication answered a token: %s", rec.Body)
			}
		})
	}

	t.Run("api key refused on self route", func(t *testing.T) {
		t.Parallel()
		w := newAuthSessionWorld(t)
		rec := w.do(httpapi.RouteReauthenticate.Method, httpapi.RouteReauthenticate.Pattern, w.apiKeyToken, `{"password":"`+authFakePassword+`"}`)
		if rec.Code != http.StatusForbidden || problemCode(t, rec) != codeInsufficientScope {
			t.Fatalf("status %d body=%s, want 403 %s", rec.Code, rec.Body, codeInsufficientScope)
		}
		if strings.Contains(rec.Body.String(), authFakePassword) || strings.Contains(rec.Body.String(), authFakeAPIKeySecret) || strings.Contains(rec.Body.String(), w.apiKeyToken) {
			t.Fatalf("the answer echoes a credential: %s", rec.Body)
		}
		if strings.Contains(rec.Body.String(), "access_token") {
			t.Fatalf("a refused re-authentication answered a token: %s", rec.Body)
		}
	})
}

// ---------- 08.6b: login, refresh and logout HTTP tests ----------

type mutableClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *mutableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *mutableClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type authSessionStore struct {
	mu          sync.Mutex
	users       map[uuid.UUID]domain.User
	memberships map[membershipKey]domain.Membership
	staff       map[uuid.UUID]domain.PlatformStaff
	merchants   map[uuid.UUID]domain.Merchant
	tokens      map[uuid.UUID]domain.RefreshToken
}

func newAuthSessionStore() *authSessionStore {
	return &authSessionStore{
		users:       make(map[uuid.UUID]domain.User),
		memberships: make(map[membershipKey]domain.Membership),
		staff:       make(map[uuid.UUID]domain.PlatformStaff),
		merchants:   make(map[uuid.UUID]domain.Merchant),
		tokens:      make(map[uuid.UUID]domain.RefreshToken),
	}
}

func (s *authSessionStore) Create(_ context.Context, t domain.RefreshToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[t.ID] = t
	return nil
}

func (s *authSessionStore) RevokeFamily(_ context.Context, userID, familyID uuid.UUID, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, tok := range s.tokens {
		if tok.UserID == userID && tok.FamilyID == familyID && tok.RevokedAt == nil {
			revoked := at
			tok.RevokedAt = &revoked
			s.tokens[id] = tok
		}
	}
	return nil
}

func (s *authSessionStore) RevokeAllByUser(_ context.Context, userID uuid.UUID, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, tok := range s.tokens {
		if tok.UserID == userID && tok.RevokedAt == nil {
			revoked := at
			tok.RevokedAt = &revoked
			s.tokens[id] = tok
		}
	}
	return nil
}

func (s *authSessionStore) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

func (s *authSessionStore) GetByEmail(_ context.Context, email string) (domain.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.users {
		if strings.EqualFold(u.Email, email) {
			return u, nil
		}
	}
	return domain.User{}, domain.ErrUserNotFound
}

func (s *authSessionStore) CreateUser(_ context.Context, u domain.User) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[u.ID] = u
	return nil
}

func (s *authSessionStore) tokenByHash(hash string) (domain.RefreshToken, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tok := range s.tokens {
		if tok.TokenHash == hash {
			return tok, true
		}
	}
	return domain.RefreshToken{}, false
}

type authUserRepo struct{ s *authSessionStore }

func (r authUserRepo) Create(ctx context.Context, u domain.User) error { return r.s.CreateUser(ctx, u) }

func (r authUserRepo) GetByID(ctx context.Context, id uuid.UUID) (domain.User, error) {
	return r.s.GetByID(ctx, id)
}

func (r authUserRepo) GetByEmail(ctx context.Context, email string) (domain.User, error) {
	return r.s.GetByEmail(ctx, email)
}

type authMembershipRepo struct{ s *authSessionStore }

func (r authMembershipRepo) Create(_ context.Context, m domain.Membership) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.memberships[membershipKey{m.MerchantID, m.UserID}] = m
	return nil
}

func (r authMembershipRepo) Get(_ context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	m, ok := r.s.memberships[membershipKey{merchantID, userID}]
	if !ok {
		return domain.Membership{}, domain.ErrMembershipNotFound
	}
	return m, nil
}

func (r authMembershipRepo) ListActiveByMerchant(_ context.Context, merchantID uuid.UUID) ([]domain.Membership, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	var out []domain.Membership
	for _, m := range r.s.memberships {
		if m.MerchantID == merchantID && m.Status == domain.MembershipActive {
			out = append(out, m)
		}
	}
	return out, nil
}

func (r authMembershipRepo) ListActiveByUser(_ context.Context, userID uuid.UUID) ([]domain.Membership, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	var out []domain.Membership
	for _, m := range r.s.memberships {
		if m.UserID == userID && m.Status == domain.MembershipActive {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b domain.Membership) int {
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return 1
		}
		return strings.Compare(a.MerchantID.String(), b.MerchantID.String())
	})
	return out, nil
}

type authStaffRepo struct{ s *authSessionStore }

func (r authStaffRepo) Create(_ context.Context, st domain.PlatformStaff) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.staff[st.UserID] = st
	return nil
}

func (r authStaffRepo) GetByUserID(_ context.Context, userID uuid.UUID) (domain.PlatformStaff, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	st, ok := r.s.staff[userID]
	if !ok {
		return domain.PlatformStaff{}, domain.ErrPlatformStaffNotFound
	}
	return st, nil
}

type authMerchantRepo struct{ s *authSessionStore }

func (r authMerchantRepo) Create(_ context.Context, m domain.Merchant) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.merchants[m.ID] = m
	return nil
}

func (r authMerchantRepo) GetByID(_ context.Context, id uuid.UUID) (domain.Merchant, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	m, ok := r.s.merchants[id]
	if !ok {
		return domain.Merchant{}, domain.ErrMerchantNotFound
	}
	return m, nil
}

func (r authMerchantRepo) GetByDocument(_ context.Context, doc string) (domain.Merchant, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	for _, m := range r.s.merchants {
		if m.Document == doc {
			return m, nil
		}
	}
	return domain.Merchant{}, domain.ErrMerchantNotFound
}

type authTxTokens struct {
	rows map[uuid.UUID]domain.RefreshToken
}

func (tx *authTxTokens) Create(_ context.Context, t domain.RefreshToken) error {
	tx.rows[t.ID] = t
	return nil
}

func (tx *authTxTokens) GetByTokenHashForUpdate(_ context.Context, hash string) (domain.RefreshToken, error) {
	for _, tok := range tx.rows {
		if tok.TokenHash == hash {
			return tok, nil
		}
	}
	return domain.RefreshToken{}, domain.ErrRefreshTokenNotFound
}

func (tx *authTxTokens) GetLiveByFamilyForUpdate(_ context.Context, userID, familyID uuid.UUID) (domain.RefreshToken, error) {
	for _, tok := range tx.rows {
		if tok.UserID == userID && tok.FamilyID == familyID && tok.ReplacedBy == nil && tok.RevokedAt == nil {
			return tok, nil
		}
	}
	return domain.RefreshToken{}, domain.ErrRefreshTokenNotFound
}

func (tx *authTxTokens) MarkRotated(_ context.Context, t domain.RefreshToken) error {
	cur, ok := tx.rows[t.ID]
	if !ok || cur.ReplacedBy != nil || cur.RevokedAt != nil {
		return domain.ErrInvalidStatusTransition
	}
	tx.rows[t.ID] = t
	return nil
}

func (tx *authTxTokens) RevokeFamily(_ context.Context, userID, familyID uuid.UUID, at time.Time) error {
	for id, tok := range tx.rows {
		if tok.UserID == userID && tok.FamilyID == familyID && tok.RevokedAt == nil {
			revoked := at
			tok.RevokedAt = &revoked
			tx.rows[id] = tok
		}
	}
	return nil
}

type authTxUsers struct{ rows map[uuid.UUID]domain.User }

func (r authTxUsers) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	u, ok := r.rows[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

type authTxMemberships struct {
	rows map[membershipKey]domain.Membership
}

func (r authTxMemberships) Get(_ context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	m, ok := r.rows[membershipKey{merchantID, userID}]
	if !ok {
		return domain.Membership{}, domain.ErrMembershipNotFound
	}
	return m, nil
}

type authTxStaff struct {
	rows map[uuid.UUID]domain.PlatformStaff
}

func (r authTxStaff) GetByUserID(_ context.Context, userID uuid.UUID) (domain.PlatformStaff, error) {
	st, ok := r.rows[userID]
	if !ok {
		return domain.PlatformStaff{}, domain.ErrPlatformStaffNotFound
	}
	return st, nil
}

type authTxMerchants struct{ rows map[uuid.UUID]domain.Merchant }

func (r authTxMerchants) GetByID(_ context.Context, id uuid.UUID) (domain.Merchant, error) {
	m, ok := r.rows[id]
	if !ok {
		return domain.Merchant{}, domain.ErrMerchantNotFound
	}
	return m, nil
}

func (s *authSessionStore) InSessionTx(ctx context.Context, fn func(context.Context, application.SessionTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	work := &authTxTokens{rows: maps.Clone(s.tokens)}
	err := fn(ctx, application.SessionTx{
		RefreshTokens: work,
		Users:         authTxUsers{rows: s.users},
		Memberships:   authTxMemberships{rows: s.memberships},
		Staff:         authTxStaff{rows: s.staff},
		Merchants:     authTxMerchants{rows: s.merchants},
	})
	if err != nil {
		return err
	}
	s.tokens = work.rows
	return nil
}

type tokenPairBody struct {
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type"`
	ExpiresIn    int       `json:"expires_in"`
	AuthTime     time.Time `json:"auth_time"`
	RefreshToken string    `json:"refresh_token"`
}

type authSessionWorld struct {
	router            http.Handler
	clock             *mutableClock
	store             *authSessionStore
	cache             *gracecache.Cache
	issuer            *tokens.Issuer
	verifier          *tokens.Verifier
	merchantActiveID  uuid.UUID
	merchantPendingID uuid.UUID
	merchantSuspID    uuid.UUID
	userID            uuid.UUID
	staffID           uuid.UUID
	apiKeyToken       string
}

func newAuthSessionWorld(t *testing.T) *authSessionWorld {
	t.Helper()
	return newAuthSessionWorldWithLimits(t, unlimitedRateLimits())
}

func newAuthSessionWorldWithLimits(t *testing.T, limits httpapi.RateLimits) *authSessionWorld {
	t.Helper()
	clock := &mutableClock{t: authTestNow}
	activeKey := newSigningKey(t, authKIDActive, nil)
	keySet, err := tokens.ParseKeySet(signingKeysJSON(t, activeKey), authKIDActive, clock.Now())
	if err != nil {
		t.Fatalf("ParseKeySet: %v", err)
	}
	issuer := tokens.NewIssuer(keySet, tokens.WithClock(clock.Now))
	verifier := tokens.NewVerifier(keySet, tokens.WithClock(clock.Now))
	tokenIssuer := tokens.NewAccessTokenIssuer(issuer)

	hash, err := fakeHasher{}.Hash(authFakePassword)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	keyHash, err := fakeHasher{}.Hash(authFakeAPIKeySecret)
	if err != nil {
		t.Fatalf("hash api key: %v", err)
	}

	verifiedAt := authTestNow.Add(-time.Hour)
	store := newAuthSessionStore()
	w := &authSessionWorld{
		clock:             clock,
		store:             store,
		cache:             gracecache.New(0),
		issuer:            issuer,
		verifier:          verifier,
		merchantActiveID:  uuid.New(),
		merchantPendingID: uuid.New(),
		merchantSuspID:    uuid.New(),
		userID:            uuid.New(),
		staffID:           uuid.New(),
		apiKeyToken:       domain.FormatToken(authFakeAPIKeyPrefix, authFakeAPIKeySecret),
	}

	store.merchants[w.merchantActiveID] = domain.Merchant{
		ID: w.merchantActiveID, LegalName: "Active Co", Document: "10000000000001",
		ContactEmail: "active@example.test", Status: domain.MerchantActive, CreatedAt: authTestNow,
	}
	store.merchants[w.merchantPendingID] = domain.Merchant{
		ID: w.merchantPendingID, LegalName: "Pending Co", Document: "10000000000002",
		ContactEmail: "pending@example.test", Status: domain.MerchantPending, CreatedAt: authTestNow,
	}
	store.merchants[w.merchantSuspID] = domain.Merchant{
		ID: w.merchantSuspID, LegalName: "Suspended Co", Document: "10000000000003",
		ContactEmail: "suspended@example.test", Status: domain.MerchantSuspended, CreatedAt: authTestNow,
	}

	unverifiedID := uuid.New()
	disabledID := uuid.New()
	suspendedUserID := uuid.New()
	store.users[w.userID] = domain.User{
		ID: w.userID, Email: authFakeLoginEmail, Status: domain.UserActive,
		PasswordHash: hash, EmailVerifiedAt: &verifiedAt,
	}
	store.users[w.staffID] = domain.User{
		ID: w.staffID, Email: authFakeStaffEmail, Status: domain.UserActive,
		PasswordHash: hash, EmailVerifiedAt: &verifiedAt,
	}
	store.users[unverifiedID] = domain.User{
		ID: unverifiedID, Email: authFakeUnverifiedEmail, Status: domain.UserActive,
		PasswordHash: hash, EmailVerifiedAt: nil,
	}
	store.users[disabledID] = domain.User{
		ID: disabledID, Email: authFakeDisabledEmail, Status: domain.UserDisabled,
		PasswordHash: hash, EmailVerifiedAt: &verifiedAt,
	}
	store.users[suspendedUserID] = domain.User{
		ID: suspendedUserID, Email: authFakeSuspendedEmail, Status: domain.UserActive,
		PasswordHash: hash, EmailVerifiedAt: &verifiedAt,
	}

	store.memberships[membershipKey{w.merchantActiveID, w.userID}] = domain.Membership{
		MerchantID: w.merchantActiveID, UserID: w.userID, Role: domain.RoleAdmin,
		Status: domain.MembershipActive, CreatedAt: authTestNow.Add(-2 * time.Hour),
	}
	store.memberships[membershipKey{w.merchantPendingID, w.userID}] = domain.Membership{
		MerchantID: w.merchantPendingID, UserID: w.userID, Role: domain.RoleOwner,
		Status: domain.MembershipActive, CreatedAt: authTestNow.Add(-time.Hour),
	}
	store.memberships[membershipKey{w.merchantActiveID, unverifiedID}] = domain.Membership{
		MerchantID: w.merchantActiveID, UserID: unverifiedID, Role: domain.RoleAdmin,
		Status: domain.MembershipActive, CreatedAt: authTestNow,
	}
	store.memberships[membershipKey{w.merchantActiveID, disabledID}] = domain.Membership{
		MerchantID: w.merchantActiveID, UserID: disabledID, Role: domain.RoleAdmin,
		Status: domain.MembershipActive, CreatedAt: authTestNow,
	}
	store.memberships[membershipKey{w.merchantSuspID, suspendedUserID}] = domain.Membership{
		MerchantID: w.merchantSuspID, UserID: suspendedUserID, Role: domain.RoleOwner,
		Status: domain.MembershipActive, CreatedAt: authTestNow,
	}
	store.staff[w.staffID] = domain.PlatformStaff{UserID: w.staffID, Role: domain.PlatformSupport}

	apiKeys := newFakeAPIKeyRepo()
	if err := apiKeys.Create(context.Background(), domain.APIKey{
		ID: uuid.New(), MerchantID: w.merchantActiveID, Kind: domain.APIKeySecret,
		Prefix: authFakeAPIKeyPrefix, Hash: keyHash, Status: domain.APIKeyActive,
	}); err != nil {
		t.Fatalf("seed api key: %v", err)
	}

	users := authUserRepo{s: store}
	memberships := authMembershipRepo{s: store}
	staff := authStaffRepo{s: store}
	merchants := authMerchantRepo{s: store}

	loginUC, err := application.NewLoginUseCase(application.LoginDeps{
		Users:           users,
		Memberships:     memberships,
		Staff:           staff,
		Merchants:       merchants,
		RefreshTokens:   store,
		Hasher:          fakeHasher{},
		Issuer:          tokenIssuer,
		Tokens:          application.RandomOpaqueTokens{},
		IDs:             application.UUIDGen{},
		Clock:           clock,
		RefreshTokenTTL: authRefreshTTL,
	})
	if err != nil {
		t.Fatalf("NewLoginUseCase: %v", err)
	}
	refreshUC, err := application.NewRefreshSessionUseCase(application.RefreshSessionDeps{
		Transactor:      store,
		Issuer:          tokenIssuer,
		Tokens:          application.RandomOpaqueTokens{},
		IDs:             application.UUIDGen{},
		Clock:           clock,
		Cache:           w.cache,
		RefreshTokenTTL: authRefreshTTL,
		GraceWindow:     authGraceWindow,
	})
	if err != nil {
		t.Fatalf("NewRefreshSessionUseCase: %v", err)
	}
	logoutUC := application.NewLogoutUseCase(store, clock)
	reauthUC := application.NewReauthenticateUseCase(users, fakeHasher{}, tokenIssuer, clock)

	auth := httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(apiKeys, merchants, fakeHasher{}, clock),
		application.NewAuthenticateAccessTokenUseCase(tokens.NewAccessTokenVerifier(verifier), users, memberships, staff, merchants),
		clock,
	)
	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess:  auth.RequireAccess,
		RateLimits:     limits,
		JWKS:           keySet,
		Login:          loginUC,
		RefreshSession: refreshUC,
		Logout:         logoutUC,
		Reauthenticate: reauthUC,
		Clock:          clock,
	})
	r.With(auth.RequireAccess(routeStepUp)).Method(routeStepUp.Method, routeStepUp.Pattern, http.HandlerFunc(echoActor))
	w.router = r
	return w
}

func (w *authSessionWorld) do(method, path, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", jsonContentType)
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func (w *authSessionWorld) login(t *testing.T, payload map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal login payload: %v", err)
	}
	return w.do(httpapi.RouteLogin.Method, httpapi.RouteLogin.Pattern, "", string(raw))
}

func (w *authSessionWorld) mustLogin(t *testing.T, payload map[string]any) tokenPairBody {
	t.Helper()
	rec := w.login(t, payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	return decodeTokenPair(t, rec)
}

func (w *authSessionWorld) refresh(t *testing.T, refreshToken string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"refresh_token": refreshToken})
	if err != nil {
		t.Fatalf("marshal refresh payload: %v", err)
	}
	return w.do(httpapi.RouteRefresh.Method, httpapi.RouteRefresh.Pattern, "", string(raw))
}

func (w *authSessionWorld) logout(bearer string) *httptest.ResponseRecorder {
	return w.do(httpapi.RouteLogout.Method, httpapi.RouteLogout.Pattern, bearer, "")
}

func decodeTokenPair(t *testing.T, rec *httptest.ResponseRecorder) tokenPairBody {
	t.Helper()
	var out tokenPairBody
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode token pair: %v body=%s", err, rec.Body)
	}
	return out
}

func TestLogin_DashboardAndPlatform(t *testing.T) {
	t.Parallel()

	t.Run("dashboard default audience and default merchant", func(t *testing.T) {
		t.Parallel()
		w := newAuthSessionWorld(t)

		rec := w.login(t, map[string]any{
			"email":    strings.ToUpper(authFakeLoginEmail),
			"password": authFakePassword,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", cc)
		}
		pair := decodeTokenPair(t, rec)
		if pair.TokenType != "Bearer" || pair.ExpiresIn != int(tokens.AccessTokenTTL/time.Second) ||
			!pair.AuthTime.Equal(authTestNow) || pair.AccessToken == "" || pair.RefreshToken == "" {
			t.Fatalf("token pair = %+v", pair)
		}
		claims, err := w.verifier.Verify(pair.AccessToken, tokens.AudienceDashboard)
		if err != nil {
			t.Fatalf("verify access token: %v", err)
		}
		if claims.Subject != w.userID.String() || claims.MerchantID != w.merchantActiveID.String() ||
			claims.Role != string(domain.RoleAdmin) || !claims.AuthTime.Equal(authTestNow) {
			t.Errorf("claims = %+v", claims)
		}
		if _, err := uuid.Parse(claims.SessionID); err != nil {
			t.Errorf("sid %q is not a UUID: %v", claims.SessionID, err)
		}
		// The access token authenticates protected merchant routes immediately.
		me := w.do(httpapi.RouteMe.Method, httpapi.RouteMe.Pattern, pair.AccessToken, "")
		if me.Code != http.StatusOK || !strings.Contains(me.Body.String(), w.merchantActiveID.String()) {
			t.Fatalf("GET /v1/me status = %d body=%s", me.Code, me.Body)
		}
	})

	t.Run("dashboard explicit pending merchant", func(t *testing.T) {
		t.Parallel()
		w := newAuthSessionWorld(t)

		pair := w.mustLogin(t, map[string]any{
			"email":       authFakeLoginEmail,
			"password":    authFakePassword,
			"audience":    tokens.AudienceDashboard,
			"merchant_id": w.merchantPendingID.String(),
		})
		claims, err := w.verifier.Verify(pair.AccessToken, tokens.AudienceDashboard)
		if err != nil {
			t.Fatalf("verify access token: %v", err)
		}
		if claims.MerchantID != w.merchantPendingID.String() || claims.Role != string(domain.RoleOwner) {
			t.Errorf("claims = %+v, want pending merchant %s owner", claims, w.merchantPendingID)
		}
	})

	t.Run("platform audience", func(t *testing.T) {
		t.Parallel()
		w := newAuthSessionWorld(t)

		pair := w.mustLogin(t, map[string]any{
			"email":    authFakeStaffEmail,
			"password": authFakePassword,
			"audience": tokens.AudiencePlatform,
		})
		claims, err := w.verifier.Verify(pair.AccessToken, tokens.AudiencePlatform)
		if err != nil {
			t.Fatalf("verify platform token: %v", err)
		}
		if claims.Subject != w.staffID.String() || claims.MerchantID != "" || claims.Role != string(domain.PlatformSupport) {
			t.Errorf("claims = %+v", claims)
		}
	})
}

func TestLogin_S1_UnknownEmailWrongPasswordAndIneligibleUsersHaveIdenticalHTTPResponses(t *testing.T) {
	t.Parallel()
	w := newAuthSessionWorld(t)

	attempts := []struct {
		name     string
		email    string
		password string
	}{
		{"unknown email", authFakeUnknownEmail, authFakePassword},
		{"wrong password", authFakeLoginEmail, authFakeWrongPassword},
		{"unverified user", authFakeUnverifiedEmail, authFakePassword},
		{"disabled user", authFakeDisabledEmail, authFakePassword},
		{"suspended merchant", authFakeSuspendedEmail, authFakePassword},
	}

	var baseline string
	for _, tc := range attempts {
		rec := w.login(t, map[string]any{"email": tc.email, "password": tc.password})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401; body=%s", tc.name, rec.Code, rec.Body)
		}
		if ct := rec.Header().Get("Content-Type"); ct != problemContentType {
			t.Errorf("%s: Content-Type = %q, want %q", tc.name, ct, problemContentType)
		}
		if got := problemCode(t, rec); got != codeInvalidPassword {
			t.Errorf("%s: code = %q, want %q", tc.name, got, codeInvalidPassword)
		}
		body := rec.Body.String()
		if baseline == "" {
			baseline = body
		} else if body != baseline {
			t.Errorf("%s: HTTP response body differs from unknown email:\ngot:  %s\nwant: %s", tc.name, body, baseline)
		}
		for _, secret := range []string{tc.email, tc.password, "access_token", "refresh_token"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s: response leaked %q: %s", tc.name, secret, body)
			}
		}
	}
}

func TestLogin_ValidationErrors(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"empty body":            ``,
		"malformed json":        `{`,
		"unknown field":         `{"email":"` + authFakeLoginEmail + `","password":"` + authFakePassword + `","extra":true}`,
		"trailing tokens":       `{"email":"` + authFakeLoginEmail + `","password":"` + authFakePassword + `"}{}`,
		"missing email":         `{"password":"` + authFakePassword + `"}`,
		"malformed email":       `{"email":"not-an-email","password":"` + authFakePassword + `"}`,
		"display name email":    `{"email":"a1 <` + authFakeLoginEmail + `>","password":"` + authFakePassword + `"}`,
		"angle brackets email":  `{"email":"<` + authFakeLoginEmail + `>","password":"` + authFakePassword + `"}`,
		"missing password":      `{"email":"` + authFakeLoginEmail + `"}`,
		"empty password":        `{"email":"` + authFakeLoginEmail + `","password":""}`,
		"password too long":     `{"email":"` + authFakeLoginEmail + `","password":"` + strings.Repeat("p", 129) + `"}`,
		"invalid audience":      `{"email":"` + authFakeLoginEmail + `","password":"` + authFakePassword + `","audience":"other"}`,
		"nil merchant_id":       `{"email":"` + authFakeLoginEmail + `","password":"` + authFakePassword + `","merchant_id":"` + uuid.Nil.String() + `"}`,
		"malformed merchant_id": `{"email":"` + authFakeLoginEmail + `","password":"` + authFakePassword + `","merchant_id":"not-a-uuid"}`,
		"oversized body":        `{"email":"` + authFakeLoginEmail + `","password":"` + authFakePassword + `"` + strings.Repeat(" ", authMaxBodyBytes) + `}`,
		"platform with mid":     `{"email":"` + authFakeStaffEmail + `","password":"` + authFakePassword + `","audience":"iris-platform","merchant_id":"` + uuid.NewString() + `"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newAuthSessionWorld(t)
			rec := w.do(httpapi.RouteLogin.Method, httpapi.RouteLogin.Pattern, "", body)
			if rec.Code != http.StatusBadRequest || problemCode(t, rec) != codeValidationError {
				t.Fatalf("status %d body=%s, want 400 %s", rec.Code, rec.Body, codeValidationError)
			}
			if strings.Contains(rec.Body.String(), authFakePassword) || strings.Contains(rec.Body.String(), authFakeLoginEmail) {
				t.Fatalf("validation error echoed credentials: %s", rec.Body)
			}
		})
	}
}

func TestRefresh_RotatesAndPreservesAuthTime(t *testing.T) {
	t.Parallel()
	w := newAuthSessionWorld(t)

	pair1 := w.mustLogin(t, map[string]any{"email": authFakeLoginEmail, "password": authFakePassword})
	// Advance past the 5-minute step-up window: refresh must keep the original auth_time.
	w.clock.advance(6 * time.Minute)

	rec := w.refresh(t, pair1.RefreshToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	pair2 := decodeTokenPair(t, rec)
	if pair2.TokenType != "Bearer" || pair2.ExpiresIn != int(tokens.AccessTokenTTL/time.Second) {
		t.Fatalf("pair2 metadata = %+v", pair2)
	}
	if pair2.AccessToken == pair1.AccessToken || pair2.RefreshToken == pair1.RefreshToken {
		t.Fatal("refresh did not issue a new token pair")
	}
	if !pair2.AuthTime.Equal(authTestNow) {
		t.Errorf("pair2.AuthTime = %v, want original login time %v", pair2.AuthTime, authTestNow)
	}
	claims, err := w.verifier.Verify(pair2.AccessToken, tokens.AudienceDashboard)
	if err != nil {
		t.Fatalf("verify refreshed token: %v", err)
	}
	if !claims.AuthTime.Equal(authTestNow) {
		t.Errorf("JWT auth_time = %v, want %v", claims.AuthTime, authTestNow)
	}
	// A refreshed token whose original login was >5m ago does not satisfy step-up.
	stepUp := w.do(routeStepUp.Method, routeStepUp.Pattern, pair2.AccessToken, "")
	if stepUp.Code != http.StatusForbidden || problemCode(t, stepUp) != codeReauthRequired {
		t.Fatalf("step-up with refreshed token: status %d body=%s, want 403 %s", stepUp.Code, stepUp.Body, codeReauthRequired)
	}
}

func TestRefresh_InGraceReuseConvergesWithoutRevokingFamily(t *testing.T) {
	t.Parallel()
	w := newAuthSessionWorld(t)

	pair1 := w.mustLogin(t, map[string]any{"email": authFakeLoginEmail, "password": authFakePassword})
	rec2 := w.refresh(t, pair1.RefreshToken)
	if rec2.Code != http.StatusOK {
		t.Fatalf("first refresh status = %d body=%s", rec2.Code, rec2.Body)
	}
	pair2 := decodeTokenPair(t, rec2)

	// Replaying T1 within the 10s grace window returns the exact cached pair.
	w.clock.advance(5 * time.Second)
	replay := w.refresh(t, pair1.RefreshToken)
	if replay.Code != http.StatusOK {
		t.Fatalf("in-grace replay status = %d, want 200; body=%s", replay.Code, replay.Body)
	}
	replayed := decodeTokenPair(t, replay)
	if replayed != pair2 {
		t.Fatalf("in-grace replay = %+v, want %+v", replayed, pair2)
	}

	// Family stays intact: T2 rotates cleanly afterwards.
	rec3 := w.refresh(t, pair2.RefreshToken)
	if rec3.Code != http.StatusOK {
		t.Fatalf("subsequent T2 refresh status = %d, want 200; body=%s", rec3.Code, rec3.Body)
	}
}

func TestRefresh_InGraceCacheMissAnswers409WithoutRevokingFamily(t *testing.T) {
	t.Parallel()
	w := newAuthSessionWorld(t)

	pair1 := w.mustLogin(t, map[string]any{"email": authFakeLoginEmail, "password": authFakePassword})
	t1Row, ok := w.store.tokenByHash(application.HashRefreshToken(pair1.RefreshToken))
	if !ok {
		t.Fatal("T1 row not found in store")
	}

	rec2 := w.refresh(t, pair1.RefreshToken)
	if rec2.Code != http.StatusOK {
		t.Fatalf("first refresh status = %d body=%s", rec2.Code, rec2.Body)
	}
	pair2 := decodeTokenPair(t, rec2)

	// Simulate an API restart or second replica missing the process-local grace cache.
	w.cache.Evict(t1Row.ID)
	w.clock.advance(5 * time.Second)

	conflict := w.refresh(t, pair1.RefreshToken)
	if conflict.Code != http.StatusConflict || problemCode(t, conflict) != codeConcurrentRefresh {
		t.Fatalf("in-grace cache miss: status %d body=%s, want 409 %s", conflict.Code, conflict.Body, codeConcurrentRefresh)
	}

	// Family stays intact: T2 still rotates cleanly.
	rec3 := w.refresh(t, pair2.RefreshToken)
	if rec3.Code != http.StatusOK {
		t.Fatalf("T2 after 409 concurrent_refresh: status %d body=%s, want 200", rec3.Code, rec3.Body)
	}
}

func TestRefresh_PostGraceReuseRevokesFamily(t *testing.T) {
	t.Parallel()
	w := newAuthSessionWorld(t)

	pair1 := w.mustLogin(t, map[string]any{"email": authFakeLoginEmail, "password": authFakePassword})
	rec2 := w.refresh(t, pair1.RefreshToken)
	if rec2.Code != http.StatusOK {
		t.Fatalf("first refresh status = %d body=%s", rec2.Code, rec2.Body)
	}
	pair2 := decodeTokenPair(t, rec2)

	// Advance past the 10s grace window and replay T1: family must be revoked.
	w.clock.advance(authGraceWindow + time.Second)
	reuse := w.refresh(t, pair1.RefreshToken)
	if reuse.Code != http.StatusUnauthorized || problemCode(t, reuse) != codeRefreshTokenReused {
		t.Fatalf("post-grace replay: status %d body=%s, want 401 %s", reuse.Code, reuse.Body, codeRefreshTokenReused)
	}
	if strings.Contains(reuse.Body.String(), pair1.RefreshToken) || strings.Contains(reuse.Body.String(), pair2.RefreshToken) {
		t.Fatalf("reuse error leaked refresh token: %s", reuse.Body)
	}

	// T2 in the same family is now revoked as well.
	afterRevoke := w.refresh(t, pair2.RefreshToken)
	if afterRevoke.Code != http.StatusUnauthorized || problemCode(t, afterRevoke) != codeRefreshTokenReused {
		t.Fatalf("T2 after family revocation: status %d body=%s, want 401 %s", afterRevoke.Code, afterRevoke.Body, codeRefreshTokenReused)
	}
}

func TestRefresh_InvalidExpiredAndRevokedSessionAnswer401InvalidToken(t *testing.T) {
	t.Parallel()

	t.Run("unknown token", func(t *testing.T) {
		t.Parallel()
		w := newAuthSessionWorld(t)
		rec := w.refresh(t, authFakeUnknownRefresh)
		if rec.Code != http.StatusUnauthorized || problemCode(t, rec) != codeInvalidToken {
			t.Fatalf("status %d body=%s, want 401 %s", rec.Code, rec.Body, codeInvalidToken)
		}
	})

	t.Run("expired token", func(t *testing.T) {
		t.Parallel()
		w := newAuthSessionWorld(t)
		pair := w.mustLogin(t, map[string]any{"email": authFakeLoginEmail, "password": authFakePassword})
		w.clock.advance(authRefreshTTL + time.Second)
		rec := w.refresh(t, pair.RefreshToken)
		if rec.Code != http.StatusUnauthorized || problemCode(t, rec) != codeInvalidToken {
			t.Fatalf("status %d body=%s, want 401 %s", rec.Code, rec.Body, codeInvalidToken)
		}
	})

	sessionRevokedCases := map[string]func(*authSessionWorld){
		"disabled user": func(w *authSessionWorld) {
			w.store.mu.Lock()
			defer w.store.mu.Unlock()
			u := w.store.users[w.userID]
			u.Status = domain.UserDisabled
			w.store.users[w.userID] = u
		},
		"removed membership": func(w *authSessionWorld) {
			w.store.mu.Lock()
			defer w.store.mu.Unlock()
			key := membershipKey{w.merchantActiveID, w.userID}
			m := w.store.memberships[key]
			m.Status = domain.MembershipRemoved
			w.store.memberships[key] = m
		},
		"suspended merchant": func(w *authSessionWorld) {
			w.store.mu.Lock()
			defer w.store.mu.Unlock()
			m := w.store.merchants[w.merchantActiveID]
			m.Status = domain.MerchantSuspended
			w.store.merchants[w.merchantActiveID] = m
		},
	}
	for name, mutate := range sessionRevokedCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newAuthSessionWorld(t)
			pair := w.mustLogin(t, map[string]any{"email": authFakeLoginEmail, "password": authFakePassword})
			mutate(w)

			rec := w.refresh(t, pair.RefreshToken)
			if rec.Code != http.StatusUnauthorized || problemCode(t, rec) != codeInvalidToken {
				t.Fatalf("status %d body=%s, want 401 %s", rec.Code, rec.Body, codeInvalidToken)
			}
			// The family was revoked, so a second attempt is detected as reuse.
			retry := w.refresh(t, pair.RefreshToken)
			if retry.Code != http.StatusUnauthorized || problemCode(t, retry) != codeRefreshTokenReused {
				t.Fatalf("retry status %d body=%s, want 401 %s", retry.Code, retry.Body, codeRefreshTokenReused)
			}
		})
	}
}

func TestRefresh_ValidationErrors(t *testing.T) {
	t.Parallel()

	const shortRefresh = "short-token"
	oversizedRefresh := strings.Repeat("t", 513)
	cases := map[string]string{
		"empty body":      ``,
		"malformed json":  `{`,
		"unknown field":   `{"refresh_token":"` + authFakeUnknownRefresh + `","extra":1}`,
		"trailing tokens": `{"refresh_token":"` + authFakeUnknownRefresh + `"}{}`,
		"missing token":   `{}`,
		"token too short": `{"refresh_token":"` + shortRefresh + `"}`,
		"token too long":  `{"refresh_token":"` + oversizedRefresh + `"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newAuthSessionWorld(t)
			rec := w.do(httpapi.RouteRefresh.Method, httpapi.RouteRefresh.Pattern, "", body)
			if rec.Code != http.StatusBadRequest || problemCode(t, rec) != codeValidationError {
				t.Fatalf("status %d body=%s, want 400 %s", rec.Code, rec.Body, codeValidationError)
			}
			answered := rec.Body.String()
			for _, token := range []string{authFakeUnknownRefresh, shortRefresh, oversizedRefresh} {
				if strings.Contains(answered, token) {
					t.Fatalf("validation error echoed the refresh token: %s", rec.Body)
				}
			}
		})
	}
}

func TestLogout_RevokesFamilyIsIdempotentAndLeavesOtherSessionsIntact(t *testing.T) {
	t.Parallel()
	w := newAuthSessionWorld(t)

	session1 := w.mustLogin(t, map[string]any{"email": authFakeLoginEmail, "password": authFakePassword})
	session2 := w.mustLogin(t, map[string]any{"email": authFakeLoginEmail, "password": authFakePassword})
	platformSession := w.mustLogin(t, map[string]any{
		"email":    authFakeStaffEmail,
		"password": authFakePassword,
		"audience": tokens.AudiencePlatform,
	})

	first := w.logout(session1.AccessToken)
	if first.Code != http.StatusNoContent {
		t.Fatalf("first logout status = %d, want 204; body=%s", first.Code, first.Body)
	}
	// Idempotent: a second logout on the same session still answers 204.
	second := w.logout(session1.AccessToken)
	if second.Code != http.StatusNoContent {
		t.Fatalf("second logout status = %d, want 204; body=%s", second.Code, second.Body)
	}

	// Session 1's refresh family is revoked.
	revoked := w.refresh(t, session1.RefreshToken)
	if revoked.Code != http.StatusUnauthorized || problemCode(t, revoked) != codeRefreshTokenReused {
		t.Fatalf("refresh after logout: status %d body=%s, want 401 %s", revoked.Code, revoked.Body, codeRefreshTokenReused)
	}
	// Session 2 of the same user still refreshes cleanly.
	other := w.refresh(t, session2.RefreshToken)
	if other.Code != http.StatusOK {
		t.Fatalf("other session refresh status = %d, want 200; body=%s", other.Code, other.Body)
	}

	// Platform user logout also works and revokes only that session family.
	platOut := w.logout(platformSession.AccessToken)
	if platOut.Code != http.StatusNoContent {
		t.Fatalf("platform logout status = %d, want 204; body=%s", platOut.Code, platOut.Body)
	}
	platRefresh := w.refresh(t, platformSession.RefreshToken)
	if platRefresh.Code != http.StatusUnauthorized || problemCode(t, platRefresh) != codeRefreshTokenReused {
		t.Fatalf("platform refresh after logout: status %d body=%s, want 401 %s", platRefresh.Code, platRefresh.Body, codeRefreshTokenReused)
	}
}

func TestLogout_Refusals(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		bearer   func(*authSessionWorld, *testing.T) string
		wantCode int
		problem  string
	}{
		"no credentials": {
			bearer:   func(*authSessionWorld, *testing.T) string { return "" },
			wantCode: http.StatusUnauthorized, problem: codeMissingCredentials,
		},
		"invalid access token": {
			bearer:   func(*authSessionWorld, *testing.T) string { return fakeUnknownAccessJWT },
			wantCode: http.StatusUnauthorized, problem: codeInvalidToken,
		},
		"api key refused on self route": {
			bearer:   func(w *authSessionWorld, _ *testing.T) string { return w.apiKeyToken },
			wantCode: http.StatusForbidden, problem: codeInsufficientScope,
		},
		"non-uuid session id": {
			bearer: func(w *authSessionWorld, t *testing.T) string {
				tok, err := w.issuer.Issue(tokens.Claims{
					Subject: w.userID.String(), Audience: tokens.AudienceDashboard,
					MerchantID: w.merchantActiveID.String(), Role: string(domain.RoleAdmin),
					SessionID: authFakeSessionID, AuthTime: authTestNow,
				})
				if err != nil {
					t.Fatalf("issue token: %v", err)
				}
				return tok
			},
			wantCode: http.StatusUnauthorized, problem: codeInvalidToken,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newAuthSessionWorld(t)
			rec := w.logout(tc.bearer(w, t))
			if rec.Code != tc.wantCode || problemCode(t, rec) != tc.problem {
				t.Fatalf("status %d body=%s, want %d %s", rec.Code, rec.Body, tc.wantCode, tc.problem)
			}
		})
	}
}
