package domain_test

import (
	"errors"
	"reflect"
	"strings"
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

func TestCanonicalEmail(t *testing.T) {
	t.Parallel()

	got, err := domain.CanonicalEmail("  " + fixtureMixedCaseEmail + "  ")
	if err != nil {
		t.Fatalf("CanonicalEmail: %v", err)
	}
	if got != fixtureMixedCaseEmail {
		t.Fatalf("CanonicalEmail = %q, want case preserved and space removed", got)
	}
	_, err = domain.CanonicalEmail("  " + fixtureBadEmail + "  ")
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("bad email err = %v, want ErrValidation", err)
	}
	if strings.Contains(err.Error(), fixtureBadEmail) {
		t.Fatalf("validation error contains the address: %v", err)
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

// pendingInvitation returns a valid invitation that expires at fixtureExpiry.
func pendingInvitation(t *testing.T) domain.Invitation {
	t.Helper()
	args := validInvitationArgs()
	inv, err := newInvitation(args.id, args)
	if err != nil {
		t.Fatalf("NewInvitation err = %v", err)
	}
	return inv
}

func TestInvitationTTL(t *testing.T) {
	t.Parallel()

	if domain.InvitationTTL != 72*time.Hour {
		t.Fatalf("InvitationTTL = %v, want 72h", domain.InvitationTTL)
	}
}

func TestInvitation_Pending(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*domain.Invitation) error
		at     time.Time
		want   bool
	}{
		{"future expiry", func(*domain.Invitation) error { return nil }, fixtureNow, true},
		{"expires at now", func(*domain.Invitation) error { return nil }, fixtureExpiry, false},
		{"expired", func(*domain.Invitation) error { return nil }, fixtureExpiry.Add(time.Second), false},
		{"accepted", func(inv *domain.Invitation) error { return inv.MarkAccepted(fixtureNow) }, fixtureNow, false},
		{"revoked", func(inv *domain.Invitation) error { return inv.Revoke(fixtureNow) }, fixtureNow, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			inv := pendingInvitation(t)
			if err := tt.mutate(&inv); err != nil {
				t.Fatalf("setup err = %v", err)
			}
			if got := inv.Pending(tt.at); got != tt.want {
				t.Fatalf("Pending(%v) = %v, want %v", tt.at, got, tt.want)
			}
		})
	}
}

func TestInvitation_MarkAcceptedAndRevoke(t *testing.T) {
	t.Parallel()

	inv := pendingInvitation(t)
	accepted := inv
	if err := accepted.MarkAccepted(fixtureNow); err != nil {
		t.Fatalf("MarkAccepted err = %v", err)
	}
	if accepted.AcceptedAt == nil || !accepted.AcceptedAt.Equal(fixtureNow) || accepted.RevokedAt != nil {
		t.Fatalf("accepted invitation: accepted at %v, revoked at %v", accepted.AcceptedAt, accepted.RevokedAt)
	}

	revoked := inv
	if err := revoked.Revoke(fixtureNow); err != nil {
		t.Fatalf("Revoke err = %v", err)
	}
	if revoked.RevokedAt == nil || !revoked.RevokedAt.Equal(fixtureNow) || revoked.AcceptedAt != nil {
		t.Fatalf("revoked invitation: accepted at %v, revoked at %v", revoked.AcceptedAt, revoked.RevokedAt)
	}
}

// TestInvitation_NotPendingIsUnavailable checks that a transition from a
// state that is not pending answers ErrInvitationUnavailable and writes
// nothing.
func TestInvitation_NotPendingIsUnavailable(t *testing.T) {
	t.Parallel()

	accept := func(inv *domain.Invitation, at time.Time) error { return inv.MarkAccepted(at) }
	revoke := func(inv *domain.Invitation, at time.Time) error { return inv.Revoke(at) }
	noSetup := func(*domain.Invitation, time.Time) error { return nil }

	tests := []struct {
		name  string
		setup func(*domain.Invitation, time.Time) error
		act   func(*domain.Invitation, time.Time) error
		at    time.Time
	}{
		{"accept then revoke", accept, revoke, fixtureNow},
		{"revoke then accept", revoke, accept, fixtureNow},
		{"accept twice", accept, accept, fixtureNow},
		{"revoke twice", revoke, revoke, fixtureNow},
		{"accept at expiry", noSetup, accept, fixtureExpiry},
		{"revoke at expiry", noSetup, revoke, fixtureExpiry},
		{"accept after expiry", noSetup, accept, fixtureExpiry.Add(time.Second)},
		{"revoke after expiry", noSetup, revoke, fixtureExpiry.Add(time.Second)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			inv := pendingInvitation(t)
			if err := tt.setup(&inv, fixtureNow); err != nil {
				t.Fatalf("setup err = %v", err)
			}
			before := inv
			err := tt.act(&inv, tt.at)
			if !errors.Is(err, domain.ErrInvitationUnavailable) {
				t.Fatalf("err = %v, want ErrInvitationUnavailable", err)
			}
			if !reflect.DeepEqual(inv, before) {
				t.Fatalf("invitation changed on failure:\n  %+v\nwas\n  %+v", inv, before)
			}
		})
	}
}
