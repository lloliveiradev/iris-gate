package pgstore_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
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

// Fake values for container-free pgstore API key tests. None is a real credential.
const (
	unitAPIKeyPrefixA     = "unitapiprefixa01"
	unitAPIKeyPrefixB     = "unitapiprefixb02"
	unitAPIKeyPrefixPub   = "unitapiprefixpb3"
	unitAPIKeyHashFixture = "$argon2id$unit-fixture-hash"
	unitAPIKeyActor       = "user:unit-fixture"
	unitMerchantName      = "Unit Merchant LTDA"
	unitMerchantDoc       = "33333333000193"
	unitMerchantEmail     = "unit@example.com"
	argon2idPrefix        = "$argon2id$"
)

// cheapArgon2Params keeps unit tests fast while exercising real Argon2id PHC encoding.
func cheapArgon2Params() hasher.Params {
	return hasher.Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1, SaltLen: 8, KeyLen: 16}
}

type recordedSQL struct {
	sql  string
	args []any
}

// storedAPIKeyRow mirrors the api_keys table columns, preserving NULL vs
// non-NULL hash explicitly as *string.
type storedAPIKeyRow struct {
	id             uuid.UUID
	merchantID     uuid.UUID
	kind           string
	name           string
	prefix         string
	hash           *string
	status         string
	scopes         []string
	createdByActor *string
	createdAt      time.Time
	expiresAt      *time.Time
	lastUsedAt     *time.Time
	revokedAt      *time.Time
}

type apiKeyRow struct{ row storedAPIKeyRow }

func (r apiKeyRow) Scan(dest ...any) error {
	*dest[0].(*uuid.UUID) = r.row.id
	*dest[1].(*uuid.UUID) = r.row.merchantID
	*dest[2].(*string) = r.row.kind
	*dest[3].(*string) = r.row.name
	*dest[4].(*string) = r.row.prefix
	*dest[5].(**string) = r.row.hash
	*dest[6].(*string) = r.row.status
	*dest[7].(*[]string) = r.row.scopes
	*dest[8].(**string) = r.row.createdByActor
	*dest[9].(*time.Time) = r.row.createdAt
	*dest[10].(**time.Time) = r.row.expiresAt
	*dest[11].(**time.Time) = r.row.lastUsedAt
	*dest[12].(**time.Time) = r.row.revokedAt
	return nil
}

type stubMerchantRow struct{ m domain.Merchant }

func (r stubMerchantRow) Scan(dest ...any) error {
	*dest[0].(*uuid.UUID) = r.m.ID
	*dest[1].(*string) = r.m.LegalName
	*dest[2].(*string) = r.m.Document
	*dest[3].(*string) = r.m.ContactEmail
	*dest[4].(*string) = string(r.m.Status)
	*dest[5].(*string) = string(r.m.Onboarding)
	*dest[6].(**time.Time) = r.m.ApprovedAt
	*dest[7].(*time.Time) = r.m.CreatedAt
	*dest[8].(*time.Time) = r.m.UpdatedAt
	return nil
}

type stubNoRows struct{}

func (stubNoRows) Scan(...any) error { return pgx.ErrNoRows }

type stubErrRow struct{ err error }

func (r stubErrRow) Scan(...any) error { return r.err }

// apiKeyStubDB is a row-backed DBTX stub for api_keys and merchants statements
// that records every SQL query and its bound arguments.
type apiKeyStubDB struct {
	mu        sync.Mutex
	calls     []recordedSQL
	merchants map[uuid.UUID]domain.Merchant
	keys      map[uuid.UUID]storedAPIKeyRow
	queryErr  error
}

func newAPIKeyStubDB() *apiKeyStubDB {
	return &apiKeyStubDB{
		merchants: map[uuid.UUID]domain.Merchant{},
		keys:      map[uuid.UUID]storedAPIKeyRow{},
	}
}

func (db *apiKeyStubDB) record(sql string, args []any) {
	db.calls = append(db.calls, recordedSQL{
		sql:  strings.Join(strings.Fields(sql), " "),
		args: append([]any(nil), args...),
	})
}

