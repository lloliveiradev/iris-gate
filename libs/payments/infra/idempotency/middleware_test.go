package idempotency_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	identitydomain "github.com/iris-gate/iris-gate/libs/identity/domain"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/payments/infra/idempotency"
)

// Fake values shared by the middleware tests.
const (
	testScope   = "create_payment_intent"
	testKey     = "idem-key-test-0001"
	requestBody = `{"amount_cents":1000}`
	otherBody   = `{"amount_cents":2000}`
	handlerBody = `{"id":"pi_test"}`

	// fakeAPIKeyPrefix and fakeAPIKeySecret form the test bearer token;
	// acceptAnySecret accepts any secret.
	fakeAPIKeyPrefix = "prefixidem"
	fakeAPIKeySecret = "secret"
)

// Wire values the middleware answers with.
const (
	replayHeader         = "Idempotent-Replay"
	problemContentType   = "application/problem+json"
	conflictTitle        = "idempotency_conflict"
	inProgressTitle      = "idempotency_in_progress"
	invalidKeyTitle      = "invalid_idempotency_key"
	missingKeyTitle      = "missing_idempotency_key"
	invalidBodyTitle     = "invalid_body"
	requestTooLargeTitle = "request_too_large"
	internalTitle        = "internal"
)

// Limits the middleware enforces. They are written out here, not imported, so
// a change to one of them fails these tests.
const (
	minKeyLength         = 8
	maxKeyLength         = 128
	maxRequestBodyBytes  = 64 << 10
	maxResponseBodyBytes = 1 << 20

	// responseChunkBytes is the size of each write of tooBigHandler.
	responseChunkBytes = 32 << 10
)

// racingRequests is how many first requests with one key race in
// TestMiddleware_ConcurrentFirstRequests_RunHandlerOnce.
const racingRequests = 20

// waitTimeout bounds every wait on another goroutine, so a broken middleware
// fails the test instead of hanging it.
const waitTimeout = 5 * time.Second

var (
	errStoreDown     = errors.New("store unavailable")
	errHandlerPanic  = errors.New("handler panicked")
	errNoReservation = errors.New("no reservation for key")
	// errBodyRead carries text a client must never see in an answer.
	errBodyRead = errors.New("connection reset by peer, internal-detail-xyz")
)

// ---------- identity stubs: the real authentication middleware, one in-memory principal ----------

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

// authenticateAs returns the real authentication middleware wired to stubs
// that know one active merchant with a secret key, and the bearer token that
// authenticates as it.
func authenticateAs(merchantID uuid.UUID) (auth func(http.Handler) http.Handler, token string) {
	key := identitydomain.APIKey{
		ID: uuid.New(), MerchantID: merchantID, Kind: identitydomain.APIKeySecret,
		Prefix: fakeAPIKeyPrefix, Status: identitydomain.APIKeyActive,
	}
	merchant := identitydomain.Merchant{ID: merchantID, Status: identitydomain.MerchantActive}
	uc := identityapp.NewAuthenticateAPIKeyUseCase(
		oneAPIKey{key: key}, oneMerchant{merchant: merchant}, acceptAnySecret{}, identityapp.SystemClock{})
	authenticator := identityhttp.NewAuthenticator(uc, nil, identityapp.SystemClock{})
	return authenticator.Authenticate, identitydomain.FormatToken(fakeAPIKeyPrefix, fakeAPIKeySecret)
}

// ---------- in-memory store ----------

// fakeClock is a manual clock for lease ages.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// leasedRecord is a stored record plus the lease that holds it.
type leasedRecord struct {
	idempotency.Record
	lease    uuid.UUID
	leasedAt time.Time
}

// memStore is an in-memory Store with the Postgres store's lease rules.
// Reserve is atomic under mu, like the Postgres INSERT ... ON CONFLICT and
// the conditional takeover UPDATE. Every call fails on a done context, as a
// database driver would.
type memStore struct {
	mu           sync.Mutex
	clock        *fakeClock
	records      map[string]leasedRecord
	reserveCalls int
	reserveErr   error
	completeErr  error
}

