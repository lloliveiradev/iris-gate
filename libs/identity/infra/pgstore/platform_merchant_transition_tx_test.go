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
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

const (
	platformMerchantTxTestLegalName = "Fixture Merchant SA"
	platformMerchantTxTestDocument  = "98765432000110"
	platformMerchantTxTestEmail     = "merchant@example.com"
	platformMerchantTxTestReason    = "risk review"
	platformMerchantTxOneRowTag     = "UPDATE 1"
	platformMerchantTxZeroRowsTag   = "UPDATE 0"
	platformMerchantTxTwoRowsTag    = "UPDATE 2"
)

var (
	platformMerchantTxNow      = time.Date(2026, 12, 24, 15, 30, 0, 0, time.UTC)
	platformMerchantTxCreated  = platformMerchantTxNow.Add(-24 * time.Hour)
	errPlatformMerchantTxAudit = errors.New("platform merchant tx audit failed")
)

type platformMerchantRowStub struct {
	merchant domain.Merchant
	err      error
}

func (r platformMerchantRowStub) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*uuid.UUID) = r.merchant.ID
	*dest[1].(*string) = r.merchant.LegalName
	*dest[2].(*string) = r.merchant.Document
	*dest[3].(*string) = r.merchant.ContactEmail
	*dest[4].(*string) = string(r.merchant.Status)
	*dest[5].(*string) = string(r.merchant.Onboarding)
	*dest[6].(**time.Time) = r.merchant.ApprovedAt
	*dest[7].(*time.Time) = r.merchant.CreatedAt
	*dest[8].(*time.Time) = r.merchant.UpdatedAt
	return nil
}

type platformMerchantSQLCall struct {
	sql  string
	args []any
}

type platformMerchantStubPgTx struct {
	pgx.Tx
	calls      []platformMerchantSQLCall
	row        platformMerchantRowStub
	updateTag  string
	execErr    error
	closed     bool
	committed  int
	rolledBack int
}

func (tx *platformMerchantStubPgTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.calls = append(tx.calls, platformMerchantSQLCall{sql: sql, args: args})
	if tx.execErr != nil {
		return pgconn.CommandTag{}, tx.execErr
	}
	tag := tx.updateTag
	if tag == "" {
		tag = platformMerchantTxOneRowTag
	}
	return pgconn.NewCommandTag(tag), nil
}

func (tx *platformMerchantStubPgTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	tx.calls = append(tx.calls, platformMerchantSQLCall{sql: sql, args: args})
	return tx.row
}

func (tx *platformMerchantStubPgTx) Commit(context.Context) error {
	if tx.closed {
		return pgx.ErrTxClosed
	}
	tx.closed = true
	tx.committed++
	return nil
}

func (tx *platformMerchantStubPgTx) Rollback(context.Context) error {
	if tx.closed {
		return pgx.ErrTxClosed
	}
	tx.closed = true
	tx.rolledBack++
	return nil
}

type platformMerchantBeginnerStub struct {
	tx      *platformMerchantStubPgTx
	gotOpts pgx.TxOptions
}

func (b *platformMerchantBeginnerStub) BeginTx(_ context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	b.gotOpts = opts
	return b.tx, nil
}

type platformMerchantAuditStub struct {
	calls int
	err   error
}

func (a *platformMerchantAuditStub) Append(_ context.Context, tx application.Tx, e domain.AuditEvent) (domain.AuditEvent, error) {
	open, ok := tx.(*platformMerchantStubPgTx)
	if !ok || open.closed {
		return domain.AuditEvent{}, application.ErrAuditTxRequired
	}
	a.calls++
	if a.err != nil {
		return domain.AuditEvent{}, a.err
	}
	return e, nil
}

func (a *platformMerchantAuditStub) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, errors.New("unexpected ListByMerchant call")
}

func platformMerchantTxPrincipal(t *testing.T) domain.Principal {
	t.Helper()
	p, err := domain.NewPlatformPrincipal(domain.PlatformStaff{
		UserID: uuid.New(),
		Role:   domain.PlatformAdmin,
	}, platformMerchantTxNow)
	if err != nil {
		t.Fatalf("NewPlatformPrincipal: %v", err)
	}
	return p
}

func platformMerchantTxFixture(status domain.MerchantStatus, approvedAt *time.Time) domain.Merchant {
	return domain.Merchant{
		ID:           uuid.New(),
		LegalName:    platformMerchantTxTestLegalName,
		Document:     platformMerchantTxTestDocument,
		ContactEmail: platformMerchantTxTestEmail,
		Status:       status,
		Onboarding:   domain.MerchantSelfSignup,
		ApprovedAt:   approvedAt,
		CreatedAt:    platformMerchantTxCreated,
		UpdatedAt:    platformMerchantTxCreated,
	}
}

