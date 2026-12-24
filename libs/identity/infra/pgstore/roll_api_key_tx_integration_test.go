//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/hasher"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// API key roll and revoke integration tests (card 08.10e). They share the
// helpers and the database setup of repositories_integration_test.go.

const (
	// rollKeyRacers is how many transactions race for one key.
	rollKeyRacers = 8
	// rollKeyRaceRounds repeats the roll against revoke race.
	rollKeyRaceRounds = 6

	rollKeyEventsSQL = `SELECT count(*) FROM audit_events WHERE entity_id = $1`
	rollKeyKeysSQL   = `SELECT count(*) FROM api_keys WHERE merchant_id = $1`
)

// rollKeyFailingAudit appends the event and then fails, so the test can prove
// that the audit row and the key change roll back together.
type rollKeyFailingAudit struct{ *pgstore.AuditEventsRepo }

func (a rollKeyFailingAudit) Append(ctx context.Context, tx application.Tx, e domain.AuditEvent) (domain.AuditEvent, error) {
	if _, err := a.AuditEventsRepo.Append(ctx, tx, e); err != nil {
		return domain.AuditEvent{}, err
	}
	return domain.AuditEvent{}, errRollbackOnPurpose
}

func rollKeyIntegrationRoll(pool *pgxpool.Pool, audit application.AuditLog, now time.Time) *application.RollAPIKeyUseCase {
	_, keys := pgstore.New(pool).Repos()
	return application.NewRollAPIKeyUseCase(application.RollAPIKeyDeps{
		Keys: keys, Transactor: pgstore.NewAPIKeyLifecycleTransactor(pool), Audit: audit,
		Hasher: hasher.New(cheapArgon2Params()), Secrets: hasher.SecretGenerator{},
		IDs: application.UUIDGen{}, Clock: integrationFixedClock{now: now},
	})
}

func rollKeyIntegrationRevoke(pool *pgxpool.Pool, audit application.AuditLog, now time.Time) *application.RevokeAPIKeyUseCase {
	return application.NewRevokeAPIKeyUseCase(application.RevokeAPIKeyDeps{
		Transactor: pgstore.NewAPIKeyLifecycleTransactor(pool), Audit: audit,
		IDs: application.UUIDGen{}, Clock: integrationFixedClock{now: now},
	})
}

func rollKeyIntegrationInput(k domain.APIKey, overlap time.Duration) application.RollAPIKeyInput {
	return application.RollAPIKeyInput{MerchantID: k.MerchantID, KeyID: k.ID, Overlap: &overlap, Actor: rollKeyUnitActor()}
}

// rollKeySeed creates a merchant with one restricted key.
func rollKeySeed(ctx context.Context, t *testing.T, pool *pgxpool.Pool, now time.Time) domain.APIKey {
	t.Helper()
	k := domain.APIKey{
		ID: uuid.New(), MerchantID: createMerchant(ctx, t, pool).ID, Kind: domain.APIKeyRestricted,
		Name: domain.LegacyAPIKeyName, Prefix: uniqueAPIKeyPrefix(), Hash: fixtureKeyHash, Status: domain.APIKeyActive,
		Scopes: []string{fixtureRestrictedScope}, CreatedByActor: fixtureActor, CreatedAt: now,
	}
	_, keys := pgstore.New(pool).Repos()
	if err := keys.Create(ctx, k); err != nil {
		t.Fatalf("create key: %v", err)
	}
	return k
}

