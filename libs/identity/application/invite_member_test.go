package application_test

import (
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
)

func TestInviteMember_RejectsOwner(t *testing.T) {
	t.Parallel()

	db := newInvitationDB()
	h := newInviteHarness(t, db)
	_, err := h.uc.Execute(t.Context(), h.input(uuid.New(), fixtureLoginEmail, domain.RoleOwner))
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if db.commits.Load() != 0 || len(h.mail.Messages()) != 0 || len(db.audit) != 0 {
		t.Fatalf("owner invite wrote state: commits=%d mail=%d audit=%d", db.commits.Load(), len(h.mail.Messages()), len(db.audit))
	}
}

func TestInviteMember_Conflicts(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	tests := []struct {
		name  string
		email string
		setup func(t *testing.T, db *invitationDB)
	}{
		{
			name:  "active member",
			email: fixtureLoginEmail,
			setup: func(t *testing.T, db *invitationDB) {
				u := mustUser(t, fixtureLoginEmail)
				db.addUser(u)
				db.addMembership(mustMembership(t, merchantID, u.ID, domain.MembershipActive))
			},
		},
		{
			name:  "active member, different case",
			email: fixtureInviteEmailOtherCase,
			setup: func(t *testing.T, db *invitationDB) {
				u := mustUser(t, fixtureLoginEmail)
				db.addUser(u)
				db.addMembership(mustMembership(t, merchantID, u.ID, domain.MembershipActive))
			},
		},
		{
			name:  "pending invitation",
			email: fixtureLoginEmail,
			setup: func(t *testing.T, db *invitationDB) {
				db.addInvitation(mustInvitation(t, merchantID, fixtureLoginEmail, sessionNow.Add(time.Hour), false, false))
			},
		},
		{
			name:  "pending invitation, different case",
			email: fixtureInviteEmailOtherCase,
			setup: func(t *testing.T, db *invitationDB) {
				db.addInvitation(mustInvitation(t, merchantID, fixtureLoginEmail, sessionNow.Add(time.Hour), false, false))
			},
		},
		{
			name:  "removed member with a pending invitation",
			email: fixtureLoginEmail,
			setup: func(t *testing.T, db *invitationDB) {
				u := mustUser(t, fixtureLoginEmail)
				db.addUser(u)
				db.addMembership(mustMembership(t, merchantID, u.ID, domain.MembershipRemoved))
				db.addInvitation(mustInvitation(t, merchantID, fixtureLoginEmail, sessionNow.Add(time.Hour), false, false))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := newInvitationDB()
			tt.setup(t, db)
			h := newInviteHarness(t, db)
			_, err := h.uc.Execute(t.Context(), h.input(merchantID, tt.email, domain.RoleAdmin))
			if !errors.Is(err, application.ErrInvitationConflict) {
				t.Fatalf("err = %v, want ErrInvitationConflict", err)
			}
			if !strings.Contains(err.Error(), application.DetailInvitationConflict) {
				t.Fatalf("err = %q, want the fixed detail", err.Error())
			}
			for _, secret := range []string{tt.email, fixtureLoginEmail, fixtureInviteEmailOtherCase} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("conflict error contains an address: %q", err.Error())
				}
			}
			if db.commits.Load() != 0 || len(h.mail.Messages()) != 0 || len(db.audit) != 0 {
				t.Fatalf("conflict wrote state: commits=%d mail=%d audit=%d", db.commits.Load(), len(h.mail.Messages()), len(db.audit))
			}
		})
	}
}

// An accept that commits between the two conflict reads moves the address from
// "pending" to "active member". Reading the pending invitation first catches
// it in one state or the other; the reverse order would miss both.
func TestInviteMember_ConflictsWhenAnAcceptCommitsBetweenTheChecks(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	invitee := mustUser(t, fixtureLoginEmail)
	membership := mustMembership(t, merchantID, invitee.ID, domain.MembershipActive)
	db := newInvitationDB()
	db.addInvitation(mustInvitation(t, merchantID, fixtureLoginEmail, time.Time{}, false, false))
	db.afterInviteRead = func(s *invitationSnapshot) {
		if err := s.invitations[0].MarkAccepted(sessionNow); err != nil {
			t.Errorf("MarkAccepted: %v", err)
		}
		s.users[strings.ToLower(invitee.Email)] = invitee
		s.memberships[membershipKey{merchantID: merchantID, userID: invitee.ID}] = membership
	}
	h := newInviteHarness(t, db)

	_, err := h.uc.Execute(t.Context(), h.input(merchantID, fixtureLoginEmail, domain.RoleAdmin))
	if !errors.Is(err, application.ErrInvitationConflict) {
		t.Fatalf("err = %v, want ErrInvitationConflict", err)
	}
	if db.commits.Load() != 0 || len(h.mail.Messages()) != 0 {
		t.Fatalf("conflict wrote state: commits=%d mail=%d", db.commits.Load(), len(h.mail.Messages()))
	}
}

