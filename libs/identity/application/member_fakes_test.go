package application_test

import (
	"context"
	"errors"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Fake values of the member use-case tests (list, change role, remove,
// transfer ownership, switch merchant). None is a real credential.
const (
	fixtureMemberRequestID = "req-member-fixture"
	fixtureOwnerName       = "Fixture Owner"
	fixtureOwnerEmail      = "owner@example.com"
	fixtureAdminName       = "Fixture Admin"
	fixtureAdminEmail      = "admin@example.com"
	fixtureViewerName      = "Fixture Viewer"
	fixtureViewerEmail     = "viewer@example.com"
)

var (
	memberNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	// memberAuthTime is the caller's auth_time, a few minutes before memberNow.
	memberAuthTime = memberNow.Add(-3 * time.Minute)
	// memberCreatedAt is when every seeded membership was created.
	memberCreatedAt = memberNow.Add(-time.Hour)

	// The members of fakeMerchantID: an owner, an admin, a viewer and a
	// removed member. fakeOutsiderID belongs to fakeOtherMerchantID only.
	fakeOwnerID         = uuid.MustParse("00000000-0000-4000-8000-0000000000d1")
	fakeAdminID         = uuid.MustParse("00000000-0000-4000-8000-0000000000d2")
	fakeViewerID        = uuid.MustParse("00000000-0000-4000-8000-0000000000d3")
	fakeRemovedMemberID = uuid.MustParse("00000000-0000-4000-8000-0000000000d4")
	fakeOutsiderID      = uuid.MustParse("00000000-0000-4000-8000-0000000000d5")
	// fakeRemovedMerchantID is a merchant whose membership of the dashboard
	// user was removed (switch-merchant tests).
	fakeRemovedMerchantID = uuid.MustParse("00000000-0000-4000-8000-0000000000d6")

	errAuditDown = errors.New("audit log unavailable")
)

// memberStore is an in-memory merchant_memberships table and audit log. One
// mutex serializes InMembershipTx, as the merchant's row locks do. A
// transaction works on a copy of the merchant's rows and swaps it in only on
// commit, so a failed callback, a refused change or a failed audit append
// writes nothing. Append accepts only the transaction that is open.
type memberStore struct {
	mu        sync.Mutex
	rows      map[membershipKey]domain.Membership
	audit     []domain.AuditEvent
	open      *lockedMembers
	failAudit error
	commits   int
	// users backs MembershipTx.User; userReads counts those reads, which
	// only ever happen inside a transaction.
	users     fakeUsers
	userReads int
}

func newMemberStore(rows ...domain.Membership) *memberStore {
	s := &memberStore{rows: make(map[membershipKey]domain.Membership, len(rows))}
	for _, m := range rows {
		s.rows[membershipKey{merchantID: m.MerchantID, userID: m.UserID}] = m
	}
	return s
}

// seededMemberStore holds the four members of fakeMerchantID and the outsider
// of fakeOtherMerchantID, and their users.
func seededMemberStore() *memberStore {
	s := newMemberStore(
		memberRow(fakeMerchantID, fakeOwnerID, domain.RoleOwner, domain.MembershipActive),
		memberRow(fakeMerchantID, fakeAdminID, domain.RoleAdmin, domain.MembershipActive),
		memberRow(fakeMerchantID, fakeViewerID, domain.RoleViewer, domain.MembershipActive),
		memberRow(fakeMerchantID, fakeRemovedMemberID, domain.RoleDeveloper, domain.MembershipRemoved),
		memberRow(fakeOtherMerchantID, fakeOutsiderID, domain.RoleOwner, domain.MembershipActive),
	)
	s.users = memberUsers()
	return s
}

func memberRow(merchantID, userID uuid.UUID, role domain.Role, status domain.MembershipStatus) domain.Membership {
	return domain.Membership{MerchantID: merchantID, UserID: userID, Role: role, Status: status, CreatedAt: memberCreatedAt}
}

func (s *memberStore) InMembershipTx(ctx context.Context, merchantID uuid.UUID, fn func(context.Context, application.MembershipTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	tx := &lockedMembers{parent: s}
	for key, m := range s.rows {
		if key.merchantID == merchantID {
			tx.rows = append(tx.rows, m)
		}
	}
	s.open = tx
	err := fn(ctx, tx)
	s.open = nil
	if err != nil {
		return err
	}
	for _, m := range tx.rows {
		s.rows[membershipKey{merchantID: m.MerchantID, userID: m.UserID}] = m
	}
	s.audit = append(s.audit, tx.audit...)
	s.commits++
	return nil
}

func (s *memberStore) Append(_ context.Context, raw application.Tx, event domain.AuditEvent) (domain.AuditEvent, error) {
	tx, ok := raw.(*lockedMembers)
	if !ok || tx != s.open {
		return domain.AuditEvent{}, application.ErrAuditTxRequired
	}
	if s.failAudit != nil {
		return domain.AuditEvent{}, s.failAudit
	}
	tx.audit = append(tx.audit, event)
	return event, nil
}

// ListByMerchant satisfies application.AuditLog. Member tests read the events
// a transaction committed instead.
func (s *memberStore) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, errors.New("audit list is not used here")
}

func (s *memberStore) snapshot() (map[membershipKey]domain.Membership, []domain.AuditEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.rows), append([]domain.AuditEvent(nil), s.audit...)
}

func (s *memberStore) row(merchantID, userID uuid.UUID) domain.Membership {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[membershipKey{merchantID: merchantID, userID: userID}]
}

// requireUnchanged fails when the rows or the audit log differ from before.
func (s *memberStore) requireUnchanged(t *testing.T, rowsBefore map[membershipKey]domain.Membership, auditBefore []domain.AuditEvent) {
	t.Helper()
	rows, audit := s.snapshot()
	if !maps.Equal(rows, rowsBefore) {
		t.Errorf("memberships changed:\n got %v\nwant %v", rows, rowsBefore)
	}
	if len(audit) != len(auditBefore) {
		t.Errorf("audit events = %d, want %d", len(audit), len(auditBefore))
	}
}

// requireRefused runs a member change that must fail with want and leave the
// rows and the audit log as they were.
func (s *memberStore) requireRefused(t *testing.T, want error, run func() error) {
	t.Helper()
	rowsBefore, auditBefore := s.snapshot()
	if err := run(); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	s.requireUnchanged(t, rowsBefore, auditBefore)
}

// setRow overwrites one stored membership, as another transaction would have.
func (s *memberStore) setRow(m domain.Membership) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[membershipKey{merchantID: m.MerchantID, userID: m.UserID}] = m
}

