package pgstore

import (
	"context"
	"crypto/sha256"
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
// locks, until the caller's transaction ends, its session (the user lock
// shared, the family lock exclusive) and then its row, so two refreshes of
// the same token run one after the other (ADR-0005) and no revocation of the
// family or the user runs between the read and the commit. It must run on a
// pgx.Tx; any other db answers errSessionLockNeedsTx.
func (r *RefreshTokensRepo) GetByTokenHashForUpdate(ctx context.Context, tokenHash string) (domain.RefreshToken, error) {
	tx, ok := r.db.(pgx.Tx)
	if !ok {
		return domain.RefreshToken{}, errSessionLockNeedsTx
	}
	// user_id and family_id never change, so the unlocked read names the
	// right locks; the locked read below sees every commit made before them.
	const owner = `SELECT user_id, family_id FROM refresh_tokens WHERE token_hash = $1`
	var userID, familyID uuid.UUID
	err := tx.QueryRow(ctx, owner, tokenHash).Scan(&userID, &familyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.RefreshToken{}, domain.ErrRefreshTokenNotFound
	}
	if err != nil {
		return domain.RefreshToken{}, fmt.Errorf("find refresh token session: %w", err)
	}
	if err := lockFamily(ctx, tx, userID, familyID); err != nil {
		return domain.RefreshToken{}, err
	}
	const q = `SELECT ` + refreshTokenColumns + ` FROM refresh_tokens WHERE token_hash = $1 FOR UPDATE`
	return r.get(ctx, q, tokenHash)
}

// GetLiveByFamilyForUpdate takes the session locks of the user's family (the
// user lock shared, the family lock exclusive) until the caller's transaction
// ends, then loads and locks the family's token that is neither rotated nor
// revoked. Expiry is the caller's check. It returns
// domain.ErrRefreshTokenNotFound when the family has no such token. It must
// run on a pgx.Tx; any other db answers errSessionLockNeedsTx.
func (r *RefreshTokensRepo) GetLiveByFamilyForUpdate(ctx context.Context, userID, familyID uuid.UUID) (domain.RefreshToken, error) {
	tx, ok := r.db.(pgx.Tx)
	if !ok {
		return domain.RefreshToken{}, errSessionLockNeedsTx
	}
	if err := lockFamily(ctx, tx, userID, familyID); err != nil {
		return domain.RefreshToken{}, err
	}
	const q = `SELECT ` + refreshTokenColumns + ` FROM refresh_tokens
		WHERE user_id = $1 AND family_id = $2 AND replaced_by IS NULL AND revoked_at IS NULL
		ORDER BY created_at DESC LIMIT 1 FOR UPDATE`
	return r.get(ctx, q, userID, familyID)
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
// already revoked keep their revoked_at. It takes the family's session locks
// first, so it waits for a rotation in flight and then revokes its successor
// too. On a pool it runs in its own transaction; on a pgx.Tx, inside it.
func (r *RefreshTokensRepo) RevokeFamily(ctx context.Context, userID, familyID uuid.UUID, at time.Time) error {
	const q = `UPDATE refresh_tokens SET revoked_at = $3
		WHERE family_id = $2 AND user_id = $1 AND revoked_at IS NULL`
	err := r.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockFamily(ctx, tx, userID, familyID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, q, userID, familyID, at)
		return err
	})
	if err != nil {
		return fmt.Errorf("revoke refresh token family: %w", err)
	}
	return nil
}

// RevokeAllByUser revokes every unrevoked token of every family of the user,
// ending all the user's sessions (password change and reset, task 08.7). It
// takes the user lock exclusively first, so it waits for every rotation of
// the user in flight and then revokes their successors too.
func (r *RefreshTokensRepo) RevokeAllByUser(ctx context.Context, userID uuid.UUID, at time.Time) error {
	const q = `UPDATE refresh_tokens SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`
	err := r.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, lockExclusiveSQL, advisoryLockKey(userLockNamespace, userID)); err != nil {
			return fmt.Errorf("lock user sessions: %w", err)
		}
		_, err := tx.Exec(ctx, q, userID, at)
		return err
	})
	if err != nil {
		return fmt.Errorf("revoke refresh tokens of user: %w", err)
	}
	return nil
}

// Session locks. Every mutation of a refresh-token session takes, in this
// order and until its transaction ends: the user lock (shared to change one
// family, exclusive to change every family of the user), then the family lock
// (exclusive), then row locks. Under READ COMMITTED an UPDATE does not see a
// row inserted by a transaction it waited for, so without these locks a
// revocation racing a rotation would leave the successor alive; and with one
// fixed order two mutations never wait on each other in a cycle (no 40P01).
const (
	userLockNamespace   = "identity.refresh_tokens.user"
	familyLockNamespace = "identity.refresh_tokens.family"
	lockSharedSQL       = `SELECT pg_advisory_xact_lock_shared($1)`
	lockExclusiveSQL    = `SELECT pg_advisory_xact_lock($1)`
)

// errSessionLockNeedsTx answers a session lock asked outside a transaction,
// where a transaction-scoped advisory lock would be released at once.
var errSessionLockNeedsTx = errors.New("refresh token session lock needs a transaction")

// advisoryLockKey is the bigint key of a session lock: the first 8 bytes, big
// endian, of SHA-256("<namespace>:<id>"). It is the same in every process and
// release; the namespace keeps a user and a family with equal ids apart, and a
// collision only makes two unrelated sessions wait for each other.
func advisoryLockKey(namespace string, id uuid.UUID) int64 {
	sum := sha256.Sum256([]byte(namespace + ":" + id.String()))
	var key int64
	for _, b := range sum[:8] {
		key = key<<8 | int64(b)
	}
	return key
}

// lockFamily takes the user lock shared, then the family lock exclusive.
func lockFamily(ctx context.Context, tx pgx.Tx, userID, familyID uuid.UUID) error {
	if _, err := tx.Exec(ctx, lockSharedSQL, advisoryLockKey(userLockNamespace, userID)); err != nil {
		return fmt.Errorf("lock user sessions: %w", err)
	}
	if _, err := tx.Exec(ctx, lockExclusiveSQL, advisoryLockKey(familyLockNamespace, familyID)); err != nil {
		return fmt.Errorf("lock refresh token family: %w", err)
	}
	return nil
}

// inTx runs fn on the caller's transaction, or on a new one when the repo was
// built on a pool.
func (r *RefreshTokensRepo) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	switch db := r.db.(type) {
	case pgx.Tx:
		return fn(db)
	case TxBeginner:
		return pgx.BeginFunc(ctx, db, fn)
	default:
		return errSessionLockNeedsTx
	}
}

func (r *RefreshTokensRepo) get(ctx context.Context, q string, args ...any) (domain.RefreshToken, error) {
	var t domain.RefreshToken
	var audience string
	var merchantID *uuid.UUID
	err := r.db.QueryRow(ctx, q, args...).Scan(&t.ID, &t.UserID, &t.FamilyID, &audience, &merchantID,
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