func newMemStore() *memStore {
	return &memStore{
		clock:   &fakeClock{now: time.Date(2026, time.November, 28, 12, 0, 0, 0, time.UTC)},
		records: map[string]leasedRecord{},
	}
}

func recordKey(merchantID uuid.UUID, scope, key string) string {
	return merchantID.String() + "|" + scope + "|" + key
}

func (s *memStore) Reserve(ctx context.Context, merchantID uuid.UUID, scope, key string, lease uuid.UUID, requestHash []byte) (*idempotency.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reserveCalls++
	if s.reserveErr != nil {
		return nil, s.reserveErr
	}
	k := recordKey(merchantID, scope, key)
	now := s.clock.Now()
	if rec, ok := s.records[k]; ok {
		stale := rec.InProgress && bytes.Equal(rec.RequestHash, requestHash) &&
			!now.Before(rec.leasedAt.Add(idempotency.LeaseTTL))
		if !stale {
			out := rec.Record
			return &out, nil
		}
	}
	s.records[k] = leasedRecord{
		Record: idempotency.Record{RequestHash: bytes.Clone(requestHash), InProgress: true},
		lease:  lease, leasedAt: now,
	}
	return nil, nil
}

func (s *memStore) Complete(ctx context.Context, merchantID uuid.UUID, scope, key string, lease uuid.UUID, status int, body []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.completeErr != nil {
		return s.completeErr
	}
	k := recordKey(merchantID, scope, key)
	rec, ok := s.records[k]
	if !ok || !rec.InProgress || rec.lease != lease {
		return errNoReservation
	}
	rec.InProgress, rec.ResponseStatus, rec.ResponseBody = false, status, bytes.Clone(body)
	s.records[k] = rec
	return nil
}

func (s *memStore) Release(ctx context.Context, merchantID uuid.UUID, scope, key string, lease uuid.UUID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := recordKey(merchantID, scope, key)
	if rec, ok := s.records[k]; ok && rec.InProgress && rec.lease == lease {
		delete(s.records, k)
	}
	return nil
}

// reservations is how many times Reserve was called, whatever its outcome.
func (s *memStore) reservations() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reserveCalls
}

// record returns what the store holds for testKey.
func (s *memStore) record(merchantID uuid.UUID) (idempotency.Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[recordKey(merchantID, testScope, testKey)]
	return rec.Record, ok
}

// ---------- handlers ----------

// countingHandler answers status with handlerBody and counts its calls.
type countingHandler struct {
	status int
	calls  atomic.Int32
}

func (h *countingHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	h.calls.Add(1)
	writeResponse(w, h.status)
}

// blockingHandler signals entered when a call starts, then answers 201 once
// release is closed.
type blockingHandler struct {
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func newBlockingHandler() *blockingHandler {
	return &blockingHandler{entered: make(chan struct{}, racingRequests), release: make(chan struct{})}
}

func (h *blockingHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	h.calls.Add(1)
	h.entered <- struct{}{}
	<-h.release
	writeResponse(w, http.StatusCreated)
}

func writeResponse(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, handlerBody)
}

// sizedHandler answers 201 with size bytes, written in responseChunkBytes
// chunks, and counts its calls.
type sizedHandler struct {
	size  int
	calls atomic.Int32
}

func (h *sizedHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	h.calls.Add(1)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	chunk := bytes.Repeat([]byte("a"), responseChunkBytes)
	for written := 0; written < h.size; written += responseChunkBytes {
		if _, err := w.Write(chunk[:min(responseChunkBytes, h.size-written)]); err != nil {
			return
		}
	}
}

// spyBody is an empty request body that records whether it was read.
type spyBody struct{ read atomic.Bool }

func (b *spyBody) Read([]byte) (int, error) {
	b.read.Store(true)
	return 0, io.EOF
}

// failingBody is a request body whose read fails with err.
type failingBody struct{ err error }

func (b failingBody) Read([]byte) (int, error) { return 0, b.err }

