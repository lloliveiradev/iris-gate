//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Platform merchant approve, suspend and reactivate integration tests (card
// 08.12h). They reuse the pool and helpers of repositories_integration_test.go,
// membership_integration_test.go and audit_events_integration_test.go.

const (
	platformMerchantIntegRequestID = "req-integ-platform-merchant"
	platformMerchantIntegReason    = "  policy violation — revisão  "
	platformMerchantIntegTrimmed   = "policy violation — revisão"
	platformMerchantIntegEventsSQL = `SELECT count(*) FROM audit_events WHERE entity_type = 'merchant' AND entity_id = $1`
	platformMerchantIntegActionSQL = `SELECT count(*) FROM audit_events WHERE entity_type = 'merchant' AND entity_id = $1 AND action = $2`
	// platformMerchantSQLStateLockNotAvailable is Postgres SQLSTATE 55P03,
	// returned by NOWAIT when a conflicting lock is already held on the row.
	platformMerchantSQLStateLockNotAvailable = "55P03"
	platformMerchantProbeNoKeyUpdateSQL      = `SELECT id FROM merchants WHERE id = $1 FOR NO KEY UPDATE NOWAIT`
	platformMerchantProbeKeyShareSQL         = `SELECT id FROM merchants WHERE id = $1 FOR KEY SHARE NOWAIT`
)

// platformMerchantIntegFailingAudit writes the audit row on tx.Raw and then
// fails, proving that both the status update and the audit row roll back.
type platformMerchantIntegFailingAudit struct{ *pgstore.AuditEventsRepo }

func (a platformMerchantIntegFailingAudit) Append(
	ctx context.Context,
	tx application.Tx,
	event domain.AuditEvent,
) (domain.AuditEvent, error) {
	if _, err := a.AuditEventsRepo.Append(ctx, tx, event); err != nil {
		return domain.AuditEvent{}, err
	}
	return domain.AuditEvent{}, errRollbackOnPurpose
}

func platformMerchantIntegPrincipal(t *testing.T, now time.Time) domain.Principal {
	t.Helper()
	p, err := domain.NewPlatformPrincipal(domain.PlatformStaff{
		UserID: uuid.New(),
		Role:   domain.PlatformAdmin,
	}, now)
	if err != nil {
		t.Fatalf("NewPlatformPrincipal: %v", err)
	}
	return p.WithRequestID(platformMerchantIntegRequestID)
}

func platformMerchantIntegUseCases(pool *pgxpool.Pool, audit application.AuditLog, now time.Time) (
	*application.ApproveMerchantUseCase,
	*application.SuspendMerchantUseCase,
	*application.ReactivateMerchantUseCase,
) {
	tx := pgstore.NewPlatformMerchantTransitionTransactor(pool)
	ids := application.UUIDGen{}
	clock := integrationFixedClock{now: now}
	return application.NewApproveMerchantUseCase(application.ApproveMerchantDeps{
			Transactor: tx, Audit: audit, IDs: ids, Clock: clock,
		}),
		application.NewSuspendMerchantUseCase(application.SuspendMerchantDeps{
			Transactor: tx, Audit: audit, IDs: ids, Clock: clock,
		}),
		application.NewReactivateMerchantUseCase(application.ReactivateMerchantDeps{
			Transactor: tx, Audit: audit, IDs: ids, Clock: clock,
		})
}

func platformMerchantIntegLoad(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id uuid.UUID) domain.Merchant {
	t.Helper()
	merchants, _ := pgstore.New(pool).Repos()
	m, err := merchants.GetByID(ctx, id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	return m
}

func platformMerchantIntegCountAction(
	ctx context.Context,
	t *testing.T,
	pool *pgxpool.Pool,
	merchantID uuid.UUID,
	action string,
) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, platformMerchantIntegActionSQL, merchantID.String(), action).Scan(&n); err != nil {
		t.Fatalf("count %s audit rows: %v", action, err)
	}
	return n
}

