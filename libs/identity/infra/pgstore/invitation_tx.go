package pgstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// InvitationTransactor implements application.InvitationTransactor. It runs
// the invitation decision in one transaction, with every repository bound to
// it. The default isolation is read committed, which AuditLog.Append requires.
type InvitationTransactor struct{ db TxBeginner }

// NewInvitationTransactor returns an InvitationTransactor on db.
func NewInvitationTransactor(db TxBeginner) *InvitationTransactor {
	return &InvitationTransactor{db: db}
}

// InInvitationTx commits when fn returns nil and rolls back otherwise.
func (s *InvitationTransactor) InInvitationTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.InvitationTx) error,
) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		invitations := NewInvitationsRepo(tx)
		return fn(ctx, application.InvitationTx{
			Writer:      invitations,
			Pending:     invitations,
			Revoker:     invitations,
			Users:       NewUsersRepo(tx),
			Memberships: NewMembershipsRepo(tx),
			Raw:         tx,
		})
	})
	if err != nil {
		return fmt.Errorf("invitation transaction: %w", err)
	}
	return nil
}

// The repositories a transaction binds already implement the invitation ports.
var (
	_ application.InvitationTransactor    = (*InvitationTransactor)(nil)
	_ application.InvitationCreator       = (*InvitationsRepo)(nil)
	_ application.InvitationLister        = (*InvitationsRepo)(nil)
	_ application.InvitationPendingReader = (*InvitationsRepo)(nil)
	_ application.InvitationRevoker       = (*InvitationsRepo)(nil)
	_ application.UserEmailReader         = (*UsersRepo)(nil)
	_ application.MembershipReader        = (*MembershipsRepo)(nil)
)
