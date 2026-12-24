package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// ErrMerchantNotActive is returned when the caller is an active member of the
// target merchant but that merchant may not be used: it is suspended, or its
// status is one this use case does not know. The route maps it to 403
// merchant_not_active. A pending merchant is not refused (owner decision 15).
var ErrMerchantNotActive = errors.New("merchant not active")

// SwitchMerchantInput is the signed-in dashboard user asking for an access
// token scoped to another merchant they belong to.
type SwitchMerchantInput struct {
	Principal        domain.Principal
	TargetMerchantID uuid.UUID
}

// SwitchMerchantOutput is the new session scoped to the target merchant: an
// access token and the first refresh token of a new family. String, GoString
// and LogValue redact both tokens.
type SwitchMerchantOutput struct {
	AccessToken string
	ExpiresIn   time.Duration
	// AuthTime is the caller's auth_time, carried over unchanged: switching
	// merchants does not prove the password again.
	AuthTime   time.Time
	MerchantID uuid.UUID
	Role       domain.Role
	// RefreshToken is the plaintext of the new family's refresh token, which
	// expires when the switched-from session would have (RefreshExpiresAt).
	RefreshToken     string
	RefreshExpiresAt time.Time
	// SessionID is the new family id, the sid claim of AccessToken.
	SessionID string
}

// String describes the switch without its tokens.
func (o SwitchMerchantOutput) String() string {
	return fmt.Sprintf("SwitchMerchantOutput{session=%s merchant=%s role=%s access_token=%s refresh_token=%s}",
		o.SessionID, o.MerchantID, o.Role, redacted, redacted)
}

// GoString implements fmt.GoStringer without the tokens.
func (o SwitchMerchantOutput) GoString() string {
	return o.String()
}

// LogValue implements slog.LogValuer without the tokens.
func (o SwitchMerchantOutput) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("session_id", o.SessionID),
		slog.String("merchant_id", o.MerchantID.String()),
		slog.String("role", string(o.Role)),
	)
}

// SwitchMerchantDeps are the collaborators of SwitchMerchantUseCase.
type SwitchMerchantDeps struct {
	Transactor SessionTransactor
	Issuer     AccessTokenIssuer
	Tokens     OpaqueTokenGen
	IDs        IDGen
	Clock      Clock
}

// SwitchMerchantUseCase moves a live dashboard session to another active
// membership of the caller. Owner decision: switching issues a new
// refresh-token family bound to the new merchant; the old family is revoked,
// so none of its tokens can bring the old merchant back.
type SwitchMerchantUseCase struct {
	deps SwitchMerchantDeps
}

// NewSwitchMerchantUseCase wires the use case.
func NewSwitchMerchantUseCase(deps SwitchMerchantDeps) *SwitchMerchantUseCase {
	return &SwitchMerchantUseCase{deps: deps}
}

