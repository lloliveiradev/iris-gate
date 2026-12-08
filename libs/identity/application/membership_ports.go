package application

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Membership ports for serialized role changes, removal, reactivation and
// ownership transfer (phase 08 task 08.8b). They live apart from ports.go so
// this work does not collide with the other phase 08 tasks.

// MembershipTx is one merchant's memberships inside the transaction that holds
// their row locks. The merchant is fixed when the transaction starts, so a
// callback cannot touch another merchant's rows.
//
// ChangeRole, Remove and Reactivate apply the domain methods and then save.
// They do not repeat those rules in SQL. TransferOwnership is the one change
// those methods refuse: it demotes the current owner and then promotes the
// target, in that order, because the partial unique index is checked per row.
type MembershipTx interface {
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

	// TransferOwnership makes userID the merchant's active owner. It stores
	// the current owner as admin and then stores userID as owner. userID must
	// name an active member. When userID is already the active owner, it
	// writes nothing. It returns the previous owner (now an admin, unless
	// userID already was the owner) and the membership that is now owner.
	TransferOwnership(ctx context.Context, userID uuid.UUID, now time.Time) (previous, current domain.Membership, err error)
}

// MembershipTransactor runs fn in one transaction after locking every
// membership row of the merchant. Rows are locked with SELECT ... FOR UPDATE
// ordered by user_id, so two transactions on one merchant wait instead of
// deadlocking. It commits when fn returns nil and rolls back otherwise, so a
// refused change or a failed write leaves the rows as they were.
type MembershipTransactor interface {
	InMembershipTx(ctx context.Context, merchantID uuid.UUID, fn func(ctx context.Context, tx MembershipTx) error) error
}
