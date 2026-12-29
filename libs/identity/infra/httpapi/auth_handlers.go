package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Scope reasons for the auth routes that sit outside tenant isolation.
const (
	jwksScopeReason    = "public signing keys of the access tokens, no tenant data"
	loginScopeReason   = "authenticates email and password before a session or tenant context exists"
	refreshScopeReason = "rotates an opaque refresh token before an access token or tenant context exists"
	selfScopeReason    = "acts on the caller's own session, whatever merchant it is scoped to"
)

// RouteJWKS declares GET /.well-known/jwks.json: public, no credential.
var RouteJWKS = httproute.RouteSpec{
	Method:      http.MethodGet,
	Pattern:     "/.well-known/jwks.json",
	TenantScope: httproute.ScopePublic,
	ScopeReason: jwksScopeReason,
	Access:      httproute.Public(),
}

// RouteLogin declares POST /v1/auth/login: public, signs in with email and
// password and opens a session.
var RouteLogin = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/auth/login",
	TenantScope: httproute.ScopePublic,
	ScopeReason: loginScopeReason,
	Access:      httproute.Public(),
}

// RouteRefresh declares POST /v1/auth/refresh: public, exchanges an opaque
// refresh token for a rotated token pair.
var RouteRefresh = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/auth/refresh",
	TenantScope: httproute.ScopePublic,
	ScopeReason: refreshScopeReason,
	Access:      httproute.Public(),
}

// RouteLogout declares POST /v1/auth/logout: a signed-in user (dashboard or
// platform) revoking the refresh-token family of the current session.
var RouteLogout = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/auth/logout",
	TenantScope: httproute.ScopeSelf,
	ScopeReason: selfScopeReason,
	Access:      httproute.Authenticated(),
}

// RouteReauthenticate declares POST /v1/auth/reauthenticate: a signed-in user
// (dashboard or platform) on their own session. API keys are refused, since
// they have no password to prove.
var RouteReauthenticate = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/auth/reauthenticate",
	TenantScope: httproute.ScopeSelf,
	ScopeReason: selfScopeReason,
	Access:      httproute.Authenticated(),
}

// RouteSwitchMerchant declares POST /v1/auth/switch-merchant: a signed-in
// dashboard user moving the current session to another active membership.
// API keys are refused by the ScopeSelf rule; platform tokens are rejected
// with 403 wrong_audience in the handler.
var RouteSwitchMerchant = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/auth/switch-merchant",
	TenantScope: httproute.ScopeSelf,
	ScopeReason: selfScopeReason,
	Access:      httproute.Authenticated(),
}

// JWKSPublisher renders the public JWK set at now, leaving out expired keys.
// *tokens.KeySet implements it.
type JWKSPublisher interface {
	JWKS(now time.Time) ([]byte, error)
}

// Problem codes, fixed details and input bounds of the auth handlers.
const (
	codeInvalidBody                 = "invalid_body"
	codeRefreshTokenReused          = "refresh_token_reused"
	codeConcurrentRefresh           = "concurrent_refresh"
	detailInvalidBody               = "the body must be a JSON object with a password of at most 128 characters"
	detailWrongPassword             = "the password is not valid"
	detailInvalidLoginBody          = "the body must be a JSON object with a valid email, password, optional audience and optional merchant_id"
	detailInvalidLoginCredentials   = "email or password is not valid"
	detailInvalidRefreshBody        = "the body must be a JSON object with a refresh_token between 16 and 512 characters"
	detailInvalidRefreshToken       = "the refresh token is not valid"
	detailRefreshTokenReused        = "the refresh token was already used or revoked"
	detailConcurrentRefresh         = "a refresh for this token is already complete; retry with the current session"
	detailInvalidSwitchMerchantBody = "the body must be a JSON object with a valid target_merchant_id different from the current merchant"
	detailSwitchMerchantNotFound    = "merchant not found"
	// maxPasswordLength mirrors LoginRequest.password and ReauthenticateRequest.password maxLength.
	maxPasswordLength = 128
	// maxEmailLength bounds email inputs per RFC 5321.
	maxEmailLength = 254
	// minRefreshTokenLength and maxRefreshTokenLength mirror RefreshRequest.refresh_token bounds.
	minRefreshTokenLength = 16
	maxRefreshTokenLength = 512
	// maxAuthBodyBytes bounds auth request bodies before decoding.
	maxAuthBodyBytes = 4 << 10
	// jwksCacheControl is the Cache-Control of a JWKS document that lists keys (ADR-0006 §4).
	jwksCacheControl = "public, max-age=300"
	// jwksEmptyCacheControl is the Cache-Control of the empty key set served when no signing key is configured.
	jwksEmptyCacheControl = "no-store"
	// emptyJWKS is the document served while no signing key is configured:
	// nothing verifies, so every access token is refused.
	emptyJWKS = `{"keys":[]}`
)

