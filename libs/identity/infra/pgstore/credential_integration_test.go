//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Credential claim integration tests (task 08.7b). They share the helpers and
// the database setup of repositories_integration_test.go.

// errCredentialTestRollback aborts a credential transaction on purpose.
var errCredentialTestRollback = errors.New("roll back the credential transaction")

// claimOutcome is what one racing claim returned and the clock it passed.
type claimOutcome struct {
	token domain.UserToken
	err   error
	at    time.Time
}

func insertUserToken(
	ctx context.Context,
	t *testing.T,
	pool *pgxpool.Pool,
	userID uuid.UUID,
	purpose domain.UserTokenPurpose,
	createdAt, expiresAt time.Time,
) domain.UserToken {
	t.Helper()
	tok, err := domain.NewUserToken(uuid.New(), userID, purpose, uniqueTokenHash(), expiresAt, createdAt)
	if err != nil {
		t.Fatalf("NewUserToken: %v", err)
	}
	if err := pgstore.NewUserTokensRepo(pool).Create(ctx, tok); err != nil {
		t.Fatalf("create user token: %v", err)
	}
	return tok
}

func storedUserToken(ctx context.Context, t *testing.T, pool *pgxpool.Pool, purpose domain.UserTokenPurpose, hash string) domain.UserToken {
	t.Helper()
	tok, err := pgstore.NewUserTokensRepo(pool).GetByTokenHash(ctx, purpose, hash)
	if err != nil {
		t.Fatalf("GetByTokenHash: %v", err)
	}
	return tok
}

func storedUser(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id uuid.UUID) domain.User {
	t.Helper()
	user, err := pgstore.NewUsersRepo(pool).GetByID(ctx, id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	return user
}

// requireInvalidCredentials fails unless err is the bare invalid-credentials
// sentinel and names neither secret.
func requireInvalidCredentials(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if !errors.Is(err, domain.ErrInvalidCredentials) || errors.Is(err, domain.ErrUserTokenNotFound) {
		t.Fatalf("err = %v, want only ErrInvalidCredentials", err)
	}
	msg := err.Error()
	if msg != domain.ErrInvalidCredentials.Error() {
		for _, secret := range secrets {
			if secret != "" && strings.Contains(msg, secret) {
				t.Fatal("claim error reveals a hash or an email")
			}
		}
		t.Fatalf("err message = %q, want the bare sentinel", msg)
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(msg, secret) {
			t.Fatal("claim error reveals a hash or an email")
		}
	}
}

func requireUnused(t *testing.T, tok domain.UserToken) {
	t.Helper()
	if tok.UsedAt != nil {
		t.Fatal("token was spent")
	}
}

// TestIntegration_UserTokens_ConcurrentClaimsOneWinner releases
// concurrentClaimers claims of one hash together. Exactly one wins, every
// other one gets ErrInvalidCredentials, and the stored used_at is the
// winner's clock.
func TestIntegration_UserTokens_ConcurrentClaimsOneWinner(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	user := createUser(ctx, t, pool)
	now := testNow()
	tok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))

	results := make([]claimOutcome, concurrentClaimers)
	var ready, done sync.WaitGroup
	ready.Add(len(results))
	start := make(chan struct{})
	for i := range results {
		at := now.Add(time.Duration(i+1) * time.Millisecond)
		done.Go(func() {
			ready.Done()
			<-start
			var claimed domain.UserToken
			var claimErr error
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var err error
				claimed, err = pgstore.NewUserTokensRepo(tx).Claim(ctx, tx, domain.UserTokenPasswordReset, tok.TokenHash, at)
				claimErr = err
				return err
			})
			if claimErr == nil {
				claimErr = err
			}
			results[i] = claimOutcome{token: claimed, err: claimErr, at: at}
		})
	}
	ready.Wait()
	close(start)
	done.Wait()

	var winners []claimOutcome
	for i, r := range results {
		switch {
		case r.err == nil:
			winners = append(winners, r)
		default:
			requireInvalidCredentials(t, r.err, tok.TokenHash, user.Email)
			if r.token.ID != uuid.Nil {
				t.Fatalf("claim %d returned a token", i)
			}
		}
	}
	if len(winners) != 1 {
		t.Fatalf("%d claims won, want exactly 1", len(winners))
	}
	winner := winners[0]
	if winner.token.ID != tok.ID || winner.token.UserID != user.ID {
		t.Fatal("winner did not return the claimed token")
	}
	requireTimeEqual(t, "returned used_at", winner.token.UsedAt, winner.at)
	stored := storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, tok.TokenHash)
	requireTimeEqual(t, "stored used_at", stored.UsedAt, winner.at)
}

// TestIntegration_UserTokens_ClaimFailuresAreIndistinguishable checks that an
// unknown hash, a spent token, an expired token, a token that expires at the
// claim instant and a token of another purpose answer the same sentinel,
// which names neither the hash nor the email, and that a failed claim writes
// nothing.
func TestIntegration_UserTokens_ClaimFailuresAreIndistinguishable(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	user := createUser(ctx, t, pool)
	now := testNow()

	spent := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := pgstore.NewUserTokensRepo(tx).Claim(ctx, tx, domain.UserTokenPasswordReset, spent.TokenHash, now)
		return err
	}); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	claimAt := now.Add(time.Second)
	expiredAt := now.Add(-2 * time.Hour)
	expired := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, expiredAt, expiredAt.Add(time.Minute))
	exact := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, now.Add(-time.Hour), claimAt)
	other := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, now, now.Add(passwordResetTTL))

	tests := []struct {
		name    string
		purpose domain.UserTokenPurpose
		hash    string
		stored  *domain.UserToken
	}{
		{name: "unknown hash", purpose: domain.UserTokenPasswordReset, hash: uniqueTokenHash()},
		{name: "already used", purpose: domain.UserTokenPasswordReset, hash: spent.TokenHash, stored: &spent},
		{name: "expired", purpose: domain.UserTokenPasswordReset, hash: expired.TokenHash, stored: &expired},
		{name: "expires at the claim", purpose: domain.UserTokenEmailVerification, hash: exact.TokenHash, stored: &exact},
		{name: "wrong purpose", purpose: domain.UserTokenPasswordReset, hash: other.TokenHash, stored: &other},
	}
	messages := make([]string, 0, len(tests))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var before domain.UserToken
			if tt.stored != nil {
				before = storedUserToken(ctx, t, pool, tt.stored.Purpose, tt.stored.TokenHash)
			}
			var got domain.UserToken
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var claimErr error
				got, claimErr = pgstore.NewUserTokensRepo(tx).Claim(ctx, tx, tt.purpose, tt.hash, claimAt)
				return claimErr
			})
			requireInvalidCredentials(t, err, tt.hash, user.Email)
			messages = append(messages, err.Error())
			if got.ID != uuid.Nil {
				t.Fatal("failed claim returned a token")
			}
			if tt.stored == nil {
				return
			}
			after := storedUserToken(ctx, t, pool, tt.stored.Purpose, tt.stored.TokenHash)
			if tt.name == "already used" {
				requireTimeEqual(t, "used_at after a second claim", after.UsedAt, now)
				return
			}
			requireUnused(t, after)
			if !after.ExpiresAt.Equal(before.ExpiresAt) || after.ID != before.ID {
				t.Fatal("failed claim changed the token")
			}
		})
	}
	for _, msg := range messages[1:] {
		if msg != messages[0] {
			t.Fatal("claim failures do not share one error")
		}
	}

	claimedAt := claimAt.Add(time.Second)
	claimed, err := claimToken(ctx, t, pool, domain.UserTokenEmailVerification, other.TokenHash, claimedAt)
	if err != nil {
		t.Fatalf("claim under the real purpose: %v", err)
	}
	requireTimeEqual(t, "used_at after the matching purpose", claimed.UsedAt, claimedAt)
}