// ---------- harness ----------

type harness struct {
	store    *memStore
	merchant uuid.UUID
	token    string
	handler  http.Handler
}

// newHarness mounts the real authentication middleware and the idempotency
// middleware in front of next.
func newHarness(next http.Handler) *harness {
	h := &harness{store: newMemStore(), merchant: uuid.New()}
	auth, token := authenticateAs(h.merchant)
	h.token = token
	h.handler = auth(idempotency.Middleware(h.store, testScope)(next))
	return h
}

func (h *harness) post(ctx context.Context, body string) *httptest.ResponseRecorder {
	return h.postWithKey(ctx, testKey, strings.NewReader(body))
}

// postWithKey sends body under key; an empty key sends no Idempotency-Key.
func (h *harness) postWithKey(ctx context.Context, key string, body io.Reader) *httptest.ResponseRecorder {
	return h.postToPath(ctx, "/v1/payment-intents", key, body)
}

func (h *harness) postToPath(ctx context.Context, path, key string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, body)
	req.Header.Set("Authorization", "Bearer "+h.token)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

// postCatchingPanic sends requestBody and returns what the chain panicked with.
func (h *harness) postCatchingPanic() (panicked any) {
	defer func() { panicked = recover() }()
	h.post(context.Background(), requestBody)
	return nil
}

// startInFlight sends requestBody to a blockingHandler and returns once the
// handler runs. finish lets the handler answer and returns its response.
func startInFlight(t *testing.T, h *harness, next *blockingHandler) (finish func() *httptest.ResponseRecorder) {
	t.Helper()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.post(context.Background(), requestBody) }()
	receive(t, next.entered)
	return func() *httptest.ResponseRecorder {
		close(next.release)
		return receive(t, done)
	}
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

func requireOriginal(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusCreated || rec.Body.String() != handlerBody || rec.Header().Get(replayHeader) != "" {
		t.Fatalf("response = %d %q replay=%q, want the handler's 201 %q", rec.Code, rec.Body.String(), rec.Header().Get(replayHeader), handlerBody)
	}
}

func requireReplay(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusCreated || rec.Body.String() != handlerBody || rec.Header().Get(replayHeader) != "true" {
		t.Fatalf("response = %d %q replay=%q, want a replay of 201 %q", rec.Code, rec.Body.String(), rec.Header().Get(replayHeader), handlerBody)
	}
}

// ---------- tests ----------

type unreachableStore struct{}

func (unreachableStore) Reserve(context.Context, uuid.UUID, string, string, uuid.UUID, []byte) (*idempotency.Record, error) {
	panic("store must not be reserved without a principal")
}

func (unreachableStore) Complete(context.Context, uuid.UUID, string, string, uuid.UUID, int, []byte) error {
	panic("store must not be completed without a principal")
}

func (unreachableStore) Release(context.Context, uuid.UUID, string, string, uuid.UUID) error {
	panic("store must not be released without a principal")
}

