package acquirer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/payments/application"
	"github.com/iris-gate/iris-gate/libs/payments/domain"
)

// HTTPAcquirer is a generic HTTP adapter: it POSTs a JSON payload to a
// configurable endpoint and parses the response. It can point at the Stone
// sandbox (or Cielo, Adyen, etc.) once the fields are tuned for a real
// integration.
//
// Contract expected from the remote backend:
//
//	POST {BaseURL}/authorize  { "intent_id", "amount_cents", "currency", "card_token" }
//	POST {BaseURL}/capture    { "acquirer_ref", "amount_cents", "currency" }
//	POST {BaseURL}/void       { "acquirer_ref" }
//	POST {BaseURL}/refund     { "acquirer_ref", "amount_cents", "currency" }
//	Authorization: Bearer {Token}
//	Idempotency-Key: {IdempotencyKey}
//	Content-Type: application/json
//
//	→ 200 { "acquirer_ref": "...", "approved": true, "reason": "..." }
//
//	POST {BaseURL}/lookup     { "attempt_id", "kind" }
//
//	→ 200 { "found": true, "acquirer_ref": "...", "approved": true, "reason": "..." }
//
// attempt_id is the Idempotency-Key of the operation to look up, and "found":
// false means the backend never received it. The backend must answer a repeated
// Idempotency-Key with the first result.
//
// Connection refused and 4xx, except 408, 409 and 429, are
// application.ErrAcquirerUnavailable. Any other failure, including a 2xx that
// states no decision, is application.ErrAcquirerOutcomeUnknown. No error carries
// text from the backend, because errors are logged and a processor may echo card
// data.
type HTTPAcquirer struct {
	BaseURL string
	Token   string
	Client  *http.Client
}

// IdempotencyKeyHeader carries the operation's idempotency key to the backend.
const IdempotencyKeyHeader = "Idempotency-Key"

const (
	// defaultTimeout lets two calls in a row fit the 25 s operation budget of the
	// phase 11 plan (D4).
	defaultTimeout = 8 * time.Second
	// maxResponseBytes caps a 2xx response body, consistent with riskclient.
	maxResponseBytes = 64 << 10
)

// errInvalidBaseURL hides the URL, which may hold a password.
var errInvalidBaseURL = fmt.Errorf("%w: invalid base url", application.ErrAcquirerUnavailable)

// Failures of an answer. They replace the decoder's error, which quotes the body.
var (
	errMalformedAnswer = errors.New("malformed answer")
	errAnswerTooLarge  = errors.New("answer too large")
	errNoDecision      = errors.New("answer without a decision")
	errNoRef           = errors.New("approval without an acquirer ref")
)

