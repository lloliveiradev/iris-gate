package httpapi_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

const (
	resendFixturePriorToken = "fixture-prior-verify-token-0001"
	resendFixtureNewToken   = credentialFixtureTokenPrefix + "000001"

	// Requests per minute one address, and one email from all addresses, may
	// make on the resend route.
	resendPerIP    = 5
	resendPerEmail = 10
)

func resendVerification(t *testing.T, w *credentialWorld, email string) *httptest.ResponseRecorder {
	t.Helper()
	return resendVerificationFrom(t, w, rateLimitClientA, email)
}

func resendVerificationFrom(t *testing.T, w *credentialWorld, remote, email string) *httptest.ResponseRecorder {
	t.Helper()
	req := routeRequest(httpapi.RouteResendVerification.Pattern, remote, credentialMarshal(t, map[string]string{"email": email}))
	req.Header.Set("Content-Type", credentialJSONContentType)
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func verifyEmailStatus(t *testing.T, w *credentialWorld, token string) int {
	t.Helper()
	return w.do(httpapi.RouteVerifyEmail.Method, httpapi.RouteVerifyEmail.Pattern, "", credentialMarshal(t, map[string]string{"token": token})).Code
}

func userIDByEmail(t *testing.T, w *credentialWorld, email string) uuid.UUID {
	t.Helper()
	u, err := credentialUsersRepo{s: w.store}.GetByEmail(t.Context(), email)
	if err != nil {
		t.Fatalf("GetByEmail: %v", err)
	}
	return u.ID
}

// Status, headers and body are the same for every account state, so the route
// does not reveal which emails exist or are verified.
func TestResendVerification_AnswersTheSame202ForEveryAccount(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		email      string
		failMailer bool
	}{
		"unknown":                 {email: credentialFixtureUnknownEmail},
		"already verified":        {email: credentialFixtureExistingEmail},
		"disabled":                {email: credentialFixtureDisabledEmail},
		"unverified":              {email: credentialFixtureUnverifiedEmail},
		"unverified, mailer down": {email: credentialFixtureUnverifiedEmail, failMailer: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorld(t, nil)
			if tc.failMailer {
				w.mail.FailWith(errCredentialMailBad)
			}
			rec := resendVerification(t, w, tc.email)
			if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 || !reflect.DeepEqual(rec.Header(), http.Header{}) {
				t.Fatalf("status = %d headers = %v body = %q, want a bare 202", rec.Code, rec.Header(), rec.Body)
			}
			w.store.mu.Lock()
			issued := len(w.store.userTokens)
			w.store.mu.Unlock()
			want := 0
			if tc.email == credentialFixtureUnverifiedEmail {
				want = 1
			}
			if issued != want {
				t.Fatalf("issued %d tokens, want %d", issued, want)
			}
		})
	}
}

func TestResendVerification_NewLinkReplacesThePriorOne(t *testing.T) {
	t.Parallel()
	w := newCredentialWorld(t, nil)
	userID := userIDByEmail(t, w, credentialFixtureUnverifiedEmail)
	w.store.seedUserToken(t, userID, domain.UserTokenEmailVerification, resendFixturePriorToken, credentialTestNow.Add(time.Hour), nil)

	if rec := resendVerification(t, w, strings.ToUpper(credentialFixtureUnverifiedEmail)); rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s, want 202", rec.Code, rec.Body)
	}
	msg := credentialAwaitMail(t, w.mail, 1)[0]
	if msg.To != credentialFixtureUnverifiedEmail || !strings.Contains(msg.Text, credentialFixtureVerifyBase+"/"+resendFixtureNewToken) {
		t.Fatalf("mail = %+v, want the new link sent to the account", msg)
	}

	if got := verifyEmailStatus(t, w, resendFixturePriorToken); got != http.StatusGone {
		t.Errorf("prior link answered %d, want 410", got)
	}
	if got := verifyEmailStatus(t, w, resendFixtureNewToken); got != http.StatusNoContent {
		t.Errorf("new link answered %d, want 204", got)
	}
	if u, _ := w.store.userByID(userID); u.EmailVerifiedAt == nil {
		t.Error("the new link did not verify the email")
	}
}

