package application_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// acceptHarness is one active merchant (fakeMerchantID) with one pending
// developer invitation of fixtureLoginEmail, claimable with fixtureAcceptToken.
type acceptHarness struct {
	db     *invitationDB
	uc     *application.AcceptInvitationUseCase
	hasher *noTxHasher
	issuer *sessionIssuer
	clock  *stepClock
	inv    domain.Invitation
}

func newAcceptHarness(t *testing.T) *acceptHarness {
	t.Helper()
	db := newInvitationDB()
	db.addMerchant(fakeMerchantID, domain.MerchantActive)
	inv := acceptInvitation(t, fixtureAcceptToken, nil)
	db.addInvitation(inv)
	h := &acceptHarness{
		db:     db,
		hasher: &noTxHasher{phcHasher: &phcHasher{}, db: db},
		issuer: &sessionIssuer{},
		clock:  &stepClock{t: sessionNow},
		inv:    inv,
	}
	uc, err := application.NewAcceptInvitationUseCase(application.AcceptInvitationDeps{
		Invitations:     db,
		Users:           db,
		Merchants:       db,
		Transactor:      db,
		Audit:           db,
		Hasher:          h.hasher,
		Issuer:          h.issuer,
		Tokens:          &seqOpaqueTokens{},
		IDs:             &seqIDs{},
		Clock:           h.clock,
		RefreshTokenTTL: fixtureRefreshTTL,
	})
	if err != nil {
		t.Fatalf("NewAcceptInvitationUseCase: %v", err)
	}
	h.uc = uc
	// The constructor hashed the timing-parity secret; count only Execute.
	h.hasher.hashes.Store(0)
	return h
}

// acceptInvitation builds the pending developer invitation of
// fixtureLoginEmail in fakeMerchantID whose token is token, then applies
// change, which may accept, revoke or expire it.
func acceptInvitation(t *testing.T, token string, change func(*domain.Invitation)) domain.Invitation {
	t.Helper()
	inv, err := domain.NewInvitation(
		uuid.New(), fakeMerchantID, fixtureLoginEmail, domain.RoleDeveloper,
		application.HashInvitationToken(token), fixtureInvitedByActor, sessionNow.Add(domain.InvitationTTL), sessionNow,
	)
	if err != nil {
		t.Fatalf("NewInvitation: %v", err)
	}
	if change != nil {
		change(&inv)
	}
	return inv
}

// addInvitee stores the user of fixtureLoginEmail with fakePassword.
func (h *acceptHarness) addInvitee(t *testing.T, status domain.UserStatus, verified bool) domain.User {
	t.Helper()
	u := mustUser(t, fixtureLoginEmail)
	u.Status = status
	if err := u.ChangePassword(phcDigest(fakePassword), fixtureSpentAt); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	if verified {
		if err := u.VerifyEmail(fixtureSpentAt); err != nil {
			t.Fatalf("VerifyEmail: %v", err)
		}
	}
	h.db.addUser(u)
	return u
}

func (h *acceptHarness) accept(in application.AcceptInvitationInput) (application.SessionTokens, error) {
	if in.Token == "" {
		in.Token = fixtureAcceptToken
	}
	in.RequestID = fixtureAcceptRequestID
	return h.uc.Execute(context.Background(), in)
}

// dashboardSession is proof by a dashboard access token of userID, whose
// user the caller loaded with email.
func dashboardSession(userID uuid.UUID, email string) *application.AcceptInvitationSession {
	return &application.AcceptInvitationSession{
		Principal: domain.Principal{
			Type: domain.PrincipalUser, ID: userID, MerchantID: fakeOtherMerchantID,
			Audience: domain.AudienceDashboard, AuthTime: fixtureSessionAuthTime, SessionID: fakeSessionID,
		},
		Email: email,
	}
}

// sessionProvedAt is a dashboardSession of the invited email whose password
// was proved at authTime.
func sessionProvedAt(userID uuid.UUID, authTime time.Time) *application.AcceptInvitationSession {
	s := dashboardSession(userID, fixtureLoginEmail)
	s.Principal.AuthTime = authTime
	return s
}

// inviteAs replaces the pending invitation of h with one for role.
func (h *acceptHarness) inviteAs(t *testing.T, role domain.Role) {
	t.Helper()
	h.inv = acceptInvitation(t, fixtureAcceptToken, func(inv *domain.Invitation) { inv.Role = role })
	h.db.invitations = []domain.Invitation{h.inv}
}

// requireNotConsumed fails when the invitation was claimed or when anything
// beyond the seeded users and memberships was committed.
func (h *acceptHarness) requireNotConsumed(t *testing.T, wantUsers, wantMemberships int) {
	t.Helper()
	stored, ok := h.db.invitation(h.inv.ID)
	if !ok || stored.AcceptedAt != nil {
		t.Fatal("invitation was consumed")
	}
	users, memberships, audit, refresh := h.db.counts()
	if users != wantUsers || memberships != wantMemberships || audit != 0 || refresh != 0 {
		t.Fatalf("committed users=%d memberships=%d audit=%d refresh=%d, want %d/%d/0/0",
			users, memberships, audit, refresh, wantUsers, wantMemberships)
	}
}

