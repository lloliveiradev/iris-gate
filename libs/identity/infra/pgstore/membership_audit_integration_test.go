//go:build integration

package pgstore_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// MembershipTx.Raw hands AuditLog.Append the transaction that holds the
// membership row locks (phase 08 task 08.8c), so the audit row commits or
// rolls back with the membership change. These tests share the helpers of
// membership_integration_test.go and audit_events_integration_test.go.

func merchantEventCount(ctx context.Context, t *testing.T, audit *pgstore.AuditEventsRepo, merchantID uuid.UUID) int {
	t.Helper()
	listed, err := audit.ListByMerchant(ctx, merchantID, application.AuditListFilter{})
	if err != nil {
		t.Fatalf("ListByMerchant: %v", err)
	}
	return len(listed)
}

// changeRoleAudited changes the role and appends event in one membership
// transaction.
func changeRoleAudited(ctx context.Context, transactor *pgstore.MembershipTransactor, audit *pgstore.AuditEventsRepo,
	merchantID, userID uuid.UUID, event domain.AuditEvent,
) error {
	return transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
		if _, err := tx.ChangeRole(ctx, userID, domain.RoleDeveloper, testNow()); err != nil {
			return err
		}
		_, err := audit.Append(ctx, tx.Raw(), event)
		return err
	})
}

func TestIntegration_MembershipAudit_CommitsWithTheChange(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	audit := pgstore.NewAuditEventsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)
	merchantID, users := seedMemberships(ctx, t, pool, domain.RoleOwner, domain.RoleViewer)

	event := merchantAuditEvent(t, merchantID, fixtureAuditOther, map[string]any{"role": string(domain.RoleDeveloper)})
	if err := changeRoleAudited(ctx, transactor, audit, merchantID, users[1].ID, event); err != nil {
		t.Fatalf("change role: %v", err)
	}
	if got := storedMembership(ctx, t, repo, merchantID, users[1].ID).Role; got != domain.RoleDeveloper {
		t.Errorf("role = %s, want %s", got, domain.RoleDeveloper)
	}
	if n := merchantEventCount(ctx, t, audit, merchantID); n != 1 {
		t.Errorf("audit events = %d, want 1", n)
	}
}

func TestIntegration_MembershipAudit_FailedAppendRollsBackTheChange(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	audit := pgstore.NewAuditEventsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)
	merchantID, users := seedMemberships(ctx, t, pool, domain.RoleOwner, domain.RoleViewer)
	before := storedMembership(ctx, t, repo, merchantID, users[1].ID)

	event := merchantAuditEvent(t, merchantID, fixtureAuditOther, map[string]any{
		"key": map[string]any{"secret": fixturePasswordHash},
	})
	err := changeRoleAudited(ctx, transactor, audit, merchantID, users[1].ID, event)
	requireErrorIs(t, "change role", err, domain.ErrAuditDataSensitiveKey)

	requireEqual(t, "membership after failed audit", storedMembership(ctx, t, repo, merchantID, users[1].ID), before)
	if n := merchantEventCount(ctx, t, audit, merchantID); n != 0 {
		t.Errorf("audit events = %d, want 0", n)
	}
}

// An audited transfer to the admin and an audited removal of that admin race
// on one merchant. Exactly one commits, with its one audit row, and neither
// deadlocks on the membership locks or the audit chain lock.
func TestIntegration_MembershipAudit_ConcurrentTransferAndRemoveOneWinner(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	audit := pgstore.NewAuditEventsRepo(pool)
	transactor := pgstore.NewMembershipTransactor(pool)

	for _, ownerLower := range []bool{true, false} {
		for round := range membershipRaceRounds {
			ownerID, targetID := orderedUserIDs(ownerLower)
			merchantID := seedMembers(ctx, t, pool,
				memberSeed{ownerID, domain.RoleOwner},
				memberSeed{targetID, domain.RoleAdmin},
			)
			transferErr, removeErr := raceAuditedTransferAndRemove(ctx, t, transactor, audit, merchantID, ownerID, targetID)
			requireNoDeadlock(t, transferErr)
			requireNoDeadlock(t, removeErr)

			target := storedMembership(ctx, t, repo, merchantID, targetID)
			switch {
			case transferErr == nil:
				requireErrorIs(t, "remove after transfer", removeErr, domain.ErrCannotRemoveOwner)
				if target.Role != domain.RoleOwner || target.Status != domain.MembershipActive {
					t.Fatalf("ownerLower=%v round %d: target = %+v, want active owner", ownerLower, round, target)
				}
			case removeErr == nil:
				requireErrorIs(t, "transfer after remove", transferErr, domain.ErrInvalidStatusTransition)
				if target.Status != domain.MembershipRemoved {
					t.Fatalf("ownerLower=%v round %d: target = %+v, want removed", ownerLower, round, target)
				}
			default:
				t.Fatalf("ownerLower=%v round %d: no winner: transfer %v, remove %v", ownerLower, round, transferErr, removeErr)
			}
			rows, err := repo.ListActiveByMerchant(ctx, merchantID)
			if err != nil {
				t.Fatalf("ListActiveByMerchant: %v", err)
			}
			if _, owners := countActiveOwners(rows); owners != 1 {
				t.Fatalf("ownerLower=%v round %d: active owners = %d, want 1", ownerLower, round, owners)
			}
			if n := merchantEventCount(ctx, t, audit, merchantID); n != 1 {
				t.Fatalf("ownerLower=%v round %d: audit events = %d, want 1", ownerLower, round, n)
			}
		}
	}
}

func raceAuditedTransferAndRemove(ctx context.Context, t *testing.T, transactor *pgstore.MembershipTransactor,
	audit *pgstore.AuditEventsRepo, merchantID, ownerID, targetID uuid.UUID,
) (transferErr, removeErr error) {
	t.Helper()
	transferEvent := merchantAuditEvent(t, merchantID, application.ActionOwnershipTransferred, nil)
	removeEvent := merchantAuditEvent(t, merchantID, application.ActionMemberRemoved, nil)
	now := testNow()
	releaseTogether(
		func() {
			transferErr = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
				if _, _, err := tx.TransferOwnership(ctx, ownerID, targetID, now); err != nil {
					return err
				}
				_, err := audit.Append(ctx, tx.Raw(), transferEvent)
				return err
			})
		},
		func() {
			removeErr = transactor.InMembershipTx(ctx, merchantID, func(ctx context.Context, tx application.MembershipTx) error {
				if _, err := tx.Remove(ctx, targetID, now); err != nil {
					return err
				}
				_, err := audit.Append(ctx, tx.Raw(), removeEvent)
				return err
			})
		},
	)
	return transferErr, removeErr
}
