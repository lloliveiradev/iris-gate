//go:build integration

package pgstore_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Audit log integration tests (phase 08 plan tests AUD1 and AUD2). On the
// iris_app database the chain spans every audit row ever written there, so
// the chain checks load and verify the whole table, not only this test's rows.

const (
	// concurrentAppends is how many transactions race for the chain lock.
	concurrentAppends  = 16
	fixtureAuditEntity = "api_key"
	fixtureAuditAction = "api_key.created"
	fixtureAuditOther  = "member.role_changed"
	fixtureAuditStaff  = "staff.granted"
	fixtureSystemActor = "irisctl"
)

func merchantAuditEvent(t *testing.T, merchantID uuid.UUID, action string, data map[string]any) domain.AuditEvent {
	t.Helper()
	by := actor.Actor{Type: actor.TypeUser, ID: uuid.NewString(), RequestID: "req-" + uuid.NewString()}
	e, err := domain.NewAuditEvent(uuid.New(), &merchantID, action, fixtureAuditEntity, uuid.NewString(), by, data, testNow())
	if err != nil {
		t.Fatalf("NewAuditEvent err = %v", err)
	}
	return e
}

func platformAuditEvent(t *testing.T) domain.AuditEvent {
	t.Helper()
	by := actor.Actor{Type: actor.TypeSystem, ID: fixtureSystemActor}
	e, err := domain.NewAuditEvent(uuid.New(), nil, fixtureAuditStaff, "platform_staff", uuid.NewString(), by, nil, testNow())
	if err != nil {
		t.Fatalf("NewAuditEvent err = %v", err)
	}
	return e
}

