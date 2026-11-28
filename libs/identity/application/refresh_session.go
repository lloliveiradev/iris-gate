package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// EventRefreshTokenReused is the security log event of a refresh-token reuse
// (ADR-0005, section 3).
const EventRefreshTokenReused = "refresh_token_reused"

// refreshFlightTimeout bounds a shared rotation once no caller's context does.
// It matches the API request timeout, so a stuck database still frees the
// single-flight key.
const refreshFlightTimeout = 30 * time.Second

// RefreshSessionInput is the refresh token the client presents.
type RefreshSessionInput struct {
	RefreshToken string
}

// RefreshSessionDeps are the collaborators of RefreshSessionUseCase.
type RefreshSessionDeps struct {
	Transactor SessionTransactor
	Issuer     AccessTokenIssuer
	Tokens     OpaqueTokenGen
	IDs        IDGen
	Clock      Clock
	Cache      RefreshGraceCache
	// Logger receives the refresh_token_reused security event. Nil discards.
	Logger *slog.Logger
	// RefreshTokenTTL is DefaultRefreshTokenTTL when zero.
	RefreshTokenTTL time.Duration
	// GraceWindow is DefaultRefreshGraceWindow when zero.
	GraceWindow time.Duration
}

// RefreshSessionUseCase rotates a refresh token into a new one and a new
// access token, following ADR-0005:
//
//   - concurrent calls with the same token in this process share one rotation
//     (single-flight keyed by the token hash);
//   - the token row is locked (SELECT ... FOR UPDATE) for the whole decision;
//   - the user, the membership or staff record and the merchant are checked
//     again, and a session that may no longer stand has its family revoked;
//   - a token rotated within the grace window answers the cached successor,
//     or domain.ErrConcurrentRefresh on a cache miss, never revoking;
//   - a revoked token, or one rotated before the grace window, revokes the
//     family and logs refresh_token_reused.
type RefreshSessionUseCase struct {
	deps   RefreshSessionDeps
	flight singleflight.Group
}

// NewRefreshSessionUseCase wires the use case.
func NewRefreshSessionUseCase(deps RefreshSessionDeps) (*RefreshSessionUseCase, error) {
	if deps.RefreshTokenTTL < 0 || deps.GraceWindow < 0 {
		return nil, fmt.Errorf("%w: refresh token ttl and grace window must not be negative", domain.ErrValidation)
	}
	if deps.RefreshTokenTTL == 0 {
		deps.RefreshTokenTTL = DefaultRefreshTokenTTL
	}
	if deps.GraceWindow == 0 {
		deps.GraceWindow = DefaultRefreshGraceWindow
	}
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.DiscardHandler)
	}
	return &RefreshSessionUseCase{deps: deps}, nil
}

// Execute rotates the presented token. Errors: domain.ErrRefreshTokenInvalid
// (unknown, empty or expired token), domain.ErrRefreshTokenReused and
// domain.ErrSessionRevoked (family revoked), domain.ErrConcurrentRefresh
// (retryable), or a wrapped infrastructure error.
//
// The shared rotation runs on a context detached from every caller and
// bounded by refreshFlightTimeout, so the caller that started it can go away
// without failing the callers that joined it or cutting a commit and its
// grace-cache entry short. Each caller waits for the result or for its own
// context to end.
func (uc *RefreshSessionUseCase) Execute(ctx context.Context, in RefreshSessionInput) (SessionTokens, error) {
	if in.RefreshToken == "" {
		return SessionTokens{}, fmt.Errorf("%w: empty token", domain.ErrRefreshTokenInvalid)
	}
	hash := HashRefreshToken(in.RefreshToken)
	results := uc.flight.DoChan(hash, func() (any, error) {
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshFlightTimeout)
		defer cancel()
		return uc.refresh(flightCtx, hash)
	})
	select {
	case <-ctx.Done():
		return SessionTokens{}, fmt.Errorf("refresh session: %w", ctx.Err())
	case res := <-results:
		if res.Err != nil {
			return SessionTokens{}, res.Err
		}
		tokens, ok := res.Val.(SessionTokens)
		if !ok {
			return SessionTokens{}, fmt.Errorf("refresh session: unexpected result %T", res.Val)
		}
		return tokens, nil
	}
}

