package application_test

import (
	"errors"
	"strings"
	"testing"
	"time"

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

func TestRevokeInvitation_UnavailableMissingAndInvalid(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	pending := func(t *testing.T) domain.Invitation {
		t.Helper()
		return mustInvitation(t, merchantID, fixtureLoginEmail, sessionNow.Add(domain.InvitationTTL), false, false)
	}

	t.Run("missing id", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		db.addInvitation(pending(t))
		_, err := newRevokeUseCase(db).Execute(t.Context(), application.RevokeInvitationInput{
			MerchantID: merchantID, InvitationID: uuid.New(), Actor: revokeActor(),
		})
		if !errors.Is(err, domain.ErrInvitationNotFound) || stringsContainEmail(err) || db.commits.Load() != 0 || len(db.audit) != 0 {
			t.Fatalf("missing id: err=%v commits=%d audit=%d", err, db.commits.Load(), len(db.audit))
		}
	})

	t.Run("expired", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		inv := mustInvitation(t, merchantID, fixtureLoginEmail, sessionNow, false, false)
		db.addInvitation(inv)
		assertRevokeUnavailable(t, db, merchantID, inv.ID)
	})

	t.Run("accepted", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		inv := mustInvitation(t, merchantID, fixtureLoginEmail, time.Time{}, true, false)
		db.addInvitation(inv)
		assertRevokeUnavailable(t, db, merchantID, inv.ID)
	})

	t.Run("already revoked", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		inv := mustInvitation(t, merchantID, fixtureLoginEmail, time.Time{}, false, true)
		db.addInvitation(inv)
		assertRevokeUnavailable(t, db, merchantID, inv.ID)
	})

	t.Run("commit failure", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		inv := pending(t)
		db.addInvitation(inv)
		db.failCommit = errStoreBroken
		_, err := newRevokeUseCase(db).Execute(t.Context(), application.RevokeInvitationInput{
			MerchantID: merchantID, InvitationID: inv.ID, Actor: revokeActor(),
		})
		stored, ok := db.invitation(inv.ID)
		if err == nil || !ok || stored.RevokedAt != nil || len(db.audit) != 0 || db.commits.Load() != 0 {
			t.Fatalf("commit failure: err=%v stored=%+v audit=%d commits=%d", err, stored, len(db.audit), db.commits.Load())
		}
	})

	t.Run("returned row of another merchant", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		inv := pending(t)
		db.addInvitation(inv)
		foreign := mustInvitation(t, uuid.New(), fixtureRemovedMemberEmail, sessionNow.Add(domain.InvitationTTL), false, false)
		foreign.ID = inv.ID
		db.revokeAs = &foreign
		_, err := newRevokeUseCase(db).Execute(t.Context(), application.RevokeInvitationInput{
			MerchantID: merchantID, InvitationID: inv.ID, Actor: revokeActor(),
		})
		stored, ok := db.invitation(inv.ID)
		if !errors.Is(err, domain.ErrInvitationNotFound) || stringsContainEmail(err) || !ok || stored.RevokedAt != nil || len(db.audit) != 0 || db.commits.Load() != 0 {
			t.Fatalf("foreign row: err=%v stored=%+v audit=%d commits=%d", err, stored, len(db.audit), db.commits.Load())
		}
	})

	t.Run("invalid input", func(t *testing.T) {
		t.Parallel()
		db := newInvitationDB()
		inv := pending(t)
		db.addInvitation(inv)
		uc := newRevokeUseCase(db)
		inputs := []application.RevokeInvitationInput{
			{InvitationID: inv.ID, Actor: revokeActor()},
			{MerchantID: merchantID, Actor: revokeActor()},
			{MerchantID: merchantID, InvitationID: inv.ID},
		}
		for _, in := range inputs {
			if _, err := uc.Execute(t.Context(), in); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("input %+v err = %v, want ErrValidation", in, err)
			}
		}
		if db.commits.Load() != 0 || len(db.audit) != 0 {
			t.Fatalf("invalid input wrote state: commits=%d audit=%d", db.commits.Load(), len(db.audit))
		}
	})
}

func assertRevokeUnavailable(t *testing.T, db *invitationDB, merchantID, invitationID uuid.UUID) {
	t.Helper()
	_, err := newRevokeUseCase(db).Execute(t.Context(), application.RevokeInvitationInput{
		MerchantID: merchantID, InvitationID: invitationID, Actor: revokeActor(),
	})
	stored, ok := db.invitation(invitationID)
	if !errors.Is(err, domain.ErrInvitationUnavailable) || stringsContainEmail(err) || !ok || len(db.audit) != 0 || db.commits.Load() != 0 {
		t.Fatalf("unavailable: err=%v ok=%v audit=%d commits=%d", err, ok, len(db.audit), db.commits.Load())
	}
	if stored.RevokedAt == nil && stored.AcceptedAt == nil && stored.ExpiresAt.After(sessionNow) {
		t.Fatal("unavailable case was still pending")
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
