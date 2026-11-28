package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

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
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Fake values of the cross-tenant suite. None is a real credential.
const (
	fakeKeySecret      = "fixture-key-secret"
	fakeKeyPrefixA     = "prefixmerchanta0"
	fakeKeyPrefixB     = "prefixmerchantb0"
	idempotencyScope   = "create_payment_intent"
	idempotencyHeader  = "Idempotency-Key"
	idempotencyKeyA    = "idem-key-merchant-a-0001"
	createIntentBody   = `{"amount":{"amount_cents":1000,"currency":"BRL"},"card_token":"` + testfixtures.TokenApproved + `"}`
	notFoundProblem    = "payment_intent_not_found"
	pathParamOpen      = "{"
	crossTenantHelpMsg = "tenant-scoped route %s has a shape the cross-tenant suite does not probe; add its case to TestCrossTenant_EveryTenantRouteIsIsolated"
)

// ---------- identity stubs ----------

type keysByPrefix struct {
	identityapp.APIKeyRepo
	byPrefix map[string]identitydomain.APIKey
}

func (s keysByPrefix) GetByPrefix(_ context.Context, prefix string) (identitydomain.APIKey, error) {
	k, ok := s.byPrefix[prefix]
	if !ok {
		return identitydomain.APIKey{}, identitydomain.ErrAPIKeyNotFound
	}
	return k, nil
}

func (keysByPrefix) TouchLastUsed(context.Context, uuid.UUID, time.Time) error { return nil }

type merchantsByID struct {
	identityapp.MerchantRepo
	byID map[uuid.UUID]identitydomain.Merchant
}

func (s merchantsByID) GetByID(_ context.Context, id uuid.UUID) (identitydomain.Merchant, error) {
	m, ok := s.byID[id]
	if !ok {
		return identitydomain.Merchant{}, identitydomain.ErrMerchantNotFound
	}
	return m, nil
}

type acceptAnySecret struct{ identityapp.Hasher }

func (acceptAnySecret) Verify(string, string) (bool, error) { return true, nil }

// ---------- payments in-memory adapters ----------

// memIntents is an in-memory PaymentIntentRepo that scopes every read to the
// merchant, as the Postgres adapter does.
type memIntents struct {
	mu      sync.Mutex
	intents map[uuid.UUID]paymentsdomain.PaymentIntent
	writes  int
}

func (r *memIntents) CreateWithOutbox(_ context.Context, p paymentsdomain.PaymentIntent, _ paymentsapp.OutboxMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.intents[p.ID] = p
	r.writes++
	return nil
}

func (r *memIntents) UpdateWithOutbox(_ context.Context, p paymentsdomain.PaymentIntent, _ paymentsapp.OutboxMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.intents[p.ID] = p
	r.writes++
	return nil
}

func (r *memIntents) GetByID(_ context.Context, merchantID, id uuid.UUID) (paymentsdomain.PaymentIntent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.intents[id]
	if !ok || p.MerchantID != merchantID {
		return paymentsdomain.PaymentIntent{}, paymentsdomain.ErrPaymentIntentNotFound
	}
	return p, nil
}

func (r *memIntents) ListByMerchant(_ context.Context, merchantID uuid.UUID, _ int) ([]paymentsdomain.PaymentIntent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []paymentsdomain.PaymentIntent
	for _, p := range r.intents {
		if p.MerchantID == merchantID {
			out = append(out, p)
		}
	}
	return out, nil
}

func (r *memIntents) snapshot() (map[uuid.UUID]paymentsdomain.PaymentIntent, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[uuid.UUID]paymentsdomain.PaymentIntent, len(r.intents))
	for id, p := range r.intents {
		out[id] = p
	}
	return out, r.writes
}

type memIdempotencyStore struct {
	mu      sync.Mutex
	records map[string]*idempotency.Record
}

func idempotencyRecordKey(m uuid.UUID, scope, key string) string {
	return m.String() + "|" + scope + "|" + key
}

func (s *memIdempotencyStore) Reserve(_ context.Context, m uuid.UUID, scope, key string, hash []byte) (*idempotency.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := idempotencyRecordKey(m, scope, key)
	if rec, ok := s.records[k]; ok {
		stored := *rec
		return &stored, nil
	}
	s.records[k] = &idempotency.Record{RequestHash: hash, InProgress: true}
	return nil, nil
}

func (s *memIdempotencyStore) Complete(_ context.Context, m uuid.UUID, scope, key string, status int, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.records[idempotencyRecordKey(m, scope, key)]
	rec.InProgress, rec.ResponseStatus, rec.ResponseBody = false, status, body
	return nil
}

