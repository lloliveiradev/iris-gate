package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	openapi_types "github.com/oapi-codegen/runtime/types"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// RouteChangeMyName declares PATCH /v1/me: a signed-in user of either audience
// changing their own display name. It is ScopeSelf, so the status of the active
// merchant does not matter; API keys are refused with 403 insufficient_scope.
var RouteChangeMyName = httproute.RouteSpec{
	Method:      http.MethodPatch,
	Pattern:     "/v1/me",
	TenantScope: httproute.ScopeSelf,
	ScopeReason: "changes the caller's own name, which belongs to no merchant",
	Access:      httproute.Authenticated(),
}

// The detail is fixed text and never echoes the name.
const detailInvalidNameBody = "the body must be a JSON object with a name between 1 and 120 characters, without control or bidirectional characters"

// handleChangeMyName stores the caller's new display name and answers the
// caller as GET /v1/me shows it.
func handleChangeMyName(uc *application.ChangeMyNameUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok || !principal.IsUser() {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		name, ok := decodeChangeMyNameInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidNameBody)
			return
		}

		user, err := uc.Execute(r.Context(), application.ChangeMyNameInput{UserID: principal.ID, Name: name})
		switch {
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidNameBody)
			return
		case errors.Is(err, domain.ErrUserNotFound):
			// Disabled since the token was checked: the answer the next request
			// with this token gets.
			problem(w, r, http.StatusUnauthorized, codeInvalidToken, detailInvalidToken)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "me.change_name", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusOK, toContractUserPrincipal(user, principal.Audience))
	}
}

// decodeChangeMyNameInput applies the display name rules of sign-up.
func decodeChangeMyNameInput(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body contracts.ChangeMyNameRequest
	if !decodeStrictJSON(w, r, &body) {
		return "", false
	}
	return normalizeDisplayName(body.Name, maxSignUpNameLength)
}

// toContractUserPrincipal maps a user of either audience. The contract has one
// type for people, `user`; the audience tells a platform user apart.
func toContractUserPrincipal(user domain.User, tokenAudience domain.Audience) contracts.Principal {
	email := openapi_types.Email(user.Email)
	audience := contracts.TokenAudience(tokenAudience)
	return contracts.Principal{
		Type:     contracts.PrincipalType(domain.PrincipalUser),
		Id:       openapi_types.UUID(user.ID),
		Name:     &user.Name,
		Email:    &email,
		Audience: &audience,
	}
}
