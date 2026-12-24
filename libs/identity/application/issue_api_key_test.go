package application_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Fake values for issue API key tests. None is a real credential.
const (
	issueKeyFixtureName       = "checkout-backend"
	issueKeyFixtureRequestID  = "req-issue-key-fixture"
	issueKeyFixtureActorID    = "44444444-4444-4444-4444-444444444444"
	issueKeyFixtureRedacted   = "[REDACTED]"
	issueKeyFixtureSecretRaw  = "super-secret-value-not-real"
	issueKeyFixturePrefixRaw  = "pfxissue00000001"
	issueKeyFixtureHashRaw    = "$argon2id$issue-key-fixture-hash"
	issueKeyFixtureTokenFull  = "irk_pfxissue00000001.super-secret-value-not-real" // gitleaks:allow fixture: not a real API key
	issueKeyFixtureUnknownScp = "payments.nonexistent"
)

var (
	issueKeyTestActor = actor.Actor{
		Type:      actor.TypeUser,
		ID:        issueKeyFixtureActorID,
		RequestID: issueKeyFixtureRequestID,
	}
	issueKeyTestNow        = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	errIssueKeyAuditFailed = errors.New("audit append failed")
	errIssueKeySaveFailed  = errors.New("api key save failed")
)

// issueKeyAdapterTx bridges existing harness repos to IssueAPIKeyTransactor
// for legacy tests that do not test transactional rollback.
type issueKeyAdapterTx struct {
	merchants application.APIKeyMerchantReader
	keys      application.APIKeyCreator
}

func (a issueKeyAdapterTx) InIssueAPIKeyTx(
	ctx context.Context,
	fn func(context.Context, application.IssueAPIKeyTx) error,
) error {
	return fn(ctx, application.IssueAPIKeyTx{
		Merchants: a.merchants,
		Keys:      a.keys,
		Raw:       &a,
	})
}

type issueKeyNoopAudit struct{}

func (issueKeyNoopAudit) Append(_ context.Context, _ application.Tx, ev domain.AuditEvent) (domain.AuditEvent, error) {
	return ev, nil
}

func (issueKeyNoopAudit) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, nil
}

func issueKeyNewUseCase(
	t *testing.T,
	merchants application.APIKeyMerchantReader,
	keys application.APIKeyCreator,
	hasher application.Hasher,
	secrets application.SecretGen,
	clock application.Clock,
	ids application.IDGen,
) *application.IssueAPIKeyUseCase {
	t.Helper()
	uc, err := application.NewIssueAPIKeyUseCase(application.IssueAPIKeyDeps{
		Tx:      issueKeyAdapterTx{merchants: merchants, keys: keys},
		Audit:   issueKeyNoopAudit{},
		Hasher:  hasher,
		Secrets: secrets,
		Clock:   clock,
		IDs:     ids,
	})
	if err != nil {
		t.Fatalf("NewIssueAPIKeyUseCase: %v", err)
	}
	return uc
}

// issueKeyDB is an in-memory transactional store for IssueAPIKeyUseCase tests.
// Writes stay in a snapshot and become visible only when InIssueAPIKeyTx commits.
type issueKeyDB struct {
	mu               sync.Mutex
	merchants        map[uuid.UUID]domain.Merchant
	keys             map[uuid.UUID]domain.APIKey
	audit            []domain.AuditEvent
	open             *issueKeySnapshot
	inTx             atomic.Bool
	txOpens          atomic.Int64
	failSave         error
	failAudit        error
	mismatchedReturn *domain.Merchant
}

type issueKeySnapshot struct {
	merchants        map[uuid.UUID]domain.Merchant
	keys             map[uuid.UUID]domain.APIKey
	audit            []domain.AuditEvent
	failSave         error
	mismatchedReturn *domain.Merchant
}

func issueKeyNewDB(merchants ...domain.Merchant) *issueKeyDB {
	m := make(map[uuid.UUID]domain.Merchant, len(merchants))
	for _, merchant := range merchants {
		m[merchant.ID] = merchant
	}
	return &issueKeyDB{
		merchants: m,
		keys:      make(map[uuid.UUID]domain.APIKey),
	}
}

