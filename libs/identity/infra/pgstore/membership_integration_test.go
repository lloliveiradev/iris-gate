//go:build integration

package pgstore_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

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
	// together, for each user_id sort order.
	membershipRaceRounds = 4
	// sqlStateDeadlockDetected is Postgres SQLSTATE 40P01.
	sqlStateDeadlockDetected = "40P01"
	// sqlStateQueryCanceled is Postgres SQLSTATE 57014, returned when a
	// statement is cancelled while it waits.
	sqlStateQueryCanceled = "57014"
	// membershipLockWait bounds the time a test waits for a holder to take
	// its lock, and for a transaction on another merchant to finish.
	membershipLockWait = 2 * time.Second
	// membershipLockBlock is how long the second transaction is given to
	// finish while the first still holds the row locks. An unblocked remove
	// returns in that window. A blocked one is cancelled with it.
	membershipLockBlock = 500 * time.Millisecond
)

// errMembershipRollback is returned from a transaction callback to force a
// rollback. It is not a domain error.
var errMembershipRollback = errors.New("roll back membership on purpose")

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
		previous, current, err = tx.TransferOwnership(ctx, owner.ID, viewer.ID, now)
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
		_, _, err := tx.TransferOwnership(ctx, viewer.ID, viewer.ID, now)
		return err
	})
	if err != nil {
		t.Fatalf("repeat transfer: %v", err)
	}
	requireEqual(t, "owner after repeat transfer", storedMembership(ctx, t, repo, merchantID, viewer.ID), beforeSecond)
	requireEqual(t, "admin after repeat transfer", storedMembership(ctx, t, repo, merchantID, owner.ID), storedOwner)

	err = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		_, _, err := tx.TransferOwnership(ctx, owner.ID, admin.ID, now)
		return err
	})
	requireErrorIs(t, "stale owner", err, domain.ErrOwnerMismatch)
	if errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want only ErrOwnerMismatch", err)
	}
	requireEqual(t, "owner after stale transfer", storedMembership(ctx, t, repo, merchantID, viewer.ID), beforeSecond)
	requireEqual(t, "previous owner after stale transfer", storedMembership(ctx, t, repo, merchantID, owner.ID), storedOwner)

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
		_, _, err := tx.TransferOwnership(ctx, viewer.ID, admin.ID, now)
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
		if _, _, err := tx.TransferOwnership(ctx, users[0].ID, users[1].ID, testNow()); err != nil {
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

func TestIntegration_Membership_SameTransactionSeesItsOwnWrite(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	merchantID, users := seedMemberships(ctx, t, pool, domain.RoleOwner, domain.RoleAdmin)
	owner, target := users[0], users[1]
	now := testNow()

	err := pgstore.NewMembershipTransactor(pool).InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		locked, err := tx.Membership(owner.ID)
		if err != nil {
			return err
		}
		if locked.Role != domain.RoleOwner {
			return errMembershipNotOwner
		}
		if _, _, err := tx.TransferOwnership(ctx, owner.ID, target.ID, now); err != nil {
			return err
		}
		demoted, err := tx.Membership(owner.ID)
		if err != nil {
			return err
		}
		if demoted.Role != domain.RoleAdmin {
			return errMembershipNotDemoted
		}
		_, err = tx.Remove(ctx, owner.ID, now)
		return err
	})
	if err != nil {
		t.Fatalf("transfer then remove: %v", err)
	}
	storedOwner := storedMembership(ctx, t, repo, merchantID, owner.ID)
	storedTarget := storedMembership(ctx, t, repo, merchantID, target.ID)
	if storedOwner.Role != domain.RoleAdmin || storedOwner.Status != domain.MembershipRemoved {
		t.Fatalf("previous owner = %+v, want removed admin", storedOwner)
	}
	if storedTarget.Role != domain.RoleOwner || storedTarget.Status != domain.MembershipActive {
		t.Fatalf("target = %+v, want active owner", storedTarget)
	}
}

func TestIntegration_Membership_ConcurrentTransferAndRemove(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)

	for _, ownerLower := range []bool{true, false} {
		for round := range membershipRaceRounds {
			ownerID, targetID := orderedUserIDs(ownerLower)
			merchantID := seedMembers(ctx, t, pool,
				memberSeed{ownerID, domain.RoleOwner},
				memberSeed{targetID, domain.RoleAdmin},
			)
			now := testNow()
			var transferErr, removeErr error
			releaseTogether(
				func() {
					transferErr = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
						_, _, err := tx.TransferOwnership(ctx, ownerID, targetID, now)
						return err
					})
				},
				func() {
					removeErr = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
						_, err := tx.Remove(ctx, ownerID, now)
						return err
					})
				},
			)
			requireNoDeadlock(t, transferErr)
			requireNoDeadlock(t, removeErr)
			if transferErr != nil {
				t.Fatalf("ownerLower=%v round %d: transfer err = %v", ownerLower, round, transferErr)
			}

			storedOwner := storedMembership(ctx, t, repo, merchantID, ownerID)
			storedTarget := storedMembership(ctx, t, repo, merchantID, targetID)
			if storedTarget.Role != domain.RoleOwner || storedTarget.Status != domain.MembershipActive {
				t.Fatalf("ownerLower=%v round %d: target = %+v, want active owner", ownerLower, round, storedTarget)
			}
			if storedOwner.Role != domain.RoleAdmin {
				t.Fatalf("ownerLower=%v round %d: previous owner = %+v, want admin", ownerLower, round, storedOwner)
			}
			switch storedOwner.Status {
			case domain.MembershipActive:
				requireErrorIs(t, "remove", removeErr, domain.ErrCannotRemoveOwner)
			case domain.MembershipRemoved:
				if removeErr != nil {
					t.Fatalf("ownerLower=%v round %d: remove of demoted owner err = %v", ownerLower, round, removeErr)
				}
			default:
				t.Fatalf("ownerLower=%v round %d: previous owner status %s", ownerLower, round, storedOwner.Status)
			}
		}
	}
}