// refreshVerdict is what the transaction decided. Revocations must commit, so
// the transaction returns nil and the verdict carries the refusal.
type refreshVerdict struct {
	token   domain.RefreshToken
	state   domain.RefreshTokenState
	refusal error
	rotated SessionTokens
	// decidedAt is the instant state was classified at; settle reads the
	// grace cache at that same instant.
	decidedAt time.Time
}

func (uc *RefreshSessionUseCase) refresh(ctx context.Context, hash string) (SessionTokens, error) {
	var verdict refreshVerdict
	err := uc.deps.Transactor.InSessionTx(ctx, func(ctx context.Context, tx SessionTx) error {
		v, err := uc.decide(ctx, tx, hash)
		verdict = v
		return err
	})
	if err != nil {
		return SessionTokens{}, fmt.Errorf("refresh session: %w", err)
	}
	return uc.settle(ctx, verdict)
}

// decide runs inside the transaction, with the token row locked.
func (uc *RefreshSessionUseCase) decide(ctx context.Context, tx SessionTx, hash string) (refreshVerdict, error) {
	token, err := tx.RefreshTokens.GetByTokenHashForUpdate(ctx, hash)
	if errors.Is(err, domain.ErrRefreshTokenNotFound) {
		return refreshVerdict{refusal: fmt.Errorf("%w: unknown token", domain.ErrRefreshTokenInvalid)}, nil
	}
	if err != nil {
		return refreshVerdict{}, fmt.Errorf("lock refresh token: %w", err)
	}
	now := uc.deps.Clock.Now()
	verdict := refreshVerdict{token: token, state: token.State(now, uc.deps.GraceWindow), decidedAt: now}

	switch verdict.state {
	case domain.RefreshTokenExpired:
		verdict.refusal = fmt.Errorf("%w: expired", domain.ErrRefreshTokenInvalid)
		return verdict, nil
	case domain.RefreshTokenReused:
		verdict.refusal = domain.ErrRefreshTokenReused
		return verdict, uc.revokeFamily(ctx, tx, token, now)
	}

	role, err := uc.sessionRole(ctx, tx, token)
	if errors.Is(err, errSessionNotAllowed) {
		verdict.refusal = fmt.Errorf("%w: %w", domain.ErrSessionRevoked, err)
		return verdict, uc.revokeFamily(ctx, tx, token, now)
	}
	if err != nil {
		return refreshVerdict{}, err
	}
	if verdict.state == domain.RefreshTokenInGrace {
		return verdict, nil
	}

	verdict.rotated, err = uc.rotate(ctx, tx, &verdict.token, role, now)
	return verdict, err
}

// sessionRole checks again everything a session depends on.
func (uc *RefreshSessionUseCase) sessionRole(ctx context.Context, tx SessionTx, token domain.RefreshToken) (string, error) {
	user, err := tx.Users.GetByID(ctx, token.UserID)
	if errors.Is(err, domain.ErrUserNotFound) {
		return "", sessionNotAllowed("user not found")
	}
	if err != nil {
		return "", fmt.Errorf("load user: %w", err)
	}
	if err := requireSessionUser(user); err != nil {
		return "", err
	}
	switch token.Audience {
	case domain.AudiencePlatform:
		return platformSessionRole(ctx, tx.Staff, token.UserID)
	case domain.AudienceDashboard:
		if token.MerchantID == uuid.Nil {
			return "", sessionNotAllowed("dashboard session without a merchant")
		}
		return merchantSessionRole(ctx, tx.Memberships, tx.Merchants, token.MerchantID, token.UserID)
	default:
		return "", sessionNotAllowed("unknown audience")
	}
}

