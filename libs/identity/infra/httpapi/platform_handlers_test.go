package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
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
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Named fake fixtures and codes for the platform merchant handler tests. None
// is a real credential, key, token, document or email address.
const (
	platRouteAdminBearer     = "fixture-platform-admin-bearer"
	platRouteDashboardBearer = "fixture-dashboard-owner-bearer"
	platRouteKeyPrefix       = "platkeyprefix001" // gitleaks:allow fixture: not a real API key
	platRouteInviteToken     = "fixture-platform-owner-invite-token"
	platRouteAcceptURLBase   = "https://app.example.test/en/invitations"

	platRoutePath         = "/v1/platform/merchants"
	platRouteLegalName    = "Acme Payments Ltda"
	platRouteOwnerEmail   = "new.owner@example.test"
	platRouteContactEmail = "contact.plat@example.test"
	platRouteReason       = "fixture chargeback review"

	platRouteDocPending   = "60000000000001"
	platRouteDocActive    = "60000000000002"
	platRouteDocSuspended = "60000000000003"
	platRouteDocNew       = "60000000000009"

	platRouteCodeDocumentExists = "document_already_exists"
	platRouteLegalNameMaxRunes  = 120
	platRouteQueryMaxRunes      = 120
	platRouteReasonMaxRunes     = 500
	platRouteMaxBodyBytes       = 4 << 10
)

var (
	platRouteNow          = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	errPlatRouteStoreDown = errors.New("platform merchant store unavailable")
	errPlatRouteMailDown  = errors.New("smtp relay unavailable")
)

// ---------- fakes ----------

// platRouteStore keeps merchants, invitations and audit rows in memory. A
// failed transaction restores all three, as Postgres would.
type platRouteStore struct {
	merchants   map[uuid.UUID]domain.Merchant
	invitations []domain.Invitation
	audits      []domain.AuditEvent

	listErr error
	txErr   error
	filters []application.PlatformMerchantFilter
}

func (s *platRouteStore) List(_ context.Context, filter application.PlatformMerchantFilter) ([]domain.Merchant, error) {
	s.filters = append(s.filters, filter)
	if s.listErr != nil {
		return nil, s.listErr
	}
	out := []domain.Merchant{}
	for _, m := range s.merchants {
		if filter.Status != "" && m.Status != filter.Status {
			continue
		}
		if !strings.Contains(strings.ToLower(m.LegalName), strings.ToLower(filter.Query)) {
			continue
		}
		if filter.After != nil && platRouteCompare(m.CreatedAt, m.ID, filter.After.CreatedAt, filter.After.ID) <= 0 {
			continue
		}
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b domain.Merchant) int {
		return platRouteCompare(a.CreatedAt, a.ID, b.CreatedAt, b.ID)
	})
	return out[:min(len(out), filter.FetchLimit())], nil
}

// platRouteCompare orders (created_at DESC, id DESC).
func platRouteCompare(aAt time.Time, aID uuid.UUID, bAt time.Time, bID uuid.UUID) int {
	if c := bAt.Compare(aAt); c != 0 {
		return c
	}
	return bytes.Compare(bID[:], aID[:])
}

func (s *platRouteStore) inTx(fn func() error) error {
	if s.txErr != nil {
		return s.txErr
	}
	merchants, invitations, audits := maps.Clone(s.merchants), len(s.invitations), len(s.audits)
	if err := fn(); err != nil {
		s.merchants, s.invitations, s.audits = merchants, s.invitations[:invitations], s.audits[:audits]
		return err
	}
	return nil
}

func (s *platRouteStore) InPlatformMerchantCreateTx(ctx context.Context, fn func(context.Context, application.PlatformMerchantCreateTx) error) error {
	return s.inTx(func() error {
		return fn(ctx, application.PlatformMerchantCreateTx{Merchants: platRouteMerchants{s}, Invitations: platRouteInvitations{s}})
	})
}

func (s *platRouteStore) InPlatformMerchantTransitionTx(ctx context.Context, fn func(context.Context, application.PlatformMerchantTransitionTx) error) error {
	return s.inTx(func() error {
		return fn(ctx, application.PlatformMerchantTransitionTx{Merchants: platRouteMerchants{s}})
	})
}

func (s *platRouteStore) Append(_ context.Context, _ application.Tx, e domain.AuditEvent) (domain.AuditEvent, error) {
	s.audits = append(s.audits, e)
	return e, nil
}

func (s *platRouteStore) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, nil
}

type platRouteMerchants struct{ s *platRouteStore }

