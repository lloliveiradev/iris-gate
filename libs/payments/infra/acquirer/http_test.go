package acquirer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/payments/application"
	"github.com/iris-gate/iris-gate/libs/payments/domain"
	"github.com/iris-gate/iris-gate/libs/payments/infra/acquirer"
	"github.com/iris-gate/iris-gate/libs/payments/testfixtures"
)

// processorSecret marks text that only the processor's answer contains.
const processorSecret = "processor-internal-detail"

var operationCalls = map[string]func(ctx context.Context, acq application.Acquirer) error{
	"authorize": func(ctx context.Context, acq application.Acquirer) error {
		_, err := acq.Authorize(ctx, authorizeInput(100, testfixtures.TokenApproved))
		return err
	},
	"capture": func(ctx context.Context, acq application.Acquirer) error {
		_, err := acq.Capture(ctx, application.CaptureInput{
			AcquirerRef: refBeforeRestart, AmountCents: 100, Currency: testCurrency, IdempotencyKey: uuid.NewString(),
		})
		return err
	},
	"void": func(ctx context.Context, acq application.Acquirer) error {
		_, err := acq.Void(ctx, application.VoidInput{AcquirerRef: refBeforeRestart, IdempotencyKey: uuid.NewString()})
		return err
	},
	"refund": func(ctx context.Context, acq application.Acquirer) error {
		_, err := acq.Refund(ctx, application.RefundInput{
			AcquirerRef: refBeforeRestart, AmountCents: 100, Currency: testCurrency, IdempotencyKey: uuid.NewString(),
		})
		return err
	},
	"lookup": func(ctx context.Context, acq application.Acquirer) error {
		_, err := acq.Lookup(ctx, application.LookupInput{
			AttemptID: uuid.New(), Kind: domain.AttemptAuthorize, CardToken: testfixtures.TokenApproved,
		})
		return err
	},
}

// everyOperation runs each of the five operations once, for its error.
func everyOperation(acq application.Acquirer) map[string]error {
	return everyOperationWithContext(context.Background(), acq)
}

func everyOperationWithContext(ctx context.Context, acq application.Acquirer) map[string]error {
	errs := make(map[string]error, len(operationCalls))
	for name, call := range operationCalls {
		errs[name] = call(ctx, acq)
	}
	return errs
}

func newServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

// dropConnection reads the request, then writes raw to the socket and closes it.
func dropConnection(t *testing.T, w http.ResponseWriter, r *http.Request, raw string) {
	t.Helper()
	_, _ = io.Copy(io.Discard, r.Body)
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Errorf("hijack: %v", err)
		return
	}
	_, _ = io.WriteString(conn, raw)
	_ = conn.Close()
}

