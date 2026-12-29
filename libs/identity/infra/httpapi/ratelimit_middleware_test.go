package httpapi_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/ratelimit"
)

const (
	rateLimitTestPath     = "/v1/auth/login"
	rateLimitTestRequests = 2
	rateLimitTestWindow   = 3 * time.Second
	rateLimitIPRule       = "login_ip"
	rateLimitEmailRule    = "login_email"
	rateLimitClientA      = "203.0.113.7:50000"
	rateLimitClientB      = "203.0.113.8:50000"
	rateLimitProxy        = "10.0.0.5:41000"
	codeRateLimited       = "rate_limited"
	headerRetryAfter      = "Retry-After"
	headerForwardedFor    = "X-Forwarded-For"
	headerRealIP          = "X-Real-IP"
)

var errLimiterDown = errors.New("fixture: limiter unavailable")

// recordingLimiter keeps the keys it was asked about.
type recordingLimiter struct {
	application.RateLimiter
	keys []application.RateLimitKey
}

func (l *recordingLimiter) Allow(ctx context.Context, key application.RateLimitKey, limit application.RateLimit) (application.RateLimitDecision, error) {
	l.keys = append(l.keys, key)
	return l.RateLimiter.Allow(ctx, key, limit)
}

type failingLimiter struct{}

func (failingLimiter) Allow(context.Context, application.RateLimitKey, application.RateLimit) (application.RateLimitDecision, error) {
	return application.RateLimitDecision{}, errLimiterDown
}

// rateLimitWorld is a handler behind the middleware. The handler records the
// body it received, to prove the middleware leaves it intact.
type rateLimitWorld struct {
	clock   *mutableClock
	limiter *recordingLimiter
	handler http.Handler
	served  int
	body    string
	bodyErr error
}

func newRateLimitWorld(t *testing.T, rules func(limit application.RateLimit) []httpapi.RateLimitRule) *rateLimitWorld {
	t.Helper()
	limit, err := application.NewRateLimit(rateLimitTestRequests, rateLimitTestWindow)
	if err != nil {
		t.Fatal(err)
	}
	w := &rateLimitWorld{clock: &mutableClock{t: authTestNow}}
	w.limiter = &recordingLimiter{RateLimiter: ratelimit.NewMemory(w.clock, 0)}
	w.handler = httpapi.RateLimit(countedBy(w.limiter, rules(limit))...)(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.served++
		raw, err := io.ReadAll(r.Body)
		w.body, w.bodyErr = string(raw), err
		rw.WriteHeader(http.StatusNoContent)
	}))
	return w
}

// countedBy makes every rule count on limiter.
func countedBy(limiter application.RateLimiter, rules []httpapi.RateLimitRule) []httpapi.RateLimitRule {
	for i := range rules {
		rules[i].Limiter = limiter
	}
	return rules
}

func ipRule(trusted ...netip.Prefix) func(application.RateLimit) []httpapi.RateLimitRule {
	return func(limit application.RateLimit) []httpapi.RateLimitRule {
		return []httpapi.RateLimitRule{{
			Name:    rateLimitIPRule,
			Limit:   limit,
			Subject: httpapi.ClientIPSubject(ratelimit.NewClientIPResolver(trusted)),
		}}
	}
}

func emailRule(limit application.RateLimit) []httpapi.RateLimitRule {
	return []httpapi.RateLimitRule{{Name: rateLimitEmailRule, Limit: limit, Subject: httpapi.EmailSubject()}}
}

func (w *rateLimitWorld) post(remote, body string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, rateLimitTestPath, strings.NewReader(body))
	r.RemoteAddr = remote
	for name, value := range headers {
		r.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	w.handler.ServeHTTP(rec, r)
	return rec
}

func loginBody(email string) string {
	return `{"email":"` + email + `","password":"` + authFakePassword + `"}`
}

func requireAllowed(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusNoContent || rec.Header().Get(headerRetryAfter) != "" {
		t.Fatalf("status = %d Retry-After = %q body=%s, want the request to pass", rec.Code, rec.Header().Get(headerRetryAfter), rec.Body)
	}
}