func (r platRouteMerchants) Create(_ context.Context, m domain.Merchant) error {
	for _, existing := range r.s.merchants {
		if existing.Document == m.Document {
			return domain.ErrDocumentExists
		}
	}
	r.s.merchants[m.ID] = m
	return nil
}

func (r platRouteMerchants) LockByID(_ context.Context, id uuid.UUID) (domain.Merchant, error) {
	m, ok := r.s.merchants[id]
	if !ok {
		return domain.Merchant{}, domain.ErrMerchantNotFound
	}
	return m, nil
}

func (r platRouteMerchants) UpdateStatus(_ context.Context, m domain.Merchant) (domain.Merchant, error) {
	r.s.merchants[m.ID] = m
	return m, nil
}

type platRouteInvitations struct{ s *platRouteStore }

func (r platRouteInvitations) Create(_ context.Context, inv domain.Invitation) error {
	r.s.invitations = append(r.s.invitations, inv)
	return nil
}

type platRouteTokens struct{}

func (platRouteTokens) NewOpaqueToken() (string, error) { return platRouteInviteToken, nil }

// ---------- world ----------

type platRouteWorld struct {
	router    http.Handler
	store     *platRouteStore
	mailer    *application.FakeMailer
	pending   domain.Merchant
	active    domain.Merchant
	suspended domain.Merchant
	staffID   uuid.UUID
	secretKey string
}

// platRouteNewWorld mounts the five routes on the real use cases, behind the
// real access middleware unless guard replaces it.
func platRouteNewWorld(t *testing.T, guard httproute.Guard) *platRouteWorld {
	t.Helper()

	approvedAt := platRouteNow.Add(-24 * time.Hour)
	seed := func(name, document string, status domain.MerchantStatus, age time.Duration) domain.Merchant {
		m := domain.Merchant{
			ID: uuid.New(), LegalName: name, Document: document, ContactEmail: platRouteContactEmail,
			Status: status, Onboarding: domain.MerchantSelfSignup, CreatedAt: platRouteNow.Add(-age),
		}
		if status != domain.MerchantPending {
			m.ApprovedAt = &approvedAt
		}
		return m
	}
	w := &platRouteWorld{
		mailer:    application.NewFakeMailer(),
		pending:   seed("Pending Store", platRouteDocPending, domain.MerchantPending, time.Hour),
		active:    seed("Active Store", platRouteDocActive, domain.MerchantActive, 2*time.Hour),
		suspended: seed("Suspended Shop", platRouteDocSuspended, domain.MerchantSuspended, 3*time.Hour),
		staffID:   uuid.New(),
	}
	w.store = &platRouteStore{merchants: map[uuid.UUID]domain.Merchant{
		w.pending.ID: w.pending, w.active.ID: w.active, w.suspended.ID: w.suspended,
	}}

	clock := fixedClock{t: platRouteNow}
	if guard == nil {
		guard = w.accessMiddleware(t, clock).RequireAccess
	}
	ids := &seqIDs{}
	create, err := application.NewCreatePlatformMerchantUseCase(application.CreatePlatformMerchantDeps{
		Transactor: w.store, Audit: w.store, Mail: w.mailer, Tokens: platRouteTokens{}, IDs: ids, Clock: clock,
		Render: mailer.InvitationMessage, AcceptURLBase: platRouteAcceptURLBase, Logger: slog.Default(),
	})
	if err != nil {
		t.Fatalf("NewCreatePlatformMerchantUseCase: %v", err)
	}
	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess:          guard,
		ListPlatformMerchants:  application.NewListPlatformMerchantsUseCase(w.store),
		CreatePlatformMerchant: create,
		ApproveMerchant: application.NewApproveMerchantUseCase(application.ApproveMerchantDeps{
			Transactor: w.store, Audit: w.store, IDs: ids, Clock: clock,
		}),
		SuspendMerchant: application.NewSuspendMerchantUseCase(application.SuspendMerchantDeps{
			Transactor: w.store, Audit: w.store, IDs: ids, Clock: clock,
		}),
		ReactivateMerchant: application.NewReactivateMerchantUseCase(application.ReactivateMerchantDeps{
			Transactor: w.store, Audit: w.store, IDs: ids, Clock: clock,
		}),
		Clock: clock,
	})
	w.router = r
	return w
}