func claimToken(
	ctx context.Context,
	t *testing.T,
	pool *pgxpool.Pool,
	purpose domain.UserTokenPurpose,
	hash string,
	at time.Time,
) (domain.UserToken, error) {
	t.Helper()
	var got domain.UserToken
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var claimErr error
		got, claimErr = pgstore.NewUserTokensRepo(tx).Claim(ctx, tx, purpose, hash, at)
		return claimErr
	})
	return got, err
}

// TestIntegration_Credentials_SavePasswordWithClaim checks that a claim and a
// password write commit together and roll back together.
func TestIntegration_Credentials_SavePasswordWithClaim(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)

	t.Run("commit", func(t *testing.T) {
		now := testNow()
		user := createUser(ctx, t, pool)
		tok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
		err := pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
			if _, err := tx.Tokens.Claim(ctx, tx.Tx, domain.UserTokenPasswordReset, tok.TokenHash, now); err != nil {
				return err
			}
			return tx.Users.SavePassword(ctx, tx.Tx, user.ID, fixtureArgon2idHash, now)
		})
		if err != nil {
			t.Fatalf("commit: %v", err)
		}
		stored := storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, tok.TokenHash)
		requireTimeEqual(t, "used_at", stored.UsedAt, now)
		got := storedUser(ctx, t, pool, user.ID)
		if got.PasswordHash != fixtureArgon2idHash {
			t.Fatal("password_hash was not stored")
		}
		requireTimeEqual(t, "password_changed_at", got.PasswordChangedAt, now)
	})

	t.Run("rollback", func(t *testing.T) {
		now := testNow()
		user := createUser(ctx, t, pool)
		tok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordSetup, now, now.Add(passwordResetTTL))
		err := pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
			if _, err := tx.Tokens.Claim(ctx, tx.Tx, domain.UserTokenPasswordSetup, tok.TokenHash, now); err != nil {
				return err
			}
			if err := tx.Users.SavePassword(ctx, tx.Tx, user.ID, fixtureArgon2idHash, now); err != nil {
				return err
			}
			return errCredentialTestRollback
		})
		if !errors.Is(err, errCredentialTestRollback) {
			t.Fatalf("rollback: %v", err)
		}
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, tok.TokenHash))
		got := storedUser(ctx, t, pool, user.ID)
		if got.PasswordHash != "" || got.PasswordChangedAt != nil {
			t.Fatal("rollback stored a password")
		}
	})
}

// TestIntegration_Credentials_MarkEmailVerifiedWithClaim checks that a claim
// and the email-verified write commit together, that a second write keeps the
// first time, and that a rollback leaves both unchanged.
func TestIntegration_Credentials_MarkEmailVerifiedWithClaim(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)

	t.Run("commit", func(t *testing.T) {
		now := testNow()
		user := createUser(ctx, t, pool)
		tok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, now, now.Add(passwordResetTTL))
		err := pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
			if _, err := tx.Tokens.Claim(ctx, tx.Tx, domain.UserTokenEmailVerification, tok.TokenHash, now); err != nil {
				return err
			}
			return tx.Users.MarkEmailVerified(ctx, tx.Tx, user.ID, now)
		})
		if err != nil {
			t.Fatalf("commit: %v", err)
		}
		requireTimeEqual(t, "used_at", storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, tok.TokenHash).UsedAt, now)
		requireTimeEqual(t, "email_verified_at", storedUser(ctx, t, pool, user.ID).EmailVerifiedAt, now)

		later := now.Add(time.Minute)
		err = pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
			return tx.Users.MarkEmailVerified(ctx, tx.Tx, user.ID, later)
		})
		if err != nil {
			t.Fatalf("second verification: %v", err)
		}
		requireTimeEqual(t, "email_verified_at after a second write", storedUser(ctx, t, pool, user.ID).EmailVerifiedAt, now)
	})

	t.Run("rollback", func(t *testing.T) {
		now := testNow()
		user := createUser(ctx, t, pool)
		tok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, now, now.Add(passwordResetTTL))
		err := pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
			if _, err := tx.Tokens.Claim(ctx, tx.Tx, domain.UserTokenEmailVerification, tok.TokenHash, now); err != nil {
				return err
			}
			if err := tx.Users.MarkEmailVerified(ctx, tx.Tx, user.ID, now); err != nil {
				return err
			}
			return errCredentialTestRollback
		})
		if !errors.Is(err, errCredentialTestRollback) {
			t.Fatalf("rollback: %v", err)
		}
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, tok.TokenHash))
		if storedUser(ctx, t, pool, user.ID).EmailVerifiedAt != nil {
			t.Fatal("rollback verified the email")
		}
	})
}

