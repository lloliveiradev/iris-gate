// Package httproute declares what every HTTP route requires before its handler
// runs: who may call it and which tenant boundary it lives in. One RouteSpec
// drives both the runtime access middleware and the route registry tests, so a
// route cannot be mounted with one rule and tested against another.
//
// It is part of the shared kernel and imports no bounded context: permissions
// are opaque strings here, and the identity context gives them meaning.
package httproute

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// TenantScope says which tenant boundary a route lives in. The zero value is
// not a scope, so a route must declare one.
type TenantScope int

// Tenant scopes.
const (
	// ScopeTenant marks a route whose handler scopes every resource access to
	// the merchant of the authenticated principal.
	ScopeTenant TenantScope = iota + 1
	// ScopePublic marks a route that needs no credential and touches no tenant
	// data (probes, public keys).
	ScopePublic
	// ScopePlatform marks a console route that spans merchants by design.
	ScopePlatform
	// ScopeSelf marks a route that acts on the caller's own account, whatever
	// the merchant (session and password routes).
	ScopeSelf
)

// String names the scope for registry messages.
func (s TenantScope) String() string {
	switch s {
	case ScopeTenant:
		return "tenant"
	case ScopePublic:
		return "public"
	case ScopePlatform:
		return "platform"
	case ScopeSelf:
		return "self"
	default:
		return fmt.Sprintf("TenantScope(%d)", int(s))
	}
}

// AccessKind is the kind of credential check a route requires. The zero value
// is not a kind, so a route must declare one.
type AccessKind int

// Access kinds.
const (
	// AccessPublic needs no credential.
	AccessPublic AccessKind = iota + 1
	// AccessAuthenticated needs a valid principal and no specific permission.
	AccessAuthenticated
	// AccessMerchant needs a merchant principal holding one merchant permission.
	AccessMerchant
	// AccessPlatform needs a platform principal holding one platform permission.
	AccessPlatform
)

// platformRulePrefix opens the declaration of a platform permission, as in
// `platform:merchants.manage`.
const platformRulePrefix = "platform:"

// AccessRule is the access declaration of a route: public, authenticated, a
// merchant permission, or a platform permission.
type AccessRule struct {
	Kind AccessKind
	// Permission is set for AccessMerchant and AccessPlatform only.
	Permission string
}

// Public declares a route that needs no credential.
func Public() AccessRule { return AccessRule{Kind: AccessPublic} }

// Authenticated declares a route open to any valid principal of its scope.
func Authenticated() AccessRule { return AccessRule{Kind: AccessAuthenticated} }

// Merchant declares a route that needs the merchant permission.
func Merchant(permission string) AccessRule {
	return AccessRule{Kind: AccessMerchant, Permission: permission}
}

// Platform declares a route that needs the platform permission.
func Platform(permission string) AccessRule {
	return AccessRule{Kind: AccessPlatform, Permission: permission}
}

// String renders the declaration: `public`, `authenticated`, the merchant
// permission, or `platform:<permission>`.
func (a AccessRule) String() string {
	switch a.Kind {
	case AccessPublic:
		return "public"
	case AccessAuthenticated:
		return "authenticated"
	case AccessMerchant:
		return a.Permission
	case AccessPlatform:
		return platformRulePrefix + a.Permission
	default:
		return fmt.Sprintf("AccessKind(%d)", int(a.Kind))
	}
}

// RouteSpec is the declaration of one mounted route.
type RouteSpec struct {
	Method string
	// Pattern is the chi route pattern exactly as mounted, including path
	// parameter braces and any trailing slash.
	Pattern     string
	TenantScope TenantScope
	// ScopeReason says why a route is outside tenant isolation. It is required
	// for every scope but ScopeTenant, and empty for ScopeTenant.
	ScopeReason string
	Access      AccessRule
	// AllowPendingMerchant keeps the route open to a merchant that is still
	// pending approval. Payment routes leave it false.
	AllowPendingMerchant bool
	// RequireStepUp demands a recent re-authentication of the user.
	RequireStepUp bool
}

// Key identifies the route in a registry: `METHOD pattern`.
func (s RouteSpec) Key() string { return RouteKey(s.Method, s.Pattern) }

// RouteKey builds the registry key of a mounted route. The method is
// upper-cased; the pattern is kept exactly as chi reports it.
func RouteKey(method, pattern string) string {
	return strings.ToUpper(strings.TrimSpace(method)) + " " + strings.TrimSpace(pattern)
}

