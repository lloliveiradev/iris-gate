package pgstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// UserTokensRepo implements application.UserTokenRepo and
// application.UserTokenClaimer. User tokens belong to users, not merchants.
type UserTokensRepo struct{ db DBTX }

// NewUserTokensRepo returns a UserTokensRepo on db, a pool or a transaction.
func NewUserTokensRepo(db DBTX) *UserTokensRepo { return &UserTokensRepo{db: db} }

const userTokenColumns = `id, user_id, purpose, token_hash, expires_at, used_at, created_at`

// Create inserts a user token.
func (r *UserTokensRepo) Create(ctx context.Context, t domain.UserToken) error {
	const q = `INSERT INTO user_tokens (` + userTokenColumns + `) VALUES ($1,$2,$3,$4,$5,$6,$7)`
	_, err := r.db.Exec(ctx, q,
		t.ID, t.UserID, string(t.Purpose), t.TokenHash, t.ExpiresAt, t.UsedAt, t.CreatedAt)
	if err != nil {
		return fmt.Errorf("insert user token: %w", err)
	}
	return nil
}

// GetByTokenHash loads a user token by purpose and hash. A token of another
// purpose answers domain.ErrUserTokenNotFound, the same as an unknown hash.
// Claim must not call it: that read would tell an unknown hash from a spent
// or expired token.
func (r *UserTokensRepo) GetByTokenHash(ctx context.Context, purpose domain.UserTokenPurpose, tokenHash string) (domain.UserToken, error) {
	const q = `SELECT ` + userTokenColumns + ` FROM user_tokens WHERE purpose = $1 AND token_hash = $2`
	return scanUserToken(r.db.QueryRow(ctx, q, string(purpose), tokenHash))
}

// Claim marks the unused, unexpired token of this purpose and hash used at
// now and returns the RETURNING row. The single conditional UPDATE takes the
// row lock, so of concurrent claims one RETURNING wins and the others
// re-check the predicate against the committed row and match nothing. No row
// matched answers domain.ErrInvalidCredentials for an unknown hash as for a
// wrong purpose, an expired token or an already used one. There is
// deliberately no follow-up read, and no call to GetByTokenHash, that would
// tell them apart. now is truncated to microseconds and that same value is
// written and compared.
//
// The returned struct is the claimed row, with used_at set. Single use is
// this statement. domain.UserToken.Consume only mirrors that row in memory.
// tx must be the open transaction this repo was built on; anything else
// answers application.ErrCredentialTxRequired. The claim commits or rolls
// back with it. A database error is wrapped and is not the sentinel.
func (r *UserTokensRepo) Claim(
	ctx context.Context,
	tx application.Tx,
	purpose domain.UserTokenPurpose,
	tokenHash string,
	now time.Time,
) (domain.UserToken, error) {
	pgTx, err := credentialTx(tx)
	if err != nil {
		return domain.UserToken{}, err
	}
	if err := requireBoundTx(r.db, pgTx); err != nil {
		return domain.UserToken{}, err
	}
	now = clockInstant(now)
	if now.IsZero() {
		return domain.UserToken{}, fmt.Errorf("%w: now required", domain.ErrValidation)
	}
	const q = `UPDATE user_tokens
		SET used_at = $3
		WHERE purpose = $1 AND token_hash = $2 AND used_at IS NULL AND expires_at > $3
		RETURNING ` + userTokenColumns
	claimed, err := scanUserToken(pgTx.QueryRow(ctx, q, string(purpose), tokenHash, now))
	if errors.Is(err, domain.ErrUserTokenNotFound) {
		return domain.UserToken{}, domain.ErrInvalidCredentials
	}
	if err != nil {
		return domain.UserToken{}, fmt.Errorf("claim user token: %w", err)
	}
	return claimed, nil
}

func scanUserToken(row pgx.Row) (domain.UserToken, error) {
	var t domain.UserToken
	var purpose string
	err := row.Scan(&t.ID, &t.UserID, &purpose, &t.TokenHash, &t.ExpiresAt, &t.UsedAt, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.UserToken{}, domain.ErrUserTokenNotFound
	}
	if err != nil {
		return domain.UserToken{}, fmt.Errorf("scan user token: %w", err)
	}
	t.Purpose = domain.UserTokenPurpose(purpose)
	return t, nil
}
