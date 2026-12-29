package httpapi_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/ratelimit"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

const (
	routeLimitLoginPerMinute  = 2
	routeLimitSignUpPerMinute = 3
	// floodKeys is how many keys the limiters of the flood test may hold.
	floodKeys = 4
	// attemptCeiling is above every configured limit; a route that answers this
	// many requests is not limited.
	attemptCeiling = 100
)

// unlimitedRateLimits mounts the rate-limited routes without counting, for the
// tests of what the handlers do.
func unlimitedRateLimits() httpapi.RateLimits {
	pass := func(next http.Handler) http.Handler { return next }
	return httpapi.RateLimits{
		SignUp: pass, ResendVerification: pass, Login: pass, RequestPasswordReset: pass,
		ConfirmPasswordReset: pass, AcceptInvitation: pass, ChangePassword: pass, Reauthenticate: pass,
	}
}

func newRouteRateLimits(t *testing.T, clock application.Clock, maxKeys int) httpapi.RateLimits {
	t.Helper()
	limits, err := httpapi.NewRateLimits(httpapi.RateLimitsConfig{
		NewLimiter:      func() application.RateLimiter { return ratelimit.NewMemory(clock, maxKeys) },
		ClientIP:        ratelimit.NewClientIPResolver(nil),
		LoginPerMinute:  routeLimitLoginPerMinute,
		SignUpPerMinute: routeLimitSignUpPerMinute,
	})
	if err != nil {
		t.Fatalf("NewRateLimits: %v", err)
	}
	return limits
}

// limitedRoute serves one route limit on its pattern, in front of a handler
// that always passes.
func limitedRoute(spec httproute.RouteSpec, limit func(http.Handler) http.Handler) http.Handler {
	r := chi.NewRouter()
	r.With(limit).Method(spec.Method, spec.Pattern, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	return r
}

// allowedRequests sends requests built by next until one is refused, and
// returns how many passed.
func allowedRequests(t *testing.T, handler http.Handler, next func(attempt int) *http.Request) int {
	t.Helper()
	for attempt := range attemptCeiling {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, next(attempt))
		if rec.Code == http.StatusNoContent {
			continue
		}
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get(headerRetryAfter) == "" || problemCode(t, rec) != codeRateLimited {
			t.Fatalf("attempt %d: status %d Retry-After %q body=%s, want 429", attempt+1, rec.Code, rec.Header().Get(headerRetryAfter), rec.Body)
		}
		return attempt
	}
	t.Fatalf("%d requests passed, want a limit", attemptCeiling)
	return 0
}

func attemptAddress(attempt int) string { return fmt.Sprintf("203.0.113.%d:50000", attempt+1) }

func routeRequest(path, remote, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.RemoteAddr = remote
	return r
}

