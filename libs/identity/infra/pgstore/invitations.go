package pgstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// InvitationsRepo implements application.InvitationRepo,
// application.InvitationPreflightReader, application.InvitationClaimer and
// application.InvitationRevoker. Every statement filters by merchant_id except
// GetByTokenHash, GetPendingByTokenHash and ClaimByTokenHash, which accepting
// an invitation runs before a merchant is known.
type InvitationsRepo struct{ db DBTX }

// NewInvitationsRepo returns an InvitationsRepo on db, a pool or a transaction.
func NewInvitationsRepo(db DBTX) *InvitationsRepo { return &InvitationsRepo{db: db} }

const invitationColumns = `id, merchant_id, email, role, token_hash, invited_by_actor, expires_at, accepted_at, revoked_at, created_at`

// Create inserts an invitation.
func (r *InvitationsRepo) Create(ctx context.Context, inv domain.Invitation) error {
	const q = `INSERT INTO invitations (` + invitationColumns + `) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`
	_, err := r.db.Exec(ctx, q,
		inv.ID, inv.MerchantID, inv.Email, string(inv.Role), inv.TokenHash, inv.InvitedByActor,
		inv.ExpiresAt, inv.AcceptedAt, inv.RevokedAt, inv.CreatedAt)
	if err != nil {
		return fmt.Errorf("insert invitation: %w", err)
	}
	return nil
}

// GetByID loads one of the merchant's invitations. Another merchant's
// invitation answers domain.ErrInvitationNotFound, the same as a missing id.
func (r *InvitationsRepo) GetByID(ctx context.Context, merchantID, id uuid.UUID) (domain.Invitation, error) {
	const q = `SELECT ` + invitationColumns + ` FROM invitations WHERE merchant_id = $1 AND id = $2`
	return scanInvitation(r.db.QueryRow(ctx, q, merchantID, id))
}

// GetByTokenHash loads an invitation by the hash of its token, whatever its
// merchant.
func (r *InvitationsRepo) GetByTokenHash(ctx context.Context, tokenHash string) (domain.Invitation, error) {
	const q = `SELECT ` + invitationColumns + ` FROM invitations WHERE token_hash = $1`
	return scanInvitation(r.db.QueryRow(ctx, q, tokenHash))
}

// ListByMerchant returns the merchant's invitations, newest first.
func (r *InvitationsRepo) ListByMerchant(ctx context.Context, merchantID uuid.UUID) ([]domain.Invitation, error) {
	const q = `SELECT ` + invitationColumns + ` FROM invitations
		WHERE merchant_id = $1
		ORDER BY created_at DESC, id DESC`
	rows, err := r.db.Query(ctx, q, merchantID)
	if err != nil {
		return nil, fmt.Errorf("query invitations: %w", err)
	}
	invitations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Invitation, error) {
		return scanInvitation(row)
	})
	if err != nil {
		return nil, fmt.Errorf("collect invitations: %w", err)
	}
	return invitations, nil
}

// GetPendingByTokenHash loads the pending invitation with this token hash
// without claiming or locking the row, for read-only preflight before the
// accept transaction opens. It uses the exact same pending predicate as
// ClaimByTokenHash and maps no rows to domain.ErrInvitationUnavailable, so an
// unknown hash and an expired, revoked or accepted invitation are
// indistinguishable. A database error comes back wrapped
// ("load pending invitation: ...") and is distinct from the sentinel.
func (r *InvitationsRepo) GetPendingByTokenHash(ctx context.Context, tokenHash string, now time.Time) (domain.Invitation, error) {
	const q = `SELECT ` + invitationColumns + ` FROM invitations
		WHERE token_hash = $1
		  AND accepted_at IS NULL
		  AND revoked_at IS NULL
		  AND expires_at > $2`
	inv, err := scanInvitation(r.db.QueryRow(ctx, q, tokenHash, now))
	if errors.Is(err, domain.ErrInvitationNotFound) {
		return domain.Invitation{}, domain.ErrInvitationUnavailable
	}
	if err != nil {
		return domain.Invitation{}, fmt.Errorf("load pending invitation: %w", err)
	}
	return inv, nil
}

