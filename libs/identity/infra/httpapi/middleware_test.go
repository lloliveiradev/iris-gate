package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Fake credentials of the access tests. None is a real key or token.
const (
	fakeKeySecret          = "fixture-key-secret"
	fakeUnknownAccessJWT   = "fixture.unknown.jwt"
	fakeScopeReason        = "test route outside tenant isolation"
	fakeRequestIDHeader    = "X-Request-Id"
	fakeRequestID          = "req-fixture-0001"
	principalActorHeader   = "X-Test-Actor"
	publishableKeyPrefix   = "pfxpublishable00"
	staleAuthAge           = 10 * time.Minute
	freshAuthAge           = time.Minute
	problemContentType     = "application/problem+json"
	codeInvalidCredential  = "invalid_credentials"
	codeInvalidToken       = "invalid_token"
	codeMissingCredentials = "missing_credentials"
	codeRevokedKey         = "revoked"
	codeInternalError      = "internal"
	// malformedProblem stands for an error answer that is not a well-formed
	// problem document.
	malformedProblem = "malformed problem body"
)

var (
	accessTestNow   = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	errKeyStoreDown = errors.New("api key store unavailable")
)

// ---------- fakes for the access-token side ----------

type fakeTokenVerifier map[domain.Audience]map[string]application.AccessTokenClaims

func (v fakeTokenVerifier) Verify(token string, audience domain.Audience) (application.AccessTokenClaims, error) {
	claims, ok := v[audience][token]
	if !ok {
		return application.AccessTokenClaims{}, domain.ErrAccessTokenInvalid
	}
	return claims, nil
}

type fakeUserRepo struct {
	application.UserRepo
	byID map[uuid.UUID]domain.User
}

