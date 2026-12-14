package application

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// IssueAPIKeyInput is the merchant, kind and scopes of the key to issue. Kind
// must be set explicitly to a valid domain.APIKeyKind.
type IssueAPIKeyInput struct {
	MerchantID uuid.UUID
	Kind       domain.APIKeyKind
	Scopes     []string
}

// IssueAPIKeyOutput returns the stored API key and its token. For secret
// (`irk_<prefix>.<secret>`) and restricted (`irr_<prefix>.<secret>`) keys the
// secret is visible only once; after this return, only the Argon2id hash
// survives. For a publishable key (`ipk_<prefix>`) there is no secret and no
// hash.
type IssueAPIKeyOutput struct {
	APIKey domain.APIKey
	Token  string
}

// IssueAPIKeyUseCase issues an API key for a merchant.
type IssueAPIKeyUseCase struct {
	merchants MerchantRepo
	keys      APIKeyRepo
	hasher    Hasher
	secrets   SecretGen
	clock     Clock
	ids       IDGen
}

// NewIssueAPIKeyUseCase wires the use case.
func NewIssueAPIKeyUseCase(
	merchants MerchantRepo,
	keys APIKeyRepo,
	hasher Hasher,
	secrets SecretGen,
	clock Clock,
	ids IDGen,
) *IssueAPIKeyUseCase {
	return &IssueAPIKeyUseCase{
		merchants: merchants,
		keys:      keys,
		hasher:    hasher,
		secrets:   secrets,
		clock:     clock,
		ids:       ids,
	}
}

// Execute issues a key of the requested kind named domain.LegacyAPIKeyName.
// Publishable keys persist no hash and keep no secret; secret and restricted
// keys hash the generated secret via Hasher.
func (uc *IssueAPIKeyUseCase) Execute(ctx context.Context, in IssueAPIKeyInput) (IssueAPIKeyOutput, error) {
	kind, err := validateAPIKeyKind(in.Kind)
	if err != nil {
		return IssueAPIKeyOutput{}, err
	}
	scopes, err := resolveAPIKeyScopes(kind, in.Scopes)
	if err != nil {
		return IssueAPIKeyOutput{}, err
	}
	if _, err := uc.merchants.GetByID(ctx, in.MerchantID); err != nil {
		return IssueAPIKeyOutput{}, err
	}

	prefix, hash, token, err := uc.issueMaterial(kind)
	if err != nil {
		return IssueAPIKeyOutput{}, err
	}
	if err := validateKindHash(kind, hash); err != nil {
		return IssueAPIKeyOutput{}, err
	}

	now := uc.clock.Now()
	k := domain.APIKey{
		ID:         uc.ids.NewUUID(),
		MerchantID: in.MerchantID,
		Kind:       kind,
		Name:       domain.LegacyAPIKeyName,
		Prefix:     prefix,
		Hash:       hash,
		Status:     domain.APIKeyActive,
		Scopes:     scopes,
		CreatedAt:  now,
	}
	if err := uc.keys.Create(ctx, k); err != nil {
		return IssueAPIKeyOutput{}, err
	}

	return IssueAPIKeyOutput{
		APIKey: k,
		Token:  token,
	}, nil
}

func validateAPIKeyKind(kind domain.APIKeyKind) (domain.APIKeyKind, error) {
	switch kind {
	case domain.APIKeySecret, domain.APIKeyRestricted, domain.APIKeyPublishable:
		return kind, nil
	default:
		return "", fmt.Errorf("%w: api key kind %q", domain.ErrValidation, kind)
	}
}

func resolveAPIKeyScopes(kind domain.APIKeyKind, requested []string) ([]string, error) {
	switch kind {
	case domain.APIKeySecret:
		if len(requested) > 0 {
			return nil, fmt.Errorf("%w: secret api keys do not accept scopes", domain.ErrValidation)
		}
		return []string{}, nil
	case domain.APIKeyPublishable:
		return []string{}, nil
	case domain.APIKeyRestricted:
		if len(requested) == 0 {
			return []string{}, nil
		}
		return slices.Clone(requested), nil
	default:
		return nil, fmt.Errorf("%w: api key kind %q", domain.ErrValidation, kind)
	}
}

// validateKindHash enforces the same invariant as domain.requireKindHash before
// persisting: publishable keys carry no hash, while secret and restricted keys
// must carry one.
func validateKindHash(kind domain.APIKeyKind, hash string) error {
	switch kind {
	case domain.APIKeyPublishable:
		if hash != "" {
			return fmt.Errorf("%w: a publishable key has no hash", domain.ErrAPIKeyInvalid)
		}
	case domain.APIKeySecret, domain.APIKeyRestricted:
		if hash == "" {
			return fmt.Errorf("%w: a %s key needs a hash", domain.ErrAPIKeyInvalid, kind)
		}
	default:
		return fmt.Errorf("%w: kind %q", domain.ErrAPIKeyInvalid, kind)
	}
	return nil
}

func (uc *IssueAPIKeyUseCase) issueMaterial(kind domain.APIKeyKind) (prefix, hash, token string, err error) {
	prefix, secret, err := uc.secrets.NewToken()
	if err != nil {
		return "", "", "", err
	}
	switch kind {
	case domain.APIKeyPublishable:
		// Publishable keys are public: keep no secret and store a NULL hash.
		return prefix, "", domain.PublishableTokenScheme + "_" + prefix, nil
	case domain.APIKeySecret:
		hash, err = uc.hasher.Hash(secret)
		if err != nil {
			return "", "", "", err
		}
		return prefix, hash, domain.FormatToken(prefix, secret), nil
	case domain.APIKeyRestricted:
		hash, err = uc.hasher.Hash(secret)
		if err != nil {
			return "", "", "", err
		}
		return prefix, hash, domain.RestrictedTokenScheme + "_" + prefix + "." + secret, nil
	default:
		return "", "", "", fmt.Errorf("%w: api key kind %q", domain.ErrValidation, kind)
	}
}
