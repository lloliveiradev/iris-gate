package application_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

func rollKeyInput(k domain.APIKey, overlap *time.Duration) application.RollAPIKeyInput {
	return application.RollAPIKeyInput{MerchantID: k.MerchantID, KeyID: k.ID, Overlap: overlap, Actor: rollKeyActor()}
}

func TestRollAPIKey_ReplacesTheKeyOfEveryKind(t *testing.T) {
	t.Parallel()

	tokens := map[domain.APIKeyKind]string{
		domain.APIKeySecret:      domain.FormatToken(rollKeyNewPrefix, rollKeyNewSecret),
		domain.APIKeyRestricted:  "irr_" + rollKeyNewPrefix + "." + rollKeyNewSecret,
		domain.APIKeyPublishable: "ipk_" + rollKeyNewPrefix,
	}
	for kind, wantToken := range tokens {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			old := rollKeyFixture(kind)
			db := rollKeyNewDB(old)

			out, err := rollKeyUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), rollKeyInput(old, nil))
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if out.Token != wantToken {
				t.Fatal("token does not have the format of the key's kind")
			}
			parsed, err := domain.ParseToken(out.Token)
			if err != nil || parsed.Kind != kind || parsed.Prefix != out.Successor.Prefix {
				t.Fatalf("token kind = %q, err = %v", parsed.Kind, err)
			}

			next := db.keys[out.Successor.ID]
			if next.MerchantID != old.MerchantID || next.Kind != kind || next.Name != old.Name ||
				!slices.Equal(next.Scopes, old.Scopes) || !next.IsUsable(rollKeyNow) || next.ExpiresAt != nil {
				t.Fatalf("successor %s does not copy the predecessor", next.ID)
			}
			if next.CreatedByActor != "user:"+rollKeyActorID {
				t.Fatalf("created_by_actor = %q", next.CreatedByActor)
			}
			if (next.Hash == "") != (kind == domain.APIKeyPublishable) || next.Hash == rollKeyNewSecret {
				t.Fatal("successor hash does not fit its kind")
			}

			stored := db.keys[old.ID]
			if want := rollKeyNow.Add(domain.DefaultRollOverlap); stored.ExpiresAt == nil || !stored.ExpiresAt.Equal(want) {
				t.Fatalf("predecessor expires_at = %v, want %v", stored.ExpiresAt, want)
			}
			if stored.Status != domain.APIKeyActive || !out.Predecessor.ExpiresAt.Equal(*stored.ExpiresAt) {
				t.Fatalf("predecessor status = %s, output expiry = %v", stored.Status, out.Predecessor.ExpiresAt)
			}
		})
	}
}

// The secret is hashed before the transaction opens, and the locks are taken
// in the documented order: the key row first, the audit chain last.
func TestRollAPIKey_HashesBeforeTheTransactionAndAuditsLast(t *testing.T) {
	t.Parallel()
	old := rollKeyFixture(domain.APIKeySecret)
	db := rollKeyNewDB(old)

	if _, err := rollKeyUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), rollKeyInput(old, nil)); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	want := []string{
		rollKeyStepRead, rollKeyStepHash, rollKeyStepBegin, rollKeyStepLock,
		rollKeyStepExpiry, rollKeyStepCreate, rollKeyStepAudit, rollKeyStepCommit,
	}
	if !slices.Equal(db.steps, want) {
		t.Fatalf("steps = %v, want %v", db.steps, want)
	}
}

func TestRollAPIKey_PublishableKeyIsNeverHashed(t *testing.T) {
	t.Parallel()
	old := rollKeyFixture(domain.APIKeyPublishable)
	db := rollKeyNewDB(old)

	if _, err := rollKeyUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), rollKeyInput(old, nil)); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if slices.Contains(db.steps, rollKeyStepHash) {
		t.Fatalf("steps = %v, want no hash", db.steps)
	}
}

