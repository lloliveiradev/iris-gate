package pgstore

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// CredentialTransactor implements application.CredentialTransactor.
type CredentialTransactor struct{ db TxBeginner }

// NewCredentialTransactor returns a CredentialTransactor on db.
func NewCredentialTransactor(db TxBeginner) *CredentialTransactor {
	return &CredentialTransactor{db: db}
}

// InCredentialTx commits when fn returns nil and rolls back otherwise. The
// stores and Tx in the CredentialTx are the same transaction: the token
// claim, the password or email-verified write, and RevokeAllByUser commit or
// roll back together.
func (c *CredentialTransactor) InCredentialTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.CredentialTx) error,
) error {
	err := pgx.BeginFunc(ctx, c.db, func(pgTx pgx.Tx) error {
		return fn(ctx, application.CredentialTx{
			Tx:            pgTx,
			Tokens:        NewUserTokensRepo(pgTx),
			Users:         NewUsersRepo(pgTx),
			RefreshTokens: credentialSessions{tokens: NewRefreshTokensRepo(pgTx)},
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
// transaction the repo was built on.
func (s credentialSessions) RevokeAllByUser(ctx context.Context, userID uuid.UUID, at time.Time) error {
	return s.tokens.RevokeAllByUser(ctx, userID, clockInstant(at))
}

// RevokeFamily revokes one refresh family inside that same transaction.
func (s credentialSessions) RevokeFamily(ctx context.Context, userID, familyID uuid.UUID, at time.Time) error {
	return s.tokens.RevokeFamily(ctx, userID, familyID, clockInstant(at))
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

// clockInstant truncates t to microseconds in UTC, the precision of
// timestamptz, so a value written and read back compares equal.
func clockInstant(t time.Time) time.Time {
	return t.UTC().Truncate(time.Microsecond)
}