// TestIntegration_Credentials_RevokeAllFamiliesWithClaim checks that revoking
// every refresh family of the user commits and rolls back with the claim.
func TestIntegration_Credentials_RevokeAllFamiliesWithClaim(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)

	t.Run("commit", func(t *testing.T) {
		now := testNow()
		user := createUser(ctx, t, pool)
		other := createUser(ctx, t, pool)
		tok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
		familyA, familyB := uuid.New(), uuid.New()
		live := []domain.RefreshToken{
			newStoredRefreshToken(ctx, t, pool, user.ID, familyA, merchant.ID),
			newStoredRefreshToken(ctx, t, pool, user.ID, familyA, merchant.ID),
			newStoredRefreshToken(ctx, t, pool, user.ID, familyB, merchant.ID),
		}
		revokedAt := now.Add(-time.Hour)
		already := insertRevokedRefreshToken(ctx, t, pool, user.ID, uuid.New(), merchant.ID, revokedAt)
		outsider := newStoredRefreshToken(ctx, t, pool, other.ID, uuid.New(), merchant.ID)

		err := pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
			if _, err := tx.Tokens.Claim(ctx, tx.Tx, domain.UserTokenPasswordReset, tok.TokenHash, now); err != nil {
				return err
			}
			return tx.RefreshTokens.RevokeAllByUser(ctx, user.ID, now)
		})
		if err != nil {
			t.Fatalf("commit: %v", err)
		}
		requireTimeEqual(t, "used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, tok.TokenHash).UsedAt, now)
		for _, rt := range live {
			requireTimeEqual(t, "revoked_at", loadRefreshToken(ctx, t, pool, rt.TokenHash).RevokedAt, now)
		}
		requireTimeEqual(t, "already revoked", loadRefreshToken(ctx, t, pool, already.TokenHash).RevokedAt, revokedAt)
		if loadRefreshToken(ctx, t, pool, outsider.TokenHash).RevokedAt != nil {
			t.Fatal("revocation reached another user")
		}
	})

	t.Run("rollback", func(t *testing.T) {
		now := testNow()
		user := createUser(ctx, t, pool)
		tok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
		live := newStoredRefreshToken(ctx, t, pool, user.ID, uuid.New(), merchant.ID)
		err := pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
			if _, err := tx.Tokens.Claim(ctx, tx.Tx, domain.UserTokenPasswordReset, tok.TokenHash, now); err != nil {
				return err
			}
			if err := tx.RefreshTokens.RevokeAllByUser(ctx, user.ID, now); err != nil {
				return err
			}
			return errCredentialTestRollback
		})
		if !errors.Is(err, errCredentialTestRollback) {
			t.Fatalf("rollback: %v", err)
		}
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, tok.TokenHash))
		if loadRefreshToken(ctx, t, pool, live.TokenHash).RevokedAt != nil {
			t.Fatal("rollback revoked a refresh family")
		}
	})
}

// TestIntegration_Credentials_ResetOverwritesPasswordAndRevokesFamilies runs
// the reset sequence in one transaction: claim the token, replace a password
// that is already set, and revoke every refresh family of that user.
func TestIntegration_Credentials_ResetOverwritesPasswordAndRevokesFamilies(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)
	now := testNow()
	user := createUser(ctx, t, pool)
	other := createUser(ctx, t, pool)
	prior := now.Add(-time.Hour)
	err := pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
		return tx.Users.SavePassword(ctx, tx.Tx, user.ID, fixtureArgon2idHash, prior)
	})
	if err != nil {
		t.Fatalf("set the existing password: %v", err)
	}
	tok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
	live := newStoredRefreshToken(ctx, t, pool, user.ID, uuid.New(), merchant.ID)
	outsider := newStoredRefreshToken(ctx, t, pool, other.ID, uuid.New(), merchant.ID)

	err = pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
		if _, err := tx.Tokens.Claim(ctx, tx.Tx, domain.UserTokenPasswordReset, tok.TokenHash, now); err != nil {
			return err
		}
		if err := tx.Users.SavePassword(ctx, tx.Tx, user.ID, fixtureArgon2idHashNext, now); err != nil {
			return err
		}
		return tx.RefreshTokens.RevokeAllByUser(ctx, user.ID, now)
	})
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	requireTimeEqual(t, "used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, tok.TokenHash).UsedAt, now)
	got := storedUser(ctx, t, pool, user.ID)
	if got.PasswordHash != fixtureArgon2idHashNext {
		t.Fatal("reset did not replace the existing password")
	}
	requireTimeEqual(t, "password_changed_at", got.PasswordChangedAt, now)
	requireTimeEqual(t, "revoked_at", loadRefreshToken(ctx, t, pool, live.TokenHash).RevokedAt, now)
	if loadRefreshToken(ctx, t, pool, outsider.TokenHash).RevokedAt != nil {
		t.Fatal("reset revoked another user's family")
	}
}

// TestIntegration_Credentials_TransactionIsReadCommitted checks that a racing
// claim waits and loses with zero rows, instead of a serialization failure.
func TestIntegration_Credentials_TransactionIsReadCommitted(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	err := pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
		pgTx, ok := tx.Tx.(pgx.Tx)
		if !ok {
			t.Fatal("credential transaction is not pgx.Tx")
		}
		var isolation string
		if err := pgTx.QueryRow(ctx, `SELECT current_setting('transaction_isolation')`).Scan(&isolation); err != nil {
			return err
		}
		if isolation != "read committed" {
			t.Fatalf("isolation = %q, want read committed", isolation)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("InCredentialTx: %v", err)
	}
}

func insertRevokedRefreshToken(
	ctx context.Context,
	t *testing.T,
	pool *pgxpool.Pool,
	userID, familyID, merchantID uuid.UUID,
	revokedAt time.Time,
) domain.RefreshToken {
	t.Helper()
	created := revokedAt.Add(-time.Minute)
	rt, err := domain.NewRefreshToken(domain.RefreshTokenParams{
		ID: uuid.New(), UserID: userID, FamilyID: familyID, Audience: domain.AudienceDashboard,
		MerchantID: merchantID, TokenHash: uniqueTokenHash(), AuthTime: created, ExpiresAt: created.Add(refreshTokenTTL),
	}, created)
	if err != nil {
		t.Fatalf("NewRefreshToken: %v", err)
	}
	rt.RevokedAt = &revokedAt
	if err := pgstore.NewRefreshTokensRepo(pool).Create(ctx, rt); err != nil {
		t.Fatalf("create refresh token: %v", err)
	}
	return rt
}

// Fake password and token prefixes for the password-retirement integration
// tests. None is a real credential.
const (
	fixtureIntegrationCurrentPassword = "fixture-integration-current-password"
	fixtureIntegrationNewPassword     = "fixture-integration-new-password"
	fixtureIntegrationAltPassword     = "fixture-integration-alt-password"
	fixtureIntegrationPHCPrefix       = "$argon2id$"
	fixtureIntegrationTokenPrefix     = "fixture-integration-token-"
	fixtureIntegrationResetURLBase    = "https://app.example.test/en/password-reset"
	fixtureIntegrationResetSubject    = "Password reset"
	fixtureIntegrationResetBody       = "reset"
	confirmRaceRounds                 = 4
)

type integrationPHCHasher struct{}

func (integrationPHCHasher) Hash(secret string) (string, error) {
	return fixtureIntegrationPHCPrefix + application.HashUserToken(secret), nil
}

func (integrationPHCHasher) Verify(secret, hash string) (bool, error) {
	return hash == fixtureIntegrationPHCPrefix+application.HashUserToken(secret), nil
}

