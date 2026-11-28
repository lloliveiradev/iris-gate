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

// newAuthenticator wires the access middleware every protected route runs
// behind. API keys always authenticate. Access tokens authenticate only when
// the signing keys are configured (ADR-0006); without them every access token
// answers 401, and nothing falls back to an unsigned or default key.
//
// Identity tables have no row-level security (phase 08 plan, Option B), so
// the identity repositories read through the iris_app pool directly.
func newAuthenticator(cfg config.Config, pool *pgxpool.Pool) (*identityhttp.Authenticator, error) {
	merchants, keys := identitypg.New(pool).Repos()
	clock := identityapp.SystemClock{}
	apiKeys := identityapp.NewAuthenticateAPIKeyUseCase(keys, merchants, identityhasher.NewDefault(), clock)

	if cfg.JWTSigningKeys == "" && cfg.JWTActiveKID == "" {
		return identityhttp.NewAuthenticator(apiKeys, nil, clock), nil
	}

	keySet, err := tokens.ParseKeySet(string(cfg.JWTSigningKeys), cfg.JWTActiveKID, clock.Now())
	if err != nil {
		return nil, fmt.Errorf("access-token signing keys: %w", err)
	}
	accessTokens := identityapp.NewAuthenticateAccessTokenUseCase(
		tokens.NewAccessTokenVerifier(tokens.NewVerifier(keySet)),
		identitypg.NewUsersRepo(pool),
		identitypg.NewMembershipsRepo(pool),
		identitypg.NewPlatformStaffRepo(pool),
		merchants,
	)
	return identityhttp.NewAuthenticator(apiKeys, accessTokens, clock), nil
}
