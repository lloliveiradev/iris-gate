package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// ErrMerchantNotActive is returned when the caller is an active member of the
// target merchant but that merchant may not be used: it is suspended, or its
// status is one this use case does not know. The route maps it to 403
// merchant_not_active. A pending merchant is not refused (owner decision 15).
var ErrMerchantNotActive = errors.New("merchant not active")

// SwitchMerchantInput is the signed-in dashboard user asking for an access
// token scoped to another merchant they belong to.
type SwitchMerchantInput struct {
	Principal        domain.Principal
	TargetMerchantID uuid.UUID
}

// SwitchMerchantOutput is the access token scoped to the target merchant.
type SwitchMerchantOutput struct {
	AccessToken string
	ExpiresIn   time.Duration
	// AuthTime is the caller's auth_time, carried over unchanged: switching
	// merchants does not prove the password again.
	AuthTime   time.Time
	MerchantID uuid.UUID
	Role       domain.Role
}

// SwitchMerchantDeps are the collaborators of SwitchMerchantUseCase.
type SwitchMerchantDeps struct {
	Memberships MembershipRepo
	Merchants   MerchantRepo
	Issuer      AccessTokenIssuer
}

// SwitchMerchantUseCase issues an access token for another active membership
// of the caller, keeping the session and the auth_time of the current token.
type SwitchMerchantUseCase struct {
	memberships MembershipRepo
	merchants   MerchantRepo
	issuer      AccessTokenIssuer
}

// NewSwitchMerchantUseCase wires the use case.
func NewSwitchMerchantUseCase(deps SwitchMerchantDeps) *SwitchMerchantUseCase {
	return &SwitchMerchantUseCase{memberships: deps.Memberships, merchants: deps.Merchants, issuer: deps.Issuer}
}

// Execute issues the token. The answers, none of which issues anything:
//   - a principal that is not a dashboard user with a session and an
//     auth_time: domain.ErrAccessTokenInvalid;
//   - no active membership of the caller in the target merchant, whether the
//     merchant exists or not: domain.ErrMembershipNotFound, so existence is
//     not leaked;
//   - an active membership of a merchant that is not active or pending:
//     ErrMerchantNotActive.
//
// The role of the new token is the membership role read from the database.
func (uc *SwitchMerchantUseCase) Execute(ctx context.Context, in SwitchMerchantInput) (SwitchMerchantOutput, error) {
	p := in.Principal
	if p.Type != domain.PrincipalUser || p.Audience != domain.AudienceDashboard ||
		p.ID == uuid.Nil || p.SessionID == "" || p.AuthTime.IsZero() {
		return SwitchMerchantOutput{}, fmt.Errorf("%w: not a dashboard user session", domain.ErrAccessTokenInvalid)
	}
	if in.TargetMerchantID == uuid.Nil {
		return SwitchMerchantOutput{}, fmt.Errorf("%w: target_merchant_id required", domain.ErrValidation)
	}
	membership, err := uc.activeMembership(ctx, in.TargetMerchantID, p.ID)
	if err != nil {
		return SwitchMerchantOutput{}, err
	}
	if err := uc.requireUsableMerchant(ctx, in.TargetMerchantID); err != nil {
		return SwitchMerchantOutput{}, err
	}
	issued, err := uc.issuer.Issue(AccessTokenRequest{
		UserID:     p.ID,
		Audience:   domain.AudienceDashboard,
		MerchantID: membership.MerchantID,
		Role:       string(membership.Role),
		SessionID:  p.SessionID,
		AuthTime:   p.AuthTime,
	})
	if err != nil {
		return SwitchMerchantOutput{}, fmt.Errorf("issue access token: %w", err)
	}
	return SwitchMerchantOutput{
		AccessToken: issued.Token,
		ExpiresIn:   issued.ExpiresIn,
		AuthTime:    p.AuthTime,
		MerchantID:  membership.MerchantID,
		Role:        membership.Role,
	}, nil
}

func (uc *SwitchMerchantUseCase) activeMembership(ctx context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	m, err := uc.memberships.Get(ctx, merchantID, userID)
	if err != nil {
		if errors.Is(err, domain.ErrMembershipNotFound) {
			return domain.Membership{}, err
		}
		return domain.Membership{}, fmt.Errorf("load membership: %w", err)
	}
	if m.MerchantID != merchantID || m.UserID != userID || m.Status != domain.MembershipActive {
		return domain.Membership{}, fmt.Errorf("%w: no active membership", domain.ErrMembershipNotFound)
	}
	return m, nil
}

// requireUsableMerchant refuses a merchant that is neither active nor
// pending. A missing merchant is reported as a missing membership.
func (uc *SwitchMerchantUseCase) requireUsableMerchant(ctx context.Context, merchantID uuid.UUID) error {
	merchant, err := uc.merchants.GetByID(ctx, merchantID)
	if errors.Is(err, domain.ErrMerchantNotFound) {
		return fmt.Errorf("%w: merchant not found", domain.ErrMembershipNotFound)
	}
	if err != nil {
		return fmt.Errorf("load merchant: %w", err)
	}
	switch merchant.Status {
	case domain.MerchantActive, domain.MerchantPending:
		return nil
	default:
		return fmt.Errorf("%w: merchant is %s", ErrMerchantNotActive, merchant.Status)
	}
}
