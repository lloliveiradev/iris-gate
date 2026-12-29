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
	"strconv"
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
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Named fake fixtures and codes for the invitation HTTP handler tests. None is
// a real credential, key, token or email address.
const (
	invRouteSecretKeyPrefix     = "invsecprefix0001" // gitleaks:allow fixture: not a real API key
	invRouteRestrictedKeyPrefix = "invrstprefix0001" // gitleaks:allow fixture: not a real API key
	invRoutePubKeyPrefix        = "invpubprefix0001" // gitleaks:allow fixture: not a real API key
	invRouteKeySecret           = "fixture-invitation-key-secret"
	invRouteTokenPrefix         = "fixture-invite-http-token-"
	invRouteAcceptURLBase       = "https://app.example.test/en/invitations"

	invRouteOwnerEmail     = "owner.inv@example.test"
	invRouteAdminEmail     = "admin.inv@example.test"
	invRouteDevEmail       = "dev.inv@example.test"
	invRouteRemovedEmail   = "removed.inv@example.test"
	invRouteForeignEmail   = "foreign.inv@example.test"
	invRoutePendingEmail   = "pending.inv@example.test"
	invRouteSuspendedEmail = "suspended.inv@example.test"
	invRouteNewEmail       = "newcomer.inv@example.test"
	invRouteNewEmailUpper  = "newcomer.inv@EXAMPLE.TEST"
	invRoutePendingInvMail = "open.invite@example.test"
	invRouteExpiredInvMail = "expired.invite@example.test"
	invRouteRevokedInvMail = "revoked.invite@example.test"
	invRouteAcceptInvMail  = "accepted.invite@example.test"
	invRouteForeignInvMail = "foreign.invite@example.test"
	invRouteBadEmail       = "not-an-email"
	invRouteDisplayEmail   = "Alice <alice@example.test>"
	invRouteQuotedEmail    = `"alice"@example.test`

	invRouteDocActive    = "50000000000001"
	invRouteDocForeign   = "50000000000002"
	invRouteDocPending   = "50000000000003"
	invRouteDocSuspended = "50000000000004"

	invRouteCodeValidationError   = "validation_error"
	invRouteCodeMissingCreds      = "missing_credentials"
	invRouteCodeInsufficientScope = "insufficient_scope"
	invRouteCodeWrongAudience     = "wrong_audience"
	invRouteCodeMerchantNotActive = "merchant_not_active"
	invRouteCodeNotFound          = "not_found"
	invRouteCodeConflict          = "conflict"
	invRouteCodeUnavailable       = "invitation_unavailable"
	invRouteCodeInternal          = "internal"
	invRouteMaxBodyBytes          = 4 << 10
)

var (
	invRouteNow          = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	errInvRouteStoreDown = errors.New("invitation store unavailable")
	errInvRouteMailDown  = errors.New("smtp relay unavailable")
)

// ---------- invRoute-prefixed fakes ----------

type invRouteMemberKey struct {
	merchantID uuid.UUID
	userID     uuid.UUID
}

type invRouteStore struct {
	mu          sync.Mutex
	users       map[uuid.UUID]domain.User
	memberships map[invRouteMemberKey]domain.Membership
	invitations map[uuid.UUID]domain.Invitation
	audits      []domain.AuditEvent

	listErr    error
	txErr      error
	leakedRows []domain.Invitation
}

func invRouteNewStore() *invRouteStore {
	return &invRouteStore{
		users:       make(map[uuid.UUID]domain.User),
		memberships: make(map[invRouteMemberKey]domain.Membership),
		invitations: make(map[uuid.UUID]domain.Invitation),
	}
}

func (s *invRouteStore) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

func (s *invRouteStore) GetByEmail(_ context.Context, email string) (domain.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.users {
		if strings.EqualFold(u.Email, email) {
			return u, nil
		}
	}
	return domain.User{}, domain.ErrUserNotFound
}

func (s *invRouteStore) Create(context.Context, domain.User) error { return nil }

type invRouteMembershipRepo struct{ s *invRouteStore }

func (r invRouteMembershipRepo) Create(_ context.Context, m domain.Membership) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.memberships[invRouteMemberKey{m.MerchantID, m.UserID}] = m
	return nil
}

func (r invRouteMembershipRepo) Get(_ context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	m, ok := r.s.memberships[invRouteMemberKey{merchantID, userID}]
	if !ok {
		return domain.Membership{}, domain.ErrMembershipNotFound
	}
	return m, nil
}

func (r invRouteMembershipRepo) ListActiveByMerchant(context.Context, uuid.UUID) ([]domain.Membership, error) {
	return nil, nil
}

func (r invRouteMembershipRepo) ListActiveByUser(context.Context, uuid.UUID) ([]domain.Membership, error) {
	return nil, nil
}

func (s *invRouteStore) ListByMerchant(_ context.Context, merchantID uuid.UUID) ([]domain.Invitation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listErr != nil {
		return nil, s.listErr
	}
	if s.leakedRows != nil {
		return slices.Clone(s.leakedRows), nil
	}
	var out []domain.Invitation
	for _, inv := range s.invitations {
		if inv.MerchantID == merchantID {
			out = append(out, inv)
		}
	}
	slices.SortFunc(out, func(a, b domain.Invitation) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return bytes.Compare(b.ID[:], a.ID[:])
	})
	return out, nil
}

