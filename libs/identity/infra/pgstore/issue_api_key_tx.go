package pgstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// issueAPIKeyTxBeginner starts a transaction at a chosen isolation level.
// *pgxpool.Pool satisfies it.
type issueAPIKeyTxBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

// IssueAPIKeyTransactor implements application.IssueAPIKeyTransactor. It runs
// the merchant lookup, API key insert and api_key.created audit append in one
// READ COMMITTED transaction, which AuditLog.Append requires.
type IssueAPIKeyTransactor struct{ db issueAPIKeyTxBeginner }

// NewIssueAPIKeyTransactor returns an IssueAPIKeyTransactor on db.
func NewIssueAPIKeyTransactor(db issueAPIKeyTxBeginner) *IssueAPIKeyTransactor {
	return &IssueAPIKeyTransactor{db: db}
}

// InIssueAPIKeyTx commits when fn returns nil and rolls back otherwise.
func (s *IssueAPIKeyTransactor) InIssueAPIKeyTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.IssueAPIKeyTx) error,
) error {
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(pgTx pgx.Tx) error {
		merchants, keys := New(pgTx).Repos()
		return fn(ctx, application.IssueAPIKeyTx{
			Merchants: merchants,
			Keys:      keys,
			Raw:       pgTx,
		})
	})
	if err != nil {
		return fmt.Errorf("issue api key transaction: %w", err)
	}
	return nil
}

// The repositories a transaction binds already implement the issue ports.
var (
	_ application.IssueAPIKeyTransactor = (*IssueAPIKeyTransactor)(nil)
	_ application.APIKeyMerchantReader  = MerchantsRepo{}
	_ application.APIKeyCreator         = APIKeysRepo{}
)
