package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/apps/api/internal/httpapi"
	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	identitydomain "github.com/iris-gate/iris-gate/libs/identity/domain"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	paymentsapp "github.com/iris-gate/iris-gate/libs/payments/application"
	paymentsdomain "github.com/iris-gate/iris-gate/libs/payments/domain"
	paymentshttp "github.com/iris-gate/iris-gate/libs/payments/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/payments/infra/idempotency"
	"github.com/iris-gate/iris-gate/libs/payments/testfixtures"
)

// Named test fixtures and constants for cross-tenant HTTP tests.
// Every credential-like value is an obviously fake, low-entropy test fixture.
const (
	createPaymentIntentScope   = "create_payment_intent"
	paymentIntentNotFoundTitle = "payment_intent_not_found"
	problemContentType         = "application/problem+json"
	jsonContentType            = "application/json"

	fakeAPIKeySecret   = "testsecret"
	merchantAKeyPrefix = "pfxmercha"
	merchantBKeyPrefix = "pfxmerchb"

	merchantALegalName = "Merchant Alpha Ltda"
	merchantADocument  = "11111111000111"
	merchantAEmail     = "ops@alpha.test"

	merchantBLegalName = "Merchant Beta Ltda"
	merchantBDocument  = "22222222000122"
	merchantBEmail     = "ops@beta.test"

	seedIdempotencyKey         = "idem-seed-merchant-a-0001"
	sharedIdempotencyKey       = "idem-shared-cross-tenant-0001"
	secondSharedIdempotencyKey = "idem-shared-cross-tenant-0002"
	merchantBIdempotencyKey    = "idem-create-merchant-b-0001"

	seedAmountCents  int64 = 1500
	otherAmountCents int64 = 2900
	defaultCurrency        = "BRL"
	seedDescription        = "Merchant A order"
	otherDescription       = "Merchant B order"

	fakeAcquirerRefPrefix = "acq-ref-"
)

var fixedTestTime = time.Date(2026, time.November, 28, 12, 0, 0, 0, time.UTC)

// ---------- in-memory identity fakes (wired into real RequireAPIKey) ----------

type memAPIKeyRepo struct {
	identityapp.APIKeyRepo
	byPrefix map[string]identitydomain.APIKey
}

func (r memAPIKeyRepo) GetByPrefix(_ context.Context, prefix string) (identitydomain.APIKey, error) {
	k, ok := r.byPrefix[prefix]
	if !ok {
		return identitydomain.APIKey{}, identitydomain.ErrAPIKeyNotFound
	}
	return k, nil
}

func (memAPIKeyRepo) TouchLastUsed(context.Context, uuid.UUID, time.Time) error { return nil }

type memMerchantRepo struct {
	identityapp.MerchantRepo
	byID map[uuid.UUID]identitydomain.Merchant
}

func (r memMerchantRepo) GetByID(_ context.Context, id uuid.UUID) (identitydomain.Merchant, error) {
	m, ok := r.byID[id]
	if !ok {
		return identitydomain.Merchant{}, identitydomain.ErrMerchantNotFound
	}
	return m, nil
}

type exactMatchHasher struct{ identityapp.Hasher }

func (exactMatchHasher) Verify(secret, hash string) (bool, error) { return secret == hash, nil }

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time { return c.now }

// ---------- in-memory payments fakes ----------

type memPaymentIntentRepo struct {
	mu      sync.Mutex
	intents map[uuid.UUID]paymentsdomain.PaymentIntent
	outbox  []paymentsapp.OutboxMessage
}

func newMemPaymentIntentRepo() *memPaymentIntentRepo {
	return &memPaymentIntentRepo{
		intents: make(map[uuid.UUID]paymentsdomain.PaymentIntent),
	}
}

func clonePaymentIntent(p paymentsdomain.PaymentIntent) paymentsdomain.PaymentIntent {
	if p.AuthorizedAt != nil {
		t := *p.AuthorizedAt
		p.AuthorizedAt = &t
	}
	if p.CapturedAt != nil {
		t := *p.CapturedAt
		p.CapturedAt = &t
	}
	return p
}

func (r *memPaymentIntentRepo) CreateWithOutbox(_ context.Context, p paymentsdomain.PaymentIntent, ev paymentsapp.OutboxMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.intents[p.ID] = clonePaymentIntent(p)
	r.outbox = append(r.outbox, ev)
	return nil
}

