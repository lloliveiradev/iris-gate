package application_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func transferUseCase(store *memberStore) *application.TransferOwnershipUseCase {
	return application.NewTransferOwnershipUseCase(application.TransferOwnershipDeps{
		Transactor: store, Audit: store, IDs: &seqIDs{}, Clock: fixedClock{t: memberNow},
	})
}

func TestTransferOwnership_MovesOwnershipAndAuditsInTheSameTransaction(t *testing.T) {
	t.Parallel()
	store := seededMemberStore()

	err := transferUseCase(store).Execute(context.Background(), application.TransferOwnershipInput{
		Principal:    memberPrincipal(t, fakeMerchantID, fakeOwnerID, domain.RoleOwner),
		TargetUserID: fakeViewerID,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if row := store.row(fakeMerchantID, fakeOwnerID); row.Role != domain.RoleAdmin || row.Status != domain.MembershipActive {
		t.Errorf("previous owner = %s %s, want active admin", row.Role, row.Status)
	}
	if row := store.row(fakeMerchantID, fakeViewerID); row.Role != domain.RoleOwner {
		t.Errorf("new owner role = %s, want owner", row.Role)
	}
	requireSingleOwner(t, store, fakeViewerID)
	_, events := store.snapshot()
	e := requireOneEvent(t, events, application.ActionOwnershipTransferred, application.MerchantEntityType,
		fakeMerchantID.String(), fakeOwnerID)
	if e.Data["previous_owner_user_id"] != fakeOwnerID.String() || e.Data["owner_user_id"] != fakeViewerID.String() ||
		e.Data["previous_owner_role"] != string(domain.RoleAdmin) {
		t.Errorf("event data = %v", e.Data)
	}
}

func TestTransferOwnership_RefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		principal func(*testing.T) domain.Principal
		setup     func(*memberStore)
		target    uuid.UUID
		want      error
	}{
		// Owner decision 14: members.manage is not enough.
		"admin": {
			principal: asMember(fakeAdminID, domain.RoleAdmin), target: fakeAdminID, want: application.ErrInsufficientRole,
		},
		"viewer": {
			principal: asMember(fakeViewerID, domain.RoleViewer), target: fakeViewerID, want: application.ErrInsufficientRole,
		},
		"token says owner but the database no longer does": {
			principal: asMember(fakeOwnerID, domain.RoleOwner),
			setup: func(s *memberStore) {
				s.setRow(memberRow(fakeMerchantID, fakeOwnerID, domain.RoleAdmin, domain.MembershipActive))
				s.setRow(memberRow(fakeMerchantID, fakeAdminID, domain.RoleOwner, domain.MembershipActive))
			},
			target: fakeViewerID, want: application.ErrInsufficientRole,
		},
		"removed target": {
			principal: asMember(fakeOwnerID, domain.RoleOwner), target: fakeRemovedMemberID, want: domain.ErrMembershipNotFound,
		},
		"member of another merchant": {
			principal: asMember(fakeOwnerID, domain.RoleOwner), target: fakeOutsiderID, want: domain.ErrMembershipNotFound,
		},
		"unknown user": {
			principal: asMember(fakeOwnerID, domain.RoleOwner), target: fakeStaffID, want: domain.ErrMembershipNotFound,
		},
		"no target": {
			principal: asMember(fakeOwnerID, domain.RoleOwner), target: uuid.Nil, want: domain.ErrValidation,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededMemberStore()
			if tc.setup != nil {
				tc.setup(store)
			}
			store.requireRefused(t, tc.want, func() error {
				return transferUseCase(store).Execute(context.Background(), application.TransferOwnershipInput{
					Principal: tc.principal(t), TargetUserID: tc.target,
				})
			})
		})
	}
}

func TestTransferOwnership_ToItselfChangesNothing(t *testing.T) {
	t.Parallel()
	store := seededMemberStore()
	rowsBefore, auditBefore := store.snapshot()
	err := transferUseCase(store).Execute(context.Background(), application.TransferOwnershipInput{
		Principal:    memberPrincipal(t, fakeMerchantID, fakeOwnerID, domain.RoleOwner),
		TargetUserID: fakeOwnerID,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	store.requireUnchanged(t, rowsBefore, auditBefore)
}

func TestTransferOwnership_FailedAuditRollsBackTheTransfer(t *testing.T) {
	t.Parallel()
	store := seededMemberStore()
	store.failAudit = errAuditDown
	store.requireRefused(t, errAuditDown, func() error {
		return transferUseCase(store).Execute(context.Background(), application.TransferOwnershipInput{
			Principal:    memberPrincipal(t, fakeMerchantID, fakeOwnerID, domain.RoleOwner),
			TargetUserID: fakeAdminID,
		})
	})
	requireSingleOwner(t, store, fakeOwnerID)
}

// A transfer to the admin and the removal of that admin race. The membership
// lock serializes them, so exactly one wins and the merchant keeps one owner.
func TestTransferOwnership_RacesWithRemovalOfTheTarget(t *testing.T) {
	t.Parallel()
	for range 8 {
		store := seededMemberStore()
		var transferErr, removeErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			transferErr = transferUseCase(store).Execute(context.Background(), application.TransferOwnershipInput{
				Principal:    memberPrincipal(t, fakeMerchantID, fakeOwnerID, domain.RoleOwner),
				TargetUserID: fakeAdminID,
			})
		})
		wg.Go(func() {
			removeErr = removeMemberUseCase(store).Execute(context.Background(), application.RemoveMemberInput{
				Principal: memberPrincipal(t, fakeMerchantID, fakeOwnerID, domain.RoleOwner),
				UserID:    fakeAdminID,
			})
		})
		wg.Wait()

		_, events := store.snapshot()
		switch {
		case transferErr == nil:
			// The transfer won: the target is now the owner, whom Remove refuses.
			if !errors.Is(removeErr, domain.ErrCannotRemoveOwner) {
				t.Fatalf("remove after transfer: err = %v", removeErr)
			}
			requireSingleOwner(t, store, fakeAdminID)
		case removeErr == nil:
			if !errors.Is(transferErr, domain.ErrMembershipNotFound) {
				t.Fatalf("transfer after remove: err = %v", transferErr)
			}
			requireSingleOwner(t, store, fakeOwnerID)
		default:
			t.Fatalf("no winner: transfer %v, remove %v", transferErr, removeErr)
		}
		if len(events) != 1 {
			t.Fatalf("audit events = %d, want 1 (the winner's)", len(events))
		}
	}
}

// requireSingleOwner checks that ownerID is the one active owner of
// fakeMerchantID.
func requireSingleOwner(t *testing.T, store *memberStore, ownerID uuid.UUID) {
	t.Helper()
	rows, _ := store.snapshot()
	var owners []uuid.UUID
	for key, m := range rows {
		if key.merchantID == fakeMerchantID && m.Role == domain.RoleOwner && m.Status == domain.MembershipActive {
			owners = append(owners, m.UserID)
		}
	}
	if len(owners) != 1 || owners[0] != ownerID {
		t.Fatalf("active owners = %v, want [%s]", owners, ownerID)
	}
}
