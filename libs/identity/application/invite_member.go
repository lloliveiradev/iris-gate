package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// ErrInvitationConflict is the conflict returned when a member invitation
// cannot be created: the address already has an active membership in the
// merchant, or a pending invitation for it already exists. Its text is
// "conflict" so a handler maps it to HTTP 409 with code "conflict". Both
// cases share this one error and DetailInvitationConflict, so the answer does
// not say which one and never includes the address.
var ErrInvitationConflict = errors.New("conflict")

// DetailInvitationConflict is the only detail of ErrInvitationConflict. It is
// fixed and does not contain the address.
const DetailInvitationConflict = "an active member or a pending invitation already exists for this email"

// Stages recorded when invitation mail fails. They are fixed words, never the
// error text, the address, the token or its hash.
const (
	mailStageAcceptURL = "accept_url"
	mailStageRender    = "render"
	mailStageSend      = "send"
)

// InvitationMessageFunc builds the email that carries the plaintext token.
// The composition root passes the mailer package's InvitationMessage. The
// token is an argument of this one call; it is not stored.
type InvitationMessageFunc func(to, token string, role domain.Role, expiresAt time.Time, acceptURL string) (Message, error)

// InviteMemberInput is a member inviting someone to the merchant. Role owner
// is rejected: inviting an owner is the platform path, which builds the
// invitation itself.
type InviteMemberInput struct {
	MerchantID uuid.UUID
	Email      string
	Role       domain.Role
	Actor      actor.Actor
}

// InviteMemberDeps are the collaborators of InviteMemberUseCase.
type InviteMemberDeps struct {
	Transactor InvitationTransactor
	Audit      AuditLog
	Mail       Mailer
	Tokens     OpaqueTokenGen
	IDs        IDGen
	Clock      Clock
	Render     InvitationMessageFunc
	// AcceptURLBase is the absolute http(s) origin of the accept page, without
	// a query or fragment, for example "https://app.example/en/invitations".
	// The plaintext token is appended as one path segment.
	AcceptURLBase string
	// Logger receives the mail-failure line. The line carries MaskEmail of the
	// recipient, the stage and the merchant id, and never the address, the
	// token, its hash or the error text.
	Logger *slog.Logger
}

// InviteMemberUseCase creates a member invitation, records member.invited in
// the same transaction, and only then sends the email. A mail failure is
// logged and does not change the result: the invitation already exists.
type InviteMemberUseCase struct {
	tx            InvitationTransactor
	audit         AuditLog
	mail          Mailer
	tokens        OpaqueTokenGen
	ids           IDGen
	clock         Clock
	render        InvitationMessageFunc
	acceptURLBase string
	logger        *slog.Logger
}

// NewInviteMemberUseCase wires the use case. An empty or non-http(s) accept
// URL base is refused, so a misconfigured process cannot create an invitation
// whose link it cannot build.
func NewInviteMemberUseCase(deps InviteMemberDeps) (*InviteMemberUseCase, error) {
	if err := requireInviteDeps(deps); err != nil {
		return nil, err
	}
	if err := validateAcceptURLBase(deps.AcceptURLBase); err != nil {
		return nil, err
	}
	return &InviteMemberUseCase{
		tx:            deps.Transactor,
		audit:         deps.Audit,
		mail:          deps.Mail,
		tokens:        deps.Tokens,
		ids:           deps.IDs,
		clock:         deps.Clock,
		render:        deps.Render,
		acceptURLBase: deps.AcceptURLBase,
		logger:        deps.Logger,
	}, nil
}

