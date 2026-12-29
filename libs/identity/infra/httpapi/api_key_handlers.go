package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// API key routes of the active merchant. Each requires api_keys.manage and
// stays open to pending merchants. Creating and rolling a key hand out a new
// credential, so they require recent password re-authentication (step-up);
// listing and revoking do not.
var (
	// RouteListAPIKeys declares GET /v1/api-keys.
	RouteListAPIKeys = httproute.RouteSpec{
		Method:               http.MethodGet,
		Pattern:              "/v1/api-keys",
		TenantScope:          httproute.ScopeTenant,
		Access:               httproute.Merchant(string(domain.PermAPIKeysManage)),
		AllowPendingMerchant: true,
	}
	// RouteCreateAPIKey declares POST /v1/api-keys.
	RouteCreateAPIKey = httproute.RouteSpec{
		Method:               http.MethodPost,
		Pattern:              "/v1/api-keys",
		TenantScope:          httproute.ScopeTenant,
		Access:               httproute.Merchant(string(domain.PermAPIKeysManage)),
		AllowPendingMerchant: true,
		RequireStepUp:        true,
	}
	// RouteRollAPIKey declares POST /v1/api-keys/{id}/roll.
	RouteRollAPIKey = httproute.RouteSpec{
		Method:               http.MethodPost,
		Pattern:              "/v1/api-keys/{id}/roll",
		TenantScope:          httproute.ScopeTenant,
		Access:               httproute.Merchant(string(domain.PermAPIKeysManage)),
		AllowPendingMerchant: true,
		RequireStepUp:        true,
	}
	// RouteRevokeAPIKey declares POST /v1/api-keys/{id}/revoke.
	RouteRevokeAPIKey = httproute.RouteSpec{
		Method:               http.MethodPost,
		Pattern:              "/v1/api-keys/{id}/revoke",
		TenantScope:          httproute.ScopeTenant,
		Access:               httproute.Merchant(string(domain.PermAPIKeysManage)),
		AllowPendingMerchant: true,
	}
)

// Fixed details of the API key handlers. They never echo request values: a
// caller may paste a key into any field.
const (
	detailAPIKeyNotFound          = "API key not found"
	detailInvalidAPIKeyID         = "id must be a valid UUID"
	detailInvalidCreateAPIKeyBody = "the body must be a JSON object with a kind, a name of 1 to 80 characters, scopes only for a restricted key, and an optional future expires_at"
	detailInvalidRollAPIKeyBody   = "the body must be empty or a JSON object with overlap_seconds between 0 and 604800"
	detailAPIKeyNotRollable       = "a revoked or expired API key cannot be rolled"
)

// maxRollOverlapSeconds is domain.MaxRollOverlap in the unit of the contract.
const maxRollOverlapSeconds = int(domain.MaxRollOverlap / time.Second)

// handleListAPIKeys returns the metadata of every API key of the caller's
// merchant, newest first.
func handleListAPIKeys(uc *application.ListAPIKeysUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok || !principal.IsMerchant() {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}

		keys, err := uc.Execute(r.Context(), principal.MerchantID)
		if err != nil {
			slog.LogAttrs(r.Context(), slog.LevelError, "api_keys.list", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusOK, toContractAPIKeyList(keys))
	}
}

// handleCreateAPIKey issues an API key for the caller's merchant and returns
// its token, which is shown only in this response.
func handleCreateAPIKey(uc *application.IssueAPIKeyUseCase, clock application.Clock) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, acted, ok := merchantActor(r)
		if !ok {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		var body contracts.CreateApiKeyRequest
		if !decodeStrictJSON(w, r, &body) {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidCreateAPIKeyBody)
			return
		}
		name, ok := normalizeDisplayName(body.Name, application.MaxAPIKeyNameRunes)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidCreateAPIKeyBody)
			return
		}
		var scopes []string
		if body.Scopes != nil {
			scopes = *body.Scopes
		}

		out, err := uc.Execute(r.Context(), application.IssueAPIKeyInput{
			MerchantID: principal.MerchantID,
			Kind:       domain.APIKeyKind(body.Kind),
			Name:       name,
			Scopes:     scopes,
			ExpiresAt:  body.ExpiresAt,
			Actor:      acted,
		})
		switch {
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidCreateAPIKeyBody)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "api_keys.create", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeIssuedAPIKey(w, application.SummarizeAPIKey(out.APIKey, clock.Now()), out.Token)
	}
}

// handleRollAPIKey replaces an API key of the caller's merchant and returns
// the successor's token, which is shown only in this response. A missing id
// and a key of another merchant both answer 404 not_found and change nothing.
func handleRollAPIKey(uc *application.RollAPIKeyUseCase, clock application.Clock) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, acted, ok := merchantActor(r)
		if !ok {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		keyID, ok := parseAPIKeyIDParam(r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidAPIKeyID)
			return
		}
		overlap, ok := decodeRollOverlap(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidRollAPIKeyBody)
			return
		}

		out, err := uc.Execute(r.Context(), application.RollAPIKeyInput{
			MerchantID: principal.MerchantID,
			KeyID:      keyID,
			Overlap:    overlap,
			Actor:      acted,
		})
		switch {
		case errors.Is(err, domain.ErrRollOverlapOutOfRange):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidRollAPIKeyBody)
			return
		case errors.Is(err, domain.ErrAPIKeyNotFound):
			problem(w, r, http.StatusNotFound, codeNotFound, detailAPIKeyNotFound)
			return
		case errors.Is(err, domain.ErrAPIKeyRevoked), errors.Is(err, domain.ErrAPIKeyExpired):
			problem(w, r, http.StatusConflict, codeInvalidStatusTransition, detailAPIKeyNotRollable)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "api_keys.roll", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeIssuedAPIKey(w, application.SummarizeAPIKey(out.Successor, clock.Now()), out.Token)
	}
}

