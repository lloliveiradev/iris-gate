package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// mailStageResetURL is the stage recorded when the reset link cannot be built.
// It is a fixed word, never the address, the token or its hash.
const mailStageResetURL = "reset_url"

// PasswordResetRequestResult is the only success result of a reset request.
// It carries nothing about whether an account exists, a token was stored or a
// message was sent. Every success path returns the zero value.
type PasswordResetRequestResult struct{}

// RequestPasswordResetInput is the address that asked for a reset.
type RequestPasswordResetInput struct {
	Email string
}

// PasswordResetMessageFunc builds the email that carries the plaintext token.
// The composition root passes the mailer package's PasswordResetMessage. The
// token is an argument of this one call; it is not stored on the use case.
type PasswordResetMessageFunc func(to, token string, expiresAt time.Time, resetURL string) (Message, error)

// RequestPasswordResetDeps are the collaborators of RequestPasswordResetUseCase.
type RequestPasswordResetDeps struct {
	Users  UserByEmail
	Tx     PasswordResetTransactor
	Hasher Hasher
	Mail   Mailer
	Tokens OpaqueTokenGen
	IDs    IDGen
	Clock  Clock
	Render PasswordResetMessageFunc
	// ResetURLBase is the absolute http(s) origin of the reset page, without
	// a query or fragment, for example "https://app.example/en/password-reset".
	// The plaintext token is appended as one path segment.
	ResetURLBase string
	// Logger receives the mail-failure line. The line carries MaskEmail of the
	// recipient and the stage, and never the address, the token, its hash or
	// the error text.
	Logger *slog.Logger
}

// RequestPasswordResetUseCase asks for a password reset without saying whether
// the address belongs to anyone. Only an active user with a verified email
// gets a password_reset token, and the mail goes out after that transaction
// commits. A mail failure is logged and does not change the result.
type RequestPasswordResetUseCase struct {
	users        UserByEmail
	tx           PasswordResetTransactor
	hasher       Hasher
	dummyHash    string
	mail         Mailer
	tokens       OpaqueTokenGen
	ids          IDGen
	clock        Clock
	render       PasswordResetMessageFunc
	resetURLBase string
	logger       *slog.Logger
}

// NewRequestPasswordResetUseCase wires the use case and precomputes the
// timing-parity hash with the production hasher, the same work login does for
// an address that receives no session.
func NewRequestPasswordResetUseCase(deps RequestPasswordResetDeps) (*RequestPasswordResetUseCase, error) {
	if err := requirePasswordResetDeps(deps); err != nil {
		return nil, err
	}
	if err := validateResetURLBase(deps.ResetURLBase); err != nil {
		return nil, err
	}
	dummy, err := deps.Hasher.Hash(timingParitySecret)
	if err != nil {
		return nil, fmt.Errorf("hash timing-parity secret: %w", err)
	}
	return &RequestPasswordResetUseCase{
		users:        deps.Users,
		tx:           deps.Tx,
		hasher:       deps.Hasher,
		dummyHash:    dummy,
		mail:         deps.Mail,
		tokens:       deps.Tokens,
		ids:          deps.IDs,
		clock:        deps.Clock,
		render:       deps.Render,
		resetURLBase: deps.ResetURLBase,
		logger:       deps.Logger,
	}, nil
}

func requirePasswordResetDeps(deps RequestPasswordResetDeps) error {
	switch {
	case deps.Users == nil:
		return fmt.Errorf("%w: users required", domain.ErrValidation)
	case deps.Tx == nil:
		return fmt.Errorf("%w: transactor required", domain.ErrValidation)
	case deps.Hasher == nil:
		return fmt.Errorf("%w: hasher required", domain.ErrValidation)
	case deps.Mail == nil:
		return fmt.Errorf("%w: mailer required", domain.ErrValidation)
	case deps.Tokens == nil:
		return fmt.Errorf("%w: token source required", domain.ErrValidation)
	case deps.IDs == nil:
		return fmt.Errorf("%w: id source required", domain.ErrValidation)
	case deps.Clock == nil:
		return fmt.Errorf("%w: clock required", domain.ErrValidation)
	case deps.Render == nil:
		return fmt.Errorf("%w: password reset message required", domain.ErrValidation)
	case deps.Logger == nil:
		return fmt.Errorf("%w: logger required", domain.ErrValidation)
	default:
		return nil
	}
}

// Execute returns the same success result for an unknown address, a disabled
// user and an unverified user. Every path that returns that result does the
// one Argon2id verification login runs when it issues nothing, including the
// path that stores a token. An active user with a verified email gets one new
// password_reset token. In that same transaction every other unused
// password_reset token of the user is marked used; tokens of any other
// purpose are left untouched. The mail starts only after commit and does not
// block the result. A mail failure is logged with MaskEmail and still returns
// success.
func (uc *RequestPasswordResetUseCase) Execute(ctx context.Context, in RequestPasswordResetInput) (PasswordResetRequestResult, error) {
	email, err := domain.CanonicalEmail(in.Email)
	if err != nil {
		return PasswordResetRequestResult{}, err
	}
	user, err := uc.users.GetByEmail(ctx, email)
	if err != nil && !errors.Is(err, domain.ErrUserNotFound) {
		return PasswordResetRequestResult{}, fmt.Errorf("load user: %w", err)
	}
	if parityErr := uc.spendTimingParity(); parityErr != nil {
		return PasswordResetRequestResult{}, parityErr
	}
	if err != nil || !passwordResetAllowed(user) {
		return PasswordResetRequestResult{}, nil
	}
	raw, expiresAt, err := uc.issue(ctx, user, uc.clock.Now())
	if err != nil {
		return PasswordResetRequestResult{}, err
	}
	uc.deliver(ctx, user.Email, raw, expiresAt)
	return PasswordResetRequestResult{}, nil
}

