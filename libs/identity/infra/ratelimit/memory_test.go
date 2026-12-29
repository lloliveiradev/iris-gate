package ratelimit_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/infra/ratelimit"
)

const (
	testRule          = "login_ip"
	testSubject       = "192.0.2.10"
	testRequests      = 3
	testWindow        = time.Minute
	testRefill        = testWindow / testRequests
	testMaxKeys       = 4
	floodKeys         = 1_000
	concurrentCallers = 64
)

var testNow = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: testNow} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newLimit(t *testing.T, requests int, window time.Duration) application.RateLimit {
	t.Helper()
	limit, err := application.NewRateLimit(requests, window)
	if err != nil {
		t.Fatal(err)
	}
	return limit
}

func keyOf(subject string) application.RateLimitKey {
	return application.RateLimitKey{Rule: testRule, Subject: subject}
}

func allow(t *testing.T, l *ratelimit.Memory, key application.RateLimitKey, limit application.RateLimit) application.RateLimitDecision {
	t.Helper()
	decision, err := l.Allow(context.Background(), key, limit)
	if err != nil {
		t.Fatal(err)
	}
	return decision
}

func exhaust(t *testing.T, l *ratelimit.Memory, key application.RateLimitKey, limit application.RateLimit) {
	t.Helper()
	for i := range limit.Requests() {
		if d := allow(t, l, key, limit); !d.Allowed || d.RetryAfter != 0 {
			t.Fatalf("request %d = %+v, want allowed", i+1, d)
		}
	}
}

func TestMemory_DeniesPastTheLimitAndReportsWhenToRetry(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	limiter := ratelimit.NewMemory(clock, testMaxKeys)
	limit := newLimit(t, testRequests, testWindow)
	key := keyOf(testSubject)

	exhaust(t, limiter, key, limit)
	if d := allow(t, limiter, key, limit); d.Allowed || d.RetryAfter != testRefill {
		t.Fatalf("decision = %+v, want denied for %v", d, testRefill)
	}

	clock.advance(testRefill - time.Nanosecond)
	if d := allow(t, limiter, key, limit); d.Allowed || d.RetryAfter != time.Nanosecond {
		t.Fatalf("decision just before the refill = %+v, want denied for 1ns", d)
	}

	// The denied calls above must not have pushed the refill further away.
	clock.advance(time.Nanosecond)
	if d := allow(t, limiter, key, limit); !d.Allowed {
		t.Fatalf("decision at the promised retry time = %+v, want allowed", d)
	}
	if d := allow(t, limiter, key, limit); d.Allowed {
		t.Fatal("one refill allowed two requests")
	}
}

func TestMemory_RestoresTheFullLimitAfterAWindow(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	limiter := ratelimit.NewMemory(clock, testMaxKeys)
	limit := newLimit(t, testRequests, testWindow)
	key := keyOf(testSubject)

	exhaust(t, limiter, key, limit)
	clock.advance(testWindow)
	exhaust(t, limiter, key, limit)
	if d := allow(t, limiter, key, limit); d.Allowed {
		t.Fatal("an idle window accumulated more than the limit")
	}
}

func TestMemory_CountsEachRuleAndSubjectApart(t *testing.T) {
	t.Parallel()
	limiter := ratelimit.NewMemory(newFakeClock(), testMaxKeys)
	limit := newLimit(t, testRequests, testWindow)

	exhaust(t, limiter, keyOf(testSubject), limit)
	exhaust(t, limiter, keyOf("192.0.2.11"), limit)
	exhaust(t, limiter, application.RateLimitKey{Rule: "signup_ip", Subject: testSubject}, limit)
}

func TestMemory_RejectsTheZeroLimit(t *testing.T) {
	t.Parallel()
	limiter := ratelimit.NewMemory(newFakeClock(), testMaxKeys)

	d, err := limiter.Allow(context.Background(), keyOf(testSubject), application.RateLimit{})
	if !errors.Is(err, application.ErrInvalidRateLimit) || d.Allowed {
		t.Fatalf("decision = %+v err = %v, want refused with %v", d, err, application.ErrInvalidRateLimit)
	}
}

func TestMemory_DropsRefilledKeys(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	limiter := ratelimit.NewMemory(clock, floodKeys)
	limit := newLimit(t, testRequests, testWindow)

	for i := range floodKeys {
		allow(t, limiter, keyOf(fmt.Sprintf("stale-%d", i)), limit)
	}
	if got := limiter.Len(); got != floodKeys {
		t.Fatalf("Len = %d, want %d", got, floodKeys)
	}

	clock.advance(testRefill)
	allow(t, limiter, keyOf(testSubject), limit)
	if got := limiter.Len(); got != 1 {
		t.Fatalf("Len = %d, want only the live key", got)
	}
}

// A flood of new keys must neither grow the limiter past its bound nor push
// out the key that is currently being held back.
func TestMemory_FloodIsBoundedAndKeepsTheExhaustedKey(t *testing.T) {
	t.Parallel()
	limiter := ratelimit.NewMemory(newFakeClock(), testMaxKeys)
	limit := newLimit(t, testRequests, testWindow)
	key := keyOf(testSubject)

	exhaust(t, limiter, key, limit)
	for i := range floodKeys {
		allow(t, limiter, keyOf(fmt.Sprintf("flood-%d", i)), limit)
		if got := limiter.Len(); got > testMaxKeys {
			t.Fatalf("Len = %d after %d keys, want at most %d", got, i+1, testMaxKeys)
		}
	}
	if d := allow(t, limiter, key, limit); d.Allowed {
		t.Fatal("the flood reset the exhausted key")
	}
}

func TestMemory_ConcurrentCallersShareOneLimit(t *testing.T) {
	t.Parallel()
	limiter := ratelimit.NewMemory(newFakeClock(), testMaxKeys)
	limit := newLimit(t, testRequests, testWindow)

	var allowed atomic.Int64
	var wg sync.WaitGroup
	for i := range concurrentCallers {
		wg.Go(func() {
			// Other keys churn the shared state while the key under test is counted.
			if _, err := limiter.Allow(context.Background(), keyOf(fmt.Sprintf("churn-%d", i%2)), limit); err != nil {
				t.Error(err)
			}
			d, err := limiter.Allow(context.Background(), keyOf(testSubject), limit)
			if err != nil {
				t.Error(err)
			}
			if d.Allowed {
				allowed.Add(1)
			}
		})
	}
	wg.Wait()
	if got := allowed.Load(); got != testRequests {
		t.Fatalf("allowed = %d, want exactly %d", got, testRequests)
	}
}
