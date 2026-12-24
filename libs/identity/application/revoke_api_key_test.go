package application_test

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

func TestRevokeAPIKey_AppendsOneEventInTheTransaction(t *testing.T) {
	t.Parallel()
	key := rollKeyFixture(domain.APIKeyRestricted)
	db := rollKeyNewDB(key)
	clock := &mutableClock{now: rollKeyNow}
	uc := rollKeyRevokeUseCase(db, clock)
	in := rollKeyRevokeInput(key.MerchantID, key.ID)

	revoked, err := uc.Execute(t.Context(), in)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !revoked.IsRevoked() || !revoked.RevokedAt.Equal(rollKeyNow) || !db.keys[key.ID].IsRevoked() {
		t.Fatalf("status = %s, revoked_at = %v", revoked.Status, revoked.RevokedAt)
	}
	want := []string{rollKeyStepBegin, rollKeyStepLock, rollKeyStepRevoke, rollKeyStepAudit, rollKeyStepCommit}
	if !slices.Equal(db.steps, want) {
		t.Fatalf("steps = %v, want %v", db.steps, want)
	}
	if len(db.events) != 1 {
		t.Fatalf("events = %d, want 1", len(db.events))
	}
	e := db.events[0]
	if e.Action != application.ActionAPIKeyRevoked || e.EntityType != "api_key" || e.EntityID != key.ID.String() ||
		e.MerchantID == nil || *e.MerchantID != key.MerchantID || e.Actor != rollKeyActor() || !e.OccurredAt.Equal(rollKeyNow) {
		t.Fatalf("event = %+v", e)
	}
	if len(e.Data) != 2 || e.Data["kind"] != string(key.Kind) || e.Data["prefix"] != key.Prefix {
		t.Fatalf("data = %v, want kind and prefix only", e.Data)
	}

	// Owner decision 13: a second revoke returns the key unchanged, no event.
	clock.now = rollKeyNow.Add(time.Hour)
	again, err := uc.Execute(t.Context(), in)
	if err != nil {
		t.Fatalf("second revoke: %v", err)
	}
	if !again.RevokedAt.Equal(rollKeyNow) || len(db.events) != 1 {
		t.Fatalf("second revoke: revoked_at = %v, events = %d", again.RevokedAt, len(db.events))
	}
}

func TestRevokeAPIKey_ConcurrentRevokesAppendOneEvent(t *testing.T) {
	t.Parallel()
	const revokes = 8
	key := rollKeyFixture(domain.APIKeySecret)
	db := rollKeyNewDB(key)

	var wg sync.WaitGroup
	for i := range revokes {
		clock := fixedClock{t: rollKeyNow.Add(time.Duration(i) * time.Second)}
		wg.Go(func() {
			got, err := rollKeyRevokeUseCase(db, clock).Execute(t.Context(), rollKeyRevokeInput(key.MerchantID, key.ID))
			if err != nil || !got.IsRevoked() {
				t.Errorf("revoke: status = %s, err = %v", got.Status, err)
			}
		})
	}
	wg.Wait()
	if len(db.events) != 1 {
		t.Fatalf("events = %d, want 1", len(db.events))
	}
	if got := db.keys[key.ID].RevokedAt; !got.Equal(db.events[0].OccurredAt) {
		t.Fatalf("revoked_at = %v, want the time of the event %v", got, db.events[0].OccurredAt)
	}
}

func TestRevokeAPIKey_ExpiredKeyIsRevoked(t *testing.T) {
	t.Parallel()
	key := rollKeyFixture(domain.APIKeySecret)
	expiredAt := rollKeyNow.Add(-time.Minute)
	key.ExpiresAt = &expiredAt
	db := rollKeyNewDB(key)

	got, err := rollKeyRevokeUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), rollKeyRevokeInput(key.MerchantID, key.ID))
	if err != nil || !got.IsRevoked() || len(db.events) != 1 {
		t.Fatalf("status = %s, events = %d, err = %v", got.Status, len(db.events), err)
	}
}

func TestRevokeAPIKey_RefusalsAndFailuresWriteNothing(t *testing.T) {
	t.Parallel()
	key := rollKeyFixture(domain.APIKeySecret)
	valid := rollKeyRevokeInput(key.MerchantID, key.ID)
	otherOwner := key
	otherOwner.MerchantID = uuid.New()
	none := func(*rollKeyDB) {}

	for name, tc := range map[string]struct {
		in      application.RevokeAPIKeyInput
		breakDB func(*rollKeyDB)
		want    error
	}{
		"unknown id":            {rollKeyRevokeInput(key.MerchantID, uuid.New()), none, domain.ErrAPIKeyNotFound},
		"another merchant":      {rollKeyRevokeInput(uuid.New(), key.ID), none, domain.ErrAPIKeyNotFound},
		"store ignores owner":   {valid, func(db *rollKeyDB) { db.lockReturns = &otherOwner }, domain.ErrAPIKeyNotFound},
		"no merchant":           {rollKeyRevokeInput(uuid.Nil, key.ID), none, domain.ErrValidation},
		"no key id":             {rollKeyRevokeInput(key.MerchantID, uuid.Nil), none, domain.ErrValidation},
		"no actor":              {application.RevokeAPIKeyInput{MerchantID: key.MerchantID, KeyID: key.ID}, none, actor.ErrUnknownType},
		"revoke statement down": {valid, func(db *rollKeyDB) { db.failRevoke = rollKeyBroken }, rollKeyBroken},
		"audit down":            {valid, func(db *rollKeyDB) { db.failAudit = rollKeyBroken }, rollKeyBroken},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := rollKeyNewDB(key)
			tc.breakDB(db)
			got, err := rollKeyRevokeUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), tc.in)
			if !errors.Is(err, tc.want) || got.ID != uuid.Nil {
				t.Fatalf("key id = %s, err = %v, want no key and %v", got.ID, err, tc.want)
			}
			rollKeyRequireUntouched(t, db, key)
		})
	}
}

// Revoking a rolled key ends its overlap and leaves the successor alone.
func TestRevokeAPIKey_KeepsTheSuccessorOfARolledKey(t *testing.T) {
	t.Parallel()
	old := rollKeyFixture(domain.APIKeySecret)
	db := rollKeyNewDB(old)
	clock := fixedClock{t: rollKeyNow}

	out, err := rollKeyUseCase(db, clock).Execute(t.Context(), rollKeyInput(old, nil))
	if err != nil {
		t.Fatalf("roll: %v", err)
	}
	if _, err := rollKeyRevokeUseCase(db, clock).Execute(t.Context(), rollKeyRevokeInput(old.MerchantID, old.ID)); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if db.keys[old.ID].IsUsable(rollKeyNow) || !db.keys[out.Successor.ID].IsUsable(rollKeyNow) {
		t.Fatal("want the predecessor revoked and the successor usable")
	}
}
