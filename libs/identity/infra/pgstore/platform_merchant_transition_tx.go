package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// errPlatformMerchantNotUpdated is returned when UpdateStatus does not affect
// exactly one row. Under the row lock taken by LockByID, the locked row must
// still be there.
var errPlatformMerchantNotUpdated = errors.New("merchant status update did not affect one row")

// platformMerchantTxBeginner starts a transaction at a chosen isolation level.
// *pgxpool.Pool satisfies it.
type platformMerchantTxBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

// PlatformMerchantTransitionTransactor implements
// application.PlatformMerchantTransitionTransactor. It runs the merchant lock,
// status update and audit append in one READ COMMITTED transaction, which
// AuditLog.Append requires.
//
// Lock order: the merchants row (SELECT ... FOR NO KEY UPDATE), then the audit
// chain lock (AuditLog.Append). FOR NO KEY UPDATE blocks concurrent status
// changes without blocking foreign key checks (FOR KEY SHARE) from payment and
// session inserts.
type PlatformMerchantTransitionTransactor struct{ db platformMerchantTxBeginner }

// NewPlatformMerchantTransitionTransactor returns a transactor on db.
func NewPlatformMerchantTransitionTransactor(db platformMerchantTxBeginner) *PlatformMerchantTransitionTransactor {
	return &PlatformMerchantTransitionTransactor{db: db}
}

// InPlatformMerchantTransitionTx commits when fn returns nil and rolls back
// otherwise.
func (s *PlatformMerchantTransitionTransactor) InPlatformMerchantTransitionTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.PlatformMerchantTransitionTx) error,
) error {
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(pgTx pgx.Tx) error {
		return fn(ctx, application.PlatformMerchantTransitionTx{
			Merchants: platformMerchantTransitionStore{tx: pgTx},
			Raw:       pgTx,
		})
	})
	if err != nil {
		return fmt.Errorf("platform merchant transition transaction: %w", err)
	}
	return nil
}

type platformMerchantTransitionStore struct {
	tx pgx.Tx
}

// LockByID implements application.PlatformMerchantTransitionStore.LockByID.
// FOR NO KEY UPDATE blocks concurrent status changes without blocking foreign
// key checks (FOR KEY SHARE) from payment and session inserts.
func (s platformMerchantTransitionStore) LockByID(ctx context.Context, id uuid.UUID) (domain.Merchant, error) {
	const q = `SELECT ` + merchantColumns + ` FROM merchants WHERE id = $1 FOR NO KEY UPDATE`
	return scanMerchant(s.tx.QueryRow(ctx, q, id))
}

// UpdateStatus implements application.PlatformMerchantTransitionStore.UpdateStatus.
// It updates status, approved_at and updated_at and verifies exactly one row
// was affected.
func (s platformMerchantTransitionStore) UpdateStatus(ctx context.Context, m domain.Merchant) (domain.Merchant, error) {
	const q = `UPDATE merchants SET status = $2, approved_at = $3, updated_at = $4 WHERE id = $1`
	tag, err := s.tx.Exec(ctx, q, m.ID, string(m.Status), m.ApprovedAt, m.UpdatedAt)
	if err != nil {
		return domain.Merchant{}, fmt.Errorf("update merchant status: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.Merchant{}, fmt.Errorf("%w: got %d", errPlatformMerchantNotUpdated, tag.RowsAffected())
	}
	return m, nil
}

var (
	_ application.PlatformMerchantTransitionTransactor = (*PlatformMerchantTransitionTransactor)(nil)
	_ application.PlatformMerchantTransitionStore      = platformMerchantTransitionStore{}
)
