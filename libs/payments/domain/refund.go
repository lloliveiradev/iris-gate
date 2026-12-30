package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// RefundStatus is the state of a Refund.
type RefundStatus string

// Statuses of a Refund. A refund stays pending while the acquirer outcome is
// unknown.
const (
	RefundPending   RefundStatus = "pending"
	RefundSucceeded RefundStatus = "succeeded"
	RefundFailed    RefundStatus = "failed"
)

const maxRefundReasonRunes = 500

// Refund is one partial or full return of a captured payment. The intent, not
// the refund, enforces that the sum stays within the captured amount. The
// acquirer reference is on the PaymentAttempt that ran the refund.
type Refund struct {
	ID              uuid.UUID
	MerchantID      uuid.UUID
	PaymentIntentID uuid.UUID
	Amount          Money
	// Reason is optional.
	Reason string
	Status RefundStatus
	// Actor is who asked for the refund.
	Actor     actor.Actor
	CreatedAt time.Time
}

// NewRefund validates its input and creates a pending refund.
func NewRefund(id, merchantID, paymentIntentID uuid.UUID, amount Money, reason string, by actor.Actor, now time.Time) (Refund, error) {
	if err := requireID("refund_id", id); err != nil {
		return Refund{}, err
	}
	if err := requireID("merchant_id", merchantID); err != nil {
		return Refund{}, err
	}
	if err := requireID("payment_intent_id", paymentIntentID); err != nil {
		return Refund{}, err
	}
	validAmount, err := NewMoney(amount.AmountCents, amount.Currency)
	if err != nil {
		return Refund{}, err
	}
	text, err := normalizeFreeText("reason", reason, maxRefundReasonRunes)
	if err != nil {
		return Refund{}, err
	}
	if err := requireActor(by); err != nil {
		return Refund{}, err
	}
	return Refund{
		ID:              id,
		MerchantID:      merchantID,
		PaymentIntentID: paymentIntentID,
		Amount:          validAmount,
		Reason:          text,
		Status:          RefundPending,
		Actor:           by,
		CreatedAt:       now,
	}, nil
}

// MarkSucceeded moves pending → succeeded. A settled refund yields
// ErrInvalidStatusTransition, so its amount is never counted twice.
func (r *Refund) MarkSucceeded() error {
	return r.settle(RefundSucceeded)
}

// MarkFailed moves pending → failed. A settled refund yields
// ErrInvalidStatusTransition.
func (r *Refund) MarkFailed() error {
	return r.settle(RefundFailed)
}

func (r *Refund) settle(to RefundStatus) error {
	if r.Status != RefundPending {
		return fmt.Errorf("%w: cannot move refund from %s to %s", ErrInvalidStatusTransition, r.Status, to)
	}
	r.Status = to
	return nil
}
