package pgstore

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Fake values of the pending-invitation lock tests.
const (
	lockTestInviteEmail          = "member@example.com"
	lockTestInviteEmailOtherCase = "Member@example.com"
	lockTestOtherInviteEmail     = "other@example.com"
)

var (
	lockTestMerchantID      = uuid.MustParse("00000000-0000-4000-8000-00000000b001")
	lockTestOtherMerchantID = uuid.MustParse("00000000-0000-4000-8000-00000000b002")
	lockTestInviteNow       = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
)

// pendingCheckCalls returns the statements one pending check sends.
func pendingCheckCalls(t *testing.T, merchantID uuid.UUID, email string) []sqlCall {
	t.Helper()
	tx := &recordingTx{}
	_, err := NewInvitationsRepo(tx).HasPendingInvitation(context.Background(), merchantID, email, lockTestInviteNow)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) { // the fake has no row for the check
		t.Fatalf("HasPendingInvitation: %v", err)
	}
	return statementsOf(tx.calls)
}

// The lock is its own statement before the check: under READ COMMITTED only a
// statement that starts after the wait sees what the previous holder committed.
func TestInvitations_PendingCheckLocksTheAddressFirst(t *testing.T) {
	t.Parallel()
	got := pendingCheckCalls(t, lockTestMerchantID, lockTestInviteEmail)
	want := []sqlCall{
		{sql: lockExclusiveSQL, key: invitationLockKey(lockTestMerchantID, lockTestInviteEmail)},
		{sql: "SELECT EXISTS"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("statements = %+v, want %+v", got, want)
	}
}

func TestInvitationLockKey(t *testing.T) {
	t.Parallel()
	base := invitationLockKey(lockTestMerchantID, lockTestInviteEmail)
	tests := []struct {
		name     string
		merchant uuid.UUID
		email    string
		same     bool
	}{
		{name: "other case, as citext compares", merchant: lockTestMerchantID, email: lockTestInviteEmailOtherCase, same: true},
		{name: "other address", merchant: lockTestMerchantID, email: lockTestOtherInviteEmail},
		{name: "other merchant", merchant: lockTestOtherMerchantID, email: lockTestInviteEmail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := invitationLockKey(tt.merchant, tt.email) == base; got != tt.same {
				t.Fatalf("same key = %t, want %t", got, tt.same)
			}
		})
	}
}

// Outside a transaction the lock would be released at once, so the check
// refuses to run.
func TestInvitations_PendingCheckNeedsATransaction(t *testing.T) {
	t.Parallel()
	_, err := NewInvitationsRepo(notATxDB{}).HasPendingInvitation(
		context.Background(), lockTestMerchantID, lockTestInviteEmail, lockTestInviteNow)
	if !errors.Is(err, errInvitationLockNeedsTx) {
		t.Fatalf("err = %v, want errInvitationLockNeedsTx", err)
	}
}
