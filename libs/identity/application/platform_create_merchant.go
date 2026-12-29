package application

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// ActionMerchantCreated is appended when the platform creates a sales-led
// merchant. The audit entity type reuses MerchantEntityType.
const ActionMerchantCreated = "merchant.created"

// PlatformMerchantCreator inserts one merchant. Create returns
// domain.ErrDocumentExists when the document is taken.
type PlatformMerchantCreator interface {
	Create(ctx context.Context, m domain.Merchant) error
}

// PlatformMerchantCreateTx is the work of one platform merchant creation.
// Every store is bound to that transaction, and Raw is that transaction for
// AuditLog.Append, so the merchant, the owner invitation and the audit row
// commit or roll back together.
type PlatformMerchantCreateTx struct {
	Merchants   PlatformMerchantCreator
	Invitations InvitationCreator
	Raw         Tx
}

// PlatformMerchantCreateTransactor runs fn in one READ COMMITTED database
// transaction. It commits when fn returns nil and rolls back otherwise. Inside
// fn the audit chain lock (AuditLog.Append) is always taken last.
type PlatformMerchantCreateTransactor interface {
	InPlatformMerchantCreateTx(
		ctx context.Context,
		fn func(ctx context.Context, tx PlatformMerchantCreateTx) error,
	) error
}

// CreatePlatformMerchantInput asks the platform to create a sales-led merchant.
// OwnerEmail receives the owner invitation and becomes the contact email.
type CreatePlatformMerchantInput struct {
	Principal  domain.Principal
	LegalName  string
	Document   string
	OwnerEmail string
}

// CreatePlatformMerchantDeps are the collaborators of
// CreatePlatformMerchantUseCase.
type CreatePlatformMerchantDeps struct {
	Transactor PlatformMerchantCreateTransactor
	Audit      AuditLog
	Mail       Mailer
	Tokens     OpaqueTokenGen
	IDs        IDGen
	Clock      Clock
	Render     InvitationMessageFunc
	// AcceptURLBase follows InviteMemberDeps.AcceptURLBase.
	AcceptURLBase string
	// Logger receives the mail-failure line, which follows
	// InviteMemberDeps.Logger.
	Logger *slog.Logger
}

// CreatePlatformMerchantUseCase creates an active sales-led merchant and the
// invitation of its first owner, records merchant.created in the same
// transaction, and only then sends the invitation email. A mail failure is
// logged and does not change the result: the merchant already exists.
type CreatePlatformMerchantUseCase struct {
	tx       PlatformMerchantCreateTransactor
	audit    AuditLog
	tokens   OpaqueTokenGen
	ids      IDGen
	clock    Clock
	delivery invitationDelivery
}

// NewCreatePlatformMerchantUseCase wires the use case. An empty or non-http(s)
// accept URL base is refused, so a misconfigured process cannot create a
// merchant whose owner link it cannot build.
func NewCreatePlatformMerchantUseCase(deps CreatePlatformMerchantDeps) (*CreatePlatformMerchantUseCase, error) {
	if err := requireCreatePlatformMerchantDeps(deps); err != nil {
		return nil, err
	}
	if err := validateAcceptURLBase(deps.AcceptURLBase); err != nil {
		return nil, err
	}
	return &CreatePlatformMerchantUseCase{
		tx:     deps.Transactor,
		audit:  deps.Audit,
		tokens: deps.Tokens,
		ids:    deps.IDs,
		clock:  deps.Clock,
		delivery: invitationDelivery{
			mail:          deps.Mail,
			render:        deps.Render,
			acceptURLBase: deps.AcceptURLBase,
			logger:        deps.Logger,
		},
	}, nil
}

func requireCreatePlatformMerchantDeps(deps CreatePlatformMerchantDeps) error {
	switch {
	case deps.Transactor == nil:
		return fmt.Errorf("%w: transactor required", domain.ErrValidation)
	case deps.Audit == nil:
		return fmt.Errorf("%w: audit log required", domain.ErrValidation)
	case deps.Mail == nil:
		return fmt.Errorf("%w: mailer required", domain.ErrValidation)
	case deps.Tokens == nil:
		return fmt.Errorf("%w: token source required", domain.ErrValidation)
	case deps.IDs == nil:
		return fmt.Errorf("%w: id source required", domain.ErrValidation)
	case deps.Clock == nil:
		return fmt.Errorf("%w: clock required", domain.ErrValidation)
	case deps.Render == nil:
		return fmt.Errorf("%w: invitation message required", domain.ErrValidation)
	case deps.Logger == nil:
		return fmt.Errorf("%w: logger required", domain.ErrValidation)
	default:
		return nil
	}
}

