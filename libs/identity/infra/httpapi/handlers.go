// Package httpapi exposes Identity as chi handlers.
//
// The translation between the OpenAPI-generated DTOs (libs/contracts/...) and
// domain objects lives here. apps/api only composes.
package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// RouteMe declares GET /v1/me: any merchant principal except a publishable
// key, open to a merchant that is still pending.
var RouteMe = httproute.RouteSpec{
	Method:               http.MethodGet,
	Pattern:              "/v1/me",
	TenantScope:          httproute.ScopeTenant,
	Access:               httproute.Authenticated(),
	AllowPendingMerchant: true,
}

// Routes returns the declaration of every route Mount registers. apps/api
// collects it into the route registry.
func Routes() []httproute.RouteSpec {
	return []httproute.RouteSpec{
		RouteMe,
		RouteChangeMyName,
		RouteJWKS,
		RouteSignUp,
		RouteVerifyEmail,
		RouteResendVerification,
		RouteLogin,
		RouteRefresh,
		RouteLogout,
		RouteRequestPasswordReset,
		RouteConfirmPasswordReset,
		RouteChangePassword,
		RouteReauthenticate,
		RouteSwitchMerchant,
		RouteListMyMemberships,
		RouteListMembers,
		RouteChangeMemberRole,
		RouteRemoveMember,
		RouteTransferOwnership,
		RouteListInvitations,
		RouteCreateInvitation,
		RouteRevokeInvitation,
		RouteAcceptInvitation,
		RouteListAPIKeys,
		RouteCreateAPIKey,
		RouteRollAPIKey,
		RouteRevokeAPIKey,
		RouteListAuditEvents,
		RouteListPlatformMerchants,
		RouteCreatePlatformMerchant,
		RouteApproveMerchant,
		RouteSuspendMerchant,
		RouteReactivateMerchant,
	}
}