// requireJoined checks the invitation, the active membership with the invited
// role, the one member.joined event and the one dashboard session of userID.
func (h *acceptHarness) requireJoined(t *testing.T, got application.SessionTokens, userID uuid.UUID, authTime time.Time) {
	t.Helper()
	stored, _ := h.db.invitation(h.inv.ID)
	if stored.AcceptedAt == nil || !stored.AcceptedAt.Equal(sessionNow) {
		t.Fatalf("accepted_at = %v, want %v", stored.AcceptedAt, sessionNow)
	}
	m, ok := h.db.membership(fakeMerchantID, userID)
	if !ok || m.Status != domain.MembershipActive || m.Role != h.inv.Role {
		t.Fatalf("membership = %+v (found %v), want active %s", m, ok, h.inv.Role)
	}
	events := h.db.auditEvents()
	if len(events) != 1 {
		t.Fatalf("audit events = %d, want 1", len(events))
	}
	e := events[0]
	if e.Action != application.ActionMemberJoined || e.EntityType != application.InvitationEntityType ||
		e.EntityID != h.inv.ID.String() || e.MerchantID == nil || *e.MerchantID != fakeMerchantID {
		t.Fatalf("audit event = %+v", e)
	}
	wantActor := actor.Actor{Type: actor.TypeUser, ID: userID.String(), RequestID: fixtureAcceptRequestID}
	if e.Actor != wantActor || e.Data["role"] != string(h.inv.Role) {
		t.Fatalf("audit actor = %+v data = %v", e.Actor, e.Data)
	}
	requests := h.issuer.issued()
	if len(requests) != 1 {
		t.Fatalf("access tokens issued = %d, want 1", len(requests))
	}
	req := requests[0]
	if req.UserID != userID || req.Audience != domain.AudienceDashboard || req.MerchantID != fakeMerchantID ||
		req.Role != string(h.inv.Role) || !req.AuthTime.Equal(authTime) || req.SessionID != got.SessionID {
		t.Fatalf("access token request = %+v", req)
	}
	if got.AccessToken == "" || got.RefreshToken == "" || !got.AuthTime.Equal(authTime) ||
		got.MerchantID != fakeMerchantID || got.Audience != domain.AudienceDashboard {
		t.Fatalf("session = %v auth_time = %v", got, got.AuthTime)
	}
	_, _, _, refresh := h.db.counts()
	if refresh != 1 {
		t.Fatalf("refresh tokens = %d, want 1", refresh)
	}
	if tok := h.db.refreshTokens[0]; tok.TokenHash != application.HashRefreshToken(got.RefreshToken) ||
		!tok.AuthTime.Equal(authTime) || tok.UserID != userID {
		t.Fatalf("refresh token row = %+v", tok)
	}
}

// requirePasswordKept fails when the stored password of the invitee changed.
func (h *acceptHarness) requirePasswordKept(t *testing.T, before domain.User) {
	t.Helper()
	after, _ := h.db.user(fixtureLoginEmail)
	if after.PasswordHash != before.PasswordHash || after.PasswordChangedAt == nil ||
		!after.PasswordChangedAt.Equal(*before.PasswordChangedAt) {
		t.Fatal("password of the existing user was written")
	}
}

// requireNoLeak fails when an error names the token, its hash, the email or
// a password.
func requireNoLeak(t *testing.T, err error) {
	t.Helper()
	msg := strings.ToLower(err.Error())
	for _, secret := range []string{
		fixtureAcceptToken, application.HashInvitationToken(fixtureAcceptToken), fixtureLoginEmail,
		fakePassword, fakeWrongPassword, fixtureSignupPassword, "disabled", "not active",
	} {
		if strings.Contains(msg, strings.ToLower(secret)) {
			t.Fatalf("error %q leaks %q", err, secret)
		}
	}
}

func TestAcceptInvitation_NewUserIsCreatedVerifiedAndJoins(t *testing.T) {
	h := newAcceptHarness(t)

	got, err := h.accept(application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword})
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	u, ok := h.db.user(fixtureLoginEmail)
	if !ok {
		t.Fatal("user was not created")
	}
	if u.Status != domain.UserActive || u.Name != fixtureSignupName || u.PasswordHash != phcDigest(fixtureSignupPassword) ||
		u.EmailVerifiedAt == nil || !u.EmailVerifiedAt.Equal(sessionNow) {
		t.Fatalf("user = %+v", u)
	}
	h.requireJoined(t, got, u.ID, sessionNow)
}

func TestAcceptInvitation_NewUserNeedsValidNameAndPassword(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   application.AcceptInvitationInput
	}{
		{"short password", application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureTooShortPassword}},
		{"long password", application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureTooLongPassword}},
		{"no password", application.AcceptInvitationInput{Name: fixtureSignupName}},
		{"no name", application.AcceptInvitationInput{Password: fixtureSignupPassword}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAcceptHarness(t)
			_, err := h.accept(tc.in)
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
			requireNoLeak(t, err)
			h.requireNotConsumed(t, 0, 0)
			if n := h.hasher.hashes.Load(); n != 0 {
				t.Fatalf("hashes = %d, want 0 for a refused input", n)
			}
		})
	}
}