func (r fakeUserRepo) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	u, ok := r.byID[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

type membershipKey struct{ merchantID, userID uuid.UUID }

type fakeMembershipRepo struct {
	application.MembershipRepo
	byKey map[membershipKey]domain.Membership
}

func (r fakeMembershipRepo) Get(_ context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	m, ok := r.byKey[membershipKey{merchantID, userID}]
	if !ok {
		return domain.Membership{}, domain.ErrMembershipNotFound
	}
	return m, nil
}

type fakeStaffRepo struct {
	application.PlatformStaffRepo
	byUser map[uuid.UUID]domain.PlatformStaff
}

func (r fakeStaffRepo) GetByUserID(_ context.Context, userID uuid.UUID) (domain.PlatformStaff, error) {
	s, ok := r.byUser[userID]
	if !ok {
		return domain.PlatformStaff{}, domain.ErrPlatformStaffNotFound
	}
	return s, nil
}

// ---------- the routes under test ----------

// The access tests mount one route per kind of declaration the registry will
// hold in phase 08. Only /v1/me exists in production today; the others stand
// for the payment, key, member, audit, platform and session routes.
var (
	routePaymentsWrite = httproute.RouteSpec{
		Method: http.MethodPost, Pattern: "/test/payments", TenantScope: httproute.ScopeTenant,
		Access: httproute.Merchant(string(domain.PermPaymentsWrite)),
	}
	routePaymentsRead = httproute.RouteSpec{
		Method: http.MethodGet, Pattern: "/test/payments", TenantScope: httproute.ScopeTenant,
		Access: httproute.Merchant(string(domain.PermPaymentsRead)),
	}
	routeAPIKeysCreate = httproute.RouteSpec{
		Method: http.MethodPost, Pattern: "/test/api-keys", TenantScope: httproute.ScopeTenant,
		Access: httproute.Merchant(string(domain.PermAPIKeysManage)), AllowPendingMerchant: true, RequireStepUp: true,
	}
	routeMembersUpdate = httproute.RouteSpec{
		Method: http.MethodPatch, Pattern: "/test/members", TenantScope: httproute.ScopeTenant,
		Access: httproute.Merchant(string(domain.PermMembersManage)), AllowPendingMerchant: true, RequireStepUp: true,
	}
	routeAuditRead = httproute.RouteSpec{
		Method: http.MethodGet, Pattern: "/test/audit-events", TenantScope: httproute.ScopeTenant,
		Access: httproute.Merchant(string(domain.PermLogsRead)), AllowPendingMerchant: true,
	}
	routePlatformMerchants = httproute.RouteSpec{
		Method: http.MethodGet, Pattern: "/test/platform/merchants", TenantScope: httproute.ScopePlatform,
		ScopeReason: fakeScopeReason, Access: httproute.Platform(string(domain.PermPlatformMerchantsManage)),
	}
	routeSelf = httproute.RouteSpec{
		Method: http.MethodPost, Pattern: "/test/auth/logout", TenantScope: httproute.ScopeSelf,
		ScopeReason: fakeScopeReason, Access: httproute.Authenticated(),
	}
	routePublic = httproute.RouteSpec{
		Method: http.MethodGet, Pattern: "/test/public", TenantScope: httproute.ScopePublic,
		ScopeReason: fakeScopeReason, Access: httproute.Public(),
	}
	// routeUndeclared has no access rule; the middleware must deny it.
	routeUndeclared = httproute.RouteSpec{Method: http.MethodGet, Pattern: "/test/undeclared"}
)

// matrixRoutes are the columns of accessMatrix, in order.
var matrixRoutes = []httproute.RouteSpec{
	httpapi.RouteMe, routePaymentsWrite, routePaymentsRead, routeAPIKeysCreate,
	routeMembersUpdate, routeAuditRead, routePlatformMerchants, routeSelf,
}

// ---------- the world: merchants, keys, users and tokens ----------

type accessWorld struct {
	t         *testing.T
	router    http.Handler
	keys      *fakeAPIKeyRepo
	merchants *fakeMerchantRepo
	users     fakeUserRepo
	members   fakeMembershipRepo
	staff     fakeStaffRepo
	verifier  fakeTokenVerifier
	hasher    fakeHasher
	ids       *seqIDs
	// userMemberships answers GET /v1/me/memberships from members and merchants.
	userMemberships fakeUserMemberships
	// userNames stores in users what PATCH /v1/me writes.
	userNames fakeUserNames
	// bearer maps a principal name of accessMatrix to its credential.
	bearer map[string]string
}

func newAccessWorld(t *testing.T) *accessWorld {
	t.Helper()
	w := &accessWorld{
		t:         t,
		keys:      newFakeAPIKeyRepo(),
		merchants: newFakeMerchantRepo(),
		users:     fakeUserRepo{byID: map[uuid.UUID]domain.User{}},
		members:   fakeMembershipRepo{byKey: map[membershipKey]domain.Membership{}},
		staff:     fakeStaffRepo{byUser: map[uuid.UUID]domain.PlatformStaff{}},
		verifier: fakeTokenVerifier{
			domain.AudienceDashboard: {},
			domain.AudiencePlatform:  {},
		},
		ids:    &seqIDs{},
		bearer: map[string]string{"anonymous": ""},
	}

	w.userMemberships = fakeUserMemberships{
		members: w.members, merchants: w.merchants, override: map[uuid.UUID]userMembershipsAnswer{},
	}
	w.userNames = fakeUserNames{fakeUserRepo: w.users, updateErr: map[uuid.UUID]error{}}

	active := w.addMerchant("10000000000001", domain.MerchantActive)
	pending := w.addMerchant("10000000000002", domain.MerchantPending)
	suspended := w.addMerchant("10000000000003", domain.MerchantSuspended)

	w.bearer["secret"] = w.addKey(active, domain.APIKeySecret, "pfxsecretactive0")
	w.bearer["restricted"] = w.addKey(active, domain.APIKeyRestricted, "pfxrestricted000", "payments.read")
	w.bearer["publishable"] = w.addKey(active, domain.APIKeyPublishable, publishableKeyPrefix)
	w.bearer["secret pending"] = w.addKey(pending, domain.APIKeySecret, "pfxsecretpending")
	w.bearer["secret suspended"] = w.addKey(suspended, domain.APIKeySecret, "pfxsecretsuspend")

	for _, role := range []domain.Role{
		domain.RoleOwner, domain.RoleAdmin, domain.RoleDeveloper,
		domain.RoleOperations, domain.RoleRiskAnalyst, domain.RoleViewer,
	} {
		w.bearer[string(role)] = w.addMember(active, role, freshAuthAge)
	}
	w.bearer["admin stale"] = w.addMember(active, domain.RoleAdmin, staleAuthAge)
	w.bearer["owner pending"] = w.addMember(pending, domain.RoleOwner, freshAuthAge)
	w.bearer["owner suspended"] = w.addMember(suspended, domain.RoleOwner, freshAuthAge)
	w.bearer["platform_admin"] = w.addStaff(domain.PlatformAdmin, freshAuthAge)
	w.bearer["platform_support"] = w.addStaff(domain.PlatformSupport, freshAuthAge)

	clock := fixedClock{t: accessTestNow}
	auth := httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(w.keys, w.merchants, w.hasher, clock),
		application.NewAuthenticateAccessTokenUseCase(w.verifier, w.users, w.members, w.staff, w.merchants),
		clock,
	)

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess:     auth.RequireAccess,
		ChangeMyName:      application.NewChangeMyNameUseCase(w.userNames),
		ListMyMemberships: application.NewListMyMembershipsUseCase(w.userMemberships),
	})
	for _, spec := range append([]httproute.RouteSpec{routePublic, routeUndeclared}, matrixRoutes[1:]...) {
		r.With(auth.RequireAccess(spec)).Method(spec.Method, spec.Pattern, http.HandlerFunc(echoActor))
	}
	w.router = r
	return w
}

