package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/gracecache"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Named fake fixtures and codes for the switch-merchant HTTP handler tests.
// None is a real credential, key, token or email; signing keys are generated
// per test.
const (
	switchRouteSecretKeyPrefix     = "swsecprefix00001" // gitleaks:allow fixture: not a real API key
	switchRouteRestrictedKeyPrefix = "swrstprefix00001" // gitleaks:allow fixture: not a real API key
	switchRoutePubKeyPrefix        = "swpubprefix00001" // gitleaks:allow fixture: not a real API key
	switchRouteKeySecret           = "fixture-switch-key-secret"
	switchRoutePassword            = "fixture-switch-password"
	switchRouteUserEmail           = "switch.user@example.test"
	switchRouteStaffEmail          = "switch.staff@example.test"
	switchRouteForeignEmail        = "switch.foreign@example.test"

	switchRouteDocSource    = "50000000000001"
	switchRouteDocActive    = "50000000000002"
	switchRouteDocPending   = "50000000000003"
	switchRouteDocSuspended = "50000000000004"
	switchRouteDocRemoved   = "50000000000005"
	switchRouteDocForeign   = "50000000000006"

	switchRouteCodeMissingCreds      = "missing_credentials"
	switchRouteCodeInvalidToken      = "invalid_token"
	switchRouteCodeInsufficientScope = "insufficient_scope"
	switchRouteCodeWrongAudience     = "wrong_audience"
	switchRouteCodeValidationError   = "validation_error"
	switchRouteCodeNotFound          = "not_found"
	switchRouteCodeMerchantNotActive = "merchant_not_active"
	switchRouteCodeInternal          = "internal"
	switchRouteMaxBodyBytes          = 4 << 10
)

var (
	switchRouteNow       = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	errSwitchRouteTxDown = errors.New("session store unavailable")
)

type switchRouteTxWrapper struct {
	inner    *authSessionStore
	txErr    error
	beforeTx func(*authSessionStore)
}

func (w *switchRouteTxWrapper) InSessionTx(ctx context.Context, fn func(context.Context, application.SessionTx) error) error {
	if w.txErr != nil {
		return w.txErr
	}
	if w.beforeTx != nil {
		w.beforeTx(w.inner)
	}
	return w.inner.InSessionTx(ctx, fn)
}

type switchRouteWorld struct {
	router            http.Handler
	clock             *mutableClock
	store             *authSessionStore
	tx                *switchRouteTxWrapper
	verifier          *tokens.Verifier
	sourceMerchantID  uuid.UUID
	activeMerchantID  uuid.UUID
	pendingMerchantID uuid.UUID
	suspendMerchantID uuid.UUID
	removedMerchantID uuid.UUID
	foreignMerchantID uuid.UUID
	userID            uuid.UUID
	staffID           uuid.UUID
	secretKey         string
	restrictedKey     string
	publishableKey    string
}