func TestAcceptInvitation_ExistingUserProof(t *testing.T) {
	for _, tc := range []struct {
		name         string
		session      func(u domain.User) *application.AcceptInvitationSession
		password     string
		wantErr      error
		wantAuthTime time.Time
		wantVerifies int64
	}{
		{
			name: "session of the invited email in another case",
			session: func(u domain.User) *application.AcceptInvitationSession {
				return dashboardSession(u.ID, fixtureInviteEmailOtherCase)
			},
			wantAuthTime: fixtureSessionAuthTime,
		},
		{
			name: "session wins over a supplied password",
			session: func(u domain.User) *application.AcceptInvitationSession {
				return dashboardSession(u.ID, fixtureLoginEmail)
			},
			password:     fixtureSignupPassword,
			wantAuthTime: fixtureSessionAuthTime,
		},
		{name: "current password", password: fakePassword, wantAuthTime: sessionNow, wantVerifies: 1},
		{
			name: "session of another email falls back to the password",
			session: func(u domain.User) *application.AcceptInvitationSession {
				return dashboardSession(u.ID, fixtureUnknownEmail)
			},
			password:     fakePassword,
			wantAuthTime: sessionNow,
			wantVerifies: 1,
		},
		{name: "no proof", wantErr: application.ErrAuthenticationRequired},
		{
			name: "session of another email",
			session: func(u domain.User) *application.AcceptInvitationSession {
				return dashboardSession(u.ID, fixtureUnknownEmail)
			},
			wantErr: application.ErrAuthenticationRequired,
		},
		{
			name: "session of another user",
			session: func(domain.User) *application.AcceptInvitationSession {
				return dashboardSession(fixtureOtherUserID, fixtureLoginEmail)
			},
			wantErr: application.ErrAuthenticationRequired,
		},
		{
			name: "platform session",
			session: func(u domain.User) *application.AcceptInvitationSession {
				s := dashboardSession(u.ID, fixtureLoginEmail)
				s.Principal.Type, s.Principal.Audience = domain.PrincipalPlatformUser, domain.AudiencePlatform
				return s
			},
			wantErr: application.ErrAuthenticationRequired,
		},
		{
			name: "session without auth_time",
			session: func(u domain.User) *application.AcceptInvitationSession {
				s := dashboardSession(u.ID, fixtureLoginEmail)
				s.Principal.AuthTime = time.Time{}
				return s
			},
			wantErr: application.ErrAuthenticationRequired,
		},
		{
			name: "API key of the merchant",
			session: func(u domain.User) *application.AcceptInvitationSession {
				s := dashboardSession(u.ID, fixtureLoginEmail)
				s.Principal.Type = domain.PrincipalAPIKey
				return s
			},
			wantErr: application.ErrAuthenticationRequired,
		},
		{
			name: "session without a session id",
			session: func(u domain.User) *application.AcceptInvitationSession {
				s := dashboardSession(u.ID, fixtureLoginEmail)
				s.Principal.SessionID = ""
				return s
			},
			wantErr: application.ErrAuthenticationRequired,
		},
		{
			name: "session without a merchant",
			session: func(u domain.User) *application.AcceptInvitationSession {
				s := dashboardSession(u.ID, fixtureLoginEmail)
				s.Principal.MerchantID = uuid.Nil
				return s
			},
			wantErr: application.ErrAuthenticationRequired,
		},
		{
			name: "session with auth_time at the epoch",
			session: func(u domain.User) *application.AcceptInvitationSession {
				return sessionProvedAt(u.ID, time.Unix(0, 0))
			},
			wantErr: application.ErrAuthenticationRequired,
		},
		{
			name: "auth_time ahead within the leeway is stored as now",
			session: func(u domain.User) *application.AcceptInvitationSession {
				return sessionProvedAt(u.ID, sessionNow.Add(fixtureAuthTimeLeeway))
			},
			wantAuthTime: sessionNow,
		},
		{
			name: "auth_time ahead beyond the leeway",
			session: func(u domain.User) *application.AcceptInvitationSession {
				return sessionProvedAt(u.ID, sessionNow.Add(fixtureAuthTimeLeeway+time.Second))
			},
			wantErr: application.ErrAuthenticationRequired,
		},
		{
			name: "refused session falls back to the password",
			session: func(u domain.User) *application.AcceptInvitationSession {
				return sessionProvedAt(u.ID, sessionNow.Add(fixtureAuthTimeLeeway+time.Second))
			},
			password:     fakePassword,
			wantAuthTime: sessionNow,
			wantVerifies: 1,
		},
		{name: "wrong password", password: fakeWrongPassword, wantErr: domain.ErrInvalidCredentials, wantVerifies: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAcceptHarness(t)
			before := h.addInvitee(t, domain.UserActive, true)
			in := application.AcceptInvitationInput{Name: fixtureSignupName, Password: tc.password}
			if tc.session != nil {
				in.Session = tc.session(before)
			}

			got, err := h.accept(in)

			h.requirePasswordKept(t, before)
			if n := h.hasher.hashes.Load(); n != 0 {
				t.Fatalf("hashes = %d: a password of an existing user was hashed", n)
			}
			if n := h.hasher.verifies.Load(); n != tc.wantVerifies {
				t.Fatalf("verifies = %d, want %d", n, tc.wantVerifies)
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				requireNoLeak(t, err)
				h.requireNotConsumed(t, 1, 0)
				return
			}
			if err != nil {
				t.Fatalf("accept: %v", err)
			}
			h.requireJoined(t, got, before.ID, tc.wantAuthTime)
		})
	}
}

// TestAcceptInvitation_DisabledUserKeepsTheInvitation covers decision 8: a
// disabled user never joins and never burns the token, and the answer is the
// one an active user would get without proof or with a wrong password.
func TestAcceptInvitation_DisabledUserKeepsTheInvitation(t *testing.T) {
	for _, tc := range []struct {
		name         string
		password     string
		withSession  bool
		wantErr      error
		wantVerifies int64
	}{
		{name: "no proof", wantErr: application.ErrAuthenticationRequired},
		{name: "correct password", password: fakePassword, wantErr: domain.ErrInvalidCredentials, wantVerifies: 1},
		{name: "wrong password", password: fakeWrongPassword, wantErr: domain.ErrInvalidCredentials, wantVerifies: 1},
		{name: "session", withSession: true, wantErr: domain.ErrInvalidCredentials},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAcceptHarness(t)
			before := h.addInvitee(t, domain.UserDisabled, false)
			in := application.AcceptInvitationInput{Password: tc.password}
			if tc.withSession {
				in.Session = dashboardSession(before.ID, fixtureLoginEmail)
			}

			_, err := h.accept(in)

			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			requireNoLeak(t, err)
			h.requireNotConsumed(t, 1, 0)
			if n := h.hasher.verifies.Load(); n != tc.wantVerifies {
				t.Fatalf("verifies = %d, want %d", n, tc.wantVerifies)
			}
			after, _ := h.db.user(fixtureLoginEmail)
			if after.EmailVerifiedAt != nil {
				t.Fatal("a disabled user was verified")
			}
			h.requirePasswordKept(t, before)
		})
	}
}

