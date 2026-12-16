package application_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func changeRoleUseCase(store *memberStore) *application.ChangeMemberRoleUseCase {
	return application.NewChangeMemberRoleUseCase(application.ChangeMemberRoleDeps{
		Transactor: store, Audit: store, IDs: &seqIDs{}, Clock: fixedClock{t: memberNow},
	})
}

func TestChangeMemberRole_ChangesTheRoleAndAuditsInTheSameTransaction(t *testing.T) {
	t.Parallel()
	for name, callerID := range map[string]uuid.UUID{"admin": fakeAdminID, "owner": fakeOwnerID} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededMemberStore()
			caller := store.row(fakeMerchantID, callerID)

			got, err := changeRoleUseCase(store).Execute(context.Background(), application.ChangeMemberRoleInput{
				Principal: memberPrincipal(t, fakeMerchantID, callerID, caller.Role),
				UserID:    fakeViewerID,
				Role:      domain.RoleDeveloper,
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			want := application.Member{
				UserID: fakeViewerID, Name: fixtureViewerName, Email: fixtureViewerEmail, Role: domain.RoleDeveloper,
				Status: domain.MembershipActive, CreatedAt: memberCreatedAt,
			}
			if got != want {
				t.Errorf("member = %+v, want %+v", got, want)
			}
			if row := store.row(fakeMerchantID, fakeViewerID); row.Role != domain.RoleDeveloper {
				t.Errorf("stored role = %s, want %s", row.Role, domain.RoleDeveloper)
			}
			_, events := store.snapshot()
			e := requireOneEvent(t, events, application.ActionMemberRoleChanged, application.MembershipEntityType,
				fakeViewerID.String(), callerID)
			if e.Data["previous_role"] != string(domain.RoleViewer) || e.Data["role"] != string(domain.RoleDeveloper) {
				t.Errorf("event data = %v", e.Data)
			}
			if store.commits != 1 {
				t.Errorf("commits = %d, want 1", store.commits)
			}
			// The name and email came from the transaction, not a pool read.
			if store.userReads != 1 {
				t.Errorf("user reads on the transaction = %d, want 1", store.userReads)
			}
		})
	}
}

