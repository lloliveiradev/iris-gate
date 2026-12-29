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

// EmailVerificationTokenStore issues email_verification tokens inside one
// transaction. The plaintext token never reaches it.
type EmailVerificationTokenStore interface {
	// RetireUnusedEmailVerifications sets used_at to now on every unused
	// email_verification token of the user. A token of another purpose is left
	// unused, and an already used token keeps the used_at it has. now is
	// truncated by the store to microseconds. A zero now or a nil userID answers
	// domain.ErrValidation and writes nothing. The store must be the one bound
	// to the open transaction; anything else answers ErrCredentialTxRequired.
	// The store holds a transaction-scoped advisory lock on the user, so of two
	// concurrent resends only the last leaves an unused token.
	RetireUnusedEmailVerifications(ctx context.Context, userID uuid.UUID, now time.Time) error
	// Create inserts the token. The caller built it with domain.NewUserToken.
	Create(ctx context.Context, token domain.UserToken) error
}

// EmailVerificationUserReader re-reads the user inside a resend transaction so
// a concurrent verification or account disablement cannot be missed between
// the pre-transaction lookup / Argon2id work and token insertion.
type EmailVerificationUserReader interface {
	// GetByIDForShare loads the user by id and locks the row FOR SHARE until
	// the transaction ends, waiting for any in-flight status or verification
	// update and blocking one until commit or rollback without blocking
	// foreign-key checks (FOR KEY SHARE) or other shared readers. A missing
	// user answers domain.ErrUserNotFound. The store must be bound to the open
	// transaction; anything else answers ErrCredentialTxRequired.
	GetByIDForShare(ctx context.Context, id uuid.UUID) (domain.User, error)
}

// EmailVerificationTx holds the stores of one resend transaction, both bound
// to that transaction. Callers take locks in this order so resend cannot
// deadlock with VerifyEmailUseCase (user_tokens -> users):
//  1. the user's email-verification advisory lock and unused email_verification
//     rows in user_tokens (Tokens.RetireUnusedEmailVerifications),
//  2. the users row FOR SHARE (Users.GetByIDForShare), before Tokens.Create.
type EmailVerificationTx struct {
	Tokens EmailVerificationTokenStore
	Users  EmailVerificationUserReader
}

// EmailVerificationTransactor runs fn in one transaction. It commits when fn
// returns nil and rolls back otherwise, so retiring the earlier tokens and
// inserting the new one succeed or fail together.
type EmailVerificationTransactor interface {
	InEmailVerificationTx(ctx context.Context, fn func(ctx context.Context, tx EmailVerificationTx) error) error
}

// ResendVerificationInput is the address that asked for a new link.
type ResendVerificationInput struct {
	Email string
}

// ResendVerificationDeps are the collaborators of ResendVerificationUseCase.
type ResendVerificationDeps struct {
	Users  UserByEmail
	Tx     EmailVerificationTransactor
	Hasher Hasher
	Mail   Mailer
	Tokens OpaqueTokenGen
	IDs    IDGen
	Clock  Clock
	Render VerificationMessageFunc
	// VerifyURLBase is the same base SignUpDeps.VerifyURLBase takes.
	VerifyURLBase string
	// Logger receives the mail-failure line of verificationDelivery.
	Logger *slog.Logger
}

// ResendVerificationUseCase sends a new email-verification link without
// saying whether the address belongs to anyone. Only an active user whose
// email is not verified gets a token, and the mail goes out after that
// transaction commits.
type ResendVerificationUseCase struct {
	users     UserByEmail
	tx        EmailVerificationTransactor
	hasher    Hasher
	dummyHash string
	tokens    OpaqueTokenGen
	ids       IDGen
	clock     Clock
	delivery  verificationDelivery
}

// NewResendVerificationUseCase wires the use case and precomputes the
// timing-parity hash with the production hasher, as password reset does.
func NewResendVerificationUseCase(deps ResendVerificationDeps) (*ResendVerificationUseCase, error) {
	if err := requireResendVerificationDeps(deps); err != nil {
		return nil, err
	}
	if err := validateVerifyURLBase(deps.VerifyURLBase); err != nil {
		return nil, err
	}
	dummy, err := deps.Hasher.Hash(timingParitySecret)
	if err != nil {
		return nil, fmt.Errorf("hash timing-parity secret: %w", err)
	}
	return &ResendVerificationUseCase{
		users:     deps.Users,
		tx:        deps.Tx,
		hasher:    deps.Hasher,
		dummyHash: dummy,
		tokens:    deps.Tokens,
		ids:       deps.IDs,
		clock:     deps.Clock,
		delivery: verificationDelivery{
			mail:          deps.Mail,
			render:        deps.Render,
			verifyURLBase: deps.VerifyURLBase,
			logger:        deps.Logger,
		},
	}, nil
}

func requireResendVerificationDeps(deps ResendVerificationDeps) error {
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
		return fmt.Errorf("%w: verification message required", domain.ErrValidation)
	case deps.Logger == nil:
		return fmt.Errorf("%w: logger required", domain.ErrValidation)
	default:
		return nil
	}
}