// Deps groups what the handlers consume. The operator CLI (apps/api/cmd/irisctl)
// remains for out-of-band merchant creation and API key management.
type Deps struct {
	// RequireAccess builds the access middleware of a route from its
	// declaration (Authenticator.RequireAccess in production).
	RequireAccess httproute.Guard
	// RateLimits slows down guessing on the credential routes (NewRateLimits in
	// production). A route it names is not mounted while its limit is nil.
	RateLimits RateLimits
	// JWKS publishes the public signing keys (*tokens.KeySet in production).
	// Without it GET /.well-known/jwks.json is not mounted.
	JWKS JWKSPublisher
	// SignUp serves POST /v1/auth/signup. Without it the route is not mounted.
	SignUp *application.SignUpUseCase
	// VerifyEmail serves POST /v1/auth/verify-email. Without it the route is not
	// mounted.
	VerifyEmail *application.VerifyEmailUseCase
	// ResendVerification serves POST /v1/auth/resend-verification. Without it
	// the route is not mounted.
	ResendVerification *application.ResendVerificationUseCase
	// Login serves POST /v1/auth/login. Without it the route is not mounted.
	Login *application.LoginUseCase
	// RefreshSession serves POST /v1/auth/refresh. Without it the route is not
	// mounted.
	RefreshSession *application.RefreshSessionUseCase
	// Logout serves POST /v1/auth/logout. Without it the route is not mounted.
	Logout *application.LogoutUseCase
	// RequestPasswordReset serves POST /v1/auth/password-reset. Without it the
	// route is not mounted.
	RequestPasswordReset *application.RequestPasswordResetUseCase
	// ConfirmPasswordReset serves POST /v1/auth/password-reset/confirm. Without
	// it the route is not mounted.
	ConfirmPasswordReset *application.ConfirmPasswordResetUseCase
	// ChangePassword serves POST /v1/auth/password-change. Without it the route
	// is not mounted.
	ChangePassword *application.ChangePasswordUseCase
	// Reauthenticate serves step-up. Without it POST /v1/auth/reauthenticate
	// is not mounted.
	Reauthenticate *application.ReauthenticateUseCase
	// SwitchMerchant serves POST /v1/auth/switch-merchant. Without it the
	// route is not mounted.
	SwitchMerchant *application.SwitchMerchantUseCase
	// ChangeMyName serves PATCH /v1/me. Without it the route is not mounted.
	ChangeMyName *application.ChangeMyNameUseCase
	// ListMyMemberships serves GET /v1/me/memberships. Without it the route is
	// not mounted.
	ListMyMemberships *application.ListMyMembershipsUseCase
	// ListMembers serves GET /v1/members. Without it the route is not mounted.
	ListMembers *application.ListMembersUseCase
	// ChangeMemberRole serves PATCH /v1/members/{user_id}. Without it the
	// route is not mounted.
	ChangeMemberRole *application.ChangeMemberRoleUseCase
	// RemoveMember serves DELETE /v1/members/{user_id}. Without it the route
	// is not mounted.
	RemoveMember *application.RemoveMemberUseCase
	// TransferOwnership serves POST /v1/members/transfer-ownership. Without it
	// the route is not mounted.
	TransferOwnership *application.TransferOwnershipUseCase
	// ListInvitations serves GET /v1/invitations. Without it the route is not
	// mounted.
	ListInvitations *application.ListInvitationsUseCase
	// CreateInvitation serves POST /v1/invitations. Without it the route is
	// not mounted.
	CreateInvitation *application.InviteMemberUseCase
	// RevokeInvitation serves POST /v1/invitations/{id}/revoke. Without it the
	// route is not mounted.
	RevokeInvitation *application.RevokeInvitationUseCase
	// AcceptInvitation serves POST /v1/invitations/{token}/accept. Without it,
	// or without InvitationSessions, the route is not mounted.
	AcceptInvitation *application.AcceptInvitationUseCase
	// InvitationSessions reads the optional bearer token of an accept request.
	InvitationSessions *InvitationSessionResolver
	// ListAPIKeys serves GET /v1/api-keys. Without it the route is not mounted.
	ListAPIKeys *application.ListAPIKeysUseCase
	// CreateAPIKey serves POST /v1/api-keys. Without it the route is not
	// mounted.
	CreateAPIKey *application.IssueAPIKeyUseCase
	// RollAPIKey serves POST /v1/api-keys/{id}/roll. Without it the route is
	// not mounted.
	RollAPIKey *application.RollAPIKeyUseCase
	// RevokeAPIKey serves POST /v1/api-keys/{id}/revoke. Without it the route
	// is not mounted.
	RevokeAPIKey *application.RevokeAPIKeyUseCase
	// ListAuditEvents serves GET /v1/audit-events. Without it the route is not
	// mounted.
	ListAuditEvents *application.ListAuditEventsUseCase
	// ListPlatformMerchants serves GET /v1/platform/merchants. Without it the
	// route is not mounted.
	ListPlatformMerchants *application.ListPlatformMerchantsUseCase
	// CreatePlatformMerchant serves POST /v1/platform/merchants. Without it the
	// route is not mounted.
	CreatePlatformMerchant *application.CreatePlatformMerchantUseCase
	// ApproveMerchant serves POST /v1/platform/merchants/{id}/approve. Without
	// it the route is not mounted.
	ApproveMerchant *application.ApproveMerchantUseCase
	// SuspendMerchant serves POST /v1/platform/merchants/{id}/suspend. Without
	// it the route is not mounted.
	SuspendMerchant *application.SuspendMerchantUseCase
	// ReactivateMerchant serves POST /v1/platform/merchants/{id}/reactivate.
	// Without it the route is not mounted.
	ReactivateMerchant *application.ReactivateMerchantUseCase
	// Clock tells the JWKS and API key handlers which keys have expired. A nil
	// clock falls back to the system clock.
	Clock application.Clock
}

