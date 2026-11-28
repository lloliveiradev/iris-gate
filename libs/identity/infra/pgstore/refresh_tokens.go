package pgstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// RefreshTokensRepo implements application.RefreshTokenRepo and the
// refresh-token ports of the session use cases. Refresh tokens belong to
// users, not merchants.
type RefreshTokensRepo struct{ db DBTX }

// NewRefreshTokensRepo returns a RefreshTokensRepo on db, a pool or a transaction.
func NewRefreshTokensRepo(db DBTX) *RefreshTokensRepo { return &RefreshTokensRepo{db: db} }

const refreshTokenColumns = `id, user_id, family_id, audience, merchant_id, token_hash, auth_time,
	replaced_by, rotated_at, expires_at, revoked_at, created_at`

// Create inserts a refresh token.
func (r *RefreshTokensRepo) Create(ctx context.Context, t domain.RefreshToken) error {
	const q = `INSERT INTO refresh_tokens (` + refreshTokenColumns + `) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`
	_, err := r.db.Exec(ctx, q,
		t.ID, t.UserID, t.FamilyID, string(t.Audience), nullableID(t.MerchantID), t.TokenHash, t.AuthTime,
		t.ReplacedBy, t.RotatedAt, t.ExpiresAt, t.RevokedAt, t.CreatedAt)
	if err != nil {
		return fmt.Errorf("insert refresh token: %w", err)
	}
	return nil
}

// GetByTokenHash loads a refresh token by the hash of the token.
func (r *RefreshTokensRepo) GetByTokenHash(ctx context.Context, tokenHash string) (domain.RefreshToken, error) {
	const q = `SELECT ` + refreshTokenColumns + ` FROM refresh_tokens WHERE token_hash = $1`
	return r.get(ctx, q, tokenHash)
}

// GetByTokenHashForUpdate loads a refresh token by the hash of the token and
// locks its row until the caller's transaction ends, so two refreshes of the
// same token run one after the other (ADR-0005). Call it on a transaction.
func (r *RefreshTokensRepo) GetByTokenHashForUpdate(ctx context.Context, tokenHash string) (domain.RefreshToken, error) {
	const q = `SELECT ` + refreshTokenColumns + ` FROM refresh_tokens WHERE token_hash = $1 FOR UPDATE`
	return r.get(ctx, q, tokenHash)
}

// MarkRotated records t.ReplacedBy and t.RotatedAt. It writes only a token
// that was neither rotated nor revoked; any other answers
// domain.ErrInvalidStatusTransition.
func (r *RefreshTokensRepo) MarkRotated(ctx context.Context, t domain.RefreshToken) error {
	if t.ReplacedBy == nil || t.RotatedAt == nil {
		return fmt.Errorf("%w: refresh token has no replacement", domain.ErrInvalidStatusTransition)
	}
	const q = `UPDATE refresh_tokens SET replaced_by = $2, rotated_at = $3
		WHERE id = $1 AND replaced_by IS NULL AND revoked_at IS NULL`
	tag, err := r.db.Exec(ctx, q, t.ID, *t.ReplacedBy, *t.RotatedAt)
	if err != nil {
		return fmt.Errorf("mark refresh token rotated: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("%w: refresh token already rotated or revoked", domain.ErrInvalidStatusTransition)
	}
	return nil
}

// RevokeFamily revokes every unrevoked token of the user's family. Tokens
// already revoked keep their revoked_at.
func (r *RefreshTokensRepo) RevokeFamily(ctx context.Context, userID, familyID uuid.UUID, at time.Time) error {
	const q = `UPDATE refresh_tokens SET revoked_at = $3
		WHERE family_id = $2 AND user_id = $1 AND revoked_at IS NULL`
	if _, err := r.db.Exec(ctx, q, userID, familyID, at); err != nil {
		return fmt.Errorf("revoke refresh token family: %w", err)
	}
	return nil
}

// RevokeAllByUser revokes every unrevoked token of every family of the user,
// ending all the user's sessions (password change and reset, task 08.7).
func (r *RefreshTokensRepo) RevokeAllByUser(ctx context.Context, userID uuid.UUID, at time.Time) error {
	const q = `UPDATE refresh_tokens SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`
	if _, err := r.db.Exec(ctx, q, userID, at); err != nil {
		return fmt.Errorf("revoke refresh tokens of user: %w", err)
	}
	return nil
}

func (r *RefreshTokensRepo) get(ctx context.Context, q, tokenHash string) (domain.RefreshToken, error) {
	var t domain.RefreshToken
	var audience string
	var merchantID *uuid.UUID
	err := r.db.QueryRow(ctx, q, tokenHash).Scan(&t.ID, &t.UserID, &t.FamilyID, &audience, &merchantID,
		&t.TokenHash, &t.AuthTime, &t.ReplacedBy, &t.RotatedAt, &t.ExpiresAt, &t.RevokedAt, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.RefreshToken{}, domain.ErrRefreshTokenNotFound
	}
	if err != nil {
		return domain.RefreshToken{}, fmt.Errorf("scan refresh token: %w", err)
	}
	t.Audience = domain.Audience(audience)
	if merchantID != nil {
		t.MerchantID = *merchantID
	}
	return t, nil
}

// nullableID stores uuid.Nil as NULL.
func nullableID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}
