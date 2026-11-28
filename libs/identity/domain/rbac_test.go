package domain_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// roleMatrix is the table of to-be section 4.3, transcribed as written there:
// one row per permission, one column per role, `x` where the role holds it.
// The tests below are generated from it, so the code is checked against the
// design table and not against itself.
const roleMatrix = `
permission             | owner | admin | developer | operations | risk_analyst | viewer
payments.read          |   x   |   x   |     x     |     x      |      x       |   x
payments.write         |   x   |   x   |     x     |     x      |              |
payments.capture       |   x   |   x   |           |     x      |              |
payments.cancel        |   x   |   x   |           |     x      |              |
refunds.create         |   x   |   x   |           |     x      |              |
reviews.resolve        |   x   |   x   |           |            |      x       |
catalog.write          |   x   |   x   |     x     |     x      |              |
checkout.write         |   x   |   x   |     x     |     x      |              |
settings.write         |   x   |   x   |           |            |              |
api_keys.manage        |   x   |   x   |     x     |            |              |
webhooks.manage        |   x   |   x   |     x     |            |              |
logs.read              |   x   |   x   |     x     |            |              |
members.manage         |   x   |   x   |           |            |              |
merchant.profile.write |   x   |       |           |            |              |
`

const (
	wantRoleCount               = 6
	wantMerchantPermissionCount = 14
	matrixGranted               = "x"
)

// matrixCell is one role × permission cell of the design table.
type matrixCell struct {
	role       domain.Role
	permission domain.Permission
	granted    bool
}

func parseRoleMatrix(t *testing.T) (roles []domain.Role, permissions []domain.Permission, cells []matrixCell) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(roleMatrix), "\n")
	for _, name := range strings.Split(lines[0], "|")[1:] {
		roles = append(roles, domain.Role(strings.TrimSpace(name)))
	}
	for _, line := range lines[1:] {
		columns := strings.Split(line, "|")
		if len(columns) != len(roles)+1 {
			t.Fatalf("matrix row %q has %d columns, want %d", line, len(columns), len(roles)+1)
		}
		permission := domain.Permission(strings.TrimSpace(columns[0]))
		permissions = append(permissions, permission)
		for i, mark := range columns[1:] {
			cells = append(cells, matrixCell{
				role:       roles[i],
				permission: permission,
				granted:    strings.TrimSpace(mark) == matrixGranted,
			})
		}
	}
	return roles, permissions, cells
}

// P1: every role × permission cell is allowed or denied exactly as the design
// table says (spec 08 acceptance criterion 3).
func TestRolePermissions_MatchTheDesignMatrix(t *testing.T) {
	t.Parallel()

	roles, permissions, cells := parseRoleMatrix(t)
	if len(roles) != wantRoleCount || len(permissions) != wantMerchantPermissionCount {
		t.Fatalf("matrix is %d roles x %d permissions, want %d x %d",
			len(roles), len(permissions), wantRoleCount, wantMerchantPermissionCount)
	}
	if got := domain.MerchantPermissions(); !slices.Equal(got, permissions) {
		t.Fatalf("MerchantPermissions() = %v, want the matrix rows %v", got, permissions)
	}

	for _, cell := range cells {
		t.Run(string(cell.role)+"/"+string(cell.permission), func(t *testing.T) {
			t.Parallel()
			if !cell.role.Valid() {
				t.Fatalf("matrix role %q is not a domain role", cell.role)
			}
			got := slices.Contains(domain.RolePermissions(cell.role), cell.permission)
			if got != cell.granted {
				t.Fatalf("role %s holds %s = %v, want %v", cell.role, cell.permission, got, cell.granted)
			}
		})
	}
}

// P1: no merchant role holds a publishable or a platform-only permission, and
// a role grants nothing outside the 14 merchant permissions.
func TestRolePermissions_StayInsideTheMerchantSet(t *testing.T) {
	t.Parallel()

	roles, _, _ := parseRoleMatrix(t)
	for _, role := range roles {
		for _, permission := range domain.RolePermissions(role) {
			if !domain.IsMerchantPermission(permission) {
				t.Errorf("role %s holds %s, which is not a merchant permission", role, permission)
			}
		}
		for _, permission := range domain.PublishableKeyPermissions() {
			if slices.Contains(domain.RolePermissions(role), permission) {
				t.Errorf("role %s holds the publishable permission %s", role, permission)
			}
		}
	}
}