// Mount registers the Identity routes on r, each behind the access middleware
// of its declaration.
//
// Only platform staff create merchants over HTTP. Merchants manage their own
// API keys through /v1/api-keys.
func Mount(r chi.Router, d Deps) {
	// No-op when nothing is wired. apps/api refuses to start with a declared
	// route that is not mounted, so this never drops a route silently.
	if d.RequireAccess == nil {
		return
	}
	clock := d.Clock
	if clock == nil {
		clock = application.SystemClock{}
	}

	r.With(d.RequireAccess(RouteMe)).Method(RouteMe.Method, RouteMe.Pattern, http.HandlerFunc(handleMe))
	if d.JWKS != nil {
		r.With(d.RequireAccess(RouteJWKS)).Method(RouteJWKS.Method, RouteJWKS.Pattern, handleJWKS(d.JWKS, clock))
	}
	if d.SignUp != nil && d.RateLimits.SignUp != nil {
		r.With(d.RequireAccess(RouteSignUp), d.RateLimits.SignUp).Method(RouteSignUp.Method, RouteSignUp.Pattern, handleSignUp(d.SignUp))
	}
	if d.VerifyEmail != nil {
		r.With(d.RequireAccess(RouteVerifyEmail)).Method(RouteVerifyEmail.Method, RouteVerifyEmail.Pattern, handleVerifyEmail(d.VerifyEmail))
	}
	if d.ResendVerification != nil && d.RateLimits.ResendVerification != nil {
		r.With(d.RequireAccess(RouteResendVerification), d.RateLimits.ResendVerification).
			Method(RouteResendVerification.Method, RouteResendVerification.Pattern, handleResendVerification(d.ResendVerification))
	}
	if d.Login != nil && d.RateLimits.Login != nil {
		r.With(d.RequireAccess(RouteLogin), d.RateLimits.Login).Method(RouteLogin.Method, RouteLogin.Pattern, handleLogin(d.Login))
	}
	if d.RefreshSession != nil {
		r.With(d.RequireAccess(RouteRefresh)).Method(RouteRefresh.Method, RouteRefresh.Pattern, handleRefresh(d.RefreshSession))
	}
	if d.Logout != nil {
		r.With(d.RequireAccess(RouteLogout)).Method(RouteLogout.Method, RouteLogout.Pattern, handleLogout(d.Logout))
	}
	if d.RequestPasswordReset != nil && d.RateLimits.RequestPasswordReset != nil {
		r.With(d.RequireAccess(RouteRequestPasswordReset), d.RateLimits.RequestPasswordReset).
			Method(RouteRequestPasswordReset.Method, RouteRequestPasswordReset.Pattern, handleRequestPasswordReset(d.RequestPasswordReset))
	}
	if d.ConfirmPasswordReset != nil && d.RateLimits.ConfirmPasswordReset != nil {
		r.With(d.RequireAccess(RouteConfirmPasswordReset), d.RateLimits.ConfirmPasswordReset).
			Method(RouteConfirmPasswordReset.Method, RouteConfirmPasswordReset.Pattern, handleConfirmPasswordReset(d.ConfirmPasswordReset))
	}
	if d.ChangePassword != nil && d.RateLimits.ChangePassword != nil {
		r.With(d.RequireAccess(RouteChangePassword), d.RateLimits.ChangePassword).
			Method(RouteChangePassword.Method, RouteChangePassword.Pattern, handleChangePassword(d.ChangePassword))
	}
	if d.Reauthenticate != nil && d.RateLimits.Reauthenticate != nil {
		r.With(d.RequireAccess(RouteReauthenticate), d.RateLimits.Reauthenticate).
			Method(RouteReauthenticate.Method, RouteReauthenticate.Pattern, handleReauthenticate(d.Reauthenticate))
	}
	if d.SwitchMerchant != nil {
		r.With(d.RequireAccess(RouteSwitchMerchant)).
			Method(RouteSwitchMerchant.Method, RouteSwitchMerchant.Pattern, handleSwitchMerchant(d.SwitchMerchant))
	}
	if d.ChangeMyName != nil {
		r.With(d.RequireAccess(RouteChangeMyName)).
			Method(RouteChangeMyName.Method, RouteChangeMyName.Pattern, handleChangeMyName(d.ChangeMyName))
	}
	if d.ListMyMemberships != nil {
		r.With(d.RequireAccess(RouteListMyMemberships)).
			Method(RouteListMyMemberships.Method, RouteListMyMemberships.Pattern, handleListMyMemberships(d.ListMyMemberships))
	}
	if d.ListMembers != nil {
		r.With(d.RequireAccess(RouteListMembers)).
			Method(RouteListMembers.Method, RouteListMembers.Pattern, handleListMembers(d.ListMembers))
	}
	if d.ChangeMemberRole != nil {
		r.With(d.RequireAccess(RouteChangeMemberRole)).
			Method(RouteChangeMemberRole.Method, RouteChangeMemberRole.Pattern, handleChangeMemberRole(d.ChangeMemberRole))
	}
	if d.RemoveMember != nil {
		r.With(d.RequireAccess(RouteRemoveMember)).
			Method(RouteRemoveMember.Method, RouteRemoveMember.Pattern, handleRemoveMember(d.RemoveMember))
	}
	if d.TransferOwnership != nil {
		r.With(d.RequireAccess(RouteTransferOwnership)).
			Method(RouteTransferOwnership.Method, RouteTransferOwnership.Pattern, handleTransferOwnership(d.TransferOwnership))
	}
	if d.ListInvitations != nil {
		r.With(d.RequireAccess(RouteListInvitations)).
			Method(RouteListInvitations.Method, RouteListInvitations.Pattern, handleListInvitations(d.ListInvitations))
	}
	if d.CreateInvitation != nil {
		r.With(d.RequireAccess(RouteCreateInvitation)).
			Method(RouteCreateInvitation.Method, RouteCreateInvitation.Pattern, handleCreateInvitation(d.CreateInvitation))
	}
	if d.RevokeInvitation != nil {
		r.With(d.RequireAccess(RouteRevokeInvitation)).
			Method(RouteRevokeInvitation.Method, RouteRevokeInvitation.Pattern, handleRevokeInvitation(d.RevokeInvitation))
	}
	if d.AcceptInvitation != nil && d.InvitationSessions != nil && d.RateLimits.AcceptInvitation != nil {
		r.With(d.RequireAccess(RouteAcceptInvitation), d.RateLimits.AcceptInvitation).
			Method(RouteAcceptInvitation.Method, RouteAcceptInvitation.Pattern, handleAcceptInvitation(d.AcceptInvitation, d.InvitationSessions))
	}
	if d.ListAPIKeys != nil {
		r.With(d.RequireAccess(RouteListAPIKeys)).
			Method(RouteListAPIKeys.Method, RouteListAPIKeys.Pattern, handleListAPIKeys(d.ListAPIKeys))
	}
	if d.CreateAPIKey != nil {
		r.With(d.RequireAccess(RouteCreateAPIKey)).
			Method(RouteCreateAPIKey.Method, RouteCreateAPIKey.Pattern, handleCreateAPIKey(d.CreateAPIKey, clock))
	}
	if d.RollAPIKey != nil {
		r.With(d.RequireAccess(RouteRollAPIKey)).
			Method(RouteRollAPIKey.Method, RouteRollAPIKey.Pattern, handleRollAPIKey(d.RollAPIKey, clock))
	}
	if d.RevokeAPIKey != nil {
		r.With(d.RequireAccess(RouteRevokeAPIKey)).
			Method(RouteRevokeAPIKey.Method, RouteRevokeAPIKey.Pattern, handleRevokeAPIKey(d.RevokeAPIKey, clock))
	}
	if d.ListAuditEvents != nil {
		r.With(d.RequireAccess(RouteListAuditEvents)).
			Method(RouteListAuditEvents.Method, RouteListAuditEvents.Pattern, handleListAuditEvents(d.ListAuditEvents))
	}
	mountPlatformMerchants(r, d)
}

