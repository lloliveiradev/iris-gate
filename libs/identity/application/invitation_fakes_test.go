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
	fixtureAcceptToken          = "fixture-accept-invitation-token"
	fixtureOtherAcceptToken     = "fixture-accept-invitation-token-other"
	fixtureAcceptRequestID      = "req-accept-fixture"
	// parallelAccepts is N of the concurrent accept race.
	parallelAccepts = 16
	// fixtureAuthTimeLeeway is how far ahead of the clock the token verifier
	// lets auth_time be (issuedAtLeeway in infra/tokens).
	fixtureAuthTimeLeeway = 30 * time.Second
)

// Steps of an accept transaction, in the documented lock order.
const (
	stepClaim      = "claim invitation"
	stepLockUser   = "lock user"
	stepMembership = "membership"
	stepAudit      = "audit"
)

var (
	// fixtureTooLongPassword is one rune over the 128-rune password limit.
	fixtureTooLongPassword = strings.Repeat("p", 129)
	// fixtureSessionAuthTime is the auth_time of the access token that proves
	// an existing account; it is older than sessionNow, so a use case that
	// renews it is caught.
	fixtureSessionAuthTime = sessionNow.Add(-time.Hour)
)

// invitationDB is an in-memory transaction. Writes land in a snapshot and
// become visible only when the transaction commits, which is what the mail
// and audit ordering tests observe.
type invitationDB struct {
	mu            sync.Mutex
	users         map[string]domain.User
	memberships   map[membershipKey]domain.Membership
	invitations   []domain.Invitation
	audit         []domain.AuditEvent
	merchants     map[uuid.UUID]domain.Merchant
	refreshTokens []domain.RefreshToken

	open           *invitationSnapshot
	inTx           atomic.Bool
	acceptTxOpens  atomic.Int64
	commits        atomic.Int32
	beforeAcceptTx func()
	// afterClaim and afterMembershipRead, when set, change the open snapshot
	// right after the claim or a membership read, as a commit of another
	// transaction becomes visible to the next READ COMMITTED statement.
	afterClaim          func(*invitationSnapshot)
	afterMembershipRead func(*invitationSnapshot)
	// afterInviteRead does the same after the first conflict read of an invite
	// transaction, whichever read that is.
	afterInviteRead func(*invitationSnapshot)
	// acceptSteps is the order in which the last accept transaction touched
	// its rows, with consecutive repeats collapsed.
	acceptSteps []string
	failAudit   error
	failCommit  error
	// revokeAs, when set, is what RevokeByMerchant returns without writing.
	// A row of another merchant exercises the use case's merchant check.
	revokeAs *domain.Invitation
}

func newInvitationDB() *invitationDB {
	return &invitationDB{
		users:       make(map[string]domain.User),
		memberships: make(map[membershipKey]domain.Membership),
		merchants:   make(map[uuid.UUID]domain.Merchant),
	}
}

func (db *invitationDB) addMerchant(id uuid.UUID, status domain.MerchantStatus) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.merchants[id] = domain.Merchant{ID: id, Status: status}
}

func (db *invitationDB) deleteMerchant(id uuid.UUID) {
	db.mu.Lock()
	defer db.mu.Unlock()
	delete(db.merchants, id)
}

func (db *invitationDB) replaceInvitation(id uuid.UUID, change func(*domain.Invitation)) {
	db.mu.Lock()
	defer db.mu.Unlock()
	for i, inv := range db.invitations {
		if inv.ID == id {
			change(&inv)
			db.invitations[i] = inv
			return
		}
	}
}

// GetPendingByTokenHash implements application.InvitationPreflightReader
// against the committed state without claiming or locking the row.
func (db *invitationDB) GetPendingByTokenHash(_ context.Context, tokenHash string, now time.Time) (domain.Invitation, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	for _, inv := range db.invitations {
		if inv.TokenHash == tokenHash && inv.Pending(now) {
			return inv, nil
		}
	}
	return domain.Invitation{}, domain.ErrInvitationUnavailable
}