func insertUserTokenWithPlaintext(
	ctx context.Context,
	t *testing.T,
	pool *pgxpool.Pool,
	userID uuid.UUID,
	purpose domain.UserTokenPurpose,
	createdAt, expiresAt time.Time,
) (string, domain.UserToken) {
	t.Helper()
	plaintext := fixtureIntegrationTokenPrefix + uuid.NewString()
	tok, err := domain.NewUserToken(uuid.New(), userID, purpose, application.HashUserToken(plaintext), expiresAt, createdAt)
	if err != nil {
		t.Fatalf("NewUserToken: %v", err)
	}
	if err := pgstore.NewUserTokensRepo(pool).Create(ctx, tok); err != nil {
		t.Fatalf("create user token: %v", err)
	}
	return plaintext, tok
}

// TestIntegration_ConfirmPasswordReset_RetiresOtherPasswordTokens checks that
// spending a password_reset or password_setup token retires every other unused
// password_reset and password_setup token of that user in Postgres, while
// leaving already-spent tokens, email_verification tokens and other users'
// tokens untouched.
func TestIntegration_ConfirmPasswordReset_RetiresOtherPasswordTokens(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)

	cases := []struct {
		name    string
		purpose domain.UserTokenPurpose
	}{
		{name: "password_reset token", purpose: domain.UserTokenPasswordReset},
		{name: "password_setup token", purpose: domain.UserTokenPasswordSetup},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := testNow()
			prior := now.Add(-time.Hour)
			user := createUser(ctx, t, pool)
			other := createUser(ctx, t, pool)

			spentPlain, spentTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, tc.purpose, now, now.Add(passwordResetTTL))
			otherResetPlain, otherResetTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
			otherSetupPlain, otherSetupTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenPasswordSetup, now, now.Add(passwordResetTTL))
			alreadySpent := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, prior, now.Add(passwordResetTTL))
			if _, err := claimToken(ctx, t, pool, domain.UserTokenPasswordReset, alreadySpent.TokenHash, prior); err != nil {
				t.Fatalf("claim prior token: %v", err)
			}
			verifyTok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, now, now.Add(passwordResetTTL))
			outsiderReset := insertUserToken(ctx, t, pool, other.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
			outsiderSetup := insertUserToken(ctx, t, pool, other.ID, domain.UserTokenPasswordSetup, now, now.Add(passwordResetTTL))

			uc, err := application.NewConfirmPasswordResetUseCase(application.ConfirmPasswordResetDeps{
				Transactor: pgstore.NewCredentialTransactor(pool),
				Hasher:     integrationPHCHasher{},
				Clock:      integrationFixedClock{now: now},
			})
			if err != nil {
				t.Fatalf("NewConfirmPasswordResetUseCase: %v", err)
			}
			if err := uc.Execute(ctx, application.ConfirmPasswordResetInput{
				Token: spentPlain, NewPassword: fixtureIntegrationNewPassword,
			}); err != nil {
				t.Fatalf("Execute: %v", err)
			}

			requireTimeEqual(t, "spent token used_at", storedUserToken(ctx, t, pool, tc.purpose, spentTok.TokenHash).UsedAt, now)
			requireTimeEqual(t, "other reset used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, otherResetTok.TokenHash).UsedAt, now)
			requireTimeEqual(t, "other setup used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, otherSetupTok.TokenHash).UsedAt, now)
			requireTimeEqual(t, "already spent used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, alreadySpent.TokenHash).UsedAt, prior)
			requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, verifyTok.TokenHash))
			requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, outsiderReset.TokenHash))
			requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, outsiderSetup.TokenHash))

			for _, retired := range []string{otherResetPlain, otherSetupPlain} {
				err := uc.Execute(ctx, application.ConfirmPasswordResetInput{
					Token: retired, NewPassword: fixtureIntegrationNewPassword,
				})
				requireErrorIs(t, "retired token confirm", err, application.ErrPasswordTokenInvalid)
			}
		})
	}
}

// TestIntegration_ChangePassword_RetiresPendingPasswordTokens checks that
// changing a password retires the user's unused password_reset and
// password_setup tokens in Postgres, refuses them on confirm, and leaves
// already-spent tokens, email_verification tokens and other users' tokens
// untouched.
func TestIntegration_ChangePassword_RetiresPendingPasswordTokens(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	now := testNow()
	prior := now.Add(-time.Hour)
	user := createUser(ctx, t, pool)
	other := createUser(ctx, t, pool)

	currentHash, err := (integrationPHCHasher{}).Hash(fixtureIntegrationCurrentPassword)
	if err != nil {
		t.Fatalf("hash current password: %v", err)
	}
	err = pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
		return tx.Users.SavePassword(ctx, tx.Tx, user.ID, currentHash, prior)
	})
	if err != nil {
		t.Fatalf("seed current password: %v", err)
	}

	pendingResetPlain, pendingResetTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
	pendingSetupPlain, pendingSetupTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenPasswordSetup, now, now.Add(passwordResetTTL))
	alreadySpentSetup := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordSetup, prior, now.Add(passwordResetTTL))
	if _, err := claimToken(ctx, t, pool, domain.UserTokenPasswordSetup, alreadySpentSetup.TokenHash, prior); err != nil {
		t.Fatalf("claim prior setup token: %v", err)
	}
	verifyTok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, now, now.Add(passwordResetTTL))
	outsiderReset := insertUserToken(ctx, t, pool, other.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
	outsiderSetup := insertUserToken(ctx, t, pool, other.ID, domain.UserTokenPasswordSetup, now, now.Add(passwordResetTTL))

	txer := pgstore.NewCredentialTransactor(pool)
	changeUC, err := application.NewChangePasswordUseCase(application.ChangePasswordDeps{
		Users:      pgstore.NewUsersRepo(pool),
		Transactor: txer,
		Hasher:     integrationPHCHasher{},
		Clock:      integrationFixedClock{now: now},
	})
	if err != nil {
		t.Fatalf("NewChangePasswordUseCase: %v", err)
	}
	if err := changeUC.Execute(ctx, application.ChangePasswordInput{
		UserID:          user.ID,
		CurrentPassword: fixtureIntegrationCurrentPassword,
		NewPassword:     fixtureIntegrationNewPassword,
	}); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	requireTimeEqual(t, "pending reset used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, pendingResetTok.TokenHash).UsedAt, now)
	requireTimeEqual(t, "pending setup used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, pendingSetupTok.TokenHash).UsedAt, now)
	requireTimeEqual(t, "already spent setup used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, alreadySpentSetup.TokenHash).UsedAt, prior)
	requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, verifyTok.TokenHash))
	requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, outsiderReset.TokenHash))
	requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, outsiderSetup.TokenHash))

	confirmUC, err := application.NewConfirmPasswordResetUseCase(application.ConfirmPasswordResetDeps{
		Transactor: txer,
		Hasher:     integrationPHCHasher{},
		Clock:      integrationFixedClock{now: now},
	})
	if err != nil {
		t.Fatalf("NewConfirmPasswordResetUseCase: %v", err)
	}
	for _, retired := range []string{pendingResetPlain, pendingSetupPlain} {
		err := confirmUC.Execute(ctx, application.ConfirmPasswordResetInput{
			Token: retired, NewPassword: fixtureIntegrationNewPassword,
		})
		requireErrorIs(t, "retired token confirm", err, application.ErrPasswordTokenInvalid)
	}
}