func platformMerchantIntegEvent(
	ctx context.Context,
	t *testing.T,
	audit *pgstore.AuditEventsRepo,
	merchantID uuid.UUID,
	action string,
) domain.AuditEvent {
	t.Helper()
	events, err := audit.ListByMerchant(ctx, merchantID, application.AuditListFilter{Action: action, Limit: 10})
	if err != nil {
		t.Fatalf("ListByMerchant(%s): %v", action, err)
	}
	if len(events) != 1 {
		t.Fatalf("events for %s = %d, want 1", action, len(events))
	}
	return events[0]
}

func TestIntegration_PlatformMerchantTransition_LifecyclePersistsWithAudit(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	audit := pgstore.NewAuditEventsRepo(pool)
	merchant := createMerchant(ctx, t, pool)

	tApprove := testNow()
	tSuspend := tApprove.Add(time.Minute)
	tReactivate := tSuspend.Add(time.Minute)
	caller := platformMerchantIntegPrincipal(t, tApprove)
	wantActor, err := caller.Actor()
	if err != nil {
		t.Fatalf("caller.Actor: %v", err)
	}

	approve, _, _ := platformMerchantIntegUseCases(pool, audit, tApprove)
	approved, err := approve.Execute(ctx, application.ApproveMerchantInput{Principal: caller, MerchantID: merchant.ID})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	stored := platformMerchantIntegLoad(ctx, t, pool, merchant.ID)
	requireEqual(t, "approved merchant", stored, approved)
	if stored.Status != domain.MerchantActive || stored.ApprovedAt == nil || !stored.ApprovedAt.UTC().Equal(tApprove) {
		t.Fatalf("approved stored = %+v", stored)
	}
	approvedEvent := platformMerchantIntegEvent(ctx, t, audit, merchant.ID, application.ActionMerchantApproved)
	if approvedEvent.EntityType != application.MerchantEntityType ||
		approvedEvent.EntityID != merchant.ID.String() ||
		approvedEvent.Actor != wantActor ||
		approvedEvent.Data["previous_status"] != string(domain.MerchantPending) ||
		approvedEvent.Data["status"] != string(domain.MerchantActive) {
		t.Fatalf("approved event = %+v", approvedEvent)
	}

	_, suspend, _ := platformMerchantIntegUseCases(pool, audit, tSuspend)
	suspended, err := suspend.Execute(ctx, application.SuspendMerchantInput{
		Principal:  caller,
		MerchantID: merchant.ID,
		Reason:     platformMerchantIntegReason,
	})
	if err != nil {
		t.Fatalf("suspend: %v", err)
	}
	stored = platformMerchantIntegLoad(ctx, t, pool, merchant.ID)
	requireEqual(t, "suspended merchant", stored, suspended)
	if stored.Status != domain.MerchantSuspended || stored.ApprovedAt == nil || !stored.ApprovedAt.UTC().Equal(tApprove) || !stored.UpdatedAt.UTC().Equal(tSuspend) {
		t.Fatalf("suspended stored = %+v", stored)
	}
	suspendedEvent := platformMerchantIntegEvent(ctx, t, audit, merchant.ID, application.ActionMerchantSuspended)
	if suspendedEvent.EntityType != application.MerchantEntityType ||
		suspendedEvent.EntityID != merchant.ID.String() ||
		suspendedEvent.Actor != wantActor ||
		suspendedEvent.Data["previous_status"] != string(domain.MerchantActive) ||
		suspendedEvent.Data["status"] != string(domain.MerchantSuspended) ||
		suspendedEvent.Data["reason"] != platformMerchantIntegTrimmed {
		t.Fatalf("suspended event = %+v", suspendedEvent)
	}

	_, _, reactivate := platformMerchantIntegUseCases(pool, audit, tReactivate)
	reactivated, err := reactivate.Execute(ctx, application.ReactivateMerchantInput{Principal: caller, MerchantID: merchant.ID})
	if err != nil {
		t.Fatalf("reactivate: %v", err)
	}
	stored = platformMerchantIntegLoad(ctx, t, pool, merchant.ID)
	requireEqual(t, "reactivated merchant", stored, reactivated)
	if stored.Status != domain.MerchantActive || stored.ApprovedAt == nil || !stored.ApprovedAt.UTC().Equal(tApprove) || !stored.UpdatedAt.UTC().Equal(tReactivate) {
		t.Fatalf("reactivated stored = %+v", stored)
	}
	reactivatedEvent := platformMerchantIntegEvent(ctx, t, audit, merchant.ID, application.ActionMerchantReactivated)
	if reactivatedEvent.EntityType != application.MerchantEntityType ||
		reactivatedEvent.EntityID != merchant.ID.String() ||
		reactivatedEvent.Actor != wantActor ||
		reactivatedEvent.Data["previous_status"] != string(domain.MerchantSuspended) ||
		reactivatedEvent.Data["status"] != string(domain.MerchantActive) {
		t.Fatalf("reactivated event = %+v", reactivatedEvent)
	}

	if err := domain.VerifyAuditChain(loadAuditChain(ctx, t, pool)); err != nil {
		t.Fatalf("VerifyAuditChain: %v", err)
	}
}