func (s *invRouteStore) InInvitationTx(ctx context.Context, fn func(context.Context, application.InvitationTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.txErr != nil {
		return s.txErr
	}
	invSnap := make(map[uuid.UUID]domain.Invitation, len(s.invitations))
	for k, v := range s.invitations {
		invSnap[k] = v
	}
	auditLen := len(s.audits)
	tx := &invRouteTx{s: s}
	if err := fn(ctx, application.InvitationTx{
		Writer:      tx,
		Pending:     tx,
		Revoker:     tx,
		Users:       tx,
		Memberships: tx,
		Raw:         nil,
	}); err != nil {
		s.invitations = invSnap
		s.audits = s.audits[:auditLen]
		return err
	}
	return nil
}

type invRouteTx struct{ s *invRouteStore }

func (t *invRouteTx) Create(_ context.Context, inv domain.Invitation) error {
	t.s.invitations[inv.ID] = inv
	return nil
}

func (t *invRouteTx) HasPendingInvitation(_ context.Context, merchantID uuid.UUID, email string, now time.Time) (bool, error) {
	for _, inv := range t.s.invitations {
		if inv.MerchantID == merchantID && strings.EqualFold(inv.Email, email) && inv.Pending(now) {
			return true, nil
		}
	}
	return false, nil
}

func (t *invRouteTx) RevokeByMerchant(_ context.Context, merchantID, id uuid.UUID, now time.Time) (domain.Invitation, error) {
	inv, ok := t.s.invitations[id]
	if !ok || inv.MerchantID != merchantID {
		return domain.Invitation{}, domain.ErrInvitationNotFound
	}
	if err := inv.Revoke(now); err != nil {
		return domain.Invitation{}, err
	}
	t.s.invitations[id] = inv
	return inv, nil
}

func (t *invRouteTx) GetByEmail(_ context.Context, email string) (domain.User, error) {
	for _, u := range t.s.users {
		if strings.EqualFold(u.Email, email) {
			return u, nil
		}
	}
	return domain.User{}, domain.ErrUserNotFound
}

func (t *invRouteTx) Get(_ context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	m, ok := t.s.memberships[invRouteMemberKey{merchantID, userID}]
	if !ok {
		return domain.Membership{}, domain.ErrMembershipNotFound
	}
	return m, nil
}

type invRouteAuditLog struct{ s *invRouteStore }

func (a invRouteAuditLog) Append(_ context.Context, _ application.Tx, e domain.AuditEvent) (domain.AuditEvent, error) {
	a.s.audits = append(a.s.audits, e)
	return e, nil
}

func (a invRouteAuditLog) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, nil
}

type invRouteHasher struct{}

func (invRouteHasher) Hash(s string) (string, error)    { return "h:" + s, nil }
func (invRouteHasher) Verify(s, h string) (bool, error) { return h == "h:"+s, nil }

type invRouteClock struct{ t time.Time }

func (c invRouteClock) Now() time.Time { return c.t }

type invRouteTokens struct {
	mu sync.Mutex
	n  int
}

func (g *invRouteTokens) NewOpaqueToken() (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	return invRouteTokenPrefix + strconv.Itoa(g.n), nil
}

type invRouteVerifier map[domain.Audience]map[string]application.AccessTokenClaims

func (v invRouteVerifier) Verify(token string, audience domain.Audience) (application.AccessTokenClaims, error) {
	c, ok := v[audience][token]
	if !ok {
		return application.AccessTokenClaims{}, domain.ErrAccessTokenInvalid
	}
	return c, nil
}

type invRouteStaffRepo struct {
	byUser map[uuid.UUID]domain.PlatformStaff
}

func (r invRouteStaffRepo) Create(context.Context, domain.PlatformStaff) error { return nil }
func (r invRouteStaffRepo) GetByUserID(_ context.Context, userID uuid.UUID) (domain.PlatformStaff, error) {
	st, ok := r.byUser[userID]
	if !ok {
		return domain.PlatformStaff{}, domain.ErrPlatformStaffNotFound
	}
	return st, nil
}

type invRouteWorld struct {
	router     http.Handler
	store      *invRouteStore
	mailer     *application.FakeMailer
	mailLogs   *bytes.Buffer
	merchantA  uuid.UUID
	merchantB  uuid.UUID
	pendingID  uuid.UUID
	suspendID  uuid.UUID
	ownerID    uuid.UUID
	adminID    uuid.UUID
	devID      uuid.UUID
	removedID  uuid.UUID
	foreignID  uuid.UUID
	pendingOID uuid.UUID
	tokens     map[string]string
	secretKey  string
	restrKey   string
	pubKey     string
}

