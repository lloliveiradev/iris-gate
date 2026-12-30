//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Tests of the write behind PATCH /v1/me (phase 09 task 09.4). They share the
// helpers and the database setup of repositories_integration_test.go.

const (
	fixtureRenamedUserName = "Renamed Fixture"
	concurrentNameRounds   = 20
)

// interleavedUserNames runs between after the use case loaded the user and
// before it writes the name, the window in which a whole-row update would
// restore old values.
type interleavedUserNames struct {
	*pgstore.UsersRepo
	between func()
}

func (s interleavedUserNames) GetByID(ctx context.Context, id uuid.UUID) (domain.User, error) {
	user, err := s.UsersRepo.GetByID(ctx, id)
	s.between()
	return user, err
}

func newIntegrationChangePasswordUC(t *testing.T, pool *pgxpool.Pool, now time.Time) *application.ChangePasswordUseCase {
	t.Helper()
	uc, err := application.NewChangePasswordUseCase(application.ChangePasswordDeps{
		Users:      pgstore.NewUsersRepo(pool),
		Transactor: pgstore.NewCredentialTransactor(pool),
		Hasher:     integrationPHCHasher{},
		Clock:      integrationFixedClock{now: now},
	})
	if err != nil {
		t.Fatalf("NewChangePasswordUseCase: %v", err)
	}
	return uc
}

// NAM1: only the caller's name changes.
func TestIntegration_ChangeMyName_NAM1_PersistsOnlyTheName(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	user, other := createUser(ctx, t, pool), createUser(ctx, t, pool)
	seedIntegrationPassword(ctx, t, pool, user.ID, fixtureIntegrationCurrentPassword, testNow())
	want := storedUser(ctx, t, pool, user.ID)
	want.Name = fixtureRenamedUserName

	got, err := application.NewChangeMyNameUseCase(pgstore.NewUsersRepo(pool)).Execute(ctx, application.ChangeMyNameInput{
		UserID: user.ID, Name: fixtureRenamedUserName,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	requireEqual(t, "returned user", got, want)
	requireEqual(t, "stored user", storedUser(ctx, t, pool, user.ID), want)
	requireEqual(t, "other user", storedUser(ctx, t, pool, other.ID), other)
}

// NAM4: a password change and an email verification that commit after the name
// change loaded the user are not overwritten by its write.
func TestIntegration_ChangeMyName_NAM4_KeepsAPasswordChangeInBetween(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	user := createUser(ctx, t, pool)
	now := testNow()
	seedIntegrationPassword(ctx, t, pool, user.ID, fixtureIntegrationCurrentPassword, now.Add(-time.Hour))

	changePassword := newIntegrationChangePasswordUC(t, pool, now)
	names := interleavedUserNames{UsersRepo: pgstore.NewUsersRepo(pool), between: func() {
		if err := changePassword.Execute(ctx, application.ChangePasswordInput{
			UserID: user.ID, CurrentPassword: fixtureIntegrationCurrentPassword, NewPassword: fixtureIntegrationNewPassword,
		}); err != nil {
			t.Errorf("change password: %v", err)
		}
		if err := pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
			return tx.Users.MarkEmailVerified(ctx, tx.Tx, user.ID, now)
		}); err != nil {
			t.Errorf("verify email: %v", err)
		}
	}}
	if _, err := application.NewChangeMyNameUseCase(names).Execute(ctx, application.ChangeMyNameInput{
		UserID: user.ID, Name: fixtureRenamedUserName,
	}); err != nil {
		t.Fatalf("change name: %v", err)
	}

	requireRenamedWithNewPassword(ctx, t, pool, user.ID, now)
	requireTimeEqual(t, "email_verified_at", storedUser(ctx, t, pool, user.ID).EmailVerifiedAt, now)
}

// NAM4: with both changes racing, both land whatever the order.
func TestIntegration_ChangeMyName_NAM4_ConcurrentPasswordChangeSurvives(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	now := testNow()
	changePassword := newIntegrationChangePasswordUC(t, pool, now)
	changeName := application.NewChangeMyNameUseCase(pgstore.NewUsersRepo(pool))

	for range concurrentNameRounds {
		user := createUser(ctx, t, pool)
		seedIntegrationPassword(ctx, t, pool, user.ID, fixtureIntegrationCurrentPassword, now.Add(-time.Hour))

		start := make(chan struct{})
		var nameErr, passwordErr error
		var running sync.WaitGroup
		running.Go(func() {
			<-start
			_, nameErr = changeName.Execute(ctx, application.ChangeMyNameInput{UserID: user.ID, Name: fixtureRenamedUserName})
		})
		running.Go(func() {
			<-start
			passwordErr = changePassword.Execute(ctx, application.ChangePasswordInput{
				UserID: user.ID, CurrentPassword: fixtureIntegrationCurrentPassword, NewPassword: fixtureIntegrationNewPassword,
			})
		})
		close(start)
		running.Wait()

		if err := errors.Join(nameErr, passwordErr); err != nil {
			t.Fatalf("concurrent changes: %v", err)
		}
		requireRenamedWithNewPassword(ctx, t, pool, user.ID, now)
	}
}

func requireRenamedWithNewPassword(ctx context.Context, t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, changedAt time.Time) {
	t.Helper()
	wantHash, err := (integrationPHCHasher{}).Hash(fixtureIntegrationNewPassword)
	if err != nil {
		t.Fatalf("hash expected password: %v", err)
	}
	got := storedUser(ctx, t, pool, userID)
	if got.Name != fixtureRenamedUserName {
		t.Errorf("name = %q, want %q", got.Name, fixtureRenamedUserName)
	}
	if got.PasswordHash != wantHash {
		t.Error("the name change overwrote the new password")
	}
	requireTimeEqual(t, "password_changed_at", got.PasswordChangedAt, changedAt)
}

// A user disabled after the load is not renamed.
func TestIntegration_ChangeMyName_RefusesAUserDisabledInBetween(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	user := createUser(ctx, t, pool)

	names := interleavedUserNames{UsersRepo: pgstore.NewUsersRepo(pool), between: func() {
		if _, err := pool.Exec(ctx, `UPDATE users SET status = $2 WHERE id = $1`, user.ID, string(domain.UserDisabled)); err != nil {
			t.Errorf("disable user: %v", err)
		}
	}}
	_, err := application.NewChangeMyNameUseCase(names).Execute(ctx, application.ChangeMyNameInput{
		UserID: user.ID, Name: fixtureRenamedUserName,
	})
	requireErrorIs(t, "change name", err, domain.ErrUserNotFound)
	if got := storedUser(ctx, t, pool, user.ID).Name; got != "" {
		t.Errorf("name of the disabled user = %q, want it unchanged", got)
	}
}
