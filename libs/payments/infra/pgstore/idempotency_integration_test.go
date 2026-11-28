//go:build integration

package pgstore_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	identitydomain "github.com/iris-gate/iris-gate/libs/identity/domain"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/payments/application"
	"github.com/iris-gate/iris-gate/libs/payments/domain"
	"github.com/iris-gate/iris-gate/libs/payments/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/payments/infra/idempotency"
	"github.com/iris-gate/iris-gate/libs/payments/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/payments/testfixtures"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// concurrentFirstRequests is how many first requests with one idempotency
// key race in TestIntegration_RLS_IdempotencyConcurrentFirstRequestsCreateOneIntent.
const concurrentFirstRequests = 24

// Fake values of the concurrency test. fakeAPIKeyPrefix and fakeAPIKeySecret
// form the bearer token; acceptAnySecret accepts any secret.
const (
	fakeAPIKeyPrefix = "prefixrace"
	fakeAPIKeySecret = "secret"
	createIntentPath = "/v1/payment-intents"
	createIntentBody = `{"amount":{"amount_cents":1000,"currency":"BRL"},"card_token":"` + testfixtures.TokenApproved + `"}`
	otherIntentBody  = `{"amount":{"amount_cents":2000,"currency":"BRL"},"card_token":"` + testfixtures.TokenApproved + `"}`
)

// Wire values the idempotency middleware answers with.
const (
	replayHeader       = "Idempotent-Replay"
	problemContentType = "application/problem+json"
	conflictTitle      = "idempotency_conflict"
	inProgressTitle    = "idempotency_in_progress"
)

// waitTimeout bounds every wait on another goroutine, so a broken middleware
// fails the test instead of hanging it.
const waitTimeout = 5 * time.Second

const (
	countMerchantIntentsSQL = `SELECT count(*) FROM payment_intents WHERE merchant_id = $1`
	countOutboxByKeySQL     = `SELECT count(*) FROM outbox_messages WHERE topic = $1 AND msg_key = $2`
)

// ---------- identity stubs: the real access middleware, one in-memory principal ----------

type oneAPIKey struct {
	identityapp.APIKeyRepo
	key identitydomain.APIKey
}

func (s oneAPIKey) GetByPrefix(_ context.Context, prefix string) (identitydomain.APIKey, error) {
	if prefix != s.key.Prefix {
		return identitydomain.APIKey{}, identitydomain.ErrAPIKeyNotFound
	}
	return s.key, nil
}

func (oneAPIKey) TouchLastUsed(context.Context, uuid.UUID, time.Time) error { return nil }

type oneMerchant struct {
	identityapp.MerchantRepo
	merchant identitydomain.Merchant
}

func (s oneMerchant) GetByID(_ context.Context, id uuid.UUID) (identitydomain.Merchant, error) {
	if id != s.merchant.ID {
		return identitydomain.Merchant{}, identitydomain.ErrMerchantNotFound
	}
	return s.merchant, nil
}

type acceptAnySecret struct{ identityapp.Hasher }

func (acceptAnySecret) Verify(string, string) (bool, error) { return true, nil }

// authenticateAs returns the real access middleware wired to stubs that know
// one active merchant with a secret key, and the bearer token that
// authenticates as it. The merchant row itself must exist (seedMerchant):
// intents and idempotency records reference it.
func authenticateAs(merchantID uuid.UUID) (access httproute.Guard, token string) {
	key := identitydomain.APIKey{
		ID: uuid.New(), MerchantID: merchantID, Kind: identitydomain.APIKeySecret,
		Prefix: fakeAPIKeyPrefix, Status: identitydomain.APIKeyActive,
	}
	merchant := identitydomain.Merchant{ID: merchantID, Status: identitydomain.MerchantActive}
	uc := identityapp.NewAuthenticateAPIKeyUseCase(
		oneAPIKey{key: key}, oneMerchant{merchant: merchant}, acceptAnySecret{}, identityapp.SystemClock{})
	auth := identityhttp.NewAuthenticator(uc, nil, identityapp.SystemClock{})
	return auth.RequireAccess, identitydomain.FormatToken(fakeAPIKeyPrefix, fakeAPIKeySecret)
}

// ---------- helpers ----------

