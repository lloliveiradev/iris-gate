package pgstore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Fake ids of the session-lock tests.
var (
	lockTestUserID   = uuid.MustParse("00000000-0000-4000-8000-00000000a001")
	lockTestFamilyID = uuid.MustParse("00000000-0000-4000-8000-00000000a002")
)

const lockTestTokenHash = "fixture-lock-token-hash"

// sqlCall is one statement a repository sent, reduced to what the lock order
// depends on.
type sqlCall struct {
	sql string
	key int64 // the advisory lock key, or 0
}

// recordingTx is a pgx.Tx that records statements. The embedded nil Tx makes
// any method the repository should not call panic.
type recordingTx struct {
	pgx.Tx
	calls []sqlCall
	// ownerFound makes the owner lookup of GetByTokenHashForUpdate find the
	// token; the locked read always answers no rows.
	ownerFound bool
}

func (r *recordingTx) record(sql string, args []any) {
	call := sqlCall{sql: strings.Join(strings.Fields(sql), " ")}
	if strings.Contains(sql, "pg_advisory_xact_lock") {
		call.key, _ = args[0].(int64)
	}
	r.calls = append(r.calls, call)
}

func (r *recordingTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	r.record(sql, args)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (r *recordingTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	r.record(sql, args)
	if r.ownerFound && !strings.Contains(sql, "FOR UPDATE") {
		return ownerRow{}
	}
	return noRows{}
}

type ownerRow struct{}

func (ownerRow) Scan(dest ...any) error {
	*dest[0].(*uuid.UUID) = lockTestUserID
	*dest[1].(*uuid.UUID) = lockTestFamilyID
	return nil
}

type noRows struct{}

func (noRows) Scan(...any) error { return pgx.ErrNoRows }

// notATxDB is a DBTX that can neither begin nor be a transaction.
type notATxDB struct{ DBTX }

var (
	userShared      = sqlCall{sql: lockSharedSQL, key: advisoryLockKey(userLockNamespace, lockTestUserID)}
	userExclusive   = sqlCall{sql: lockExclusiveSQL, key: advisoryLockKey(userLockNamespace, lockTestUserID)}
	familyExclusive = sqlCall{sql: lockExclusiveSQL, key: advisoryLockKey(familyLockNamespace, lockTestFamilyID)}
)

// statementsOf keeps the lock calls whole and reduces every other statement
// to its first words, enough to check the order.
func statementsOf(calls []sqlCall) []sqlCall {
	out := make([]sqlCall, 0, len(calls))
	for _, c := range calls {
		if c.key == 0 {
			c.sql = strings.Join(strings.Fields(c.sql)[:2], " ")
		}
		out = append(out, c)
	}
	return out
}

// TestRefreshTokens_SessionLockOrder checks the fixed hierarchy every session
// mutation follows: user lock, then family lock, then the row statement.
func TestRefreshTokens_SessionLockOrder(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		run  func(*RefreshTokensRepo) error
		want []sqlCall
	}{
		{
			name: "rotation read",
			run: func(r *RefreshTokensRepo) error {
				_, err := r.GetByTokenHashForUpdate(context.Background(), lockTestTokenHash)
				if errors.Is(err, domain.ErrRefreshTokenNotFound) {
					return nil // the fake has no row for the locked read
				}
				return err
			},
			want: []sqlCall{{sql: "SELECT user_id,"}, userShared, familyExclusive, {sql: "SELECT id,"}},
		},
		{
			name: "switch liveness read",
			run: func(r *RefreshTokensRepo) error {
				_, err := r.GetLiveByFamilyForUpdate(context.Background(), lockTestUserID, lockTestFamilyID)
				if errors.Is(err, domain.ErrRefreshTokenNotFound) {
					return nil // the fake has no row for the locked read
				}
				return err
			},
			want: []sqlCall{userShared, familyExclusive, {sql: "SELECT id,"}},
		},
		{
			name: "family revocation",
			run: func(r *RefreshTokensRepo) error {
				return r.RevokeFamily(context.Background(), lockTestUserID, lockTestFamilyID, at)
			},
			want: []sqlCall{userShared, familyExclusive, {sql: "UPDATE refresh_tokens"}},
		},
		{
			name: "user revocation",
			run: func(r *RefreshTokensRepo) error {
				return r.RevokeAllByUser(context.Background(), lockTestUserID, at)
			},
			want: []sqlCall{userExclusive, {sql: "UPDATE refresh_tokens"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tx := &recordingTx{ownerFound: true}
			if err := tt.run(NewRefreshTokensRepo(tx)); err != nil {
				t.Fatalf("err = %v", err)
			}
			if got := statementsOf(tx.calls); !slices.Equal(got, tt.want) {
				t.Errorf("statements = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// An unknown token takes no lock.
func TestRefreshTokens_UnknownTokenTakesNoLock(t *testing.T) {
	t.Parallel()
	tx := &recordingTx{}
	_, err := NewRefreshTokensRepo(tx).GetByTokenHashForUpdate(context.Background(), lockTestTokenHash)
	if !errors.Is(err, domain.ErrRefreshTokenNotFound) {
		t.Fatalf("err = %v, want ErrRefreshTokenNotFound", err)
	}
	if len(tx.calls) != 1 {
		t.Errorf("statements = %+v, want the owner lookup only", tx.calls)
	}
}

// A transaction-scoped lock outside a transaction would be released at once,
// so the repository refuses instead of running unlocked.
func TestRefreshTokens_SessionLocksNeedATransaction(t *testing.T) {
	t.Parallel()
	repo := NewRefreshTokensRepo(notATxDB{})
	ctx := context.Background()
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	if _, err := repo.GetByTokenHashForUpdate(ctx, lockTestTokenHash); !errors.Is(err, errSessionLockNeedsTx) {
		t.Errorf("GetByTokenHashForUpdate err = %v", err)
	}
	if _, err := repo.GetLiveByFamilyForUpdate(ctx, lockTestUserID, lockTestFamilyID); !errors.Is(err, errSessionLockNeedsTx) {
		t.Errorf("GetLiveByFamilyForUpdate err = %v", err)
	}
	if err := repo.RevokeFamily(ctx, lockTestUserID, lockTestFamilyID, at); !errors.Is(err, errSessionLockNeedsTx) {
		t.Errorf("RevokeFamily err = %v", err)
	}
	if err := repo.RevokeAllByUser(ctx, lockTestUserID, at); !errors.Is(err, errSessionLockNeedsTx) {
		t.Errorf("RevokeAllByUser err = %v", err)
	}
}

// The key is stable and keeps namespaces and ids apart.
func TestAdvisoryLockKey(t *testing.T) {
	t.Parallel()
	user := advisoryLockKey(userLockNamespace, lockTestUserID)
	if again := advisoryLockKey(userLockNamespace, lockTestUserID); again != user {
		t.Errorf("key changed between calls: %d, %d", user, again)
	}
	if family := advisoryLockKey(familyLockNamespace, lockTestUserID); family == user {
		t.Error("a user and a family with the same id share a lock key")
	}
	if other := advisoryLockKey(userLockNamespace, lockTestFamilyID); other == user {
		t.Error("two users share a lock key")
	}
}