// passwordResetAllowed is the only account state that receives a token.
// Any other status, including one this process does not know, fails closed
// and takes the same path as an unknown address.
func passwordResetAllowed(user domain.User) bool {
	return user.Status == domain.UserActive && user.EmailVerifiedAt != nil
}

// spendTimingParity does the Argon2id verification login runs when it issues
// no session. Every success path calls it once, so an account that receives a
// token does the same password work as an unknown address. The boolean is
// discarded: the work is what hides the timing, and the result does not
// depend on it.
func (uc *RequestPasswordResetUseCase) spendTimingParity() error {
	if _, err := uc.hasher.Verify(timingParitySecret, uc.dummyHash); err != nil {
		return fmt.Errorf("verify password: %w", err)
	}
	return nil
}

// issue stores one password_reset token and retires the user's other unused
// password_reset tokens. The plaintext is returned only so deliver can put it
// in the link; it is not kept on the use case.
func (uc *RequestPasswordResetUseCase) issue(ctx context.Context, user domain.User, now time.Time) (string, time.Time, error) {
	raw, err := uc.tokens.NewOpaqueToken()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("password reset token: %w", err)
	}
	if raw == "" || hasControlChar(raw) {
		return "", time.Time{}, fmt.Errorf("%w: password reset token", domain.ErrValidation)
	}
	var expiresAt time.Time
	err = uc.tx.InPasswordResetTx(ctx, func(ctx context.Context, tx PasswordResetTx) error {
		if err := tx.Tokens.RetireUnusedPasswordResets(ctx, user.ID, now); err != nil {
			return err
		}
		token, err := domain.NewUserToken(
			uc.ids.NewUUID(), user.ID, domain.UserTokenPasswordReset,
			HashUserToken(raw), now.Add(PasswordResetTTL), now,
		)
		if err != nil {
			return err
		}
		if err := tx.Tokens.Create(ctx, token); err != nil {
			return fmt.Errorf("save password reset token: %w", err)
		}
		expiresAt = token.ExpiresAt
		return nil
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return raw, expiresAt, nil
}

// deliver starts the mail after commit and returns without waiting for it.
// The send keeps going if the caller cancels ctx, which is what a handler
// does when it writes the response. Any failure is logged with the masked
// address and swallowed: the token is already stored. The recipient is the
// address on the user row. token is the plaintext from this call only.
func (uc *RequestPasswordResetUseCase) deliver(ctx context.Context, to, token string, expiresAt time.Time) {
	ctx = context.WithoutCancel(ctx)
	go uc.sendResetMail(ctx, to, token, expiresAt)
}

func (uc *RequestPasswordResetUseCase) sendResetMail(ctx context.Context, to, token string, expiresAt time.Time) {
	resetURL, err := passwordResetURL(uc.resetURLBase, token)
	if err != nil {
		uc.logMailFailure(ctx, mailStageResetURL, to)
		return
	}
	msg, err := uc.render(to, token, expiresAt, resetURL)
	if err != nil {
		uc.logMailFailure(ctx, mailStageRender, to)
		return
	}
	if err := uc.mail.Send(ctx, msg); err != nil {
		uc.logMailFailure(ctx, mailStageSend, to)
	}
}

func (uc *RequestPasswordResetUseCase) logMailFailure(ctx context.Context, stage, to string) {
	uc.logger.LogAttrs(ctx, slog.LevelWarn, "password reset mail failed",
		slog.String("stage", stage),
		slog.String("recipient", MaskEmail(to)),
	)
}

func validateResetURLBase(raw string) error {
	if hasControlChar(raw) {
		return fmt.Errorf("%w: reset url base", domain.ErrValidation)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: reset url base", domain.ErrValidation)
	}
	return nil
}

func passwordResetURL(base, token string) (string, error) {
	if err := validateResetURLBase(base); err != nil {
		return "", err
	}
	if token == "" || hasControlChar(token) {
		return "", fmt.Errorf("%w: password reset token", domain.ErrValidation)
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("%w: reset url base", domain.ErrValidation)
	}
	// Path keeps the raw token and RawPath keeps it escaped once. String uses
	// RawPath when it is a valid escaping of Path, so the token is not escaped
	// a second time.
	basePath := strings.TrimRight(u.Path, "/")
	baseEscaped := strings.TrimRight(u.EscapedPath(), "/")
	u.Path = basePath + "/" + token
	u.RawPath = baseEscaped + "/" + url.PathEscape(token)
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}
