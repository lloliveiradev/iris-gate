package application_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

func TestRevokeInvitation_OtherMerchantIsNotFound(t *testing.T) {
	t.Parallel()

	owner := uuid.New()
	other := uuid.New()
	db := newInvitationDB()
	inv := mustInvitation(t, owner, fixtureLoginEmail, sessionNow.Add(domain.InvitationTTL), false, false)
	db.addInvitation(inv)
	uc := newRevokeUseCase(db)

	_, err := uc.Execute(t.Context(), application.RevokeInvitationInput{
		MerchantID: other, InvitationID: inv.ID, Actor: revokeActor(),
	})
	if !errors.Is(err, domain.ErrInvitationNotFound) {
		t.Fatalf("err = %v, want ErrInvitationNotFound", err)
	}
	if stringsContainEmail(err) {
		t.Fatalf("not-found error contains an address: %v", err)
	}
	stored, ok := db.invitation(inv.ID)
	if !ok || stored.RevokedAt != nil || len(db.audit) != 0 || db.commits.Load() != 0 {
		t.Fatalf("cross-merchant revoke changed state: stored=%+v audit=%d commits=%d", stored, len(db.audit), db.commits.Load())
	}
}

func TestRevokeInvitation_WritesAuditInTheTransaction(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	db := newInvitationDB()
	inv := mustInvitation(t, merchantID, fixtureLoginEmail, sessionNow.Add(domain.InvitationTTL), false, false)
	db.addInvitation(inv)
	uc := newRevokeUseCase(db)

	got, err := uc.Execute(t.Context(), application.RevokeInvitationInput{
		MerchantID: merchantID, InvitationID: inv.ID, Actor: revokeActor(),
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got.Status != application.InvitationStatusRevoked || got.ID != inv.ID || got.Email != fixtureLoginEmail {
		t.Fatalf("summary = %+v", got)
	}
	if len(db.audit) != 1 || db.audit[0].Action != application.ActionInvitationRevoked || db.audit[0].EntityID != inv.ID.String() {
		t.Fatalf("audit = %+v", db.audit)
	}
	if _, err := domain.SanitizeAuditData(db.audit[0].Data); err != nil {
		t.Fatalf("audit data: %v", err)
	}
	stored, ok := db.invitation(inv.ID)
	if !ok || stored.RevokedAt == nil {
		t.Fatal("revoked invitation was not committed")
	}

	db.failAudit = errStoreBroken
	again := newRevokeUseCase(db)
	fresh := mustInvitation(t, merchantID, fixtureRemovedMemberEmail, sessionNow.Add(domain.InvitationTTL), false, false)
	db.addInvitation(fresh)
	if _, err := again.Execute(t.Context(), application.RevokeInvitationInput{
		MerchantID: merchantID, InvitationID: fresh.ID, Actor: revokeActor(),
	}); err == nil {
		t.Fatal("Execute err = nil, want audit failure")
	}
	stored, ok = db.invitation(fresh.ID)
	if !ok || stored.RevokedAt != nil {
		t.Fatal("audit failure committed the revoke")
	}
}

func newRevokeUseCase(db *invitationDB) *application.RevokeInvitationUseCase {
	return application.NewRevokeInvitationUseCase(application.RevokeInvitationDeps{
		Transactor: db,
		Audit:      db,
		IDs:        &seqIDs{},
		Clock:      fixedClock{t: sessionNow},
	})
}

func revokeActor() actor.Actor {
	return actor.Actor{Type: actor.TypeUser, ID: uuid.NewString(), RequestID: fixtureInviteRequestID}
}

func stringsContainEmail(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	for _, email := range []string{fixtureLoginEmail, fixtureRemovedMemberEmail, fixtureInviteEmailOtherCase} {
		if strings.Contains(text, email) {
			return true
		}
	}
	return false
}
