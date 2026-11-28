package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// PlatformStaffRepo implements application.PlatformStaffRepo. Platform staff
// is not merchant-scoped.
type PlatformStaffRepo struct{ db DBTX }

// NewPlatformStaffRepo returns a PlatformStaffRepo on db, a pool or a transaction.
func NewPlatformStaffRepo(db DBTX) *PlatformStaffRepo { return &PlatformStaffRepo{db: db} }

// Create inserts a staff record. A user who is already staff answers
// domain.ErrPlatformStaffExists.
func (r *PlatformStaffRepo) Create(ctx context.Context, s domain.PlatformStaff) error {
	const q = `INSERT INTO platform_staff (user_id, role, created_at) VALUES ($1,$2,$3)`
	_, err := r.db.Exec(ctx, q, s.UserID, string(s.Role), s.CreatedAt)
	if isUniqueViolation(err, "platform_staff_pkey") {
		return domain.ErrPlatformStaffExists
	}
	if err != nil {
		return fmt.Errorf("insert platform staff: %w", err)
	}
	return nil
}

// GetByUserID loads the staff record of a user.
func (r *PlatformStaffRepo) GetByUserID(ctx context.Context, userID uuid.UUID) (domain.PlatformStaff, error) {
	const q = `SELECT user_id, role, created_at FROM platform_staff WHERE user_id = $1`
	var s domain.PlatformStaff
	var role string
	err := r.db.QueryRow(ctx, q, userID).Scan(&s.UserID, &role, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PlatformStaff{}, domain.ErrPlatformStaffNotFound
	}
	if err != nil {
		return domain.PlatformStaff{}, fmt.Errorf("scan platform staff: %w", err)
	}
	s.Role = domain.PlatformRole(role)
	return s, nil
}
