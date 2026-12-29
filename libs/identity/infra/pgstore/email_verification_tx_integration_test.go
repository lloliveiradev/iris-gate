//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Email-verification resend transaction and concurrency integration tests
// (task 08.7j). They share the database setup and helpers of
// repositories_integration_test.go, credential_integration_test.go and
// membership_integration_test.go.

const (
	fixtureEmailVerifyURLBase  = "https://app.example.test/en/verify-email"
	fixtureEmailVerifySubject  = "Verify email"
	fixtureEmailVerifyBody     = "verify"
	concurrentResends          = 8
	emailVerificationRaceCount = 6

	setUserVerifiedAtSQL = `UPDATE users SET email_verified_at = $2 WHERE id = $1`
)

// errEmailVerificationTestRollback aborts an email-verification transaction on purpose.
var errEmailVerificationTestRollback = errors.New("roll back the email verification transaction")

func integrationVerifyMessage(to, _ string, _ time.Time, _ string) (application.Message, error) {
	return application.Message{
		To:      to,
		Subject: fixtureEmailVerifySubject,
		Text:    fixtureEmailVerifyBody,
	}, nil
}

// integrationUniqueTokens generates unique fake tokens across concurrent
// goroutines and records every plaintext issued.
type integrationUniqueTokens struct {
	mu     sync.Mutex
	issued []string
}

func (g *integrationUniqueTokens) NewOpaqueToken() (string, error) {
	tok := fixtureIntegrationTokenPrefix + uuid.NewString()
	g.mu.Lock()
	g.issued = append(g.issued, tok)
	g.mu.Unlock()
	return tok, nil
}

func (g *integrationUniqueTokens) all() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, len(g.issued))
	copy(out, g.issued)
	return out
}

// gatedEmailVerificationTransactor pauses ResendVerificationUseCase inside its
// open transaction immediately after RetireUnusedEmailVerifications has taken
// the user's advisory lock and retired existing email_verification tokens,
// before GetByIDForShare, Create and commit.
type gatedEmailVerificationTransactor struct {
	inner   application.EmailVerificationTransactor
	retired chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (g *gatedEmailVerificationTransactor) InEmailVerificationTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.EmailVerificationTx) error,
) error {
	return g.inner.InEmailVerificationTx(ctx, func(ctx context.Context, tx application.EmailVerificationTx) error {
		tx.Tokens = &gatedEmailVerificationStore{inner: tx.Tokens, gate: g}
		return fn(ctx, tx)
	})
}

type gatedEmailVerificationStore struct {
	inner application.EmailVerificationTokenStore
	gate  *gatedEmailVerificationTransactor
}

