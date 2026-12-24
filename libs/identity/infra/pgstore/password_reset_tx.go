package pgstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// passwordResetLockNamespace is the advisory-lock namespace for a user's
// password tokens (both password_reset and password_setup). It serializes
// password-reset issuance, password-token confirmation, and retirement of
// unused password_reset and password_setup tokens for one user. The string
// value stays unchanged for compatibility across processes. It is not the
// refresh-token session namespace, so a reset request does not take that lock.
// The key is derived from the user id and is the same in every process.
const passwordResetLockNamespace = "identity.user_tokens.password_reset"

func lockPasswordTokens(ctx context.Context, pgTx pgx.Tx, userID uuid.UUID) error {
	if _, err := pgTx.Exec(ctx, lockExclusiveSQL, advisoryLockKey(passwordResetLockNamespace, userID)); err != nil {
		return fmt.Errorf("lock password reset tokens: %w", err)
	}
	return nil
}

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
	if err := lockPasswordTokens(ctx, pgTx, userID); err != nil {
		return nil, time.Time{}, err
	}
	return pgTx, now, nil
}

// LockPasswordTokensByHash finds the owner of a password_reset or
// password_setup token by its hash without locking the row, then takes the
// user's transaction-scoped password-reset advisory lock until the transaction
// ends. Call this before Claim in ConfirmPasswordResetUseCase so every
// password-token mutation acquires the advisory lock before any user_tokens
// row lock.
//
// No matching password_reset or password_setup row takes no lock and answers
// application.ErrPasswordTokenInvalid, matching the error Claim refusal maps
// to. The repo must be the one built on the open transaction; on a pool the
// lock would release at the end of the statement and answers
// application.ErrCredentialTxRequired.
func (r *UserTokensRepo) LockPasswordTokensByHash(ctx context.Context, tokenHash string) error {
	pgTx, ok := r.db.(pgx.Tx)
	if !ok || pgTx == nil {
		return fmt.Errorf("%w: password reset lock", application.ErrCredentialTxRequired)
	}
	// user_id and purpose never change, so the unlocked read names the right
	// lock without locking any row; Claim below still decides single use
	// against every commit made before the lock.
	const owner = `SELECT user_id FROM user_tokens
		WHERE token_hash = $1 AND purpose IN ($2, $3)`
	var userID uuid.UUID
	err := pgTx.QueryRow(
		ctx, owner, tokenHash,
		string(domain.UserTokenPasswordReset),
		string(domain.UserTokenPasswordSetup),
	).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return application.ErrPasswordTokenInvalid
	}
	if err != nil {
		return fmt.Errorf("find password token owner: %w", err)
	}
	return lockPasswordTokens(ctx, pgTx, userID)
}

// RetireUnusedPasswordResets marks used_at on every unused password_reset
// token of the user. Tokens of any other purpose stay unused, and a
// password_reset token that already has used_at keeps that value. now is
// truncated to microseconds. A zero now, or a nil user id, answers
// domain.ErrValidation and writes nothing.
//
// The repo must be the one built on the open transaction. The method takes
// pg_advisory_xact_lock on the user before the update and holds it until that
// transaction ends, serializing with other reset requests, password-token
// confirmations (LockPasswordTokensByHash) and password-token retirements
// (RetireUnusedPasswordTokens) for the same user. On a pool the lock would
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
// that transaction ends, serializing with RetireUnusedPasswordResets and
// LockPasswordTokensByHash (reentrant when LockPasswordTokensByHash already
// took the lock in the same transaction). On a pool the lock would release at
// the end of this statement, so a caller that is not a transaction answers
// application.ErrCredentialTxRequired and writes nothing.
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
