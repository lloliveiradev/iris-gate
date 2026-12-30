package acquirer_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/payments/application"
	"github.com/iris-gate/iris-gate/libs/payments/domain"
	"github.com/iris-gate/iris-gate/libs/payments/infra/acquirer"
	"github.com/iris-gate/iris-gate/libs/payments/testfixtures"
)

// refBeforeRestart is an authorization no adapter under test has ever seen.
const refBeforeRestart = "ref-authorized-before-a-restart"

const testCurrency = "BRL"

// adapters are the implementations that must honor the same port contract.
var adapters = map[string]func(t *testing.T) application.Acquirer{
	"fake": func(*testing.T) application.Acquirer { return acquirer.NewFake() },
	"http": func(t *testing.T) application.Acquirer {
		return acquirer.NewHTTP(newProcessor(t).URL, testfixtures.AcquirerBearer)
	},
}

// moneyOperations are the operations sent under an idempotency key.
var moneyOperations = map[string]func(acq application.Acquirer, key string) (application.AcquirerResult, error){
	"authorize": func(acq application.Acquirer, key string) (application.AcquirerResult, error) {
		in := authorizeInput(100, testfixtures.TokenApproved)
		in.IdempotencyKey = key
		return acq.Authorize(context.Background(), in)
	},
	"capture": func(acq application.Acquirer, key string) (application.AcquirerResult, error) {
		return acq.Capture(context.Background(), application.CaptureInput{
			AcquirerRef: refBeforeRestart, AmountCents: 100, Currency: testCurrency, IdempotencyKey: key,
		})
	},
	"void": func(acq application.Acquirer, key string) (application.AcquirerResult, error) {
		return acq.Void(context.Background(), application.VoidInput{AcquirerRef: refBeforeRestart, IdempotencyKey: key})
	},
	"refund": func(acq application.Acquirer, key string) (application.AcquirerResult, error) {
		return acq.Refund(context.Background(), application.RefundInput{
			AcquirerRef: refBeforeRestart, AmountCents: 100, Currency: testCurrency, IdempotencyKey: key,
		})
	},
}

// authorizeInput is a valid authorization under a new idempotency key.
func authorizeInput(amountCents int64, cardToken string) application.AuthorizeInput {
	return application.AuthorizeInput{
		IntentID:       uuid.New(),
		AmountCents:    amountCents,
		Currency:       testCurrency,
		CardToken:      cardToken,
		IdempotencyKey: uuid.NewString(),
	}
}

func eachAdapter(t *testing.T, run func(t *testing.T, acq application.Acquirer)) {
	t.Helper()
	for name, build := range adapters {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, build(t))
		})
	}
}

// ACQ1: a repeated key returns the first result, a new key a new one. The
// operations on an existing authorization use a ref the adapter never issued,
// so this also covers a restart between authorize and capture.
func TestContract_SameKeySameResult(t *testing.T) {
	t.Parallel()
	eachAdapter(t, func(t *testing.T, acq application.Acquirer) {
		for name, call := range moneyOperations {
			key := uuid.NewString()
			first, err := call(acq, key)
			if err != nil || !first.Approved || first.AcquirerRef == "" || first.DeclineCode != "" {
				t.Fatalf("%s = (%+v, %v), want approved with a ref", name, first, err)
			}
			if again, err := call(acq, key); err != nil || again != first {
				t.Errorf("%s replay = (%+v, %v), want %+v", name, again, err, first)
			}
			if other, err := call(acq, uuid.NewString()); err != nil || other.AcquirerRef == first.AcquirerRef {
				t.Errorf("%s with another key = (%+v, %v), want a new ref", name, other, err)
			}
		}
	})
}

