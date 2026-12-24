package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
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

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Named fake fixtures and codes for the member HTTP handler tests. None is a
// real credential, key, token or email.
const (
	memberRouteSecretKeyPrefix     = "memsecprefix0001" // gitleaks:allow fixture: not a real API key
	memberRouteRestrictedKeyPrefix = "memrstprefix0001" // gitleaks:allow fixture: not a real API key
	memberRoutePubKeyPrefix        = "mempubprefix0001" // gitleaks:allow fixture: not a real API key
	memberRouteKeySecret           = "fixture-member-key-secret"
	memberRouteOwnerEmail          = "owner.member@example.test"
	memberRouteAdminEmail          = "admin.member@example.test"
	memberRouteDevEmail            = "dev.member@example.test"
	memberRouteRemovedEmail        = "removed.member@example.test"
	memberRouteDisabledEmail       = "disabled.member@example.test"
	memberRouteForeignEmail        = "foreign.member@example.test"
	memberRoutePendingEmail        = "pending.member@example.test"
	memberRouteSuspendedEmail      = "suspended.member@example.test"
	memberRouteDocActive           = "40000000000001"
	memberRouteDocForeign          = "40000000000002"
	memberRouteDocPending          = "40000000000003"
	memberRouteDocSuspended        = "40000000000004"

	memberRouteCodeValidationError   = "validation_error"
	memberRouteCodeMissingCreds      = "missing_credentials"
	memberRouteCodeInsufficientScope = "insufficient_scope"
	memberRouteCodeWrongAudience     = "wrong_audience"
	memberRouteCodeMerchantNotActive = "merchant_not_active"
	memberRouteCodeReauthRequired    = "reauthentication_required"
	memberRouteCodeNotFound          = "not_found"
	memberRouteCodeCannotChangeOwner = "cannot_change_owner"
	memberRouteCodeCannotRemoveOwner = "cannot_remove_owner"
	memberRouteCodeOwnerMismatch     = "owner_mismatch"
	memberRouteCodeInternal          = "internal"
	memberRouteMaxBodyBytes          = 4 << 10
)

var (
	memberRouteNow          = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	errMemberRouteStoreDown = errors.New("membership store unavailable")
)

// ---------- memberRoute-prefixed fakes ----------

type memberRouteKey struct {
	merchantID uuid.UUID
	userID     uuid.UUID
}

type memberRouteStore struct {
	mu          sync.Mutex
	users       map[uuid.UUID]domain.User
	memberships map[memberRouteKey]domain.Membership
	audits      []domain.AuditEvent

	listErr          error
	txErr            error
	beforeTx         func(*memberRouteStore)
	leakedRows       []domain.Membership
	overrideOwnerErr bool
}

func memberRouteNewStore() *memberRouteStore {
	return &memberRouteStore{
		users:       make(map[uuid.UUID]domain.User),
		memberships: make(map[memberRouteKey]domain.Membership),
	}
}

func (s *memberRouteStore) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

func (s *memberRouteStore) GetByEmail(context.Context, string) (domain.User, error) {
	return domain.User{}, domain.ErrUserNotFound
}

func (s *memberRouteStore) Create(context.Context, domain.User) error { return nil }

type memberRouteMembershipRepo struct{ s *memberRouteStore }

func (r memberRouteMembershipRepo) Create(_ context.Context, m domain.Membership) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.memberships[memberRouteKey{m.MerchantID, m.UserID}] = m
	return nil
}

func (r memberRouteMembershipRepo) Get(_ context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	m, ok := r.s.memberships[memberRouteKey{merchantID, userID}]
	if !ok {
		return domain.Membership{}, domain.ErrMembershipNotFound
	}
	return m, nil
}

func (r memberRouteMembershipRepo) ListActiveByMerchant(_ context.Context, merchantID uuid.UUID) ([]domain.Membership, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if r.s.listErr != nil {
		return nil, r.s.listErr
	}
	if r.s.leakedRows != nil {
		return slices.Clone(r.s.leakedRows), nil
	}
	var out []domain.Membership
	for _, m := range r.s.memberships {
		if m.MerchantID == merchantID && m.Status == domain.MembershipActive {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b domain.Membership) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.Before(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.UserID.String(), b.UserID.String())
	})
	return out, nil
}

func (r memberRouteMembershipRepo) ListActiveByUser(context.Context, uuid.UUID) ([]domain.Membership, error) {
	return nil, nil
}

type memberRouteTx struct {
	s    *memberRouteStore
	rows []domain.Membership
}

func (t *memberRouteTx) Raw() application.Tx { return nil }

func (t *memberRouteTx) Membership(userID uuid.UUID) (domain.Membership, error) {
	for _, m := range t.rows {
		if m.UserID == userID {
			return m, nil
		}
	}
	return domain.Membership{}, domain.ErrMembershipNotFound
}