// TestIntegration_Credentials_RetirePasswordTokensRollsBack checks that a
// transaction rollback leaves retired password_reset and password_setup tokens
// unused in both confirm and change-password flows.
func TestIntegration_Credentials_RetirePasswordTokensRollsBack(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)

	t.Run("confirm rollback", func(t *testing.T) {
		now := testNow()
		user := createUser(ctx, t, pool)
		claimedTok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
		otherReset := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
		otherSetup := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordSetup, now, now.Add(passwordResetTTL))

		err := pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
			if _, err := tx.Tokens.Claim(ctx, tx.Tx, domain.UserTokenPasswordReset, claimedTok.TokenHash, now); err != nil {
				return err
			}
			if err := tx.PasswordTokens.RetireUnusedPasswordTokens(ctx, user.ID, now); err != nil {
				return err
			}
			if err := tx.Users.SavePassword(ctx, tx.Tx, user.ID, fixtureArgon2idHash, now); err != nil {
				return err
			}
			return errCredentialTestRollback
		})
		requireErrorIs(t, "confirm rollback", err, errCredentialTestRollback)

		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, claimedTok.TokenHash))
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, otherReset.TokenHash))
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, otherSetup.TokenHash))
		if storedUser(ctx, t, pool, user.ID).PasswordHash != "" {
			t.Fatal("rollback stored a password")
		}
	})

	t.Run("change rollback", func(t *testing.T) {
		now := testNow()
		prior := now.Add(-time.Hour)
		user := createUser(ctx, t, pool)
		err := pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
			return tx.Users.SavePassword(ctx, tx.Tx, user.ID, fixtureArgon2idHash, prior)
		})
		if err != nil {
			t.Fatalf("seed password: %v", err)
		}
		pendingReset := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now, now.Add(passwordResetTTL))
		pendingSetup := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordSetup, now, now.Add(passwordResetTTL))

		err = pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
			if err := tx.PasswordTokens.RetireUnusedPasswordTokens(ctx, user.ID, now); err != nil {
				return err
			}
			if err := tx.Users.ReplacePassword(ctx, tx.Tx, user.ID, fixtureArgon2idHash, fixtureArgon2idHashNext, now); err != nil {
				return err
			}
			return errCredentialTestRollback
		})
		requireErrorIs(t, "change rollback", err, errCredentialTestRollback)

		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, pendingReset.TokenHash))
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, pendingSetup.TokenHash))
		if storedUser(ctx, t, pool, user.ID).PasswordHash != fixtureArgon2idHash {
			t.Fatal("rollback replaced the password")
		}
	})
}

type integrationSignalingMailer struct {
	sent chan struct{}
	once sync.Once
}

func (m *integrationSignalingMailer) Send(_ context.Context, msg application.Message) error {
	if err := application.ValidateMessage(msg); err != nil {
		return err
	}
	m.once.Do(func() { close(m.sent) })
	return nil
}

type integrationStaticTokens struct{ token string }

func (g integrationStaticTokens) NewOpaqueToken() (string, error) { return g.token, nil }

func integrationResetMessage(to, _ string, _ time.Time, _ string) (application.Message, error) {
	return application.Message{
		To:      to,
		Subject: fixtureIntegrationResetSubject,
		Text:    fixtureIntegrationResetBody,
	}, nil
}

// gatedCredentialTransactor pauses ConfirmPasswordResetUseCase inside its open
// credential transaction immediately after Claim succeeds and before
// RetireUnusedPasswordTokens runs. Under a lock-order inversion (row lock
// before advisory lock) that window deadlocks against RequestPasswordReset,
// ChangePassword, and a concurrent ConfirmPasswordReset on another token of
// the same user.
type gatedCredentialTransactor struct {
	inner   application.CredentialTransactor
	claimed chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (g *gatedCredentialTransactor) InCredentialTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.CredentialTx) error,
) error {
	return g.inner.InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
		tx.Tokens = &gatedClaimer{inner: tx.Tokens, gate: g}
		return fn(ctx, tx)
	})
}

type gatedClaimer struct {
	inner application.UserTokenClaimer
	gate  *gatedCredentialTransactor
}

func (c *gatedClaimer) Claim(
	ctx context.Context,
	tx application.Tx,
	purpose domain.UserTokenPurpose,
	tokenHash string,
	now time.Time,
) (domain.UserToken, error) {
	tok, err := c.inner.Claim(ctx, tx, purpose, tokenHash, now)
	if err == nil && c.gate != nil {
		c.gate.once.Do(func() { close(c.gate.claimed) })
		select {
		case <-c.gate.release:
		case <-ctx.Done():
			return domain.UserToken{}, ctx.Err()
		}
	}
	return tok, err
}

// gatedPasswordResetTransactor pauses RequestPasswordResetUseCase inside its
// open transaction immediately after RetireUnusedPasswordResets has acquired
// the user's advisory lock and retired existing password_reset tokens, before
// Create and commit.
type gatedPasswordResetTransactor struct {
	inner   application.PasswordResetTransactor
	retired chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (g *gatedPasswordResetTransactor) InPasswordResetTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.PasswordResetTx) error,
) error {
	return g.inner.InPasswordResetTx(ctx, func(ctx context.Context, tx application.PasswordResetTx) error {
		tx.Tokens = &gatedPasswordResetStore{inner: tx.Tokens, gate: g}
		return fn(ctx, tx)
	})
}

type gatedPasswordResetStore struct {
	inner application.PasswordResetTokenStore
	gate  *gatedPasswordResetTransactor
}

