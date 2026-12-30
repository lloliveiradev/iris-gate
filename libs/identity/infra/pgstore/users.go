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
// refuses anything else, and refuses a prefix with an empty or blank suffix,
// so a plaintext password or a bare prefix cannot be written. The prefix is
// the one domain.User.ChangePassword requires. The store does not parse the
// rest of the PHC: the hasher and the aggregate own that shape, and the test
// fixtures are not full parameter strings.
const argon2idPHCPrefix = "$argon2id$"

// isArgon2idPHC reports whether hash opens with the Argon2id prefix and has a
// non-blank suffix. The message of a failed check must not include hash.
func isArgon2idPHC(hash string) bool {
	rest, ok := strings.CutPrefix(hash, argon2idPHCPrefix)
	return ok && strings.TrimSpace(rest) != ""
}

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

// errUserLockNeedsTx answers a user lock asked outside a transaction. On a
// pool the lock would end with the statement.
var errUserLockNeedsTx = errors.New("user lock needs a transaction")

// GetByEmailForUpdate loads a user by email, as GetByEmail does, and locks the
// row until the caller's transaction ends. FOR NO KEY UPDATE waits for, and
// then blocks, a change of status or password_hash; it does not block the
// foreign key checks of rows that reference the user. A missing user answers
// domain.ErrUserNotFound and locks nothing. It must run on a pgx.Tx; any other
// db answers errUserLockNeedsTx.
func (r *UsersRepo) GetByEmailForUpdate(ctx context.Context, email string) (domain.User, error) {
	if _, ok := r.db.(pgx.Tx); !ok {
		return domain.User{}, errUserLockNeedsTx
	}
	const q = `SELECT ` + userColumns + ` FROM users WHERE email = $1 FOR NO KEY UPDATE`
	return scanUser(r.db.QueryRow(ctx, q, email))
}

// GetByIDForShare loads a user by id and locks the row FOR SHARE until the
// caller's transaction ends. FOR SHARE waits for, and then blocks, concurrent
// non-key updates such as status or email_verified_at (FOR NO KEY UPDATE) and
// deletes (FOR UPDATE), without blocking foreign-key checks (FOR KEY SHARE) or
// other shared readers, and without claiming write intent on the users row. A
// missing user answers domain.ErrUserNotFound and locks nothing. It must run
// on a pgx.Tx; any other db answers application.ErrCredentialTxRequired.
func (r *UsersRepo) GetByIDForShare(ctx context.Context, id uuid.UUID) (domain.User, error) {
	pgTx, ok := r.db.(pgx.Tx)
	if !ok || pgTx == nil {
		return domain.User{}, fmt.Errorf("%w: user share lock", application.ErrCredentialTxRequired)
	}
	const q = `SELECT ` + userColumns + ` FROM users WHERE id = $1 FOR SHARE`
	return scanUser(pgTx.QueryRow(ctx, q, id))
}

// UpdateName writes the name of an active user and no other column, so it never
// restores a password or a verification it read earlier. No matching row,
// including a user who is no longer active, answers domain.ErrUserNotFound.
func (r *UsersRepo) UpdateName(ctx context.Context, userID uuid.UUID, name string) error {
	const q = `UPDATE users SET name = $2 WHERE id = $1 AND status = $3`
	tag, err := r.db.Exec(ctx, q, userID, name, string(domain.UserActive))
	if err != nil {
		return fmt.Errorf("update user name: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrUserNotFound
	}
	return nil
}

// SavePassword writes password_hash and password_changed_at inside tx, which
// must be the transaction this repo was built on. changedAt is truncated to
// microseconds. A hash that is not an Argon2id PHC string with a non-blank
// suffix, or a zero changedAt, answers domain.ErrValidation and writes
// nothing; the message does not contain the hash. No matching user answers
// domain.ErrUserNotFound. The plaintext password never reaches this method.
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
	if err := requireBoundTx(r.db, pgTx); err != nil {
		return err
	}
	changedAt = clockInstant(changedAt)
	if !isArgon2idPHC(passwordHash) {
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

// ReplacePassword writes password_hash and password_changed_at inside tx only
// when the stored hash is still currentHash and the user is active. changedAt
// is truncated to microseconds. A new hash that is not an Argon2id PHC string
// with a non-blank suffix, or a zero changedAt, answers domain.ErrValidation
// and writes nothing; the message contains neither hash. No matching row
// answers application.ErrPasswordNotCurrent, including a hash that changed
// after the caller read it, a user who is no longer active, and a missing
// user. The plaintext password never reaches this method.
func (r *UsersRepo) ReplacePassword(
	ctx context.Context,
	tx application.Tx,
	userID uuid.UUID,
	currentHash, newHash string,
	changedAt time.Time,
) error {
	pgTx, err := credentialTx(tx)
	if err != nil {
		return err
	}
	if err := requireBoundTx(r.db, pgTx); err != nil {
		return err
	}
	changedAt = clockInstant(changedAt)
	if !isArgon2idPHC(newHash) {
		return fmt.Errorf("%w: password_hash must be an argon2id PHC string", domain.ErrValidation)
	}
	if changedAt.IsZero() {
		return fmt.Errorf("%w: password_changed_at required", domain.ErrValidation)
	}
	const q = `UPDATE users
		SET password_hash = $2, password_changed_at = $3
		WHERE id = $1 AND password_hash = $4 AND status = $5`
	tag, err := pgTx.Exec(ctx, q, userID, newHash, changedAt, currentHash, string(domain.UserActive))
	if err != nil {
		return fmt.Errorf("replace password: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return application.ErrPasswordNotCurrent
	}
	return nil
}

// MarkEmailVerified writes email_verified_at inside tx, which must be the
// transaction this repo was built on, when it is still null, and leaves the
// first verification time in place. verifiedAt is truncated to microseconds.
// A zero verifiedAt answers domain.ErrValidation. No matching user answers
// domain.ErrUserNotFound.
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
	if err := requireBoundTx(r.db, pgTx); err != nil {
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
