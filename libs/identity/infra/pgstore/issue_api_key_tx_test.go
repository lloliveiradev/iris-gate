package pgstore_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

var errIssueKeyTxBoom = errors.New("issue key tx failed")

type issueKeyStubPgTx struct {
	closed     bool
	committed  int
	rolledBack int
}

func (t *issueKeyStubPgTx) Begin(context.Context) (pgx.Tx, error) {
	return nil, errors.New("nested tx unused")
}

func (t *issueKeyStubPgTx) Commit(context.Context) error {
	if t.closed {
		return pgx.ErrTxClosed
	}
	t.closed = true
	t.committed++
	return nil
}

func (t *issueKeyStubPgTx) Rollback(context.Context) error {
	if t.closed {
		return pgx.ErrTxClosed
	}
	t.closed = true
	t.rolledBack++
	return nil
}

func (t *issueKeyStubPgTx) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	return 0, errors.New("unused")
}

func (t *issueKeyStubPgTx) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }

func (t *issueKeyStubPgTx) LargeObjects() pgx.LargeObjects { return pgx.LargeObjects{} }

func (t *issueKeyStubPgTx) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	return nil, errors.New("unused")
}

func (t *issueKeyStubPgTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (t *issueKeyStubPgTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unused")
}

func (t *issueKeyStubPgTx) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

func (t *issueKeyStubPgTx) Conn() *pgx.Conn { return nil }

type issueKeyTxBeginnerStub struct {
	tx      *issueKeyStubPgTx
	gotOpts pgx.TxOptions
	err     error
}

func (b *issueKeyTxBeginnerStub) BeginTx(_ context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	b.gotOpts = opts
	if b.err != nil {
		return nil, b.err
	}
	return b.tx, nil
}

func TestIssueAPIKeyTransactor_CommitsAndRollsBackAtReadCommitted(t *testing.T) {
	t.Parallel()

	t.Run("commits on nil and passes Raw pgx.Tx at READ COMMITTED", func(t *testing.T) {
		t.Parallel()
		pgTx := &issueKeyStubPgTx{}
		beginner := &issueKeyTxBeginnerStub{tx: pgTx}
		transactor := pgstore.NewIssueAPIKeyTransactor(beginner)

		err := transactor.InIssueAPIKeyTx(t.Context(), func(_ context.Context, tx application.IssueAPIKeyTx) error {
			if tx.Merchants == nil || tx.Keys == nil {
				t.Fatal("expected Merchants and Keys bound to transaction")
			}
			if tx.Raw != pgTx {
				t.Fatal("tx.Raw is not the opened pgx.Tx")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("InIssueAPIKeyTx: %v", err)
		}
		if beginner.gotOpts.IsoLevel != pgx.ReadCommitted {
			t.Fatalf("IsoLevel = %q, want %q", beginner.gotOpts.IsoLevel, pgx.ReadCommitted)
		}
		if pgTx.committed != 1 || pgTx.rolledBack != 0 {
			t.Fatalf("committed=%d rolledBack=%d, want 1 and 0", pgTx.committed, pgTx.rolledBack)
		}
	})

	t.Run("rolls back on callback error", func(t *testing.T) {
		t.Parallel()
		pgTx := &issueKeyStubPgTx{}
		beginner := &issueKeyTxBeginnerStub{tx: pgTx}
		transactor := pgstore.NewIssueAPIKeyTransactor(beginner)

		err := transactor.InIssueAPIKeyTx(t.Context(), func(context.Context, application.IssueAPIKeyTx) error {
			return errIssueKeyTxBoom
		})
		if !errors.Is(err, errIssueKeyTxBoom) {
			t.Fatalf("err = %v, want %v", err, errIssueKeyTxBoom)
		}
		if pgTx.committed != 0 || pgTx.rolledBack != 1 {
			t.Fatalf("committed=%d rolledBack=%d, want 0 and 1", pgTx.committed, pgTx.rolledBack)
		}
	})
}
