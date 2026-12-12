package pgstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestRetireUnusedPasswordResets_TargetsOnlyThatPurpose(t *testing.T) {
	t.Parallel()

	stub := &stubTx{}
	if err := NewUserTokensRepo(stub).RetireUnusedPasswordResets(context.Background(), lockTestUserID, unitNow); err != nil {
		t.Fatalf("RetireUnusedPasswordResets: %v", err)
	}
	if len(stub.calls) != 1 {
		t.Fatalf("statements = %d, want 1", len(stub.calls))
	}
	sql := strings.Join(strings.Fields(stub.last().sql), " ")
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
	args := stub.last().args
	if len(args) != 3 || args[0] != lockTestUserID || args[1] != string(domain.UserTokenPasswordReset) {
		t.Fatalf("arguments = %#v, want user id, password_reset, now", args)
	}
	at, ok := args[2].(time.Time)
	if !ok || !at.Equal(unitInstant()) || at.Location() != time.UTC {
		t.Fatal("retire did not bind one microsecond UTC clock")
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