func TestChangeMemberRole_SameRoleAppendsNoEvent(t *testing.T) {
	t.Parallel()
	store := seededMemberStore()
	got, err := changeRoleUseCase(store).Execute(context.Background(), application.ChangeMemberRoleInput{
		Principal: memberPrincipal(t, fakeMerchantID, fakeAdminID, domain.RoleAdmin),
		UserID:    fakeViewerID,
		Role:      domain.RoleViewer,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got.Role != domain.RoleViewer {
		t.Errorf("role = %s, want %s", got.Role, domain.RoleViewer)
	}
	if _, events := store.snapshot(); len(events) != 0 {
		t.Errorf("audit events = %d, want 0", len(events))
	}
	if store.userReads != 1 {
		t.Errorf("user reads on the transaction = %d, want 1", store.userReads)
	}
}

func TestChangeMemberRole_RefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	apiKey := domain.Principal{Type: domain.PrincipalAPIKey, ID: fakeAdminID, MerchantID: fakeMerchantID}
	cases := map[string]struct {
		principal func(*testing.T) domain.Principal
		setup     func(*memberStore)
		userID    uuid.UUID
		role      domain.Role
		want      error
		// userReads is how many user reads reached the transaction: none
		// before the role change is accepted.
		userReads int
	}{
		"viewer lacks members.manage": {
			principal: asMember(fakeViewerID, domain.RoleViewer),
			userID:    fakeAdminID, role: domain.RoleViewer, want: application.ErrInsufficientRole,
		},
		"admin demoted since the token was issued": {
			principal: asMember(fakeAdminID, domain.RoleAdmin),
			setup: func(s *memberStore) {
				s.setRow(memberRow(fakeMerchantID, fakeAdminID, domain.RoleViewer, domain.MembershipActive))
			},
			userID: fakeViewerID, role: domain.RoleDeveloper, want: application.ErrInsufficientRole,
		},
		"admin removed since the token was issued": {
			principal: asMember(fakeAdminID, domain.RoleAdmin),
			setup: func(s *memberStore) {
				s.setRow(memberRow(fakeMerchantID, fakeAdminID, domain.RoleAdmin, domain.MembershipRemoved))
			},
			userID: fakeViewerID, role: domain.RoleDeveloper, want: application.ErrInsufficientRole,
		},
		"api key": {
			principal: func(*testing.T) domain.Principal { return apiKey },
			userID:    fakeViewerID, role: domain.RoleDeveloper, want: application.ErrInsufficientRole,
		},
		"owner cannot be demoted": {
			principal: asMember(fakeAdminID, domain.RoleAdmin),
			userID:    fakeOwnerID, role: domain.RoleAdmin, want: domain.ErrCannotChangeOwner,
		},
		"owner role is not assignable": {
			principal: asMember(fakeOwnerID, domain.RoleOwner),
			userID:    fakeViewerID, role: domain.RoleOwner, want: domain.ErrCannotAssignOwner,
		},
		"unknown role": {
			principal: asMember(fakeOwnerID, domain.RoleOwner),
			userID:    fakeViewerID, role: domain.Role("root"), want: domain.ErrValidation,
		},
		"removed member": {
			principal: asMember(fakeAdminID, domain.RoleAdmin),
			userID:    fakeRemovedMemberID, role: domain.RoleViewer, want: domain.ErrMembershipNotFound,
		},
		"member of another merchant": {
			principal: asMember(fakeAdminID, domain.RoleAdmin),
			userID:    fakeOutsiderID, role: domain.RoleViewer, want: domain.ErrMembershipNotFound,
		},
		"unknown user": {
			principal: asMember(fakeAdminID, domain.RoleAdmin),
			userID:    fakeStaffID, role: domain.RoleViewer, want: domain.ErrMembershipNotFound,
		},
		"member without a user record": {
			principal: asMember(fakeAdminID, domain.RoleAdmin),
			setup:     func(s *memberStore) { delete(s.users.byID, fakeViewerID) },
			userID:    fakeViewerID, role: domain.RoleDeveloper, want: domain.ErrMembershipNotFound, userReads: 1,
		},
		"no user id": {
			principal: asMember(fakeAdminID, domain.RoleAdmin),
			userID:    uuid.Nil, role: domain.RoleViewer, want: domain.ErrValidation,
		},
		"owner of another merchant aims at this merchant's member": {
			principal: func(t *testing.T) domain.Principal {
				return memberPrincipal(t, fakeOtherMerchantID, fakeOutsiderID, domain.RoleOwner)
			},
			userID: fakeViewerID, role: domain.RoleDeveloper, want: domain.ErrMembershipNotFound,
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
				_, err := changeRoleUseCase(store).Execute(context.Background(), application.ChangeMemberRoleInput{
					Principal: tc.principal(t), UserID: tc.userID, Role: tc.role,
				})
				return err
			})
			if store.userReads != tc.userReads {
				t.Errorf("user reads on the transaction = %d, want %d", store.userReads, tc.userReads)
			}
		})
	}
}

func TestChangeMemberRole_FailedAuditRollsBackTheChange(t *testing.T) {
	t.Parallel()
	store := seededMemberStore()
	store.failAudit = errAuditDown
	store.requireRefused(t, errAuditDown, func() error {
		_, err := changeRoleUseCase(store).Execute(context.Background(), application.ChangeMemberRoleInput{
			Principal: memberPrincipal(t, fakeMerchantID, fakeAdminID, domain.RoleAdmin),
			UserID:    fakeViewerID,
			Role:      domain.RoleDeveloper,
		})
		return err
	})
}
