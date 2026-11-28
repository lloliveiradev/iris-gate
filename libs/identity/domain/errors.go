package domain

import "errors"

// Domain errors of the identity context. Adapters map them to HTTP answers
// or CLI messages.
var (
	// ErrValidation is returned when an input breaks a domain rule.
	ErrValidation = errors.New("validation")
	// ErrInvalidStatusTransition is returned when a status transition is not
	// allowed from the entity's current status.
	ErrInvalidStatusTransition = errors.New("invalid status transition")

	// ErrMerchantNotFound is returned when no merchant matches the lookup.
	ErrMerchantNotFound = errors.New("merchant not found")
	// ErrDocumentExists is returned when a merchant with the same document exists.
	ErrDocumentExists = errors.New("document already exists")

	// ErrAPIKeyNotFound is returned when no API key matches the lookup.
	ErrAPIKeyNotFound = errors.New("api key not found")
	// ErrAPIKeyInvalid is returned for a malformed token or a secret that does not match.
	ErrAPIKeyInvalid = errors.New("api key invalid")
	// ErrAPIKeyRevoked is returned when a revoked key is presented.
	ErrAPIKeyRevoked = errors.New("api key revoked")

	// ErrAccessTokenInvalid is returned for an access token that must not be
	// trusted, or whose user, membership or staff record no longer stands.
	ErrAccessTokenInvalid = errors.New("access token invalid")

	// ErrInvalidCredentials is returned when a password does not prove the
	// user: a wrong password, a user with no password, or a user who may not
	// sign in (disabled or gone). The cases share one error so a caller cannot
	// tell them apart.
	ErrInvalidCredentials = errors.New("invalid credentials")

	// ErrUserNotFound is returned when no user matches the lookup.
	ErrUserNotFound = errors.New("user not found")
	// ErrUserEmailExists is returned when a user with the same email exists.
	ErrUserEmailExists = errors.New("user email already exists")

	// ErrMembershipNotFound is returned when the user is not a member of the merchant.
	ErrMembershipNotFound = errors.New("membership not found")
	// ErrMembershipExists is returned when the user already has a membership in
	// the merchant, active or removed.
	ErrMembershipExists = errors.New("membership already exists")
	// ErrMerchantOwnerExists is returned when a merchant would get a second
	// active owner.
	ErrMerchantOwnerExists = errors.New("merchant already has an active owner")

	// ErrInvitationNotFound is returned when no invitation matches the lookup.
	ErrInvitationNotFound = errors.New("invitation not found")

	// ErrPlatformStaffNotFound is returned when the user is not platform staff.
	ErrPlatformStaffNotFound = errors.New("platform staff not found")
	// ErrPlatformStaffExists is returned when the user is already platform staff.
	ErrPlatformStaffExists = errors.New("platform staff already exists")

	// ErrRefreshTokenNotFound is returned when no refresh token matches the hash.
	ErrRefreshTokenNotFound = errors.New("refresh token not found")
	// ErrUserTokenNotFound is returned when no user token of the purpose matches the hash.
	ErrUserTokenNotFound = errors.New("user token not found")
)
