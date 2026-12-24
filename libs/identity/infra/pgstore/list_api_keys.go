package pgstore

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// apiKeyMetadataColumns omits hash so list queries never read secret hashes
// off the wire.
const apiKeyMetadataColumns = `id, merchant_id, kind, name, prefix, status, scopes, created_by_actor, created_at, expires_at, last_used_at, revoked_at`

// ListAPIKeysByMerchant returns every API key of merchantID (active, revoked
// and expired), newest first with id DESC as a deterministic tiebreaker. Hash
// is not selected and stays empty on the returned values.
func (r *Repo) ListAPIKeysByMerchant(ctx context.Context, merchantID uuid.UUID) ([]domain.APIKey, error) {
	const q = `SELECT ` + apiKeyMetadataColumns + ` FROM api_keys
		WHERE merchant_id = $1
		ORDER BY created_at DESC, id DESC`
	rows, err := r.db.Query(ctx, q, merchantID)
	if err != nil {
		return nil, fmt.Errorf("query api keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.APIKey, error) {
		return scanAPIKeyMetadata(row)
	})
	if err != nil {
		return nil, fmt.Errorf("collect api keys: %w", err)
	}
	return keys, nil
}

// ListByMerchant delegates to Repo.ListAPIKeysByMerchant.
func (k APIKeysRepo) ListByMerchant(ctx context.Context, merchantID uuid.UUID) ([]domain.APIKey, error) {
	return k.r.ListAPIKeysByMerchant(ctx, merchantID)
}

func scanAPIKeyMetadata(row pgx.Row) (domain.APIKey, error) {
	var k domain.APIKey
	var kind, status string
	var createdBy *string
	err := row.Scan(&k.ID, &k.MerchantID, &kind, &k.Name, &k.Prefix, &status,
		&k.Scopes, &createdBy, &k.CreatedAt, &k.ExpiresAt, &k.LastUsedAt, &k.RevokedAt)
	if err != nil {
		return domain.APIKey{}, fmt.Errorf("scan api key metadata: %w", err)
	}
	k.Kind = domain.APIKeyKind(kind)
	k.Status = domain.APIKeyStatus(status)
	k.CreatedByActor = emptyIfNull(createdBy)
	if k.Scopes == nil {
		k.Scopes = []string{}
	}
	return k, nil
}

var _ application.APIKeyLister = APIKeysRepo{}
