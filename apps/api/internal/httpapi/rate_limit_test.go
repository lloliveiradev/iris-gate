package httpapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/ratelimit"
)

const (
	rateLimitPerMinute = 2
	rateLimitPeer      = "203.0.113.7:50000"
)

// RL2: no middleware of the router rewrites the client address, so forwarding
// headers do not get a caller past the per-IP limit.
func TestNewRouter_RL2_ForwardingHeadersDoNotBypassTheRateLimit(t *testing.T) {
	t.Parallel()

	limits, err := identityhttp.NewRateLimits(identityhttp.RateLimitsConfig{
		NewLimiter:      func() identityapp.RateLimiter { return ratelimit.NewMemory(identityapp.SystemClock{}, 0) },
		ClientIP:        ratelimit.NewClientIPResolver(nil),
		LoginPerMinute:  rateLimitPerMinute,
		SignUpPerMinute: rateLimitPerMinute,
	})
	if err != nil {
		t.Fatalf("NewRateLimits: %v", err)
	}
	mounters := fullMounters(declaringGuard)
	mounters.Identity.RateLimits = limits
	router := mustRouter(t, mounters)

	for attempt := range rateLimitPerMinute + 1 {
		req := httptest.NewRequest(identityhttp.RouteLogin.Method, identityhttp.RouteLogin.Pattern, http.NoBody)
		req.RemoteAddr = rateLimitPeer
		for _, header := range []string{"X-Forwarded-For", "X-Real-IP", "True-Client-IP"} {
			req.Header.Set(header, fmt.Sprintf("198.51.100.%d", attempt+1))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		want := http.StatusBadRequest
		if attempt == rateLimitPerMinute {
			want = http.StatusTooManyRequests
		}
		if rec.Code != want {
			t.Fatalf("attempt %d: status %d body=%s, want %d", attempt+1, rec.Code, rec.Body, want)
		}
		if limited := rec.Header().Get("Retry-After") != ""; limited != (want == http.StatusTooManyRequests) {
			t.Fatalf("attempt %d: Retry-After = %q", attempt+1, rec.Header().Get("Retry-After"))
		}
	}
}
