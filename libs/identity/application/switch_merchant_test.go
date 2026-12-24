package application_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// switchRig is a sessionRig with the switch-merchant use case on the same
// store, and fakeUserID signed in to fakeMerchantID (session). The stored
// roles differ from the admin role of the access token: fakeUserID is a
// developer of fakeOtherMerchantID, a viewer of fakePendingMerchantID, an
// owner of fakeSuspendedMerchantID (suspended) and a removed member of
// fakeRemovedMerchantID.
type switchRig struct {
	*sessionRig
	uc      *application.SwitchMerchantUseCase
	session application.SessionTokens
}

func newSwitchRig(t *testing.T) *switchRig {
	t.Helper()
	r := newSessionRig(t)
	for _, m := range []domain.Membership{
		memberRow(fakeOtherMerchantID, fakeUserID, domain.RoleDeveloper, domain.MembershipActive),
		memberRow(fakePendingMerchantID, fakeUserID, domain.RoleViewer, domain.MembershipActive),
		memberRow(fakeRemovedMerchantID, fakeUserID, domain.RoleAdmin, domain.MembershipRemoved),
	} {
		r.store.memberships[membershipKey{m.MerchantID, m.UserID}] = m
	}
	r.store.merchants[fakeRemovedMerchantID] = domain.Merchant{ID: fakeRemovedMerchantID, Status: domain.MerchantActive}
	uc := application.NewSwitchMerchantUseCase(application.SwitchMerchantDeps{
		Transactor: r.store, Issuer: r.issuer, Tokens: r.tokens, IDs: r.ids, Clock: r.clock,
	})
	return &switchRig{sessionRig: r, uc: uc, session: r.signIn()}
}

func (r *switchRig) execute(p domain.Principal, target uuid.UUID) (application.SwitchMerchantOutput, error) {
	return r.uc.Execute(context.Background(), application.SwitchMerchantInput{Principal: p, TargetMerchantID: target})
}

func TestSwitchMerchant_IssuesANewFamilyForTheTargetMembership(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		target       uuid.UUID
		role         domain.Role
		refreshFirst bool
	}{
		"active merchant":       {target: fakeOtherMerchantID, role: domain.RoleDeveloper},
		"pending merchant":      {target: fakePendingMerchantID, role: domain.RoleViewer},
		"after session refresh": {target: fakeOtherMerchantID, role: domain.RoleDeveloper, refreshFirst: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSwitchRig(t)
			old := rig.session
			if tc.refreshFirst {
				rig.clock.advance(time.Hour)
				var err error
				old, err = rig.refreshWith(old.RefreshToken)
				if err != nil {
					t.Fatalf("refresh: %v", err)
				}
			}
			rig.clock.advance(time.Hour)
			issuedBefore := len(rig.issuer.issued())

			got, err := rig.execute(sessionPrincipal(t, old), tc.target)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			newFamily, err := uuid.Parse(got.SessionID)
			if err != nil || newFamily == uuid.Nil || got.SessionID == old.SessionID {
				t.Fatalf("session id = %q, want a new family id (old %q)", got.SessionID, old.SessionID)
			}
			issued := rig.issuer.issued()
			wantReq := application.AccessTokenRequest{
				UserID: fakeUserID, Audience: domain.AudienceDashboard, MerchantID: tc.target,
				Role: string(tc.role), SessionID: got.SessionID, AuthTime: sessionNow,
			}
			if len(issued) != issuedBefore+1 || issued[issuedBefore] != wantReq {
				t.Fatalf("issued = %+v, want %+v as the new token", issued, wantReq)
			}
			if got.AccessToken == "" || got.AccessToken == old.AccessToken || got.ExpiresIn != fakeAccessTokenTTL ||
				!got.AuthTime.Equal(sessionNow) || got.MerchantID != tc.target || got.Role != tc.role {
				t.Errorf("output = %v, want a new access token for %s as %s", got, tc.target, tc.role)
			}
			// The session is not extended: it ends when the old one would have.
			if got.RefreshToken == "" || got.RefreshToken == old.RefreshToken || !got.RefreshExpiresAt.Equal(old.RefreshExpiresAt) {
				t.Errorf("refresh token expires at %v, want a new token expiring at %v", got.RefreshExpiresAt, old.RefreshExpiresAt)
			}
			var logBuf syncBuffer
			slog.New(slog.NewJSONHandler(&logBuf, nil)).Info("switched", slog.Any("out", got))
			if strings.Contains(fmt.Sprint(got), got.RefreshToken) || strings.Contains(fmt.Sprint(got), got.AccessToken) ||
				strings.Contains(logBuf.String(), got.RefreshToken) || strings.Contains(logBuf.String(), got.AccessToken) {
				t.Error("formatting or logging the output prints a token")
			}
			stored, ok := rig.store.byHash(application.HashRefreshToken(got.RefreshToken))
			if !ok || stored.FamilyID != newFamily || stored.UserID != fakeUserID || stored.MerchantID != tc.target ||
				stored.Audience != domain.AudienceDashboard || !stored.AuthTime.Equal(sessionNow) ||
				!stored.ExpiresAt.Equal(old.RefreshExpiresAt) || stored.ReplacedBy != nil || stored.RevokedAt != nil {
				t.Fatalf("stored refresh token = %+v (found %t)", stored, ok)
			}

			// The old family is revoked: its refresh token is reuse and never
			// brings fakeMerchantID back.
			rig.requireFamilyRevoked(old)
			if _, err := rig.refreshWith(old.RefreshToken); !errors.Is(err, domain.ErrRefreshTokenReused) {
				t.Fatalf("refresh with the old token: err = %v, want ErrRefreshTokenReused", err)
			}
			next, err := rig.refreshWith(got.RefreshToken)
			if err != nil {
				t.Fatalf("refresh with the new token: %v", err)
			}
			if next.MerchantID != tc.target || next.SessionID != got.SessionID {
				t.Errorf("refreshed session = %v, want merchant %s session %s", next, tc.target, got.SessionID)
			}
		})
	}
}