func (db *issueKeyDB) InIssueAPIKeyTx(
	ctx context.Context,
	fn func(context.Context, application.IssueAPIKeyTx) error,
) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.txOpens.Add(1)
	snap := &issueKeySnapshot{
		merchants:        maps.Clone(db.merchants),
		keys:             maps.Clone(db.keys),
		failSave:         db.failSave,
		mismatchedReturn: db.mismatchedReturn,
	}
	db.open = snap
	db.inTx.Store(true)
	err := fn(ctx, application.IssueAPIKeyTx{
		Merchants: snap,
		Keys:      snap,
		Raw:       snap,
	})
	db.inTx.Store(false)
	db.open = nil
	if err != nil {
		return err
	}
	db.keys = snap.keys
	db.audit = append(db.audit, snap.audit...)
	return nil
}

func (db *issueKeyDB) Append(_ context.Context, tx application.Tx, event domain.AuditEvent) (domain.AuditEvent, error) {
	snap, ok := tx.(*issueKeySnapshot)
	if !ok || snap != db.open {
		return domain.AuditEvent{}, application.ErrAuditTxRequired
	}
	if db.failAudit != nil {
		return domain.AuditEvent{}, db.failAudit
	}
	snap.audit = append(snap.audit, event)
	return event, nil
}

func (db *issueKeyDB) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, errors.New("audit list unused in issue api key tests")
}

func (db *issueKeyDB) keyCount() int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return len(db.keys)
}

func (db *issueKeyDB) auditEvents() []domain.AuditEvent {
	db.mu.Lock()
	defer db.mu.Unlock()
	return slices.Clone(db.audit)
}

func (s *issueKeySnapshot) GetByID(_ context.Context, id uuid.UUID) (domain.Merchant, error) {
	if s.mismatchedReturn != nil {
		return *s.mismatchedReturn, nil
	}
	m, ok := s.merchants[id]
	if !ok {
		return domain.Merchant{}, domain.ErrMerchantNotFound
	}
	return m, nil
}

func (s *issueKeySnapshot) Create(_ context.Context, k domain.APIKey) error {
	if s.failSave != nil {
		return s.failSave
	}
	s.keys[k.ID] = k
	return nil
}

// issueKeyOrderHasher tracks whether Hash ran inside or after an open tx.
type issueKeyOrderHasher struct {
	fakeHasher
	db          *issueKeyDB
	hashCalls   atomic.Int64
	hashInTx    atomic.Int64
	hashAfterTx atomic.Int64
}

func (h *issueKeyOrderHasher) Hash(secret string) (string, error) {
	h.hashCalls.Add(1)
	if h.db.inTx.Load() {
		h.hashInTx.Add(1)
	}
	if h.db.txOpens.Load() > 0 {
		h.hashAfterTx.Add(1)
	}
	return h.fakeHasher.Hash(secret)
}

func issueKeyNewMerchant(t *testing.T) domain.Merchant {
	t.Helper()
	m, err := domain.NewMerchant(uuid.New(), apiKeyTestMerchantAName, apiKeyTestMerchantADoc, apiKeyTestMerchantAEmail, issueKeyTestNow)
	if err != nil {
		t.Fatalf("NewMerchant: %v", err)
	}
	return m
}

func issueKeyWireUC(t *testing.T, db *issueKeyDB, hasher application.Hasher) *application.IssueAPIKeyUseCase {
	t.Helper()
	uc, err := application.NewIssueAPIKeyUseCase(application.IssueAPIKeyDeps{
		Tx:      db,
		Audit:   db,
		Hasher:  hasher,
		Secrets: &seqSecrets{},
		Clock:   fixedClock{t: issueKeyTestNow},
		IDs:     &seqIDs{},
	})
	if err != nil {
		t.Fatalf("NewIssueAPIKeyUseCase: %v", err)
	}
	return uc
}