func (s *memIdempotencyStore) Release(_ context.Context, m uuid.UUID, scope, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := idempotencyRecordKey(m, scope, key)
	if rec, ok := s.records[k]; ok && rec.InProgress {
		delete(s.records, k)
	}
	return nil
}

type countingAcquirer struct {
	mu    sync.Mutex
	calls int
}

func (a *countingAcquirer) Authorize(_ context.Context, in paymentsapp.AuthorizeInput) (paymentsapp.AuthorizeOutput, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	return paymentsapp.AuthorizeOutput{AcquirerRef: "ref-" + in.IntentID.String(), Approved: true}, nil
}

// ---------- the world: the real router with two merchants ----------

type tenantWorld struct {
	router    http.Handler
	intents   *memIntents
	acquirer  *countingAcquirer
	merchantA uuid.UUID
	merchantB uuid.UUID
	tokenA    string
	tokenB    string
}

// newTenantWorld builds the router of apps/api with the real access
// middleware, idempotency middleware, handlers and use cases over in-memory
// adapters, and two active merchants with one secret key each.
func newTenantWorld(t *testing.T) *tenantWorld {
	t.Helper()
	w := &tenantWorld{
		intents:   &memIntents{intents: map[uuid.UUID]paymentsdomain.PaymentIntent{}},
		acquirer:  &countingAcquirer{},
		merchantA: uuid.New(),
		merchantB: uuid.New(),
		tokenA:    identitydomain.FormatToken(fakeKeyPrefixA, fakeKeySecret),
		tokenB:    identitydomain.FormatToken(fakeKeyPrefixB, fakeKeySecret),
	}
	keys := keysByPrefix{byPrefix: map[string]identitydomain.APIKey{}}
	merchants := merchantsByID{byID: map[uuid.UUID]identitydomain.Merchant{}}
	for prefix, merchantID := range map[string]uuid.UUID{fakeKeyPrefixA: w.merchantA, fakeKeyPrefixB: w.merchantB} {
		merchants.byID[merchantID] = identitydomain.Merchant{ID: merchantID, Status: identitydomain.MerchantActive}
		keys.byPrefix[prefix] = identitydomain.APIKey{
			ID: uuid.New(), MerchantID: merchantID, Kind: identitydomain.APIKeySecret,
			Prefix: prefix, Status: identitydomain.APIKeyActive,
		}
	}

	clock := identityapp.SystemClock{}
	auth := identityhttp.NewAuthenticator(
		identityapp.NewAuthenticateAPIKeyUseCase(keys, merchants, acceptAnySecret{}, clock), nil, clock)
	paymentsClock, paymentsIDs := paymentsapp.SystemClock{}, paymentsapp.UUIDGen{}
	w.router = mustRouter(t, httpapi.Mounters{
		Identity: identityhttp.Deps{RequireAccess: auth.RequireAccess},
		Payments: paymentshttp.Deps{
			CreatePaymentIntent: paymentsapp.NewCreatePaymentIntentUseCase(w.intents, paymentsClock, paymentsIDs),
			AuthorizePayment:    paymentsapp.NewAuthorizePaymentUseCase(w.intents, w.acquirer, paymentsClock, paymentsIDs),
			CapturePayment:      paymentsapp.NewCapturePaymentUseCase(w.intents, paymentsClock, paymentsIDs),
			Repo:                w.intents,
			RequireAccess:       auth.RequireAccess,
			IdempotencyMW: idempotency.Middleware(
				&memIdempotencyStore{records: map[string]*idempotency.Record{}}, idempotencyScope),
		},
	})
	return w
}

