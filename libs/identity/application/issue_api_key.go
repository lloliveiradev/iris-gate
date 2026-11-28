package application

import (
	"context"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// IssueAPIKeyInput is the merchant and the scopes of the key to issue.
type IssueAPIKeyInput struct {
	MerchantID uuid.UUID
	Scopes     []string
}

// IssueAPIKeyOutput returns the stored API key and its plaintext token. The
// token is visible only once: after this return, only the hash survives.
type IssueAPIKeyOutput struct {
	APIKey domain.APIKey
	Token  string // format `irk_<prefix>.<secret>`
}

// IssueAPIKeyUseCase issues a secret API key for a merchant.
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

// Execute issues a secret key named domain.LegacyAPIKeyName, as irisctl did
// before keys had a kind and a name; task 08.10 adds both to the input.
func (uc *IssueAPIKeyUseCase) Execute(ctx context.Context, in IssueAPIKeyInput) (IssueAPIKeyOutput, error) {
	if _, err := uc.merchants.GetByID(ctx, in.MerchantID); err != nil {
		return IssueAPIKeyOutput{}, err
	}

	prefix, secret, err := uc.secrets.NewToken()
	if err != nil {
		return IssueAPIKeyOutput{}, err
	}
	hash, err := uc.hasher.Hash(secret)
	if err != nil {
		return IssueAPIKeyOutput{}, err
	}

	scopes := in.Scopes
	if scopes == nil {
		scopes = []string{}
	}

	now := uc.clock.Now()
	k := domain.APIKey{
		ID:         uc.ids.NewUUID(),
		MerchantID: in.MerchantID,
		Kind:       domain.APIKeySecret,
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
		Token:  domain.FormatToken(prefix, secret),
	}, nil
}
