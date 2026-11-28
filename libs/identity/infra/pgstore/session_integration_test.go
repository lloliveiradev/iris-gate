//go:build integration

package pgstore_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/gracecache"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Session integration tests (phase 08 task 08.6, ADR-0005): the row lock,
// rotation, family revocation and the login/refresh/logout use cases on
// Postgres. Fake values; none is a real credential.
const (
	fixtureSessionPassword    = "fixture-session-password"
	fixtureSessionAccessToken = "fixture-session-access-token-"
	sessionAccessTokenTTL     = 15 * time.Minute
	sessionGraceWindow        = 10 * time.Second
	// lockWait is how long a second locker must stay blocked behind the first.
	lockWait = 200 * time.Millisecond
	// sessionParallelRefreshes is N of the S2 race.
	sessionParallelRefreshes = 8
)

var errRollbackOnPurpose = errors.New("roll back on purpose")

// sha256Hasher is a fast stand-in for Argon2id; the use cases only need
// Hash and Verify to agree.
type sha256Hasher struct{}

func (sha256Hasher) Hash(secret string) (string, error) {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:]), nil
}

func (h sha256Hasher) Verify(secret, hash string) (bool, error) {
	got, _ := h.Hash(secret)
	return got == hash, nil
}

type countingIssuer struct {
	mu sync.Mutex
	n  int
}

func (i *countingIssuer) Issue(application.AccessTokenRequest) (application.IssuedAccessToken, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.n++
	return application.IssuedAccessToken{Token: fixtureSessionAccessToken + strconv.Itoa(i.n), ExpiresIn: sessionAccessTokenTTL}, nil
}

type movableClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *movableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *movableClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// sessionWorld is a verified, active user who is admin of an active merchant,
// with the session use cases wired on the pool.
type sessionWorld struct {
	pool     *pgxpool.Pool
	user     domain.User
	merchant domain.Merchant
	clock    *movableClock
	login    *application.LoginUseCase
	refresh  *application.RefreshSessionUseCase
	logout   *application.LogoutUseCase
	issuer   *countingIssuer
}

