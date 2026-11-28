package httpapi

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"
	"unicode/utf8"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// jwksScopeReason and selfScopeReason say why the routes below are outside
// tenant isolation.
const (
	jwksScopeReason = "public signing keys of the access tokens, no tenant data"
	selfScopeReason = "acts on the caller's own session, whatever merchant it is scoped to"
)

// RouteJWKS declares GET /.well-known/jwks.json: public, no credential.
var RouteJWKS = httproute.RouteSpec{
	Method:      http.MethodGet,
	Pattern:     "/.well-known/jwks.json",
	TenantScope: httproute.ScopePublic,
	ScopeReason: jwksScopeReason,
	Access:      httproute.Public(),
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

// JWKSPublisher renders the public JWK set at now, leaving out expired keys.
// *tokens.KeySet implements it.
type JWKSPublisher interface {
	JWKS(now time.Time) ([]byte, error)
}

// Problem codes and details of the auth handlers.
const (
	codeInvalidBody     = "invalid_body"
	detailInvalidBody   = "the body must be a JSON object with a password of at most 128 characters"
	detailWrongPassword = "the password is not valid"
	// maxPasswordLength mirrors ReauthenticateRequest.password.maxLength.
	maxPasswordLength = 128
	// maxReauthenticateBodyBytes bounds the body read before decoding.
	maxReauthenticateBodyBytes = 4 << 10
	// emptyJWKS is the document served while no signing key is configured:
	// nothing verifies, so every access token is refused.
	emptyJWKS = `{"keys":[]}`
)

// handleJWKS serves the public signing keys. Keys whose not_after has passed
// are left out; during a rotation the previous key stays listed until then.
func handleJWKS(keys JWKSPublisher, clock application.Clock) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := keys.JWKS(clock.Now())
		if errors.Is(err, tokens.ErrNoSigningKeys) {
			body, err = []byte(emptyJWKS), nil
		}
		if err != nil {
			slog.LogAttrs(r.Context(), slog.LevelError, "jwks.render", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}
		w.Header().Set("Content-Type", "application/json")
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
// unknown field, a password of 1 to maxPasswordLength characters. The decode
// error is not returned, so nothing of the body reaches a log or an answer.
func decodePassword(w http.ResponseWriter, r *http.Request) (string, bool) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReauthenticateBodyBytes))
	decoder.DisallowUnknownFields()
	var body contracts.ReauthenticateRequest
	if err := decoder.Decode(&body); err != nil || decoder.More() {
		return "", false
	}
	if body.Password == nil || *body.Password == "" || utf8.RuneCountInString(*body.Password) > maxPasswordLength {
		return "", false
	}
	return *body.Password, true
}