// lockedMembers is one merchant's rows inside an open memberStore transaction.
type lockedMembers struct {
	parent *memberStore
	rows   []domain.Membership
	audit  []domain.AuditEvent
}

// User reads the store's users. It answers only the open transaction, whose
// callback holds the store lock, as the transaction's connection would.
func (t *lockedMembers) User(ctx context.Context, userID uuid.UUID) (domain.User, error) {
	if t.parent.open != t {
		return domain.User{}, errors.New("user read outside the open membership transaction")
	}
	t.parent.userReads++
	return t.parent.users.GetByID(ctx, userID)
}

func (t *lockedMembers) Membership(userID uuid.UUID) (domain.Membership, error) {
	_, m, err := t.find(userID)
	return m, err
}

func (t *lockedMembers) ChangeRole(_ context.Context, userID uuid.UUID, role domain.Role, now time.Time) (domain.Membership, error) {
	return t.apply(userID, func(m *domain.Membership) error { return m.ChangeRole(role, now) })
}

func (t *lockedMembers) Remove(_ context.Context, userID uuid.UUID, now time.Time) (domain.Membership, error) {
	return t.apply(userID, func(m *domain.Membership) error { return m.Remove(now) })
}

func (t *lockedMembers) Reactivate(_ context.Context, userID uuid.UUID, role domain.Role, now time.Time) (domain.Membership, error) {
	return t.apply(userID, func(m *domain.Membership) error { return m.Reactivate(role, now) })
}

func (t *lockedMembers) TransferOwnership(_ context.Context, expectedOwner, userID uuid.UUID, now time.Time) (domain.Membership, domain.Membership, error) {
	demoted, promoted, err := domain.TransferOwnership(t.rows, expectedOwner, userID, now)
	if err != nil {
		return domain.Membership{}, domain.Membership{}, err
	}
	t.store(demoted)
	t.store(promoted)
	return demoted, promoted, nil
}

