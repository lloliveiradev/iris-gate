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

// InInvitationAcceptTx runs an invitation accept in one read committed
// transaction, with every store bound to it and Raw set to it. It commits
// when fn returns nil and rolls back otherwise, the claim included.
func (s *InvitationTransactor) InInvitationAcceptTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.InvitationAcceptTx) error,
) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		merchants, _ := New(tx).Repos()
		return fn(ctx, application.InvitationAcceptTx{
			Claimer:       NewInvitationsRepo(tx),
			Users:         NewUsersRepo(tx),
			Memberships:   NewMembershipsRepo(tx),
			Merchants:     merchants,
			RefreshTokens: NewRefreshTokensRepo(tx),
			Raw:           tx,
		})
	})
	if err != nil {
		return fmt.Errorf("invitation accept transaction: %w", err)
	}
	return nil
}

// The repositories a transaction binds already implement the invitation ports.
var (
	_ application.InvitationTransactor       = (*InvitationTransactor)(nil)
	_ application.InvitationAcceptTransactor = (*InvitationTransactor)(nil)
	_ application.InvitedUserStore           = (*UsersRepo)(nil)
	_ application.MembershipJoinStore        = (*MembershipsRepo)(nil)
	_ application.InvitationCreator          = (*InvitationsRepo)(nil)
	_ application.InvitationLister           = (*InvitationsRepo)(nil)
	_ application.InvitationPendingReader    = (*InvitationsRepo)(nil)
	_ application.InvitationPreflightReader  = (*InvitationsRepo)(nil)
	_ application.InvitationRevoker          = (*InvitationsRepo)(nil)
	_ application.SessionMerchantReader      = MerchantsRepo{}
	_ application.UserEmailReader            = (*UsersRepo)(nil)
	_ application.MembershipReader           = (*MembershipsRepo)(nil)
)
