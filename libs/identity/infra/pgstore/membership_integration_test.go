//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Membership transaction tests (phase 08 task 08.8b). They share the helpers
// and the database setup of repositories_integration_test.go.

const (
	// membershipRaceRounds is how many times two transactions are released
	// together, so each of them gets to acquire the row locks first.
	membershipRaceRounds = 8
	// sqlStateDeadlockDetected is Postgres SQLSTATE 40P01.
	sqlStateDeadlockDetected = "40P01"
)

// errMembershipRollback is returned from a transaction callback to force a
// rollback. It is not a domain error.
var errMembershipRollback = errors.New("roll back membership on purpose")

// The pgstore transactor implements the membership port.
var _ application.MembershipTransactor = (*pgstore.MembershipTransactor)(nil)

func seedMemberships(ctx context.Context, t *testing.T, pool *pgxpool.Pool, roles ...domain.Role) (uuid.UUID, []domain.User) {
	t.Helper()
	merchant := createMerchant(ctx, t, pool)
	repo := pgstore.NewMembershipsRepo(pool)
	users := make([]domain.User, len(roles))
	for i, role := range roles {
		users[i] = createUser(ctx, t, pool)
		createMembership(ctx, t, repo, merchant.ID, users[i].ID, role)
	}
	return merchant.ID, users
}

func storedMembership(ctx context.Context, t *testing.T, repo *pgstore.MembershipsRepo, merchantID, userID uuid.UUID) domain.Membership {
	t.Helper()
	m, err := repo.Get(ctx, merchantID, userID)
	if err != nil {
		t.Fatalf("Get membership: %v", err)
	}
	return m
}

func releaseTogether(fns ...func()) {
	start := make(chan struct{})
	var ready sync.WaitGroup
	var done sync.WaitGroup
	ready.Add(len(fns))
	for _, fn := range fns {
		done.Go(func() {
			ready.Done()
			<-start
			fn()
		})
	}
	ready.Wait()
	close(start)
	done.Wait()
}

func errorIsDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == sqlStateDeadlockDetected
}

func requireNoDeadlock(t *testing.T, err error) {
	t.Helper()
	if errorIsDeadlock(err) {
		t.Fatalf("deadlock: %v", err)
	}
}

func countActiveOwners(rows []domain.Membership) (uuid.UUID, int) {
	var id uuid.UUID
	n := 0
	for _, m := range rows {
		if m.Role == domain.RoleOwner && m.Status == domain.MembershipActive {
			id = m.UserID
			n++
		}
	}
	return id, n
}

func TestIntegration_Membership_RemoveSoleOwnerWritesNothing(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)
	now := testNow()

	t.Run("only member", func(t *testing.T) {
		merchantID, users := seedMemberships(ctx, t, pool, domain.RoleOwner)
		before := storedMembership(ctx, t, repo, merchantID, users[0].ID)
		err := transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
			_, err := tx.Remove(ctx, users[0].ID, now)
			return err
		})
		requireErrorIs(t, "remove owner", err, domain.ErrCannotRemoveOwner)
		if errors.Is(err, domain.ErrInvalidStatusTransition) || errors.Is(err, domain.ErrValidation) {
			t.Fatalf("err = %v, want only ErrCannotRemoveOwner", err)
		}
		requireEqual(t, "owner after refused remove", storedMembership(ctx, t, repo, merchantID, users[0].ID), before)
	})

	t.Run("beside another member", func(t *testing.T) {
		merchantID, users := seedMemberships(ctx, t, pool, domain.RoleOwner, domain.RoleAdmin)
		beforeOwner := storedMembership(ctx, t, repo, merchantID, users[0].ID)
		beforeAdmin := storedMembership(ctx, t, repo, merchantID, users[1].ID)
		err := transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
			_, err := tx.Remove(ctx, users[0].ID, now)
			return err
		})
		requireErrorIs(t, "remove owner", err, domain.ErrCannotRemoveOwner)
		requireEqual(t, "owner", storedMembership(ctx, t, repo, merchantID, users[0].ID), beforeOwner)
		requireEqual(t, "admin", storedMembership(ctx, t, repo, merchantID, users[1].ID), beforeAdmin)
	})
}