// TestAcceptInvitation_UnverifiedUser covers decision 9: the email is
// verified only once the account is proved.
func TestAcceptInvitation_UnverifiedUser(t *testing.T) {
	t.Run("proved", func(t *testing.T) {
		h := newAcceptHarness(t)
		before := h.addInvitee(t, domain.UserActive, false)
		got, err := h.accept(application.AcceptInvitationInput{Password: fakePassword})
		if err != nil {
			t.Fatalf("accept: %v", err)
		}
		after, _ := h.db.user(fixtureLoginEmail)
		if after.EmailVerifiedAt == nil || !after.EmailVerifiedAt.Equal(sessionNow) {
			t.Fatalf("email_verified_at = %v, want %v", after.EmailVerifiedAt, sessionNow)
		}
		h.requirePasswordKept(t, before)
		h.requireJoined(t, got, before.ID, sessionNow)
	})
	t.Run("not proved", func(t *testing.T) {
		h := newAcceptHarness(t)
		h.addInvitee(t, domain.UserActive, false)
		if _, err := h.accept(application.AcceptInvitationInput{}); !errors.Is(err, application.ErrAuthenticationRequired) {
			t.Fatalf("err = %v, want ErrAuthenticationRequired", err)
		}
		after, _ := h.db.user(fixtureLoginEmail)
		if after.EmailVerifiedAt != nil {
			t.Fatal("an unproved user was verified")
		}
	})
}

// TestAcceptInvitation_UserWithoutPasswordPaysOneVerification keeps login's
// timing parity: a user with no password hash costs one verification against
// the dummy hash and answers invalid credentials.
func TestAcceptInvitation_UserWithoutPasswordPaysOneVerification(t *testing.T) {
	h := newAcceptHarness(t)
	u := mustUser(t, fixtureLoginEmail)
	h.db.addUser(u)

	_, err := h.accept(application.AcceptInvitationInput{Password: fakePassword})

	if !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("err = %v, want ErrInvalidCredentials", err)
	}
	if h.hasher.verifies.Load() != 1 || len(h.hasher.seenHashes) != 1 || h.hasher.seenHashes[0] == "" {
		t.Fatalf("verifies = %d against %d hashes, want one against the dummy hash",
			h.hasher.verifies.Load(), len(h.hasher.seenHashes))
	}
	h.requireNotConsumed(t, 1, 0)
}

func TestAcceptInvitation_Membership(t *testing.T) {
	t.Run("removed membership is reactivated with the invited role", func(t *testing.T) {
		h := newAcceptHarness(t)
		u := h.addInvitee(t, domain.UserActive, true)
		removed := mustMembership(t, fakeMerchantID, u.ID, domain.MembershipRemoved)
		h.db.addMembership(removed)

		got, err := h.accept(application.AcceptInvitationInput{Session: dashboardSession(u.ID, fixtureLoginEmail)})
		if err != nil {
			t.Fatalf("accept: %v", err)
		}
		h.requireJoined(t, got, u.ID, fixtureSessionAuthTime)
		if m, _ := h.db.membership(fakeMerchantID, u.ID); !m.CreatedAt.Equal(removed.CreatedAt) {
			t.Fatalf("created_at = %v, want the original %v", m.CreatedAt, removed.CreatedAt)
		}
	})
	t.Run("active member fails closed", func(t *testing.T) {
		h := newAcceptHarness(t)
		u := h.addInvitee(t, domain.UserActive, true)
		active := mustMembership(t, fakeMerchantID, u.ID, domain.MembershipActive)
		h.db.addMembership(active)

		_, err := h.accept(application.AcceptInvitationInput{Session: dashboardSession(u.ID, fixtureLoginEmail)})
		if !errors.Is(err, domain.ErrMembershipExists) {
			t.Fatalf("err = %v, want ErrMembershipExists", err)
		}
		h.requireNotConsumed(t, 1, 1)
		if m, _ := h.db.membership(fakeMerchantID, u.ID); m != active {
			t.Fatalf("membership changed: %+v", m)
		}
	})
}

// TestAcceptInvitation_ConcurrentReactivation reactivates the removed
// membership between the read and the write of the accept: the invitee is a
// member by then, and the answer says so.
func TestAcceptInvitation_ConcurrentReactivation(t *testing.T) {
	h := newAcceptHarness(t)
	u := h.addInvitee(t, domain.UserActive, true)
	removed := mustMembership(t, fakeMerchantID, u.ID, domain.MembershipRemoved)
	h.db.addMembership(removed)
	h.db.afterMembershipRead = func(s *invitationSnapshot) {
		reactivated := removed
		if err := reactivated.Reactivate(domain.RoleViewer, sessionNow); err != nil {
			t.Fatalf("Reactivate: %v", err)
		}
		s.memberships[membershipKey{merchantID: fakeMerchantID, userID: u.ID}] = reactivated
	}

	_, err := h.accept(application.AcceptInvitationInput{Password: fakePassword})

	if !errors.Is(err, domain.ErrMembershipExists) || errors.Is(err, domain.ErrInvalidStatusTransition) {
		t.Fatalf("err = %v, want only ErrMembershipExists", err)
	}
	requireNoLeak(t, err)
	h.requireNotConsumed(t, 1, 1)
}

