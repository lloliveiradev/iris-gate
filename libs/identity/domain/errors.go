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
	// ErrInvitationUnavailable is returned when an invitation cannot be claimed
	// or revoked: its token is unknown, or it is expired, revoked or already
	// accepted. The cases share one error so a caller cannot tell them apart.
	ErrInvitationUnavailable = errors.New("invitation unavailable")

	// ErrPlatformStaffNotFound is returned when the user is not platform staff.
	ErrPlatformStaffNotFound = errors.New("platform staff not found")
	// ErrPlatformStaffExists is returned when the user is already platform staff.
	ErrPlatformStaffExists = errors.New("platform staff already exists")

	// ErrRefreshTokenNotFound is returned when no refresh token matches the hash.
	ErrRefreshTokenNotFound = errors.New("refresh token not found")
	// ErrRefreshTokenInvalid is returned for a refresh token that is unknown,
	// malformed or expired. Nothing is revoked.
	ErrRefreshTokenInvalid = errors.New("refresh token invalid")
	// ErrRefreshTokenReused is returned for a refresh token presented after it
	// was revoked, or after it was rotated and the grace window passed. Its
	// whole family has been revoked (ADR-0005).
	ErrRefreshTokenReused = errors.New("refresh token reused")
	// ErrSessionRevoked is returned when a refresh finds that the user is
	// disabled, the membership was removed, the staff record is gone or the
	// merchant is suspended. The family has been revoked.
	ErrSessionRevoked = errors.New("session revoked")
	// ErrConcurrentRefresh is returned when a refresh token rotated within the
	// grace window is presented again and its successor is not in this
	// process's grace cache. The family stays intact; the client may retry.
	ErrConcurrentRefresh = errors.New("concurrent refresh")
	// ErrUserTokenNotFound is returned when no user token of the purpose matches the hash.
	ErrUserTokenNotFound = errors.New("user token not found")
)