func (s *gatedPasswordResetStore) RetireUnusedPasswordResets(ctx context.Context, userID uuid.UUID, now time.Time) error {
	if err := s.inner.RetireUnusedPasswordResets(ctx, userID, now); err != nil {
		return err
	}
	s.gate.once.Do(func() { close(s.gate.retired) })
	select {
	case <-s.gate.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *gatedPasswordResetStore) Create(ctx context.Context, token domain.UserToken) error {
	return s.inner.Create(ctx, token)
}

func createVerifiedIntegrationUser(ctx context.Context, t *testing.T, pool *pgxpool.Pool, now time.Time) domain.User {
	t.Helper()
	u, err := domain.NewUser(uuid.New(), uniqueEmail(), now)
	if err != nil {
		t.Fatalf("NewUser: %v", err)
	}
	verified := now
	u.EmailVerifiedAt = &verified
	if err := pgstore.NewUsersRepo(pool).Create(ctx, u); err != nil {
		t.Fatalf("create verified user: %v", err)
	}
	return u
}

func seedIntegrationPassword(ctx context.Context, t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, plaintext string, changedAt time.Time) string {
	t.Helper()
	hash, err := (integrationPHCHasher{}).Hash(plaintext)
	if err != nil {
		t.Fatalf("hash seed password: %v", err)
	}
	err = pgstore.NewCredentialTransactor(pool).InCredentialTx(ctx, func(ctx context.Context, tx application.CredentialTx) error {
		return tx.Users.SavePassword(ctx, tx.Tx, userID, hash, changedAt)
	})
	if err != nil {
		t.Fatalf("seed password: %v", err)
	}
	return hash
}

func newIntegrationConfirmResetUC(t *testing.T, txer application.CredentialTransactor, now time.Time) *application.ConfirmPasswordResetUseCase {
	t.Helper()
	uc, err := application.NewConfirmPasswordResetUseCase(application.ConfirmPasswordResetDeps{
		Transactor: txer,
		Hasher:     integrationPHCHasher{},
		Clock:      integrationFixedClock{now: now},
	})
	if err != nil {
		t.Fatalf("NewConfirmPasswordResetUseCase: %v", err)
	}
	return uc
}

func newIntegrationRequestResetUC(
	t *testing.T,
	pool *pgxpool.Pool,
	txer application.PasswordResetTransactor,
	mail application.Mailer,
	issuedPlain string,
	now time.Time,
) *application.RequestPasswordResetUseCase {
	t.Helper()
	uc, err := application.NewRequestPasswordResetUseCase(application.RequestPasswordResetDeps{
		Users:        pgstore.NewUsersRepo(pool),
		Tx:           txer,
		Hasher:       integrationPHCHasher{},
		Mail:         mail,
		Tokens:       integrationStaticTokens{token: issuedPlain},
		IDs:          application.UUIDGen{},
		Clock:        integrationFixedClock{now: now},
		Render:       integrationResetMessage,
		ResetURLBase: fixtureIntegrationResetURLBase,
		Logger:       slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewRequestPasswordResetUseCase: %v", err)
	}
	return uc
}

func waitGateSignal(t *testing.T, ctx context.Context, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatalf("%s did not signal before context ended", what)
	case <-time.After(membershipLockWait):
		t.Fatalf("%s did not signal in time", what)
	}
}

// TestIntegration_ConfirmPasswordReset_ConcurrentWithRequestReset forces both
// interleavings of ConfirmPasswordResetUseCase and RequestPasswordResetUseCase
// for the same user on Postgres. Confirm takes the user's password-reset
// advisory lock before Claim, so both flows follow one lock order and never
// deadlock (SQLSTATE 40P01).
func TestIntegration_ConfirmPasswordReset_ConcurrentWithRequestReset(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)

	t.Run("confirm claims first, request reset waits", func(t *testing.T) {
		now := testNow()
		prior := now.Add(-time.Hour)
		confirmAt := now
		resetAt := now.Add(time.Second)

		user := createVerifiedIntegrationUser(ctx, t, pool, prior)
		seedIntegrationPassword(ctx, t, pool, user.ID, fixtureIntegrationCurrentPassword, prior)
		liveRefresh := newStoredRefreshToken(ctx, t, pool, user.ID, uuid.New(), merchant.ID)
		resetPlain, resetTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, prior, now.Add(passwordResetTTL))
		setupTok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordSetup, prior, now.Add(passwordResetTTL))
		issuedPlain := fixtureIntegrationTokenPrefix + uuid.NewString()

		claimed := make(chan struct{})
		releaseCh := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseCh) }) }

		confirmUC := newIntegrationConfirmResetUC(t, &gatedCredentialTransactor{
			inner:   pgstore.NewCredentialTransactor(pool),
			claimed: claimed,
			release: releaseCh,
		}, confirmAt)
		mailSent := make(chan struct{})
		requestUC := newIntegrationRequestResetUC(
			t, pool, pgstore.NewPasswordResetTransactor(pool),
			&integrationSignalingMailer{sent: mailSent}, issuedPlain, resetAt,
		)

		var confirmErr error
		confirmDone := make(chan struct{})
		go func() {
			defer close(confirmDone)
			confirmErr = confirmUC.Execute(ctx, application.ConfirmPasswordResetInput{
				Token: resetPlain, NewPassword: fixtureIntegrationNewPassword,
			})
		}()
		t.Cleanup(func() {
			release()
			<-confirmDone
		})

		waitGateSignal(t, ctx, claimed, "confirm claim")

		var resetErr error
		resetDone := make(chan struct{})
		go func() {
			defer close(resetDone)
			_, resetErr = requestUC.Execute(ctx, application.RequestPasswordResetInput{Email: user.Email})
		}()
		t.Cleanup(func() {
			release()
			<-resetDone
		})

		select {
		case <-resetDone:
			t.Fatalf("request reset finished while confirm held the advisory lock (err = %v)", resetErr)
		case <-time.After(lockWait):
		}

		release()
		<-confirmDone
		<-resetDone

		requireNoDeadlock(t, confirmErr)
		requireNoDeadlock(t, resetErr)
		if confirmErr != nil {
			t.Fatalf("confirm reset: %v", confirmErr)
		}
		if resetErr != nil {
			t.Fatalf("request reset: %v", resetErr)
		}
		waitGateSignal(t, ctx, mailSent, "reset mail")

		wantHash, err := (integrationPHCHasher{}).Hash(fixtureIntegrationNewPassword)
		if err != nil {
			t.Fatalf("hash expected password: %v", err)
		}
		gotUser := storedUser(ctx, t, pool, user.ID)
		if gotUser.PasswordHash != wantHash {
			t.Fatal("confirm did not store the new password")
		}
		requireTimeEqual(t, "password_changed_at", gotUser.PasswordChangedAt, confirmAt)
		requireTimeEqual(t, "spent reset token used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, resetTok.TokenHash).UsedAt, confirmAt)
		requireTimeEqual(t, "retired setup token used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, setupTok.TokenHash).UsedAt, confirmAt)
		requireTimeEqual(t, "revoked refresh token", loadRefreshToken(ctx, t, pool, liveRefresh.TokenHash).RevokedAt, confirmAt)
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, application.HashUserToken(issuedPlain)))
	})

	t.Run("request reset retires first, confirm waits", func(t *testing.T) {
		now := testNow()
		prior := now.Add(-time.Hour)
		resetAt := now
		confirmAt := now.Add(time.Second)

		user := createVerifiedIntegrationUser(ctx, t, pool, prior)
		priorHash := seedIntegrationPassword(ctx, t, pool, user.ID, fixtureIntegrationCurrentPassword, prior)
		liveRefresh := newStoredRefreshToken(ctx, t, pool, user.ID, uuid.New(), merchant.ID)
		resetPlain, resetTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, prior, now.Add(passwordResetTTL))
		issuedPlain := fixtureIntegrationTokenPrefix + uuid.NewString()

		retired := make(chan struct{})
		releaseCh := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseCh) }) }

		mailSent := make(chan struct{})
		requestUC := newIntegrationRequestResetUC(
			t, pool,
			&gatedPasswordResetTransactor{
				inner:   pgstore.NewPasswordResetTransactor(pool),
				retired: retired,
				release: releaseCh,
			},
			&integrationSignalingMailer{sent: mailSent}, issuedPlain, resetAt,
		)
		confirmUC := newIntegrationConfirmResetUC(t, pgstore.NewCredentialTransactor(pool), confirmAt)

		var resetErr error
		resetDone := make(chan struct{})
		go func() {
			defer close(resetDone)
			_, resetErr = requestUC.Execute(ctx, application.RequestPasswordResetInput{Email: user.Email})
		}()
		t.Cleanup(func() {
			release()
			<-resetDone
		})

		waitGateSignal(t, ctx, retired, "request reset retire")

		var confirmErr error
		confirmDone := make(chan struct{})
		go func() {
			defer close(confirmDone)
			confirmErr = confirmUC.Execute(ctx, application.ConfirmPasswordResetInput{
				Token: resetPlain, NewPassword: fixtureIntegrationNewPassword,
			})
		}()
		t.Cleanup(func() {
			release()
			<-confirmDone
		})

		select {
		case <-confirmDone:
			t.Fatalf("confirm finished while request reset held the advisory lock (err = %v)", confirmErr)
		case <-time.After(lockWait):
		}

		release()
		<-resetDone
		<-confirmDone

		requireNoDeadlock(t, resetErr)
		requireNoDeadlock(t, confirmErr)
		if resetErr != nil {
			t.Fatalf("request reset: %v", resetErr)
		}
		requireErrorIs(t, "confirm after reset retired token", confirmErr, application.ErrPasswordTokenInvalid)
		waitGateSignal(t, ctx, mailSent, "reset mail")

		gotUser := storedUser(ctx, t, pool, user.ID)
		if gotUser.PasswordHash != priorHash {
			t.Fatal("refused confirm overwrote the password")
		}
		requireTimeEqual(t, "password_changed_at", gotUser.PasswordChangedAt, prior)
		requireTimeEqual(t, "retired reset token used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, resetTok.TokenHash).UsedAt, resetAt)
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, application.HashUserToken(issuedPlain)))
		if loadRefreshToken(ctx, t, pool, liveRefresh.TokenHash).RevokedAt != nil {
			t.Fatal("refused confirm revoked a refresh token")
		}
	})
}