func rollKeyStored(ctx context.Context, t *testing.T, pool *pgxpool.Pool, merchantID, id uuid.UUID) domain.APIKey {
	t.Helper()
	_, keys := pgstore.New(pool).Repos()
	k, err := keys.GetByID(ctx, merchantID, id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	return k
}

func rollKeyRequireCounts(ctx context.Context, t *testing.T, pool *pgxpool.Pool, k domain.APIKey, wantKeys, wantEvents int) {
	t.Helper()
	if n := countRows(ctx, t, pool, rollKeyKeysSQL, k.MerchantID); n != wantKeys {
		t.Errorf("keys of the merchant = %d, want %d", n, wantKeys)
	}
	if n := countRows(ctx, t, pool, rollKeyEventsSQL, k.ID.String()); n != wantEvents {
		t.Errorf("audit events of the key = %d, want %d", n, wantEvents)
	}
}

func TestIntegration_RollAPIKey_CommitsKeysAndAudit(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	now := testNow()
	key := rollKeySeed(ctx, t, pool, now)

	out, err := rollKeyIntegrationRoll(pool, pgstore.NewAuditEventsRepo(pool), now).
		Execute(ctx, rollKeyIntegrationInput(key, time.Hour))
	if err != nil {
		t.Fatalf("roll: %v", err)
	}
	want := key
	expiresAt := now.Add(time.Hour)
	want.ExpiresAt = &expiresAt
	requireEqual(t, "predecessor", rollKeyStored(ctx, t, pool, key.MerchantID, key.ID), want)
	requireEqual(t, "successor", rollKeyStored(ctx, t, pool, key.MerchantID, out.Successor.ID), out.Successor)
	rollKeyRequireCounts(ctx, t, pool, key, 2, 1)
}

func TestIntegration_RollAndRevokeAPIKey_RollBackWithTheAudit(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	now := testNow()
	key := rollKeySeed(ctx, t, pool, now)
	audit := rollKeyFailingAudit{pgstore.NewAuditEventsRepo(pool)}

	_, err := rollKeyIntegrationRoll(pool, audit, now).Execute(ctx, rollKeyIntegrationInput(key, time.Hour))
	requireErrorIs(t, "roll", err, errRollbackOnPurpose)
	_, err = rollKeyIntegrationRevoke(pool, audit, now).Execute(ctx, rollKeyRevokeInput(key.MerchantID, key.ID))
	requireErrorIs(t, "revoke", err, errRollbackOnPurpose)

	requireEqual(t, "key after both rollbacks", rollKeyStored(ctx, t, pool, key.MerchantID, key.ID), key)
	rollKeyRequireCounts(ctx, t, pool, key, 1, 0)
}

func TestIntegration_RollAPIKey_OtherMerchantIsNotFound(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	now := testNow()
	key := rollKeySeed(ctx, t, pool, now)
	in := rollKeyIntegrationInput(key, time.Hour)
	in.MerchantID = createMerchant(ctx, t, pool).ID

	_, err := rollKeyIntegrationRoll(pool, pgstore.NewAuditEventsRepo(pool), now).Execute(ctx, in)
	requireErrorIs(t, "roll under another merchant", err, domain.ErrAPIKeyNotFound)
	requireEqual(t, "key", rollKeyStored(ctx, t, pool, key.MerchantID, key.ID), key)
	rollKeyRequireCounts(ctx, t, pool, key, 1, 0)
}

func TestIntegration_RevokeAPIKey_ConcurrentRevokesAppendOneEvent(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	now := testNow()
	key := rollKeySeed(ctx, t, pool, now)
	audit := pgstore.NewAuditEventsRepo(pool)

	results := make([]domain.APIKey, rollKeyRacers)
	var wg sync.WaitGroup
	for i := range rollKeyRacers {
		uc := rollKeyIntegrationRevoke(pool, audit, now.Add(time.Duration(i)*time.Second))
		wg.Go(func() {
			got, err := uc.Execute(ctx, rollKeyRevokeInput(key.MerchantID, key.ID))
			if err != nil {
				t.Errorf("revoke %d: %v", i, err)
			}
			results[i] = got
		})
	}
	wg.Wait()

	stored := rollKeyStored(ctx, t, pool, key.MerchantID, key.ID)
	if !stored.IsRevoked() {
		t.Fatalf("status = %s, want revoked", stored.Status)
	}
	for _, got := range results {
		requireEqual(t, "revoke result", got, stored)
	}
	rollKeyRequireCounts(ctx, t, pool, key, 1, 1)
}

func TestIntegration_RollAPIKey_ConcurrentRollsKeepTheEarliestExpiry(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	now := testNow()
	key := rollKeySeed(ctx, t, pool, now)
	uc := rollKeyIntegrationRoll(pool, pgstore.NewAuditEventsRepo(pool), now)

	var wg sync.WaitGroup
	for i := range rollKeyRacers {
		in := rollKeyIntegrationInput(key, time.Duration(i+1)*time.Hour)
		wg.Go(func() {
			if _, err := uc.Execute(ctx, in); err != nil {
				t.Errorf("roll %d: %v", i, err)
			}
		})
	}
	wg.Wait()

	stored := rollKeyStored(ctx, t, pool, key.MerchantID, key.ID)
	if want := now.Add(time.Hour); stored.ExpiresAt == nil || !stored.ExpiresAt.Equal(want) {
		t.Errorf("expires_at = %v, want the shortest overlap %v", stored.ExpiresAt, want)
	}
	rollKeyRequireCounts(ctx, t, pool, key, rollKeyRacers+1, rollKeyRacers)
}

// With overlap 0 the first roll expires the key at once, so a racer that acted
// on the row it read before waiting would create a second successor.
func TestIntegration_RollAPIKey_ConcurrentRollsWithoutOverlapHaveOneWinner(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	now := testNow()
	key := rollKeySeed(ctx, t, pool, now)
	uc := rollKeyIntegrationRoll(pool, pgstore.NewAuditEventsRepo(pool), now)

	errs := make([]error, rollKeyRacers)
	var wg sync.WaitGroup
	for i := range rollKeyRacers {
		wg.Go(func() {
			_, errs[i] = uc.Execute(ctx, rollKeyIntegrationInput(key, 0))
		})
	}
	wg.Wait()

	won := 0
	for _, err := range errs {
		if err == nil {
			won++
			continue
		}
		requireErrorIs(t, "losing roll", err, domain.ErrAPIKeyExpired)
	}
	if won != 1 {
		t.Errorf("successful rolls = %d, want 1", won)
	}
	rollKeyRequireCounts(ctx, t, pool, key, 2, 1)
}

// A roll and a revoke race: the revoke always wins the key, neither deadlocks
// on the key row or the audit chain, and a refused roll leaves no successor.
func TestIntegration_RollAPIKey_AgainstRevoke(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	audit := pgstore.NewAuditEventsRepo(pool)

	for range rollKeyRaceRounds {
		now := testNow()
		key := rollKeySeed(ctx, t, pool, now)
		var rollErr, revokeErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			_, rollErr = rollKeyIntegrationRoll(pool, audit, now).Execute(ctx, rollKeyIntegrationInput(key, time.Hour))
		})
		wg.Go(func() {
			_, revokeErr = rollKeyIntegrationRevoke(pool, audit, now).Execute(ctx, rollKeyRevokeInput(key.MerchantID, key.ID))
		})
		wg.Wait()

		if revokeErr != nil {
			t.Fatalf("revoke: %v", revokeErr)
		}
		if !rollKeyStored(ctx, t, pool, key.MerchantID, key.ID).IsRevoked() {
			t.Fatal("key is not revoked")
		}
		switch {
		case rollErr == nil:
			rollKeyRequireCounts(ctx, t, pool, key, 2, 2)
		case errors.Is(rollErr, domain.ErrAPIKeyRevoked):
			rollKeyRequireCounts(ctx, t, pool, key, 1, 1)
		default:
			t.Fatalf("roll: %v", rollErr)
		}
	}
}
