package pgstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// SignupTransactor implements application.SignupTransactor. It runs the
// signup writes in one transaction, with every repository bound to it.
// Signup is not an audited action, so the transaction carries no audit row.
type SignupTransactor struct{ db TxBeginner }

// NewSignupTransactor returns a SignupTransactor on db.
func NewSignupTransactor(db TxBeginner) *SignupTransactor {
	return &SignupTransactor{db: db}
}

// InSignupTx commits when fn returns nil and rolls back otherwise. The user,
// the merchant, the owner membership and the verification token are written
// on that same transaction.
func (s *SignupTransactor) InSignupTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.SignupTx) error,
) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return fn(ctx, application.SignupTx{
			Users:       NewUsersRepo(tx),
			Merchants:   New(tx),
			Memberships: NewMembershipsRepo(tx),
			Tokens:      NewUserTokensRepo(tx),
		})
	})
	if err != nil {
		return fmt.Errorf("signup transaction: %w", err)
	}
	return nil
}

// The repositories a transaction binds already implement the signup ports.
var (
	_ application.SignupTransactor      = (*SignupTransactor)(nil)
	_ application.SignupUserStore       = (*UsersRepo)(nil)
	_ application.SignupMerchantStore   = (*Repo)(nil)
	_ application.SignupMembershipStore = (*MembershipsRepo)(nil)
	_ application.SignupTokenStore      = (*UserTokensRepo)(nil)
)