// mountPlatformMerchants registers the platform console routes over merchants.
func mountPlatformMerchants(r chi.Router, d Deps) {
	if d.ListPlatformMerchants != nil {
		r.With(d.RequireAccess(RouteListPlatformMerchants)).
			Method(RouteListPlatformMerchants.Method, RouteListPlatformMerchants.Pattern, handleListPlatformMerchants(d.ListPlatformMerchants))
	}
	if d.CreatePlatformMerchant != nil {
		r.With(d.RequireAccess(RouteCreatePlatformMerchant)).
			Method(RouteCreatePlatformMerchant.Method, RouteCreatePlatformMerchant.Pattern, handleCreatePlatformMerchant(d.CreatePlatformMerchant))
	}
	if d.ApproveMerchant != nil {
		r.With(d.RequireAccess(RouteApproveMerchant)).
			Method(RouteApproveMerchant.Method, RouteApproveMerchant.Pattern, handleApproveMerchant(d.ApproveMerchant))
	}
	if d.SuspendMerchant != nil {
		r.With(d.RequireAccess(RouteSuspendMerchant)).
			Method(RouteSuspendMerchant.Method, RouteSuspendMerchant.Pattern, handleSuspendMerchant(d.SuspendMerchant))
	}
	if d.ReactivateMerchant != nil {
		r.With(d.RequireAccess(RouteReactivateMerchant)).
			Method(RouteReactivateMerchant.Method, RouteReactivateMerchant.Pattern, handleReactivateMerchant(d.ReactivateMerchant))
	}
}