// RL1: one address meets the per-IP limit however it varies the account, and
// one account meets a higher limit however many addresses attack it.
func TestRateLimits_RL1_PerIPAndPerAccountLimitsOfEachRoute(t *testing.T) {
	t.Parallel()

	emailBody := func(email string) (string, string) { return "", loginBody(email) }
	cases := map[string]struct {
		spec  httproute.RouteSpec
		limit func(httpapi.RateLimits) func(http.Handler) http.Handler
		// target names an account in the path or the body.
		target      func(account string) (token, body string)
		wantIP      int
		wantAccount int // 0 when the route has no account limit
	}{
		"signup": {
			spec: httpapi.RouteSignUp, limit: func(l httpapi.RateLimits) func(http.Handler) http.Handler { return l.SignUp },
			target: emailBody, wantIP: routeLimitSignUpPerMinute, wantAccount: 2 * routeLimitSignUpPerMinute,
		},
		"login": {
			spec: httpapi.RouteLogin, limit: func(l httpapi.RateLimits) func(http.Handler) http.Handler { return l.Login },
			target: emailBody, wantIP: routeLimitLoginPerMinute, wantAccount: 2 * routeLimitLoginPerMinute,
		},
		"resend verification": {
			spec: httpapi.RouteResendVerification, limit: func(l httpapi.RateLimits) func(http.Handler) http.Handler { return l.ResendVerification },
			target: emailBody, wantIP: resendPerIP, wantAccount: resendPerEmail,
		},
		"password reset": {
			spec: httpapi.RouteRequestPasswordReset, limit: func(l httpapi.RateLimits) func(http.Handler) http.Handler { return l.RequestPasswordReset },
			target: emailBody, wantIP: 5, wantAccount: 10,
		},
		"password reset confirm": {
			spec: httpapi.RouteConfirmPasswordReset, limit: func(l httpapi.RateLimits) func(http.Handler) http.Handler { return l.ConfirmPasswordReset },
			target: emailBody, wantIP: 10,
		},
		"invitation accept": {
			spec: httpapi.RouteAcceptInvitation, limit: func(l httpapi.RateLimits) func(http.Handler) http.Handler { return l.AcceptInvitation },
			target: func(account string) (string, string) { return "fixture-invitation-" + account, "{}" }, wantIP: 10, wantAccount: 20,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := func(remote, account string) *http.Request {
				token, body := tc.target(account)
				return routeRequest(strings.ReplaceAll(tc.spec.Pattern, "{token}", token), remote, body)
			}
			newRoute := func() http.Handler {
				return limitedRoute(tc.spec, tc.limit(newRouteRateLimits(t, fixedClock{t: authTestNow}, 0)))
			}

			got := allowedRequests(t, newRoute(), func(attempt int) *http.Request {
				return request(rateLimitClientA, fmt.Sprintf("user%d@example.test", attempt))
			})
			if got != tc.wantIP {
				t.Errorf("one address made %d requests, want %d", got, tc.wantIP)
			}

			if tc.wantAccount == 0 {
				return
			}
			got = allowedRequests(t, newRoute(), func(attempt int) *http.Request {
				return request(attemptAddress(attempt), authFakeLoginEmail)
			})
			if got != tc.wantAccount {
				t.Errorf("one account received %d requests, want %d", got, tc.wantAccount)
			}

			// What an address sends after its own limit is refused before the
			// account is counted, so the owner keeps the rest of the account limit.
			route := newRoute()
			fromA := func(int) *http.Request { return request(rateLimitClientA, authFakeLoginEmail) }
			allowedRequests(t, route, fromA)
			for range tc.wantAccount {
				allowedRequests(t, route, fromA)
			}
			got = allowedRequests(t, route, func(attempt int) *http.Request {
				return request(attemptAddress(100+attempt), authFakeLoginEmail)
			})
			if want := tc.wantAccount - tc.wantIP; got != want {
				t.Errorf("the account had %d requests left after one address was refused, want %d", got, want)
			}
		})
	}
}

// Each rule holds its own counters, so filling the memory of one rule does not
// evict, and thereby release, a caller another rule has refused.
func TestRateLimits_FloodOnOneRuleDoesNotReleaseAnother(t *testing.T) {
	t.Parallel()
	clock := &mutableClock{t: authTestNow}
	limits := newRouteRateLimits(t, clock, floodKeys)
	login := limitedRoute(httpapi.RouteLogin, limits.Login)
	confirm := limitedRoute(httpapi.RouteConfirmPasswordReset, limits.ConfirmPasswordReset)

	loginAsA := func(int) *http.Request {
		return routeRequest(httpapi.RouteLogin.Pattern, rateLimitClientA, "")
	}
	if got := allowedRequests(t, login, loginAsA); got != routeLimitLoginPerMinute {
		t.Fatalf("login allowed %d requests, want %d", got, routeLimitLoginPerMinute)
	}
	// A limiter drops the key closest to refilled. Addresses that spend their
	// whole limit a second later all refill after address A, so on a shared
	// limiter A would be the first to go.
	clock.advance(time.Second)
	for address := range 2 * floodKeys {
		allowedRequests(t, confirm, func(int) *http.Request {
			return routeRequest(httpapi.RouteConfirmPasswordReset.Pattern, attemptAddress(address), "")
		})
	}
	if got := allowedRequests(t, login, loginAsA); got != 0 {
		t.Fatalf("login allowed %d more requests after a flood on another route", got)
	}
}

