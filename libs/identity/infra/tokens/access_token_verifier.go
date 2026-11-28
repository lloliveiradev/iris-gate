package tokens

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// AccessTokenVerifier adapts Verifier to the application.TokenVerifier port.
// It hands authentication only the claims it may trust (user, merchant,
// session, auth_time) and drops the role claim, so permissions can only come from the
// database.
type AccessTokenVerifier struct {
	verifier *Verifier
}

// NewAccessTokenVerifier returns the port adapter over verifier. A nil
// verifier rejects every token.
func NewAccessTokenVerifier(verifier *Verifier) *AccessTokenVerifier {
	return &AccessTokenVerifier{verifier: verifier}
}

// Verify checks the token for the audience and returns its trusted claims.
// Every rejection wraps domain.ErrAccessTokenInvalid.
func (a *AccessTokenVerifier) Verify(token string, audience domain.Audience) (application.AccessTokenClaims, error) {
	claims, err := a.verifier.Verify(token, string(audience))
	if err != nil {
		return application.AccessTokenClaims{}, fmt.Errorf("%w: %w", domain.ErrAccessTokenInvalid, err)
	}
	userID, err := uuid.Parse(claims.Subject)
	if err != nil {
		return application.AccessTokenClaims{}, fmt.Errorf("%w: sub is not a user id", domain.ErrAccessTokenInvalid)
	}
	out := application.AccessTokenClaims{UserID: userID, SessionID: claims.SessionID, AuthTime: claims.AuthTime}
	if audience != domain.AudienceDashboard {
		return out, nil
	}
	// A dashboard token is always scoped to one merchant.
	out.MerchantID, err = uuid.Parse(claims.MerchantID)
	if err != nil {
		return application.AccessTokenClaims{}, fmt.Errorf("%w: mid is not a merchant id", domain.ErrAccessTokenInvalid)
	}
	return out, nil
}