// echoActor answers 200 with the actor of the principal in a header, or
// without it on a public route.
func echoActor(w http.ResponseWriter, r *http.Request) {
	if p, ok := httpapi.PrincipalFromContext(r.Context()); ok {
		if a, err := p.Actor(); err == nil {
			w.Header().Set(principalActorHeader, string(a.Type)+":"+a.ID+":"+a.RequestID)
		}
	}
	w.WriteHeader(http.StatusOK)
}

func (w *accessWorld) addMerchant(document string, status domain.MerchantStatus) uuid.UUID {
	w.t.Helper()
	m := domain.Merchant{
		ID: w.ids.NewUUID(), LegalName: accessMerchantName, Document: document,
		ContactEmail: accessContactEmail, Status: status, CreatedAt: accessTestNow,
	}
	if err := w.merchants.Create(context.Background(), m); err != nil {
		w.t.Fatalf("seed merchant: %v", err)
	}
	return m.ID
}

// addKey stores an active key and returns its token.
func (w *accessWorld) addKey(merchantID uuid.UUID, kind domain.APIKeyKind, prefix string, scopes ...string) string {
	w.t.Helper()
	key := domain.APIKey{
		ID: w.ids.NewUUID(), MerchantID: merchantID, Kind: kind, Prefix: prefix,
		Name: accessKeyName, Status: domain.APIKeyActive, Scopes: scopes,
	}
	token := domain.PublishableTokenScheme + "_" + prefix
	if kind != domain.APIKeyPublishable {
		hash, err := w.hasher.Hash(fakeKeySecret)
		if err != nil {
			w.t.Fatalf("hash: %v", err)
		}
		key.Hash = hash
		scheme := domain.TokenScheme
		if kind == domain.APIKeyRestricted {
			scheme = domain.RestrictedTokenScheme
		}
		token = scheme + "_" + prefix + "." + fakeKeySecret
	}
	if err := w.keys.Create(context.Background(), key); err != nil {
		w.t.Fatalf("seed key: %v", err)
	}
	return token
}

func (w *accessWorld) addUser() uuid.UUID {
	id := w.ids.NewUUID()
	w.users.byID[id] = domain.User{ID: id, Name: accessUserName, Email: accessUserEmail, Status: domain.UserActive}
	return id
}

// addMember stores an active user with the role in the merchant and returns
// a dashboard token whose password proof is authAge old.
func (w *accessWorld) addMember(merchantID uuid.UUID, role domain.Role, authAge time.Duration) string {
	userID := w.addUser()
	w.members.byKey[membershipKey{merchantID, userID}] = domain.Membership{
		MerchantID: merchantID, UserID: userID, Role: role, Status: domain.MembershipActive,
	}
	token := "fixture.dashboard." + userID.String()
	w.verifier[domain.AudienceDashboard][token] = application.AccessTokenClaims{
		UserID: userID, MerchantID: merchantID, AuthTime: accessTestNow.Add(-authAge),
	}
	return token
}

// addStaff stores an active platform user and returns a platform token.
func (w *accessWorld) addStaff(role domain.PlatformRole, authAge time.Duration) string {
	userID := w.addUser()
	w.staff.byUser[userID] = domain.PlatformStaff{UserID: userID, Role: role}
	token := "fixture.platform." + userID.String()
	w.verifier[domain.AudiencePlatform][token] = application.AccessTokenClaims{
		UserID: userID, AuthTime: accessTestNow.Add(-authAge),
	}
	return token
}

