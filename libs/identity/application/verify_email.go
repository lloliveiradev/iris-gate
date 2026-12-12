package application

import (
	"context"
	"fmt"
	"strings"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// VerifyEmailInput is the plaintext email-verification token from the link.
// Only HashRefreshToken of it is looked up.
type VerifyEmailInput struct {
	Token string
}

// VerifyEmailDeps are the collaborators of VerifyEmailUseCase.
type VerifyEmailDeps struct {
	Transactor CredentialTransactor
	Clock      Clock
}

// VerifyEmailUseCase claims an email-verification token and sets
// email_verified_at in that same transaction. An unknown, expired or already
// used token all answer domain.ErrInvalidCredentials, so the caller cannot
// tell the cases apart. The use case does not read the token first: that
// read would answer domain.ErrUserTokenNotFound for an unknown hash.
type VerifyEmailUseCase struct {
	tx    CredentialTransactor
	clock Clock
}

// NewVerifyEmailUseCase wires the use case.
func NewVerifyEmailUseCase(deps VerifyEmailDeps) (*VerifyEmailUseCase, error) {
	switch {
	case deps.Transactor == nil:
		return nil, fmt.Errorf("%w: transactor required", domain.ErrValidation)
	case deps.Clock == nil:
		return nil, fmt.Errorf("%w: clock required", domain.ErrValidation)
	}
	return &VerifyEmailUseCase{tx: deps.Transactor, clock: deps.Clock}, nil
}

// Execute claims the email_verification token and marks the user's email
// verified. The claim is first, then the user row, which is the lock order
// of a credential transaction. The plaintext token is not logged and is not
// part of any error.
func (uc *VerifyEmailUseCase) Execute(ctx context.Context, in VerifyEmailInput) error {
	token := strings.TrimSpace(in.Token)
	if token == "" || hasControlChar(token) {
		return fmt.Errorf("%w: token required", domain.ErrValidation)
	}
	now := uc.clock.Now()
	hash := HashRefreshToken(token)
	return uc.tx.InCredentialTx(ctx, func(ctx context.Context, tx CredentialTx) error {
		claimed, err := tx.Tokens.Claim(ctx, tx.Tx, domain.UserTokenEmailVerification, hash, now)
		if err != nil {
			return err
		}
		if err := tx.Users.MarkEmailVerified(ctx, tx.Tx, claimed.UserID, now); err != nil {
			return fmt.Errorf("mark email verified: %w", err)
		}
		return nil
	})
}