func TestPlatformMerchantTransitionTransactor_ReadCommittedAndStatementOrder(t *testing.T) {
	t.Parallel()
	merchant := platformMerchantTxFixture(domain.MerchantPending, nil)
	pgTx := &platformMerchantStubPgTx{row: platformMerchantRowStub{merchant: merchant}}
	beginner := &platformMerchantBeginnerStub{tx: pgTx}
	audit := &platformMerchantAuditStub{}
	uc := application.NewApproveMerchantUseCase(application.ApproveMerchantDeps{
		Transactor: pgstore.NewPlatformMerchantTransitionTransactor(beginner),
		Audit:      audit,
		IDs:        application.UUIDGen{},
		Clock:      unitClock{now: platformMerchantTxNow},
	})

	got, err := uc.Execute(t.Context(), application.ApproveMerchantInput{
		Principal:  platformMerchantTxPrincipal(t),
		MerchantID: merchant.ID,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if beginner.gotOpts.IsoLevel != pgx.ReadCommitted {
		t.Fatalf("IsoLevel = %q, want %q", beginner.gotOpts.IsoLevel, pgx.ReadCommitted)
	}
	if got.Status != domain.MerchantActive || got.ApprovedAt == nil || !got.ApprovedAt.Equal(platformMerchantTxNow) {
		t.Fatalf("got = %+v", got)
	}
	if len(pgTx.calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(pgTx.calls))
	}
	if !strings.HasSuffix(pgTx.calls[0].sql, "FROM merchants WHERE id = $1 FOR NO KEY UPDATE") {
		t.Errorf("first SQL = %q", pgTx.calls[0].sql)
	}
	if !strings.Contains(pgTx.calls[1].sql, "UPDATE merchants SET status = $2, approved_at = $3, updated_at = $4 WHERE id = $1") {
		t.Errorf("second SQL = %q", pgTx.calls[1].sql)
	}
	if pgTx.calls[1].args[0] != merchant.ID || pgTx.calls[1].args[1] != string(domain.MerchantActive) {
		t.Errorf("update args = %v", pgTx.calls[1].args)
	}
	if pgTx.committed != 1 || pgTx.rolledBack != 0 || audit.calls != 1 {
		t.Fatalf("committed=%d rolledBack=%d audit=%d", pgTx.committed, pgTx.rolledBack, audit.calls)
	}
}

func TestPlatformMerchantTransitionTransactor_RollsBackOnBadRowCountAndErrors(t *testing.T) {
	t.Parallel()
	approvedAt := platformMerchantTxNow.Add(-time.Hour)
	merchant := platformMerchantTxFixture(domain.MerchantActive, &approvedAt)

	for name, tc := range map[string]struct {
		rowErr    error
		updateTag string
		auditErr  error
		wantAudit int
	}{
		"missing row":        {rowErr: pgx.ErrNoRows, wantAudit: 0},
		"zero rows updated":  {updateTag: platformMerchantTxZeroRowsTag, wantAudit: 0},
		"two rows updated":   {updateTag: platformMerchantTxTwoRowsTag, wantAudit: 0},
		"audit append fails": {updateTag: platformMerchantTxOneRowTag, auditErr: errPlatformMerchantTxAudit, wantAudit: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pgTx := &platformMerchantStubPgTx{
				row:       platformMerchantRowStub{merchant: merchant, err: tc.rowErr},
				updateTag: tc.updateTag,
			}
			beginner := &platformMerchantBeginnerStub{tx: pgTx}
			audit := &platformMerchantAuditStub{err: tc.auditErr}
			uc := application.NewSuspendMerchantUseCase(application.SuspendMerchantDeps{
				Transactor: pgstore.NewPlatformMerchantTransitionTransactor(beginner),
				Audit:      audit,
				IDs:        application.UUIDGen{},
				Clock:      unitClock{now: platformMerchantTxNow},
			})

			_, err := uc.Execute(t.Context(), application.SuspendMerchantInput{
				Principal:  platformMerchantTxPrincipal(t),
				MerchantID: merchant.ID,
				Reason:     platformMerchantTxTestReason,
			})
			if err == nil {
				t.Fatal("expected error")
			}
			if tc.rowErr != nil && !errors.Is(err, domain.ErrMerchantNotFound) {
				t.Errorf("err = %v, want ErrMerchantNotFound", err)
			}
			if tc.auditErr != nil && !errors.Is(err, tc.auditErr) {
				t.Errorf("err = %v, want %v", err, tc.auditErr)
			}
			if pgTx.committed != 0 || pgTx.rolledBack != 1 || audit.calls != tc.wantAudit {
				t.Fatalf("committed=%d rolledBack=%d audit=%d", pgTx.committed, pgTx.rolledBack, audit.calls)
			}
		})
	}
}
