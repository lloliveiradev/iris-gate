//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// The bootstrap tests run in a throwaway schema on DATABASE_URL: they need a
// database with no platform_admin, and the shared iris_app database may
// already hold one. They prove the race by outcome (one winner, final rows).

// parallelBootstrapRuns is N of the bootstrap race.
const parallelBootstrapRuns = 8

func newBootstrapAdminUseCase(t *testing.T, pool *pgxpool.Pool, now time.Time) *application.BootstrapAdminUseCase {
	t.Helper()
	uc, err := application.NewBootstrapAdminUseCase(application.BootstrapAdminDeps{
		Tx:     pgstore.NewBootstrapAdminTransactor(pool),
		Tokens: application.RandomOpaqueTokens{},
		IDs:    application.UUIDGen{},
		Clock:  integrationFixedClock{now: now},
	})
	if err != nil {
		t.Fatalf("NewBootstrapAdminUseCase: %v", err)
	}
	return uc
}

func countBootstrapRows(ctx context.Context, t *testing.T, pool *pgxpool.Pool) (users, admins, tokens int) {
	t.Helper()
	err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM users),
		(SELECT count(*) FROM platform_staff WHERE role = $1),
		(SELECT count(*) FROM user_tokens WHERE purpose = $2)`,
		string(domain.PlatformAdmin), string(domain.UserTokenPasswordSetup),
	).Scan(&users, &admins, &tokens)
	if err != nil {
		t.Fatalf("count bootstrap rows: %v", err)
	}
	return users, admins, tokens
}

func TestIntegration_BootstrapAdmin_CreatesOneAdminWithAHashedSetupToken(t *testing.T) {
	ctx := testContext(t)
	pool := newSchemaPool(ctx, t)
	migrateAll(ctx, t, pool)
	now := testNow()
	uc := newBootstrapAdminUseCase(t, pool, now)

	out, err := uc.Execute(ctx, application.BootstrapAdminInput{Email: uniqueEmail()})
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	user := storedUser(ctx, t, pool, out.UserID)
	if user.Status != domain.UserActive || user.PasswordHash != "" || user.EmailVerifiedAt == nil {
		t.Fatalf("user status %s, has password %t, verified %t; want active, none, verified",
			user.Status, user.PasswordHash != "", user.EmailVerifiedAt != nil)
	}
	staff, err := pgstore.NewPlatformStaffRepo(pool).GetByUserID(ctx, out.UserID)
	if err != nil || staff.Role != domain.PlatformAdmin {
		t.Fatalf("staff = %+v, %v; want platform_admin", staff, err)
	}
	hash := application.HashUserToken(out.SetupToken)
	token := storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, hash)
	if token.TokenHash == out.SetupToken || token.UserID != out.UserID || token.UsedAt != nil {
		t.Fatal("stored token must be the unused hash of the printed token")
	}
	if got := token.ExpiresAt.Sub(token.CreatedAt); got != time.Hour {
		t.Fatalf("token lifetime = %s, want 1h", got)
	}

	second := uniqueEmail()
	if _, err := uc.Execute(ctx, application.BootstrapAdminInput{Email: second}); !errors.Is(err, application.ErrPlatformAdminExists) {
		t.Fatalf("second bootstrap err = %v, want ErrPlatformAdminExists", err)
	}
	if _, err := pgstore.NewUsersRepo(pool).GetByEmail(ctx, second); !errors.Is(err, domain.ErrUserNotFound) {
		t.Fatalf("refused bootstrap created a user: %v", err)
	}
	if users, admins, tokens := countBootstrapRows(ctx, t, pool); users != 1 || admins != 1 || tokens != 1 {
		t.Fatalf("rows = %d users, %d admins, %d setup tokens; want one each", users, admins, tokens)
	}

	// The printed token is spendable once as password_setup, which is what
	// the password-reset confirm use case claims.
	if _, err := claimToken(ctx, t, pool, domain.UserTokenPasswordSetup, hash, now); err != nil {
		t.Fatalf("claim setup token: %v", err)
	}
}

func TestIntegration_BootstrapAdmin_ConcurrentRunsCreateExactlyOneAdmin(t *testing.T) {
	ctx := testContext(t)
	pool := newSchemaPool(ctx, t)
	migrateAll(ctx, t, pool)
	uc := newBootstrapAdminUseCase(t, pool, testNow())

	var wg sync.WaitGroup
	errs := make([]error, parallelBootstrapRuns)
	for i := range parallelBootstrapRuns {
		wg.Go(func() {
			_, errs[i] = uc.Execute(ctx, application.BootstrapAdminInput{Email: uniqueEmail()})
		})
	}
	wg.Wait()

	winners := 0
	for _, err := range errs {
		switch {
		case err == nil:
			winners++
		case !errors.Is(err, application.ErrPlatformAdminExists):
			t.Fatalf("loser err = %v, want ErrPlatformAdminExists", err)
		}
	}
	users, admins, tokens := countBootstrapRows(ctx, t, pool)
	if winners != 1 || users != 1 || admins != 1 || tokens != 1 {
		t.Fatalf("winners = %d, rows = %d users, %d admins, %d setup tokens; want exactly one",
			winners, users, admins, tokens)
	}
}