func (t *memberRouteTx) User(_ context.Context, userID uuid.UUID) (domain.User, error) {
	u, ok := t.s.users[userID]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

func (t *memberRouteTx) ChangeRole(_ context.Context, userID uuid.UUID, role domain.Role, now time.Time) (domain.Membership, error) {
	return t.apply(userID, func(m *domain.Membership) error { return m.ChangeRole(role, now) })
}

func (t *memberRouteTx) Remove(_ context.Context, userID uuid.UUID, now time.Time) (domain.Membership, error) {
	return t.apply(userID, func(m *domain.Membership) error { return m.Remove(now) })
}

func (t *memberRouteTx) Reactivate(_ context.Context, userID uuid.UUID, role domain.Role, now time.Time) (domain.Membership, error) {
	return t.apply(userID, func(m *domain.Membership) error { return m.Reactivate(role, now) })
}

func (t *memberRouteTx) TransferOwnership(_ context.Context, expectedOwner, userID uuid.UUID, now time.Time) (domain.Membership, domain.Membership, error) {
	if t.s.overrideOwnerErr {
		return domain.Membership{}, domain.Membership{}, domain.ErrOwnerMismatch
	}
	demoted, promoted, err := domain.TransferOwnership(t.rows, expectedOwner, userID, now)
	if err != nil {
		return domain.Membership{}, domain.Membership{}, err
	}
	t.storeRow(demoted)
	t.storeRow(promoted)
	return demoted, promoted, nil
}

func (t *memberRouteTx) apply(userID uuid.UUID, fn func(*domain.Membership) error) (domain.Membership, error) {
	for i := range t.rows {
		if t.rows[i].UserID == userID {
			m := t.rows[i]
			if err := fn(&m); err != nil {
				return domain.Membership{}, err
			}
			t.rows[i] = m
			return m, nil
		}
	}
	return domain.Membership{}, domain.ErrMembershipNotFound
}

func (t *memberRouteTx) storeRow(m domain.Membership) {
	for i := range t.rows {
		if t.rows[i].UserID == m.UserID {
			t.rows[i] = m
			return
		}
	}
}

func (s *memberRouteStore) InMembershipTx(ctx context.Context, merchantID uuid.UUID, fn func(context.Context, application.MembershipTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.txErr != nil {
		return s.txErr
	}
	if s.beforeTx != nil {
		s.beforeTx(s)
	}
	var rows []domain.Membership
	for _, m := range s.memberships {
		if m.MerchantID == merchantID {
			rows = append(rows, m)
		}
	}
	snap := maps.Clone(s.memberships)
	auditLen := len(s.audits)
	tx := &memberRouteTx{s: s, rows: rows}
	if err := fn(ctx, tx); err != nil {
		s.memberships = snap
		s.audits = s.audits[:auditLen]
		return err
	}
	for _, m := range tx.rows {
		s.memberships[memberRouteKey{m.MerchantID, m.UserID}] = m
	}
	return nil
}

type memberRouteAuditLog struct{ s *memberRouteStore }

func (a memberRouteAuditLog) Append(_ context.Context, _ application.Tx, e domain.AuditEvent) (domain.AuditEvent, error) {
	a.s.audits = append(a.s.audits, e)
	return e, nil
}

func (a memberRouteAuditLog) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, nil
}

type memberRouteHasher struct{}

func (memberRouteHasher) Hash(s string) (string, error)    { return "h:" + s, nil }
func (memberRouteHasher) Verify(s, h string) (bool, error) { return h == "h:"+s, nil }

type memberRouteClock struct{ t time.Time }

func (c memberRouteClock) Now() time.Time { return c.t }

type memberRouteVerifier map[domain.Audience]map[string]application.AccessTokenClaims

func (v memberRouteVerifier) Verify(token string, audience domain.Audience) (application.AccessTokenClaims, error) {
	c, ok := v[audience][token]
	if !ok {
		return application.AccessTokenClaims{}, domain.ErrAccessTokenInvalid
	}
	return c, nil
}

type memberRouteStaffRepo struct {
	byUser map[uuid.UUID]domain.PlatformStaff
}

func (r memberRouteStaffRepo) Create(context.Context, domain.PlatformStaff) error { return nil }
func (r memberRouteStaffRepo) GetByUserID(_ context.Context, userID uuid.UUID) (domain.PlatformStaff, error) {
	st, ok := r.byUser[userID]
	if !ok {
		return domain.PlatformStaff{}, domain.ErrPlatformStaffNotFound
	}
	return st, nil
}

type memberRouteWorld struct {
	router     http.Handler
	store      *memberRouteStore
	merchantA  uuid.UUID
	merchantB  uuid.UUID
	pendingID  uuid.UUID
	suspendID  uuid.UUID
	ownerID    uuid.UUID
	adminID    uuid.UUID
	devID      uuid.UUID
	removedID  uuid.UUID
	disabledID uuid.UUID
	foreignID  uuid.UUID
	pendingOID uuid.UUID
	tokens     map[string]string
	secretKey  string
	restrKey   string
	pubKey     string
}

func memberRouteNewWorld(t *testing.T) *memberRouteWorld {
	t.Helper()

	store := memberRouteNewStore()
	w := &memberRouteWorld{
		router:     nil,
		store:      store,
		merchantA:  uuid.New(),
		merchantB:  uuid.New(),
		pendingID:  uuid.New(),
		suspendID:  uuid.New(),
		ownerID:    uuid.New(),
		adminID:    uuid.New(),
		devID:      uuid.New(),
		removedID:  uuid.New(),
		disabledID: uuid.New(),
		foreignID:  uuid.New(),
		pendingOID: uuid.New(),
		tokens:     make(map[string]string),
	}

	merchants := newFakeMerchantRepo()
	for _, m := range []domain.Merchant{
		{ID: w.merchantA, Document: memberRouteDocActive, Status: domain.MerchantActive},
		{ID: w.merchantB, Document: memberRouteDocForeign, Status: domain.MerchantActive},
		{ID: w.pendingID, Document: memberRouteDocPending, Status: domain.MerchantPending},
		{ID: w.suspendID, Document: memberRouteDocSuspended, Status: domain.MerchantSuspended},
	} {
		if err := merchants.Create(context.Background(), m); err != nil {
			t.Fatalf("seed merchant: %v", err)
		}
	}

	hash, _ := memberRouteHasher{}.Hash(memberRouteKeySecret)
	keys := newFakeAPIKeyRepo()
	for _, k := range []domain.APIKey{
		{ID: uuid.New(), MerchantID: w.merchantA, Kind: domain.APIKeySecret, Prefix: memberRouteSecretKeyPrefix, Hash: hash, Status: domain.APIKeyActive},
		{ID: uuid.New(), MerchantID: w.merchantA, Kind: domain.APIKeyRestricted, Prefix: memberRouteRestrictedKeyPrefix, Hash: hash, Status: domain.APIKeyActive, Scopes: []string{string(domain.PermPaymentsRead)}},
		{ID: uuid.New(), MerchantID: w.merchantA, Kind: domain.APIKeyPublishable, Prefix: memberRoutePubKeyPrefix, Status: domain.APIKeyActive},
	} {
		if err := keys.Create(context.Background(), k); err != nil {
			t.Fatalf("seed api key: %v", err)
		}
	}
	w.secretKey = domain.FormatToken(memberRouteSecretKeyPrefix, memberRouteKeySecret)
	w.restrKey = domain.RestrictedTokenScheme + "_" + memberRouteRestrictedKeyPrefix + "." + memberRouteKeySecret
	w.pubKey = domain.PublishableTokenScheme + "_" + memberRoutePubKeyPrefix

	verifier := memberRouteVerifier{
		domain.AudienceDashboard: {},
		domain.AudiencePlatform:  {},
	}
	seed := func(id, merchantID uuid.UUID, name, email string, userStatus domain.UserStatus, role domain.Role, memStatus domain.MembershipStatus, createdAt time.Time) {
		store.users[id] = domain.User{ID: id, Name: name, Email: email, Status: userStatus}
		store.memberships[memberRouteKey{merchantID, id}] = domain.Membership{
			MerchantID: merchantID, UserID: id, Role: role, Status: memStatus, CreatedAt: createdAt,
		}
	}
	addToken := func(label string, userID, merchantID uuid.UUID, authTime time.Time) {
		tok := "jwt-member-" + label
		verifier[domain.AudienceDashboard][tok] = application.AccessTokenClaims{
			UserID: userID, MerchantID: merchantID, SessionID: "sid-" + label, AuthTime: authTime,
		}
		w.tokens[label] = tok
	}

	seed(w.ownerID, w.merchantA, "Owner User", memberRouteOwnerEmail, domain.UserActive, domain.RoleOwner, domain.MembershipActive, memberRouteNow.Add(-3*time.Hour))
	seed(w.adminID, w.merchantA, "Admin User", memberRouteAdminEmail, domain.UserActive, domain.RoleAdmin, domain.MembershipActive, memberRouteNow.Add(-2*time.Hour))
	seed(w.devID, w.merchantA, "Dev User", memberRouteDevEmail, domain.UserActive, domain.RoleDeveloper, domain.MembershipActive, memberRouteNow.Add(-time.Hour))
	seed(w.removedID, w.merchantA, "Removed User", memberRouteRemovedEmail, domain.UserActive, domain.RoleViewer, domain.MembershipRemoved, memberRouteNow.Add(-4*time.Hour))
	seed(w.disabledID, w.merchantA, "Disabled User", memberRouteDisabledEmail, domain.UserDisabled, domain.RoleViewer, domain.MembershipActive, memberRouteNow.Add(-5*time.Hour))
	seed(w.foreignID, w.merchantB, "Foreign User", memberRouteForeignEmail, domain.UserActive, domain.RoleOwner, domain.MembershipActive, memberRouteNow.Add(-time.Hour))
	seed(w.pendingOID, w.pendingID, "Pending Owner", memberRoutePendingEmail, domain.UserActive, domain.RoleOwner, domain.MembershipActive, memberRouteNow.Add(-time.Hour))
	suspendedOID := uuid.New()
	seed(suspendedOID, w.suspendID, "Suspended Owner", memberRouteSuspendedEmail, domain.UserActive, domain.RoleOwner, domain.MembershipActive, memberRouteNow.Add(-time.Hour))

	addToken("owner", w.ownerID, w.merchantA, memberRouteNow)
	addToken("owner_stale", w.ownerID, w.merchantA, memberRouteNow.Add(-6*time.Minute))
	addToken("owner_no_auth_time", w.ownerID, w.merchantA, time.Time{})
	addToken("admin", w.adminID, w.merchantA, memberRouteNow)
	addToken("admin_stale", w.adminID, w.merchantA, memberRouteNow.Add(-6*time.Minute))
	addToken("developer", w.devID, w.merchantA, memberRouteNow)
	addToken("pending_owner", w.pendingOID, w.pendingID, memberRouteNow)
	addToken("suspended_owner", suspendedOID, w.suspendID, memberRouteNow)

	staffID := uuid.New()
	store.users[staffID] = domain.User{ID: staffID, Status: domain.UserActive}
	staff := memberRouteStaffRepo{byUser: map[uuid.UUID]domain.PlatformStaff{
		staffID: {UserID: staffID, Role: domain.PlatformAdmin},
	}}
	verifier[domain.AudiencePlatform]["jwt-member-platform"] = application.AccessTokenClaims{
		UserID: staffID, SessionID: "sid-platform", AuthTime: memberRouteNow,
	}
	w.tokens["platform"] = "jwt-member-platform"

	clock := memberRouteClock{t: memberRouteNow}
	ids := &seqIDs{}
	memberships := memberRouteMembershipRepo{s: store}
	audit := memberRouteAuditLog{s: store}
	auth := httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(keys, merchants, memberRouteHasher{}, clock),
		application.NewAuthenticateAccessTokenUseCase(verifier, store, memberships, staff, merchants),
		clock,
	)

	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess: auth.RequireAccess,
		ListMembers:   application.NewListMembersUseCase(memberships, store),
		ChangeMemberRole: application.NewChangeMemberRoleUseCase(application.ChangeMemberRoleDeps{
			Transactor: store, Audit: audit, IDs: ids, Clock: clock,
		}),
		RemoveMember: application.NewRemoveMemberUseCase(application.RemoveMemberDeps{
			Transactor: store, Audit: audit, IDs: ids, Clock: clock,
		}),
		TransferOwnership: application.NewTransferOwnershipUseCase(application.TransferOwnershipDeps{
			Transactor: store, Audit: audit, IDs: ids, Clock: clock,
		}),
		Clock: clock,
	})
	w.router = r
	return w
}

