package application

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Membership ports for serialized role changes, removal, reactivation and
// ownership transfer (phase 08 task 08.8b), and for the membership an accepted
// invitation grants (task 08.9c). They live apart from ports.go so this work
// does not collide with the other phase 08 tasks.

// MembershipTx is one merchant's memberships inside the transaction that holds
// their row locks. The merchant is fixed when the transaction starts, so a
// callback cannot touch another merchant's rows.
//
// ChangeRole, Remove and Reactivate apply those domain methods and then save.
// TransferOwnership applies domain.TransferOwnership, which refuses a caller
// whose expected owner is not the active owner and returns the rows in the
// order they must be stored.
type MembershipTx interface {
	// Membership returns the user's membership as loaded under the row lock,
	// including changes already made in this transaction. A user who is not a
	// member answers domain.ErrMembershipNotFound.
	Membership(userID uuid.UUID) (domain.Membership, error)

	// User reads a user on the transaction's connection, never on another
	// pool connection. A missing user answers domain.ErrUserNotFound.
	User(ctx context.Context, userID uuid.UUID) (domain.User, error)

	// ChangeRole applies Membership.ChangeRole and saves the row. The owner
	// role, as source or as target, is refused by the domain and nothing is
	// written.
	ChangeRole(ctx context.Context, userID uuid.UUID, role domain.Role, now time.Time) (domain.Membership, error)

	// Remove applies Membership.Remove and saves the row. An owner answers
	// domain.ErrCannotRemoveOwner and nothing is written.
	Remove(ctx context.Context, userID uuid.UUID, now time.Time) (domain.Membership, error)

	// Reactivate applies Membership.Reactivate and saves the row. The owner
	// role as a target is refused by the domain and nothing is written.
	Reactivate(ctx context.Context, userID uuid.UUID, role domain.Role, now time.Time) (domain.Membership, error)

	// TransferOwnership makes userID the merchant's active owner when
	// expectedOwner is that owner. A different active owner answers
	// domain.ErrOwnerMismatch and nothing is written, so a second transfer
	// that still names the owner it read before taking the lock cannot demote
	// the owner the first transfer just installed. userID must name an active
	// member. When userID already is that owner, it writes nothing. It returns
	// the previous owner (now an admin, unless userID already was the owner)
	// and the membership that is now owner.
	TransferOwnership(ctx context.Context, expectedOwner, userID uuid.UUID, now time.Time) (previous, current domain.Membership, err error)

	// Raw is the open transaction that holds the row locks, for
	// AuditLog.Append: the audit event commits or rolls back with the
	// membership change it describes.
	Raw() Tx
}

// MembershipJoinStore writes the membership an accepted invitation grants,
// inside the accept transaction. The use case applies NewMembership or
// Membership.Reactivate first; the store only persists the result.
type MembershipJoinStore interface {
	MembershipReader
	// Create inserts an active membership. A user who already has a
	// membership in the merchant answers domain.ErrMembershipExists; a second
	// active owner answers domain.ErrMerchantOwnerExists.
	Create(ctx context.Context, m domain.Membership) error
	// SaveReactivated writes the role and status of a membership that
	// Membership.Reactivate returned, only while the stored row is still
	// removed. A row that is missing, or no longer removed because another
	// transaction got there first, answers domain.ErrInvalidStatusTransition
	// and writes nothing.
	SaveReactivated(ctx context.Context, m domain.Membership) error
}

// MembershipTransactor runs fn in one transaction after locking every
// membership row of the merchant. Rows are locked with SELECT ... FOR UPDATE
// ordered by user_id, so two transactions on one merchant wait instead of
// deadlocking. It commits when fn returns nil and rolls back otherwise, so a
// refused change or a failed write leaves the rows as they were.
type MembershipTransactor interface {
	InMembershipTx(ctx context.Context, merchantID uuid.UUID, fn func(ctx context.Context, tx MembershipTx) error) error
}
