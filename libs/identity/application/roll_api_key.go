package application

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// RollAPIKeyInput asks to replace one API key of the merchant. A key of
// another merchant is not found.
type RollAPIKeyInput struct {
	MerchantID uuid.UUID
	KeyID      uuid.UUID
	// Overlap is how long the old key keeps working: nil for
	// domain.DefaultRollOverlap, otherwise 0..domain.MaxRollOverlap.
	Overlap *time.Duration
	Actor   actor.Actor
}

// RollAPIKeyOutput is the rolled key, its successor and the successor's token.
// The token is visible only here: for secret and restricted keys only the
// Argon2id hash of its secret is stored. String, GoString and LogValue leave
// the token and the hashes out.
type RollAPIKeyOutput struct {
	Predecessor domain.APIKey
	Successor   domain.APIKey
	Token       string
}

// String describes the roll without the token.
func (o RollAPIKeyOutput) String() string {
	return fmt.Sprintf("RollAPIKeyOutput{predecessor=%s successor=%s kind=%s token=%s}",
		o.Predecessor.ID, o.Successor.ID, o.Successor.Kind, redacted)
}

// GoString describes the roll without the token under %#v.
func (o RollAPIKeyOutput) GoString() string { return o.String() }

// LogValue implements slog.LogValuer without the token.
func (o RollAPIKeyOutput) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("predecessor_id", o.Predecessor.ID.String()),
		slog.String("successor_id", o.Successor.ID.String()),
		slog.String("kind", string(o.Successor.Kind)),
	)
}

// RollAPIKeyDeps are the collaborators of RollAPIKeyUseCase.
type RollAPIKeyDeps struct {
	Keys       OwnedAPIKeyReader
	Transactor APIKeyLifecycleTransactor
	Audit      AuditLog
	Hasher     Hasher
	Secrets    SecretGen
	IDs        IDGen
	Clock      Clock
}

// RollAPIKeyUseCase replaces an API key with a successor of the same kind,
// name and scopes, and appends api_key.rolled in the same transaction.
type RollAPIKeyUseCase struct {
	keys    OwnedAPIKeyReader
	tx      APIKeyLifecycleTransactor
	audit   AuditLog
	hasher  Hasher
	secrets SecretGen
	ids     IDGen
	clock   Clock
}

// NewRollAPIKeyUseCase wires the use case.
func NewRollAPIKeyUseCase(deps RollAPIKeyDeps) *RollAPIKeyUseCase {
	return &RollAPIKeyUseCase{
		keys:    deps.Keys,
		tx:      deps.Transactor,
		audit:   deps.Audit,
		hasher:  deps.Hasher,
		secrets: deps.Secrets,
		ids:     deps.IDs,
		clock:   deps.Clock,
	}
}