func invRouteNewWorld(t *testing.T) *invRouteWorld {
	t.Helper()

	store := invRouteNewStore()
	fm := application.NewFakeMailer()
	var mailLogs bytes.Buffer
	w := &invRouteWorld{
		store:      store,
		mailer:     fm,
		mailLogs:   &mailLogs,
		merchantA:  uuid.New(),
		merchantB:  uuid.New(),
		pendingID:  uuid.New(),
		suspendID:  uuid.New(),
		ownerID:    uuid.New(),
		adminID:    uuid.New(),
		devID:      uuid.New(),
		removedID:  uuid.New(),
		foreignID:  uuid.New(),
		pendingOID: uuid.New(),
		tokens:     make(map[string]string),
	}

	merchants := newFakeMerchantRepo()
	for _, m := range []domain.Merchant{
		{ID: w.merchantA, Document: invRouteDocActive, Status: domain.MerchantActive},
		{ID: w.merchantB, Document: invRouteDocForeign, Status: domain.MerchantActive},
		{ID: w.pendingID, Document: invRouteDocPending, Status: domain.MerchantPending},
		{ID: w.suspendID, Document: invRouteDocSuspended, Status: domain.MerchantSuspended},
	} {
		if err := merchants.Create(context.Background(), m); err != nil {
			t.Fatalf("seed merchant: %v", err)
		}
	}

	hash, _ := invRouteHasher{}.Hash(invRouteKeySecret)
	keys := newFakeAPIKeyRepo()
	for _, k := range []domain.APIKey{
		{ID: uuid.New(), MerchantID: w.merchantA, Kind: domain.APIKeySecret, Prefix: invRouteSecretKeyPrefix, Hash: hash, Status: domain.APIKeyActive},
		{ID: uuid.New(), MerchantID: w.merchantA, Kind: domain.APIKeyRestricted, Prefix: invRouteRestrictedKeyPrefix, Hash: hash, Status: domain.APIKeyActive, Scopes: []string{string(domain.PermPaymentsRead)}},
		{ID: uuid.New(), MerchantID: w.merchantA, Kind: domain.APIKeyPublishable, Prefix: invRoutePubKeyPrefix, Status: domain.APIKeyActive},
	} {
		if err := keys.Create(context.Background(), k); err != nil {
			t.Fatalf("seed api key: %v", err)
		}
	}
	w.secretKey = domain.FormatToken(invRouteSecretKeyPrefix, invRouteKeySecret)
	w.restrKey = domain.RestrictedTokenScheme + "_" + invRouteRestrictedKeyPrefix + "." + invRouteKeySecret
	w.pubKey = domain.PublishableTokenScheme + "_" + invRoutePubKeyPrefix

	verifier := invRouteVerifier{
		domain.AudienceDashboard: {},
		domain.AudiencePlatform:  {},
	}
	seed := func(id, merchantID uuid.UUID, name, email string, role domain.Role, memStatus domain.MembershipStatus) {
		store.users[id] = domain.User{ID: id, Name: name, Email: email, Status: domain.UserActive}
		store.memberships[invRouteMemberKey{merchantID, id}] = domain.Membership{
			MerchantID: merchantID, UserID: id, Role: role, Status: memStatus, CreatedAt: invRouteNow.Add(-time.Hour),
		}
	}
	addToken := func(label string, userID, merchantID uuid.UUID, authTime time.Time) {
		tok := "jwt-inv-" + label
		verifier[domain.AudienceDashboard][tok] = application.AccessTokenClaims{
			UserID: userID, MerchantID: merchantID, SessionID: "sid-" + label, AuthTime: authTime,
		}
		w.tokens[label] = tok
	}

	seed(w.ownerID, w.merchantA, "Owner User", invRouteOwnerEmail, domain.RoleOwner, domain.MembershipActive)
	seed(w.adminID, w.merchantA, "Admin User", invRouteAdminEmail, domain.RoleAdmin, domain.MembershipActive)
	seed(w.devID, w.merchantA, "Dev User", invRouteDevEmail, domain.RoleDeveloper, domain.MembershipActive)
	seed(w.removedID, w.merchantA, "Removed User", invRouteRemovedEmail, domain.RoleViewer, domain.MembershipRemoved)
	seed(w.foreignID, w.merchantB, "Foreign User", invRouteForeignEmail, domain.RoleOwner, domain.MembershipActive)
	seed(w.pendingOID, w.pendingID, "Pending Owner", invRoutePendingEmail, domain.RoleOwner, domain.MembershipActive)
	suspendedOID := uuid.New()
	seed(suspendedOID, w.suspendID, "Suspended Owner", invRouteSuspendedEmail, domain.RoleOwner, domain.MembershipActive)

	addToken("owner", w.ownerID, w.merchantA, invRouteNow)
	addToken("owner_stale", w.ownerID, w.merchantA, invRouteNow.Add(-10*time.Minute))
	addToken("admin", w.adminID, w.merchantA, invRouteNow)
	addToken("developer", w.devID, w.merchantA, invRouteNow)
	addToken("foreign_owner", w.foreignID, w.merchantB, invRouteNow)
	addToken("pending_owner", w.pendingOID, w.pendingID, invRouteNow)
	addToken("suspended_owner", suspendedOID, w.suspendID, invRouteNow)

	staffID := uuid.New()
	store.users[staffID] = domain.User{ID: staffID, Status: domain.UserActive}
	staff := invRouteStaffRepo{byUser: map[uuid.UUID]domain.PlatformStaff{
		staffID: {UserID: staffID, Role: domain.PlatformAdmin},
	}}
	verifier[domain.AudiencePlatform]["jwt-inv-platform"] = application.AccessTokenClaims{
		UserID: staffID, SessionID: "sid-platform", AuthTime: invRouteNow,
	}
	w.tokens["platform"] = "jwt-inv-platform"

	clock := invRouteClock{t: invRouteNow}
	ids := &seqIDs{}
	audit := invRouteAuditLog{s: store}
	createUC, err := application.NewInviteMemberUseCase(application.InviteMemberDeps{
		Transactor:    store,
		Audit:         audit,
		Mail:          fm,
		Tokens:        &invRouteTokens{},
		IDs:           ids,
		Clock:         clock,
		Render:        mailer.InvitationMessage,
		AcceptURLBase: invRouteAcceptURLBase,
		Logger:        slog.New(slog.NewTextHandler(&mailLogs, nil)),
	})
	if err != nil {
		t.Fatalf("NewInviteMemberUseCase: %v", err)
	}
	auth := httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(keys, merchants, invRouteHasher{}, clock),
		application.NewAuthenticateAccessTokenUseCase(verifier, store, invRouteMembershipRepo{s: store}, staff, merchants),
		clock,
	)

	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess:    auth.RequireAccess,
		ListInvitations:  application.NewListInvitationsUseCase(store, clock),
		CreateInvitation: createUC,
		RevokeInvitation: application.NewRevokeInvitationUseCase(application.RevokeInvitationDeps{
			Transactor: store, Audit: audit, IDs: ids, Clock: clock,
		}),
		Clock: clock,
	})
	w.router = r
	return w
}

