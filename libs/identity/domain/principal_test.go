package domain_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

const principalRequestID = "req-fixture-0001"

var (
	fixtureUserID     = uuid.MustParse("00000000-0000-4000-8000-0000000000a1")
	fixtureMerchantID = uuid.MustParse("00000000-0000-4000-8000-0000000000a2")
	fixtureAPIKeyID   = uuid.MustParse("00000000-0000-4000-8000-0000000000a3")
)

func fixtureAPIKey(kind domain.APIKeyKind, scopes ...string) domain.APIKey {
	return domain.APIKey{ID: fixtureAPIKeyID, MerchantID: fixtureMerchantID, Kind: kind, Scopes: scopes}
}

func fixtureMembership(role domain.Role) domain.Membership {
	return domain.Membership{
		MerchantID: fixtureMerchantID, UserID: fixtureUserID, Role: role, Status: domain.MembershipActive,
	}
}

// P2: Principal.Can for secret, restricted and publishable keys.
func TestNewAPIKeyPrincipal_PermissionsByKind(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		key     domain.APIKey
		granted []domain.Permission
		denied  []domain.Permission
	}{
		"secret": {
			key:     fixtureAPIKey(domain.APIKeySecret),
			granted: []domain.Permission{domain.PermPaymentsRead, domain.PermPaymentsWrite, domain.PermAPIKeysManage, domain.PermLogsRead},
			denied: []domain.Permission{
				domain.PermMembersManage, domain.PermSettingsWrite, domain.PermMerchantProfileWrite,
				domain.PermTokensCreate, domain.PermCheckoutConfirm,
			},
		},
		"secret ignores its scopes": {
			key:     fixtureAPIKey(domain.APIKeySecret, "members.manage"),
			granted: []domain.Permission{domain.PermPaymentsCapture},
			denied:  []domain.Permission{domain.PermMembersManage},
		},
		"restricted to payments.read": {
			key:     fixtureAPIKey(domain.APIKeyRestricted, "payments.read"),
			granted: []domain.Permission{domain.PermPaymentsRead},
			denied:  []domain.Permission{domain.PermPaymentsWrite, domain.PermPaymentsCapture, domain.PermLogsRead, domain.PermTokensCreate},
		},
		"restricted with a people-only scope": {
			key:     fixtureAPIKey(domain.APIKeyRestricted, "payments.read", "members.manage"),
			granted: []domain.Permission{domain.PermPaymentsRead},
			denied:  []domain.Permission{domain.PermMembersManage},
		},
		"publishable": {
			key:     fixtureAPIKey(domain.APIKeyPublishable),
			granted: []domain.Permission{domain.PermTokensCreate, domain.PermCheckoutConfirm},
			denied:  domain.MerchantPermissions(),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, err := domain.NewAPIKeyPrincipal(tc.key)
			if err != nil {
				t.Fatalf("NewAPIKeyPrincipal: %v", err)
			}
			if p.Type != domain.PrincipalAPIKey || p.ID != fixtureAPIKeyID || p.MerchantID != fixtureMerchantID {
				t.Fatalf("principal = %+v", p)
			}
			if !p.IsMerchant() || p.IsPlatform() {
				t.Fatalf("IsMerchant = %v, IsPlatform = %v; want true, false", p.IsMerchant(), p.IsPlatform())
			}
			if got, want := p.IsPublishableKey(), tc.key.Kind == domain.APIKeyPublishable; got != want {
				t.Fatalf("IsPublishableKey = %v, want %v", got, want)
			}
			for _, permission := range tc.granted {
				if !p.Can(permission) {
					t.Errorf("Can(%s) = false, want true", permission)
				}
			}
			for _, permission := range tc.denied {
				if p.Can(permission) {
					t.Errorf("Can(%s) = true, want false", permission)
				}
			}
		})
	}
}