func TestInviteMember_AllowsReinvite(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	otherMerchant := uuid.New()
	tests := []struct {
		name  string
		email string
		setup func(t *testing.T, db *invitationDB)
	}{
		{name: "unknown address", email: fixtureLoginEmail},
		{
			name:  "user with no membership",
			email: fixtureLoginEmail,
			setup: func(t *testing.T, db *invitationDB) { db.addUser(mustUser(t, fixtureLoginEmail)) },
		},
		{
			name:  "removed member",
			email: fixtureRemovedMemberEmail,
			setup: func(t *testing.T, db *invitationDB) {
				u := mustUser(t, fixtureRemovedMemberEmail)
				db.addUser(u)
				db.addMembership(mustMembership(t, merchantID, u.ID, domain.MembershipRemoved))
			},
		},
		{
			name:  "expired invitation",
			email: fixtureLoginEmail,
			setup: func(t *testing.T, db *invitationDB) {
				db.addInvitation(mustInvitation(t, merchantID, fixtureLoginEmail, sessionNow, false, false))
			},
		},
		{
			name:  "revoked invitation",
			email: fixtureLoginEmail,
			setup: func(t *testing.T, db *invitationDB) {
				db.addInvitation(mustInvitation(t, merchantID, fixtureLoginEmail, time.Time{}, false, true))
			},
		},
		{
			name:  "pending invitation of another merchant",
			email: fixtureLoginEmail,
			setup: func(t *testing.T, db *invitationDB) {
				db.addInvitation(mustInvitation(t, otherMerchant, fixtureLoginEmail, sessionNow.Add(time.Hour), false, false))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := newInvitationDB()
			if tt.setup != nil {
				tt.setup(t, db)
			}
			before := len(db.invitations)
			h := newInviteHarness(t, db)
			got, err := h.uc.Execute(t.Context(), h.input(merchantID, tt.email, domain.RoleDeveloper))
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if got.Status != application.InvitationStatusPending || got.Email != tt.email || got.Role != domain.RoleDeveloper {
				t.Fatalf("summary = %+v", got)
			}
			if int(db.commits.Load()) != 1 || len(db.invitations) != before+1 {
				t.Fatalf("commits=%d invitations=%d, want one new row", db.commits.Load(), len(db.invitations))
			}
		})
	}
}

func TestInviteMember_AuditInTransactionAndMailAfterCommit(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	db := newInvitationDB()
	h := newInviteHarness(t, db)
	got, err := h.uc.Execute(t.Context(), h.input(merchantID, fixtureLoginEmail, domain.RoleAdmin))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if h.gate.early.Load() {
		t.Fatal("mail was attempted before commit")
	}
	messages := h.mail.Messages()
	if len(messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(messages))
	}
	token := fixtureInviteTokenPrefix + "1"
	tokenHash := application.HashInvitationToken(token)
	if !strings.Contains(messages[0].Text, token) || strings.Contains(messages[0].Subject, token) {
		t.Fatalf("mail subject %q should not carry the token; body should", messages[0].Subject)
	}
	stored, ok := h.db.invitation(got.ID)
	if !ok {
		t.Fatal("invitation was not committed")
	}
	if stored.TokenHash != tokenHash || stored.TokenHash == token || strings.Contains(stored.InvitedByActor, token) {
		t.Fatalf("stored invitation leaked or lost the token hash: %+v", stored)
	}
	if !stored.ExpiresAt.Equal(sessionNow.Add(domain.InvitationTTL)) {
		t.Fatalf("expires_at = %s, want now + InvitationTTL", stored.ExpiresAt)
	}
	if len(db.audit) != 1 || db.audit[0].Action != application.ActionMemberInvited || db.audit[0].EntityID != got.ID.String() {
		t.Fatalf("audit = %+v", db.audit)
	}
	if _, err := domain.SanitizeAuditData(db.audit[0].Data); err != nil {
		t.Fatalf("audit data: %v", err)
	}
	if h.logs.Len() != 0 {
		t.Fatalf("success logged %q", h.logs.String())
	}

	t.Run("audit failure rolls back and does not mail", func(t *testing.T) {
		db := newInvitationDB()
		db.failAudit = errStoreBroken
		h := newInviteHarness(t, db)
		if _, err := h.uc.Execute(t.Context(), h.input(merchantID, fixtureLoginEmail, domain.RoleAdmin)); err == nil {
			t.Fatal("Execute err = nil, want audit failure")
		}
		if db.commits.Load() != 0 || len(db.audit) != 0 || len(h.mail.Messages()) != 0 || h.gate.early.Load() {
			t.Fatalf("failed audit left state: commits=%d audit=%d mail=%d early=%v",
				db.commits.Load(), len(db.audit), len(h.mail.Messages()), h.gate.early.Load())
		}
	})

	t.Run("commit failure does not mail", func(t *testing.T) {
		db := newInvitationDB()
		db.failCommit = errStoreBroken
		h := newInviteHarness(t, db)
		if _, err := h.uc.Execute(t.Context(), h.input(merchantID, fixtureLoginEmail, domain.RoleAdmin)); err == nil {
			t.Fatal("Execute err = nil, want commit failure")
		}
		if len(db.audit) != 0 || len(h.mail.Messages()) != 0 {
			t.Fatalf("commit failure left audit=%d mail=%d", len(db.audit), len(h.mail.Messages()))
		}
	})
}

