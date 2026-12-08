package pgstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// argon2idPHCPrefix is the opening of an Argon2id PHC string. SavePassword
// refuses anything else so a plaintext password cannot be written. It is the
// same prefix domain.User.ChangePassword requires.
const argon2idPHCPrefix = "$argon2id$"

// UsersRepo implements application.UserRepo and application.UserCredentialStore.
// Users are not merchant-scoped.
type UsersRepo struct{ db DBTX }

// NewUsersRepo returns a UsersRepo on db, a pool or a transaction.
func NewUsersRepo(db DBTX) *UsersRepo { return &UsersRepo{db: db} }

const userColumns = `id, email, name, password_hash, status, email_verified_at, password_changed_at, last_login_at, created_at`

// Create inserts a user. A taken email, compared case-insensitively, answers
// domain.ErrUserEmailExists.
func (r *UsersRepo) Create(ctx context.Context, u domain.User) error {
	const q = `INSERT INTO users (` + userColumns + `) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`
	_, err := r.db.Exec(ctx, q,
		u.ID, u.Email, nullIfEmpty(u.Name), nullIfEmpty(u.PasswordHash), string(u.Status),
		u.EmailVerifiedAt, u.PasswordChangedAt, u.LastLoginAt, u.CreatedAt)
	if isUniqueViolation(err, "users_email_key") {
		return domain.ErrUserEmailExists
	}
	if err != nil {
		return fmt.Errorf("insert user: %w", err)
	}
	return nil
}

// GetByID loads a user by id.
func (r *UsersRepo) GetByID(ctx context.Context, id uuid.UUID) (domain.User, error) {
	const q = `SELECT ` + userColumns + ` FROM users WHERE id = $1`
	return scanUser(r.db.QueryRow(ctx, q, id))
}

// GetByEmail loads a user by email; the citext column ignores case.
func (r *UsersRepo) GetByEmail(ctx context.Context, email string) (domain.User, error) {
	const q = `SELECT ` + userColumns + ` FROM users WHERE email = $1`
	return scanUser(r.db.QueryRow(ctx, q, email))
}

// SavePassword writes password_hash and password_changed_at inside tx.
// changedAt is truncated to microseconds. A hash that does not start with the
// Argon2id PHC prefix, or a zero changedAt, answers domain.ErrValidation and
// writes nothing; the message does not contain the hash. No matching user
// answers domain.ErrUserNotFound. The plaintext password never reaches this
// method.
func (r *UsersRepo) SavePassword(
	ctx context.Context,
	tx application.Tx,
	userID uuid.UUID,
	passwordHash string,
	changedAt time.Time,
) error {
	pgTx, err := credentialTx(tx)
	if err != nil {
		return err
	}
	changedAt = clockInstant(changedAt)
	if !strings.HasPrefix(passwordHash, argon2idPHCPrefix) {
		return fmt.Errorf("%w: password_hash must be an argon2id PHC string", domain.ErrValidation)
	}
	if changedAt.IsZero() {
		return fmt.Errorf("%w: password_changed_at required", domain.ErrValidation)
	}
	const q = `UPDATE users SET password_hash = $2, password_changed_at = $3 WHERE id = $1`
	tag, err := pgTx.Exec(ctx, q, userID, passwordHash, changedAt)
	if err != nil {
		return fmt.Errorf("save password: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrUserNotFound
	}
	return nil
}

// MarkEmailVerified writes email_verified_at inside tx when it is still null,
// and leaves the first verification time in place. verifiedAt is truncated to
// microseconds. A zero verifiedAt answers domain.ErrValidation. No matching
// user answers domain.ErrUserNotFound.
func (r *UsersRepo) MarkEmailVerified(
	ctx context.Context,
	tx application.Tx,
	userID uuid.UUID,
	verifiedAt time.Time,
) error {
	pgTx, err := credentialTx(tx)
	if err != nil {
		return err
	}
	verifiedAt = clockInstant(verifiedAt)
	if verifiedAt.IsZero() {
		return fmt.Errorf("%w: email_verified_at required", domain.ErrValidation)
	}
	// COALESCE keeps the first verification (domain.User.VerifyEmail). The
	// user row still matches, so a repeat is success and not a lost update.
	const q = `UPDATE users SET email_verified_at = COALESCE(email_verified_at, $2) WHERE id = $1`
	tag, err := pgTx.Exec(ctx, q, userID, verifiedAt)
	if err != nil {
		return fmt.Errorf("mark email verified: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrUserNotFound
	}
	return nil
}

func scanUser(row pgx.Row) (domain.User, error) {
	var u domain.User
	var name, passwordHash *string
	var status string
	err := row.Scan(&u.ID, &u.Email, &name, &passwordHash, &status,
		&u.EmailVerifiedAt, &u.PasswordChangedAt, &u.LastLoginAt, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, domain.ErrUserNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("scan user: %w", err)
	}
	u.Name = emptyIfNull(name)
	u.PasswordHash = emptyIfNull(passwordHash)
	u.Status = domain.UserStatus(status)
	return u, nil
}