func TestNewAPIKeyPrincipal_Rejects(t *testing.T) {
	t.Parallel()

	cases := map[string]domain.APIKey{
		"no id":        {MerchantID: fixtureMerchantID, Kind: domain.APIKeySecret},
		"no merchant":  {ID: fixtureAPIKeyID, Kind: domain.APIKeySecret},
		"no kind":      {ID: fixtureAPIKeyID, MerchantID: fixtureMerchantID},
		"unknown kind": {ID: fixtureAPIKeyID, MerchantID: fixtureMerchantID, Kind: domain.APIKeyKind("root")},
	}
	for name, key := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := domain.NewAPIKeyPrincipal(key); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("NewAPIKeyPrincipal err = %v, want ErrValidation", err)
			}
		})
	}
}

// P2: a merchant user holds exactly the permissions of the membership role.
func TestNewUserPrincipal(t *testing.T) {
	t.Parallel()

	for _, role := range []domain.Role{
		domain.RoleOwner, domain.RoleAdmin, domain.RoleDeveloper,
		domain.RoleOperations, domain.RoleRiskAnalyst, domain.RoleViewer,
	} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			p, err := domain.NewUserPrincipal(fixtureMembership(role), fixtureNow)
			if err != nil {
				t.Fatalf("NewUserPrincipal: %v", err)
			}
			if p.Type != domain.PrincipalUser || p.ID != fixtureUserID || p.MerchantID != fixtureMerchantID ||
				p.Role != role || p.Audience != domain.AudienceDashboard || !p.AuthTime.Equal(fixtureNow) {
				t.Fatalf("principal = %+v", p)
			}
			if !p.IsMerchant() || p.IsPlatform() || p.IsPublishableKey() {
				t.Fatalf("principal kind flags are wrong: %+v", p)
			}
			if !slices.Equal(p.Permissions, domain.RolePermissions(role)) {
				t.Fatalf("permissions = %v, want %v", p.Permissions, domain.RolePermissions(role))
			}
		})
	}
}

func TestNewUserPrincipal_Rejects(t *testing.T) {
	t.Parallel()

	mutate := func(change func(*domain.Membership)) domain.Membership {
		m := fixtureMembership(domain.RoleAdmin)
		change(&m)
		return m
	}
	cases := map[string]domain.Membership{
		"no user":            mutate(func(m *domain.Membership) { m.UserID = uuid.Nil }),
		"no merchant":        mutate(func(m *domain.Membership) { m.MerchantID = uuid.Nil }),
		"removed membership": mutate(func(m *domain.Membership) { m.Status = domain.MembershipRemoved }),
		"unknown role":       mutate(func(m *domain.Membership) { m.Role = domain.Role("root") }),
	}
	for name, membership := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := domain.NewUserPrincipal(membership, fixtureNow); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("NewUserPrincipal err = %v, want ErrValidation", err)
			}
		})
	}
}

// P2: a platform user holds platform permissions and no merchant.
func TestNewPlatformPrincipal(t *testing.T) {
	t.Parallel()

	staff := domain.PlatformStaff{UserID: fixtureUserID, Role: domain.PlatformAdmin}
	p, err := domain.NewPlatformPrincipal(staff, fixtureNow)
	if err != nil {
		t.Fatalf("NewPlatformPrincipal: %v", err)
	}
	if p.Type != domain.PrincipalPlatformUser || p.ID != fixtureUserID || p.MerchantID != uuid.Nil ||
		p.PlatformRole != domain.PlatformAdmin || p.Audience != domain.AudiencePlatform {
		t.Fatalf("principal = %+v", p)
	}
	if p.IsMerchant() || !p.IsPlatform() {
		t.Fatalf("IsMerchant = %v, IsPlatform = %v; want false, true", p.IsMerchant(), p.IsPlatform())
	}
	if !p.Can(domain.PermPlatformMerchantsManage) || p.Can(domain.PermPaymentsRead) {
		t.Fatalf("platform permissions = %v", p.Permissions)
	}

	support, err := domain.NewPlatformPrincipal(domain.PlatformStaff{UserID: fixtureUserID, Role: domain.PlatformSupport}, fixtureNow)
	if err != nil {
		t.Fatalf("NewPlatformPrincipal(support): %v", err)
	}
	if len(support.Permissions) != 0 {
		t.Fatalf("platform_support permissions = %v, want none", support.Permissions)
	}

	for name, bad := range map[string]domain.PlatformStaff{
		"no user":      {Role: domain.PlatformAdmin},
		"unknown role": {UserID: fixtureUserID, Role: domain.PlatformRole("root")},
	} {
		if _, err := domain.NewPlatformPrincipal(bad, fixtureNow); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v, want ErrValidation", name, err)
		}
	}
}