// TestIntegration_ConfirmPasswordReset_ConcurrentResetAndSetup checks two
// confirms for the same user, one with a password_reset token and one with a
// password_setup token, under both deterministic interleavings and a parallel
// race. Exactly one succeeds, both password tokens end up marked used with the
// winner's timestamp, and Postgres never reports SQLSTATE 40P01.
func TestIntegration_ConfirmPasswordReset_ConcurrentResetAndSetup(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)

	ordered := []struct {
		name       string
		resetFirst bool
	}{
		{name: "reset claims first, setup waits", resetFirst: true},
		{name: "setup claims first, reset waits", resetFirst: false},
	}

	for _, tc := range ordered {
		t.Run(tc.name, func(t *testing.T) {
			now := testNow()
			prior := now.Add(-time.Hour)
			firstAt := now
			secondAt := now.Add(time.Second)

			user := createUser(ctx, t, pool)
			liveRefresh := newStoredRefreshToken(ctx, t, pool, user.ID, uuid.New(), merchant.ID)
			resetPlain, resetTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, prior, now.Add(passwordResetTTL))
			setupPlain, setupTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenPasswordSetup, prior, now.Add(passwordResetTTL))
			verifyTok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, prior, now.Add(passwordResetTTL))

			firstPlain, secondPlain := resetPlain, setupPlain
			if !tc.resetFirst {
				firstPlain, secondPlain = setupPlain, resetPlain
			}

			claimed := make(chan struct{})
			releaseCh := make(chan struct{})
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(releaseCh) }) }

			firstUC := newIntegrationConfirmResetUC(t, &gatedCredentialTransactor{
				inner:   pgstore.NewCredentialTransactor(pool),
				claimed: claimed,
				release: releaseCh,
			}, firstAt)
			secondUC := newIntegrationConfirmResetUC(t, pgstore.NewCredentialTransactor(pool), secondAt)

			var firstErr error
			firstDone := make(chan struct{})
			go func() {
				defer close(firstDone)
				firstErr = firstUC.Execute(ctx, application.ConfirmPasswordResetInput{
					Token: firstPlain, NewPassword: fixtureIntegrationNewPassword,
				})
			}()
			t.Cleanup(func() {
				release()
				<-firstDone
			})

			waitGateSignal(t, ctx, claimed, "first confirm claim")

			var secondErr error
			secondDone := make(chan struct{})
			go func() {
				defer close(secondDone)
				secondErr = secondUC.Execute(ctx, application.ConfirmPasswordResetInput{
					Token: secondPlain, NewPassword: fixtureIntegrationAltPassword,
				})
			}()
			t.Cleanup(func() {
				release()
				<-secondDone
			})

			select {
			case <-secondDone:
				t.Fatalf("second confirm finished while first held the advisory lock (err = %v)", secondErr)
			case <-time.After(lockWait):
			}

			release()
			<-firstDone
			<-secondDone

			requireNoDeadlock(t, firstErr)
			requireNoDeadlock(t, secondErr)
			if firstErr != nil {
				t.Fatalf("first confirm: %v", firstErr)
			}
			requireErrorIs(t, "second confirm", secondErr, application.ErrPasswordTokenInvalid)

			wantHash, err := (integrationPHCHasher{}).Hash(fixtureIntegrationNewPassword)
			if err != nil {
				t.Fatalf("hash expected password: %v", err)
			}
			gotUser := storedUser(ctx, t, pool, user.ID)
			if gotUser.PasswordHash != wantHash {
				t.Fatal("password_hash did not match the first confirm")
			}
			requireTimeEqual(t, "password_changed_at", gotUser.PasswordChangedAt, firstAt)
			requireTimeEqual(t, "reset token used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, resetTok.TokenHash).UsedAt, firstAt)
			requireTimeEqual(t, "setup token used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, setupTok.TokenHash).UsedAt, firstAt)
			requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, verifyTok.TokenHash))
			requireTimeEqual(t, "revoked refresh token", loadRefreshToken(ctx, t, pool, liveRefresh.TokenHash).RevokedAt, firstAt)
		})
	}

	t.Run("parallel race", func(t *testing.T) {
		for round := range confirmRaceRounds {
			now := testNow()
			resetAt := now
			setupAt := now.Add(time.Millisecond)

			user := createUser(ctx, t, pool)
			liveRefresh := newStoredRefreshToken(ctx, t, pool, user.ID, uuid.New(), merchant.ID)
			resetPlain, resetTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, now.Add(-time.Minute), now.Add(passwordResetTTL))
			setupPlain, setupTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenPasswordSetup, now.Add(-time.Minute), now.Add(passwordResetTTL))

			txer := pgstore.NewCredentialTransactor(pool)
			resetUC := newIntegrationConfirmResetUC(t, txer, resetAt)
			setupUC := newIntegrationConfirmResetUC(t, txer, setupAt)

			var errReset, errSetup error
			releaseTogether(
				func() {
					errReset = resetUC.Execute(ctx, application.ConfirmPasswordResetInput{
						Token: resetPlain, NewPassword: fixtureIntegrationNewPassword,
					})
				},
				func() {
					errSetup = setupUC.Execute(ctx, application.ConfirmPasswordResetInput{
						Token: setupPlain, NewPassword: fixtureIntegrationAltPassword,
					})
				},
			)
			requireNoDeadlock(t, errReset)
			requireNoDeadlock(t, errSetup)

			resetWon := errReset == nil && errors.Is(errSetup, application.ErrPasswordTokenInvalid)
			setupWon := errSetup == nil && errors.Is(errReset, application.ErrPasswordTokenInvalid)
			if !resetWon && !setupWon {
				t.Fatalf("round %d: errs = (%v, %v), want one success and one ErrPasswordTokenInvalid", round, errReset, errSetup)
			}

			winnerAt := resetAt
			winnerPassword := fixtureIntegrationNewPassword
			if setupWon {
				winnerAt = setupAt
				winnerPassword = fixtureIntegrationAltPassword
			}
			wantHash, err := (integrationPHCHasher{}).Hash(winnerPassword)
			if err != nil {
				t.Fatalf("round %d: hash expected password: %v", round, err)
			}
			gotUser := storedUser(ctx, t, pool, user.ID)
			if gotUser.PasswordHash != wantHash {
				t.Fatalf("round %d: password_hash did not match winner", round)
			}
			requireTimeEqual(t, "password_changed_at", gotUser.PasswordChangedAt, winnerAt)
			requireTimeEqual(t, "reset token used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, resetTok.TokenHash).UsedAt, winnerAt)
			requireTimeEqual(t, "setup token used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, setupTok.TokenHash).UsedAt, winnerAt)
			requireTimeEqual(t, "revoked refresh token", loadRefreshToken(ctx, t, pool, liveRefresh.TokenHash).RevokedAt, winnerAt)
		}
	})
}

