package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

const (
	auditCodeValidationError = "validation_error"
	auditCodeInsufficient    = "insufficient_scope"
	auditCodeWrongAudience   = "wrong_audience"
	auditCodeMerchantPaused  = "merchant_not_active"
)

type fakeAuditLogStore struct {
	events []domain.AuditEvent
	err    error
	// raw, when set, is returned as is, bypassing merchant scoping, to test
	// the use case's defense in depth.
	raw []domain.AuditEvent
}

func (f *fakeAuditLogStore) Append(_ context.Context, _ application.Tx, e domain.AuditEvent) (domain.AuditEvent, error) {
	f.events = append(f.events, e)
	return e, nil
}

func (f *fakeAuditLogStore) ListByMerchant(_ context.Context, merchantID uuid.UUID, filter application.AuditListFilter) ([]domain.AuditEvent, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.raw != nil {
		return slices.Clone(f.raw), nil
	}
	var out []domain.AuditEvent
	for _, e := range f.events {
		if e.MerchantID == nil || *e.MerchantID != merchantID {
			continue
		}
		if filter.Action != "" && e.Action != filter.Action {
			continue
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b domain.AuditEvent) int {
		if !a.OccurredAt.Equal(b.OccurredAt) {
			if a.OccurredAt.After(b.OccurredAt) {
				return -1
			}
			return 1
		}
		return bytes.Compare(b.ID[:], a.ID[:])
	})
	if filter.After != nil {
		var after []domain.AuditEvent
		for _, e := range out {
			if e.OccurredAt.Before(filter.After.OccurredAt) ||
				(e.OccurredAt.Equal(filter.After.OccurredAt) && bytes.Compare(e.ID[:], filter.After.ID[:]) < 0) {
				after = append(after, e)
			}
		}
		out = after
	}
	if limit := filter.FetchLimit(); len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

type auditWorld struct {
	router     http.Handler
	store      *fakeAuditLogStore
	merchantA  uuid.UUID
	merchantB  uuid.UUID
	pendingID  uuid.UUID
	suspendID  uuid.UUID
	tokens     map[string]string
	secretKeyA string
	pubKeyA    string
	// restrictedLogsA holds logs.read; restrictedPayA only payments.read.
	restrictedLogsA string
	restrictedPayA  string
}

func newAuditWorld(t *testing.T) *auditWorld {
	t.Helper()
	w := &auditWorld{
		store:     &fakeAuditLogStore{},
		merchantA: uuid.New(),
		merchantB: uuid.New(),
		pendingID: uuid.New(),
		suspendID: uuid.New(),
		tokens:    map[string]string{},
	}

	merchants := newFakeMerchantRepo()
	for _, m := range []domain.Merchant{
		{ID: w.merchantA, Document: "10000000000001", Status: domain.MerchantActive},
		{ID: w.merchantB, Document: "10000000000002", Status: domain.MerchantActive},
		{ID: w.pendingID, Document: "10000000000003", Status: domain.MerchantPending},
		{ID: w.suspendID, Document: "10000000000004", Status: domain.MerchantSuspended},
	} {
		if err := merchants.Create(context.Background(), m); err != nil {
			t.Fatalf("seed merchant: %v", err)
		}
	}

	keys := newFakeAPIKeyRepo()
	hash, _ := fakeHasher{}.Hash(fakeKeySecret)
	for _, k := range []domain.APIKey{
		{ID: uuid.New(), MerchantID: w.merchantA, Kind: domain.APIKeySecret, Prefix: "auditseca0000001", Hash: hash, Status: domain.APIKeyActive},
		{ID: uuid.New(), MerchantID: w.merchantA, Kind: domain.APIKeyPublishable, Prefix: "auditpuba0000001", Status: domain.APIKeyActive},
		{ID: uuid.New(), MerchantID: w.merchantA, Kind: domain.APIKeyRestricted, Prefix: "auditrlga0000001", Hash: hash, Status: domain.APIKeyActive, Scopes: []string{string(domain.PermLogsRead)}},
		{ID: uuid.New(), MerchantID: w.merchantA, Kind: domain.APIKeyRestricted, Prefix: "auditrpya0000001", Hash: hash, Status: domain.APIKeyActive, Scopes: []string{string(domain.PermPaymentsRead)}},
	} {
		if err := keys.Create(context.Background(), k); err != nil {
			t.Fatalf("seed api key: %v", err)
		}
	}
	w.secretKeyA = domain.FormatToken("auditseca0000001", fakeKeySecret)
	w.pubKeyA = domain.PublishableTokenScheme + "_auditpuba0000001"
	w.restrictedLogsA = domain.RestrictedTokenScheme + "_auditrlga0000001." + fakeKeySecret
	w.restrictedPayA = domain.RestrictedTokenScheme + "_auditrpya0000001." + fakeKeySecret

	users := fakeUserRepo{byID: map[uuid.UUID]domain.User{}}
	members := fakeMembershipRepo{byKey: map[membershipKey]domain.Membership{}}
	staff := fakeStaffRepo{byUser: map[uuid.UUID]domain.PlatformStaff{}}
	verifier := fakeTokenVerifier{
		domain.AudienceDashboard: {},
		domain.AudiencePlatform:  {},
	}

	addMember := func(name string, merchantID uuid.UUID, role domain.Role) {
		uid := uuid.New()
		tok := "jwt-" + name
		users.byID[uid] = domain.User{ID: uid, Status: domain.UserActive}
		members.byKey[membershipKey{merchantID, uid}] = domain.Membership{
			MerchantID: merchantID, UserID: uid, Role: role, Status: domain.MembershipActive,
		}
		verifier[domain.AudienceDashboard][tok] = application.AccessTokenClaims{
			UserID: uid, MerchantID: merchantID, SessionID: "sid-" + name, AuthTime: authTestNow,
		}
		w.tokens[name] = tok
	}
	for _, role := range []domain.Role{
		domain.RoleOwner, domain.RoleAdmin, domain.RoleDeveloper,
		domain.RoleOperations, domain.RoleRiskAnalyst, domain.RoleViewer,
	} {
		addMember(string(role), w.merchantA, role)
	}
	addMember("pending_owner", w.pendingID, domain.RoleOwner)
	addMember("suspended_owner", w.suspendID, domain.RoleOwner)

	staffID := uuid.New()
	users.byID[staffID] = domain.User{ID: staffID, Status: domain.UserActive}
	staff.byUser[staffID] = domain.PlatformStaff{UserID: staffID, Role: domain.PlatformAdmin}
	verifier[domain.AudiencePlatform]["jwt-platform"] = application.AccessTokenClaims{
		UserID: staffID, SessionID: "sid-platform", AuthTime: authTestNow,
	}
	w.tokens["platform"] = "jwt-platform"

	clock := fixedClock{t: authTestNow}
	auth := httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(keys, merchants, fakeHasher{}, clock),
		application.NewAuthenticateAccessTokenUseCase(verifier, users, members, staff, merchants),
		clock,
	)
	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess:   auth.RequireAccess,
		ListAuditEvents: application.NewListAuditEventsUseCase(w.store),
		Clock:           clock,
	})
	w.router = r
	return w
}

