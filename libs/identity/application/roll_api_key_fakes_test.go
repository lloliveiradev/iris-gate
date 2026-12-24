package application_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Fake values shared by the roll and revoke tests. None is a real credential.
const (
	rollKeyOldPrefix = "rollkeyoldprefix"
	rollKeyOldHash   = "fixture-predecessor-phc"
	rollKeyName      = "Checkout backend"
	rollKeyActorID   = "roll-key-user"
	rollKeyRequestID = "req-roll-key"
	// rollKeyNewPrefix and rollKeyNewSecret are the first output of seqSecrets.
	rollKeyNewPrefix = "prefix1"
	rollKeyNewSecret = "secret1"
)

// Steps a rollKeyDB records, in the order they happen.
const (
	rollKeyStepRead   = "read"
	rollKeyStepHash   = "hash"
	rollKeyStepBegin  = "begin"
	rollKeyStepLock   = "lock"
	rollKeyStepExpiry = "save expiry"
	rollKeyStepCreate = "create"
	rollKeyStepRevoke = "revoke"
	rollKeyStepAudit  = "audit"
	rollKeyStepCommit = "commit"
)

var rollKeyNow = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// rollKeyError is an error constant.
type rollKeyError string

func (e rollKeyError) Error() string { return string(e) }

// rollKeyBroken is what a collaborator told to fail answers.
const rollKeyBroken rollKeyError = "roll key store unavailable"

func rollKeyActor() actor.Actor {
	return actor.Actor{Type: actor.TypeUser, ID: rollKeyActorID, RequestID: rollKeyRequestID}
}

// rollKeyDB is an in-memory api_keys and audit_events. A transaction works on
// a copy that replaces the committed state only when it commits, and holds
// rowLock throughout, as SELECT ... FOR UPDATE on one key does.
type rollKeyDB struct {
	rowLock sync.Mutex

	mu     sync.Mutex
	keys   map[uuid.UUID]domain.APIKey
	events []domain.AuditEvent
	steps  []string

	// beforeLock runs once, after a transaction begins and before it gets the
	// row lock: the place where a concurrent transaction can commit.
	beforeLock func()
	// lockReturns replaces the row LockByID answers, as a broken adapter would.
	lockReturns *domain.APIKey

	failExpiry error
	failCreate error
	failRevoke error
	failAudit  error
}

func rollKeyNewDB(keys ...domain.APIKey) *rollKeyDB {
	db := &rollKeyDB{keys: map[uuid.UUID]domain.APIKey{}}
	for _, k := range keys {
		db.keys[k.ID] = k
	}
	return db
}

func (db *rollKeyDB) step(name string) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.steps = append(db.steps, name)
}

func (db *rollKeyDB) GetByID(_ context.Context, merchantID, id uuid.UUID) (domain.APIKey, error) {
	db.step(rollKeyStepRead)
	db.mu.Lock()
	defer db.mu.Unlock()
	return rollKeyFind(db.keys, merchantID, id)
}

func rollKeyFind(keys map[uuid.UUID]domain.APIKey, merchantID, id uuid.UUID) (domain.APIKey, error) {
	k, ok := keys[id]
	if !ok || k.MerchantID != merchantID {
		return domain.APIKey{}, domain.ErrAPIKeyNotFound
	}
	return k, nil
}

func (db *rollKeyDB) InAPIKeyLifecycleTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.APIKeyLifecycleTx) error,
) error {
	db.step(rollKeyStepBegin)
	if hook := db.beforeLock; hook != nil {
		db.beforeLock = nil
		hook()
	}
	db.rowLock.Lock()
	defer db.rowLock.Unlock()

	db.mu.Lock()
	tx := &rollKeyTx{db: db, keys: maps.Clone(db.keys)}
	db.mu.Unlock()
	if err := fn(ctx, application.APIKeyLifecycleTx{Keys: tx, Raw: tx}); err != nil {
		return err
	}
	db.step(rollKeyStepCommit)
	db.mu.Lock()
	defer db.mu.Unlock()
	db.keys = tx.keys
	db.events = append(db.events, tx.events...)
	return nil
}