func (r *memPaymentIntentRepo) UpdateWithOutbox(_ context.Context, p paymentsdomain.PaymentIntent, ev paymentsapp.OutboxMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.intents[p.ID]
	if !ok || cur.MerchantID != p.MerchantID {
		return paymentsdomain.ErrPaymentIntentNotFound
	}
	if cur.Version != p.Version {
		return paymentsdomain.ErrConcurrentUpdate
	}
	updated := clonePaymentIntent(p)
	updated.Version++
	r.intents[p.ID] = updated
	r.outbox = append(r.outbox, ev)
	return nil
}

func (r *memPaymentIntentRepo) GetByID(_ context.Context, merchantID, id uuid.UUID) (paymentsdomain.PaymentIntent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.intents[id]
	if !ok || p.MerchantID != merchantID {
		return paymentsdomain.PaymentIntent{}, paymentsdomain.ErrPaymentIntentNotFound
	}
	return clonePaymentIntent(p), nil
}

func (r *memPaymentIntentRepo) ListByMerchant(_ context.Context, merchantID uuid.UUID, limit int) ([]paymentsdomain.PaymentIntent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []paymentsdomain.PaymentIntent
	for _, p := range r.intents {
		if p.MerchantID == merchantID {
			out = append(out, clonePaymentIntent(p))
		}
	}
	slices.SortFunc(out, func(a, b paymentsdomain.PaymentIntent) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (r *memPaymentIntentRepo) snapshot(id uuid.UUID) (paymentsdomain.PaymentIntent, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.intents[id]
	if !ok {
		return paymentsdomain.PaymentIntent{}, false
	}
	return clonePaymentIntent(p), true
}

func (r *memPaymentIntentRepo) outboxLen() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.outbox)
}

type memIdempotencyStore struct {
	mu      sync.Mutex
	records map[string]*idempotency.Record
}

func newMemIdempotencyStore() *memIdempotencyStore {
	return &memIdempotencyStore{records: make(map[string]*idempotency.Record)}
}

func memIdemKey(merchantID uuid.UUID, scope, key string) string {
	return merchantID.String() + "|" + scope + "|" + key
}

func (s *memIdempotencyStore) Reserve(_ context.Context, merchantID uuid.UUID, scope, key string, _ uuid.UUID, hash []byte) (*idempotency.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := memIdemKey(merchantID, scope, key)
	if rec, ok := s.records[k]; ok {
		copied := *rec
		copied.RequestHash = slices.Clone(rec.RequestHash)
		copied.ResponseBody = slices.Clone(rec.ResponseBody)
		return &copied, nil
	}
	s.records[k] = &idempotency.Record{
		RequestHash: slices.Clone(hash),
		InProgress:  true,
	}
	return nil, nil
}

func (s *memIdempotencyStore) Complete(_ context.Context, merchantID uuid.UUID, scope, key string, _ uuid.UUID, status int, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[memIdemKey(merchantID, scope, key)]
	if !ok {
		return nil
	}
	rec.InProgress = false
	rec.ResponseStatus = status
	rec.ResponseBody = slices.Clone(body)
	return nil
}

func (s *memIdempotencyStore) Release(_ context.Context, merchantID uuid.UUID, scope, key string, _ uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := memIdemKey(merchantID, scope, key)
	if rec, ok := s.records[k]; ok && rec.InProgress {
		delete(s.records, k)
	}
	return nil
}

type recordingAcquirer struct {
	mu    sync.Mutex
	calls int
}

func (a *recordingAcquirer) Authorize(_ context.Context, in paymentsapp.AuthorizeInput) (paymentsapp.AuthorizeOutput, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	return paymentsapp.AuthorizeOutput{
		AcquirerRef: fakeAcquirerRefPrefix + in.IntentID.String(),
		Approved:    true,
	}, nil
}

func (a *recordingAcquirer) callCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

type randomIDGen struct{}

func (randomIDGen) NewUUID() uuid.UUID { return uuid.New() }

// ---------- full-router cross-tenant harness ----------

type crossTenantHarness struct {
	router   http.Handler
	routes   chi.Routes
	repo     *memPaymentIntentRepo
	acquirer *recordingAcquirer
	merchA   identitydomain.Merchant
	merchB   identitydomain.Merchant
	tokenA   string
	tokenB   string
}

