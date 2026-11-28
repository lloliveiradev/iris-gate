package httpapi_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Fake values of the JWKS and re-authentication tests. None is a real
// password or key; the signing keys are generated per test.
const (
	authFakePassword      = "fixture-password-correct"
	authFakeWrongPassword = "fixture-password-wrong"
	authFakeSessionID     = "fixture-session-0001"
	authKIDExpired        = "fixture-kid-expired"
	authKIDPrevious       = "fixture-kid-previous"
	authKIDActive         = "fixture-kid-active"
	authPreviousAuthAge   = 10 * time.Minute
	codeInvalidPassword   = "invalid_credentials"
	codeInvalidBody       = "invalid_body"
	codeReauthRequired    = "reauthentication_required"
	jsonContentType       = "application/json"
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
}
