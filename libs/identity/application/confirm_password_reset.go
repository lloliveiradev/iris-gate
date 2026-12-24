package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// ConfirmPasswordResetInput is a single-use token and the password it sets.
// Token is the plaintext from the link. It is hashed before the lookup and
// is never stored.
type ConfirmPasswordResetInput struct {
	Token       string
	NewPassword string
}

// ConfirmPasswordResetDeps are the collaborators of ConfirmPasswordResetUseCase.
type ConfirmPasswordResetDeps struct {
	Transactor CredentialTransactor
	Hasher     Hasher
	Clock      Clock
}

// ConfirmPasswordResetUseCase sets a new password with a password_reset or
// password_setup token. Either purpose spends the same way. In one transaction
// it takes the user's password-reset advisory lock before locking any row,
// claims the token, retires the user's other unused password_reset and
// password_setup tokens, stores the new password hash and revokes every
// refresh family of that user.
type ConfirmPasswordResetUseCase struct {
	tx     CredentialTransactor
	hasher Hasher
	clock  Clock
}

// NewConfirmPasswordResetUseCase wires the use case.
func NewConfirmPasswordResetUseCase(deps ConfirmPasswordResetDeps) (*ConfirmPasswordResetUseCase, error) {
	switch {
	case deps.Transactor == nil:
		return nil, fmt.Errorf("%w: transactor required", domain.ErrValidation)
	case deps.Hasher == nil:
		return nil, fmt.Errorf("%w: hasher required", domain.ErrValidation)
	case deps.Clock == nil:
		return nil, fmt.Errorf("%w: clock required", domain.ErrValidation)
	}
	return &ConfirmPasswordResetUseCase{tx: deps.Transactor, hasher: deps.Hasher, clock: deps.Clock}, nil
}

// Execute checks the new password, then in one transaction takes the token
// owner's password-reset advisory lock, claims a password_reset or
// password_setup token, retires the user's other unused password_reset and
// password_setup tokens, stores the hash and revokes every refresh family of
// the user. A token that cannot be spent answers ErrPasswordTokenInvalid, the
// same error for both purposes. The claim rolls back with the retirement, the
// password write and the revocation.
func (uc *ConfirmPasswordResetUseCase) Execute(ctx context.Context, in ConfirmPasswordResetInput) error {
	password, err := domain.NewPassword(in.NewPassword)
	if err != nil {
		return err
	}
	hash, err := uc.hasher.Hash(password.Plaintext())
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	now := uc.clock.Now()
	tokenHash := HashUserToken(in.Token)
	return uc.tx.InCredentialTx(ctx, func(ctx context.Context, tx CredentialTx) error {
		if err := tx.PasswordTokens.LockPasswordTokensByHash(ctx, tokenHash); err != nil {
			return err
		}
		claimed, err := claimPasswordToken(ctx, tx, tokenHash, now)
		if err != nil {
			return err
		}
		if err := tx.PasswordTokens.RetireUnusedPasswordTokens(ctx, claimed.UserID, now); err != nil {
			return err
		}
		if err := tx.Users.SavePassword(ctx, tx.Tx, claimed.UserID, hash, now); err != nil {
			return err
		}
		if err := tx.RefreshTokens.RevokeAllByUser(ctx, claimed.UserID, now); err != nil {
			return fmt.Errorf("revoke refresh tokens: %w", err)
		}
		return nil
	})
}

// claimPasswordToken spends a password_reset token or, when that purpose does
// not match, a password_setup token. Both misses answer ErrPasswordTokenInvalid
// and not domain.ErrInvalidCredentials, so a caller cannot tell the purpose,
// an unknown hash, an expired token and a used token apart. A database error
// is returned as itself and stops the search.
func claimPasswordToken(ctx context.Context, tx CredentialTx, tokenHash string, now time.Time) (domain.UserToken, error) {
	purposes := [...]domain.UserTokenPurpose{
		domain.UserTokenPasswordReset,
		domain.UserTokenPasswordSetup,
	}
	for _, purpose := range purposes {
		claimed, err := tx.Tokens.Claim(ctx, tx.Tx, purpose, tokenHash, now)
		if err == nil {
			return claimed, nil
		}
		if !errors.Is(err, domain.ErrInvalidCredentials) {
			return domain.UserToken{}, err
		}
	}
	return domain.UserToken{}, ErrPasswordTokenInvalid
}