func newSwitchRouteWorld(t *testing.T) *switchRouteWorld {
	t.Helper()

	clock := &mutableClock{t: switchRouteNow}
	activeKey := newSigningKey(t, authKIDActive, nil)
	keySet, err := tokens.ParseKeySet(signingKeysJSON(t, activeKey), authKIDActive, clock.Now())
	if err != nil {
		t.Fatalf("ParseKeySet: %v", err)
	}
	issuer := tokens.NewIssuer(keySet, tokens.WithClock(clock.Now))
	verifier := tokens.NewVerifier(keySet, tokens.WithClock(clock.Now))
	tokenIssuer := tokens.NewAccessTokenIssuer(issuer)

	pwHash, err := fakeHasher{}.Hash(switchRoutePassword)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	keyHash, err := fakeHasher{}.Hash(switchRouteKeySecret)
	if err != nil {
		t.Fatalf("hash api key: %v", err)
	}

	store := newAuthSessionStore()
	tx := &switchRouteTxWrapper{inner: store}
	w := &switchRouteWorld{
		clock:             clock,
		store:             store,
		tx:                tx,
		verifier:          verifier,
		sourceMerchantID:  uuid.New(),
		activeMerchantID:  uuid.New(),
		pendingMerchantID: uuid.New(),
		suspendMerchantID: uuid.New(),
		removedMerchantID: uuid.New(),
		foreignMerchantID: uuid.New(),
		userID:            uuid.New(),
		staffID:           uuid.New(),
		secretKey:         domain.FormatToken(switchRouteSecretKeyPrefix, switchRouteKeySecret),
		restrictedKey:     domain.RestrictedTokenScheme + "_" + switchRouteRestrictedKeyPrefix + "." + switchRouteKeySecret,
		publishableKey:    domain.PublishableTokenScheme + "_" + switchRoutePubKeyPrefix,
	}

	for _, m := range []domain.Merchant{
		{ID: w.sourceMerchantID, LegalName: "Source Co", Document: switchRouteDocSource, ContactEmail: "source@example.test", Status: domain.MerchantActive, CreatedAt: switchRouteNow},
		{ID: w.activeMerchantID, LegalName: "Active Target Co", Document: switchRouteDocActive, ContactEmail: "active.target@example.test", Status: domain.MerchantActive, CreatedAt: switchRouteNow},
		{ID: w.pendingMerchantID, LegalName: "Pending Target Co", Document: switchRouteDocPending, ContactEmail: "pending.target@example.test", Status: domain.MerchantPending, CreatedAt: switchRouteNow},
		{ID: w.suspendMerchantID, LegalName: "Suspended Target Co", Document: switchRouteDocSuspended, ContactEmail: "suspended.target@example.test", Status: domain.MerchantSuspended, CreatedAt: switchRouteNow},
		{ID: w.removedMerchantID, LegalName: "Removed Target Co", Document: switchRouteDocRemoved, ContactEmail: "removed.target@example.test", Status: domain.MerchantActive, CreatedAt: switchRouteNow},
		{ID: w.foreignMerchantID, LegalName: "Foreign Target Co", Document: switchRouteDocForeign, ContactEmail: "foreign.target@example.test", Status: domain.MerchantActive, CreatedAt: switchRouteNow},
	} {
		store.merchants[m.ID] = m
	}

	verifiedAt := switchRouteNow.Add(-time.Hour)
	foreignID := uuid.New()
	store.users[w.userID] = domain.User{
		ID: w.userID, Email: switchRouteUserEmail, Status: domain.UserActive,
		PasswordHash: pwHash, EmailVerifiedAt: &verifiedAt,
	}
	store.users[w.staffID] = domain.User{
		ID: w.staffID, Email: switchRouteStaffEmail, Status: domain.UserActive,
		PasswordHash: pwHash, EmailVerifiedAt: &verifiedAt,
	}
	store.users[foreignID] = domain.User{
		ID: foreignID, Email: switchRouteForeignEmail, Status: domain.UserActive,
		PasswordHash: pwHash, EmailVerifiedAt: &verifiedAt,
	}

	store.memberships[membershipKey{w.sourceMerchantID, w.userID}] = domain.Membership{
		MerchantID: w.sourceMerchantID, UserID: w.userID, Role: domain.RoleAdmin,
		Status: domain.MembershipActive, CreatedAt: switchRouteNow.Add(-3 * time.Hour),
	}
	store.memberships[membershipKey{w.activeMerchantID, w.userID}] = domain.Membership{
		MerchantID: w.activeMerchantID, UserID: w.userID, Role: domain.RoleDeveloper,
		Status: domain.MembershipActive, CreatedAt: switchRouteNow.Add(-2 * time.Hour),
	}
	store.memberships[membershipKey{w.pendingMerchantID, w.userID}] = domain.Membership{
		MerchantID: w.pendingMerchantID, UserID: w.userID, Role: domain.RoleViewer,
		Status: domain.MembershipActive, CreatedAt: switchRouteNow.Add(-time.Hour),
	}
	store.memberships[membershipKey{w.suspendMerchantID, w.userID}] = domain.Membership{
		MerchantID: w.suspendMerchantID, UserID: w.userID, Role: domain.RoleOwner,
		Status: domain.MembershipActive, CreatedAt: switchRouteNow.Add(-time.Hour),
	}
	store.memberships[membershipKey{w.removedMerchantID, w.userID}] = domain.Membership{
		MerchantID: w.removedMerchantID, UserID: w.userID, Role: domain.RoleAdmin,
		Status: domain.MembershipRemoved, CreatedAt: switchRouteNow.Add(-time.Hour),
	}
	store.memberships[membershipKey{w.foreignMerchantID, foreignID}] = domain.Membership{
		MerchantID: w.foreignMerchantID, UserID: foreignID, Role: domain.RoleOwner,
		Status: domain.MembershipActive, CreatedAt: switchRouteNow.Add(-time.Hour),
	}
	store.staff[w.staffID] = domain.PlatformStaff{UserID: w.staffID, Role: domain.PlatformAdmin}

	apiKeys := newFakeAPIKeyRepo()
	for _, k := range []domain.APIKey{
		{ID: uuid.New(), MerchantID: w.sourceMerchantID, Kind: domain.APIKeySecret, Prefix: switchRouteSecretKeyPrefix, Hash: keyHash, Status: domain.APIKeyActive},
		{ID: uuid.New(), MerchantID: w.sourceMerchantID, Kind: domain.APIKeyRestricted, Prefix: switchRouteRestrictedKeyPrefix, Hash: keyHash, Status: domain.APIKeyActive, Scopes: []string{string(domain.PermPaymentsRead)}},
		{ID: uuid.New(), MerchantID: w.sourceMerchantID, Kind: domain.APIKeyPublishable, Prefix: switchRoutePubKeyPrefix, Status: domain.APIKeyActive},
	} {
		if err := apiKeys.Create(context.Background(), k); err != nil {
			t.Fatalf("seed api key: %v", err)
		}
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
		Cache:           gracecache.New(0),
		RefreshTokenTTL: authRefreshTTL,
		GraceWindow:     authGraceWindow,
	})
	if err != nil {
		t.Fatalf("NewRefreshSessionUseCase: %v", err)
	}
	logoutUC := application.NewLogoutUseCase(store, clock)
	switchUC := application.NewSwitchMerchantUseCase(application.SwitchMerchantDeps{
		Transactor: tx,
		Issuer:     tokenIssuer,
		Tokens:     application.RandomOpaqueTokens{},
		IDs:        application.UUIDGen{},
		Clock:      clock,
	})

	auth := httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(apiKeys, merchants, fakeHasher{}, clock),
		application.NewAuthenticateAccessTokenUseCase(tokens.NewAccessTokenVerifier(verifier), users, memberships, staff, merchants),
		clock,
	)
	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess:  auth.RequireAccess,
		RateLimits:     unlimitedRateLimits(),
		Login:          loginUC,
		RefreshSession: refreshUC,
		Logout:         logoutUC,
		SwitchMerchant: switchUC,
		Clock:          clock,
	})
	w.router = r
	return w
}

