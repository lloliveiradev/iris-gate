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

// Member routes of the active merchant. Each requires members.manage and stays
// open to pending merchants. Changing a role and transferring ownership require
// recent password re-authentication (step-up); removing a member does not.
var (
	// RouteListMembers declares GET /v1/members.
	RouteListMembers = httproute.RouteSpec{
		Method:               http.MethodGet,
		Pattern:              "/v1/members",
		TenantScope:          httproute.ScopeTenant,
		Access:               httproute.Merchant(string(domain.PermMembersManage)),
		AllowPendingMerchant: true,
	}
	// RouteChangeMemberRole declares PATCH /v1/members/{user_id}.
	RouteChangeMemberRole = httproute.RouteSpec{
		Method:               http.MethodPatch,
		Pattern:              "/v1/members/{user_id}",
		TenantScope:          httproute.ScopeTenant,
		Access:               httproute.Merchant(string(domain.PermMembersManage)),
		AllowPendingMerchant: true,
		RequireStepUp:        true,
	}
	// RouteRemoveMember declares DELETE /v1/members/{user_id}.
	RouteRemoveMember = httproute.RouteSpec{
		Method:               http.MethodDelete,
		Pattern:              "/v1/members/{user_id}",
		TenantScope:          httproute.ScopeTenant,
		Access:               httproute.Merchant(string(domain.PermMembersManage)),
		AllowPendingMerchant: true,
	}
	// RouteTransferOwnership declares POST /v1/members/transfer-ownership.
	RouteTransferOwnership = httproute.RouteSpec{
		Method:               http.MethodPost,
		Pattern:              "/v1/members/transfer-ownership",
		TenantScope:          httproute.ScopeTenant,
		Access:               httproute.Merchant(string(domain.PermMembersManage)),
		AllowPendingMerchant: true,
		RequireStepUp:        true,
	}
)

// RouteListMyMemberships declares GET /v1/me/memberships: a signed-in dashboard
// user on their own memberships. It is ScopeSelf, not ScopeTenant, so a user
// whose active merchant is suspended can still find another one to switch to.
// API keys are refused by the ScopeSelf rule; platform tokens are rejected with
// 403 wrong_audience in the handler.
var RouteListMyMemberships = httproute.RouteSpec{
	Method:      http.MethodGet,
	Pattern:     "/v1/me/memberships",
	TenantScope: httproute.ScopeSelf,
	ScopeReason: "lists the caller's own memberships, which span merchants",
	Access:      httproute.Authenticated(),
}

// Problem codes and fixed details of the member handlers. Details never echo
// emails, user ids or request bodies.
const (
	codeNotFound                = "not_found"
	codeCannotChangeOwner       = "cannot_change_owner"
	codeCannotRemoveOwner       = "cannot_remove_owner"
	codeOwnerMismatch           = "owner_mismatch"
	codeInvalidStatusTransition = "invalid_status_transition"

	detailMemberNotFound          = "member not found"
	detailInvalidMemberID         = "user_id must be a valid UUID"
	detailInvalidChangeRoleBody   = "the body must be a JSON object with an assignable role"
	detailInvalidTransferBody     = "the body must be a JSON object with a valid target_user_id"
	detailCannotChangeOwner       = "the owner role cannot be changed directly; transfer ownership instead"
	detailCannotRemoveOwner       = "the owner cannot be removed; transfer ownership first"
	detailOwnerMismatch           = "the merchant owner changed before this transfer completed"
	detailInvalidMemberTransition = "the membership cannot be changed in its current state"
)

// handleListMyMemberships returns the active memberships of the signed-in
// dashboard user, whatever the status of the merchant the session is on.
func handleListMyMemberships(uc *application.ListMyMembershipsUseCase) http.HandlerFunc {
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

		memberships, err := uc.Execute(r.Context(), application.ListMyMembershipsInput{Principal: principal})
		switch {
		case errors.Is(err, application.ErrInsufficientRole):
			problem(w, r, http.StatusForbidden, codeInsufficientScope, detailInsufficientScope)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "me.list_memberships", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusOK, toContractUserMembershipList(memberships))
	}
}

// handleListMembers returns the active members of the caller's merchant.
func handleListMembers(uc *application.ListMembersUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok || !principal.IsMerchant() {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}

		members, err := uc.Execute(r.Context(), application.ListMembersInput{Principal: principal})
		switch {
		case errors.Is(err, application.ErrInsufficientRole):
			problem(w, r, http.StatusForbidden, codeInsufficientScope, detailInsufficientScope)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "members.list", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusOK, toContractMemberList(members))
	}
}

// handleChangeMemberRole changes the role of an active member of the caller's
// merchant. Owner cannot be assigned here or demoted; ownership moves only
// through transfer-ownership.
func handleChangeMemberRole(uc *application.ChangeMemberRoleUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok || !principal.IsMerchant() {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		userID, ok := parseMemberUserIDParam(r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidMemberID)
			return
		}
		role, ok := decodeChangeMemberRoleInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidChangeRoleBody)
			return
		}

		member, err := uc.Execute(r.Context(), application.ChangeMemberRoleInput{
			Principal: principal,
			UserID:    userID,
			Role:      role,
		})
		switch {
		case errors.Is(err, application.ErrInsufficientRole):
			problem(w, r, http.StatusForbidden, codeInsufficientScope, detailInsufficientScope)
			return
		case errors.Is(err, domain.ErrMembershipNotFound):
			problem(w, r, http.StatusNotFound, codeNotFound, detailMemberNotFound)
			return
		case errors.Is(err, domain.ErrCannotChangeOwner):
			problem(w, r, http.StatusConflict, codeCannotChangeOwner, detailCannotChangeOwner)
			return
		case errors.Is(err, domain.ErrInvalidStatusTransition):
			problem(w, r, http.StatusConflict, codeInvalidStatusTransition, detailInvalidMemberTransition)
			return
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidChangeRoleBody)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "members.change_role", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusOK, toContractMember(member))
	}
}