func TestAcceptInvitation_OwnerRole(t *testing.T) {
	t.Run("first owner is created", func(t *testing.T) {
		h := newAcceptHarness(t)
		h.inviteAs(t, domain.RoleOwner)

		got, err := h.accept(application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword})
		if err != nil {
			t.Fatalf("accept: %v", err)
		}
		u, ok := h.db.user(fixtureLoginEmail)
		if !ok {
			t.Fatal("user was not created")
		}
		h.requireJoined(t, got, u.ID, sessionNow)
	})
	t.Run("second active owner is rejected", func(t *testing.T) {
		h := newAcceptHarness(t)
		h.inviteAs(t, domain.RoleOwner)
		owner := mustMembership(t, fakeMerchantID, fixtureOtherUserID, domain.MembershipActive)
		owner.Role = domain.RoleOwner
		h.db.addMembership(owner)

		_, err := h.accept(application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword})

		if !errors.Is(err, domain.ErrMerchantOwnerExists) {
			t.Fatalf("err = %v, want ErrMerchantOwnerExists", err)
		}
		requireNoLeak(t, err)
		h.requireNotConsumed(t, 0, 1)
	})
	t.Run("removed member is not reactivated as owner", func(t *testing.T) {
		h := newAcceptHarness(t)
		h.inviteAs(t, domain.RoleOwner)
		u := h.addInvitee(t, domain.UserActive, true)
		removed := mustMembership(t, fakeMerchantID, u.ID, domain.MembershipRemoved)
		h.db.addMembership(removed)

		_, err := h.accept(application.AcceptInvitationInput{Password: fakePassword})

		if !errors.Is(err, domain.ErrCannotAssignOwner) {
			t.Fatalf("err = %v, want ErrCannotAssignOwner", err)
		}
		requireNoLeak(t, err)
		h.requireNotConsumed(t, 1, 1)
		if m, _ := h.db.membership(fakeMerchantID, u.ID); m != removed {
			t.Fatalf("membership changed: %+v", m)
		}
	})
}

func TestAcceptInvitation_UnavailableToken(t *testing.T) {
	for _, tc := range []struct {
		name   string
		token  string
		change func(*domain.Invitation)
	}{
		{name: "unknown", token: fixtureOtherAcceptToken},
		{name: "control character", token: fixtureAcceptToken + "\n"},
		{name: "expired", change: func(inv *domain.Invitation) { inv.ExpiresAt = sessionNow }},
		{name: "revoked", change: func(inv *domain.Invitation) { _ = inv.Revoke(sessionNow) }},
		{name: "accepted", change: func(inv *domain.Invitation) { _ = inv.MarkAccepted(sessionNow) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAcceptHarness(t)
			if tc.change != nil {
				h.db.invitations = []domain.Invitation{acceptInvitation(t, fixtureAcceptToken, tc.change)}
			}
			_, err := h.accept(application.AcceptInvitationInput{
				Token: tc.token, Name: fixtureSignupName, Password: fixtureSignupPassword,
			})
			if !errors.Is(err, domain.ErrInvitationUnavailable) {
				t.Fatalf("err = %v, want ErrInvitationUnavailable", err)
			}
			requireNoLeak(t, err)
			if h.hasher.hashes.Load() != 0 || h.hasher.verifies.Load() != 0 || h.db.acceptTxOpens.Load() != 0 {
				t.Fatalf("hashes=%d verifies=%d txOpens=%d, want 0",
					h.hasher.hashes.Load(), h.hasher.verifies.Load(), h.db.acceptTxOpens.Load())
			}
			users, memberships, audit, refresh := h.db.counts()
			if users+memberships+audit+refresh != 0 {
				t.Fatalf("committed users=%d memberships=%d audit=%d refresh=%d", users, memberships, audit, refresh)
			}
		})
	}
}

func TestAcceptInvitation_PendingMerchantIsAllowed(t *testing.T) {
	h := newAcceptHarness(t)
	h.db.addMerchant(fakeMerchantID, domain.MerchantPending)

	got, err := h.accept(application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword})
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	u, ok := h.db.user(fixtureLoginEmail)
	if !ok {
		t.Fatal("user was not created")
	}
	h.requireJoined(t, got, u.ID, sessionNow)
}

func TestAcceptInvitation_DisallowedMerchantRefusesBeforeProof(t *testing.T) {
	for _, merchantCase := range []struct {
		name  string
		setup func(*acceptHarness)
	}{
		{"suspended", func(h *acceptHarness) { h.db.addMerchant(fakeMerchantID, domain.MerchantSuspended) }},
		{"missing", func(h *acceptHarness) { h.db.deleteMerchant(fakeMerchantID) }},
	} {
		t.Run(merchantCase.name, func(t *testing.T) {
			for _, tc := range []struct {
				name            string
				seedUser        bool
				activeMember    bool
				input           func(u domain.User) application.AcceptInvitationInput
				wantUsers       int
				wantMemberships int
			}{
				{
					name: "no proof", seedUser: true, wantUsers: 1,
					input: func(domain.User) application.AcceptInvitationInput { return application.AcceptInvitationInput{} },
				},
				{
					name: "wrong password", seedUser: true, wantUsers: 1,
					input: func(domain.User) application.AcceptInvitationInput {
						return application.AcceptInvitationInput{Password: fakeWrongPassword}
					},
				},
				{
					name: "valid password", seedUser: true, wantUsers: 1,
					input: func(domain.User) application.AcceptInvitationInput {
						return application.AcceptInvitationInput{Password: fakePassword}
					},
				},
				{
					name: "session", seedUser: true, wantUsers: 1,
					input: func(u domain.User) application.AcceptInvitationInput {
						return application.AcceptInvitationInput{Session: dashboardSession(u.ID, fixtureLoginEmail)}
					},
				},
				{
					name: "active member", seedUser: true, activeMember: true, wantUsers: 1, wantMemberships: 1,
					input: func(u domain.User) application.AcceptInvitationInput {
						return application.AcceptInvitationInput{Session: dashboardSession(u.ID, fixtureLoginEmail)}
					},
				},
				{
					name: "new user",
					input: func(domain.User) application.AcceptInvitationInput {
						return application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword}
					},
				},
				{
					name: "new user without password",
					input: func(domain.User) application.AcceptInvitationInput {
						return application.AcceptInvitationInput{}
					},
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					h := newAcceptHarness(t)
					merchantCase.setup(h)
					var u domain.User
					if tc.seedUser {
						u = h.addInvitee(t, domain.UserActive, true)
					}
					if tc.activeMember {
						h.db.addMembership(mustMembership(t, fakeMerchantID, u.ID, domain.MembershipActive))
					}

					_, err := h.accept(tc.input(u))

					if !errors.Is(err, domain.ErrInvitationUnavailable) {
						t.Fatalf("err = %v, want ErrInvitationUnavailable", err)
					}
					requireNoLeak(t, err)
					h.requireNotConsumed(t, tc.wantUsers, tc.wantMemberships)
					if h.hasher.hashes.Load() != 0 || h.hasher.verifies.Load() != 0 {
						t.Fatalf("hashes=%d verifies=%d, want 0 for disallowed merchant",
							h.hasher.hashes.Load(), h.hasher.verifies.Load())
					}
					if h.db.acceptTxOpens.Load() != 0 {
						t.Fatalf("acceptTxOpens = %d, want 0", h.db.acceptTxOpens.Load())
					}
				})
			}
		})
	}
}