func requireRateLimited(t *testing.T, rec *httptest.ResponseRecorder, wantRetryAfter string) {
	t.Helper()
	if rec.Code != http.StatusTooManyRequests || problemCode(t, rec) != codeRateLimited {
		t.Fatalf("status = %d body=%s, want 429 %s", rec.Code, rec.Body, codeRateLimited)
	}
	if ct := rec.Header().Get("Content-Type"); ct != problemContentType {
		t.Errorf("Content-Type = %q, want %q", ct, problemContentType)
	}
	if got := rec.Header().Get(headerRetryAfter); got != wantRetryAfter {
		t.Errorf("Retry-After = %q, want %q", got, wantRetryAfter)
	}
}

func TestRateLimit_RL1_PerIPAnswers429WithRetryAfterInWholeSeconds(t *testing.T) {
	t.Parallel()
	w := newRateLimitWorld(t, ipRule())

	for range rateLimitTestRequests {
		requireAllowed(t, w.post(rateLimitClientA, "", nil))
	}
	// One request refills every 1.5 s: the header rounds up, never down.
	requireRateLimited(t, w.post(rateLimitClientA, "", nil), "2")
	if w.served != rateLimitTestRequests {
		t.Fatalf("handler served %d requests, want %d", w.served, rateLimitTestRequests)
	}
	requireAllowed(t, w.post(rateLimitClientB, "", nil))

	w.clock.advance(1499 * time.Millisecond)
	requireRateLimited(t, w.post(rateLimitClientA, "", nil), "1")
	w.clock.advance(time.Millisecond)
	requireAllowed(t, w.post(rateLimitClientA, "", nil))
}

func TestRateLimit_RL2_SpoofedForwardingHeadersDoNotBypassTheIPLimit(t *testing.T) {
	t.Parallel()
	w := newRateLimitWorld(t, ipRule())
	spoofed := []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"}

	for _, ip := range spoofed[:rateLimitTestRequests] {
		requireAllowed(t, w.post(rateLimitClientA, "", map[string]string{headerForwardedFor: ip, headerRealIP: ip}))
	}
	last := spoofed[rateLimitTestRequests]
	requireRateLimited(t, w.post(rateLimitClientA, "", map[string]string{headerForwardedFor: last, headerRealIP: last}), "2")
}

func TestRateLimit_TrustedProxySeparatesItsClients(t *testing.T) {
	t.Parallel()
	w := newRateLimitWorld(t, ipRule(netip.MustParsePrefix("10.0.0.0/24")))
	clientA := map[string]string{headerForwardedFor: "203.0.113.7"}
	clientB := map[string]string{headerForwardedFor: "203.0.113.8"}

	for range rateLimitTestRequests {
		requireAllowed(t, w.post(rateLimitProxy, "", clientA))
	}
	requireRateLimited(t, w.post(rateLimitProxy, "", clientA), "2")
	requireAllowed(t, w.post(rateLimitProxy, "", clientB))
}

// One subscriber usually holds a whole IPv6 /64, so rotating addresses inside
// it must not reset the limit.
func TestRateLimit_IPv6ClientsAreCountedPerNetwork(t *testing.T) {
	t.Parallel()
	w := newRateLimitWorld(t, ipRule())

	requireAllowed(t, w.post("[2001:db8:0:1::1]:50000", "", nil))
	requireAllowed(t, w.post("[2001:db8:0:1::2]:50000", "", nil))
	requireRateLimited(t, w.post("[2001:db8:0:1:ffff::3]:50000", "", nil), "2")
	requireAllowed(t, w.post("[2001:db8:0:2::1]:50000", "", nil))
}

func TestRateLimit_PeersWithoutAnIPShareOneLimit(t *testing.T) {
	t.Parallel()
	w := newRateLimitWorld(t, ipRule())

	requireAllowed(t, w.post("@", "", nil))
	requireAllowed(t, w.post("", "", nil))
	requireRateLimited(t, w.post("@", "", nil), "2")
}

func TestRateLimit_RL1_PerEmailCountsAcrossAddressesAndSpellings(t *testing.T) {
	t.Parallel()
	w := newRateLimitWorld(t, emailRule)

	requireAllowed(t, w.post(rateLimitClientA, loginBody(authFakeLoginEmail), nil))
	if want := loginBody(authFakeLoginEmail); w.body != want {
		t.Fatalf("handler read %q, want the body intact", w.body)
	}
	requireAllowed(t, w.post(rateLimitClientB, `{"EMAIL":" `+strings.ToUpper(authFakeLoginEmail)+` "}`, nil))
	requireRateLimited(t, w.post(rateLimitClientA, loginBody(authFakeLoginEmail), nil), "2")
	// encoding/json keeps the last duplicate, so the handler would sign in this email.
	requireRateLimited(t, w.post(rateLimitClientA, `{"email":"`+authFakeUnknownEmail+`","email":"`+authFakeLoginEmail+`"}`, nil), "2")
	requireAllowed(t, w.post(rateLimitClientA, loginBody(authFakeUnknownEmail), nil))
}