// The request each operation sends: path, headers and body.
func TestHTTPAcquirer_Requests(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	key := uuid.New()
	intentID := uuid.New()
	cases := map[string]struct {
		call     func(acq application.Acquirer) error
		wantKey  string
		wantBody map[string]any
	}{
		"/authorize": {
			call: func(acq application.Acquirer) error {
				_, err := acq.Authorize(ctx, application.AuthorizeInput{
					IntentID: intentID, AmountCents: 1234, Currency: testCurrency,
					CardToken: testfixtures.TokenApproved, IdempotencyKey: key.String(),
				})
				return err
			},
			wantKey: key.String(),
			wantBody: map[string]any{
				"intent_id": intentID.String(), "amount_cents": 1234.0, "currency": testCurrency, "card_token": testfixtures.TokenApproved,
			},
		},
		"/capture": {
			call: func(acq application.Acquirer) error {
				_, err := acq.Capture(ctx, application.CaptureInput{AcquirerRef: "acq-1", AmountCents: 1234, Currency: testCurrency, IdempotencyKey: key.String()})
				return err
			},
			wantKey:  key.String(),
			wantBody: map[string]any{"acquirer_ref": "acq-1", "amount_cents": 1234.0, "currency": testCurrency},
		},
		"/void": {
			call: func(acq application.Acquirer) error {
				_, err := acq.Void(ctx, application.VoidInput{AcquirerRef: "acq-1", IdempotencyKey: key.String()})
				return err
			},
			wantKey:  key.String(),
			wantBody: map[string]any{"acquirer_ref": "acq-1"},
		},
		"/refund": {
			call: func(acq application.Acquirer) error {
				_, err := acq.Refund(ctx, application.RefundInput{AcquirerRef: "acq-1", AmountCents: 34, Currency: testCurrency, IdempotencyKey: key.String()})
				return err
			},
			wantKey:  key.String(),
			wantBody: map[string]any{"acquirer_ref": "acq-1", "amount_cents": 34.0, "currency": testCurrency},
		},
		// A lookup is a read: no key, and the card token stays home.
		"/lookup": {
			call: func(acq application.Acquirer) error {
				_, err := acq.Lookup(ctx, application.LookupInput{AttemptID: key, Kind: domain.AttemptCapture, CardToken: testfixtures.TokenApproved})
				return err
			},
			wantBody: map[string]any{"attempt_id": key.String(), "kind": "capture"},
		},
	}
	for path, tc := range cases {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != path {
					t.Errorf("request = %s %s, want POST %s", r.Method, r.URL.Path, path)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer "+testfixtures.AcquirerBearer {
					t.Errorf("authorization = %q", got)
				}
				if got := r.Header.Get(acquirer.IdempotencyKeyHeader); got != tc.wantKey {
					t.Errorf("idempotency key = %q, want %q", got, tc.wantKey)
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode: %v", err)
				}
				if fmt.Sprint(body) != fmt.Sprint(tc.wantBody) {
					t.Errorf("body = %v, want %v", body, tc.wantBody)
				}
				_, _ = io.WriteString(w, `{"found":true,"acquirer_ref":"acq-2","approved":true}`)
			})
			if err := tc.call(acquirer.NewHTTP(srv.URL, testfixtures.AcquirerBearer)); err != nil {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// The processor's reason is free text: only a known code comes out of it.
func TestHTTPAcquirer_DeclineReasonBecomesCode(t *testing.T) {
	t.Parallel()
	cases := map[string]application.DeclineCode{
		"insufficient_funds":                     application.DeclineInsufficientFunds,
		"card_declined":                          application.DeclineCardDeclined,
		"":                                       application.DeclineCardDeclined,
		"refused: " + testfixtures.TokenApproved: application.DeclineCardDeclined,
	}
	for reason, want := range cases {
		srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"approved": false, "reason": reason})
		})
		got, err := acquirer.NewHTTP(srv.URL, "").Authorize(context.Background(), authorizeInput(100, testfixtures.TokenApproved))
		if err != nil || got.Approved || got.DeclineCode != want {
			t.Errorf("reason %q = (%+v, %v), want a decline with %q", reason, got, err, want)
		}
	}
}

