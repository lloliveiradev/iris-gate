package pgstore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// existsRow scans one EXISTS result.
type existsRow struct{ exists bool }

func (r existsRow) Scan(dest ...any) error {
	*dest[0].(*bool) = r.exists
	return nil
}

func TestLockPlatformAdmins_LocksThenChecksForAnAdmin(t *testing.T) {
	t.Parallel()
	for _, want := range []bool{true, false} {
		stub := &stubTx{row: existsRow{exists: want}}
		got, err := NewPlatformStaffRepo(stub).LockPlatformAdmins(context.Background())
		if err != nil || got != want {
			t.Fatalf("LockPlatformAdmins = %t, %v; want %t", got, err, want)
		}
		if len(stub.calls) != 2 {
			t.Fatalf("statements = %d, want the lock and then the check", len(stub.calls))
		}
		lockSQL := strings.Join(strings.Fields(stub.calls[0].sql), " ")
		if lockSQL != strings.Join(strings.Fields(lockExclusiveSQL), " ") {
			t.Fatalf("first statement = %q, want the transaction advisory lock", lockSQL)
		}
		key, ok := stub.calls[0].args[0].(int64)
		if !ok || key != advisoryLockKey(bootstrapAdminLockNamespace, uuid.Nil) ||
			key == advisoryLockKey(passwordResetLockNamespace, uuid.Nil) {
			t.Fatalf("lock key = %v, want the bootstrap key", stub.calls[0].args)
		}
		check := stub.calls[1]
		if !strings.Contains(check.sql, "FROM platform_staff WHERE role = $1") ||
			len(check.args) != 1 || check.args[0] != string(domain.PlatformAdmin) {
			t.Fatalf("check = %q %v, want a platform_admin lookup", check.sql, check.args)
		}
	}
}

func TestLockPlatformAdmins_NeedsTheOpenTransaction(t *testing.T) {
	t.Parallel()

	_, err := NewPlatformStaffRepo(notATxDB{}).LockPlatformAdmins(context.Background())
	if !errors.Is(err, errBootstrapAdminNeedsTx) {
		t.Fatalf("err = %v, want errBootstrapAdminNeedsTx", err)
	}
}