// ErrInvalidRouteSpec is returned when a RouteSpec is incomplete or
// contradicts itself.
var ErrInvalidRouteSpec = errors.New("invalid route spec")

// Validate checks that the route declares a method, a pattern, a tenant scope
// and an access rule, and that the four agree with each other.
func (s RouteSpec) Validate() error {
	if strings.TrimSpace(s.Method) == "" || !strings.HasPrefix(strings.TrimSpace(s.Pattern), "/") {
		return s.invalid("method and an absolute pattern are required")
	}
	if err := s.validateAccess(); err != nil {
		return err
	}
	return s.validateScope()
}

func (s RouteSpec) validateAccess() error {
	hasPermission := strings.TrimSpace(s.Access.Permission) != ""
	switch s.Access.Kind {
	case AccessPublic:
		if hasPermission || s.RequireStepUp || s.AllowPendingMerchant {
			return s.invalid("a public route takes no permission, step-up or merchant status rule")
		}
	case AccessAuthenticated:
		if hasPermission {
			return s.invalid("an authenticated route takes no permission")
		}
	case AccessMerchant, AccessPlatform:
		if !hasPermission {
			return s.invalid("the access rule needs a permission")
		}
	default:
		return s.invalid("no access rule declared")
	}
	return nil
}

func (s RouteSpec) validateScope() error {
	hasReason := strings.TrimSpace(s.ScopeReason) != ""
	kind := s.Access.Kind
	switch s.TenantScope {
	case ScopeTenant:
		if hasReason {
			return s.invalid("a tenant-scoped route takes no scope reason")
		}
		if kind != AccessMerchant && kind != AccessAuthenticated {
			return s.invalid("a tenant-scoped route needs a merchant principal")
		}
		return nil
	case ScopePublic:
		if kind != AccessPublic {
			return s.invalid("a public-scope route must declare public access")
		}
	case ScopePlatform:
		if kind != AccessPlatform {
			return s.invalid("a platform-scope route must declare a platform permission")
		}
	case ScopeSelf:
		if kind != AccessAuthenticated {
			return s.invalid("a self-scope route must declare authenticated access")
		}
	default:
		return s.invalid("no tenant scope declared")
	}
	if s.AllowPendingMerchant {
		// The merchant status gate runs on tenant-scoped routes only, so the
		// flag would promise an exemption nothing enforces.
		return s.invalid("only a tenant-scoped route can be open to a pending merchant")
	}
	if !hasReason {
		return s.invalid("a route outside tenant isolation needs a scope reason")
	}
	return nil
}

func (s RouteSpec) invalid(why string) error {
	return fmt.Errorf("%w: %s: %s", ErrInvalidRouteSpec, s.Key(), why)
}

// Guard builds the access middleware of a route from its declaration. Every
// bounded context mounts its routes through one, so the declaration is what
// runs.
type Guard func(RouteSpec) func(http.Handler) http.Handler

// ErrDuplicateRoute is returned when two specs declare the same method and
// pattern.
var ErrDuplicateRoute = errors.New("duplicate route spec")

// Registry is the set of declared routes of one router, without duplicates.
// It is immutable after NewRegistry.
type Registry struct {
	specs []RouteSpec
	byKey map[string]RouteSpec
}

// NewRegistry validates the specs and indexes them by method and pattern.
func NewRegistry(specs ...RouteSpec) (*Registry, error) {
	reg := &Registry{
		specs: make([]RouteSpec, 0, len(specs)),
		byKey: make(map[string]RouteSpec, len(specs)),
	}
	for _, spec := range specs {
		if err := spec.Validate(); err != nil {
			return nil, err
		}
		key := spec.Key()
		if _, dup := reg.byKey[key]; dup {
			return nil, fmt.Errorf("%w: %s", ErrDuplicateRoute, key)
		}
		reg.byKey[key] = spec
		reg.specs = append(reg.specs, spec)
	}
	return reg, nil
}

// Specs returns a copy of the declared routes, in declaration order.
func (r *Registry) Specs() []RouteSpec {
	out := make([]RouteSpec, len(r.specs))
	copy(out, r.specs)
	return out
}

// Lookup returns the declaration of a mounted route.
func (r *Registry) Lookup(method, pattern string) (RouteSpec, bool) {
	spec, ok := r.byKey[RouteKey(method, pattern)]
	return spec, ok
}
