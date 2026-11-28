package tokens

import (
	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// AccessTokenIssuer adapts Issuer to the application.AccessTokenIssuer port.
type AccessTokenIssuer struct {
	issuer *Issuer
}

// NewAccessTokenIssuer returns the port adapter over issuer. A nil issuer, or
// one over a nil key set, fails every call with ErrNoSigningKeys.
func NewAccessTokenIssuer(issuer *Issuer) *AccessTokenIssuer {
	return &AccessTokenIssuer{issuer: issuer}
}

// Issue signs an access token for the request. A platform token carries no
// mid claim.
func (a *AccessTokenIssuer) Issue(req application.AccessTokenRequest) (application.IssuedAccessToken, error) {
	claims := Claims{
		Subject:   req.UserID.String(),
		Audience:  string(req.Audience),
		Role:      req.Role,
		SessionID: req.SessionID,
		AuthTime:  req.AuthTime,
	}
	if req.MerchantID != uuid.Nil {
		claims.MerchantID = req.MerchantID.String()
	}
	token, err := a.issuer.Issue(claims)
	if err != nil {
		return application.IssuedAccessToken{}, err
	}
	return application.IssuedAccessToken{Token: token, ExpiresIn: AccessTokenTTL}, nil
}
