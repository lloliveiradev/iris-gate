package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// MembershipsRepo implements application.MembershipRepo and
// application.UserMembershipLister. Every read filters by merchant_id except
// the two that list one user's memberships: ListActiveByUser, which sign-in
// runs before a merchant is chosen, and ListActiveWithMerchantByUser.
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

// ListActiveWithMerchantByUser returns the user's active memberships with the
// name and status of each merchant, oldest membership first.
func (r *MembershipsRepo) ListActiveWithMerchantByUser(ctx context.Context, userID uuid.UUID) ([]application.UserMembership, error) {
	const q = `SELECT ms.merchant_id, m.legal_name, m.status, ms.role
		FROM merchant_memberships ms
		JOIN merchants m ON m.id = ms.merchant_id
		WHERE ms.user_id = $1 AND ms.status = 'active'
		ORDER BY ms.created_at, ms.merchant_id`
	rows, err := r.db.Query(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("query user memberships: %w", err)
	}
	memberships, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (application.UserMembership, error) {
		var m application.UserMembership
		var status, role string
		if err := row.Scan(&m.MerchantID, &m.LegalName, &status, &role); err != nil {
			return application.UserMembership{}, fmt.Errorf("scan user membership: %w", err)
		}
		m.MerchantStatus = domain.MerchantStatus(status)
		m.Role = domain.Role(role)
		return m, nil
	})
	if err != nil {
		return nil, fmt.Errorf("collect user memberships: %w", err)
	}
	return memberships, nil
}

// lockMembershipsByMerchantSQL locks every membership of one merchant. The
// sort is the lock order: Postgres takes FOR UPDATE locks as it walks the
// sorted rows, and every caller sorts by user_id, so two transactions cannot
// deadlock on the same merchant. The primary key is (merchant_id, user_id).
const lockMembershipsByMerchantSQL = `SELECT ` + membershipColumns + ` FROM merchant_memberships
	WHERE merchant_id = $1
	ORDER BY user_id
	FOR UPDATE`

// errMembershipLockNeedsTx answers a membership lock asked outside a
// transaction. On a pool the locks would end with the statement.
var errMembershipLockNeedsTx = errors.New("membership lock needs a transaction")

// lockByMerchant loads every membership of the merchant, active or removed,
// and locks the rows until the transaction ends. It must run on a pgx.Tx; any
// other db answers errMembershipLockNeedsTx. MembershipTransactor calls it
// once, at the start of the transaction.
func (r *MembershipsRepo) lockByMerchant(ctx context.Context, merchantID uuid.UUID) ([]domain.Membership, error) {
	if _, ok := r.db.(pgx.Tx); !ok {
		return nil, errMembershipLockNeedsTx
	}
	memberships, err := r.list(ctx, lockMembershipsByMerchantSQL, merchantID)
	if err != nil {
		return nil, fmt.Errorf("lock memberships: %w", err)
	}
	return memberships, nil
}

// updateMembership writes the role and status of an existing membership. It
// does not insert and it does not decide whether the change is allowed: the
// membership transaction applies the domain methods first, on the same
// transaction that holds the row locks. It must run on a pgx.Tx; a pool would
// answer errMembershipLockNeedsTx and could not see those locks. A missing
// row answers domain.ErrMembershipNotFound. A second active owner answers
// domain.ErrMerchantOwnerExists.
func (r *MembershipsRepo) updateMembership(ctx context.Context, m domain.Membership) error {
	if _, ok := r.db.(pgx.Tx); !ok {
		return errMembershipLockNeedsTx
	}
	const q = `UPDATE merchant_memberships SET role = $3, status = $4
		WHERE merchant_id = $1 AND user_id = $2`
	tag, err := r.db.Exec(ctx, q, m.MerchantID, m.UserID, string(m.Role), string(m.Status))
	switch {
	case isUniqueViolation(err, "merchant_memberships_one_owner_idx"):
		return domain.ErrMerchantOwnerExists
	case err != nil:
		return fmt.Errorf("update membership: %w", err)
	case tag.RowsAffected() != 1:
		return domain.ErrMembershipNotFound
	}
	return nil
}

// SaveReactivated writes the role and status of a membership that
// domain.Membership.Reactivate returned. The update matches only a row that
// is still removed, so of two transactions reactivating one membership only
// the first writes; the other, and a missing row, answer
// domain.ErrInvalidStatusTransition and write nothing. A membership that is
// not active was not reactivated: it answers domain.ErrValidation and writes
// nothing. A second active owner answers domain.ErrMerchantOwnerExists.
func (r *MembershipsRepo) SaveReactivated(ctx context.Context, m domain.Membership) error {
	if m.Status != domain.MembershipActive {
		return fmt.Errorf("%w: reactivated membership must be active", domain.ErrValidation)
	}
	const q = `UPDATE merchant_memberships SET role = $3, status = $4
		WHERE merchant_id = $1 AND user_id = $2 AND status = $5`
	tag, err := r.db.Exec(ctx, q, m.MerchantID, m.UserID, string(m.Role), string(m.Status),
		string(domain.MembershipRemoved))
	switch {
	case isUniqueViolation(err, "merchant_memberships_one_owner_idx"):
		return domain.ErrMerchantOwnerExists
	case err != nil:
		return fmt.Errorf("reactivate membership: %w", err)
	case tag.RowsAffected() != 1:
		return fmt.Errorf("%w: membership is not removed", domain.ErrInvalidStatusTransition)
	}
	return nil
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