func TestSwitchMerchant_RefusalsWriteAndIssueNothing(t *testing.T) {
	t.Parallel()
	ofSession := func(t *testing.T, r *switchRig) domain.Principal { return sessionPrincipal(t, r.session) }
	withSessionID := func(sid string) func(*testing.T, *switchRig) domain.Principal {
		return func(t *testing.T, r *switchRig) domain.Principal { return ofSession(t, r).WithSessionID(sid) }
	}
	cases := map[string]struct {
		principal func(*testing.T, *switchRig) domain.Principal
		setup     func(*switchRig)
		target    uuid.UUID
		want      error
	}{
		"suspended merchant": {principal: ofSession, target: fakeSuspendedMerchantID, want: application.ErrMerchantNotActive},
		"removed membership": {principal: ofSession, target: fakeRemovedMerchantID, want: domain.ErrMembershipNotFound},
		"not a member":       {principal: ofSession, target: fakeStaffID, want: domain.ErrMembershipNotFound},
		"another user's merchant only": {
			principal: ofSession,
			setup: func(r *switchRig) {
				delete(r.store.memberships, membershipKey{fakeOtherMerchantID, fakeUserID})
				r.store.memberships[membershipKey{fakeOtherMerchantID, fakeOutsiderID}] = memberRow(
					fakeOtherMerchantID, fakeOutsiderID, domain.RoleOwner, domain.MembershipActive,
				)
			},
			target: fakeOtherMerchantID, want: domain.ErrMembershipNotFound,
		},
		"no target":     {principal: ofSession, target: uuid.Nil, want: domain.ErrValidation},
		"same merchant": {principal: ofSession, target: fakeMerchantID, want: domain.ErrValidation},
		"logged out": {
			principal: ofSession, target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
			setup: func(r *switchRig) {
				in := application.LogoutInput{Principal: sessionPrincipal(r.t, r.session)}
				if err := r.logout.Execute(context.Background(), in); err != nil {
					r.t.Fatalf("logout: %v", err)
				}
			},
		},
		"expired session": {
			principal: ofSession, target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
			setup: func(r *switchRig) { r.clock.advance(fixtureRefreshTTL) },
		},
		"rotated away session": {
			principal: ofSession, target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
			setup: func(r *switchRig) {
				family := uuid.MustParse(r.session.SessionID)
				for id, tok := range r.store.rows {
					if tok.FamilyID == family {
						successor, rotatedAt := r.ids.NewUUID(), sessionNow
						tok.ReplacedBy, tok.RotatedAt = &successor, &rotatedAt
						r.store.rows[id] = tok
					}
				}
			},
		},
		"session of another user": {
			principal: func(t *testing.T, r *switchRig) domain.Principal {
				p, err := domain.NewUserPrincipal(memberRow(fakeMerchantID, fakeOwnerID, domain.RoleOwner, domain.MembershipActive), sessionNow)
				if err != nil {
					t.Fatalf("principal: %v", err)
				}
				return p.WithSessionID(r.session.SessionID)
			},
			target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
		},
		"access token of another merchant than its session": {
			principal: func(t *testing.T, r *switchRig) domain.Principal {
				s := r.session
				s.MerchantID = fakeOtherMerchantID
				return sessionPrincipal(t, s)
			},
			target: fakePendingMerchantID, want: domain.ErrAccessTokenInvalid,
		},
		"platform session family": {
			principal: ofSession, target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
			setup: func(r *switchRig) {
				family := uuid.MustParse(r.session.SessionID)
				for id, tok := range r.store.rows {
					if tok.FamilyID == family {
						tok.Audience, tok.MerchantID = domain.AudiencePlatform, uuid.Nil
						r.store.rows[id] = tok
					}
				}
			},
		},
		"principal without merchant": {
			principal: func(t *testing.T, r *switchRig) domain.Principal {
				p := ofSession(t, r)
				p.MerchantID = uuid.Nil
				return p
			},
			target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
		},
		"disabled user": {
			principal: ofSession, target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
			setup: func(r *switchRig) {
				setUser(r.sessionRig, fakeUserID, func(u *domain.User) { u.Status = domain.UserDisabled })
			},
		},
		"unverified email": {
			principal: ofSession, target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
			setup: func(r *switchRig) {
				setUser(r.sessionRig, fakeUserID, func(u *domain.User) { u.EmailVerifiedAt = nil })
			},
		},
		"missing user": {
			principal: ofSession, target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
			setup: func(r *switchRig) { delete(r.store.users, fakeUserID) },
		},
		"platform user": {
			principal: func(t *testing.T, _ *switchRig) domain.Principal { return platformPrincipal(t) },
			target:    fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
		},
		"api key": {
			principal: func(*testing.T, *switchRig) domain.Principal {
				return domain.Principal{Type: domain.PrincipalAPIKey, ID: fakeUserID, MerchantID: fakeMerchantID}
			},
			target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid,
		},
		"no session":      {principal: withSessionID(""), target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid},
		"not a family id": {principal: withSessionID(fakeSessionID), target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid},
		"nil family id":   {principal: withSessionID(uuid.Nil.String()), target: fakeOtherMerchantID, want: domain.ErrAccessTokenInvalid},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSwitchRig(t)
			if tc.setup != nil {
				tc.setup(rig)
			}
			rowsBefore, issuedBefore := maps.Clone(rig.store.rows), len(rig.issuer.issued())

			if _, err := rig.execute(tc.principal(t, rig), tc.target); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if issued := len(rig.issuer.issued()); issued != issuedBefore {
				t.Errorf("access tokens issued = %d, want %d", issued, issuedBefore)
			}
			if !maps.Equal(rig.store.rows, rowsBefore) {
				t.Errorf("refresh tokens changed: %d rows, want %d unchanged", len(rig.store.rows), len(rowsBefore))
			}
		})
	}
}

