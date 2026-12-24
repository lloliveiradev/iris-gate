package application

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Audit vocabulary of the member use cases (to-be section 4.5).
const (
	// MembershipEntityType is the audit entity of a role change or a removal;
	// its entity id is the member's user id.
	MembershipEntityType = "membership"
	// MerchantEntityType is the audit entity of an ownership transfer; its
	// entity id is the merchant id.
	MerchantEntityType = "merchant"
	// ActionMemberRoleChanged is appended when a member's role changes.
	ActionMemberRoleChanged = "member.role_changed"
	// ActionMemberRemoved is appended when a member is removed.
	ActionMemberRemoved = "member.removed"
	// ActionOwnershipTransferred is appended when the owner hands the merchant
	// to another member.
	ActionOwnershipTransferred = "merchant.ownership_transferred"
)

// ErrInsufficientRole is returned when the caller's membership, read from the
// database under the membership row lock, does not allow the change: the
// caller is not an active member of the merchant, its role lacks
// members.manage, or, for an ownership transfer, it is not the owner. The
// route maps it to 403 insufficient_scope. Nothing is written.
var ErrInsufficientRole = errors.New("insufficient role")

// Member is one membership of the merchant with the user it belongs to, the
// shape of the Member schema in libs/contracts/http/identity.openapi.yaml.
type Member struct {
	UserID    uuid.UUID
	Name      string
	Email     string
	Role      domain.Role
	Status    domain.MembershipStatus
	CreatedAt time.Time
}

// ListMembersInput carries the authenticated caller whose merchant's members
// are listed. The merchant comes from the principal, never from the request.
type ListMembersInput struct {
	Principal domain.Principal
}

// ListMembersUseCase lists the active members of one merchant.
type ListMembersUseCase struct {
	memberships MembershipRepo
	users       UserRepo
}

// NewListMembersUseCase wires the use case.
func NewListMembersUseCase(memberships MembershipRepo, users UserRepo) *ListMembersUseCase {
	return &ListMembersUseCase{memberships: memberships, users: users}
}

// Execute returns the merchant's active members. It accepts only a merchant
// user principal through memberCallerOf, so an API key, a platform user or a
// principal without a merchant answers ErrInsufficientRole before any read.
// No database role read is performed: the route's access rule enforces
// members.manage. A row whose merchant id is not the caller's is a storage
// fault: the whole call fails closed and returns nothing (matching
// ListInvitationsUseCase and ListAuditEventsUseCase). Inactive rows of the
// caller's merchant are left out.
func (uc *ListMembersUseCase) Execute(ctx context.Context, in ListMembersInput) ([]Member, error) {
	caller, err := memberCallerOf(in.Principal)
	if err != nil {
		return nil, err
	}
	memberships, err := uc.memberships.ListActiveByMerchant(ctx, caller.merchantID)
	if err != nil {
		return nil, fmt.Errorf("list memberships: %w", err)
	}
	for _, m := range memberships {
		if m.MerchantID != caller.merchantID {
			return nil, fmt.Errorf("list memberships: membership for user %s is outside the merchant", m.UserID)
		}
	}
	memberships = slices.DeleteFunc(memberships, func(m domain.Membership) bool {
		return m.Status != domain.MembershipActive
	})
	members := make([]Member, 0, len(memberships))
	for _, m := range memberships {
		user, err := uc.users.GetByID(ctx, m.UserID)
		if err != nil {
			return nil, fmt.Errorf("load member user: %w", err)
		}
		members = append(members, newMember(m, user))
	}
	return members, nil
}

func newMember(m domain.Membership, u domain.User) Member {
	return Member{
		UserID:    m.UserID,
		Name:      u.Name,
		Email:     u.Email,
		Role:      m.Role,
		Status:    m.Status,
		CreatedAt: m.CreatedAt,
	}
}

// memberCaller is who asks for a membership change: the merchant the request
// is scoped to, the user, and the actor recorded in the audit event.
type memberCaller struct {
	merchantID uuid.UUID
	userID     uuid.UUID
	actor      actor.Actor
}

// memberCallerOf accepts only a signed-in merchant user. An API key has no
// membership, so it answers ErrInsufficientRole.
func memberCallerOf(p domain.Principal) (memberCaller, error) {
	if p.Type != domain.PrincipalUser || p.MerchantID == uuid.Nil || p.ID == uuid.Nil {
		return memberCaller{}, fmt.Errorf("%w: not a merchant user", ErrInsufficientRole)
	}
	acted, err := p.Actor()
	if err != nil {
		return memberCaller{}, fmt.Errorf("%w: actor: %w", domain.ErrValidation, err)
	}
	return memberCaller{merchantID: p.MerchantID, userID: p.ID, actor: acted}, nil
}

// requireLockedRole checks the caller's membership as locked in tx: it must
// be active and its role must pass allowed. The role is the one in the
// database now, not the one the access token was issued with.
func requireLockedRole(tx MembershipTx, callerID uuid.UUID, allowed func(domain.Role) bool) error {
	caller, err := tx.Membership(callerID)
	if errors.Is(err, domain.ErrMembershipNotFound) {
		return fmt.Errorf("%w: caller is not a member", ErrInsufficientRole)
	}
	if err != nil {
		return fmt.Errorf("load caller membership: %w", err)
	}
	if caller.Status != domain.MembershipActive || !allowed(caller.Role) {
		return fmt.Errorf("%w: caller role %s", ErrInsufficientRole, caller.Role)
	}
	return nil
}

// canManageMembers reports whether a role holds members.manage.
func canManageMembers(role domain.Role) bool {
	return slices.Contains(domain.RolePermissions(role), domain.PermMembersManage)
}

// lockedActiveMember returns the target's membership as locked in tx. A user
// who is not an active member of the merchant answers
// domain.ErrMembershipNotFound, so a removed member and another merchant's
// user look the same as an unknown id.
func lockedActiveMember(tx MembershipTx, userID uuid.UUID) (domain.Membership, error) {
	m, err := tx.Membership(userID)
	if err != nil {
		return domain.Membership{}, err
	}
	if m.Status != domain.MembershipActive {
		return domain.Membership{}, fmt.Errorf("%w: membership is %s", domain.ErrMembershipNotFound, m.Status)
	}
	return m, nil
}

// memberUser loads the target's user on tx, the transaction that holds the
// row locks, so a failed read rolls the change back. A missing user is
// reported as a missing membership.
func memberUser(ctx context.Context, tx MembershipTx, userID uuid.UUID) (domain.User, error) {
	user, err := tx.User(ctx, userID)
	if errors.Is(err, domain.ErrUserNotFound) {
		return domain.User{}, fmt.Errorf("%w: user not found", domain.ErrMembershipNotFound)
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("load member user: %w", err)
	}
	return user, nil
}

// appendMemberAudit appends one event of the merchant inside tx.
func appendMemberAudit(ctx context.Context, audit AuditLog, tx MembershipTx, ids IDGen, caller memberCaller,
	action, entityType, entityID string, data map[string]any, now time.Time,
) error {
	merchantID := caller.merchantID
	event, err := domain.NewAuditEvent(ids.NewUUID(), &merchantID, action, entityType, entityID, caller.actor, data, now)
	if err != nil {
		return err
	}
	if _, err := audit.Append(ctx, tx.Raw(), event); err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	return nil
}