// Bodies the handler refuses with 400 have no email to count; they must reach
// the handler unchanged, oversized ones included.
func TestRateLimit_EmailRuleSkipsBodiesWithoutAnEmail(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"empty":         ``,
		"malformed":     `{`,
		"not an object": `[]`,
		"no email":      `{"password":"` + authFakePassword + `"}`,
		"blank email":   `{"email":"  "}`,
		"email type":    `{"email":1}`,
		"oversized":     loginBody(authFakeLoginEmail) + strings.Repeat(" ", 2*authMaxBodyBytes),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newRateLimitWorld(t, emailRule)
			for range rateLimitTestRequests + 1 {
				requireAllowed(t, w.post(rateLimitClientA, body, nil))
				if w.bodyErr != nil || w.body != body {
					t.Fatalf("handler read %d bytes err=%v, want the %d sent", len(w.body), w.bodyErr, len(body))
				}
			}
			if len(w.limiter.keys) != 0 {
				t.Fatalf("limiter counted %v", w.limiter.keys)
			}
		})
	}
}

// An address that is already refused must not spend the email's requests:
// otherwise one host could lock an account out at no cost.
func TestRateLimit_StopsAtTheFirstRefusingRule(t *testing.T) {
	t.Parallel()
	w := newRateLimitWorld(t, func(limit application.RateLimit) []httpapi.RateLimitRule {
		return append(ipRule()(limit), emailRule(limit)...)
	})

	for range rateLimitTestRequests {
		requireAllowed(t, w.post(rateLimitClientA, loginBody(authFakeUnknownEmail), nil))
	}
	counted := len(w.limiter.keys)
	requireRateLimited(t, w.post(rateLimitClientA, loginBody(authFakeLoginEmail), nil), "2")
	if asked := w.limiter.keys[counted:]; len(asked) != 1 || asked[0].Rule != rateLimitIPRule {
		t.Fatalf("limiter was asked about %v, want only the %s rule", asked, rateLimitIPRule)
	}
}

func TestRateLimit_LimiterFailureAnswers500(t *testing.T) {
	t.Parallel()
	limit, err := application.NewRateLimit(rateLimitTestRequests, rateLimitTestWindow)
	if err != nil {
		t.Fatal(err)
	}
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the request passed without being counted") })
	rec := httptest.NewRecorder()
	httpapi.RateLimit(countedBy(failingLimiter{}, ipRule()(limit))...)(next).
		ServeHTTP(rec, httptest.NewRequest(http.MethodPost, rateLimitTestPath, nil))

	if rec.Code != http.StatusInternalServerError || problemCode(t, rec) != codeInternalError {
		t.Fatalf("status = %d body=%s, want 500 %s", rec.Code, rec.Body, codeInternalError)
	}
	if strings.Contains(rec.Body.String(), errLimiterDown.Error()) {
		t.Fatalf("answer echoed the internal error: %s", rec.Body)
	}
}

// Not parallel: it swaps the default logger to read what was logged.
func TestRateLimit_NeverExposesTheEmailOrPassword(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	w := newRateLimitWorld(t, emailRule)
	for range rateLimitTestRequests {
		requireAllowed(t, w.post(rateLimitClientA, loginBody(authFakeLoginEmail), nil))
	}
	rec := w.post(rateLimitClientA, loginBody(authFakeLoginEmail), nil)
	requireRateLimited(t, rec, "2")

	if !strings.Contains(logs.String(), codeRateLimited) {
		t.Fatalf("the refusal was not logged: %s", logs.String())
	}
	exposed := rec.Body.String() + logs.String()
	for _, key := range w.limiter.keys {
		exposed += key.Subject
	}
	for _, secret := range []string{authFakeLoginEmail, authFakePassword} {
		if strings.Contains(exposed, secret) {
			t.Errorf("answer, log or limiter key contains %q", secret)
		}
	}
}