func (w *tenantWorld) do(method, path, token, idempotencyKey, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if idempotencyKey != "" {
		req.Header.Set(idempotencyHeader, idempotencyKey)
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

type intentAnswer struct {
	ID         string `json:"id"`
	MerchantID string `json:"merchant_id"`
}

func (w *tenantWorld) createIntent(t *testing.T, token, idempotencyKey string) intentAnswer {
	t.Helper()
	rec := w.do(http.MethodPost, paymentshttp.RouteCreatePaymentIntent.Pattern, token, idempotencyKey, createIntentBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create intent: status %d body=%s", rec.Code, rec.Body)
	}
	var out intentAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode intent: %v body=%s", err, rec.Body)
	}
	return out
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

// REG2: the cross-tenant suite, driven by the registry. For every
// tenant-scoped route, merchant B never reads or changes what belongs to
// merchant A:
//   - a route on one resource (`{id}`) answers 404 for A's id, exactly as for
//     an id that does not exist, and changes nothing;
//   - a read without a path parameter never returns A's ids;
//   - the create route writes under B's merchant, taken from the principal.
//
// A tenant-scoped route of another shape fails the test until it gets a case
// here, so a new route cannot skip the suite.
func TestCrossTenant_EveryTenantRouteIsIsolated(t *testing.T) {
	t.Parallel()

	world := newTenantWorld(t)
	intentA := world.createIntent(t, world.tokenA, idempotencyKeyA)
	if intentA.MerchantID != world.merchantA.String() {
		t.Fatalf("merchant A's intent belongs to %s", intentA.MerchantID)
	}
	before, writesBefore := world.intents.snapshot()
	createdByB := 0

	probed := 0
	for _, spec := range mustRegistry(t).Specs() {
		if spec.TenantScope != httproute.ScopeTenant {
			continue
		}
		probed++
		otherParams := strings.Contains(strings.ReplaceAll(spec.Pattern, idParam, ""), pathParamOpen)
		switch {
		case otherParams:
			t.Errorf(crossTenantHelpMsg, spec.Key())

		case strings.Contains(spec.Pattern, idParam):
			foreign := world.do(spec.Method, strings.ReplaceAll(spec.Pattern, idParam, intentA.ID), world.tokenB, "", "")
			absent := world.do(spec.Method, strings.ReplaceAll(spec.Pattern, idParam, uuid.NewString()), world.tokenB, "", "")
			if foreign.Code != http.StatusNotFound || problemTitle(t, foreign) != notFoundProblem {
				t.Errorf("%s on merchant A's resource as merchant B: status %d body=%s, want 404 %s",
					spec.Key(), foreign.Code, foreign.Body, notFoundProblem)
			}
			if foreign.Code != absent.Code || foreign.Body.String() != absent.Body.String() {
				t.Errorf("%s: the answer for merchant A's id differs from the answer for a missing id:\n%s\n%s",
					spec.Key(), foreign.Body, absent.Body)
			}

		case spec.Method == http.MethodGet:
			rec := world.do(spec.Method, spec.Pattern, world.tokenB, "", "")
			if rec.Code != http.StatusOK {
				t.Errorf("%s as merchant B: status %d body=%s, want 200", spec.Key(), rec.Code, rec.Body)
			}
			for name, leaked := range map[string]string{"merchant A's id": world.merchantA.String(), "merchant A's intent": intentA.ID} {
				if strings.Contains(rec.Body.String(), leaked) {
					t.Errorf("%s as merchant B returned %s: %s", spec.Key(), name, rec.Body)
				}
			}

		case spec == paymentshttp.RouteCreatePaymentIntent:
			// Same idempotency key as merchant A used: keys are per merchant.
			created := world.createIntent(t, world.tokenB, idempotencyKeyA)
			createdByB++
			if created.MerchantID != world.merchantB.String() || created.ID == intentA.ID {
				t.Errorf("%s as merchant B answered intent %s of merchant %s, want a new intent of merchant B",
					spec.Key(), created.ID, created.MerchantID)
			}

		default:
			t.Errorf(crossTenantHelpMsg, spec.Key())
		}
	}
	if probed == 0 {
		t.Fatal("the registry declares no tenant-scoped route")
	}

	// Zero side effect on merchant A, whatever merchant B called.
	after, writesAfter := world.intents.snapshot()
	if !reflect.DeepEqual(after[uuid.MustParse(intentA.ID)], before[uuid.MustParse(intentA.ID)]) {
		t.Errorf("merchant A's intent changed: %+v", after[uuid.MustParse(intentA.ID)])
	}
	if len(after) != len(before)+createdByB || writesAfter != writesBefore+createdByB {
		t.Errorf("merchant B's calls wrote %d intents and %d rows, want %d and %d",
			len(after)-len(before), writesAfter-writesBefore, createdByB, createdByB)
	}
	if world.acquirer.calls != 0 {
		t.Errorf("the acquirer was called %d times on behalf of the wrong merchant", world.acquirer.calls)
	}

	// The probes above are meaningful: merchant A reaches its own intent.
	own := world.do(http.MethodGet, strings.ReplaceAll(paymentshttp.RouteGetPaymentIntent.Pattern, idParam, intentA.ID), world.tokenA, "", "")
	if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), intentA.ID) {
		t.Errorf("merchant A reading its own intent: status %d body=%s", own.Code, own.Body)
	}
}
