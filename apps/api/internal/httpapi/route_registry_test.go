package httpapi_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/apps/api/internal/httpapi"
	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
	paymentsapp "github.com/iris-gate/iris-gate/libs/payments/application"
	paymentshttp "github.com/iris-gate/iris-gate/libs/payments/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// The route tests read the production registry (httpapi.RouteRegistry); this
// package holds no route list of its own.

const (
	// guardAccessHeader and guardScopeHeader carry what declaringGuard saw.
	guardAccessHeader = "X-Test-Route-Access"
	guardScopeHeader  = "X-Test-Route-Scope"
	idParam           = "{id}"
	userIDParam       = "{user_id}"
	tokenParam        = "{token}"
	// fakeInvitationToken fills tokenParam. It is not a real token.
	fakeInvitationToken = "fixture-registry-invite-token-0001"
)

type nopPaymentIntentRepo struct {
	paymentsapp.PaymentIntentRepo
}

func nopMiddleware(next http.Handler) http.Handler {
	return next
}

func nopHandler(http.ResponseWriter, *http.Request) {}

func unlimitedRateLimits() identityhttp.RateLimits {
	return identityhttp.RateLimits{
		SignUp: nopMiddleware, ResendVerification: nopMiddleware, Login: nopMiddleware, RequestPasswordReset: nopMiddleware,
		ConfirmPasswordReset: nopMiddleware, AcceptInvitation: nopMiddleware, ChangePassword: nopMiddleware, Reauthenticate: nopMiddleware,
	}
}

// fullMounters wires every dependency a route needs to be mounted, behind
// guard. The use cases are empty: tests that use it never reach a protected
// handler. The JWKS has no key and answers an empty set.
func fullMounters(guard httproute.Guard) httpapi.Mounters {
	return httpapi.Mounters{
		Identity: identityhttp.Deps{
			RequireAccess:          guard,
			RateLimits:             unlimitedRateLimits(),
			JWKS:                   &tokens.KeySet{},
			SignUp:                 &identityapp.SignUpUseCase{},
			VerifyEmail:            &identityapp.VerifyEmailUseCase{},
			ResendVerification:     &identityapp.ResendVerificationUseCase{},
			Login:                  &identityapp.LoginUseCase{},
			RefreshSession:         &identityapp.RefreshSessionUseCase{},
			Logout:                 &identityapp.LogoutUseCase{},
			RequestPasswordReset:   &identityapp.RequestPasswordResetUseCase{},
			ConfirmPasswordReset:   &identityapp.ConfirmPasswordResetUseCase{},
			ChangePassword:         &identityapp.ChangePasswordUseCase{},
			Reauthenticate:         &identityapp.ReauthenticateUseCase{},
			SwitchMerchant:         &identityapp.SwitchMerchantUseCase{},
			ChangeMyName:           &identityapp.ChangeMyNameUseCase{},
			ListMyMemberships:      &identityapp.ListMyMembershipsUseCase{},
			ListMembers:            &identityapp.ListMembersUseCase{},
			ChangeMemberRole:       &identityapp.ChangeMemberRoleUseCase{},
			RemoveMember:           &identityapp.RemoveMemberUseCase{},
			TransferOwnership:      &identityapp.TransferOwnershipUseCase{},
			ListInvitations:        &identityapp.ListInvitationsUseCase{},
			CreateInvitation:       &identityapp.InviteMemberUseCase{},
			RevokeInvitation:       &identityapp.RevokeInvitationUseCase{},
			AcceptInvitation:       &identityapp.AcceptInvitationUseCase{},
			InvitationSessions:     identityhttp.NewInvitationSessionResolver(nil),
			ListAPIKeys:            &identityapp.ListAPIKeysUseCase{},
			CreateAPIKey:           &identityapp.IssueAPIKeyUseCase{},
			RollAPIKey:             &identityapp.RollAPIKeyUseCase{},
			RevokeAPIKey:           &identityapp.RevokeAPIKeyUseCase{},
			ListAuditEvents:        &identityapp.ListAuditEventsUseCase{},
			ListPlatformMerchants:  &identityapp.ListPlatformMerchantsUseCase{},
			CreatePlatformMerchant: &identityapp.CreatePlatformMerchantUseCase{},
			ApproveMerchant:        &identityapp.ApproveMerchantUseCase{},
			SuspendMerchant:        &identityapp.SuspendMerchantUseCase{},
			ReactivateMerchant:     &identityapp.ReactivateMerchantUseCase{},
		},
		Payments: paymentshttp.Deps{
			CreatePaymentIntent: &paymentsapp.CreatePaymentIntentUseCase{},
			AuthorizePayment:    &paymentsapp.AuthorizePaymentUseCase{},
			CapturePayment:      &paymentsapp.CapturePaymentUseCase{},
			Repo:                nopPaymentIntentRepo{},
			RequireAccess:       guard,
			IdempotencyMW:       nopMiddleware,
		},
	}
}