// Execute switches the session. The answers, none of which issues, revokes
// or stores anything:
//   - a principal that is not a dashboard user with an auth_time and a
//     session id that is a family id, a session (family) of the caller with
//     no live refresh token (logged out, revoked, rotated away or expired),
//     or a user that is missing, disabled or unverified:
//     domain.ErrAccessTokenInvalid;
//   - no target, or the merchant the session is already scoped to:
//     domain.ErrValidation;
//   - no active membership of the caller in the target merchant, whether the
//     merchant exists or not: domain.ErrMembershipNotFound, so existence is
//     not leaked;
//   - an active membership of a merchant that is not active or pending:
//     ErrMerchantNotActive.
//
// Everything runs in one transaction holding the old family's session locks,
// so a concurrent logout, rotation or revocation cannot slip between the
// liveness check and the writes. The role of the new token is the membership
// role read from the database.
func (uc *SwitchMerchantUseCase) Execute(ctx context.Context, in SwitchMerchantInput) (SwitchMerchantOutput, error) {
	p := in.Principal
	if p.Type != domain.PrincipalUser || p.Audience != domain.AudienceDashboard ||
		p.ID == uuid.Nil || p.MerchantID == uuid.Nil || p.AuthTime.IsZero() {
		return SwitchMerchantOutput{}, fmt.Errorf("%w: not a dashboard user session", domain.ErrAccessTokenInvalid)
	}
	familyID, err := uuid.Parse(p.SessionID)
	if err != nil || familyID == uuid.Nil {
		return SwitchMerchantOutput{}, fmt.Errorf("%w: session id is not a family id", domain.ErrAccessTokenInvalid)
	}
	if in.TargetMerchantID == uuid.Nil {
		return SwitchMerchantOutput{}, fmt.Errorf("%w: target_merchant_id required", domain.ErrValidation)
	}
	if in.TargetMerchantID == p.MerchantID {
		return SwitchMerchantOutput{}, fmt.Errorf("%w: already scoped to the target merchant", domain.ErrValidation)
	}
	var out SwitchMerchantOutput
	err = uc.deps.Transactor.InSessionTx(ctx, func(ctx context.Context, tx SessionTx) error {
		var err error
		out, err = uc.switchSession(ctx, tx, p, familyID, in.TargetMerchantID)
		return err
	})
	if err != nil {
		return SwitchMerchantOutput{}, fmt.Errorf("switch merchant: %w", err)
	}
	return out, nil
}

// switchSession runs inside the transaction. Every refusal returns before
// the first write, and any error rolls the transaction back.
func (uc *SwitchMerchantUseCase) switchSession(
	ctx context.Context,
	tx SessionTx,
	p domain.Principal,
	familyID, targetID uuid.UUID,
) (SwitchMerchantOutput, error) {
	now := uc.deps.Clock.Now()
	live, err := liveSwitchSession(ctx, tx, p, familyID, now)
	if err != nil {
		return SwitchMerchantOutput{}, err
	}
	if err := requireSwitchUser(ctx, tx, p.ID); err != nil {
		return SwitchMerchantOutput{}, err
	}
	membership, err := switchTargetMembership(ctx, tx, targetID, p.ID)
	if err != nil {
		return SwitchMerchantOutput{}, err
	}
	if err := requireSwitchTarget(ctx, tx, targetID); err != nil {
		return SwitchMerchantOutput{}, err
	}

	raw, err := uc.deps.Tokens.NewOpaqueToken()
	if err != nil {
		return SwitchMerchantOutput{}, fmt.Errorf("generate refresh token: %w", err)
	}
	// The new session ends when the old one would have: switching never
	// extends a session.
	next, err := domain.NewRefreshToken(domain.RefreshTokenParams{
		ID:         uc.deps.IDs.NewUUID(),
		UserID:     p.ID,
		FamilyID:   uc.deps.IDs.NewUUID(),
		Audience:   domain.AudienceDashboard,
		MerchantID: targetID,
		TokenHash:  HashRefreshToken(raw),
		AuthTime:   p.AuthTime,
		ExpiresAt:  live.ExpiresAt,
	}, now)
	if err != nil {
		return SwitchMerchantOutput{}, fmt.Errorf("new refresh token: %w", err)
	}
	issued, err := uc.deps.Issuer.Issue(AccessTokenRequest{
		UserID:     p.ID,
		Audience:   domain.AudienceDashboard,
		MerchantID: targetID,
		Role:       string(membership.Role),
		SessionID:  next.FamilyID.String(),
		AuthTime:   p.AuthTime,
	})
	if err != nil {
		return SwitchMerchantOutput{}, fmt.Errorf("issue access token: %w", err)
	}
	// Every token of the old family, rotated ancestors included, is revoked:
	// presenting one later is reuse (ADR-0005) and never yields a session of
	// the old merchant.
	if err := tx.RefreshTokens.RevokeFamily(ctx, p.ID, familyID, now); err != nil {
		return SwitchMerchantOutput{}, fmt.Errorf("revoke refresh token family: %w", err)
	}
	if err := tx.RefreshTokens.Create(ctx, next); err != nil {
		return SwitchMerchantOutput{}, fmt.Errorf("store refresh token: %w", err)
	}
	return SwitchMerchantOutput{
		AccessToken:      issued.Token,
		ExpiresIn:        issued.ExpiresIn,
		AuthTime:         p.AuthTime,
		MerchantID:       targetID,
		Role:             membership.Role,
		RefreshToken:     raw,
		RefreshExpiresAt: next.ExpiresAt,
		SessionID:        next.FamilyID.String(),
	}, nil
}