func (w *switchRouteWorld) do(method, path, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != "" {
		req.Header.Set("Content-Type", jsonContentType)
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func (w *switchRouteWorld) mustLogin(t *testing.T, email, audience string, merchantID uuid.UUID) tokenPairBody {
	t.Helper()
	payload := map[string]any{
		"email":    email,
		"password": switchRoutePassword,
		"audience": audience,
	}
	if merchantID != uuid.Nil {
		payload["merchant_id"] = merchantID.String()
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal login payload: %v", err)
	}
	rec := w.do(httpapi.RouteLogin.Method, httpapi.RouteLogin.Pattern, "", string(raw))
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	return decodeTokenPair(t, rec)
}

func (w *switchRouteWorld) switchMerchant(bearer, body string) *httptest.ResponseRecorder {
	return w.do(httpapi.RouteSwitchMerchant.Method, httpapi.RouteSwitchMerchant.Pattern, bearer, body)
}

func (w *switchRouteWorld) switchTargetBody(t *testing.T, target uuid.UUID) string {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"target_merchant_id": target.String()})
	if err != nil {
		t.Fatalf("marshal switch target payload: %v", err)
	}
	return string(raw)
}

func (w *switchRouteWorld) refresh(t *testing.T, refreshToken string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"refresh_token": refreshToken})
	if err != nil {
		t.Fatalf("marshal refresh payload: %v", err)
	}
	return w.do(httpapi.RouteRefresh.Method, httpapi.RouteRefresh.Pattern, "", string(raw))
}