// declaringGuard answers 204 with the declaration it was built from, without
// running the handler. A public route passes through, as in production.
func declaringGuard(spec httproute.RouteSpec) func(http.Handler) http.Handler {
	if spec.Access.Kind == httproute.AccessPublic {
		return nopMiddleware
	}
	return func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(guardAccessHeader, spec.Access.String())
			w.Header().Set(guardScopeHeader, spec.Key())
			w.WriteHeader(http.StatusNoContent)
		})
	}
}

func mustRegistry(t *testing.T) *httproute.Registry {
	t.Helper()
	registry, err := httpapi.RouteRegistry()
	if err != nil {
		t.Fatalf("RouteRegistry: %v", err)
	}
	return registry
}

func mustRouter(t *testing.T, m httpapi.Mounters) http.Handler {
	t.Helper()
	router, err := httpapi.NewRouter(m)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	return router
}

// requestFor builds a request that matches the route pattern.
func requestFor(spec httproute.RouteSpec) *http.Request {
	path := strings.ReplaceAll(spec.Pattern, idParam, uuid.NewString())
	path = strings.ReplaceAll(path, userIDParam, uuid.NewString())
	path = strings.ReplaceAll(path, tokenParam, fakeInvitationToken)
	return httptest.NewRequest(spec.Method, path, nil)
}

// REG1: the router apps/api serves and the registry declare the same routes,
// and every declaration is complete.
func TestRouteRegistry_MatchesTheMountedRoutes(t *testing.T) {
	t.Parallel()

	registry := mustRegistry(t)
	router := mustRouter(t, fullMounters(declaringGuard))
	routes, ok := router.(chi.Routes)
	if !ok {
		t.Fatalf("NewRouter returned %T, want chi.Routes", router)
	}

	problems, err := httpapi.CheckRoutes(routes, registry)
	if err != nil {
		t.Fatalf("CheckRoutes: %v", err)
	}
	if len(problems) > 0 {
		t.Fatalf("route registry mismatches:\n- %s", strings.Join(problems, "\n- "))
	}
	if len(registry.Specs()) == 0 {
		t.Fatal("the route registry is empty")
	}
	for _, spec := range registry.Specs() {
		if err := spec.Validate(); err != nil {
			t.Errorf("%v", err)
		}
	}
}

// wantPublicStatus returns the status a public route answers when called with
// no credentials and an empty body: GET probes and JWKS answer 200; POST auth
// endpoints reach their handler directly and reject the empty body with 400.
func wantPublicStatus(spec httproute.RouteSpec) int {
	if spec.Method == http.MethodGet {
		return http.StatusOK
	}
	return http.StatusBadRequest
}

// REG1: every mounted route runs behind the access middleware built from its
// own declaration, so the registry is what is enforced at runtime.
func TestRouteRegistry_EveryRouteRunsBehindItsDeclaration(t *testing.T) {
	t.Parallel()

	router := mustRouter(t, fullMounters(declaringGuard))
	for _, spec := range mustRegistry(t).Specs() {
		t.Run(spec.Key(), func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, requestFor(spec))

			if spec.Access.Kind == httproute.AccessPublic {
				want := wantPublicStatus(spec)
				if rec.Code != want || rec.Header().Get(guardAccessHeader) != "" {
					t.Fatalf("public route: status %d, guard header %q; want %d and no guard", rec.Code, rec.Header().Get(guardAccessHeader), want)
				}
				return
			}
			if rec.Code != http.StatusNoContent {
				t.Fatalf("status %d, want the access middleware to answer 204 before the handler", rec.Code)
			}
			if got := rec.Header().Get(guardScopeHeader); got != spec.Key() {
				t.Fatalf("guard was built for %q, want %q", got, spec.Key())
			}
			if got := rec.Header().Get(guardAccessHeader); got != spec.Access.String() {
				t.Fatalf("guard enforces %q, want %q", got, spec.Access)
			}
		})
	}
}

