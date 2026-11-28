package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// invitationArgs are the NewInvitation arguments a test case changes.
type invitationArgs struct {
	id         uuid.UUID
	merchantID uuid.UUID
	email      string
	role       domain.Role
	tokenHash  string
	invitedBy  string
	expiresAt  time.Time
}

func validInvitationArgs() invitationArgs {
	return invitationArgs{
		id:         uuid.New(),
		merchantID: uuid.New(),
		email:      fixtureEmail,
		role:       domain.RoleOwner,
		tokenHash:  fixtureTokenHash,
		invitedBy:  fixtureActorRef,
		expiresAt:  fixtureExpiry,
	}
}

func newInvitation(id uuid.UUID, a invitationArgs) (domain.Invitation, error) {
	return domain.NewInvitation(id, a.merchantID, a.email, a.role, a.tokenHash, a.invitedBy, a.expiresAt, fixtureNow)
}

func TestNewInvitation(t *testing.T) {
	t.Parallel()

	args := validInvitationArgs()
	id := args.id
	inv, err := newInvitation(id, args)
	if err != nil {
		t.Fatalf("NewInvitation err = %v", err)
	}
	if inv.ID != id || inv.MerchantID != args.merchantID || inv.Email != args.email || inv.Role != args.role ||
		inv.TokenHash != args.tokenHash || inv.InvitedByActor != args.invitedBy ||
		!inv.ExpiresAt.Equal(args.expiresAt) || !inv.CreatedAt.Equal(fixtureNow) {
		t.Errorf("invitation = %+v", inv)
	}
	if inv.AcceptedAt != nil || inv.RevokedAt != nil {
		t.Errorf("new invitation accepted at %v, revoked at %v; want neither", inv.AcceptedAt, inv.RevokedAt)
	}
}

func TestNewInvitation_Invalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*invitationArgs)
	}{
		{"nil id", func(a *invitationArgs) { a.id = uuid.Nil }},
		{"no merchant", func(a *invitationArgs) { a.merchantID = uuid.Nil }},
		{"bad email", func(a *invitationArgs) { a.email = fixtureBadEmail }},
		{"unknown role", func(a *invitationArgs) { a.role = "superuser" }},
		{"no token hash", func(a *invitationArgs) { a.tokenHash = "" }},
		{"no inviter", func(a *invitationArgs) { a.invitedBy = "" }},
		{"expires now", func(a *invitationArgs) { a.expiresAt = fixtureNow }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			args := validInvitationArgs()
			tt.mutate(&args)
			if _, err := newInvitation(args.id, args); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}