func TestResendVerification_ValidationAndStoreErrors(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"empty body":         ``,
		"malformed json":     `{`,
		"unknown field":      `{"email":"` + credentialFixtureUnverifiedEmail + `","extra":1}`,
		"trailing tokens":    `{"email":"` + credentialFixtureUnverifiedEmail + `"}{}`,
		"missing email":      `{}`,
		"malformed email":    `{"email":"` + credentialFixtureBadEmail + `"}`,
		"display-name email": `{"email":"Member <` + credentialFixtureUnverifiedEmail + `>"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorld(t, nil)
			rec := w.do(httpapi.RouteResendVerification.Method, httpapi.RouteResendVerification.Pattern, "", body)
			if rec.Code != http.StatusBadRequest || credentialProblemCode(t, rec) != credentialCodeValidationError {
				t.Fatalf("status = %d body=%s, want 400 %s", rec.Code, rec.Body, credentialCodeValidationError)
			}
			credentialAssertNoEcho(t, rec.Body.String(), credentialFixtureUnverifiedEmail, credentialFixtureBadEmail)
		})
	}

	t.Run("store error answers 500 internal", func(t *testing.T) {
		t.Parallel()
		w := newCredentialWorld(t, nil)
		w.store.failResetLookup = errCredentialBroken
		rec := resendVerification(t, w, credentialFixtureUnverifiedEmail)
		if rec.Code != http.StatusInternalServerError || credentialProblemCode(t, rec) != credentialCodeInternal {
			t.Fatalf("status = %d body=%s, want 500 %s", rec.Code, rec.Body, credentialCodeInternal)
		}
	})
}

type badResendTokens struct {
	token string
	err   error
}

func (b badResendTokens) NewOpaqueToken() (string, error) { return b.token, b.err }

// Internal failures inside issue() (zero clock, invalid generated token) must
// answer 500 internal rather than 400 validation_error, while a malformed email
// still answers 400 validation_error.
func TestResendVerification_InternalIssueFailureAnswers500(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		clock  application.Clock
		tokens application.OpaqueTokenGen
	}{
		"zero clock": {
			clock:  &credentialClock{},
			tokens: &credentialSeqTokens{},
		},
		"empty generated token": {
			clock:  &credentialClock{t: credentialTestNow},
			tokens: badResendTokens{token: ""},
		},
		"control char generated token": {
			clock:  &credentialClock{t: credentialTestNow},
			tokens: badResendTokens{token: "bad\ntoken"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorld(t, nil)
			uc, err := application.NewResendVerificationUseCase(application.ResendVerificationDeps{
				Users:         credentialUsersRepo{s: w.store},
				Tx:            w.store,
				Hasher:        credentialPHCHasher{},
				Mail:          w.mail,
				Tokens:        tc.tokens,
				IDs:           application.UUIDGen{},
				Clock:         tc.clock,
				Render:        mailer.VerificationMessage,
				VerifyURLBase: credentialFixtureVerifyBase,
				Logger:        slog.New(slog.DiscardHandler),
			})
			if err != nil {
				t.Fatalf("NewResendVerificationUseCase: %v", err)
			}
			r := chi.NewRouter()
			httpapi.Mount(r, httpapi.Deps{
				RequireAccess: func(httproute.RouteSpec) func(http.Handler) http.Handler {
					return func(next http.Handler) http.Handler { return next }
				},
				RateLimits:         unlimitedRateLimits(),
				ResendVerification: uc,
			})
			w.router = r

			rec := resendVerification(t, w, credentialFixtureUnverifiedEmail)
			if rec.Code != http.StatusInternalServerError || credentialProblemCode(t, rec) != credentialCodeInternal {
				t.Fatalf("valid email internal failure: status = %d body=%s, want 500 %s", rec.Code, rec.Body, credentialCodeInternal)
			}

			badEmail := resendVerification(t, w, credentialFixtureBadEmail)
			if badEmail.Code != http.StatusBadRequest || credentialProblemCode(t, badEmail) != credentialCodeValidationError {
				t.Fatalf("invalid email: status = %d body=%s, want 400 %s", badEmail.Code, badEmail.Body, credentialCodeValidationError)
			}
		})
	}
}

// The limit counts an unknown email like a real one, so a 429 does not reveal
// an account either.
func TestResendVerification_IsRateLimitedPerAddressAndPerEmail(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		allowed int
		remote  func(attempt int) string
		email   func(attempt int) string
	}{
		"per address": {
			allowed: resendPerIP,
			remote:  func(int) string { return rateLimitClientA },
			email:   func(attempt int) string { return fmt.Sprintf("user%d@example.test", attempt) },
		},
		"per unverified email": {
			allowed: resendPerEmail, remote: attemptAddress,
			email: func(int) string { return credentialFixtureUnverifiedEmail },
		},
		"per unknown email": {
			allowed: resendPerEmail, remote: attemptAddress,
			email: func(int) string { return credentialFixtureUnknownEmail },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorldWithLimits(t, nil, newRouteRateLimits(t, fixedClock{t: authTestNow}, 0))
			for attempt := range tc.allowed {
				if rec := resendVerificationFrom(t, w, tc.remote(attempt), tc.email(attempt)); rec.Code != http.StatusAccepted {
					t.Fatalf("attempt %d: status %d body=%s, want 202", attempt+1, rec.Code, rec.Body)
				}
			}
			rec := resendVerificationFrom(t, w, tc.remote(tc.allowed), tc.email(tc.allowed))
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get(headerRetryAfter) == "" || problemCode(t, rec) != codeRateLimited {
				t.Fatalf("status %d Retry-After %q body=%s, want 429", rec.Code, rec.Header().Get(headerRetryAfter), rec.Body)
			}
		})
	}
}
