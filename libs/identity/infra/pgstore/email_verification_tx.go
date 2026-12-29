package pgstore

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// emailVerificationLockNamespace is the advisory-lock namespace that
// serializes the resends of one user's email_verification token. Without it,
// two concurrent resends would each retire the tokens they see and both leave
// a new one unused. VerifyEmailUseCase does not take it: it claims one row
// and then marks users.email_verified_at (user_tokens -> users). Resend keeps
// the same order (advisory lock -> user_tokens -> users FOR SHARE) so the two
// flows cannot deadlock.
const emailVerificationLockNamespace = "identity.user_tokens.email_verification"

// RetireUnusedEmailVerifications marks used_at on every unused
// email_verification token of the user. Tokens of any other purpose stay
// unused, and a token that already has used_at keeps that value. now is
// truncated to microseconds. A zero now, or a nil user id, answers
// domain.ErrValidation and writes nothing.
//
// The repo must be the one built on the open transaction. The method takes
// pg_advisory_xact_lock on the user before the update and holds it until that
// transaction ends. On a pool the lock would release at the end of the
// statement, so a caller that is not a transaction answers
// application.ErrCredentialTxRequired and writes nothing.
func (r *UserTokensRepo) RetireUnusedEmailVerifications(ctx context.Context, userID uuid.UUID, now time.Time) error {
	at := clockInstant(now)
	if at.IsZero() {
		return fmt.Errorf("%w: now required", domain.ErrValidation)
	}
	if userID == uuid.Nil {
		return fmt.Errorf("%w: user_id required", domain.ErrValidation)
	}
	pgTx, ok := r.db.(pgx.Tx)
	if !ok || pgTx == nil {
		return fmt.Errorf("%w: email verification lock", application.ErrCredentialTxRequired)
	}
	if _, err := pgTx.Exec(ctx, lockExclusiveSQL, advisoryLockKey(emailVerificationLockNamespace, userID)); err != nil {
		return fmt.Errorf("lock email verification tokens: %w", err)
	}
	const q = `UPDATE user_tokens
		SET used_at = $3
		WHERE user_id = $1 AND purpose = $2 AND used_at IS NULL`
	if _, err := pgTx.Exec(ctx, q, userID, string(domain.UserTokenEmailVerification), at); err != nil {
		return fmt.Errorf("retire email verification tokens: %w", err)
	}
	return nil
}

// EmailVerificationTransactor implements application.EmailVerificationTransactor.
type EmailVerificationTransactor struct{ db credentialBeginner }

// NewEmailVerificationTransactor returns an EmailVerificationTransactor on db.
// db is a pool: it must start a transaction at READ COMMITTED, which pgx.Tx
// cannot do.
func NewEmailVerificationTransactor(db credentialBeginner) *EmailVerificationTransactor {
	return &EmailVerificationTransactor{db: db}
}

// InEmailVerificationTx commits when fn returns nil and rolls back otherwise.
// Tokens and Users are bound to that READ COMMITTED transaction, so retiring
// earlier tokens, re-checking the user row FOR SHARE, and inserting the new
// token commit or roll back together.
func (c *EmailVerificationTransactor) InEmailVerificationTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.EmailVerificationTx) error,
) error {
	err := pgx.BeginTxFunc(ctx, c.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(pgTx pgx.Tx) error {
		return fn(ctx, application.EmailVerificationTx{
			Tokens: NewUserTokensRepo(pgTx),
			Users:  NewUsersRepo(pgTx),
		})
	})
	if err != nil {
		return fmt.Errorf("email verification transaction: %w", err)
	}
	return nil
}

// The adapters must keep satisfying the ports the use case calls.
var (
	_ application.EmailVerificationTransactor = (*EmailVerificationTransactor)(nil)
	_ application.EmailVerificationTokenStore = (*UserTokensRepo)(nil)
	_ application.EmailVerificationUserReader = (*UsersRepo)(nil)
)