func (w *invRouteWorld) seedInvitation(merchantID uuid.UUID, email string, role domain.Role, createdAt, expiresAt time.Time, acceptedAt, revokedAt *time.Time) domain.Invitation {
	inv := domain.Invitation{
		ID:             uuid.New(),
		MerchantID:     merchantID,
		Email:          email,
		Role:           role,
		TokenHash:      application.HashInvitationToken(invRouteTokenPrefix + uuid.NewString()),
		InvitedByActor: "user:" + uuid.NewString(),
		CreatedAt:      createdAt,
		ExpiresAt:      expiresAt,
		AcceptedAt:     acceptedAt,
		RevokedAt:      revokedAt,
	}
	w.store.invitations[inv.ID] = inv
	return inv
}

func (w *invRouteWorld) do(method, path, bearer, body string) *httptest.ResponseRecorder {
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

func invRouteProblem(t *testing.T, rec *httptest.ResponseRecorder) contracts.Problem {
	t.Helper()
	var p contracts.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem: %v body=%s", err, rec.Body)
	}
	return p
}

func invRouteAssertProblem(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) contracts.Problem {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, wantStatus, rec.Body)
	}
	p := invRouteProblem(t, rec)
	if p.Code == nil || *p.Code != wantCode {
		t.Fatalf("problem code = %v, want %q; body=%s", p.Code, wantCode, rec.Body)
	}
	return p
}

// ---------- declaration tests ----------

func TestInvitationRoutes_Declarations(t *testing.T) {
	t.Parallel()

	exported := httpapi.Routes()
	cases := []struct {
		spec    httproute.RouteSpec
		method  string
		pattern string
	}{
		{httpapi.RouteListInvitations, http.MethodGet, "/v1/invitations"},
		{httpapi.RouteCreateInvitation, http.MethodPost, "/v1/invitations"},
		{httpapi.RouteRevokeInvitation, http.MethodPost, "/v1/invitations/{id}/revoke"},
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
			if tc.spec.RequireStepUp {
				t.Fatal("RequireStepUp = true, want false")
			}
			if !slices.Contains(exported, tc.spec) {
				t.Fatalf("%s is not exported in httpapi.Routes()", tc.spec.Key())
			}
		})
	}
}

// ---------- GET /v1/invitations ----------

func TestListInvitations_PrecedenceAndFiltering(t *testing.T) {
	t.Parallel()

	w := invRouteNewWorld(t)
	past := invRouteNow.Add(-time.Hour)
	acceptedAt := invRouteNow.Add(-30 * time.Minute)
	revokedAt := invRouteNow.Add(-20 * time.Minute)

	// Precedence: accepted > revoked > expired > pending.
	accepted := w.seedInvitation(w.merchantA, invRouteAcceptInvMail, domain.RoleAdmin, invRouteNow.Add(-4*time.Hour), past, &acceptedAt, &revokedAt)
	revoked := w.seedInvitation(w.merchantA, invRouteRevokedInvMail, domain.RoleDeveloper, invRouteNow.Add(-3*time.Hour), past, nil, &revokedAt)
	expired := w.seedInvitation(w.merchantA, invRouteExpiredInvMail, domain.RoleOperations, invRouteNow.Add(-2*time.Hour), invRouteNow, nil, nil)
	pending := w.seedInvitation(w.merchantA, invRoutePendingInvMail, domain.RoleViewer, invRouteNow.Add(-time.Hour), invRouteNow.Add(domain.InvitationTTL), nil, nil)
	foreign := w.seedInvitation(w.merchantB, invRouteForeignInvMail, domain.RoleViewer, invRouteNow, invRouteNow.Add(domain.InvitationTTL), nil, nil)

	rec := w.do(http.MethodGet, "/v1/invitations", w.tokens["owner_stale"], "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	raw := rec.Body.String()
	if strings.Contains(raw, foreign.ID.String()) || strings.Contains(raw, invRouteForeignInvMail) || strings.Contains(raw, "token_hash") {
		t.Fatalf("response leaked foreign invitation or token hash: %s", raw)
	}
	var out contracts.InvitationList
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode invitation list: %v body=%s", err, raw)
	}
	want := []struct {
		id     uuid.UUID
		status contracts.InvitationStatus
	}{
		{pending.ID, contracts.InvitationStatusPending},
		{expired.ID, contracts.InvitationStatusExpired},
		{revoked.ID, contracts.InvitationStatusRevoked},
		{accepted.ID, contracts.InvitationStatusAccepted},
	}
	if len(out.Data) != len(want) {
		t.Fatalf("len(data) = %d, want %d; body=%s", len(out.Data), len(want), raw)
	}
	for i, tc := range want {
		if uuid.UUID(out.Data[i].Id) != tc.id || out.Data[i].Status != tc.status {
			t.Errorf("data[%d] = (%s, %s), want (%s, %s)", i, out.Data[i].Id, out.Data[i].Status, tc.id, tc.status)
		}
	}

	// Empty list encodes [] instead of null.
	wEmpty := invRouteNewWorld(t)
	recEmpty := wEmpty.do(http.MethodGet, "/v1/invitations", wEmpty.tokens["owner"], "")
	if recEmpty.Code != http.StatusOK || strings.TrimSpace(recEmpty.Body.String()) != `{"data":[]}` {
		t.Fatalf("empty list = %d %s, want 200 {\"data\":[]}", recEmpty.Code, recEmpty.Body)
	}
}

