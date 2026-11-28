//go:build integration

package pgstore_test

import (
	"bytes"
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
	return newCreateIntentRouterWithStore(repo, pgstore.NewIdempotencyStore(db), access)
}

func newCreateIntentRouterWithStore(repo application.PaymentIntentRepo, store idempotency.Store, access httproute.Guard) http.Handler {
	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		CreatePaymentIntent: application.NewCreatePaymentIntentUseCase(
			repo, application.SystemClock{}, application.UUIDGen{}),
		RequireAccess: access,
		IdempotencyMW: idempotency.Middleware(store, idempotencyScope),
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

// ---------- lease takeover ----------

// concurrentTakeovers is how many requests race to take one stale lease over
// in TestIntegration_RLS_IdempotencyExpiredLease_ExactlyOneTakeover.
const concurrentTakeovers = 16

// countReservationsSQL counts the reservation rows (response_status = 0) of
// one key.
const countReservationsSQL = `SELECT count(*) FROM idempotency_records WHERE merchant_id = $1 AND scope = $2 AND key = $3 AND response_status = 0`

var otherRequestHash = []byte("other-request-hash")

// manualClock is an application.Clock the test moves by hand, so a lease
// expires without sleeping. It starts at the current time truncated to the
// microsecond precision of timestamptz, so stored and computed times compare
// exactly.
type manualClock struct {
	mu  sync.Mutex
	now time.Time
}

func newManualClock() *manualClock {
	return &manualClock{now: time.Now().UTC().Truncate(time.Microsecond)}
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// leaseFixture is one merchant's key on an iris_app store driven by a manual
// clock.
type leaseFixture struct {
	pool     *pgxpool.Pool
	appPool  *pgxpool.Pool
	clock    *manualClock
	store    *pgstore.IdempotencyStore
	merchant uuid.UUID
	key      string
}

func newLeaseFixture(t *testing.T) *leaseFixture {
	t.Helper()
	pool := newPool(t)
	appPool := newAppPool(t)
	clock := newManualClock()
	return &leaseFixture{
		pool: pool, appPool: appPool, clock: clock,
		store:    pgstore.NewIdempotencyStoreWithClock(appPool, clock),
		merchant: seedMerchant(t, pool),
		key:      uuid.NewString(),
	}
}

func (f *leaseFixture) reserve(t *testing.T, lease uuid.UUID, requestHash []byte) *idempotency.Record {
	t.Helper()
	rec, err := f.store.Reserve(context.Background(), f.merchant, idempotencyScope, f.key, lease, requestHash)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	return rec
}

func (f *leaseFixture) complete(lease uuid.UUID) error {
	return f.store.Complete(context.Background(), f.merchant, idempotencyScope, f.key, lease,
		idempotencyResponseStatus, idempotencyResponseBody)
}

func (f *leaseFixture) release(t *testing.T, lease uuid.UUID) {
	t.Helper()
	if err := f.store.Release(context.Background(), f.merchant, idempotencyScope, f.key, lease); err != nil {
		t.Fatalf("release: %v", err)
	}
}

// reservations counts the key's reservation rows as iris_app, through RLS.
func (f *leaseFixture) reservations(t *testing.T) int {
	t.Helper()
	return countAsMerchant(t, f.appPool, f.merchant, countReservationsSQL, f.merchant, idempotencyScope, f.key)
}

func requireInProgress(t *testing.T, rec *idempotency.Record, requestHash []byte) {
	t.Helper()
	if rec == nil || !rec.InProgress || !bytes.Equal(rec.RequestHash, requestHash) {
		t.Fatalf("record = %+v, want an in-progress reservation with hash %q", rec, requestHash)
	}
}

func requireStoredRecord(t *testing.T, rec *idempotency.Record) {
	t.Helper()
	if rec == nil || rec.InProgress || rec.ResponseStatus != idempotencyResponseStatus ||
		!bytes.Equal(rec.ResponseBody, idempotencyResponseBody) {
		t.Fatalf("record = %+v, want the stored %d response", rec, idempotencyResponseStatus)
	}
}

// TestIntegration_RLS_IdempotencyActiveLease_IsNotTakenOver: as iris_app, a
// reservation younger than LeaseTTL answers in progress, a stale one with a
// different body answers its own hash (409 idempotency_conflict in the
// middleware), and the holder still completes it.
func TestIntegration_RLS_IdempotencyActiveLease_IsNotTakenOver(t *testing.T) {
	f := newLeaseFixture(t)
	holder := uuid.New()

	if rec := f.reserve(t, holder, idempotencyRequestHash); rec != nil {
		t.Fatalf("first reserve = %+v, want the reservation (nil)", rec)
	}
	f.clock.advance(idempotency.LeaseTTL - time.Microsecond)
	requireInProgress(t, f.reserve(t, uuid.New(), idempotencyRequestHash), idempotencyRequestHash)

	f.clock.advance(time.Microsecond)
	requireInProgress(t, f.reserve(t, uuid.New(), otherRequestHash), idempotencyRequestHash)

	if err := f.complete(holder); err != nil {
		t.Fatalf("holder complete: %v, want the holder to keep its lease", err)
	}
	requireStoredRecord(t, f.reserve(t, uuid.New(), idempotencyRequestHash))
}

// TestIntegration_RLS_IdempotencyExpiredLease_ExactlyOneTakeover: as iris_app,
// concurrentTakeovers requests race on a reservation older than LeaseTTL.
// Exactly one takes the lease; every other one sees it in progress; only the
// winner can complete it.
func TestIntegration_RLS_IdempotencyExpiredLease_ExactlyOneTakeover(t *testing.T) {
	f := newLeaseFixture(t)
	if rec := f.reserve(t, uuid.New(), idempotencyRequestHash); rec != nil {
		t.Fatalf("first reserve = %+v, want the reservation (nil)", rec)
	}
	f.clock.advance(idempotency.LeaseTTL)

	leases := make([]uuid.UUID, concurrentTakeovers)
	records := make([]*idempotency.Record, concurrentTakeovers)
	errs := make([]error, concurrentTakeovers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range concurrentTakeovers {
		leases[i] = uuid.New()
		wg.Go(func() {
			<-start
			records[i], errs[i] = f.store.Reserve(context.Background(), f.merchant, idempotencyScope, f.key, leases[i], idempotencyRequestHash)
		})
	}
	close(start)
	wg.Wait()

	winner := -1
	for i := range concurrentTakeovers {
		switch {
		case errs[i] != nil:
			t.Fatalf("takeover %d: %v", i, errs[i])
		case records[i] == nil:
			if winner >= 0 {
				t.Fatalf("takeovers %d and %d both took the lease", winner, i)
			}
			winner = i
		default:
			requireInProgress(t, records[i], idempotencyRequestHash)
		}
	}
	if winner < 0 {
		t.Fatal("no request took the stale lease over")
	}
	if n := f.reservations(t); n != 1 {
		t.Fatalf("reservation rows = %d, want 1", n)
	}

	for i, lease := range leases {
		if i != winner && f.complete(lease) == nil {
			t.Fatalf("loser %d completed the winner's reservation", i)
		}
	}
	if err := f.complete(leases[winner]); err != nil {
		t.Fatalf("winner complete: %v", err)
	}
	requireStoredRecord(t, f.reserve(t, uuid.New(), idempotencyRequestHash))
}

// TestIntegration_RLS_IdempotencyCompletedRecord_IsNeverTakenOver: as
// iris_app, a completed record older than LeaseTTL is replayed, never leased
// again, and cannot be completed again.
func TestIntegration_RLS_IdempotencyCompletedRecord_IsNeverTakenOver(t *testing.T) {
	f := newLeaseFixture(t)
	holder := uuid.New()
	if rec := f.reserve(t, holder, idempotencyRequestHash); rec != nil {
		t.Fatalf("first reserve = %+v, want the reservation (nil)", rec)
	}
	if err := f.complete(holder); err != nil {
		t.Fatalf("complete: %v", err)
	}
	f.clock.advance(2 * idempotency.LeaseTTL)

	late := uuid.New()
	requireStoredRecord(t, f.reserve(t, late, idempotencyRequestHash))
	if f.complete(late) == nil {
		t.Fatal("a late request completed a stored record")
	}
	f.release(t, late)
	requireStoredRecord(t, f.reserve(t, uuid.New(), idempotencyRequestHash))
}

// TestIntegration_RLS_IdempotencyLatePreviousHolder_IsFenced: as iris_app, a
// holder whose lease was taken over can neither release nor complete the new
// holder's reservation, and the new holder's response is the one stored.
func TestIntegration_RLS_IdempotencyLatePreviousHolder_IsFenced(t *testing.T) {
	f := newLeaseFixture(t)
	previous, current := uuid.New(), uuid.New()
	if rec := f.reserve(t, previous, idempotencyRequestHash); rec != nil {
		t.Fatalf("first reserve = %+v, want the reservation (nil)", rec)
	}
	f.clock.advance(idempotency.LeaseTTL)
	if rec := f.reserve(t, current, idempotencyRequestHash); rec != nil {
		t.Fatalf("takeover = %+v, want the lease (nil)", rec)
	}

	f.release(t, previous)
	if n := f.reservations(t); n != 1 {
		t.Fatalf("reservation rows after the previous holder's release = %d, want 1", n)
	}
	if f.complete(previous) == nil {
		t.Fatal("the previous holder completed the new holder's reservation")
	}
	requireInProgress(t, f.reserve(t, uuid.New(), idempotencyRequestHash), idempotencyRequestHash)

	if err := f.complete(current); err != nil {
		t.Fatalf("new holder complete: %v", err)
	}
	requireStoredRecord(t, f.reserve(t, uuid.New(), idempotencyRequestHash))
}

// insertUnleasedReservationSQL inserts a reservation as it existed before
// migration 0010: response_status = 0 and no lease_token.
const insertUnleasedReservationSQL = `
	INSERT INTO idempotency_records (merchant_id, scope, key, request_hash, response_status, response_body, created_at, lease_token)
	VALUES ($1, $2, $3, $4, 0, '', $5, NULL)
`

// countLeasedReservationsSQL counts the key's reservation rows that hold a
// lease_token.
const countLeasedReservationsSQL = countReservationsSQL + ` AND lease_token IS NOT NULL`

// TestIntegration_RLS_IdempotencyPreMigrationReservation_IsTakenOverAfterTTL:
// as iris_app, a reservation written before migration 0010 (lease_token IS
// NULL) cannot be completed or released under any lease. It answers in
// progress until LeaseTTL; then a retry takes it over, sets a token and
// completes it.
func TestIntegration_RLS_IdempotencyPreMigrationReservation_IsTakenOverAfterTTL(t *testing.T) {
	f := newLeaseFixture(t)
	if _, err := execAsMerchant(f.appPool, f.merchant, insertUnleasedReservationSQL,
		f.merchant, idempotencyScope, f.key, idempotencyRequestHash, f.clock.Now()); err != nil {
		t.Fatalf("insert pre-migration reservation: %v", err)
	}

	stranger := uuid.New()
	if f.complete(stranger) == nil {
		t.Fatal("a request completed a reservation without a lease_token")
	}
	f.release(t, stranger)
	if n := f.reservations(t); n != 1 {
		t.Fatalf("reservation rows after release = %d, want 1", n)
	}

	f.clock.advance(idempotency.LeaseTTL - time.Microsecond)
	requireInProgress(t, f.reserve(t, uuid.New(), idempotencyRequestHash), idempotencyRequestHash)

	f.clock.advance(time.Microsecond)
	current := uuid.New()
	if rec := f.reserve(t, current, idempotencyRequestHash); rec != nil {
		t.Fatalf("takeover = %+v, want the lease (nil)", rec)
	}
	if n := countAsMerchant(t, f.appPool, f.merchant, countLeasedReservationsSQL, f.merchant, idempotencyScope, f.key); n != 1 {
		t.Fatalf("leased reservation rows after takeover = %d, want 1", n)
	}
	if err := f.complete(current); err != nil {
		t.Fatalf("new holder complete: %v", err)
	}
	requireStoredRecord(t, f.reserve(t, uuid.New(), idempotencyRequestHash))
}

// TestIntegration_RLS_IdempotencyStaleLeaseTakeoverOverHTTP drives a takeover
// through the real middleware and Postgres store as iris_app, with the
// channel barrier of TestIntegration_RLS_IdempotencyForcedOverlap. The holder
// is parked after Reserve; the clock passes LeaseTTL; a retry takes the lease
// over and creates its intent. When the holder resumes, its Complete is
// fenced: the response stored and replayed is the retry's, not the holder's.
//
// Two intents exist afterwards. That is the documented cost of a lease
// takeover: the store cannot tell a crashed holder from a slow one past
// LeaseTTL.
func TestIntegration_RLS_IdempotencyStaleLeaseTakeoverOverHTTP(t *testing.T) {
	f := newLeaseFixture(t)
	auth, token := authenticateAs(f.merchant)
	repo := newBlockingRepo(pgstore.New(f.appPool))
	router := newCreateIntentRouterWithStore(repo, f.store, auth)

	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(repo.release) }) }

	holderDone := make(chan struct{})
	var holder *httptest.ResponseRecorder
	go func() {
		defer close(holderDone)
		holder = postCreateIntentBody(router, token, f.key, createIntentBody)
	}()
	t.Cleanup(func() {
		release()
		select {
		case <-holderDone:
		case <-time.After(waitTimeout):
		}
	})

	receive(t, repo.entered)
	requireProblem(t, postCreateIntentBody(router, token, f.key, createIntentBody), http.StatusConflict, inProgressTitle)

	f.clock.advance(idempotency.LeaseTTL)
	takeover := postCreateIntentBody(router, token, f.key, createIntentBody)
	if takeover.Code != http.StatusCreated || takeover.Header().Get(replayHeader) != "" {
		t.Fatalf("takeover = %d %s replay=%q, want an original 201", takeover.Code, takeover.Body.String(), takeover.Header().Get(replayHeader))
	}

	release()
	receive(t, holderDone)
	if holder.Code != http.StatusCreated || holder.Body.String() == takeover.Body.String() {
		t.Fatalf("holder = %d %s, want its own 201, distinct from the takeover's", holder.Code, holder.Body.String())
	}

	replay := postCreateIntentBody(router, token, f.key, createIntentBody)
	if replay.Code != http.StatusCreated || replay.Header().Get(replayHeader) != "true" || replay.Body.String() != takeover.Body.String() {
		t.Errorf("replay = %d %s replay=%q, want the takeover's 201 %s",
			replay.Code, replay.Body.String(), replay.Header().Get(replayHeader), takeover.Body.String())
	}
	if calls := repo.calls.Load(); calls != 2 {
		t.Errorf("CreateWithOutbox calls = %d, want 2", calls)
	}
	if n := countRows(t, f.pool, countMerchantIntentsSQL, f.merchant); n != 2 {
		t.Errorf("payment intents = %d, want 2 (holder and takeover)", n)
	}
}
