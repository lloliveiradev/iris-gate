package application_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Fake values of the re-authentication tests. None is a real password.
const (
	fakePassword       = "fixture-password-correct"
	fakeWrongPassword  = "fixture-password-wrong"
	fakeSessionID      = "fixture-session-0001"
	fakeIssuedToken    = "fixture-issued-access-token"
	fakeAccessTokenTTL = 15 * time.Minute
)

// reauthFraction keeps the clock off a whole second, so a use case that
// forwards Now() unchanged fails the AuthTime assertions.
const reauthFraction = 500 * time.Millisecond

var (
	reauthNow       = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).Add(reauthFraction)
	reauthAuthTime  = reauthNow.Truncate(time.Second)
	reauthPrevAuth  = reauthNow.Add(-20 * time.Minute)
	errIssuerBroken = errors.New("issuer unavailable")
)

// recordingIssuer keeps the last request and answers a fixed token.
type recordingIssuer struct {
	got   *application.AccessTokenRequest
	calls int
	err   error
}

func (i *recordingIssuer) Issue(req application.AccessTokenRequest) (application.IssuedAccessToken, error) {
	i.calls++
	i.got = &req
	if i.err != nil {
		return application.IssuedAccessToken{}, i.err
	}
	return application.IssuedAccessToken{Token: fakeIssuedToken, ExpiresIn: fakeAccessTokenTTL}, nil
}

type reauthRig struct {
	users  fakeUsers
	issuer *recordingIssuer
}

// newReauthRig knows a dashboard user and a platform user, both active, with
// fakePassword.
func newReauthRig(t *testing.T) *reauthRig {
	t.Helper()
	hash, err := fakeHasher{}.Hash(fakePassword)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	return &reauthRig{
		users: fakeUsers{byID: map[uuid.UUID]domain.User{
			fakeUserID:  {ID: fakeUserID, Status: domain.UserActive, PasswordHash: hash},
			fakeStaffID: {ID: fakeStaffID, Status: domain.UserActive, PasswordHash: hash},
		}},
		issuer: &recordingIssuer{},
	}
}

func (r *reauthRig) execute(p domain.Principal, password string) (application.ReauthenticateOutput, error) {
	uc := application.NewReauthenticateUseCase(r.users, fakeHasher{}, r.issuer, fixedClock{t: reauthNow})
	return uc.Execute(context.Background(), application.ReauthenticateInput{Principal: p, Password: password})
}

func dashboardPrincipal(t *testing.T) domain.Principal {
	t.Helper()
	p, err := domain.NewUserPrincipal(domain.Membership{
		MerchantID: fakeMerchantID, UserID: fakeUserID, Role: domain.RoleAdmin, Status: domain.MembershipActive,
	}, reauthPrevAuth)
	if err != nil {
		t.Fatalf("principal: %v", err)
	}
	return p.WithSessionID(fakeSessionID)
}

func platformPrincipal(t *testing.T) domain.Principal {
	t.Helper()
	p, err := domain.NewPlatformPrincipal(domain.PlatformStaff{UserID: fakeStaffID, Role: domain.PlatformSupport}, reauthPrevAuth)
	if err != nil {
		t.Fatalf("principal: %v", err)
	}
	return p.WithSessionID(fakeSessionID)
}

func TestReauthenticate_IssuesAFreshTokenForTheSameSession(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		principal func(*testing.T) domain.Principal
		want      application.AccessTokenRequest
	}{
		"dashboard user keeps sid, mid and role": {
			principal: dashboardPrincipal,
			want: application.AccessTokenRequest{
				UserID: fakeUserID, Audience: domain.AudienceDashboard, MerchantID: fakeMerchantID,
				Role: string(domain.RoleAdmin), SessionID: fakeSessionID, AuthTime: reauthAuthTime,
			},
		},
		"platform user keeps sid and platform role, no merchant": {
			principal: platformPrincipal,
			want: application.AccessTokenRequest{
				UserID: fakeStaffID, Audience: domain.AudiencePlatform,
				Role: string(domain.PlatformSupport), SessionID: fakeSessionID, AuthTime: reauthAuthTime,
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newReauthRig(t)

			out, err := rig.execute(tc.principal(t), fakePassword)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if out.AccessToken != fakeIssuedToken || out.ExpiresIn != fakeAccessTokenTTL || !out.AuthTime.Equal(reauthAuthTime) {
				t.Fatalf("output = %+v", out)
			}
			if rig.issuer.got == nil || *rig.issuer.got != tc.want {
				t.Fatalf("issued %+v, want %+v", rig.issuer.got, tc.want)
			}
			if !rig.issuer.got.AuthTime.After(reauthPrevAuth) {
				t.Fatalf("auth_time %v is not after the previous %v", rig.issuer.got.AuthTime, reauthPrevAuth)
			}
		})
	}
}

