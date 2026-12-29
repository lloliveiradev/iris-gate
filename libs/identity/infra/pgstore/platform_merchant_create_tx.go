package pgstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// PlatformMerchantCreateTransactor implements
// application.PlatformMerchantCreateTransactor. It runs the merchant insert,
// the owner invitation insert and the audit append in one READ COMMITTED
// transaction, which AuditLog.Append requires. Build it on the iris_app pool:
// iris_platform has SELECT only.
type PlatformMerchantCreateTransactor struct{ db platformMerchantTxBeginner }

// NewPlatformMerchantCreateTransactor returns a transactor on db.
func NewPlatformMerchantCreateTransactor(db platformMerchantTxBeginner) *PlatformMerchantCreateTransactor {
	return &PlatformMerchantCreateTransactor{db: db}
}

// InPlatformMerchantCreateTx commits when fn returns nil and rolls back
// otherwise.
func (s *PlatformMerchantCreateTransactor) InPlatformMerchantCreateTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.PlatformMerchantCreateTx) error,
) error {
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(pgTx pgx.Tx) error {
		return fn(ctx, application.PlatformMerchantCreateTx{
			Merchants:   New(pgTx),
			Invitations: NewInvitationsRepo(pgTx),
			Raw:         pgTx,
		})
	})
	if err != nil {
		return fmt.Errorf("platform merchant create transaction: %w", err)
	}
	return nil
}

var (
	_ application.PlatformMerchantCreateTransactor = (*PlatformMerchantCreateTransactor)(nil)
	_ application.PlatformMerchantCreator          = (*Repo)(nil)
)