func (w *memberRouteWorld) do(method, path, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func memberRouteProblemCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var p contracts.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem: %v body=%s", err, rec.Body)
	}
	if p.Code == nil {
		t.Fatalf("problem code is nil; body=%s", rec.Body)
	}
	return *p.Code
}

func memberRouteAssertProblem(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, wantStatus, rec.Body)
	}
	if got := memberRouteProblemCode(t, rec); got != wantCode {
		t.Fatalf("problem code = %q, want %q; body=%s", got, wantCode, rec.Body)
	}
}

func memberRouteDemoteUnderLock(s *memberRouteStore, merchantID, userID uuid.UUID) {
	k := memberRouteKey{merchantID, userID}
	m := s.memberships[k]
	m.Role = domain.RoleViewer
	s.memberships[k] = m
}

// ---------- declaration tests ----------

func TestMemberRoutes_Declarations(t *testing.T) {
	t.Parallel()

	exported := httpapi.Routes()
	cases := []struct {
		spec          httproute.RouteSpec
		method        string
		pattern       string
		requireStepUp bool
	}{
		{httpapi.RouteListMembers, http.MethodGet, "/v1/members", false},
		{httpapi.RouteChangeMemberRole, http.MethodPatch, "/v1/members/{user_id}", true},
		{httpapi.RouteRemoveMember, http.MethodDelete, "/v1/members/{user_id}", false},
		{httpapi.RouteTransferOwnership, http.MethodPost, "/v1/members/transfer-ownership", true},
	}
	for _, tc := range cases {
		t.Run(tc.spec.Key(), func(t *testing.T) {
			t.Parallel()
			if tc.spec.Method != tc.method || tc.spec.Pattern != tc.pattern {
				t.Fatalf("route = %s %s, want %s %s", tc.spec.Method, tc.spec.Pattern, tc.method, tc.pattern)
			}
			if tc.spec.TenantScope != httproute.ScopeTenant {
				t.Fatalf("TenantScope = %q, want %q", tc.spec.TenantScope, httproute.ScopeTenant)
			}
			if tc.spec.Access != httproute.Merchant(string(domain.PermMembersManage)) {
				t.Fatalf("Access = %v, want merchant members.manage", tc.spec.Access)
			}
			if !tc.spec.AllowPendingMerchant {
				t.Fatal("AllowPendingMerchant = false, want true")
			}
			if tc.spec.RequireStepUp != tc.requireStepUp {
				t.Fatalf("RequireStepUp = %v, want %v", tc.spec.RequireStepUp, tc.requireStepUp)
			}
			if !slices.Contains(exported, tc.spec) {
				t.Fatalf("%s is not exported in httpapi.Routes()", tc.spec.Key())
			}
		})
	}
}

