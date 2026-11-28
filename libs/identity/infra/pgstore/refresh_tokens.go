package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// RefreshTokensRepo implements application.RefreshTokenRepo. Refresh tokens
// belong to users, not merchants.
type RefreshTokensRepo struct{ db DBTX }

// NewRefreshTokensRepo returns a RefreshTokensRepo on db, a pool or a transaction.
func NewRefreshTokensRepo(db DBTX) *RefreshTokensRepo { return &RefreshTokensRepo{db: db} }

const refreshTokenColumns = `id, user_id, family_id, audience, token_hash, replaced_by, rotated_at, expires_at, revoked_at, created_at`

// Create inserts a refresh token.
func (r *RefreshTokensRepo) Create(ctx context.Context, t domain.RefreshToken) error {
	const q = `INSERT INTO refresh_tokens (` + refreshTokenColumns + `) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`
	_, err := r.db.Exec(ctx, q,
		t.ID, t.UserID, t.FamilyID, string(t.Audience), t.TokenHash,
		t.ReplacedBy, t.RotatedAt, t.ExpiresAt, t.RevokedAt, t.CreatedAt)
	if err != nil {
		return fmt.Errorf("insert refresh token: %w", err)
	}
	return nil
}

// GetByTokenHash loads a refresh token by the hash of the token.
func (r *RefreshTokensRepo) GetByTokenHash(ctx context.Context, tokenHash string) (domain.RefreshToken, error) {
	const q = `SELECT ` + refreshTokenColumns + ` FROM refresh_tokens WHERE token_hash = $1`
	var t domain.RefreshToken
	var audience string
	err := r.db.QueryRow(ctx, q, tokenHash).Scan(&t.ID, &t.UserID, &t.FamilyID, &audience, &t.TokenHash,
		&t.ReplacedBy, &t.RotatedAt, &t.ExpiresAt, &t.RevokedAt, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.RefreshToken{}, domain.ErrRefreshTokenNotFound
	}
	if err != nil {
		return domain.RefreshToken{}, fmt.Errorf("scan refresh token: %w", err)
	}
	t.Audience = domain.Audience(audience)
	return t, nil
}