func TestRolePermissions_UnknownRoleHoldsNothing(t *testing.T) {
	t.Parallel()

	if got := domain.RolePermissions(domain.Role("root")); len(got) != 0 {
		t.Fatalf("RolePermissions(unknown) = %v, want none", got)
	}
}

func TestRolePermissions_ReturnsACopy(t *testing.T) {
	t.Parallel()

	domain.RolePermissions(domain.RoleViewer)[0] = domain.PermMembersManage
	domain.MerchantPermissions()[0] = domain.PermMembersManage
	if got := domain.RolePermissions(domain.RoleViewer); !slices.Equal(got, []domain.Permission{domain.PermPaymentsRead}) {
		t.Fatalf("viewer permissions were mutated through the returned slice: %v", got)
	}
	if got := domain.RolePermissions(domain.RoleOwner)[0]; got != domain.PermPaymentsRead {
		t.Fatalf("owner permissions were mutated through MerchantPermissions(): %v", got)
	}
}

// P1: a secret key holds every merchant permission except the people-only
// ones (spec 08 guideline 7).
func TestSecretKeyPermissions_ExcludePeopleOnly(t *testing.T) {
	t.Parallel()

	peopleOnly := []domain.Permission{
		domain.PermMembersManage, domain.PermSettingsWrite, domain.PermMerchantProfileWrite,
	}
	secret := domain.SecretKeyPermissions()
	for _, permission := range domain.MerchantPermissions() {
		want := !slices.Contains(peopleOnly, permission)
		if got := slices.Contains(secret, permission); got != want {
			t.Errorf("secret key holds %s = %v, want %v", permission, got, want)
		}
	}
	if want := wantMerchantPermissionCount - len(peopleOnly); len(secret) != want {
		t.Fatalf("secret key holds %d permissions, want %d", len(secret), want)
	}
}

func TestPublishableKeyPermissions(t *testing.T) {
	t.Parallel()

	want := []domain.Permission{domain.PermTokensCreate, domain.PermCheckoutConfirm}
	got := domain.PublishableKeyPermissions()
	if !slices.Equal(got, want) {
		t.Fatalf("PublishableKeyPermissions() = %v, want %v", got, want)
	}
	for _, permission := range got {
		if domain.IsMerchantPermission(permission) {
			t.Errorf("publishable permission %s is also a merchant permission", permission)
		}
	}
}

func TestRestrictedKeyPermissions(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		scopes []string
		want   []domain.Permission
	}{
		"no scopes":  {nil, []domain.Permission{}},
		"one scope":  {[]string{"payments.read"}, []domain.Permission{domain.PermPaymentsRead}},
		"two scopes": {[]string{"logs.read", "payments.read"}, []domain.Permission{domain.PermPaymentsRead, domain.PermLogsRead}},
		"people-only scopes grant nothing": {
			[]string{"members.manage", "settings.write", "merchant.profile.write"}, []domain.Permission{},
		},
		"publishable and unknown scopes grant nothing": {
			[]string{"tokens.create", "checkout.confirm", "everything", "*"}, []domain.Permission{},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := domain.RestrictedKeyPermissions(tc.scopes); !slices.Equal(got, tc.want) {
				t.Fatalf("RestrictedKeyPermissions(%v) = %v, want %v", tc.scopes, got, tc.want)
			}
		})
	}
}

func TestPlatformRolePermissions(t *testing.T) {
	t.Parallel()

	admin := domain.PlatformRolePermissions(domain.PlatformAdmin)
	want := []domain.Permission{
		domain.PermPlatformMerchantsManage, domain.PermPlatformStaffManage,
		domain.PermReviewsResolve, domain.PermPlatformMetricsRead,
	}
	if !slices.Equal(admin, want) {
		t.Fatalf("platform_admin permissions = %v, want %v", admin, want)
	}
	if !slices.Equal(domain.PlatformPermissions(), want) {
		t.Fatalf("PlatformPermissions() = %v, want %v", domain.PlatformPermissions(), want)
	}
	for _, permission := range want {
		if !domain.IsPlatformPermission(permission) {
			t.Errorf("IsPlatformPermission(%s) = false", permission)
		}
	}
	if domain.IsPlatformPermission(domain.PermPaymentsRead) {
		t.Error("payments.read is not a platform permission")
	}
	if got := domain.PlatformRolePermissions(domain.PlatformSupport); len(got) != 0 {
		t.Fatalf("platform_support permissions = %v, want none until the role is defined", got)
	}
}
