package pgstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestRetireUnusedPasswordResets_TargetsOnlyThatPurpose(t *testing.T) {
	t.Parallel()

	stub := &stubTx{}
	if err := NewUserTokensRepo(stub).RetireUnusedPasswordResets(context.Background(), lockTestUserID, unitNow); err != nil {
		t.Fatalf("RetireUnusedPasswordResets: %v", err)
	}
	if len(stub.calls) != 2 {
		t.Fatalf("statements = %d, want the user lock and then the update", len(stub.calls))
	}
	lockSQL := strings.Join(strings.Fields(stub.calls[0].sql), " ")
	if lockSQL != strings.Join(strings.Fields(lockExclusiveSQL), " ") {
		t.Fatalf("first statement = %q, want the transaction advisory lock", lockSQL)
	}
	key, ok := stub.calls[0].args[0].(int64)
	wantKey := advisoryLockKey(passwordResetLockNamespace, lockTestUserID)
	if !ok || key != wantKey || key == advisoryLockKey(passwordResetLockNamespace, lockTestFamilyID) {
		t.Fatalf("lock key = %v, want the key of this user and not of another id", stub.calls[0].args)
	}
	sql := strings.Join(strings.Fields(stub.calls[1].sql), " ")
	if strings.Contains(strings.ToLower(sql), "select") {
		t.Fatal("retire SQL reads before it writes")
	}
	for _, part := range []string{
		"UPDATE user_tokens", "SET used_at = $3", "user_id = $1", "purpose = $2", "used_at IS NULL",
	} {
		if !strings.Contains(sql, part) {
			t.Fatalf("SQL %q missing %q", sql, part)
		}
	}
	if strings.Contains(sql, string(domain.UserTokenPasswordSetup)) || strings.Contains(sql, string(domain.UserTokenEmailVerification)) {
		t.Fatalf("SQL names another purpose: %s", sql)
	}
	args := stub.calls[1].args
	if len(args) != 3 || args[0] != lockTestUserID || args[1] != string(domain.UserTokenPasswordReset) {
		t.Fatalf("arguments = %#v, want user id, password_reset, now", args)
	}
	at, ok := args[2].(time.Time)
	if !ok || !at.Equal(unitInstant()) || at.Location() != time.UTC {
		t.Fatal("retire did not bind one microsecond UTC clock")
	}
}

func TestRetireUnusedPasswordResets_NeedsTheOpenTransaction(t *testing.T) {
	t.Parallel()

	err := NewUserTokensRepo(notATxDB{}).RetireUnusedPasswordResets(context.Background(), lockTestUserID, unitNow)
	if !errors.Is(err, application.ErrCredentialTxRequired) {
		t.Fatalf("err = %v, want ErrCredentialTxRequired", err)
	}
}

func TestRetireUnusedPasswordResets_RejectsAZeroClock(t *testing.T) {
	t.Parallel()

	stub := &stubTx{}
	err := NewUserTokensRepo(stub).RetireUnusedPasswordResets(context.Background(), lockTestUserID, time.Time{})
	if !errors.Is(err, domain.ErrValidation) || len(stub.calls) != 0 {
		t.Fatalf("err = %v, statements = %d; want ErrValidation and no write", err, len(stub.calls))
	}
}

func TestRetireUnusedPasswordResets_RejectsANilUser(t *testing.T) {
	t.Parallel()

	stub := &stubTx{}
	err := NewUserTokensRepo(stub).RetireUnusedPasswordResets(context.Background(), uuid.Nil, unitNow)
	if !errors.Is(err, domain.ErrValidation) || len(stub.calls) != 0 {
		t.Fatalf("err = %v, statements = %d; want ErrValidation and no write", err, len(stub.calls))
	}
}