func TestHTTPAcquirer_LookupWithoutRecord(t *testing.T) {
	t.Parallel()
	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"found":false}`) })
	got, err := acquirer.NewHTTP(srv.URL, "").Lookup(context.Background(), application.LookupInput{AttemptID: uuid.New(), Kind: domain.AttemptAuthorize})
	if err != nil || got != (application.LookupResult{}) {
		t.Errorf("lookup = (%+v, %v), want not found", got, err)
	}
}

// ACQ3: the mapping of each status, for every operation.
func TestHTTPAcquirer_StatusMapping(t *testing.T) {
	t.Parallel()
	cases := map[int]error{
		http.StatusFound:               application.ErrAcquirerOutcomeUnknown,
		http.StatusBadRequest:          application.ErrAcquirerUnavailable,
		http.StatusUnauthorized:        application.ErrAcquirerUnavailable,
		http.StatusNotFound:            application.ErrAcquirerUnavailable,
		http.StatusRequestTimeout:      application.ErrAcquirerOutcomeUnknown,
		http.StatusConflict:            application.ErrAcquirerOutcomeUnknown,
		http.StatusUnprocessableEntity: application.ErrAcquirerUnavailable,
		http.StatusTooManyRequests:     application.ErrAcquirerOutcomeUnknown,
		499:                            application.ErrAcquirerUnavailable,
		http.StatusInternalServerError: application.ErrAcquirerOutcomeUnknown,
		http.StatusServiceUnavailable:  application.ErrAcquirerOutcomeUnknown,
	}
	for status, want := range cases {
		srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		for operation, err := range everyOperation(acquirer.NewHTTP(srv.URL, "")) {
			assertOutcome(t, fmt.Sprintf("%d %s", status, operation), err, want)
			var httpErr *acquirer.ErrAcquirerHTTP
			if !errors.As(err, &httpErr) || httpErr.Status != status {
				t.Errorf("%d %s: err = %v, want ErrAcquirerHTTP with the status", status, operation, err)
			}
		}
	}
}

// assertOutcome checks that err is want and not the opposite sentinel.
func assertOutcome(t *testing.T, name string, err, want error) {
	t.Helper()
	for _, sentinel := range []error{application.ErrAcquirerUnavailable, application.ErrAcquirerOutcomeUnknown} {
		if errors.Is(err, sentinel) != (sentinel == want) {
			t.Errorf("%s: err = %v, want only %q", name, err, want)
		}
	}
}

// ACQ3: failures of the connection.
func TestHTTPAcquirer_ConnectionFailures(t *testing.T) {
	t.Parallel()

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		for operation, err := range everyOperation(acquirer.NewHTTP(srv.URL, "")) {
			assertOutcome(t, operation, err, application.ErrAcquirerUnavailable)
		}
	})

	t.Run("lost after sending", func(t *testing.T) {
		t.Parallel()
		srv := newServer(t, func(w http.ResponseWriter, r *http.Request) { dropConnection(t, w, r, "") })
		for operation, err := range everyOperation(acquirer.NewHTTP(srv.URL, "")) {
			assertOutcome(t, operation, err, application.ErrAcquirerOutcomeUnknown)
		}
	})

	t.Run("no answer in time", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		srv := newServer(t, func(http.ResponseWriter, *http.Request) { <-release })
		t.Cleanup(func() { close(release) })
		acq := acquirer.NewHTTP(srv.URL, "")
		acq.Client.Timeout = 20 * time.Millisecond
		for operation, err := range everyOperation(acq) {
			assertOutcome(t, operation, err, application.ErrAcquirerOutcomeUnknown)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: err = %v, want it to say deadline exceeded", operation, err)
			}
		}
	})
}

// net/http resends a request that carries an Idempotency-Key when a reused
// connection dies. If the processor got the first send and then went down, the
// resend is refused, but the operation may have been processed.
func TestHTTPAcquirer_RefusedOnResend_IsUnknown(t *testing.T) {
	t.Parallel()
	var srv *httptest.Server
	var requests atomic.Int32
	srv = newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			_, _ = io.WriteString(w, `{"acquirer_ref":"acq-1","approved":true}`)
			return
		}
		_ = srv.Listener.Close()
		dropConnection(t, w, r, "")
	})
	acq := acquirer.NewHTTP(srv.URL, "")

	if _, err := moneyOperations["capture"](acq, uuid.NewString()); err != nil {
		t.Fatalf("first call: %v", err)
	}
	_, err := moneyOperations["capture"](acq, uuid.NewString())
	assertOutcome(t, "resend", err, application.ErrAcquirerOutcomeUnknown)
}

// ACQ3: a 2xx that does not state a decision decides nothing. Reading it as a
// decline would let the caller try again under a new key.
func TestHTTPAcquirer_UnusableAnswer_IsUnknown(t *testing.T) {
	t.Parallel()
	answers := map[string]string{
		"empty body":           ``,
		"not json":             `<html>`,
		"no decision":          `{"found":true,"acquirer_ref":"acq-1"}`,
		"approved without ref": `{"found":true,"approved":true}`,
	}
	for name, answer := range answers {
		srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) })
		for operation, err := range everyOperation(acquirer.NewHTTP(srv.URL, "")) {
			assertOutcome(t, name+" "+operation, err, application.ErrAcquirerOutcomeUnknown)
		}
	}

	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })
	_, err := acquirer.NewHTTP(srv.URL, "").Lookup(context.Background(), application.LookupInput{AttemptID: uuid.New(), Kind: domain.AttemptVoid})
	assertOutcome(t, "lookup without found", err, application.ErrAcquirerOutcomeUnknown)
}

// ACQ4: a processor that echoes everything it received leaks nothing through
// the error, which the HTTP layer logs.
func TestHTTPAcquirer_ErrorsCarryNoSecrets(t *testing.T) {
	t.Parallel()
	echo := func(r *http.Request) string {
		body, _ := io.ReadAll(r.Body)
		return processorSecret + " " + r.Header.Get("Authorization") + " " + string(body)
	}
	answers := map[string]http.HandlerFunc{
		"4xx":            func(w http.ResponseWriter, r *http.Request) { http.Error(w, echo(r), http.StatusBadRequest) },
		"5xx":            func(w http.ResponseWriter, r *http.Request) { http.Error(w, echo(r), http.StatusBadGateway) },
		"malformed json": func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, echo(r)) },
		"wrong json type": func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"approved": echo(r)})
		},
		// Without spaces, net/http quotes the whole line in its error.
		"malformed http": func(w http.ResponseWriter, r *http.Request) {
			dropConnection(t, w, r, strings.ReplaceAll(echo(r), " ", "_")+"\r\n\r\n")
		},
	}
	for name, handler := range answers {
		srv := newServer(t, handler)
		for operation, err := range everyOperation(acquirer.NewHTTP(srv.URL, testfixtures.AcquirerBearer)) {
			if err == nil {
				t.Errorf("%s %s: no error", name, operation)
				continue
			}
			text := fmt.Sprintf("%v %+v %#v", err, err, err)
			for _, secret := range []string{processorSecret, testfixtures.AcquirerBearer, testfixtures.TokenApproved} {
				if strings.Contains(text, secret) {
					t.Errorf("%s %s: error contains %q: %s", name, operation, secret, text)
				}
			}
		}
	}
}

func TestHTTPAcquirer_InvalidBaseURL_HidesIt(t *testing.T) {
	t.Parallel()
	for operation, err := range everyOperation(acquirer.NewHTTP("http://user:"+processorSecret+"@bad host", "")) {
		assertOutcome(t, operation, err, application.ErrAcquirerUnavailable)
		if strings.Contains(fmt.Sprint(err), processorSecret) {
			t.Errorf("%s: error contains the URL password: %v", operation, err)
		}
	}
}

// A redirect would resend the card token to an address nobody configured.
func TestHTTPAcquirer_DoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	var reached atomic.Bool
	elsewhere := newServer(t, func(http.ResponseWriter, *http.Request) { reached.Store(true) })
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	})
	for operation, err := range everyOperation(acquirer.NewHTTP(srv.URL, "")) {
		assertOutcome(t, operation, err, application.ErrAcquirerOutcomeUnknown)
	}
	if reached.Load() {
		t.Error("the redirect was followed")
	}
}

func TestHTTPAcquirer_MissingIdempotencyKey_DoesNotCall(t *testing.T) {
	t.Parallel()
	var called atomic.Bool
	srv := newServer(t, func(http.ResponseWriter, *http.Request) { called.Store(true) })
	acq := acquirer.NewHTTP(srv.URL, "")
	for name, call := range moneyOperations {
		_, err := call(acq, "")
		assertKeyRequired(t, name, err)
	}
	_, err := acq.Lookup(context.Background(), application.LookupInput{Kind: domain.AttemptAuthorize})
	assertKeyRequired(t, "lookup", err)
	for _, kind := range []domain.AttemptKind{"", domain.AttemptKind("unknown")} {
		_, err := acq.Lookup(context.Background(), application.LookupInput{AttemptID: uuid.New(), Kind: kind})
		assertInvalidKind(t, fmt.Sprintf("lookup(%q)", kind), err)
	}
	if called.Load() {
		t.Error("backend called despite invalid input")
	}
}

func TestHTTPAcquirer_OversizedResponse_IsUnknown(t *testing.T) {
	t.Parallel()
	const maxResponseBytes = 64 << 10
	prefix := `{"found":true,"acquirer_ref":"acq-1","approved":true,"reason":"` + processorSecret
	suffix := `"}`

	oversized := prefix + strings.Repeat("a", maxResponseBytes+1-len(prefix)-len(suffix)) + suffix
	srv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, oversized) })
	for operation, err := range everyOperation(acquirer.NewHTTP(srv.URL, "")) {
		assertOutcome(t, operation, err, application.ErrAcquirerOutcomeUnknown)
		if strings.Contains(fmt.Sprintf("%v %+v %#v", err, err, err), processorSecret) {
			t.Errorf("%s: error leaked response body content: %v", operation, err)
		}
	}

	exact := prefix + strings.Repeat("a", maxResponseBytes-len(prefix)-len(suffix)) + suffix
	exactSrv := newServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, exact) })
	got, err := acquirer.NewHTTP(exactSrv.URL, "").Authorize(context.Background(), authorizeInput(100, testfixtures.TokenApproved))
	if err != nil || !got.Approved {
		t.Errorf("exact-limit body = (%+v, %v), want approved", got, err)
	}
}

