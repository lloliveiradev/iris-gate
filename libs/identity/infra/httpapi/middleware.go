package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5/middleware"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Stable problem codes of the access middleware.
const (
	codeMissingCredentials       = "missing_credentials"
	codeInvalidCredentials       = "invalid_credentials"
	codeInvalidToken             = "invalid_token"
	codeRevoked                  = "revoked"
	codeMerchantNotFound         = "merchant_not_found"
	codeNoPrincipal              = "no_principal"
	codeWrongAudience            = "wrong_audience"
	codeInsufficientScope        = "insufficient_scope"
	codeMerchantNotActive        = "merchant_not_active"
	codeReauthenticationRequired = "reauthentication_required"
	codeInternal                 = "internal"
)

// Problem details. They are fixed texts: a detail built from the error would
// tell a caller whether a key prefix exists or why a token was refused.
const (
	detailMissingCredentials = "Authorization header missing or malformed"
	detailInvalidCredentials = "the API key is not valid"
	detailInvalidToken       = "the access token is not valid"
	detailRevoked            = "the API key was revoked"
	detailMerchantNotFound   = "the merchant of the API key was not found"
	detailNoPrincipal        = "principal missing from context"
	detailWrongAudience      = "the access token was issued for another audience"
	detailInsufficientScope  = "the credential does not hold the permission this route requires"
	detailMerchantNotActive  = "the merchant is not active"
	detailReauthentication   = "this route requires a recent password re-authentication"
	detailInternal           = "internal error"
)

// Authenticator turns the bearer credential of a request into a
// domain.Principal and enforces the access declaration of each route. It is
// the single entry of every protected route of apps/api.
type Authenticator struct {
	apiKeys      *application.AuthenticateAPIKeyUseCase
	accessTokens *application.AuthenticateAccessTokenUseCase
	clock        application.Clock
}

// NewAuthenticator wires the middleware. accessTokens may be nil while no
// signing key is configured: every access token then answers 401. A nil clock
// falls back to the system clock.
func NewAuthenticator(
	apiKeys *application.AuthenticateAPIKeyUseCase,
	accessTokens *application.AuthenticateAccessTokenUseCase,
	clock application.Clock,
) *Authenticator {
	if clock == nil {
		clock = application.SystemClock{}
	}
	return &Authenticator{apiKeys: apiKeys, accessTokens: accessTokens, clock: clock}
}

// authenticated is what either credential kind resolves to.
type authenticated struct {
	principal domain.Principal
	merchant  domain.Merchant
	profile   principalProfile
}

// principalProfile is how the caller is shown to itself on GET /v1/me. It
// takes no part in authorization and is never logged.
type principalProfile struct {
	// name is the name of the user or of the API key, empty when none is set.
	name string
	// email is empty for an API key.
	email string
}

// Authenticate reads `Authorization: Bearer <credential>` and puts the
// principal, and the merchant of a merchant principal, in the request
// context. The credential is a secret (`irk_`), restricted (`irr_`) or
// publishable (`ipk_`) API key, or an access token of either audience.
//
// It answers who the caller is, never what the caller may do:
//   - missing or malformed header → 401 missing_credentials
//   - invalid or expired API key → 401 invalid_credentials
//   - invalid access token, or one whose user, membership or staff record no
//     longer stands → 401 invalid_token
//   - revoked API key → 403 revoked
//
// Routes are mounted through RequireAccess, which runs it and then enforces
// the route declaration.
func (a *Authenticator) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok {
			problem(w, r, http.StatusUnauthorized, codeMissingCredentials, detailMissingCredentials)
			return
		}

		auth, err := a.resolve(r.Context(), token)
		if err != nil {
			rejectCredential(w, r, err)
			return
		}

		principal := auth.principal.WithRequestID(middleware.GetReqID(r.Context()))
		ctx := contextWithPrincipal(r.Context(), principal, auth.merchant)
		ctx = context.WithValue(ctx, ctxProfile, auth.profile)
		slog.LogAttrs(ctx, slog.LevelDebug, "auth.ok",
			slog.String("principal_type", string(principal.Type)),
			slog.String("principal_id", principal.ID.String()),
			slog.String("merchant_id", principal.MerchantID.String()),
		)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// resolve authenticates the credential by its shape: an API key scheme goes
