package application

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// RevokeAPIKeyInput asks to revoke one API key of the merchant. A key of
// another merchant is not found.
type RevokeAPIKeyInput struct {
	MerchantID uuid.UUID
	KeyID      uuid.UUID
	Actor      actor.Actor
}

// RevokeAPIKeyDeps are the collaborators of RevokeAPIKeyUseCase.
type RevokeAPIKeyDeps struct {
	Transactor APIKeyLifecycleTransactor
	Audit      AuditLog
	IDs        IDGen
	Clock      Clock
}

// RevokeAPIKeyUseCase revokes an API key owned by a merchant and appends
// api_key.revoked in the same transaction.
type RevokeAPIKeyUseCase struct {
	tx    APIKeyLifecycleTransactor
	audit AuditLog
	ids   IDGen
	clock Clock
}

// NewRevokeAPIKeyUseCase wires the use case.
func NewRevokeAPIKeyUseCase(deps RevokeAPIKeyDeps) *RevokeAPIKeyUseCase {
	return &RevokeAPIKeyUseCase{tx: deps.Transactor, audit: deps.Audit, ids: deps.IDs, clock: deps.Clock}
}

// Execute revokes the key. A missing id, or a key of another merchant, returns
// domain.ErrAPIKeyNotFound without modifying anything. Revoking a key that is
// already revoked returns it unchanged and appends nothing; the row lock makes
// that hold for concurrent revokes too, so one key has one api_key.revoked
// event. Successors of a rolled key are separate keys and stay as they are.
func (uc *RevokeAPIKeyUseCase) Execute(ctx context.Context, in RevokeAPIKeyInput) (domain.APIKey, error) {
	if in.MerchantID == uuid.Nil || in.KeyID == uuid.Nil {
		return domain.APIKey{}, fmt.Errorf("%w: merchant_id and api key id required", domain.ErrValidation)
	}
	acted, err := actor.New(in.Actor.Type, in.Actor.ID, in.Actor.RequestID)
	if err != nil {
		return domain.APIKey{}, fmt.Errorf("%w: actor: %w", domain.ErrValidation, err)
	}
	var result domain.APIKey
	err = uc.tx.InAPIKeyLifecycleTx(ctx, func(ctx context.Context, tx APIKeyLifecycleTx) error {
		locked, err := lockOwnedAPIKey(ctx, tx.Keys, in.MerchantID, in.KeyID)
		if err != nil {
			return err
		}
		now := uc.clock.Now()
		revoked, changed := locked.Revoke(now)
		if !changed {
			result = revoked
			return nil
		}
		stored, err := tx.Keys.Revoke(ctx, revoked.MerchantID, revoked.ID, now)
		if err != nil {
			return err
		}
		event, err := domain.NewAuditEvent(
			uc.ids.NewUUID(), &revoked.MerchantID, ActionAPIKeyRevoked, apiKeyLifecycleEntityType, revoked.ID.String(),
			acted, map[string]any{"kind": string(revoked.Kind), "prefix": revoked.Prefix}, now,
		)
		if err != nil {
			return err
		}
		if _, err := uc.audit.Append(ctx, tx.Raw, event); err != nil {
			return fmt.Errorf("audit api key revoke: %w", err)
		}
		result = stored
		return nil
	})
	if err != nil {
		return domain.APIKey{}, err
	}
	return result, nil
}