// handleJWKS serves the public signing keys. Keys whose not_after has passed
// are left out; during a rotation the previous key stays listed until then.
func handleJWKS(keys JWKSPublisher, clock application.Clock) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cacheControl := jwksCacheControl
		body, err := keys.JWKS(clock.Now())
		if errors.Is(err, tokens.ErrNoSigningKeys) {
			body, err = []byte(emptyJWKS), nil
			cacheControl = jwksEmptyCacheControl
		}
		if err != nil {
			slog.LogAttrs(r.Context(), slog.LevelError, "jwks.render", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", cacheControl)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}
}

// handleReauthenticate proves the password of the current user again and
// answers a fresh access token whose auth_time is now.
func handleReauthenticate(uc *application.ReauthenticateUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		password, ok := decodePassword(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeInvalidBody, detailInvalidBody)
			return
		}

		out, err := uc.Execute(r.Context(), application.ReauthenticateInput{Principal: principal, Password: password})
		switch {
		case errors.Is(err, domain.ErrInvalidCredentials):
			problem(w, r, http.StatusUnauthorized, codeInvalidCredentials, detailWrongPassword)
			return
		case errors.Is(err, domain.ErrAccessTokenInvalid):
			problem(w, r, http.StatusUnauthorized, codeInvalidToken, detailInvalidToken)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "auth.reauthenticate", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		// A token answer must not be cached (RFC 6749 section 5.1).
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, contracts.AccessToken{
			AccessToken: out.AccessToken,
			TokenType:   contracts.AccessTokenTokenTypeBearer,
			ExpiresIn:   int(out.ExpiresIn / time.Second),
			AuthTime:    out.AuthTime,
		})
	}
}

// decodePassword reads ReauthenticateRequest strictly: one JSON object, no
// unknown field, no trailing tokens, a password of 1 to maxPasswordLength
// characters. The decode error is not returned, so nothing of the body
// reaches a log or an answer.
func decodePassword(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body contracts.ReauthenticateRequest
	if !decodeStrictJSON(w, r, &body) {
		return "", false
	}
	if body.Password == nil || *body.Password == "" || utf8.RuneCountInString(*body.Password) > maxPasswordLength {
		return "", false
	}
	return *body.Password, true
}

// handleLogin authenticates email and password and opens a session (access JWT
// plus rotating opaque refresh token). Every credential or account-state
// refusal maps to the same 401 invalid_credentials problem so callers cannot
// enumerate accounts.
func handleLogin(uc *application.LoginUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, ok := decodeLoginInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidLoginBody)
			return
		}

		out, err := uc.Execute(r.Context(), in)
		switch {
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidLoginBody)
			return
		case errors.Is(err, domain.ErrInvalidCredentials):
			problem(w, r, http.StatusUnauthorized, codeInvalidCredentials, detailInvalidLoginCredentials)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "auth.login", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeTokenPair(w, out)
	}
}

// handleRefresh exchanges an opaque refresh token for a rotated token pair
// (ADR-0005). A token rotated within the grace window converges on the cached
// pair or answers 409 concurrent_refresh without revoking the family; reuse
// outside the grace window or on a revoked family answers 401
// refresh_token_reused per the OpenAPI contract.
func handleRefresh(uc *application.RefreshSessionUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, ok := decodeRefreshInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidRefreshBody)
			return
		}

		out, err := uc.Execute(r.Context(), in)
		switch {
		case errors.Is(err, domain.ErrRefreshTokenReused):
			problem(w, r, http.StatusUnauthorized, codeRefreshTokenReused, detailRefreshTokenReused)
			return
		case errors.Is(err, domain.ErrRefreshTokenInvalid), errors.Is(err, domain.ErrSessionRevoked):
			problem(w, r, http.StatusUnauthorized, codeInvalidToken, detailInvalidRefreshToken)
			return
		case errors.Is(err, domain.ErrConcurrentRefresh):
			problem(w, r, http.StatusConflict, codeConcurrentRefresh, detailConcurrentRefresh)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "auth.refresh", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeTokenPair(w, out)
	}
}

// handleLogout revokes the refresh-token family of the signed-in caller's
// current session (sid claim). Calling it twice is idempotent and answers 204.
func handleLogout(uc *application.LogoutUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}

		err := uc.Execute(r.Context(), application.LogoutInput{Principal: principal})
		switch {
		case errors.Is(err, domain.ErrAccessTokenInvalid):
			problem(w, r, http.StatusUnauthorized, codeInvalidToken, detailInvalidToken)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "auth.logout", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	}
}