func TestIntegration_PlatformMerchantTransition_WrongStatusAndUnknownWriteNothing(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	audit := pgstore.NewAuditEventsRepo(pool)
	pending := createMerchant(ctx, t, pool)
	now := testNow()
	caller := platformMerchantIntegPrincipal(t, now)
	approve, suspend, reactivate := platformMerchantIntegUseCases(pool, audit, now)

	_, err := suspend.Execute(ctx, application.SuspendMerchantInput{Principal: caller, MerchantID: pending.ID})
	requireErrorIs(t, "suspend pending", err, domain.ErrInvalidStatusTransition)
	_, err = reactivate.Execute(ctx, application.ReactivateMerchantInput{Principal: caller, MerchantID: pending.ID})
	requireErrorIs(t, "reactivate pending", err, domain.ErrInvalidStatusTransition)
	requireEqual(t, "pending merchant", platformMerchantIntegLoad(ctx, t, pool, pending.ID), pending)
	if n := countRows(ctx, t, pool, platformMerchantIntegEventsSQL, pending.ID.String()); n != 0 {
		t.Fatalf("events after refused transitions on pending = %d, want 0", n)
	}

	active, err := approve.Execute(ctx, application.ApproveMerchantInput{Principal: caller, MerchantID: pending.ID})
	if err != nil {
		t.Fatalf("approve pending: %v", err)
	}
	_, err = approve.Execute(ctx, application.ApproveMerchantInput{Principal: caller, MerchantID: active.ID})
	requireErrorIs(t, "approve already active", err, domain.ErrInvalidStatusTransition)
	_, err = reactivate.Execute(ctx, application.ReactivateMerchantInput{Principal: caller, MerchantID: active.ID})
	requireErrorIs(t, "reactivate active", err, domain.ErrInvalidStatusTransition)
	requireEqual(t, "active merchant", platformMerchantIntegLoad(ctx, t, pool, active.ID), active)
	if n := countRows(ctx, t, pool, platformMerchantIntegEventsSQL, active.ID.String()); n != 1 {
		t.Fatalf("events after refused transitions on active = %d, want 1", n)
	}

	suspended, err := suspend.Execute(ctx, application.SuspendMerchantInput{Principal: caller, MerchantID: active.ID})
	if err != nil {
		t.Fatalf("suspend active: %v", err)
	}
	_, err = suspend.Execute(ctx, application.SuspendMerchantInput{Principal: caller, MerchantID: suspended.ID})
	requireErrorIs(t, "suspend already suspended", err, domain.ErrInvalidStatusTransition)
	_, err = approve.Execute(ctx, application.ApproveMerchantInput{Principal: caller, MerchantID: suspended.ID})
	requireErrorIs(t, "approve suspended", err, domain.ErrInvalidStatusTransition)
	requireEqual(t, "suspended merchant", platformMerchantIntegLoad(ctx, t, pool, suspended.ID), suspended)
	if n := countRows(ctx, t, pool, platformMerchantIntegEventsSQL, suspended.ID.String()); n != 2 {
		t.Fatalf("events after refused transitions on suspended = %d, want 2", n)
	}

	unknownID := uuid.New()
	_, err = approve.Execute(ctx, application.ApproveMerchantInput{Principal: caller, MerchantID: unknownID})
	requireErrorIs(t, "approve unknown", err, domain.ErrMerchantNotFound)
	_, err = suspend.Execute(ctx, application.SuspendMerchantInput{Principal: caller, MerchantID: unknownID})
	requireErrorIs(t, "suspend unknown", err, domain.ErrMerchantNotFound)
	_, err = reactivate.Execute(ctx, application.ReactivateMerchantInput{Principal: caller, MerchantID: unknownID})
	requireErrorIs(t, "reactivate unknown", err, domain.ErrMerchantNotFound)
	if n := countRows(ctx, t, pool, platformMerchantIntegEventsSQL, unknownID.String()); n != 0 {
		t.Fatalf("events for unknown merchant = %d, want 0", n)
	}
}

