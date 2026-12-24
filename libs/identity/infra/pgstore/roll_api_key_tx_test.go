package pgstore_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/hasher"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// rollKeyNoRowsTag is the command tag of an UPDATE that matched nothing.
const rollKeyNoRowsTag = "UPDATE 0"

var rollKeyUnitNow = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// rollKeyStubPool hands out transactions on an apiKeyStubDB, which records
// their statements. It has no locks and no rollback of the stored rows: the
// integration tests cover those.
type rollKeyStubPool struct {
	db *apiKeyStubDB
	// updateTag, when set, is the answer to every UPDATE sent through Exec.
	updateTag  string
	commits    int
	rollbacks  int
	auditCalls int
}

func (p *rollKeyStubPool) Begin(context.Context) (pgx.Tx, error) {
	return &rollKeyStubTx{pool: p}, nil
}

// Append implements application.AuditLog. It records nothing in SQL, but fails
// unless it gets the open transaction after every key statement.
func (p *rollKeyStubPool) Append(_ context.Context, tx application.Tx, e domain.AuditEvent) (domain.AuditEvent, error) {
	open, ok := tx.(*rollKeyStubTx)
	if !ok || open.closed {
		return domain.AuditEvent{}, application.ErrAuditTxRequired
	}
	p.auditCalls++
	return e, nil
}

func (p *rollKeyStubPool) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, errors.New("unexpected ListByMerchant call")
}

type rollKeyStubTx struct {
	pgx.Tx
	pool   *rollKeyStubPool
	closed bool
}

func (tx *rollKeyStubTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := tx.pool.db.Exec(ctx, sql, args...)
	if tx.pool.updateTag != "" && strings.Contains(sql, "UPDATE api_keys") {
		return pgconn.NewCommandTag(tx.pool.updateTag), err
	}
	return tag, err
}

func (tx *rollKeyStubTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return tx.pool.db.QueryRow(ctx, sql, args...)
}

func (tx *rollKeyStubTx) Commit(context.Context) error {
	tx.closed = true
	tx.pool.commits++
	return nil
}

func (tx *rollKeyStubTx) Rollback(context.Context) error {
	if tx.closed {
		return pgx.ErrTxClosed
	}
	tx.closed = true
	tx.pool.rollbacks++
	return nil
}

func rollKeyUnitActor() actor.Actor { return actor.Actor{Type: actor.TypeSystem, ID: "irisctl"} }

func rollKeyRevokeInput(merchantID, id uuid.UUID) application.RevokeAPIKeyInput {
	return application.RevokeAPIKeyInput{MerchantID: merchantID, KeyID: id, Actor: rollKeyUnitActor()}
}

func rollKeyUnitRevoke(pool *rollKeyStubPool, clock application.Clock) *application.RevokeAPIKeyUseCase {
	return application.NewRevokeAPIKeyUseCase(application.RevokeAPIKeyDeps{
		Transactor: pgstore.NewAPIKeyLifecycleTransactor(pool), Audit: pool, IDs: application.UUIDGen{}, Clock: clock,
	})
}

func rollKeyUnitRoll(pool *rollKeyStubPool) *application.RollAPIKeyUseCase {
	_, keys := pgstore.New(pool.db).Repos()
	return application.NewRollAPIKeyUseCase(application.RollAPIKeyDeps{
		Keys: keys, Transactor: pgstore.NewAPIKeyLifecycleTransactor(pool), Audit: pool,
		Hasher: hasher.New(cheapArgon2Params()), Secrets: hasher.SecretGenerator{},
		IDs: application.UUIDGen{}, Clock: unitClock{now: rollKeyUnitNow},
	})
}

// rollKeyStoredKey seeds an active secret key and forgets the insert.
func rollKeyStoredKey(t *testing.T, db *apiKeyStubDB) domain.APIKey {
	t.Helper()
	k := domain.APIKey{
		ID: uuid.New(), MerchantID: uuid.New(), Kind: domain.APIKeySecret, Name: domain.LegacyAPIKeyName,
		Prefix: unitAPIKeyPrefixA, Hash: unitAPIKeyHashFixture, Status: domain.APIKeyActive,
		Scopes: []string{}, CreatedAt: rollKeyUnitNow.Add(-time.Hour),
	}
	_, keys := pgstore.New(db).Repos()
	if err := keys.Create(t.Context(), k); err != nil {
		t.Fatalf("Create: %v", err)
	}
	db.calls = nil
	return k
}