// to the API key use case, anything else is an access token.
func (a *Authenticator) resolve(ctx context.Context, token string) (authenticated, error) {
	if domain.HasAPIKeyScheme(token) {
		if a.apiKeys == nil {
			return authenticated{}, domain.ErrAPIKeyInvalid
		}
		out, err := a.apiKeys.Execute(ctx, token)
		if err != nil {
			return authenticated{}, err
		}
		return authenticated{
			principal: out.Principal,
			merchant:  out.Merchant,
			profile:   principalProfile{name: out.APIKey.Name},
		}, nil
	}

	if a.accessTokens == nil {
		return authenticated{}, domain.ErrAccessTokenInvalid
	}
	out, err := a.accessTokens.Execute(ctx, token)
	if err != nil {
		return authenticated{}, err
	}
	return authenticated{
		principal: out.Principal,
		merchant:  out.Merchant,
		profile:   principalProfile{name: out.User.Name, email: out.User.Email},
	}, nil
}

func rejectCredential(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrAPIKeyInvalid):
		problem(w, r, http.StatusUnauthorized, codeInvalidCredentials, detailInvalidCredentials)
	case errors.Is(err, domain.ErrAccessTokenInvalid):
		problem(w, r, http.StatusUnauthorized, codeInvalidToken, detailInvalidToken)
	case errors.Is(err, domain.ErrAPIKeyRevoked):
		problem(w, r, http.StatusForbidden, codeRevoked, detailRevoked)
	case errors.Is(err, domain.ErrMerchantNotFound):
		problem(w, r, http.StatusUnauthorized, codeMerchantNotFound, detailMerchantNotFound)
	default:
		slog.LogAttrs(r.Context(), slog.LevelError, "auth.unhandled", slog.Any("err", err))
		problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
	}
}