func newCrossTenantHarness(t *testing.T) *crossTenantHarness {
	t.Helper()

	clk := fixedClock{now: fixedTestTime}
	merchA := identitydomain.Merchant{
		ID:           uuid.New(),
		LegalName:    merchantALegalName,
		Document:     merchantADocument,
		ContactEmail: merchantAEmail,
		Status:       identitydomain.MerchantActive,
		CreatedAt:    fixedTestTime,
	}
	merchB := identitydomain.Merchant{
		ID:           uuid.New(),
		LegalName:    merchantBLegalName,
		Document:     merchantBDocument,
		ContactEmail: merchantBEmail,
		Status:       identitydomain.MerchantActive,
		CreatedAt:    fixedTestTime,
	}

	merchants := memMerchantRepo{
		byID: map[uuid.UUID]identitydomain.Merchant{
			merchA.ID: merchA,
			merchB.ID: merchB,
		},
	}
	keys := memAPIKeyRepo{
		byPrefix: map[string]identitydomain.APIKey{
			merchantAKeyPrefix: {
				ID:         uuid.New(),
				MerchantID: merchA.ID,
				Prefix:     merchantAKeyPrefix,
				Hash:       fakeAPIKeySecret,
				Status:     identitydomain.APIKeyActive,
				CreatedAt:  fixedTestTime,
			},
			merchantBKeyPrefix: {
				ID:         uuid.New(),
				MerchantID: merchB.ID,
				Prefix:     merchantBKeyPrefix,
				Hash:       fakeAPIKeySecret,
				Status:     identitydomain.APIKeyActive,
				CreatedAt:  fixedTestTime,
			},
		},
	}

	authUC := identityapp.NewAuthenticateAPIKeyUseCase(keys, merchants, exactMatchHasher{}, clk)
	repo := newMemPaymentIntentRepo()
	acq := &recordingAcquirer{}
	idemStore := newMemIdempotencyStore()
	ids := randomIDGen{}

	h := httpapi.NewRouter(httpapi.Mounters{
		Identity: identityhttp.Deps{
			Authenticate: authUC,
		},
		Payments: paymentshttp.Deps{
			CreatePaymentIntent: paymentsapp.NewCreatePaymentIntentUseCase(repo, clk, ids),
			AuthorizePayment:    paymentsapp.NewAuthorizePaymentUseCase(repo, acq, clk, ids),
			CapturePayment:      paymentsapp.NewCapturePaymentUseCase(repo, clk, ids),
			Repo:                repo,
			AuthRequired:        identityhttp.RequireAPIKey(authUC),
			IdempotencyMW:       idempotency.Middleware(idemStore, createPaymentIntentScope),
		},
	})

	routes, ok := h.(chi.Routes)
	if !ok {
		t.Fatalf("NewRouter returned %T, want chi.Routes", h)
	}

	return &crossTenantHarness{
		router:   h,
		routes:   routes,
		repo:     repo,
		acquirer: acq,
		merchA:   merchA,
		merchB:   merchB,
		tokenA:   identitydomain.FormatToken(merchantAKeyPrefix, fakeAPIKeySecret),
		tokenB:   identitydomain.FormatToken(merchantBKeyPrefix, fakeAPIKeySecret),
	}
}