func TestRetireUnusedPasswordTokens_TargetsResetAndSetupOnly(t *testing.T) {
	t.Parallel()

	stub := &stubTx{}
	if err := NewUserTokensRepo(stub).RetireUnusedPasswordTokens(context.Background(), lockTestUserID, unitNow); err != nil {
		t.Fatalf("RetireUnusedPasswordTokens: %v", err)
	}
	if len(stub.calls) != 2 {
		t.Fatalf("statements = %d, want the user lock and then the update", len(stub.calls))
	}
	lockSQL := strings.Join(strings.Fields(stub.calls[0].sql), " ")
	if lockSQL != strings.Join(strings.Fields(lockExclusiveSQL), " ") {
		t.Fatalf("first statement = %q, want the transaction advisory lock", lockSQL)
	}
	key, ok := stub.calls[0].args[0].(int64)
	wantKey := advisoryLockKey(passwordResetLockNamespace, lockTestUserID)
	if !ok || key != wantKey || key == advisoryLockKey(passwordResetLockNamespace, lockTestFamilyID) {
		t.Fatalf("lock key = %v, want the key of this user and not of another id", stub.calls[0].args)
	}
	sql := strings.Join(strings.Fields(stub.calls[1].sql), " ")
	if strings.Contains(strings.ToLower(sql), "select") {
		t.Fatal("retire SQL reads before it writes")
	}
	for _, part := range []string{
		"UPDATE user_tokens", "SET used_at = $4", "user_id = $1", "purpose IN ($2, $3)", "used_at IS NULL",
	} {
		if !strings.Contains(sql, part) {
			t.Fatalf("SQL %q missing %q", sql, part)
		}
	}
	if strings.Contains(sql, string(domain.UserTokenEmailVerification)) {
		t.Fatalf("SQL names email_verification: %s", sql)
	}
	args := stub.calls[1].args
	if len(args) != 4 || args[0] != lockTestUserID ||
		args[1] != string(domain.UserTokenPasswordReset) || args[2] != string(domain.UserTokenPasswordSetup) {
		t.Fatalf("arguments = %#v, want user id, password_reset, password_setup, now", args)
	}
	at, ok := args[3].(time.Time)
	if !ok || !at.Equal(unitInstant()) || at.Location() != time.UTC {
		t.Fatal("retire did not bind one microsecond UTC clock")
	}
}

func TestRetireUnusedPasswordTokens_NeedsTheOpenTransaction(t *testing.T) {
	t.Parallel()

	err := NewUserTokensRepo(notATxDB{}).RetireUnusedPasswordTokens(context.Background(), lockTestUserID, unitNow)
	if !errors.Is(err, application.ErrCredentialTxRequired) {
		t.Fatalf("err = %v, want ErrCredentialTxRequired", err)
	}
}

func TestRetireUnusedPasswordTokens_RejectsAZeroClock(t *testing.T) {
	t.Parallel()

	stub := &stubTx{}
	err := NewUserTokensRepo(stub).RetireUnusedPasswordTokens(context.Background(), lockTestUserID, time.Time{})
	if !errors.Is(err, domain.ErrValidation) || len(stub.calls) != 0 {
		t.Fatalf("err = %v, statements = %d; want ErrValidation and no write", err, len(stub.calls))
	}
}

func TestRetireUnusedPasswordTokens_RejectsANilUser(t *testing.T) {
	t.Parallel()

	stub := &stubTx{}
	err := NewUserTokensRepo(stub).RetireUnusedPasswordTokens(context.Background(), uuid.Nil, unitNow)
	if !errors.Is(err, domain.ErrValidation) || len(stub.calls) != 0 {
		t.Fatalf("err = %v, statements = %d; want ErrValidation and no write", err, len(stub.calls))
	}
}

type userIDRow struct{ id uuid.UUID }

func (r userIDRow) Scan(dest ...any) error {
	*dest[0].(*uuid.UUID) = r.id
	return nil
}