func handleMe(w http.ResponseWriter, r *http.Request) {
	p, okPrincipal := PrincipalFromContext(r.Context())
	m, okMerchant := MerchantFromContext(r.Context())
	if !okPrincipal || !okMerchant {
		problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
		return
	}
	profile, _ := r.Context().Value(ctxProfile).(principalProfile)
	writeJSON(w, http.StatusOK, contracts.CurrentPrincipal{
		Principal:   toContractPrincipal(p, profile),
		Merchant:    toContractMerchant(m),
		Permissions: toContractPermissions(p.Permissions),
	})
}

// ---------- DTO mapping ----------

// toContractPrincipal leaves out what the principal does not have: a key has no
// email and no audience, and a user may have no name yet.
func toContractPrincipal(p domain.Principal, profile principalProfile) contracts.Principal {
	out := contracts.Principal{Type: contracts.PrincipalType(p.Type), Id: openapi_types.UUID(p.ID)}
	if profile.name != "" {
		out.Name = &profile.name
	}
	if profile.email != "" {
		email := openapi_types.Email(profile.email)
		out.Email = &email
	}
	if p.Audience != "" {
		audience := contracts.TokenAudience(p.Audience)
		out.Audience = &audience
	}
	return out
}

// toContractPermissions never returns nil, which would encode as null.
func toContractPermissions(permissions []domain.Permission) []contracts.Permission {
	out := make([]contracts.Permission, 0, len(permissions))
	for _, p := range permissions {
		out = append(out, contracts.Permission(p))
	}
	return out
}

func toContractMerchant(m domain.Merchant) contracts.Merchant {
	return contracts.Merchant{
		Id:           openapi_types.UUID(m.ID),
		LegalName:    m.LegalName,
		Document:     m.Document,
		ContactEmail: openapi_types.Email(m.ContactEmail),
		Status:       contracts.MerchantStatus(m.Status),
		CreatedAt:    m.CreatedAt,
	}
}

// ---------- response helpers ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// problem answers an RFC 9457 problem. title is the stable error code; it is
// repeated in the `code` member the identity contract defines.
func problem(w http.ResponseWriter, r *http.Request, status int, title, detail string) {
	p := contracts.Problem{
		Type:   problemTypeBlank,
		Title:  title,
		Status: status,
		Detail: &detail,
		Code:   &title,
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
	var routePattern string
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		routePattern = rctx.RoutePattern()
	}
	slog.LogAttrs(r.Context(), slog.LevelInfo, "http.problem",
		slog.Int("status", status),
		slog.String("title", title),
		slog.String("detail", detail),
		slog.String("path", routePattern),
	)
}

// problemTypeBlank is the RFC 9457 type of a problem with no dedicated page.
const problemTypeBlank = "about:blank"