// TestIntegration_ConfirmPasswordReset_ConcurrentWithChangePassword forces
// ChangePasswordUseCase to enter its transaction while ConfirmPasswordResetUseCase
// holds the user's advisory lock and has claimed a password_reset token. Both
// follow the same lock order, no SQLSTATE 40P01 occurs, confirm commits, and
// change password fails the compare-and-swap with ErrInvalidCredentials.
func TestIntegration_ConfirmPasswordReset_ConcurrentWithChangePassword(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)

	now := testNow()
	prior := now.Add(-time.Hour)
	confirmAt := now
	changeAt := now.Add(time.Second)

	user := createUser(ctx, t, pool)
	seedIntegrationPassword(ctx, t, pool, user.ID, fixtureIntegrationCurrentPassword, prior)
	liveRefresh := newStoredRefreshToken(ctx, t, pool, user.ID, uuid.New(), merchant.ID)
	resetPlain, resetTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, prior, now.Add(passwordResetTTL))
	setupTok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordSetup, prior, now.Add(passwordResetTTL))

	claimed := make(chan struct{})
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }

	confirmUC := newIntegrationConfirmResetUC(t, &gatedCredentialTransactor{
		inner:   pgstore.NewCredentialTransactor(pool),
		claimed: claimed,
		release: releaseCh,
	}, confirmAt)
	changeUC, err := application.NewChangePasswordUseCase(application.ChangePasswordDeps{
		Users:      pgstore.NewUsersRepo(pool),
		Transactor: pgstore.NewCredentialTransactor(pool),
		Hasher:     integrationPHCHasher{},
		Clock:      integrationFixedClock{now: changeAt},
	})
	if err != nil {
		t.Fatalf("NewChangePasswordUseCase: %v", err)
	}

	var confirmErr error
	confirmDone := make(chan struct{})
	go func() {
		defer close(confirmDone)
		confirmErr = confirmUC.Execute(ctx, application.ConfirmPasswordResetInput{
			Token: resetPlain, NewPassword: fixtureIntegrationNewPassword,
		})
	}()
	t.Cleanup(func() {
		release()
		<-confirmDone
	})

	waitGateSignal(t, ctx, claimed, "confirm claim")

	var changeErr error
	changeDone := make(chan struct{})
	go func() {
		defer close(changeDone)
		changeErr = changeUC.Execute(ctx, application.ChangePasswordInput{
			UserID:          user.ID,
			CurrentPassword: fixtureIntegrationCurrentPassword,
			NewPassword:     fixtureIntegrationAltPassword,
		})
	}()
	t.Cleanup(func() {
		release()
		<-changeDone
	})

	select {
	case <-changeDone:
		t.Fatalf("change password finished while confirm held the advisory lock (err = %v)", changeErr)
	case <-time.After(lockWait):
	}

	release()
	<-confirmDone
	<-changeDone

	requireNoDeadlock(t, confirmErr)
	requireNoDeadlock(t, changeErr)
	if confirmErr != nil {
		t.Fatalf("confirm reset: %v", confirmErr)
	}
	requireErrorIs(t, "change password after confirm", changeErr, domain.ErrInvalidCredentials)

	wantHash, err := (integrationPHCHasher{}).Hash(fixtureIntegrationNewPassword)
	if err != nil {
		t.Fatalf("hash expected password: %v", err)
	}
	gotUser := storedUser(ctx, t, pool, user.ID)
	if gotUser.PasswordHash != wantHash {
		t.Fatal("password_hash did not match confirm")
	}
	requireTimeEqual(t, "password_changed_at", gotUser.PasswordChangedAt, confirmAt)
	requireTimeEqual(t, "reset token used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, resetTok.TokenHash).UsedAt, confirmAt)
	requireTimeEqual(t, "setup token used_at", storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, setupTok.TokenHash).UsedAt, confirmAt)
	requireTimeEqual(t, "revoked refresh token", loadRefreshToken(ctx, t, pool, liveRefresh.TokenHash).RevokedAt, confirmAt)
}
