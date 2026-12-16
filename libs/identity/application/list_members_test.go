package application_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// listedMemberships answers ListActiveByMerchant with fixed rows, whatever the
// merchant asked for, so the test sees what the use case filters itself.
type listedMemberships struct {
	application.MembershipRepo
	rows  []domain.Membership
	err   error
	asked uuid.UUID
}

func (r *listedMemberships) ListActiveByMerchant(_ context.Context, merchantID uuid.UUID) ([]domain.Membership, error) {
	r.asked = merchantID
	return r.rows, r.err
}

func TestListMembers_ReturnsActiveMembersOfTheMerchantOnly(t *testing.T) {
	t.Parallel()
	repo := &listedMemberships{rows: []domain.Membership{
		memberRow(fakeMerchantID, fakeOwnerID, domain.RoleOwner, domain.MembershipActive),
		memberRow(fakeMerchantID, fakeViewerID, domain.RoleViewer, domain.MembershipActive),
		memberRow(fakeMerchantID, fakeRemovedMemberID, domain.RoleDeveloper, domain.MembershipRemoved),
		memberRow(fakeOtherMerchantID, fakeOutsiderID, domain.RoleOwner, domain.MembershipActive),
	}}
	uc := application.NewListMembersUseCase(repo, memberUsers())

	got, err := uc.Execute(context.Background(), application.ListMembersInput{MerchantID: fakeMerchantID})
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

func TestListMembers_Errors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		merchantID uuid.UUID
		repo       *listedMemberships
		users      fakeUsers
		want       error
	}{
		"no merchant": {
			merchantID: uuid.Nil, repo: &listedMemberships{}, users: memberUsers(), want: domain.ErrValidation,
		},
		"repository down": {
			merchantID: fakeMerchantID, repo: &listedMemberships{err: errRepoDown}, users: memberUsers(), want: errRepoDown,
		},
		"user lookup fails": {
			merchantID: fakeMerchantID,
			repo: &listedMemberships{rows: []domain.Membership{
				memberRow(fakeMerchantID, fakeOwnerID, domain.RoleOwner, domain.MembershipActive),
			}},
			users: fakeUsers{err: errRepoDown},
			want:  errRepoDown,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uc := application.NewListMembersUseCase(tc.repo, tc.users)
			_, err := uc.Execute(context.Background(), application.ListMembersInput{MerchantID: tc.merchantID})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}