// GetByEmail implements application.UserEmailReader against the committed state.
func (db *invitationDB) GetByEmail(_ context.Context, email string) (domain.User, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	u, ok := db.users[strings.ToLower(email)]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

// GetByID implements application.SessionMerchantReader against the committed state.
func (db *invitationDB) GetByID(_ context.Context, id uuid.UUID) (domain.Merchant, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	m, ok := db.merchants[id]
	if !ok {
		return domain.Merchant{}, domain.ErrMerchantNotFound
	}
	return m, nil
}

// user returns the committed user with this email.
func (db *invitationDB) user(email string) (domain.User, bool) {
	db.mu.Lock()
	defer db.mu.Unlock()
	u, ok := db.users[strings.ToLower(email)]
	return u, ok
}

// membership returns the committed membership of the user in the merchant.
func (db *invitationDB) membership(merchantID, userID uuid.UUID) (domain.Membership, bool) {
	db.mu.Lock()
	defer db.mu.Unlock()
	m, ok := db.memberships[membershipKey{merchantID: merchantID, userID: userID}]
	return m, ok
}

// counts returns how many users, memberships, audit events and refresh tokens
// were committed.
func (db *invitationDB) counts() (users, memberships, audit, refreshTokens int) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return len(db.users), len(db.memberships), len(db.audit), len(db.refreshTokens)
}

func (db *invitationDB) auditEvents() []domain.AuditEvent {
	db.mu.Lock()
	defer db.mu.Unlock()
	return slices.Clone(db.audit)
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
	return db.inTransaction(ctx, func(snap *invitationSnapshot) error {
		snap.afterInviteRead = db.afterInviteRead
		return fn(ctx, application.InvitationTx{
			Writer:      snap,
			Pending:     snap,
			Revoker:     snap,
			Users:       snap,
			Memberships: snap,
			Raw:         snap,
		})
	})
}

func (db *invitationDB) InInvitationAcceptTx(ctx context.Context, fn func(context.Context, application.InvitationAcceptTx) error) error {
	db.acceptTxOpens.Add(1)
	if db.beforeAcceptTx != nil {
		db.beforeAcceptTx()
	}
	return db.inTransaction(ctx, func(snap *invitationSnapshot) error {
		snap.afterClaim, snap.afterMembershipRead = db.afterClaim, db.afterMembershipRead
		defer func() { db.acceptSteps = slices.Compact(snap.steps) }()
		return fn(ctx, application.InvitationAcceptTx{
			Claimer:       snap,
			Users:         acceptUsers{s: snap},
			Memberships:   acceptMemberships{s: snap},
			Merchants:     acceptMerchants{s: snap},
			RefreshTokens: acceptRefreshTokens{s: snap},
			Raw:           snap,
		})
	})
}

// inTransaction runs fn on a snapshot under the lock, which serializes
// transactions as the row locks do, and swaps the snapshot in only on commit.
func (db *invitationDB) inTransaction(ctx context.Context, fn func(*invitationSnapshot) error) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	snap := db.snapshot()
	db.open = snap
	db.inTx.Store(true)
	err := fn(snap)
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
	db.refreshTokens = append(db.refreshTokens, snap.refreshTokens...)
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
	snap.steps = append(snap.steps, stepAudit)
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
		merchants:   maps.Clone(db.merchants),
	}
}

type invitationSnapshot struct {
	users         map[string]domain.User
	memberships   map[membershipKey]domain.Membership
	invitations   []domain.Invitation
	audit         []domain.AuditEvent
	revokeAs      *domain.Invitation
	merchants     map[uuid.UUID]domain.Merchant
	refreshTokens []domain.RefreshToken

	steps               []string
	afterClaim          func(*invitationSnapshot)
	afterMembershipRead func(*invitationSnapshot)
	afterInviteRead     func(*invitationSnapshot)
}

// inviteReadDone runs afterInviteRead once.
func (s *invitationSnapshot) inviteReadDone() {
	if hook := s.afterInviteRead; hook != nil {
		s.afterInviteRead = nil
		hook(s)
	}
}

// ClaimByTokenHash mirrors the conditional UPDATE: only a pending invitation
// with the hash is claimed, and every other case answers the one sentinel.
func (s *invitationSnapshot) ClaimByTokenHash(_ context.Context, tokenHash string, now time.Time) (domain.Invitation, error) {
	for i, inv := range s.invitations {
		if inv.TokenHash != tokenHash {
			continue
		}
		if err := inv.MarkAccepted(now); err != nil {
			return domain.Invitation{}, domain.ErrInvitationUnavailable
		}
		s.invitations[i] = inv
		s.steps = append(s.steps, stepClaim)
		if s.afterClaim != nil {
			s.afterClaim(s)
		}
		return inv, nil
	}
	return domain.Invitation{}, domain.ErrInvitationUnavailable
}

