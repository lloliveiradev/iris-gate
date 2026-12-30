package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/payments/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

const (
	refundReason      = "Item out of stock"
	refundReasonLimit = 500
)

var (
	refundCreatedAt = time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	refundAmount    = domain.Money{AmountCents: 2500, Currency: "BRL"}
	refunder        = actor.Actor{Type: actor.TypeAPIKey, ID: "5f1f9f0e-0000-4000-8000-000000000002", RequestID: "req-refund"}
)

func pendingRefund(t *testing.T) domain.Refund {
	t.Helper()
	refund, err := domain.NewRefund(uuid.New(), uuid.New(), uuid.New(), refundAmount, refundReason, refunder, refundCreatedAt)
	if err != nil {
		t.Fatalf("NewRefund: %v", err)
	}
	return refund
}

func TestNewRefund_StartsPending(t *testing.T) {
	t.Parallel()
	id, merchantID, intentID := uuid.New(), uuid.New(), uuid.New()
	got, err := domain.NewRefund(id, merchantID, intentID, refundAmount, " "+refundReason+" ", refunder, refundCreatedAt)
	if err != nil {
		t.Fatalf("NewRefund: %v", err)
	}
	want := domain.Refund{
		ID:              id,
		MerchantID:      merchantID,
		PaymentIntentID: intentID,
		Amount:          refundAmount,
		Reason:          refundReason,
		Status:          domain.RefundPending,
		Actor:           refunder,
		CreatedAt:       refundCreatedAt,
	}
	if got != want {
		t.Fatalf("refund = %+v, want %+v", got, want)
	}
}

func TestNewRefund_Validation(t *testing.T) {
	t.Parallel()
	type input struct {
		id, merchantID, intentID uuid.UUID
		amount                   domain.Money
		reason                   string
		by                       actor.Actor
	}
	cases := map[string]struct {
		change func(*input)
		valid  bool
	}{
		"one cent":                    {func(in *input) { in.amount.AmountCents = 1 }, true},
		"no reason":                   {func(in *input) { in.reason = "" }, true},
		"reason at the limit":         {func(in *input) { in.reason = strings.Repeat("é", refundReasonLimit) }, true},
		"nil id":                      {func(in *input) { in.id = uuid.Nil }, false},
		"nil merchant":                {func(in *input) { in.merchantID = uuid.Nil }, false},
		"nil intent":                  {func(in *input) { in.intentID = uuid.Nil }, false},
		"empty money":                 {func(in *input) { in.amount = domain.Money{} }, false},
		"zero amount":                 {func(in *input) { in.amount.AmountCents = 0 }, false},
		"negative amount":             {func(in *input) { in.amount.AmountCents = -1 }, false},
		"empty currency":              {func(in *input) { in.amount.Currency = "" }, false},
		"lowercase currency":          {func(in *input) { in.amount.Currency = "brl" }, false},
		"reason above the limit":      {func(in *input) { in.reason = strings.Repeat("r", refundReasonLimit+1) }, false},
		"control character in reason": {func(in *input) { in.reason = "bad\x00reason" }, false},
		"no actor":                    {func(in *input) { in.by = actor.Actor{} }, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := input{uuid.New(), uuid.New(), uuid.New(), refundAmount, refundReason, refunder}
			tc.change(&in)
			_, err := domain.NewRefund(in.id, in.merchantID, in.intentID, in.amount, in.reason, in.by, refundCreatedAt)
			if tc.valid && err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if !tc.valid && !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

// Every status against every method: a refund settles once.
func TestRefund_Transitions(t *testing.T) {
	t.Parallel()
	settle := map[domain.RefundStatus]func(*domain.Refund) error{
		domain.RefundSucceeded: (*domain.Refund).MarkSucceeded,
		domain.RefundFailed:    (*domain.Refund).MarkFailed,
	}
	for _, from := range []domain.RefundStatus{domain.RefundPending, domain.RefundSucceeded, domain.RefundFailed} {
		for to, mark := range settle {
			t.Run(string(from)+" to "+string(to), func(t *testing.T) {
				t.Parallel()
				refund := pendingRefund(t)
				refund.Status = from
				want := refund
				var wantErr error
				if from == domain.RefundPending {
					want.Status = to
				} else {
					wantErr = domain.ErrInvalidStatusTransition
				}
				if err := mark(&refund); !errors.Is(err, wantErr) {
					t.Fatalf("err = %v, want %v", err, wantErr)
				}
				if refund != want {
					t.Fatalf("refund = %+v, want %+v", refund, want)
				}
			})
		}
	}
}