func TestNewIssueAPIKeyUseCase_RequiresEveryDependency(t *testing.T) {
	t.Parallel()
	db := issueKeyNewDB()
	full := application.IssueAPIKeyDeps{
		Tx:      db,
		Audit:   db,
		Hasher:  fakeHasher{},
		Secrets: &seqSecrets{},
		Clock:   fixedClock{t: issueKeyTestNow},
		IDs:     &seqIDs{},
	}
	cases := map[string]func(d *application.IssueAPIKeyDeps){
		"tx":      func(d *application.IssueAPIKeyDeps) { d.Tx = nil },
		"audit":   func(d *application.IssueAPIKeyDeps) { d.Audit = nil },
		"hasher":  func(d *application.IssueAPIKeyDeps) { d.Hasher = nil },
		"secrets": func(d *application.IssueAPIKeyDeps) { d.Secrets = nil },
		"clock":   func(d *application.IssueAPIKeyDeps) { d.Clock = nil },
		"ids":     func(d *application.IssueAPIKeyDeps) { d.IDs = nil },
	}
	for name, drop := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			deps := full
			drop(&deps)
			if _, err := application.NewIssueAPIKeyUseCase(deps); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("without %s: err = %v, want ErrValidation", name, err)
			}
		})
	}
}

func TestIssueAPIKey_NameValidation(t *testing.T) {
	t.Parallel()

	t.Run("rejects invalid names without hashing or opening a transaction", func(t *testing.T) {
		t.Parallel()
		cases := map[string]string{
			"empty":           "",
			"whitespace only": "   ",
			"over 80 ASCII":   strings.Repeat("a", application.MaxAPIKeyNameRunes+1),
			"over 80 UTF-8":   strings.Repeat("é", application.MaxAPIKeyNameRunes+1),
			"newline":         "prod\nkey",
			"carriage return": "prod\rkey",
			"tab":             "prod\tkey",
			"null byte":       "prod\x00key",
		}
		for name, raw := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m := issueKeyNewMerchant(t)
				db := issueKeyNewDB(m)
				h := &issueKeyOrderHasher{db: db}
				uc := issueKeyWireUC(t, db, h)

				_, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
					MerchantID: m.ID,
					Kind:       domain.APIKeySecret,
					Name:       raw,
					Actor:      issueKeyTestActor,
				})
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				if h.hashCalls.Load() != 0 || db.txOpens.Load() != 0 {
					t.Fatalf("hash=%d tx=%d, want 0 and 0", h.hashCalls.Load(), db.txOpens.Load())
				}
			})
		}
	})

	t.Run("trims spaces and accepts 80 multibyte runes", func(t *testing.T) {
		t.Parallel()
		maxRunes := strings.Repeat("é", application.MaxAPIKeyNameRunes)
		for name, tc := range map[string]struct {
			input string
			want  string
		}{
			"trimmed":        {input: "  " + issueKeyFixtureName + "  ", want: issueKeyFixtureName},
			"80 UTF-8 runes": {input: maxRunes, want: maxRunes},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m := issueKeyNewMerchant(t)
				db := issueKeyNewDB(m)
				uc := issueKeyWireUC(t, db, fakeHasher{})

				out, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
					MerchantID: m.ID,
					Kind:       domain.APIKeySecret,
					Name:       tc.input,
					Actor:      issueKeyTestActor,
				})
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				if out.APIKey.Name != tc.want {
					t.Fatalf("name = %q, want %q", out.APIKey.Name, tc.want)
				}
				events := db.auditEvents()
				if len(events) != 1 || events[0].Data["name"] != tc.want {
					t.Fatalf("audit name = %+v, want %q", events, tc.want)
				}
			})
		}
	})
}