// ---------- GET /v1/members ----------

func TestListMembers_ResponseShapeAndFiltering(t *testing.T) {
	t.Parallel()

	w := memberRouteNewWorld(t)
	rec := w.do(http.MethodGet, "/v1/members", w.tokens["admin"], "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	var out contracts.MemberList
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode member list: %v body=%s", err, rec.Body)
	}
	if len(out.Data) != 4 {
		t.Fatalf("len(data) = %d, want 4 active members of merchantA; body=%s", len(out.Data), rec.Body)
	}
	if strings.Contains(rec.Body.String(), w.removedID.String()) || strings.Contains(rec.Body.String(), w.foreignID.String()) {
		t.Fatalf("response included removed or foreign member: %s", rec.Body)
	}
	if uuid.UUID(out.Data[1].UserId) != w.ownerID || out.Data[1].Role != contracts.MemberRoleOwner || string(out.Data[1].Email) != memberRouteOwnerEmail {
		t.Fatalf("unexpected owner entry: %+v", out.Data[1])
	}

	// Empty list encodes [] instead of null.
	wEmpty := memberRouteNewWorld(t)
	wEmpty.store.leakedRows = []domain.Membership{}
	recEmpty := wEmpty.do(http.MethodGet, "/v1/members", wEmpty.tokens["owner"], "")
	if recEmpty.Code != http.StatusOK || strings.TrimSpace(recEmpty.Body.String()) != `{"data":[]}` {
		t.Fatalf("empty list = %d %s, want 200 {\"data\":[]}", recEmpty.Code, recEmpty.Body)
	}
}

