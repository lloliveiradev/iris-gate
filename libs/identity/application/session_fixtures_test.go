package application_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Fake values of the session tests (login, refresh, logout). None is a real
// credential.
const (
	fixtureLoginEmail         = "member@example.com"
	fixtureStaffEmail         = "staff@example.com"
	fixtureUnknownEmail       = "nobody@example.com"
	fixtureRefreshTokenPrefix = "fixture-refresh-token-"
	fixtureAccessTokenPrefix  = "fixture-access-token-"
	fixtureUnknownToken       = "fixture-refresh-token-unknown"
	fixtureRefreshTTL         = 7 * 24 * time.Hour
	fixtureGraceWindow        = 10 * time.Second
	// parallelRefreshes is N of the S2/S3 race.
	parallelRefreshes = 16
)

var (
	sessionNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	// fakeOtherMerchantID is a second active merchant of the dashboard user.
	fakeOtherMerchantID     = uuid.MustParse("00000000-0000-4000-8000-0000000000c1")
	fakePendingMerchantID   = uuid.MustParse("00000000-0000-4000-8000-0000000000c2")
	fakeSuspendedMerchantID = uuid.MustParse("00000000-0000-4000-8000-0000000000c3")
	errStoreBroken          = errors.New("store unavailable")
)

// ---------- Session store: refresh tokens plus the readers a refresh needs ----------

// fakeSessionStore is an in-memory database. One mutex serializes every
// transaction, which is what SELECT ... FOR UPDATE does for two refreshes of
// the same token. A transaction works on a copy of the rows and swaps it in
// only on commit, so a failed transaction writes nothing.
type fakeSessionStore struct {
	mu           sync.Mutex
	rows         map[uuid.UUID]domain.RefreshToken
	users        map[uuid.UUID]domain.User
	memberships  map[membershipKey]domain.Membership
	staff        map[uuid.UUID]domain.PlatformStaff
	merchants    map[uuid.UUID]domain.Merchant
	transactions int
	// inTx runs inside every transaction, with the lock held; the race tests
	// use it to keep the first rotation open while the others arrive.
	inTx func()
	// failRead makes the token read of a transaction fail.
	failRead error
}

func newFakeSessionStore() *fakeSessionStore {
	return &fakeSessionStore{
		rows:        make(map[uuid.UUID]domain.RefreshToken),
		users:       make(map[uuid.UUID]domain.User),
		memberships: make(map[membershipKey]domain.Membership),
		staff:       make(map[uuid.UUID]domain.PlatformStaff),
		merchants:   make(map[uuid.UUID]domain.Merchant),
	}
}

func (s *fakeSessionStore) InSessionTx(ctx context.Context, fn func(context.Context, application.SessionTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.transactions++
	if s.inTx != nil {
		s.inTx()
	}
	// A canceled context aborts the transaction, as it does in pgx.
	if err := ctx.Err(); err != nil {
		return err
	}
	work := &fakeTxTokens{rows: maps.Clone(s.rows), failRead: s.failRead}
	err := fn(ctx, application.SessionTx{
		RefreshTokens: work,
		Users:         sessionUsers{s: s},
		Memberships:   sessionMemberships{s: s},
		Staff:         sessionStaff{s: s},
		Merchants:     sessionMerchants{s: s},
	})
	if err != nil {
		return err
	}
	s.rows = work.rows
	return nil
}

// Create is the login path, outside a session transaction.
func (s *fakeSessionStore) Create(_ context.Context, t domain.RefreshToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return (&fakeTxTokens{rows: s.rows}).create(t)
}

func (s *fakeSessionStore) RevokeFamily(_ context.Context, userID, familyID uuid.UUID, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	revokeWhere(s.rows, at, func(t domain.RefreshToken) bool { return t.UserID == userID && t.FamilyID == familyID })
	return nil
}

func (s *fakeSessionStore) RevokeAllByUser(_ context.Context, userID uuid.UUID, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	revokeWhere(s.rows, at, func(t domain.RefreshToken) bool { return t.UserID == userID })
	return nil
}

// family returns a copy of the family's rows.
func (s *fakeSessionStore) family(familyID uuid.UUID) []domain.RefreshToken {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.RefreshToken
	for _, t := range s.rows {
		if t.FamilyID == familyID {
			out = append(out, t)
		}
	}
	return out
}

func (s *fakeSessionStore) byHash(hash string) (domain.RefreshToken, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.rows {
		if t.TokenHash == hash {
			return t, true
		}
	}
	return domain.RefreshToken{}, false
}

func (s *fakeSessionStore) transactionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transactions
}