// errResendNotEligible rolls back the resend transaction when the locked
// re-read of the user finds the account is no longer active and unverified.
// It never leaves issue: Execute still answers nil (HTTP 202) and sends no
// mail.
var errResendNotEligible = errors.New("resend verification not eligible")

type issuedVerification struct {
	user      domain.User
	raw       string
	expiresAt time.Time
	issued    bool
}

// Execute returns nil for an unknown address, a disabled user, a user who is
// already verified and a user who gets a new token, so the caller cannot tell
// them apart. Each of those paths does one Argon2id verification, which hides
// the timing of the lookup. Inside the transaction the user row is re-checked
// FOR SHARE after retiring earlier unused verification tokens; if the account
// was verified or disabled in the meantime, the transaction rolls back and
// Execute still returns nil without sending mail. The mail starts only after
// commit and does not block the result; a mail failure is logged with
// MaskEmail and still returns nil.
func (uc *ResendVerificationUseCase) Execute(ctx context.Context, in ResendVerificationInput) error {
	email, err := domain.CanonicalEmail(in.Email)
	if err != nil {
		return err
	}
	user, err := uc.users.GetByEmail(ctx, email)
	if err != nil && !errors.Is(err, domain.ErrUserNotFound) {
		return fmt.Errorf("load user: %w", err)
	}
	if _, parityErr := uc.hasher.Verify(timingParitySecret, uc.dummyHash); parityErr != nil {
		return fmt.Errorf("verify password: %w", parityErr)
	}
	if err != nil || !resendVerificationAllowed(user) {
		return nil
	}
	out, err := uc.issue(ctx, user.ID, uc.clock.Now())
	if err != nil {
		return err
	}
	if !out.issued {
		return nil
	}
	// The send outlives the request, whose context ends with the response.
	go uc.delivery.deliver(context.WithoutCancel(ctx), out.user, out.raw, out.expiresAt)
	return nil
}

// resendVerificationAllowed is the only account state that receives a token.
// Any other status, including one this process does not know, fails closed and
// takes the same path as an unknown address.
func resendVerificationAllowed(user domain.User) bool {
	return user.Status == domain.UserActive && user.EmailVerifiedAt == nil
}

// issue stores one email_verification token with the hash and TTL signup uses
// and retires the user's other unused ones. Inside the transaction it takes
// the user's advisory lock and retires earlier tokens before locking the users
// row FOR SHARE, preserving credential_tx's lock order (advisory lock ->
// user_tokens -> users). If the user is no longer active and unverified on
// that locked read, the transaction rolls back and issue returns issued=false
// with a nil error so Execute still answers 202 and sends no mail.
//
// Failures inside issue are internal errors (never domain.ErrValidation)
// because the caller's email has already been validated; mapping a broken
// token generator or zero clock to 400 validation_error would misreport an
// internal fault as an invalid email.
func (uc *ResendVerificationUseCase) issue(ctx context.Context, userID uuid.UUID, now time.Time) (issuedVerification, error) {
	if now.IsZero() {
		return issuedVerification{}, errors.New("verification token: clock returned zero time")
	}
	raw, err := uc.tokens.NewOpaqueToken()
	if err != nil {
		return issuedVerification{}, wrapResendInternal("verification token", err)
	}
	if raw == "" || hasControlChar(raw) {
		return issuedVerification{}, errors.New("verification token: invalid generated token")
	}
	token, err := domain.NewUserToken(
		uc.ids.NewUUID(), userID, domain.UserTokenEmailVerification,
		HashUserToken(raw), now.Add(domain.EmailVerificationTTL), now,
	)
	if err != nil {
		return issuedVerification{}, wrapResendInternal("build verification token", err)
	}
	var current domain.User
	err = uc.tx.InEmailVerificationTx(ctx, func(ctx context.Context, tx EmailVerificationTx) error {
		if err := tx.Tokens.RetireUnusedEmailVerifications(ctx, userID, now); err != nil {
			return err
		}
		u, err := tx.Users.GetByIDForShare(ctx, userID)
		if errors.Is(err, domain.ErrUserNotFound) {
			return errResendNotEligible
		}
		if err != nil {
			return fmt.Errorf("reload user: %w", err)
		}
		if !resendVerificationAllowed(u) {
			return errResendNotEligible
		}
		if err := tx.Tokens.Create(ctx, token); err != nil {
			return fmt.Errorf("save verification token: %w", err)
		}
		current = u
		return nil
	})
	if errors.Is(err, errResendNotEligible) {
		return issuedVerification{}, nil
	}
	if err != nil {
		return issuedVerification{}, wrapResendInternal("issue verification token", err)
	}
	return issuedVerification{
		user:      current,
		raw:       raw,
		expiresAt: token.ExpiresAt,
		issued:    true,
	}, nil
}

// wrapResendInternal wraps err while stripping domain.ErrValidation so an
// internal failure (bad generated token or ID, zero clock, or a store
// validation check) never reaches the HTTP handler as 400 validation_error.
func wrapResendInternal(op string, err error) error {
	if errors.Is(err, domain.ErrValidation) {
		return fmt.Errorf("%s: %s", op, err.Error())
	}
	return fmt.Errorf("%s: %w", op, err)
}
