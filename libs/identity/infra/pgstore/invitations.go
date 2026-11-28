package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// InvitationsRepo implements application.InvitationRepo. Every read filters by
// merchant_id except GetByTokenHash, which accepting an invitation runs before
// a merchant is known.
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