func switchRouteAssertProblem(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, wantStatus, rec.Body)
	}
	var p contracts.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem: %v body=%s", err, rec.Body)
	}
	if p.Code == nil || *p.Code != wantCode {
		t.Fatalf("problem code = %v, want %q; body=%s", p.Code, wantCode, rec.Body)
	}
}

// ---------- declaration test ----------

func TestSwitchMerchantRoute_Declaration(t *testing.T) {
	t.Parallel()

	spec := httpapi.RouteSwitchMerchant
	if spec.Method != http.MethodPost || spec.Pattern != "/v1/auth/switch-merchant" {
		t.Fatalf("route = %s %s, want POST /v1/auth/switch-merchant", spec.Method, spec.Pattern)
	}
	if spec.TenantScope != httproute.ScopeSelf {
		t.Fatalf("TenantScope = %q, want %q", spec.TenantScope, httproute.ScopeSelf)
	}
	if spec.Access != httproute.Authenticated() {
		t.Fatalf("Access = %v, want Authenticated()", spec.Access)
	}
	if spec.RequireStepUp {
		t.Fatal("RequireStepUp = true, want false")
	}
	if !slices.Contains(httpapi.Routes(), spec) {
		t.Fatal("RouteSwitchMerchant is not exported in httpapi.Routes()")
	}
}

// ---------- success flows ----------