// accessMiddleware knows a platform admin, a dashboard owner of the active
// merchant and a secret key of that merchant.
func (w *platRouteWorld) accessMiddleware(t *testing.T, clock application.Clock) *httpapi.Authenticator {
	t.Helper()

	merchants := newFakeMerchantRepo()
	if err := merchants.Create(context.Background(), w.active); err != nil {
		t.Fatalf("seed merchant: %v", err)
	}
	hash, _ := fakeHasher{}.Hash(fakeKeySecret)
	keys := newFakeAPIKeyRepo()
	if err := keys.Create(context.Background(), domain.APIKey{
		ID: uuid.New(), MerchantID: w.active.ID, Kind: domain.APIKeySecret,
		Prefix: platRouteKeyPrefix, Hash: hash, Status: domain.APIKeyActive,
	}); err != nil {
		t.Fatalf("seed api key: %v", err)
	}
	w.secretKey = domain.FormatToken(platRouteKeyPrefix, fakeKeySecret)

	ownerID := uuid.New()
	users := fakeUserRepo{byID: map[uuid.UUID]domain.User{
		w.staffID: {ID: w.staffID, Status: domain.UserActive},
		ownerID:   {ID: ownerID, Status: domain.UserActive},
	}}
	members := fakeMembershipRepo{byKey: map[membershipKey]domain.Membership{
		{w.active.ID, ownerID}: {MerchantID: w.active.ID, UserID: ownerID, Role: domain.RoleOwner, Status: domain.MembershipActive},
	}}
	staff := fakeStaffRepo{byUser: map[uuid.UUID]domain.PlatformStaff{
		w.staffID: {UserID: w.staffID, Role: domain.PlatformAdmin},
	}}
	verifier := fakeTokenVerifier{
		domain.AudiencePlatform: {platRouteAdminBearer: {
			UserID: w.staffID, SessionID: "sid-platform", AuthTime: platRouteNow,
		}},
		domain.AudienceDashboard: {platRouteDashboardBearer: {
			UserID: ownerID, MerchantID: w.active.ID, SessionID: "sid-dashboard", AuthTime: platRouteNow,
		}},
	}
	return httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(keys, merchants, fakeHasher{}, clock),
		application.NewAuthenticateAccessTokenUseCase(verifier, users, members, staff, merchants),
		clock,
	)
}

func (w *platRouteWorld) do(method, path, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func (w *platRouteWorld) list(query string) *httptest.ResponseRecorder {
	return w.do(http.MethodGet, platRoutePath+query, platRouteAdminBearer, "")
}

func (w *platRouteWorld) transition(id, action, body string) *httptest.ResponseRecorder {
	return w.do(http.MethodPost, platRoutePath+"/"+id+"/"+action, platRouteAdminBearer, body)
}

func platRouteCreateBody(legalName, document, ownerEmail string) string {
	raw, _ := json.Marshal(map[string]string{"legal_name": legalName, "document": document, "owner_email": ownerEmail})
	return string(raw)
}

func platRouteDecode[T any](t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) T {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, wantStatus, rec.Body)
	}
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode body: %v body=%s", err, rec.Body)
	}
	return out
}

func platRouteIDs(page contracts.MerchantPage) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(page.Data))
	for _, m := range page.Data {
		ids = append(ids, uuid.UUID(m.Id))
	}
	return ids
}

// ---------- declaration and access ----------

func TestPlatformMerchantRoutes_Declarations(t *testing.T) {
	t.Parallel()

	cases := []struct {
		spec    httproute.RouteSpec
		method  string
		pattern string
	}{
		{httpapi.RouteListPlatformMerchants, http.MethodGet, platRoutePath},
		{httpapi.RouteCreatePlatformMerchant, http.MethodPost, platRoutePath},
		{httpapi.RouteApproveMerchant, http.MethodPost, platRoutePath + "/{id}/approve"},
		{httpapi.RouteSuspendMerchant, http.MethodPost, platRoutePath + "/{id}/suspend"},
		{httpapi.RouteReactivateMerchant, http.MethodPost, platRoutePath + "/{id}/reactivate"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.pattern, func(t *testing.T) {
			t.Parallel()
			if tc.spec.Method != tc.method || tc.spec.Pattern != tc.pattern {
				t.Fatalf("route = %s, want %s %s", tc.spec.Key(), tc.method, tc.pattern)
			}
			if tc.spec.TenantScope != httproute.ScopePlatform {
				t.Errorf("TenantScope = %q, want %q", tc.spec.TenantScope, httproute.ScopePlatform)
			}
			if tc.spec.Access != httproute.Platform(string(domain.PermPlatformMerchantsManage)) {
				t.Errorf("Access = %v, want platform merchants.manage", tc.spec.Access)
			}
			if err := tc.spec.Validate(); err != nil {
				t.Errorf("Validate: %v", err)
			}
			if !slices.Contains(httpapi.Routes(), tc.spec) {
				t.Errorf("%s is not exported in httpapi.Routes()", tc.spec.Key())
			}
		})
	}
}