func TestListInvitations_AccessControlAndErrors(t *testing.T) {
	t.Parallel()

	w := invRouteNewWorld(t)
	cases := []struct {
		name     string
		bearer   string
		wantCode int
		problem  string
	}{
		{"anonymous", "", http.StatusUnauthorized, invRouteCodeMissingCreds},
		{"owner", w.tokens["owner"], http.StatusOK, ""},
		{"admin", w.tokens["admin"], http.StatusOK, ""},
		{"pending owner", w.tokens["pending_owner"], http.StatusOK, ""},
		{"developer denied", w.tokens["developer"], http.StatusForbidden, invRouteCodeInsufficientScope},
		{"secret key denied", w.secretKey, http.StatusForbidden, invRouteCodeInsufficientScope},
		{"restricted key denied", w.restrKey, http.StatusForbidden, invRouteCodeInsufficientScope},
		{"publishable key denied", w.pubKey, http.StatusForbidden, invRouteCodeInsufficientScope},
		{"platform token denied", w.tokens["platform"], http.StatusForbidden, invRouteCodeWrongAudience},
		{"suspended merchant denied", w.tokens["suspended_owner"], http.StatusForbidden, invRouteCodeMerchantNotActive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := w.do(http.MethodGet, "/v1/invitations", tc.bearer, "")
			if tc.problem != "" {
				invRouteAssertProblem(t, rec, tc.wantCode, tc.problem)
				return
			}
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantCode, rec.Body)
			}
		})
	}

	t.Run("storage error", func(t *testing.T) {
		t.Parallel()
		wErr := invRouteNewWorld(t)
		wErr.store.listErr = errInvRouteStoreDown
		invRouteAssertProblem(t, wErr.do(http.MethodGet, "/v1/invitations", wErr.tokens["owner"], ""), http.StatusInternalServerError, invRouteCodeInternal)
	})

	t.Run("leaked foreign row fails closed", func(t *testing.T) {
		t.Parallel()
		wLeak := invRouteNewWorld(t)
		wLeak.store.leakedRows = []domain.Invitation{{
			ID: uuid.New(), MerchantID: wLeak.merchantB, Email: invRouteForeignInvMail, Role: domain.RoleViewer,
			ExpiresAt: invRouteNow.Add(time.Hour), CreatedAt: invRouteNow,
		}}
		rec := wLeak.do(http.MethodGet, "/v1/invitations", wLeak.tokens["owner"], "")
		invRouteAssertProblem(t, rec, http.StatusInternalServerError, invRouteCodeInternal)
		if strings.Contains(rec.Body.String(), invRouteForeignInvMail) {
			t.Fatalf("500 body leaked foreign email: %s", rec.Body)
		}
	})
}

// ---------- POST /v1/invitations ----------

func TestCreateInvitation_SuccessAndMailerFailure(t *testing.T) {
	t.Parallel()

	t.Run("creates under principal merchant without returning token", func(t *testing.T) {
		t.Parallel()
		w := invRouteNewWorld(t)
		rec := w.do(http.MethodPost, "/v1/invitations", w.tokens["foreign_owner"], `{"email":"`+invRouteNewEmailUpper+`","role":"developer"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body)
		}
		var out contracts.Invitation
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode invitation: %v body=%s", err, rec.Body)
		}
		if string(out.Email) != invRouteNewEmail || out.Role != contracts.MemberRoleDeveloper || out.Status != contracts.InvitationStatusPending {
			t.Fatalf("unexpected invitation: %+v", out)
		}
		if strings.Contains(rec.Body.String(), invRouteTokenPrefix) || strings.Contains(rec.Body.String(), "token_hash") {
			t.Fatalf("response leaked invitation token: %s", rec.Body)
		}
		stored := w.store.invitations[uuid.UUID(out.Id)]
		if stored.MerchantID != w.merchantB {
			t.Fatalf("stored merchant_id = %s, want %s", stored.MerchantID, w.merchantB)
		}
		if len(w.store.audits) != 1 || w.store.audits[0].Action != application.ActionMemberInvited {
			t.Fatalf("audits = %+v, want 1 member.invited event", w.store.audits)
		}
		if msgs := w.mailer.Messages(); len(msgs) != 1 || msgs[0].To != invRouteNewEmail {
			t.Fatalf("messages = %+v, want 1 email to %s", msgs, invRouteNewEmail)
		}
	})

	t.Run("returns 201 even when mailer fails after commit", func(t *testing.T) {
		t.Parallel()
		w := invRouteNewWorld(t)
		w.mailer.FailWith(errInvRouteMailDown)
		rec := w.do(http.MethodPost, "/v1/invitations", w.tokens["owner_stale"], `{"email":"`+invRouteNewEmail+`","role":"viewer"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body)
		}
		if len(w.store.invitations) != 1 || len(w.store.audits) != 1 {
			t.Fatalf("invitations=%d audits=%d, want 1 and 1", len(w.store.invitations), len(w.store.audits))
		}
		logged := w.mailLogs.String()
		if strings.Contains(logged, invRouteNewEmail) || strings.Contains(logged, invRouteTokenPrefix) {
			t.Fatalf("mail failure log leaked email or token: %s", logged)
		}
	})
}

