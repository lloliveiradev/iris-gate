package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Role is a member's role in a merchant. It decides the member's permissions
// (to-be section 4.3).
type Role string

// Merchant roles. A merchant has exactly one active owner.
const (
	RoleOwner       Role = "owner"
	RoleAdmin       Role = "admin"
	RoleDeveloper   Role = "developer"
	RoleOperations  Role = "operations"
	RoleRiskAnalyst Role = "risk_analyst"
	RoleViewer      Role = "viewer"
)

// Valid reports whether r is one of the merchant roles.
func (r Role) Valid() bool {
	switch r {
	case RoleOwner, RoleAdmin, RoleDeveloper, RoleOperations, RoleRiskAnalyst, RoleViewer:
		return true
	default:
		return false
	}
}

// MembershipStatus is the lifecycle state of a Membership.
type MembershipStatus string

// Membership statuses. A removed membership keeps its row, so inviting the
// same user again reactivates it.
const (
	MembershipActive  MembershipStatus = "active"
	MembershipRemoved MembershipStatus = "removed"
)

// Membership links a user to a merchant with one role. A user may be a member
// of many merchants; (MerchantID, UserID) identifies the membership.
type Membership struct {
	MerchantID uuid.UUID
	UserID     uuid.UUID
	Role       Role
	Status     MembershipStatus
	CreatedAt  time.Time
}

// NewMembership validates its input and returns an active membership.
// Postgres, not this constructor, guarantees the single active owner: the
// rule spans every membership of the merchant.
func NewMembership(merchantID, userID uuid.UUID, role Role, now time.Time) (Membership, error) {
	if err := requireID("merchant_id", merchantID); err != nil {
		return Membership{}, err
	}
	if err := requireID("user_id", userID); err != nil {
		return Membership{}, err
	}
	if !role.Valid() {
		return Membership{}, fmt.Errorf("%w: role %q", ErrValidation, role)
	}
	return Membership{
		MerchantID: merchantID,
		UserID:     userID,
		Role:       role,
		Status:     MembershipActive,
		CreatedAt:  now,
	}, nil
}