// platRouteCalls is one well-formed request per route. Each would succeed for
// a platform admin.
func platRouteCalls(w *platRouteWorld) map[string]func(bearer string) *httptest.ResponseRecorder {
	post := func(id uuid.UUID, action string) func(string) *httptest.ResponseRecorder {
		return func(bearer string) *httptest.ResponseRecorder {
			return w.do(http.MethodPost, platRoutePath+"/"+id.String()+"/"+action, bearer, "")
		}
	}
	return map[string]func(string) *httptest.ResponseRecorder{
		"list": func(bearer string) *httptest.ResponseRecorder {
			return w.do(http.MethodGet, platRoutePath, bearer, "")
		},
		"create": func(bearer string) *httptest.ResponseRecorder {
			return w.do(http.MethodPost, platRoutePath, bearer, platRouteCreateBody(platRouteLegalName, platRouteDocNew, platRouteOwnerEmail))
		},
		"approve":    post(w.pending.ID, "approve"),
		"suspend":    post(w.active.ID, "suspend"),
		"reactivate": post(w.suspended.ID, "reactivate"),
	}
}

func (w *platRouteWorld) assertUntouched(t *testing.T) {
	t.Helper()
	if len(w.store.audits) != 0 || len(w.store.invitations) != 0 || len(w.store.merchants) != 3 ||
		len(w.store.filters) != 0 || len(w.mailer.Messages()) != 0 {
		t.Errorf("a refused call reached the store or the mailer: %+v", w.store)
	}
	for _, seeded := range []domain.Merchant{w.pending, w.active, w.suspended} {
		if got := w.store.merchants[seeded.ID].Status; got != seeded.Status {
			t.Errorf("merchant status = %s, want %s", got, seeded.Status)
		}
	}
}

func TestPlatformMerchantRoutes_OnlyPlatformStaffMayCall(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		bearer     func(*platRouteWorld) string
		wantStatus int
		wantCode   string
	}{
		"anonymous":       {func(*platRouteWorld) string { return "" }, http.StatusUnauthorized, invRouteCodeMissingCreds},
		"unknown token":   {func(*platRouteWorld) string { return fakeUnknownAccessJWT }, http.StatusUnauthorized, codeInvalidToken},
		"dashboard token": {func(*platRouteWorld) string { return platRouteDashboardBearer }, http.StatusForbidden, invRouteCodeWrongAudience},
		"secret api key":  {func(w *platRouteWorld) string { return w.secretKey }, http.StatusForbidden, invRouteCodeInsufficientScope},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := platRouteNewWorld(t, nil)
			for route, call := range platRouteCalls(w) {
				t.Run(route, func(t *testing.T) {
					invRouteAssertProblem(t, call(tc.bearer(w)), tc.wantStatus, tc.wantCode)
				})
			}
			w.assertUntouched(t)
		})
	}
}

// The handlers refuse a caller that is not platform staff even when the access
// middleware lets it through.
func TestPlatformMerchantHandlers_RefuseNonPlatformPrincipalsWithoutTheMiddleware(t *testing.T) {
	t.Parallel()

	t.Run("no principal", func(t *testing.T) {
		t.Parallel()
		w := platRouteNewWorld(t, func(httproute.RouteSpec) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler { return next }
		})
		for route, call := range platRouteCalls(w) {
			t.Run(route, func(t *testing.T) {
				invRouteAssertProblem(t, call(""), http.StatusUnauthorized, "no_principal")
			})
		}
		w.assertUntouched(t)
	})

	t.Run("dashboard principal", func(t *testing.T) {
		t.Parallel()
		var auth *httpapi.Authenticator
		w := platRouteNewWorld(t, func(httproute.RouteSpec) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
					auth.Authenticate(next).ServeHTTP(rw, r)
				})
			}
		})
		auth = w.accessMiddleware(t, fixedClock{t: platRouteNow})
		for route, call := range platRouteCalls(w) {
			t.Run(route, func(t *testing.T) {
				invRouteAssertProblem(t, call(platRouteDashboardBearer), http.StatusForbidden, invRouteCodeWrongAudience)
			})
		}
		w.assertUntouched(t)
	})
}

// ---------- GET /v1/platform/merchants ----------