func newSessionWorld(ctx context.Context, t *testing.T) *sessionWorld {
	t.Helper()
	pool := newRepositoryPool(ctx, t)
	now := testNow()
	merchant := createMerchant(ctx, t, pool)

	hash, err := sha256Hasher{}.Hash(fixtureSessionPassword)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	user, err := domain.NewUser(uuid.New(), uniqueEmail(), now)
	if err != nil {
		t.Fatalf("NewUser: %v", err)
	}
	user.PasswordHash, user.EmailVerifiedAt = hash, &now
	if err := pgstore.NewUsersRepo(pool).Create(ctx, user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	createMembership(ctx, t, pgstore.NewMembershipsRepo(pool), merchant.ID, user.ID, domain.RoleAdmin)

	w := &sessionWorld{
		pool: pool, user: user, merchant: merchant,
		clock: &movableClock{t: now}, issuer: &countingIssuer{},
	}
	merchants, _ := pgstore.New(pool).Repos()
	w.login, err = application.NewLoginUseCase(application.LoginDeps{
		Users:         pgstore.NewUsersRepo(pool),
		Memberships:   pgstore.NewMembershipsRepo(pool),
		Staff:         pgstore.NewPlatformStaffRepo(pool),
		Merchants:     merchants,
		RefreshTokens: pgstore.NewRefreshTokensRepo(pool),
		Hasher:        sha256Hasher{},
		Issuer:        w.issuer,
		Tokens:        application.RandomOpaqueTokens{},
		IDs:           application.UUIDGen{},
		Clock:         w.clock,
	})
	if err != nil {
		t.Fatalf("NewLoginUseCase: %v", err)
	}
	w.refresh = w.newRefresh(t)
	w.logout = application.NewLogoutUseCase(pgstore.NewRefreshTokensRepo(pool), w.clock)
	return w
}

// newRefresh builds a refresh use case with its own grace cache; a second one
// stands for another API replica.
func (w *sessionWorld) newRefresh(t *testing.T) *application.RefreshSessionUseCase {
	t.Helper()
	uc, err := application.NewRefreshSessionUseCase(application.RefreshSessionDeps{
		Transactor:  pgstore.NewSessionTransactor(w.pool),
		Issuer:      w.issuer,
		Tokens:      application.RandomOpaqueTokens{},
		IDs:         application.UUIDGen{},
		Clock:       w.clock,
		Cache:       gracecache.New(0),
		GraceWindow: sessionGraceWindow,
	})
	if err != nil {
		t.Fatalf("NewRefreshSessionUseCase: %v", err)
	}
	return uc
}

func (w *sessionWorld) signIn(ctx context.Context, t *testing.T) application.SessionTokens {
	t.Helper()
	s, err := w.login.Execute(ctx, application.LoginInput{
		Email: w.user.Email, Password: fixtureSessionPassword, Audience: domain.AudienceDashboard,
	})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	return s
}

// familyRows counts the family's rows and its revoked rows.
func (w *sessionWorld) familyRows(ctx context.Context, t *testing.T, sessionID string) (total, revoked int) {
	t.Helper()
	err := w.pool.QueryRow(ctx,
		`SELECT count(*), count(revoked_at) FROM refresh_tokens WHERE family_id = $1`, sessionID).Scan(&total, &revoked)
	if err != nil {
		t.Fatalf("count family: %v", err)
	}
	return total, revoked
}

func newStoredRefreshToken(ctx context.Context, t *testing.T, pool *pgxpool.Pool, userID, familyID, merchantID uuid.UUID) domain.RefreshToken {
	t.Helper()
	now := testNow()
	rt, err := domain.NewRefreshToken(domain.RefreshTokenParams{
		ID: uuid.New(), UserID: userID, FamilyID: familyID, Audience: domain.AudienceDashboard,
		MerchantID: merchantID, TokenHash: uniqueTokenHash(), AuthTime: now, ExpiresAt: now.Add(refreshTokenTTL),
	}, now)
	if err != nil {
		t.Fatalf("NewRefreshToken: %v", err)
	}
	if err := pgstore.NewRefreshTokensRepo(pool).Create(ctx, rt); err != nil {
		t.Fatalf("create refresh token: %v", err)
	}
	return rt
}

func loadRefreshToken(ctx context.Context, t *testing.T, pool *pgxpool.Pool, hash string) domain.RefreshToken {
	t.Helper()
	rt, err := pgstore.NewRefreshTokensRepo(pool).GetByTokenHash(ctx, hash)
	if err != nil {
		t.Fatalf("GetByTokenHash: %v", err)
	}
	return rt
}

// TestIntegration_RefreshTokens_ForUpdateSerializesTwoLockers checks the
// ADR-0005 row lock: a second locker waits for the first transaction and then
// sees its rotation.
func TestIntegration_RefreshTokens_ForUpdateSerializesTwoLockers(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	user, merchant := createUser(ctx, t, pool), createMerchant(ctx, t, pool)
	current := newStoredRefreshToken(ctx, t, pool, user.ID, uuid.New(), merchant.ID)

	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	locked, err := pgstore.NewRefreshTokensRepo(first).GetByTokenHashForUpdate(ctx, current.TokenHash)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}

	seen := make(chan domain.RefreshToken, 1)
	go func() {
		_ = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			rt, err := pgstore.NewRefreshTokensRepo(tx).GetByTokenHashForUpdate(ctx, current.TokenHash)
			if err != nil {
				t.Errorf("second lock: %v", err)
			}
			seen <- rt
			return nil
		})
	}()

	select {
	case <-seen:
		t.Fatal("second locker read the row while the first held the lock")
	case <-time.After(lockWait):
	}

	now := testNow()
	next, err := locked.Rotate(uuid.New(), uniqueTokenHash(), now.Add(refreshTokenTTL), now)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	repo := pgstore.NewRefreshTokensRepo(first)
	if err := repo.Create(ctx, next); err != nil {
		t.Fatalf("create successor: %v", err)
	}
	if err := repo.MarkRotated(ctx, locked); err != nil {
		t.Fatalf("MarkRotated: %v", err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	got := <-seen
	if got.ReplacedBy == nil || *got.ReplacedBy != next.ID {
		t.Fatalf("second locker saw replaced_by = %v, want %s", got.ReplacedBy, next.ID)
	}
}

func TestIntegration_RefreshTokens_MarkRotatedOnlyOnce(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewRefreshTokensRepo(pool)
	user, merchant := createUser(ctx, t, pool), createMerchant(ctx, t, pool)
	current := newStoredRefreshToken(ctx, t, pool, user.ID, uuid.New(), merchant.ID)

	now := testNow()
	first, err := current.Rotate(uuid.New(), uniqueTokenHash(), now.Add(refreshTokenTTL), now)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if err := repo.Create(ctx, first); err != nil {
		t.Fatalf("create successor: %v", err)
	}
	if err := repo.MarkRotated(ctx, current); err != nil {
		t.Fatalf("MarkRotated: %v", err)
	}
	got := loadRefreshToken(ctx, t, pool, current.TokenHash)
	requireEqual(t, "rotated token", got, current)

	if err := repo.MarkRotated(ctx, current); !errors.Is(err, domain.ErrInvalidStatusTransition) {
		t.Fatalf("second MarkRotated err = %v, want ErrInvalidStatusTransition", err)
	}
}

func TestIntegration_RefreshTokens_RevokeFamilyAndAllByUser(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewRefreshTokensRepo(pool)
	merchant := createMerchant(ctx, t, pool)
	alice, bob := createUser(ctx, t, pool), createUser(ctx, t, pool)
	familyA1, familyA2, familyB := uuid.New(), uuid.New(), uuid.New()
	a1 := []domain.RefreshToken{
		newStoredRefreshToken(ctx, t, pool, alice.ID, familyA1, merchant.ID),
		newStoredRefreshToken(ctx, t, pool, alice.ID, familyA1, merchant.ID),
	}
	a2 := newStoredRefreshToken(ctx, t, pool, alice.ID, familyA2, merchant.ID)
	b := newStoredRefreshToken(ctx, t, pool, bob.ID, familyB, merchant.ID)

	revokedAt := testNow()
	// Another user's id revokes nothing.
	if err := repo.RevokeFamily(ctx, bob.ID, familyA1, revokedAt); err != nil {
		t.Fatalf("RevokeFamily: %v", err)
	}
	if got := loadRefreshToken(ctx, t, pool, a1[0].TokenHash); got.RevokedAt != nil {
		t.Fatal("RevokeFamily revoked a family of another user")
	}

	if err := repo.RevokeFamily(ctx, alice.ID, familyA1, revokedAt); err != nil {
		t.Fatalf("RevokeFamily: %v", err)
	}
	for _, rt := range a1 {
		if got := loadRefreshToken(ctx, t, pool, rt.TokenHash); got.RevokedAt == nil || !got.RevokedAt.Equal(revokedAt) {
			t.Errorf("family token revoked at %v, want %v", got.RevokedAt, revokedAt)
		}
	}
	if got := loadRefreshToken(ctx, t, pool, a2.TokenHash); got.RevokedAt != nil {
		t.Error("RevokeFamily revoked another family of the user")
	}

	later := revokedAt.Add(time.Minute)
	if err := repo.RevokeAllByUser(ctx, alice.ID, later); err != nil {
		t.Fatalf("RevokeAllByUser: %v", err)
	}
	if got := loadRefreshToken(ctx, t, pool, a2.TokenHash); got.RevokedAt == nil || !got.RevokedAt.Equal(later) {
		t.Errorf("RevokeAllByUser left %v", got.RevokedAt)
	}
	if got := loadRefreshToken(ctx, t, pool, a1[0].TokenHash); !got.RevokedAt.Equal(revokedAt) {
		t.Errorf("an already revoked token moved its revoked_at to %v", got.RevokedAt)
	}
	if got := loadRefreshToken(ctx, t, pool, b.TokenHash); got.RevokedAt != nil {
		t.Error("RevokeAllByUser revoked another user's token")
	}
}

// TestIntegration_RefreshTokens_RevocationWaitsForRotation checks the session
// locks: a revocation that starts while a rotation of T1 is open waits for it
// and then revokes the successor T2 too, which a bare READ COMMITTED UPDATE
// would miss.
func TestIntegration_RefreshTokens_RevocationWaitsForRotation(t *testing.T) {
	tests := []struct {
		name   string
		revoke func(ctx context.Context, repo *pgstore.RefreshTokensRepo, rt domain.RefreshToken, at time.Time) error
	}{
		{
			name: "family",
			revoke: func(ctx context.Context, repo *pgstore.RefreshTokensRepo, rt domain.RefreshToken, at time.Time) error {
				return repo.RevokeFamily(ctx, rt.UserID, rt.FamilyID, at)
			},
		},
		{
			name: "user",
			revoke: func(ctx context.Context, repo *pgstore.RefreshTokensRepo, rt domain.RefreshToken, at time.Time) error {
				return repo.RevokeAllByUser(ctx, rt.UserID, at)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := testContext(t)
			pool := newRepositoryPool(ctx, t)
			user, merchant := createUser(ctx, t, pool), createMerchant(ctx, t, pool)
			current := newStoredRefreshToken(ctx, t, pool, user.ID, uuid.New(), merchant.ID)

			rotation, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = rotation.Rollback(ctx) }()
			repo := pgstore.NewRefreshTokensRepo(rotation)
			locked, err := repo.GetByTokenHashForUpdate(ctx, current.TokenHash)
			if err != nil {
				t.Fatalf("lock: %v", err)
			}

			revokedAt := testNow().Add(time.Minute)
			done := make(chan error, 1)
			go func() { done <- tt.revoke(ctx, pgstore.NewRefreshTokensRepo(pool), current, revokedAt) }()
			select {
			case err := <-done:
				t.Fatalf("revocation ran while the rotation held the session (err = %v)", err)
			case <-time.After(lockWait):
			}

			now := testNow()
			next, err := locked.Rotate(uuid.New(), uniqueTokenHash(), now.Add(refreshTokenTTL), now)
			if err != nil {
				t.Fatalf("Rotate: %v", err)
			}
			if err := repo.Create(ctx, next); err != nil {
				t.Fatalf("create successor: %v", err)
			}
			if err := repo.MarkRotated(ctx, locked); err != nil {
				t.Fatalf("MarkRotated: %v", err)
			}
			if err := rotation.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatalf("revoke: %v", err)
			}

			if got := loadRefreshToken(ctx, t, pool, next.TokenHash); got.RevokedAt == nil {
				t.Fatal("the successor committed during the revocation is still alive")
			}
		})
	}
}