func TestAcceptInvitation_Argon2idRunsOutsideTransaction(t *testing.T) {
	for _, tc := range []struct {
		name         string
		setup        func(*acceptHarness)
		input        application.AcceptInvitationInput
		wantErr      error
		wantHashes   int64
		wantVerifies int64
		wantTxOpens  int64
	}{
		{
			name:        "new user hash",
			input:       application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword},
			wantHashes:  1,
			wantTxOpens: 1,
		},
		{
			name:         "existing user password verify",
			setup:        func(h *acceptHarness) { h.addInvitee(t, domain.UserActive, true) },
			input:        application.AcceptInvitationInput{Password: fakePassword},
			wantVerifies: 1,
			wantTxOpens:  1,
		},
		{
			name:         "existing user wrong password verify",
			setup:        func(h *acceptHarness) { h.addInvitee(t, domain.UserActive, true) },
			input:        application.AcceptInvitationInput{Password: fakeWrongPassword},
			wantErr:      domain.ErrInvalidCredentials,
			wantVerifies: 1,
			wantTxOpens:  0,
		},
		{
			name: "existing user without password dummy verify",
			setup: func(h *acceptHarness) {
				h.db.addUser(mustUser(t, fixtureLoginEmail))
			},
			input:        application.AcceptInvitationInput{Password: fakePassword},
			wantErr:      domain.ErrInvalidCredentials,
			wantVerifies: 1,
			wantTxOpens:  0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAcceptHarness(t)
			if tc.setup != nil {
				tc.setup(h)
			}

			_, err := h.accept(tc.input)

			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("accept: %v", err)
			}
			if h.hasher.hashes.Load() != tc.wantHashes || h.hasher.verifies.Load() != tc.wantVerifies {
				t.Fatalf("hashes=%d verifies=%d, want %d/%d",
					h.hasher.hashes.Load(), h.hasher.verifies.Load(), tc.wantHashes, tc.wantVerifies)
			}
			if h.hasher.hashInTx.Load() != 0 || h.hasher.verifyInTx.Load() != 0 ||
				h.hasher.hashAfterTx.Load() != 0 || h.hasher.verifyAfterTx.Load() != 0 {
				t.Fatalf("argon2id ran inside/after tx: hashInTx=%d verifyInTx=%d hashAfterTx=%d verifyAfterTx=%d",
					h.hasher.hashInTx.Load(), h.hasher.verifyInTx.Load(),
					h.hasher.hashAfterTx.Load(), h.hasher.verifyAfterTx.Load())
			}
			if h.db.acceptTxOpens.Load() != tc.wantTxOpens {
				t.Fatalf("acceptTxOpens = %d, want %d", h.db.acceptTxOpens.Load(), tc.wantTxOpens)
			}
		})
	}
}