func TestCreateInvitation_ConflictsAndErrors(t *testing.T) {
	t.Parallel()

	w := invRouteNewWorld(t)
	w.seedInvitation(w.merchantA, invRoutePendingInvMail, domain.RoleViewer, invRouteNow.Add(-time.Hour), invRouteNow.Add(time.Hour), nil, nil)

	t.Run("active member conflict hides email", func(t *testing.T) {
		t.Parallel()
		rec := w.do(http.MethodPost, "/v1/invitations", w.tokens["owner"], `{"email":"`+invRouteDevEmail+`","role":"viewer"}`)
		p := invRouteAssertProblem(t, rec, http.StatusConflict, invRouteCodeConflict)
		if p.Detail == nil || *p.Detail != application.DetailInvitationConflict {
			t.Fatalf("detail = %v, want %q", p.Detail, application.DetailInvitationConflict)
		}
		if strings.Contains(rec.Body.String(), invRouteDevEmail) {
			t.Fatalf("conflict response echoed email: %s", rec.Body)
		}
	})

	t.Run("pending invitation conflict hides email", func(t *testing.T) {
		t.Parallel()
		rec := w.do(http.MethodPost, "/v1/invitations", w.tokens["owner"], `{"email":"`+invRoutePendingInvMail+`","role":"admin"}`)
		p := invRouteAssertProblem(t, rec, http.StatusConflict, invRouteCodeConflict)
		if p.Detail == nil || *p.Detail != application.DetailInvitationConflict {
			t.Fatalf("detail = %v, want %q", p.Detail, application.DetailInvitationConflict)
		}
		if strings.Contains(rec.Body.String(), invRoutePendingInvMail) {
			t.Fatalf("conflict response echoed email: %s", rec.Body)
		}
	})

	t.Run("removed member may be reinvited", func(t *testing.T) {
		t.Parallel()
		wRe := invRouteNewWorld(t)
		rec := wRe.do(http.MethodPost, "/v1/invitations", wRe.tokens["admin"], `{"email":"`+invRouteRemovedEmail+`","role":"operations"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body)
		}
	})

	cases := []struct {
		name       string
		bearer     string
		body       string
		wantStatus int
		wantCode   string
	}{
		{"anonymous", "", `{"email":"` + invRouteNewEmail + `","role":"viewer"}`, http.StatusUnauthorized, invRouteCodeMissingCreds},
		{"developer denied", w.tokens["developer"], `{"email":"` + invRouteNewEmail + `","role":"viewer"}`, http.StatusForbidden, invRouteCodeInsufficientScope},
		{"secret key denied", w.secretKey, `{"email":"` + invRouteNewEmail + `","role":"viewer"}`, http.StatusForbidden, invRouteCodeInsufficientScope},
		{"restricted key denied", w.restrKey, `{"email":"` + invRouteNewEmail + `","role":"viewer"}`, http.StatusForbidden, invRouteCodeInsufficientScope},
		{"publishable key denied", w.pubKey, `{"email":"` + invRouteNewEmail + `","role":"viewer"}`, http.StatusForbidden, invRouteCodeInsufficientScope},
		{"platform denied", w.tokens["platform"], `{"email":"` + invRouteNewEmail + `","role":"viewer"}`, http.StatusForbidden, invRouteCodeWrongAudience},
		{"suspended merchant denied", w.tokens["suspended_owner"], `{"email":"` + invRouteNewEmail + `","role":"viewer"}`, http.StatusForbidden, invRouteCodeMerchantNotActive},
		{"empty body", w.tokens["owner"], "", http.StatusBadRequest, invRouteCodeValidationError},
		{"missing email", w.tokens["owner"], `{"role":"viewer"}`, http.StatusBadRequest, invRouteCodeValidationError},
		{"missing role", w.tokens["owner"], `{"email":"` + invRouteNewEmail + `"}`, http.StatusBadRequest, invRouteCodeValidationError},
		{"invalid email", w.tokens["owner"], `{"email":"` + invRouteBadEmail + `","role":"viewer"}`, http.StatusBadRequest, invRouteCodeValidationError},
		{"display name email rejected", w.tokens["owner"], `{"email":"` + invRouteDisplayEmail + `","role":"viewer"}`, http.StatusBadRequest, invRouteCodeValidationError},
		{"quoted email rejected", w.tokens["owner"], `{"email":` + strconv.Quote(invRouteQuotedEmail) + `,"role":"viewer"}`, http.StatusBadRequest, invRouteCodeValidationError},
		{"owner role rejected", w.tokens["owner"], `{"email":"` + invRouteNewEmail + `","role":"owner"}`, http.StatusBadRequest, invRouteCodeValidationError},
		{"unknown role rejected", w.tokens["owner"], `{"email":"` + invRouteNewEmail + `","role":"superadmin"}`, http.StatusBadRequest, invRouteCodeValidationError},
		{"merchant_id field rejected", w.tokens["owner"], `{"email":"` + invRouteNewEmail + `","role":"viewer","merchant_id":"` + w.merchantB.String() + `"}`, http.StatusBadRequest, invRouteCodeValidationError},
		{"trailing json rejected", w.tokens["owner"], `{"email":"` + invRouteNewEmail + `","role":"viewer"} {}`, http.StatusBadRequest, invRouteCodeValidationError},
		{"oversized body rejected", w.tokens["owner"], strings.Repeat(" ", invRouteMaxBodyBytes) + `{"email":"` + invRouteNewEmail + `","role":"viewer"}`, http.StatusBadRequest, invRouteCodeValidationError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := w.do(http.MethodPost, "/v1/invitations", tc.bearer, tc.body)
			invRouteAssertProblem(t, rec, tc.wantStatus, tc.wantCode)
			if tc.wantStatus == http.StatusBadRequest && strings.Contains(rec.Body.String(), invRouteBadEmail) {
				t.Fatalf("validation response echoed email: %s", rec.Body)
			}
		})
	}

	t.Run("pending owner allowed", func(t *testing.T) {
		t.Parallel()
		wPend := invRouteNewWorld(t)
		rec := wPend.do(http.MethodPost, "/v1/invitations", wPend.tokens["pending_owner"], `{"email":"`+invRouteNewEmail+`","role":"risk_analyst"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body)
		}
	})

	t.Run("storage error", func(t *testing.T) {
		t.Parallel()
		wErr := invRouteNewWorld(t)
		wErr.store.txErr = errInvRouteStoreDown
		invRouteAssertProblem(t, wErr.do(http.MethodPost, "/v1/invitations", wErr.tokens["owner"], `{"email":"`+invRouteNewEmail+`","role":"viewer"}`), http.StatusInternalServerError, invRouteCodeInternal)
	})
}