func TestRollAPIKey_AuditEvent(t *testing.T) {
	t.Parallel()
	old := rollKeyFixture(domain.APIKeySecret)
	db := rollKeyNewDB(old)
	overlap := 2 * time.Hour

	out, err := rollKeyUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), rollKeyInput(old, &overlap))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(db.events) != 1 {
		t.Fatalf("events = %d, want 1", len(db.events))
	}
	e := db.events[0]
	if e.Action != application.ActionAPIKeyRolled || e.EntityType != "api_key" || e.EntityID != old.ID.String() ||
		e.MerchantID == nil || *e.MerchantID != old.MerchantID || e.Actor != rollKeyActor() || !e.OccurredAt.Equal(rollKeyNow) {
		t.Fatalf("event = %+v", e)
	}
	want := map[string]string{
		"kind":             "secret",
		"prefix":           rollKeyOldPrefix,
		"successor_id":     out.Successor.ID.String(),
		"successor_prefix": rollKeyNewPrefix,
		"overlap_seconds":  "7200",
		"expires_at":       "2026-12-24T14:00:00Z",
	}
	if len(e.Data) != len(want) {
		t.Fatalf("data has %d keys, want %d", len(e.Data), len(want))
	}
	for key, value := range want {
		if got := fmt.Sprint(e.Data[key]); got != value {
			t.Errorf("data[%s] = %s, want %s", key, got, value)
		}
	}
	raw, err := domain.CanonicalAuditData(e.Data)
	if err != nil {
		t.Fatalf("CanonicalAuditData: %v", err)
	}
	for _, private := range []string{rollKeyNewSecret, out.Token, out.Successor.Hash, rollKeyOldHash} {
		if strings.Contains(string(raw), private) {
			t.Error("audit data contains a token, secret or hash")
		}
	}
}

func TestRollAPIKey_OverlapBounds(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		overlap time.Duration
		wantErr error
	}{
		"zero":           {overlap: 0},
		"maximum":        {overlap: domain.MaxRollOverlap},
		"negative":       {overlap: -time.Second, wantErr: domain.ErrRollOverlapOutOfRange},
		"over the limit": {overlap: domain.MaxRollOverlap + time.Second, wantErr: domain.ErrRollOverlapOutOfRange},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			old := rollKeyFixture(domain.APIKeySecret)
			db := rollKeyNewDB(old)
			_, err := rollKeyUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), rollKeyInput(old, &tc.overlap))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || len(db.steps) != 0 {
					t.Fatalf("err = %v, steps = %v; want %v before any read", err, db.steps, tc.wantErr)
				}
				rollKeyRequireUntouched(t, db, old)
				return
			}
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if got := db.keys[old.ID].ExpiresAt; got == nil || !got.Equal(rollKeyNow.Add(tc.overlap)) {
				t.Fatalf("expires_at = %v, want now + %s", got, tc.overlap)
			}
		})
	}
}

func TestRollAPIKey_KeepsAnEarlierExpiry(t *testing.T) {
	t.Parallel()
	old := rollKeyFixture(domain.APIKeySecret)
	earlier := rollKeyNow.Add(time.Minute)
	old.ExpiresAt = &earlier
	db := rollKeyNewDB(old)

	out, err := rollKeyUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), rollKeyInput(old, nil))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := db.keys[old.ID].ExpiresAt; !got.Equal(earlier) || !out.Predecessor.ExpiresAt.Equal(earlier) {
		t.Fatalf("expires_at = %v, want the earlier %v", got, earlier)
	}
}

