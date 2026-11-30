package main

import (
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/apps/api/internal/config"

	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/infra/gracecache"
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
	memberships := identitypg.NewMembershipsRepo(pool)
	staff := identitypg.NewPlatformStaffRepo(pool)
	refreshTokens := identitypg.NewRefreshTokensRepo(pool)
	clock := identityapp.SystemClock{}
	ids := identityapp.UUIDGen{}
	opaqueTokens := identityapp.RandomOpaqueTokens{}
	hasher := identityhasher.NewDefault()
	apiKeys := identityapp.NewAuthenticateAPIKeyUseCase(keys, merchants, hasher, clock)

	keySet, err := loadKeySet(cfg, clock)
	if err != nil {
		return identityhttp.Deps{}, err
	}
	// A nil key set is valid for the issuer: it then refuses to sign, and
	// access tokens authenticate only when keys are configured. Deps.JWKS is
	// an interface, so it receives a non-nil empty publisher (jwksPublisher)
	// rather than that nil pointer.
	issuer := tokens.NewIssuer(keySet, tokens.WithClock(clock.Now))
	tokenIssuer := tokens.NewAccessTokenIssuer(issuer)
	reauthenticate := identityapp.NewReauthenticateUseCase(users, hasher, tokenIssuer, clock)

	login, err := identityapp.NewLoginUseCase(identityapp.LoginDeps{
		Users:           users,
		Memberships:     memberships,
		Staff:           staff,
		Merchants:       merchants,
		RefreshTokens:   refreshTokens,
		Hasher:          hasher,
		Issuer:          tokenIssuer,
		Tokens:          opaqueTokens,
		IDs:             ids,
		Clock:           clock,
		RefreshTokenTTL: cfg.RefreshTokenTTL,
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("login use case: %w", err)
	}
	refreshSession, err := identityapp.NewRefreshSessionUseCase(identityapp.RefreshSessionDeps{
		Transactor:      identitypg.NewSessionTransactor(pool),
		Issuer:          tokenIssuer,
		Tokens:          opaqueTokens,
		IDs:             ids,
		Clock:           clock,
		Cache:           gracecache.New(0),
		Logger:          slog.Default(),
		RefreshTokenTTL: cfg.RefreshTokenTTL,
		GraceWindow:     cfg.RefreshGraceWindow,
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("refresh session use case: %w", err)
	}
	logout := identityapp.NewLogoutUseCase(refreshTokens, clock)

	var accessTokens *identityapp.AuthenticateAccessTokenUseCase
	if keySet != nil {
		accessTokens = identityapp.NewAuthenticateAccessTokenUseCase(
			tokens.NewAccessTokenVerifier(tokens.NewVerifier(keySet)),
			users,
			memberships,
			staff,
			merchants,
		)
	}
	auth := identityhttp.NewAuthenticator(apiKeys, accessTokens, clock)
	listAuditEvents := identityapp.NewListAuditEventsUseCase(identitypg.NewAuditEventsRepo(pool))
	return identityhttp.Deps{
		RequireAccess:   auth.RequireAccess,
		JWKS:            jwksPublisher(keySet),
		Login:           login,
		RefreshSession:  refreshSession,
		Logout:          logout,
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

// jwksPublisher is the value stored in Deps.JWKS. loadKeySet returns a nil
// *KeySet when neither JWT env var is set. Putting that pointer in the
// JWKSPublisher interface makes a typed nil, which is not == nil, so Mount
// calls the handler with a nil concrete publisher. A non-nil empty KeySet
// still fails closed with ErrNoSigningKeys, and the handler renders
// {"keys":[]}. The issuer keeps the original pointer, including nil.
func jwksPublisher(keySet *tokens.KeySet) *tokens.KeySet {
	if keySet == nil {
		return &tokens.KeySet{}
	}
	return keySet
}