func TestIntegration_Membership_TransferDemotesThenPromotes(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)
	now := testNow()
	merchantID, users := seedMemberships(ctx, t, pool, domain.RoleOwner, domain.RoleAdmin, domain.RoleViewer)
	owner, admin, viewer := users[0], users[1], users[2]

	var previous, current domain.Membership
	err := transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		var err error
		previous, current, err = tx.TransferOwnership(ctx, viewer.ID, now)
		return err
	})
	if err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if previous.UserID != owner.ID || previous.Role != domain.RoleAdmin || previous.Status != domain.MembershipActive {
		t.Fatalf("previous = %+v, want demoted owner", previous)
	}
	if current.UserID != viewer.ID || current.Role != domain.RoleOwner || current.Status != domain.MembershipActive {
		t.Fatalf("current = %+v, want promoted viewer", current)
	}

	storedOwner := storedMembership(ctx, t, repo, merchantID, owner.ID)
	storedViewer := storedMembership(ctx, t, repo, merchantID, viewer.ID)
	storedAdmin := storedMembership(ctx, t, repo, merchantID, admin.ID)
	requireEqual(t, "stored previous owner", storedOwner, previous)
	requireEqual(t, "stored new owner", storedViewer, current)
	if storedAdmin.Role != domain.RoleAdmin || storedAdmin.Status != domain.MembershipActive {
		t.Fatalf("untouched member = %+v", storedAdmin)
	}
	if id, n := countActiveOwners([]domain.Membership{storedOwner, storedAdmin, storedViewer}); n != 1 || id != viewer.ID {
		t.Fatalf("active owner = %s (%d), want %s", id, n, viewer.ID)
	}

	beforeSecond := storedViewer
	err = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		_, _, err := tx.TransferOwnership(ctx, viewer.ID, now)
		return err
	})
	if err != nil {
		t.Fatalf("repeat transfer: %v", err)
	}
	requireEqual(t, "owner after repeat transfer", storedMembership(ctx, t, repo, merchantID, viewer.ID), beforeSecond)
	requireEqual(t, "admin after repeat transfer", storedMembership(ctx, t, repo, merchantID, owner.ID), storedOwner)

	err = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		_, err := tx.Remove(ctx, admin.ID, now)
		return err
	})
	if err != nil {
		t.Fatalf("remove admin: %v", err)
	}
	removed := storedMembership(ctx, t, repo, merchantID, admin.ID)
	if removed.Status != domain.MembershipRemoved || removed.Role != domain.RoleAdmin {
		t.Fatalf("removed admin = %+v", removed)
	}
	beforeTransfer := storedMembership(ctx, t, repo, merchantID, viewer.ID)
	err = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		_, _, err := tx.TransferOwnership(ctx, admin.ID, now)
		return err
	})
	requireErrorIs(t, "transfer to removed member", err, domain.ErrInvalidStatusTransition)
	requireEqual(t, "owner after refused transfer", storedMembership(ctx, t, repo, merchantID, viewer.ID), beforeTransfer)
	requireEqual(t, "removed member after refused transfer", storedMembership(ctx, t, repo, merchantID, admin.ID), removed)
}

func TestIntegration_Membership_RollbackLeavesRowsUnchanged(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	merchantID, users := seedMemberships(ctx, t, pool, domain.RoleOwner, domain.RoleAdmin)
	beforeOwner := storedMembership(ctx, t, repo, merchantID, users[0].ID)
	beforeAdmin := storedMembership(ctx, t, repo, merchantID, users[1].ID)

	err := pgstore.NewMembershipTransactor(pool).InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		if _, _, err := tx.TransferOwnership(ctx, users[1].ID, testNow()); err != nil {
			return err
		}
		return errMembershipRollback
	})
	requireErrorIs(t, "InMembershipTx", err, errMembershipRollback)
	requireEqual(t, "owner after rollback", storedMembership(ctx, t, repo, merchantID, users[0].ID), beforeOwner)
	requireEqual(t, "admin after rollback", storedMembership(ctx, t, repo, merchantID, users[1].ID), beforeAdmin)
}

func TestIntegration_Membership_DomainRefusalsWriteNothing(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)
	now := testNow()
	merchantID, users := seedMemberships(ctx, t, pool, domain.RoleOwner, domain.RoleAdmin)
	owner, admin := users[0], users[1]

	err := transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		_, err := tx.ChangeRole(ctx, admin.ID, domain.RoleDeveloper, now)
		return err
	})
	if err != nil {
		t.Fatalf("ChangeRole: %v", err)
	}
	if got := storedMembership(ctx, t, repo, merchantID, admin.ID); got.Role != domain.RoleDeveloper || got.Status != domain.MembershipActive {
		t.Fatalf("changed role = %+v", got)
	}

	beforeOwner := storedMembership(ctx, t, repo, merchantID, owner.ID)
	err = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		_, err := tx.ChangeRole(ctx, owner.ID, domain.RoleAdmin, now)
		return err
	})
	requireErrorIs(t, "change owner", err, domain.ErrCannotChangeOwner)
	if errors.Is(err, domain.ErrValidation) || errors.Is(err, domain.ErrCannotAssignOwner) {
		t.Fatalf("err = %v, want only ErrCannotChangeOwner", err)
	}
	requireEqual(t, "owner after refused change", storedMembership(ctx, t, repo, merchantID, owner.ID), beforeOwner)

	err = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		_, err := tx.Remove(ctx, admin.ID, now)
		return err
	})
	if err != nil {
		t.Fatalf("Remove: %v", err)
	}
	err = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		_, err := tx.Reactivate(ctx, admin.ID, domain.RoleOwner, now)
		return err
	})
	requireErrorIs(t, "reactivate as owner", err, domain.ErrCannotAssignOwner)
	requireErrorIs(t, "reactivate as owner", err, domain.ErrValidation)
	if got := storedMembership(ctx, t, repo, merchantID, admin.ID); got.Status != domain.MembershipRemoved || got.Role != domain.RoleDeveloper {
		t.Fatalf("membership after refused reactivate = %+v", got)
	}

	err = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		_, err := tx.Reactivate(ctx, admin.ID, domain.RoleViewer, now)
		return err
	})
	if err != nil {
		t.Fatalf("Reactivate: %v", err)
	}
	if got := storedMembership(ctx, t, repo, merchantID, admin.ID); got.Role != domain.RoleViewer || got.Status != domain.MembershipActive {
		t.Fatalf("reactivated = %+v", got)
	}
}

