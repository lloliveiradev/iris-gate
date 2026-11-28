package httproute_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

const (
	testPermission = "things.read"
	testReason     = "test route outside tenant isolation"
	testPattern    = "/v1/things/{id}"
)

func tenantSpec() httproute.RouteSpec {
	return httproute.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     testPattern,
		TenantScope: httproute.ScopeTenant,
		Access:      httproute.Merchant(testPermission),
	}
}

func TestRouteSpec_Validate_Accepts(t *testing.T) {
	t.Parallel()

	cases := map[string]httproute.RouteSpec{
		"tenant with merchant permission": tenantSpec(),
		"tenant authenticated, open to pending": {
			Method: http.MethodGet, Pattern: "/v1/me", TenantScope: httproute.ScopeTenant,
			Access: httproute.Authenticated(), AllowPendingMerchant: true,
		},
		"tenant with step-up": {
			Method: http.MethodPost, Pattern: "/v1/things", TenantScope: httproute.ScopeTenant,
			Access: httproute.Merchant(testPermission), RequireStepUp: true,
		},
		"public": {
			Method: http.MethodGet, Pattern: "/healthz", TenantScope: httproute.ScopePublic,
			ScopeReason: testReason, Access: httproute.Public(),
		},
		"platform": {
			Method: http.MethodGet, Pattern: "/v1/platform/things", TenantScope: httproute.ScopePlatform,
			ScopeReason: testReason, Access: httproute.Platform(testPermission),
		},
		"self": {
			Method: http.MethodPost, Pattern: "/v1/auth/logout", TenantScope: httproute.ScopeSelf,
			ScopeReason: testReason, Access: httproute.Authenticated(),
		},
	}
	for name, spec := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := spec.Validate(); err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestRouteSpec_Validate_Rejects(t *testing.T) {
	t.Parallel()

	mutate := func(change func(*httproute.RouteSpec)) httproute.RouteSpec {
		spec := tenantSpec()
		change(&spec)
		return spec
	}
	cases := map[string]httproute.RouteSpec{
		"empty method":     mutate(func(s *httproute.RouteSpec) { s.Method = " " }),
		"relative pattern": mutate(func(s *httproute.RouteSpec) { s.Pattern = "v1/things" }),
		"no tenant scope":  mutate(func(s *httproute.RouteSpec) { s.TenantScope = 0 }),
		"unknown scope":    mutate(func(s *httproute.RouteSpec) { s.TenantScope = 99 }),
		"no access rule":   mutate(func(s *httproute.RouteSpec) { s.Access = httproute.AccessRule{} }),
		"unknown access":   mutate(func(s *httproute.RouteSpec) { s.Access = httproute.AccessRule{Kind: 99} }),
		"merchant access without permission": mutate(func(s *httproute.RouteSpec) {
			s.Access = httproute.Merchant(" ")
		}),
		"authenticated access with permission": mutate(func(s *httproute.RouteSpec) {
			s.Access = httproute.AccessRule{Kind: httproute.AccessAuthenticated, Permission: testPermission}
		}),
		"tenant scope with reason": mutate(func(s *httproute.RouteSpec) { s.ScopeReason = testReason }),
		"tenant scope with public access": mutate(func(s *httproute.RouteSpec) {
			s.Access = httproute.Public()
		}),
		"tenant scope with platform permission": mutate(func(s *httproute.RouteSpec) {
			s.Access = httproute.Platform(testPermission)
		}),
		"public scope without reason": {
			Method: http.MethodGet, Pattern: "/healthz", TenantScope: httproute.ScopePublic,
			ScopeReason: "  ", Access: httproute.Public(),
		},
		"public scope with a permission": {
			Method: http.MethodGet, Pattern: "/healthz", TenantScope: httproute.ScopePublic,
			ScopeReason: testReason, Access: httproute.Merchant(testPermission),
		},
		"public access with step-up": {
			Method: http.MethodGet, Pattern: "/healthz", TenantScope: httproute.ScopePublic,
			ScopeReason: testReason, Access: httproute.Public(), RequireStepUp: true,
		},
		"public access open to pending": {
			Method: http.MethodGet, Pattern: "/healthz", TenantScope: httproute.ScopePublic,
			ScopeReason: testReason, Access: httproute.Public(), AllowPendingMerchant: true,
		},
		"platform scope with merchant permission": {
			Method: http.MethodGet, Pattern: "/v1/platform/things", TenantScope: httproute.ScopePlatform,
			ScopeReason: testReason, Access: httproute.Merchant(testPermission),
		},
		"self scope open to pending": {
			Method: http.MethodPost, Pattern: "/v1/auth/logout", TenantScope: httproute.ScopeSelf,
			ScopeReason: testReason, Access: httproute.Authenticated(), AllowPendingMerchant: true,
		},
		"platform scope open to pending": {
			Method: http.MethodGet, Pattern: "/v1/platform/things", TenantScope: httproute.ScopePlatform,
			ScopeReason: testReason, Access: httproute.Platform(testPermission), AllowPendingMerchant: true,
		},
		"self scope with merchant permission": {
			Method: http.MethodPost, Pattern: "/v1/auth/logout", TenantScope: httproute.ScopeSelf,
			ScopeReason: testReason, Access: httproute.Merchant(testPermission),
		},
	}
	for name, spec := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := spec.Validate(); !errors.Is(err, httproute.ErrInvalidRouteSpec) {
				t.Fatalf("Validate() = %v, want ErrInvalidRouteSpec", err)
			}
		})
	}
}