// Execute creates the merchant and invites its owner. Only a platform user
// holding merchants.manage may call it; anyone else answers
// ErrInsufficientRole. Invalid input answers domain.ErrValidation. Both are
// refused before the transaction opens. A taken document answers an error
// wrapping domain.ErrDocumentExists. No error includes the address or the
// document, and none sends mail.
func (uc *CreatePlatformMerchantUseCase) Execute(ctx context.Context, in CreatePlatformMerchantInput) (domain.Merchant, error) {
	acted, err := platformMerchantCallerOf(in.Principal)
	if err != nil {
		return domain.Merchant{}, err
	}
	// Postgres timestamptz stores microsecond precision, so truncate once here;
	// otherwise the returned merchant would not match the stored row.
	now := uc.clock.Now().UTC().Truncate(time.Microsecond)
	merchant, err := uc.newMerchant(in, now)
	if err != nil {
		return domain.Merchant{}, err
	}
	invitation, token, err := uc.newOwnerInvitation(merchant, acted, now)
	if err != nil {
		return domain.Merchant{}, err
	}
	event, err := uc.newCreatedEvent(merchant, invitation, acted, now)
	if err != nil {
		return domain.Merchant{}, err
	}
	err = uc.tx.InPlatformMerchantCreateTx(ctx, func(ctx context.Context, tx PlatformMerchantCreateTx) error {
		if err := tx.Merchants.Create(ctx, merchant); err != nil {
			return fmt.Errorf("save merchant: %w", err)
		}
		if err := tx.Invitations.Create(ctx, invitation); err != nil {
			return fmt.Errorf("save owner invitation: %w", err)
		}
		if _, err := uc.audit.Append(ctx, tx.Raw, event); err != nil {
			return fmt.Errorf("audit %s: %w", ActionMerchantCreated, err)
		}
		return nil
	})
	if err != nil {
		return domain.Merchant{}, err
	}
	uc.delivery.deliver(ctx, invitation, token)
	return merchant, nil
}

// newMerchant builds the sales-led merchant already approved. The address is
// canonicalized once here, so the contact email, the invitation row and the
// mail recipient are the same address.
func (uc *CreatePlatformMerchantUseCase) newMerchant(in CreatePlatformMerchantInput, now time.Time) (domain.Merchant, error) {
	email, err := domain.CanonicalEmail(in.OwnerEmail)
	if err != nil {
		return domain.Merchant{}, err
	}
	merchant, err := domain.NewMerchant(uc.ids.NewUUID(), in.LegalName, in.Document, email, now)
	if err != nil {
		return domain.Merchant{}, err
	}
	if err := merchant.Approve(now); err != nil {
		return domain.Merchant{}, err
	}
	return merchant, nil
}

// newOwnerInvitation returns the invitation and the plaintext of its token,
// which only the post-commit mail carries. The merchant is new, so there is no
// member or pending invitation to conflict with.
func (uc *CreatePlatformMerchantUseCase) newOwnerInvitation(
	merchant domain.Merchant,
	acted actor.Actor,
	now time.Time,
) (domain.Invitation, string, error) {
	token, err := uc.tokens.NewOpaqueToken()
	if err != nil {
		return domain.Invitation{}, "", fmt.Errorf("invitation token: %w", err)
	}
	if token == "" || hasControlChar(token) {
		return domain.Invitation{}, "", fmt.Errorf("%w: invitation token", domain.ErrValidation)
	}
	invitation, err := domain.NewInvitation(
		uc.ids.NewUUID(), merchant.ID, merchant.ContactEmail, domain.RoleOwner,
		HashInvitationToken(token), invitedByActor(acted), now.Add(domain.InvitationTTL), now,
	)
	if err != nil {
		return domain.Invitation{}, "", err
	}
	return invitation, token, nil
}

func (uc *CreatePlatformMerchantUseCase) newCreatedEvent(
	merchant domain.Merchant,
	invitation domain.Invitation,
	acted actor.Actor,
	now time.Time,
) (domain.AuditEvent, error) {
	merchantID := merchant.ID
	return domain.NewAuditEvent(
		uc.ids.NewUUID(), &merchantID, ActionMerchantCreated, MerchantEntityType, merchantID.String(),
		acted, map[string]any{
			"status":              string(merchant.Status),
			"onboarding":          string(merchant.Onboarding),
			"owner_invitation_id": invitation.ID.String(),
		}, now,
	)
}
