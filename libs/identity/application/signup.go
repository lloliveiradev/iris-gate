package application

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Stages recorded when verification mail fails. They are fixed words, never
// the error text, the address, the password, the token or its hash.
const (
	signupMailStageURL    = "verify_url"
	signupMailStageRender = "render"
	signupMailStageSend   = "send"
)

// VerificationMessageFunc builds the email that carries the plaintext token.
// The composition root passes the mailer package's VerificationMessage. The
// token is an argument of this one call; it is not stored on the use case.
type VerificationMessageFunc func(to, token string, expiresAt time.Time, verifyURL string) (Message, error)

// SignUpInput is a self-signup. Password is the plaintext of this call only;
// the use case hashes it and does not log it.
type SignUpInput struct {
	Name      string
	Email     string
	Password  string
	LegalName string
	Document  string
}

// SignUpResult is the account created by a successful signup. It has no
// email, password or token: the verification link goes only to the mailer.
type SignUpResult struct {
	UserID         uuid.UUID
	MerchantID     uuid.UUID
	MerchantStatus domain.MerchantStatus
}

// SignUpDeps are the collaborators of SignUpUseCase.
type SignUpDeps struct {
	Transactor SignupTransactor
	Hasher     Hasher
	Mail       Mailer
	Tokens     OpaqueTokenGen
	IDs        IDGen
	Clock      Clock
	Render     VerificationMessageFunc
	// VerifyURLBase is the absolute http(s) origin of the verification page,
	// without a query or fragment, for example
	// "https://app.example/en/verify-email". The plaintext token is appended
	// as one path segment.
	VerifyURLBase string
	// Logger receives the mail-failure line. The line carries MaskEmail of the
	// recipient and the stage, and never the address, the password, the token
	// or its hash.
	Logger *slog.Logger
}

// SignupUserStore inserts the unverified user. Create returns
// domain.ErrUserEmailExists when the email is taken.
type SignupUserStore interface {
	Create(ctx context.Context, u domain.User) error
}

// SignupMerchantStore inserts the pending merchant. Create returns
// domain.ErrDocumentExists when the document is taken.
type SignupMerchantStore interface {
	Create(ctx context.Context, m domain.Merchant) error
}

// SignupMembershipStore inserts the owner membership.
type SignupMembershipStore interface {
	Create(ctx context.Context, m domain.Membership) error
}

// SignupTokenStore inserts the email-verification token. Only the hash is stored.
type SignupTokenStore interface {
	Create(ctx context.Context, t domain.UserToken) error
}

// SignupTx is the work of one signup transaction. Every store is bound to
// that transaction, so the user, merchant, membership and token commit or
// roll back together.
type SignupTx struct {
	Users       SignupUserStore
	Merchants   SignupMerchantStore
	Memberships SignupMembershipStore
	Tokens      SignupTokenStore
}

// SignupTransactor runs fn in one database transaction. It commits when fn
// returns nil and rolls back otherwise.
type SignupTransactor interface {
	InSignupTx(ctx context.Context, fn func(ctx context.Context, tx SignupTx) error) error
}

// SignUpUseCase creates an unverified user, a pending self-signup merchant,
// the owner membership and an email-verification token in one transaction,
// then sends the verification email. Signup is not an audited action.
//
// A mail failure after commit is logged and does not fail the use case, and
// it does not write another row: the account already exists. The HTTP layer
// still answers 201.
type SignUpUseCase struct {
	tx            SignupTransactor
	hasher        Hasher
	mail          Mailer
	tokens        OpaqueTokenGen
	ids           IDGen
	clock         Clock
	render        VerificationMessageFunc
	verifyURLBase string
	logger        *slog.Logger
}

// NewSignUpUseCase wires the use case. An empty or non-http(s) verification
// URL base is refused, so a misconfigured process cannot create an account
// whose link it cannot build.
func NewSignUpUseCase(deps SignUpDeps) (*SignUpUseCase, error) {
	if err := requireSignupDeps(deps); err != nil {
		return nil, err
	}
	if err := validateVerifyURLBase(deps.VerifyURLBase); err != nil {
		return nil, err
	}
	return &SignUpUseCase{
		tx:            deps.Transactor,
		hasher:        deps.Hasher,
		mail:          deps.Mail,
		tokens:        deps.Tokens,
		ids:           deps.IDs,
		clock:         deps.Clock,
		render:        deps.Render,
		verifyURLBase: deps.VerifyURLBase,
		logger:        deps.Logger,
	}, nil
}

func requireSignupDeps(deps SignUpDeps) error {
	switch {
	case deps.Transactor == nil:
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
		return fmt.Errorf("%w: verification message required", domain.ErrValidation)
	case deps.Logger == nil:
		return fmt.Errorf("%w: logger required", domain.ErrValidation)
	default:
		return nil
	}
}

// Execute validates the signup, hashes the password, and in one transaction
// stores the unverified user, the pending self-signup merchant, the owner
// membership and the email-verification token (HashRefreshToken, TTL 24h).
// The mail is sent only after that transaction commits.
//
// A taken email returns an error wrapping domain.ErrUserEmailExists. A taken
// document returns an error wrapping domain.ErrDocumentExists. Neither error
// includes the address, the document or the password, and neither sends mail.
func (uc *SignUpUseCase) Execute(ctx context.Context, in SignUpInput) (SignUpResult, error) {
	user, merchant, membership, err := uc.prepare(in)
	if err != nil {
		return SignUpResult{}, err
	}
	rawToken, expiresAt, err := uc.persist(ctx, user, merchant, membership)
	if err != nil {
		return SignUpResult{}, err
	}
	uc.deliver(ctx, user, rawToken, expiresAt)
	return SignUpResult{
		UserID:         user.ID,
		MerchantID:     merchant.ID,
		MerchantStatus: merchant.Status,
	}, nil
}

