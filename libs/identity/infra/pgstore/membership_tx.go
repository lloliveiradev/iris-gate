package pgstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// errNoActiveOwner is returned when an ownership transfer finds no active
// owner. Promoting a member without demoting an owner would write an owner
// the caller did not hold, so the transfer writes nothing.
var errNoActiveOwner = errors.New("merchant has no active owner")

// MembershipTransactor implements application.MembershipTransactor. It runs
// membership changes in one read-committed transaction and locks the
// merchant's rows before the callback.
type MembershipTransactor struct{ db TxBeginner }

// NewMembershipTransactor returns a MembershipTransactor on db.
func NewMembershipTransactor(db TxBeginner) *MembershipTransactor {
	return &MembershipTransactor{db: db}
}

// InMembershipTx locks the merchant's memberships, runs fn, and commits when
// fn returns nil. Any error, including a domain refusal, rolls the
// transaction back.
func (s *MembershipTransactor) InMembershipTx(
	ctx context.Context,
	merchantID uuid.UUID,
	fn func(ctx context.Context, tx application.MembershipTx) error,
) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		repo := NewMembershipsRepo(tx)
		// Lock before the callback so the rows stay locked for the whole
		// callback, including a second change that runs after the first.
		if _, err := repo.LockByMerchant(ctx, merchantID); err != nil {
			return err
		}
		return fn(ctx, &membershipTx{merchantID: merchantID, repo: repo})
	})
	if err != nil {
		return fmt.Errorf("membership transaction: %w", err)
	}
	return nil
}

// membershipTx applies changes to the merchant whose rows this transaction
// has locked. Each method locks again so it sees writes made earlier in the
// same transaction; the locks are already held, so the second read does not
// wait on itself.
type membershipTx struct {
	merchantID uuid.UUID
	repo       *MembershipsRepo
}

// ChangeRole applies Membership.ChangeRole and saves the row.
func (t *membershipTx) ChangeRole(ctx context.Context, userID uuid.UUID, role domain.Role, now time.Time) (domain.Membership, error) {
	return t.apply(ctx, userID, func(m *domain.Membership) error {
		return m.ChangeRole(role, now)
	})
}

// Remove applies Membership.Remove and saves the row. An owner is refused by
// the domain and nothing is written.
func (t *membershipTx) Remove(ctx context.Context, userID uuid.UUID, now time.Time) (domain.Membership, error) {
	return t.apply(ctx, userID, func(m *domain.Membership) error {
		return m.Remove(now)
	})
}

// Reactivate applies Membership.Reactivate and saves the row.
func (t *membershipTx) Reactivate(ctx context.Context, userID uuid.UUID, role domain.Role, now time.Time) (domain.Membership, error) {
	return t.apply(ctx, userID, func(m *domain.Membership) error {
		return m.Reactivate(role, now)
	})
}

// TransferOwnership demotes the active owner to admin and then promotes
// userID to owner. Membership.ChangeRole refuses both halves of that swap, so
// this is the one change that assigns the roles itself; the checks that the
// target is a member and that a missing clock is refused still live here, and
// every other transition goes through the domain methods.
func (t *membershipTx) TransferOwnership(ctx context.Context, userID uuid.UUID, now time.Time) (domain.Membership, domain.Membership, error) {
	if now.IsZero() {
		return domain.Membership{}, domain.Membership{}, fmt.Errorf("%w: now required", domain.ErrValidation)
	}
	rows, err := t.repo.LockByMerchant(ctx, t.merchantID)
	if err != nil {
		return domain.Membership{}, domain.Membership{}, err
	}
	target, err := membershipByUser(rows, userID)
	if err != nil {
		return domain.Membership{}, domain.Membership{}, err
	}
	owner, err := activeOwner(rows)
	if err != nil {
		return domain.Membership{}, domain.Membership{}, err
	}
	if target.Status != domain.MembershipActive {
		return domain.Membership{}, domain.Membership{}, fmt.Errorf("%w: cannot transfer ownership to %s",
			domain.ErrInvalidStatusTransition, target.Status)
	}
	if target.UserID == owner.UserID {
		return owner, owner, nil
	}

	// merchant_memberships_one_owner_idx is checked row by row, not at commit.
	// The current owner must leave the index before the target enters it.
	demoted := owner
	demoted.Role = domain.RoleAdmin
	if err := t.repo.Update(ctx, demoted); err != nil {
		return domain.Membership{}, domain.Membership{}, err
	}
	promoted := target
	promoted.Role = domain.RoleOwner
	if err := t.repo.Update(ctx, promoted); err != nil {
		return domain.Membership{}, domain.Membership{}, err
	}
	return demoted, promoted, nil
}

// apply loads the locked membership, runs the domain transition, and saves
// the row only when the transition accepts the change.
func (t *membershipTx) apply(ctx context.Context, userID uuid.UUID, fn func(*domain.Membership) error) (domain.Membership, error) {
	rows, err := t.repo.LockByMerchant(ctx, t.merchantID)
	if err != nil {
		return domain.Membership{}, err
	}
	m, err := membershipByUser(rows, userID)
	if err != nil {
		return domain.Membership{}, err
	}
	if err := fn(&m); err != nil {
		return domain.Membership{}, err
	}
	if err := t.repo.Update(ctx, m); err != nil {
		return domain.Membership{}, err
	}
	return m, nil
}

func membershipByUser(rows []domain.Membership, userID uuid.UUID) (domain.Membership, error) {
	for _, m := range rows {
		if m.UserID == userID {
			return m, nil
		}
	}
	return domain.Membership{}, domain.ErrMembershipNotFound
}

// activeOwner returns the merchant's one active owner. More than one is a
// broken invariant: the caller must not write.
func activeOwner(rows []domain.Membership) (domain.Membership, error) {
	var found domain.Membership
	var n int
	for _, m := range rows {
		if m.Role == domain.RoleOwner && m.Status == domain.MembershipActive {
			found = m
			n++
		}
	}
	switch n {
	case 1:
		return found, nil
	case 0:
		return domain.Membership{}, errNoActiveOwner
	default:
		return domain.Membership{}, fmt.Errorf("%w: %d active owners", domain.ErrMerchantOwnerExists, n)
	}
}

// The pgstore adapters implement the membership ports.
var (
	_ application.MembershipTransactor = (*MembershipTransactor)(nil)
	_ application.MembershipTx         = (*membershipTx)(nil)
)