// NewHTTP returns an HTTPAcquirer for baseURL with a bearer token (optional).
// It does not follow redirects, which would resend the card token elsewhere.
func NewHTTP(baseURL, token string) *HTTPAcquirer {
	return &HTTPAcquirer{
		BaseURL: baseURL,
		Token:   token,
		Client: &http.Client{
			Timeout:       defaultTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

type httpAuthorizeReq struct {
	IntentID    string `json:"intent_id"`
	AmountCents int64  `json:"amount_cents"`
	Currency    string `json:"currency"`
	CardToken   string `json:"card_token"`
}

// httpMoneyReq is the body of a capture and of a refund.
type httpMoneyReq struct {
	AcquirerRef string `json:"acquirer_ref"`
	AmountCents int64  `json:"amount_cents"`
	Currency    string `json:"currency"`
}

type httpVoidReq struct {
	AcquirerRef string `json:"acquirer_ref"`
}

type httpLookupReq struct {
	AttemptID uuid.UUID          `json:"attempt_id"`
	Kind      domain.AttemptKind `json:"kind"`
}

// httpAnswer is the body of every 2xx. Found and Approved are pointers so that a
// missing field is not read as "not found" or as a decline.
type httpAnswer struct {
	Found       *bool  `json:"found"`
	AcquirerRef string `json:"acquirer_ref"`
	Approved    *bool  `json:"approved"`
	Reason      string `json:"reason"`
}

// Authorize posts one authorization.
func (h *HTTPAcquirer) Authorize(ctx context.Context, in application.AuthorizeInput) (application.AcquirerResult, error) {
	return h.operate(ctx, "/authorize", in.IdempotencyKey, httpAuthorizeReq{
		IntentID:    in.IntentID.String(),
		AmountCents: in.AmountCents,
		Currency:    in.Currency,
		CardToken:   in.CardToken,
	})
}

// Capture posts one capture.
func (h *HTTPAcquirer) Capture(ctx context.Context, in application.CaptureInput) (application.AcquirerResult, error) {
	return h.operate(ctx, "/capture", in.IdempotencyKey, httpMoneyReq{
		AcquirerRef: in.AcquirerRef,
		AmountCents: in.AmountCents,
		Currency:    in.Currency,
	})
}

// Void posts one void.
func (h *HTTPAcquirer) Void(ctx context.Context, in application.VoidInput) (application.AcquirerResult, error) {
	return h.operate(ctx, "/void", in.IdempotencyKey, httpVoidReq{AcquirerRef: in.AcquirerRef})
}

// Refund posts one refund.
func (h *HTTPAcquirer) Refund(ctx context.Context, in application.RefundInput) (application.AcquirerResult, error) {
	return h.operate(ctx, "/refund", in.IdempotencyKey, httpMoneyReq{
		AcquirerRef: in.AcquirerRef,
		AmountCents: in.AmountCents,
		Currency:    in.Currency,
	})
}

// Lookup asks the backend for an operation by its idempotency key.
func (h *HTTPAcquirer) Lookup(ctx context.Context, in application.LookupInput) (application.LookupResult, error) {
	if in.AttemptID == uuid.Nil {
		return application.LookupResult{}, ErrIdempotencyKeyRequired
	}
	if !in.Kind.Valid() {
		return application.LookupResult{}, ErrInvalidAttemptKind
	}
	answer, err := h.post(ctx, "/lookup", "", httpLookupReq{AttemptID: in.AttemptID, Kind: in.Kind})
	if err != nil {
		return application.LookupResult{}, err
	}
	if answer.Found == nil {
		return application.LookupResult{}, outcomeUnknown(errNoDecision)
	}
	if !*answer.Found {
		return application.LookupResult{}, nil
	}
	result, err := answer.result()
	if err != nil {
		return application.LookupResult{}, err
	}
	return application.LookupResult{Found: true, Result: result}, nil
}

// operate posts an operation that moves money, keyed by idempotencyKey.
func (h *HTTPAcquirer) operate(ctx context.Context, path, idempotencyKey string, payload any) (application.AcquirerResult, error) {
	if idempotencyKey == "" {
		return application.AcquirerResult{}, ErrIdempotencyKeyRequired
	}
	answer, err := h.post(ctx, path, idempotencyKey, payload)
	if err != nil {
		return application.AcquirerResult{}, err
	}
	return answer.result()
}

func (h *HTTPAcquirer) post(ctx context.Context, path, idempotencyKey string, payload any) (httpAnswer, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return httpAnswer{}, fmt.Errorf("%w: marshal request: %w", application.ErrAcquirerUnavailable, err)
	}

	// net/http resends a keyed request when a reused connection dies, so a
	// refused connection proves nothing once a first send went out.
	var sent atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
	endpoint := strings.TrimRight(h.BaseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return httpAnswer{}, errInvalidBaseURL
	}
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set(IdempotencyKeyHeader, idempotencyKey)
	}
	if h.Token != "" {
		req.Header.Set("Authorization", "Bearer "+h.Token)
	}

	resp, err := h.Client.Do(req)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) && !sent.Load() {
			return httpAnswer{}, fmt.Errorf("%w: %w", application.ErrAcquirerUnavailable, syscall.ECONNREFUSED)
		}
		return httpAnswer{}, outcomeUnknown(transportCause(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode/100 != 2 {
		return httpAnswer{}, &ErrAcquirerHTTP{Status: resp.StatusCode}
	}
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return httpAnswer{}, outcomeUnknown(transportCause(err))
	}
	if len(respBody) > maxResponseBytes {
		return httpAnswer{}, outcomeUnknown(errAnswerTooLarge)
	}
	var answer httpAnswer
	if err := json.Unmarshal(respBody, &answer); err != nil {
		return httpAnswer{}, outcomeUnknown(errMalformedAnswer)
	}
	return answer, nil
}

func (a httpAnswer) result() (application.AcquirerResult, error) {
	if a.Approved == nil {
		return application.AcquirerResult{}, outcomeUnknown(errNoDecision)
	}
	if !*a.Approved {
		return application.AcquirerResult{AcquirerRef: a.AcquirerRef, DeclineCode: declineCode(a.Reason)}, nil
	}
	if a.AcquirerRef == "" {
		return application.AcquirerResult{}, outcomeUnknown(errNoRef)
	}
	return application.AcquirerResult{AcquirerRef: a.AcquirerRef, Approved: true}, nil
}

func declineCode(reason string) application.DeclineCode {
	if reason == string(application.DeclineInsufficientFunds) {
		return application.DeclineInsufficientFunds
	}
	return application.DeclineCardDeclined
}

func outcomeUnknown(cause error) error {
	return fmt.Errorf("%w: %w", application.ErrAcquirerOutcomeUnknown, cause)
}

// transportCause names a failure of the HTTP exchange without its text, because
// net/http quotes a malformed answer in the error.
func transportCause(err error) error {
	for _, known := range []error{
		context.Canceled, context.DeadlineExceeded, io.EOF, io.ErrUnexpectedEOF,
		syscall.ECONNREFUSED, syscall.ECONNRESET,
	} {
		if errors.Is(err, known) {
			return known
		}
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	return fmt.Errorf("transport failure (%T)", err)
}

// ErrAcquirerHTTP is a non-2xx answer from the acquirer backend. It keeps only
// the status: the error is logged, and the body may echo card data.
type ErrAcquirerHTTP struct {
	Status int
}

// Error reports the status and what it says about the operation.
func (e *ErrAcquirerHTTP) Error() string {
	return fmt.Sprintf("%v: http %d", e.Unwrap(), e.Status)
}

// Unwrap returns the port error the status stands for. A 408, 409 or 429 may
// answer a retry whose first send is still running, so it proves nothing.
func (e *ErrAcquirerHTTP) Unwrap() error {
	switch e.Status {
	case http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests:
		return application.ErrAcquirerOutcomeUnknown
	}
	if e.Status/100 == 4 {
		return application.ErrAcquirerUnavailable
	}
	return application.ErrAcquirerOutcomeUnknown
}
