package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	identitydomain "github.com/iris-gate/iris-gate/libs/identity/domain"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	paymentshttp "github.com/iris-gate/iris-gate/libs/payments/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Routes apps/api mounts itself. Probes carry no credential and no tenant
// data.
var (
	// RouteHealthz declares GET /healthz.
	RouteHealthz = probeRoute("/healthz", "liveness probe, no tenant context")
	// RouteReadyz declares GET /readyz.
	RouteReadyz = probeRoute("/readyz", "readiness probe, no tenant context")
)

func probeRoute(pattern, reason string) httproute.RouteSpec {
	return httproute.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     pattern,
		TenantScope: httproute.ScopePublic,
		ScopeReason: reason,
		Access:      httproute.Public(),
	}
}

// RouteRegistry returns the single declaration of every route apps/api
// serves: the probes plus the routes each bounded context exports. The
// contexts mount their routes from these same declarations, NewRouter refuses
// to build a router that differs from the registry, and the route tests walk
// it, so there is no second list to keep in step.
//
// A later phase 08 task adds its routes to the Routes() of its context, never
// here.
func RouteRegistry() (*httproute.Registry, error) {
	specs := slices.Concat(
		[]httproute.RouteSpec{RouteHealthz, RouteReadyz},
		identityhttp.Routes(),
		paymentshttp.Routes(),
	)
	registry, err := httproute.NewRegistry(specs...)
	if err != nil {
		return nil, fmt.Errorf("route registry: %w", err)
	}
	return registry, nil
}

// ErrRouteRegistryMismatch is returned when the mounted routes and the route
// registry disagree.
var ErrRouteRegistryMismatch = errors.New("mounted routes do not match the route registry")

// CheckRoutes compares the routes mounted on a router with a registry and
// returns one message per disagreement, sorted:
//   - a mounted route the registry does not declare;
//   - a declared route that is not mounted (stale entry, or a context that
//     dropped it because a dependency was not wired);
//   - a declared permission the identity permission matrix does not know.
func CheckRoutes(routes chi.Routes, registry *httproute.Registry) ([]string, error) {
	mounted, err := mountedRouteKeys(routes)
	if err != nil {
		return nil, err
	}

	var problems []string
	for _, spec := range registry.Specs() {
		key := spec.Key()
		if !slices.Contains(mounted, key) {
			problems = append(problems, fmt.Sprintf(
				"route %s is declared in the route registry but not mounted; mount it or remove its RouteSpec", key))
		}
		if !knownPermission(spec.Access) {
			problems = append(problems, fmt.Sprintf(
				"route %s declares the unknown permission %q; use one from the identity permission matrix", key, spec.Access))
		}
	}
	for _, key := range mounted {
		method, pattern, _ := strings.Cut(key, " ")
		if _, ok := registry.Lookup(method, pattern); !ok {
			problems = append(problems, fmt.Sprintf(
				"route %s is mounted but not declared; add its RouteSpec to the Routes() of its context", key))
		}
	}
	slices.Sort(problems)
	return problems, nil
}

// mountedRouteKeys walks the router and returns the registry key of every
// mounted route, once each.
func mountedRouteKeys(routes chi.Routes) ([]string, error) {
	var keys []string
	walk := func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if key := httproute.RouteKey(method, pattern); !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
		return nil
	}
	if err := chi.Walk(routes, walk); err != nil {
		return nil, fmt.Errorf("walk chi routes: %w", err)
	}
	return keys, nil
}

// knownPermission reports whether the permission an access rule names exists
// in the identity matrix. A rule without a permission has nothing to check. A
// merchant rule may also name a publishable permission (vault and checkout
// routes, phases 14 and 15).
func knownPermission(rule httproute.AccessRule) bool {
	permission := identitydomain.Permission(rule.Permission)
	switch rule.Kind {
	case httproute.AccessMerchant:
		return identitydomain.IsMerchantPermission(permission) ||
			slices.Contains(identitydomain.PublishableKeyPermissions(), permission)
	case httproute.AccessPlatform:
		return identitydomain.IsPlatformPermission(permission)
	default:
		return true
	}
}