// ACQ1: the key decides, not the payload that comes with a replay.
func TestContract_AuthorizeReplayKeepsFirstDecision(t *testing.T) {
	t.Parallel()
	eachAdapter(t, func(t *testing.T, acq application.Acquirer) {
		attemptID := uuid.New()
		in := authorizeInput(100, testfixtures.TokenApproved)
		in.IdempotencyKey = attemptID.String()
		first, err := acq.Authorize(context.Background(), in)
		if err != nil {
			t.Fatalf("authorize: %v", err)
		}
		in.CardToken = testfixtures.TokenDeclined
		if again, err := acq.Authorize(context.Background(), in); err != nil || again != first {
			t.Errorf("replay = (%+v, %v), want %+v", again, err, first)
		}
		found, err := acq.Lookup(context.Background(), application.LookupInput{
			AttemptID: attemptID, Kind: domain.AttemptAuthorize, CardToken: testfixtures.TokenApproved,
		})
		if err != nil || !found.Found || found.Result != first {
			t.Errorf("lookup after replay = (%+v, %v), want %+v", found, err, first)
		}
	})
}

// ACQ2: what each magic token answers, and what a later lookup reports.
func TestContract_MagicTokens(t *testing.T) {
	t.Parallel()
	cases := []struct {
		token        string
		wantErr      error
		wantDecline  application.DeclineCode
		wantApproved bool // as the lookup reports it
	}{
		{token: testfixtures.TokenApproved, wantApproved: true},
		{token: testfixtures.TokenDeclined, wantDecline: application.DeclineCardDeclined},
		{token: testfixtures.TokenInsufficientFunds, wantDecline: application.DeclineInsufficientFunds},
		{token: testfixtures.TokenTimeout, wantErr: application.ErrAcquirerOutcomeUnknown, wantApproved: true},
	}
	eachAdapter(t, func(t *testing.T, acq application.Acquirer) {
		for _, tc := range cases {
			attemptID := uuid.New()
			in := authorizeInput(100, tc.token)
			in.IdempotencyKey = attemptID.String()

			result, err := acq.Authorize(context.Background(), in)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("%s: err = %v, want %v", tc.token, err, tc.wantErr)
			}
			if tc.wantErr == nil && (result.Approved != tc.wantApproved || result.DeclineCode != tc.wantDecline) {
				t.Errorf("%s: result = %+v, want approved=%t code=%q", tc.token, result, tc.wantApproved, tc.wantDecline)
			}

			found, err := acq.Lookup(context.Background(), application.LookupInput{
				AttemptID: attemptID, Kind: domain.AttemptAuthorize, CardToken: tc.token,
			})
			if err != nil || !found.Found {
				t.Fatalf("%s: lookup = (%+v, %v), want found", tc.token, found, err)
			}
			if found.Result.Approved != tc.wantApproved || found.Result.DeclineCode != tc.wantDecline {
				t.Errorf("%s: lookup = %+v, want approved=%t code=%q", tc.token, found.Result, tc.wantApproved, tc.wantDecline)
			}
			if tc.wantErr == nil && found.Result != result {
				t.Errorf("%s: lookup = %+v, want the authorize result %+v", tc.token, found.Result, result)
			}
		}
	})
}

// Nothing is sent without a key, so the operation was surely not processed.
func TestContract_RequiresIdempotencyKey(t *testing.T) {
	t.Parallel()
	eachAdapter(t, func(t *testing.T, acq application.Acquirer) {
		for name, call := range moneyOperations {
			_, err := call(acq, "")
			assertKeyRequired(t, name, err)
		}
		_, err := acq.Lookup(context.Background(), application.LookupInput{Kind: domain.AttemptAuthorize})
		assertKeyRequired(t, "lookup", err)
	})
}

// A lookup with an empty or unknown kind is refused before doing anything.
func TestContract_LookupRequiresValidKind(t *testing.T) {
	t.Parallel()
	cases := map[string]domain.AttemptKind{
		"empty":   "",
		"unknown": domain.AttemptKind("lookup"),
	}
	eachAdapter(t, func(t *testing.T, acq application.Acquirer) {
		for name, kind := range cases {
			_, err := acq.Lookup(context.Background(), application.LookupInput{
				AttemptID: uuid.New(), Kind: kind, CardToken: testfixtures.TokenApproved,
			})
			assertInvalidKind(t, name, err)
		}
	})
}