func (h *crossTenantHarness) do(method, path, token, idemKey, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	if body != "" {
		req.Header.Set("Content-Type", jsonContentType)
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func buildCreatePaymentIntentBody(amountCents int64, description string, spoofedMerchantID *uuid.UUID) string {
	payload := map[string]any{
		"amount": map[string]any{
			"amount_cents": amountCents,
			"currency":     defaultCurrency,
		},
		"card_token":  testfixtures.TokenApproved,
		"description": description,
	}
	if spoofedMerchantID != nil {
		payload["merchant_id"] = spoofedMerchantID.String()
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		panic(fmt.Sprintf("marshal create payment intent body: %v", err))
	}
	return string(raw)
}

type paymentIntentDTO struct {
	ID         string `json:"id"`
	MerchantID string `json:"merchant_id"`
	Status     string `json:"status"`
}

type merchantDTO struct {
	ID           string `json:"id"`
	LegalName    string `json:"legal_name"`
	Document     string `json:"document"`
	ContactEmail string `json:"contact_email"`
}

type problemDTO struct {
	Title  string `json:"title"`
	Status int    `json:"status"`
}

func decodeJSON[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode JSON into %T: %v (status=%d body=%s)", out, err, rec.Code, rec.Body.String())
	}
	return out
}

func (h *crossTenantHarness) seedPendingIntent(t *testing.T, token, idemKey, body string) uuid.UUID {
	t.Helper()
	rec := h.do(http.MethodPost, "/v1/payment-intents", token, idemKey, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("seed create intent: status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
	dto := decodeJSON[paymentIntentDTO](t, rec)
	id, err := uuid.Parse(dto.ID)
	if err != nil {
		t.Fatalf("seed create intent: invalid id %q: %v", dto.ID, err)
	}
	return id
}

func (h *crossTenantHarness) seedAuthorizedIntent(t *testing.T, idemKey string) uuid.UUID {
	t.Helper()
	id := h.seedPendingIntent(t, h.tokenA, idemKey, buildCreatePaymentIntentBody(seedAmountCents, seedDescription, nil))
	rec := h.do(http.MethodPost, "/v1/payment-intents/"+id.String()+"/authorize", h.tokenA, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("seed authorize intent: status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	dto := decodeJSON[paymentIntentDTO](t, rec)
	if dto.Status != string(paymentsdomain.PaymentIntentAuthorized) {
		t.Fatalf("seed authorize intent: status field = %q, want %q", dto.Status, paymentsdomain.PaymentIntentAuthorized)
	}
	return id
}

func (h *crossTenantHarness) mustSnapshot(t *testing.T, id uuid.UUID) paymentsdomain.PaymentIntent {
	t.Helper()
	p, ok := h.repo.snapshot(id)
	if !ok {
		t.Fatalf("payment intent %s missing from repository", id)
	}
	return p
}

func equalTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func equalPaymentIntent(a, b paymentsdomain.PaymentIntent) bool {
	return a.ID == b.ID &&
		a.MerchantID == b.MerchantID &&
		a.Amount == b.Amount &&
		a.Status == b.Status &&
		a.CardToken == b.CardToken &&
		a.Description == b.Description &&
		a.CreatedAt.Equal(b.CreatedAt) &&
		equalTimePtr(a.AuthorizedAt, b.AuthorizedAt) &&
		equalTimePtr(a.CapturedAt, b.CapturedAt) &&
		a.FailureCode == b.FailureCode &&
		a.Version == b.Version
}

func (h *crossTenantHarness) assertIntentUnchanged(
	t *testing.T,
	id uuid.UUID,
	before paymentsdomain.PaymentIntent,
	outboxBefore int,
	acquirerBefore int,
) {
	t.Helper()
	after := h.mustSnapshot(t, id)
	if !equalPaymentIntent(before, after) {
		t.Errorf("merchant A intent mutated:\nbefore=%+v\nafter =%+v", before, after)
	}
	if got := h.repo.outboxLen(); got != outboxBefore {
		t.Errorf("outbox length changed from %d to %d", outboxBefore, got)
	}
	if got := h.acquirer.callCount(); got != acquirerBefore {
		t.Errorf("acquirer call count changed from %d to %d", acquirerBefore, got)
	}
}

func (h *crossTenantHarness) assertNotFoundIndistinguishable(t *testing.T, method, foreignPath, missingPath string) {
	t.Helper()

	foreign := h.do(method, foreignPath, h.tokenB, "", "")
	missing := h.do(method, missingPath, h.tokenB, "", "")

	if foreign.Code != http.StatusNotFound {
		t.Fatalf("%s %s as merchant B: status = %d, want 404; body=%s", method, foreignPath, foreign.Code, foreign.Body.String())
	}
	if ct := foreign.Header().Get("Content-Type"); ct != problemContentType {
		t.Errorf("%s %s as merchant B: Content-Type = %q, want %q", method, foreignPath, ct, problemContentType)
	}
	p := decodeJSON[problemDTO](t, foreign)
	if p.Title != paymentIntentNotFoundTitle {
		t.Errorf("%s %s as merchant B: problem title = %q, want %q", method, foreignPath, p.Title, paymentIntentNotFoundTitle)
	}
	if foreign.Code != missing.Code || foreign.Body.String() != missing.Body.String() {
		t.Errorf(
			"%s %s as merchant B differs from missing-id response:\nforeign=%d %s\nmissing=%d %s",
			method, foreignPath, foreign.Code, foreign.Body.String(), missing.Code, missing.Body.String(),
		)
	}
}

// ---------- cross-tenant route cases mapped 1:1 onto routeRegistry ----------

type crossTenantCase struct {
	run func(t *testing.T, h *crossTenantHarness)
}

func newByIDPaymentIntentCase(
	seed func(t *testing.T, h *crossTenantHarness) uuid.UUID,
	method string,
	suffix string,
	verifyOwner func(t *testing.T, h *crossTenantHarness, id uuid.UUID),
) crossTenantCase {
	return crossTenantCase{
		run: func(t *testing.T, h *crossTenantHarness) {
			idA := seed(t, h)
			before := h.mustSnapshot(t, idA)
			outboxBefore := h.repo.outboxLen()
			acquirerBefore := h.acquirer.callCount()

			foreignPath := "/v1/payment-intents/" + idA.String() + suffix
			missingPath := "/v1/payment-intents/" + uuid.NewString() + suffix
			h.assertNotFoundIndistinguishable(t, method, foreignPath, missingPath)
			h.assertIntentUnchanged(t, idA, before, outboxBefore, acquirerBefore)

			// Confirm the seeded resource is genuinely reachable by its owner.
			verifyOwner(t, h, idA)
		},
	}
}

func crossTenantRouteCases() map[routeKey]crossTenantCase {
	seedPending := func(t *testing.T, h *crossTenantHarness) uuid.UUID {
		t.Helper()
		return h.seedPendingIntent(t, h.tokenA, seedIdempotencyKey, buildCreatePaymentIntentBody(seedAmountCents, seedDescription, nil))
	}

	return map[routeKey]crossTenantCase{
		normalizeRouteKey(http.MethodGet, "/v1/payment-intents/{id}"): newByIDPaymentIntentCase(
			seedPending,
			http.MethodGet,
			"",
			func(t *testing.T, h *crossTenantHarness, id uuid.UUID) {
				t.Helper()
				rec := h.do(http.MethodGet, "/v1/payment-intents/"+id.String(), h.tokenA, "", "")
				if rec.Code != http.StatusOK {
					t.Fatalf("owner GET status = %d, want 200; body=%s", rec.Code, rec.Body.String())
				}
				dto := decodeJSON[paymentIntentDTO](t, rec)
				if dto.ID != id.String() || dto.MerchantID != h.merchA.ID.String() {
					t.Errorf("owner GET returned %+v, want id=%s merchant=%s", dto, id, h.merchA.ID)
				}
			},
		),

		normalizeRouteKey(http.MethodPost, "/v1/payment-intents/{id}/authorize"): newByIDPaymentIntentCase(
			seedPending,
			http.MethodPost,
			"/authorize",
			func(t *testing.T, h *crossTenantHarness, id uuid.UUID) {
				t.Helper()
				rec := h.do(http.MethodPost, "/v1/payment-intents/"+id.String()+"/authorize", h.tokenA, "", "")
				if rec.Code != http.StatusOK {
					t.Fatalf("owner authorize status = %d, want 200; body=%s", rec.Code, rec.Body.String())
				}
				dto := decodeJSON[paymentIntentDTO](t, rec)
				if dto.Status != string(paymentsdomain.PaymentIntentAuthorized) {
					t.Errorf("owner authorize status field = %q, want %q", dto.Status, paymentsdomain.PaymentIntentAuthorized)
				}
			},
		),

		normalizeRouteKey(http.MethodPost, "/v1/payment-intents/{id}/capture"): newByIDPaymentIntentCase(
			func(t *testing.T, h *crossTenantHarness) uuid.UUID {
				t.Helper()
				// Seed an already-authorized intent so a broken tenant check
				// would transition it to captured rather than failing with 409.
				return h.seedAuthorizedIntent(t, seedIdempotencyKey)
			},
			http.MethodPost,
			"/capture",
			func(t *testing.T, h *crossTenantHarness, id uuid.UUID) {
				t.Helper()
				rec := h.do(http.MethodPost, "/v1/payment-intents/"+id.String()+"/capture", h.tokenA, "", "")
				if rec.Code != http.StatusOK {
					t.Fatalf("owner capture status = %d, want 200; body=%s", rec.Code, rec.Body.String())
				}
				dto := decodeJSON[paymentIntentDTO](t, rec)
				if dto.Status != string(paymentsdomain.PaymentIntentCaptured) {
					t.Errorf("owner capture status field = %q, want %q", dto.Status, paymentsdomain.PaymentIntentCaptured)
				}
			},
		),

		normalizeRouteKey(http.MethodGet, "/v1/payment-intents"): {
			run: func(t *testing.T, h *crossTenantHarness) {
				idA := seedPending(t, h)
				beforeA := h.mustSnapshot(t, idA)
				outboxBefore := h.repo.outboxLen()
				acquirerBefore := h.acquirer.callCount()

				// Merchant B has no intents and must not see merchant A's intent.
				recB := h.do(http.MethodGet, "/v1/payment-intents", h.tokenB, "", "")
				if recB.Code != http.StatusOK {
					t.Fatalf("merchant B list status = %d, want 200; body=%s", recB.Code, recB.Body.String())
				}
				if ct := recB.Header().Get("Content-Type"); ct != jsonContentType {
					t.Errorf("merchant B list Content-Type = %q, want %q", ct, jsonContentType)
				}
				itemsB := decodeJSON[[]paymentIntentDTO](t, recB)
				if len(itemsB) != 0 {
					t.Fatalf("merchant B list = %+v, want empty slice", itemsB)
				}
				h.assertIntentUnchanged(t, idA, beforeA, outboxBefore, acquirerBefore)

				// Once merchant B creates its own intent, each merchant sees only its own.
				idB := h.seedPendingIntent(t, h.tokenB, merchantBIdempotencyKey, buildCreatePaymentIntentBody(otherAmountCents, otherDescription, nil))

				recB = h.do(http.MethodGet, "/v1/payment-intents", h.tokenB, "", "")
				if recB.Code != http.StatusOK {
					t.Fatalf("merchant B second list status = %d, want 200; body=%s", recB.Code, recB.Body.String())
				}
				itemsB = decodeJSON[[]paymentIntentDTO](t, recB)
				if len(itemsB) != 1 || itemsB[0].ID != idB.String() || itemsB[0].MerchantID != h.merchB.ID.String() {
					t.Errorf("merchant B list = %+v, want only intent %s for merchant %s", itemsB, idB, h.merchB.ID)
				}

				recA := h.do(http.MethodGet, "/v1/payment-intents", h.tokenA, "", "")
				if recA.Code != http.StatusOK {
					t.Fatalf("merchant A list status = %d, want 200; body=%s", recA.Code, recA.Body.String())
				}
				itemsA := decodeJSON[[]paymentIntentDTO](t, recA)
				if len(itemsA) != 1 || itemsA[0].ID != idA.String() || itemsA[0].MerchantID != h.merchA.ID.String() {
					t.Errorf("merchant A list = %+v, want only intent %s for merchant %s", itemsA, idA, h.merchA.ID)
				}
			},
		},

		normalizeRouteKey(http.MethodPost, "/v1/payment-intents"): {
			run: func(t *testing.T, h *crossTenantHarness) {
				bodyA := buildCreatePaymentIntentBody(seedAmountCents, seedDescription, nil)
				idA := h.seedPendingIntent(t, h.tokenA, sharedIdempotencyKey, bodyA)
				beforeA := h.mustSnapshot(t, idA)

				// 1. Reusing merchant A's Idempotency-Key with a different body and a
				// spoofed merchant_id must not conflict with A or assign the intent to A.
				spoofedBody := buildCreatePaymentIntentBody(otherAmountCents, otherDescription, &h.merchA.ID)
				recB := h.do(http.MethodPost, "/v1/payment-intents", h.tokenB, sharedIdempotencyKey, spoofedBody)
				if recB.Code != http.StatusCreated {
					t.Fatalf("merchant B create (shared key, different body) status = %d, want 201; body=%s", recB.Code, recB.Body.String())
				}
				if recB.Header().Get("Idempotent-Replay") != "" {
					t.Errorf("merchant B received Idempotent-Replay from merchant A's key")
				}
				dtoB := decodeJSON[paymentIntentDTO](t, recB)
				if dtoB.ID == idA.String() {
					t.Fatalf("merchant B received merchant A's intent id %s", idA)
				}
				if dtoB.MerchantID != h.merchB.ID.String() {
					t.Errorf("merchant B created intent merchant_id = %q, want %q", dtoB.MerchantID, h.merchB.ID)
				}
				storedB := h.mustSnapshot(t, uuid.MustParse(dtoB.ID))
				if storedB.MerchantID != h.merchB.ID {
					t.Errorf("stored intent merchant_id = %s, want %s", storedB.MerchantID, h.merchB.ID)
				}

				// 2. Reusing merchant A's Idempotency-Key with the exact same body must
				// create a separate intent for B, never replay A's response.
				idA2 := h.seedPendingIntent(t, h.tokenA, secondSharedIdempotencyKey, bodyA)
				recBSame := h.do(http.MethodPost, "/v1/payment-intents", h.tokenB, secondSharedIdempotencyKey, bodyA)
				if recBSame.Code != http.StatusCreated {
					t.Fatalf("merchant B create (shared key, same body) status = %d, want 201; body=%s", recBSame.Code, recBSame.Body.String())
				}
				if recBSame.Header().Get("Idempotent-Replay") != "" {
					t.Errorf("merchant B received Idempotent-Replay on identical body with merchant A's key")
				}
				dtoBSame := decodeJSON[paymentIntentDTO](t, recBSame)
				if dtoBSame.ID == idA2.String() || dtoBSame.MerchantID != h.merchB.ID.String() {
					t.Errorf("merchant B same-body create = %+v, want distinct id from %s and merchant %s", dtoBSame, idA2, h.merchB.ID)
				}

				// 3. Merchant A's original intent and idempotency record remain intact.
				afterA := h.mustSnapshot(t, idA)
				if !equalPaymentIntent(beforeA, afterA) {
					t.Errorf("merchant A intent mutated:\nbefore=%+v\nafter =%+v", beforeA, afterA)
				}
				replayA := h.do(http.MethodPost, "/v1/payment-intents", h.tokenA, sharedIdempotencyKey, bodyA)
				if replayA.Code != http.StatusCreated || replayA.Header().Get("Idempotent-Replay") != "true" {
					t.Fatalf("merchant A replay = status %d replay=%q, want 201 + true", replayA.Code, replayA.Header().Get("Idempotent-Replay"))
				}
				if got := decodeJSON[paymentIntentDTO](t, replayA).ID; got != idA.String() {
					t.Errorf("merchant A replay returned id %q, want %q", got, idA)
				}
				if h.acquirer.callCount() != 0 {
					t.Errorf("acquirer call count = %d, want 0", h.acquirer.callCount())
				}
			},
		},

		normalizeRouteKey(http.MethodGet, "/v1/me"): {
			run: func(t *testing.T, h *crossTenantHarness) {
				idA := seedPending(t, h)
				beforeA := h.mustSnapshot(t, idA)
				outboxBefore := h.repo.outboxLen()
				acquirerBefore := h.acquirer.callCount()

				recB := h.do(http.MethodGet, "/v1/me", h.tokenB, "", "")
				if recB.Code != http.StatusOK {
					t.Fatalf("merchant B GET /v1/me status = %d, want 200; body=%s", recB.Code, recB.Body.String())
				}
				if ct := recB.Header().Get("Content-Type"); ct != jsonContentType {
					t.Errorf("merchant B GET /v1/me Content-Type = %q, want %q", ct, jsonContentType)
				}
				got := decodeJSON[merchantDTO](t, recB)
				if got.ID != h.merchB.ID.String() ||
					got.LegalName != merchantBLegalName ||
					got.Document != merchantBDocument ||
					got.ContactEmail != merchantBEmail {
					t.Errorf("merchant B GET /v1/me = %+v, want merchant B profile (%s)", got, h.merchB.ID)
				}
				if got.ID == h.merchA.ID.String() || got.LegalName == merchantALegalName || got.Document == merchantADocument {
					t.Errorf("merchant B GET /v1/me leaked merchant A data: %+v", got)
				}
				h.assertIntentUnchanged(t, idA, beforeA, outboxBefore, acquirerBefore)
			},
		},
	}
}

func checkCrossTenantCoverage(entries []routeEntry, cases map[routeKey]crossTenantCase) []string {
	tenantSet := make(map[routeKey]struct{})
	var problems []string

	for _, e := range entries {
		if e.Scope != merchantScoped {
			continue
		}
		k := normalizeRouteKey(e.Method, e.Pattern)
		tenantSet[k] = struct{}{}
		if _, ok := cases[k]; !ok {
			problems = append(problems, fmt.Sprintf(
				"merchant-scoped route %s in route_registry_test.go has no cross-tenant HTTP test case; add it to crossTenantRouteCases in cross_tenant_test.go",
				k,
			))
		}
	}

	var extraKeys []routeKey
	for k := range cases {
		if _, ok := tenantSet[k]; !ok {
			extraKeys = append(extraKeys, k)
		}
	}
	slices.SortFunc(extraKeys, compareRouteKeys)
	for _, k := range extraKeys {
		problems = append(problems, fmt.Sprintf(
			"cross-tenant HTTP test case %s in cross_tenant_test.go is not marked merchantScoped in route_registry_test.go",
			k,
		))
	}

	return problems
}

func TestCrossTenant_MerchantScopedRoutes(t *testing.T) {
	t.Parallel()

	// Ensure the fully wired router exercised here matches routeRegistry 1:1.
	probe := newCrossTenantHarness(t)
	regProblems, err := checkRouteRegistry(probe.routes, routeRegistry)
	if err != nil {
		t.Fatalf("checkRouteRegistry error: %v", err)
	}
	if len(regProblems) > 0 {
		t.Fatalf("route registry mismatches on cross-tenant router:\n- %s", strings.Join(regProblems, "\n- "))
	}

	cases := crossTenantRouteCases()
	if covProblems := checkCrossTenantCoverage(routeRegistry, cases); len(covProblems) > 0 {
		t.Fatalf("cross-tenant coverage mismatches:\n- %s", strings.Join(covProblems, "\n- "))
	}

	for _, entry := range routeRegistry {
		if entry.Scope != merchantScoped {
			continue
		}
		key := normalizeRouteKey(entry.Method, entry.Pattern)
		tc := cases[key]
		t.Run(key.String(), func(t *testing.T) {
			t.Parallel()
			tc.run(t, newCrossTenantHarness(t))
		})
	}
}

func TestCheckCrossTenantCoverage_DetectsMissingAndStaleCases(t *testing.T) {
	t.Parallel()

	dummy := crossTenantCase{run: func(*testing.T, *crossTenantHarness) {}}
	reg := []routeEntry{
		{Method: http.MethodGet, Pattern: "/v1/items/{id}", Scope: merchantScoped},
		{Method: http.MethodPost, Pattern: "/v1/items/{id}/cancel", Scope: merchantScoped},
		{Method: http.MethodGet, Pattern: "/healthz", Scope: notTenantScoped, Reason: "liveness probe"},
	}

	tests := []struct {
		name     string
		cases    map[routeKey]crossTenantCase
		wantSubs []string
	}{
		{
			name: "all merchant-scoped routes covered passes",
			cases: map[routeKey]crossTenantCase{
				normalizeRouteKey(http.MethodGet, "/v1/items/{id}"):         dummy,
				normalizeRouteKey(http.MethodPost, "/v1/items/{id}/cancel"): dummy,
			},
			wantSubs: nil,
		},
		{
			name: "missing merchant-scoped route fails with actionable message",
			cases: map[routeKey]crossTenantCase{
				normalizeRouteKey(http.MethodGet, "/v1/items/{id}"): dummy,
			},
			wantSubs: []string{"POST /v1/items/{id}/cancel", "has no cross-tenant HTTP test case"},
		},
		{
			name: "stale or non-tenant case fails",
			cases: map[routeKey]crossTenantCase{
				normalizeRouteKey(http.MethodGet, "/v1/items/{id}"):         dummy,
				normalizeRouteKey(http.MethodPost, "/v1/items/{id}/cancel"): dummy,
				normalizeRouteKey(http.MethodGet, "/healthz"):               dummy,
				normalizeRouteKey(http.MethodDelete, "/v1/removed"):         dummy,
			},
			wantSubs: []string{"GET /healthz", "DELETE /v1/removed", "not marked merchantScoped"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			problems := checkCrossTenantCoverage(reg, tc.cases)
			if len(tc.wantSubs) == 0 {
				if len(problems) != 0 {
					t.Fatalf("problems = %#v, want none", problems)
				}
				return
			}
			joined := strings.Join(problems, "\n")
			for _, sub := range tc.wantSubs {
				if !strings.Contains(joined, sub) {
					t.Fatalf("problems = %#v, want substring %q", problems, sub)
				}
			}
		})
	}
}
