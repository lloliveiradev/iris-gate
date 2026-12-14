package application_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Fake values of the invitation use-case tests. None is a real credential.
const (
	fixtureRemovedMemberEmail   = "former-member@example.com"
	fixtureInviteEmailOtherCase = "Member@Example.com"
	fixtureCanonicalInviteEmail = "Member@example.com"
	fixtureInviteTokenPrefix    = "fixture-invite-token-"
	fixtureInviteTokenWithSlash = fixtureInviteTokenPrefix + "a/b"
	fixtureExistingInviteHash   = "fixture-sha256-existing-invitation"
	fixtureInvitedByActor       = "user:fixture"
	fixtureAcceptURLBase        = "https://app.example.test/invitations"
	fixtureInviteRequestID      = "req-invite-fixture"
)

// invitationDB is an in-memory transaction. Writes land in a snapshot and
// become visible only when the transaction commits, which is what the mail
// and audit ordering tests observe.
type invitationDB struct {
	mu          sync.Mutex
	users       map[string]domain.User
	memberships map[membershipKey]domain.Membership
	invitations []domain.Invitation
	audit       []domain.AuditEvent

	open       *invitationSnapshot
	inTx       atomic.Bool
	commits    atomic.Int32
	failAudit  error
	failCommit error
	// revokeAs, when set, is what RevokeByMerchant returns without writing.
	// A row of another merchant exercises the use case's merchant check.
	revokeAs *domain.Invitation
}

func newInvitationDB() *invitationDB {
	return &invitationDB{
		users:       make(map[string]domain.User),
		memberships: make(map[membershipKey]domain.Membership),
	}
}

func (db *invitationDB) addUser(u domain.User) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.users[strings.ToLower(u.Email)] = u
}

func (db *invitationDB) addMembership(m domain.Membership) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.memberships[membershipKey{merchantID: m.MerchantID, userID: m.UserID}] = m
}

func (db *invitationDB) addInvitation(inv domain.Invitation) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.invitations = append(db.invitations, inv)
}

func (db *invitationDB) invitation(id uuid.UUID) (domain.Invitation, bool) {
	db.mu.Lock()
	defer db.mu.Unlock()
	for _, inv := range db.invitations {
		if inv.ID == id {
			return inv, true
		}
	}
	return domain.Invitation{}, false
}

func (db *invitationDB) InInvitationTx(ctx context.Context, fn func(context.Context, application.InvitationTx) error) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	snap := db.snapshot()
	db.open = snap
	db.inTx.Store(true)
	err := fn(ctx, application.InvitationTx{
		Writer:      snap,
		Pending:     snap,
		Revoker:     snap,
		Users:       snap,
		Memberships: snap,
		Raw:         snap,
	})
	db.inTx.Store(false)
	db.open = nil
	if err != nil {
		return err
	}
	if db.failCommit != nil {
		return db.failCommit
	}
	db.users = snap.users
	db.memberships = snap.memberships
	db.invitations = snap.invitations
	db.audit = append(db.audit, snap.audit...)
	db.commits.Add(1)
	return nil
}

// ListByMerchant satisfies application.AuditLog. Invitation tests never list
// the audit log; they read the events the transaction committed.
func (db *invitationDB) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, errors.New("audit list is not used here")
}

func (db *invitationDB) Append(_ context.Context, tx application.Tx, event domain.AuditEvent) (domain.AuditEvent, error) {
	snap, ok := tx.(*invitationSnapshot)
	if !ok || snap != db.open {
		return domain.AuditEvent{}, application.ErrAuditTxRequired
	}
	if db.failAudit != nil {
		return domain.AuditEvent{}, db.failAudit
	}
	snap.audit = append(snap.audit, event)
	return event, nil
}

func (db *invitationDB) snapshot() *invitationSnapshot {
	users := make(map[string]domain.User, len(db.users))
	maps.Copy(users, db.users)
	memberships := make(map[membershipKey]domain.Membership, len(db.memberships))
	maps.Copy(memberships, db.memberships)
	return &invitationSnapshot{
		users:       users,
		memberships: memberships,
		invitations: slices.Clone(db.invitations),
		revokeAs:    db.revokeAs,
	}
}

type invitationSnapshot struct {
	users       map[string]domain.User
	memberships map[membershipKey]domain.Membership
	invitations []domain.Invitation
	audit       []domain.AuditEvent
	revokeAs    *domain.Invitation
}