func (db *apiKeyStubDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.record(sql, args)
	if strings.Contains(sql, "INSERT INTO api_keys") {
		row := storedAPIKeyRow{
			id:             args[0].(uuid.UUID),
			merchantID:     args[1].(uuid.UUID),
			kind:           args[2].(string),
			name:           args[3].(string),
			prefix:         args[4].(string),
			hash:           args[5].(*string),
			status:         args[6].(string),
			scopes:         args[7].([]string),
			createdByActor: args[8].(*string),
			createdAt:      args[9].(time.Time),
			expiresAt:      args[10].(*time.Time),
			lastUsedAt:     args[11].(*time.Time),
			revokedAt:      args[12].(*time.Time),
		}
		db.keys[row.id] = row
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (db *apiKeyStubDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query call")
}

func (db *apiKeyStubDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.record(sql, args)
	if db.queryErr != nil {
		return stubErrRow{err: db.queryErr}
	}
	normalized := strings.Join(strings.Fields(sql), " ")
	switch {
	case strings.Contains(normalized, "FROM merchants WHERE id = $1"):
		m, ok := db.merchants[args[0].(uuid.UUID)]
		if !ok {
			return stubNoRows{}
		}
		return stubMerchantRow{m: m}

	case strings.Contains(normalized, "FROM api_keys WHERE merchant_id = $1 AND id = $2"):
		merchantID, id := args[0].(uuid.UUID), args[1].(uuid.UUID)
		row, ok := db.keys[id]
		if !ok || row.merchantID != merchantID {
			return stubNoRows{}
		}
		return apiKeyRow{row: row}

	case strings.Contains(normalized, "FROM api_keys WHERE prefix = $1"):
		prefix := args[0].(string)
		for _, row := range db.keys {
			if row.prefix == prefix {
				return apiKeyRow{row: row}
			}
		}
		return stubNoRows{}

	case strings.HasPrefix(normalized, "UPDATE api_keys") && strings.Contains(normalized, "WHERE merchant_id = $1 AND id = $2"):
		merchantID, id, at := args[0].(uuid.UUID), args[1].(uuid.UUID), args[2].(time.Time)
		row, ok := db.keys[id]
		if !ok || row.merchantID != merchantID {
			return stubNoRows{}
		}
		if row.status == string(domain.APIKeyActive) {
			revokedAt := at
			row.status = string(domain.APIKeyRevoked)
			row.revokedAt = &revokedAt
			db.keys[id] = row
		}
		return apiKeyRow{row: row}
	}
	return stubErrRow{err: errors.New("unexpected query: " + normalized)}
}

type unitClock struct{ now time.Time }

func (c unitClock) Now() time.Time { return c.now }

type unitIDs struct{ n int }

func (g *unitIDs) NewUUID() uuid.UUID {
	g.n++
	return uuid.NewMD5(uuid.NameSpaceOID, []byte("pgstore-unit-"+strconv.Itoa(g.n)))
}

func TestAPIKeysRepo_GetByID_ScopedToMerchant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := newAPIKeyStubDB()
	_, keys := pgstore.New(db).Repos()

	merchantA, merchantB := uuid.New(), uuid.New()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	keyA := domain.APIKey{
		ID: uuid.New(), MerchantID: merchantA, Kind: domain.APIKeySecret, Name: domain.LegacyAPIKeyName,
		Prefix: unitAPIKeyPrefixA, Hash: unitAPIKeyHashFixture, Status: domain.APIKeyActive,
		Scopes: []string{}, CreatedByActor: unitAPIKeyActor, CreatedAt: now,
	}
	keyB := domain.APIKey{
		ID: uuid.New(), MerchantID: merchantB, Kind: domain.APIKeySecret, Name: domain.LegacyAPIKeyName,
		Prefix: unitAPIKeyPrefixB, Hash: unitAPIKeyHashFixture, Status: domain.APIKeyActive,
		Scopes: []string{}, CreatedByActor: unitAPIKeyActor, CreatedAt: now,
	}
	for _, k := range []domain.APIKey{keyA, keyB} {
		if err := keys.Create(ctx, k); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}

	got, err := keys.GetByID(ctx, merchantA, keyA.ID)
	if err != nil {
		t.Fatalf("GetByID hit: %v", err)
	}
	if got.ID != keyA.ID || got.MerchantID != merchantA || got.Hash != unitAPIKeyHashFixture {
		t.Fatalf("GetByID hit = %+v, want keyA", got)
	}
	last := db.calls[len(db.calls)-1]
	if !strings.Contains(last.sql, "WHERE merchant_id = $1 AND id = $2") {
		t.Fatalf("GetByID SQL = %q, want WHERE merchant_id = $1 AND id = $2", last.sql)
	}
	if len(last.args) != 2 || last.args[0] != merchantA || last.args[1] != keyA.ID {
		t.Fatalf("GetByID args = %#v, want [merchantA, keyA.ID]", last.args)
	}

	for name, tc := range map[string]struct {
		merchantID uuid.UUID
		keyID      uuid.UUID
	}{
		"missing id":            {merchantA, uuid.New()},
		"key of B read under A": {merchantA, keyB.ID},
		"key of A read under B": {merchantB, keyA.ID},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := keys.GetByID(ctx, tc.merchantID, tc.keyID); !errors.Is(err, domain.ErrAPIKeyNotFound) {
				t.Fatalf("GetByID err = %v, want ErrAPIKeyNotFound", err)
			}
		})
	}

	// Database errors stay distinct from ErrAPIKeyNotFound.
	dbErr := errors.New("connection refused")
	db.queryErr = dbErr
	_, err = keys.GetByID(ctx, merchantA, keyA.ID)
	if !errors.Is(err, dbErr) || errors.Is(err, domain.ErrAPIKeyNotFound) {
		t.Fatalf("GetByID db error = %v, want wrapped %v and not ErrAPIKeyNotFound", err, dbErr)
	}
}