type accessAnswer struct {
	status      int
	code        string
	detail      string
	contentType string
	actor       string
}

func (w *accessWorld) call(spec httproute.RouteSpec, bearer string) accessAnswer {
	req := httptest.NewRequest(spec.Method, spec.Pattern, nil)
	req.Header.Set(fakeRequestIDHeader, fakeRequestID)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)

	out := accessAnswer{
		status:      rec.Code,
		contentType: rec.Header().Get("Content-Type"),
		actor:       rec.Header().Get(principalActorHeader),
	}
	if rec.Code == http.StatusOK {
		return out
	}
	var p struct {
		Title  string `json:"title"`
		Code   string `json:"code"`
		Detail string `json:"detail"`
		Status int    `json:"status"`
	}
	// call runs inside parallel subtests, so it reports a malformed problem as
	// a code no case expects instead of failing a test it does not own.
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p.Title != p.Code || p.Status != rec.Code {
		out.code = malformedProblem
		return out
	}
	out.code, out.detail = p.Code, p.Detail
	return out
}

// ---------- the principal × route matrix ----------

// accessMatrix is section 5.5 of the phase 08 plan: one row per principal,
// one column per route of matrixRoutes. Each cell is the expected answer:
//
//	ok       200
//	401      401 missing_credentials
//	scope    403 insufficient_scope
//	aud      403 wrong_audience
//	inactive 403 merchant_not_active
//	reauth   403 reauthentication_required
//
// The user rows hold a fresh password proof unless named stale. The key and
// member routes need step-up; `admin stale` holds a proof ten minutes old.
const accessMatrix = `
principal        | me       | pay.write | pay.read | keys     | members  | audit    | platform | self
anonymous        | 401      | 401       | 401      | 401      | 401      | 401      | 401      | 401
secret           | ok       | ok        | ok       | reauth   | scope    | ok       | scope    | scope
restricted       | ok       | scope     | ok       | scope    | scope    | scope    | scope    | scope
publishable      | scope    | scope     | scope    | scope    | scope    | scope    | scope    | scope
secret pending   | ok       | inactive  | inactive | reauth   | scope    | ok       | scope    | scope
secret suspended | inactive | inactive  | inactive | inactive | scope    | inactive | scope    | scope
owner            | ok       | ok        | ok       | ok       | ok       | ok       | aud      | ok
admin            | ok       | ok        | ok       | ok       | ok       | ok       | aud      | ok
developer        | ok       | ok        | ok       | ok       | scope    | ok       | aud      | ok
operations       | ok       | ok        | ok       | scope    | scope    | scope    | aud      | ok
risk_analyst     | ok       | scope     | ok       | scope    | scope    | scope    | aud      | ok
viewer           | ok       | scope     | ok       | scope    | scope    | scope    | aud      | ok
admin stale      | ok       | ok        | ok       | reauth   | reauth   | ok       | aud      | ok
owner pending    | ok       | inactive  | inactive | ok       | ok       | ok       | aud      | ok
owner suspended  | inactive | inactive  | inactive | inactive | inactive | inactive | aud      | ok
platform_admin   | aud      | aud       | aud      | aud      | aud      | aud      | ok       | ok
platform_support | aud      | aud       | aud      | aud      | aud      | aud      | scope    | ok
`

var matrixAnswers = map[string]struct {
	status int
	code   string
}{
	"ok":       {http.StatusOK, ""},
	"401":      {http.StatusUnauthorized, "missing_credentials"},
	"scope":    {http.StatusForbidden, "insufficient_scope"},
	"aud":      {http.StatusForbidden, "wrong_audience"},
	"inactive": {http.StatusForbidden, "merchant_not_active"},
	"reauth":   {http.StatusForbidden, "reauthentication_required"},
}

