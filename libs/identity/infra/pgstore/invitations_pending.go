package pgstore

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// HasPendingInvitation reports whether this merchant has a pending invitation
// for email at now. Pending matches domain.Invitation.Pending: not accepted,
// not revoked, and expiring strictly after now. email is compared by the
// citext column, so case does not matter. The caller trims the address; this
// query does not.
func (r *InvitationsRepo) HasPendingInvitation(ctx context.Context, merchantID uuid.UUID, email string, now time.Time) (bool, error) {
	const q = `SELECT EXISTS (
		SELECT 1 FROM invitations
		WHERE merchant_id = $1
		  AND email = $2
		  AND accepted_at IS NULL
		  AND revoked_at IS NULL
		  AND expires_at > $3
	)`
	var pending bool
	if err := r.db.QueryRow(ctx, q, merchantID, email, now).Scan(&pending); err != nil {
		return false, fmt.Errorf("pending invitation: %w", err)
	}
	return pending, nil
}
