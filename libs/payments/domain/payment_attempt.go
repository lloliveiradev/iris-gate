package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// AttemptKind is the acquirer operation an attempt runs.
type AttemptKind string

// Acquirer operations.
const (
	AttemptAuthorize AttemptKind = "authorize"
	AttemptCapture   AttemptKind = "capture"
	AttemptVoid      AttemptKind = "void"
	AttemptRefund    AttemptKind = "refund"
)

// Valid reports whether k is a known attempt kind.
func (k AttemptKind) Valid() bool {
	switch k {
	case AttemptAuthorize, AttemptCapture, AttemptVoid, AttemptRefund:
		return true
	default:
		return false
	}
}

// AttemptStatus is the state of a PaymentAttempt.
type AttemptStatus string

// Statuses of a PaymentAttempt. Pending and unknown attempts are open: the
// acquirer may still have processed them.
const (
	AttemptPending   AttemptStatus = "pending"
	AttemptSucceeded AttemptStatus = "succeeded"
	AttemptFailed    AttemptStatus = "failed"
	AttemptUnknown   AttemptStatus = "unknown"
)

// AttemptLease is how long an open attempt belongs to the request that claimed
// it. Once the claim is older, another request may take the attempt over.
const AttemptLease = 60 * time.Second

// automaticCaptureName is the UUIDv5 name of the capture that follows an
// authorization. Changing it breaks the recovery of captures already sent.
const automaticCaptureName = "capture"

// PaymentAttempt is one acquirer operation on an intent, stored before the call
// so that a retry never runs it twice.
type PaymentAttempt struct {
	// ID is also the acquirer idempotency key.
	ID              uuid.UUID
	MerchantID      uuid.UUID
	PaymentIntentID uuid.UUID
	Kind            AttemptKind
	Status          AttemptStatus
	// AcquirerRef is set only when Status is AttemptSucceeded.
	AcquirerRef string
	// ResponseCode is set only when Status is AttemptFailed. It is empty when
	// the acquirer never processed the call.
	ResponseCode string
	// Latency is how long the acquirer call took, zero until it is measured.
	Latency time.Duration
	// ClaimedAt is when the current owner took the attempt; see AttemptLease.
	ClaimedAt time.Time
	CreatedAt time.Time
	// CompletedAt is nil while the attempt is open.
	CompletedAt *time.Time
}

// NewPaymentAttempt validates its input and creates a pending attempt claimed
// by the caller.
func NewPaymentAttempt(id, merchantID, paymentIntentID uuid.UUID, kind AttemptKind, now time.Time) (PaymentAttempt, error) {
	if err := requireID("attempt_id", id); err != nil {
		return PaymentAttempt{}, err
	}
	if err := requireID("merchant_id", merchantID); err != nil {
		return PaymentAttempt{}, err
	}
	if err := requireID("payment_intent_id", paymentIntentID); err != nil {
		return PaymentAttempt{}, err
	}
	if !kind.Valid() {
		return PaymentAttempt{}, fmt.Errorf("%w: unknown attempt kind %q", ErrValidation, kind)
	}
	return PaymentAttempt{
		ID:              id,
		MerchantID:      merchantID,
		PaymentIntentID: paymentIntentID,
		Kind:            kind,
		Status:          AttemptPending,
		ClaimedAt:       now,
		CreatedAt:       now,
	}, nil
}

// AutomaticCaptureAttemptID derives the id of the capture that confirm runs
// right after an authorization. That capture is sent before it is stored, so
// crash recovery must be able to compute the same id again.
func AutomaticCaptureAttemptID(authorizeAttemptID uuid.UUID) uuid.UUID {
	return uuid.NewSHA1(authorizeAttemptID, []byte(automaticCaptureName))
}

// MarkSucceeded settles an open attempt the acquirer approved. A settled
// attempt yields ErrInvalidStatusTransition.
func (a *PaymentAttempt) MarkSucceeded(acquirerRef string, at time.Time) error {
	if err := a.settle(AttemptSucceeded, at); err != nil {
		return err
	}
	a.AcquirerRef = acquirerRef
	return nil
}

// MarkFailed settles an open attempt the acquirer declined or surely never
// processed. A settled attempt yields ErrInvalidStatusTransition.
func (a *PaymentAttempt) MarkFailed(responseCode string, at time.Time) error {
	if err := a.settle(AttemptFailed, at); err != nil {
		return err
	}
	a.ResponseCode = responseCode
	return nil
}

// MarkUnknown moves pending → unknown when the acquirer may have processed the
// call but its answer was lost. Any other status yields
// ErrInvalidStatusTransition, including unknown: a resumed attempt whose
// outcome is lost again already has the right status.
func (a *PaymentAttempt) MarkUnknown() error {
	if a.Status != AttemptPending {
		return a.transitionError(AttemptUnknown)
	}
	a.Status = AttemptUnknown
	return nil
}

func (a *PaymentAttempt) settle(to AttemptStatus, at time.Time) error {
	if a.Status != AttemptPending && a.Status != AttemptUnknown {
		return a.transitionError(to)
	}
	a.Status = to
	a.CompletedAt = &at
	return nil
}

func (a *PaymentAttempt) transitionError(to AttemptStatus) error {
	return fmt.Errorf("%w: cannot move attempt from %s to %s", ErrInvalidStatusTransition, a.Status, to)
}