func TestAcceptInvitation_RaceBetweenPreflightAndClaim(t *testing.T) {
	t.Run("invitation revoked before claim", func(t *testing.T) {
		h := newAcceptHarness(t)
		h.db.beforeAcceptTx = func() {
			h.db.replaceInvitation(h.inv.ID, func(inv *domain.Invitation) { _ = inv.Revoke(sessionNow) })
		}

		_, err := h.accept(application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword})
		if !errors.Is(err, domain.ErrInvitationUnavailable) {
			t.Fatalf("err = %v, want ErrInvitationUnavailable", err)
		}
		requireNoLeak(t, err)
		h.requireNotConsumed(t, 0, 0)
		if h.hasher.hashInTx.Load() != 0 {
			t.Fatalf("hashInTx = %d, want 0", h.hasher.hashInTx.Load())
		}
	})

	t.Run("invitation accepted before claim", func(t *testing.T) {
		h := newAcceptHarness(t)
		h.addInvitee(t, domain.UserActive, true)
		h.db.beforeAcceptTx = func() {
			h.db.replaceInvitation(h.inv.ID, func(inv *domain.Invitation) { _ = inv.MarkAccepted(sessionNow) })
		}

		_, err := h.accept(application.AcceptInvitationInput{Password: fakePassword})
		if !errors.Is(err, domain.ErrInvitationUnavailable) {
			t.Fatalf("err = %v, want ErrInvitationUnavailable", err)
		}
		requireNoLeak(t, err)
		users, memberships, audit, refresh := h.db.counts()
		if users != 1 || memberships != 0 || audit != 0 || refresh != 0 || h.db.commits.Load() != 0 {
			t.Fatalf("committed users=%d memberships=%d audit=%d refresh=%d commits=%d",
				users, memberships, audit, refresh, h.db.commits.Load())
		}
		if h.hasher.verifyInTx.Load() != 0 {
			t.Fatalf("verifyInTx = %d, want 0", h.hasher.verifyInTx.Load())
		}
	})

	t.Run("invitation expired before claim", func(t *testing.T) {
		h := newAcceptHarness(t)
		h.db.beforeAcceptTx = func() {
			h.clock.advance(domain.InvitationTTL + time.Second)
		}

		_, err := h.accept(application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword})
		if !errors.Is(err, domain.ErrInvitationUnavailable) {
			t.Fatalf("err = %v, want ErrInvitationUnavailable", err)
		}
		h.requireNotConsumed(t, 0, 0)
	})

	t.Run("merchant suspended before claim refuses active member without leaking", func(t *testing.T) {
		h := newAcceptHarness(t)
		u := h.addInvitee(t, domain.UserActive, true)
		h.db.addMembership(mustMembership(t, fakeMerchantID, u.ID, domain.MembershipActive))
		h.db.beforeAcceptTx = func() {
			h.db.addMerchant(fakeMerchantID, domain.MerchantSuspended)
		}

		_, err := h.accept(application.AcceptInvitationInput{Password: fakePassword})
		if !errors.Is(err, domain.ErrInvitationUnavailable) {
			t.Fatalf("err = %v, want ErrInvitationUnavailable", err)
		}
		requireNoLeak(t, err)
		h.requireNotConsumed(t, 1, 1)
	})

	t.Run("claimed invitation email or merchant diverged from preflight", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			change func(*domain.Invitation)
		}{
			{"email", func(inv *domain.Invitation) { inv.Email = fixtureUnknownEmail }},
			{"merchant", func(inv *domain.Invitation) { inv.MerchantID = fakeOtherMerchantID }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newAcceptHarness(t)
				h.db.addMerchant(fakeOtherMerchantID, domain.MerchantActive)
				h.db.beforeAcceptTx = func() {
					h.db.replaceInvitation(h.inv.ID, tc.change)
				}

				_, err := h.accept(application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword})
				if !errors.Is(err, domain.ErrInvitationUnavailable) {
					t.Fatalf("err = %v, want ErrInvitationUnavailable", err)
				}
				h.requireNotConsumed(t, 0, 0)
			})
		}
	})

	t.Run("user created between preflight and claim", func(t *testing.T) {
		h := newAcceptHarness(t)
		var created domain.User
		h.db.beforeAcceptTx = func() {
			created = h.addInvitee(t, domain.UserActive, true)
		}

		_, err := h.accept(application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword})
		if !errors.Is(err, domain.ErrInvitationUnavailable) {
			t.Fatalf("err = %v, want ErrInvitationUnavailable", err)
		}
		requireNoLeak(t, err)
		h.requireNotConsumed(t, 1, 0)
		h.requirePasswordKept(t, created)
	})

	t.Run("existing user password hash changed before claim", func(t *testing.T) {
		h := newAcceptHarness(t)
		before := h.addInvitee(t, domain.UserActive, false)
		h.db.beforeAcceptTx = func() {
			changed := before
			if err := changed.ChangePassword(fixtureDivergedPasswordHash, sessionNow); err != nil {
				t.Fatalf("ChangePassword: %v", err)
			}
			h.db.addUser(changed)
		}

		_, err := h.accept(application.AcceptInvitationInput{Password: fakePassword})
		if !errors.Is(err, domain.ErrInvalidCredentials) {
			t.Fatalf("err = %v, want ErrInvalidCredentials", err)
		}
		requireNoLeak(t, err)
		h.requireNotConsumed(t, 1, 0)
		if h.hasher.verifies.Load() != 1 || h.hasher.verifyInTx.Load() != 0 || h.hasher.verifyAfterTx.Load() != 0 {
			t.Fatalf("verifies=%d verifyInTx=%d verifyAfterTx=%d, want 1/0/0",
				h.hasher.verifies.Load(), h.hasher.verifyInTx.Load(), h.hasher.verifyAfterTx.Load())
		}
		if after, _ := h.db.user(fixtureLoginEmail); after.EmailVerifiedAt != nil {
			t.Fatal("user email was verified after password changed")
		}
	})

	t.Run("existing user disabled before claim", func(t *testing.T) {
		h := newAcceptHarness(t)
		before := h.addInvitee(t, domain.UserActive, false)
		h.db.beforeAcceptTx = func() {
			disabled := before
			disabled.Status = domain.UserDisabled
			h.db.addUser(disabled)
		}

		_, err := h.accept(application.AcceptInvitationInput{Password: fakePassword})
		if !errors.Is(err, domain.ErrInvalidCredentials) {
			t.Fatalf("err = %v, want ErrInvalidCredentials", err)
		}
		requireNoLeak(t, err)
		h.requireNotConsumed(t, 1, 0)
		if h.hasher.verifies.Load() != 1 || h.hasher.verifyInTx.Load() != 0 {
			t.Fatalf("verifies=%d verifyInTx=%d, want 1/0", h.hasher.verifies.Load(), h.hasher.verifyInTx.Load())
		}
		if after, _ := h.db.user(fixtureLoginEmail); after.EmailVerifiedAt != nil {
			t.Fatal("disabled user email was verified")
		}
	})

	t.Run("existing user replaced with another id before claim", func(t *testing.T) {
		h := newAcceptHarness(t)
		before := h.addInvitee(t, domain.UserActive, true)
		h.db.beforeAcceptTx = func() {
			replaced := before
			replaced.ID = fixtureOtherUserID
			h.db.addUser(replaced)
		}

		_, err := h.accept(application.AcceptInvitationInput{Password: fakePassword})
		if !errors.Is(err, domain.ErrInvalidCredentials) {
			t.Fatalf("err = %v, want ErrInvalidCredentials", err)
		}
		requireNoLeak(t, err)
		h.requireNotConsumed(t, 1, 0)
		if h.hasher.verifies.Load() != 1 || h.hasher.verifyInTx.Load() != 0 {
			t.Fatalf("verifies=%d verifyInTx=%d, want 1/0", h.hasher.verifies.Load(), h.hasher.verifyInTx.Load())
		}
	})
}

