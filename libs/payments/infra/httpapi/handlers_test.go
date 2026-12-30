package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	identitydomain "github.com/iris-gate/iris-gate/libs/identity/domain"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/payments/application"
	"github.com/iris-gate/iris-gate/libs/payments/domain"
	"github.com/iris-gate/iris-gate/libs/payments/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/payments/infra/idempotency"
	"github.com/iris-gate/iris-gate/libs/payments/testfixtures"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

const (
	notFoundTitle = "payment_intent_not_found"
	// fakeAPIKeySecret is the secret part of the test API keys; the hasher
	// stub accepts any secret.
	fakeAPIKeySecret = "secret"

	// Idempotency keys must be 8 to 128 characters (the middleware enforces
	// the contract bounds). sharedIdempotencyKey is the key two merchants use.
	testIdempotencyKey   = "idem-key-test-0001"
	sharedIdempotencyKey = "idem-key-shared-0001"
)

var (
	createBody = `{"amount":{"amount_cents":1000,"currency":"BRL"},"card_token":"` + testfixtures.TokenApproved + `"}`
	otherBody  = `{"amount":{"amount_cents":2000,"currency":"BRL"},"card_token":"` + testfixtures.TokenApproved + `"}`
)

// ---------- identity stubs: real access middleware, in-memory principals ----------

type stubKeys struct {
	identityapp.APIKeyRepo
	byPrefix map[string]identitydomain.APIKey
}

func (s stubKeys) GetByPrefix(_ context.Context, prefix string) (identitydomain.APIKey, error) {
	k, ok := s.byPrefix[prefix]
	if !ok {
		return identitydomain.APIKey{}, identitydomain.ErrAPIKeyNotFound
	}
	return k, nil
}
func (stubKeys) TouchLastUsed(context.Context, uuid.UUID, time.Time) error { return nil }

type stubMerchants struct {
	identityapp.MerchantRepo
	byID map[uuid.UUID]identitydomain.Merchant
}

func (s stubMerchants) GetByID(_ context.Context, id uuid.UUID) (identitydomain.Merchant, error) {
	m, ok := s.byID[id]
	if !ok {
		return identitydomain.Merchant{}, identitydomain.ErrMerchantNotFound
	}
	return m, nil
}

type acceptAllHasher struct{ identityapp.Hasher }

func (acceptAllHasher) Verify(string, string) (bool, error) { return true, nil }

type stubClock struct{}

func (stubClock) Now() time.Time { return time.Now().UTC() }

// ---------- payments in-memory fakes ----------

type memRepo struct {
	mu      sync.Mutex
	intents map[uuid.UUID]domain.PaymentIntent
	outbox  int
	// updateErr, when set, fails every update without writing.
	updateErr error
}

func (r *memRepo) CreateWithOutbox(_ context.Context, p domain.PaymentIntent, _ application.OutboxMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.intents[p.ID] = p
	r.outbox++
	return nil
}

func (r *memRepo) UpdateWithOutbox(_ context.Context, p domain.PaymentIntent, _ application.OutboxMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.updateErr != nil {
		return r.updateErr
	}
	r.intents[p.ID] = p
	r.outbox++
	return nil
}

func (r *memRepo) GetByID(_ context.Context, merchantID, id uuid.UUID) (domain.PaymentIntent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.intents[id]
	if !ok || p.MerchantID != merchantID {
		return domain.PaymentIntent{}, domain.ErrPaymentIntentNotFound
	}
	return p, nil
}

func (r *memRepo) ListByMerchant(_ context.Context, merchantID uuid.UUID, _ int) ([]domain.PaymentIntent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domain.PaymentIntent
	for _, p := range r.intents {
		if p.MerchantID == merchantID {
			out = append(out, p)
		}
	}
	return out, nil
}

type memIdempotencyStore struct {
	mu      sync.Mutex
	records map[string]*idempotency.Record
}

func idemKey(m uuid.UUID, scope, key string) string { return m.String() + "|" + scope + "|" + key }