func TestSwitchMerchant_SuccessIssuesNewTokenPairAndRevokesOldFamily(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		target   func(*switchRouteWorld) uuid.UUID
		wantRole domain.Role
	}{
		"active target merchant": {
			target:   func(w *switchRouteWorld) uuid.UUID { return w.activeMerchantID },
			wantRole: domain.RoleDeveloper,
		},
		"pending target merchant (decision 15)": {
			target:   func(w *switchRouteWorld) uuid.UUID { return w.pendingMerchantID },
			wantRole: domain.RoleViewer,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newSwitchRouteWorld(t)
			oldPair := w.mustLogin(t, switchRouteUserEmail, tokens.AudienceDashboard, w.sourceMerchantID)
			oldClaims, err := w.verifier.Verify(oldPair.AccessToken, tokens.AudienceDashboard)
			if err != nil {
				t.Fatalf("verify old token: %v", err)
			}

			// Advance past the step-up window to prove auth_time is preserved,
			// not refreshed, when switching merchants.
			w.clock.advance(authPreviousAuthAge)
			targetID := tc.target(w)

			rec := w.switchMerchant(oldPair.AccessToken, w.switchTargetBody(t, targetID))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", cc)
			}
			newPair := decodeTokenPair(t, rec)
			if newPair.TokenType != string(contracts.TokenPairTokenTypeBearer) ||
				newPair.ExpiresIn != int(tokens.AccessTokenTTL/time.Second) ||
				!newPair.AuthTime.Equal(switchRouteNow) ||
				newPair.AccessToken == "" || newPair.AccessToken == oldPair.AccessToken ||
				newPair.RefreshToken == "" || newPair.RefreshToken == oldPair.RefreshToken {
				t.Fatalf("unexpected token pair: %+v", newPair)
			}

			newClaims, err := w.verifier.Verify(newPair.AccessToken, tokens.AudienceDashboard)
			if err != nil {
				t.Fatalf("verify new token: %v", err)
			}
			if newClaims.Subject != w.userID.String() ||
				newClaims.MerchantID != targetID.String() ||
				newClaims.Role != string(tc.wantRole) ||
				!newClaims.AuthTime.Equal(switchRouteNow) ||
				newClaims.SessionID == oldClaims.SessionID {
				t.Fatalf("new claims = %+v, want merchant=%s role=%s auth_time=%v new sid (old %s)",
					newClaims, targetID, tc.wantRole, switchRouteNow, oldClaims.SessionID)
			}
			if _, err := uuid.Parse(newClaims.SessionID); err != nil {
				t.Fatalf("new sid %q is not a UUID: %v", newClaims.SessionID, err)
			}

			// The new access token resolves the target merchant on /v1/me.
			me := w.do(httpapi.RouteMe.Method, httpapi.RouteMe.Pattern, newPair.AccessToken, "")
			if me.Code != http.StatusOK || !strings.Contains(me.Body.String(), targetID.String()) {
				t.Fatalf("GET /v1/me status = %d body=%s", me.Code, me.Body)
			}

			// The old refresh family is revoked; presenting its token is reuse.
			oldRefresh := w.refresh(t, oldPair.RefreshToken)
			switchRouteAssertProblem(t, oldRefresh, http.StatusUnauthorized, codeRefreshTokenReused)

			// The new refresh token rotates cleanly on the target merchant.
			rotatedRec := w.refresh(t, newPair.RefreshToken)
			if rotatedRec.Code != http.StatusOK {
				t.Fatalf("refresh new token status = %d, want 200; body=%s", rotatedRec.Code, rotatedRec.Body)
			}
			rotatedPair := decodeTokenPair(t, rotatedRec)
			rotatedClaims, err := w.verifier.Verify(rotatedPair.AccessToken, tokens.AudienceDashboard)
			if err != nil {
				t.Fatalf("verify rotated token: %v", err)
			}
			if rotatedClaims.MerchantID != targetID.String() || rotatedClaims.SessionID != newClaims.SessionID {
				t.Fatalf("rotated claims = %+v, want merchant=%s sid=%s", rotatedClaims, targetID, newClaims.SessionID)
			}
		})
	}
}

// ---------- access control, validation and error mapping ----------

func TestSwitchMerchant_AccessControlAndErrorMapping(t *testing.T) {
	t.Parallel()

	w := newSwitchRouteWorld(t)
	pair := w.mustLogin(t, switchRouteUserEmail, tokens.AudienceDashboard, w.sourceMerchantID)
	platformPair := w.mustLogin(t, switchRouteStaffEmail, tokens.AudiencePlatform, uuid.Nil)
	activeBody := w.switchTargetBody(t, w.activeMerchantID)

	cases := []struct {
		name       string
		bearer     string
		body       string
		wantStatus int
		wantCode   string
	}{
		{"anonymous", "", activeBody, http.StatusUnauthorized, switchRouteCodeMissingCreds},
		{"malformed jwt", "not-a-jwt", activeBody, http.StatusUnauthorized, switchRouteCodeInvalidToken},
		{"secret key denied", w.secretKey, activeBody, http.StatusForbidden, switchRouteCodeInsufficientScope},
		{"restricted key denied", w.restrictedKey, activeBody, http.StatusForbidden, switchRouteCodeInsufficientScope},
		{"publishable key denied", w.publishableKey, activeBody, http.StatusForbidden, switchRouteCodeInsufficientScope},
		{"platform token denied", platformPair.AccessToken, activeBody, http.StatusForbidden, switchRouteCodeWrongAudience},
		{"empty body", pair.AccessToken, "", http.StatusBadRequest, switchRouteCodeValidationError},
		{"missing target_merchant_id", pair.AccessToken, `{}`, http.StatusBadRequest, switchRouteCodeValidationError},
		{"invalid uuid", pair.AccessToken, `{"target_merchant_id":"not-a-uuid"}`, http.StatusBadRequest, switchRouteCodeValidationError},
		{"nil uuid", pair.AccessToken, `{"target_merchant_id":"` + uuid.Nil.String() + `"}`, http.StatusBadRequest, switchRouteCodeValidationError},
		{"unknown field", pair.AccessToken, `{"target_merchant_id":"` + w.activeMerchantID.String() + `","extra":true}`, http.StatusBadRequest, switchRouteCodeValidationError},
		{"trailing json", pair.AccessToken, activeBody + ` {}`, http.StatusBadRequest, switchRouteCodeValidationError},
		{"oversized body", pair.AccessToken, strings.Repeat(" ", switchRouteMaxBodyBytes) + activeBody, http.StatusBadRequest, switchRouteCodeValidationError},
		{"invalid utf-8", pair.AccessToken, "{\"target_merchant_id\":\"\xff\"}", http.StatusBadRequest, switchRouteCodeValidationError},
		{"same merchant", pair.AccessToken, w.switchTargetBody(t, w.sourceMerchantID), http.StatusBadRequest, switchRouteCodeValidationError},
		{"suspended merchant", pair.AccessToken, w.switchTargetBody(t, w.suspendMerchantID), http.StatusForbidden, switchRouteCodeMerchantNotActive},
		{"non-existent merchant", pair.AccessToken, w.switchTargetBody(t, uuid.New()), http.StatusNotFound, switchRouteCodeNotFound},
		{"non-member foreign merchant", pair.AccessToken, w.switchTargetBody(t, w.foreignMerchantID), http.StatusNotFound, switchRouteCodeNotFound},
		{"removed membership", pair.AccessToken, w.switchTargetBody(t, w.removedMerchantID), http.StatusNotFound, switchRouteCodeNotFound},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			switchRouteAssertProblem(t, w.switchMerchant(tc.bearer, tc.body), tc.wantStatus, tc.wantCode)
		})
	}
}

