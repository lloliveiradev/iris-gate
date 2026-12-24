package application

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// ApproveMerchantInput asks the platform to approve a pending merchant.
type ApproveMerchantInput struct {
	Principal  domain.Principal
	MerchantID uuid.UUID
}

// ApproveMerchantDeps are the collaborators of ApproveMerchantUseCase.
type ApproveMerchantDeps struct {
	Transactor PlatformMerchantTransitionTransactor
	Audit      AuditLog
	IDs        IDGen
	Clock      Clock
}

// ApproveMerchantUseCase moves a pending merchant to active and appends
// merchant.approved in the same transaction.
type ApproveMerchantUseCase struct {
	tr platformMerchantTransitioner
}

// NewApproveMerchantUseCase wires the use case.
func NewApproveMerchantUseCase(deps ApproveMerchantDeps) *ApproveMerchantUseCase {
	return &ApproveMerchantUseCase{
		tr: platformMerchantTransitioner{
			tx:    deps.Transactor,
			audit: deps.Audit,
			ids:   deps.IDs,
			clock: deps.Clock,
		},
	}
}

// Execute approves the merchant. Only a platform user holding merchants.manage
// may call it; anyone else answers ErrInsufficientRole before any read. A
// missing merchant answers domain.ErrMerchantNotFound. Any status other than
// pending, including active, answers domain.ErrInvalidStatusTransition with no
// write and no audit row.
func (uc *ApproveMerchantUseCase) Execute(ctx context.Context, in ApproveMerchantInput) (domain.Merchant, error) {
	return uc.tr.execute(ctx, platformMerchantTransitionSpec{
		principal:  in.Principal,
		merchantID: in.MerchantID,
		action:     ActionMerchantApproved,
		apply:      func(m *domain.Merchant, at time.Time) error { return m.Approve(at) },
	})
}