func (w *auditWorld) get(path, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func TestRouteListAuditEvents_Declaration(t *testing.T) {
	t.Parallel()

	spec := httpapi.RouteListAuditEvents
	if spec.Method != http.MethodGet || spec.Pattern != "/v1/audit-events" {
		t.Fatalf("route = %s %s, want GET /v1/audit-events", spec.Method, spec.Pattern)
	}
	if spec.TenantScope != httproute.ScopeTenant {
		t.Fatalf("TenantScope = %q, want %q", spec.TenantScope, httproute.ScopeTenant)
	}
	if spec.Access != httproute.Merchant(string(domain.PermLogsRead)) {
		t.Fatalf("Access = %v, want merchant logs.read", spec.Access)
	}
	if !spec.AllowPendingMerchant {
		t.Fatal("AllowPendingMerchant = false, want true")
	}
	if !slices.Contains(httpapi.Routes(), spec) {
		t.Fatal("RouteListAuditEvents is not exported in httpapi.Routes()")
	}
}

func TestListAuditEvents_PaginationActionFilterAndResponseShape(t *testing.T) {
	t.Parallel()

	w := newAuditWorld(t)
	base := time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC)
	e1 := domain.AuditEvent{
		ID:         uuid.MustParse("00000000-0000-4000-8000-000000000011"),
		MerchantID: &w.merchantA,
		Action:     "api_key.created",
		EntityType: "api_key",
		EntityID:   "key-1",
		Actor:      actor.Actor{Type: actor.TypeUser, ID: "user-1", RequestID: "req-1"},
		Data:       map[string]any{"kind": "secret"},
		PrevHash:   domain.GenesisAuditHash(),
		Hash:       bytes.Repeat([]byte{0xab}, domain.AuditHashSize),
		OccurredAt: base,
	}
	e2 := domain.AuditEvent{
		ID:         uuid.MustParse("00000000-0000-4000-8000-000000000012"),
		MerchantID: &w.merchantA,
		Action:     "member.invited",
		EntityType: "invitation",
		EntityID:   "inv-1",
		Actor:      actor.Actor{Type: actor.TypeAPIKey, ID: "key-actor"},
		Data:       nil,
		OccurredAt: base.Add(time.Second),
	}
	e3 := domain.AuditEvent{
		ID:         uuid.MustParse("00000000-0000-4000-8000-000000000013"),
		MerchantID: &w.merchantA,
		Action:     "api_key.created",
		EntityType: "api_key",
		EntityID:   "key-2",
		Actor:      actor.Actor{Type: actor.TypeUser, ID: "user-1", RequestID: "req-2"},
		Data:       map[string]any{"kind": "restricted"},
		OccurredAt: base.Add(2 * time.Second),
	}
	// Another merchant's event and a platform event must never appear.
	foreign := domain.AuditEvent{
		ID: uuid.New(), MerchantID: &w.merchantB, Action: "api_key.created",
		EntityType: "api_key", EntityID: "foreign-key",
		Actor: actor.Actor{Type: actor.TypeUser, ID: "user-b"}, OccurredAt: base.Add(3 * time.Second),
	}
	platform := domain.AuditEvent{
		ID: uuid.New(), MerchantID: nil, Action: "staff.granted",
		EntityType: "platform_staff", EntityID: "staff-1",
		Actor: actor.Actor{Type: actor.TypeSystem, ID: "irisctl"}, OccurredAt: base.Add(4 * time.Second),
	}
	w.store.events = []domain.AuditEvent{e1, e2, e3, foreign, platform}

	// Page 1: limit=2 returns [e3, e2] and next_cursor.
	rec1 := w.get("/v1/audit-events?limit=2", w.tokens["admin"])
	if rec1.Code != http.StatusOK {
		t.Fatalf("page 1 status = %d body=%s", rec1.Code, rec1.Body)
	}
	if strings.Contains(rec1.Body.String(), "prev_hash") || strings.Contains(rec1.Body.String(), `"hash"`) {
		t.Fatalf("response exposes internal chain hashes: %s", rec1.Body)
	}
	var page1 contracts.AuditEventPage
	if err := json.Unmarshal(rec1.Body.Bytes(), &page1); err != nil {
		t.Fatalf("decode page 1: %v body=%s", err, rec1.Body)
	}
	if len(page1.Data) != 2 || uuid.UUID(page1.Data[0].Id) != e3.ID || uuid.UUID(page1.Data[1].Id) != e2.ID {
		t.Fatalf("page 1 data = %+v, want [e3, e2]", page1.Data)
	}
	if page1.NextCursor == nil || *page1.NextCursor == "" {
		t.Fatal("page 1 next_cursor is nil, want cursor")
	}
	// Optional fields: e3 has request_id, e2 omits request_id and gets empty data map.
	if page1.Data[0].RequestId == nil || *page1.Data[0].RequestId != "req-2" {
		t.Errorf("e3 request_id = %v, want req-2", page1.Data[0].RequestId)
	}
	if page1.Data[1].RequestId != nil {
		t.Errorf("e2 request_id = %v, want nil", *page1.Data[1].RequestId)
	}
	if page1.Data[1].Data == nil {
		t.Error("e2 data = nil, want empty object")
	}

	// Page 2: follow next_cursor -> returns [e1] and nil next_cursor.
	rec2 := w.get("/v1/audit-events?limit=2&cursor="+url.QueryEscape(*page1.NextCursor), w.tokens["admin"])
	if rec2.Code != http.StatusOK {
		t.Fatalf("page 2 status = %d body=%s", rec2.Code, rec2.Body)
	}
	var page2 contracts.AuditEventPage
	if err := json.Unmarshal(rec2.Body.Bytes(), &page2); err != nil {
		t.Fatalf("decode page 2: %v body=%s", err, rec2.Body)
	}
	if len(page2.Data) != 1 || uuid.UUID(page2.Data[0].Id) != e1.ID || page2.NextCursor != nil {
		t.Fatalf("page 2 = %+v, want [e1] with nil next_cursor", page2)
	}

	// Action filter: only api_key.created events of merchantA.
	recAction := w.get("/v1/audit-events?action=api_key.created", w.tokens["admin"])
	if recAction.Code != http.StatusOK {
		t.Fatalf("action status = %d body=%s", recAction.Code, recAction.Body)
	}
	var filtered contracts.AuditEventPage
	if err := json.Unmarshal(recAction.Body.Bytes(), &filtered); err != nil {
		t.Fatalf("decode filtered: %v", err)
	}
	if len(filtered.Data) != 2 || uuid.UUID(filtered.Data[0].Id) != e3.ID || uuid.UUID(filtered.Data[1].Id) != e1.ID {
		t.Fatalf("filtered = %+v, want [e3, e1]", filtered.Data)
	}

	// Empty page encodes data as [] rather than null.
	recEmpty := w.get("/v1/audit-events?action=staff.granted", w.tokens["admin"])
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("empty status = %d body=%s", recEmpty.Code, recEmpty.Body)
	}
	if strings.TrimSpace(recEmpty.Body.String()) != `{"data":[]}` {
		t.Fatalf("empty body = %s, want {\"data\":[]}", recEmpty.Body)
	}
}