func TestAPIKeyLifecycleTx_RollStatements(t *testing.T) {
	t.Parallel()
	pool := &rollKeyStubPool{db: newAPIKeyStubDB()}
	key := rollKeyStoredKey(t, pool.db)

	out, err := rollKeyUnitRoll(pool).Execute(t.Context(), application.RollAPIKeyInput{
		MerchantID: key.MerchantID, KeyID: key.ID, Actor: rollKeyUnitActor(),
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	const byMerchant = "FROM api_keys WHERE merchant_id = $1 AND id = $2"
	want := []string{
		byMerchant,
		byMerchant + " FOR UPDATE",
		"UPDATE api_keys SET expires_at = $3 WHERE merchant_id = $1 AND id = $2 AND status = 'active' " +
			"AND (expires_at IS NULL OR expires_at >= $3)",
		"INSERT INTO api_keys",
	}
	if len(pool.db.calls) != len(want) {
		t.Fatalf("statements = %d, want %d", len(pool.db.calls), len(want))
	}
	for i, fragment := range want {
		if !strings.Contains(pool.db.calls[i].sql, fragment) {
			t.Errorf("statement %d = %q, want %q", i, pool.db.calls[i].sql, fragment)
		}
	}
	if strings.Contains(pool.db.calls[0].sql, "FOR UPDATE") {
		t.Error("the preflight read locks the row")
	}
	args := pool.db.calls[2].args
	if args[0] != key.MerchantID || args[1] != key.ID || args[2] != rollKeyUnitNow.Add(domain.DefaultRollOverlap) {
		t.Errorf("save expiry args = %v", args)
	}
	if pool.commits != 1 || pool.rollbacks != 0 || pool.auditCalls != 1 {
		t.Errorf("commits = %d, rollbacks = %d, audit = %d", pool.commits, pool.rollbacks, pool.auditCalls)
	}

	stored := pool.db.keys[out.Successor.ID]
	parsed, err := domain.ParseToken(out.Token)
	if err != nil || stored.hash == nil {
		t.Fatalf("successor hash stored = %t, token err = %v", stored.hash != nil, err)
	}
	if ok, err := hasher.New(cheapArgon2Params()).Verify(parsed.Secret, *stored.hash); err != nil || !ok {
		t.Fatalf("the new token does not verify against the stored hash: %v", err)
	}
}

func TestAPIKeyLifecycleTx_ExpiryNotSavedRollsBack(t *testing.T) {
	t.Parallel()
	pool := &rollKeyStubPool{db: newAPIKeyStubDB(), updateTag: rollKeyNoRowsTag}
	key := rollKeyStoredKey(t, pool.db)

	_, err := rollKeyUnitRoll(pool).Execute(t.Context(), application.RollAPIKeyInput{
		MerchantID: key.MerchantID, KeyID: key.ID, Actor: rollKeyUnitActor(),
	})
	if err == nil {
		t.Fatal("Execute err = nil, want the refused expiry")
	}
	if len(pool.db.keys) != 1 || pool.commits != 0 || pool.rollbacks != 1 || pool.auditCalls != 0 {
		t.Fatalf("keys = %d, commits = %d, rollbacks = %d, audit = %d",
			len(pool.db.keys), pool.commits, pool.rollbacks, pool.auditCalls)
	}
}

func TestAPIKeyLifecycleTx_LockFailureIsWrapped(t *testing.T) {
	t.Parallel()
	pool := &rollKeyStubPool{db: newAPIKeyStubDB()}
	key := rollKeyStoredKey(t, pool.db)
	pool.db.queryErr = context.DeadlineExceeded

	_, err := rollKeyUnitRevoke(pool, unitClock{now: rollKeyUnitNow}).Execute(t.Context(), rollKeyRevokeInput(key.MerchantID, key.ID))
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, domain.ErrAPIKeyNotFound) {
		t.Fatalf("err = %v, want the database error", err)
	}
	if pool.rollbacks != 1 || pool.commits != 0 {
		t.Fatalf("commits = %d, rollbacks = %d", pool.commits, pool.rollbacks)
	}
}