func (s *gatedEmailVerificationStore) RetireUnusedEmailVerifications(ctx context.Context, userID uuid.UUID, now time.Time) error {
	if err := s.inner.RetireUnusedEmailVerifications(ctx, userID, now); err != nil {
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

func (s *gatedEmailVerificationStore) Create(ctx context.Context, token domain.UserToken) error {
	return s.inner.Create(ctx, token)
}

// gatedVerifyHasher pauses Verify once, simulating the Argon2id timing-parity
// window between GetByEmail and InEmailVerificationTx.
type gatedVerifyHasher struct {
	entered chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (h *gatedVerifyHasher) Hash(secret string) (string, error) {
	return (integrationPHCHasher{}).Hash(secret)
}

func (h *gatedVerifyHasher) Verify(secret, hash string) (bool, error) {
	h.once.Do(func() { close(h.entered) })
	<-h.release
	return (integrationPHCHasher{}).Verify(secret, hash)
}

func newIntegrationResendUC(
	t *testing.T,
	pool *pgxpool.Pool,
	txer application.EmailVerificationTransactor,
	hasher application.Hasher,
	mail application.Mailer,
	tokens application.OpaqueTokenGen,
	now time.Time,
) *application.ResendVerificationUseCase {
	t.Helper()
	uc, err := application.NewResendVerificationUseCase(application.ResendVerificationDeps{
		Users:         pgstore.NewUsersRepo(pool),
		Tx:            txer,
		Hasher:        hasher,
		Mail:          mail,
		Tokens:        tokens,
		IDs:           application.UUIDGen{},
		Clock:         integrationFixedClock{now: now},
		Render:        integrationVerifyMessage,
		VerifyURLBase: fixtureEmailVerifyURLBase,
		Logger:        slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewResendVerificationUseCase: %v", err)
	}
	return uc
}

func newIntegrationVerifyEmailUC(t *testing.T, txer application.CredentialTransactor, now time.Time) *application.VerifyEmailUseCase {
	t.Helper()
	uc, err := application.NewVerifyEmailUseCase(application.VerifyEmailDeps{
		Transactor: txer,
		Clock:      integrationFixedClock{now: now},
	})
	if err != nil {
		t.Fatalf("NewVerifyEmailUseCase: %v", err)
	}
	return uc
}

type emailVerifyTokenRow struct {
	hash   string
	usedAt *time.Time
}

func listEmailVerificationTokens(ctx context.Context, t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) []emailVerifyTokenRow {
	t.Helper()
	rows, err := pool.Query(
		ctx,
		`SELECT token_hash, used_at FROM user_tokens WHERE user_id = $1 AND purpose = $2`,
		userID, string(domain.UserTokenEmailVerification),
	)
	if err != nil {
		t.Fatalf("list email_verification tokens: %v", err)
	}
	defer rows.Close()
	var out []emailVerifyTokenRow
	for rows.Next() {
		var r emailVerifyTokenRow
		if err := rows.Scan(&r.hash, &r.usedAt); err != nil {
			t.Fatalf("scan user_token: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate user_tokens: %v", err)
	}
	return out
}

func requireNoUserToken(ctx context.Context, t *testing.T, pool *pgxpool.Pool, purpose domain.UserTokenPurpose, hash string) {
	t.Helper()
	_, err := pgstore.NewUserTokensRepo(pool).GetByTokenHash(ctx, purpose, hash)
	requireErrorIs(t, "expected absent token", err, domain.ErrUserTokenNotFound)
}

// TestIntegration_EmailVerificationTx_RetireAndInsertCommitAndRollback verifies
// real Postgres SQL for InEmailVerificationTx: retiring only unused
// email_verification rows for that user, locking the user FOR SHARE, committing
// atomically, and rolling back every write on callback error.
func TestIntegration_EmailVerificationTx_RetireAndInsertCommitAndRollback(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)

	t.Run("commit", func(t *testing.T) {
		now := testNow()
		prior := now.Add(-time.Hour)
		user := createUser(ctx, t, pool)
		other := createUser(ctx, t, pool)

		priorUnused := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, prior, now.Add(domain.EmailVerificationTTL))
		priorSpent := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, prior, now.Add(domain.EmailVerificationTTL))
		if _, err := claimToken(ctx, t, pool, domain.UserTokenEmailVerification, priorSpent.TokenHash, prior); err != nil {
			t.Fatalf("claim prior spent token: %v", err)
		}
		resetTok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, prior, now.Add(passwordResetTTL))
		setupTok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordSetup, prior, now.Add(passwordResetTTL))
		otherVerify := insertUserToken(ctx, t, pool, other.ID, domain.UserTokenEmailVerification, prior, now.Add(domain.EmailVerificationTTL))

		fresh, err := domain.NewUserToken(
			uuid.New(), user.ID, domain.UserTokenEmailVerification,
			uniqueTokenHash(), now.Add(domain.EmailVerificationTTL), now,
		)
		if err != nil {
			t.Fatalf("NewUserToken: %v", err)
		}

		err = pgstore.NewEmailVerificationTransactor(pool).InEmailVerificationTx(ctx, func(ctx context.Context, tx application.EmailVerificationTx) error {
			if err := tx.Tokens.RetireUnusedEmailVerifications(ctx, user.ID, now); err != nil {
				return err
			}
			locked, err := tx.Users.GetByIDForShare(ctx, user.ID)
			if err != nil {
				return err
			}
			requireEqual(t, "locked user", locked, user)
			return tx.Tokens.Create(ctx, fresh)
		})
		if err != nil {
			t.Fatalf("InEmailVerificationTx commit: %v", err)
		}

		requireTimeEqual(t, "prior unused used_at", storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, priorUnused.TokenHash).UsedAt, now)
		requireTimeEqual(t, "prior spent used_at", storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, priorSpent.TokenHash).UsedAt, prior)
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, fresh.TokenHash))
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, resetTok.TokenHash))
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordSetup, setupTok.TokenHash))
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, otherVerify.TokenHash))
	})

	t.Run("rollback", func(t *testing.T) {
		now := testNow()
		prior := now.Add(-time.Hour)
		user := createUser(ctx, t, pool)
		priorUnused := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, prior, now.Add(domain.EmailVerificationTTL))

		fresh, err := domain.NewUserToken(
			uuid.New(), user.ID, domain.UserTokenEmailVerification,
			uniqueTokenHash(), now.Add(domain.EmailVerificationTTL), now,
		)
		if err != nil {
			t.Fatalf("NewUserToken: %v", err)
		}

		err = pgstore.NewEmailVerificationTransactor(pool).InEmailVerificationTx(ctx, func(ctx context.Context, tx application.EmailVerificationTx) error {
			if err := tx.Tokens.RetireUnusedEmailVerifications(ctx, user.ID, now); err != nil {
				return err
			}
			if _, err := tx.Users.GetByIDForShare(ctx, user.ID); err != nil {
				return err
			}
			if err := tx.Tokens.Create(ctx, fresh); err != nil {
				return err
			}
			return errEmailVerificationTestRollback
		})
		requireErrorIs(t, "rollback", err, errEmailVerificationTestRollback)

		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, priorUnused.TokenHash))
		requireNoUserToken(ctx, t, pool, domain.UserTokenEmailVerification, fresh.TokenHash)
	})

	// FOR SHARE blocks concurrent updates to status and email_verified_at
	// (FOR NO KEY UPDATE) while allowing FK checks (FOR KEY SHARE) and other
	// FOR SHARE readers without waiting.
	t.Run("user FOR SHARE lock", func(t *testing.T) {
		now := testNow()
		user := createUser(ctx, t, pool)
		merchant := createMerchant(ctx, t, pool)

		err := pgstore.NewEmailVerificationTransactor(pool).InEmailVerificationTx(ctx, func(ctx context.Context, tx application.EmailVerificationTx) error {
			locked, err := tx.Users.GetByIDForShare(ctx, user.ID)
			if err != nil {
				return err
			}
			requireEqual(t, "locked user", locked, user)

			for _, change := range []struct {
				name string
				sql  string
				arg  any
			}{
				{"disable", setUserStatusSQL, string(domain.UserDisabled)},
				{"verify email", setUserVerifiedAtSQL, now},
			} {
				waitCtx, cancel := context.WithTimeout(ctx, membershipLockBlock)
				_, execErr := pool.Exec(waitCtx, change.sql, user.ID, change.arg)
				cancel()
				if !errorIsLockWaitCanceled(execErr) {
					t.Errorf("%s = %v, want it to stay blocked behind FOR SHARE", change.name, execErr)
				}
			}

			// Concurrent FK reference (FOR KEY SHARE) does not block.
			fkCtx, cancelFK := context.WithTimeout(ctx, membershipLockWait)
			defer cancelFK()
			createMembership(fkCtx, t, pgstore.NewMembershipsRepo(pool), merchant.ID, user.ID, domain.RoleViewer)

			// A second FOR SHARE reader on the same user does not block either.
			shareCtx, cancelShare := context.WithTimeout(ctx, membershipLockWait)
			defer cancelShare()
			err = pgstore.NewEmailVerificationTransactor(pool).InEmailVerificationTx(shareCtx, func(ctx context.Context, otherTx application.EmailVerificationTx) error {
				again, err := otherTx.Users.GetByIDForShare(ctx, user.ID)
				if err != nil {
					return err
				}
				requireEqual(t, "concurrent FOR SHARE read", again, user)
				return nil
			})
			if err != nil {
				t.Errorf("concurrent FOR SHARE blocked or failed: %v", err)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("InEmailVerificationTx: %v", err)
		}

		if _, err := pool.Exec(ctx, setUserStatusSQL, user.ID, string(domain.UserDisabled)); err != nil {
			t.Fatalf("disable after FOR SHARE released: %v", err)
		}
	})
}

// TestIntegration_ResendVerification_ConcurrentResendsLeaveOneUnusedToken checks
// that the per-user advisory lock serializes concurrent resends in Postgres so
// every resend succeeds and exactly one unused email_verification token remains.
func TestIntegration_ResendVerification_ConcurrentResendsLeaveOneUnusedToken(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)

	t.Run("advisory lock serializes two resends", func(t *testing.T) {
		now := testNow()
		prior := now.Add(-time.Hour)
		firstAt := now
		secondAt := now.Add(time.Second)

		user := createUser(ctx, t, pool)
		_, priorTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, prior, now.Add(domain.EmailVerificationTTL))
		firstPlain := fixtureIntegrationTokenPrefix + uuid.NewString()
		secondPlain := fixtureIntegrationTokenPrefix + uuid.NewString()

		retired := make(chan struct{})
		releaseCh := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseCh) }) }

		mail1 := make(chan struct{})
		mail2 := make(chan struct{})
		firstUC := newIntegrationResendUC(
			t, pool,
			&gatedEmailVerificationTransactor{
				inner:   pgstore.NewEmailVerificationTransactor(pool),
				retired: retired,
				release: releaseCh,
			},
			integrationPHCHasher{},
			&integrationSignalingMailer{sent: mail1},
			integrationStaticTokens{token: firstPlain},
			firstAt,
		)
		secondUC := newIntegrationResendUC(
			t, pool,
			pgstore.NewEmailVerificationTransactor(pool),
			integrationPHCHasher{},
			&integrationSignalingMailer{sent: mail2},
			integrationStaticTokens{token: secondPlain},
			secondAt,
		)

		var firstErr error
		firstDone := make(chan struct{})
		go func() {
			defer close(firstDone)
			firstErr = firstUC.Execute(ctx, application.ResendVerificationInput{Email: user.Email})
		}()
		t.Cleanup(func() {
			release()
			<-firstDone
		})

		waitGateSignal(t, ctx, retired, "first resend retire")

		var secondErr error
		secondDone := make(chan struct{})
		go func() {
			defer close(secondDone)
			secondErr = secondUC.Execute(ctx, application.ResendVerificationInput{Email: user.Email})
		}()
		t.Cleanup(func() {
			release()
			<-secondDone
		})

		select {
		case <-secondDone:
			t.Fatalf("second resend finished while first held the advisory lock (err = %v)", secondErr)
		case <-time.After(lockWait):
		}

		release()
		<-firstDone
		<-secondDone

		requireNoDeadlock(t, firstErr)
		requireNoDeadlock(t, secondErr)
		if firstErr != nil || secondErr != nil {
			t.Fatalf("errs = (%v, %v), want both nil", firstErr, secondErr)
		}
		waitGateSignal(t, ctx, mail1, "first resend mail")
		waitGateSignal(t, ctx, mail2, "second resend mail")

		requireTimeEqual(t, "prior token used_at", storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, priorTok.TokenHash).UsedAt, firstAt)
		requireTimeEqual(t, "first issued token used_at", storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, application.HashUserToken(firstPlain)).UsedAt, secondAt)
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, application.HashUserToken(secondPlain)))
	})

	t.Run("parallel burst leaves one usable token", func(t *testing.T) {
		now := testNow()
		prior := now.Add(-time.Hour)
		user := createUser(ctx, t, pool)
		other := createUser(ctx, t, pool)

		priorPlain, priorTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, prior, now.Add(domain.EmailVerificationTTL))
		resetTok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenPasswordReset, prior, now.Add(passwordResetTTL))
		otherVerify := insertUserToken(ctx, t, pool, other.ID, domain.UserTokenEmailVerification, prior, now.Add(domain.EmailVerificationTTL))

		tokenGen := &integrationUniqueTokens{}
		var mailsSent atomic.Int32
		allMails := make(chan struct{})
		mailerCounter := &countingIntegrationMailer{
			want: concurrentResends,
			sent: &mailsSent,
			done: allMails,
		}
		uc := newIntegrationResendUC(
			t, pool,
			pgstore.NewEmailVerificationTransactor(pool),
			integrationPHCHasher{},
			mailerCounter,
			tokenGen,
			now,
		)

		errs := make([]error, concurrentResends)
		fns := make([]func(), concurrentResends)
		for i := range concurrentResends {
			fns[i] = func() {
				errs[i] = uc.Execute(ctx, application.ResendVerificationInput{Email: user.Email})
			}
		}
		releaseTogether(fns...)

		for i, err := range errs {
			requireNoDeadlock(t, err)
			if err != nil {
				t.Fatalf("resend %d: %v", i, err)
			}
		}
		waitGateSignal(t, ctx, allMails, "all concurrent resend mails")

		rows := listEmailVerificationTokens(ctx, t, pool, user.ID)
		if len(rows) != 1+concurrentResends {
			t.Fatalf("email_verification rows = %d, want %d", len(rows), 1+concurrentResends)
		}
		var unusedHash string
		var unusedCount int
		for _, r := range rows {
			if r.usedAt == nil {
				unusedCount++
				unusedHash = r.hash
			}
		}
		if unusedCount != 1 {
			t.Fatalf("unused email_verification rows = %d, want exactly 1", unusedCount)
		}
		if storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, priorTok.TokenHash).UsedAt == nil {
			t.Fatal("prior verification token was not retired")
		}
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenPasswordReset, resetTok.TokenHash))
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, otherVerify.TokenHash))

		// Only the one remaining unused token verifies the user; the prior and
		// all retired tokens answer ErrInvalidCredentials.
		verifyUC := newIntegrationVerifyEmailUC(t, pgstore.NewCredentialTransactor(pool), now.Add(time.Second))
		requireErrorIs(t, "verify prior token", verifyUC.Execute(ctx, application.VerifyEmailInput{Token: priorPlain}), domain.ErrInvalidCredentials)
		var winnerPlain string
		for _, plain := range tokenGen.all() {
			if application.HashUserToken(plain) == unusedHash {
				winnerPlain = plain
				continue
			}
			requireErrorIs(t, "verify retired token", verifyUC.Execute(ctx, application.VerifyEmailInput{Token: plain}), domain.ErrInvalidCredentials)
		}
		if winnerPlain == "" {
			t.Fatal("unused hash did not match any issued plaintext")
		}
		if err := verifyUC.Execute(ctx, application.VerifyEmailInput{Token: winnerPlain}); err != nil {
			t.Fatalf("verify winning token: %v", err)
		}
		requireTimeEqual(t, "email_verified_at", storedUser(ctx, t, pool, user.ID).EmailVerifiedAt, now.Add(time.Second))
	})
}