func TestIssueAPIKey_ExpiryValidation(t *testing.T) {
	t.Parallel()

	t.Run("rejects now or past without hashing or opening a transaction", func(t *testing.T) {
		t.Parallel()
		atNow := issueKeyTestNow
		inPast := issueKeyTestNow.Add(-time.Second)
		for name, exp := range map[string]*time.Time{
			"equal to now": &atNow,
			"in the past":  &inPast,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m := issueKeyNewMerchant(t)
				db := issueKeyNewDB(m)
				h := &issueKeyOrderHasher{db: db}
				uc := issueKeyWireUC(t, db, h)

				_, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
					MerchantID: m.ID,
					Kind:       domain.APIKeySecret,
					Name:       issueKeyFixtureName,
					ExpiresAt:  exp,
					Actor:      issueKeyTestActor,
				})
				if !errors.Is(err, domain.ErrAPIKeyExpiryNotInFuture) || !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrAPIKeyExpiryNotInFuture + ErrValidation", err)
				}
				if h.hashCalls.Load() != 0 || db.txOpens.Load() != 0 {
					t.Fatalf("hash=%d tx=%d, want 0 and 0", h.hashCalls.Load(), db.txOpens.Load())
				}
			})
		}
	})

	t.Run("honors future expiry in UTC and isolates caller pointer", func(t *testing.T) {
		t.Parallel()
		m := issueKeyNewMerchant(t)
		db := issueKeyNewDB(m)
		uc := issueKeyWireUC(t, db, fakeHasher{})

		brt := time.FixedZone("BRT", -3*60*60)
		future := issueKeyTestNow.Add(48 * time.Hour).In(brt)
		wantUTC := future.UTC()

		out, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
			MerchantID: m.ID,
			Kind:       domain.APIKeySecret,
			Name:       issueKeyFixtureName,
			ExpiresAt:  &future,
			Actor:      issueKeyTestActor,
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		// Mutate caller's time value after Execute to confirm cloning.
		future = future.Add(99 * time.Hour)

		if out.APIKey.ExpiresAt == nil || !out.APIKey.ExpiresAt.Equal(wantUTC) || out.APIKey.ExpiresAt.Location() != time.UTC {
			t.Fatalf("ExpiresAt = %v, want %v UTC", out.APIKey.ExpiresAt, wantUTC)
		}
		events := db.auditEvents()
		if len(events) != 1 || events[0].Data["expires_at"] != wantUTC.Format(time.RFC3339Nano) {
			t.Fatalf("audit expires_at = %v, want %s", events[0].Data["expires_at"], wantUTC.Format(time.RFC3339Nano))
		}
	})

	t.Run("nil expiry stores no expiry", func(t *testing.T) {
		t.Parallel()
		m := issueKeyNewMerchant(t)
		db := issueKeyNewDB(m)
		uc := issueKeyWireUC(t, db, fakeHasher{})

		out, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
			MerchantID: m.ID,
			Kind:       domain.APIKeySecret,
			Name:       issueKeyFixtureName,
			Actor:      issueKeyTestActor,
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if out.APIKey.ExpiresAt != nil {
			t.Fatalf("ExpiresAt = %v, want nil", out.APIKey.ExpiresAt)
		}
		events := db.auditEvents()
		if len(events) != 1 || events[0].Data["expires_at"] != nil {
			t.Fatalf("audit expires_at = %v, want nil", events[0].Data["expires_at"])
		}
	})
}

func TestIssueAPIKey_ScopesValidation(t *testing.T) {
	t.Parallel()

	t.Run("rejects invalid scope lists without hashing or opening a transaction", func(t *testing.T) {
		t.Parallel()
		cases := map[string]struct {
			kind   domain.APIKeyKind
			scopes []string
		}{
			"restricted nil scopes":                {kind: domain.APIKeyRestricted, scopes: nil},
			"restricted empty scopes":              {kind: domain.APIKeyRestricted, scopes: []string{}},
			"restricted unknown permission":        {kind: domain.APIKeyRestricted, scopes: []string{issueKeyFixtureUnknownScp}},
			"restricted empty element":             {kind: domain.APIKeyRestricted, scopes: []string{""}},
			"restricted duplicate":                 {kind: domain.APIKeyRestricted, scopes: []string{string(domain.PermPaymentsRead), string(domain.PermPaymentsRead)}},
			"restricted members.manage":            {kind: domain.APIKeyRestricted, scopes: []string{string(domain.PermMembersManage)}},
			"restricted settings.write":            {kind: domain.APIKeyRestricted, scopes: []string{string(domain.PermSettingsWrite)}},
			"restricted merchant.profile.write":    {kind: domain.APIKeyRestricted, scopes: []string{string(domain.PermMerchantProfileWrite)}},
			"restricted valid plus people-only":    {kind: domain.APIKeyRestricted, scopes: []string{string(domain.PermPaymentsRead), string(domain.PermMembersManage)}},
			"restricted publishable permission":    {kind: domain.APIKeyRestricted, scopes: []string{string(domain.PermTokensCreate)}},
			"restricted platform permission":       {kind: domain.APIKeyRestricted, scopes: []string{string(domain.PermPlatformMerchantsManage)}},
			"secret with scopes":                   {kind: domain.APIKeySecret, scopes: []string{string(domain.PermPaymentsRead)}},
			"publishable with scopes":              {kind: domain.APIKeyPublishable, scopes: []string{string(domain.PermTokensCreate)}},
			"publishable with merchant permission": {kind: domain.APIKeyPublishable, scopes: []string{string(domain.PermPaymentsRead)}},
		}
		for name, tc := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m := issueKeyNewMerchant(t)
				db := issueKeyNewDB(m)
				h := &issueKeyOrderHasher{db: db}
				uc := issueKeyWireUC(t, db, h)

				_, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
					MerchantID: m.ID,
					Kind:       tc.kind,
					Name:       issueKeyFixtureName,
					Scopes:     tc.scopes,
					Actor:      issueKeyTestActor,
				})
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				if h.hashCalls.Load() != 0 || db.txOpens.Load() != 0 {
					t.Fatalf("hash=%d tx=%d, want 0 and 0", h.hashCalls.Load(), db.txOpens.Load())
				}
			})
		}
	})

	t.Run("accepts every permission in SecretKeyPermissions for restricted keys", func(t *testing.T) {
		t.Parallel()
		m := issueKeyNewMerchant(t)
		db := issueKeyNewDB(m)
		uc := issueKeyWireUC(t, db, fakeHasher{})

		allowed := domain.SecretKeyPermissions()
		scopes := make([]string, len(allowed))
		for i, p := range allowed {
			scopes[i] = string(p)
		}
		out, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
			MerchantID: m.ID,
			Kind:       domain.APIKeyRestricted,
			Name:       issueKeyFixtureName,
			Scopes:     scopes,
			Actor:      issueKeyTestActor,
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !slices.Equal(out.APIKey.Scopes, scopes) {
			t.Fatalf("scopes = %v, want %v", out.APIKey.Scopes, scopes)
		}
	})
}