func TestListAuditEvents_AccessControlAndMerchantStatus(t *testing.T) {
	t.Parallel()

	w := newAuditWorld(t)
	cases := []struct {
		name     string
		bearer   string
		wantCode int
		problem  string
	}{
		{"anonymous", "", http.StatusUnauthorized, codeMissingCredentials},
		{"owner", w.tokens["owner"], http.StatusOK, ""},
		{"admin", w.tokens["admin"], http.StatusOK, ""},
		{"developer", w.tokens["developer"], http.StatusOK, ""},
		{"operations denied", w.tokens["operations"], http.StatusForbidden, auditCodeInsufficient},
		{"risk_analyst denied", w.tokens["risk_analyst"], http.StatusForbidden, auditCodeInsufficient},
		{"viewer denied", w.tokens["viewer"], http.StatusForbidden, auditCodeInsufficient},
		{"secret key allowed", w.secretKeyA, http.StatusOK, ""},
		{"publishable key denied", w.pubKeyA, http.StatusForbidden, auditCodeInsufficient},
		{"restricted key with logs.read allowed", w.restrictedLogsA, http.StatusOK, ""},
		{"restricted key without logs.read denied", w.restrictedPayA, http.StatusForbidden, auditCodeInsufficient},
		{"platform token denied", w.tokens["platform"], http.StatusForbidden, auditCodeWrongAudience},
		{"pending merchant allowed", w.tokens["pending_owner"], http.StatusOK, ""},
		{"suspended merchant denied", w.tokens["suspended_owner"], http.StatusForbidden, auditCodeMerchantPaused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := w.get("/v1/audit-events", tc.bearer)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantCode, rec.Body)
			}
			if tc.problem != "" && problemCode(t, rec) != tc.problem {
				t.Fatalf("problem code = %q, want %q; body=%s", problemCode(t, rec), tc.problem, rec.Body)
			}
		})
	}
}