func (s *fakeSessionStore) rowCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rows)
}

func revokeWhere(rows map[uuid.UUID]domain.RefreshToken, at time.Time, match func(domain.RefreshToken) bool) {
	for id, t := range rows {
		if t.RevokedAt == nil && match(t) {
			revokedAt := at
			t.RevokedAt = &revokedAt
			rows[id] = t
		}
	}
}

// fakeTxTokens is the refresh-token store of one transaction.
type fakeTxTokens struct {
	rows     map[uuid.UUID]domain.RefreshToken
	failRead error
}

func (s *fakeTxTokens) Create(_ context.Context, t domain.RefreshToken) error { return s.create(t) }

func (s *fakeTxTokens) create(t domain.RefreshToken) error {
	for _, existing := range s.rows {
		if existing.TokenHash == t.TokenHash {
			return fmt.Errorf("duplicate token hash")
		}
	}
	s.rows[t.ID] = t
	return nil
}

func (s *fakeTxTokens) GetByTokenHashForUpdate(_ context.Context, hash string) (domain.RefreshToken, error) {
	if s.failRead != nil {
		return domain.RefreshToken{}, s.failRead
	}
	for _, t := range s.rows {
		if t.TokenHash == hash {
			return t, nil
		}
	}
	return domain.RefreshToken{}, domain.ErrRefreshTokenNotFound
}

func (s *fakeTxTokens) GetLiveByFamilyForUpdate(_ context.Context, userID, familyID uuid.UUID) (domain.RefreshToken, error) {
	if s.failRead != nil {
		return domain.RefreshToken{}, s.failRead
	}
	for _, t := range s.rows {
		if t.UserID == userID && t.FamilyID == familyID && t.ReplacedBy == nil && t.RevokedAt == nil {
			return t, nil
		}
	}
	return domain.RefreshToken{}, domain.ErrRefreshTokenNotFound
}

func (s *fakeTxTokens) MarkRotated(_ context.Context, t domain.RefreshToken) error {
	stored, ok := s.rows[t.ID]
	if !ok || stored.ReplacedBy != nil || stored.RevokedAt != nil {
		return domain.ErrInvalidStatusTransition
	}
	stored.ReplacedBy, stored.RotatedAt = t.ReplacedBy, t.RotatedAt
	s.rows[t.ID] = stored
	return nil
}

func (s *fakeTxTokens) RevokeFamily(_ context.Context, userID, familyID uuid.UUID, at time.Time) error {
	revokeWhere(s.rows, at, func(t domain.RefreshToken) bool { return t.UserID == userID && t.FamilyID == familyID })
	return nil
}

// The readers implement the full repository ports for login by embedding
// them; only the methods the session use cases call are defined.

type sessionUsers struct {
	application.UserRepo
	s *fakeSessionStore
}

