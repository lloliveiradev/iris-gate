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

// passwordResetLockNamespace is the advisory-lock namespace for unused
// password_reset tokens of one user. It is not the refresh-token session
// namespace, so a reset does not take that lock. The key is derived from the
// user id and is the same in every process.
const passwordResetLockNamespace = "identity.user_tokens.password_reset"

func (r *UserTokensRepo) lockPasswordTokensTx(ctx context.Context, userID uuid.UUID, now time.Time) (pgx.Tx, time.Time, error) {
	now = clockInstant(now)
	if now.IsZero() {
		return nil, time.Time{}, fmt.Errorf("%w: now required", domain.ErrValidation)
	}
	if userID == uuid.Nil {
		return nil, time.Time{}, fmt.Errorf("%w: user_id required", domain.ErrValidation)
	}
	pgTx, ok := r.db.(pgx.Tx)
	if !ok || pgTx == nil {
		return nil, time.Time{}, fmt.Errorf("%w: password reset lock", application.ErrCredentialTxRequired)
	}
	if _, err := pgTx.Exec(ctx, lockExclusiveSQL, advisoryLockKey(passwordResetLockNamespace, userID)); err != nil {
		return nil, time.Time{}, fmt.Errorf("lock password reset tokens: %w", err)
	}
	return pgTx, now, nil
}

// RetireUnusedPasswordResets marks used_at on every unused password_reset
// token of the user. Tokens of any other purpose stay unused, and a
// password_reset token that already has used_at keeps that value. now is
// truncated to microseconds. A zero now, or a nil user id, answers
// domain.ErrValidation and writes nothing.
//
// The repo must be the one built on the open transaction. The method takes
// pg_advisory_xact_lock on the user before the update and holds it until that
// transaction ends, so a second reset of the same user waits, sees the first
// token, and retires it before inserting another. On a pool the lock would
// release at the end of this statement, so a caller that is not a transaction
// answers application.ErrCredentialTxRequired and writes nothing.
func (r *UserTokensRepo) RetireUnusedPasswordResets(ctx context.Context, userID uuid.UUID, now time.Time) error {
	pgTx, at, err := r.lockPasswordTokensTx(ctx, userID, now)
	if err != nil {
		return err
	}
	const q = `UPDATE user_tokens
		SET used_at = $3
		WHERE user_id = $1 AND purpose = $2 AND used_at IS NULL`
	if _, err := pgTx.Exec(ctx, q, userID, string(domain.UserTokenPasswordReset), at); err != nil {
		return fmt.Errorf("retire password reset tokens: %w", err)
	}
	return nil
}

// RetireUnusedPasswordTokens marks used_at on every unused password_reset and
// password_setup token of the user. Tokens of any other purpose, including
// email_verification, stay unused, and a token that already has used_at keeps
// that value. now is truncated to microseconds. A zero now, or a nil user id,
// answers domain.ErrValidation and writes nothing.
//
// The repo must be the one built on the open transaction. The method takes the
// user's password-reset advisory lock before the update and holds it until
// that transaction ends, serializing with RetireUnusedPasswordResets. On a
// pool the lock would release at the end of this statement, so a caller that
// is not a transaction answers application.ErrCredentialTxRequired and writes
// nothing.
func (r *UserTokensRepo) RetireUnusedPasswordTokens(ctx context.Context, userID uuid.UUID, now time.Time) error {
	pgTx, at, err := r.lockPasswordTokensTx(ctx, userID, now)
	if err != nil {
		return err
	}
	const q = `UPDATE user_tokens
		SET used_at = $4
		WHERE user_id = $1 AND purpose IN ($2, $3) AND used_at IS NULL`
	if _, err := pgTx.Exec(ctx, q, userID, string(domain.UserTokenPasswordReset), string(domain.UserTokenPasswordSetup), at); err != nil {
		return fmt.Errorf("retire password tokens: %w", err)
	}
	return nil
}

// PasswordResetTransactor implements application.PasswordResetTransactor.
type PasswordResetTransactor struct{ db credentialBeginner }

// NewPasswordResetTransactor returns a PasswordResetTransactor on db. db is a
// pool: it must start a transaction at READ COMMITTED, which pgx.Tx cannot do.
func NewPasswordResetTransactor(db credentialBeginner) *PasswordResetTransactor {
	return &PasswordResetTransactor{db: db}
}

// InPasswordResetTx commits when fn returns nil and rolls back otherwise.
// Tokens is the user-token repo bound to that transaction, so retiring unused
// password_reset tokens and inserting the new one commit together.
func (c *PasswordResetTransactor) InPasswordResetTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.PasswordResetTx) error,
) error {
	err := pgx.BeginTxFunc(ctx, c.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(pgTx pgx.Tx) error {
		return fn(ctx, application.PasswordResetTx{
			Tokens: NewUserTokensRepo(pgTx),
		})
	})
	if err != nil {
		return fmt.Errorf("password reset transaction: %w", err)
	}
	return nil
}

// The adapters must keep satisfying the ports the use cases call.
var (
	_ application.PasswordResetTransactor = (*PasswordResetTransactor)(nil)
	_ application.PasswordResetTokenStore = (*UserTokensRepo)(nil)
	_ application.PasswordTokenRetirer    = (*UserTokensRepo)(nil)
	_ application.UserByEmail             = (*UsersRepo)(nil)
	_ application.UserByID                = (*UsersRepo)(nil)
)