func requireInviteDeps(deps InviteMemberDeps) error {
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

// Execute rejects an owner role, and inside one transaction rejects an active
// membership or a still-pending invitation for the address, stores a 32-byte
// token as its hash with InvitationTTL, and appends member.invited. The mail
// is sent only after that transaction commits.
func (uc *InviteMemberUseCase) Execute(ctx context.Context, in InviteMemberInput) (InvitationSummary, error) {
	acted, err := validateInviteMember(in)
	if err != nil {
		return InvitationSummary{}, err
	}
	// NewInvitation stores the address it is given and does not trim or fold
	// case. Canonicalize once here so the conflict checks, the row and the
	// mail recipient are that same address.
	email, err := domain.CanonicalEmail(in.Email)
	if err != nil {
		return InvitationSummary{}, err
	}
	now := uc.clock.Now()
	var created domain.Invitation
	var token string
	err = uc.tx.InInvitationTx(ctx, func(ctx context.Context, tx InvitationTx) error {
		if err := rejectInviteConflicts(ctx, tx, in.MerchantID, email, now); err != nil {
			return err
		}
		raw, err := uc.tokens.NewOpaqueToken()
		if err != nil {
			return fmt.Errorf("invitation token: %w", err)
		}
		inv, err := domain.NewInvitation(
			uc.ids.NewUUID(), in.MerchantID, email, in.Role,
			HashInvitationToken(raw), invitedByActor(acted), now.Add(domain.InvitationTTL), now,
		)
		if err != nil {
			return err
		}
		if err := tx.Writer.Create(ctx, inv); err != nil {
			return fmt.Errorf("save invitation: %w", err)
		}
		if err := uc.appendInvited(ctx, tx, inv, acted, now); err != nil {
			return err
		}
		created = inv
		token = raw
		return nil
	})
	if err != nil {
		return InvitationSummary{}, err
	}
	uc.deliver(ctx, created, token)
	return SummarizeInvitation(created, now), nil
}

func validateInviteMember(in InviteMemberInput) (actor.Actor, error) {
	if in.MerchantID == uuid.Nil {
		return actor.Actor{}, fmt.Errorf("%w: merchant_id required", domain.ErrValidation)
	}
	// NewInvitation still accepts owner, for the platform path. A member
	// invitation is not that path.
	if in.Role == domain.RoleOwner || !in.Role.Valid() {
		return actor.Actor{}, fmt.Errorf("%w: role %q cannot be invited by a member", domain.ErrValidation, in.Role)
	}
	acted, err := actor.New(in.Actor.Type, in.Actor.ID, in.Actor.RequestID)
	if err != nil {
		return actor.Actor{}, fmt.Errorf("%w: actor: %w", domain.ErrValidation, err)
	}
	return acted, nil
}

func rejectInviteConflicts(ctx context.Context, tx InvitationTx, merchantID uuid.UUID, email string, now time.Time) error {
	if err := rejectActiveMember(ctx, tx, merchantID, email); err != nil {
		return err
	}
	return rejectPendingInvitation(ctx, tx, merchantID, email, now)
}

func rejectActiveMember(ctx context.Context, tx InvitationTx, merchantID uuid.UUID, email string) error {
	user, err := tx.Users.GetByEmail(ctx, email)
	if errors.Is(err, domain.ErrUserNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load invitee: %w", err)
	}
	membership, err := tx.Memberships.Get(ctx, merchantID, user.ID)
	if errors.Is(err, domain.ErrMembershipNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load membership: %w", err)
	}
	// Only a removed membership may be invited again. Any other status,
	// including one this process does not know, fails closed.
	if membership.Status == domain.MembershipRemoved {
		return nil
	}
	return invitationConflict()
}

func rejectPendingInvitation(ctx context.Context, tx InvitationTx, merchantID uuid.UUID, email string, now time.Time) error {
	pending, err := tx.Pending.HasPendingInvitation(ctx, merchantID, email, now)
	if err != nil {
		return fmt.Errorf("pending invitation: %w", err)
	}
	if pending {
		return invitationConflict()
	}
	return nil
}

func invitationConflict() error {
	return fmt.Errorf("%w: %s", ErrInvitationConflict, DetailInvitationConflict)
}

func (uc *InviteMemberUseCase) appendInvited(ctx context.Context, tx InvitationTx, inv domain.Invitation, acted actor.Actor, now time.Time) error {
	merchantID := inv.MerchantID
	event, err := domain.NewAuditEvent(
		uc.ids.NewUUID(), &merchantID, ActionMemberInvited, InvitationEntityType, inv.ID.String(),
		acted, map[string]any{"role": string(inv.Role)}, now,
	)
	if err != nil {
		return err
	}
	if _, err := uc.audit.Append(ctx, tx.Raw, event); err != nil {
		return fmt.Errorf("audit invitation: %w", err)
	}
	return nil
}

// deliver runs only after commit. Any failure is logged with the masked
// address and swallowed: the invitation is already stored. The recipient is
// the address on the row, not the raw input. token is the plaintext from this
// call only; it is not stored and the failure line does not include it.
func (uc *InviteMemberUseCase) deliver(ctx context.Context, created domain.Invitation, token string) {
	acceptURL, err := invitationAcceptURL(uc.acceptURLBase, token)
	if err != nil {
		uc.logMailFailure(ctx, mailStageAcceptURL, created)
		return
	}
	msg, err := uc.render(created.Email, token, created.Role, created.ExpiresAt, acceptURL)
	if err != nil {
		uc.logMailFailure(ctx, mailStageRender, created)
		return
	}
	if err := uc.mail.Send(ctx, msg); err != nil {
		uc.logMailFailure(ctx, mailStageSend, created)
	}
}

func (uc *InviteMemberUseCase) logMailFailure(ctx context.Context, stage string, created domain.Invitation) {
	uc.logger.LogAttrs(ctx, slog.LevelWarn, "invitation mail failed",
		slog.String("stage", stage),
		slog.String("recipient", MaskEmail(created.Email)),
		slog.String("merchant_id", created.MerchantID.String()),
		slog.String("invitation_id", created.ID.String()),
	)
}

func invitedByActor(acted actor.Actor) string {
	return string(acted.Type) + ":" + acted.ID
}

func validateAcceptURLBase(raw string) error {
	if hasControlChar(raw) {
		return fmt.Errorf("%w: accept url base", domain.ErrValidation)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: accept url base", domain.ErrValidation)
	}
	return nil
}

func invitationAcceptURL(base, token string) (string, error) {
	if err := validateAcceptURLBase(base); err != nil {
		return "", err
	}
	if token == "" || hasControlChar(token) {
		return "", fmt.Errorf("%w: invitation token", domain.ErrValidation)
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("%w: accept url base", domain.ErrValidation)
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