// newCreateIntentRouter mounts the create route as apps/api does (real
// access middleware, idempotency middleware, handler, use case and Postgres
// adapters), on db.
func newCreateIntentRouter(db *pgxpool.Pool, access httproute.Guard) http.Handler {
	return newCreateIntentRouterWithRepo(db, pgstore.New(db), access)
}

func newCreateIntentRouterWithRepo(db *pgxpool.Pool, repo application.PaymentIntentRepo, access httproute.Guard) http.Handler {
	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		CreatePaymentIntent: application.NewCreatePaymentIntentUseCase(
			repo, application.SystemClock{}, application.UUIDGen{}),
		RequireAccess: access,
		IdempotencyMW: idempotency.Middleware(pgstore.NewIdempotencyStore(db), idempotencyScope),
	})
	return r
}

// blockingRepo wraps a PaymentIntentRepo so the first CreateWithOutbox call
// signals entered and waits on release before writing. Because the handler
// runs only after the idempotency middleware has committed Reserve, waiting on
// entered guarantees the reservation row is live in Postgres.
type blockingRepo struct {
	application.PaymentIntentRepo
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func newBlockingRepo(base application.PaymentIntentRepo) *blockingRepo {
	return &blockingRepo{
		PaymentIntentRepo: base,
		entered:           make(chan struct{}, 1),
		release:           make(chan struct{}),
	}
}

func (r *blockingRepo) CreateWithOutbox(ctx context.Context, p domain.PaymentIntent, ev application.OutboxMessage) error {
	if r.calls.Add(1) == 1 {
		r.entered <- struct{}{}
		<-r.release
	}
	return r.PaymentIntentRepo.CreateWithOutbox(ctx, p, ev)
}

func postCreateIntent(h http.Handler, token, key string) *httptest.ResponseRecorder {
	return postCreateIntentBody(h, token, key, createIntentBody)
}

func postCreateIntentBody(h http.Handler, token, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, createIntentPath, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// postConcurrently sends n identical create requests with one key at once.
func postConcurrently(h http.Handler, token, key string, n int) []*httptest.ResponseRecorder {
	out := make([]*httptest.ResponseRecorder, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			out[i] = postCreateIntent(h, token, key)
		})
	}
	close(start)
	wg.Wait()
	return out
}

func countRows(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return n
}

func isInProgress(rec *httptest.ResponseRecorder) bool {
	var problem struct {
		Title string `json:"title"`
	}
	return rec.Code == http.StatusConflict &&
		json.Unmarshal(rec.Body.Bytes(), &problem) == nil &&
		problem.Title == inProgressTitle
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(waitTimeout):
		t.Fatal("timed out waiting for another goroutine")
		var zero T
		return zero
	}
}

func requireProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, title string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d (body %s)", rec.Code, status, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != problemContentType {
		t.Fatalf("Content-Type = %q, want %q", ct, problemContentType)
	}
	var problem struct {
		Title  string `json:"title"`
		Status int    `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem %q: %v", rec.Body.String(), err)
	}
	if problem.Title != title || problem.Status != status {
		t.Fatalf("problem = {title:%q status:%d}, want {title:%q status:%d}", problem.Title, problem.Status, title, status)
	}
}

// ---------- test ----------

// TestIntegration_RLS_IdempotencyConcurrentFirstRequestsCreateOneIntent fires
// concurrentFirstRequests first requests with one key at the real middleware
// and Postgres store, as iris_app. Exactly one creates the intent and its
// created.v1 outbox row; every other request gets the identical stored
// response or 409 idempotency_in_progress.
func TestIntegration_RLS_IdempotencyConcurrentFirstRequestsCreateOneIntent(t *testing.T) {
	pool := newPool(t)
	appPool := newAppPool(t)
	merchant := seedMerchant(t, pool)
	access, token := authenticateAs(merchant)
	router := newCreateIntentRouter(appPool, access)
	key := uuid.NewString()

	responses := postConcurrently(router, token, key, concurrentFirstRequests)

	var original *httptest.ResponseRecorder
	var replays, inProgress int
	for i, rec := range responses {
		switch {
		case rec.Code == http.StatusCreated && rec.Header().Get(replayHeader) == "":
			if original != nil {
				t.Fatalf("request %d ran the handler too: %s", i, rec.Body.String())
			}
			original = rec
		case rec.Code == http.StatusCreated && rec.Header().Get(replayHeader) == "true":
			replays++
		case isInProgress(rec):
			inProgress++
		default:
			t.Fatalf("request %d: %d %s, want 201 or 409 %s", i, rec.Code, rec.Body.String(), inProgressTitle)
		}
	}
	if original == nil {
		t.Fatal("no request created the intent")
	}
	t.Logf("%d requests: 1 created, %d replayed, %d answered in progress", concurrentFirstRequests, replays, inProgress)

	for i, rec := range responses {
		if rec.Code == http.StatusCreated && rec.Body.String() != original.Body.String() {
			t.Errorf("request %d: body %s, want the stored response %s", i, rec.Body.String(), original.Body.String())
		}
	}
	replay := postCreateIntent(router, token, key)
	if replay.Code != http.StatusCreated || replay.Header().Get(replayHeader) != "true" || replay.Body.String() != original.Body.String() {
		t.Errorf("retry after the race = %d %s replay=%q, want the stored response replayed",
			replay.Code, replay.Body.String(), replay.Header().Get(replayHeader))
	}

	if n := countRows(t, pool, countMerchantIntentsSQL, merchant); n != 1 {
		t.Errorf("payment intents = %d, want 1", n)
	}
	if n := countRows(t, pool, countOutboxByKeySQL, application.TopicPaymentIntentCreatedV1, merchant.String()); n != 1 {
		t.Errorf("created.v1 outbox rows = %d, want 1", n)
	}
}

// TestIntegration_RLS_IdempotencyForcedOverlap deterministically overlaps
// concurrent requests against a live Postgres reservation as iris_app, using a
// channel barrier instead of sleeps. While the holder is parked after Reserve,
// a same-body request gets 409 idempotency_in_progress and a different-body
// request gets 409 idempotency_conflict. After release, the holder gets 201, a
// later retry replays 201 with Idempotent-Replay: true, and exactly one intent
// and one created.v1 outbox row exist.
func TestIntegration_RLS_IdempotencyForcedOverlap(t *testing.T) {
	pool := newPool(t)
	appPool := newAppPool(t)
	merchant := seedMerchant(t, pool)
	auth, token := authenticateAs(merchant)
	repo := newBlockingRepo(pgstore.New(appPool))
	router := newCreateIntentRouterWithRepo(appPool, repo, auth)
	key := uuid.NewString()

	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(repo.release) }) }

	holderDone := make(chan struct{})
	var holder *httptest.ResponseRecorder
	go func() {
		defer close(holderDone)
		holder = postCreateIntentBody(router, token, key, createIntentBody)
	}()
	t.Cleanup(func() {
		release()
		select {
		case <-holderDone:
		case <-time.After(waitTimeout):
		}
	})

	// Wait until the holder has committed Reserve and entered CreateWithOutbox.
	receive(t, repo.entered)

	// Overlapping requests against the live reservation.
	sameBody := postCreateIntentBody(router, token, key, createIntentBody)
	requireProblem(t, sameBody, http.StatusConflict, inProgressTitle)

	diffBody := postCreateIntentBody(router, token, key, otherIntentBody)
	requireProblem(t, diffBody, http.StatusConflict, conflictTitle)

	// Release the holder and check its original 201 response.
	release()
	receive(t, holderDone)
	if holder.Code != http.StatusCreated || holder.Header().Get(replayHeader) != "" {
		t.Fatalf("holder = %d %s replay=%q, want original 201",
			holder.Code, holder.Body.String(), holder.Header().Get(replayHeader))
	}

	// A later retry replays the exact stored 201 response.
	replay := postCreateIntentBody(router, token, key, createIntentBody)
	if replay.Code != http.StatusCreated || replay.Header().Get(replayHeader) != "true" || replay.Body.String() != holder.Body.String() {
		t.Errorf("replay = %d %s replay=%q, want replayed 201 %s",
			replay.Code, replay.Body.String(), replay.Header().Get(replayHeader), holder.Body.String())
	}

	if calls := repo.calls.Load(); calls != 1 {
		t.Errorf("CreateWithOutbox calls = %d, want 1", calls)
	}
	if n := countRows(t, pool, countMerchantIntentsSQL, merchant); n != 1 {
		t.Errorf("payment intents = %d, want 1", n)
	}
	if n := countRows(t, pool, countOutboxByKeySQL, application.TopicPaymentIntentCreatedV1, merchant.String()); n != 1 {
		t.Errorf("created.v1 outbox rows = %d, want 1", n)
	}
}