// handleSwitchMerchant moves a live dashboard session to another active
// membership of the caller, revoking the old refresh-token family and issuing
// a new TokenPair bound to the target merchant.
func handleSwitchMerchant(uc *application.SwitchMerchantUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		if principal.IsPlatform() {
			problem(w, r, http.StatusForbidden, codeWrongAudience, detailWrongAudience)
			return
		}
		targetMerchantID, ok := decodeSwitchMerchantInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidSwitchMerchantBody)
			return
		}

		out, err := uc.Execute(r.Context(), application.SwitchMerchantInput{
			Principal:        principal,
			TargetMerchantID: targetMerchantID,
		})
		switch {
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidSwitchMerchantBody)
			return
		case errors.Is(err, domain.ErrAccessTokenInvalid):
			problem(w, r, http.StatusUnauthorized, codeInvalidToken, detailInvalidToken)
			return
		case errors.Is(err, domain.ErrMembershipNotFound):
			problem(w, r, http.StatusNotFound, codeNotFound, detailSwitchMerchantNotFound)
			return
		case errors.Is(err, application.ErrMerchantNotActive):
			problem(w, r, http.StatusForbidden, codeMerchantNotActive, detailMerchantNotActive)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "auth.switch_merchant", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeTokenPair(w, application.SessionTokens{
			AccessToken:          out.AccessToken,
			AccessTokenExpiresIn: out.ExpiresIn,
			AuthTime:             out.AuthTime,
			RefreshToken:         out.RefreshToken,
		})
	}
}

func writeTokenPair(w http.ResponseWriter, out application.SessionTokens) {
	// A token answer must not be cached (RFC 6749 section 5.1).
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, contracts.TokenPair{
		AccessToken:  out.AccessToken,
		TokenType:    contracts.TokenPairTokenTypeBearer,
		ExpiresIn:    int(out.AccessTokenExpiresIn / time.Second),
		AuthTime:     out.AuthTime.UTC(),
		RefreshToken: out.RefreshToken,
	})
}

// decodeStrictJSON decodes a single UTF-8 JSON object within maxAuthBodyBytes,
// refusing invalid UTF-8, unknown fields and any trailing tokens. The decode
// error is never returned so credentials in malformed bodies never reach logs
// or responses.
func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAuthBodyBytes))
	if err != nil || !utf8.Valid(raw) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return false
	}
	var trailing struct{}
	return errors.Is(decoder.Decode(&trailing), io.EOF)
}

// loginRequestBody mirrors contracts.LoginRequest with a raw string Email
// field: openapi_types.Email would strip a display name, so the handler would
// sign in to another email than the one EmailSubject counted.
type loginRequestBody struct {
	Audience   *contracts.TokenAudience `json:"audience,omitempty"`
	Email      string                   `json:"email"`
	MerchantID *uuid.UUID               `json:"merchant_id,omitempty"`
	Password   *string                  `json:"password,omitempty"`
}

func decodeLoginInput(w http.ResponseWriter, r *http.Request) (application.LoginInput, bool) {
	var body loginRequestBody
	if !decodeStrictJSON(w, r, &body) {
		return application.LoginInput{}, false
	}
	email := strings.TrimSpace(body.Email)
	if !isValidLoginEmail(email) {
		return application.LoginInput{}, false
	}
	if body.Password == nil || *body.Password == "" || utf8.RuneCountInString(*body.Password) > maxPasswordLength {
		return application.LoginInput{}, false
	}
	audience := domain.AudienceDashboard
	if body.Audience != nil {
		if !body.Audience.Valid() {
			return application.LoginInput{}, false
		}
		audience = domain.Audience(*body.Audience)
	}
	var merchantID uuid.UUID
	if body.MerchantID != nil {
		merchantID = *body.MerchantID
		if merchantID == uuid.Nil {
			return application.LoginInput{}, false
		}
	}
	if audience == domain.AudiencePlatform && merchantID != uuid.Nil {
		return application.LoginInput{}, false
	}
	return application.LoginInput{
		Email:      email,
		Password:   *body.Password,
		Audience:   audience,
		MerchantID: merchantID,
	}, true
}

func decodeRefreshInput(w http.ResponseWriter, r *http.Request) (application.RefreshSessionInput, bool) {
	var body contracts.RefreshRequest
	if !decodeStrictJSON(w, r, &body) {
		return application.RefreshSessionInput{}, false
	}
	n := utf8.RuneCountInString(body.RefreshToken)
	if n < minRefreshTokenLength || n > maxRefreshTokenLength {
		return application.RefreshSessionInput{}, false
	}
	return application.RefreshSessionInput{RefreshToken: body.RefreshToken}, true
}

func decodeSwitchMerchantInput(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	var body contracts.SwitchMerchantRequest
	if !decodeStrictJSON(w, r, &body) {
		return uuid.Nil, false
	}
	targetID := uuid.UUID(body.TargetMerchantId)
	if targetID == uuid.Nil {
		return uuid.Nil, false
	}
	return targetID, true
}

func isValidLoginEmail(email string) bool {
	if email == "" || len(email) > maxEmailLength || strings.ContainsAny(email, " \t\r\n") {
		return false
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return false
	}
	local, host, ok := strings.Cut(addr.Address, "@")
	return ok && local != "" && strings.Contains(host, ".") && !strings.HasPrefix(host, ".") && !strings.HasSuffix(host, ".")
}
