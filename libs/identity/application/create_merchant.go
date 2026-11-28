package application

import (
	"context"
	"errors"
	"fmt"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// CreateMerchantInput holds the fields for creating a sales-led merchant.
// Active defaults to false (merchant starts pending); setting it true approves
// the merchant at creation time for local/dev onboarding.
type CreateMerchantInput struct {
	LegalName    string
	Document     string
	ContactEmail string
	Active       bool
}

// CreateMerchantUseCase validates and persists a new sales-led merchant.
type CreateMerchantUseCase struct {
	repo  MerchantRepo
	clock Clock
	ids   IDGen
}

// NewCreateMerchantUseCase returns a CreateMerchantUseCase wired to repo, clock, and ids.
func NewCreateMerchantUseCase(repo MerchantRepo, clock Clock, ids IDGen) *CreateMerchantUseCase {
	return &CreateMerchantUseCase{repo: repo, clock: clock, ids: ids}
}

// Execute creates a merchant in pending status, or active when in.Active is true.
func (uc *CreateMerchantUseCase) Execute(ctx context.Context, in CreateMerchantInput) (domain.Merchant, error) {
	now := uc.clock.Now()
	m, err := domain.NewMerchant(uc.ids.NewUUID(), in.LegalName, in.Document, in.ContactEmail, now)
	if err != nil {
		return domain.Merchant{}, err
	}
	if in.Active {
		if err := m.Approve(now); err != nil {
			return domain.Merchant{}, err
		}
	}

	if existing, err := uc.repo.GetByDocument(ctx, m.Document); err == nil {
		_ = existing
		return domain.Merchant{}, fmt.Errorf("%w", domain.ErrDocumentExists)
	} else if !errors.Is(err, domain.ErrMerchantNotFound) {
		return domain.Merchant{}, err
	}

	if err := uc.repo.Create(ctx, m); err != nil {
		return domain.Merchant{}, err
	}
	return m, nil
}