func TestListAuditEvents_QueryValidation(t *testing.T) {
	t.Parallel()

	w := newAuditWorld(t)
	badQueries := []string{
		"/v1/audit-events?limit=",
		"/v1/audit-events?limit=abc",
		"/v1/audit-events?limit=0",
		"/v1/audit-events?limit=-5",
		"/v1/audit-events?limit=101",
		"/v1/audit-events?cursor=",
		"/v1/audit-events?cursor=not-a-valid-cursor",
		"/v1/audit-events?cursor=" + strings.Repeat("a", application.MaxAuditCursorLength+1),
		// Malformed percent-escapes must not silently fall back to page one.
		"/v1/audit-events?cursor=%ZZ",
		"/v1/audit-events?limit=%ZZ",
		"/v1/audit-events?action=%ZZ",
		// Repeated parameters are ambiguous.
		"/v1/audit-events?limit=10&limit=20",
		"/v1/audit-events?cursor=a&cursor=b",
		"/v1/audit-events?action=x&action=y",
		// The base64 decoder would skip an encoded line break.
		"/v1/audit-events?cursor=" + url.QueryEscape(validAuditCursor()+"\n"),
	}
	for _, path := range badQueries {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			rec := w.get(path, w.tokens["owner"])
			if rec.Code != http.StatusBadRequest || problemCode(t, rec) != auditCodeValidationError {
				t.Fatalf("GET %s: status %d body=%s, want 400 %s", path, rec.Code, rec.Body, auditCodeValidationError)
			}
		})
	}
}