type countingIntegrationMailer struct {
	want int32
	sent *atomic.Int32
	done chan struct{}
	once sync.Once
}

func (m *countingIntegrationMailer) Send(_ context.Context, msg application.Message) error {
	if err := application.ValidateMessage(msg); err != nil {
		return err
	}
	if m.sent.Add(1) >= m.want {
		m.once.Do(func() { close(m.done) })
	}
	return nil
}

// TestIntegration_ResendVerification_ConcurrentWithVerifyEmail forces both
// deterministic interleavings and a parallel race between ResendVerification
// and VerifyEmail for the same user on Postgres. Both flows lock user_tokens
// before users, so Postgres never reports SQLSTATE 40P01 and resend never
// mints or emails a token after verification commits.
func TestIntegration_ResendVerification_ConcurrentWithVerifyEmail(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)

	t.Run("verify claims first, resend waits and mints no token", func(t *testing.T) {
		now := testNow()
		prior := now.Add(-time.Hour)
		verifyAt := now
		resendAt := now.Add(time.Second)

		user := createUser(ctx, t, pool)
		priorPlain, priorTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, prior, now.Add(domain.EmailVerificationTTL))
		issuedPlain := fixtureIntegrationTokenPrefix + uuid.NewString()

		claimed := make(chan struct{})
		releaseCh := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseCh) }) }

		verifyUC := newIntegrationVerifyEmailUC(t, &gatedCredentialTransactor{
			inner:   pgstore.NewCredentialTransactor(pool),
			claimed: claimed,
			release: releaseCh,
		}, verifyAt)
		mail := application.NewFakeMailer()
		resendUC := newIntegrationResendUC(
			t, pool,
			pgstore.NewEmailVerificationTransactor(pool),
			integrationPHCHasher{},
			mail,
			integrationStaticTokens{token: issuedPlain},
			resendAt,
		)

		var verifyErr error
		verifyDone := make(chan struct{})
		go func() {
			defer close(verifyDone)
			verifyErr = verifyUC.Execute(ctx, application.VerifyEmailInput{Token: priorPlain})
		}()
		t.Cleanup(func() {
			release()
			<-verifyDone
		})

		waitGateSignal(t, ctx, claimed, "verify claim")

		var resendErr error
		resendDone := make(chan struct{})
		go func() {
			defer close(resendDone)
			resendErr = resendUC.Execute(ctx, application.ResendVerificationInput{Email: user.Email})
		}()
		t.Cleanup(func() {
			release()
			<-resendDone
		})

		select {
		case <-resendDone:
			t.Fatalf("resend finished while verify held the user_tokens row lock (err = %v)", resendErr)
		case <-time.After(lockWait):
		}

		release()
		<-verifyDone
		<-resendDone

		requireNoDeadlock(t, verifyErr)
		requireNoDeadlock(t, resendErr)
		if verifyErr != nil {
			t.Fatalf("verify email: %v", verifyErr)
		}
		if resendErr != nil {
			t.Fatalf("resend verification: %v", resendErr)
		}

		requireTimeEqual(t, "email_verified_at", storedUser(ctx, t, pool, user.ID).EmailVerifiedAt, verifyAt)
		requireTimeEqual(t, "prior token used_at", storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, priorTok.TokenHash).UsedAt, verifyAt)
		requireNoUserToken(ctx, t, pool, domain.UserTokenEmailVerification, application.HashUserToken(issuedPlain))
		rows := listEmailVerificationTokens(ctx, t, pool, user.ID)
		if len(rows) != 1 || rows[0].usedAt == nil {
			t.Fatalf("email_verification rows = %+v, want only the claimed token", rows)
		}
		if len(mail.Messages()) != 0 {
			t.Fatalf("mails sent = %d, want 0 after verification", len(mail.Messages()))
		}
	})

	t.Run("resend retires first, verify waits and answers ErrInvalidCredentials", func(t *testing.T) {
		now := testNow()
		prior := now.Add(-time.Hour)
		resendAt := now
		verifyAt := now.Add(time.Second)

		user := createUser(ctx, t, pool)
		priorPlain, priorTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, prior, now.Add(domain.EmailVerificationTTL))
		issuedPlain := fixtureIntegrationTokenPrefix + uuid.NewString()

		retired := make(chan struct{})
		releaseCh := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseCh) }) }

		mailSent := make(chan struct{})
		resendUC := newIntegrationResendUC(
			t, pool,
			&gatedEmailVerificationTransactor{
				inner:   pgstore.NewEmailVerificationTransactor(pool),
				retired: retired,
				release: releaseCh,
			},
			integrationPHCHasher{},
			&integrationSignalingMailer{sent: mailSent},
			integrationStaticTokens{token: issuedPlain},
			resendAt,
		)
		verifyUC := newIntegrationVerifyEmailUC(t, pgstore.NewCredentialTransactor(pool), verifyAt)

		var resendErr error
		resendDone := make(chan struct{})
		go func() {
			defer close(resendDone)
			resendErr = resendUC.Execute(ctx, application.ResendVerificationInput{Email: user.Email})
		}()
		t.Cleanup(func() {
			release()
			<-resendDone
		})

		waitGateSignal(t, ctx, retired, "resend retire")

		var verifyErr error
		verifyDone := make(chan struct{})
		go func() {
			defer close(verifyDone)
			verifyErr = verifyUC.Execute(ctx, application.VerifyEmailInput{Token: priorPlain})
		}()
		t.Cleanup(func() {
			release()
			<-verifyDone
		})

		select {
		case <-verifyDone:
			t.Fatalf("verify finished while resend held the user_tokens row lock (err = %v)", verifyErr)
		case <-time.After(lockWait):
		}

		release()
		<-resendDone
		<-verifyDone

		requireNoDeadlock(t, resendErr)
		requireNoDeadlock(t, verifyErr)
		if resendErr != nil {
			t.Fatalf("resend verification: %v", resendErr)
		}
		requireErrorIs(t, "verify after resend retired token", verifyErr, domain.ErrInvalidCredentials)
		waitGateSignal(t, ctx, mailSent, "resend mail")

		if storedUser(ctx, t, pool, user.ID).EmailVerifiedAt != nil {
			t.Fatal("refused verify marked the email verified")
		}
		requireTimeEqual(t, "prior token used_at", storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, priorTok.TokenHash).UsedAt, resendAt)
		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, application.HashUserToken(issuedPlain)))
	})

	t.Run("parallel race", func(t *testing.T) {
		for round := range emailVerificationRaceCount {
			now := testNow()
			verifyAt := now
			resendAt := now.Add(time.Millisecond)

			user := createUser(ctx, t, pool)
			priorPlain, priorTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, now.Add(-time.Minute), now.Add(domain.EmailVerificationTTL))
			issuedPlain := fixtureIntegrationTokenPrefix + uuid.NewString()

			mail := application.NewFakeMailer()
			resendUC := newIntegrationResendUC(
				t, pool,
				pgstore.NewEmailVerificationTransactor(pool),
				integrationPHCHasher{},
				mail,
				integrationStaticTokens{token: issuedPlain},
				resendAt,
			)
			verifyUC := newIntegrationVerifyEmailUC(t, pgstore.NewCredentialTransactor(pool), verifyAt)

			var verifyErr, resendErr error
			releaseTogether(
				func() { verifyErr = verifyUC.Execute(ctx, application.VerifyEmailInput{Token: priorPlain}) },
				func() { resendErr = resendUC.Execute(ctx, application.ResendVerificationInput{Email: user.Email}) },
			)
			requireNoDeadlock(t, verifyErr)
			requireNoDeadlock(t, resendErr)
			if resendErr != nil {
				t.Fatalf("round %d: resend = %v, want nil", round, resendErr)
			}

			switch {
			case verifyErr == nil:
				requireTimeEqual(t, "email_verified_at", storedUser(ctx, t, pool, user.ID).EmailVerifiedAt, verifyAt)
				requireTimeEqual(t, "prior token used_at", storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, priorTok.TokenHash).UsedAt, verifyAt)
				requireNoUserToken(ctx, t, pool, domain.UserTokenEmailVerification, application.HashUserToken(issuedPlain))
				if len(mail.Messages()) != 0 {
					t.Fatalf("round %d: sent %d mails after verification", round, len(mail.Messages()))
				}
			case errors.Is(verifyErr, domain.ErrInvalidCredentials):
				if storedUser(ctx, t, pool, user.ID).EmailVerifiedAt != nil {
					t.Fatalf("round %d: email was verified after resend won", round)
				}
				requireTimeEqual(t, "prior token used_at", storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, priorTok.TokenHash).UsedAt, resendAt)
				requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, application.HashUserToken(issuedPlain)))
			default:
				t.Fatalf("round %d: verify = %v, want nil or ErrInvalidCredentials", round, verifyErr)
			}
		}
	})
}