func TestInviteMember_MailFailureStillSucceedsAndDoesNotLogSecrets(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	token := fixtureInviteTokenPrefix + "1"
	tokenHash := application.HashInvitationToken(token)
	secrets := []string{fixtureLoginEmail, fixtureInviteEmailOtherCase, token, tokenHash, fixtureAcceptURLBase + "/" + token}

	t.Run("sender fails", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		h := newInviteHarness(t, db)
		h.mail.FailWith(errStoreBroken)
		uc := h.useCase(t, leakingMailer{inner: h.mail}, nil)
		got, err := uc.Execute(t.Context(), h.input(merchantID, fixtureLoginEmail, domain.RoleAdmin))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if got.Status != application.InvitationStatusPending || got.Email != fixtureLoginEmail {
			t.Fatalf("summary = %+v", got)
		}
		assertLogHidesSecrets(t, h.logs.String(), secrets)
		assertMailFailureLog(t, h.logs.String(), "send", merchantID)
	})

	t.Run("renderer fails", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		h := newInviteHarness(t, db)
		uc := h.useCase(t, h.gate, func(_, tok string, _ domain.Role, _ time.Time, acceptURL string) (application.Message, error) {
			return application.Message{}, errors.New("render failed for " + fixtureLoginEmail + " " + tok + " " + acceptURL)
		})
		if _, err := uc.Execute(t.Context(), h.input(merchantID, fixtureLoginEmail, domain.RoleAdmin)); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		assertLogHidesSecrets(t, h.logs.String(), secrets)
		assertMailFailureLog(t, h.logs.String(), "render", merchantID)
	})
}

func TestInviteMember_NormalizesEmailBeforeChecks(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	padded := "  " + fixtureInviteEmailOtherCase + "  "
	storedAs := fixtureLoginEmail

	t.Run("active member, padded different case", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		u := mustUser(t, storedAs)
		db.addUser(u)
		db.addMembership(mustMembership(t, merchantID, u.ID, domain.MembershipActive))
		h := newInviteHarness(t, db)
		_, err := h.uc.Execute(t.Context(), h.input(merchantID, padded, domain.RoleAdmin))
		if !errors.Is(err, application.ErrInvitationConflict) {
			t.Fatalf("err = %v, want ErrInvitationConflict", err)
		}
		if strings.Contains(err.Error(), padded) || strings.Contains(err.Error(), fixtureInviteEmailOtherCase) || strings.Contains(err.Error(), storedAs) {
			t.Fatalf("conflict error contains an address: %v", err)
		}
		if db.commits.Load() != 0 || len(h.mail.Messages()) != 0 {
			t.Fatal("conflict wrote state")
		}
	})

	t.Run("pending invitation, padded different case", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		db.addInvitation(mustInvitation(t, merchantID, storedAs, sessionNow.Add(time.Hour), false, false))
		h := newInviteHarness(t, db)
		_, err := h.uc.Execute(t.Context(), h.input(merchantID, padded, domain.RoleAdmin))
		if !errors.Is(err, application.ErrInvitationConflict) {
			t.Fatalf("err = %v, want ErrInvitationConflict", err)
		}
		if db.commits.Load() != 0 {
			t.Fatal("pending conflict committed")
		}
	})

	t.Run("stores and mails the trimmed address", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		h := newInviteHarness(t, db)
		got, err := h.uc.Execute(t.Context(), h.input(merchantID, padded, domain.RoleAdmin))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if got.Email != fixtureCanonicalInviteEmail {
			t.Fatalf("summary email = %q", got.Email)
		}
		stored, ok := db.invitation(got.ID)
		if !ok || stored.Email != fixtureCanonicalInviteEmail {
			t.Fatalf("stored email = %+v", stored.Email)
		}
		messages := h.mail.Messages()
		if len(messages) != 1 || messages[0].To != stored.Email || messages[0].To == padded {
			t.Fatalf("mail recipient = %+v", messages)
		}
		if strings.Contains(messages[0].Text, padded) {
			t.Fatal("mail body repeats the raw input")
		}
	})
}

