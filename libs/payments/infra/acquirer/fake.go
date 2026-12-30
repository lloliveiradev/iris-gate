// Package acquirer holds the acquirer adapters. Fake decides by magic card token
// and serves dev and tests; HTTPAcquirer talks to a real processor once sandbox
// credentials exist.
package acquirer

import (
	"context"
	"fmt"
	"sync"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/payments/application"
	"github.com/iris-gate/iris-gate/libs/payments/domain"
	"github.com/iris-gate/iris-gate/libs/payments/testfixtures"
)

var (
	// ErrIdempotencyKeyRequired is returned when an operation has no idempotency
	// key, or a lookup no attempt id. Nothing is sent, so it is an
	// application.ErrAcquirerUnavailable.
	ErrIdempotencyKeyRequired = fmt.Errorf("%w: idempotency key required", application.ErrAcquirerUnavailable)
	// ErrInvalidAttemptKind is returned when a lookup has an empty or unknown
	// attempt kind. Nothing is sent, so it is an application.ErrAcquirerUnavailable.
	ErrInvalidAttemptKind = fmt.Errorf("%w: invalid attempt kind", application.ErrAcquirerUnavailable)
)

const fakeRefPrefix = "fake_"

// Fake is an in-memory acquirer for dev and tests. The card token decides an
// authorization: testfixtures.TokenDeclined and TokenInsufficientFunds are
// declined, TokenTimeout loses the answer, and any other token is approved.
// Capture, Void and Refund approve any acquirer ref.
//
// The first call for a key decides and later calls replay it, for the life of
// the process. Refs derive from the key, so a Lookup needs no memory and reports
// the same ref in another process. It cannot tell an operation that was never
// sent: it always finds one.
type Fake struct {
	mu       sync.Mutex
	outcomes map[operation]outcome
}

type operation struct {
	kind domain.AttemptKind
	key  string
}

type outcome struct {
	result application.AcquirerResult
	err    error
}

// NewFake returns a Fake with no recorded operations.
func NewFake() *Fake {
	return &Fake{outcomes: map[operation]outcome{}}
}

// Authorize decides by in.CardToken.
func (f *Fake) Authorize(_ context.Context, in application.AuthorizeInput) (application.AcquirerResult, error) {
	op := operation{kind: domain.AttemptAuthorize, key: in.IdempotencyKey}
	if in.CardToken == testfixtures.TokenTimeout {
		return f.once(op, outcome{err: application.ErrAcquirerOutcomeUnknown})
	}
	return f.once(op, outcome{result: decide(op, in.CardToken)})
}

// Capture approves any acquirer ref.
func (f *Fake) Capture(_ context.Context, in application.CaptureInput) (application.AcquirerResult, error) {
	return f.approve(domain.AttemptCapture, in.IdempotencyKey)
}

// Void approves any acquirer ref.
func (f *Fake) Void(_ context.Context, in application.VoidInput) (application.AcquirerResult, error) {
	return f.approve(domain.AttemptVoid, in.IdempotencyKey)
}

// Refund approves any acquirer ref.
func (f *Fake) Refund(_ context.Context, in application.RefundInput) (application.AcquirerResult, error) {
	return f.approve(domain.AttemptRefund, in.IdempotencyKey)
}

// Lookup works out the decision again from in. TokenTimeout is reported as
// approved: the authorization went through and only its answer was lost.
func (f *Fake) Lookup(_ context.Context, in application.LookupInput) (application.LookupResult, error) {
	if in.AttemptID == uuid.Nil {
		return application.LookupResult{}, ErrIdempotencyKeyRequired
	}
	if !in.Kind.Valid() {
		return application.LookupResult{}, ErrInvalidAttemptKind
	}
	op := operation{kind: in.Kind, key: in.AttemptID.String()}
	return application.LookupResult{Found: true, Result: decide(op, in.CardToken)}, nil
}

// Authorizations counts distinct authorizations, that is first calls per
// idempotency key; replays are not counted.
func (f *Fake) Authorizations() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for op := range f.outcomes {
		if op.kind == domain.AttemptAuthorize {
			count++
		}
	}
	return count
}

func (f *Fake) approve(kind domain.AttemptKind, key string) (application.AcquirerResult, error) {
	op := operation{kind: kind, key: key}
	return f.once(op, outcome{result: approved(op)})
}

// once records decided on the first call for op and replays the recorded
// outcome afterwards.
func (f *Fake) once(op operation, decided outcome) (application.AcquirerResult, error) {
	if op.key == "" {
		return application.AcquirerResult{}, ErrIdempotencyKeyRequired
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.outcomes == nil {
		f.outcomes = map[operation]outcome{}
	}
	if first, ok := f.outcomes[op]; ok {
		return first.result, first.err
	}
	f.outcomes[op] = decided
	return decided.result, decided.err
}

// decide is the fake's decision once the operation is processed. Only an
// authorization depends on the card.
func decide(op operation, cardToken string) application.AcquirerResult {
	result := approved(op)
	if op.kind != domain.AttemptAuthorize {
		return result
	}
	switch cardToken {
	case testfixtures.TokenDeclined:
		result.Approved, result.DeclineCode = false, application.DeclineCardDeclined
	case testfixtures.TokenInsufficientFunds:
		result.Approved, result.DeclineCode = false, application.DeclineInsufficientFunds
	}
	return result
}

func approved(op operation) application.AcquirerResult {
	return application.AcquirerResult{AcquirerRef: fakeRefPrefix + string(op.kind) + "_" + op.key, Approved: true}
}
