//go:build integration

package pgstore_test

import (
	"context"
	"errors"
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
	fixtureIntegrationPHCPrefix       = "$argon2id$"
	fixtureIntegrationTokenPrefix     = "fixture-integration-token-"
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