// handleRevokeAPIKey revokes an API key of the caller's merchant. Revoking a
// revoked key returns it unchanged. A missing id and a key of another merchant
// both answer 404 not_found and change nothing.
func handleRevokeAPIKey(uc *application.RevokeAPIKeyUseCase, clock application.Clock) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, acted, ok := merchantActor(r)
		if !ok {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		keyID, ok := parseAPIKeyIDParam(r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidAPIKeyID)
			return
		}

		key, err := uc.Execute(r.Context(), application.RevokeAPIKeyInput{
			MerchantID: principal.MerchantID,
			KeyID:      keyID,
			Actor:      acted,
		})
		switch {
		case errors.Is(err, domain.ErrAPIKeyNotFound):
			problem(w, r, http.StatusNotFound, codeNotFound, detailAPIKeyNotFound)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "api_keys.revoke", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusOK, toContractAPIKey(application.SummarizeAPIKey(key, clock.Now())))
	}
}

// ---------- request decoding ----------

// merchantActor returns the merchant principal of the request and the audit
// actor it acts as.
func merchantActor(r *http.Request) (domain.Principal, actor.Actor, bool) {
	principal, ok := PrincipalFromContext(r.Context())
	if !ok || !principal.IsMerchant() {
		return domain.Principal{}, actor.Actor{}, false
	}
	acted, err := principal.Actor()
	if err != nil {
		return domain.Principal{}, actor.Actor{}, false
	}
	return principal, acted, true
}

func parseAPIKeyIDParam(r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, false
	}
	return id, true
}

// decodeRollOverlap reads the optional body of a roll. Without a body, or
// without overlap_seconds, it returns nil and the use case applies the default.
func decodeRollOverlap(w http.ResponseWriter, r *http.Request) (*time.Duration, bool) {
	// Read once through MaxBytesReader instead of trusting Content-Length
	// (which a chunked request omits) or buffering ahead of the size cap.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAuthBodyBytes))
	if err != nil || !utf8.Valid(raw) {
		return nil, false
	}
	if len(raw) == 0 {
		return nil, true
	}

	// Decode into a pointer so a JSON null is told apart from an empty object.
	var body *contracts.RollApiKeyRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || body == nil {
		return nil, false
	}
	var trailing struct{}
	if !errors.Is(decoder.Decode(&trailing), io.EOF) {
		return nil, false
	}
	if body.OverlapSeconds == nil {
		return nil, true
	}
	// Check the range before converting: a large number of seconds overflows
	// time.Duration and can wrap back into the valid range.
	seconds := *body.OverlapSeconds
	if seconds < 0 || seconds > maxRollOverlapSeconds {
		return nil, false
	}
	overlap := time.Duration(seconds) * time.Second
	return &overlap, true
}

// ---------- DTO mapping ----------

// writeIssuedAPIKey answers 201 with a new key and its token. The answer
// carries a credential, so it must not be cached.
func writeIssuedAPIKey(w http.ResponseWriter, key application.APIKeySummary, token string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, toContractIssuedAPIKey(key, token))
}

func toContractAPIKeyList(keys []application.APIKeySummary) contracts.ApiKeyList {
	items := make([]contracts.ApiKey, 0, len(keys))
	for _, key := range keys {
		items = append(items, toContractAPIKey(key))
	}
	return contracts.ApiKeyList{Data: items}
}

func toContractAPIKey(key application.APIKeySummary) contracts.ApiKey {
	var publishableKey *string
	if key.PublishableKey != "" {
		publishableKey = &key.PublishableKey
	}
	return contracts.ApiKey{
		Id:             openapi_types.UUID(key.ID),
		Kind:           contracts.ApiKeyKind(key.Kind),
		Name:           key.Name,
		Prefix:         key.Prefix,
		Scopes:         key.Scopes,
		Status:         contracts.ApiKeyStatus(key.Status),
		PublishableKey: publishableKey,
		CreatedAt:      key.CreatedAt.UTC(),
		ExpiresAt:      utcTime(key.ExpiresAt),
		LastUsedAt:     utcTime(key.LastUsedAt),
		RevokedAt:      utcTime(key.RevokedAt),
	}
}

// toContractIssuedAPIKey adds the one-time secret to the key's metadata. A
// publishable key has none: its public token is already in publishable_key.
func toContractIssuedAPIKey(key application.APIKeySummary, token string) contracts.IssuedApiKey {
	metadata := toContractAPIKey(key)
	issued := contracts.IssuedApiKey{
		Id:             metadata.Id,
		Kind:           metadata.Kind,
		Name:           metadata.Name,
		Prefix:         metadata.Prefix,
		Scopes:         metadata.Scopes,
		Status:         metadata.Status,
		PublishableKey: metadata.PublishableKey,
		CreatedAt:      metadata.CreatedAt,
		ExpiresAt:      metadata.ExpiresAt,
		LastUsedAt:     metadata.LastUsedAt,
		RevokedAt:      metadata.RevokedAt,
	}
	if key.Kind != domain.APIKeyPublishable {
		issued.Secret = &token
	}
	return issued
}

func utcTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	utc := t.UTC()
	return &utc
}