// Execute rolls the key. The answers that write nothing:
//   - an unknown id, or a key of another merchant: domain.ErrAPIKeyNotFound;
//   - a revoked key: domain.ErrAPIKeyRevoked;
//   - an expired key: domain.ErrAPIKeyExpired;
//   - an overlap out of range: domain.ErrRollOverlapOutOfRange.
//
// The successor's secret is generated and hashed before the transaction opens,
// so the row lock is never held during Argon2id. That needs the key's kind,
// which an unlocked read provides; everything is decided again on the locked
// row.
//
// Concurrent rolls of one key run one after the other on the row lock. The
// second one sees the expiry the first one saved, so either
//   - the key is still inside its overlap: the second caller gets a successor
//     of its own, and the predecessor keeps the earlier of the two expiries; or
//   - the key has expired (the first roll used overlap 0):
//     domain.ErrAPIKeyExpired.
//
// Both successors are valid keys, each with its own api_key.rolled event.
func (uc *RollAPIKeyUseCase) Execute(ctx context.Context, in RollAPIKeyInput) (RollAPIKeyOutput, error) {
	if in.MerchantID == uuid.Nil || in.KeyID == uuid.Nil {
		return RollAPIKeyOutput{}, fmt.Errorf("%w: merchant_id and api key id required", domain.ErrValidation)
	}
	acted, err := actor.New(in.Actor.Type, in.Actor.ID, in.Actor.RequestID)
	if err != nil {
		return RollAPIKeyOutput{}, fmt.Errorf("%w: actor: %w", domain.ErrValidation, err)
	}
	overlap, err := domain.RollOverlap(in.Overlap)
	if err != nil {
		return RollAPIKeyOutput{}, err
	}
	current, err := uc.keys.GetByID(ctx, in.MerchantID, in.KeyID)
	if err != nil {
		return RollAPIKeyOutput{}, err
	}
	if current.MerchantID != in.MerchantID || current.ID != in.KeyID {
		return RollAPIKeyOutput{}, domain.ErrAPIKeyNotFound
	}
	successor, token, err := uc.prepareSuccessor(current.Kind, acted)
	if err != nil {
		return RollAPIKeyOutput{}, err
	}

	var rolled RollAPIKeyOutput
	err = uc.tx.InAPIKeyLifecycleTx(ctx, func(ctx context.Context, tx APIKeyLifecycleTx) error {
		locked, err := lockOwnedAPIKey(ctx, tx.Keys, in.MerchantID, in.KeyID)
		if err != nil {
			return err
		}
		if locked.Kind != current.Kind {
			return ErrAPIKeyKindChanged
		}
		// Read the clock only once the lock is held: a time taken before waiting
		// for another roll could precede the expiry that roll just saved, and an
		// expired key would look valid. Postgres keeps microseconds, so truncating
		// makes the returned and audited expiry equal the stored one.
		now := uc.clock.Now().Truncate(time.Microsecond)
		predecessor, next, err := locked.Roll(now, overlap, successor)
		if err != nil {
			return err
		}
		if err := tx.Keys.SaveExpiry(ctx, predecessor.MerchantID, predecessor.ID, *predecessor.ExpiresAt); err != nil {
			return err
		}
		if err := tx.Keys.Create(ctx, next); err != nil {
			return err
		}
		if err := uc.appendRolled(ctx, tx.Raw, predecessor, next, overlap, acted, now); err != nil {
			return err
		}
		rolled = RollAPIKeyOutput{Predecessor: predecessor, Successor: next, Token: token}
		return nil
	})
	if err != nil {
		return RollAPIKeyOutput{}, err
	}
	return rolled, nil
}

// prepareSuccessor generates the successor's id, prefix, secret and hash, and
// the token handed to the caller. A publishable key is public: its token is
// the prefix alone, and the generated secret is dropped without being hashed.
func (uc *RollAPIKeyUseCase) prepareSuccessor(kind domain.APIKeyKind, acted actor.Actor) (domain.APIKeySuccessor, string, error) {
	prefix, secret, err := uc.secrets.NewToken()
	if err != nil {
		return domain.APIKeySuccessor{}, "", fmt.Errorf("generate api key: %w", err)
	}
	successor := domain.APIKeySuccessor{
		ID:             uc.ids.NewUUID(),
		Prefix:         prefix,
		CreatedByActor: string(acted.Type) + ":" + acted.ID,
	}
	var token string
	switch kind {
	case domain.APIKeyPublishable:
		return successor, domain.PublishableTokenScheme + "_" + prefix, nil
	case domain.APIKeySecret:
		token = domain.FormatToken(prefix, secret)
	case domain.APIKeyRestricted:
		token = domain.RestrictedTokenScheme + "_" + prefix + "." + secret
	default:
		return domain.APIKeySuccessor{}, "", fmt.Errorf("%w: kind %q", domain.ErrAPIKeyInvalid, kind)
	}
	successor.Hash, err = uc.hasher.Hash(secret)
	if err != nil {
		return domain.APIKeySuccessor{}, "", fmt.Errorf("hash api key: %w", err)
	}
	return successor, token, nil
}

// appendRolled records the roll on the predecessor. The data names both keys
// by id and public prefix, and never carries a token, a secret or a hash.
func (uc *RollAPIKeyUseCase) appendRolled(
	ctx context.Context,
	raw Tx,
	predecessor, successor domain.APIKey,
	overlap time.Duration,
	acted actor.Actor,
	now time.Time,
) error {
	event, err := domain.NewAuditEvent(
		uc.ids.NewUUID(), &predecessor.MerchantID, ActionAPIKeyRolled, apiKeyLifecycleEntityType, predecessor.ID.String(),
		acted, map[string]any{
			"kind":             string(predecessor.Kind),
			"prefix":           predecessor.Prefix,
			"successor_id":     successor.ID.String(),
			"successor_prefix": successor.Prefix,
			"overlap_seconds":  int64(overlap / time.Second),
			"expires_at":       predecessor.ExpiresAt.UTC().Format(time.RFC3339Nano),
		}, now,
	)
	if err != nil {
		return err
	}
	if _, err := uc.audit.Append(ctx, raw, event); err != nil {
		return fmt.Errorf("audit api key roll: %w", err)
	}
	return nil
}