func TestReauthenticate_RefusesWithoutIssuing(t *testing.T) {
	t.Parallel()

	disabled := func(r *reauthRig) {
		u := r.users.byID[fakeUserID]
		u.Status = domain.UserDisabled
		r.users.byID[fakeUserID] = u
	}
	noPassword := func(r *reauthRig) {
		u := r.users.byID[fakeUserID]
		u.PasswordHash = ""
		r.users.byID[fakeUserID] = u
	}
	unknown := func(r *reauthRig) { delete(r.users.byID, fakeUserID) }
	apiKey := func(t *testing.T) domain.Principal {
		t.Helper()
		p, err := domain.NewAPIKeyPrincipal(domain.APIKey{ID: uuid.New(), MerchantID: fakeMerchantID, Kind: domain.APIKeySecret})
		if err != nil {
			t.Fatalf("principal: %v", err)
		}
		return p
	}
	noSession := func(t *testing.T) domain.Principal { return dashboardPrincipal(t).WithSessionID("") }

	cases := map[string]struct {
		principal func(*testing.T) domain.Principal
		password  string
		arrange   func(*reauthRig)
		want      error
	}{
		"wrong password":    {principal: dashboardPrincipal, password: fakeWrongPassword, want: domain.ErrInvalidCredentials},
		"empty password":    {principal: dashboardPrincipal, password: "", want: domain.ErrInvalidCredentials},
		"disabled user":     {principal: dashboardPrincipal, password: fakePassword, arrange: disabled, want: domain.ErrInvalidCredentials},
		"user has no hash":  {principal: dashboardPrincipal, password: fakePassword, arrange: noPassword, want: domain.ErrInvalidCredentials},
		"unknown user":      {principal: dashboardPrincipal, password: fakePassword, arrange: unknown, want: domain.ErrInvalidCredentials},
		"api key principal": {principal: apiKey, password: fakePassword, want: domain.ErrAccessTokenInvalid},
		"no session":        {principal: noSession, password: fakePassword, want: domain.ErrAccessTokenInvalid},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newReauthRig(t)
			if tc.arrange != nil {
				tc.arrange(rig)
			}

			_, err := rig.execute(tc.principal(t), tc.password)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if rig.issuer.calls != 0 {
				t.Fatalf("issuer called %d times on a refused re-authentication", rig.issuer.calls)
			}
		})
	}
}

// Re-authentication reads the session from the principal, so authentication
// must carry the sid claim into it for both audiences.
func TestAuthenticateAccessToken_CarriesTheSession(t *testing.T) {
	t.Parallel()

	for aud, token := range map[domain.Audience]string{
		domain.AudienceDashboard: fakeDashboardToken,
		domain.AudiencePlatform:  fakePlatformToken,
	} {
		t.Run(string(aud), func(t *testing.T) {
			t.Parallel()
			rig := newTokenAuthRig(t)
			claims := rig.verifier.claims[aud][token]
			claims.SessionID = fakeSessionID
			rig.verifier.claims[aud][token] = claims

			out, err := rig.useCase().Execute(context.Background(), token)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if out.Principal.SessionID != fakeSessionID {
				t.Fatalf("principal session = %q, want %q", out.Principal.SessionID, fakeSessionID)
			}
		})
	}
}

func TestReauthenticate_PropagatesInfrastructureErrors(t *testing.T) {
	t.Parallel()

	t.Run("user store", func(t *testing.T) {
		t.Parallel()
		rig := newReauthRig(t)
		rig.users.err = errRepoDown
		_, err := rig.execute(dashboardPrincipal(t), fakePassword)
		if !errors.Is(err, errRepoDown) || errors.Is(err, domain.ErrInvalidCredentials) {
			t.Fatalf("err = %v, want the store error and not invalid credentials", err)
		}
	})
	t.Run("issuer", func(t *testing.T) {
		t.Parallel()
		rig := newReauthRig(t)
		rig.issuer.err = errIssuerBroken
		_, err := rig.execute(dashboardPrincipal(t), fakePassword)
		if !errors.Is(err, errIssuerBroken) {
			t.Fatalf("err = %v, want the issuer error", err)
		}
	})
}
