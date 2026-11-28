package domain

import "slices"

// Permission names one thing a principal may do. Permissions are resolved in
// code from the role or the API key kind at request time; they are never read
// from a token (to-be section 4.3).
type Permission string

// Merchant permissions: the rows of the role matrix in to-be section 4.3.
const (
	PermPaymentsRead         Permission = "payments.read"
	PermPaymentsWrite        Permission = "payments.write"
	PermPaymentsCapture      Permission = "payments.capture"
	PermPaymentsCancel       Permission = "payments.cancel"
	PermRefundsCreate        Permission = "refunds.create"
	PermReviewsResolve       Permission = "reviews.resolve"
	PermCatalogWrite         Permission = "catalog.write"
	PermCheckoutWrite        Permission = "checkout.write"
	PermSettingsWrite        Permission = "settings.write"
	PermAPIKeysManage        Permission = "api_keys.manage"
	PermWebhooksManage       Permission = "webhooks.manage"
	PermLogsRead             Permission = "logs.read"
	PermMembersManage        Permission = "members.manage"
	PermMerchantProfileWrite Permission = "merchant.profile.write"
)

// Publishable permissions: the only ones a publishable key holds. No merchant
// role and no secret key has them.
const (
	PermTokensCreate    Permission = "tokens.create"
	PermCheckoutConfirm Permission = "checkout.confirm"
)

// Platform permissions, held by platform staff in the console. They are
// checked only against a platform principal, so PermReviewsResolve is reused
// for the review queue of merchants in `platform` review mode.
const (
	PermPlatformMerchantsManage Permission = "merchants.manage"
	PermPlatformStaffManage     Permission = "staff.manage"
	PermPlatformMetricsRead     Permission = "metrics.read"
)

var merchantPermissions = []Permission{
	PermPaymentsRead,
	PermPaymentsWrite,
	PermPaymentsCapture,
	PermPaymentsCancel,
	PermRefundsCreate,
	PermReviewsResolve,
	PermCatalogWrite,
	PermCheckoutWrite,
	PermSettingsWrite,
	PermAPIKeysManage,
	PermWebhooksManage,
	PermLogsRead,
	PermMembersManage,
	PermMerchantProfileWrite,
}

// peopleOnlyPermissions are the merchant permissions no API key may hold.
var peopleOnlyPermissions = []Permission{
	PermMembersManage,
	PermSettingsWrite,
	PermMerchantProfileWrite,
}

var publishableKeyPermissions = []Permission{PermTokensCreate, PermCheckoutConfirm}

var rolePermissions = map[Role][]Permission{
	RoleOwner: merchantPermissions,
	RoleAdmin: {
		PermPaymentsRead, PermPaymentsWrite, PermPaymentsCapture, PermPaymentsCancel,
		PermRefundsCreate, PermReviewsResolve, PermCatalogWrite, PermCheckoutWrite,
		PermSettingsWrite, PermAPIKeysManage, PermWebhooksManage, PermLogsRead,
		PermMembersManage,
	},
	RoleDeveloper: {
		PermPaymentsRead, PermPaymentsWrite, PermCatalogWrite, PermCheckoutWrite,
		PermAPIKeysManage, PermWebhooksManage, PermLogsRead,
	},
	RoleOperations: {
		PermPaymentsRead, PermPaymentsWrite, PermPaymentsCapture, PermPaymentsCancel,
		PermRefundsCreate, PermCatalogWrite, PermCheckoutWrite,
	},
	RoleRiskAnalyst: {PermPaymentsRead, PermReviewsResolve},
	RoleViewer:      {PermPaymentsRead},
}

var platformRolePermissions = map[PlatformRole][]Permission{
	PlatformAdmin: {
		PermPlatformMerchantsManage, PermPlatformStaffManage, PermReviewsResolve, PermPlatformMetricsRead,
	},
}

// MerchantPermissions returns the 14 merchant permissions, in matrix order.
func MerchantPermissions() []Permission { return slices.Clone(merchantPermissions) }

// IsMerchantPermission reports whether p is one of the merchant permissions.
func IsMerchantPermission(p Permission) bool { return slices.Contains(merchantPermissions, p) }

// RolePermissions returns the permissions of a merchant role, and none for an
// unknown role.
func RolePermissions(role Role) []Permission { return slices.Clone(rolePermissions[role]) }

// SecretKeyPermissions returns what a secret API key may do: every merchant
// permission except the people-only ones.
func SecretKeyPermissions() []Permission {
	return slices.DeleteFunc(MerchantPermissions(), func(p Permission) bool {
		return slices.Contains(peopleOnlyPermissions, p)
	})
}

// RestrictedKeyPermissions returns what a restricted API key may do: the
// scopes chosen at creation that a secret key also holds. An unknown or
// people-only scope grants nothing.
func RestrictedKeyPermissions(scopes []string) []Permission {
	return slices.DeleteFunc(SecretKeyPermissions(), func(p Permission) bool {
		return !slices.Contains(scopes, string(p))
	})
}

// PublishableKeyPermissions returns the two permissions of a publishable key.
func PublishableKeyPermissions() []Permission { return slices.Clone(publishableKeyPermissions) }

// PlatformPermissions returns every permission a platform role can hold.
func PlatformPermissions() []Permission { return PlatformRolePermissions(PlatformAdmin) }

// IsPlatformPermission reports whether p is one of the platform permissions.
func IsPlatformPermission(p Permission) bool {
	return slices.Contains(platformRolePermissions[PlatformAdmin], p)
}

// PlatformRolePermissions returns the permissions of a platform role.
// platform_support is defined later and holds none.
func PlatformRolePermissions(role PlatformRole) []Permission {
	return slices.Clone(platformRolePermissions[role])
}