func TestListPlatformMerchants_FiltersAndPaginates(t *testing.T) {
	t.Parallel()

	w := platRouteNewWorld(t, nil)
	for name, tc := range map[string]struct {
		query string
		want  []uuid.UUID
	}{
		"newest first":       {"", []uuid.UUID{w.pending.ID, w.active.ID, w.suspended.ID}},
		"status":             {"?status=suspended", []uuid.UUID{w.suspended.ID}},
		"search":             {"?q=" + url.QueryEscape(" STORE "), []uuid.UUID{w.pending.ID, w.active.ID}},
		"status and search":  {"?status=active&q=store", []uuid.UUID{w.active.ID}},
		"empty search":       {"?q=", []uuid.UUID{w.pending.ID, w.active.ID, w.suspended.ID}},
		"no match":           {"?q=nothing", []uuid.UUID{}},
		"longest search":     {"?q=" + strings.Repeat("x", platRouteQueryMaxRunes), []uuid.UUID{}},
		"smallest page":      {"?limit=1", []uuid.UUID{w.pending.ID}},
		"largest page limit": {"?limit=100", []uuid.UUID{w.pending.ID, w.active.ID, w.suspended.ID}},
	} {
		t.Run(name, func(t *testing.T) {
			page := platRouteDecode[contracts.MerchantPage](t, w.list(tc.query), http.StatusOK)
			if page.Data == nil {
				t.Fatal("data = null, want an array")
			}
			if got := platRouteIDs(page); !slices.Equal(got, tc.want) {
				t.Fatalf("ids = %v, want %v", got, tc.want)
			}
		})
	}

	first := platRouteDecode[contracts.MerchantPage](t, w.list("?limit=2"), http.StatusOK)
	if first.NextCursor == nil {
		t.Fatal("next_cursor is missing on the first page")
	}
	second := platRouteDecode[contracts.MerchantPage](t, w.list("?limit=2&cursor="+url.QueryEscape(*first.NextCursor)), http.StatusOK)
	if got := platRouteIDs(second); !slices.Equal(got, []uuid.UUID{w.suspended.ID}) || second.NextCursor != nil {
		t.Fatalf("second page = %v, next_cursor %v; want the last merchant and no cursor", got, second.NextCursor)
	}

	got := second.Data[0]
	want := w.suspended
	if got.LegalName != want.LegalName || got.Document != want.Document || string(got.ContactEmail) != want.ContactEmail ||
		string(got.Status) != string(want.Status) || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Fatalf("merchant = %+v, want %+v", got, want)
	}
}

func TestListPlatformMerchants_RejectsInvalidQueries(t *testing.T) {
	t.Parallel()

	for name, query := range map[string]string{
		"limit zero":           "?limit=0",
		"limit negative":       "?limit=-1",
		"limit above maximum":  "?limit=101",
		"limit empty":          "?limit=",
		"limit not a number":   "?limit=ten",
		"unknown status":       "?status=closed",
		"empty status":         "?status=",
		"empty cursor":         "?cursor=",
		"malformed cursor":     "?cursor=not-a-cursor",
		"search too long":      "?q=" + strings.Repeat("x", platRouteQueryMaxRunes+1),
		"search with control":  "?q=a%00b",
		"search invalid utf-8": "?q=%ff",
		"malformed escape":     "?cursor=%ZZ",
		"repeated status":      "?status=active&status=pending",
		"repeated search":      "?q=a&q=b",
		"repeated cursor":      "?cursor=a&cursor=b",
		"repeated limit":       "?limit=1&limit=2",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := platRouteNewWorld(t, nil)
			invRouteAssertProblem(t, w.list(query), http.StatusBadRequest, invRouteCodeValidationError)
			if len(w.store.filters) != 0 {
				t.Fatalf("an invalid query reached the store: %+v", w.store.filters)
			}
		})
	}
}

func TestListPlatformMerchants_StoreFailureIs500(t *testing.T) {
	t.Parallel()

	w := platRouteNewWorld(t, nil)
	w.store.listErr = errPlatRouteStoreDown
	invRouteAssertProblem(t, w.list(""), http.StatusInternalServerError, invRouteCodeInternal)
}

// ---------- POST /v1/platform/merchants ----------

