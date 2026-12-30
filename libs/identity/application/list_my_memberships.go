package application

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// UserMembership is one merchant a user is an active member of, the shape of
// the UserMembership schema in libs/contracts/http/identity.openapi.yaml.
type UserMembership struct {
	MerchantID     uuid.UUID
	LegalName      string
	MerchantStatus domain.MerchantStatus
	Role           domain.Role
}

// UserMembershipLister reads a user's memberships together with their merchants.
type UserMembershipLister interface {
	// ListActiveWithMerchantByUser returns the user's active memberships across
	// merchants, whatever the merchant status, oldest membership first.
	ListActiveWithMerchantByUser(ctx context.Context, userID uuid.UUID) ([]UserMembership, error)
}

// ListMyMembershipsInput carries the authenticated caller whose memberships are
// listed. The user comes from the principal, never from the request.
type ListMyMembershipsInput struct {
	Principal domain.Principal
}

// ListMyMembershipsUseCase lists the merchants the caller may work in.
type ListMyMembershipsUseCase struct {
	memberships UserMembershipLister
}

// NewListMyMembershipsUseCase wires the use case.
func NewListMyMembershipsUseCase(memberships UserMembershipLister) *ListMyMembershipsUseCase {
	return &ListMyMembershipsUseCase{memberships: memberships}
}

// Execute returns the caller's active memberships, oldest first. It accepts
// only a merchant user principal, so an API key or a platform user answers
// ErrInsufficientRole before any read. The status of the caller's active
// merchant does not matter: a user whose merchant is suspended needs the list
// to move to another one.
func (uc *ListMyMembershipsUseCase) Execute(ctx context.Context, in ListMyMembershipsInput) ([]UserMembership, error) {
	caller, err := memberCallerOf(in.Principal)
	if err != nil {
		return nil, err
	}
	memberships, err := uc.memberships.ListActiveWithMerchantByUser(ctx, caller.userID)
	if err != nil {
		return nil, fmt.Errorf("list own memberships: %w", err)
	}
	return memberships, nil
}
