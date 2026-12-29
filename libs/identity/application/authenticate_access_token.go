package application

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// AuthenticateAccessTokenOutput is the principal behind an access token.
type AuthenticateAccessTokenOutput struct {
	Principal domain.Principal
	// Merchant is the merchant of a dashboard principal. It is the zero value
	// for a platform principal, who acts across merchants.
	Merchant domain.Merchant
	// User is the account behind the principal.
	User domain.User
}

// AuthenticateAccessTokenUseCase turns an access token into a principal. The
// token only says who the user is and which merchant the session is scoped
// to; the user status, the membership, its role and the platform role are
// read from the repositories on every request, so a disabled user, a removed
// membership or a role change takes effect at once.
type AuthenticateAccessTokenUseCase struct {
	tokens      TokenVerifier
	users       UserRepo
	memberships MembershipRepo
	staff       PlatformStaffRepo
	merchants   MerchantRepo
}

// NewAuthenticateAccessTokenUseCase wires the use case.
func NewAuthenticateAccessTokenUseCase(
	tokens TokenVerifier,
	users UserRepo,
	memberships MembershipRepo,
	staff PlatformStaffRepo,
	merchants MerchantRepo,
) *AuthenticateAccessTokenUseCase {
	return &AuthenticateAccessTokenUseCase{
		tokens:      tokens,
		users:       users,
		memberships: memberships,
		staff:       staff,
		merchants:   merchants,
	}
}

// Execute verifies the token as a dashboard token and, failing that, as a
// platform token, and returns the principal of its audience. Routes decide
// which audience they accept. Every reason not to trust the token or the user
// behind it answers an error wrapping domain.ErrAccessTokenInvalid.
func (uc *AuthenticateAccessTokenUseCase) Execute(ctx context.Context, token string) (AuthenticateAccessTokenOutput, error) {
	claims, err := uc.tokens.Verify(token, domain.AudienceDashboard)
	if err == nil {
		return uc.merchantUser(ctx, claims)
	}
	if !errors.Is(err, domain.ErrAccessTokenInvalid) {
		return AuthenticateAccessTokenOutput{}, fmt.Errorf("verify access token: %w", err)
	}

	claims, err = uc.tokens.Verify(token, domain.AudiencePlatform)
	if err != nil {
		return AuthenticateAccessTokenOutput{}, fmt.Errorf("verify access token: %w", err)
	}
	return uc.platformUser(ctx, claims)
}

func (uc *AuthenticateAccessTokenUseCase) merchantUser(ctx context.Context, claims AccessTokenClaims) (AuthenticateAccessTokenOutput, error) {
	user, err := uc.activeUser(ctx, claims.UserID)
	if err != nil {
		return AuthenticateAccessTokenOutput{}, err
	}

	membership, err := uc.memberships.Get(ctx, claims.MerchantID, claims.UserID)
	if errors.Is(err, domain.ErrMembershipNotFound) {
		return AuthenticateAccessTokenOutput{}, rejectAccessToken("not a member of the merchant")
	}
	if err != nil {
		return AuthenticateAccessTokenOutput{}, fmt.Errorf("load membership: %w", err)
	}
	if membership.Status != domain.MembershipActive {
		return AuthenticateAccessTokenOutput{}, rejectAccessToken("membership is not active")
	}

	merchant, err := uc.merchants.GetByID(ctx, claims.MerchantID)
	if errors.Is(err, domain.ErrMerchantNotFound) {
		return AuthenticateAccessTokenOutput{}, rejectAccessToken("merchant not found")
	}
	if err != nil {
		return AuthenticateAccessTokenOutput{}, fmt.Errorf("load merchant: %w", err)
	}

	principal, err := domain.NewUserPrincipal(membership, claims.AuthTime)
	if err != nil {
		return AuthenticateAccessTokenOutput{}, fmt.Errorf("build principal: %w", err)
	}
	return AuthenticateAccessTokenOutput{Principal: principal.WithSessionID(claims.SessionID), Merchant: merchant, User: user}, nil
}

func (uc *AuthenticateAccessTokenUseCase) platformUser(ctx context.Context, claims AccessTokenClaims) (AuthenticateAccessTokenOutput, error) {
	user, err := uc.activeUser(ctx, claims.UserID)
	if err != nil {
		return AuthenticateAccessTokenOutput{}, err
	}

	staff, err := uc.staff.GetByUserID(ctx, claims.UserID)
	if errors.Is(err, domain.ErrPlatformStaffNotFound) {
		return AuthenticateAccessTokenOutput{}, rejectAccessToken("not platform staff")
	}
	if err != nil {
		return AuthenticateAccessTokenOutput{}, fmt.Errorf("load platform staff: %w", err)
	}

	principal, err := domain.NewPlatformPrincipal(staff, claims.AuthTime)
	if err != nil {
		return AuthenticateAccessTokenOutput{}, fmt.Errorf("build principal: %w", err)
	}
	return AuthenticateAccessTokenOutput{Principal: principal.WithSessionID(claims.SessionID), User: user}, nil
}

// activeUser loads the user behind a token and rejects the token when the user
// is gone or disabled.
func (uc *AuthenticateAccessTokenUseCase) activeUser(ctx context.Context, userID uuid.UUID) (domain.User, error) {
	user, err := uc.users.GetByID(ctx, userID)
	if errors.Is(err, domain.ErrUserNotFound) {
		return domain.User{}, rejectAccessToken("user not found")
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("load user: %w", err)
	}
	if user.Status != domain.UserActive {
		return domain.User{}, rejectAccessToken("user is not active")
	}
	return user, nil
}

func rejectAccessToken(reason string) error {
	return fmt.Errorf("%w: %s", domain.ErrAccessTokenInvalid, reason)
}