// rotate writes the successor and marks token rotated. The access token keeps
// the auth_time of the sign-in, so a refresh never satisfies step-up.
func (uc *RefreshSessionUseCase) rotate(
	ctx context.Context,
	tx SessionTx,
	token *domain.RefreshToken,
	role string,
	now time.Time,
) (SessionTokens, error) {
	raw, err := uc.deps.Tokens.NewOpaqueToken()
	if err != nil {
		return SessionTokens{}, fmt.Errorf("generate refresh token: %w", err)
	}
	next, err := token.Rotate(uc.deps.IDs.NewUUID(), HashRefreshToken(raw), now.Add(uc.deps.RefreshTokenTTL), now)
	if err != nil {
		return SessionTokens{}, fmt.Errorf("rotate refresh token: %w", err)
	}
	issued, err := uc.deps.Issuer.Issue(AccessTokenRequest{
		UserID:     token.UserID,
		Audience:   token.Audience,
		MerchantID: token.MerchantID,
		Role:       role,
		SessionID:  token.FamilyID.String(),
		AuthTime:   token.AuthTime,
	})
	if err != nil {
		return SessionTokens{}, fmt.Errorf("issue access token: %w", err)
	}
	// The successor goes in first: replaced_by references it.
	if err := tx.RefreshTokens.Create(ctx, next); err != nil {
		return SessionTokens{}, fmt.Errorf("store refresh token: %w", err)
	}
	if err := tx.RefreshTokens.MarkRotated(ctx, *token); err != nil {
		return SessionTokens{}, fmt.Errorf("mark refresh token rotated: %w", err)
	}
	return SessionTokens{
		AccessToken:          issued.Token,
		AccessTokenExpiresIn: issued.ExpiresIn,
		AuthTime:             token.AuthTime,
		RefreshToken:         raw,
		RefreshExpiresAt:     next.ExpiresAt,
		SessionID:            token.FamilyID.String(),
		Audience:             token.Audience,
		MerchantID:           token.MerchantID,
	}, nil
}

func (uc *RefreshSessionUseCase) revokeFamily(ctx context.Context, tx SessionTx, token domain.RefreshToken, now time.Time) error {
	if err := tx.RefreshTokens.RevokeFamily(ctx, token.UserID, token.FamilyID, now); err != nil {
		return fmt.Errorf("revoke refresh token family: %w", err)
	}
	return nil
}

// settle runs after the commit: the grace cache only ever holds a rotation
// that is durable.
func (uc *RefreshSessionUseCase) settle(ctx context.Context, v refreshVerdict) (SessionTokens, error) {
	if v.refusal != nil {
		if errors.Is(v.refusal, domain.ErrRefreshTokenReused) {
			uc.deps.Cache.Evict(v.token.ID)
			uc.logReuse(ctx, v.token)
		}
		if errors.Is(v.refusal, domain.ErrSessionRevoked) {
			uc.deps.Cache.Evict(v.token.ID)
		}
		return SessionTokens{}, v.refusal
	}
	if v.state == domain.RefreshTokenInGrace {
		cached, ok := uc.deps.Cache.Get(v.token.ID, v.decidedAt)
		if !ok {
			return SessionTokens{}, domain.ErrConcurrentRefresh
		}
		return cached, nil
	}
	uc.deps.Cache.Put(v.token.ID, v.rotated, v.token.RotatedAt.Add(uc.deps.GraceWindow), v.decidedAt)
	return v.rotated, nil
}

// logReuse emits the security event. It names the user and the family, never
// the token or its hash.
func (uc *RefreshSessionUseCase) logReuse(ctx context.Context, token domain.RefreshToken) {
	uc.deps.Logger.LogAttrs(ctx, slog.LevelWarn, EventRefreshTokenReused,
		slog.String("event", EventRefreshTokenReused),
		slog.String("user_id", token.UserID.String()),
		slog.String("family_id", token.FamilyID.String()),
		slog.String("audience", string(token.Audience)),
	)
}