// P2 to P4 over HTTP: every principal of plan section 5.5 against every kind
// of route declaration.
func TestRequireAccess_PrincipalMatrix(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	rows := strings.Split(strings.TrimSpace(accessMatrix), "\n")
	header := strings.Split(rows[0], "|")
	if len(header) != len(matrixRoutes)+1 {
		t.Fatalf("matrix has %d route columns, want %d", len(header)-1, len(matrixRoutes))
	}
	if len(rows)-1 != len(world.bearer) {
		t.Fatalf("matrix has %d principals, the world has %d", len(rows)-1, len(world.bearer))
	}

	for _, row := range rows[1:] {
		cells := strings.Split(row, "|")
		if len(cells) != len(header) {
			t.Fatalf("matrix row %q has %d cells, want %d", row, len(cells), len(header))
		}
		principal := strings.TrimSpace(cells[0])
		bearer, known := world.bearer[principal]
		if !known {
			t.Fatalf("matrix principal %q is not in the world", principal)
		}
		for i, cell := range cells[1:] {
			spec := matrixRoutes[i]
			want, known := matrixAnswers[strings.TrimSpace(cell)]
			if !known {
				t.Fatalf("matrix cell %q is not an answer", cell)
			}
			t.Run(principal+"/"+strings.TrimSpace(header[i+1]), func(t *testing.T) {
				t.Parallel()
				got := world.call(spec, bearer)
				if got.status != want.status || got.code != want.code {
					t.Fatalf("%s as %s = %d %q, want %d %q", spec.Key(), principal, got.status, got.code, want.status, want.code)
				}
			})
		}
	}
}

// P3: a pending or suspended merchant gets 403 merchant_not_active on payment
// routes, whatever the credential; a pending one keeps /v1/me, keys, members
// and audit events.
func TestRequireAccess_MerchantStatus(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	paymentRoutes := []httproute.RouteSpec{routePaymentsWrite, routePaymentsRead}
	for _, principal := range []string{"secret pending", "secret suspended", "owner pending", "owner suspended"} {
		for _, spec := range paymentRoutes {
			got := world.call(spec, world.bearer[principal])
			if got.status != http.StatusForbidden || got.code != "merchant_not_active" {
				t.Errorf("%s as %s = %d %q, want 403 merchant_not_active", spec.Key(), principal, got.status, got.code)
			}
		}
	}
	for _, spec := range []httproute.RouteSpec{httpapi.RouteMe, routeAPIKeysCreate, routeMembersUpdate, routeAuditRead} {
		if got := world.call(spec, world.bearer["owner pending"]); got.status != http.StatusOK {
			t.Errorf("%s as the owner of a pending merchant = %d %q, want 200", spec.Key(), got.status, got.code)
		}
	}
}

// P4: a dashboard token is rejected on platform routes and a platform token on
// merchant routes, with 403 wrong_audience and not as an unknown token.
func TestRequireAccess_AudienceIsolation(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	if got := world.call(routePlatformMerchants, world.bearer["owner"]); got.status != http.StatusForbidden || got.code != "wrong_audience" {
		t.Errorf("dashboard token on a platform route = %d %q, want 403 wrong_audience", got.status, got.code)
	}
	for _, spec := range []httproute.RouteSpec{httpapi.RouteMe, routePaymentsRead, routePaymentsWrite, routeAuditRead} {
		if got := world.call(spec, world.bearer["platform_admin"]); got.status != http.StatusForbidden || got.code != "wrong_audience" {
			t.Errorf("platform token on %s = %d %q, want 403 wrong_audience", spec.Key(), got.status, got.code)
		}
	}
	if got := world.call(routePlatformMerchants, world.bearer["platform_admin"]); got.status != http.StatusOK {
		t.Errorf("platform token on a platform route = %d %q, want 200", got.status, got.code)
	}
}

// Q4: a publishable key authenticates (it is not a 401) and is refused on
// every merchant route with 403 insufficient_scope.
func TestRequireAccess_PublishableKey(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	for _, spec := range matrixRoutes {
		got := world.call(spec, world.bearer["publishable"])
		if got.status != http.StatusForbidden || got.code != "insufficient_scope" {
			t.Errorf("%s as a publishable key = %d %q, want 403 insufficient_scope", spec.Key(), got.status, got.code)
		}
	}

	// It passes only a route that names one of its two permissions.
	tokenize := httproute.RouteSpec{
		Method: http.MethodPost, Pattern: "/test/tokens", TenantScope: httproute.ScopeTenant,
		Access: httproute.Merchant(string(domain.PermTokensCreate)),
	}
	auth := httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(world.keys, world.merchants, world.hasher, fixedClock{t: accessTestNow}),
		nil, fixedClock{t: accessTestNow},
	)
	guarded := auth.RequireAccess(tokenize)(http.HandlerFunc(echoActor))
	for name, want := range map[string]int{"publishable": http.StatusOK, "secret": http.StatusForbidden} {
		req := httptest.NewRequest(tokenize.Method, tokenize.Pattern, nil)
		req.Header.Set("Authorization", "Bearer "+world.bearer[name])
		rec := httptest.NewRecorder()
		guarded.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("tokens.create route as %s = %d, want %d", name, rec.Code, want)
		}
	}
}

