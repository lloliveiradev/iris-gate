package application

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// APIKeyViewStatus is the contract status of an API key (active, revoked,
// expired) in libs/contracts/http/identity.openapi.yaml.
type APIKeyViewStatus string

// API key view statuses, in the precedence APIKeyViewStatusAt applies.
const (
	APIKeyViewActive  APIKeyViewStatus = "active"
	APIKeyViewRevoked APIKeyViewStatus = "revoked"
	APIKeyViewExpired APIKeyViewStatus = "expired"
)

// APIKeySummary is the metadata view of an API key a caller may return. It
// carries no Hash and no secret; PublishableKey holds `ipk_<prefix>` only when
// Kind is domain.APIKeyPublishable.
type APIKeySummary struct {
	ID             uuid.UUID
	Kind           domain.APIKeyKind
	Name           string
	Prefix         string
	Scopes         []string
	Status         APIKeyViewStatus
	PublishableKey string
	CreatedAt      time.Time
	ExpiresAt      *time.Time
	LastUsedAt     *time.Time
	RevokedAt      *time.Time
}

// APIKeyViewStatusAt maps an API key to its contract status at now. Precedence
// is fixed: revoked beats expired, so a revoked key stays revoked after its
// expiry passes.
func APIKeyViewStatusAt(k domain.APIKey, now time.Time) APIKeyViewStatus {
	switch {
	case k.IsRevoked():
		return APIKeyViewRevoked
	case k.IsExpiredAt(now):
		return APIKeyViewExpired
	default:
		return APIKeyViewActive
	}
}

// SummarizeAPIKey maps k to the metadata contract view at now. It never copies
// k.Hash, and populates PublishableKey only for publishable keys.
func SummarizeAPIKey(k domain.APIKey, now time.Time) APIKeySummary {
	scopes := slices.Clone(k.Scopes)
	if scopes == nil {
		scopes = []string{}
	}
	var publishableKey string
	if k.Kind == domain.APIKeyPublishable {
		publishableKey = domain.PublishableTokenScheme + "_" + k.Prefix
	}
	return APIKeySummary{
		ID:             k.ID,
		Kind:           k.Kind,
		Name:           k.Name,
		Prefix:         k.Prefix,
		Scopes:         scopes,
		Status:         APIKeyViewStatusAt(k, now),
		PublishableKey: publishableKey,
		CreatedAt:      k.CreatedAt,
		ExpiresAt:      cloneTimePtr(k.ExpiresAt),
		LastUsedAt:     cloneTimePtr(k.LastUsedAt),
		RevokedAt:      cloneTimePtr(k.RevokedAt),
	}
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	copied := *t
	return &copied
}

// ListAPIKeysUseCase lists one merchant's API keys as metadata views. Rows of
// another merchant are never returned.
type ListAPIKeysUseCase struct {
	keys  APIKeyLister
	clock Clock
}

// NewListAPIKeysUseCase wires the use case.
func NewListAPIKeysUseCase(keys APIKeyLister, clock Clock) *ListAPIKeysUseCase {
	return &ListAPIKeysUseCase{keys: keys, clock: clock}
}

// Execute returns every API key of merchantID (active, revoked and expired),
// newest first, as metadata views without Hash. A row whose merchant id is
// not merchantID is a storage fault: the whole call fails closed and returns
// nothing.
func (uc *ListAPIKeysUseCase) Execute(ctx context.Context, merchantID uuid.UUID) ([]APIKeySummary, error) {
	if merchantID == uuid.Nil {
		return nil, fmt.Errorf("%w: merchant_id required", domain.ErrValidation)
	}
	rows, err := uc.keys.ListByMerchant(ctx, merchantID)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	now := uc.clock.Now()
	out := make([]APIKeySummary, 0, len(rows))
	for _, k := range rows {
		if k.MerchantID != merchantID {
			return nil, fmt.Errorf("list api keys: api key %s is outside the merchant", k.ID)
		}
		out = append(out, SummarizeAPIKey(k, now))
	}
	return out, nil
}