// appendCommitted appends event in its own READ COMMITTED transaction and commits.
func appendCommitted(ctx context.Context, pool *pgxpool.Pool, repo *pgstore.AuditEventsRepo, event domain.AuditEvent) (domain.AuditEvent, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return domain.AuditEvent{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stored, err := repo.Append(ctx, tx, event)
	if err != nil {
		return domain.AuditEvent{}, err
	}
	return stored, tx.Commit(ctx)
}

func mustAppend(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repo *pgstore.AuditEventsRepo, event domain.AuditEvent) domain.AuditEvent {
	t.Helper()
	stored, err := appendCommitted(ctx, pool, repo, event)
	if err != nil {
		t.Fatalf("append %s: %v", event.Action, err)
	}
	return stored
}

// loadAuditChain reads every audit row and orders it by walking the
// prev_hash -> hash links from the genesis hash. It fails on a fork (two rows
// with one prev_hash) and on rows the walk does not reach.
func loadAuditChain(ctx context.Context, t *testing.T, pool *pgxpool.Pool) []domain.AuditEvent {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT id, merchant_id, action, entity_type, entity_id, actor_type, actor_id,
		request_id, data, prev_hash, hash, occurred_at FROM audit_events`)
	if err != nil {
		t.Fatalf("query audit events: %v", err)
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.AuditEvent, error) {
		var e domain.AuditEvent
		var actorType string
		var data []byte
		if err := row.Scan(&e.ID, &e.MerchantID, &e.Action, &e.EntityType, &e.EntityID, &actorType,
			&e.Actor.ID, &e.Actor.RequestID, &data, &e.PrevHash, &e.Hash, &e.OccurredAt); err != nil {
			return domain.AuditEvent{}, err
		}
		e.Actor.Type = actor.Type(actorType)
		decoded, err := domain.DecodeAuditData(data)
		e.Data = decoded
		return e, err
	})
	if err != nil {
		t.Fatalf("scan audit events: %v", err)
	}

	byPrev := make(map[string]domain.AuditEvent, len(all))
	for _, e := range all {
		key := hex.EncodeToString(e.PrevHash)
		if other, forked := byPrev[key]; forked {
			t.Fatalf("chain forks: %s and %s share prev_hash %s", other.ID, e.ID, key)
		}
		byPrev[key] = e
	}
	chain := make([]domain.AuditEvent, 0, len(all))
	next := domain.GenesisAuditHash()
	for {
		e, ok := byPrev[hex.EncodeToString(next)]
		if !ok {
			break
		}
		chain = append(chain, e)
		next = e.Hash
	}
	if len(chain) != len(all) {
		t.Fatalf("chain from genesis reaches %d of %d audit rows", len(chain), len(all))
	}
	return chain
}

func chainIDs(chain []domain.AuditEvent) []uuid.UUID {
	ids := make([]uuid.UUID, len(chain))
	for i, e := range chain {
		ids[i] = e.ID
	}
	return ids
}

// AUD2: concurrent transactions, merchant and platform events mixed, lay down
// one linear chain; a rolled-back append leaves no row and no gap.
func TestIntegration_AuditEvents_ConcurrentAppendsFormOneChain(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewAuditEventsRepo(pool)
	merchantID := createMerchant(ctx, t, pool).ID

	events := make([]domain.AuditEvent, concurrentAppends)
	for i := range events {
		events[i] = merchantAuditEvent(t, merchantID, fixtureAuditAction, map[string]any{"seq": i})
		if i%3 == 0 {
			events[i] = platformAuditEvent(t)
		}
	}
	rolledBack := merchantAuditEvent(t, merchantID, fixtureAuditOther, nil)

	var wg sync.WaitGroup
	errs := make(chan error, concurrentAppends+1)
	for _, e := range events {
		wg.Go(func() {
			if _, err := appendCommitted(ctx, pool, repo, e); err != nil {
				errs <- err
			}
		})
	}
	wg.Go(func() {
		tx, err := pool.Begin(ctx)
		if err != nil {
			errs <- err
			return
		}
		if _, err := repo.Append(ctx, tx, rolledBack); err != nil {
			errs <- err
		}
		if err := tx.Rollback(ctx); err != nil {
			errs <- err
		}
	})
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("append: %v", err)
	}

	chain := loadAuditChain(ctx, t, pool)
	if err := domain.VerifyAuditChain(chain); err != nil {
		t.Fatalf("VerifyAuditChain: %v", err)
	}
	ids := chainIDs(chain)
	for _, e := range events {
		if !slices.Contains(ids, e.ID) {
			t.Errorf("committed event %s is not in the chain", e.ID)
		}
	}
	if slices.Contains(ids, rolledBack.ID) {
		t.Errorf("rolled-back event %s is in the chain", rolledBack.ID)
	}
}

// Two appends in one transaction link to each other, and the stored rows
// verify with data Postgres normalized (numbers, nesting, escaping).
func TestIntegration_AuditEvents_AppendTwiceInOneTx(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewAuditEventsRepo(pool)
	merchantID := createMerchant(ctx, t, pool).ID

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	first, err := repo.Append(ctx, tx, merchantAuditEvent(t, merchantID, fixtureAuditAction, map[string]any{
		"ratio":  1.5,
		"large":  1e21,
		"tiny":   1e-7,
		"note":   "<a&b> \"quoted\" ünïcode",
		"scopes": []any{"payments.read"},
		"nested": map[string]any{"b": 2, "a": 1},
	}))
	if err != nil {
		t.Fatalf("first append: %v", err)
	}
	second, err := repo.Append(ctx, tx, platformAuditEvent(t))
	if err != nil {
		t.Fatalf("second append: %v", err)
	}
	if !slices.Equal(second.PrevHash, first.Hash) {
		t.Errorf("second prev_hash = %x, want first hash %x", second.PrevHash, first.Hash)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	listed, err := repo.ListByMerchant(ctx, merchantID, application.AuditListFilter{})
	if err != nil {
		t.Fatalf("ListByMerchant: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != first.ID {
		t.Fatalf("listed %v, want only %s", chainIDs(listed), first.ID)
	}
	sum, err := listed[0].ComputeHash()
	if err != nil {
		t.Fatalf("ComputeHash: %v", err)
	}
	if !slices.Equal(sum, listed[0].Hash) {
		t.Errorf("stored row hash %x, recomputed %x", listed[0].Hash, sum)
	}
	if err := domain.VerifyAuditChain(loadAuditChain(ctx, t, pool)); err != nil {
		t.Fatalf("VerifyAuditChain: %v", err)
	}
}

func TestIntegration_AuditEvents_AppendRejectsSnapshotIsolation(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewAuditEventsRepo(pool)

	for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
		if err != nil {
			t.Fatalf("begin %s: %v", level, err)
		}
		_, err = repo.Append(ctx, tx, platformAuditEvent(t))
		_ = tx.Rollback(ctx)
		if !errors.Is(err, application.ErrAuditIsolation) {
			t.Errorf("%s: err = %v, want ErrAuditIsolation", level, err)
		}
	}
}

func TestIntegration_AuditEvents_AppendRejectsSensitiveData(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewAuditEventsRepo(pool)
	merchantID := createMerchant(ctx, t, pool).ID

	event := merchantAuditEvent(t, merchantID, fixtureAuditAction, map[string]any{
		"key": map[string]any{"secret": fixturePasswordHash},
	})
	_, err := appendCommitted(ctx, pool, repo, event)
	requireErrorIs(t, "append", err, domain.ErrAuditDataSensitiveKey)

	listed, err := repo.ListByMerchant(ctx, merchantID, application.AuditListFilter{})
	if err != nil {
		t.Fatalf("ListByMerchant: %v", err)
	}
	if len(listed) != 0 {
		t.Errorf("rejected event was stored: %v", chainIDs(listed))
	}
}

// ListByMerchant returns only the merchant's events, newest first, and never
// a platform event or another merchant's.
func TestIntegration_AuditEvents_ListByMerchantIsScoped(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewAuditEventsRepo(pool)
	merchantA := createMerchant(ctx, t, pool).ID
	merchantB := createMerchant(ctx, t, pool).ID

	older := mustAppend(ctx, t, pool, repo, merchantAuditEvent(t, merchantA, fixtureAuditAction, nil))
	newerEvent := merchantAuditEvent(t, merchantA, fixtureAuditOther, nil)
	newerEvent.OccurredAt = older.OccurredAt.Add(time.Microsecond)
	newer := mustAppend(ctx, t, pool, repo, newerEvent)
	mustAppend(ctx, t, pool, repo, merchantAuditEvent(t, merchantB, fixtureAuditAction, nil))
	mustAppend(ctx, t, pool, repo, platformAuditEvent(t))

	tests := []struct {
		name   string
		filter application.AuditListFilter
		want   []uuid.UUID
	}{
		{"all", application.AuditListFilter{}, []uuid.UUID{newer.ID, older.ID}},
		{"by action", application.AuditListFilter{Action: fixtureAuditAction}, []uuid.UUID{older.ID}},
		{"platform action", application.AuditListFilter{Action: fixtureAuditStaff}, []uuid.UUID{}},
		{"limit", application.AuditListFilter{Limit: 1}, []uuid.UUID{newer.ID}},
		{"after cursor", application.AuditListFilter{After: &application.AuditCursor{OccurredAt: newer.OccurredAt, ID: newer.ID}}, []uuid.UUID{older.ID}},
		{"after oldest cursor", application.AuditListFilter{After: &application.AuditCursor{OccurredAt: older.OccurredAt, ID: older.ID}}, []uuid.UUID{}},
		{"peek next", application.AuditListFilter{Limit: 1, PeekNext: true}, []uuid.UUID{newer.ID, older.ID}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			listed, err := repo.ListByMerchant(ctx, merchantA, tt.filter)
			if err != nil {
				t.Fatalf("ListByMerchant: %v", err)
			}
			if got := chainIDs(listed); !slices.Equal(got, tt.want) {
				t.Fatalf("ids = %v, want %v", got, tt.want)
			}
			for _, e := range listed {
				if e.MerchantID == nil || *e.MerchantID != merchantA {
					t.Errorf("event %s belongs to merchant %v", e.ID, e.MerchantID)
				}
			}
			if len(listed) > 0 && listed[0].ID == newer.ID {
				requireEqual(t, "listed newest event", listed[0], newer)
			}
		})
	}

	// Two rows with the same occurred_at are ordered by id DESC, and a cursor
	// on the first one returns only the second: the (occurred_at, id) <
	// tie-breaker. Postgres compares uuid bytewise, like bytes.Compare.
	t.Run("same occurred_at tie-breaker", func(t *testing.T) {
		merchantC := createMerchant(ctx, t, pool).ID
		first := mustAppend(ctx, t, pool, repo, merchantAuditEvent(t, merchantC, fixtureAuditAction, nil))
		tiedEvent := merchantAuditEvent(t, merchantC, fixtureAuditAction, nil)
		tiedEvent.OccurredAt = first.OccurredAt
		tied := mustAppend(ctx, t, pool, repo, tiedEvent)
		high, low := first, tied
		if bytes.Compare(high.ID[:], low.ID[:]) < 0 {
			high, low = low, high
		}

		listed, err := repo.ListByMerchant(ctx, merchantC, application.AuditListFilter{})
		if err != nil {
			t.Fatalf("ListByMerchant: %v", err)
		}
		if got, want := chainIDs(listed), []uuid.UUID{high.ID, low.ID}; !slices.Equal(got, want) {
			t.Fatalf("ids = %v, want %v", got, want)
		}
		after, err := repo.ListByMerchant(ctx, merchantC, application.AuditListFilter{
			After: &application.AuditCursor{OccurredAt: high.OccurredAt, ID: high.ID},
		})
		if err != nil {
			t.Fatalf("ListByMerchant after cursor: %v", err)
		}
		if got, want := chainIDs(after), []uuid.UUID{low.ID}; !slices.Equal(got, want) {
			t.Fatalf("ids after cursor = %v, want %v", got, want)
		}
	})
}
