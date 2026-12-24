package application

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Audit actions of the API key lifecycle.
const (
	// ActionAPIKeyRolled is recorded on the predecessor when a key is rolled.
	ActionAPIKeyRolled = "api_key.rolled"
	// ActionAPIKeyRevoked is recorded once, by the revoke that changed the key.
	ActionAPIKeyRevoked = "api_key.revoked"

	// apiKeyLifecycleEntityType is the entity type of both events.
	apiKeyLifecycleEntityType = "api_key"
)

// ErrAPIKeyKindChanged is returned when the key locked by a roll is not of the
// kind its successor was prepared for. A key's kind never changes, so this is
// a corrupted row or a broken adapter; the roll writes nothing.
var ErrAPIKeyKindChanged = errors.New("api key kind changed while rolling")

// OwnedAPIKeyReader loads one of the merchant's API keys without locking it. A
// missing id, or a key of another merchant, answers domain.ErrAPIKeyNotFound.
type OwnedAPIKeyReader interface {
	GetByID(ctx context.Context, merchantID, id uuid.UUID) (domain.APIKey, error)
}

// APIKeyLifecycleStore reads and writes API keys inside one transaction. Call
// LockByID first: the other methods rely on the row lock it takes.
type APIKeyLifecycleStore interface {
	// LockByID locks the merchant's key until the transaction ends and returns
	// it as last committed, after waiting for any transaction that holds the
	// row. A missing id, or a key of another merchant, answers
	// domain.ErrAPIKeyNotFound.
	LockByID(ctx context.Context, merchantID, id uuid.UUID) (domain.APIKey, error)
	// SaveExpiry stores the expiry of a rolled key. It refuses, with an error,
	// to change a key that is not active or to move an expiry later.
	SaveExpiry(ctx context.Context, merchantID, id uuid.UUID, expiresAt time.Time) error
	// Create inserts the successor of a rolled key.
	Create(ctx context.Context, k domain.APIKey) error
	// Revoke marks the key revoked at the given time and returns it as stored.
	Revoke(ctx context.Context, merchantID, id uuid.UUID, at time.Time) (domain.APIKey, error)
}

// APIKeyLifecycleTx is the work of one roll or revoke transaction. Raw is the
// open transaction AuditLog.Append requires, so the audit row commits or rolls
// back with the key.
type APIKeyLifecycleTx struct {
	Keys APIKeyLifecycleStore
	Raw  Tx
}

// APIKeyLifecycleTransactor runs fn in one read committed transaction. It
// commits when fn returns nil and rolls back otherwise.
//
// Every caller takes its locks in this order, so two of them cannot deadlock:
//  1. the row of the key being rolled or revoked (LockByID);
//  2. the share lock on the merchant row that inserting a successor takes
//     through its foreign key;
//  3. the audit chain lock (AuditLog.Append), always last.
type APIKeyLifecycleTransactor interface {
	InAPIKeyLifecycleTx(ctx context.Context, fn func(ctx context.Context, tx APIKeyLifecycleTx) error) error
}

// lockOwnedAPIKey locks the key and fails closed when the store hands back a
// row that is not the one asked for.
func lockOwnedAPIKey(ctx context.Context, keys APIKeyLifecycleStore, merchantID, id uuid.UUID) (domain.APIKey, error) {
	key, err := keys.LockByID(ctx, merchantID, id)
	if err != nil {
		return domain.APIKey{}, err
	}
	if key.MerchantID != merchantID || key.ID != id {
		return domain.APIKey{}, domain.ErrAPIKeyNotFound
	}
	return key, nil
}
