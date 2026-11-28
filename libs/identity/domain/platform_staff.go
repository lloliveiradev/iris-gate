package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// PlatformRole is a platform staff member's role in the console.
type PlatformRole string

// Platform roles (to-be section 4.3). platform_support is defined later.
const (
	PlatformAdmin   PlatformRole = "platform_admin"
	PlatformSupport PlatformRole = "platform_support"
)

// Valid reports whether r is one of the platform roles.
func (r PlatformRole) Valid() bool {
	return r == PlatformAdmin || r == PlatformSupport
}

// PlatformStaff makes a user a member of the platform staff, who signs in to
// the console. A user has at most one platform role.
type PlatformStaff struct {
	UserID    uuid.UUID
	Role      PlatformRole
	CreatedAt time.Time
}

// NewPlatformStaff validates its input and returns the staff record.
func NewPlatformStaff(userID uuid.UUID, role PlatformRole, now time.Time) (PlatformStaff, error) {
	if err := requireID("user_id", userID); err != nil {
		return PlatformStaff{}, err
	}
	if !role.Valid() {
		return PlatformStaff{}, fmt.Errorf("%w: platform role %q", ErrValidation, role)
	}
	return PlatformStaff{UserID: userID, Role: role, CreatedAt: now}, nil
}