func TestListAuditEvents_InternalError(t *testing.T) {
	t.Parallel()

	cases := map[string]error{
		"storage unavailable": errors.New("postgres unavailable"),
		// A corrupted stored row fails to decode with domain.ErrValidation;
		// that is a server fault, not a bad client cursor.
		"stored row fails validation": fmt.Errorf("decode audit data: %w", domain.ErrValidation),
	}
	for name, storeErr := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newAuditWorld(t)
			w.store.err = storeErr
			for _, path := range []string{"/v1/audit-events", "/v1/audit-events?cursor=" + validAuditCursor()} {
				rec := w.get(path, w.tokens["owner"])
				if rec.Code != http.StatusInternalServerError || problemCode(t, rec) != codeInternalError {
					t.Fatalf("GET %s: status %d body=%s, want 500 %s", path, rec.Code, rec.Body, codeInternalError)
				}
			}
		})
	}
}

func TestListAuditEvents_LeakedRowIsInternalAndNotExposed(t *testing.T) {
	t.Parallel()

	w := newAuditWorld(t)
	leakedID := uuid.New()
	w.store.raw = []domain.AuditEvent{{
		ID:         leakedID,
		MerchantID: &w.merchantB,
		Action:     "api_key.created",
		EntityType: "api_key",
		Actor:      actor.Actor{Type: actor.TypeSystem, ID: "irisctl"},
		OccurredAt: authTestNow,
	}}
	rec := w.get("/v1/audit-events", w.tokens["owner"])
	if rec.Code != http.StatusInternalServerError || problemCode(t, rec) != codeInternalError {
		t.Fatalf("status %d body=%s, want 500 %s", rec.Code, rec.Body, codeInternalError)
	}
	if strings.Contains(rec.Body.String(), leakedID.String()) {
		t.Fatalf("500 body leaks the event id: %s", rec.Body)
	}
}

// validAuditCursor returns a well-formed cursor that matches no stored row.
func validAuditCursor() string {
	return application.EncodeAuditCursor(application.AuditCursor{OccurredAt: authTestNow, ID: uuid.New()})
}