func TestHTTPAcquirer_TrailingSlashInBaseURL(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		suffix     string
		wantPrefix string
	}{
		"single slash":     {suffix: "/", wantPrefix: ""},
		"multiple slashes": {suffix: "///", wantPrefix: ""},
		"prefix and slash": {suffix: "/v1/", wantPrefix: "/v1"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if strings.Contains(r.URL.Path, "//") {
					t.Errorf("path %q contains double slash", r.URL.Path)
				}
				if !strings.HasPrefix(r.URL.Path, tc.wantPrefix+"/") {
					t.Errorf("path = %q, want prefix %q", r.URL.Path, tc.wantPrefix+"/")
				}
				_, _ = io.WriteString(w, `{"found":true,"acquirer_ref":"acq-1","approved":true}`)
			})
			acq := acquirer.NewHTTP(srv.URL+tc.suffix, "")
			for op, err := range everyOperation(acq) {
				if err != nil {
					t.Errorf("%s: err = %v", op, err)
				}
			}
			if got := int(hits.Load()); got != len(operationCalls) {
				t.Errorf("hits = %d, want %d", got, len(operationCalls))
			}
		})
	}
}

// ACQ3: caller context cancellation is not connection refused or 4xx, so it is
// classified as ErrAcquirerOutcomeUnknown both before and during the request.
func TestHTTPAcquirer_ContextCancellation(t *testing.T) {
	t.Parallel()

	t.Run("before request", func(t *testing.T) {
		t.Parallel()
		var called atomic.Bool
		srv := newServer(t, func(http.ResponseWriter, *http.Request) { called.Store(true) })
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for operation, err := range everyOperationWithContext(ctx, acquirer.NewHTTP(srv.URL, "")) {
			assertOutcome(t, operation, err, application.ErrAcquirerOutcomeUnknown)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s: err = %v, want context.Canceled", operation, err)
			}
		}
		if called.Load() {
			t.Error("backend called with an already-canceled context")
		}
	})

	t.Run("during request", func(t *testing.T) {
		t.Parallel()
		for name, call := range operationCalls {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				started := make(chan struct{}, 1)
				release := make(chan struct{})
				srv := newServer(t, func(_ http.ResponseWriter, r *http.Request) {
					started <- struct{}{}
					select {
					case <-r.Context().Done():
					case <-release:
					}
				})
				t.Cleanup(func() { close(release) })

				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- call(ctx, acquirer.NewHTTP(srv.URL, "")) }()

				<-started
				cancel()
				err := <-done
				assertOutcome(t, name, err, application.ErrAcquirerOutcomeUnknown)
				if !errors.Is(err, context.Canceled) {
					t.Errorf("%s: err = %v, want context.Canceled", name, err)
				}
			})
		}
	})
}
