package domain

import (
	"errors"
	"fmt"
)

// Domain errors of the payments context. Infra maps them to HTTP problems.
var (
	ErrValidation              = errors.New("validation")
	ErrPaymentIntentNotFound   = errors.New("payment intent not found")
	ErrIdempotencyConflict     = errors.New("idempotency conflict")
	ErrAcquirerRejected        = errors.New("acquirer rejected")
	ErrInvalidStatusTransition = errors.New("invalid status transition")
	// ErrConcurrentUpdate means the intent changed after it was loaded: another
	// request won the optimistic-lock race and nothing was written.
	ErrConcurrentUpdate = errors.New("concurrent update")
	// ErrInvalidPaymentSettings wraps ErrValidation, so infra answers it as any
	// other invalid input.
	ErrInvalidPaymentSettings = fmt.Errorf("%w: payment settings", ErrValidation)
	// ErrReviewAlreadyResolved means the review is no longer open.
	ErrReviewAlreadyResolved = errors.New("review already resolved")
	// ErrReviewExpired means an approval arrived at or after the review deadline.
	ErrReviewExpired = errors.New("review expired")
	// ErrOperationInProgress means the intent already has an open acquirer
	// attempt, which excludes any other acquirer operation.
	ErrOperationInProgress = errors.New("operation in progress")
)
