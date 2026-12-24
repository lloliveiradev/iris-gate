package application

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// ChangePasswordInput is the signed-in user replacing their password.
// CurrentPassword is proved before the new one is stored. Neither password is
// logged or persisted; only the Argon2id hash of the new one is.
type ChangePasswordInput struct {
	UserID          uuid.UUID
	CurrentPassword string
	NewPassword     string
}

// ChangePasswordDeps are the collaborators of ChangePasswordUseCase.
type ChangePasswordDeps struct {
	Users      UserByID
	Transactor CredentialTransactor
	Hasher     Hasher
	Clock      Clock
}

// ChangePasswordUseCase replaces the password of a signed-in user when the
// stored hash is still the one just checked, retires that user's unused
// password_reset and password_setup tokens, and revokes every refresh family,
// all in one transaction.
type ChangePasswordUseCase struct {
	users  UserByID
	tx     CredentialTransactor
	hasher Hasher
	clock  Clock
}

// NewChangePasswordUseCase wires the use case.
func NewChangePasswordUseCase(deps ChangePasswordDeps) (*ChangePasswordUseCase, error) {
	switch {
	case deps.Users == nil:
		return nil, fmt.Errorf("%w: users required", domain.ErrValidation)
	case deps.Transactor == nil:
		return nil, fmt.Errorf("%w: transactor required", domain.ErrValidation)
	case deps.Hasher == nil:
		return nil, fmt.Errorf("%w: hasher required", domain.ErrValidation)
	case deps.Clock == nil:
		return nil, fmt.Errorf("%w: clock required", domain.ErrValidation)
	}
	return &ChangePasswordUseCase{users: deps.Users, tx: deps.Transactor, hasher: deps.Hasher, clock: deps.Clock}, nil
}

// Execute proves the current password, then in one transaction retires unused
// password_reset and password_setup tokens, stores the new hash only if that
// hash is still the stored one and the user is still active, and revokes every
// refresh family.
// A wrong password, a user with no password, a disabled user, an unknown user
// and a hash that changed after the check all answer domain.ErrInvalidCredentials.
// The new password is checked only after the current one has matched, and a
// password that fails that check writes nothing.
func (uc *ChangePasswordUseCase) Execute(ctx context.Context, in ChangePasswordInput) error {
	if in.UserID == uuid.Nil {
		return fmt.Errorf("%w: user_id required", domain.ErrValidation)
	}
	user, err := uc.verifyCurrent(ctx, in.UserID, in.CurrentPassword)
	if err != nil {
		return err
	}
	password, err := domain.NewPassword(in.NewPassword)
	if err != nil {
		return err
	}
	hash, err := uc.hasher.Hash(password.Plaintext())
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	now := uc.clock.Now()
	return uc.tx.InCredentialTx(ctx, func(ctx context.Context, tx CredentialTx) error {
		// Password-reset advisory lock and user_tokens rows first, then the users row, then the refresh-token locks.
		if err := tx.PasswordTokens.RetireUnusedPasswordTokens(ctx, in.UserID, now); err != nil {
			return err
		}
		err := tx.Users.ReplacePassword(ctx, tx.Tx, in.UserID, user.PasswordHash, hash, now)
		if errors.Is(err, ErrPasswordNotCurrent) {
			return rejectCredentials("password not current")
		}
		if err != nil {
			return err
		}
		if err := tx.RefreshTokens.RevokeAllByUser(ctx, in.UserID, now); err != nil {
			return fmt.Errorf("revoke refresh tokens: %w", err)
		}
		return nil
	})
}

// verifyCurrent answers domain.ErrInvalidCredentials for every reason the
// current password does not authorize a change. The wrapped text does not
// contain the password. The returned user carries the hash the transaction
// compares against.
func (uc *ChangePasswordUseCase) verifyCurrent(ctx context.Context, userID uuid.UUID, current string) (domain.User, error) {
	user, err := uc.users.GetByID(ctx, userID)
	if errors.Is(err, domain.ErrUserNotFound) {
		return domain.User{}, rejectCredentials("user not found")
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("load user: %w", err)
	}
	if user.Status != domain.UserActive {
		return domain.User{}, rejectCredentials("user is not active")
	}
	if user.PasswordHash == "" || current == "" {
		return domain.User{}, rejectCredentials("no password")
	}
	ok, err := uc.hasher.Verify(current, user.PasswordHash)
	if err != nil {
		return domain.User{}, fmt.Errorf("verify password: %w", err)
	}
	if !ok {
		return domain.User{}, rejectCredentials("password mismatch")
	}
	return user, nil
}
