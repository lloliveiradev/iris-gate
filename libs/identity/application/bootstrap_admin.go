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

// PasswordSetupTTL is how long the password_setup token that bootstrap-admin
// issues stays usable.
const PasswordSetupTTL = time.Hour

// ErrPlatformAdminExists refuses a bootstrap when a platform_admin already
// exists (owner decision 17). Nothing is written and no token is issued. The
// text names neither the existing admin nor the requested address.
var ErrPlatformAdminExists = errors.New("a platform admin already exists")

// BootstrapAdminInput is the address of the first platform admin.
type BootstrapAdminInput struct {
	Email string
}

// BootstrapAdminOutput is the new admin and the plaintext password_setup
// token, returned once so the operator CLI can print it. Only its hash is
// stored. String, GoString and LogValue leave the token out.
type BootstrapAdminOutput struct {
	UserID     uuid.UUID
	SetupToken string
	ExpiresAt  time.Time
}

// String describes the output without the token.
func (o BootstrapAdminOutput) String() string {
	return fmt.Sprintf("BootstrapAdminOutput{user=%s setup_token=%s expires_at=%s}",
		o.UserID, redacted, o.ExpiresAt.Format(time.RFC3339))
}

// GoString implements fmt.GoStringer without the token.
func (o BootstrapAdminOutput) GoString() string {
	return o.String()
}

// LogValue implements slog.LogValuer without the token.
func (o BootstrapAdminOutput) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("user_id", o.UserID.String()),
		slog.Time("expires_at", o.ExpiresAt),
	)
}

// BootstrapAdminUserStore inserts the admin user. Create returns
// domain.ErrUserEmailExists when the email is taken.
type BootstrapAdminUserStore interface {
	Create(ctx context.Context, u domain.User) error
}

// BootstrapAdminStaffStore checks for and inserts the platform_admin row.
type BootstrapAdminStaffStore interface {
	// LockPlatformAdmins takes a transaction-scoped lock that every bootstrap
	// takes, holds it until the transaction ends, and then reports whether a
	// platform_admin row exists. Two concurrent bootstraps therefore run one
	// after the other, and the second sees the first one's admin. The store
	// must be the one bound to the open transaction.
	LockPlatformAdmins(ctx context.Context) (bool, error)
	// Create inserts the staff row.
	Create(ctx context.Context, s domain.PlatformStaff) error
}

// BootstrapAdminTokenStore inserts the password_setup token. Only the hash is
// stored.
type BootstrapAdminTokenStore interface {
	Create(ctx context.Context, t domain.UserToken) error
}

// BootstrapAdminTx is the work of one bootstrap transaction. Every store is
// bound to that transaction, so the user, the staff row and the token commit
// or roll back together.
type BootstrapAdminTx struct {
	Users  BootstrapAdminUserStore
	Staff  BootstrapAdminStaffStore
	Tokens BootstrapAdminTokenStore
}

// BootstrapAdminTransactor runs fn in one database transaction. It commits
// when fn returns nil and rolls back otherwise.
type BootstrapAdminTransactor interface {
	InBootstrapAdminTx(ctx context.Context, fn func(ctx context.Context, tx BootstrapAdminTx) error) error
}

// BootstrapAdminDeps are the collaborators of BootstrapAdminUseCase.
type BootstrapAdminDeps struct {
	Tx     BootstrapAdminTransactor
	Tokens OpaqueTokenGen
	IDs    IDGen
	Clock  Clock
}

// BootstrapAdminUseCase creates the first platform admin for the operator CLI
// (irisctl bootstrap-admin). The admin has no password: it spends the
// password_setup token on the password-reset confirm route to set one. The use
// case never logs.
type BootstrapAdminUseCase struct {
	tx     BootstrapAdminTransactor
	tokens OpaqueTokenGen
	ids    IDGen
	clock  Clock
}