func TestIssueAPIKey_ActorAndMerchantScopeValidation(t *testing.T) {
	t.Parallel()

	t.Run("rejects nil merchant or invalid actor before hashing", func(t *testing.T) {
		t.Parallel()
		m := issueKeyNewMerchant(t)
		cases := map[string]application.IssueAPIKeyInput{
			"nil merchant":       {MerchantID: uuid.Nil, Kind: domain.APIKeySecret, Name: issueKeyFixtureName, Actor: issueKeyTestActor},
			"empty actor":        {MerchantID: m.ID, Kind: domain.APIKeySecret, Name: issueKeyFixtureName},
			"unknown actor type": {MerchantID: m.ID, Kind: domain.APIKeySecret, Name: issueKeyFixtureName, Actor: actor.Actor{Type: "robot", ID: "1"}},
			"empty actor id":     {MerchantID: m.ID, Kind: domain.APIKeySecret, Name: issueKeyFixtureName, Actor: actor.Actor{Type: actor.TypeSystem}},
		}
		for name, in := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				db := issueKeyNewDB(m)
				h := &issueKeyOrderHasher{db: db}
				uc := issueKeyWireUC(t, db, h)

				if _, err := uc.Execute(t.Context(), in); !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				if h.hashCalls.Load() != 0 || db.txOpens.Load() != 0 {
					t.Fatalf("hash=%d tx=%d, want 0 and 0", h.hashCalls.Load(), db.txOpens.Load())
				}
			})
		}
	})

	t.Run("fails closed when merchant lookup returns another merchant", func(t *testing.T) {
		t.Parallel()
		merchantA := issueKeyNewMerchant(t)
		merchantB, err := domain.NewMerchant(uuid.New(), apiKeyTestMerchantBName, apiKeyTestMerchantBDoc, apiKeyTestMerchantBEmail, issueKeyTestNow)
		if err != nil {
			t.Fatalf("NewMerchant B: %v", err)
		}
		db := issueKeyNewDB(merchantA)
		db.mismatchedReturn = &merchantB
		uc := issueKeyWireUC(t, db, fakeHasher{})

		out, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
			MerchantID: merchantA.ID,
			Kind:       domain.APIKeySecret,
			Name:       issueKeyFixtureName,
			Actor:      issueKeyTestActor,
		})
		if !errors.Is(err, domain.ErrMerchantNotFound) || out.Token != "" {
			t.Fatalf("err = %v, token non-empty = %t; want ErrMerchantNotFound and empty output", err, out.Token != "")
		}
		if db.keyCount() != 0 || len(db.auditEvents()) != 0 {
			t.Fatalf("persisted keys=%d audit=%d, want 0 and 0", db.keyCount(), len(db.auditEvents()))
		}
	})
}