// memIdempotencyStore ignores leases: these handler tests never let one
// expire. The lease rules are covered in infra/idempotency and pgstore.
func (s *memIdempotencyStore) Reserve(_ context.Context, m uuid.UUID, scope, key string, _ uuid.UUID, hash []byte) (*idempotency.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := idemKey(m, scope, key)
	if rec, ok := s.records[k]; ok {
		stored := *rec
		return &stored, nil
	}
	s.records[k] = &idempotency.Record{RequestHash: hash, InProgress: true}
	return nil, nil
}

func (s *memIdempotencyStore) Complete(_ context.Context, m uuid.UUID, scope, key string, _ uuid.UUID, status int, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.records[idemKey(m, scope, key)]
	rec.InProgress, rec.ResponseStatus, rec.ResponseBody = false, status, body
	return nil
}

func (s *memIdempotencyStore) Release(_ context.Context, m uuid.UUID, scope, key string, _ uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := idemKey(m, scope, key)
	if rec, ok := s.records[k]; ok && rec.InProgress {
		delete(s.records, k)
	}
	return nil
}

type countingAcquirer struct {
	application.Acquirer // the operations these tests never call

	mu      sync.Mutex
	calls   int
	decline bool
}

func (a *countingAcquirer) Authorize(_ context.Context, in application.AuthorizeInput) (application.AcquirerResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	return application.AcquirerResult{AcquirerRef: "ref-" + in.IntentID.String(), Approved: !a.decline}, nil
}

type seqIDs struct{}

func (seqIDs) NewUUID() uuid.UUID { return uuid.New() }

// ---------- harness ----------

type harness struct {
	router    http.Handler
	repo      *memRepo
	acquirer  *countingAcquirer
	idemStore *memIdempotencyStore
	keys      stubKeys
	merchants stubMerchants
	tokenA    string
	tokenB    string
	merchA    uuid.UUID
	merchB    uuid.UUID
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{
		repo:      &memRepo{intents: map[uuid.UUID]domain.PaymentIntent{}},
		acquirer:  &countingAcquirer{},
		idemStore: &memIdempotencyStore{records: map[string]*idempotency.Record{}},
		keys:      stubKeys{byPrefix: map[string]identitydomain.APIKey{}},
		merchants: stubMerchants{byID: map[uuid.UUID]identitydomain.Merchant{}},
		merchA:    uuid.New(),
		merchB:    uuid.New(),
	}
	h.addMerchant(h.merchA, identitydomain.MerchantActive)
	h.addMerchant(h.merchB, identitydomain.MerchantActive)
	h.tokenA = h.issueKey(h.merchA, identitydomain.APIKeySecret, "prefixa")
	h.tokenB = h.issueKey(h.merchB, identitydomain.APIKeySecret, "prefixb")

	// The real access middleware, as apps/api mounts it. No access-token use
	// case: these tests authenticate with API keys only.
	auth := identityhttp.NewAuthenticator(
		identityapp.NewAuthenticateAPIKeyUseCase(h.keys, h.merchants, acceptAllHasher{}, stubClock{}), nil, stubClock{})

	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		CreatePaymentIntent: application.NewCreatePaymentIntentUseCase(h.repo, application.SystemClock{}, seqIDs{}),
		AuthorizePayment:    application.NewAuthorizePaymentUseCase(h.repo, h.acquirer, application.SystemClock{}, seqIDs{}),
		CapturePayment:      application.NewCapturePaymentUseCase(h.repo, application.SystemClock{}, seqIDs{}),
		Repo:                h.repo,
		RequireAccess:       auth.RequireAccess,
		IdempotencyMW:       idempotency.Middleware(h.idemStore, "create_payment_intent"),
	})
	h.router = r
	return h
}

func (h *harness) addMerchant(id uuid.UUID, status identitydomain.MerchantStatus) {
	h.merchants.byID[id] = identitydomain.Merchant{ID: id, Status: status}
}