func TestCreatePlatformMerchant_CreatesAnActiveMerchantAndInvitesTheOwner(t *testing.T) {
	t.Parallel()

	w := platRouteNewWorld(t, nil)
	rec := w.do(http.MethodPost, platRoutePath, platRouteAdminBearer,
		platRouteCreateBody("  "+platRouteLegalName+"  ", platRouteDocNew, platRouteOwnerEmail))
	got := platRouteDecode[contracts.Merchant](t, rec, http.StatusCreated)

	if got.Status != contracts.MerchantStatus(domain.MerchantActive) || got.LegalName != platRouteLegalName ||
		got.Document != platRouteDocNew || string(got.ContactEmail) != platRouteOwnerEmail || !got.CreatedAt.Equal(platRouteNow) {
		t.Fatalf("merchant = %+v", got)
	}
	if strings.Contains(rec.Body.String(), platRouteInviteToken) {
		t.Fatalf("the response carries the invitation token: %s", rec.Body)
	}
	stored := w.store.merchants[uuid.UUID(got.Id)]
	if stored.Onboarding != domain.MerchantSalesLed || stored.ApprovedAt == nil {
		t.Fatalf("stored merchant = %+v, want sales-led and approved", stored)
	}
	if len(w.store.invitations) != 1 || w.store.invitations[0].Role != domain.RoleOwner || w.store.invitations[0].MerchantID != stored.ID {
		t.Fatalf("invitations = %+v, want one owner invitation", w.store.invitations)
	}
	w.assertAudited(t, application.ActionMerchantCreated, stored.ID)
	if sent := w.mailer.Messages(); len(sent) != 1 {
		t.Fatalf("mails = %d, want 1", len(sent))
	}
}

// assertAudited checks that the call left exactly one audit row, by the
// platform admin.
func (w *platRouteWorld) assertAudited(t *testing.T, action string, merchantID uuid.UUID) {
	t.Helper()
	if len(w.store.audits) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(w.store.audits))
	}
	e := w.store.audits[0]
	if e.Action != action || e.EntityID != merchantID.String() || e.Actor.Type != actor.TypePlatformUser || e.Actor.ID != w.staffID.String() {
		t.Fatalf("audit = %+v, want %s by the platform admin", e, action)
	}
}

func TestCreatePlatformMerchant_MailFailureStillAnswers201(t *testing.T) {
	t.Parallel()

	w := platRouteNewWorld(t, nil)
	w.mailer.FailWith(errPlatRouteMailDown)
	rec := w.do(http.MethodPost, platRoutePath, platRouteAdminBearer, platRouteCreateBody(platRouteLegalName, platRouteDocNew, platRouteOwnerEmail))
	platRouteDecode[contracts.Merchant](t, rec, http.StatusCreated)
}

func TestCreatePlatformMerchant_LegalNameLimitCountsRunes(t *testing.T) {
	t.Parallel()

	w := platRouteNewWorld(t, nil)
	longest := strings.Repeat("é", platRouteLegalNameMaxRunes)
	rec := w.do(http.MethodPost, platRoutePath, platRouteAdminBearer, platRouteCreateBody(longest, platRouteDocNew, platRouteOwnerEmail))
	if got := platRouteDecode[contracts.Merchant](t, rec, http.StatusCreated); got.LegalName != longest {
		t.Fatalf("legal_name = %q, want it unchanged", got.LegalName)
	}
}

func TestCreatePlatformMerchant_RejectsInvalidBodies(t *testing.T) {
	t.Parallel()

	valid := platRouteCreateBody(platRouteLegalName, platRouteDocNew, platRouteOwnerEmail)
	for name, body := range map[string]string{
		"empty":                     "",
		"null":                      "null",
		"array":                     "[]",
		"empty object":              "{}",
		"unknown field":             strings.TrimSuffix(valid, "}") + `,"status":"active"}`,
		"trailing garbage":          valid + "x",
		"second object":             valid + valid,
		"invalid utf-8":             strings.Replace(valid, platRouteLegalName, "\xff", 1),
		"oversized":                 valid + strings.Repeat(" ", platRouteMaxBodyBytes),
		"legal_name blank":          platRouteCreateBody("   ", platRouteDocNew, platRouteOwnerEmail),
		"legal_name too long":       platRouteCreateBody(strings.Repeat("é", platRouteLegalNameMaxRunes+1), platRouteDocNew, platRouteOwnerEmail),
		"legal_name newline":        platRouteCreateBody(platRouteLegalName+"\n", platRouteDocNew, platRouteOwnerEmail),
		"legal_name bidi override":  platRouteCreateBody("Acme\u202e", platRouteDocNew, platRouteOwnerEmail),
		"legal_name line separator": platRouteCreateBody("Acme\u2028Ltda", platRouteDocNew, platRouteOwnerEmail),
		"document too short":        platRouteCreateBody(platRouteLegalName, "123", platRouteOwnerEmail),
		"document not digits":       platRouteCreateBody(platRouteLegalName, "6000000000000x", platRouteOwnerEmail),
		"owner_email malformed":     platRouteCreateBody(platRouteLegalName, platRouteDocNew, invRouteBadEmail),
		"owner_email display name":  platRouteCreateBody(platRouteLegalName, platRouteDocNew, invRouteDisplayEmail),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := platRouteNewWorld(t, nil)
			invRouteAssertProblem(t, w.do(http.MethodPost, platRoutePath, platRouteAdminBearer, body), http.StatusBadRequest, invRouteCodeValidationError)
			w.assertUntouched(t)
		})
	}
}