func (r sessionUsers) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	u, ok := r.s.users[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

// GetByEmail matches case-insensitively, as the CITEXT column does.
func (r sessionUsers) GetByEmail(_ context.Context, email string) (domain.User, error) {
	for _, u := range r.s.users {
		if strings.EqualFold(u.Email, email) {
			return u, nil
		}
	}
	return domain.User{}, domain.ErrUserNotFound
}

type sessionMemberships struct {
	application.MembershipRepo
	s *fakeSessionStore
}

func (r sessionMemberships) Get(_ context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	m, ok := r.s.memberships[membershipKey{merchantID, userID}]
	if !ok {
		return domain.Membership{}, domain.ErrMembershipNotFound
	}
	return m, nil
}

// ListActiveByUser returns the active memberships oldest first.
func (r sessionMemberships) ListActiveByUser(_ context.Context, userID uuid.UUID) ([]domain.Membership, error) {
	var out []domain.Membership
	for _, m := range r.s.memberships {
		if m.UserID == userID && m.Status == domain.MembershipActive {
			out = append(out, m)
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].CreatedAt.Before(out[j-1].CreatedAt); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

type sessionStaff struct {
	application.PlatformStaffRepo
	s *fakeSessionStore
}

func (r sessionStaff) GetByUserID(_ context.Context, userID uuid.UUID) (domain.PlatformStaff, error) {
	st, ok := r.s.staff[userID]
	if !ok {
		return domain.PlatformStaff{}, domain.ErrPlatformStaffNotFound
	}
	return st, nil
}

type sessionMerchants struct {
	application.MerchantRepo
	s *fakeSessionStore
}

func (r sessionMerchants) GetByID(_ context.Context, id uuid.UUID) (domain.Merchant, error) {
	m, ok := r.s.merchants[id]
	if !ok {
		return domain.Merchant{}, domain.ErrMerchantNotFound
	}
	return m, nil
}

// ---------- Collaborators ----------

// countingHasher is fakeHasher that counts verifications: login timing parity
// is one verification on every path.
type countingHasher struct {
	fakeHasher
	verifies atomic.Int64
}

func (h *countingHasher) Verify(secret, hash string) (bool, error) {
	h.verifies.Add(1)
	return h.fakeHasher.Verify(secret, hash)
}

// sessionIssuer signs numbered fake access tokens and keeps every request.
type sessionIssuer struct {
	mu       sync.Mutex
	requests []application.AccessTokenRequest
	err      error
}

func (i *sessionIssuer) Issue(req application.AccessTokenRequest) (application.IssuedAccessToken, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.err != nil {
		return application.IssuedAccessToken{}, i.err
	}
	i.requests = append(i.requests, req)
	return application.IssuedAccessToken{
		Token:     fixtureAccessTokenPrefix + strconv.Itoa(len(i.requests)),
		ExpiresIn: fakeAccessTokenTTL,
	}, nil
}

func (i *sessionIssuer) issued() []application.AccessTokenRequest {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]application.AccessTokenRequest(nil), i.requests...)
}

// seqOpaqueTokens numbers the refresh tokens it hands out.
type seqOpaqueTokens struct{ n atomic.Int64 }

func (g *seqOpaqueTokens) NewOpaqueToken() (string, error) {
	return fixtureRefreshTokenPrefix + strconv.FormatInt(g.n.Add(1), 10), nil
}

// stepClock is a clock the test moves forward.
type stepClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fakeGraceCache is a map with expiry, enough for the use-case tests; the
// bounded production cache has its own tests in infra/gracecache.
type fakeGraceCache struct {
	mu      sync.Mutex
	entries map[uuid.UUID]graceEntry
}

type graceEntry struct {
	session   application.SessionTokens
	expiresAt time.Time
}

func newFakeGraceCache() *fakeGraceCache {
	return &fakeGraceCache{entries: make(map[uuid.UUID]graceEntry)}
}

func (c *fakeGraceCache) Put(id uuid.UUID, s application.SessionTokens, expiresAt, _ time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[id] = graceEntry{session: s, expiresAt: expiresAt}
}

func (c *fakeGraceCache) Get(id uuid.UUID, now time.Time) (application.SessionTokens, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[id]
	if !ok || now.After(e.expiresAt) {
		return application.SessionTokens{}, false
	}
	return e.session, true
}

func (c *fakeGraceCache) Evict(id uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, id)
}