// handleRemoveMember marks an active non-owner member removed.
func handleRemoveMember(uc *application.RemoveMemberUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok || !principal.IsMerchant() {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		userID, ok := parseMemberUserIDParam(r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidMemberID)
			return
		}

		err := uc.Execute(r.Context(), application.RemoveMemberInput{
			Principal: principal,
			UserID:    userID,
		})
		switch {
		case errors.Is(err, application.ErrInsufficientRole):
			problem(w, r, http.StatusForbidden, codeInsufficientScope, detailInsufficientScope)
			return
		case errors.Is(err, domain.ErrMembershipNotFound):
			problem(w, r, http.StatusNotFound, codeNotFound, detailMemberNotFound)
			return
		case errors.Is(err, domain.ErrCannotRemoveOwner):
			problem(w, r, http.StatusConflict, codeCannotRemoveOwner, detailCannotRemoveOwner)
			return
		case errors.Is(err, domain.ErrInvalidStatusTransition):
			problem(w, r, http.StatusConflict, codeInvalidStatusTransition, detailInvalidMemberTransition)
			return
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidMemberID)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "members.remove", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	}
}

// handleTransferOwnership transfers merchant ownership from the current owner
// to another active member. The use case rejects non-owners (including admins
// who hold members.manage) with ErrInsufficientRole, mapped to 403
// insufficient_scope (owner decision 14).
func handleTransferOwnership(uc *application.TransferOwnershipUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok || !principal.IsMerchant() {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		targetUserID, ok := decodeTransferOwnershipInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidTransferBody)
			return
		}

		err := uc.Execute(r.Context(), application.TransferOwnershipInput{
			Principal:    principal,
			TargetUserID: targetUserID,
		})
		switch {
		case errors.Is(err, application.ErrInsufficientRole):
			problem(w, r, http.StatusForbidden, codeInsufficientScope, detailInsufficientScope)
			return
		case errors.Is(err, domain.ErrMembershipNotFound):
			problem(w, r, http.StatusNotFound, codeNotFound, detailMemberNotFound)
			return
		case errors.Is(err, domain.ErrOwnerMismatch):
			problem(w, r, http.StatusConflict, codeOwnerMismatch, detailOwnerMismatch)
			return
		case errors.Is(err, domain.ErrInvalidStatusTransition), errors.Is(err, domain.ErrMerchantOwnerExists):
			problem(w, r, http.StatusConflict, codeInvalidStatusTransition, detailInvalidMemberTransition)
			return
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidTransferBody)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "members.transfer_ownership", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	}
}

// ---------- strict request decoders ----------

func parseMemberUserIDParam(r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "user_id"))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, false
	}
	return id, true
}

func decodeChangeMemberRoleInput(w http.ResponseWriter, r *http.Request) (domain.Role, bool) {
	var body contracts.ChangeMemberRoleRequest
	if !decodeStrictJSON(w, r, &body) {
		return "", false
	}
	if !body.Role.Valid() {
		return "", false
	}
	return domain.Role(body.Role), true
}

func decodeTransferOwnershipInput(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	var body contracts.TransferOwnershipRequest
	if !decodeStrictJSON(w, r, &body) {
		return uuid.Nil, false
	}
	targetID := uuid.UUID(body.TargetUserId)
	if targetID == uuid.Nil {
		return uuid.Nil, false
	}
	return targetID, true
}

// ---------- DTO mapping ----------

// toContractUserMembershipList never leaves Data nil, which would encode as null.
func toContractUserMembershipList(memberships []application.UserMembership) contracts.UserMembershipList {
	items := make([]contracts.UserMembership, 0, len(memberships))
	for _, m := range memberships {
		items = append(items, contracts.UserMembership{
			MerchantId:     openapi_types.UUID(m.MerchantID),
			LegalName:      m.LegalName,
			MerchantStatus: contracts.MerchantStatus(m.MerchantStatus),
			Role:           contracts.MemberRole(m.Role),
		})
	}
	return contracts.UserMembershipList{Data: items}
}

func toContractMemberList(members []application.Member) contracts.MemberList {
	items := make([]contracts.Member, 0, len(members))
	for _, m := range members {
		items = append(items, toContractMember(m))
	}
	return contracts.MemberList{Data: items}
}

func toContractMember(m application.Member) contracts.Member {
	return contracts.Member{
		UserId:    openapi_types.UUID(m.UserID),
		Name:      m.Name,
		Email:     openapi_types.Email(m.Email),
		Role:      contracts.MemberRole(m.Role),
		Status:    contracts.MemberStatus(m.Status),
		CreatedAt: m.CreatedAt.UTC(),
	}
}