// NewBootstrapAdminUseCase wires the use case.
func NewBootstrapAdminUseCase(deps BootstrapAdminDeps) (*BootstrapAdminUseCase, error) {
	switch {
	case deps.Tx == nil:
		return nil, fmt.Errorf("%w: transactor required", domain.ErrValidation)
	case deps.Tokens == nil:
		return nil, fmt.Errorf("%w: token source required", domain.ErrValidation)
	case deps.IDs == nil:
		return nil, fmt.Errorf("%w: id source required", domain.ErrValidation)
	case deps.Clock == nil:
		return nil, fmt.Errorf("%w: clock required", domain.ErrValidation)
	}
	return &BootstrapAdminUseCase{tx: deps.Tx, tokens: deps.Tokens, ids: deps.IDs, clock: deps.Clock}, nil
}

// Execute creates, in one transaction, an active user with a verified email
// and no password, its platform_admin row and a single-use password_setup
// token that expires after PasswordSetupTTL. The operator vouches for the
// address, so it is verified at creation. When a platform_admin already
// exists it answers ErrPlatformAdminExists, writes nothing and returns no
// token. The plaintext token is returned once and only its hash is stored.
func (uc *BootstrapAdminUseCase) Execute(ctx context.Context, in BootstrapAdminInput) (BootstrapAdminOutput, error) {
	email, err := domain.CanonicalEmail(in.Email)
	if err != nil {
		return BootstrapAdminOutput{}, err
	}
	raw, err := uc.tokens.NewOpaqueToken()
	if err != nil {
		return BootstrapAdminOutput{}, fmt.Errorf("password setup token: %w", err)
	}
	if raw == "" || hasControlChar(raw) {
		return BootstrapAdminOutput{}, fmt.Errorf("%w: password setup token", domain.ErrValidation)
	}
	admin, err := uc.newAdmin(email, raw, uc.clock.Now())
	if err != nil {
		return BootstrapAdminOutput{}, err
	}
	err = uc.tx.InBootstrapAdminTx(ctx, func(ctx context.Context, tx BootstrapAdminTx) error {
		return saveBootstrapAdmin(ctx, tx, admin)
	})
	if err != nil {
		return BootstrapAdminOutput{}, err
	}
	return BootstrapAdminOutput{UserID: admin.user.ID, SetupToken: raw, ExpiresAt: admin.token.ExpiresAt}, nil
}

// bootstrapAdmin is the rows one bootstrap writes.
type bootstrapAdmin struct {
	user  domain.User
	staff domain.PlatformStaff
	token domain.UserToken
}

func (uc *BootstrapAdminUseCase) newAdmin(email, raw string, now time.Time) (bootstrapAdmin, error) {
	user, err := domain.NewUser(uc.ids.NewUUID(), email, now)
	if err != nil {
		return bootstrapAdmin{}, err
	}
	if err := user.VerifyEmail(now); err != nil {
		return bootstrapAdmin{}, err
	}
	staff, err := domain.NewPlatformStaff(user.ID, domain.PlatformAdmin, now)
	if err != nil {
		return bootstrapAdmin{}, err
	}
	token, err := domain.NewUserToken(
		uc.ids.NewUUID(), user.ID, domain.UserTokenPasswordSetup,
		HashUserToken(raw), now.Add(PasswordSetupTTL), now,
	)
	if err != nil {
		return bootstrapAdmin{}, err
	}
	return bootstrapAdmin{user: user, staff: staff, token: token}, nil
}

// saveBootstrapAdmin checks for an existing platform_admin under the
// bootstrap lock, then writes the user, the staff row and the token.
func saveBootstrapAdmin(ctx context.Context, tx BootstrapAdminTx, admin bootstrapAdmin) error {
	exists, err := tx.Staff.LockPlatformAdmins(ctx)
	if err != nil {
		return fmt.Errorf("check platform admins: %w", err)
	}
	if exists {
		return ErrPlatformAdminExists
	}
	if err := tx.Users.Create(ctx, admin.user); err != nil {
		return fmt.Errorf("save admin user: %w", err)
	}
	if err := tx.Staff.Create(ctx, admin.staff); err != nil {
		return fmt.Errorf("save platform staff: %w", err)
	}
	if err := tx.Tokens.Create(ctx, admin.token); err != nil {
		return fmt.Errorf("save password setup token: %w", err)
	}
	return nil
}