func TestIntegration_Membership_ConcurrentTransfersOneOwner(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)

	for _, ownerLower := range []bool{true, false} {
		for round := range membershipRaceRounds {
			ownerID, leftID := orderedUserIDs(ownerLower)
			rightID := uuid.New()
			merchantID := seedMembers(ctx, t, pool,
				memberSeed{ownerID, domain.RoleOwner},
				memberSeed{leftID, domain.RoleAdmin},
				memberSeed{rightID, domain.RoleDeveloper},
			)
			now := testNow()
			var leftErr, rightErr error
			releaseTogether(
				func() {
					leftErr = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
						_, _, err := tx.TransferOwnership(ctx, ownerID, leftID, now)
						return err
					})
				},
				func() {
					rightErr = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
						_, _, err := tx.TransferOwnership(ctx, ownerID, rightID, now)
						return err
					})
				},
			)
			requireNoDeadlock(t, leftErr)
			requireNoDeadlock(t, rightErr)
			if !oneMismatch(leftErr, rightErr) {
				t.Fatalf("ownerLower=%v round %d: transfer errs = %v / %v, want one success and ErrOwnerMismatch",
					ownerLower, round, leftErr, rightErr)
			}

			storedOwner := storedMembership(ctx, t, repo, merchantID, ownerID)
			storedLeft := storedMembership(ctx, t, repo, merchantID, leftID)
			storedRight := storedMembership(ctx, t, repo, merchantID, rightID)
			if storedOwner.Role != domain.RoleAdmin || storedOwner.Status != domain.MembershipActive {
				t.Fatalf("ownerLower=%v round %d: previous owner = %+v, want active admin", ownerLower, round, storedOwner)
			}
			winner := storedLeft
			loser := storedRight
			loserRole := domain.RoleDeveloper
			if leftErr != nil {
				winner, loser = storedRight, storedLeft
				loserRole = domain.RoleAdmin
			}
			if winner.Role != domain.RoleOwner || winner.Status != domain.MembershipActive {
				t.Fatalf("ownerLower=%v round %d: winner = %+v, want active owner", ownerLower, round, winner)
			}
			if loser.Role != loserRole || loser.Status != domain.MembershipActive {
				t.Fatalf("ownerLower=%v round %d: loser = %+v, want active %s", ownerLower, round, loser, loserRole)
			}
			if _, n := countActiveOwners([]domain.Membership{storedOwner, storedLeft, storedRight}); n != 1 {
				t.Fatalf("ownerLower=%v round %d: %d active owners", ownerLower, round, n)
			}
		}
	}
}

func TestIntegration_Membership_LockBlocksTheSecondTransaction(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)

	for _, ownerLower := range []bool{true, false} {
		ownerID, targetID := orderedUserIDs(ownerLower)
		merchantID := seedMembers(ctx, t, pool,
			memberSeed{ownerID, domain.RoleOwner},
			memberSeed{targetID, domain.RoleAdmin},
		)
		now := testNow()
		release, holderDone := holdMembershipLock(t, ctx, transactor, merchantID)

		// Row locks live in the tuple header, so pg_locks does not show them
		// on merchant_memberships. A waiter shows up as a transactionid lock
		// with no relation. Cancelling the second transaction is the check
		// that it did not finish: without FOR UPDATE the remove returns nil
		// inside this window.
		waitCtx, cancel := context.WithTimeout(ctx, membershipLockBlock)
		waiterDone := make(chan error, 1)
		go func() {
			waiterDone <- transactor.InMembershipTx(waitCtx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
				_, err := tx.Remove(ctx, targetID, now)
				return err
			})
		}()
		err := <-waiterDone
		cancel()
		if !errorIsLockWaitCanceled(err) {
			t.Fatalf("ownerLower=%v: second transaction = %v, want it to stay blocked until cancelled", ownerLower, err)
		}

		release()
		if err := <-holderDone; err != nil {
			t.Fatalf("ownerLower=%v: holder: %v", ownerLower, err)
		}
		if err := transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
			_, err := tx.Remove(ctx, targetID, now)
			return err
		}); err != nil {
			t.Fatalf("ownerLower=%v: remove after release: %v", ownerLower, err)
		}
		if got := storedMembership(ctx, t, repo, merchantID, targetID); got.Status != domain.MembershipRemoved {
			t.Fatalf("ownerLower=%v: target = %+v, want removed", ownerLower, got)
		}
	}
}