func TestRollAPIKey_RefusalsWriteNothing(t *testing.T) {
	t.Parallel()

	revoked, _ := rollKeyFixture(domain.APIKeySecret).Revoke(rollKeyNow.Add(-time.Minute))
	expired := rollKeyFixture(domain.APIKeySecret)
	expired.ExpiresAt = &rollKeyNow
	active := rollKeyFixture(domain.APIKeySecret)

	unknownID, otherMerchant := rollKeyInput(active, nil), rollKeyInput(active, nil)
	unknownID.KeyID = uuid.New()
	otherMerchant.MerchantID = uuid.New()
	noMerchant, noKey, noActor := rollKeyInput(active, nil), rollKeyInput(active, nil), rollKeyInput(active, nil)
	noMerchant.MerchantID = uuid.Nil
	noKey.KeyID = uuid.Nil
	noActor.Actor = actor.Actor{}

	for name, tc := range map[string]struct {
		key  domain.APIKey
		in   application.RollAPIKeyInput
		want error
	}{
		"revoked":                {revoked, rollKeyInput(revoked, nil), domain.ErrAPIKeyRevoked},
		"expired":                {expired, rollKeyInput(expired, nil), domain.ErrAPIKeyExpired},
		"unknown id":             {active, unknownID, domain.ErrAPIKeyNotFound},
		"another merchant's key": {active, otherMerchant, domain.ErrAPIKeyNotFound},
		"no merchant":            {active, noMerchant, domain.ErrValidation},
		"no key id":              {active, noKey, domain.ErrValidation},
		"no actor":               {active, noActor, domain.ErrValidation},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := rollKeyNewDB(tc.key)
			out, err := rollKeyUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), tc.in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if out.Token != "" {
				t.Fatal("a refused roll returned a token")
			}
			rollKeyRequireUntouched(t, db, tc.key)
		})
	}
}

func TestRollAPIKey_FailuresRollBackEverything(t *testing.T) {
	t.Parallel()

	for name, breakDB := range map[string]func(*rollKeyDB){
		"save expiry": func(db *rollKeyDB) { db.failExpiry = rollKeyBroken },
		"create":      func(db *rollKeyDB) { db.failCreate = rollKeyBroken },
		"audit":       func(db *rollKeyDB) { db.failAudit = rollKeyBroken },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			old := rollKeyFixture(domain.APIKeySecret)
			db := rollKeyNewDB(old)
			breakDB(db)
			out, err := rollKeyUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), rollKeyInput(old, nil))
			if !errors.Is(err, rollKeyBroken) {
				t.Fatalf("err = %v, want the store error", err)
			}
			if out.Token != "" {
				t.Fatal("a failed roll returned a token")
			}
			rollKeyRequireUntouched(t, db, old)
		})
	}
}

func TestRollAPIKey_HashFailureOpensNoTransaction(t *testing.T) {
	t.Parallel()
	old := rollKeyFixture(domain.APIKeySecret)
	db := rollKeyNewDB(old)
	uc := application.NewRollAPIKeyUseCase(application.RollAPIKeyDeps{
		Keys: db, Transactor: db, Audit: db, Hasher: rollKeyHasher{db: db, err: rollKeyBroken},
		Secrets: &seqSecrets{}, IDs: application.UUIDGen{}, Clock: fixedClock{t: rollKeyNow},
	})

	_, err := uc.Execute(t.Context(), rollKeyInput(old, nil))
	if !errors.Is(err, rollKeyBroken) || strings.Contains(err.Error(), rollKeyNewSecret) {
		t.Fatalf("err = %v, want the hasher error without the secret", err)
	}
	if slices.Contains(db.steps, rollKeyStepBegin) {
		t.Fatalf("steps = %v, want no transaction", db.steps)
	}
}

// The preflight read decides nothing: what the locked row says wins.
func TestRollAPIKey_RechecksUnderTheLock(t *testing.T) {
	t.Parallel()

	old := rollKeyFixture(domain.APIKeySecret)
	otherKind, otherOwner := old, old
	otherKind.Kind = domain.APIKeyRestricted
	otherOwner.MerchantID = uuid.New()

	for name, tc := range map[string]struct {
		locked domain.APIKey
		want   error
	}{
		"kind differs":  {otherKind, application.ErrAPIKeyKindChanged},
		"owner differs": {otherOwner, domain.ErrAPIKeyNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := rollKeyNewDB(old)
			db.lockReturns = &tc.locked
			if _, err := rollKeyUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), rollKeyInput(old, nil)); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			rollKeyRequireUntouched(t, db, old)
		})
	}

	t.Run("revoked while waiting", func(t *testing.T) {
		t.Parallel()
		db := rollKeyNewDB(old)
		clock := fixedClock{t: rollKeyNow}
		db.beforeLock = func() {
			if _, err := rollKeyRevokeUseCase(db, clock).Execute(t.Context(), rollKeyRevokeInput(old.MerchantID, old.ID)); err != nil {
				t.Errorf("revoke: %v", err)
			}
		}
		_, err := rollKeyUseCase(db, clock).Execute(t.Context(), rollKeyInput(old, nil))
		if !errors.Is(err, domain.ErrAPIKeyRevoked) {
			t.Fatalf("err = %v, want ErrAPIKeyRevoked", err)
		}
		if len(db.keys) != 1 || len(db.events) != 1 {
			t.Fatalf("keys = %d, events = %d; want only the revoke", len(db.keys), len(db.events))
		}
	})
}

