package application_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestLogin_DashboardOpensASession(t *testing.T) {
	rig := newSessionRig(t)

	// The email is matched case-insensitively.
	s, err := rig.login.Execute(context.Background(), application.LoginInput{
		Email: strings.ToUpper(fixtureLoginEmail), Password: fakePassword,
		Audience: domain.AudienceDashboard, MerchantID: fakeOtherMerchantID,
	})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if s.AccessToken == "" || s.AccessTokenExpiresIn != fakeAccessTokenTTL || s.RefreshToken == "" {
		t.Fatalf("session = %v", s)
	}
	if s.Audience != domain.AudienceDashboard || s.MerchantID != fakeOtherMerchantID {
		t.Errorf("audience %q merchant %s; want dashboard %s", s.Audience, s.MerchantID, fakeOtherMerchantID)
	}
	if want := sessionNow.Add(fixtureRefreshTTL); !s.RefreshExpiresAt.Equal(want) {
		t.Errorf("refresh expires at %v, want %v", s.RefreshExpiresAt, want)
	}

	stored, ok := rig.store.byHash(application.HashRefreshToken(s.RefreshToken))
	if !ok {
		t.Fatal("no refresh token stored under the hash of the returned token")
	}
	if stored.TokenHash == s.RefreshToken {
		t.Fatal("the plaintext refresh token was stored")
	}
	if stored.FamilyID.String() != s.SessionID || stored.UserID != fakeUserID ||
		stored.MerchantID != fakeOtherMerchantID || !stored.AuthTime.Equal(sessionNow) {
		t.Errorf("stored token = %+v", stored)
	}

	issued := rig.issuer.issued()
	if len(issued) != 1 {
		t.Fatalf("issued %d access tokens, want 1", len(issued))
	}
	want := application.AccessTokenRequest{
		UserID: fakeUserID, Audience: domain.AudienceDashboard, MerchantID: fakeOtherMerchantID,
		Role: string(domain.RoleOwner), SessionID: s.SessionID, AuthTime: sessionNow,
	}
	if issued[0] != want {
		t.Errorf("access token request = %+v, want %+v", issued[0], want)
	}
}

func TestLogin_DefaultMerchantIsTheOldestUsableMembership(t *testing.T) {
	rig := newSessionRig(t)

	// The suspended merchant is the oldest membership; it is skipped.
	s, err := rig.login.Execute(context.Background(), application.LoginInput{
		Email: fixtureLoginEmail, Password: fakePassword, Audience: domain.AudienceDashboard,
	})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if s.MerchantID != fakeMerchantID {
		t.Errorf("merchant = %s, want %s", s.MerchantID, fakeMerchantID)
	}
}

func TestLogin_PendingMerchantMaySignIn(t *testing.T) {
	rig := newSessionRig(t)

	s, err := rig.login.Execute(context.Background(), application.LoginInput{
		Email: fixtureLoginEmail, Password: fakePassword,
		Audience: domain.AudienceDashboard, MerchantID: fakePendingMerchantID,
	})
	if err != nil || s.MerchantID != fakePendingMerchantID {
		t.Fatalf("login = %v, %v; want a session of the pending merchant", s, err)
	}
}

func TestLogin_PlatformOpensASession(t *testing.T) {
	rig := newSessionRig(t)

	s, err := rig.login.Execute(context.Background(), application.LoginInput{
		Email: fixtureStaffEmail, Password: fakePassword, Audience: domain.AudiencePlatform,
	})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if s.MerchantID != uuid.Nil || s.Audience != domain.AudiencePlatform {
		t.Errorf("session = %v", s)
	}
	if got := rig.issuer.issued()[0].Role; got != string(domain.PlatformAdmin) {
		t.Errorf("role = %q, want %q", got, domain.PlatformAdmin)
	}
}

// TestLogin_S1_UnknownEmailAndWrongPasswordAreIndistinguishable covers S1:
// both answer the same error after exactly one password verification, and
// neither writes nor signs anything.
func TestLogin_S1_UnknownEmailAndWrongPasswordAreIndistinguishable(t *testing.T) {
	attempt := func(email, password string) (verifies int64, err error) {
		rig := newSessionRig(t)
		_, err = rig.login.Execute(context.Background(), application.LoginInput{
			Email: email, Password: password, Audience: domain.AudienceDashboard,
		})
		if n := rig.store.rowCount(); n != 0 {
			t.Errorf("%s: %d refresh tokens stored, want 0", email, n)
		}
		if n := len(rig.issuer.issued()); n != 0 {
			t.Errorf("%s: %d access tokens issued, want 0", email, n)
		}
		return rig.hasher.verifies.Load(), err
	}

	unknownVerifies, unknownErr := attempt(fixtureUnknownEmail, fakePassword)
	wrongVerifies, wrongErr := attempt(fixtureLoginEmail, fakeWrongPassword)

	for name, err := range map[string]error{"unknown email": unknownErr, "wrong password": wrongErr} {
		if !errors.Is(err, domain.ErrInvalidCredentials) {
			t.Errorf("%s: err = %v, want ErrInvalidCredentials", name, err)
		}
	}
	if unknownErr.Error() != wrongErr.Error() {
		t.Errorf("messages differ: %q vs %q", unknownErr, wrongErr)
	}
	if unknownVerifies != 1 || wrongVerifies != 1 {
		t.Errorf("verifications: unknown email %d, wrong password %d; want 1 each", unknownVerifies, wrongVerifies)
	}
}