func TestIntegration_RefreshTokens_PlatformSessionHasNoMerchant(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewRefreshTokensRepo(pool)
	user, merchant := createUser(ctx, t, pool), createMerchant(ctx, t, pool)
	now := testNow()

	platform, err := domain.NewRefreshToken(domain.RefreshTokenParams{
		ID: uuid.New(), UserID: user.ID, FamilyID: uuid.New(), Audience: domain.AudiencePlatform,
		TokenHash: uniqueTokenHash(), AuthTime: now, ExpiresAt: now.Add(refreshTokenTTL),
	}, now)
	if err != nil {
		t.Fatalf("NewRefreshToken: %v", err)
	}
	if err := repo.Create(ctx, platform); err != nil {
		t.Fatalf("create platform token: %v", err)
	}
	requireEqual(t, "platform token", loadRefreshToken(ctx, t, pool, platform.TokenHash), platform)

	// The CHECK constraint backs the domain rule.
	withMerchant := platform
	withMerchant.ID, withMerchant.TokenHash, withMerchant.MerchantID = uuid.New(), uniqueTokenHash(), merchant.ID
	if err := repo.Create(ctx, withMerchant); err == nil {
		t.Fatal("a platform token with a merchant was stored")
	}
}

func TestIntegration_SessionTransactor_RollsBackOnError(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	user, merchant := createUser(ctx, t, pool), createMerchant(ctx, t, pool)
	now := testNow()
	rt, err := domain.NewRefreshToken(domain.RefreshTokenParams{
		ID: uuid.New(), UserID: user.ID, FamilyID: uuid.New(), Audience: domain.AudienceDashboard,
		MerchantID: merchant.ID, TokenHash: uniqueTokenHash(), AuthTime: now, ExpiresAt: now.Add(refreshTokenTTL),
	}, now)
	if err != nil {
		t.Fatalf("NewRefreshToken: %v", err)
	}

	err = pgstore.NewSessionTransactor(pool).InSessionTx(ctx, func(ctx context.Context, tx application.SessionTx) error {
		if err := tx.RefreshTokens.Create(ctx, rt); err != nil {
			return err
		}
		return errRollbackOnPurpose
	})
	requireErrorIs(t, "InSessionTx", err, errRollbackOnPurpose)
	_, err = pgstore.NewRefreshTokensRepo(pool).GetByTokenHash(ctx, rt.TokenHash)
	requireErrorIs(t, "token after rollback", err, domain.ErrRefreshTokenNotFound)
}

