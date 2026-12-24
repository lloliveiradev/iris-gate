package application

import (
	"context"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// API key audit vocabulary (to-be section 4.5).
const (
	// APIKeyEntityType is the audit entity_type of an API key.
	APIKeyEntityType = "api_key"
	// ActionAPIKeyCreated is appended when an API key is issued.
	ActionAPIKeyCreated = "api_key.created"
)

// APIKeyMerchantReader checks that the target merchant exists before issuing a
// key for it.
type APIKeyMerchantReader interface {
	GetByID(ctx context.Context, id uuid.UUID) (domain.Merchant, error)
}

// APIKeyCreator inserts one API key.
type APIKeyCreator interface {
	Create(ctx context.Context, k domain.APIKey) error
}

// APIKeyLister lists one merchant's API keys, newest first. Revoked and
// expired keys are included.
type APIKeyLister interface {
	ListByMerchant(ctx context.Context, merchantID uuid.UUID) ([]domain.APIKey, error)
}

// IssueAPIKeyTx is the work of one API key issue transaction. Every repository
// is bound to that transaction, and Raw is the open READ COMMITTED transaction
// AuditLog.Append requires, so the key and the api_key.created audit row
// commit or roll back together.
type IssueAPIKeyTx struct {
	Merchants APIKeyMerchantReader
	Keys      APIKeyCreator
	Raw       Tx
}

// IssueAPIKeyTransactor runs fn in one READ COMMITTED database transaction. It
// commits when fn returns nil and rolls back otherwise.
type IssueAPIKeyTransactor interface {
	InIssueAPIKeyTx(ctx context.Context, fn func(ctx context.Context, tx IssueAPIKeyTx) error) error
}
