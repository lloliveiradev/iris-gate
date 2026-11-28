package httpapi_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/iris-gate/iris-gate/apps/api/internal/httpapi"
	identitydomain "github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// These tests cover CheckRoutes itself, on small routers and registries built
// for each case.

const (
	testProbeReason   = "test probe, no tenant context"
	notMountedMessage = " is declared in the route registry but not mounted; mount it or remove its RouteSpec"
	notDeclaredSuffix = " is mounted but not declared; add its RouteSpec to the Routes() of its context"
)

func tenantRoute(method, pattern string) httproute.RouteSpec {
	return httproute.RouteSpec{
		Method:      method,
		Pattern:     pattern,
		TenantScope: httproute.ScopeTenant,
		Access:      httproute.Merchant(string(identitydomain.PermPaymentsRead)),
	}
}

func probeRoute(pattern string) httproute.RouteSpec {
	return httproute.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     pattern,
		TenantScope: httproute.ScopePublic,
		ScopeReason: testProbeReason,
		Access:      httproute.Public(),
	}
}

func checkRoutes(t *testing.T, routes chi.Routes, specs ...httproute.RouteSpec) []string {
	t.Helper()
	registry, err := httproute.NewRegistry(specs...)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	problems, err := httpapi.CheckRoutes(routes, registry)
	if err != nil {
		t.Fatalf("CheckRoutes: %v", err)
	}
	return problems
}

func notDeclared(key string) string { return "route " + key + notDeclaredSuffix }

func notMounted(key string) string { return "route " + key + notMountedMessage }

// REG1: a mounted route missing from the registry is reported.
func TestCheckRoutes_UndeclaredRoute(t *testing.T) {
	t.Parallel()

	r := chi.NewRouter()
	r.Get("/healthz", nopHandler)
	r.Post("/v1/x", nopHandler)

	problems := checkRoutes(t, r, probeRoute("/healthz"))
	if want := []string{notDeclared("POST /v1/x")}; !slices.Equal(problems, want) {
		t.Fatalf("problems = %#v, want %#v", problems, want)
	}
}

func TestCheckRoutes_NestedRouteAndGroup(t *testing.T) {
	t.Parallel()

	r := chi.NewRouter()
	r.Use(nopMiddleware)
	r.Route("/v1", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(nopMiddleware)
			r.Get("/items/{id}", nopHandler)
		})
	})

	problems := checkRoutes(t, r)
	if want := []string{notDeclared("GET /v1/items/{id}")}; !slices.Equal(problems, want) {
		t.Fatalf("undeclared nested problems = %#v, want %#v", problems, want)
	}
	if problems := checkRoutes(t, r, tenantRoute(http.MethodGet, "/v1/items/{id}")); len(problems) != 0 {
		t.Fatalf("declared nested problems = %#v, want none", problems)
	}
}

func TestCheckRoutes_Methods(t *testing.T) {
	t.Parallel()

	t.Run("same pattern with two methods requires both declarations", func(t *testing.T) {
		t.Parallel()

		r := chi.NewRouter()
		r.Get("/v1/items", nopHandler)
		r.Post("/v1/items", nopHandler)

		problems := checkRoutes(t, r, tenantRoute(http.MethodGet, "/v1/items"))
		if want := []string{notDeclared("POST /v1/items")}; !slices.Equal(problems, want) {
			t.Fatalf("problems = %#v, want %#v", problems, want)
		}
		problems = checkRoutes(t, r, tenantRoute(http.MethodGet, "/v1/items"), tenantRoute(http.MethodPost, "/v1/items"))
		if len(problems) != 0 {
			t.Fatalf("problems = %#v, want none", problems)
		}
	})

	t.Run("same method registered twice on chi collapses to one route", func(t *testing.T) {
		t.Parallel()

		r := chi.NewRouter()
		r.Get("/v1/dup", nopHandler)
		r.Get("/v1/dup", nopHandler)

		if problems := checkRoutes(t, r, tenantRoute(http.MethodGet, "/v1/dup")); len(problems) != 0 {
			t.Fatalf("problems = %#v, want none", problems)
		}
	})

	t.Run("route mounted through With and Method is seen", func(t *testing.T) {
		t.Parallel()

		r := chi.NewRouter()
		r.Use(nopMiddleware)
		r.With(nopMiddleware).Method(http.MethodPatch, "/v1/items/{id}", http.HandlerFunc(nopHandler))

		if problems := checkRoutes(t, r, tenantRoute(http.MethodPatch, "/v1/items/{id}")); len(problems) != 0 {
			t.Fatalf("problems = %#v, want none", problems)
		}
	})
}