// issueKey stores an active key of the kind for the merchant and returns its
// token. Scopes apply to a restricted key.
func (h *harness) issueKey(merchantID uuid.UUID, kind identitydomain.APIKeyKind, prefix string, scopes ...string) string {
	h.keys.byPrefix[prefix] = identitydomain.APIKey{
		ID: uuid.New(), MerchantID: merchantID, Kind: kind, Prefix: prefix,
		Status: identitydomain.APIKeyActive, Scopes: scopes,
	}
	switch kind {
	case identitydomain.APIKeyPublishable:
		return identitydomain.PublishableTokenScheme + "_" + prefix
	case identitydomain.APIKeyRestricted:
		return identitydomain.RestrictedTokenScheme + "_" + prefix + "." + fakeAPIKeySecret
	default:
		return identitydomain.FormatToken(prefix, fakeAPIKeySecret)
	}
}

func (h *harness) do(method, path, token, idemKey, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func (h *harness) createIntent(t *testing.T, token, key, body string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	rec := h.do(http.MethodPost, "/v1/payment-intents", token, key, body)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusConflict {
		t.Fatalf("create: status %d body=%s", rec.Code, rec.Body)
	}
	var out struct {
		ID         string `json:"id"`
		MerchantID string `json:"merchant_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out.ID, rec
}

func problemTitle(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var p struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem: %v body=%s", err, rec.Body)
	}
	return p.Title
}

// ---------- acceptance criterion 1: tenant isolation ----------

func TestForeignIntent_GetAuthorizeCapture_Return404AndLeaveIntentUnchanged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id, _ := h.createIntent(t, h.tokenA, testIdempotencyKey, createBody)
	intentID := uuid.MustParse(id)
	before := h.repo.intents[intentID]
	outboxBefore := h.repo.outbox

	missing := uuid.NewString()
	cases := []struct{ name, method, suffix string }{
		{"get", http.MethodGet, ""},
		{"authorize", http.MethodPost, "/authorize"},
		{"capture", http.MethodPost, "/capture"},
	}
	for _, c := range cases {
		foreign := h.do(c.method, "/v1/payment-intents/"+id+c.suffix, h.tokenB, "", "")
		absent := h.do(c.method, "/v1/payment-intents/"+missing+c.suffix, h.tokenB, "", "")

		if foreign.Code != http.StatusNotFound {
			t.Errorf("%s foreign: status %d, want 404", c.name, foreign.Code)
		}
		if got := problemTitle(t, foreign); got != notFoundTitle {
			t.Errorf("%s foreign: title %q, want %q", c.name, got, notFoundTitle)
		}
		// Indistinguishable from an id that does not exist.
		if foreign.Code != absent.Code || foreign.Body.String() != absent.Body.String() {
			t.Errorf("%s: foreign response differs from missing-id response:\n%s\n%s", c.name, foreign.Body, absent.Body)
		}
	}

	if h.acquirer.calls != 0 {
		t.Errorf("acquirer called %d times on behalf of the wrong merchant", h.acquirer.calls)
	}
	if after := h.repo.intents[intentID]; after.Status != before.Status || after.AuthorizedAt != nil || after.CapturedAt != nil {
		t.Errorf("intent mutated: %+v", after)
	}
	if h.repo.outbox != outboxBefore {
		t.Errorf("outbox grew from %d to %d", outboxBefore, h.repo.outbox)
	}
}

func TestOwnIntent_GetAuthorizeCapture_Work(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id, _ := h.createIntent(t, h.tokenA, testIdempotencyKey, createBody)

	if rec := h.do(http.MethodGet, "/v1/payment-intents/"+id, h.tokenA, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("get: %d %s", rec.Code, rec.Body)
	}
	if rec := h.do(http.MethodPost, "/v1/payment-intents/"+id+"/authorize", h.tokenA, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", rec.Code, rec.Body)
	}
	if rec := h.do(http.MethodPost, "/v1/payment-intents/"+id+"/capture", h.tokenA, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("capture: %d %s", rec.Code, rec.Body)
	}
}

// ---------- acceptance criteria 2 and 3: idempotency per merchant ----------

func TestIdempotency_SameKeySameBody_TwoMerchants_EachGetsOwnIntent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	idA, recA := h.createIntent(t, h.tokenA, sharedIdempotencyKey, createBody)
	idB, recB := h.createIntent(t, h.tokenB, sharedIdempotencyKey, createBody)

	if recA.Code != http.StatusCreated || recB.Code != http.StatusCreated {
		t.Fatalf("statuses A=%d B=%d, want 201 both", recA.Code, recB.Code)
	}
	if recB.Header().Get("Idempotent-Replay") != "" {
		t.Error("merchant B received a replay of merchant A's response")
	}
	if idA == idB {
		t.Fatalf("both merchants got intent %s", idA)
	}
	if got := h.repo.intents[uuid.MustParse(idB)].MerchantID; got != h.merchB {
		t.Errorf("B's intent belongs to %s, want %s", got, h.merchB)
	}
	if len(h.repo.intents) != 2 {
		t.Errorf("intents = %d, want 2", len(h.repo.intents))
	}
}

func TestIdempotency_SameKeyDifferentBody_OtherMerchant_NoConflict(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.createIntent(t, h.tokenA, sharedIdempotencyKey, createBody)

	rec := h.do(http.MethodPost, "/v1/payment-intents", h.tokenB, sharedIdempotencyKey, otherBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, want 201 (keys are per merchant); body=%s", rec.Code, rec.Body)
	}
}

func TestIdempotency_SameMerchant_SameKeySameBody_ReplaysStoredResponse(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id, first := h.createIntent(t, h.tokenA, testIdempotencyKey, createBody)

	second := h.do(http.MethodPost, "/v1/payment-intents", h.tokenA, testIdempotencyKey, createBody)

	if second.Code != http.StatusCreated || second.Body.String() != first.Body.String() {
		t.Fatalf("replay differs: %d %s vs %s", second.Code, second.Body, first.Body)
	}
	if second.Header().Get("Idempotent-Replay") != "true" {
		t.Error("missing Idempotent-Replay header")
	}
	if len(h.repo.intents) != 1 {
		t.Errorf("intents = %d, want 1 (id %s)", len(h.repo.intents), id)
	}
}

func TestIdempotency_SameMerchant_SameKeyDifferentBody_Returns409(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.createIntent(t, h.tokenA, testIdempotencyKey, createBody)

	rec := h.do(http.MethodPost, "/v1/payment-intents", h.tokenA, testIdempotencyKey, otherBody)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409; body=%s", rec.Code, rec.Body)
	}
	if len(h.repo.intents) != 1 {
		t.Errorf("intents = %d, want 1", len(h.repo.intents))
	}
}

func TestCreate_WithoutCredentials_Returns401(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do(http.MethodPost, "/v1/payment-intents", "garbage", testIdempotencyKey, createBody)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
}

// ---------- D3, D4: declines and lost races ----------

// H9: a lost version race answers 409 concurrent_update.
func TestAuthorize_LostRace_Returns409ConcurrentUpdate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id, _ := h.createIntent(t, h.tokenA, testIdempotencyKey, createBody)
	h.repo.updateErr = domain.ErrConcurrentUpdate

	rec := h.do(http.MethodPost, "/v1/payment-intents/"+id+"/authorize", h.tokenA, "", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409; body=%s", rec.Code, rec.Body)
	}
	if got := problemTitle(t, rec); got != "concurrent_update" {
		t.Errorf("title %q, want concurrent_update", got)
	}
}

// The contract answers a decline with 200 and the failed intent.
func TestAuthorize_Declined_Returns200Failed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.acquirer.decline = true
	id, _ := h.createIntent(t, h.tokenA, testIdempotencyKey, createBody)

	rec := h.do(http.MethodPost, "/v1/payment-intents/"+id+"/authorize", h.tokenA, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200; body=%s", rec.Code, rec.Body)
	}
	var out struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Status != string(domain.PaymentIntentFailed) {
		t.Errorf("status field = %q err=%v, want failed", out.Status, err)
	}
}

func TestAuthorize_Captured_Returns409InvalidTransition(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id, _ := h.createIntent(t, h.tokenA, testIdempotencyKey, createBody)
	h.do(http.MethodPost, "/v1/payment-intents/"+id+"/authorize", h.tokenA, "", "")
	h.do(http.MethodPost, "/v1/payment-intents/"+id+"/capture", h.tokenA, "", "")
	calls := h.acquirer.calls

	rec := h.do(http.MethodPost, "/v1/payment-intents/"+id+"/authorize", h.tokenA, "", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409; body=%s", rec.Code, rec.Body)
	}
	if got := problemTitle(t, rec); got != "invalid_status_transition" {
		t.Errorf("title %q, want invalid_status_transition", got)
	}
	if h.acquirer.calls != calls {
		t.Error("acquirer called for a captured intent")
	}
}

func TestCreate_MissingIdempotencyKey_Returns400(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do(http.MethodPost, "/v1/payment-intents", h.tokenA, "", createBody)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
}

// ---------- phase 08: principal, permissions and merchant status ----------

const (
	insufficientScopeTitle = "insufficient_scope"
	merchantNotActiveTitle = "merchant_not_active"
)

// paymentCall is one request to a payment route on the intent id.
type paymentCall struct {
	name, method, suffix string
	// collection is true for the routes on /v1/payment-intents itself.
	collection bool
}

var paymentCalls = []paymentCall{
	{name: "list", method: http.MethodGet, collection: true},
	{name: "create", method: http.MethodPost, collection: true},
	{name: "get", method: http.MethodGet},
	{name: "authorize", method: http.MethodPost, suffix: "/authorize"},
	{name: "capture", method: http.MethodPost, suffix: "/capture"},
}

func (h *harness) call(c paymentCall, token, intentID string) *httptest.ResponseRecorder {
	if c.collection {
		key, body := "", ""
		if c.method == http.MethodPost {
			key, body = testIdempotencyKey, createBody
		}
		return h.do(c.method, "/v1/payment-intents", token, key, body)
	}
	return h.do(c.method, "/v1/payment-intents/"+intentID+c.suffix, token, "", "")
}

// requireNoSideEffect fails when a refused request reached the use cases, the
// acquirer or the idempotency store.
func (h *harness) requireNoSideEffect(t *testing.T, intentsBefore, outboxBefore int) {
	t.Helper()
	if len(h.repo.intents) != intentsBefore || h.repo.outbox != outboxBefore {
		t.Errorf("refused request wrote: %d intents (was %d), %d outbox rows (was %d)",
			len(h.repo.intents), intentsBefore, h.repo.outbox, outboxBefore)
	}
	if h.acquirer.calls != 0 {
		t.Errorf("refused request reached the acquirer %d times", h.acquirer.calls)
	}
}

// The five payment routes declare the permissions of plan assumption A4, are
// tenant-scoped and stay closed to a merchant that is not active.
func TestRoutes_DeclarePaymentPermissions(t *testing.T) {
	t.Parallel()

	want := map[string]identitydomain.Permission{
		"GET /v1/payment-intents":                 identitydomain.PermPaymentsRead,
		"POST /v1/payment-intents":                identitydomain.PermPaymentsWrite,
		"GET /v1/payment-intents/{id}":            identitydomain.PermPaymentsRead,
		"POST /v1/payment-intents/{id}/authorize": identitydomain.PermPaymentsWrite,
		"POST /v1/payment-intents/{id}/capture":   identitydomain.PermPaymentsCapture,
	}
	routes := httpapi.Routes()
	if len(routes) != len(want) {
		t.Fatalf("Routes() has %d routes, want %d", len(routes), len(want))
	}
	for _, spec := range routes {
		permission, ok := want[spec.Key()]
		if !ok {
			t.Errorf("unexpected route %s", spec.Key())
			continue
		}
		if err := spec.Validate(); err != nil {
			t.Errorf("%s: %v", spec.Key(), err)
		}
		if spec.Access != httproute.Merchant(string(permission)) {
			t.Errorf("%s declares %s, want %s", spec.Key(), spec.Access, permission)
		}
		if spec.TenantScope != httproute.ScopeTenant || spec.AllowPendingMerchant || spec.RequireStepUp {
			t.Errorf("%s must be tenant-scoped, closed to pending merchants and without step-up: %+v", spec.Key(), spec)
		}
	}
}

// AC4 and KEY5: a restricted key calls only the routes its scopes name. A
// refusal answers 403 insufficient_scope before any side effect.
func TestRestrictedKey_CallsOnlyItsScopes(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		scopes  []string
		allowed []string
	}{
		"payments.read":                    {[]string{"payments.read"}, []string{"list", "get"}},
		"payments.write":                   {[]string{"payments.write"}, []string{"create", "authorize"}},
		"payments.capture":                 {[]string{"payments.capture"}, []string{"capture"}},
		"no scope":                         {nil, nil},
		"a scope that is not a permission": {[]string{"payments.*", "*"}, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			id, _ := h.createIntent(t, h.tokenA, sharedIdempotencyKey, createBody)
			h.do(http.MethodPost, "/v1/payment-intents/"+id+"/authorize", h.tokenA, "", "")
			restricted := h.issueKey(h.merchA, identitydomain.APIKeyRestricted, "prefixrestricted", tc.scopes...)

			for _, c := range paymentCalls {
				rec := h.call(c, restricted, id)
				if slices.Contains(tc.allowed, c.name) {
					if rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized {
						t.Errorf("%s: status %d, want the route to run; body=%s", c.name, rec.Code, rec.Body)
					}
					continue
				}
				if rec.Code != http.StatusForbidden || problemTitle(t, rec) != insufficientScopeTitle {
					t.Errorf("%s: status %d body=%s, want 403 %s", c.name, rec.Code, rec.Body, insufficientScopeTitle)
				}
			}
		})
	}
}

// AC4, KEY6 and owner decision Q4: a publishable key authenticates but cannot
// call any payment route.
func TestPublishableKey_CannotCallPaymentRoutes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	publishable := h.issueKey(h.merchA, identitydomain.APIKeyPublishable, "prefixpublishable")
	id := uuid.NewString()

	for _, c := range paymentCalls {
		rec := h.call(c, publishable, id)
		if rec.Code != http.StatusForbidden || problemTitle(t, rec) != insufficientScopeTitle {
			t.Errorf("%s: status %d body=%s, want 403 %s", c.name, rec.Code, rec.Body, insufficientScopeTitle)
		}
	}
	h.requireNoSideEffect(t, 0, 0)
	if len(h.idemStore.records) != 0 {
		t.Errorf("a refused create reserved %d idempotency keys", len(h.idemStore.records))
	}
}

// P3 and AC1: a pending or suspended merchant answers 403 merchant_not_active
// on every payment route, before the idempotency key is reserved.
func TestMerchantNotActive_PaymentRoutesAnswer403(t *testing.T) {
	t.Parallel()

	for _, status := range []identitydomain.MerchantStatus{identitydomain.MerchantPending, identitydomain.MerchantSuspended} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			merchant := uuid.New()
			h.addMerchant(merchant, status)
			token := h.issueKey(merchant, identitydomain.APIKeySecret, "prefixinactive")
			id := uuid.NewString()

			for _, c := range paymentCalls {
				rec := h.call(c, token, id)
				if rec.Code != http.StatusForbidden || problemTitle(t, rec) != merchantNotActiveTitle {
					t.Errorf("%s: status %d body=%s, want 403 %s", c.name, rec.Code, rec.Body, merchantNotActiveTitle)
				}
			}
			h.requireNoSideEffect(t, 0, 0)
			if len(h.idemStore.records) != 0 {
				t.Errorf("a refused create reserved %d idempotency keys", len(h.idemStore.records))
			}
		})
	}
}

// Once the platform approves the merchant, the same key works: the status is
// read on every request.
func TestMerchantApproved_PaymentRoutesOpen(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	merchant := uuid.New()
	h.addMerchant(merchant, identitydomain.MerchantPending)
	token := h.issueKey(merchant, identitydomain.APIKeySecret, "prefixapproved")

	if rec := h.do(http.MethodPost, "/v1/payment-intents", token, testIdempotencyKey, createBody); rec.Code != http.StatusForbidden {
		t.Fatalf("pending: status %d, want 403", rec.Code)
	}
	h.addMerchant(merchant, identitydomain.MerchantActive)
	if rec := h.do(http.MethodPost, "/v1/payment-intents", token, testIdempotencyKey, createBody); rec.Code != http.StatusCreated {
		t.Fatalf("approved: status %d, want 201; body=%s", rec.Code, rec.Body)
	}
}