func TestRequireAccess_StepUpWindow(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		authAge time.Duration
		want    int
	}{
		"just re-authenticated":      {0, http.StatusOK},
		"exactly at the window":      {domain.StepUpWindow, http.StatusOK},
		"one second past the window": {domain.StepUpWindow + time.Second, http.StatusForbidden},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newAccessWorld(t)
			active := world.addMerchant("10000000000009", domain.MerchantActive)
			bearer := world.addMember(active, domain.RoleOwner, tc.authAge)

			got := world.call(routeAPIKeysCreate, bearer)
			if got.status != tc.want {
				t.Fatalf("status = %d %q, want %d", got.status, got.code, tc.want)
			}
			if tc.want == http.StatusForbidden && got.code != "reauthentication_required" {
				t.Fatalf("code = %q, want reauthentication_required", got.code)
			}
			// A stale proof still passes a route without step-up.
			if got := world.call(routeAuditRead, bearer); got.status != http.StatusOK {
				t.Fatalf("route without step-up = %d %q, want 200", got.status, got.code)
			}
		})
	}
}

func TestRequireAccess_PublicAndUndeclaredRoutes(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	for _, bearer := range []string{"", world.bearer["secret"], "irk_unknown.secret", fakeUnknownAccessJWT} {
		got := world.call(routePublic, bearer)
		if got.status != http.StatusOK || got.actor != "" {
			t.Errorf("public route with bearer %q = %d, actor %q; want 200 and no principal", bearer, got.status, got.actor)
		}
	}

	// A route with no access rule is never served, whoever asks.
	if got := world.call(routeUndeclared, ""); got.status != http.StatusUnauthorized {
		t.Errorf("undeclared route without a credential = %d, want 401", got.status)
	}
	for _, principal := range []string{"secret", "owner", "platform_admin"} {
		got := world.call(routeUndeclared, world.bearer[principal])
		if got.status != http.StatusForbidden || got.code != "insufficient_scope" {
			t.Errorf("undeclared route as %s = %d %q, want 403 insufficient_scope", principal, got.status, got.code)
		}
	}
}

// The handler reads the principal from the context, and its actor carries the
// request id.
func TestAuthenticate_PutsThePrincipalInTheContext(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	cases := map[string]actor.Type{
		"secret":         actor.TypeAPIKey,
		"restricted":     actor.TypeAPIKey,
		"owner":          actor.TypeUser,
		"platform_admin": actor.TypePlatformUser,
	}
	for principal, wantType := range cases {
		spec := routePaymentsRead
		if wantType == actor.TypePlatformUser {
			spec = routePlatformMerchants
		}
		got := world.call(spec, world.bearer[principal])
		if got.status != http.StatusOK {
			t.Fatalf("%s as %s = %d %q, want 200", spec.Key(), principal, got.status, got.code)
		}
		parts := strings.Split(got.actor, ":")
		if len(parts) != 3 || parts[0] != string(wantType) || parts[2] != fakeRequestID {
			t.Errorf("actor of %s = %q, want %s:<id>:%s", principal, got.actor, wantType, fakeRequestID)
		}
		if _, err := uuid.Parse(parts[1]); err != nil {
			t.Errorf("actor id of %s = %q, want a uuid", principal, parts[1])
		}
	}
}