func TestMiddleware_WithoutPrincipal_Returns401AndSkipsHandler(t *testing.T) {
	t.Parallel()
	var calls int32
	mw := idempotency.Middleware(unreachableStore{}, "test")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusCreated)
	}))

	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{}`))
	req.Header.Set("Idempotency-Key", testKey)
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if calls != 0 {
		t.Fatalf("handler called %d times, want 0", calls)
	}
}

func TestMiddleware_FirstRequest_RunsHandlerAndStoresResponse(t *testing.T) {
	t.Parallel()
	next := &countingHandler{status: http.StatusCreated}
	h := newHarness(next)

	requireOriginal(t, h.post(context.Background(), requestBody))

	stored, ok := h.store.record(h.merchant)
	wantHash := sha256.Sum256([]byte(requestBody))
	if !ok || stored.InProgress || stored.ResponseStatus != http.StatusCreated ||
		string(stored.ResponseBody) != handlerBody || !bytes.Equal(stored.RequestHash, wantHash[:]) {
		t.Fatalf("stored record = %+v (found %v), want the completed 201 with the request hash", stored, ok)
	}
	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1", n)
	}
}

func TestMiddleware_SameKeySameBody_ReplaysStoredResponse(t *testing.T) {
	t.Parallel()
	next := &countingHandler{status: http.StatusCreated}
	h := newHarness(next)

	requireOriginal(t, h.post(context.Background(), requestBody))
	requireReplay(t, h.post(context.Background(), requestBody))
	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1", n)
	}
}

// IDM1: the scope names the resource, so a key used on one resource does not
// replay its response on another.
func TestMiddlewareFor_SameKeySameBody_ReplaysOnlyOnTheSameResource(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"`+r.PathValue("id")+`"}`)
	})
	h := &harness{store: newMemStore(), merchant: uuid.New()}
	auth, token := authenticateAs(h.merchant)
	h.token = token
	perResource := idempotency.MiddlewareFor(h.store, func(r *http.Request) string {
		return "create_refund:" + r.PathValue("id")
	})
	mux := http.NewServeMux()
	mux.Handle("POST /v1/payment-intents/{id}/refunds", auth(perResource(next)))
	h.handler = mux

	idA, idB := uuid.NewString(), uuid.NewString()
	pathA := "/v1/payment-intents/" + idA + "/refunds"
	pathB := "/v1/payment-intents/" + idB + "/refunds"
	bodyA := `{"id":"` + idA + `"}`
	bodyB := `{"id":"` + idB + `"}`
	postTo := func(path string) *httptest.ResponseRecorder {
		return h.postToPath(context.Background(), path, testKey, strings.NewReader(requestBody))
	}
	requireBody := func(rec *httptest.ResponseRecorder, wantBody, wantReplay string) {
		t.Helper()
		if rec.Code != http.StatusCreated || rec.Body.String() != wantBody || rec.Header().Get(replayHeader) != wantReplay {
			t.Fatalf("response = %d %q replay=%q, want 201 %q replay=%q",
				rec.Code, rec.Body.String(), rec.Header().Get(replayHeader), wantBody, wantReplay)
		}
	}

	requireBody(postTo(pathA), bodyA, "")
	requireBody(postTo(pathB), bodyB, "")
	if n := calls.Load(); n != 2 {
		t.Fatalf("handler calls after two resources = %d, want 2", n)
	}

	requireBody(postTo(pathA), bodyA, "true")
	requireBody(postTo(pathB), bodyB, "true")
	if n := calls.Load(); n != 2 {
		t.Fatalf("handler calls after the replays = %d, want 2", n)
	}
}

func TestMiddlewareFor_NilScope_Panics(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic when scope func is nil")
		}
	}()
	idempotency.MiddlewareFor(newMemStore(), nil)
}

func TestMiddlewareFor_EmptyScope_Returns500AndLogsWithoutKeyOrBody(t *testing.T) {
	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	next := &countingHandler{status: http.StatusCreated}
	h := &harness{store: newMemStore(), merchant: uuid.New()}
	auth, token := authenticateAs(h.merchant)
	h.token = token
	h.handler = auth(idempotency.MiddlewareFor(h.store, func(*http.Request) string { return "" })(next))

	rec := h.post(context.Background(), requestBody)

	requireProblem(t, rec, http.StatusInternalServerError, internalTitle)
	requireNoReservation(t, h, next)
	logged := logBuf.String()
	if !strings.Contains(logged, "idempotency.empty_scope") {
		t.Fatalf("expected empty scope log entry, got %q", logged)
	}
	if strings.Contains(logged, testKey) || strings.Contains(logged, requestBody) {
		t.Fatalf("log must not contain key or body, got %q", logged)
	}
}

func TestMiddleware_SameKeyDifferentBody_Returns409Conflict(t *testing.T) {
	t.Parallel()
	next := &countingHandler{status: http.StatusCreated}
	h := newHarness(next)

	requireOriginal(t, h.post(context.Background(), requestBody))
	requireProblem(t, h.post(context.Background(), otherBody), http.StatusConflict, conflictTitle)
	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1", n)
	}
}