func (t *lockedMembers) Raw() application.Tx { return t }

func (t *lockedMembers) apply(userID uuid.UUID, fn func(*domain.Membership) error) (domain.Membership, error) {
	i, m, err := t.find(userID)
	if err != nil {
		return domain.Membership{}, err
	}
	if err := fn(&m); err != nil {
		return domain.Membership{}, err
	}
	t.rows[i] = m
	return m, nil
}

func (t *lockedMembers) find(userID uuid.UUID) (int, domain.Membership, error) {
	for i, m := range t.rows {
		if m.UserID == userID {
			return i, m, nil
		}
	}
	return 0, domain.Membership{}, domain.ErrMembershipNotFound
}

func (t *lockedMembers) store(m domain.Membership) {
	for i := range t.rows {
		if t.rows[i].UserID == m.UserID {
			t.rows[i] = m
		}
	}
}

// memberUsers knows the users behind the seeded memberships.
func memberUsers() fakeUsers {
	return fakeUsers{byID: map[uuid.UUID]domain.User{
		fakeOwnerID:         {ID: fakeOwnerID, Name: fixtureOwnerName, Email: fixtureOwnerEmail, Status: domain.UserActive},
		fakeAdminID:         {ID: fakeAdminID, Name: fixtureAdminName, Email: fixtureAdminEmail, Status: domain.UserActive},
		fakeViewerID:        {ID: fakeViewerID, Name: fixtureViewerName, Email: fixtureViewerEmail, Status: domain.UserActive},
		fakeRemovedMemberID: {ID: fakeRemovedMemberID, Email: fixtureRemovedMemberEmail, Status: domain.UserActive},
		fakeOutsiderID:      {ID: fakeOutsiderID, Email: fixtureLoginEmail, Status: domain.UserActive},
	}}
}

// memberPrincipal is a dashboard user of merchantID with the role the access
// token was issued with. The tests then change the stored row to show that
// the use cases read the role from the database.
func memberPrincipal(t *testing.T, merchantID, userID uuid.UUID, role domain.Role) domain.Principal {
	t.Helper()
	p, err := domain.NewUserPrincipal(memberRow(merchantID, userID, role, domain.MembershipActive), memberAuthTime)
	if err != nil {
		t.Fatalf("principal: %v", err)
	}
	return p.WithSessionID(fakeSessionID).WithRequestID(fixtureMemberRequestID)
}

// asMember builds a principal of fakeMerchantID for a table case.
func asMember(userID uuid.UUID, role domain.Role) func(*testing.T) domain.Principal {
	return func(t *testing.T) domain.Principal { return memberPrincipal(t, fakeMerchantID, userID, role) }
}

// requireOneEvent checks the single event a transaction committed.
func requireOneEvent(t *testing.T, events []domain.AuditEvent, action, entityType, entityID string, actorID uuid.UUID) domain.AuditEvent {
	t.Helper()
	if len(events) != 1 {
		t.Fatalf("audit events = %d, want 1", len(events))
	}
	e := events[0]
	if e.Action != action || e.EntityType != entityType || e.EntityID != entityID {
		t.Errorf("event = %s %s %s, want %s %s %s", e.Action, e.EntityType, e.EntityID, action, entityType, entityID)
	}
	if e.MerchantID == nil || *e.MerchantID != fakeMerchantID {
		t.Errorf("event merchant = %v, want %s", e.MerchantID, fakeMerchantID)
	}
	if e.Actor.ID != actorID.String() || e.Actor.RequestID != fixtureMemberRequestID {
		t.Errorf("event actor = %+v, want user %s with request %s", e.Actor, actorID, fixtureMemberRequestID)
	}
	if !e.OccurredAt.Equal(memberNow) {
		t.Errorf("event occurred_at = %v, want %v", e.OccurredAt, memberNow)
	}
	return e
}

var (
	_ application.MembershipTransactor = (*memberStore)(nil)
	_ application.AuditLog             = (*memberStore)(nil)
	_ application.MembershipTx         = (*lockedMembers)(nil)
)