func TestIntegration_PlatformMerchantTransition_AuditFailureRollsBackStatus(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	realAudit := pgstore.NewAuditEventsRepo(pool)
	failingAudit := platformMerchantIntegFailingAudit{realAudit}
	merchant := createMerchant(ctx, t, pool)
	now := testNow()
	caller := platformMerchantIntegPrincipal(t, now)

	failApprove, _, _ := platformMerchantIntegUseCases(pool, failingAudit, now)
	_, err := failApprove.Execute(ctx, application.ApproveMerchantInput{Principal: caller, MerchantID: merchant.ID})
	requireErrorIs(t, "approve with failing audit", err, errRollbackOnPurpose)
	requireEqual(t, "merchant after failed approve", platformMerchantIntegLoad(ctx, t, pool, merchant.ID), merchant)
	if n := countRows(ctx, t, pool, platformMerchantIntegEventsSQL, merchant.ID.String()); n != 0 {
		t.Fatalf("events after failed approve = %d, want 0", n)
	}

	approve, _, _ := platformMerchantIntegUseCases(pool, realAudit, now)
	active, err := approve.Execute(ctx, application.ApproveMerchantInput{Principal: caller, MerchantID: merchant.ID})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}

	_, failSuspend, _ := platformMerchantIntegUseCases(pool, failingAudit, now.Add(time.Minute))
	_, err = failSuspend.Execute(ctx, application.SuspendMerchantInput{Principal: caller, MerchantID: merchant.ID, Reason: platformMerchantIntegReason})
	requireErrorIs(t, "suspend with failing audit", err, errRollbackOnPurpose)
	requireEqual(t, "merchant after failed suspend", platformMerchantIntegLoad(ctx, t, pool, merchant.ID), active)
	if n := countRows(ctx, t, pool, platformMerchantIntegEventsSQL, merchant.ID.String()); n != 1 {
		t.Fatalf("events after failed suspend = %d, want 1", n)
	}

	_, suspend, _ := platformMerchantIntegUseCases(pool, realAudit, now.Add(time.Minute))
	suspended, err := suspend.Execute(ctx, application.SuspendMerchantInput{Principal: caller, MerchantID: merchant.ID})
	if err != nil {
		t.Fatalf("suspend: %v", err)
	}

	_, _, failReactivate := platformMerchantIntegUseCases(pool, failingAudit, now.Add(2*time.Minute))
	_, err = failReactivate.Execute(ctx, application.ReactivateMerchantInput{Principal: caller, MerchantID: merchant.ID})
	requireErrorIs(t, "reactivate with failing audit", err, errRollbackOnPurpose)
	requireEqual(t, "merchant after failed reactivate", platformMerchantIntegLoad(ctx, t, pool, merchant.ID), suspended)
	if n := countRows(ctx, t, pool, platformMerchantIntegEventsSQL, merchant.ID.String()); n != 2 {
		t.Fatalf("events after failed reactivate = %d, want 2", n)
	}
}