func TestCreatePlatformMerchant_MapsStoreErrors(t *testing.T) {
	t.Parallel()

	t.Run("taken document", func(t *testing.T) {
		t.Parallel()
		w := platRouteNewWorld(t, nil)
		body := platRouteCreateBody(platRouteLegalName, platRouteDocActive, platRouteOwnerEmail)
		invRouteAssertProblem(t, w.do(http.MethodPost, platRoutePath, platRouteAdminBearer, body), http.StatusConflict, platRouteCodeDocumentExists)
		w.assertUntouched(t)
	})
	t.Run("store down", func(t *testing.T) {
		t.Parallel()
		w := platRouteNewWorld(t, nil)
		w.store.txErr = errPlatRouteStoreDown
		body := platRouteCreateBody(platRouteLegalName, platRouteDocNew, platRouteOwnerEmail)
		invRouteAssertProblem(t, w.do(http.MethodPost, platRoutePath, platRouteAdminBearer, body), http.StatusInternalServerError, invRouteCodeInternal)
		w.assertUntouched(t)
	})
}

// ---------- approve, suspend, reactivate ----------

func TestPlatformMerchantTransitions_AllowOnlyTheirSourceStatus(t *testing.T) {
	t.Parallel()

	for action, tc := range map[string]struct {
		from  domain.MerchantStatus
		to    domain.MerchantStatus
		audit string
	}{
		"approve":    {domain.MerchantPending, domain.MerchantActive, application.ActionMerchantApproved},
		"suspend":    {domain.MerchantActive, domain.MerchantSuspended, application.ActionMerchantSuspended},
		"reactivate": {domain.MerchantSuspended, domain.MerchantActive, application.ActionMerchantReactivated},
	} {
		for _, from := range []domain.MerchantStatus{domain.MerchantPending, domain.MerchantActive, domain.MerchantSuspended} {
			t.Run(action+" from "+string(from), func(t *testing.T) {
				t.Parallel()
				w := platRouteNewWorld(t, nil)
				target := map[domain.MerchantStatus]domain.Merchant{
					domain.MerchantPending: w.pending, domain.MerchantActive: w.active, domain.MerchantSuspended: w.suspended,
				}[from]
				rec := w.transition(target.ID.String(), action, "")
				if from != tc.from {
					invRouteAssertProblem(t, rec, http.StatusConflict, "invalid_status_transition")
					w.assertUntouched(t)
					return
				}
				got := platRouteDecode[contracts.Merchant](t, rec, http.StatusOK)
				if uuid.UUID(got.Id) != target.ID || string(got.Status) != string(tc.to) {
					t.Fatalf("merchant = %+v, want %s", got, tc.to)
				}
				w.assertAudited(t, tc.audit, target.ID)
			})
		}
	}
}

func TestPlatformMerchantTransitions_MapErrors(t *testing.T) {
	t.Parallel()

	for _, action := range []string{"approve", "suspend", "reactivate"} {
		for name, tc := range map[string]struct {
			id         string
			txErr      error
			wantStatus int
			wantCode   string
		}{
			"malformed id":     {id: "not-a-uuid", wantStatus: http.StatusBadRequest, wantCode: invRouteCodeValidationError},
			"nil id":           {id: uuid.Nil.String(), wantStatus: http.StatusBadRequest, wantCode: invRouteCodeValidationError},
			"unknown merchant": {id: uuid.NewString(), wantStatus: http.StatusNotFound, wantCode: invRouteCodeNotFound},
			"store down":       {id: uuid.NewString(), txErr: errPlatRouteStoreDown, wantStatus: http.StatusInternalServerError, wantCode: invRouteCodeInternal},
		} {
			t.Run(action+" "+name, func(t *testing.T) {
				t.Parallel()
				w := platRouteNewWorld(t, nil)
				w.store.txErr = tc.txErr
				invRouteAssertProblem(t, w.transition(tc.id, action, ""), tc.wantStatus, tc.wantCode)
				w.assertUntouched(t)
			})
		}
	}
}

