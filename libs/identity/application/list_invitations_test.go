package application_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestInvitationStatusAt(t *testing.T) {
	t.Parallel()

	accepted := sessionNow
	revoked := sessionNow.Add(time.Minute)
	tests := []struct {
		name     string
		accepted *time.Time
		revoked  *time.Time
		expires  time.Time
		want     application.InvitationStatus
	}{
		{name: "accepted", accepted: &accepted, expires: sessionNow.Add(time.Hour), want: application.InvitationStatusAccepted},
		{name: "accepted beats revoked and expired", accepted: &accepted, revoked: &revoked, expires: sessionNow.Add(-time.Hour), want: application.InvitationStatusAccepted},
		{name: "revoked", revoked: &revoked, expires: sessionNow.Add(time.Hour), want: application.InvitationStatusRevoked},
		{name: "revoked beats expired", revoked: &revoked, expires: sessionNow.Add(-time.Hour), want: application.InvitationStatusRevoked},
		{name: "expired at now", expires: sessionNow, want: application.InvitationStatusExpired},
		{name: "expired before now", expires: sessionNow.Add(-time.Second), want: application.InvitationStatusExpired},
		{name: "pending", expires: sessionNow.Add(time.Second), want: application.InvitationStatusPending},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			inv := domain.Invitation{AcceptedAt: tt.accepted, RevokedAt: tt.revoked, ExpiresAt: tt.expires}
			if got := application.InvitationStatusAt(inv, sessionNow); got != tt.want {
				t.Fatalf("InvitationStatusAt = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestListInvitations_MapsContractFields(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	other := uuid.New()
	pending := mustInvitation(t, merchantID, fixtureLoginEmail, sessionNow.Add(time.Hour), false, false)
	revoked := mustInvitation(t, merchantID, fixtureRemovedMemberEmail, time.Time{}, false, true)
	foreign := mustInvitation(t, other, fixtureLoginEmail, sessionNow.Add(time.Hour), false, false)
	uc := application.NewListInvitationsUseCase(sliceInvitations{rows: []domain.Invitation{pending, revoked, foreign}}, fixedClock{t: sessionNow})

	got, err := uc.Execute(t.Context(), merchantID)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].ID != pending.ID || got[0].Email != pending.Email || got[0].Role != pending.Role ||
		got[0].Status != application.InvitationStatusPending || !got[0].ExpiresAt.Equal(pending.ExpiresAt) || !got[0].CreatedAt.Equal(pending.CreatedAt) {
		t.Fatalf("pending summary = %+v", got[0])
	}
	if got[1].ID != revoked.ID || got[1].Status != application.InvitationStatusRevoked {
		t.Fatalf("revoked summary = %+v", got[1])
	}
}

func TestListInvitations_RejectsForeignRow(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	foreign := mustInvitation(t, uuid.New(), fixtureLoginEmail, sessionNow.Add(time.Hour), false, false)
	uc := application.NewListInvitationsUseCase(sliceInvitations{rows: []domain.Invitation{foreign}, leak: true}, fixedClock{t: sessionNow})
	if _, err := uc.Execute(t.Context(), merchantID); err == nil {
		t.Fatal("Execute err = nil, want a scope failure")
	}
}

func TestListInvitations_EmptyAndValidation(t *testing.T) {
	t.Parallel()

	uc := application.NewListInvitationsUseCase(sliceInvitations{}, fixedClock{t: sessionNow})
	got, err := uc.Execute(t.Context(), uuid.New())
	if err != nil || len(got) != 0 {
		t.Fatalf("empty list = %v, %v", got, err)
	}
	if _, err := uc.Execute(t.Context(), uuid.Nil); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("nil merchant err = %v, want ErrValidation", err)
	}
}

// sliceInvitations is a merchant-scoped lister. leak returns every row, which
// is the storage fault the use case must refuse.
type sliceInvitations struct {
	rows []domain.Invitation
	leak bool
	err  error
}

func (s sliceInvitations) ListByMerchant(_ context.Context, merchantID uuid.UUID) ([]domain.Invitation, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.leak {
		return s.rows, nil
	}
	var out []domain.Invitation
	for _, inv := range s.rows {
		if inv.MerchantID == merchantID {
			out = append(out, inv)
		}
	}
	return out, nil
}
