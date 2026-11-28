package main

import (
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/apps/api/internal/config"

	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	identityhasher "github.com/iris-gate/iris-gate/libs/identity/infra/hasher"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	identitypg "github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
)

// newIdentityDeps wires the access middleware every protected route runs
// behind, and the identity routes. API keys always authenticate. Access
// tokens authenticate only when the signing keys are configured (ADR-0006);
// without them every access token answers 401, the JWKS is an empty set, and
// nothing falls back to an unsigned or default key.
//
// Identity tables have no row-level security (phase 08 plan, Option B), so
// the identity repositories read through the iris_app pool directly.
func newIdentityDeps(cfg config.Config, pool *pgxpool.Pool) (identityhttp.Deps, error) {
	merchants, keys := identitypg.New(pool).Repos()
	users := identitypg.NewUsersRepo(pool)
	clock := identityapp.SystemClock{}
	hasher := identityhasher.NewDefault()
	apiKeys := identityapp.NewAuthenticateAPIKeyUseCase(keys, merchants, hasher, clock)

	keySet, err := loadKeySet(cfg, clock)
	if err != nil {
		return identityhttp.Deps{}, err
	}
	// A nil key set is valid below: the issuer then refuses to sign, and the
	// JWKS handler serves an empty set.
	issuer := tokens.NewIssuer(keySet, tokens.WithClock(clock.Now))
	reauthenticate := identityapp.NewReauthenticateUseCase(users, hasher, tokens.NewAccessTokenIssuer(issuer), clock)

	var accessTokens *identityapp.AuthenticateAccessTokenUseCase
	if keySet != nil {
		accessTokens = identityapp.NewAuthenticateAccessTokenUseCase(
			tokens.NewAccessTokenVerifier(tokens.NewVerifier(keySet)),
			users,
			identitypg.NewMembershipsRepo(pool),
			identitypg.NewPlatformStaffRepo(pool),
			merchants,
		)
	}
	auth := identityhttp.NewAuthenticator(apiKeys, accessTokens, clock)
	listAuditEvents := identityapp.NewListAuditEventsUseCase(identitypg.NewAuditEventsRepo(pool))
	return identityhttp.Deps{
		RequireAccess:   auth.RequireAccess,
		JWKS:            keySet,
		Reauthenticate:  reauthenticate,
		ListAuditEvents: listAuditEvents,
		Clock:           clock,
	}, nil
}

// loadKeySet parses the signing keys, or returns nil when neither
// JWT_SIGNING_KEYS nor JWT_ACTIVE_KID is set. A half or malformed
// configuration fails closed.
func loadKeySet(cfg config.Config, clock identityapp.Clock) (*tokens.KeySet, error) {
	if cfg.JWTSigningKeys == "" && cfg.JWTActiveKID == "" {
		return nil, nil
	}
	keySet, err := tokens.ParseKeySet(string(cfg.JWTSigningKeys), cfg.JWTActiveKID, clock.Now())
	if err != nil {
		return nil, fmt.Errorf("access-token signing keys: %w", err)
	}
	return keySet, nil
}