func TestCheckRoutes_Mismatches(t *testing.T) {
	t.Parallel()

	unknownPermission := tenantRoute(http.MethodGet, "/v1/items")
	unknownPermission.Access = httproute.Merchant("payments.everything")
	platformWithMerchantPermission := httproute.RouteSpec{
		Method: http.MethodGet, Pattern: "/v1/platform/items", TenantScope: httproute.ScopePlatform,
		ScopeReason: testProbeReason, Access: httproute.Platform(string(identitydomain.PermPaymentsRead)),
	}

	cases := []struct {
		name  string
		setup func(r chi.Router)
		specs []httproute.RouteSpec
		want  []string
	}{
		{
			name:  "stale declaration",
			setup: func(r chi.Router) { r.Get("/healthz", nopHandler) },
			specs: []httproute.RouteSpec{probeRoute("/healthz"), tenantRoute(http.MethodGet, "/v1/removed")},
			want:  []string{notMounted("GET /v1/removed")},
		},
		{
			name:  "trailing slash mismatch fails against chi spelling",
			setup: func(r chi.Router) { r.Get("/v1/trailing/", nopHandler) },
			specs: []httproute.RouteSpec{tenantRoute(http.MethodGet, "/v1/trailing")},
			want:  []string{notMounted("GET /v1/trailing"), notDeclared("GET /v1/trailing/")},
		},
		{
			name:  "trailing slash declared as mounted",
			setup: func(r chi.Router) { r.With(nopMiddleware).Get("/v1/trailing/", nopHandler) },
			specs: []httproute.RouteSpec{tenantRoute(http.MethodGet, "/v1/trailing/")},
		},
		{
			name:  "merchant permission outside the matrix",
			setup: func(r chi.Router) { r.Get("/v1/items", nopHandler) },
			specs: []httproute.RouteSpec{unknownPermission},
			want:  []string{`route GET /v1/items declares the unknown permission "payments.everything"; use one from the identity permission matrix`},
		},
		{
			name:  "platform route naming a merchant permission",
			setup: func(r chi.Router) { r.Get("/v1/platform/items", nopHandler) },
			specs: []httproute.RouteSpec{platformWithMerchantPermission},
			want:  []string{`route GET /v1/platform/items declares the unknown permission "platform:payments.read"; use one from the identity permission matrix`},
		},
		{
			name:  "publishable permission is a known merchant-route permission",
			setup: func(r chi.Router) { r.Post("/v1/tokens", nopHandler) },
			specs: []httproute.RouteSpec{{
				Method: http.MethodPost, Pattern: "/v1/tokens", TenantScope: httproute.ScopeTenant,
				Access: httproute.Merchant(string(identitydomain.PermTokensCreate)),
			}},
		},
		{
			name:  "platform permission on a platform route",
			setup: func(r chi.Router) { r.Get("/v1/platform/merchants", nopHandler) },
			specs: []httproute.RouteSpec{{
				Method: http.MethodGet, Pattern: "/v1/platform/merchants", TenantScope: httproute.ScopePlatform,
				ScopeReason: testProbeReason, Access: httproute.Platform(string(identitydomain.PermPlatformMerchantsManage)),
			}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := chi.NewRouter()
			tc.setup(r)

			problems := checkRoutes(t, r, tc.specs...)
			if !slices.Equal(problems, tc.want) {
				t.Fatalf("problems:\n%s\nwant:\n%s", strings.Join(problems, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}