func TestMiddleware_RequestInFlight_Returns409InProgress(t *testing.T) {
	t.Parallel()
	next := newBlockingHandler()
	h := newHarness(next)

	finish := startInFlight(t, h, next)
	requireProblem(t, h.post(context.Background(), requestBody), http.StatusConflict, inProgressTitle)
	requireProblem(t, h.post(context.Background(), otherBody), http.StatusConflict, conflictTitle)

	requireOriginal(t, finish())
	requireReplay(t, h.post(context.Background(), requestBody))
	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1", n)
	}
}

func TestMiddleware_HandlerFailure_ReleasesKey(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int // the first call's status; 0 means it panics
	}{
		{name: "server error", status: http.StatusInternalServerError},
		{name: "client error", status: http.StatusBadRequest},
		{name: "panic"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) > 1 {
					writeResponse(w, http.StatusCreated)
					return
				}
				if tc.status == 0 {
					panic(errHandlerPanic)
				}
				writeResponse(w, tc.status)
			})
			h := newHarness(next)

			if tc.status == 0 {
				if p := h.postCatchingPanic(); p != errHandlerPanic {
					t.Fatalf("panic = %v, want %v", p, errHandlerPanic)
				}
			} else if first := h.post(context.Background(), requestBody); first.Code != tc.status {
				t.Fatalf("first status = %d, want %d", first.Code, tc.status)
			}
			if rec, ok := h.store.record(h.merchant); ok {
				t.Fatalf("key still held after the failure: %+v", rec)
			}

			requireOriginal(t, h.post(context.Background(), requestBody))
			if n := calls.Load(); n != 2 {
				t.Fatalf("handler calls = %d, want 2 (the retry runs it again)", n)
			}
		})
	}
}

func TestMiddleware_ClientGone_StillSettlesKey(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		status    int
		wantFound bool
	}{
		{name: "handler succeeded: response stored", status: http.StatusCreated, wantFound: true},
		{name: "handler failed: key released", status: http.StatusInternalServerError, wantFound: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				cancel() // the client disconnects while the handler runs
				writeResponse(w, tc.status)
			})
			h := newHarness(next)

			h.post(ctx, requestBody)

			rec, found := h.store.record(h.merchant)
			if found != tc.wantFound || rec.InProgress {
				t.Fatalf("record = %+v (found %v), want found=%v and never left in progress", rec, found, tc.wantFound)
			}
		})
	}
}

func TestMiddleware_CompleteFails_KeepsKeyReserved(t *testing.T) {
	t.Parallel()
	next := &countingHandler{status: http.StatusCreated}
	h := newHarness(next)
	h.store.completeErr = errStoreDown

	requireOriginal(t, h.post(context.Background(), requestBody))
	requireProblem(t, h.post(context.Background(), requestBody), http.StatusConflict, inProgressTitle)
	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1: a retry must not repeat the side effect", n)
	}
}

func TestMiddleware_ReserveFails_Returns500AndSkipsHandler(t *testing.T) {
	t.Parallel()
	next := &countingHandler{status: http.StatusCreated}
	h := newHarness(next)
	h.store.reserveErr = errStoreDown

	if rec := h.post(context.Background(), requestBody); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if n := next.calls.Load(); n != 0 {
		t.Fatalf("handler calls = %d, want 0", n)
	}
}

func TestMiddleware_ConcurrentFirstRequests_RunHandlerOnce(t *testing.T) {
	t.Parallel()
	next := newBlockingHandler()
	h := newHarness(next)

	results := make(chan *httptest.ResponseRecorder, racingRequests)
	start := make(chan struct{})
	for range racingRequests {
		go func() {
			<-start
			results <- h.post(context.Background(), requestBody)
		}()
	}
	close(start)

	// One request holds the key and blocks in the handler; every other one
	// answers without waiting for it.
	receive(t, next.entered)
	for range racingRequests - 1 {
		requireProblem(t, receive(t, results), http.StatusConflict, inProgressTitle)
	}
	close(next.release)
	requireOriginal(t, receive(t, results))

	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1", n)
	}
	requireReplay(t, h.post(context.Background(), requestBody))
}

