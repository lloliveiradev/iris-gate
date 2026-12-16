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

// bootstrapAdminLockNamespace is the advisory-lock namespace every bootstrap
// takes. The lock guards one fact, "a platform_admin exists", so its key is
// the namespace with the nil id, the same in every process.
const bootstrapAdminLockNamespace = "identity.platform_staff.bootstrap_admin"

// errBootstrapAdminNeedsTx answers the bootstrap lock asked outside a
// transaction, where a transaction-scoped advisory lock would be released at
// once.
var errBootstrapAdminNeedsTx = errors.New("bootstrap admin lock needs a transaction")

// LockPlatformAdmins takes pg_advisory_xact_lock on the bootstrap key, holds it
// until the transaction ends, and then reports whether a platform_admin row
// exists. Under READ COMMITTED the check is a new statement after the lock
// wait, so it sees the admin a concurrent bootstrap committed before releasing
// the lock. The repo must be the one built on the open transaction; on a pool
// it answers an error and runs nothing.
func (r *PlatformStaffRepo) LockPlatformAdmins(ctx context.Context) (bool, error) {
	pgTx, ok := r.db.(pgx.Tx)
	if !ok || pgTx == nil {
		return false, errBootstrapAdminNeedsTx
	}
	if _, err := pgTx.Exec(ctx, lockExclusiveSQL, advisoryLockKey(bootstrapAdminLockNamespace, uuid.Nil)); err != nil {
		return false, fmt.Errorf("lock platform admins: %w", err)
	}
	const q = `SELECT EXISTS (SELECT 1 FROM platform_staff WHERE role = $1)`
	var exists bool
	if err := pgTx.QueryRow(ctx, q, string(domain.PlatformAdmin)).Scan(&exists); err != nil {
		return false, fmt.Errorf("check platform admins: %w", err)
	}
	return exists, nil
}

// BootstrapAdminTransactor implements application.BootstrapAdminTransactor.
type BootstrapAdminTransactor struct{ db credentialBeginner }

// NewBootstrapAdminTransactor returns a BootstrapAdminTransactor on db. db is
// a pool: it must start a transaction at READ COMMITTED, which pgx.Tx cannot
// do.
func NewBootstrapAdminTransactor(db credentialBeginner) *BootstrapAdminTransactor {
	return &BootstrapAdminTransactor{db: db}
}

// InBootstrapAdminTx commits when fn returns nil and rolls back otherwise. The
// transaction is READ COMMITTED, so the platform_admin check that follows the
// bootstrap lock reads what committed while it waited; under REPEATABLE READ
// its snapshot would predate the lock and miss a concurrent admin. The user,
// staff and token stores are bound to that transaction.
func (b *BootstrapAdminTransactor) InBootstrapAdminTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.BootstrapAdminTx) error,
) error {
	err := pgx.BeginTxFunc(ctx, b.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(pgTx pgx.Tx) error {
		return fn(ctx, application.BootstrapAdminTx{
			Users:  NewUsersRepo(pgTx),
			Staff:  NewPlatformStaffRepo(pgTx),
			Tokens: NewUserTokensRepo(pgTx),
		})
	})
	if err != nil {
		return fmt.Errorf("bootstrap admin transaction: %w", err)
	}
	return nil
}

// The repositories a transaction binds already implement the bootstrap ports.
var (
	_ application.BootstrapAdminTransactor = (*BootstrapAdminTransactor)(nil)
	_ application.BootstrapAdminUserStore  = (*UsersRepo)(nil)
	_ application.BootstrapAdminStaffStore = (*PlatformStaffRepo)(nil)
	_ application.BootstrapAdminTokenStore = (*UserTokensRepo)(nil)
)