func TestAPIKeysRepo_GetByPrefix_StaysUnscoped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := newAPIKeyStubDB()
	_, keys := pgstore.New(db).Repos()

	merchantB := uuid.New()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	pub := domain.APIKey{
		ID: uuid.New(), MerchantID: merchantB, Kind: domain.APIKeyPublishable, Name: domain.LegacyAPIKeyName,
		Prefix: unitAPIKeyPrefixPub, Hash: "", Status: domain.APIKeyActive, Scopes: []string{}, CreatedAt: now,
	}
	if err := keys.Create(ctx, pub); err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, err := keys.GetByPrefix(ctx, unitAPIKeyPrefixPub)
	if err != nil {
		t.Fatalf("GetByPrefix: %v", err)
	}
	if got.ID != pub.ID || got.MerchantID != merchantB || got.Hash != "" {
		t.Fatalf("GetByPrefix = %+v, want publishable key with empty hash", got)
	}
	last := db.calls[len(db.calls)-1]
	if !strings.Contains(last.sql, "WHERE prefix = $1") || strings.Contains(last.sql, "merchant_id =") {
		t.Fatalf("GetByPrefix SQL = %q, want unscoped WHERE prefix = $1", last.sql)
	}
	if len(last.args) != 1 || last.args[0] != unitAPIKeyPrefixPub {
		t.Fatalf("GetByPrefix args = %#v, want [%q]", last.args, unitAPIKeyPrefixPub)
	}
}

type issueKeyStubTx struct {
	merchants application.APIKeyMerchantReader
	keys      application.APIKeyCreator
}

func (s issueKeyStubTx) InIssueAPIKeyTx(ctx context.Context, fn func(context.Context, application.IssueAPIKeyTx) error) error {
	return fn(ctx, application.IssueAPIKeyTx{
		Merchants: s.merchants,
		Keys:      s.keys,
		Raw:       &s,
	})
}

type issueKeyStubAudit struct{}

func (issueKeyStubAudit) Append(_ context.Context, _ application.Tx, event domain.AuditEvent) (domain.AuditEvent, error) {
	return event, nil
}

func (issueKeyStubAudit) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, nil
}