func (s *invitationSnapshot) GetByEmail(_ context.Context, email string) (domain.User, error) {
	defer s.inviteReadDone()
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
	defer s.inviteReadDone()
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

// acceptUsers is the user store of an accept transaction. It has no password
// write, like the port.
type acceptUsers struct{ s *invitationSnapshot }

// GetByEmailForUpdate is the only user read of the port. The fake serializes
// whole transactions, so it records the step instead of taking a row lock.
func (u acceptUsers) GetByEmailForUpdate(ctx context.Context, email string) (domain.User, error) {
	u.s.steps = append(u.s.steps, stepLockUser)
	return u.s.GetByEmail(ctx, email)
}

func (u acceptUsers) Create(_ context.Context, user domain.User) error {
	key := strings.ToLower(user.Email)
	if _, ok := u.s.users[key]; ok {
		return domain.ErrUserEmailExists
	}
	u.s.users[key] = user
	return nil
}

// MarkEmailVerified refuses any transaction other than the open snapshot and
// keeps the first verification time, as the adapter does.
func (u acceptUsers) MarkEmailVerified(_ context.Context, tx application.Tx, userID uuid.UUID, at time.Time) error {
	if snap, ok := tx.(*invitationSnapshot); !ok || snap != u.s {
		return application.ErrCredentialTxRequired
	}
	for key, user := range u.s.users {
		if user.ID != userID {
			continue
		}
		if user.EmailVerifiedAt == nil {
			verifiedAt := at
			user.EmailVerifiedAt = &verifiedAt
		}
		u.s.users[key] = user
		return nil
	}
	return domain.ErrUserNotFound
}

// acceptMemberships is the membership store of an accept transaction.
type acceptMemberships struct{ s *invitationSnapshot }

func (m acceptMemberships) Get(ctx context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	m.s.steps = append(m.s.steps, stepMembership)
	membership, err := m.s.Get(ctx, merchantID, userID)
	if m.s.afterMembershipRead != nil {
		m.s.afterMembershipRead(m.s)
	}
	return membership, err
}

func (m acceptMemberships) Create(_ context.Context, membership domain.Membership) error {
	key := membershipKey{merchantID: membership.MerchantID, userID: membership.UserID}
	if _, ok := m.s.memberships[key]; ok {
		return domain.ErrMembershipExists
	}
	return m.write(key, membership)
}

func (m acceptMemberships) SaveReactivated(_ context.Context, membership domain.Membership) error {
	key := membershipKey{merchantID: membership.MerchantID, userID: membership.UserID}
	current, ok := m.s.memberships[key]
	if !ok || current.Status != domain.MembershipRemoved {
		return domain.ErrInvalidStatusTransition
	}
	return m.write(key, membership)
}

// write stores membership under the one-active-owner index of the table.
func (m acceptMemberships) write(key membershipKey, membership domain.Membership) error {
	if membership.Role == domain.RoleOwner && membership.Status == domain.MembershipActive {
		for other, stored := range m.s.memberships {
			if other != key && other.merchantID == key.merchantID &&
				stored.Role == domain.RoleOwner && stored.Status == domain.MembershipActive {
				return domain.ErrMerchantOwnerExists
			}
		}
	}
	m.s.memberships[key] = membership
	return nil
}

type acceptMerchants struct{ s *invitationSnapshot }

func (m acceptMerchants) GetByID(_ context.Context, id uuid.UUID) (domain.Merchant, error) {
	merchant, ok := m.s.merchants[id]
	if !ok {
		return domain.Merchant{}, domain.ErrMerchantNotFound
	}
	return merchant, nil
}

type acceptRefreshTokens struct{ s *invitationSnapshot }

func (r acceptRefreshTokens) Create(_ context.Context, t domain.RefreshToken) error {
	r.s.refreshTokens = append(r.s.refreshTokens, t)
	return nil
}

// noTxHasher wraps phcHasher and records whether Hash or Verify was called
// while db.inTx was open or after an accept transaction had opened.
type noTxHasher struct {
	*phcHasher
	db            *invitationDB
	hashInTx      atomic.Int64
	verifyInTx    atomic.Int64
	hashAfterTx   atomic.Int64
	verifyAfterTx atomic.Int64
}

func (h *noTxHasher) Hash(secret string) (string, error) {
	if h.db.inTx.Load() {
		h.hashInTx.Add(1)
	}
	if h.db.acceptTxOpens.Load() > 0 {
		h.hashAfterTx.Add(1)
	}
	return h.phcHasher.Hash(secret)
}

func (h *noTxHasher) Verify(secret, hash string) (bool, error) {
	if h.db.inTx.Load() {
		h.verifyInTx.Add(1)
	}
	if h.db.acceptTxOpens.Load() > 0 {
		h.verifyAfterTx.Add(1)
	}
	return h.phcHasher.Verify(secret, hash)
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