// Append implements application.AuditLog on the transaction it is handed.
func (db *rollKeyDB) Append(_ context.Context, raw application.Tx, e domain.AuditEvent) (domain.AuditEvent, error) {
	db.step(rollKeyStepAudit)
	tx, ok := raw.(*rollKeyTx)
	if !ok {
		return domain.AuditEvent{}, application.ErrAuditTxRequired
	}
	if db.failAudit != nil {
		return domain.AuditEvent{}, db.failAudit
	}
	data, err := domain.SanitizeAuditData(e.Data)
	if err != nil {
		return domain.AuditEvent{}, err
	}
	e.Data = data
	tx.events = append(tx.events, e)
	return e, nil
}

func (db *rollKeyDB) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, errors.New("unexpected ListByMerchant call")
}

// rollKeyTx is one open transaction of a rollKeyDB.
type rollKeyTx struct {
	db     *rollKeyDB
	keys   map[uuid.UUID]domain.APIKey
	events []domain.AuditEvent
}

func (tx *rollKeyTx) LockByID(_ context.Context, merchantID, id uuid.UUID) (domain.APIKey, error) {
	tx.db.step(rollKeyStepLock)
	if tx.db.lockReturns != nil {
		return *tx.db.lockReturns, nil
	}
	return rollKeyFind(tx.keys, merchantID, id)
}

func (tx *rollKeyTx) SaveExpiry(_ context.Context, merchantID, id uuid.UUID, expiresAt time.Time) error {
	tx.db.step(rollKeyStepExpiry)
	if tx.db.failExpiry != nil {
		return tx.db.failExpiry
	}
	k, err := rollKeyFind(tx.keys, merchantID, id)
	if err != nil {
		return err
	}
	k.ExpiresAt = &expiresAt
	tx.keys[id] = k
	return nil
}

func (tx *rollKeyTx) Create(_ context.Context, k domain.APIKey) error {
	tx.db.step(rollKeyStepCreate)
	if tx.db.failCreate != nil {
		return tx.db.failCreate
	}
	tx.keys[k.ID] = k
	return nil
}

func (tx *rollKeyTx) Revoke(_ context.Context, merchantID, id uuid.UUID, at time.Time) (domain.APIKey, error) {
	tx.db.step(rollKeyStepRevoke)
	if tx.db.failRevoke != nil {
		return domain.APIKey{}, tx.db.failRevoke
	}
	k, err := rollKeyFind(tx.keys, merchantID, id)
	if err != nil {
		return domain.APIKey{}, err
	}
	revoked, _ := k.Revoke(at)
	tx.keys[id] = revoked
	return revoked, nil
}

// rollKeyHasher records when the secret is hashed.
type rollKeyHasher struct {
	fakeHasher
	db  *rollKeyDB
	err error
}

func (h rollKeyHasher) Hash(secret string) (string, error) {
	h.db.step(rollKeyStepHash)
	if h.err != nil {
		return "", h.err
	}
	return h.fakeHasher.Hash(secret)
}

func rollKeyUseCase(db *rollKeyDB, clock application.Clock) *application.RollAPIKeyUseCase {
	return application.NewRollAPIKeyUseCase(application.RollAPIKeyDeps{
		Keys: db, Transactor: db, Audit: db, Hasher: rollKeyHasher{db: db},
		Secrets: &seqSecrets{}, IDs: application.UUIDGen{}, Clock: clock,
	})
}

func rollKeyRevokeUseCase(db *rollKeyDB, clock application.Clock) *application.RevokeAPIKeyUseCase {
	return application.NewRevokeAPIKeyUseCase(application.RevokeAPIKeyDeps{
		Transactor: db, Audit: db, IDs: application.UUIDGen{}, Clock: clock,
	})
}

