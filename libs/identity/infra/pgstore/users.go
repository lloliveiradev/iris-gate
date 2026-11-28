package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// UsersRepo implements application.UserRepo. Users are not merchant-scoped.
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