func TestSwitchMerchant_IssuerFailureRollsBack(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	rig.issuer.err = errIssuerBroken
	rowsBefore := maps.Clone(rig.store.rows)
	_, err := rig.execute(sessionPrincipal(t, rig.session), fakeOtherMerchantID)
	if !errors.Is(err, errIssuerBroken) {
		t.Fatalf("err = %v, want %v", err, errIssuerBroken)
	}
	if !maps.Equal(rig.store.rows, rowsBefore) {
		t.Error("refresh tokens changed after a failed switch")
	}
	rig.requireFamilyIntact(rig.session)
}

const (
	redactionSwitchAccessToken  = "redaction-switch-access-token-secret"
	redactionSwitchRefreshToken = "redaction-switch-refresh-token-secret"
	redactionSwitchSessionID    = "11111111-2222-3333-4444-555555555555"
)

func TestSwitchMerchantOutput_FormattingAndLoggingLeaveTheTokensOut(t *testing.T) {
	t.Parallel()
	out := application.SwitchMerchantOutput{
		AccessToken:      redactionSwitchAccessToken,
		ExpiresIn:        15 * time.Minute,
		AuthTime:         sessionNow,
		MerchantID:       fakeOtherMerchantID,
		Role:             domain.RoleDeveloper,
		RefreshToken:     redactionSwitchRefreshToken,
		RefreshExpiresAt: sessionNow.Add(time.Hour),
		SessionID:        redactionSwitchSessionID,
	}
	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("switch", slog.Any("output", out), slog.Any("output_ptr", &out))

	for name, text := range map[string]string{
		"value String": out.String(),
		"value %v":     fmt.Sprintf("%v", out),
		"value %+v":    fmt.Sprintf("%+v", out),
		"value %#v":    fmt.Sprintf("%#v", out),
		"pointer %v":   fmt.Sprintf("%v", &out),
		"pointer %+v":  fmt.Sprintf("%+v", &out),
		"pointer %#v":  fmt.Sprintf("%#v", &out),
		"log":          logs.String(),
	} {
		if strings.Contains(text, redactionSwitchAccessToken) || strings.Contains(text, redactionSwitchRefreshToken) {
			t.Fatalf("%s leaks a token: %s", name, text)
		}
		if !strings.Contains(text, redactionSwitchSessionID) {
			t.Fatalf("%s lost the session id: %s", name, text)
		}
	}
}