func TestSwitchMerchant_SessionStateAndInternalErrors(t *testing.T) {
	t.Parallel()

	t.Run("logged out session answers 401 invalid_token", func(t *testing.T) {
		t.Parallel()
		w := newSwitchRouteWorld(t)
		pair := w.mustLogin(t, switchRouteUserEmail, tokens.AudienceDashboard, w.sourceMerchantID)
		logout := w.do(httpapi.RouteLogout.Method, httpapi.RouteLogout.Pattern, pair.AccessToken, "")
		if logout.Code != http.StatusNoContent {
			t.Fatalf("logout status = %d, want 204", logout.Code)
		}
		rec := w.switchMerchant(pair.AccessToken, w.switchTargetBody(t, w.activeMerchantID))
		switchRouteAssertProblem(t, rec, http.StatusUnauthorized, switchRouteCodeInvalidToken)
	})

	t.Run("expired session answers 401 invalid_token", func(t *testing.T) {
		t.Parallel()
		w := newSwitchRouteWorld(t)
		pair := w.mustLogin(t, switchRouteUserEmail, tokens.AudienceDashboard, w.sourceMerchantID)
		w.clock.advance(authRefreshTTL)
		rec := w.switchMerchant(pair.AccessToken, w.switchTargetBody(t, w.activeMerchantID))
		switchRouteAssertProblem(t, rec, http.StatusUnauthorized, switchRouteCodeInvalidToken)
	})

	t.Run("user disabled under transaction answers 401 invalid_token", func(t *testing.T) {
		t.Parallel()
		w := newSwitchRouteWorld(t)
		pair := w.mustLogin(t, switchRouteUserEmail, tokens.AudienceDashboard, w.sourceMerchantID)
		hookRan := false
		w.tx.beforeTx = func(s *authSessionStore) {
			hookRan = true
			s.mu.Lock()
			defer s.mu.Unlock()
			u := s.users[w.userID]
			u.Status = domain.UserDisabled
			s.users[w.userID] = u
		}
		rec := w.switchMerchant(pair.AccessToken, w.switchTargetBody(t, w.activeMerchantID))
		switchRouteAssertProblem(t, rec, http.StatusUnauthorized, switchRouteCodeInvalidToken)
		if !hookRan {
			t.Fatal("beforeTx hook did not run; request did not reach the handler")
		}
	})

	t.Run("storage error answers 500 internal without leaking details", func(t *testing.T) {
		t.Parallel()
		w := newSwitchRouteWorld(t)
		pair := w.mustLogin(t, switchRouteUserEmail, tokens.AudienceDashboard, w.sourceMerchantID)
		w.tx.txErr = errSwitchRouteTxDown
		rec := w.switchMerchant(pair.AccessToken, w.switchTargetBody(t, w.activeMerchantID))
		switchRouteAssertProblem(t, rec, http.StatusInternalServerError, switchRouteCodeInternal)
		body := rec.Body.String()
		for _, secret := range []string{errSwitchRouteTxDown.Error(), pair.AccessToken, pair.RefreshToken, switchRouteUserEmail} {
			if strings.Contains(body, secret) {
				t.Fatalf("500 response body leaks %q: %s", secret, body)
			}
		}
	})
}

