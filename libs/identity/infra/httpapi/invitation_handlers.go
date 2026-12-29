package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Invitation management routes of the active merchant. Each requires
// members.manage, stays open to pending merchants, and does not require
// step-up re-authentication.
var (
	// RouteListInvitations declares GET /v1/invitations.
	RouteListInvitations = httproute.RouteSpec{
		Method:               http.MethodGet,
		Pattern:              "/v1/invitations",
		TenantScope:          httproute.ScopeTenant,
		Access:               httproute.Merchant(string(domain.PermMembersManage)),
		AllowPendingMerchant: true,
	}
	// RouteCreateInvitation declares POST /v1/invitations.
	RouteCreateInvitation = httproute.RouteSpec{
		Method:               http.MethodPost,
		Pattern:              "/v1/invitations",
		TenantScope:          httproute.ScopeTenant,
		Access:               httproute.Merchant(string(domain.PermMembersManage)),
		AllowPendingMerchant: true,
	}
	// RouteRevokeInvitation declares POST /v1/invitations/{id}/revoke.
	RouteRevokeInvitation = httproute.RouteSpec{
		Method:               http.MethodPost,
		Pattern:              "/v1/invitations/{id}/revoke",
		TenantScope:          httproute.ScopeTenant,
		Access:               httproute.Merchant(string(domain.PermMembersManage)),
		AllowPendingMerchant: true,
	}
)

// Problem codes and fixed details of the invitation handlers. Details are
// fixed text and never echo emails, tokens, invitation ids or request bodies.
const (
	codeConflict              = "conflict"
	codeInvitationUnavailable = "invitation_unavailable"

	detailInvitationNotFound          = "invitation not found"
	detailInvitationUnavailable       = "the invitation is no longer pending"
	detailInvalidInvitationID         = "id must be a valid UUID"
	detailInvalidCreateInvitationBody = "the body must be a JSON object with a valid email and an assignable role"
)

// handleListInvitations returns the invitations of the caller's merchant,
// newest first, with status computed in precedence order by the use case.
func handleListInvitations(uc *application.ListInvitationsUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok || !principal.IsMerchant() {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}

		invitations, err := uc.Execute(r.Context(), principal.MerchantID)
		if err != nil {
			slog.LogAttrs(r.Context(), slog.LevelError, "invitations.list", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusOK, toContractInvitationList(invitations))
	}
}

// handleCreateInvitation creates a pending invitation for the caller's
// merchant and mails the single-use token after commit. A mail failure does
// not fail the request because the invitation is already committed.
func handleCreateInvitation(uc *application.InviteMemberUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok || !principal.IsMerchant() {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		acted, err := principal.Actor()
		if err != nil {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		email, role, ok := decodeCreateInvitationInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidCreateInvitationBody)
			return
		}

		inv, err := uc.Execute(r.Context(), application.InviteMemberInput{
			MerchantID: principal.MerchantID,
			Email:      email,
			Role:       role,
			Actor:      acted,
		})
		switch {
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidCreateInvitationBody)
			return
		case errors.Is(err, application.ErrInvitationConflict):
			problem(w, r, http.StatusConflict, codeConflict, application.DetailInvitationConflict)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "invitations.create", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusCreated, toContractInvitation(inv))
	}
}

// handleRevokeInvitation revokes a pending invitation belonging to the
// caller's merchant. Missing ids and foreign merchant ids both answer 404
// not_found without mutating state.
func handleRevokeInvitation(uc *application.RevokeInvitationUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok || !principal.IsMerchant() {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		acted, err := principal.Actor()
		if err != nil {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		invitationID, ok := parseInvitationIDParam(r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidInvitationID)
			return
		}

		inv, err := uc.Execute(r.Context(), application.RevokeInvitationInput{
			MerchantID:   principal.MerchantID,
			InvitationID: invitationID,
			Actor:        acted,
		})
		switch {
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidInvitationID)
			return
		case errors.Is(err, domain.ErrInvitationNotFound):
			problem(w, r, http.StatusNotFound, codeNotFound, detailInvitationNotFound)
			return
		case errors.Is(err, domain.ErrInvitationUnavailable):
			problem(w, r, http.StatusConflict, codeInvitationUnavailable, detailInvitationUnavailable)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "invitations.revoke", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusOK, toContractInvitation(inv))
	}
}

// ---------- strict request decoders ----------

// createInvitationRequestBody mirrors contracts.CreateInvitationRequest with a
// raw string Email field so openapi_types.Email.UnmarshalJSON cannot silently
// strip a display name or angle brackets before domain.CanonicalEmail rejects
// them.
type createInvitationRequestBody struct {
	Email string                         `json:"email"`
	Role  contracts.AssignableMemberRole `json:"role"`
}

func parseInvitationIDParam(r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, false
	}
	return id, true
}

func decodeCreateInvitationInput(w http.ResponseWriter, r *http.Request) (string, domain.Role, bool) {
	var body createInvitationRequestBody
	if !decodeStrictJSON(w, r, &body) {
		return "", "", false
	}
	email, ok := validateRequestEmail(body.Email)
	if !ok {
		return "", "", false
	}
	if !body.Role.Valid() {
		return "", "", false
	}
	return email, domain.Role(body.Role), true
}

// ---------- DTO mapping ----------

func toContractInvitationList(invitations []application.InvitationSummary) contracts.InvitationList {
	items := make([]contracts.Invitation, 0, len(invitations))
	for _, inv := range invitations {
		items = append(items, toContractInvitation(inv))
	}
	return contracts.InvitationList{Data: items}
}

func toContractInvitation(inv application.InvitationSummary) contracts.Invitation {
	return contracts.Invitation{
		Id:        openapi_types.UUID(inv.ID),
		Email:     openapi_types.Email(inv.Email),
		Role:      contracts.MemberRole(inv.Role),
		Status:    contracts.InvitationStatus(inv.Status),
		ExpiresAt: inv.ExpiresAt.UTC(),
		CreatedAt: inv.CreatedAt.UTC(),
	}
}
