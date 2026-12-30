package acquirer_test

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/payments/application"
	"github.com/iris-gate/iris-gate/libs/payments/domain"
	"github.com/iris-gate/iris-gate/libs/payments/infra/acquirer"
	"github.com/iris-gate/iris-gate/libs/payments/testfixtures"
)

// A1: the counter grows only on a key's first use.
func TestFake_CountsDistinctAuthorizations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := acquirer.NewFake()
	in := authorizeInput(100, testfixtures.TokenApproved)

	for range 2 {
		if _, err := fake.Authorize(ctx, in); err != nil {
			t.Fatalf("authorize: %v", err)
		}
	}
	if n := fake.Authorizations(); n != 1 {
		t.Errorf("authorizations after replay = %d, want 1", n)
	}

	if _, err := fake.Capture(ctx, application.CaptureInput{AcquirerRef: refBeforeRestart, IdempotencyKey: uuid.NewString()}); err != nil {
		t.Fatalf("capture: %v", err)
	}
	if n := fake.Authorizations(); n != 1 {
		t.Errorf("authorizations after capture = %d, want 1", n)
	}

	if _, err := fake.Authorize(ctx, authorizeInput(100, testfixtures.TokenApproved)); err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if n := fake.Authorizations(); n != 2 {
		t.Errorf("authorizations = %d, want 2", n)
	}
}

// The phase 12 worker is another process: its fake never saw the operation, and
// must still report what the API's fake answered.
func TestFake_LookupFromAnotherProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api, worker := acquirer.NewFake(), acquirer.NewFake()

	kinds := map[domain.AttemptKind]string{
		domain.AttemptAuthorize: "authorize",
		domain.AttemptCapture:   "capture",
		domain.AttemptVoid:      "void",
		domain.AttemptRefund:    "refund",
	}
	for kind, operation := range kinds {
		attemptID := uuid.New()
		want, err := moneyOperations[operation](api, attemptID.String())
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		got, err := worker.Lookup(ctx, application.LookupInput{AttemptID: attemptID, Kind: kind, CardToken: testfixtures.TokenApproved})
		if err != nil || !got.Found || got.Result != want {
			t.Errorf("%s: lookup = (%+v, %v), want %+v", kind, got, err, want)
		}
	}
}

func TestFake_ConcurrentSameKeyIsOneAuthorization(t *testing.T) {
	t.Parallel()
	const callers = 16
	fake := acquirer.NewFake()
	in := authorizeInput(100, testfixtures.TokenApproved)

	refs := make([]string, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			out, err := fake.Authorize(context.Background(), in)
			if err != nil {
				t.Errorf("authorize: %v", err)
			}
			refs[i] = out.AcquirerRef
		})
	}
	wg.Wait()
	for _, ref := range refs {
		if ref != refs[0] {
			t.Fatalf("refs differ: %v", refs)
		}
	}
	if n := fake.Authorizations(); n != 1 {
		t.Errorf("authorizations = %d, want 1", n)
	}
}

func TestFake_ZeroValueIsSafe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var fake acquirer.Fake

	if n := fake.Authorizations(); n != 0 {
		t.Fatalf("initial authorizations = %d, want 0", n)
	}
	in := authorizeInput(100, testfixtures.TokenApproved)
	first, err := fake.Authorize(ctx, in)
	if err != nil || !first.Approved || first.AcquirerRef == "" {
		t.Fatalf("authorize = (%+v, %v), want approved with ref", first, err)
	}
	if again, err := fake.Authorize(ctx, in); err != nil || again != first {
		t.Errorf("replay = (%+v, %v), want %+v", again, err, first)
	}
	if n := fake.Authorizations(); n != 1 {
		t.Errorf("authorizations = %d, want 1", n)
	}
}
