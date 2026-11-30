package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// ReauthenticateInput is the signed-in user asking for step-up: the principal
// the access middleware built from the current access token, and the password
// the user typed again.
type ReauthenticateInput struct {
	Principal domain.Principal
	Password  string
}

// ReauthenticateOutput is the fresh access token.
type ReauthenticateOutput struct {
	AccessToken string
	ExpiresIn   time.Duration
	// AuthTime is the auth_time of the new token: the moment the password was
	// proved, truncated to a whole second so it matches the JWT claim.
	AuthTime time.Time
}

// ReauthenticateUseCase proves the password of the current user again and
// issues a fresh access token whose auth_time is now (step-up, to-be section
// 4.2). The new token keeps the session, the merchant and the audience of the
// current one. Routes that require step-up check the window themselves.
type ReauthenticateUseCase struct {
	users  UserRepo
	hasher Hasher
	issuer AccessTokenIssuer
	clock  Clock
}

// NewReauthenticateUseCase wires the use case.
func NewReauthenticateUseCase(users UserRepo, hasher Hasher, issuer AccessTokenIssuer, clock Clock) *ReauthenticateUseCase {
	return &ReauthenticateUseCase{users: users, hasher: hasher, issuer: issuer, clock: clock}
}

// Execute verifies the password and issues the new token. A wrong password,
// a user without a password, and a user who is gone or disabled all answer
// domain.ErrInvalidCredentials. A principal that is not a signed-in user, or
// has no session, answers domain.ErrAccessTokenInvalid.
func (uc *ReauthenticateUseCase) Execute(ctx context.Context, in ReauthenticateInput) (ReauthenticateOutput, error) {
	p := in.Principal
	if !p.IsUser() || p.ID == uuid.Nil || p.SessionID == "" {
		return ReauthenticateOutput{}, fmt.Errorf("%w: not a user session", domain.ErrAccessTokenInvalid)
	}
	if err := uc.verifyPassword(ctx, p.ID, in.Password); err != nil {
		return ReauthenticateOutput{}, err
	}

	// The JWT auth_time claim is Unix seconds (time.Time.Unix in the issuer).
	// Truncate here so the returned AuthTime and the claim are the same instant.
	now := uc.clock.Now().Truncate(time.Second)
	issued, err := uc.issuer.Issue(AccessTokenRequest{
		UserID:     p.ID,
		Audience:   p.Audience,
		MerchantID: p.MerchantID,
		Role:       principalRole(p),
		SessionID:  p.SessionID,
		AuthTime:   now,
	})
	if err != nil {
		return ReauthenticateOutput{}, fmt.Errorf("issue access token: %w", err)
	}
	return ReauthenticateOutput{AccessToken: issued.Token, ExpiresIn: issued.ExpiresIn, AuthTime: now}, nil
}

func (uc *ReauthenticateUseCase) verifyPassword(ctx context.Context, userID uuid.UUID, password string) error {
	user, err := uc.users.GetByID(ctx, userID)
	if errors.Is(err, domain.ErrUserNotFound) {
		return rejectCredentials("user not found")
	}
	if err != nil {
		return fmt.Errorf("load user: %w", err)
	}
	if user.Status != domain.UserActive {
		return rejectCredentials("user is not active")
	}
	if user.PasswordHash == "" || password == "" {
		return rejectCredentials("no password")
	}
	ok, err := uc.hasher.Verify(password, user.PasswordHash)
	if err != nil {
		return fmt.Errorf("verify password: %w", err)
	}
	if !ok {
		return rejectCredentials("password mismatch")
	}
	return nil
}

// principalRole is the role claim of the new token. It comes from the
// principal, which authentication resolved from the database for this
// request, so it is the role the current token was issued with unless the
// role has changed since.
func principalRole(p domain.Principal) string {
	if p.Type == domain.PrincipalPlatformUser {
		return string(p.PlatformRole)
	}
	return string(p.Role)
}

func rejectCredentials(reason string) error {
	return fmt.Errorf("%w: %s", domain.ErrInvalidCredentials, reason)
}
