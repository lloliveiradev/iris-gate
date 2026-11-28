package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// MembershipsRepo implements application.MembershipRepo. Every read filters by
// merchant_id except ListActiveByUser, which sign-in runs before a merchant is
// chosen.
type MembershipsRepo struct{ db DBTX }

// NewMembershipsRepo returns a MembershipsRepo on db, a pool or a transaction.
func NewMembershipsRepo(db DBTX) *MembershipsRepo { return &MembershipsRepo{db: db} }

const membershipColumns = `merchant_id, user_id, role, status, created_at`

// Create inserts a membership. A second membership of the same user in the
// merchant answers domain.ErrMembershipExists; a second active owner answers
// domain.ErrMerchantOwnerExists.
func (r *MembershipsRepo) Create(ctx context.Context, m domain.Membership) error {
	const q = `INSERT INTO merchant_memberships (` + membershipColumns + `) VALUES ($1,$2,$3,$4,$5)`
	_, err := r.db.Exec(ctx, q, m.MerchantID, m.UserID, string(m.Role), string(m.Status), m.CreatedAt)
	switch {
	case isUniqueViolation(err, "merchant_memberships_pkey"):
		return domain.ErrMembershipExists
	case isUniqueViolation(err, "merchant_memberships_one_owner_idx"):
		return domain.ErrMerchantOwnerExists
	case err != nil:
		return fmt.Errorf("insert membership: %w", err)
	}
	return nil
}

// Get loads the user's membership in the merchant, active or removed.
func (r *MembershipsRepo) Get(ctx context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	const q = `SELECT ` + membershipColumns + ` FROM merchant_memberships WHERE merchant_id = $1 AND user_id = $2`
	return scanMembership(r.db.QueryRow(ctx, q, merchantID, userID))
}

// ListActiveByMerchant returns the merchant's active memberships, oldest first.
func (r *MembershipsRepo) ListActiveByMerchant(ctx context.Context, merchantID uuid.UUID) ([]domain.Membership, error) {
	const q = `SELECT ` + membershipColumns + ` FROM merchant_memberships
		WHERE merchant_id = $1 AND status = 'active'
		ORDER BY created_at, user_id`
	return r.list(ctx, q, merchantID)
}

// ListActiveByUser returns the user's active memberships across merchants,
// oldest first.
func (r *MembershipsRepo) ListActiveByUser(ctx context.Context, userID uuid.UUID) ([]domain.Membership, error) {
	const q = `SELECT ` + membershipColumns + ` FROM merchant_memberships
		WHERE user_id = $1 AND status = 'active'
		ORDER BY created_at, merchant_id`
	return r.list(ctx, q, userID)
}

func (r *MembershipsRepo) list(ctx context.Context, q string, id uuid.UUID) ([]domain.Membership, error) {
	rows, err := r.db.Query(ctx, q, id)
	if err != nil {
		return nil, fmt.Errorf("query memberships: %w", err)
	}
	memberships, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Membership, error) {
		return scanMembership(row)
	})
	if err != nil {
		return nil, fmt.Errorf("collect memberships: %w", err)
	}
	return memberships, nil
}

func scanMembership(row pgx.Row) (domain.Membership, error) {
	var m domain.Membership
	var role, status string
	err := row.Scan(&m.MerchantID, &m.UserID, &role, &status, &m.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Membership{}, domain.ErrMembershipNotFound
	}
	if err != nil {
		return domain.Membership{}, fmt.Errorf("scan membership: %w", err)
	}
	m.Role = domain.Role(role)
	m.Status = domain.MembershipStatus(status)
	return m, nil
}