// RequireAccess builds the middleware of one route from its declaration. A
// public route passes through. Every other route authenticates the caller and
// then checks, in this order:
//   - the audience and principal kind the route accepts → 403 wrong_audience
//   - the permission the route names → 403 insufficient_scope
//   - the merchant status → 403 merchant_not_active for a suspended merchant,
//     and for a pending one unless the route sets AllowPendingMerchant
//   - step-up, when the route sets RequireStepUp → 403 reauthentication_required
//
// A declaration it does not understand denies the request.
func (a *Authenticator) RequireAccess(spec httproute.RouteSpec) func(http.Handler) http.Handler {
	if spec.Access.Kind == httproute.AccessPublic {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return a.Authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal, ok := PrincipalFromContext(r.Context())
			if !ok {
				problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
				return
			}
			merchant, _ := MerchantFromContext(r.Context())
			if denied, ok := authorize(spec, principal, merchant.Status, a.clock.Now()); !ok {
				problem(w, r, http.StatusForbidden, denied.code, denied.detail)
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}

// denial is why a principal may not call a route.
type denial struct {
	code   string
	detail string
}

var (
	denyWrongAudience     = denial{codeWrongAudience, detailWrongAudience}
	denyInsufficientScope = denial{codeInsufficientScope, detailInsufficientScope}
	denyMerchantNotActive = denial{codeMerchantNotActive, detailMerchantNotActive}
	denyReauthentication  = denial{codeReauthenticationRequired, detailReauthentication}
)

// authorize decides whether the principal may call the route. merchantStatus
// is the status of the principal's merchant. It gates tenant-scoped routes
// only: a route on the caller's own account (sign-out, password change) stays
// open whatever the merchant status.
func authorize(spec httproute.RouteSpec, p domain.Principal, merchantStatus domain.MerchantStatus, now time.Time) (denial, bool) {
	if denied, ok := authorizeAccess(spec, p); !ok {
		return denied, false
	}
	if spec.TenantScope == httproute.ScopeTenant && !merchantMayCall(spec, merchantStatus) {
		return denyMerchantNotActive, false
	}
	if spec.RequireStepUp && !p.HasRecentAuth(now) {
		return denyReauthentication, false
	}
	return denial{}, true
}

// authorizeAccess checks the principal kind, the audience and the permission
// against the access rule of the route.
func authorizeAccess(spec httproute.RouteSpec, p domain.Principal) (denial, bool) {
	permission := domain.Permission(spec.Access.Permission)
	switch spec.Access.Kind {
	case httproute.AccessMerchant:
		return authorizeMerchantPrincipal(p, p.Can(permission))
	case httproute.AccessPlatform:
		if p.Type == domain.PrincipalUser {
			return denyWrongAudience, false
		}
		if !p.IsPlatform() || !p.Can(permission) {
			return denyInsufficientScope, false
		}
		return denial{}, true
	case httproute.AccessAuthenticated:
		// A publishable key is public: it calls only the routes that name one
		// of its permissions, never a route open to any principal.
		if spec.TenantScope == httproute.ScopeTenant {
			return authorizeMerchantPrincipal(p, !p.IsPublishableKey())
		}
		// Allow-list: a principal type added later stays out of self routes
		// until someone decides it belongs there.
		if spec.TenantScope == httproute.ScopeSelf &&
			(p.Type == domain.PrincipalUser || p.Type == domain.PrincipalPlatformUser) {
			return denial{}, true
		}
		return denyInsufficientScope, false
	default:
		return denyInsufficientScope, false
	}
}

// authorizeMerchantPrincipal admits a merchant user or API key that is
// allowed on the route. A platform user holds a token of the other audience.
func authorizeMerchantPrincipal(p domain.Principal, allowed bool) (denial, bool) {
	if p.IsPlatform() {
		return denyWrongAudience, false
	}
	if !p.IsMerchant() || !allowed {
		return denyInsufficientScope, false
	}
	return denial{}, true
}

// merchantMayCall applies the merchant status rule: an active merchant calls
// everything, a pending one only the routes that allow it, and a suspended or
// unknown status nothing.
func merchantMayCall(spec httproute.RouteSpec, status domain.MerchantStatus) bool {
	switch status {
	case domain.MerchantActive:
		return true
	case domain.MerchantPending:
		return spec.AllowPendingMerchant
	default:
		return false
	}
}

func bearerToken(r *http.Request) (string, bool) {
	const prefix = "Bearer "
	v := r.Header.Get("Authorization")
	if !strings.HasPrefix(v, prefix) {
		return "", false
	}
	tok := strings.TrimSpace(v[len(prefix):])
	if tok == "" {
		return "", false
	}
	return tok, true
}

// ---------- context ----------

type ctxKey int

const (
	ctxPrincipal ctxKey = iota
	ctxMerchant
	ctxProfile
)

func contextWithPrincipal(ctx context.Context, p domain.Principal, m domain.Merchant) context.Context {
	ctx = context.WithValue(ctx, ctxPrincipal, p)
	if p.IsMerchant() {
		ctx = context.WithValue(ctx, ctxMerchant, m)
	}
	return ctx
}

// PrincipalFromContext returns the principal the access middleware
// authenticated. Handlers read the merchant id from it, never from the
// request.
func PrincipalFromContext(ctx context.Context) (domain.Principal, bool) {
	p, ok := ctx.Value(ctxPrincipal).(domain.Principal)
	return p, ok
}

// MerchantFromContext returns the merchant of the authenticated merchant
// principal. There is none for a platform principal.
func MerchantFromContext(ctx context.Context) (domain.Merchant, bool) {
	m, ok := ctx.Value(ctxMerchant).(domain.Merchant)
	return m, ok
}
