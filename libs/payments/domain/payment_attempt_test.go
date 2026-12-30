package domain_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/payments/domain"
)

const (
	attemptAcquirerRef  = "acq_test_ref"
	attemptResponseCode = "card_declined"
)

var (
	attemptCreatedAt   = time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	attemptCompletedAt = attemptCreatedAt.Add(2 * time.Second)
)

func pendingAttempt(t *testing.T) domain.PaymentAttempt {
	t.Helper()
	attempt, err := domain.NewPaymentAttempt(uuid.New(), uuid.New(), uuid.New(), domain.AttemptAuthorize, attemptCreatedAt)
	if err != nil {
		t.Fatalf("NewPaymentAttempt: %v", err)
	}
	return attempt
}

func TestNewPaymentAttempt_StartsPendingAndClaimed(t *testing.T) {
	t.Parallel()
	for _, kind := range []domain.AttemptKind{domain.AttemptAuthorize, domain.AttemptCapture, domain.AttemptVoid, domain.AttemptRefund} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			id, merchantID, intentID := uuid.New(), uuid.New(), uuid.New()
			got, err := domain.NewPaymentAttempt(id, merchantID, intentID, kind, attemptCreatedAt)
			if err != nil {
				t.Fatalf("NewPaymentAttempt: %v", err)
			}
			want := domain.PaymentAttempt{
				ID:              id,
				MerchantID:      merchantID,
				PaymentIntentID: intentID,
				Kind:            kind,
				Status:          domain.AttemptPending,
				ClaimedAt:       attemptCreatedAt,
				CreatedAt:       attemptCreatedAt,
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("attempt = %+v, want %+v", got, want)
			}
		})
	}
}

func TestNewPaymentAttempt_Validation(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		id, merchantID, intentID uuid.UUID
		kind                     domain.AttemptKind
	}{
		"nil id":       {uuid.Nil, uuid.New(), uuid.New(), domain.AttemptCapture},
		"nil merchant": {uuid.New(), uuid.Nil, uuid.New(), domain.AttemptCapture},
		"nil intent":   {uuid.New(), uuid.New(), uuid.Nil, domain.AttemptCapture},
		"empty kind":   {uuid.New(), uuid.New(), uuid.New(), ""},
		"unknown kind": {uuid.New(), uuid.New(), uuid.New(), "lookup"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := domain.NewPaymentAttempt(tc.id, tc.merchantID, tc.intentID, tc.kind, attemptCreatedAt); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

// ATT1: every status against every method, with what each settlement records.
func TestPaymentAttempt_Transitions(t *testing.T) {
	t.Parallel()
	completedAt := attemptCompletedAt
	methods := map[domain.AttemptStatus]struct {
		mark  func(*domain.PaymentAttempt) error
		apply func(*domain.PaymentAttempt)
		from  map[domain.AttemptStatus]bool
	}{
		domain.AttemptSucceeded: {
			mark: func(a *domain.PaymentAttempt) error { return a.MarkSucceeded(attemptAcquirerRef, attemptCompletedAt) },
			apply: func(a *domain.PaymentAttempt) {
				a.AcquirerRef = attemptAcquirerRef
				a.CompletedAt = &completedAt
			},
			from: map[domain.AttemptStatus]bool{domain.AttemptPending: true, domain.AttemptUnknown: true},
		},
		domain.AttemptFailed: {
			mark: func(a *domain.PaymentAttempt) error { return a.MarkFailed(attemptResponseCode, attemptCompletedAt) },
			apply: func(a *domain.PaymentAttempt) {
				a.ResponseCode = attemptResponseCode
				a.CompletedAt = &completedAt
			},
			from: map[domain.AttemptStatus]bool{domain.AttemptPending: true, domain.AttemptUnknown: true},
		},
		domain.AttemptUnknown: {
			mark:  (*domain.PaymentAttempt).MarkUnknown,
			apply: func(*domain.PaymentAttempt) {},
			from:  map[domain.AttemptStatus]bool{domain.AttemptPending: true},
		},
	}
	statuses := []domain.AttemptStatus{domain.AttemptPending, domain.AttemptUnknown, domain.AttemptSucceeded, domain.AttemptFailed}
	for _, from := range statuses {
		for to, method := range methods {
			t.Run(string(from)+" to "+string(to), func(t *testing.T) {
				t.Parallel()
				attempt := pendingAttempt(t)
				attempt.Status = from
				want := attempt
				var wantErr error
				if method.from[from] {
					want.Status = to
					method.apply(&want)
				} else {
					wantErr = domain.ErrInvalidStatusTransition
				}
				if err := method.mark(&attempt); !errors.Is(err, wantErr) {
					t.Fatalf("err = %v, want %v", err, wantErr)
				}
				if !reflect.DeepEqual(attempt, want) {
					t.Fatalf("attempt = %+v, want %+v", attempt, want)
				}
			})
		}
	}
}

// ATT1: phase 12 recomputes this id after a crash, so the formula is a
// contract, not an implementation detail (D3).
func TestAutomaticCaptureAttemptID(t *testing.T) {
	t.Parallel()
	authorizeID := uuid.MustParse("3f0c2a54-7d1e-4b8a-9c36-5e2f81d7a901")
	got := domain.AutomaticCaptureAttemptID(authorizeID)
	if want := uuid.NewSHA1(authorizeID, []byte("capture")); got != want {
		t.Errorf("id = %s, want %s", got, want)
	}
	if again := domain.AutomaticCaptureAttemptID(authorizeID); again != got {
		t.Errorf("second call = %s, want the same id %s", again, got)
	}
	if got == authorizeID {
		t.Error("derived id equals its source")
	}
	if other := domain.AutomaticCaptureAttemptID(uuid.New()); other == got {
		t.Error("two authorize attempts derived the same capture id")
	}
}