func (c *fakeGraceCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// syncBuffer is a log sink safe for concurrent writers.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// ---------- Rig ----------

// sessionRig wires login, refresh and logout on one store. It knows:
//   - fakeUserID (fixtureLoginEmail): active, verified, admin of
//     fakeMerchantID (oldest), owner of fakeOtherMerchantID, member of the
//     pending and the suspended merchants;
//   - fakeStaffID (fixtureStaffEmail): active, verified, platform admin.
//
// Both have fakePassword.
type sessionRig struct {
	t       *testing.T
	store   *fakeSessionStore
	hasher  *countingHasher
	issuer  *sessionIssuer
	tokens  *seqOpaqueTokens
	ids     *seqIDs
	clock   *stepClock
	cache   *fakeGraceCache
	logs    *syncBuffer
	login   *application.LoginUseCase
	refresh *application.RefreshSessionUseCase
	logout  *application.LogoutUseCase
}

func newSessionRig(t *testing.T) *sessionRig {
	t.Helper()
	r := &sessionRig{
		t:      t,
		store:  newFakeSessionStore(),
		hasher: &countingHasher{},
		issuer: &sessionIssuer{},
		tokens: &seqOpaqueTokens{},
		ids:    &seqIDs{},
		clock:  &stepClock{t: sessionNow},
		cache:  newFakeGraceCache(),
		logs:   &syncBuffer{},
	}
	r.seed()

	login, err := application.NewLoginUseCase(application.LoginDeps{
		Users:           sessionUsers{s: r.store},
		Memberships:     sessionMemberships{s: r.store},
		Staff:           sessionStaff{s: r.store},
		Merchants:       sessionMerchants{s: r.store},
		RefreshTokens:   r.store,
		Hasher:          r.hasher,
		Issuer:          r.issuer,
		Tokens:          r.tokens,
		IDs:             r.ids,
		Clock:           r.clock,
		RefreshTokenTTL: fixtureRefreshTTL,
	})
	if err != nil {
		t.Fatalf("NewLoginUseCase: %v", err)
	}
	r.login = login
	r.refresh = r.newRefresh(r.cache)
	r.logout = application.NewLogoutUseCase(r.store, r.clock)
	r.hasher.verifies.Store(0)
	return r
}

// newRefresh builds a refresh use case on the rig's store with its own cache:
// a second one stands for another API replica.
func (r *sessionRig) newRefresh(cache application.RefreshGraceCache) *application.RefreshSessionUseCase {
	r.t.Helper()
	uc, err := application.NewRefreshSessionUseCase(application.RefreshSessionDeps{
		Transactor:      r.store,
		Issuer:          r.issuer,
		Tokens:          r.tokens,
		IDs:             r.ids,
		Clock:           r.clock,
		Cache:           cache,
		Logger:          slog.New(slog.NewJSONHandler(r.logs, nil)),
		RefreshTokenTTL: fixtureRefreshTTL,
		GraceWindow:     fixtureGraceWindow,
	})
	if err != nil {
		r.t.Fatalf("NewRefreshSessionUseCase: %v", err)
	}
	return uc
}

func (r *sessionRig) seed() {
	hash, err := fakeHasher{}.Hash(fakePassword)
	if err != nil {
		r.t.Fatalf("hash: %v", err)
	}
	verified := sessionNow.Add(-24 * time.Hour)
	r.store.users[fakeUserID] = domain.User{
		ID: fakeUserID, Email: fixtureLoginEmail, PasswordHash: hash,
		Status: domain.UserActive, EmailVerifiedAt: &verified,
	}
	r.store.users[fakeStaffID] = domain.User{
		ID: fakeStaffID, Email: fixtureStaffEmail, PasswordHash: hash,
		Status: domain.UserActive, EmailVerifiedAt: &verified,
	}
	r.store.staff[fakeStaffID] = domain.PlatformStaff{UserID: fakeStaffID, Role: domain.PlatformAdmin}

	merchants := []struct {
		id     uuid.UUID
		status domain.MerchantStatus
		role   domain.Role
	}{
		{fakeSuspendedMerchantID, domain.MerchantSuspended, domain.RoleOwner},
		{fakeMerchantID, domain.MerchantActive, domain.RoleAdmin},
		{fakeOtherMerchantID, domain.MerchantActive, domain.RoleOwner},
		{fakePendingMerchantID, domain.MerchantPending, domain.RoleOwner},
	}
	for i, m := range merchants {
		r.store.merchants[m.id] = domain.Merchant{ID: m.id, Status: m.status}
		r.store.memberships[membershipKey{m.id, fakeUserID}] = domain.Membership{
			MerchantID: m.id, UserID: fakeUserID, Role: m.role, Status: domain.MembershipActive,
			CreatedAt: sessionNow.Add(time.Duration(i-len(merchants)) * time.Hour),
		}
	}
}

// signIn logs the dashboard user in to fakeMerchantID.
func (r *sessionRig) signIn() application.SessionTokens {
	r.t.Helper()
	s, err := r.login.Execute(context.Background(), application.LoginInput{
		Email: fixtureLoginEmail, Password: fakePassword, Audience: domain.AudienceDashboard, MerchantID: fakeMerchantID,
	})
	if err != nil {
		r.t.Fatalf("login: %v", err)
	}
	return s
}

func (r *sessionRig) refreshWith(token string) (application.SessionTokens, error) {
	return r.refresh.Execute(context.Background(), application.RefreshSessionInput{RefreshToken: token})
}

// requireFamilyIntact fails when any row of the family was revoked.
func (r *sessionRig) requireFamilyIntact(s application.SessionTokens) {
	r.t.Helper()
	for _, t := range r.store.family(uuid.MustParse(s.SessionID)) {
		if t.RevokedAt != nil {
			r.t.Fatalf("token %s of the family was revoked", t.ID)
		}
	}
}

// requireFamilyRevoked fails unless every row of the family was revoked.
func (r *sessionRig) requireFamilyRevoked(s application.SessionTokens) {
	r.t.Helper()
	rows := r.store.family(uuid.MustParse(s.SessionID))
	if len(rows) == 0 {
		r.t.Fatal("family has no rows")
	}
	for _, t := range rows {
		if t.RevokedAt == nil {
			r.t.Fatalf("token %s of the family is not revoked", t.ID)
		}
	}
}
