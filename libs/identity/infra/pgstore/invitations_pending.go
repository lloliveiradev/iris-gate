package pgstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// invitationLockNamespace is the advisory-lock namespace of one address
// invited to one merchant.
const invitationLockNamespace = "identity.invitations.merchant_email"

// errInvitationLockNeedsTx answers the invitation lock asked outside a
// transaction, where a transaction-scoped advisory lock would be released at
// once.
var errInvitationLockNeedsTx = errors.New("invitation lock needs a transaction")

// invitationLockKey is the advisory lock key of email in merchantID. The
// address is lower-cased because the citext column compares it without case,
// and the name-based UUID fits the pair into advisoryLockKey.
func invitationLockKey(merchantID uuid.UUID, email string) int64 {
	address := uuid.NewSHA1(merchantID, []byte(strings.ToLower(email)))
	return advisoryLockKey(invitationLockNamespace, address)
}

// HasPendingInvitation takes pg_advisory_xact_lock on (merchantID, email),
// holds it until the transaction ends, and then reports whether this merchant
// has a pending invitation for email at now. No unique index covers pending
// invitations, so the lock is what keeps two concurrent invitations of one
// address from both reading "none" and both inserting. Under READ COMMITTED
// the check is a new statement after the lock wait, so it sees the invitation
// the previous holder committed. The repo must be the one built on the open
// transaction; on a pool it answers an error and runs nothing.
//
// Pending matches domain.Invitation.Pending: not accepted, not revoked, and
// expiring strictly after now. email is compared by the citext column, so case
// does not matter. The caller trims the address; this query does not.
func (r *InvitationsRepo) HasPendingInvitation(ctx context.Context, merchantID uuid.UUID, email string, now time.Time) (bool, error) {
	tx, ok := r.db.(pgx.Tx)
	if !ok {
		return false, errInvitationLockNeedsTx
	}
	if _, err := tx.Exec(ctx, lockExclusiveSQL, invitationLockKey(merchantID, email)); err != nil {
		return false, fmt.Errorf("lock invited address: %w", err)
	}
	const q = `SELECT EXISTS (
		SELECT 1 FROM invitations
		WHERE merchant_id = $1
		  AND email = $2
		  AND accepted_at IS NULL
		  AND revoked_at IS NULL
		  AND expires_at > $3
	)`
	var pending bool
	if err := tx.QueryRow(ctx, q, merchantID, email, now).Scan(&pending); err != nil {
		return false, fmt.Errorf("pending invitation: %w", err)
	}
	return pending, nil
}
