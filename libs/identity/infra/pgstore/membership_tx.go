package pgstore

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// membershipBeginner starts a transaction at a chosen isolation level.
// pgxpool.Pool satisfies it.
type membershipBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

// membershipIsolation is the level every membership transaction asks for.
// Read committed plus the row locks taken once at entry is what keeps two
// transactions on one merchant from deadlocking: a second SELECT FOR UPDATE
// could see a membership inserted and committed after the first lock and then
// wait on it while another transaction, which locked that new row first,
// waits on a row this transaction already holds.
var membershipIsolation = pgx.TxOptions{IsoLevel: pgx.ReadCommitted}

// MembershipTransactor implements application.MembershipTransactor.
type MembershipTransactor struct{ db membershipBeginner }

// NewMembershipTransactor returns a MembershipTransactor on db.
func NewMembershipTransactor(db membershipBeginner) *MembershipTransactor {
	return &MembershipTransactor{db: db}
}

// InMembershipTx locks the merchant's memberships once, runs fn, and commits
// when fn returns nil. Any error, including a domain refusal, rolls the
// transaction back. The locked rows stay on the callback value; later
// statements in the transaction do not lock them again.
func (s *MembershipTransactor) InMembershipTx(
	ctx context.Context,
	merchantID uuid.UUID,
	fn func(ctx context.Context, tx application.MembershipTx) error,
) error {
	err := pgx.BeginTxFunc(ctx, s.db, membershipIsolation, func(tx pgx.Tx) error {
		repo := NewMembershipsRepo(tx)
		rows, err := repo.lockByMerchant(ctx, merchantID)
		if err != nil {
			return err
		}
		return fn(ctx, &membershipTx{raw: tx, repo: repo, users: NewUsersRepo(tx), rows: rows})
	})
	if err != nil {
		return fmt.Errorf("membership transaction: %w", err)
	}
	return nil
}

// membershipTx applies changes to the rows locked for this transaction. It
// keeps those rows and updates them in place, so a second change in the same
// transaction sees the first and does not take another row lock.
type membershipTx struct {
	raw   pgx.Tx
	repo  *MembershipsRepo
	users *UsersRepo
	rows  []domain.Membership
}

// Raw returns the pgx transaction that holds the row locks. It runs at READ
// COMMITTED, the level AuditLog.Append requires.
func (t *membershipTx) Raw() application.Tx { return t.raw }

// Membership returns the user's membership as loaded under the row lock.
func (t *membershipTx) Membership(userID uuid.UUID) (domain.Membership, error) {
	_, m, err := t.member(userID)
	return m, err
}

// User reads a user on the transaction that holds the row locks.
func (t *membershipTx) User(ctx context.Context, userID uuid.UUID) (domain.User, error) {
	return t.users.GetByID(ctx, userID)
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

// TransferOwnership asks the domain to move ownership from expectedOwner to
// userID, then stores the demoted owner before the new owner.
func (t *membershipTx) TransferOwnership(ctx context.Context, expectedOwner, userID uuid.UUID, now time.Time) (domain.Membership, domain.Membership, error) {
	demoted, promoted, err := domain.TransferOwnership(t.rows, expectedOwner, userID, now)
	if err != nil {
		return domain.Membership{}, domain.Membership{}, err
	}
	if demoted.UserID == promoted.UserID {
		return demoted, promoted, nil
	}
	if err := t.repo.updateMembership(ctx, demoted); err != nil {
		return domain.Membership{}, domain.Membership{}, err
	}
	if err := t.repo.updateMembership(ctx, promoted); err != nil {
		return domain.Membership{}, domain.Membership{}, err
	}
	t.store(demoted)
	t.store(promoted)
	return demoted, promoted, nil
}

// apply runs the domain transition against the locked row and saves it only
// when the transition accepts the change.
func (t *membershipTx) apply(ctx context.Context, userID uuid.UUID, fn func(*domain.Membership) error) (domain.Membership, error) {
	index, m, err := t.member(userID)
	if err != nil {
		return domain.Membership{}, err
	}
	if err := fn(&m); err != nil {
		return domain.Membership{}, err
	}
	if err := t.repo.updateMembership(ctx, m); err != nil {
		return domain.Membership{}, err
	}
	t.rows[index] = m
	return m, nil
}

func (t *membershipTx) member(userID uuid.UUID) (int, domain.Membership, error) {
	for i, m := range t.rows {
		if m.UserID == userID {
			return i, m, nil
		}
	}
	return 0, domain.Membership{}, domain.ErrMembershipNotFound
}

func (t *membershipTx) store(m domain.Membership) {
	for i := range t.rows {
		if t.rows[i].UserID == m.UserID {
			t.rows[i] = m
			return
		}
	}
}

// membershipTx implements the locked-membership port. The exported transactor
// check lives in ports_test.go.
var _ application.MembershipTx = (*membershipTx)(nil)