// rollKeyFixture is an active key of the kind, created an hour before rollKeyNow.
func rollKeyFixture(kind domain.APIKeyKind) domain.APIKey {
	k := domain.APIKey{
		ID: uuid.New(), MerchantID: uuid.New(), Kind: kind, Name: rollKeyName,
		Prefix: rollKeyOldPrefix, Hash: rollKeyOldHash, Status: domain.APIKeyActive,
		Scopes: []string{}, CreatedAt: rollKeyNow.Add(-time.Hour),
	}
	switch kind {
	case domain.APIKeyPublishable:
		k.Hash = ""
	case domain.APIKeyRestricted:
		k.Scopes = []string{string(domain.PermPaymentsRead)}
	}
	return k
}

// rollKeyRequireUntouched fails unless the committed state is still exactly
// the one key and no audit event.
func rollKeyRequireUntouched(t *testing.T, db *rollKeyDB, want domain.APIKey) {
	t.Helper()
	got, ok := db.keys[want.ID]
	if len(db.keys) != 1 || !ok || got.Status != want.Status || got.ExpiresAt != want.ExpiresAt || got.RevokedAt != want.RevokedAt {
		t.Fatalf("stored keys changed: %d keys, key found = %t", len(db.keys), ok)
	}
	if len(db.events) != 0 || slices.Contains(db.steps, rollKeyStepCommit) {
		t.Fatalf("events = %d, steps = %v; want nothing committed", len(db.events), db.steps)
	}
}

// rollKeyRepoTransactor runs the revoke use case over a plain APIKeyRepo, for
// the older tests that observe the repository calls. It has no rollback.
type rollKeyRepoTransactor struct{ keys application.APIKeyRepo }

func (r rollKeyRepoTransactor) InAPIKeyLifecycleTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.APIKeyLifecycleTx) error,
) error {
	return fn(ctx, application.APIKeyLifecycleTx{Keys: rollKeyRepoStore(r)})
}

type rollKeyRepoStore struct{ keys application.APIKeyRepo }

func (s rollKeyRepoStore) LockByID(ctx context.Context, merchantID, id uuid.UUID) (domain.APIKey, error) {
	return s.keys.GetByID(ctx, merchantID, id)
}

func (s rollKeyRepoStore) SaveExpiry(context.Context, uuid.UUID, uuid.UUID, time.Time) error {
	return errors.New("unexpected SaveExpiry call")
}

func (s rollKeyRepoStore) Create(ctx context.Context, k domain.APIKey) error {
	return s.keys.Create(ctx, k)
}

func (s rollKeyRepoStore) Revoke(ctx context.Context, merchantID, id uuid.UUID, at time.Time) (domain.APIKey, error) {
	return s.keys.Revoke(ctx, merchantID, id, at)
}

func rollKeyRevokeOver(keys application.APIKeyRepo, clock application.Clock) *application.RevokeAPIKeyUseCase {
	return application.NewRevokeAPIKeyUseCase(application.RevokeAPIKeyDeps{
		Transactor: rollKeyRepoTransactor{keys: keys}, Audit: &fakeAuditLog{}, IDs: application.UUIDGen{}, Clock: clock,
	})
}

func rollKeyRevokeInput(merchantID, id uuid.UUID) application.RevokeAPIKeyInput {
	return application.RevokeAPIKeyInput{MerchantID: merchantID, KeyID: id, Actor: rollKeyActor()}
}

var (
	_ application.APIKeyLifecycleTransactor = (*rollKeyDB)(nil)
	_ application.OwnedAPIKeyReader         = (*rollKeyDB)(nil)
	_ application.AuditLog                  = (*rollKeyDB)(nil)
	_ application.APIKeyLifecycleStore      = (*rollKeyTx)(nil)
	_ application.APIKeyLifecycleStore      = rollKeyRepoStore{}
)
