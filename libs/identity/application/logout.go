package application

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// LogoutInput is the signed-in user ending the current session.
type LogoutInput struct {
	Principal domain.Principal
}

// LogoutUseCase revokes the refresh-token family of the current session (the
// sid claim). The access token itself lives until it expires, at most one
// access-token lifetime. Logging out twice succeeds.
type LogoutUseCase struct {
	tokens RefreshTokenFamilyRevoker
	clock  Clock
}

// NewLogoutUseCase wires the use case.
func NewLogoutUseCase(tokens RefreshTokenFamilyRevoker, clock Clock) *LogoutUseCase {
	return &LogoutUseCase{tokens: tokens, clock: clock}
}

// Execute revokes the family. A principal that is not a signed-in user, or
// whose session id is not a family id, answers domain.ErrAccessTokenInvalid.
func (uc *LogoutUseCase) Execute(ctx context.Context, in LogoutInput) error {
	p := in.Principal
	if !p.IsUser() || p.ID == uuid.Nil {
		return fmt.Errorf("%w: not a user session", domain.ErrAccessTokenInvalid)
	}
	familyID, err := uuid.Parse(p.SessionID)
	if err != nil || familyID == uuid.Nil {
		return fmt.Errorf("%w: session id is not a family id", domain.ErrAccessTokenInvalid)
	}
	if err := uc.tokens.RevokeFamily(ctx, p.ID, familyID, uc.clock.Now()); err != nil {
		return fmt.Errorf("revoke session: %w", err)
	}
	return nil
}