// A roll that waited for an overlap 0 roll must not judge the expiry with a
// time taken before the wait: that would roll a key that has expired.
func TestRollAPIKey_ReadsTheClockUnderTheLock(t *testing.T) {
	t.Parallel()
	old := rollKeyFixture(domain.APIKeySecret)
	db := rollKeyNewDB(old)
	clock := &mutableClock{now: rollKeyNow}
	db.beforeLock = func() {
		clock.now = rollKeyNow.Add(time.Second)
		none := time.Duration(0)
		if _, err := rollKeyUseCase(db, clock).Execute(t.Context(), rollKeyInput(old, &none)); err != nil {
			t.Errorf("first roll: %v", err)
		}
	}

	_, err := rollKeyUseCase(db, clock).Execute(t.Context(), rollKeyInput(old, nil))
	if !errors.Is(err, domain.ErrAPIKeyExpired) {
		t.Fatalf("err = %v, want ErrAPIKeyExpired", err)
	}
	if len(db.keys) != 2 || len(db.events) != 1 {
		t.Fatalf("keys = %d, events = %d; want only the first roll", len(db.keys), len(db.events))
	}
}

func TestRollAPIKey_ConcurrentRollsNeverLengthenThePredecessor(t *testing.T) {
	t.Parallel()
	const rolls = 8
	old := rollKeyFixture(domain.APIKeySecret)
	db := rollKeyNewDB(old)

	var wg sync.WaitGroup
	for i := range rolls {
		overlap := time.Duration(i+1) * time.Hour
		wg.Go(func() {
			if _, err := rollKeyUseCase(db, fixedClock{t: rollKeyNow}).Execute(t.Context(), rollKeyInput(old, &overlap)); err != nil {
				t.Errorf("roll with overlap %s: %v", overlap, err)
			}
		})
	}
	wg.Wait()

	if got, want := db.keys[old.ID].ExpiresAt, rollKeyNow.Add(time.Hour); got == nil || !got.Equal(want) {
		t.Fatalf("expires_at = %v, want the shortest overlap %v", got, want)
	}
	if len(db.keys) != rolls+1 || len(db.events) != rolls {
		t.Fatalf("keys = %d, events = %d; want one successor and one event per roll", len(db.keys), len(db.events))
	}
}

func TestRollAPIKeyOutput_RedactsTheToken(t *testing.T) {
	t.Parallel()
	old := rollKeyFixture(domain.APIKeySecret)
	out, err := rollKeyUseCase(rollKeyNewDB(old), fixedClock{t: rollKeyNow}).Execute(t.Context(), rollKeyInput(old, nil))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("rolled", "roll", out)

	for name, text := range map[string]string{
		"String":     out.String(),
		"GoString":   out.GoString(),
		"%v":         fmt.Sprintf("%v", out),
		"%+v":        fmt.Sprintf("%+v", out),
		"%#v":        fmt.Sprintf("%#v", out),
		"pointer %v": fmt.Sprintf("%v", &out),
		"slog":       logged.String(),
	} {
		if !strings.Contains(text, out.Successor.ID.String()) {
			t.Errorf("%s does not name the successor", name)
		}
		for _, private := range []string{rollKeyNewSecret, out.Token, out.Successor.Hash, rollKeyOldHash} {
			if strings.Contains(text, private) {
				t.Errorf("%s contains a token, secret or hash", name)
			}
		}
	}
}