// requireNoReservation fails if a rejected request touched the store or ran
// the handler.
func requireNoReservation(t *testing.T, h *harness, next *countingHandler) {
	t.Helper()
	if n := h.store.reservations(); n != 0 {
		t.Fatalf("reservations = %d, want 0: the request was rejected before reserving", n)
	}
	if n := next.calls.Load(); n != 0 {
		t.Fatalf("handler calls = %d, want 0", n)
	}
}

func TestMiddleware_IdempotencyKeyLength_EnforcesContractBounds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		key       string
		wantTitle string // empty: the request is accepted
	}{
		{name: "missing", key: "", wantTitle: missingKeyTitle},
		{name: "one under the minimum", key: strings.Repeat("k", minKeyLength-1), wantTitle: invalidKeyTitle},
		{name: "minimum", key: strings.Repeat("k", minKeyLength)},
		{name: "maximum", key: strings.Repeat("k", maxKeyLength)},
		{name: "one over the maximum", key: strings.Repeat("k", maxKeyLength+1), wantTitle: invalidKeyTitle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next := &countingHandler{status: http.StatusCreated}
			h := newHarness(next)
			body := &spyBody{}

			rec := h.postWithKey(context.Background(), tc.key, body)

			if tc.wantTitle == "" {
				requireOriginal(t, rec)
				if n := h.store.reservations(); n != 1 {
					t.Fatalf("reservations = %d, want 1", n)
				}
				return
			}
			requireProblem(t, rec, http.StatusBadRequest, tc.wantTitle)
			if body.read.Load() {
				t.Fatal("body was read before the key was validated")
			}
			requireNoReservation(t, h, next)
		})
	}
}

func TestMiddleware_RequestBodyAtLimit_IsAcceptedAndReachesHandler(t *testing.T) {
	t.Parallel()
	var received int
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("handler read body: %v", err)
		}
		received = len(body)
		writeResponse(w, http.StatusCreated)
	})
	h := newHarness(next)

	requireOriginal(t, h.post(context.Background(), strings.Repeat("a", maxRequestBodyBytes)))

	if received != maxRequestBodyBytes {
		t.Fatalf("handler received %d bytes, want %d", received, maxRequestBodyBytes)
	}
	if n := h.store.reservations(); n != 1 {
		t.Fatalf("reservations = %d, want 1", n)
	}
}

func TestMiddleware_RequestBodyOverLimit_Returns413WithoutReserving(t *testing.T) {
	t.Parallel()
	next := &countingHandler{status: http.StatusCreated}
	h := newHarness(next)

	rec := h.post(context.Background(), strings.Repeat("a", maxRequestBodyBytes+1))

	requireProblem(t, rec, http.StatusRequestEntityTooLarge, requestTooLargeTitle)
	if strings.Contains(rec.Body.String(), "http:") {
		t.Fatalf("answer echoes the reader error: %s", rec.Body.String())
	}
	requireNoReservation(t, h, next)

	// The key was never reserved: the same key with a valid body runs.
	requireOriginal(t, h.post(context.Background(), requestBody))
	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1", n)
	}
}

func TestMiddleware_UnreadableBody_Returns400WithFixedDetailAndWithoutReserving(t *testing.T) {
	t.Parallel()
	next := &countingHandler{status: http.StatusCreated}
	h := newHarness(next)

	rec := h.postWithKey(context.Background(), testKey, failingBody{err: errBodyRead})

	requireProblem(t, rec, http.StatusBadRequest, invalidBodyTitle)
	if strings.Contains(rec.Body.String(), errBodyRead.Error()) {
		t.Fatalf("answer echoes the reader error: %s", rec.Body.String())
	}
	requireNoReservation(t, h, next)
}

