package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/infra/ratelimit"
)

const (
	rateLimitWindow = time.Minute

	// Requests one address may make per rateLimitWindow on the routes without a
	// setting of their own.
	passwordResetPerMinute        = 5
	passwordResetConfirmPerMinute = 10
	resendVerificationPerMinute   = 5
	acceptInvitationPerMinute     = 10
	currentPasswordPerMinute      = 10

	// accountLimitFactor is how many times the per-IP limit one account (an
	// email, an invitation, a user) may receive from all addresses together. It
	// is above 1 so a single address, which stops at its own limit first, cannot
	// lock the owner of the account out.
	accountLimitFactor = 2
)

// RateLimitsConfig is what NewRateLimits needs.
type RateLimitsConfig struct {
	// NewLimiter builds the limiter of one rule. It is called once per rule: a
	// limiter bounds the keys it holds, so on a shared one a flood of keys on
	// one rule could evict a caller that another rule has refused.
	NewLimiter func() application.RateLimiter
	ClientIP   *ratelimit.ClientIPResolver
	// LoginPerMinute and SignUpPerMinute are the requests one address may make
	// per minute. One email may receive twice as many.
	LoginPerMinute  int
	SignUpPerMinute int
}

// RateLimits holds the rate-limit middleware of each route that verifies or
// stores a password, or sends mail on behalf of an anonymous caller. Mount does not register such a route while its limit is nil.
type RateLimits struct {
	SignUp               func(http.Handler) http.Handler
	ResendVerification   func(http.Handler) http.Handler
	Login                func(http.Handler) http.Handler
	RequestPasswordReset func(http.Handler) http.Handler
	ConfirmPasswordReset func(http.Handler) http.Handler
	AcceptInvitation     func(http.Handler) http.Handler
	// ChangePassword and Reauthenticate run behind the access middleware, which
	// they need to count per user.
	ChangePassword func(http.Handler) http.Handler
	Reauthenticate func(http.Handler) http.Handler
}

// NewRateLimits builds the limits of every rate-limited route. Each route
// counts per address first and then, when the request names one, per account.
// It fails with application.ErrInvalidRateLimit for a limit below one request.
func NewRateLimits(cfg RateLimitsConfig) (RateLimits, error) {
	var errs []error
	rule := func(name string, perMinute int, subject RateLimitSubject) RateLimitRule {
		limit, err := application.NewRateLimit(perMinute, rateLimitWindow)
		if err != nil {
			errs = append(errs, fmt.Errorf("rate limit %s: %w", name, err))
		}
		return RateLimitRule{Name: name, Limit: limit, Limiter: cfg.NewLimiter(), Subject: subject}
	}
	clientIP := ClientIPSubject(cfg.ClientIP)
	perIPAndAccount := func(route string, perMinute int, account string, subject RateLimitSubject) func(http.Handler) http.Handler {
		return RateLimit(
			rule(route+"_ip", perMinute, clientIP),
			rule(route+"_"+account, accountLimitFactor*perMinute, subject),
		)
	}

	// Both routes check the current password of the user, so they share the
	// rules and their counters: alternating between them earns no extra guesses.
	currentPassword := perIPAndAccount("current_password", currentPasswordPerMinute, "user", principalSubject)

	limits := RateLimits{
		SignUp:               perIPAndAccount("signup", cfg.SignUpPerMinute, "email", EmailSubject()),
		ResendVerification:   perIPAndAccount("resend_verification", resendVerificationPerMinute, "email", EmailSubject()),
		Login:                perIPAndAccount("login", cfg.LoginPerMinute, "email", EmailSubject()),
		RequestPasswordReset: perIPAndAccount("password_reset", passwordResetPerMinute, "email", EmailSubject()),
		// The confirm body names no account, and the handler hashes the new
		// password before it checks the token.
		ConfirmPasswordReset: RateLimit(rule("password_reset_confirm_ip", passwordResetConfirmPerMinute, clientIP)),
		AcceptInvitation:     perIPAndAccount("accept_invitation", acceptInvitationPerMinute, "invitation", invitationSubject),
		ChangePassword:       currentPassword,
		Reauthenticate:       currentPassword,
	}
	if err := errors.Join(errs...); err != nil {
		return RateLimits{}, err
	}
	return limits, nil
}

// invitationSubject counts requests per invitation, which stands for the
// invited email: the request does not carry it. The token is a secret, so only
// its digest reaches the limiter.
func invitationSubject(r *http.Request) (string, bool) {
	token := chi.URLParam(r, invitationTokenParam)
	return application.HashInvitationToken(token), token != ""
}

// principalSubject counts requests per authenticated principal.
func principalSubject(r *http.Request) (string, bool) {
	p, ok := PrincipalFromContext(r.Context())
	return p.ID.String(), ok
}
