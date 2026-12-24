package application

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// SuspendMerchantInput asks the platform to suspend an active merchant. Reason
// is optional and goes only into the audit event data (owner decision 18).
type SuspendMerchantInput struct {
	Principal  domain.Principal
	MerchantID uuid.UUID
	Reason     string
}

// SuspendMerchantDeps are the collaborators of SuspendMerchantUseCase.
type SuspendMerchantDeps struct {
	Transactor PlatformMerchantTransitionTransactor
	Audit      AuditLog
	IDs        IDGen
	Clock      Clock
}

// SuspendMerchantUseCase moves an active merchant to suspended and appends
// merchant.suspended in the same transaction.
type SuspendMerchantUseCase struct {
	tr platformMerchantTransitioner
}

// NewSuspendMerchantUseCase wires the use case.
func NewSuspendMerchantUseCase(deps SuspendMerchantDeps) *SuspendMerchantUseCase {
	return &SuspendMerchantUseCase{
		tr: platformMerchantTransitioner{
			tx:    deps.Transactor,
			audit: deps.Audit,
			ids:   deps.IDs,
			clock: deps.Clock,
		},
	}
}

// Execute suspends the merchant. Only a platform user holding merchants.manage
// may call it; anyone else answers ErrInsufficientRole before any read. A
// missing merchant answers domain.ErrMerchantNotFound. Any status other than
// active, including suspended, answers domain.ErrInvalidStatusTransition with
// no write and no audit row. Suspension takes effect on payments and refresh
// through existing status checks; refresh families are not revoked here.
func (uc *SuspendMerchantUseCase) Execute(ctx context.Context, in SuspendMerchantInput) (domain.Merchant, error) {
	return uc.tr.execute(ctx, platformMerchantTransitionSpec{
		principal:       in.Principal,
		merchantID:      in.MerchantID,
		action:          ActionMerchantSuspended,
		apply:           func(m *domain.Merchant, at time.Time) error { return m.Suspend(at) },
		normalizeReason: func() (string, error) { return normalizeSuspendReason(in.Reason) },
	})
}