func TestIntegration_PlatformMerchantTransition_ConcurrentSuspendsHaveOneWinner(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	audit := pgstore.NewAuditEventsRepo(pool)
	merchant := createMerchant(ctx, t, pool)
	now := testNow()
	caller := platformMerchantIntegPrincipal(t, now)

	approve, _, _ := platformMerchantIntegUseCases(pool, audit, now)
	if _, err := approve.Execute(ctx, application.ApproveMerchantInput{Principal: caller, MerchantID: merchant.ID}); err != nil {
		t.Fatalf("approve: %v", err)
	}

	_, suspendA, _ := platformMerchantIntegUseCases(pool, audit, now.Add(time.Second))
	_, suspendB, _ := platformMerchantIntegUseCases(pool, audit, now.Add(2*time.Second))

	var errA, errB error
	releaseTogether(
		func() {
			_, errA = suspendA.Execute(ctx, application.SuspendMerchantInput{
				Principal: caller, MerchantID: merchant.ID, Reason: platformMerchantIntegReason,
			})
		},
		func() {
			_, errB = suspendB.Execute(ctx, application.SuspendMerchantInput{
				Principal: caller, MerchantID: merchant.ID, Reason: platformMerchantIntegReason,
			})
		},
	)
	requireNoDeadlock(t, errA)
	requireNoDeadlock(t, errB)

	switch {
	case errA == nil:
		requireErrorIs(t, "losing suspend B", errB, domain.ErrInvalidStatusTransition)
	case errB == nil:
		requireErrorIs(t, "losing suspend A", errA, domain.ErrInvalidStatusTransition)
	default:
		t.Fatalf("expected one winner: errA=%v errB=%v", errA, errB)
	}
	if !errors.Is(errA, domain.ErrInvalidStatusTransition) && !errors.Is(errB, domain.ErrInvalidStatusTransition) {
		t.Fatalf("expected one ErrInvalidStatusTransition: errA=%v errB=%v", errA, errB)
	}

	stored := platformMerchantIntegLoad(ctx, t, pool, merchant.ID)
	if stored.Status != domain.MerchantSuspended {
		t.Fatalf("status = %s, want suspended", stored.Status)
	}
	if n := platformMerchantIntegCountAction(ctx, t, pool, merchant.ID, application.ActionMerchantSuspended); n != 1 {
		t.Fatalf("merchant.suspended audit rows = %d, want 1", n)
	}
	if err := domain.VerifyAuditChain(loadAuditChain(ctx, t, pool)); err != nil {
		t.Fatalf("VerifyAuditChain: %v", err)
	}
}

func platformMerchantIntegProbeLock(
	ctx context.Context,
	conn *pgxpool.Conn,
	query string,
	merchantID uuid.UUID,
) (uuid.UUID, error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return uuid.Nil, fmt.Errorf("begin probe tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var got uuid.UUID
	if err := tx.QueryRow(ctx, query, merchantID).Scan(&got); err != nil {
		return uuid.Nil, err
	}
	return got, nil
}

func TestIntegration_PlatformMerchantTransition_LockByIDTakesForNoKeyUpdate(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)
	transactor := pgstore.NewPlatformMerchantTransitionTransactor(pool)

	err := transactor.InPlatformMerchantTransitionTx(ctx, func(ctx context.Context, tx application.PlatformMerchantTransitionTx) error {
		locked, err := tx.Merchants.LockByID(ctx, merchant.ID)
		if err != nil {
			return fmt.Errorf("LockByID: %w", err)
		}
		if locked.ID != merchant.ID {
			return fmt.Errorf("LockByID id = %s, want %s", locked.ID, merchant.ID)
		}

		conn, err := pool.Acquire(ctx)
		if err != nil {
			return fmt.Errorf("acquire second connection: %w", err)
		}
		defer conn.Release()

		_, err = platformMerchantIntegProbeLock(ctx, conn, platformMerchantProbeNoKeyUpdateSQL, merchant.ID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != platformMerchantSQLStateLockNotAvailable {
			return fmt.Errorf("FOR NO KEY UPDATE NOWAIT err = %v, want SQLSTATE %s", err, platformMerchantSQLStateLockNotAvailable)
		}

		gotID, err := platformMerchantIntegProbeLock(ctx, conn, platformMerchantProbeKeyShareSQL, merchant.ID)
		if err != nil {
			return fmt.Errorf("FOR KEY SHARE NOWAIT: %w", err)
		}
		if gotID != merchant.ID {
			return fmt.Errorf("FOR KEY SHARE NOWAIT id = %s, want %s", gotID, merchant.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("verify row lock: %v", err)
	}
}
