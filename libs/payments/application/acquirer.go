package application

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/payments/domain"
)

// Errors of the Acquirer port. Every error an adapter returns wraps exactly one
// of them. They describe that call only: when an earlier call with the same
// idempotency key ended in ErrAcquirerOutcomeUnknown, that one may still have
// been processed.
var (
	// ErrAcquirerUnavailable means the call was surely not processed.
	ErrAcquirerUnavailable = errors.New("acquirer unavailable")
	// ErrAcquirerOutcomeUnknown means the call may have been processed. Retry it
	// only under the same idempotency key.
	ErrAcquirerOutcomeUnknown = errors.New("acquirer outcome unknown")
)

// Acquirer is the acquirer port (Stone, Cielo, etc.).
//
// Authorize, Capture, Void and Refund are idempotent per IdempotencyKey, which
// is required: a repeated key returns the result of the first call and moves no
// money again. A decline is a result, not an error.
type Acquirer interface {
	// Authorize holds the amount on the card.
	Authorize(ctx context.Context, in AuthorizeInput) (AcquirerResult, error)
	// Capture charges an authorized amount.
	Capture(ctx context.Context, in CaptureInput) (AcquirerResult, error)
	// Void releases an authorization that was not captured.
	Void(ctx context.Context, in VoidInput) (AcquirerResult, error)
	// Refund returns captured money, in full or in part.
	Refund(ctx context.Context, in RefundInput) (AcquirerResult, error)
	// Lookup asks what happened to an earlier operation. An error from it, of
	// either kind, says nothing about that operation.
	Lookup(ctx context.Context, in LookupInput) (LookupResult, error)
}

// AuthorizeInput is one authorization request to the acquirer.
type AuthorizeInput struct {
	IntentID    uuid.UUID
	AmountCents int64
	Currency    string
	CardToken   string
	// IdempotencyKey is required. The authorize use case passes the intent id,
	// so concurrent or retried authorizations of one intent reach the acquirer
	// as one operation.
	IdempotencyKey string
}

// CaptureInput charges the authorization AcquirerRef.
type CaptureInput struct {
	AcquirerRef    string
	AmountCents    int64
	Currency       string
	IdempotencyKey string
}

// VoidInput releases the authorization AcquirerRef.
type VoidInput struct {
	AcquirerRef    string
	IdempotencyKey string
}

// RefundInput returns AmountCents of the captured authorization AcquirerRef.
type RefundInput struct {
	AcquirerRef    string
	AmountCents    int64
	Currency       string
	IdempotencyKey string
}

// AcquirerResult is the acquirer's decision on one operation.
type AcquirerResult struct {
	// AcquirerRef identifies the operation at the acquirer. It is never empty
	// when Approved is true.
	AcquirerRef string
	Approved    bool
	// DeclineCode is set only when Approved is false.
	DeclineCode DeclineCode
}

// DeclineCode says why the acquirer declined. Adapters translate the
// processor's own reason into one of the codes below and never pass its text
// on, because it may echo card data.
type DeclineCode string

// Decline codes. DeclineCardDeclined also stands for any reason without a code
// of its own.
const (
	DeclineCardDeclined      DeclineCode = "card_declined"
	DeclineInsufficientFunds DeclineCode = "insufficient_funds"
)

// LookupInput names the operation to look up.
type LookupInput struct {
	// AttemptID is the operation's idempotency key.
	AttemptID uuid.UUID
	Kind      domain.AttemptKind
	// CardToken is the card of the intent. It lets the fake answer from another
	// process, without memory; the HTTP adapter does not send it.
	CardToken string
}

// LookupResult is what the acquirer knows about an operation. Result is zero
// when Found is false: the acquirer never received the operation.
type LookupResult struct {
	Found  bool
	Result AcquirerResult
}
