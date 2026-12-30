package pgstore_test

import (
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Every adapter implements its application port.
var (
	_ application.MerchantRepo         = pgstore.MerchantsRepo{}
	_ application.APIKeyRepo           = pgstore.APIKeysRepo{}
	_ application.UserRepo             = (*pgstore.UsersRepo)(nil)
	_ application.UserNameStore        = (*pgstore.UsersRepo)(nil)
	_ application.MembershipRepo       = (*pgstore.MembershipsRepo)(nil)
	_ application.UserMembershipLister = (*pgstore.MembershipsRepo)(nil)
	_ application.InvitationRepo       = (*pgstore.InvitationsRepo)(nil)
	_ application.InvitationClaimer    = (*pgstore.InvitationsRepo)(nil)
	_ application.InvitationRevoker    = (*pgstore.InvitationsRepo)(nil)
	_ application.PlatformStaffRepo    = (*pgstore.PlatformStaffRepo)(nil)
	_ application.RefreshTokenRepo     = (*pgstore.RefreshTokensRepo)(nil)
	_ application.UserTokenRepo        = (*pgstore.UserTokensRepo)(nil)
	_ application.UserTokenClaimer     = (*pgstore.UserTokensRepo)(nil)
	_ application.PasswordTokenRetirer = (*pgstore.UserTokensRepo)(nil)
	_ application.UserCredentialStore  = (*pgstore.UsersRepo)(nil)
	_ application.CredentialTransactor = (*pgstore.CredentialTransactor)(nil)

	_ application.RefreshTokenRotationStore = (*pgstore.RefreshTokensRepo)(nil)
	_ application.RefreshTokenFamilyRevoker = (*pgstore.RefreshTokensRepo)(nil)
	_ application.SessionTransactor         = (*pgstore.SessionTransactor)(nil)
	_ application.MembershipTransactor      = (*pgstore.MembershipTransactor)(nil)
	_ application.SignupTransactor          = (*pgstore.SignupTransactor)(nil)
)