func TestMiddleware_ResponseAtLimit_IsStoredAndReplayed(t *testing.T) {
	t.Parallel()
	next := &sizedHandler{size: maxResponseBodyBytes}
	h := newHarness(next)

	first := h.post(context.Background(), requestBody)
	if first.Code != http.StatusCreated || first.Body.Len() != maxResponseBodyBytes {
		t.Fatalf("response = %d with %d bytes, want 201 with %d", first.Code, first.Body.Len(), maxResponseBodyBytes)
	}
	stored, ok := h.store.record(h.merchant)
	if !ok || stored.InProgress || len(stored.ResponseBody) != maxResponseBodyBytes {
		t.Fatalf("stored record = in progress %v, %d bytes (found %v), want the completed response", stored.InProgress, len(stored.ResponseBody), ok)
	}

	replay := h.post(context.Background(), requestBody)
	if replay.Code != http.StatusCreated || replay.Header().Get(replayHeader) != "true" || replay.Body.Len() != maxResponseBodyBytes {
		t.Fatalf("replay = %d replay=%q with %d bytes", replay.Code, replay.Header().Get(replayHeader), replay.Body.Len())
	}
	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1", n)
	}
}

func TestMiddleware_ResponseOverLimit_KeepsKeyReservedAndReturns500(t *testing.T) {
	t.Parallel()
	next := &sizedHandler{size: maxResponseBodyBytes + 1}
	h := newHarness(next)

	requireProblem(t, h.post(context.Background(), requestBody), http.StatusInternalServerError, internalTitle)
	stored, ok := h.store.record(h.merchant)
	if !ok || !stored.InProgress || len(stored.ResponseBody) != 0 {
		t.Fatalf("stored record = in progress %v, %d bytes (found %v), want the key still reserved and no response stored", stored.InProgress, len(stored.ResponseBody), ok)
	}

	// The handler already ran, so a retry must not run it again.
	requireProblem(t, h.post(context.Background(), requestBody), http.StatusConflict, inProgressTitle)
	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1", n)
	}
}

// ---------- lease takeover ----------

// previousHolderBody is what the first call of a gatedHandler answers, so its
// response is told apart from the new holder's handlerBody.
const previousHolderBody = `{"id":"pi_previous_holder"}`

// gatedCalls is how many calls a gatedHandler can hold: the previous holder
// and the request that takes its lease over.
const gatedCalls = 2

// gatedHandler holds each call until its own gate opens. Call n (from 1)
// signals n on entered, waits on gates[n-1], then answers statuses[n-1]: the
// first call with previousHolderBody, later ones with handlerBody.
type gatedHandler struct {
	entered  chan int32
	gates    [gatedCalls]chan struct{}
	statuses [gatedCalls]int
	calls    atomic.Int32
}

func newGatedHandler(statuses [gatedCalls]int) *gatedHandler {
	h := &gatedHandler{entered: make(chan int32, gatedCalls), statuses: statuses}
	for i := range h.gates {
		h.gates[i] = make(chan struct{})
	}
	return h
}

func (h *gatedHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	n := h.calls.Add(1)
	if n > gatedCalls {
		panic("gatedHandler called more often than it has gates")
	}
	h.entered <- n
	<-h.gates[n-1]
	body := handlerBody
	if n == 1 {
		body = previousHolderBody
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(h.statuses[n-1])
	_, _ = io.WriteString(w, body)
}

// startGated sends requestBody and returns once its handler call n runs.
// The returned channel yields the response after gates[n-1] opens.
func startGated(t *testing.T, h *harness, next *gatedHandler, wantCall int32) <-chan *httptest.ResponseRecorder {
	t.Helper()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.post(context.Background(), requestBody) }()
	if n := receive(t, next.entered); n != wantCall {
		t.Fatalf("handler call = %d, want %d", n, wantCall)
	}
	return done
}

func TestMiddleware_ActiveReservation_IsNotTakenOverBeforeLeaseTTL(t *testing.T) {
	t.Parallel()
	next := newBlockingHandler()
	h := newHarness(next)

	finish := startInFlight(t, h, next)
	h.store.clock.advance(idempotency.LeaseTTL - time.Nanosecond)
	requireProblem(t, h.post(context.Background(), requestBody), http.StatusConflict, inProgressTitle)

	requireOriginal(t, finish())
	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1", n)
	}
}

