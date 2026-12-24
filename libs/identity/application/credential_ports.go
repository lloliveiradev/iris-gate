package application

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Credential ports for spending a user token and writing the credential it
// authorizes (phase 08 task 08.7). They live apart from ports.go so this work
// does not collide with the other phase 08 tasks.

// ErrCredentialTxRequired is returned when a credential write is not handed
// the caller's open transaction, or when that transaction is not the one the
// store was built on. The token claim, the password or email-verified write,
// and the refresh-family revocation must commit or roll back together, so
// there is no fallback to a separate write.
var ErrCredentialTxRequired = errors.New("credential change needs the caller's transaction")

// ErrPasswordNotCurrent is returned when a compare-and-swap password update
// matches no row. The stored hash is no longer the one the caller checked,
// the user is not active, or the user is gone. It is not a database error,
// and it is not domain.ErrInvalidCredentials or domain.ErrUserNotFound: the
// use case maps it to domain.ErrInvalidCredentials. The text carries no hash.
var ErrPasswordNotCurrent = errors.New("password was not current")

// UserTokenClaimer spends a single-use user token inside the caller's
// transaction. Only the hash of the token is stored or looked up.
type UserTokenClaimer interface {
	// Claim marks the unused, unexpired token of this purpose and hash used at
	// now and returns that row, in one statement. Of concurrent claims of one
	// hash, exactly one succeeds. An unknown hash, a different purpose, an
	// expired token and an already used token all answer
	// domain.ErrInvalidCredentials. The message names neither the hash nor an
	// email, and it is not domain.ErrUserTokenNotFound, so a caller cannot
	// tell the cases apart.
	//
	// now is truncated to microseconds, the precision of timestamptz, and that
	// same value is written and compared. Single use is the conditional
	// update. domain.UserToken.Consume only mirrors the claimed row in memory
	// and does not decide the write. Do not call UserTokenRepo.GetByTokenHash
	// before Claim: that read answers domain.ErrUserTokenNotFound for an
	// unknown hash and would tell the cases apart.
	//
	// tx is the caller's open transaction (Tx), and it must be the transaction
	// the store was built on. Anything else answers ErrCredentialTxRequired.
	// A database error is wrapped ("claim user token: ...") and is not the
	// sentinel.
	Claim(ctx context.Context, tx Tx, purpose domain.UserTokenPurpose, tokenHash string, now time.Time) (domain.UserToken, error)
}

// UserCredentialStore writes a user's password or email verification inside
// the caller's transaction. The plaintext password never reaches it.
type UserCredentialStore interface {
	// SavePassword writes password_hash and password_changed_at. changedAt is
	// truncated to microseconds. A hash that is not an Argon2id PHC string
	// with a non-blank suffix, or a zero changedAt, answers
	// domain.ErrValidation and writes nothing. The message does not contain
	// the hash. No matching user answers domain.ErrUserNotFound. tx must be
	// the open transaction the store was built on.
	SavePassword(ctx context.Context, tx Tx, userID uuid.UUID, passwordHash string, changedAt time.Time) error
	// ReplacePassword writes password_hash and password_changed_at only when
	// the stored hash is still currentHash and the user is active. changedAt
	// is truncated to microseconds. A new hash that is not an Argon2id PHC
	// string with a non-blank suffix, or a zero changedAt, answers
	// domain.ErrValidation and writes nothing. The message does not contain
	// either hash. No matching row answers ErrPasswordNotCurrent. tx must be
	// the open transaction the store was built on.
	ReplacePassword(ctx context.Context, tx Tx, userID uuid.UUID, currentHash, newHash string, changedAt time.Time) error
	// MarkEmailVerified writes email_verified_at when it is still null and
	// leaves the first verification time in place, matching
	// domain.User.VerifyEmail. verifiedAt is truncated to microseconds. A zero
	// verifiedAt answers domain.ErrValidation. No matching user answers
	// domain.ErrUserNotFound. tx must be the open transaction the store was
	// built on.
	MarkEmailVerified(ctx context.Context, tx Tx, userID uuid.UUID, verifiedAt time.Time) error
}

// PasswordTokenRetirer locks and retires unused password tokens
// (password_reset and password_setup) inside the caller's transaction. Tokens
// of any other purpose, such as email_verification, stay untouched.
type PasswordTokenRetirer interface {
	// LockPasswordTokensByHash finds the owner of a password_reset or
	// password_setup token by its hash without locking the row, then takes
	// the user's transaction-scoped password-reset advisory lock until the
	// transaction ends. ConfirmPasswordResetUseCase calls it before Claim so
	// every password-token mutation takes the user's advisory lock before any
	// user_tokens row lock.
	//
	// No matching password_reset or password_setup row takes no lock and
	// answers ErrPasswordTokenInvalid, the same sentinel Claim refusal maps
	// to, so a caller cannot tell an unknown hash, a wrong purpose, an
	// expired token and an already used token apart.
	//
	// The store must be the one bound to the open transaction; on a pool the
	// lock would release at the end of the statement and answers
	// ErrCredentialTxRequired.
	LockPasswordTokensByHash(ctx context.Context, tokenHash string) error
	// RetireUnusedPasswordTokens sets used_at to now on every unused
	// password_reset and password_setup token of the user. Tokens of any other
	// purpose, including email_verification, are left unused. An already used
	// token keeps the used_at it already has. now is truncated by the store to
	// microseconds. A zero now or a nil userID answers domain.ErrValidation
	// and writes nothing. The store must be the one bound to the open
	// transaction; on a pool the statement would commit alone and answers
	// ErrCredentialTxRequired. The store takes the user's password-reset
	// advisory lock before the update and holds it until the transaction ends,
	// serializing with RetireUnusedPasswordResets and LockPasswordTokensByHash.
	RetireUnusedPasswordTokens(ctx context.Context, userID uuid.UUID, now time.Time) error
}

// CredentialTx is one credential transaction. Tx is the open transaction the
// claim and the user writes take, and Tokens and Users run on it.
// RefreshTokens is bound to that same transaction, so RevokeAllByUser revokes
// every refresh family of the user there and rolls back with the claim.
// PasswordTokens locks and retires unused password_reset and password_setup
// tokens on that same transaction.
type CredentialTx struct {
	Tx             Tx
	Tokens         UserTokenClaimer
	Users          UserCredentialStore
	RefreshTokens  RefreshTokenFamilyRevoker
	PasswordTokens PasswordTokenRetirer
}

// CredentialTransactor runs fn in one READ COMMITTED transaction. It commits
// when fn returns nil and rolls back otherwise. Inside fn, take locks in this
// order: the user's password-reset advisory lock (for password-token flows:
// LockPasswordTokensByHash before Claim, or RetireUnusedPasswordTokens), then
// user_tokens rows, then the users row, then the refresh-token session locks.
type CredentialTransactor interface {
	InCredentialTx(ctx context.Context, fn func(ctx context.Context, tx CredentialTx) error) error
}