func TestListMembers_AccessControlAndErrors(t *testing.T) {
	t.Parallel()

	w := memberRouteNewWorld(t)
	cases := []struct {
		name     string
		bearer   string
		wantCode int
		problem  string
	}{
		{"anonymous", "", http.StatusUnauthorized, memberRouteCodeMissingCreds},
		{"owner", w.tokens["owner"], http.StatusOK, ""},
		{"admin", w.tokens["admin"], http.StatusOK, ""},
		{"pending owner", w.tokens["pending_owner"], http.StatusOK, ""},
		{"developer denied", w.tokens["developer"], http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"secret key denied", w.secretKey, http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"restricted key denied", w.restrKey, http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"publishable key denied", w.pubKey, http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"platform token denied", w.tokens["platform"], http.StatusForbidden, memberRouteCodeWrongAudience},
		{"suspended merchant denied", w.tokens["suspended_owner"], http.StatusForbidden, memberRouteCodeMerchantNotActive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := w.do(http.MethodGet, "/v1/members", tc.bearer, "")
			if tc.problem != "" {
				memberRouteAssertProblem(t, rec, tc.wantCode, tc.problem)
				return
			}
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantCode, rec.Body)
			}
		})
	}

	t.Run("storage error", func(t *testing.T) {
		t.Parallel()
		wErr := memberRouteNewWorld(t)
		wErr.store.listErr = errMemberRouteStoreDown
		memberRouteAssertProblem(t, wErr.do(http.MethodGet, "/v1/members", wErr.tokens["owner"], ""), http.StatusInternalServerError, memberRouteCodeInternal)
	})

	t.Run("leaked foreign row fails closed", func(t *testing.T) {
		t.Parallel()
		wLeak := memberRouteNewWorld(t)
		wLeak.store.leakedRows = []domain.Membership{{
			MerchantID: wLeak.merchantB, UserID: wLeak.foreignID, Role: domain.RoleOwner, Status: domain.MembershipActive,
		}}
		rec := wLeak.do(http.MethodGet, "/v1/members", wLeak.tokens["owner"], "")
		memberRouteAssertProblem(t, rec, http.StatusInternalServerError, memberRouteCodeInternal)
		if strings.Contains(rec.Body.String(), wLeak.foreignID.String()) {
			t.Fatalf("500 body leaks foreign user id: %s", rec.Body)
		}
	})
}

// ---------- PATCH /v1/members/{user_id} ----------