// ---------- POST /v1/invitations/{id}/revoke ----------

func TestRevokeInvitation_SuccessAndErrors(t *testing.T) {
	t.Parallel()

	w := invRouteNewWorld(t)
	acceptedAt := invRouteNow.Add(-time.Hour)
	revokedAt := invRouteNow.Add(-30 * time.Minute)
	pending := w.seedInvitation(w.merchantA, invRoutePendingInvMail, domain.RoleDeveloper, invRouteNow.Add(-time.Hour), invRouteNow.Add(time.Hour), nil, nil)
	expired := w.seedInvitation(w.merchantA, invRouteExpiredInvMail, domain.RoleViewer, invRouteNow.Add(-2*time.Hour), invRouteNow.Add(-time.Minute), nil, nil)
	revoked := w.seedInvitation(w.merchantA, invRouteRevokedInvMail, domain.RoleViewer, invRouteNow.Add(-2*time.Hour), invRouteNow.Add(time.Hour), nil, &revokedAt)
	accepted := w.seedInvitation(w.merchantA, invRouteAcceptInvMail, domain.RoleViewer, invRouteNow.Add(-2*time.Hour), invRouteNow.Add(time.Hour), &acceptedAt, nil)
	foreign := w.seedInvitation(w.merchantB, invRouteForeignInvMail, domain.RoleViewer, invRouteNow.Add(-time.Hour), invRouteNow.Add(time.Hour), nil, nil)

	// Foreign merchant revoke matches missing id and does not mutate state.
	recForeign := w.do(http.MethodPost, "/v1/invitations/"+foreign.ID.String()+"/revoke", w.tokens["owner"], "")
	recMissing := w.do(http.MethodPost, "/v1/invitations/"+uuid.NewString()+"/revoke", w.tokens["owner"], "")
	invRouteAssertProblem(t, recForeign, http.StatusNotFound, invRouteCodeNotFound)
	if recForeign.Code != recMissing.Code || recForeign.Body.String() != recMissing.Body.String() {
		t.Fatalf("foreign revoke response differs from missing:\n%s\n%s", recForeign.Body, recMissing.Body)
	}
	if w.store.invitations[foreign.ID].RevokedAt != nil {
		t.Fatal("foreign invitation was mutated")
	}

	cases := []struct {
		name       string
		path       string
		bearer     string
		wantStatus int
		wantCode   string
	}{
		{"anonymous", "/v1/invitations/" + pending.ID.String() + "/revoke", "", http.StatusUnauthorized, invRouteCodeMissingCreds},
		{"developer denied", "/v1/invitations/" + pending.ID.String() + "/revoke", w.tokens["developer"], http.StatusForbidden, invRouteCodeInsufficientScope},
		{"secret key denied", "/v1/invitations/" + pending.ID.String() + "/revoke", w.secretKey, http.StatusForbidden, invRouteCodeInsufficientScope},
		{"restricted key denied", "/v1/invitations/" + pending.ID.String() + "/revoke", w.restrKey, http.StatusForbidden, invRouteCodeInsufficientScope},
		{"publishable key denied", "/v1/invitations/" + pending.ID.String() + "/revoke", w.pubKey, http.StatusForbidden, invRouteCodeInsufficientScope},
		{"platform denied", "/v1/invitations/" + pending.ID.String() + "/revoke", w.tokens["platform"], http.StatusForbidden, invRouteCodeWrongAudience},
		{"suspended merchant denied", "/v1/invitations/" + pending.ID.String() + "/revoke", w.tokens["suspended_owner"], http.StatusForbidden, invRouteCodeMerchantNotActive},
		{"invalid uuid", "/v1/invitations/not-a-uuid/revoke", w.tokens["owner"], http.StatusBadRequest, invRouteCodeValidationError},
		{"nil uuid", "/v1/invitations/" + uuid.Nil.String() + "/revoke", w.tokens["owner"], http.StatusBadRequest, invRouteCodeValidationError},
		{"expired unavailable", "/v1/invitations/" + expired.ID.String() + "/revoke", w.tokens["owner"], http.StatusConflict, invRouteCodeUnavailable},
		{"already revoked unavailable", "/v1/invitations/" + revoked.ID.String() + "/revoke", w.tokens["owner"], http.StatusConflict, invRouteCodeUnavailable},
		{"accepted unavailable", "/v1/invitations/" + accepted.ID.String() + "/revoke", w.tokens["owner"], http.StatusConflict, invRouteCodeUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			invRouteAssertProblem(t, w.do(http.MethodPost, tc.path, tc.bearer, ""), tc.wantStatus, tc.wantCode)
		})
	}

	// Revoke pending invitation succeeds without step-up.
	rec := w.do(http.MethodPost, "/v1/invitations/"+pending.ID.String()+"/revoke", w.tokens["owner_stale"], "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	var out contracts.Invitation
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode invitation: %v body=%s", err, rec.Body)
	}
	if uuid.UUID(out.Id) != pending.ID || out.Status != contracts.InvitationStatusRevoked {
		t.Fatalf("unexpected revoked invitation: %+v", out)
	}
	if len(w.store.audits) != 1 || w.store.audits[0].Action != application.ActionInvitationRevoked {
		t.Fatalf("audits = %+v, want 1 invitation.revoked event", w.store.audits)
	}

	t.Run("pending owner allowed", func(t *testing.T) {
		t.Parallel()
		wPend := invRouteNewWorld(t)
		inv := wPend.seedInvitation(wPend.pendingID, invRoutePendingInvMail, domain.RoleRiskAnalyst, invRouteNow.Add(-time.Hour), invRouteNow.Add(time.Hour), nil, nil)
		rec := wPend.do(http.MethodPost, "/v1/invitations/"+inv.ID.String()+"/revoke", wPend.tokens["pending_owner"], "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body)
		}
		var out contracts.Invitation
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode invitation: %v body=%s", err, rec.Body)
		}
		if uuid.UUID(out.Id) != inv.ID || out.Status != contracts.InvitationStatusRevoked {
			t.Fatalf("unexpected revoked invitation: %+v", out)
		}
		if len(wPend.store.audits) != 1 || wPend.store.audits[0].Action != application.ActionInvitationRevoked {
			t.Fatalf("audits = %+v, want 1 invitation.revoked event", wPend.store.audits)
		}
	})

	t.Run("storage error", func(t *testing.T) {
		t.Parallel()
		wErr := invRouteNewWorld(t)
		inv := wErr.seedInvitation(wErr.merchantA, invRoutePendingInvMail, domain.RoleViewer, invRouteNow.Add(-time.Hour), invRouteNow.Add(time.Hour), nil, nil)
		wErr.store.txErr = errInvRouteStoreDown
		invRouteAssertProblem(t, wErr.do(http.MethodPost, "/v1/invitations/"+inv.ID.String()+"/revoke", wErr.tokens["owner"], ""), http.StatusInternalServerError, invRouteCodeInternal)
	})
}

