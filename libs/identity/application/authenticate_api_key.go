package application

import (
	"context"
	"errors"
	"fmt"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// AuthenticateAPIKeyOutput is the authenticated API key, the merchant that
// owns it and the principal the key acts as.
type AuthenticateAPIKeyOutput struct {
	APIKey    domain.APIKey
	Merchant  domain.Merchant
	Principal domain.Principal
}

// AuthenticateAPIKeyUseCase authenticates a secret, restricted or publishable
// API key token.
type AuthenticateAPIKeyUseCase struct {
	keys      APIKeyRepo
	merchants MerchantRepo
	hasher    Hasher
	clock     Clock
}

// NewAuthenticateAPIKeyUseCase wires the use case.
func NewAuthenticateAPIKeyUseCase(keys APIKeyRepo, merchants MerchantRepo, hasher Hasher, clock Clock) *AuthenticateAPIKeyUseCase {
	return &AuthenticateAPIKeyUseCase{keys: keys, merchants: merchants, hasher: hasher, clock: clock}
}

// Execute validates a token and returns the API key, its merchant and its
// principal.
//   - malformed token, unknown prefix, a scheme that is not the one of the
//     stored key kind, secret mismatch, expired key or a status other than
//     active → ErrAPIKeyInvalid (401)
//   - revoked key → ErrAPIKeyRevoked (403)
//
// A publishable key has no secret: its prefix alone authenticates it, and only
// as a publishable key. The scheme check is what stops `ipk_<prefix>` from
// standing in for the secret key that owns the prefix.
func (uc *AuthenticateAPIKeyUseCase) Execute(ctx context.Context, token string) (AuthenticateAPIKeyOutput, error) {
	parsed, err := domain.ParseToken(token)
	if err != nil {
		return AuthenticateAPIKeyOutput{}, err
	}

	k, err := uc.keys.GetByPrefix(ctx, parsed.Prefix)
	if errors.Is(err, domain.ErrAPIKeyNotFound) {
		// Answer as for a wrong secret, so the caller cannot tell whether the
		// prefix exists.
		return AuthenticateAPIKeyOutput{}, fmt.Errorf("%w: lookup", domain.ErrAPIKeyInvalid)
	}
	if err != nil {
		return AuthenticateAPIKeyOutput{}, fmt.Errorf("load api key: %w", err)
	}
	if k.Kind != parsed.Kind {
		return AuthenticateAPIKeyOutput{}, fmt.Errorf("%w: scheme does not match the key kind", domain.ErrAPIKeyInvalid)
	}
	if err := uc.verifySecret(parsed, k); err != nil {
		return AuthenticateAPIKeyOutput{}, err
	}

	if k.IsRevoked() {
		return AuthenticateAPIKeyOutput{}, domain.ErrAPIKeyRevoked
	}
	// Fail closed: any status other than active (an unknown or future one)
	// does not authenticate.
	if k.Status != domain.APIKeyActive {
		return AuthenticateAPIKeyOutput{}, fmt.Errorf("%w: status %q", domain.ErrAPIKeyInvalid, k.Status)
	}
	now := uc.clock.Now()
	if k.IsExpiredAt(now) {
		return AuthenticateAPIKeyOutput{}, fmt.Errorf("%w: expired", domain.ErrAPIKeyInvalid)
	}

	m, err := uc.merchants.GetByID(ctx, k.MerchantID)
	if err != nil {
		return AuthenticateAPIKeyOutput{}, fmt.Errorf("load merchant: %w", err)
	}
	principal, err := domain.NewAPIKeyPrincipal(k)
	if err != nil {
		return AuthenticateAPIKeyOutput{}, fmt.Errorf("build principal: %w", err)
	}

	// Best effort: a failed usage mark must not block authentication.
	_ = uc.keys.TouchLastUsed(ctx, k.ID, now)

	return AuthenticateAPIKeyOutput{APIKey: k, Merchant: m, Principal: principal}, nil
}

// verifySecret checks the secret of a secret or restricted key against the
// stored hash. A publishable key has neither.
func (uc *AuthenticateAPIKeyUseCase) verifySecret(parsed domain.APIKeyToken, k domain.APIKey) error {
	if parsed.Kind == domain.APIKeyPublishable {
		return nil
	}
	ok, err := uc.hasher.Verify(parsed.Secret, k.Hash)
	if err != nil {
		return fmt.Errorf("verify api key secret: %w", err)
	}
	if !ok {
		return fmt.Errorf("%w: hash mismatch", domain.ErrAPIKeyInvalid)
	}
	return nil
}
