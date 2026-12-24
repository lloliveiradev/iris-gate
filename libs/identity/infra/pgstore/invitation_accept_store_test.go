package pgstore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// acceptStoreEmail is a fake address.
const acceptStoreEmail = "invitee@example.com"

// failingExecTx is a recordingTx whose Exec records the statement and then
// answers err.
type failingExecTx struct {
	recordingTx
	err error
}

func (f *failingExecTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	_, _ = f.recordingTx.Exec(ctx, sql, args...)
	return pgconn.CommandTag{}, f.err
}

func reactivatedMembership(role domain.Role, status domain.MembershipStatus) domain.Membership {
	return domain.Membership{MerchantID: uuid.New(), UserID: uuid.New(), Role: role, Status: status}
}

// FOR NO KEY UPDATE conflicts with an update of status or password_hash, and
// not with the FOR KEY SHARE a foreign key check on users takes.
func TestUsers_GetByEmailForUpdateLocksTheRow(t *testing.T) {
	t.Parallel()
	tx := &recordingTx{}

	_, err := NewUsersRepo(tx).GetByEmailForUpdate(context.Background(), acceptStoreEmail)

	if !errors.Is(err, domain.ErrUserNotFound) {
		t.Fatalf("err = %v, want ErrUserNotFound", err)
	}
	if len(tx.calls) != 1 || !strings.HasSuffix(tx.calls[0].sql, "FROM users WHERE email = $1 FOR NO KEY UPDATE") {
		t.Fatalf("statements = %+v, want one locking read by email", tx.calls)
	}
}

func TestUsers_GetByEmailForUpdateNeedsATransaction(t *testing.T) {
	t.Parallel()

	_, err := NewUsersRepo(notATxDB{}).GetByEmailForUpdate(context.Background(), acceptStoreEmail)

	if !errors.Is(err, errUserLockNeedsTx) {
		t.Fatalf("err = %v, want errUserLockNeedsTx", err)
	}
}

func TestMemberships_SaveReactivatedRefusesAStatusThatIsNotActive(t *testing.T) {
	t.Parallel()
	for _, status := range []domain.MembershipStatus{domain.MembershipRemoved, ""} {
		tx := &recordingTx{}

		err := NewMembershipsRepo(tx).SaveReactivated(context.Background(), reactivatedMembership(domain.RoleViewer, status))

		if !errors.Is(err, domain.ErrValidation) || errors.Is(err, domain.ErrInvalidStatusTransition) {
			t.Errorf("status %q: err = %v, want only ErrValidation", status, err)
		}
		if len(tx.calls) != 0 {
			t.Errorf("status %q: statements = %+v, want none", status, tx.calls)
		}
	}
}

func TestMemberships_SaveReactivatedMapsTheOwnerIndex(t *testing.T) {
	t.Parallel()
	tx := &failingExecTx{err: &pgconn.PgError{
		Code: uniqueViolationCode, ConstraintName: "merchant_memberships_one_owner_idx",
	}}

	err := NewMembershipsRepo(tx).SaveReactivated(
		context.Background(), reactivatedMembership(domain.RoleOwner, domain.MembershipActive))

	if !errors.Is(err, domain.ErrMerchantOwnerExists) {
		t.Fatalf("err = %v, want ErrMerchantOwnerExists", err)
	}
}