func TestPrincipal_HasRecentAuth(t *testing.T) {
	t.Parallel()

	user := func(authTime time.Time) domain.Principal {
		p, err := domain.NewUserPrincipal(fixtureMembership(domain.RoleOwner), authTime)
		if err != nil {
			t.Fatalf("NewUserPrincipal: %v", err)
		}
		return p
	}
	key, err := domain.NewAPIKeyPrincipal(fixtureAPIKey(domain.APIKeySecret))
	if err != nil {
		t.Fatalf("NewAPIKeyPrincipal: %v", err)
	}
	keyWithAuthTime := key
	keyWithAuthTime.AuthTime = fixtureNow

	cases := map[string]struct {
		principal domain.Principal
		want      bool
	}{
		"just authenticated":         {user(fixtureNow), true},
		"exactly at the window":      {user(fixtureNow.Add(-domain.StepUpWindow)), true},
		"one second past the window": {user(fixtureNow.Add(-domain.StepUpWindow - time.Second)), false},
		"no auth time":               {user(time.Time{}), false},
		"api key":                    {key, false},
		"api key never steps up":     {keyWithAuthTime, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := tc.principal.HasRecentAuth(fixtureNow); got != tc.want {
				t.Fatalf("HasRecentAuth = %v, want %v", got, tc.want)
			}
		})
	}
}

// P2: Principal.Actor maps each principal type to its actor (to-be section 4.5).
func TestPrincipal_Actor(t *testing.T) {
	t.Parallel()

	user, err := domain.NewUserPrincipal(fixtureMembership(domain.RoleViewer), fixtureNow)
	if err != nil {
		t.Fatalf("NewUserPrincipal: %v", err)
	}
	platform, err := domain.NewPlatformPrincipal(domain.PlatformStaff{UserID: fixtureUserID, Role: domain.PlatformAdmin}, fixtureNow)
	if err != nil {
		t.Fatalf("NewPlatformPrincipal: %v", err)
	}
	cases := map[string]struct {
		principal domain.Principal
		want      actor.Actor
	}{
		"merchant user": {user, actor.Actor{Type: actor.TypeUser, ID: fixtureUserID.String(), RequestID: principalRequestID}},
		"platform user": {platform, actor.Actor{Type: actor.TypePlatformUser, ID: fixtureUserID.String(), RequestID: principalRequestID}},
	}
	for _, kind := range []domain.APIKeyKind{domain.APIKeySecret, domain.APIKeyRestricted, domain.APIKeyPublishable} {
		key, err := domain.NewAPIKeyPrincipal(fixtureAPIKey(kind))
		if err != nil {
			t.Fatalf("NewAPIKeyPrincipal(%s): %v", kind, err)
		}
		cases[string(kind)+" key"] = struct {
			principal domain.Principal
			want      actor.Actor
		}{key, actor.Actor{Type: actor.TypeAPIKey, ID: fixtureAPIKeyID.String(), RequestID: principalRequestID}}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.principal.WithRequestID(principalRequestID).Actor()
			if err != nil {
				t.Fatalf("Actor: %v", err)
			}
			if got != tc.want {
				t.Fatalf("Actor = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestPrincipal_Actor_RejectsAZeroPrincipal(t *testing.T) {
	t.Parallel()

	for name, p := range map[string]domain.Principal{
		"zero":  {},
		"no id": {Type: domain.PrincipalUser},
	} {
		if _, err := p.Actor(); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: Actor err = %v, want ErrValidation", name, err)
		}
	}
}
