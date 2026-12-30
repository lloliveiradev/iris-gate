package main

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/apps/api/internal/config"

	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/infra/gracecache"
	identityhasher "github.com/iris-gate/iris-gate/libs/identity/infra/hasher"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
	identitypg "github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/identity/infra/ratelimit"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
)

// Default locale-prefixed dashboard paths appended to cfg.PublicWebURL for
// outbound verification, password-reset and invitation emails.
const (
	verifyEmailLinkPath   = "/en/verify-email"
	passwordResetLinkPath = "/en/password-reset"
	invitationLinkPath    = "/en/invitations"
)

// newIdentityDeps wires the access middleware every protected route runs
// behind, and the identity routes. API keys always authenticate. Access
// tokens authenticate only when the signing keys are configured (ADR-0006);
// without them every access token answers 401, the JWKS is an empty set, and
// nothing falls back to an unsigned or default key.
//
// Identity tables have no row-level security (phase 08 plan, Option B), so
// the identity repositories read through the iris_app pool directly.
// platformPool runs as iris_platform, which holds SELECT only: it backs the
// platform merchant listing, and platform writes stay on pool.
func newIdentityDeps(cfg config.Config, pool, platformPool *pgxpool.Pool) (identityhttp.Deps, error) {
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
	sessionTx := identitypg.NewSessionTransactor(pool)
	refreshSession, err := identityapp.NewRefreshSessionUseCase(identityapp.RefreshSessionDeps{
		Transactor:      sessionTx,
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
	switchMerchant := identityapp.NewSwitchMerchantUseCase(identityapp.SwitchMerchantDeps{
		Transactor: sessionTx,
		Issuer:     tokenIssuer,
		Tokens:     opaqueTokens,
		IDs:        ids,
		Clock:      clock,
	})

	smtpMailer, err := mailer.NewSMTP(mailer.Config{
		Host:     cfg.Mailer.Host,
		Port:     cfg.Mailer.Port,
		From:     cfg.Mailer.From,
		Username: cfg.Mailer.Username,
		Password: string(cfg.Mailer.Password),
		TLSMode:  mailer.TLSMode(cfg.Mailer.TLSMode),
		Logger:   slog.Default(),
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("smtp mailer: %w", err)
	}
	verifyURLBase, resetURLBase := credentialMailURLs(cfg.PublicWebURL)
	signupTx := identitypg.NewSignupTransactor(pool)
	credentialTx := identitypg.NewCredentialTransactor(pool)
	passwordResetTx := identitypg.NewPasswordResetTransactor(pool)

	signUp, err := identityapp.NewSignUpUseCase(identityapp.SignUpDeps{
		Transactor:    signupTx,
		Hasher:        hasher,
		Mail:          smtpMailer,
		Tokens:        opaqueTokens,
		IDs:           ids,
		Clock:         clock,
		Render:        mailer.VerificationMessage,
		VerifyURLBase: verifyURLBase,
		Logger:        slog.Default(),
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("signup use case: %w", err)
	}
	verifyEmail, err := identityapp.NewVerifyEmailUseCase(identityapp.VerifyEmailDeps{
		Transactor: credentialTx,
		Clock:      clock,
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("verify email use case: %w", err)
	}
	resendVerification, err := identityapp.NewResendVerificationUseCase(identityapp.ResendVerificationDeps{
		Users:         users,
		Tx:            identitypg.NewEmailVerificationTransactor(pool),
		Hasher:        hasher,
		Mail:          smtpMailer,
		Tokens:        opaqueTokens,
		IDs:           ids,
		Clock:         clock,
		Render:        mailer.VerificationMessage,
		VerifyURLBase: verifyURLBase,
		Logger:        slog.Default(),
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("resend verification use case: %w", err)
	}
	requestPasswordReset, err := identityapp.NewRequestPasswordResetUseCase(identityapp.RequestPasswordResetDeps{
		Users:        users,
		Tx:           passwordResetTx,
		Hasher:       hasher,
		Mail:         smtpMailer,
		Tokens:       opaqueTokens,
		IDs:          ids,
		Clock:        clock,
		Render:       mailer.PasswordResetMessage,
		ResetURLBase: resetURLBase,
		Logger:       slog.Default(),
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("request password reset use case: %w", err)
	}
	confirmPasswordReset, err := identityapp.NewConfirmPasswordResetUseCase(identityapp.ConfirmPasswordResetDeps{
		Transactor: credentialTx,
		Hasher:     hasher,
		Clock:      clock,
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("confirm password reset use case: %w", err)
	}
	changePassword, err := identityapp.NewChangePasswordUseCase(identityapp.ChangePasswordDeps{
		Users:      users,
		Transactor: credentialTx,
		Hasher:     hasher,
		Clock:      clock,
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("change password use case: %w", err)
	}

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
	rateLimits, err := identityhttp.NewRateLimits(identityhttp.RateLimitsConfig{
		NewLimiter:      func() identityapp.RateLimiter { return ratelimit.NewMemory(clock, ratelimit.DefaultMaxKeys) },
		ClientIP:        ratelimit.NewClientIPResolver(cfg.TrustedProxies),
		LoginPerMinute:  cfg.LoginPerMinute,
		SignUpPerMinute: cfg.SignUpPerMinute,
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("rate limits: %w", err)
	}
	auditEvents := identitypg.NewAuditEventsRepo(pool)
	membershipTx := identitypg.NewMembershipTransactor(pool)
	listMembers := identityapp.NewListMembersUseCase(memberships, users)
	changeMemberRole := identityapp.NewChangeMemberRoleUseCase(identityapp.ChangeMemberRoleDeps{
		Transactor: membershipTx,
		Audit:      auditEvents,
		IDs:        ids,
		Clock:      clock,
	})
	removeMember := identityapp.NewRemoveMemberUseCase(identityapp.RemoveMemberDeps{
		Transactor: membershipTx,
		Audit:      auditEvents,
		IDs:        ids,
		Clock:      clock,
	})
	transferOwnership := identityapp.NewTransferOwnershipUseCase(identityapp.TransferOwnershipDeps{
		Transactor: membershipTx,
		Audit:      auditEvents,
		IDs:        ids,
		Clock:      clock,
	})
	invitationTx := identitypg.NewInvitationTransactor(pool)
	invitationsRepo := identitypg.NewInvitationsRepo(pool)
	createInvitation, err := identityapp.NewInviteMemberUseCase(identityapp.InviteMemberDeps{
		Transactor:    invitationTx,
		Audit:         auditEvents,
		Mail:          smtpMailer,
		Tokens:        opaqueTokens,
		IDs:           ids,
		Clock:         clock,
		Render:        mailer.InvitationMessage,
		AcceptURLBase: invitationMailURLBase(cfg.PublicWebURL),
		Logger:        slog.Default(),
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("create invitation use case: %w", err)
	}
	listInvitations := identityapp.NewListInvitationsUseCase(invitationsRepo, clock)
	revokeInvitation := identityapp.NewRevokeInvitationUseCase(identityapp.RevokeInvitationDeps{
		Transactor: invitationTx,
		Audit:      auditEvents,
		IDs:        ids,
		Clock:      clock,
	})
	acceptInvitation, err := identityapp.NewAcceptInvitationUseCase(identityapp.AcceptInvitationDeps{
		Invitations:     invitationsRepo,
		Users:           users,
		Merchants:       merchants,
		Transactor:      invitationTx,
		Audit:           auditEvents,
		Hasher:          hasher,
		Issuer:          tokenIssuer,
		Tokens:          opaqueTokens,
		IDs:             ids,
		Clock:           clock,
		RefreshTokenTTL: cfg.RefreshTokenTTL,
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("accept invitation use case: %w", err)
	}
	keySecrets := identityhasher.SecretGenerator{}
	apiKeyLifecycleTx := identitypg.NewAPIKeyLifecycleTransactor(pool)
	createAPIKey, err := identityapp.NewIssueAPIKeyUseCase(identityapp.IssueAPIKeyDeps{
		Tx:      identitypg.NewIssueAPIKeyTransactor(pool),
		Audit:   auditEvents,
		Hasher:  hasher,
		Secrets: keySecrets,
		Clock:   clock,
		IDs:     ids,
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("create api key use case: %w", err)
	}
	rollAPIKey := identityapp.NewRollAPIKeyUseCase(identityapp.RollAPIKeyDeps{
		Keys:       keys,
		Transactor: apiKeyLifecycleTx,
		Audit:      auditEvents,
		Hasher:     hasher,
		Secrets:    keySecrets,
		IDs:        ids,
		Clock:      clock,
	})
	revokeAPIKey := identityapp.NewRevokeAPIKeyUseCase(identityapp.RevokeAPIKeyDeps{
		Transactor: apiKeyLifecycleTx,
		Audit:      auditEvents,
		IDs:        ids,
		Clock:      clock,
	})
	listAuditEvents := identityapp.NewListAuditEventsUseCase(auditEvents)
	createPlatformMerchant, err := identityapp.NewCreatePlatformMerchantUseCase(identityapp.CreatePlatformMerchantDeps{
		Transactor:    identitypg.NewPlatformMerchantCreateTransactor(pool),
		Audit:         auditEvents,
		Mail:          smtpMailer,
		Tokens:        opaqueTokens,
		IDs:           ids,
		Clock:         clock,
		Render:        mailer.InvitationMessage,
		AcceptURLBase: invitationMailURLBase(cfg.PublicWebURL),
		Logger:        slog.Default(),
	})
	if err != nil {
		return identityhttp.Deps{}, fmt.Errorf("create platform merchant use case: %w", err)
	}
	merchantTransitionTx := identitypg.NewPlatformMerchantTransitionTransactor(pool)
	approveMerchant := identityapp.NewApproveMerchantUseCase(identityapp.ApproveMerchantDeps{
		Transactor: merchantTransitionTx,
		Audit:      auditEvents,
		IDs:        ids,
		Clock:      clock,
	})
	suspendMerchant := identityapp.NewSuspendMerchantUseCase(identityapp.SuspendMerchantDeps{
		Transactor: merchantTransitionTx,
		Audit:      auditEvents,
		IDs:        ids,
		Clock:      clock,
	})
	reactivateMerchant := identityapp.NewReactivateMerchantUseCase(identityapp.ReactivateMerchantDeps{
		Transactor: merchantTransitionTx,
		Audit:      auditEvents,
		IDs:        ids,
		Clock:      clock,
	})
	return identityhttp.Deps{
		RequireAccess:          auth.RequireAccess,
		RateLimits:             rateLimits,
		JWKS:                   jwksPublisher(keySet),
		SignUp:                 signUp,
		VerifyEmail:            verifyEmail,
		ResendVerification:     resendVerification,
		Login:                  login,
		RefreshSession:         refreshSession,
		Logout:                 logout,
		RequestPasswordReset:   requestPasswordReset,
		ConfirmPasswordReset:   confirmPasswordReset,
		ChangePassword:         changePassword,
		Reauthenticate:         reauthenticate,
		SwitchMerchant:         switchMerchant,
		ChangeMyName:           identityapp.NewChangeMyNameUseCase(users),
		ListMyMemberships:      identityapp.NewListMyMembershipsUseCase(memberships),
		ListMembers:            listMembers,
		ChangeMemberRole:       changeMemberRole,
		RemoveMember:           removeMember,
		TransferOwnership:      transferOwnership,
		ListInvitations:        listInvitations,
		CreateInvitation:       createInvitation,
		RevokeInvitation:       revokeInvitation,
		AcceptInvitation:       acceptInvitation,
		InvitationSessions:     identityhttp.NewInvitationSessionResolver(accessTokens),
		ListAPIKeys:            identityapp.NewListAPIKeysUseCase(keys, clock),
		CreateAPIKey:           createAPIKey,
		RollAPIKey:             rollAPIKey,
		RevokeAPIKey:           revokeAPIKey,
		ListAuditEvents:        listAuditEvents,
		ListPlatformMerchants:  identityapp.NewListPlatformMerchantsUseCase(identitypg.NewPlatformMerchantsLister(platformPool)),
		CreatePlatformMerchant: createPlatformMerchant,
		ApproveMerchant:        approveMerchant,
		SuspendMerchant:        suspendMerchant,
		ReactivateMerchant:     reactivateMerchant,
		Clock:                  clock,
	}, nil
}

// normalizePublicWebOrigin trims whitespace and trailing slashes from the
// configured public web origin. An empty origin stays empty so the use case
// constructors fail closed instead of fabricating a link.
func normalizePublicWebOrigin(publicWebURL string) string {
	return strings.TrimRight(strings.TrimSpace(publicWebURL), "/")
}

// credentialMailURLs builds the verification and password-reset URL bases from
// the configured public web origin.
func credentialMailURLs(publicWebURL string) (verifyBase, resetBase string) {
	base := normalizePublicWebOrigin(publicWebURL)
	if base == "" {
		return "", ""
	}
	return base + verifyEmailLinkPath, base + passwordResetLinkPath
}

// invitationMailURLBase builds the invitation acceptance URL base from the
// configured public web origin.
func invitationMailURLBase(publicWebURL string) string {
	base := normalizePublicWebOrigin(publicWebURL)
	if base == "" {
		return ""
	}
	return base + invitationLinkPath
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