func TestMiddleware_StaleReservationWithOtherBody_Returns409Conflict(t *testing.T) {
	t.Parallel()
	next := newBlockingHandler()
	h := newHarness(next)

	finish := startInFlight(t, h, next)
	h.store.clock.advance(idempotency.LeaseTTL)
	requireProblem(t, h.post(context.Background(), otherBody), http.StatusConflict, conflictTitle)

	requireOriginal(t, finish())
	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1", n)
	}
}

// TestMiddleware_StaleReservation_IsTakenOverAndFencesPreviousHolder parks a
// previous holder in its handler past LeaseTTL, lets a retry take the lease
// over and park too, then lets the previous holder settle first. Whether it
// succeeded (Complete) or failed (Release), it must leave the new holder's
// reservation alone, and the new holder's response is the one stored.
func TestMiddleware_StaleReservation_IsTakenOverAndFencesPreviousHolder(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		previousStatus int
	}{
		{name: "previous holder succeeds: its Complete is fenced", previousStatus: http.StatusCreated},
		{name: "previous holder fails: its Release is fenced", previousStatus: http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next := newGatedHandler([gatedCalls]int{tc.previousStatus, http.StatusCreated})
			h := newHarness(next)

			previous := startGated(t, h, next, 1)
			h.store.clock.advance(idempotency.LeaseTTL)
			current := startGated(t, h, next, 2)

			close(next.gates[0])
			if rec := receive(t, previous); rec.Code != tc.previousStatus || rec.Body.String() != previousHolderBody {
				t.Fatalf("previous holder = %d %q, want its own %d %q", rec.Code, rec.Body.String(), tc.previousStatus, previousHolderBody)
			}
			if rec, ok := h.store.record(h.merchant); !ok || !rec.InProgress || rec.ResponseStatus != 0 {
				t.Fatalf("record after the previous holder settled = %+v (found %v), want the new holder's reservation", rec, ok)
			}
			requireProblem(t, h.post(context.Background(), requestBody), http.StatusConflict, inProgressTitle)

			close(next.gates[1])
			requireOriginal(t, receive(t, current))
			requireReplay(t, h.post(context.Background(), requestBody))
			if n := next.calls.Load(); n != gatedCalls {
				t.Fatalf("handler calls = %d, want %d", n, gatedCalls)
			}
		})
	}
}

func TestMiddleware_CompletedRecord_IsNeverTakenOver(t *testing.T) {
	t.Parallel()
	next := &countingHandler{status: http.StatusCreated}
	h := newHarness(next)

	requireOriginal(t, h.post(context.Background(), requestBody))
	h.store.clock.advance(2 * idempotency.LeaseTTL)
	requireReplay(t, h.post(context.Background(), requestBody))
	if n := next.calls.Load(); n != 1 {
		t.Fatalf("handler calls = %d, want 1", n)
	}
}

// TestMiddleware_CompleteFails_RetryAfterLeaseTTL_RunsHandlerAgain pins the
// trade-off of the lease: a reservation whose Complete failed blocks retries
// only until LeaseTTL, after which a retry runs the handler again.
func TestMiddleware_CompleteFails_RetryAfterLeaseTTL_RunsHandlerAgain(t *testing.T) {
	t.Parallel()
	next := &countingHandler{status: http.StatusCreated}
	h := newHarness(next)
	h.store.completeErr = errStoreDown

	requireOriginal(t, h.post(context.Background(), requestBody))
	h.store.mu.Lock()
	h.store.completeErr = nil
	h.store.mu.Unlock()
	h.store.clock.advance(idempotency.LeaseTTL)

	requireOriginal(t, h.post(context.Background(), requestBody))
	requireReplay(t, h.post(context.Background(), requestBody))
	if n := next.calls.Load(); n != 2 {
		t.Fatalf("handler calls = %d, want 2", n)
	}
}