// ClaimByTokenHash marks the pending invitation with this token hash accepted
// at now and returns it. The single conditional UPDATE takes the row lock, so
// of concurrent claims one RETURNING wins and the others re-check the
// predicate against the committed row and match nothing. No row matched
// answers domain.ErrInvitationUnavailable for an unknown hash as for an
// expired, revoked or accepted invitation; there is deliberately no follow-up
// read that would tell them apart.
//
// The claim is atomic only inside the transaction it runs in; on a pool it
// commits at the end of the statement. The accept use case must call it on
// the repo built on the same pgx.Tx that writes the membership and the audit
// event, and roll back on any error, so a failed write does not leave the
// token spent. Never call GetByTokenHash before it: that read answers
// ErrInvitationNotFound for an unknown token and would reopen an existence
// oracle. Read-only preflight uses GetPendingByTokenHash, which shares this
// pending predicate and ErrInvitationUnavailable mapping. A database error
// comes back wrapped ("claim invitation: ...") and is distinct from the
// sentinel, so the handler answers 500, not 410.
func (r *InvitationsRepo) ClaimByTokenHash(ctx context.Context, tokenHash string, now time.Time) (domain.Invitation, error) {
	const q = `UPDATE invitations
		SET accepted_at = $2
		WHERE token_hash = $1
		  AND accepted_at IS NULL
		  AND revoked_at IS NULL
		  AND expires_at > $2
		RETURNING ` + invitationColumns
	inv, err := scanInvitation(r.db.QueryRow(ctx, q, tokenHash, now))
	if errors.Is(err, domain.ErrInvitationNotFound) {
		return domain.Invitation{}, domain.ErrInvitationUnavailable
	}
	if err != nil {
		return domain.Invitation{}, fmt.Errorf("claim invitation: %w", err)
	}
	return inv, nil
}

// RevokeByMerchant marks the merchant's pending invitation revoked at now and
// returns it, with the same pending predicate as ClaimByTokenHash in one
// conditional UPDATE. When nothing matched, a merchant-scoped read only
// classifies the failure: a missing id or another merchant's invitation stays
// domain.ErrInvitationNotFound, and an invitation that is no longer pending
// answers domain.ErrInvitationUnavailable. That read never changes the row.
func (r *InvitationsRepo) RevokeByMerchant(ctx context.Context, merchantID, id uuid.UUID, now time.Time) (domain.Invitation, error) {
	const q = `UPDATE invitations
		SET revoked_at = $3
		WHERE merchant_id = $1
		  AND id = $2
		  AND accepted_at IS NULL
		  AND revoked_at IS NULL
		  AND expires_at > $3
		RETURNING ` + invitationColumns
	inv, err := scanInvitation(r.db.QueryRow(ctx, q, merchantID, id, now))
	if err == nil {
		return inv, nil
	}
	if !errors.Is(err, domain.ErrInvitationNotFound) {
		return domain.Invitation{}, fmt.Errorf("revoke invitation: %w", err)
	}
	if _, err := r.GetByID(ctx, merchantID, id); err != nil {
		return domain.Invitation{}, fmt.Errorf("revoke invitation: %w", err)
	}
	return domain.Invitation{}, domain.ErrInvitationUnavailable
}

func scanInvitation(row pgx.Row) (domain.Invitation, error) {
	var inv domain.Invitation
	var role string
	err := row.Scan(&inv.ID, &inv.MerchantID, &inv.Email, &role, &inv.TokenHash, &inv.InvitedByActor,
		&inv.ExpiresAt, &inv.AcceptedAt, &inv.RevokedAt, &inv.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Invitation{}, domain.ErrInvitationNotFound
	}
	if err != nil {
		return domain.Invitation{}, fmt.Errorf("scan invitation: %w", err)
	}
	inv.Role = domain.Role(role)
	return inv, nil
}