func TestSuspendMerchant_ReasonGoesOnlyToTheAuditEvent(t *testing.T) {
	t.Parallel()

	longest := strings.Repeat("é", platRouteReasonMaxRunes)
	for name, tc := range map[string]struct {
		body string
		want any
	}{
		"no body":        {"", nil},
		"empty object":   {"{}", nil},
		"blank reason":   {`{"reason":"  "}`, nil},
		"reason":         {`{"reason":" ` + platRouteReason + ` "}`, platRouteReason},
		"longest reason": {`{"reason":"` + longest + `"}`, longest},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := platRouteNewWorld(t, nil)
			rec := w.transition(w.active.ID.String(), "suspend", tc.body)
			platRouteDecode[contracts.Merchant](t, rec, http.StatusOK)
			if strings.Contains(rec.Body.String(), "reason") {
				t.Errorf("the response carries the reason: %s", rec.Body)
			}
			w.assertAudited(t, application.ActionMerchantSuspended, w.active.ID)
			if got := w.store.audits[0].Data["reason"]; got != tc.want {
				t.Errorf("audit reason = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSuspendMerchant_RejectsInvalidBodies(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"null":               "null",
		"padded null":        " null ",
		"array":              "[]",
		"string":             `"reason"`,
		"whitespace only":    "  ",
		"unknown field":      `{"reason":"x","status":"suspended"}`,
		"trailing garbage":   `{"reason":"x"}x`,
		"second object":      `{}{}`,
		"reason not text":    `{"reason":1}`,
		"reason control":     `{"reason":"a\u0000b"}`,
		"reason too long":    `{"reason":"` + strings.Repeat("é", platRouteReasonMaxRunes+1) + `"}`,
		"invalid utf-8":      "{\"reason\":\"\xff\"}",
		"oversized":          `{"reason":"x"}` + strings.Repeat(" ", platRouteMaxBodyBytes),
		"oversized no field": strings.Repeat(" ", platRouteMaxBodyBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := platRouteNewWorld(t, nil)
			invRouteAssertProblem(t, w.transition(w.active.ID.String(), "suspend", body), http.StatusBadRequest, invRouteCodeValidationError)
			w.assertUntouched(t)
		})
	}
}

// ---------- logs ----------

// Not parallel: it replaces the default logger.
func TestPlatformMerchantHandlers_LogsAndProblemsCarryNoSensitiveValue(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	w := platRouteNewWorld(t, nil)
	create := func(document, email string) *httptest.ResponseRecorder {
		return w.do(http.MethodPost, platRoutePath, platRouteAdminBearer, platRouteCreateBody(platRouteLegalName, document, email))
	}
	problems := []*httptest.ResponseRecorder{
		create(platRouteDocActive, platRouteOwnerEmail),
		create(platRouteDocNew, invRouteDisplayEmail),
		w.transition(w.active.ID.String(), "suspend", `{"reason":"`+platRouteReason+`\u0000"}`),
		w.list("?q=" + url.QueryEscape(platRouteLegalName+"\n")),
	}
	w.mailer.FailWith(errPlatRouteMailDown)
	platRouteDecode[contracts.Merchant](t, create(platRouteDocNew, platRouteOwnerEmail), http.StatusCreated)
	platRouteDecode[contracts.Merchant](t, w.transition(w.active.ID.String(), "suspend", `{"reason":"`+platRouteReason+`"}`), http.StatusOK)
	w.store.txErr = errPlatRouteStoreDown
	problems = append(problems, create(platRouteDocNew, platRouteOwnerEmail))

	output := logs.String()
	if !strings.Contains(output, "http.problem") || !strings.Contains(output, errPlatRouteStoreDown.Error()) {
		t.Fatalf("expected the problems and the store failure in the log: %s", output)
	}
	for _, rec := range problems {
		output += rec.Body.String()
	}
	for _, sensitive := range []string{
		platRouteAdminBearer, platRouteInviteToken, platRouteOwnerEmail, invRouteDisplayEmail,
		platRouteDocActive, platRouteDocNew, platRouteLegalName, platRouteReason,
	} {
		if strings.Contains(output, sensitive) {
			t.Errorf("logs or problems carry %q: %s", sensitive, output)
		}
	}
}