// TestIntegration_ResendVerification_TOCTOUDisableAndVerify covers the windows
// where the user is still active and unverified on GetByEmail, then becomes
// disabled or verified before the locked re-read inside InEmailVerificationTx.
func TestIntegration_ResendVerification_TOCTOUDisableAndVerify(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)

	t.Run("uncommitted disable blocks GetByIDForShare and rolls back resend", func(t *testing.T) {
		now := testNow()
		prior := now.Add(-time.Hour)
		user := createUser(ctx, t, pool)
		priorTok := insertUserToken(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, prior, now.Add(domain.EmailVerificationTTL))
		issuedPlain := fixtureIntegrationTokenPrefix + uuid.NewString()

		holder, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin holder: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if _, err := holder.Exec(ctx, setUserStatusSQL, user.ID, string(domain.UserDisabled)); err != nil {
			t.Fatalf("disable in holder: %v", err)
		}

		mail := application.NewFakeMailer()
		resendUC := newIntegrationResendUC(
			t, pool,
			pgstore.NewEmailVerificationTransactor(pool),
			integrationPHCHasher{},
			mail,
			integrationStaticTokens{token: issuedPlain},
			now,
		)

		resendDone := make(chan error, 1)
		go func() {
			resendDone <- resendUC.Execute(ctx, application.ResendVerificationInput{Email: user.Email})
		}()

		select {
		case err := <-resendDone:
			t.Fatalf("resend = %v before disabling transaction ended, want GetByIDForShare to wait", err)
		case <-time.After(membershipLockBlock):
		}

		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("commit disable: %v", err)
		}
		if err := <-resendDone; err != nil {
			requireNoDeadlock(t, err)
			t.Fatalf("resend = %v, want nil (202)", err)
		}

		requireUnused(t, storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, priorTok.TokenHash))
		requireNoUserToken(ctx, t, pool, domain.UserTokenEmailVerification, application.HashUserToken(issuedPlain))
		if len(mail.Messages()) != 0 {
			t.Fatalf("mails sent = %d, want 0 after disable", len(mail.Messages()))
		}
	})

	t.Run("verify commits during timing-parity work before tx opens", func(t *testing.T) {
		now := testNow()
		prior := now.Add(-time.Hour)
		user := createUser(ctx, t, pool)
		priorPlain, priorTok := insertUserTokenWithPlaintext(ctx, t, pool, user.ID, domain.UserTokenEmailVerification, prior, now.Add(domain.EmailVerificationTTL))
		issuedPlain := fixtureIntegrationTokenPrefix + uuid.NewString()

		entered := make(chan struct{})
		releaseCh := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseCh) }) }

		mail := application.NewFakeMailer()
		resendUC := newIntegrationResendUC(
			t, pool,
			pgstore.NewEmailVerificationTransactor(pool),
			&gatedVerifyHasher{entered: entered, release: releaseCh},
			mail,
			integrationStaticTokens{token: issuedPlain},
			now.Add(time.Second),
		)

		var resendErr error
		resendDone := make(chan struct{})
		go func() {
			defer close(resendDone)
			resendErr = resendUC.Execute(ctx, application.ResendVerificationInput{Email: user.Email})
		}()
		t.Cleanup(func() {
			release()
			<-resendDone
		})

		waitGateSignal(t, ctx, entered, "timing-parity hash")

		verifyUC := newIntegrationVerifyEmailUC(t, pgstore.NewCredentialTransactor(pool), now)
		if err := verifyUC.Execute(ctx, application.VerifyEmailInput{Token: priorPlain}); err != nil {
			t.Fatalf("verify email during timing parity: %v", err)
		}

		release()
		<-resendDone

		requireNoDeadlock(t, resendErr)
		if resendErr != nil {
			t.Fatalf("resend = %v, want nil (202)", resendErr)
		}
		requireTimeEqual(t, "email_verified_at", storedUser(ctx, t, pool, user.ID).EmailVerifiedAt, now)
		requireTimeEqual(t, "prior token used_at", storedUserToken(ctx, t, pool, domain.UserTokenEmailVerification, priorTok.TokenHash).UsedAt, now)
		requireNoUserToken(ctx, t, pool, domain.UserTokenEmailVerification, application.HashUserToken(issuedPlain))
		if len(mail.Messages()) != 0 {
			t.Fatalf("mails sent = %d, want 0 after verification", len(mail.Messages()))
		}
	})
}