func TestIssueAPIKey_HashesBeforeTransactionOpens(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		kind      domain.APIKeyKind
		scopes    []string
		wantCalls int64
	}{
		{name: "secret", kind: domain.APIKeySecret, wantCalls: 1},
		{name: "restricted", kind: domain.APIKeyRestricted, scopes: []string{string(domain.PermPaymentsRead)}, wantCalls: 1},
		{name: "publishable", kind: domain.APIKeyPublishable, wantCalls: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := issueKeyNewMerchant(t)
			db := issueKeyNewDB(m)
			h := &issueKeyOrderHasher{db: db}
			uc := issueKeyWireUC(t, db, h)

			if _, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
				MerchantID: m.ID,
				Kind:       tc.kind,
				Name:       issueKeyFixtureName,
				Scopes:     tc.scopes,
				Actor:      issueKeyTestActor,
			}); err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if h.hashCalls.Load() != tc.wantCalls {
				t.Fatalf("hash calls = %d, want %d", h.hashCalls.Load(), tc.wantCalls)
			}
			if h.hashInTx.Load() != 0 || h.hashAfterTx.Load() != 0 {
				t.Fatalf("hashing ran inside or after tx: inTx=%d afterTx=%d", h.hashInTx.Load(), h.hashAfterTx.Load())
			}
			if db.txOpens.Load() != 1 {
				t.Fatalf("tx opens = %d, want 1", db.txOpens.Load())
			}
		})
	}
}

func TestIssueAPIKey_AuditEventContentAndAtomicity(t *testing.T) {
	t.Parallel()

	t.Run("writes sanitized api_key.created event without secret material", func(t *testing.T) {
		t.Parallel()
		m := issueKeyNewMerchant(t)
		db := issueKeyNewDB(m)
		uc := issueKeyWireUC(t, db, fakeHasher{})
		expiry := issueKeyTestNow.Add(24 * time.Hour)

		out, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
			MerchantID: m.ID,
			Kind:       domain.APIKeyRestricted,
			Name:       issueKeyFixtureName,
			Scopes:     []string{string(domain.PermPaymentsRead), string(domain.PermPaymentsWrite)},
			ExpiresAt:  &expiry,
			Actor:      issueKeyTestActor,
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if out.APIKey.CreatedByActor != string(issueKeyTestActor.Type)+":"+issueKeyTestActor.ID {
			t.Fatalf("CreatedByActor = %q", out.APIKey.CreatedByActor)
		}

		events := db.auditEvents()
		if len(events) != 1 {
			t.Fatalf("audit events = %d, want 1", len(events))
		}
		ev := events[0]
		if ev.Action != application.ActionAPIKeyCreated || ev.EntityType != application.APIKeyEntityType || ev.EntityID != out.APIKey.ID.String() {
			t.Fatalf("audit header = %+v", ev)
		}
		if ev.MerchantID == nil || *ev.MerchantID != m.ID || ev.Actor != issueKeyTestActor || !ev.OccurredAt.Equal(issueKeyTestNow) {
			t.Fatalf("audit scope/actor = %+v", ev)
		}
		wantKeys := []string{"expires_at", "id", "kind", "name", "prefix", "scopes"}
		gotKeys := make([]string, 0, len(ev.Data))
		for k := range ev.Data {
			gotKeys = append(gotKeys, k)
		}
		slices.Sort(gotKeys)
		if !slices.Equal(gotKeys, wantKeys) {
			t.Fatalf("audit data keys = %v, want %v", gotKeys, wantKeys)
		}

		// Verify the audit payload passes the real domain denylist and hash chain.
		chained, err := ev.Chain(domain.GenesisAuditHash())
		if err != nil {
			t.Fatalf("AuditEvent.Chain rejected data: %v", err)
		}
		canonical, err := domain.CanonicalAuditData(chained.Data)
		if err != nil {
			t.Fatalf("CanonicalAuditData: %v", err)
		}
		parsed, err := domain.ParseToken(out.Token)
		if err != nil {
			t.Fatalf("ParseToken: %v", err)
		}
		for label, sensitive := range map[string]string{
			"full token": out.Token,
			"raw secret": parsed.Secret,
			"hash":       out.APIKey.Hash,
		} {
			if strings.Contains(string(canonical), sensitive) {
				t.Fatalf("audit data contains %s", label)
			}
		}
	})

	t.Run("rolls back key when audit append fails", func(t *testing.T) {
		t.Parallel()
		m := issueKeyNewMerchant(t)
		db := issueKeyNewDB(m)
		db.failAudit = errIssueKeyAuditFailed
		uc := issueKeyWireUC(t, db, fakeHasher{})

		out, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
			MerchantID: m.ID,
			Kind:       domain.APIKeySecret,
			Name:       issueKeyFixtureName,
			Actor:      issueKeyTestActor,
		})
		if !errors.Is(err, errIssueKeyAuditFailed) || out.Token != "" {
			t.Fatalf("err = %v, token returned = %t; want audit failure and empty output", err, out.Token != "")
		}
		if db.keyCount() != 0 || len(db.auditEvents()) != 0 {
			t.Fatalf("after rollback: keys=%d audit=%d, want 0 and 0", db.keyCount(), len(db.auditEvents()))
		}
	})

	t.Run("writes no audit event when key insert fails", func(t *testing.T) {
		t.Parallel()
		m := issueKeyNewMerchant(t)
		db := issueKeyNewDB(m)
		db.failSave = errIssueKeySaveFailed
		uc := issueKeyWireUC(t, db, fakeHasher{})

		out, err := uc.Execute(t.Context(), application.IssueAPIKeyInput{
			MerchantID: m.ID,
			Kind:       domain.APIKeySecret,
			Name:       issueKeyFixtureName,
			Actor:      issueKeyTestActor,
		})
		if !errors.Is(err, errIssueKeySaveFailed) || out.Token != "" {
			t.Fatalf("err = %v, token returned = %t; want save failure and empty output", err, out.Token != "")
		}
		if db.keyCount() != 0 || len(db.auditEvents()) != 0 {
			t.Fatalf("after save failure: keys=%d audit=%d, want 0 and 0", db.keyCount(), len(db.auditEvents()))
		}
	})
}

