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

// credentialBeginner starts one transaction at an explicit isolation level.
// pgxpool.Pool satisfies it. pgx.Tx does not have BeginTx, so the transaction
// handed to fn cannot be opened again as a nested credential transaction.
type credentialBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

// CredentialTransactor implements application.CredentialTransactor.
type CredentialTransactor struct{ db credentialBeginner }

// NewCredentialTransactor returns a CredentialTransactor on db. db is a pool:
// it must start a transaction at READ COMMITTED, which pgx.Tx cannot do.
func NewCredentialTransactor(db credentialBeginner) *CredentialTransactor {
	return &CredentialTransactor{db: db}
}

// InCredentialTx commits when fn returns nil and rolls back otherwise. The
// transaction is READ COMMITTED: a claim that waits on the advisory or row
// lock rechecks used_at and expires_at and answers ErrInvalidCredentials,
// rather than failing the transaction with a serialization error (40001). The
// stores and Tx are that same transaction.
//
// Lock order inside fn, which callers keep so credential, password-reset and
// email-verification transactions cannot deadlock:
//  1. the user's token advisory lock: passwordResetLockNamespace for password
//     tokens (LockPasswordTokensByHash before Claim in
//     ConfirmPasswordResetUseCase, or RetireUnusedPasswordTokens in
//     ChangePasswordUseCase), or emailVerificationLockNamespace for email
//     verification tokens (RetireUnusedEmailVerifications in
//     ResendVerificationUseCase). VerifyEmailUseCase touches only
//     email_verification tokens and skips both advisory locks; any future
//     change that makes it take emailVerificationLockNamespace must do so
//     before Claim so it cannot deadlock with RetireUnusedEmailVerifications,
//  2. user_tokens row locks (Claim, RetireUnusedPasswordTokens,
//     RetireUnusedEmailVerifications),
//  3. the users row (SavePassword, ReplacePassword, MarkEmailVerified, or
//     GetByIDForShare in ResendVerificationUseCase),
//  4. the refresh-token session locks (RevokeAllByUser takes the user lock
//     exclusively; RevokeFamily takes it shared and then the family lock).
func (c *CredentialTransactor) InCredentialTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.CredentialTx) error,
) error {
	err := pgx.BeginTxFunc(ctx, c.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(pgTx pgx.Tx) error {
		tokens := NewUserTokensRepo(pgTx)
		return fn(ctx, application.CredentialTx{
			Tx:             pgTx,
			Tokens:         tokens,
			Users:          NewUsersRepo(pgTx),
			RefreshTokens:  credentialSessions{tokens: NewRefreshTokensRepo(pgTx)},
			PasswordTokens: tokens,
		})
	})
	if err != nil {
		return fmt.Errorf("credential transaction: %w", err)
	}
	return nil
}

// credentialSessions reuses RefreshTokensRepo on the credential transaction.
// The clock is truncated to microseconds here; the revocation SQL stays in
// RevokeAllByUser.
type credentialSessions struct{ tokens *RefreshTokensRepo }

// RevokeAllByUser revokes every refresh family of the user inside the
// transaction the repo was built on. A zero at answers domain.ErrValidation
// and writes nothing.
func (s credentialSessions) RevokeAllByUser(ctx context.Context, userID uuid.UUID, at time.Time) error {
	at = clockInstant(at)
	if at.IsZero() {
		return fmt.Errorf("%w: now required", domain.ErrValidation)
	}
	return s.tokens.RevokeAllByUser(ctx, userID, at)
}

// RevokeFamily revokes one refresh family inside that same transaction. A
// zero at answers domain.ErrValidation and writes nothing.
func (s credentialSessions) RevokeFamily(ctx context.Context, userID, familyID uuid.UUID, at time.Time) error {
	at = clockInstant(at)
	if at.IsZero() {
		return fmt.Errorf("%w: now required", domain.ErrValidation)
	}
	return s.tokens.RevokeFamily(ctx, userID, familyID, at)
}

// The adapter must keep satisfying the port the credential transaction hands out.
var _ application.RefreshTokenFamilyRevoker = credentialSessions{}

// credentialTx returns tx as a pgx.Tx. A pool, nil, or another driver's
// transaction answers application.ErrCredentialTxRequired: a credential change
// must commit or roll back with the caller's transaction.
func credentialTx(tx application.Tx) (pgx.Tx, error) {
	pgTx, ok := tx.(pgx.Tx)
	if !ok || pgTx == nil {
		return nil, application.ErrCredentialTxRequired
	}
	return pgTx, nil
}

// requireBoundTx reports whether the store was built on pgTx. A pool, or a
// different transaction, answers application.ErrCredentialTxRequired so the
// write cannot land on a connection other than the one the caller passed.
func requireBoundTx(bound DBTX, pgTx pgx.Tx) error {
	boundTx, ok := bound.(pgx.Tx)
	if !ok || boundTx == nil || boundTx != pgTx {
		return application.ErrCredentialTxRequired
	}
	return nil
}

// clockInstant truncates t to microseconds in UTC, the precision of
// timestamptz, so a value written and read back compares equal.
func clockInstant(t time.Time) time.Time {
	return t.UTC().Truncate(time.Microsecond)
}