func TestNewRateLimits_RefusesALimitItCannotEnforce(t *testing.T) {
	t.Parallel()

	for name, cfg := range map[string]httpapi.RateLimitsConfig{
		"login":  {LoginPerMinute: 0, SignUpPerMinute: 1},
		"signup": {LoginPerMinute: 1, SignUpPerMinute: -1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg.NewLimiter = func() application.RateLimiter { return failingLimiter{} }
			cfg.ClientIP = ratelimit.NewClientIPResolver(nil)
			if _, err := httpapi.NewRateLimits(cfg); !errors.Is(err, application.ErrInvalidRateLimit) || !strings.Contains(err.Error(), name) {
				t.Fatalf("err = %v, want ErrInvalidRateLimit naming the %s rule", err, name)
			}
		})
	}
}

// A route whose limit is not wired is not served, so apps/api refuses to start
// instead of serving a brute-force target uncounted.
func TestMount_RateLimitedRoutesNeedTheirLimit(t *testing.T) {
	t.Parallel()

	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess:        httpapi.NewAuthenticator(nil, nil, nil).RequireAccess,
		SignUp:               &application.SignUpUseCase{},
		ResendVerification:   &application.ResendVerificationUseCase{},
		Login:                &application.LoginUseCase{},
		RequestPasswordReset: &application.RequestPasswordResetUseCase{},
		ConfirmPasswordReset: &application.ConfirmPasswordResetUseCase{},
		ChangePassword:       &application.ChangePasswordUseCase{},
		AcceptInvitation:     &application.AcceptInvitationUseCase{},
		InvitationSessions:   httpapi.NewInvitationSessionResolver(nil),
		Reauthenticate:       &application.ReauthenticateUseCase{},
	})
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if route != httpapi.RouteMe.Pattern {
			return fmt.Errorf("%s %s is mounted without a rate limit", method, route)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

// A display name around the email would be counted as another email while it
// signs in to the same account, so login refuses it before it checks the
// password.
func TestLogin_DisplayNamesDoNotBypassThePerEmailLimit(t *testing.T) {
	t.Parallel()
	w := newAuthSessionWorldWithLimits(t, newRouteRateLimits(t, fixedClock{t: authTestNow}, 0))
	const perEmail = 2 * routeLimitLoginPerMinute
	login := func(attempt int, email, password string) *httptest.ResponseRecorder {
		req := routeRequest(httpapi.RouteLogin.Pattern, attemptAddress(attempt), credentialMarshal(t, map[string]string{"email": email, "password": password}))
		req.Header.Set("Content-Type", jsonContentType)
		rec := httptest.NewRecorder()
		w.router.ServeHTTP(rec, req)
		return rec
	}

	for attempt := range perEmail {
		if rec := login(attempt, authFakeLoginEmail, authFakeWrongPassword); rec.Code != http.StatusUnauthorized {
			t.Fatalf("guess %d: status %d body=%s, want 401", attempt+1, rec.Code, rec.Body)
		}
	}
	if rec := login(perEmail, authFakeLoginEmail, authFakePassword); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d body=%s, want 429 once the email limit is spent", rec.Code, rec.Body)
	}

	for alias := range perEmail {
		email := fmt.Sprintf("a%d <%s>", alias, authFakeLoginEmail)
		rec := login(perEmail+1+alias, email, authFakePassword)
		if rec.Code != http.StatusBadRequest || problemCode(t, rec) != codeValidationError {
			t.Errorf("email %q: status %d body=%s, want 400 %s", email, rec.Code, rec.Body, codeValidationError)
		}
	}
}

