package application

import (
	"context"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// RevokeAPIKeyUseCase revokes an API key owned by a merchant.
type RevokeAPIKeyUseCase struct {
	keys  APIKeyRepo
	clock Clock
}

// NewRevokeAPIKeyUseCase wires the use case.
func NewRevokeAPIKeyUseCase(keys APIKeyRepo, clock Clock) *RevokeAPIKeyUseCase {
	return &RevokeAPIKeyUseCase{keys: keys, clock: clock}
}

// Execute revokes an API key owned by merchantID. A missing id or a key that
// belongs to another merchant returns domain.ErrAPIKeyNotFound without
// modifying anything. Revoking an already-revoked key returns it unchanged.
func (uc *RevokeAPIKeyUseCase) Execute(ctx context.Context, merchantID, id uuid.UUID) (domain.APIKey, error) {
	key, err := uc.keys.GetByID(ctx, merchantID, id)
	if err != nil {
		return domain.APIKey{}, err
	}
	if key.MerchantID != merchantID || key.ID != id {
		return domain.APIKey{}, domain.ErrAPIKeyNotFound
	}
	now := uc.clock.Now()
	revoked, changed := key.Revoke(now)
	if !changed {
		return revoked, nil
	}
	return uc.keys.Revoke(ctx, merchantID, key.ID, now)
}
