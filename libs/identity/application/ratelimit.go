package application

import (
	"context"
	"errors"
	"time"
)

// ErrInvalidRateLimit is returned for a limit that cannot be enforced: fewer
// than one request, no window, or a refill faster than one per nanosecond.
var ErrInvalidRateLimit = errors.New("rate limit must allow at least one request per positive window")

// RateLimit is how many requests a key may make per window. Build it with
// NewRateLimit; limiters refuse the zero value.
type RateLimit struct {
	requests int
	window   time.Duration
}

// NewRateLimit validates and returns a limit of requests per window.
func NewRateLimit(requests int, window time.Duration) (RateLimit, error) {
	if requests < 1 || window <= 0 || window/time.Duration(requests) <= 0 {
		return RateLimit{}, ErrInvalidRateLimit
	}
	return RateLimit{requests: requests, window: window}, nil
}

// IsZero reports whether the limit was not built by NewRateLimit.
func (l RateLimit) IsZero() bool { return l == RateLimit{} }

// Requests is the number of requests a key that has been idle may make at once.
func (l RateLimit) Requests() int { return l.requests }

// RefillInterval is how long a key waits to regain one request. The limit must
// not be the zero value.
func (l RateLimit) RefillInterval() time.Duration { return l.window / time.Duration(l.requests) }

// RateLimitKey names one counter. Rule separates the limits applied to the
// same caller ("login_ip", "signup_ip"). Subject identifies the caller and
// must not be personal data in clear: hash an email before using it.
type RateLimitKey struct {
	Rule    string
	Subject string
}

// RateLimitDecision is the answer for one request. RetryAfter is positive when
// the request is refused and zero when it is allowed.
type RateLimitDecision struct {
	Allowed    bool
	RetryAfter time.Duration
}

// RateLimiter counts one request against key and decides whether it may
// proceed. A refused request is not counted, so retrying early does not extend
// the wait. Implementations are safe for concurrent use and answer
// ErrInvalidRateLimit for the zero RateLimit.
type RateLimiter interface {
	Allow(ctx context.Context, key RateLimitKey, limit RateLimit) (RateLimitDecision, error)
}