// Password change checks the current password just as re-authentication does,
// so guessing through it is limited the same way.
func TestChangePassword_WrongPasswordsAreRateLimited(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		allowed int
		remote  func(attempt int) string
	}{
		"per address":               {allowed: 10, remote: func(int) string { return rateLimitClientA }},
		"per user across addresses": {allowed: 20, remote: attemptAddress},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorldWithLimits(t, nil, newRouteRateLimits(t, fixedClock{t: authTestNow}, 0))
			body := credentialMarshal(t, map[string]string{
				"current_password": credentialFixtureWrongPassword, "new_password": credentialFixtureNewPassword,
			})
			guess := func(attempt int) *httptest.ResponseRecorder {
				req := routeRequest(httpapi.RouteChangePassword.Pattern, tc.remote(attempt), body)
				req.Header.Set("Content-Type", jsonContentType)
				req.Header.Set("Authorization", "Bearer "+w.dashboardToken)
				rec := httptest.NewRecorder()
				w.router.ServeHTTP(rec, req)
				return rec
			}

			for attempt := range tc.allowed {
				if rec := guess(attempt); rec.Code != http.StatusUnauthorized || problemCode(t, rec) != codeInvalidPassword {
					t.Fatalf("guess %d: status %d body=%s, want 401 %s", attempt+1, rec.Code, rec.Body, codeInvalidPassword)
				}
			}
			rec := guess(tc.allowed)
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get(headerRetryAfter) == "" || problemCode(t, rec) != codeRateLimited {
				t.Fatalf("guess %d: status %d Retry-After %q body=%s, want 429", tc.allowed+1, rec.Code, rec.Header().Get(headerRetryAfter), rec.Body)
			}
		})
	}
}

// Both routes test the same password, so alternating between them must not
// double the guesses.
func TestRateLimits_ReauthenticateAndPasswordChangeShareOneLimit(t *testing.T) {
	t.Parallel()
	limits := newRouteRateLimits(t, fixedClock{t: authTestNow}, 0)
	from := func(spec httproute.RouteSpec) func(int) *http.Request {
		return func(int) *http.Request { return routeRequest(spec.Pattern, rateLimitClientA, "") }
	}

	allowedRequests(t, limitedRoute(httpapi.RouteReauthenticate, limits.Reauthenticate), from(httpapi.RouteReauthenticate))
	if got := allowedRequests(t, limitedRoute(httpapi.RouteChangePassword, limits.ChangePassword), from(httpapi.RouteChangePassword)); got != 0 {
		t.Fatalf("password change allowed %d more guesses after re-authentication was refused", got)
	}
}

// RL2: guessing the password behind a stolen session is limited per address,
// and per user when the attacker rotates addresses. A caller without
// credentials is refused before it is counted.
func TestReauthenticate_RL2_WrongPasswordsAreRateLimited(t *testing.T) {
	t.Parallel()
	const perIP, perUser = 10, 20

	guess := func(w *sessionWorld, bearer, remote string) *httptest.ResponseRecorder {
		req := routeRequest(httpapi.RouteReauthenticate.Pattern, remote, `{"password":"fixture-password-wrong"}`)
		req.Header.Set("Content-Type", jsonContentType)
		req.Header.Set(headerForwardedFor, "198.51.100.1")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		w.router.ServeHTTP(rec, req)
		return rec
	}
	limited := func(t *testing.T) *sessionWorld {
		t.Helper()
		return newSessionWorldWithLimits(t, newRouteRateLimits(t, fixedClock{t: authTestNow}, 0))
	}
	requireGuesses := func(t *testing.T, w *sessionWorld, want int, remote func(attempt int) string) {
		t.Helper()
		bearer := w.signIn(t, tokens.AudienceDashboard)
		for attempt := range want {
			if rec := guess(w, bearer, remote(attempt)); rec.Code != http.StatusUnauthorized {
				t.Fatalf("guess %d: status %d body=%s, want 401", attempt+1, rec.Code, rec.Body)
			}
		}
		rec := guess(w, bearer, remote(want))
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get(headerRetryAfter) == "" || problemCode(t, rec) != codeRateLimited {
			t.Fatalf("guess %d: status %d Retry-After %q body=%s, want 429", want+1, rec.Code, rec.Header().Get(headerRetryAfter), rec.Body)
		}
	}

	t.Run("per address", func(t *testing.T) {
		t.Parallel()
		requireGuesses(t, limited(t), perIP, func(int) string { return rateLimitClientA })
	})
	t.Run("per user across addresses", func(t *testing.T) {
		t.Parallel()
		requireGuesses(t, limited(t), perUser, attemptAddress)
	})
	t.Run("anonymous callers are not counted", func(t *testing.T) {
		t.Parallel()
		w := limited(t)
		for range perIP + 1 {
			if rec := guess(w, "", rateLimitClientA); rec.Code != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401", rec.Code)
			}
		}
		requireGuesses(t, w, perIP, func(int) string { return rateLimitClientA })
	})
}