func (s *invitationSnapshot) GetByEmail(_ context.Context, email string) (domain.User, error) {
	u, ok := s.users[strings.ToLower(email)]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

func (s *invitationSnapshot) Get(_ context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	m, ok := s.memberships[membershipKey{merchantID: merchantID, userID: userID}]
	if !ok {
		return domain.Membership{}, domain.ErrMembershipNotFound
	}
	return m, nil
}

func (s *invitationSnapshot) Create(_ context.Context, inv domain.Invitation) error {
	s.invitations = append(s.invitations, inv)
	return nil
}

func (s *invitationSnapshot) HasPendingInvitation(_ context.Context, merchantID uuid.UUID, email string, now time.Time) (bool, error) {
	for _, inv := range s.invitations {
		if inv.MerchantID == merchantID && strings.EqualFold(inv.Email, email) && inv.Pending(now) {
			return true, nil
		}
	}
	return false, nil
}

func (s *invitationSnapshot) RevokeByMerchant(_ context.Context, merchantID, id uuid.UUID, now time.Time) (domain.Invitation, error) {
	if s.revokeAs != nil {
		return *s.revokeAs, nil
	}
	for i, inv := range s.invitations {
		if inv.ID != id || inv.MerchantID != merchantID {
			continue
		}
		if err := inv.Revoke(now); err != nil {
			return domain.Invitation{}, err
		}
		s.invitations[i] = inv
		return inv, nil
	}
	return domain.Invitation{}, domain.ErrInvitationNotFound
}

// prefixTokens is a deterministic stand-in for RandomOpaqueTokens.
type prefixTokens struct{ n int }

func (g *prefixTokens) NewOpaqueToken() (string, error) {
	g.n++
	return fixtureInviteTokenPrefix + strconv.Itoa(g.n), nil
}

type staticTokens struct{ token string }

func (g staticTokens) NewOpaqueToken() (string, error) { return g.token, nil }

// commitMailer refuses to send while the transaction is open or before it
// commits, and records that refusal for the test.
type commitMailer struct {
	db    *invitationDB
	inner *application.FakeMailer
	early atomic.Bool
}

func (m *commitMailer) Send(ctx context.Context, msg application.Message) error {
	if m.db.inTx.Load() || m.db.commits.Load() == 0 {
		m.early.Store(true)
		return errors.New("mail before commit")
	}
	return m.inner.Send(ctx, msg)
}

// leakingMailer returns send failures that quote the recipient and the body,
// so a test can prove the use case does not log either.
type leakingMailer struct{ inner *application.FakeMailer }

func (m leakingMailer) Send(ctx context.Context, msg application.Message) error {
	if err := m.inner.Send(ctx, msg); err != nil {
		return errors.New("send failed for " + msg.To + " body " + msg.Text)
	}
	return nil
}

type inviteHarness struct {
	db    *invitationDB
	uc    *application.InviteMemberUseCase
	mail  *application.FakeMailer
	gate  *commitMailer
	logs  *bytes.Buffer
	actor actor.Actor
}

func newInviteHarness(t *testing.T, db *invitationDB) inviteHarness {
	t.Helper()
	mailFake := application.NewFakeMailer()
	gate := &commitMailer{db: db, inner: mailFake}
	var logs bytes.Buffer
	uc, err := application.NewInviteMemberUseCase(application.InviteMemberDeps{
		Transactor:    db,
		Audit:         db,
		Mail:          gate,
		Tokens:        &prefixTokens{},
		IDs:           &seqIDs{},
		Clock:         fixedClock{t: sessionNow},
		Render:        mailer.InvitationMessage,
		AcceptURLBase: fixtureAcceptURLBase,
		Logger:        slog.New(slog.NewTextHandler(&logs, nil)),
	})
	if err != nil {
		t.Fatalf("NewInviteMemberUseCase: %v", err)
	}
	return inviteHarness{
		db: db, uc: uc, mail: mailFake, gate: gate, logs: &logs,
		actor: actor.Actor{Type: actor.TypeUser, ID: uuid.NewString(), RequestID: fixtureInviteRequestID},
	}
}

func (h inviteHarness) input(merchantID uuid.UUID, email string, role domain.Role) application.InviteMemberInput {
	return application.InviteMemberInput{MerchantID: merchantID, Email: email, Role: role, Actor: h.actor}
}

// useCase rebuilds the use case on the same log buffer, store and clock.
func (h inviteHarness) useCase(t *testing.T, mail application.Mailer, render application.InvitationMessageFunc) *application.InviteMemberUseCase {
	t.Helper()
	if render == nil {
		render = mailer.InvitationMessage
	}
	uc, err := application.NewInviteMemberUseCase(application.InviteMemberDeps{
		Transactor:    h.db,
		Audit:         h.db,
		Mail:          mail,
		Tokens:        &prefixTokens{},
		IDs:           &seqIDs{},
		Clock:         fixedClock{t: sessionNow},
		Render:        render,
		AcceptURLBase: fixtureAcceptURLBase,
		Logger:        slog.New(slog.NewTextHandler(h.logs, nil)),
	})
	if err != nil {
		t.Fatalf("NewInviteMemberUseCase: %v", err)
	}
	return uc
}

func mustUser(t *testing.T, email string) domain.User {
	t.Helper()
	u, err := domain.NewUser(uuid.New(), email, sessionNow)
	if err != nil {
		t.Fatalf("NewUser: %v", err)
	}
	return u
}

func mustMembership(t *testing.T, merchantID, userID uuid.UUID, status domain.MembershipStatus) domain.Membership {
	t.Helper()
	m, err := domain.NewMembership(merchantID, userID, domain.RoleViewer, sessionNow)
	if err != nil {
		t.Fatalf("NewMembership: %v", err)
	}
	if status == domain.MembershipRemoved {
		if err := m.Remove(sessionNow); err != nil {
			t.Fatalf("Remove: %v", err)
		}
	}
	return m
}

// mustInvitation builds an invitation that is pending at sessionNow, then
// applies acceptance, revocation and an expiry override. Expiry is applied
// last so an expired row can still have been revoked while it was pending.
func mustInvitation(t *testing.T, merchantID uuid.UUID, email string, expires time.Time, accepted, revoked bool) domain.Invitation {
	t.Helper()
	inv, err := domain.NewInvitation(
		uuid.New(), merchantID, email, domain.RoleAdmin, fixtureExistingInviteHash, fixtureInvitedByActor,
		sessionNow.Add(domain.InvitationTTL), sessionNow,
	)
	if err != nil {
		t.Fatalf("NewInvitation: %v", err)
	}
	if accepted {
		if err := inv.MarkAccepted(sessionNow); err != nil {
			t.Fatalf("MarkAccepted: %v", err)
		}
	}
	if revoked {
		if err := inv.Revoke(sessionNow); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
	}
	if !expires.IsZero() {
		inv.ExpiresAt = expires
	}
	return inv
}
