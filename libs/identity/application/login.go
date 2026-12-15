package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// timingParitySecret is hashed once at construction. Its hash stands in for a
// password hash when the email is unknown or the user has no password, so
// those answers cost one Argon2id verification, like a wrong password. It
// protects nothing and is not a credential.
const timingParitySecret = "iris-gate-login-timing-parity"

// reasonEmailOrPassword is the one reason of every login refusal: unknown
// email, no password, wrong password, and a right password on a user,
// membership, merchant or staff record that may not hold the session. Not
// even the wrapped message tells them apart, so a log or a caller printing
// the error cannot enumerate accounts.
const reasonEmailOrPassword = "email or password mismatch"

// LoginInput is a sign-in attempt.
type LoginInput struct {
	Email    string
	Password string
	Audience domain.Audience
	// MerchantID picks the merchant of a dashboard session; uuid.Nil picks the
	// oldest active membership whose merchant is not suspended. It must be
	// uuid.Nil for the platform audience.
	MerchantID uuid.UUID
}

// LoginDeps are the collaborators of LoginUseCase.
type LoginDeps struct {
	Users         UserRepo
	Memberships   MembershipRepo
	Staff         PlatformStaffRepo
	Merchants     MerchantRepo
	RefreshTokens RefreshTokenCreator
	Hasher        Hasher
	Issuer        AccessTokenIssuer
	Tokens        OpaqueTokenGen
	IDs           IDGen
	Clock         Clock
	// RefreshTokenTTL is DefaultRefreshTokenTTL when zero.
	RefreshTokenTTL time.Duration
}

// LoginUseCase signs a user in with email and password and opens a session:
// a new refresh-token family and an access token (phase 08 task 08.6).
type LoginUseCase struct {
	deps      LoginDeps
	dummyHash string
}

// NewLoginUseCase wires the use case and precomputes the timing-parity hash
// with the production hasher, so its cost matches a real password hash.
func NewLoginUseCase(deps LoginDeps) (*LoginUseCase, error) {
	if deps.RefreshTokenTTL < 0 {
		return nil, fmt.Errorf("%w: refresh token ttl must not be negative", domain.ErrValidation)
	}
	if deps.RefreshTokenTTL == 0 {
		deps.RefreshTokenTTL = DefaultRefreshTokenTTL
	}
	dummy, err := deps.Hasher.Hash(timingParitySecret)
	if err != nil {
		return nil, fmt.Errorf("hash timing-parity secret: %w", err)
	}
	return &LoginUseCase{deps: deps, dummyHash: dummy}, nil
}

// Execute checks the credentials and the session scope and returns the new
// session. Every reason to refuse — unknown email, wrong password, disabled
// or unverified user, no usable membership or staff record — answers an error
// wrapping domain.ErrInvalidCredentials, so the caller cannot enumerate
// accounts. An unknown audience answers domain.ErrValidation.
func (uc *LoginUseCase) Execute(ctx context.Context, in LoginInput) (SessionTokens, error) {
	if !in.Audience.Valid() {
		return SessionTokens{}, fmt.Errorf("%w: audience %q", domain.ErrValidation, in.Audience)
	}
	if in.Audience == domain.AudiencePlatform && in.MerchantID != uuid.Nil {
		return SessionTokens{}, fmt.Errorf("%w: a platform session has no merchant", domain.ErrValidation)
	}
	user, err := uc.authenticate(ctx, in.Email, in.Password)
	if err != nil {
		return SessionTokens{}, err
	}
	merchantID, role, err := uc.scope(ctx, user.ID, in)
	if errors.Is(err, errSessionNotAllowed) {
		return SessionTokens{}, rejectCredentials(reasonEmailOrPassword)
	}
	if err != nil {
		return SessionTokens{}, err
	}
	return uc.openSession(ctx, user.ID, in.Audience, merchantID, role)
}

// authenticate always runs exactly one password verification, against the
// user's hash or against the dummy hash, before it decides.
func (uc *LoginUseCase) authenticate(ctx context.Context, email, password string) (domain.User, error) {
	user, err := uc.deps.Users.GetByEmail(ctx, email)
	if err != nil && !errors.Is(err, domain.ErrUserNotFound) {
		return domain.User{}, fmt.Errorf("load user: %w", err)
	}
	found := err == nil && user.PasswordHash != ""
	hash := uc.dummyHash
	if found {
		hash = user.PasswordHash
	}
	ok, err := uc.deps.Hasher.Verify(password, hash)
	if err != nil {
		return domain.User{}, fmt.Errorf("verify password: %w", err)
	}
	if !found || !ok {
		return domain.User{}, rejectCredentials(reasonEmailOrPassword)
	}
	if err := requireSessionUser(user); err != nil {
		return domain.User{}, rejectCredentials(reasonEmailOrPassword)
	}
	return user, nil
}

