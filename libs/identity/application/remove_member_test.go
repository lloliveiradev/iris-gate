package application_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func removeMemberUseCase(store *memberStore) *application.RemoveMemberUseCase {
	return application.NewRemoveMemberUseCase(application.RemoveMemberDeps{
		Transactor: store, Audit: store, IDs: &seqIDs{}, Clock: fixedClock{t: memberNow},
	})
}

func TestRemoveMember_RemovesAndAuditsInTheSameTransaction(t *testing.T) {
	t.Parallel()
	store := seededMemberStore()

	err := removeMemberUseCase(store).Execute(context.Background(), application.RemoveMemberInput{
		Principal: memberPrincipal(t, fakeMerchantID, fakeAdminID, domain.RoleAdmin),
		UserID:    fakeViewerID,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if row := store.row(fakeMerchantID, fakeViewerID); row.Status != domain.MembershipRemoved {
		t.Errorf("stored status = %s, want %s", row.Status, domain.MembershipRemoved)
	}
	_, events := store.snapshot()
	e := requireOneEvent(t, events, application.ActionMemberRemoved, application.MembershipEntityType,
		fakeViewerID.String(), fakeAdminID)
	if e.Data["role"] != string(domain.RoleViewer) {
		t.Errorf("event data = %v", e.Data)
	}
}

func TestRemoveMember_RefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		principal func(*testing.T) domain.Principal
		setup     func(*memberStore)
		userID    uuid.UUID
		want      error
	}{
		"sole owner cannot be removed": {
			principal: asMember(fakeAdminID, domain.RoleAdmin), userID: fakeOwnerID, want: domain.ErrCannotRemoveOwner,
		},
		"owner cannot remove itself": {
			principal: asMember(fakeOwnerID, domain.RoleOwner), userID: fakeOwnerID, want: domain.ErrCannotRemoveOwner,
		},
		"sole owner beside no other member": {
			principal: asMember(fakeOwnerID, domain.RoleOwner),
			setup: func(s *memberStore) {
				s.setRow(memberRow(fakeMerchantID, fakeAdminID, domain.RoleAdmin, domain.MembershipRemoved))
				s.setRow(memberRow(fakeMerchantID, fakeViewerID, domain.RoleViewer, domain.MembershipRemoved))
			},
			userID: fakeOwnerID, want: domain.ErrCannotRemoveOwner,
		},
		"viewer lacks members.manage": {
			principal: asMember(fakeViewerID, domain.RoleViewer), userID: fakeAdminID, want: application.ErrInsufficientRole,
		},
		"admin removed since the token was issued": {
			principal: asMember(fakeAdminID, domain.RoleAdmin),
			setup: func(s *memberStore) {
				s.setRow(memberRow(fakeMerchantID, fakeAdminID, domain.RoleAdmin, domain.MembershipRemoved))
			},
			userID: fakeViewerID, want: application.ErrInsufficientRole,
		},
		"already removed": {
			principal: asMember(fakeAdminID, domain.RoleAdmin), userID: fakeRemovedMemberID, want: domain.ErrMembershipNotFound,
		},
		"member of another merchant": {
			principal: asMember(fakeAdminID, domain.RoleAdmin), userID: fakeOutsiderID, want: domain.ErrMembershipNotFound,
		},
		"unknown user": {
			principal: asMember(fakeAdminID, domain.RoleAdmin), userID: fakeStaffID, want: domain.ErrMembershipNotFound,
		},
		"no user id": {
			principal: asMember(fakeAdminID, domain.RoleAdmin), userID: uuid.Nil, want: domain.ErrValidation,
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
				return removeMemberUseCase(store).Execute(context.Background(), application.RemoveMemberInput{
					Principal: tc.principal(t), UserID: tc.userID,
				})
			})
		})
	}
}

func TestRemoveMember_FailedAuditRollsBackTheRemoval(t *testing.T) {
	t.Parallel()
	store := seededMemberStore()
	store.failAudit = errAuditDown
	store.requireRefused(t, errAuditDown, func() error {
		return removeMemberUseCase(store).Execute(context.Background(), application.RemoveMemberInput{
			Principal: memberPrincipal(t, fakeMerchantID, fakeAdminID, domain.RoleAdmin),
			UserID:    fakeViewerID,
		})
	})
}