// liveSwitchSession locks the caller's family and returns its live refresh
// token: unrotated, unrevoked and unexpired at now, of the dashboard audience
// and the merchant the access token is scoped to. Anything else means the
// session the access token names no longer stands.
func liveSwitchSession(ctx context.Context, tx SessionTx, p domain.Principal, familyID uuid.UUID, now time.Time) (domain.RefreshToken, error) {
	live, err := tx.RefreshTokens.GetLiveByFamilyForUpdate(ctx, p.ID, familyID)
	if errors.Is(err, domain.ErrRefreshTokenNotFound) {
		return domain.RefreshToken{}, fmt.Errorf("%w: session has no live refresh token", domain.ErrAccessTokenInvalid)
	}
	if err != nil {
		return domain.RefreshToken{}, fmt.Errorf("lock session: %w", err)
	}
	if live.UserID != p.ID || live.FamilyID != familyID || live.State(now, 0) != domain.RefreshTokenFresh ||
		live.Audience != domain.AudienceDashboard || live.MerchantID != p.MerchantID {
		return domain.RefreshToken{}, fmt.Errorf("%w: session is not live", domain.ErrAccessTokenInvalid)
	}
	return live, nil
}

// requireSwitchUser checks, on the transaction, that the caller may still
// hold a session.
func requireSwitchUser(ctx context.Context, tx SessionTx, userID uuid.UUID) error {
	user, err := tx.Users.GetByID(ctx, userID)
	if errors.Is(err, domain.ErrUserNotFound) {
		return fmt.Errorf("%w: user not found", domain.ErrAccessTokenInvalid)
	}
	if err != nil {
		return fmt.Errorf("load user: %w", err)
	}
	if err := requireSessionUser(user); err != nil {
		return fmt.Errorf("%w: %w", domain.ErrAccessTokenInvalid, err)
	}
	return nil
}

func switchTargetMembership(ctx context.Context, tx SessionTx, merchantID, userID uuid.UUID) (domain.Membership, error) {
	m, err := tx.Memberships.Get(ctx, merchantID, userID)
	if err != nil {
		if errors.Is(err, domain.ErrMembershipNotFound) {
			return domain.Membership{}, err
		}
		return domain.Membership{}, fmt.Errorf("load membership: %w", err)
	}
	if m.MerchantID != merchantID || m.UserID != userID || m.Status != domain.MembershipActive {
		return domain.Membership{}, fmt.Errorf("%w: no active membership", domain.ErrMembershipNotFound)
	}
	return m, nil
}

// requireSwitchTarget refuses a merchant that is neither active nor
// pending. A missing merchant is reported as a missing membership.
func requireSwitchTarget(ctx context.Context, tx SessionTx, merchantID uuid.UUID) error {
	merchant, err := tx.Merchants.GetByID(ctx, merchantID)
	if errors.Is(err, domain.ErrMerchantNotFound) {
		return fmt.Errorf("%w: merchant not found", domain.ErrMembershipNotFound)
	}
	if err != nil {
		return fmt.Errorf("load merchant: %w", err)
	}
	switch merchant.Status {
	case domain.MerchantActive, domain.MerchantPending:
		return nil
	default:
		return fmt.Errorf("%w: merchant is %s", ErrMerchantNotActive, merchant.Status)
	}
}
