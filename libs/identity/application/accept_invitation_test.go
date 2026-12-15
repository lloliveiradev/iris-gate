package application_test

import (
	"context"
	"errors"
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
	hasher *phcHasher
	issuer *sessionIssuer
	inv    domain.Invitation
}

func newAcceptHarness(t *testing.T) *acceptHarness {
	t.Helper()
	db := newInvitationDB()
	db.addMerchant(fakeMerchantID, domain.MerchantActive)
	inv := acceptInvitation(t, fixtureAcceptToken, nil)
	db.addInvitation(inv)
	h := &acceptHarness{db: db, hasher: &phcHasher{}, issuer: &sessionIssuer{}, inv: inv}
	uc, err := application.NewAcceptInvitationUseCase(application.AcceptInvitationDeps{
		Transactor:      db,
		Audit:           db,
		Hasher:          h.hasher,
		Issuer:          h.issuer,
		Tokens:          &seqOpaqueTokens{},
		IDs:             &seqIDs{},
		Clock:           fixedClock{t: sessionNow},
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
			Audience: domain.AudienceDashboard, AuthTime: fixtureSessionAuthTime,
		},
		Email: email,
	}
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

// requireJoined checks the invitation, the active developer membership, the
// one member.joined event and the one dashboard session of userID.
func (h *acceptHarness) requireJoined(t *testing.T, got application.SessionTokens, userID uuid.UUID, authTime time.Time) {
	t.Helper()
	stored, _ := h.db.invitation(h.inv.ID)
	if stored.AcceptedAt == nil || !stored.AcceptedAt.Equal(sessionNow) {
		t.Fatalf("accepted_at = %v, want %v", stored.AcceptedAt, sessionNow)
	}
	m, ok := h.db.membership(fakeMerchantID, userID)
	if !ok || m.Status != domain.MembershipActive || m.Role != domain.RoleDeveloper {
		t.Fatalf("membership = %+v (found %v), want active developer", m, ok)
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
	if e.Actor != wantActor || e.Data["role"] != string(domain.RoleDeveloper) {
		t.Fatalf("audit actor = %+v data = %v", e.Actor, e.Data)
	}
	requests := h.issuer.issued()
	if len(requests) != 1 {
		t.Fatalf("access tokens issued = %d, want 1", len(requests))
	}
	req := requests[0]
	if req.UserID != userID || req.Audience != domain.AudienceDashboard || req.MerchantID != fakeMerchantID ||
		req.Role != string(domain.RoleDeveloper) || !req.AuthTime.Equal(authTime) || req.SessionID != got.SessionID {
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
			users, memberships, audit, refresh := h.db.counts()
			if users+memberships+audit+refresh != 0 {
				t.Fatalf("committed users=%d memberships=%d audit=%d refresh=%d", users, memberships, audit, refresh)
			}
		})
	}
}

func TestAcceptInvitation_SuspendedMerchantKeepsTheInvitation(t *testing.T) {
	h := newAcceptHarness(t)
	h.db.addMerchant(fakeMerchantID, domain.MerchantSuspended)

	_, err := h.accept(application.AcceptInvitationInput{Name: fixtureSignupName, Password: fixtureSignupPassword})

	if !errors.Is(err, domain.ErrInvitationUnavailable) {
		t.Fatalf("err = %v, want ErrInvitationUnavailable", err)
	}
	h.requireNotConsumed(t, 0, 0)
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
		Transactor: db, Audit: db, Hasher: &phcHasher{}, Issuer: &sessionIssuer{},
		Tokens: &seqOpaqueTokens{}, IDs: &seqIDs{}, Clock: fixedClock{t: sessionNow},
	}
	for _, tc := range []struct {
		name   string
		change func(*application.AcceptInvitationDeps)
	}{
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
