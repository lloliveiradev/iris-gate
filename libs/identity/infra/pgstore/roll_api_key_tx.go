package pgstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// errAPIKeyExpiryNotSaved is returned when SaveExpiry matches no row: the key
// is not active, or the new expiry is later than the stored one. Under the row
// lock neither can happen after a valid domain.APIKey.Roll.
var errAPIKeyExpiryNotSaved = errors.New("api key expiry not saved")

// APIKeyLifecycleTransactor implements application.APIKeyLifecycleTransactor:
// it runs a roll or a revoke in one transaction, with the key store bound to
// it. The default isolation is read committed, which AuditLog.Append requires
// and which lets LockByID return the row as the previous holder committed it.
//
// Lock order: the api_keys row, the merchants row (a share lock, from the
// foreign key check of the successor's insert), the audit chain lock.
type APIKeyLifecycleTransactor struct{ db TxBeginner }

// NewAPIKeyLifecycleTransactor returns an APIKeyLifecycleTransactor on db.
func NewAPIKeyLifecycleTransactor(db TxBeginner) *APIKeyLifecycleTransactor {
	return &APIKeyLifecycleTransactor{db: db}
}

// InAPIKeyLifecycleTx commits when fn returns nil and rolls back otherwise.
func (s *APIKeyLifecycleTransactor) InAPIKeyLifecycleTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.APIKeyLifecycleTx) error,
) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		_, keys := New(tx).Repos()
		return fn(ctx, application.APIKeyLifecycleTx{
			Keys: apiKeyLifecycleStore{APIKeysRepo: keys, tx: tx},
			Raw:  tx,
		})
	})
	if err != nil {
		return fmt.Errorf("api key transaction: %w", err)
	}
	return nil
}

// apiKeyLifecycleStore adds the statements that need a transaction to the API
// key repository bound to it.
type apiKeyLifecycleStore struct {
	APIKeysRepo
	tx pgx.Tx
}

// LockByID implements application.APIKeyLifecycleStore.LockByID.
func (s apiKeyLifecycleStore) LockByID(ctx context.Context, merchantID, id uuid.UUID) (domain.APIKey, error) {
	const q = `SELECT ` + apiKeyColumns + ` FROM api_keys WHERE merchant_id = $1 AND id = $2 FOR UPDATE`
	return scanAPIKey(s.tx.QueryRow(ctx, q, merchantID, id))
}

// SaveExpiry implements application.APIKeyLifecycleStore.SaveExpiry. The
// predicate repeats the domain rule that a roll never lengthens a key.
func (s apiKeyLifecycleStore) SaveExpiry(ctx context.Context, merchantID, id uuid.UUID, expiresAt time.Time) error {
	const q = `
		UPDATE api_keys SET expires_at = $3
		WHERE merchant_id = $1 AND id = $2 AND status = 'active'
		  AND (expires_at IS NULL OR expires_at >= $3)`
	tag, err := s.tx.Exec(ctx, q, merchantID, id, expiresAt)
	if err != nil {
		return fmt.Errorf("save api key expiry: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errAPIKeyExpiryNotSaved
	}
	return nil
}

var (
	_ application.APIKeyLifecycleTransactor = (*APIKeyLifecycleTransactor)(nil)
	_ application.APIKeyLifecycleStore      = apiKeyLifecycleStore{}
	_ application.OwnedAPIKeyReader         = APIKeysRepo{}
)