// REG1: with the real access middleware, no declared route but the public
// ones answers a caller without credentials.
func TestRouteRegistry_ProtectedRoutesRejectAnonymousCallers(t *testing.T) {
	t.Parallel()

	auth := identityhttp.NewAuthenticator(nil, nil, identityapp.SystemClock{})
	router := mustRouter(t, fullMounters(auth.RequireAccess))
	for _, spec := range mustRegistry(t).Specs() {
		t.Run(spec.Key(), func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, requestFor(spec))

			want := http.StatusUnauthorized
			if spec.Access.Kind == httproute.AccessPublic {
				want = wantPublicStatus(spec)
			}
			if rec.Code != want {
				t.Fatalf("status %d, want %d", rec.Code, want)
			}
		})
	}
}

// REG1: apps/api refuses to build a router that differs from the registry. A
// context whose dependency is not wired drops its routes; that is a startup
// error, not a silent 404.
func TestNewRouter_FailsWhenADeclaredRouteIsNotMounted(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		mounters httpapi.Mounters
		missing  []string
	}{
		"nothing wired": {
			mounters: httpapi.Mounters{},
			missing:  []string{"GET /v1/me", "POST /v1/payment-intents", "GET /v1/payment-intents/{id}"},
		},
		"identity not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity = identityhttp.Deps{}
				return m
			}(),
			missing: []string{
				"GET /v1/me",
				"PATCH /v1/me",
				"GET /v1/me/memberships",
				"GET /.well-known/jwks.json",
				"POST /v1/auth/signup",
				"POST /v1/auth/verify-email",
				"POST /v1/auth/resend-verification",
				"POST /v1/auth/login",
				"POST /v1/auth/refresh",
				"POST /v1/auth/logout",
				"POST /v1/auth/password-reset",
				"POST /v1/auth/password-reset/confirm",
				"POST /v1/auth/password-change",
				"POST /v1/auth/reauthenticate",
				"POST /v1/auth/switch-merchant",
				"GET /v1/members",
				"PATCH /v1/members/{user_id}",
				"DELETE /v1/members/{user_id}",
				"POST /v1/members/transfer-ownership",
				"GET /v1/invitations",
				"POST /v1/invitations",
				"POST /v1/invitations/{id}/revoke",
				"POST /v1/invitations/{token}/accept",
				"GET /v1/api-keys",
				"POST /v1/api-keys",
				"POST /v1/api-keys/{id}/roll",
				"POST /v1/api-keys/{id}/revoke",
				"GET /v1/audit-events",
				"GET /v1/platform/merchants",
				"POST /v1/platform/merchants",
				"POST /v1/platform/merchants/{id}/approve",
				"POST /v1/platform/merchants/{id}/suspend",
				"POST /v1/platform/merchants/{id}/reactivate",
			},
		},
		"jwks not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.JWKS = nil
				return m
			}(),
			missing: []string{"GET /.well-known/jwks.json"},
		},
		"rate limits not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.RateLimits = identityhttp.RateLimits{}
				return m
			}(),
			missing: []string{
				"POST /v1/auth/signup",
				"POST /v1/auth/resend-verification",
				"POST /v1/auth/login",
				"POST /v1/auth/password-reset",
				"POST /v1/auth/password-reset/confirm",
				"POST /v1/auth/password-change",
				"POST /v1/auth/reauthenticate",
				"POST /v1/invitations/{token}/accept",
			},
		},
		"signup not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.SignUp = nil
				return m
			}(),
			missing: []string{"POST /v1/auth/signup"},
		},
		"verify email not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.VerifyEmail = nil
				return m
			}(),
			missing: []string{"POST /v1/auth/verify-email"},
		},
		"resend verification not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ResendVerification = nil
				return m
			}(),
			missing: []string{"POST /v1/auth/resend-verification"},
		},
		"login not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.Login = nil
				return m
			}(),
			missing: []string{"POST /v1/auth/login"},
		},
		"refresh not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.RefreshSession = nil
				return m
			}(),
			missing: []string{"POST /v1/auth/refresh"},
		},
		"logout not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.Logout = nil
				return m
			}(),
			missing: []string{"POST /v1/auth/logout"},
		},
		"request password reset not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.RequestPasswordReset = nil
				return m
			}(),
			missing: []string{"POST /v1/auth/password-reset"},
		},
		"confirm password reset not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ConfirmPasswordReset = nil
				return m
			}(),
			missing: []string{"POST /v1/auth/password-reset/confirm"},
		},
		"change password not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ChangePassword = nil
				return m
			}(),
			missing: []string{"POST /v1/auth/password-change"},
		},
		"reauthenticate not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.Reauthenticate = nil
				return m
			}(),
			missing: []string{"POST /v1/auth/reauthenticate"},
		},
		"switch merchant not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.SwitchMerchant = nil
				return m
			}(),
			missing: []string{"POST /v1/auth/switch-merchant"},
		},
		"change my name not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ChangeMyName = nil
				return m
			}(),
			missing: []string{"PATCH /v1/me"},
		},
		"list my memberships not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ListMyMemberships = nil
				return m
			}(),
			missing: []string{"GET /v1/me/memberships"},
		},
		"list members not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ListMembers = nil
				return m
			}(),
			missing: []string{"GET /v1/members"},
		},
		"change member role not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ChangeMemberRole = nil
				return m
			}(),
			missing: []string{"PATCH /v1/members/{user_id}"},
		},
		"remove member not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.RemoveMember = nil
				return m
			}(),
			missing: []string{"DELETE /v1/members/{user_id}"},
		},
		"transfer ownership not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.TransferOwnership = nil
				return m
			}(),
			missing: []string{"POST /v1/members/transfer-ownership"},
		},
		"list invitations not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ListInvitations = nil
				return m
			}(),
			missing: []string{"GET /v1/invitations"},
		},
		"create invitation not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.CreateInvitation = nil
				return m
			}(),
			missing: []string{"POST /v1/invitations"},
		},
		"revoke invitation not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.RevokeInvitation = nil
				return m
			}(),
			missing: []string{"POST /v1/invitations/{id}/revoke"},
		},
		"accept invitation not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.AcceptInvitation = nil
				return m
			}(),
			missing: []string{"POST /v1/invitations/{token}/accept"},
		},
		"invitation sessions not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.InvitationSessions = nil
				return m
			}(),
			missing: []string{"POST /v1/invitations/{token}/accept"},
		},
		"list api keys not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ListAPIKeys = nil
				return m
			}(),
			missing: []string{"GET /v1/api-keys"},
		},
		"create api key not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.CreateAPIKey = nil
				return m
			}(),
			missing: []string{"POST /v1/api-keys"},
		},
		"roll api key not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.RollAPIKey = nil
				return m
			}(),
			missing: []string{"POST /v1/api-keys/{id}/roll"},
		},
		"revoke api key not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.RevokeAPIKey = nil
				return m
			}(),
			missing: []string{"POST /v1/api-keys/{id}/revoke"},
		},
		"list audit events not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ListAuditEvents = nil
				return m
			}(),
			missing: []string{"GET /v1/audit-events"},
		},
		"list platform merchants not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ListPlatformMerchants = nil
				return m
			}(),
			missing: []string{"GET /v1/platform/merchants"},
		},
		"create platform merchant not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.CreatePlatformMerchant = nil
				return m
			}(),
			missing: []string{"POST /v1/platform/merchants"},
		},
		"approve merchant not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ApproveMerchant = nil
				return m
			}(),
			missing: []string{"POST /v1/platform/merchants/{id}/approve"},
		},
		"suspend merchant not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.SuspendMerchant = nil
				return m
			}(),
			missing: []string{"POST /v1/platform/merchants/{id}/suspend"},
		},
		"reactivate merchant not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Identity.ReactivateMerchant = nil
				return m
			}(),
			missing: []string{"POST /v1/platform/merchants/{id}/reactivate"},
		},
		"payments repository not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Payments.Repo = nil
				return m
			}(),
			missing: []string{"GET /v1/payment-intents", "GET /v1/payment-intents/{id}"},
		},
		"idempotency middleware not wired": {
			mounters: func() httpapi.Mounters {
				m := fullMounters(declaringGuard)
				m.Payments.IdempotencyMW = nil
				return m
			}(),
			missing: []string{"POST /v1/payment-intents"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			router, err := httpapi.NewRouter(tc.mounters)
			if !errors.Is(err, httpapi.ErrRouteRegistryMismatch) {
				t.Fatalf("NewRouter err = %v, want ErrRouteRegistryMismatch", err)
			}
			if router != nil {
				t.Fatal("NewRouter returned a router together with the error")
			}
			for _, key := range tc.missing {
				if !strings.Contains(err.Error(), "route "+key+" is declared in the route registry but not mounted") {
					t.Errorf("error does not name the missing route %s:\n%v", key, err)
				}
			}
		})
	}
}