// TestAcceptInvitation_LocksTheUserAfterTheClaim checks the documented lock
// order: invitation, user, membership, audit.
func TestAcceptInvitation_LocksTheUserAfterTheClaim(t *testing.T) {
	want := []string{stepClaim, stepLockUser, stepMembership, stepAudit}
	for _, existing := range []bool{true, false} {
		h := newAcceptHarness(t)
		in := application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword}
		if existing {
			h.addInvitee(t, domain.UserActive, true)
			in = application.AcceptInvitationInput{Password: fakePassword}
		}

		if _, err := h.accept(in); err != nil {
			t.Fatalf("existing=%v: accept: %v", existing, err)
		}
		if !slices.Equal(h.db.acceptSteps, want) {
			t.Fatalf("existing=%v: steps = %v, want %v", existing, h.db.acceptSteps, want)
		}
	}
}

// TestAcceptInvitation_UserChangedAfterTheClaim changes the invitee once the
// transaction already claimed the token: the accept answers like a wrong
// password and rolls the claim back.
func TestAcceptInvitation_UserChangedAfterTheClaim(t *testing.T) {
	for _, tc := range []struct {
		name        string
		withSession bool
		change      func(*domain.User)
	}{
		{name: "disabled, proved by password", change: func(u *domain.User) { u.Status = domain.UserDisabled }},
		{name: "disabled, proved by session", withSession: true, change: func(u *domain.User) { u.Status = domain.UserDisabled }},
		{name: "password changed", change: func(u *domain.User) { u.PasswordHash = fixtureDivergedPasswordHash }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAcceptHarness(t)
			before := h.addInvitee(t, domain.UserActive, false)
			h.db.afterClaim = func(s *invitationSnapshot) {
				changed := before
				tc.change(&changed)
				s.users[fixtureLoginEmail] = changed
			}
			in := application.AcceptInvitationInput{Password: fakePassword}
			if tc.withSession {
				in = application.AcceptInvitationInput{Session: dashboardSession(before.ID, fixtureLoginEmail)}
			}

			_, err := h.accept(in)

			if !errors.Is(err, domain.ErrInvalidCredentials) {
				t.Fatalf("err = %v, want ErrInvalidCredentials", err)
			}
			requireNoLeak(t, err)
			h.requireNotConsumed(t, 1, 0)
			if n := h.hasher.verifyInTx.Load(); n != 0 {
				t.Fatalf("verifyInTx = %d, want 0", n)
			}
		})
	}
}

// TestAcceptInvitation_AuditRunsInTheTransaction proves member.joined is
// appended on the open transaction: the fake refuses any other, and a failed
// append rolls the claim, the user and the membership back.
func TestAcceptInvitation_AuditRunsInTheTransaction(t *testing.T) {
	h := newAcceptHarness(t)
	h.db.failAudit = errStoreBroken

	_, err := h.accept(application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword})

	if !errors.Is(err, errStoreBroken) {
		t.Fatalf("err = %v, want the audit failure", err)
	}
	h.requireNotConsumed(t, 0, 0)
}

// TestAcceptInvitation_ConcurrentAcceptsHaveOneWinner races the same token:
// the losers see a claimed invitation and write nothing.
func TestAcceptInvitation_ConcurrentAcceptsHaveOneWinner(t *testing.T) {
	h := newAcceptHarness(t)
	errs := make([]error, parallelAccepts)
	var wg sync.WaitGroup
	for i := range parallelAccepts {
		wg.Go(func() {
			_, errs[i] = h.accept(application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword})
		})
	}
	wg.Wait()

	winners := 0
	for _, err := range errs {
		switch {
		case err == nil:
			winners++
		case !errors.Is(err, domain.ErrInvitationUnavailable):
			t.Fatalf("loser err = %v, want ErrInvitationUnavailable", err)
		}
	}
	if winners != 1 {
		t.Fatalf("winners = %d, want 1", winners)
	}
	users, memberships, audit, refresh := h.db.counts()
	if users != 1 || memberships != 1 || audit != 1 || refresh != 1 {
		t.Fatalf("committed users=%d memberships=%d audit=%d refresh=%d, want one each", users, memberships, audit, refresh)
	}
}

func TestNewAcceptInvitationUseCase_RequiresDeps(t *testing.T) {
	db := newInvitationDB()
	full := application.AcceptInvitationDeps{
		Invitations: db, Users: db, Merchants: db, Transactor: db, Audit: db,
		Hasher: &phcHasher{}, Issuer: &sessionIssuer{},
		Tokens: &seqOpaqueTokens{}, IDs: &seqIDs{}, Clock: fixedClock{t: sessionNow},
	}
	for _, tc := range []struct {
		name   string
		change func(*application.AcceptInvitationDeps)
	}{
		{"invitations", func(d *application.AcceptInvitationDeps) { d.Invitations = nil }},
		{"users", func(d *application.AcceptInvitationDeps) { d.Users = nil }},
		{"merchants", func(d *application.AcceptInvitationDeps) { d.Merchants = nil }},
		{"transactor", func(d *application.AcceptInvitationDeps) { d.Transactor = nil }},
		{"audit", func(d *application.AcceptInvitationDeps) { d.Audit = nil }},
		{"hasher", func(d *application.AcceptInvitationDeps) { d.Hasher = nil }},
		{"issuer", func(d *application.AcceptInvitationDeps) { d.Issuer = nil }},
		{"tokens", func(d *application.AcceptInvitationDeps) { d.Tokens = nil }},
		{"ids", func(d *application.AcceptInvitationDeps) { d.IDs = nil }},
		{"clock", func(d *application.AcceptInvitationDeps) { d.Clock = nil }},
		{"negative ttl", func(d *application.AcceptInvitationDeps) { d.RefreshTokenTTL = -time.Second }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := full
			tc.change(&deps)
			if _, err := application.NewAcceptInvitationUseCase(deps); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}
