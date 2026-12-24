package application

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// ReactivateMerchantInput asks the platform to reactivate a suspended merchant.
type ReactivateMerchantInput struct {
	Principal  domain.Principal
	MerchantID uuid.UUID
}

// ReactivateMerchantDeps are the collaborators of ReactivateMerchantUseCase.
type ReactivateMerchantDeps struct {
	Transactor PlatformMerchantTransitionTransactor
	Audit      AuditLog
	IDs        IDGen
	Clock      Clock
}

// ReactivateMerchantUseCase moves a suspended merchant back to active and
// appends merchant.reactivated in the same transaction.
type ReactivateMerchantUseCase struct {
	tr platformMerchantTransitioner
}

// NewReactivateMerchantUseCase wires the use case.
func NewReactivateMerchantUseCase(deps ReactivateMerchantDeps) *ReactivateMerchantUseCase {
	return &ReactivateMerchantUseCase{
		tr: platformMerchantTransitioner{
			tx:    deps.Transactor,
			audit: deps.Audit,
			ids:   deps.IDs,
			clock: deps.Clock,
		},
	}
}

// Execute reactivates the merchant. Only a platform user holding
// merchants.manage may call it; anyone else answers ErrInsufficientRole before
// any read. A missing merchant answers domain.ErrMerchantNotFound. Any status
// other than suspended, including active, answers
// domain.ErrInvalidStatusTransition with no write and no audit row.
func (uc *ReactivateMerchantUseCase) Execute(ctx context.Context, in ReactivateMerchantInput) (domain.Merchant, error) {
	return uc.tr.execute(ctx, platformMerchantTransitionSpec{
		principal:  in.Principal,
		merchantID: in.MerchantID,
		action:     ActionMerchantReactivated,
		apply:      func(m *domain.Merchant, at time.Time) error { return m.Reactivate(at) },
	})
}
