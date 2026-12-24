package application_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// listedMemberships answers ListActiveByMerchant with fixed rows, whatever the
// merchant asked for, so the test sees what the use case checks itself.
type listedMemberships struct {
	application.MembershipRepo
	rows  []domain.Membership
	err   error
	asked uuid.UUID
	calls int
}

func (r *listedMemberships) ListActiveByMerchant(_ context.Context, merchantID uuid.UUID) ([]domain.Membership, error) {
	r.calls++
	r.asked = merchantID
	return r.rows, r.err
}

// memberHardeningUsers counts user lookups so refusal and foreign-row tests
// prove no lookup ran before failing closed.
type memberHardeningUsers struct {
	fakeUsers
	calls int
}

func (u *memberHardeningUsers) GetByID(ctx context.Context, id uuid.UUID) (domain.User, error) {
	u.calls++
	return u.fakeUsers.GetByID(ctx, id)
}

func TestListMembers_ReturnsActiveMembersOfTheMerchantOnly(t *testing.T) {
	t.Parallel()
	repo := &listedMemberships{rows: []domain.Membership{
		memberRow(fakeMerchantID, fakeOwnerID, domain.RoleOwner, domain.MembershipActive),
		memberRow(fakeMerchantID, fakeViewerID, domain.RoleViewer, domain.MembershipActive),
		memberRow(fakeMerchantID, fakeRemovedMemberID, domain.RoleDeveloper, domain.MembershipRemoved),
	}}
	uc := application.NewListMembersUseCase(repo, memberUsers())

	got, err := uc.Execute(context.Background(), application.ListMembersInput{
		Principal: memberPrincipal(t, fakeMerchantID, fakeOwnerID, domain.RoleOwner),
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if repo.asked != fakeMerchantID {
		t.Errorf("listed merchant = %s, want %s", repo.asked, fakeMerchantID)
	}
	want := []application.Member{
		{
			UserID: fakeOwnerID, Name: fixtureOwnerName, Email: fixtureOwnerEmail, Role: domain.RoleOwner,
			Status: domain.MembershipActive, CreatedAt: memberCreatedAt,
		},
		{
			UserID: fakeViewerID, Name: fixtureViewerName, Email: fixtureViewerEmail, Role: domain.RoleViewer,
			Status: domain.MembershipActive, CreatedAt: memberCreatedAt,
		},
	}
	if len(got) != len(want) {
		t.Fatalf("members = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("member %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestListMembers_FailsClosedOnForeignRow(t *testing.T) {
	t.Parallel()
	cases := map[string][]domain.Membership{
		"active foreign row after valid row": {
			memberRow(fakeMerchantID, fakeOwnerID, domain.RoleOwner, domain.MembershipActive),
			memberRow(fakeOtherMerchantID, fakeOutsiderID, domain.RoleOwner, domain.MembershipActive),
		},
		"removed foreign row": {
			memberRow(fakeMerchantID, fakeOwnerID, domain.RoleOwner, domain.MembershipActive),
			memberRow(fakeOtherMerchantID, fakeOutsiderID, domain.RoleViewer, domain.MembershipRemoved),
		},
	}
	for name, rows := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := &listedMemberships{rows: rows}
			users := &memberHardeningUsers{fakeUsers: memberUsers()}
			uc := application.NewListMembersUseCase(repo, users)

			got, err := uc.Execute(context.Background(), application.ListMembersInput{
				Principal: memberPrincipal(t, fakeMerchantID, fakeOwnerID, domain.RoleOwner),
			})
			if err == nil {
				t.Fatalf("Execute returned nil error and members %+v, want error", got)
			}
			if !strings.Contains(err.Error(), "outside the merchant") {
				t.Errorf("err = %v, want message naming outside the merchant", err)
			}
			if got != nil {
				t.Errorf("members = %+v, want nil (no partial list)", got)
			}
			if users.calls != 0 {
				t.Errorf("user lookups = %d, want 0", users.calls)
			}
		})
	}
}

func TestListMembers_Errors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		principal func(*testing.T) domain.Principal
		repo      *listedMemberships
		users     fakeUsers
		want      error
		repoCalls int
		userCalls int
	}{
		"api key principal": {
			principal: func(*testing.T) domain.Principal {
				return domain.Principal{Type: domain.PrincipalAPIKey, ID: fakeAdminID, MerchantID: fakeMerchantID, APIKeyKind: domain.APIKeySecret}
			},
			repo: &listedMemberships{}, users: memberUsers(), want: application.ErrInsufficientRole,
		},
		"platform principal": {
			principal: func(t *testing.T) domain.Principal {
				p, err := domain.NewPlatformPrincipal(domain.PlatformStaff{UserID: fakeStaffID, Role: domain.PlatformAdmin}, memberAuthTime)
				if err != nil {
					t.Fatalf("platform principal: %v", err)
				}
				return p
			},
			repo: &listedMemberships{}, users: memberUsers(), want: application.ErrInsufficientRole,
		},
		"nil merchant": {
			principal: func(*testing.T) domain.Principal {
				return domain.Principal{Type: domain.PrincipalUser, ID: fakeOwnerID, MerchantID: uuid.Nil}
			},
			repo: &listedMemberships{}, users: memberUsers(), want: application.ErrInsufficientRole,
		},
		"repository down": {
			principal: asMember(fakeOwnerID, domain.RoleOwner),
			repo:      &listedMemberships{err: errRepoDown}, users: memberUsers(), want: errRepoDown, repoCalls: 1,
		},
		"user lookup fails": {
			principal: asMember(fakeOwnerID, domain.RoleOwner),
			repo: &listedMemberships{rows: []domain.Membership{
				memberRow(fakeMerchantID, fakeOwnerID, domain.RoleOwner, domain.MembershipActive),
			}},
			users: fakeUsers{err: errRepoDown},
			want:  errRepoDown, repoCalls: 1, userCalls: 1,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			users := &memberHardeningUsers{fakeUsers: tc.users}
			uc := application.NewListMembersUseCase(tc.repo, users)
			_, err := uc.Execute(context.Background(), application.ListMembersInput{Principal: tc.principal(t)})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.repo.calls != tc.repoCalls {
				t.Errorf("repository calls = %d, want %d", tc.repo.calls, tc.repoCalls)
			}
			if users.calls != tc.userCalls {
				t.Errorf("user lookups = %d, want %d", users.calls, tc.userCalls)
			}
		})
	}
}