// TestIntegration_Session_S2_ParallelRefreshesConverge runs S2 on Postgres.
func TestIntegration_Session_S2_ParallelRefreshesConverge(t *testing.T) {
	ctx := testContext(t)
	w := newSessionWorld(ctx, t)
	s1 := w.signIn(ctx, t)

	results := make([]application.SessionTokens, sessionParallelRefreshes)
	errs := make([]error, sessionParallelRefreshes)
	var wg sync.WaitGroup
	for i := range sessionParallelRefreshes {
		wg.Go(func() {
			results[i], errs[i] = w.refresh.Execute(ctx, application.RefreshSessionInput{RefreshToken: s1.RefreshToken})
		})
	}
	wg.Wait()

	for i := range results {
		if errs[i] != nil {
			t.Fatalf("refresh %d: %v", i, errs[i])
		}
		if results[i].RefreshToken != results[0].RefreshToken {
			t.Fatalf("refresh %d diverged from refresh 0", i)
		}
	}
	if total, revoked := w.familyRows(ctx, t, s1.SessionID); total != 2 || revoked != 0 {
		t.Fatalf("family has %d rows, %d revoked; want 2 and 0", total, revoked)
	}
}

// TestIntegration_Session_S4_OtherReplicaAnswersConcurrentRefresh runs S4.
func TestIntegration_Session_S4_OtherReplicaAnswersConcurrentRefresh(t *testing.T) {
	ctx := testContext(t)
	w := newSessionWorld(ctx, t)
	s1 := w.signIn(ctx, t)
	if _, err := w.refresh.Execute(ctx, application.RefreshSessionInput{RefreshToken: s1.RefreshToken}); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	_, err := w.newRefresh(t).Execute(ctx, application.RefreshSessionInput{RefreshToken: s1.RefreshToken})
	requireErrorIs(t, "other replica", err, domain.ErrConcurrentRefresh)
	if _, revoked := w.familyRows(ctx, t, s1.SessionID); revoked != 0 {
		t.Fatalf("%d rows revoked by a benign race", revoked)
	}
}