func TestLockPasswordTokensByHash_FindsOwnerUnlockedThenLocksUser(t *testing.T) {
	t.Parallel()

	stub := &stubTx{row: userIDRow{id: lockTestUserID}}
	if err := NewUserTokensRepo(stub).LockPasswordTokensByHash(context.Background(), unitTokenHash); err != nil {
		t.Fatalf("LockPasswordTokensByHash: %v", err)
	}
	if len(stub.calls) != 2 {
		t.Fatalf("statements = %d, want the unlocked owner lookup and then the advisory lock", len(stub.calls))
	}

	lookupSQL := strings.Join(strings.Fields(stub.calls[0].sql), " ")
	lowerLookup := strings.ToLower(lookupSQL)
	for _, part := range []string{
		"SELECT user_id FROM user_tokens", "token_hash = $1", "purpose IN ($2, $3)",
	} {
		if !strings.Contains(lookupSQL, part) {
			t.Fatalf("lookup SQL %q missing %q", lookupSQL, part)
		}
	}
	for _, forbidden := range []string{
		"for update", "for share", "for no key", "for key share", "skip locked", "nowait", "update",
		string(domain.UserTokenEmailVerification), unitTokenHash,
	} {
		if strings.Contains(lowerLookup, strings.ToLower(forbidden)) {
			t.Fatalf("lookup SQL %q must not contain %q", lookupSQL, forbidden)
		}
	}
	args := stub.calls[0].args
	if len(args) != 3 || args[0] != unitTokenHash ||
		args[1] != string(domain.UserTokenPasswordReset) || args[2] != string(domain.UserTokenPasswordSetup) {
		t.Fatalf("lookup arguments = %#v, want hash, password_reset, password_setup", args)
	}

	lockSQL := strings.Join(strings.Fields(stub.calls[1].sql), " ")
	if lockSQL != strings.Join(strings.Fields(lockExclusiveSQL), " ") {
		t.Fatalf("second statement = %q, want the transaction advisory lock", lockSQL)
	}
	key, ok := stub.calls[1].args[0].(int64)
	wantKey := advisoryLockKey(passwordResetLockNamespace, lockTestUserID)
	if !ok || key != wantKey || key == advisoryLockKey(passwordResetLockNamespace, lockTestFamilyID) {
		t.Fatalf("lock key = %v, want the key of this user and not of another id", stub.calls[1].args)
	}
}

func TestLockPasswordTokensByHash_NoMatchingRowTakesNoLock(t *testing.T) {
	t.Parallel()

	stub := &stubTx{}
	err := NewUserTokensRepo(stub).LockPasswordTokensByHash(context.Background(), unitTokenHash)
	if !errors.Is(err, application.ErrPasswordTokenInvalid) ||
		errors.Is(err, domain.ErrInvalidCredentials) ||
		errors.Is(err, domain.ErrUserTokenNotFound) {
		t.Fatalf("err = %v, want only ErrPasswordTokenInvalid", err)
	}
	if err.Error() != application.ErrPasswordTokenInvalid.Error() || strings.Contains(err.Error(), unitTokenHash) {
		t.Fatalf("err = %q, want the bare ErrPasswordTokenInvalid sentinel", err)
	}
	if len(stub.calls) != 1 {
		t.Fatalf("statements = %d, want only the owner lookup with no advisory lock", len(stub.calls))
	}
}

func TestLockPasswordTokensByHash_DatabaseErrorsAreWrappedNotSentinel(t *testing.T) {
	t.Parallel()

	t.Run("lookup error", func(t *testing.T) {
		t.Parallel()
		stub := &stubTx{row: errRow{}}
		err := NewUserTokensRepo(stub).LockPasswordTokensByHash(context.Background(), unitTokenHash)
		if err == nil || errors.Is(err, application.ErrPasswordTokenInvalid) ||
			errors.Is(err, domain.ErrInvalidCredentials) || strings.Contains(err.Error(), unitTokenHash) {
			t.Fatalf("err = %v, want a wrapped database error", err)
		}
		if !strings.Contains(err.Error(), "find password token owner") {
			t.Fatalf("lookup error was not wrapped: %v", err)
		}
		if len(stub.calls) != 1 {
			t.Fatalf("statements = %d, want only the failed lookup", len(stub.calls))
		}
	})

	t.Run("lock error", func(t *testing.T) {
		t.Parallel()
		stub := &stubTx{row: userIDRow{id: lockTestUserID}, execErr: errors.New("lock unavailable")}
		err := NewUserTokensRepo(stub).LockPasswordTokensByHash(context.Background(), unitTokenHash)
		if err == nil || errors.Is(err, application.ErrPasswordTokenInvalid) ||
			errors.Is(err, domain.ErrInvalidCredentials) || strings.Contains(err.Error(), unitTokenHash) {
			t.Fatalf("err = %v, want a wrapped lock error", err)
		}
		if !strings.Contains(err.Error(), "lock password reset tokens") {
			t.Fatalf("lock error was not wrapped: %v", err)
		}
		if len(stub.calls) != 2 {
			t.Fatalf("statements = %d, want the lookup and the failed lock", len(stub.calls))
		}
	})
}

func TestLockPasswordTokensByHash_NeedsTheOpenTransaction(t *testing.T) {
	t.Parallel()

	err := NewUserTokensRepo(notATxDB{}).LockPasswordTokensByHash(context.Background(), unitTokenHash)
	if !errors.Is(err, application.ErrCredentialTxRequired) {
		t.Fatalf("err = %v, want ErrCredentialTxRequired", err)
	}
}
