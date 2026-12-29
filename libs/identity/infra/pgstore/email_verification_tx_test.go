package pgstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

type userRow struct{ user domain.User }

func (r userRow) Scan(dest ...any) error {
	*dest[0].(*uuid.UUID) = r.user.ID
	*dest[1].(*string) = r.user.Email
	if r.user.Name != "" {
		name := r.user.Name
		*dest[2].(**string) = &name
	}
	if r.user.PasswordHash != "" {
		hash := r.user.PasswordHash
		*dest[3].(**string) = &hash
	}
	*dest[4].(*string) = string(r.user.Status)
	*dest[5].(**time.Time) = r.user.EmailVerifiedAt
	*dest[6].(**time.Time) = r.user.PasswordChangedAt
	*dest[7].(**time.Time) = r.user.LastLoginAt
	*dest[8].(*time.Time) = r.user.CreatedAt
	return nil
}

func TestRetireUnusedEmailVerifications_LocksTheUserAndTargetsOnlyThatPurpose(t *testing.T) {
	t.Parallel()

	stub := &stubTx{}
	if err := NewUserTokensRepo(stub).RetireUnusedEmailVerifications(context.Background(), lockTestUserID, unitNow); err != nil {
		t.Fatalf("RetireUnusedEmailVerifications: %v", err)
	}
	if len(stub.calls) != 2 {
		t.Fatalf("statements = %d, want the user lock and then the update", len(stub.calls))
	}
	if stub.calls[0].sql != lockExclusiveSQL || stub.calls[0].args[0] != advisoryLockKey(emailVerificationLockNamespace, lockTestUserID) {
		t.Fatalf("first statement = %+v, want the advisory lock of this user", stub.calls[0])
	}
	sql := strings.Join(strings.Fields(stub.calls[1].sql), " ")
	if want := "UPDATE user_tokens SET used_at = $3 WHERE user_id = $1 AND purpose = $2 AND used_at IS NULL"; sql != want {
		t.Fatalf("SQL = %q, want %q", sql, want)
	}
	args := stub.calls[1].args
	if len(args) != 3 || args[0] != lockTestUserID || args[1] != string(domain.UserTokenEmailVerification) || args[2] != unitInstant() {
		t.Fatalf("arguments = %#v, want user id, email_verification, now in microseconds", args)
	}
}

func TestRetireUnusedEmailVerifications_RefusesBadCalls(t *testing.T) {
	t.Parallel()

	if err := NewUserTokensRepo(notATxDB{}).RetireUnusedEmailVerifications(context.Background(), lockTestUserID, unitNow); !errors.Is(err, application.ErrCredentialTxRequired) {
		t.Errorf("outside a transaction: err = %v, want ErrCredentialTxRequired", err)
	}

	for name, call := range map[string]struct {
		userID uuid.UUID
		now    time.Time
	}{
		"zero clock": {userID: lockTestUserID},
		"nil user":   {now: unitNow},
	} {
		stub := &stubTx{}
		err := NewUserTokensRepo(stub).RetireUnusedEmailVerifications(context.Background(), call.userID, call.now)
		if !errors.Is(err, domain.ErrValidation) || len(stub.calls) != 0 {
			t.Errorf("%s: err = %v, statements = %d; want ErrValidation and no write", name, err, len(stub.calls))
		}
	}
}

// FOR SHARE waits for and blocks concurrent updates to status or
// email_verified_at (FOR NO KEY UPDATE) without blocking FK checks
// (FOR KEY SHARE) or other shared readers.
func TestUsers_GetByIDForShare_LocksTheRow(t *testing.T) {
	t.Parallel()

	t.Run("scans the locked user row", func(t *testing.T) {
		t.Parallel()
		want := domain.User{
			ID:        lockTestUserID,
			Email:     "unverified@example.test",
			Status:    domain.UserActive,
			CreatedAt: unitInstant(),
		}
		stub := &stubTx{row: userRow{user: want}}
		got, err := NewUsersRepo(stub).GetByIDForShare(context.Background(), lockTestUserID)
		if err != nil {
			t.Fatalf("GetByIDForShare: %v", err)
		}
		if len(stub.calls) != 1 || !strings.HasSuffix(stub.calls[0].sql, "FROM users WHERE id = $1 FOR SHARE") {
			t.Fatalf("statements = %+v, want one FOR SHARE read by id", stub.calls)
		}
		if len(stub.calls[0].args) != 1 || stub.calls[0].args[0] != lockTestUserID {
			t.Fatalf("args = %#v, want [%s]", stub.calls[0].args, lockTestUserID)
		}
		if got.ID != want.ID || got.Email != want.Email || got.Status != want.Status || got.EmailVerifiedAt != nil {
			t.Fatalf("user = %+v, want %+v", got, want)
		}
	})

	t.Run("missing user answers ErrUserNotFound", func(t *testing.T) {
		t.Parallel()
		stub := &stubTx{}
		_, err := NewUsersRepo(stub).GetByIDForShare(context.Background(), lockTestUserID)
		if !errors.Is(err, domain.ErrUserNotFound) {
			t.Fatalf("err = %v, want ErrUserNotFound", err)
		}
		if len(stub.calls) != 1 || !strings.HasSuffix(stub.calls[0].sql, "FROM users WHERE id = $1 FOR SHARE") {
			t.Fatalf("statements = %+v, want one FOR SHARE read by id", stub.calls)
		}
	})
}

func TestUsers_GetByIDForShare_NeedsATransaction(t *testing.T) {
	t.Parallel()

	for name, db := range map[string]DBTX{
		"not a tx": notATxDB{},
		"nil tx":   pgx.Tx(nil),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := NewUsersRepo(db).GetByIDForShare(context.Background(), lockTestUserID)
			if !errors.Is(err, application.ErrCredentialTxRequired) {
				t.Fatalf("err = %v, want ErrCredentialTxRequired", err)
			}
		})
	}
}
