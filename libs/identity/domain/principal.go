package domain

import (
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Audience, AudienceDashboard and AudiencePlatform are declared in
// refresh_token.go (same package). A token of one audience is never
// accepted by the routes of the other.

// PrincipalType is the kind of caller behind a request.
type PrincipalType string

// Principal types (to-be section 4.1).
const (
	// PrincipalUser is a merchant user signed in to the dashboard.
	PrincipalUser PrincipalType = "user"
	// PrincipalPlatformUser is a platform staff user signed in to the console.
	PrincipalPlatformUser PrincipalType = "platform_user"
	// PrincipalAPIKey is a merchant integration using a secret, restricted or
	// publishable API key.
	PrincipalAPIKey PrincipalType = "api_key"
)

// StepUpWindow is how long a password re-authentication stays valid for the
// routes that require step-up (to-be section 4.2).
const StepUpWindow = 5 * time.Minute

// Principal is the authenticated caller of one request. Build it with
// NewAPIKeyPrincipal, NewUserPrincipal or NewPlatformPrincipal, which resolve
// the permissions in code; nothing here is read from token claims.
type Principal struct {
	Type PrincipalType
	// ID is the user id, or the API key id for PrincipalAPIKey.
	ID uuid.UUID
	// MerchantID is the merchant the principal acts for. It is uuid.Nil for a
	// platform user, who acts across merchants.
	MerchantID uuid.UUID
	// Role is set for PrincipalUser only.
	Role Role
	// PlatformRole is set for PrincipalPlatformUser only.
	PlatformRole PlatformRole
	// APIKeyKind is set for PrincipalAPIKey only.
	APIKeyKind  APIKeyKind
	Permissions []Permission
	// AuthTime is when the user last proved the password. It is zero for an
	// API key, which can never satisfy step-up.
	AuthTime time.Time
	// Audience is set for the two user types only.
	Audience Audience
	// SessionID is the session (the sid claim) of a user's access token. It is
	// empty for an API key. Re-authentication carries it into the new token.
	SessionID string
	// RequestID is the id of the request the principal was built for; Actor
	// carries it into audit events.
	RequestID string
}

// NewAPIKeyPrincipal builds the principal of an API key, with the permissions
// of its kind: a secret key gets every merchant permission except the
// people-only ones, a restricted key its scopes, a publishable key only the
// publishable permissions.
func NewAPIKeyPrincipal(key APIKey) (Principal, error) {
	if err := requireID("api_key_id", key.ID); err != nil {
		return Principal{}, err
	}
	if err := requireID("merchant_id", key.MerchantID); err != nil {
		return Principal{}, err
	}
	var permissions []Permission
	switch key.Kind {
	case APIKeySecret:
		permissions = SecretKeyPermissions()
	case APIKeyRestricted:
		permissions = RestrictedKeyPermissions(key.Scopes)
	case APIKeyPublishable:
		permissions = PublishableKeyPermissions()
	default:
		return Principal{}, fmt.Errorf("%w: api key kind %q", ErrValidation, key.Kind)
	}
	return Principal{
		Type:        PrincipalAPIKey,
		ID:          key.ID,
		MerchantID:  key.MerchantID,
		APIKeyKind:  key.Kind,
		Permissions: permissions,
	}, nil
}

// NewUserPrincipal builds the principal of a merchant user from an active
// membership. The role comes from the membership, which the caller loaded
// from the database, and decides the permissions.
func NewUserPrincipal(membership Membership, authTime time.Time) (Principal, error) {
	if err := requireID("user_id", membership.UserID); err != nil {
		return Principal{}, err
	}
	if err := requireID("merchant_id", membership.MerchantID); err != nil {
		return Principal{}, err
	}
	if membership.Status != MembershipActive {
		return Principal{}, fmt.Errorf("%w: membership is %q", ErrValidation, membership.Status)
	}
	if !membership.Role.Valid() {
		return Principal{}, fmt.Errorf("%w: role %q", ErrValidation, membership.Role)
	}
	return Principal{
		Type:        PrincipalUser,
		ID:          membership.UserID,
		MerchantID:  membership.MerchantID,
		Role:        membership.Role,
		Permissions: RolePermissions(membership.Role),
		AuthTime:    authTime,
		Audience:    AudienceDashboard,
	}, nil
}

// NewPlatformPrincipal builds the principal of a platform staff user. The
// platform role comes from the staff record and decides the permissions.
func NewPlatformPrincipal(staff PlatformStaff, authTime time.Time) (Principal, error) {
	if err := requireID("user_id", staff.UserID); err != nil {
		return Principal{}, err
	}
	if !staff.Role.Valid() {
		return Principal{}, fmt.Errorf("%w: platform role %q", ErrValidation, staff.Role)
	}
	return Principal{
		Type:         PrincipalPlatformUser,
		ID:           staff.UserID,
		PlatformRole: staff.Role,
		Permissions:  PlatformRolePermissions(staff.Role),
		AuthTime:     authTime,
		Audience:     AudiencePlatform,
	}, nil
}

// WithRequestID returns the principal bound to the request it authenticated.
func (p Principal) WithRequestID(requestID string) Principal {
	p.RequestID = requestID
	return p
}

// WithSessionID returns the principal bound to the session of its access token.
func (p Principal) WithSessionID(sessionID string) Principal {
	p.SessionID = sessionID
	return p
}

// IsUser reports whether the principal is a person signed in with an access
// token: a merchant user or a platform staff user.
func (p Principal) IsUser() bool {
	return p.Type == PrincipalUser || p.Type == PrincipalPlatformUser
}

// Can reports whether the principal holds the permission.
func (p Principal) Can(permission Permission) bool {
	return slices.Contains(p.Permissions, permission)
}

// IsMerchant reports whether the principal acts for one merchant: a merchant
// user or an API key.
func (p Principal) IsMerchant() bool {
	return (p.Type == PrincipalUser || p.Type == PrincipalAPIKey) && p.MerchantID != uuid.Nil
}

// IsPlatform reports whether the principal is a platform staff user.
func (p Principal) IsPlatform() bool { return p.Type == PrincipalPlatformUser }

// IsPublishableKey reports whether the principal is a publishable API key,
// which may call only the routes that name a publishable permission.
func (p Principal) IsPublishableKey() bool {
	return p.Type == PrincipalAPIKey && p.APIKeyKind == APIKeyPublishable
}

// HasRecentAuth reports whether the user proved the password within
// StepUpWindow before now. An API key never has.
func (p Principal) HasRecentAuth(now time.Time) bool {
	if p.Type == PrincipalAPIKey || p.AuthTime.IsZero() {
		return false
	}
	return now.Sub(p.AuthTime) <= StepUpWindow
}

// Actor returns who the principal is for audit and attribution (to-be section
// 4.5): the user id for the two user types, the API key id for a key.
func (p Principal) Actor() (actor.Actor, error) {
	var actorType actor.Type
	switch p.Type {
	case PrincipalUser:
		actorType = actor.TypeUser
	case PrincipalPlatformUser:
		actorType = actor.TypePlatformUser
	case PrincipalAPIKey:
		actorType = actor.TypeAPIKey
	default:
		return actor.Actor{}, fmt.Errorf("%w: principal type %q", ErrValidation, p.Type)
	}
	if err := requireID("principal_id", p.ID); err != nil {
		return actor.Actor{}, err
	}
	return actor.New(actorType, p.ID.String(), p.RequestID)
}
