package application

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// errSessionNotAllowed marks a user, membership, staff record or merchant
// that no longer lets the session stand. Login answers it as
// domain.ErrInvalidCredentials and refresh as domain.ErrSessionRevoked.
var errSessionNotAllowed = errors.New("session not allowed")

func sessionNotAllowed(reason string) error {
	return fmt.Errorf("%w: %s", errSessionNotAllowed, reason)
}

// requireSessionUser checks that the user may hold a session: active, with a
// verified email.
func requireSessionUser(user domain.User) error {
	if user.Status != domain.UserActive {
		return sessionNotAllowed("user is not active")
	}
	if user.EmailVerifiedAt == nil {
		return sessionNotAllowed("email is not verified")
	}
	return nil
}

// merchantSessionRole returns the role of the user's active membership in an
// active or pending merchant. A pending merchant is allowed: its users sign
// in to finish onboarding (spec 08, decided 2026-11-20). Any other status,
// suspended or one added later, refuses: the list is an allow-list.
func merchantSessionRole(
	ctx context.Context,
	memberships SessionMembershipReader,
	merchants SessionMerchantReader,
	merchantID, userID uuid.UUID,
) (string, error) {
	membership, err := memberships.Get(ctx, merchantID, userID)
	if errors.Is(err, domain.ErrMembershipNotFound) {
		return "", sessionNotAllowed("not a member of the merchant")
	}
	if err != nil {
		return "", fmt.Errorf("load membership: %w", err)
	}
	if membership.Status != domain.MembershipActive {
		return "", sessionNotAllowed("membership is not active")
	}
	merchant, err := merchants.GetByID(ctx, merchantID)
	if errors.Is(err, domain.ErrMerchantNotFound) {
		return "", sessionNotAllowed("merchant not found")
	}
	if err != nil {
		return "", fmt.Errorf("load merchant: %w", err)
	}
	switch merchant.Status {
	case domain.MerchantActive, domain.MerchantPending:
		return string(membership.Role), nil
	default:
		return "", sessionNotAllowed("merchant is not active or pending")
	}
}

// platformSessionRole returns the platform role of a staff user.
func platformSessionRole(ctx context.Context, staff SessionStaffReader, userID uuid.UUID) (string, error) {
	record, err := staff.GetByUserID(ctx, userID)
	if errors.Is(err, domain.ErrPlatformStaffNotFound) {
		return "", sessionNotAllowed("not platform staff")
	}
	if err != nil {
		return "", fmt.Errorf("load platform staff: %w", err)
	}
	return string(record.Role), nil
}
