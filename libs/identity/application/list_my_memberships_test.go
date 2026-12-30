package application_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

var errUserMembershipStoreDown = errors.New("membership store unavailable")

// userMembershipsFake answers the memberships of each user and records who was
// asked for.
type userMembershipsFake struct {
	byUser map[uuid.UUID][]application.UserMembership
	asked  []uuid.UUID
	err    error
}

func (f *userMembershipsFake) ListActiveWithMerchantByUser(_ context.Context, userID uuid.UUID) ([]application.UserMembership, error) {
	f.asked = append(f.asked, userID)
	if f.err != nil {
		return nil, f.err
	}
	return f.byUser[userID], nil
}

func userPrincipalOf(t *testing.T, merchantID, userID uuid.UUID) domain.Principal {
	t.Helper()
	p, err := domain.NewUserPrincipal(domain.Membership{
		MerchantID: merchantID, UserID: userID, Role: domain.RoleViewer, Status: domain.MembershipActive,
	}, time.Time{})
	if err != nil {
		t.Fatalf("NewUserPrincipal: %v", err)
	}
	return p
}

// MSH1 and MSH2: the caller gets their own memberships in the order of the
// store, and only the user of the principal is ever asked for.
func TestListMyMemberships_ReturnsTheMembershipsOfThePrincipal(t *testing.T) {
	t.Parallel()

	callerID, otherID := uuid.New(), uuid.New()
	first := application.UserMembership{
		MerchantID: uuid.New(), LegalName: "First Co", MerchantStatus: domain.MerchantSuspended, Role: domain.RoleOwner,
	}
	second := application.UserMembership{
		MerchantID: uuid.New(), LegalName: "Second Co", MerchantStatus: domain.MerchantActive, Role: domain.RoleViewer,
	}
	store := &userMembershipsFake{byUser: map[uuid.UUID][]application.UserMembership{
		callerID: {first, second},
		otherID:  {{MerchantID: uuid.New(), LegalName: "Other Co", MerchantStatus: domain.MerchantActive, Role: domain.RoleOwner}},
	}}

	got, err := application.NewListMyMembershipsUseCase(store).Execute(t.Context(), application.ListMyMembershipsInput{
		Principal: userPrincipalOf(t, first.MerchantID, callerID),
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if want := []application.UserMembership{first, second}; !slices.Equal(got, want) {
		t.Errorf("memberships = %+v, want %+v", got, want)
	}
	if want := []uuid.UUID{callerID}; !slices.Equal(store.asked, want) {
		t.Errorf("users asked for = %v, want %v", store.asked, want)
	}
}

// MSH4: only a merchant user has memberships. Everyone else is refused before
// any read.
func TestListMyMemberships_RefusesOtherPrincipals(t *testing.T) {
	t.Parallel()

	cases := map[string]domain.Principal{
		"no principal":  {},
		"api key":       {Type: domain.PrincipalAPIKey, ID: uuid.New(), MerchantID: uuid.New()},
		"platform user": {Type: domain.PrincipalPlatformUser, ID: uuid.New()},
		"nil user id":   {Type: domain.PrincipalUser, MerchantID: uuid.New()},
	}
	for name, principal := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := &userMembershipsFake{}
			got, err := application.NewListMyMembershipsUseCase(store).Execute(t.Context(),
				application.ListMyMembershipsInput{Principal: principal})
			if !errors.Is(err, application.ErrInsufficientRole) || got != nil {
				t.Errorf("Execute = %v, %v; want nil, ErrInsufficientRole", got, err)
			}
			if len(store.asked) != 0 {
				t.Errorf("store asked for %v, want no read", store.asked)
			}
		})
	}
}

func TestListMyMemberships_WrapsStoreErrors(t *testing.T) {
	t.Parallel()

	store := &userMembershipsFake{err: errUserMembershipStoreDown}
	_, err := application.NewListMyMembershipsUseCase(store).Execute(t.Context(), application.ListMyMembershipsInput{
		Principal: userPrincipalOf(t, uuid.New(), uuid.New()),
	})
	if !errors.Is(err, errUserMembershipStoreDown) {
		t.Errorf("err = %v, want it to wrap %v", err, errUserMembershipStoreDown)
	}
}