func TestNewInviteMemberUseCase_RejectsNilCollaboratorsAndBadBase(t *testing.T) {
	t.Parallel()

	valid := func() application.InviteMemberDeps {
		db := newInvitationDB()
		return application.InviteMemberDeps{
			Transactor:    db,
			Audit:         db,
			Mail:          application.NewFakeMailer(),
			Tokens:        &prefixTokens{},
			IDs:           &seqIDs{},
			Clock:         fixedClock{t: sessionNow},
			Render:        mailer.InvitationMessage,
			AcceptURLBase: fixtureAcceptURLBase,
			Logger:        slog.New(slog.DiscardHandler),
		}
	}
	tests := []struct {
		name   string
		mutate func(*application.InviteMemberDeps)
	}{
		{name: "transactor", mutate: func(d *application.InviteMemberDeps) { d.Transactor = nil }},
		{name: "mailer", mutate: func(d *application.InviteMemberDeps) { d.Mail = nil }},
		{name: "token source", mutate: func(d *application.InviteMemberDeps) { d.Tokens = nil }},
		{name: "clock", mutate: func(d *application.InviteMemberDeps) { d.Clock = nil }},
		{name: "logger", mutate: func(d *application.InviteMemberDeps) { d.Logger = nil }},
		{name: "query", mutate: func(d *application.InviteMemberDeps) { d.AcceptURLBase += "?next=1" }},
		{name: "fragment", mutate: func(d *application.InviteMemberDeps) { d.AcceptURLBase += "#token" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			deps := valid()
			tt.mutate(&deps)
			if _, err := application.NewInviteMemberUseCase(deps); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

func TestInviteMember_AcceptURLEscapesTokenOnce(t *testing.T) {
	t.Parallel()

	db := newInvitationDB()
	h := newInviteHarness(t, db)
	uc, err := application.NewInviteMemberUseCase(application.InviteMemberDeps{
		Transactor:    db,
		Audit:         db,
		Mail:          h.gate,
		Tokens:        staticTokens{token: fixtureInviteTokenWithSlash},
		IDs:           &seqIDs{},
		Clock:         fixedClock{t: sessionNow},
		Render:        mailer.InvitationMessage,
		AcceptURLBase: fixtureAcceptURLBase,
		Logger:        slog.New(slog.NewTextHandler(h.logs, nil)),
	})
	if err != nil {
		t.Fatalf("NewInviteMemberUseCase: %v", err)
	}
	if _, err := uc.Execute(t.Context(), h.input(uuid.New(), fixtureLoginEmail, domain.RoleAdmin)); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	messages := h.mail.Messages()
	if len(messages) != 1 {
		t.Fatalf("messages = %d, log %q", len(messages), h.logs.String())
	}
	escaped := url.PathEscape(fixtureInviteTokenWithSlash)
	if !strings.Contains(messages[0].Text, escaped) || strings.Contains(messages[0].Text, "%252F") {
		t.Fatalf("body = %s", messages[0].Text)
	}
	if strings.Contains(h.logs.String(), fixtureInviteTokenWithSlash) || strings.Contains(h.logs.String(), escaped) {
		t.Fatalf("log contains the token: %s", h.logs.String())
	}
}

func assertMailFailureLog(t *testing.T, logged, stage string, merchantID uuid.UUID) {
	t.Helper()
	if !strings.Contains(logged, "stage="+stage) || !strings.Contains(logged, merchantID.String()) {
		t.Fatalf("log %q, want stage %s and merchant %s", logged, stage, merchantID)
	}
	if !strings.Contains(logged, application.MaskEmail(fixtureLoginEmail)) {
		t.Fatalf("log %q, want masked recipient", logged)
	}
}

func assertLogHidesSecrets(t *testing.T, logged string, secrets []string) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(logged, secret) {
			t.Fatalf("log contains %q: %s", secret, logged)
		}
	}
}