func TestLogin_RefusesWithoutOpeningASession(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*sessionRig)
		in    application.LoginInput
		want  error
	}{
		{
			name:  "disabled user",
			setup: func(r *sessionRig) { setUser(r, fakeUserID, func(u *domain.User) { u.Status = domain.UserDisabled }) },
			in:    dashboardLogin(uuid.Nil),
			want:  domain.ErrInvalidCredentials,
		},
		{
			name:  "unverified email",
			setup: func(r *sessionRig) { setUser(r, fakeUserID, func(u *domain.User) { u.EmailVerifiedAt = nil }) },
			in:    dashboardLogin(uuid.Nil),
			want:  domain.ErrInvalidCredentials,
		},
		{
			name:  "user without a password",
			setup: func(r *sessionRig) { setUser(r, fakeUserID, func(u *domain.User) { u.PasswordHash = "" }) },
			in:    dashboardLogin(uuid.Nil),
			want:  domain.ErrInvalidCredentials,
		},
		{
			name: "suspended merchant requested",
			in:   dashboardLogin(fakeSuspendedMerchantID),
			want: domain.ErrInvalidCredentials,
		},
		{
			name: "removed membership requested",
			setup: func(r *sessionRig) {
				removeMembership(r, fakeOtherMerchantID)
			},
			in:   dashboardLogin(fakeOtherMerchantID),
			want: domain.ErrInvalidCredentials,
		},
		{
			name: "no usable membership",
			setup: func(r *sessionRig) {
				for _, id := range []uuid.UUID{fakeMerchantID, fakeOtherMerchantID, fakePendingMerchantID} {
					removeMembership(r, id)
				}
			},
			in:   dashboardLogin(uuid.Nil),
			want: domain.ErrInvalidCredentials,
		},
		{
			name: "platform login of a user who is not staff",
			in: application.LoginInput{
				Email: fixtureLoginEmail, Password: fakePassword, Audience: domain.AudiencePlatform,
			},
			want: domain.ErrInvalidCredentials,
		},
		{
			name: "unknown audience",
			in:   application.LoginInput{Email: fixtureLoginEmail, Password: fakePassword, Audience: "iris-checkout"},
			want: domain.ErrValidation,
		},
		{
			name: "platform login naming a merchant",
			in: application.LoginInput{
				Email: fixtureStaffEmail, Password: fakePassword, Audience: domain.AudiencePlatform, MerchantID: fakeMerchantID,
			},
			want: domain.ErrValidation,
		},
	}
	// Every credentials refusal reads exactly like a wrong password, so not
	// even a printed error tells an account state apart.
	_, err := newSessionRig(t).login.Execute(context.Background(), application.LoginInput{
		Email: fixtureLoginEmail, Password: fakeWrongPassword, Audience: domain.AudienceDashboard,
	})
	if !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("wrong password err = %v, want ErrInvalidCredentials", err)
	}
	wantMessage := err.Error()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newSessionRig(t)
			if tt.setup != nil {
				tt.setup(rig)
			}
			_, err := rig.login.Execute(context.Background(), tt.in)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if errors.Is(tt.want, domain.ErrInvalidCredentials) && err.Error() != wantMessage {
				t.Errorf("message = %q, want %q as for a wrong password", err, wantMessage)
			}
			if n := rig.store.rowCount(); n != 0 {
				t.Errorf("%d refresh tokens stored, want 0", n)
			}
			if n := len(rig.issuer.issued()); n != 0 {
				t.Errorf("%d access tokens issued, want 0", n)
			}
		})
	}
}

func TestLogin_UserWithoutPasswordCostsOneVerification(t *testing.T) {
	rig := newSessionRig(t)
	setUser(rig, fakeUserID, func(u *domain.User) { u.PasswordHash = "" })

	if _, err := rig.login.Execute(context.Background(), dashboardLogin(uuid.Nil)); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("err = %v, want ErrInvalidCredentials", err)
	}
	if n := rig.hasher.verifies.Load(); n != 1 {
		t.Errorf("verifications = %d, want 1", n)
	}
}

func TestLogin_PropagatesInfrastructureErrors(t *testing.T) {
	rig := newSessionRig(t)
	rig.issuer.err = errIssuerBroken

	_, err := rig.login.Execute(context.Background(), dashboardLogin(fakeMerchantID))
	if !errors.Is(err, errIssuerBroken) || errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("err = %v, want the issuer error", err)
	}
	if n := rig.store.rowCount(); n != 0 {
		t.Errorf("%d refresh tokens stored after a signing failure, want 0", n)
	}
}

func TestNewLoginUseCase_RejectsANegativeTTL(t *testing.T) {
	_, err := application.NewLoginUseCase(application.LoginDeps{Hasher: fakeHasher{}, RefreshTokenTTL: -time.Second})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
}

func dashboardLogin(merchantID uuid.UUID) application.LoginInput {
	return application.LoginInput{
		Email: fixtureLoginEmail, Password: fakePassword, Audience: domain.AudienceDashboard, MerchantID: merchantID,
	}
}

func setUser(r *sessionRig, id uuid.UUID, change func(*domain.User)) {
	u := r.store.users[id]
	change(&u)
	r.store.users[id] = u
}

func removeMembership(r *sessionRig, merchantID uuid.UUID) {
	key := membershipKey{merchantID, fakeUserID}
	m := r.store.memberships[key]
	m.Status = domain.MembershipRemoved
	r.store.memberships[key] = m
}