// Credentials that do not authenticate answer 401 with a fixed problem, so the
// answer does not say whether a key prefix exists or why a token was refused.
func TestAuthenticate_InvalidCredentials(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	keyCases := map[string]string{
		"unknown prefix":                    "irk_unknownprefix000." + fakeKeySecret,
		"wrong secret":                      "irk_pfxsecretactive0.wrong",
		"publishable scheme, secret prefix": "ipk_pfxsecretactive0",
		"secret scheme, publishable prefix": "irk_" + publishableKeyPrefix + "." + fakeKeySecret,
		"restricted scheme, secret key":     "irr_pfxsecretactive0." + fakeKeySecret,
		"malformed key":                     "irk_no-secret",
	}
	var detail string
	for name, bearer := range keyCases {
		got := world.call(routePaymentsRead, bearer)
		if got.status != http.StatusUnauthorized || got.code != codeInvalidCredential || got.contentType != problemContentType {
			t.Errorf("%s = %d %q (%s), want 401 %s", name, got.status, got.code, got.contentType, codeInvalidCredential)
		}
		if detail == "" {
			detail = got.detail
		}
		if got.detail != detail {
			t.Errorf("%s: detail %q differs from %q; the answer must not tell the cases apart", name, got.detail, detail)
		}
	}

	if got := world.call(routePaymentsRead, fakeUnknownAccessJWT); got.status != http.StatusUnauthorized || got.code != codeInvalidToken {
		t.Errorf("unknown access token = %d %q, want 401 %s", got.status, got.code, codeInvalidToken)
	}
	// call prepends "Bearer ", so this is a bearer credential that is neither
	// an API key nor a valid access token.
	if got := world.call(routePaymentsRead, "Basic abc"); got.status != http.StatusUnauthorized || got.code != codeInvalidToken {
		t.Errorf("garbage bearer = %d %q, want 401 %s", got.status, got.code, codeInvalidToken)
	}
}

// An Authorization header of another scheme is no credential at all.
func TestAuthenticate_NonBearerHeaderIsMissingCredentials(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	for _, header := range []string{"Basic abc", "Token " + world.bearer["secret"], world.bearer["secret"]} {
		req := httptest.NewRequest(routePaymentsRead.Method, routePaymentsRead.Pattern, nil)
		req.Header.Set("Authorization", header)
		rec := httptest.NewRecorder()
		world.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || problemCode(t, rec) != codeMissingCredentials {
			t.Errorf("Authorization %q = %d %s, want 401 %s", header, rec.Code, rec.Body, codeMissingCredentials)
		}
	}
}

// An expired key is an invalid credential, a revoked one answers 403 revoked.
func TestAuthenticate_ExpiredAndRevokedKeys(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	expiredAt := accessTestNow.Add(-time.Second)
	expired := world.addKey(world.activeMerchant(), domain.APIKeySecret, "pfxsecretexpired")
	world.updateKey("pfxsecretexpired", func(k *domain.APIKey) { k.ExpiresAt = &expiredAt })
	revoked := world.addKey(world.activeMerchant(), domain.APIKeySecret, "pfxsecretrevoked")
	world.updateKey("pfxsecretrevoked", func(k *domain.APIKey) { k.Status = domain.APIKeyRevoked })

	if got := world.call(routePaymentsRead, expired); got.status != http.StatusUnauthorized || got.code != codeInvalidCredential {
		t.Errorf("expired key = %d %q, want 401 %s", got.status, got.code, codeInvalidCredential)
	}
	if got := world.call(routePaymentsRead, revoked); got.status != http.StatusForbidden || got.code != codeRevokedKey {
		t.Errorf("revoked key = %d %q, want 403 %s", got.status, got.code, codeRevokedKey)
	}
}

type unavailableKeyRepo struct{ application.APIKeyRepo }

func (unavailableKeyRepo) GetByPrefix(context.Context, string) (domain.APIKey, error) {
	return domain.APIKey{}, errKeyStoreDown
}

// A repository failure is the server's fault, not a bad credential.
func TestAuthenticate_RepositoryFailureIsInternal(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	clock := fixedClock{t: accessTestNow}
	auth := httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(unavailableKeyRepo{}, world.merchants, world.hasher, clock), nil, clock)
	handler := auth.RequireAccess(routePaymentsRead)(http.HandlerFunc(echoActor))

	req := httptest.NewRequest(routePaymentsRead.Method, routePaymentsRead.Pattern, nil)
	req.Header.Set("Authorization", "Bearer "+world.bearer["secret"])
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError || problemCode(t, rec) != codeInternalError {
		t.Errorf("repository failure = %d %s, want 500 %s", rec.Code, rec.Body, codeInternalError)
	}
}