// ---------- logging hygiene ----------

func TestSwitchMerchant_ProblemLogUsesRoutePatternAndNoSecrets(t *testing.T) {
	var logBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	t.Run("404 problem log uses route pattern and no secrets", func(t *testing.T) {
		logBuf.Reset()
		w := newSwitchRouteWorld(t)
		pair := w.mustLogin(t, switchRouteUserEmail, tokens.AudienceDashboard, w.sourceMerchantID)

		rec := w.switchMerchant(pair.AccessToken, w.switchTargetBody(t, w.foreignMerchantID))
		switchRouteAssertProblem(t, rec, http.StatusNotFound, switchRouteCodeNotFound)

		logs := logBuf.String()
		if !strings.Contains(logs, `"path":"`+httpapi.RouteSwitchMerchant.Pattern+`"`) {
			t.Fatalf("problem log missing route pattern %q: %s", httpapi.RouteSwitchMerchant.Pattern, logs)
		}
		for _, secret := range []string{pair.AccessToken, pair.RefreshToken, switchRouteUserEmail} {
			if strings.Contains(logs, secret) {
				t.Fatalf("problem log leaks %q: %s", secret, logs)
			}
		}
	})

	t.Run("200 success logs neither old nor new tokens or email", func(t *testing.T) {
		logBuf.Reset()
		w := newSwitchRouteWorld(t)
		pair := w.mustLogin(t, switchRouteUserEmail, tokens.AudienceDashboard, w.sourceMerchantID)

		rec := w.switchMerchant(pair.AccessToken, w.switchTargetBody(t, w.activeMerchantID))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body)
		}
		newPair := decodeTokenPair(t, rec)

		logs := logBuf.String()
		for _, secret := range []string{pair.AccessToken, pair.RefreshToken, newPair.AccessToken, newPair.RefreshToken, switchRouteUserEmail} {
			if strings.Contains(logs, secret) {
				t.Fatalf("200 log leaks %q: %s", secret, logs)
			}
		}
	})

	t.Run("500 internal error logs err without tokens or email", func(t *testing.T) {
		logBuf.Reset()
		w := newSwitchRouteWorld(t)
		pair := w.mustLogin(t, switchRouteUserEmail, tokens.AudienceDashboard, w.sourceMerchantID)
		w.tx.txErr = errSwitchRouteTxDown

		rec := w.switchMerchant(pair.AccessToken, w.switchTargetBody(t, w.activeMerchantID))
		switchRouteAssertProblem(t, rec, http.StatusInternalServerError, switchRouteCodeInternal)

		logs := logBuf.String()
		if !strings.Contains(logs, errSwitchRouteTxDown.Error()) {
			t.Fatalf("500 log missing internal error %q: %s", errSwitchRouteTxDown.Error(), logs)
		}
		for _, secret := range []string{pair.AccessToken, pair.RefreshToken, switchRouteUserEmail} {
			if strings.Contains(logs, secret) {
				t.Fatalf("500 log leaks %q: %s", secret, logs)
			}
		}
	})
}