func TestAccessRule_String(t *testing.T) {
	t.Parallel()

	cases := map[string]httproute.AccessRule{
		"public":                     httproute.Public(),
		"authenticated":              httproute.Authenticated(),
		testPermission:               httproute.Merchant(testPermission),
		"platform:" + testPermission: httproute.Platform(testPermission),
	}
	for want, rule := range cases {
		if got := rule.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
}

func TestNewRegistry(t *testing.T) {
	t.Parallel()

	t.Run("indexes by method and pattern", func(t *testing.T) {
		t.Parallel()
		reg, err := httproute.NewRegistry(tenantSpec())
		if err != nil {
			t.Fatalf("NewRegistry: %v", err)
		}
		got, ok := reg.Lookup("get", testPattern)
		if !ok || got != tenantSpec() {
			t.Fatalf("Lookup = %+v, %v; want the declared spec", got, ok)
		}
		if _, ok := reg.Lookup(http.MethodPost, testPattern); ok {
			t.Fatal("Lookup found a route for an undeclared method")
		}
		if _, ok := reg.Lookup(http.MethodGet, testPattern+"/"); ok {
			t.Fatal("Lookup ignored a trailing slash")
		}
	})

	t.Run("Specs returns a copy", func(t *testing.T) {
		t.Parallel()
		reg, err := httproute.NewRegistry(tenantSpec())
		if err != nil {
			t.Fatalf("NewRegistry: %v", err)
		}
		reg.Specs()[0].Access = httproute.Public()
		if got := reg.Specs()[0].Access; got != httproute.Merchant(testPermission) {
			t.Fatalf("registry was mutated through Specs(): %+v", got)
		}
	})

	t.Run("rejects a duplicate", func(t *testing.T) {
		t.Parallel()
		lower := tenantSpec()
		lower.Method = "get"
		if _, err := httproute.NewRegistry(tenantSpec(), lower); !errors.Is(err, httproute.ErrDuplicateRoute) {
			t.Fatalf("NewRegistry = %v, want ErrDuplicateRoute", err)
		}
	})

	t.Run("rejects an invalid spec", func(t *testing.T) {
		t.Parallel()
		if _, err := httproute.NewRegistry(httproute.RouteSpec{}); !errors.Is(err, httproute.ErrInvalidRouteSpec) {
			t.Fatalf("NewRegistry = %v, want ErrInvalidRouteSpec", err)
		}
	})
}
