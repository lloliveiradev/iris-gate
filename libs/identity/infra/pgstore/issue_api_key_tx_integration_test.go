//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/hasher"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Issue and list API key integration tests (card 08.10c). They reuse the pool
// and helpers from repositories_integration_test.go, invitation_tx_integration_test.go
// and audit_events_integration_test.go.

const (
	issueKeyIntegNameSecret     = "integ-secret-key"
	issueKeyIntegNameRestricted = "integ-restricted-key"
	issueKeyIntegNamePub        = "integ-publishable-key"
	issueKeyIntegActorID        = "irisctl"
)

var issueKeyIntegErrAudit = errors.New("simulated audit failure")

type issueKeyIntegFailingAudit struct {
	err error
}

func (f issueKeyIntegFailingAudit) Append(context.Context, application.Tx, domain.AuditEvent) (domain.AuditEvent, error) {
	return domain.AuditEvent{}, f.err
}

func (f issueKeyIntegFailingAudit) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, nil
}

type issueKeyIntegClock struct{ now time.Time }

func (c issueKeyIntegClock) Now() time.Time { return c.now }

func TestIntegration_IssueAPIKey_CommitsKeyAndAuditTogether(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)
	now := testNow()
	expiresAt := now.Add(48 * time.Hour)

	auditRepo := pgstore.NewAuditEventsRepo(pool)
	argon := hasher.New(cheapArgon2Params())
	issueUC, err := application.NewIssueAPIKeyUseCase(application.IssueAPIKeyDeps{
		Tx:      pgstore.NewIssueAPIKeyTransactor(pool),
		Audit:   auditRepo,
		Hasher:  argon,
		Secrets: hasher.SecretGenerator{},
		Clock:   issueKeyIntegClock{now: now},
		IDs:     application.UUIDGen{},
	})
	if err != nil {
		t.Fatalf("NewIssueAPIKeyUseCase: %v", err)
	}

	by := actor.Actor{Type: actor.TypeSystem, ID: issueKeyIntegActorID, RequestID: "req-" + uuid.NewString()}
	out, err := issueUC.Execute(ctx, application.IssueAPIKeyInput{
		MerchantID: merchant.ID,
		Kind:       domain.APIKeyRestricted,
		Name:       issueKeyIntegNameRestricted,
		Scopes:     []string{string(domain.PermPaymentsRead), string(domain.PermPaymentsWrite)},
		ExpiresAt:  &expiresAt,
		Actor:      by,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	_, keys := pgstore.New(pool).Repos()
	stored, err := keys.GetByID(ctx, merchant.ID, out.APIKey.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if stored.Name != issueKeyIntegNameRestricted || stored.Kind != domain.APIKeyRestricted ||
		stored.CreatedByActor != string(actor.TypeSystem)+":"+issueKeyIntegActorID ||
		!slices.Equal(stored.Scopes, []string{string(domain.PermPaymentsRead), string(domain.PermPaymentsWrite)}) ||
		stored.ExpiresAt == nil || !stored.ExpiresAt.UTC().Equal(expiresAt) {
		t.Fatalf("stored key = %+v", stored)
	}
	if !strings.HasPrefix(stored.Hash, argon2idPrefix) {
		t.Fatalf("stored hash is not Argon2id PHC")
	}

	events, err := auditRepo.ListByMerchant(ctx, merchant.ID, application.AuditListFilter{
		Action: application.ActionAPIKeyCreated,
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("ListByMerchant audit: %v", err)
	}
	var matched *domain.AuditEvent
	for i := range events {
		if events[i].EntityID == out.APIKey.ID.String() {
			matched = &events[i]
			break
		}
	}
	if matched == nil {
		t.Fatalf("missing %s audit event for key %s", application.ActionAPIKeyCreated, out.APIKey.ID)
	}
	if matched.EntityType != application.APIKeyEntityType || matched.Actor != by {
		t.Fatalf("audit event = %+v", *matched)
	}
	if matched.Data["id"] != out.APIKey.ID.String() ||
		matched.Data["kind"] != string(domain.APIKeyRestricted) ||
		matched.Data["name"] != issueKeyIntegNameRestricted ||
		matched.Data["prefix"] != out.APIKey.Prefix ||
		matched.Data["expires_at"] != expiresAt.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("audit data = %#v", matched.Data)
	}
	if err := domain.VerifyAuditChain(loadAuditChain(ctx, t, pool)); err != nil {
		t.Fatalf("VerifyAuditChain: %v", err)
	}
}

func TestIntegration_IssueAPIKey_RollsBackKeyAndAuditTogether(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)
	now := testNow()

	t.Run("failed audit append rolls back key insert", func(t *testing.T) {
		issueUC, err := application.NewIssueAPIKeyUseCase(application.IssueAPIKeyDeps{
			Tx:      pgstore.NewIssueAPIKeyTransactor(pool),
			Audit:   issueKeyIntegFailingAudit{err: issueKeyIntegErrAudit},
			Hasher:  hasher.New(cheapArgon2Params()),
			Secrets: hasher.SecretGenerator{},
			Clock:   issueKeyIntegClock{now: now},
			IDs:     application.UUIDGen{},
		})
		if err != nil {
			t.Fatalf("NewIssueAPIKeyUseCase: %v", err)
		}
		_, err = issueUC.Execute(ctx, application.IssueAPIKeyInput{
			MerchantID: merchant.ID,
			Kind:       domain.APIKeySecret,
			Name:       issueKeyIntegNameSecret,
			Actor:      actor.Actor{Type: actor.TypeSystem, ID: issueKeyIntegActorID},
		})
		if !errors.Is(err, issueKeyIntegErrAudit) {
			t.Fatalf("err = %v, want %v", err, issueKeyIntegErrAudit)
		}
		if n := countRows(ctx, t, pool, `SELECT count(*) FROM api_keys WHERE merchant_id = $1`, merchant.ID); n != 0 {
			t.Fatalf("api_keys rows after failed audit = %d, want 0", n)
		}
	})

	t.Run("rollback after both writes leaves neither key nor audit row", func(t *testing.T) {
		key := domain.APIKey{
			ID: uuid.New(), MerchantID: merchant.ID, Kind: domain.APIKeyPublishable,
			Name: issueKeyIntegNamePub, Prefix: uniqueAPIKeyPrefix(), Hash: "",
			Status: domain.APIKeyActive, Scopes: []string{}, CreatedByActor: fixtureActor, CreatedAt: now,
		}
		by := actor.Actor{Type: actor.TypeSystem, ID: issueKeyIntegActorID}
		event, err := domain.NewAuditEvent(
			uuid.New(), &merchant.ID, application.ActionAPIKeyCreated, application.APIKeyEntityType, key.ID.String(),
			by, map[string]any{"id": key.ID.String(), "kind": string(key.Kind), "name": key.Name, "prefix": key.Prefix, "scopes": []string{}, "expires_at": nil}, now,
		)
		if err != nil {
			t.Fatalf("NewAuditEvent: %v", err)
		}

		err = pgstore.NewIssueAPIKeyTransactor(pool).InIssueAPIKeyTx(ctx, func(ctx context.Context, tx application.IssueAPIKeyTx) error {
			if err := tx.Keys.Create(ctx, key); err != nil {
				return err
			}
			if _, err := pgstore.NewAuditEventsRepo(pool).Append(ctx, tx.Raw, event); err != nil {
				return err
			}
			return errRollbackOnPurpose
		})
		if !errors.Is(err, errRollbackOnPurpose) {
			t.Fatalf("err = %v, want rollback", err)
		}
		if n := countRows(ctx, t, pool, `SELECT count(*) FROM api_keys WHERE id = $1`, key.ID); n != 0 {
			t.Fatalf("api_keys rows after rollback = %d, want 0", n)
		}
		if n := countRows(ctx, t, pool, `SELECT count(*) FROM audit_events WHERE id = $1`, event.ID); n != 0 {
			t.Fatalf("audit_events rows after rollback = %d, want 0", n)
		}
	})
}

func TestIntegration_ListAPIKeys_ScopedToMerchantAndDeterministicOrder(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchantA, merchantB := createMerchant(ctx, t, pool), createMerchant(ctx, t, pool)
	_, keys := pgstore.New(pool).Repos()

	now := testNow()
	older := now.Add(-2 * time.Minute)
	sameTime := now.Add(-time.Minute)
	past := now.Add(-30 * time.Second)
	revokedAt := now.Add(-10 * time.Second)

	// Pick two deterministic UUIDs for the tiebreaker at identical created_at.
	lowID := uuid.MustParse("00000000-0000-4000-8000-" + strings.ReplaceAll(uuid.NewString(), "-", "")[20:])
	highID := uuid.MustParse("ffffffff-ffff-4000-8000-" + strings.ReplaceAll(uuid.NewString(), "-", "")[20:])

	revokedA := domain.APIKey{
		ID: uuid.New(), MerchantID: merchantA.ID, Kind: domain.APIKeySecret, Name: "revoked-oldest",
		Prefix: uniqueAPIKeyPrefix(), Hash: fixtureKeyHash, Status: domain.APIKeyRevoked,
		Scopes: []string{}, CreatedByActor: fixtureActor, CreatedAt: older, RevokedAt: &revokedAt,
	}
	expiredLowA := domain.APIKey{
		ID: lowID, MerchantID: merchantA.ID, Kind: domain.APIKeyRestricted, Name: "expired-tie-low",
		Prefix: uniqueAPIKeyPrefix(), Hash: fixtureKeyHash, Status: domain.APIKeyActive,
		Scopes: []string{fixtureRestrictedScope}, CreatedByActor: fixtureActor, CreatedAt: sameTime, ExpiresAt: &past,
	}
	pubHighA := domain.APIKey{
		ID: highID, MerchantID: merchantA.ID, Kind: domain.APIKeyPublishable, Name: "pub-tie-high",
		Prefix: uniqueAPIKeyPrefix(), Hash: "", Status: domain.APIKeyActive,
		Scopes: []string{}, CreatedByActor: fixtureActor, CreatedAt: sameTime,
	}
	keyB := domain.APIKey{
		ID: uuid.New(), MerchantID: merchantB.ID, Kind: domain.APIKeySecret, Name: "merchant-b-key",
		Prefix: uniqueAPIKeyPrefix(), Hash: fixtureKeyHash, Status: domain.APIKeyActive,
		Scopes: []string{}, CreatedByActor: fixtureActor, CreatedAt: now,
	}
	for _, k := range []domain.APIKey{revokedA, expiredLowA, pubHighA, keyB} {
		if err := keys.Create(ctx, k); err != nil {
			t.Fatalf("Create %s: %v", k.Name, err)
		}
	}

	// Raw pgstore query must return only merchantA rows without Hash.
	rawA, err := keys.ListByMerchant(ctx, merchantA.ID)
	if err != nil {
		t.Fatalf("pgstore ListByMerchant A: %v", err)
	}
	if len(rawA) != 3 {
		t.Fatalf("rawA len = %d, want 3", len(rawA))
	}
	for _, k := range rawA {
		if k.Hash != "" {
			t.Fatalf("ListByMerchant returned Hash for key %s", k.ID)
		}
	}

	listUC := application.NewListAPIKeysUseCase(keys, issueKeyIntegClock{now: now})
	listA, err := listUC.Execute(ctx, merchantA.ID)
	if err != nil {
		t.Fatalf("ListAPIKeysUseCase A: %v", err)
	}
	if len(listA) != 3 {
		t.Fatalf("listA len = %d, want 3", len(listA))
	}
	if listA[0].ID != pubHighA.ID || listA[0].Status != application.APIKeyViewActive ||
		listA[0].PublishableKey != domain.PublishableTokenScheme+"_"+pubHighA.Prefix {
		t.Fatalf("listA[0] = %+v, want pubHighA", listA[0])
	}
	if listA[1].ID != expiredLowA.ID || listA[1].Status != application.APIKeyViewExpired ||
		listA[1].PublishableKey != "" {
		t.Fatalf("listA[1] = %+v, want expiredLowA", listA[1])
	}
	if listA[2].ID != revokedA.ID || listA[2].Status != application.APIKeyViewRevoked ||
		listA[2].PublishableKey != "" {
		t.Fatalf("listA[2] = %+v, want revokedA", listA[2])
	}

	listB, err := listUC.Execute(ctx, merchantB.ID)
	if err != nil {
		t.Fatalf("ListAPIKeysUseCase B: %v", err)
	}
	if len(listB) != 1 || listB[0].ID != keyB.ID || listB[0].PublishableKey != "" {
		t.Fatalf("listB = %+v, want only keyB", listB)
	}
}