func TestAPIKeysRepo_Create_PublishableNullHashAndArgon2idForSecrets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := newAPIKeyStubDB()
	merchants, keys := pgstore.New(db).Repos()

	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	merchant := domain.Merchant{
		ID: uuid.New(), LegalName: unitMerchantName, Document: unitMerchantDoc,
		ContactEmail: unitMerchantEmail, Status: domain.MerchantActive,
		Onboarding: domain.MerchantSalesLed, CreatedAt: now, UpdatedAt: now,
	}
	db.merchants[merchant.ID] = merchant

	argon := hasher.New(cheapArgon2Params())
	issueUC, err := application.NewIssueAPIKeyUseCase(application.IssueAPIKeyDeps{
		Tx:      issueKeyStubTx{merchants: merchants, keys: keys},
		Audit:   issueKeyStubAudit{},
		Hasher:  argon,
		Secrets: hasher.SecretGenerator{},
		Clock:   unitClock{now: now},
		IDs:     &unitIDs{},
	})
	if err != nil {
		t.Fatalf("NewIssueAPIKeyUseCase: %v", err)
	}
	issueKeyActor := actor.Actor{Type: actor.TypeSystem, ID: "pgstore-unit-test"}

	t.Run("publishable persists SQL NULL hash and no secret", func(t *testing.T) {
		out, err := issueUC.Execute(ctx, application.IssueAPIKeyInput{
			MerchantID: merchant.ID,
			Kind:       domain.APIKeyPublishable,
			Name:       domain.LegacyAPIKeyName,
			Actor:      issueKeyActor,
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		storedRow := db.keys[out.APIKey.ID]
		if storedRow.hash != nil {
			t.Fatalf("persisted hash arg = %q, want nil (SQL NULL)", *storedRow.hash)
		}
		if out.APIKey.Hash != "" {
			t.Fatalf("output hash = %q, want empty", out.APIKey.Hash)
		}
		if out.Token != domain.PublishableTokenScheme+"_"+out.APIKey.Prefix || strings.Contains(out.Token, ".") {
			t.Fatalf("publishable token = %q, want ipk_<prefix> with no secret", out.Token)
		}

		loaded, err := keys.GetByID(ctx, merchant.ID, out.APIKey.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if loaded.Hash != "" || loaded.Kind != domain.APIKeyPublishable {
			t.Fatalf("loaded = %+v, want publishable with empty hash", loaded)
		}
	})

	for _, tc := range []struct {
		name   string
		kind   domain.APIKeyKind
		scopes []string
	}{
		{name: "secret hashed with Argon2id", kind: domain.APIKeySecret},
		{name: "restricted hashed with Argon2id", kind: domain.APIKeyRestricted, scopes: []string{string(domain.PermPaymentsRead)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := issueUC.Execute(ctx, application.IssueAPIKeyInput{
				MerchantID: merchant.ID,
				Kind:       tc.kind,
				Name:       domain.LegacyAPIKeyName,
				Scopes:     tc.scopes,
				Actor:      issueKeyActor,
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			storedRow := db.keys[out.APIKey.ID]
			if storedRow.hash == nil || !strings.HasPrefix(*storedRow.hash, argon2idPrefix) {
				t.Fatalf("persisted hash = %v, want Argon2id PHC string", storedRow.hash)
			}
			parsed, err := domain.ParseToken(out.Token)
			if err != nil {
				t.Fatalf("ParseToken: %v", err)
			}
			if parsed.Kind != tc.kind || parsed.Secret == "" {
				t.Fatalf("parsed token = %+v, want kind %q with secret", parsed, tc.kind)
			}
			if ok, err := argon.Verify(parsed.Secret, *storedRow.hash); err != nil || !ok {
				t.Fatalf("Argon2 Verify = (%t, %v), want true", ok, err)
			}
		})
	}
}

func TestAPIKeysRepo_Revoke_IdempotentAndMerchantScopedUseCase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := newAPIKeyStubDB()
	_, keys := pgstore.New(db).Repos()

	merchantA, merchantB := uuid.New(), uuid.New()
	createdAt := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	revokedAt := createdAt.Add(time.Minute)

	keyA := domain.APIKey{
		ID: uuid.New(), MerchantID: merchantA, Kind: domain.APIKeySecret, Name: domain.LegacyAPIKeyName,
		Prefix: unitAPIKeyPrefixA, Hash: unitAPIKeyHashFixture, Status: domain.APIKeyActive,
		Scopes: []string{}, CreatedAt: createdAt,
	}
	if err := keys.Create(ctx, keyA); err != nil {
		t.Fatalf("Create: %v", err)
	}
	db.calls = nil

	// Direct Repo.Revoke with another merchant's id filters by merchant_id,
	// returns ErrAPIKeyNotFound, and leaves the key active.
	if _, err := keys.Revoke(ctx, merchantB, keyA.ID, revokedAt); !errors.Is(err, domain.ErrAPIKeyNotFound) {
		t.Fatalf("direct cross-merchant Revoke err = %v, want ErrAPIKeyNotFound", err)
	}
	if len(db.calls) != 1 || !strings.Contains(db.calls[0].sql, "WHERE merchant_id = $1 AND id = $2") {
		t.Fatalf("direct cross-merchant Revoke SQL = %+v, want WHERE merchant_id = $1 AND id = $2", db.calls)
	}
	if db.keys[keyA.ID].status != string(domain.APIKeyActive) {
		t.Fatalf("key A status after cross-merchant Revoke = %q, want active", db.keys[keyA.ID].status)
	}
	db.calls = nil

	// Revoking through RevokeAPIKeyUseCase under another merchant fails at the
	// merchant-scoped row lock and never sends an UPDATE.
	revokeUC := rollKeyUnitRevoke(&rollKeyStubPool{db: db}, unitClock{now: revokedAt})
	if _, err := revokeUC.Execute(ctx, rollKeyRevokeInput(merchantB, keyA.ID)); !errors.Is(err, domain.ErrAPIKeyNotFound) {
		t.Fatalf("cross-merchant revoke err = %v, want ErrAPIKeyNotFound", err)
	}
	if len(db.calls) != 1 || !strings.Contains(db.calls[0].sql, "WHERE merchant_id = $1 AND id = $2 FOR UPDATE") {
		t.Fatalf("cross-merchant revoke SQL calls = %+v, want only the merchant-scoped lock", db.calls)
	}

	// Revoking under the owning merchant locks the row, then runs a single
	// merchant-scoped idempotent UPDATE without any unscoped SELECT by id.
	db.calls = nil
	revoked, err := revokeUC.Execute(ctx, rollKeyRevokeInput(merchantA, keyA.ID))
	if err != nil {
		t.Fatalf("own-merchant revoke: %v", err)
	}
	if revoked.Status != domain.APIKeyRevoked || revoked.RevokedAt == nil || !revoked.RevokedAt.Equal(revokedAt) {
		t.Fatalf("revoked = %+v, want revoked at %v", revoked, revokedAt)
	}
	if len(db.calls) != 2 {
		t.Fatalf("statements = %d, want 2 (scoped lock + single UPDATE)", len(db.calls))
	}
	if !strings.Contains(db.calls[0].sql, "WHERE merchant_id = $1 AND id = $2 FOR UPDATE") {
		t.Fatalf("first statement = %q, want the merchant-scoped lock", db.calls[0].sql)
	}
	if !strings.Contains(db.calls[1].sql, "UPDATE api_keys") ||
		!strings.Contains(db.calls[1].sql, "WHERE merchant_id = $1 AND id = $2") ||
		!strings.Contains(db.calls[1].sql, "CASE WHEN status = 'active' THEN $3 ELSE revoked_at END") {
		t.Fatalf("second statement = %q, want merchant-scoped idempotent UPDATE", db.calls[1].sql)
	}
	if len(db.calls[1].args) != 3 || db.calls[1].args[0] != merchantA || db.calls[1].args[1] != keyA.ID {
		t.Fatalf("second statement args = %#v, want [merchantA, keyA.ID, revokedAt]", db.calls[1].args)
	}

	// Direct Repo.Revoke on an already-revoked key keeps the first RevokedAt
	// in one statement; a missing key returns ErrAPIKeyNotFound.
	db.calls = nil
	again, err := keys.Revoke(ctx, merchantA, keyA.ID, revokedAt.Add(time.Hour))
	if err != nil {
		t.Fatalf("direct repeat Revoke: %v", err)
	}
	if len(db.calls) != 1 || again.RevokedAt == nil || !again.RevokedAt.Equal(revokedAt) {
		t.Fatalf("direct repeat Revoke calls=%d revoked_at=%v, want 1 call and %v", len(db.calls), again.RevokedAt, revokedAt)
	}
	if _, err := keys.Revoke(ctx, merchantA, uuid.New(), revokedAt); !errors.Is(err, domain.ErrAPIKeyNotFound) {
		t.Fatalf("missing key Revoke err = %v, want ErrAPIKeyNotFound", err)
	}
}
