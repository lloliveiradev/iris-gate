package pgstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// TxBeginner starts a transaction; pgxpool.Pool satisfies it.
type TxBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// SessionTransactor implements application.SessionTransactor: it runs the
// refresh decision in one read-committed transaction, with every repository
// bound to it.
type SessionTransactor struct{ db TxBeginner }

// NewSessionTransactor returns a SessionTransactor on db.
func NewSessionTransactor(db TxBeginner) *SessionTransactor { return &SessionTransactor{db: db} }

// InSessionTx commits when fn returns nil and rolls back otherwise.
func (s *SessionTransactor) InSessionTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.SessionTx) error,
) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return fn(ctx, application.SessionTx{
			RefreshTokens: NewRefreshTokensRepo(tx),
			Users:         NewUsersRepo(tx),
			Memberships:   NewMembershipsRepo(tx),
			Staff:         NewPlatformStaffRepo(tx),
			Merchants:     New(tx),
		})
	})
	if err != nil {
		return fmt.Errorf("session transaction: %w", err)
	}
	return nil
}