func assertKeyRequired(t *testing.T, operation string, err error) {
	t.Helper()
	if !errors.Is(err, acquirer.ErrIdempotencyKeyRequired) || !errors.Is(err, application.ErrAcquirerUnavailable) {
		t.Errorf("%s: err = %v, want ErrIdempotencyKeyRequired as ErrAcquirerUnavailable", operation, err)
	}
}

func assertInvalidKind(t *testing.T, name string, err error) {
	t.Helper()
	if !errors.Is(err, acquirer.ErrInvalidAttemptKind) || !errors.Is(err, application.ErrAcquirerUnavailable) {
		t.Errorf("%s: err = %v, want ErrInvalidAttemptKind as ErrAcquirerUnavailable", name, err)
	}
	if errors.Is(err, application.ErrAcquirerOutcomeUnknown) {
		t.Errorf("%s: err = %v, must not wrap ErrAcquirerOutcomeUnknown", name, err)
	}
}

// ---------- a processor that speaks the HTTP contract ----------

// processor answers the HTTP contract with the decisions of a Fake. Unlike the
// Fake it remembers the card of each attempt, as a real processor does: the
// adapter never sends the card token on a lookup.
type processor struct {
	fake *acquirer.Fake

	mu         sync.Mutex
	cardTokens map[string]string
}

type processorRequest struct {
	AcquirerRef string             `json:"acquirer_ref"`
	AmountCents int64              `json:"amount_cents"`
	Currency    string             `json:"currency"`
	CardToken   string             `json:"card_token"`
	AttemptID   uuid.UUID          `json:"attempt_id"`
	Kind        domain.AttemptKind `json:"kind"`
}

func newProcessor(t *testing.T) *httptest.Server {
	t.Helper()
	p := &processor{fake: acquirer.NewFake(), cardTokens: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /authorize", p.handle(func(ctx context.Context, key string, in processorRequest) (application.AcquirerResult, error) {
		if key != "" {
			p.mu.Lock()
			if _, exists := p.cardTokens[key]; !exists {
				p.cardTokens[key] = in.CardToken
			}
			p.mu.Unlock()
		}
		return p.fake.Authorize(ctx, application.AuthorizeInput{AmountCents: in.AmountCents, Currency: in.Currency, CardToken: in.CardToken, IdempotencyKey: key})
	}))
	mux.HandleFunc("POST /capture", p.handle(func(ctx context.Context, key string, in processorRequest) (application.AcquirerResult, error) {
		return p.fake.Capture(ctx, application.CaptureInput{AcquirerRef: in.AcquirerRef, AmountCents: in.AmountCents, Currency: in.Currency, IdempotencyKey: key})
	}))
	mux.HandleFunc("POST /void", p.handle(func(ctx context.Context, key string, in processorRequest) (application.AcquirerResult, error) {
		return p.fake.Void(ctx, application.VoidInput{AcquirerRef: in.AcquirerRef, IdempotencyKey: key})
	}))
	mux.HandleFunc("POST /refund", p.handle(func(ctx context.Context, key string, in processorRequest) (application.AcquirerResult, error) {
		return p.fake.Refund(ctx, application.RefundInput{AcquirerRef: in.AcquirerRef, AmountCents: in.AmountCents, Currency: in.Currency, IdempotencyKey: key})
	}))
	mux.HandleFunc("POST /lookup", p.handle(func(ctx context.Context, _ string, in processorRequest) (application.AcquirerResult, error) {
		p.mu.Lock()
		cardToken := p.cardTokens[in.AttemptID.String()]
		p.mu.Unlock()
		out, err := p.fake.Lookup(ctx, application.LookupInput{AttemptID: in.AttemptID, Kind: in.Kind, CardToken: cardToken})
		return out.Result, err
	}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func (p *processor) handle(decide func(ctx context.Context, key string, in processorRequest) (application.AcquirerResult, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testfixtures.AcquirerBearer {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var in processorRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		out, err := decide(r.Context(), r.Header.Get(acquirer.IdempotencyKeyHeader), in)
		if err != nil {
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"found": true, "acquirer_ref": out.AcquirerRef, "approved": out.Approved, "reason": out.DeclineCode,
		})
	}
}