func TestIntegration_Membership_ConcurrentTransferAndRemove(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)

	for round := range membershipRaceRounds {
		merchantID, users := seedMemberships(ctx, t, pool, domain.RoleOwner, domain.RoleAdmin)
		owner, target := users[0], users[1]
		now := testNow()
		var transferErr, removeErr error
		releaseTogether(
			func() {
				transferErr = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
					_, _, err := tx.TransferOwnership(ctx, target.ID, now)
					return err
				})
			},
			func() {
				removeErr = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
					_, err := tx.Remove(ctx, owner.ID, now)
					return err
				})
			},
		)
		requireNoDeadlock(t, transferErr)
		requireNoDeadlock(t, removeErr)
		if transferErr != nil {
			t.Fatalf("round %d: transfer err = %v", round, transferErr)
		}

		storedOwner := storedMembership(ctx, t, repo, merchantID, owner.ID)
		storedTarget := storedMembership(ctx, t, repo, merchantID, target.ID)
		if storedTarget.Role != domain.RoleOwner || storedTarget.Status != domain.MembershipActive {
			t.Fatalf("round %d: target = %+v, want active owner", round, storedTarget)
		}
		if storedOwner.Role != domain.RoleAdmin {
			t.Fatalf("round %d: previous owner = %+v, want admin", round, storedOwner)
		}
		switch storedOwner.Status {
		case domain.MembershipActive:
			requireErrorIs(t, "remove", removeErr, domain.ErrCannotRemoveOwner)
		case domain.MembershipRemoved:
			if removeErr != nil {
				t.Fatalf("round %d: remove of demoted owner err = %v", round, removeErr)
			}
		default:
			t.Fatalf("round %d: previous owner status %s", round, storedOwner.Status)
		}
		active, err := repo.ListActiveByMerchant(ctx, merchantID)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if id, n := countActiveOwners(active); n != 1 || id != target.ID {
			t.Fatalf("round %d: active owner = %s (%d), want %s", round, id, n, target.ID)
		}
	}
}

func TestIntegration_Membership_ConcurrentTransfersOneOwner(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)

	for round := range membershipRaceRounds {
		merchantID, users := seedMemberships(ctx, t, pool, domain.RoleOwner, domain.RoleAdmin, domain.RoleDeveloper)
		original, left, right := users[0], users[1], users[2]
		now := testNow()
		var leftErr, rightErr error
		releaseTogether(
			func() {
				leftErr = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
					_, _, err := tx.TransferOwnership(ctx, left.ID, now)
					return err
				})
			},
			func() {
				rightErr = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
					_, _, err := tx.TransferOwnership(ctx, right.ID, now)
					return err
				})
			},
		)
		requireNoDeadlock(t, leftErr)
		requireNoDeadlock(t, rightErr)
		if leftErr != nil || rightErr != nil {
			t.Fatalf("round %d: transfer errs = %v / %v", round, leftErr, rightErr)
		}

		rows := []domain.Membership{
			storedMembership(ctx, t, repo, merchantID, original.ID),
			storedMembership(ctx, t, repo, merchantID, left.ID),
			storedMembership(ctx, t, repo, merchantID, right.ID),
		}
		id, n := countActiveOwners(rows)
		if n != 1 || (id != left.ID && id != right.ID) {
			t.Fatalf("round %d: active owner = %s (%d), want %s or %s", round, id, n, left.ID, right.ID)
		}
		for _, m := range rows {
			if m.Status != domain.MembershipActive {
				t.Fatalf("round %d: membership %+v removed", round, m)
			}
			if m.UserID != id && m.Role != domain.RoleAdmin {
				t.Fatalf("round %d: membership %+v, want admin", round, m)
			}
		}
	}
}
