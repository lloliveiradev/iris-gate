package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// UserTokensRepo implements application.UserTokenRepo. User tokens belong to
// users, not merchants.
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
func (r *UserTokensRepo) GetByTokenHash(ctx context.Context, purpose domain.UserTokenPurpose, tokenHash string) (domain.UserToken, error) {
	const q = `SELECT ` + userTokenColumns + ` FROM user_tokens WHERE purpose = $1 AND token_hash = $2`
	var t domain.UserToken
	var scannedPurpose string
	err := r.db.QueryRow(ctx, q, string(purpose), tokenHash).Scan(&t.ID, &t.UserID, &scannedPurpose, &t.TokenHash,
		&t.ExpiresAt, &t.UsedAt, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.UserToken{}, domain.ErrUserTokenNotFound
	}
	if err != nil {
		return domain.UserToken{}, fmt.Errorf("scan user token: %w", err)
	}
	t.Purpose = domain.UserTokenPurpose(scannedPurpose)
	return t, nil
}
