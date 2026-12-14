package application

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// PasswordResetTTL is how long a password_reset token this use case issues
// stays usable (to-be section 4.2). password_setup tokens are issued elsewhere
// and keep the expiry they were given.
const PasswordResetTTL = time.Hour

// ErrPasswordTokenInvalid is the only refusal of a password_reset or
// password_setup token. An unknown token, an expired token, an already used
// token and a token of another purpose (including email_verification) all
// return this error and nothing else, so a caller cannot tell the cases
// apart. The text is fixed and carries neither the token nor its hash. The
// HTTP adapter maps it to 410 token_invalid.
var ErrPasswordTokenInvalid = errors.New("token invalid")

// UserByEmail reads a user by email. GetByEmail matches case-insensitively
// and returns domain.ErrUserNotFound when no user has the address. The error
// does not echo the address.
type UserByEmail interface {
	GetByEmail(ctx context.Context, email string) (domain.User, error)
}

// UserByID reads a user by id. GetByID returns domain.ErrUserNotFound when
// the id is unknown.
type UserByID interface {
	GetByID(ctx context.Context, id uuid.UUID) (domain.User, error)
}

// PasswordResetRetirer marks unused password_reset tokens used inside the
// caller's transaction. A token of another purpose stays unused.
type PasswordResetRetirer interface {
	// RetireUnusedPasswordResets sets used_at to now on every unused
	// password_reset token of the user. A token of another purpose, including
	// password_setup and email_verification, is left unused. An already used
	// password_reset token keeps the used_at it already has. now is truncated
	// by the store to microseconds. A zero now answers domain.ErrValidation
	// and writes nothing. The store must be the one bound to the open
	// transaction; on a pool the statement would commit alone. The store takes
	// a transaction-scoped advisory lock on the user before the update, and
	// holds it until the transaction ends, so a second reset of that user
	// cannot insert another unused password_reset token.
	RetireUnusedPasswordResets(ctx context.Context, userID uuid.UUID, now time.Time) error
}

// PasswordResetTokenStore issues password_reset tokens inside one transaction.
// The plaintext token never reaches it.
type PasswordResetTokenStore interface {
	PasswordResetRetirer
	// Create inserts the token. The caller built it with domain.NewUserToken.
	Create(ctx context.Context, token domain.UserToken) error
}

// PasswordResetTx is the token store of one password-reset transaction.
type PasswordResetTx struct {
	Tokens PasswordResetTokenStore
}

// PasswordResetTransactor runs fn in one transaction. It commits when fn
// returns nil and rolls back otherwise, so retiring earlier password_reset
// tokens and inserting the new one succeed or fail together.
type PasswordResetTransactor interface {
	InPasswordResetTx(ctx context.Context, fn func(ctx context.Context, tx PasswordResetTx) error) error
}

// HashUserToken is the SHA-256 hex digest stored for a single-use user token.
// The token is 32 random bytes, the same entropy as a refresh token, so it
// shares that digest.
func HashUserToken(token string) string { return HashRefreshToken(token) }