func TestIntegration_Membership_OtherMerchantDoesNotWait(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)
	heldID, heldUsers := seedMemberships(ctx, t, pool, domain.RoleOwner, domain.RoleAdmin)
	otherID, otherUsers := seedMemberships(ctx, t, pool, domain.RoleOwner, domain.RoleAdmin)
	now := testNow()

	release, holderDone := holdMembershipLock(t, ctx, transactor, heldID)
	otherDone := make(chan error, 1)
	go func() {
		otherDone <- transactor.InMembershipTx(ctx, otherID, func(ctx context.Context, tx application.MembershipTx) error {
			_, _, err := tx.TransferOwnership(ctx, otherUsers[0].ID, otherUsers[1].ID, now)
			return err
		})
	}()
	select {
	case err := <-otherDone:
		if err != nil {
			t.Fatalf("other merchant: %v", err)
		}
	case <-time.After(membershipLockWait):
		t.Fatal("a transfer on another merchant waited for this merchant's lock")
	}
	release()
	if err := <-holderDone; err != nil {
		t.Fatalf("holder: %v", err)
	}
	if got := storedMembership(ctx, t, repo, otherID, otherUsers[1].ID); got.Role != domain.RoleOwner {
		t.Fatalf("other merchant target = %+v, want owner", got)
	}
	if got := storedMembership(ctx, t, repo, heldID, heldUsers[0].ID); got.Role != domain.RoleOwner {
		t.Fatalf("held merchant owner = %+v", got)
	}

	err := transactor.InMembershipTx(ctx, heldID, func(ctx context.Context, tx application.MembershipTx) error {
		_, _, err := tx.TransferOwnership(ctx, heldUsers[0].ID, otherUsers[1].ID, now)
		return err
	})
	requireErrorIs(t, "target from another merchant", err, domain.ErrMembershipNotFound)
	if got := storedMembership(ctx, t, repo, heldID, heldUsers[0].ID); got.Role != domain.RoleOwner {
		t.Fatalf("held owner after cross-merchant target = %+v", got)
	}
}

// memberSeed is one membership to create under a new merchant.
type memberSeed struct {
	id   uuid.UUID
	role domain.Role
}

func seedMembers(ctx context.Context, t *testing.T, pool *pgxpool.Pool, members ...memberSeed) uuid.UUID {
	t.Helper()
	merchant := createMerchant(ctx, t, pool)
	repo := pgstore.NewMembershipsRepo(pool)
	for _, member := range members {
		user, err := domain.NewUser(member.id, uniqueEmail(), testNow())
		if err != nil {
			t.Fatalf("NewUser: %v", err)
		}
		if err := pgstore.NewUsersRepo(pool).Create(ctx, user); err != nil {
			t.Fatalf("create user: %v", err)
		}
		createMembership(ctx, t, repo, merchant.ID, user.ID, member.role)
	}
	return merchant.ID
}

// orderedUserIDs returns two ids. ownerLower chooses which one sorts first,
// which is the order SELECT ... FOR UPDATE walks them.
func orderedUserIDs(ownerLower bool) (owner, other uuid.UUID) {
	low, high := uuid.New(), uuid.New()
	if bytes.Compare(low[:], high[:]) > 0 {
		low, high = high, low
	}
	if ownerLower {
		return low, high
	}
	return high, low
}

func oneMismatch(left, right error) bool {
	switch {
	case left == nil && errors.Is(right, domain.ErrOwnerMismatch):
		return true
	case right == nil && errors.Is(left, domain.ErrOwnerMismatch):
		return true
	default:
		return false
	}
}

// holdMembershipLock starts a transaction that has already locked the
// merchant's memberships and keeps it open until release runs. release is
// also called when the test ends, so a failure cannot leave the pool waiting
// on that connection.
func holdMembershipLock(t *testing.T, ctx context.Context, transactor application.MembershipTransactor, merchantID uuid.UUID) (func(), <-chan error) {
	t.Helper()
	started := make(chan struct{})
	stop := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(stop) }) }
	t.Cleanup(release)
	done := make(chan error, 1)
	go func() {
		done <- transactor.InMembershipTx(ctx, merchantID, func(context.Context, application.MembershipTx) error {
			close(started)
			select {
			case <-stop:
			case <-ctx.Done():
			}
			return nil
		})
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("holder did not take the lock before the test context ended")
	case <-time.After(membershipLockWait):
		t.Fatal("holder did not take the lock")
	}
	return release, done
}

func errorIsLockWaitCanceled(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == sqlStateQueryCanceled
}

// Errors the same-transaction test returns when the locked view is stale.
var (
	errMembershipNotOwner   = errors.New("locked membership is not owner")
	errMembershipNotDemoted = errors.New("locked membership was not demoted")
)
