package application_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// switchRig is the dashboard user fakeUserID, signed in to fakeMerchantID as
// admin. It is a developer of fakeOtherMerchantID (active), a viewer of
// fakePendingMerchantID (pending), an admin of fakeSuspendedMerchantID
// (suspended), and a removed member of fakeRemovedMerchantID.
type switchRig struct {
	memberships fakeMemberships
	merchants   *fakeMerchantRepo
	issuer      *recordingIssuer
}

func newSwitchRig() *switchRig {
	merchants := newFakeMerchantRepo()
	for id, status := range map[uuid.UUID]domain.MerchantStatus{
		fakeMerchantID:          domain.MerchantActive,
		fakeOtherMerchantID:     domain.MerchantActive,
		fakePendingMerchantID:   domain.MerchantPending,
		fakeSuspendedMerchantID: domain.MerchantSuspended,
		fakeRemovedMerchantID:   domain.MerchantActive,
	} {
		merchants.byID[id] = domain.Merchant{ID: id, Status: status}
	}
	rows := []domain.Membership{
		memberRow(fakeMerchantID, fakeUserID, domain.RoleAdmin, domain.MembershipActive),
		memberRow(fakeOtherMerchantID, fakeUserID, domain.RoleDeveloper, domain.MembershipActive),
		memberRow(fakePendingMerchantID, fakeUserID, domain.RoleViewer, domain.MembershipActive),
		memberRow(fakeSuspendedMerchantID, fakeUserID, domain.RoleAdmin, domain.MembershipActive),
		memberRow(fakeRemovedMerchantID, fakeUserID, domain.RoleAdmin, domain.MembershipRemoved),
	}
	byKey := make(map[membershipKey]domain.Membership, len(rows))
	for _, m := range rows {
		byKey[membershipKey{m.MerchantID, m.UserID}] = m
	}
	return &switchRig{memberships: fakeMemberships{byKey: byKey}, merchants: merchants, issuer: &recordingIssuer{}}
}

func (r *switchRig) execute(p domain.Principal, target uuid.UUID) (application.SwitchMerchantOutput, error) {
	uc := application.NewSwitchMerchantUseCase(application.SwitchMerchantDeps{
		Memberships: r.memberships, Merchants: r.merchants, Issuer: r.issuer,
	})
	return uc.Execute(context.Background(), application.SwitchMerchantInput{Principal: p, TargetMerchantID: target})
}

func TestSwitchMerchant_IssuesATokenForTheTargetMembership(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		target uuid.UUID
		role   domain.Role
	}{
		"active merchant":  {target: fakeOtherMerchantID, role: domain.RoleDeveloper},
		"pending merchant": {target: fakePendingMerchantID, role: domain.RoleViewer},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSwitchRig()
			got, err := rig.execute(memberPrincipal(t, fakeMerchantID, fakeUserID, domain.RoleAdmin), tc.target)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			want := application.AccessTokenRequest{
				UserID: fakeUserID, Audience: domain.AudienceDashboard, MerchantID: tc.target,
				Role: string(tc.role), SessionID: fakeSessionID, AuthTime: memberAuthTime,
			}
			if rig.issuer.got == nil || *rig.issuer.got != want {
				t.Fatalf("issued = %+v, want %+v", rig.issuer.got, want)
			}
			wantOut := application.SwitchMerchantOutput{
				AccessToken: fakeIssuedToken, ExpiresIn: fakeAccessTokenTTL, AuthTime: memberAuthTime,
				MerchantID: tc.target, Role: tc.role,
			}
			if got != wantOut {
				t.Errorf("output = %+v, want %+v", got, wantOut)
			}
		})
	}
}

func TestSwitchMerchant_RefusalsIssueNothing(t *testing.T) {
	t.Parallel()
	dashboard := func(t *testing.T) domain.Principal {
		return memberPrincipal(t, fakeMerchantID, fakeUserID, domain.RoleAdmin)
	}
	cases := map[string]struct {
		principal func(*testing.T) domain.Principal
		target    uuid.UUID
		want      error
	}{
		"suspended merchant": {principal: dashboard, target: fakeSuspendedMerchantID, want: application.ErrMerchantNotActive},
		"removed membership": {principal: dashboard, target: fakeRemovedMerchantID, want: domain.ErrMembershipNotFound},
		"not a member":       {principal: dashboard, target: fakeStaffID, want: domain.ErrMembershipNotFound},
		"no target":          {principal: dashboard, target: uuid.Nil, want: domain.ErrValidation},
		"another user's merchant only": {
			principal: func(t *testing.T) domain.Principal {
				return memberPrincipal(t, fakeMerchantID, fakeOwnerID, domain.RoleOwner)
			},
			target: fakeOtherMerchantID, want: domain.ErrMembershipNotFound,
		},
		"platform user": {principal: platformPrincipal, target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid},
		"api key": {
			principal: func(*testing.T) domain.Principal {
				return domain.Principal{Type: domain.PrincipalAPIKey, ID: fakeUserID, MerchantID: fakeMerchantID}
			},
			target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
		},
		"no session": {
			principal: func(t *testing.T) domain.Principal { return dashboard(t).WithSessionID("") },
			target:    fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSwitchRig()
			_, err := rig.execute(tc.principal(t), tc.target)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if rig.issuer.calls != 0 {
				t.Errorf("issuer calls = %d, want 0", rig.issuer.calls)
			}
		})
	}
}

func TestSwitchMerchant_IssuerFailure(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig()
	rig.issuer.err = errIssuerBroken
	_, err := rig.execute(memberPrincipal(t, fakeMerchantID, fakeUserID, domain.RoleAdmin), fakeOtherMerchantID)
	if !errors.Is(err, errIssuerBroken) {
		t.Fatalf("err = %v, want %v", err, errIssuerBroken)
	}
}