// activeMerchant returns the merchant that owns the "secret" key.
func (w *accessWorld) activeMerchant() uuid.UUID {
	w.t.Helper()
	k, err := w.keys.GetByPrefix(context.Background(), "pfxsecretactive0")
	if err != nil {
		w.t.Fatalf("load secret key: %v", err)
	}
	return k.MerchantID
}

func (w *accessWorld) updateKey(prefix string, change func(*domain.APIKey)) {
	w.keys.mu.Lock()
	defer w.keys.mu.Unlock()
	id := w.keys.byPrefix[prefix]
	k := w.keys.byID[id]
	change(&k)
	w.keys.byID[id] = k
}

func problemCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem: %v body=%s", err, rec.Body)
	}
	return p.Code
}

// A disabled user, a removed membership or a lost staff role stops a token
// that is still inside its lifetime (spec 08 guideline 4).
func TestAuthenticate_AccessTokenFollowsTheDatabase(t *testing.T) {
	t.Parallel()

	userOf := func(w *accessWorld, bearer string, audience domain.Audience) application.AccessTokenClaims {
		return w.verifier[audience][bearer]
	}
	cases := map[string]struct {
		principal string
		spec      httproute.RouteSpec
		change    func(w *accessWorld, bearer string)
	}{
		"user disabled": {"owner", routePaymentsRead, func(w *accessWorld, bearer string) {
			id := userOf(w, bearer, domain.AudienceDashboard).UserID
			w.users.byID[id] = domain.User{ID: id, Status: domain.UserDisabled}
		}},
		"membership removed": {"owner", routePaymentsRead, func(w *accessWorld, bearer string) {
			claims := userOf(w, bearer, domain.AudienceDashboard)
			key := membershipKey{claims.MerchantID, claims.UserID}
			removed := w.members.byKey[key]
			removed.Status = domain.MembershipRemoved
			w.members.byKey[key] = removed
		}},
		"staff role lost": {"platform_admin", routePlatformMerchants, func(w *accessWorld, bearer string) {
			delete(w.staff.byUser, userOf(w, bearer, domain.AudiencePlatform).UserID)
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newAccessWorld(t)
			bearer := world.bearer[tc.principal]
			if got := world.call(tc.spec, bearer); got.status != http.StatusOK {
				t.Fatalf("before the change = %d %q, want 200", got.status, got.code)
			}
			tc.change(world, bearer)
			if got := world.call(tc.spec, bearer); got.status != http.StatusUnauthorized || got.code != codeInvalidToken {
				t.Fatalf("after the change = %d %q, want 401 %s", got.status, got.code, codeInvalidToken)
			}
		})
	}
}

// A role change applies to a token issued before it: permissions come from
// the membership, never from the token (spec 08 guideline 2).
func TestAuthenticate_RoleChangeAppliesToALiveToken(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	bearer := world.bearer["owner"]
	claims := world.verifier[domain.AudienceDashboard][bearer]
	key := membershipKey{claims.MerchantID, claims.UserID}
	demoted := world.members.byKey[key]
	demoted.Role = domain.RoleViewer
	world.members.byKey[key] = demoted

	if got := world.call(routePaymentsWrite, bearer); got.status != http.StatusForbidden || got.code != "insufficient_scope" {
		t.Fatalf("payments.write after the demotion = %d %q, want 403 insufficient_scope", got.status, got.code)
	}
	if got := world.call(routePaymentsRead, bearer); got.status != http.StatusOK {
		t.Fatalf("payments.read after the demotion = %d %q, want 200", got.status, got.code)
	}
}

// Without a signing key configured there is no access-token use case: API keys
// still work and every access token answers 401.
func TestAuthenticate_WithoutAccessTokens(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	clock := fixedClock{t: accessTestNow}
	auth := httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(world.keys, world.merchants, world.hasher, clock), nil, clock)
	guarded := auth.RequireAccess(routePaymentsRead)(http.HandlerFunc(echoActor))

	for name, want := range map[string]int{"secret": http.StatusOK, "owner": http.StatusUnauthorized} {
		req := httptest.NewRequest(http.MethodGet, routePaymentsRead.Pattern, nil)
		req.Header.Set("Authorization", "Bearer "+world.bearer[name])
		rec := httptest.NewRecorder()
		guarded.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s = %d, want %d", name, rec.Code, want)
		}
	}
}