// prepare checks the cheap rules before it hashes, so a bad email, name,
// password, legal name or document never pays for Argon2id and never opens a
// transaction. The password value does not leave this function.
func (uc *SignUpUseCase) prepare(in SignUpInput) (domain.User, domain.Merchant, domain.Membership, error) {
	now := uc.clock.Now()
	email, err := domain.CanonicalEmail(in.Email)
	if err != nil {
		return domain.User{}, domain.Merchant{}, domain.Membership{}, err
	}
	user, err := domain.NewUser(uc.ids.NewUUID(), email, now)
	if err != nil {
		return domain.User{}, domain.Merchant{}, domain.Membership{}, err
	}
	if err := user.SetName(in.Name); err != nil {
		return domain.User{}, domain.Merchant{}, domain.Membership{}, err
	}
	password, err := domain.NewPassword(in.Password)
	if err != nil {
		return domain.User{}, domain.Merchant{}, domain.Membership{}, err
	}
	merchant, err := domain.NewSelfSignupMerchant(uc.ids.NewUUID(), in.LegalName, in.Document, email, now)
	if err != nil {
		return domain.User{}, domain.Merchant{}, domain.Membership{}, err
	}
	hash, err := uc.hasher.Hash(password.Plaintext())
	if err != nil {
		return domain.User{}, domain.Merchant{}, domain.Membership{}, fmt.Errorf("hash password: %w", err)
	}
	if err := user.ChangePassword(hash, now); err != nil {
		return domain.User{}, domain.Merchant{}, domain.Membership{}, err
	}
	membership, err := domain.NewMembership(merchant.ID, user.ID, domain.RoleOwner, now)
	if err != nil {
		return domain.User{}, domain.Merchant{}, domain.Membership{}, err
	}
	return user, merchant, membership, nil
}

// persist writes the four rows and, only after they are accepted, issues the
// verification token inside the same transaction. rawToken is returned to the
// caller for the post-commit mail; it is not part of SignUpResult.
func (uc *SignUpUseCase) persist(
	ctx context.Context,
	user domain.User,
	merchant domain.Merchant,
	membership domain.Membership,
) (string, time.Time, error) {
	var rawToken string
	var expiresAt time.Time
	err := uc.tx.InSignupTx(ctx, func(ctx context.Context, tx SignupTx) error {
		if err := tx.Users.Create(ctx, user); err != nil {
			return fmt.Errorf("save user: %w", err)
		}
		if err := tx.Merchants.Create(ctx, merchant); err != nil {
			return fmt.Errorf("save merchant: %w", err)
		}
		if err := tx.Memberships.Create(ctx, membership); err != nil {
			return fmt.Errorf("save membership: %w", err)
		}
		raw, err := uc.tokens.NewOpaqueToken()
		if err != nil {
			return fmt.Errorf("verification token: %w", err)
		}
		if raw == "" || hasControlChar(raw) {
			return fmt.Errorf("%w: verification token", domain.ErrValidation)
		}
		expiresAt = user.CreatedAt.Add(domain.EmailVerificationTTL)
		token, err := domain.NewUserToken(
			uc.ids.NewUUID(), user.ID, domain.UserTokenEmailVerification,
			HashRefreshToken(raw), expiresAt, user.CreatedAt,
		)
		if err != nil {
			return err
		}
		if err := tx.Tokens.Create(ctx, token); err != nil {
			return fmt.Errorf("save verification token: %w", err)
		}
		rawToken = raw
		return nil
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return rawToken, expiresAt, nil
}

// deliver runs only after commit. Any failure is logged with the masked
// address and swallowed: the account is already stored. The recipient is the
// address on the user, not the raw input. rawToken is the plaintext from this
// call only; the failure line does not include it.
func (uc *SignUpUseCase) deliver(ctx context.Context, user domain.User, rawToken string, expiresAt time.Time) {
	verifyURL, err := verificationURL(uc.verifyURLBase, rawToken)
	if err != nil {
		uc.logMailFailure(ctx, signupMailStageURL, user)
		return
	}
	msg, err := uc.render(user.Email, rawToken, expiresAt, verifyURL)
	if err != nil {
		uc.logMailFailure(ctx, signupMailStageRender, user)
		return
	}
	if err := uc.mail.Send(ctx, msg); err != nil {
		uc.logMailFailure(ctx, signupMailStageSend, user)
	}
}

func (uc *SignUpUseCase) logMailFailure(ctx context.Context, stage string, user domain.User) {
	uc.logger.LogAttrs(ctx, slog.LevelWarn, "verification mail failed",
		slog.String("stage", stage),
		slog.String("recipient", MaskEmail(user.Email)),
		slog.String("user_id", user.ID.String()),
	)
}

func validateVerifyURLBase(raw string) error {
	if hasControlChar(raw) {
		return fmt.Errorf("%w: verify url base", domain.ErrValidation)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: verify url base", domain.ErrValidation)
	}
	return nil
}

func verificationURL(base, token string) (string, error) {
	if err := validateVerifyURLBase(base); err != nil {
		return "", err
	}
	if token == "" || hasControlChar(token) {
		return "", fmt.Errorf("%w: verification token", domain.ErrValidation)
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("%w: verify url base", domain.ErrValidation)
	}
	// Path keeps the raw token and RawPath keeps it escaped once. String uses
	// RawPath when it is a valid escaping of Path, so the token is not escaped
	// a second time. Query and fragment are already rejected on the base.
	basePath := strings.TrimRight(u.Path, "/")
	baseEscaped := strings.TrimRight(u.EscapedPath(), "/")
	u.Path = basePath + "/" + token
	u.RawPath = baseEscaped + "/" + url.PathEscape(token)
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}