func TestChangeMemberRole_SuccessAndIdempotency(t *testing.T) {
	t.Parallel()

	w := memberRouteNewWorld(t)
	rec := w.do(http.MethodPatch, "/v1/members/"+w.devID.String(), w.tokens["admin"], `{"role":"operations"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	var out contracts.Member
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode member: %v body=%s", err, rec.Body)
	}
	if uuid.UUID(out.UserId) != w.devID || out.Role != contracts.MemberRoleOperations || out.Status != contracts.MemberStatusActive {
		t.Fatalf("unexpected member: %+v", out)
	}
	if len(w.store.audits) != 1 || w.store.audits[0].Action != application.ActionMemberRoleChanged {
		t.Fatalf("audits = %+v, want 1 member.role_changed event", w.store.audits)
	}

	// Setting the same role succeeds and appends no second event.
	recSame := w.do(http.MethodPatch, "/v1/members/"+w.devID.String(), w.tokens["owner"], `{"role":"operations"}`)
	if recSame.Code != http.StatusOK {
		t.Fatalf("idempotent status = %d, want 200; body=%s", recSame.Code, recSame.Body)
	}
	if len(w.store.audits) != 1 {
		t.Fatalf("audits = %d, want 1", len(w.store.audits))
	}
}

func TestChangeMemberRole_AccessAndErrorResponses(t *testing.T) {
	t.Parallel()

	w := memberRouteNewWorld(t)
	devPath := "/v1/members/" + w.devID.String()

	cases := []struct {
		name       string
		path       string
		bearer     string
		body       string
		wantStatus int
		wantCode   string
	}{
		{"anonymous", devPath, "", `{"role":"viewer"}`, http.StatusUnauthorized, memberRouteCodeMissingCreds},
		{"developer denied", devPath, w.tokens["developer"], `{"role":"viewer"}`, http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"secret key denied", devPath, w.secretKey, `{"role":"viewer"}`, http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"publishable key denied", devPath, w.pubKey, `{"role":"viewer"}`, http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"platform denied", devPath, w.tokens["platform"], `{"role":"viewer"}`, http.StatusForbidden, memberRouteCodeWrongAudience},
		{"suspended merchant denied", devPath, w.tokens["suspended_owner"], `{"role":"viewer"}`, http.StatusForbidden, memberRouteCodeMerchantNotActive},
		{"stale step-up", devPath, w.tokens["owner_stale"], `{"role":"viewer"}`, http.StatusForbidden, memberRouteCodeReauthRequired},
		{"missing auth_time", devPath, w.tokens["owner_no_auth_time"], `{"role":"viewer"}`, http.StatusForbidden, memberRouteCodeReauthRequired},
		{"invalid user_id", "/v1/members/not-a-uuid", w.tokens["owner"], `{"role":"viewer"}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"nil user_id", "/v1/members/" + uuid.Nil.String(), w.tokens["owner"], `{"role":"viewer"}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"empty body", devPath, w.tokens["owner"], "", http.StatusBadRequest, memberRouteCodeValidationError},
		{"missing role", devPath, w.tokens["owner"], `{}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"owner role rejected", devPath, w.tokens["owner"], `{"role":"owner"}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"unknown role", devPath, w.tokens["owner"], `{"role":"superadmin"}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"unknown field", devPath, w.tokens["owner"], `{"role":"viewer","extra":true}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"trailing json", devPath, w.tokens["owner"], `{"role":"viewer"} {}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"oversized body", devPath, w.tokens["owner"], strings.Repeat(" ", memberRouteMaxBodyBytes) + `{"role":"viewer"}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"unknown member", "/v1/members/" + uuid.NewString(), w.tokens["owner"], `{"role":"viewer"}`, http.StatusNotFound, memberRouteCodeNotFound},
		{"removed member", "/v1/members/" + w.removedID.String(), w.tokens["owner"], `{"role":"viewer"}`, http.StatusNotFound, memberRouteCodeNotFound},
		{"foreign member", "/v1/members/" + w.foreignID.String(), w.tokens["owner"], `{"role":"viewer"}`, http.StatusNotFound, memberRouteCodeNotFound},
		{"cannot change owner", "/v1/members/" + w.ownerID.String(), w.tokens["admin"], `{"role":"admin"}`, http.StatusConflict, memberRouteCodeCannotChangeOwner},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			memberRouteAssertProblem(t, w.do(http.MethodPatch, tc.path, tc.bearer, tc.body), tc.wantStatus, tc.wantCode)
		})
	}

	t.Run("storage error", func(t *testing.T) {
		t.Parallel()
		wErr := memberRouteNewWorld(t)
		wErr.store.txErr = errMemberRouteStoreDown
		memberRouteAssertProblem(t, wErr.do(http.MethodPatch, "/v1/members/"+wErr.devID.String(), wErr.tokens["owner"], `{"role":"viewer"}`), http.StatusInternalServerError, memberRouteCodeInternal)
	})

	t.Run("caller demoted under lock", func(t *testing.T) {
		t.Parallel()
		wDem := memberRouteNewWorld(t)
		// Demote the caller on entry to InMembershipTx, after authentication
		// succeeds, so the handler's ErrInsufficientRole mapping is exercised.
		hookRan := false
		wDem.store.beforeTx = func(s *memberRouteStore) {
			hookRan = true
			memberRouteDemoteUnderLock(s, wDem.merchantA, wDem.adminID)
		}
		memberRouteAssertProblem(t, wDem.do(http.MethodPatch, "/v1/members/"+wDem.devID.String(), wDem.tokens["admin"], `{"role":"viewer"}`), http.StatusForbidden, memberRouteCodeInsufficientScope)
		if !hookRan {
			t.Fatal("beforeTx hook did not run; request did not reach the handler")
		}
		if len(wDem.store.audits) != 0 {
			t.Fatalf("audits = %d, want 0", len(wDem.store.audits))
		}
	})
}

// ---------- DELETE /v1/members/{user_id} ----------

func TestRemoveMember_SuccessWithoutStepUp(t *testing.T) {
	t.Parallel()

	w := memberRouteNewWorld(t)
	// Stale auth_time succeeds because DELETE /v1/members/{user_id} has no step-up.
	rec := w.do(http.MethodDelete, "/v1/members/"+w.devID.String(), w.tokens["admin_stale"], "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("status = %d body=%q, want 204 empty", rec.Code, rec.Body.String())
	}
	if got := w.store.memberships[memberRouteKey{w.merchantA, w.devID}].Status; got != domain.MembershipRemoved {
		t.Fatalf("status = %q, want removed", got)
	}
	if len(w.store.audits) != 1 || w.store.audits[0].Action != application.ActionMemberRemoved {
		t.Fatalf("audits = %+v, want 1 member.removed event", w.store.audits)
	}
	// Removing again returns 404 not_found.
	memberRouteAssertProblem(t, w.do(http.MethodDelete, "/v1/members/"+w.devID.String(), w.tokens["owner"], ""), http.StatusNotFound, memberRouteCodeNotFound)
}

func TestRemoveMember_AccessAndErrorResponses(t *testing.T) {
	t.Parallel()

	w := memberRouteNewWorld(t)
	devPath := "/v1/members/" + w.devID.String()

	cases := []struct {
		name       string
		path       string
		bearer     string
		wantStatus int
		wantCode   string
	}{
		{"anonymous", devPath, "", http.StatusUnauthorized, memberRouteCodeMissingCreds},
		{"developer denied", devPath, w.tokens["developer"], http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"secret key denied", devPath, w.secretKey, http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"publishable key denied", devPath, w.pubKey, http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"platform denied", devPath, w.tokens["platform"], http.StatusForbidden, memberRouteCodeWrongAudience},
		{"suspended merchant denied", devPath, w.tokens["suspended_owner"], http.StatusForbidden, memberRouteCodeMerchantNotActive},
		{"invalid user_id", "/v1/members/not-a-uuid", w.tokens["owner"], http.StatusBadRequest, memberRouteCodeValidationError},
		{"nil user_id", "/v1/members/" + uuid.Nil.String(), w.tokens["owner"], http.StatusBadRequest, memberRouteCodeValidationError},
		{"unknown member", "/v1/members/" + uuid.NewString(), w.tokens["owner"], http.StatusNotFound, memberRouteCodeNotFound},
		{"removed member", "/v1/members/" + w.removedID.String(), w.tokens["owner"], http.StatusNotFound, memberRouteCodeNotFound},
		{"foreign member", "/v1/members/" + w.foreignID.String(), w.tokens["owner"], http.StatusNotFound, memberRouteCodeNotFound},
		{"cannot remove owner as admin", "/v1/members/" + w.ownerID.String(), w.tokens["admin"], http.StatusConflict, memberRouteCodeCannotRemoveOwner},
		{"cannot remove owner as self", "/v1/members/" + w.ownerID.String(), w.tokens["owner"], http.StatusConflict, memberRouteCodeCannotRemoveOwner},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			memberRouteAssertProblem(t, w.do(http.MethodDelete, tc.path, tc.bearer, ""), tc.wantStatus, tc.wantCode)
		})
	}

	t.Run("storage error", func(t *testing.T) {
		t.Parallel()
		wErr := memberRouteNewWorld(t)
		wErr.store.txErr = errMemberRouteStoreDown
		memberRouteAssertProblem(t, wErr.do(http.MethodDelete, "/v1/members/"+wErr.devID.String(), wErr.tokens["owner"], ""), http.StatusInternalServerError, memberRouteCodeInternal)
	})

	t.Run("caller demoted under lock", func(t *testing.T) {
		t.Parallel()
		wDem := memberRouteNewWorld(t)
		// Demote the caller on entry to InMembershipTx, after authentication
		// succeeds, so the handler's ErrInsufficientRole mapping is exercised.
		hookRan := false
		wDem.store.beforeTx = func(s *memberRouteStore) {
			hookRan = true
			memberRouteDemoteUnderLock(s, wDem.merchantA, wDem.adminID)
		}
		memberRouteAssertProblem(t, wDem.do(http.MethodDelete, "/v1/members/"+wDem.devID.String(), wDem.tokens["admin"], ""), http.StatusForbidden, memberRouteCodeInsufficientScope)
		if !hookRan {
			t.Fatal("beforeTx hook did not run; request did not reach the handler")
		}
		if len(wDem.store.audits) != 0 {
			t.Fatalf("audits = %d, want 0", len(wDem.store.audits))
		}
	})
}

// ---------- POST /v1/members/transfer-ownership ----------

func TestTransferOwnership_SuccessAndSelfNoOp(t *testing.T) {
	t.Parallel()

	w := memberRouteNewWorld(t)
	// Self transfer is a no-op with 204 and no audit event.
	recSelf := w.do(http.MethodPost, "/v1/members/transfer-ownership", w.tokens["owner"], `{"target_user_id":"`+w.ownerID.String()+`"}`)
	if recSelf.Code != http.StatusNoContent || len(w.store.audits) != 0 {
		t.Fatalf("self transfer: status=%d audits=%d, want 204 and 0", recSelf.Code, len(w.store.audits))
	}

	rec := w.do(http.MethodPost, "/v1/members/transfer-ownership", w.tokens["owner"], `{"target_user_id":"`+w.devID.String()+`"}`)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("status = %d body=%q, want 204 empty", rec.Code, rec.Body.String())
	}
	if got := w.store.memberships[memberRouteKey{w.merchantA, w.ownerID}].Role; got != domain.RoleAdmin {
		t.Fatalf("previous owner role = %q, want admin", got)
	}
	if got := w.store.memberships[memberRouteKey{w.merchantA, w.devID}].Role; got != domain.RoleOwner {
		t.Fatalf("new owner role = %q, want owner", got)
	}
	if len(w.store.audits) != 1 || w.store.audits[0].Action != application.ActionOwnershipTransferred {
		t.Fatalf("audits = %+v, want 1 merchant.ownership_transferred event", w.store.audits)
	}
}

func TestTransferOwnership_AccessAndErrorResponses(t *testing.T) {
	t.Parallel()

	w := memberRouteNewWorld(t)
	devBody := `{"target_user_id":"` + w.devID.String() + `"}`

	cases := []struct {
		name       string
		bearer     string
		body       string
		wantStatus int
		wantCode   string
	}{
		{"anonymous", "", devBody, http.StatusUnauthorized, memberRouteCodeMissingCreds},
		{"admin stale step-up", w.tokens["admin_stale"], devBody, http.StatusForbidden, memberRouteCodeReauthRequired},
		{"owner stale step-up", w.tokens["owner_stale"], devBody, http.StatusForbidden, memberRouteCodeReauthRequired},
		{"owner missing auth_time", w.tokens["owner_no_auth_time"], devBody, http.StatusForbidden, memberRouteCodeReauthRequired},
		{"developer denied", w.tokens["developer"], devBody, http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"secret key denied", w.secretKey, devBody, http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"publishable key denied", w.pubKey, devBody, http.StatusForbidden, memberRouteCodeInsufficientScope},
		{"platform denied", w.tokens["platform"], devBody, http.StatusForbidden, memberRouteCodeWrongAudience},
		{"suspended merchant denied", w.tokens["suspended_owner"], devBody, http.StatusForbidden, memberRouteCodeMerchantNotActive},
		{"empty body", w.tokens["owner"], "", http.StatusBadRequest, memberRouteCodeValidationError},
		{"missing target_user_id", w.tokens["owner"], `{}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"nil target_user_id", w.tokens["owner"], `{"target_user_id":"` + uuid.Nil.String() + `"}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"invalid target_user_id", w.tokens["owner"], `{"target_user_id":"not-a-uuid"}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"unknown field", w.tokens["owner"], `{"target_user_id":"` + w.devID.String() + `","extra":1}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"trailing json", w.tokens["owner"], devBody + ` {}`, http.StatusBadRequest, memberRouteCodeValidationError},
		{"oversized body", w.tokens["owner"], strings.Repeat(" ", memberRouteMaxBodyBytes) + devBody, http.StatusBadRequest, memberRouteCodeValidationError},
		{"unknown member", w.tokens["owner"], `{"target_user_id":"` + uuid.NewString() + `"}`, http.StatusNotFound, memberRouteCodeNotFound},
		{"removed member", w.tokens["owner"], `{"target_user_id":"` + w.removedID.String() + `"}`, http.StatusNotFound, memberRouteCodeNotFound},
		{"disabled target user", w.tokens["owner"], `{"target_user_id":"` + w.disabledID.String() + `"}`, http.StatusNotFound, memberRouteCodeNotFound},
		{"foreign member", w.tokens["owner"], `{"target_user_id":"` + w.foreignID.String() + `"}`, http.StatusNotFound, memberRouteCodeNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			memberRouteAssertProblem(t, w.do(http.MethodPost, "/v1/members/transfer-ownership", tc.bearer, tc.body), tc.wantStatus, tc.wantCode)
		})
	}

	t.Run("admin denied decision 14", func(t *testing.T) {
		t.Parallel()
		wAdm := memberRouteNewWorld(t)
		beforeMembers := maps.Clone(wAdm.store.memberships)
		beforeAudits := len(wAdm.store.audits)
		memberRouteAssertProblem(t, wAdm.do(http.MethodPost, "/v1/members/transfer-ownership", wAdm.tokens["admin"], `{"target_user_id":"`+wAdm.devID.String()+`"}`), http.StatusForbidden, memberRouteCodeInsufficientScope)
		if !maps.Equal(wAdm.store.memberships, beforeMembers) {
			t.Fatalf("memberships changed after denied transfer: got %+v, want %+v", wAdm.store.memberships, beforeMembers)
		}
		if len(wAdm.store.audits) != beforeAudits {
			t.Fatalf("audits = %d, want %d", len(wAdm.store.audits), beforeAudits)
		}
	})

	t.Run("owner mismatch maps to 409", func(t *testing.T) {
		t.Parallel()
		wMis := memberRouteNewWorld(t)
		wMis.store.overrideOwnerErr = true
		memberRouteAssertProblem(t, wMis.do(http.MethodPost, "/v1/members/transfer-ownership", wMis.tokens["owner"], `{"target_user_id":"`+wMis.devID.String()+`"}`), http.StatusConflict, memberRouteCodeOwnerMismatch)
	})

	t.Run("storage error", func(t *testing.T) {
		t.Parallel()
		wErr := memberRouteNewWorld(t)
		wErr.store.txErr = errMemberRouteStoreDown
		memberRouteAssertProblem(t, wErr.do(http.MethodPost, "/v1/members/transfer-ownership", wErr.tokens["owner"], `{"target_user_id":"`+wErr.devID.String()+`"}`), http.StatusInternalServerError, memberRouteCodeInternal)
	})
}