// TestIntegration_Session_S5_ReuseRevokesTheFamily runs S5.
func TestIntegration_Session_S5_ReuseRevokesTheFamily(t *testing.T) {
	ctx := testContext(t)
	w := newSessionWorld(ctx, t)
	s1 := w.signIn(ctx, t)
	if _, err := w.refresh.Execute(ctx, application.RefreshSessionInput{RefreshToken: s1.RefreshToken}); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	w.clock.advance(sessionGraceWindow + time.Second)

	_, err := w.refresh.Execute(ctx, application.RefreshSessionInput{RefreshToken: s1.RefreshToken})
	requireErrorIs(t, "reuse", err, domain.ErrRefreshTokenReused)
	if total, revoked := w.familyRows(ctx, t, s1.SessionID); revoked != total {
		t.Fatalf("%d of %d family rows revoked, want all", revoked, total)
	}
}

// TestIntegration_Session_S6_LogoutRevokesTheFamily runs S6.
func TestIntegration_Session_S6_LogoutRevokesTheFamily(t *testing.T) {
	ctx := testContext(t)
	w := newSessionWorld(ctx, t)
	s1 := w.signIn(ctx, t)

	membership := domain.Membership{MerchantID: w.merchant.ID, UserID: w.user.ID, Role: domain.RoleAdmin, Status: domain.MembershipActive}
	p, err := domain.NewUserPrincipal(membership, w.clock.Now())
	if err != nil {
		t.Fatalf("principal: %v", err)
	}
	if err := w.logout.Execute(ctx, application.LogoutInput{Principal: p.WithSessionID(s1.SessionID)}); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if total, revoked := w.familyRows(ctx, t, s1.SessionID); total != 1 || revoked != 1 {
		t.Fatalf("family has %d rows, %d revoked; want 1 and 1", total, revoked)
	}
	_, err = w.refresh.Execute(ctx, application.RefreshSessionInput{RefreshToken: s1.RefreshToken})
	requireErrorIs(t, "refresh after logout", err, domain.ErrRefreshTokenReused)
}

// TestIntegration_Session_S7_RefreshFailsAtOnce runs S7 on Postgres.
func TestIntegration_Session_S7_RefreshFailsAtOnce(t *testing.T) {
	tests := []struct {
		name   string
		change string
	}{
		{"disabled user", `UPDATE users SET status = 'disabled' WHERE id = $1`},
		{"removed membership", `UPDATE merchant_memberships SET status = 'removed' WHERE user_id = $1`},
		{"suspended merchant", `UPDATE merchants SET status = 'suspended'
			WHERE id IN (SELECT merchant_id FROM merchant_memberships WHERE user_id = $1)`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := testContext(t)
			w := newSessionWorld(ctx, t)
			s1 := w.signIn(ctx, t)
			if _, err := w.pool.Exec(ctx, tt.change, w.user.ID); err != nil {
				t.Fatalf("change: %v", err)
			}

			_, err := w.refresh.Execute(ctx, application.RefreshSessionInput{RefreshToken: s1.RefreshToken})
			requireErrorIs(t, "refresh", err, domain.ErrSessionRevoked)
			if total, revoked := w.familyRows(ctx, t, s1.SessionID); revoked != total {
				t.Fatalf("%d of %d family rows revoked, want all", revoked, total)
			}
		})
	}
}
