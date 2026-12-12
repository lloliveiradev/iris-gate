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

// RetireUnusedPasswordResets marks used_at on every unused password_reset
// token of the user. Tokens of any other purpose stay unused, and a
// password_reset token that already has used_at keeps that value. now is
// truncated to microseconds. A zero now, or a nil user id, answers
// domain.ErrValidation and writes nothing.
//
// The repo must be the one built on the password-reset transaction. On a pool
// this statement would commit by itself, ahead of the insert of the new token.
func (r *UserTokensRepo) RetireUnusedPasswordResets(ctx context.Context, userID uuid.UUID, now time.Time) error {
	now = clockInstant(now)
	if now.IsZero() {
		return fmt.Errorf("%w: now required", domain.ErrValidation)
	}
	if userID == uuid.Nil {
		return fmt.Errorf("%w: user_id required", domain.ErrValidation)
	}
	const q = `UPDATE user_tokens
		SET used_at = $3
		WHERE user_id = $1 AND purpose = $2 AND used_at IS NULL`
	if _, err := r.db.Exec(ctx, q, userID, string(domain.UserTokenPasswordReset), now); err != nil {
		return fmt.Errorf("retire password reset tokens: %w", err)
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
	_ application.UserByEmail             = (*UsersRepo)(nil)
	_ application.UserByID                = (*UsersRepo)(nil)
)
