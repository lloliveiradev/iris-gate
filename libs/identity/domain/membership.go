package domain

import (
	"errors"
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
//
// ChangeRole and Remove leave a row whose role is owner untouched, and
// Reactivate cannot assign the owner role. TransferOwnership is the one
// transition that moves it, and it takes every membership of the merchant
// because the single active owner spans them. Postgres still enforces that
// rule with merchant_memberships_one_owner_idx, which is checked row by row,
// so the caller stores the demoted owner before the new one.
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

// Errors of membership transitions. ErrCannotRemoveOwner is the one adapters
// map to cannot_remove_owner. Each is wrapped at the return site so errors.Is
// matches it.
var (
	// ErrCannotChangeOwner is returned when ChangeRole is asked to change a
	// membership whose role is owner. Ownership moves only through a transfer.
	// Adapters map it to cannot_change_owner. The HTTP handler must match this
	// sentinel before the generic 400 and 409 branches. It is not wrapped in
	// ErrValidation or ErrInvalidStatusTransition.
	ErrCannotChangeOwner = errors.New("cannot change owner")
	// ErrCannotAssignOwner is returned when ChangeRole or Reactivate is asked
	// to set the owner role. It is wrapped with ErrValidation: the role is a
	// bad input for these transitions. The owner role is assigned when the
	// membership is created and moves only through a transfer.
	ErrCannotAssignOwner = errors.New("cannot assign owner")
	// ErrCannotRemoveOwner is returned when Remove is asked to remove a
	// membership whose role is owner. Adapters map it to cannot_remove_owner.
	ErrCannotRemoveOwner = errors.New("cannot remove owner")
	// ErrOwnerMismatch is returned when TransferOwnership's expected owner is
	// not the merchant's active owner, including when the merchant has none.
	// Nothing is changed. It is not wrapped in ErrValidation or
	// ErrInvalidStatusTransition, so an adapter can match it before the
	// generic 400 and 409 branches.
	ErrOwnerMismatch = errors.New("owner mismatch")
)

// ChangeRole sets the role of an active membership to admin, developer,
// operations, risk_analyst or viewer. Setting the role the membership already
// holds succeeds, so a retried call with the same role does not fail.
//
// The owner role as a target answers ErrCannotAssignOwner. A row whose role
// is already owner answers ErrCannotChangeOwner, whatever the target, the
// status or the clock: this method does not demote an owner. A membership
// that is not active answers ErrInvalidStatusTransition. now is the caller's
// clock: the zero time answers ErrValidation and changes nothing. The instant
// is not stored; merchant_memberships keeps created_at only.
func (m *Membership) ChangeRole(role Role, now time.Time) error {
	if m.Role == RoleOwner {
		return fmt.Errorf("%w: owner membership", ErrCannotChangeOwner)
	}
	if m.Status != MembershipActive {
		return fmt.Errorf("%w: cannot change role from %s", ErrInvalidStatusTransition, m.Status)
	}
	if err := requireAssignableRole(role); err != nil {
		return err
	}
	if err := requireClock(now); err != nil {
		return err
	}
	m.Role = role
	return nil
}

// Remove marks an active membership removed. A row whose role is owner
// answers ErrCannotRemoveOwner and is left unchanged. A membership that is
// not active, including one already removed, answers
// ErrInvalidStatusTransition. now follows the same clock rule as ChangeRole.
func (m *Membership) Remove(now time.Time) error {
	if m.Role == RoleOwner {
		return fmt.Errorf("%w: owner membership", ErrCannotRemoveOwner)
	}
	if m.Status != MembershipActive {
		return fmt.Errorf("%w: cannot remove from %s", ErrInvalidStatusTransition, m.Status)
	}
	if err := requireClock(now); err != nil {
		return err
	}
	m.Status = MembershipRemoved
	return nil
}

// Reactivate brings a removed membership back to active with an assignable
// role. The owner role as a target answers ErrCannotAssignOwner, so this
// method cannot create an active owner. Any other source status answers
// ErrInvalidStatusTransition, including a second Reactivate. now follows the
// same clock rule as ChangeRole.
func (m *Membership) Reactivate(role Role, now time.Time) error {
	if m.Status != MembershipRemoved {
		return fmt.Errorf("%w: cannot reactivate from %s", ErrInvalidStatusTransition, m.Status)
	}
	if err := requireAssignableRole(role); err != nil {
		return err
	}
	if err := requireClock(now); err != nil {
		return err
	}
	m.Role = role
	m.Status = MembershipActive
	return nil
}

// TransferOwnership moves the active owner to admin and targetUser to owner.
// expectedOwner must be that active owner: any other id answers
// ErrOwnerMismatch and the memberships are left unchanged, so a caller acting
// on a stale owner cannot demote whoever holds the role now. More than one
// active owner answers ErrMerchantOwnerExists. A missing target answers
// ErrMembershipNotFound. A target that is not active answers
// ErrInvalidStatusTransition. The zero time answers ErrValidation. When the
// target already is that owner, nothing changes and that membership is
// returned twice.
//
// The two results are in the order they must be stored. The partial unique
// index is checked row by row, so the demoted owner is first and the new
// owner is second. The input slice is not modified.
func TransferOwnership(memberships []Membership, expectedOwner, targetUser uuid.UUID, now time.Time) (Membership, Membership, error) {
	if err := requireClock(now); err != nil {
		return Membership{}, Membership{}, err
	}
	owner, owners := activeOwnerOf(memberships)
	switch owners {
	case 0:
		return Membership{}, Membership{}, fmt.Errorf("%w: no active owner", ErrOwnerMismatch)
	case 1:
	default:
		return Membership{}, Membership{}, fmt.Errorf("%w: %d active owners", ErrMerchantOwnerExists, owners)
	}
	if owner.UserID != expectedOwner {
		return Membership{}, Membership{}, fmt.Errorf("%w: active owner differs", ErrOwnerMismatch)
	}
	target, ok := membershipByUser(memberships, targetUser)
	if !ok {
		return Membership{}, Membership{}, ErrMembershipNotFound
	}
	if target.Status != MembershipActive {
		return Membership{}, Membership{}, fmt.Errorf("%w: cannot transfer ownership to %s",
			ErrInvalidStatusTransition, target.Status)
	}
	if target.UserID == owner.UserID {
		return owner, owner, nil
	}
	demoted := owner
	demoted.Role = RoleAdmin
	promoted := target
	promoted.Role = RoleOwner
	return demoted, promoted, nil
}

func activeOwnerOf(memberships []Membership) (Membership, int) {
	var found Membership
	n := 0
	for _, m := range memberships {
		if m.Role == RoleOwner && m.Status == MembershipActive {
			found = m
			n++
		}
	}
	return found, n
}

func membershipByUser(memberships []Membership, userID uuid.UUID) (Membership, bool) {
	for _, m := range memberships {
		if m.UserID == userID {
			return m, true
		}
	}
	return Membership{}, false
}

// requireAssignableRole accepts the roles ChangeRole and Reactivate may set.
// Owner is a valid merchant role and still refused here.
func requireAssignableRole(role Role) error {
	switch role {
	case RoleAdmin, RoleDeveloper, RoleOperations, RoleRiskAnalyst, RoleViewer:
		return nil
	case RoleOwner:
		return fmt.Errorf("%w: %w: role %q", ErrValidation, ErrCannotAssignOwner, role)
	default:
		return fmt.Errorf("%w: role %q", ErrValidation, role)
	}
}

// requireClock rejects the zero time. Transitions take the caller's clock so
// a missing clock cannot be mistaken for a real instant.
func requireClock(now time.Time) error {
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrValidation)
	}
	return nil
}