func TestInvitationHandlers_LogsNeverContainEmailOrToken(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	w := invRouteNewWorld(t)
	w.seedInvitation(w.merchantA, invRoutePendingInvMail, domain.RoleViewer, invRouteNow.Add(-time.Hour), invRouteNow.Add(time.Hour), nil, nil)

	invRouteAssertProblem(t, w.do(http.MethodPost, "/v1/invitations", w.tokens["owner"], `{"email":"`+invRoutePendingInvMail+`","role":"viewer"}`), http.StatusConflict, invRouteCodeConflict)
	invRouteAssertProblem(t, w.do(http.MethodPost, "/v1/invitations", w.tokens["owner"], `{"email":"`+invRouteDevEmail+`","role":"viewer"}`), http.StatusConflict, invRouteCodeConflict)
	invRouteAssertProblem(t, w.do(http.MethodPost, "/v1/invitations", w.tokens["owner"], `{"email":"`+invRouteBadEmail+`","role":"viewer"}`), http.StatusBadRequest, invRouteCodeValidationError)

	w.store.txErr = errInvRouteStoreDown
	rec500 := w.do(http.MethodPost, "/v1/invitations", w.tokens["owner"], `{"email":"`+invRouteNewEmail+`","role":"viewer"}`)
	invRouteAssertProblem(t, rec500, http.StatusInternalServerError, invRouteCodeInternal)

	logged := buf.String()
	if strings.TrimSpace(logged) == "" {
		t.Fatal("expected slog output to be non-empty")
	}
	for _, secret := range []string{invRoutePendingInvMail, invRouteDevEmail, invRouteBadEmail, invRouteNewEmail, invRouteTokenPrefix} {
		if strings.Contains(logged, secret) {
			t.Fatalf("slog output leaked %q: %s", secret, logged)
		}
		if strings.Contains(rec500.Body.String(), secret) {
			t.Fatalf("500 response leaked %q: %s", secret, rec500.Body)
		}
	}
}