// scope returns the merchant and role of the new session.
func (uc *LoginUseCase) scope(ctx context.Context, userID uuid.UUID, in LoginInput) (uuid.UUID, string, error) {
	if in.Audience == domain.AudiencePlatform {
		role, err := platformSessionRole(ctx, uc.deps.Staff, userID)
		return uuid.Nil, role, err
	}
	if in.MerchantID != uuid.Nil {
		role, err := merchantSessionRole(ctx, uc.deps.Memberships, uc.deps.Merchants, in.MerchantID, userID)
		return in.MerchantID, role, err
	}
	return uc.defaultMerchant(ctx, userID)
}

// defaultMerchant picks the oldest active membership whose merchant is not
// suspended.
func (uc *LoginUseCase) defaultMerchant(ctx context.Context, userID uuid.UUID) (uuid.UUID, string, error) {
	memberships, err := uc.deps.Memberships.ListActiveByUser(ctx, userID)
	if err != nil {
		return uuid.Nil, "", fmt.Errorf("list memberships: %w", err)
	}
	for _, m := range memberships {
		role, err := merchantSessionRole(ctx, uc.deps.Memberships, uc.deps.Merchants, m.MerchantID, userID)
		if errors.Is(err, errSessionNotAllowed) {
			continue
		}
		if err != nil {
			return uuid.Nil, "", err
		}
		return m.MerchantID, role, nil
	}
	return uuid.Nil, "", sessionNotAllowed("no usable membership")
}

// openSession creates the refresh-token family and signs the access token. A
// password sign-in proves the password now, so auth_time is now.
func (uc *LoginUseCase) openSession(
	ctx context.Context,
	userID uuid.UUID,
	audience domain.Audience,
	merchantID uuid.UUID,
	role string,
) (SessionTokens, error) {
	now := uc.deps.Clock.Now()
	opener := sessionOpener{
		issuer: uc.deps.Issuer, tokens: uc.deps.Tokens, ids: uc.deps.IDs, ttl: uc.deps.RefreshTokenTTL,
	}
	return opener.open(ctx, uc.deps.RefreshTokens, newSession{
		userID: userID, audience: audience, merchantID: merchantID, role: role, authTime: now,
	}, now)
}

// newSession is who a new session belongs to and when that user last proved
// the account (the auth_time claim).
type newSession struct {
	userID     uuid.UUID
	audience   domain.Audience
	merchantID uuid.UUID
	role       string
	authTime   time.Time
}

// sessionOpener opens a session: a new refresh-token family and an access
// token. Login and invitation accept share it.
type sessionOpener struct {
	issuer AccessTokenIssuer
	tokens OpaqueTokenGen
	ids    IDGen
	ttl    time.Duration
}

// open stores the first refresh token of a new family through store and
// returns the session. The access token is signed first, so a signing failure
// writes nothing.
func (o sessionOpener) open(ctx context.Context, store RefreshTokenCreator, s newSession, now time.Time) (SessionTokens, error) {
	familyID := o.ids.NewUUID()
	raw, err := o.tokens.NewOpaqueToken()
	if err != nil {
		return SessionTokens{}, fmt.Errorf("generate refresh token: %w", err)
	}
	token, err := domain.NewRefreshToken(domain.RefreshTokenParams{
		ID:         o.ids.NewUUID(),
		UserID:     s.userID,
		FamilyID:   familyID,
		Audience:   s.audience,
		MerchantID: s.merchantID,
		TokenHash:  HashRefreshToken(raw),
		AuthTime:   s.authTime,
		ExpiresAt:  now.Add(o.ttl),
	}, now)
	if err != nil {
		return SessionTokens{}, fmt.Errorf("new refresh token: %w", err)
	}
	issued, err := o.issuer.Issue(AccessTokenRequest{
		UserID:     s.userID,
		Audience:   s.audience,
		MerchantID: s.merchantID,
		Role:       s.role,
		SessionID:  familyID.String(),
		AuthTime:   s.authTime,
	})
	if err != nil {
		return SessionTokens{}, fmt.Errorf("issue access token: %w", err)
	}
	if err := store.Create(ctx, token); err != nil {
		return SessionTokens{}, fmt.Errorf("store refresh token: %w", err)
	}
	return SessionTokens{
		AccessToken:          issued.Token,
		AccessTokenExpiresIn: issued.ExpiresIn,
		AuthTime:             s.authTime,
		RefreshToken:         raw,
		RefreshExpiresAt:     token.ExpiresAt,
		SessionID:            familyID.String(),
		Audience:             s.audience,
		MerchantID:           s.merchantID,
	}, nil
}
