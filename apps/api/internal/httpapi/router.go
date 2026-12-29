// Package httpapi builds the HTTP router of apps/api.
//
// Each bounded context registers its own routes through Mount(...); apps/api
// only composes them and checks the result against the route registry.
package httpapi

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	paymentshttp "github.com/iris-gate/iris-gate/libs/payments/infra/httpapi"
)

// requestTimeout bounds how long a request may run.
const requestTimeout = 30 * time.Second

// Mounters groups the dependencies of each bounded context's routes.
type Mounters struct {
	Identity identityhttp.Deps
	Payments paymentshttp.Deps
}

// NewRouter mounts the probes and every bounded context, then compares the
// result with RouteRegistry. It fails with ErrRouteRegistryMismatch when a
// mounted route is not declared, or a declared route is not mounted (for
// example because a dependency of its context was not wired), so the process
// never serves a route outside the registry and never drops one silently.
func NewRouter(m Mounters) (http.Handler, error) {
	registry, err := RouteRegistry()
	if err != nil {
		return nil, err
	}

	r := chi.NewRouter()
	// No client-IP middleware: chi's RealIP overwrites RemoteAddr from spoofable
	// forwarding headers (deprecated since chi v5.5.0), which would let a caller
	// escape the per-IP rate limits. Those read the client address through
	// ratelimit.ClientIPResolver, which believes X-Forwarded-For only from
	// TRUSTED_PROXIES.
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(requestTimeout))

	r.Method(RouteHealthz.Method, RouteHealthz.Pattern, http.HandlerFunc(Healthz))
	r.Method(RouteReadyz.Method, RouteReadyz.Pattern, http.HandlerFunc(Readyz))

	identityhttp.Mount(r, m.Identity)
	paymentshttp.Mount(r, m.Payments)

	problems, err := CheckRoutes(r, registry)
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%w:\n- %s", ErrRouteRegistryMismatch, strings.Join(problems, "\n- "))
	}
	return r, nil
}