func TestIssueAPIKeyOutput_RedactsTokenAndHash(t *testing.T) {
	t.Parallel()
	keyID, merchantID := uuid.New(), uuid.New()
	out := application.IssueAPIKeyOutput{
		APIKey: domain.APIKey{
			ID:         keyID,
			MerchantID: merchantID,
			Kind:       domain.APIKeySecret,
			Name:       issueKeyFixtureName,
			Prefix:     issueKeyFixturePrefixRaw,
			Hash:       issueKeyFixtureHashRaw,
			Status:     domain.APIKeyActive,
		},
		Token: issueKeyFixtureTokenFull,
	}

	var jsonLog, textLog bytes.Buffer
	slog.New(slog.NewJSONHandler(&jsonLog, nil)).Info("issued", slog.Any("key", out))
	slog.New(slog.NewTextHandler(&textLog, nil)).Info("issued", slog.Any("key", out))

	for name, rendered := range map[string]string{
		"%s":       out.String(),
		"%v":       fmt.Sprintf("%v", out),
		"%+v":      fmt.Sprintf("%+v", out),
		"%#v":      fmt.Sprintf("%#v", out),
		"slogJSON": jsonLog.String(),
		"slogText": textLog.String(),
	} {
		for sensitiveName, secret := range map[string]string{
			"full token": issueKeyFixtureTokenFull,
			"raw secret": issueKeyFixtureSecretRaw,
			"hash":       issueKeyFixtureHashRaw,
		} {
			if strings.Contains(rendered, secret) {
				t.Fatalf("%s leaked %s: %s", name, sensitiveName, rendered)
			}
		}
		if !strings.Contains(rendered, keyID.String()) || !strings.Contains(rendered, issueKeyFixturePrefixRaw) {
			t.Fatalf("%s missing safe metadata: %s", name, rendered)
		}
		if !strings.Contains(rendered, issueKeyFixtureRedacted) {
			t.Fatalf("%s missing redaction marker: %s", name, rendered)
		}
	}
}
