package application

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// InvitationClaimer spends an invitation token exactly once. The plaintext
// token comes from RandomOpaqueTokens; only HashInvitationToken of it is
// stored and looked up.
type InvitationClaimer interface {
	// ClaimByTokenHash marks the pending invitation with this token hash
	// accepted at now and returns it, in one atomic step: of concurrent claims
	// of one hash, exactly one succeeds. An unknown hash and an expired,
	// revoked or already accepted invitation all answer
	// domain.ErrInvitationUnavailable, so a caller cannot tell whether the
	// token ever existed.
	//
	// The claim is atomic only inside the transaction it runs in; on a pool it
	// commits at the end of the statement. The accept use case must call it on
	// the repo built on the same pgx.Tx that writes the membership and the
	// audit event, and roll back on any error, so a failed write does not leave
	// the token spent. Never call GetByTokenHash before it: that read answers
	// ErrInvitationNotFound for an unknown token and would reopen an existence
	// oracle. Read-only preflight before the transaction uses
	// InvitationPreflightReader.GetPendingByTokenHash, which shares the pending
	// predicate and ErrInvitationUnavailable mapping, and the claim remains
	// authoritative.
	// A database error comes back wrapped ("claim invitation: ...") and is
	// distinct from the sentinel, so the handler answers 500, not 410.
	ClaimByTokenHash(ctx context.Context, tokenHash string, now time.Time) (domain.Invitation, error)
}

// InvitationPreflightReader loads a pending invitation by the hash of its
// token without claiming or locking the row, for read-only preflight work
// before the accept transaction opens.
type InvitationPreflightReader interface {
	// GetPendingByTokenHash returns the pending invitation matching tokenHash
	// at now using the exact same pending predicate as ClaimByTokenHash
	// (not accepted, not revoked, expires_at > now). An unknown hash and an
	// expired, revoked or accepted invitation all answer
	// domain.ErrInvitationUnavailable, so a caller cannot tell them apart.
	// The returned invitation is internal to the accept use case and must
	// never be exposed to callers.
	GetPendingByTokenHash(ctx context.Context, tokenHash string, now time.Time) (domain.Invitation, error)
}

// InvitationRevoker withdraws a pending invitation of one merchant.
type InvitationRevoker interface {
	// RevokeByMerchant marks the merchant's pending invitation revoked at now
	// and returns it, in one atomic step. A missing id, or one of another
	// merchant, answers domain.ErrInvitationNotFound; an invitation that is
	// expired, revoked or already accepted answers
	// domain.ErrInvitationUnavailable.
	RevokeByMerchant(ctx context.Context, merchantID, id uuid.UUID, now time.Time) (domain.Invitation, error)
}

// HashInvitationToken returns the digest stored for an invitation token. It
// is the refresh-token digest (SHA-256, hex): one hash for every opaque token.
func HashInvitationToken(token string) string { return HashRefreshToken(token) }

// UserEmailReader loads a user by email. GetByEmail returns
// domain.ErrUserNotFound when the address is unknown. The comparison is
// case-insensitive, matching the citext column.
type UserEmailReader interface {
	GetByEmail(ctx context.Context, email string) (domain.User, error)
}

// MembershipReader loads one membership whatever its status. Get returns
// domain.ErrMembershipNotFound when the user has no row in the merchant.
type MembershipReader interface {
	Get(ctx context.Context, merchantID, userID uuid.UUID) (domain.Membership, error)
}

// InvitationCreator inserts one invitation.
type InvitationCreator interface {
	Create(ctx context.Context, inv domain.Invitation) error
}

// InvitationLister lists one merchant's invitations, newest first.
type InvitationLister interface {
	ListByMerchant(ctx context.Context, merchantID uuid.UUID) ([]domain.Invitation, error)
}

// InvitationPendingReader reports whether the merchant already has a pending
// invitation for an email. Pending means accepted_at and revoked_at are null
// and expires_at is after now. The comparison is case-insensitive, matching
// the citext column. The answer is only a bool: the row itself stays in the
// database.
//
// HasPendingInvitation also locks the (merchant, email) pair until the
// transaction ends, whatever it answers: a concurrent check of the same pair
// waits, then sees what this transaction committed. So a false answer stays
// true until the caller inserts its invitation and commits. It must run inside
// the transaction that inserts.
type InvitationPendingReader interface {
	HasPendingInvitation(ctx context.Context, merchantID uuid.UUID, email string, now time.Time) (bool, error)
}

// InvitationTx is the work of one invitation transaction. Every repository is
// bound to that transaction. Raw is the open transaction AuditLog.Append
// requires, so the audit row commits or rolls back with the invitation.
type InvitationTx struct {
	Writer      InvitationCreator
	Pending     InvitationPendingReader
	Revoker     InvitationRevoker
	Users       UserEmailReader
	Memberships MembershipReader
	Raw         Tx
}

// InvitationTransactor runs fn in one database transaction. It commits when
// fn returns nil and rolls back otherwise. The conflict checks, the insert
// and the audit row of an invitation all happen inside fn. An invite takes its
// locks in this order: the (merchant, email) pair (HasPendingInvitation, before
// any other statement), the merchants row the insert references, then the audit
// chain lock (AuditLog.Append, last). No other flow takes the pair lock, the
// accept transaction included, so a holder of a row or audit lock never waits
// for it.
type InvitationTransactor interface {
	InInvitationTx(ctx context.Context, fn func(ctx context.Context, tx InvitationTx) error) error
}

// InvitedUserStore reads and writes the invitee inside the accept
// transaction. It has no password write: accepting an invitation never
// changes the password of an account that already exists.
type InvitedUserStore interface {
	// GetByEmailForUpdate loads a user by email, compared case-insensitively,
	// and locks the row until the transaction ends, so the status and the
	// password hash it returns cannot change before the commit. It waits for a
	// change in flight and returns the row as that change left it. An unknown
	// address answers domain.ErrUserNotFound and locks nothing. The port has no
	// unlocked read: a decision taken on one could be stale at commit.
	GetByEmailForUpdate(ctx context.Context, email string) (domain.User, error)
	// Create inserts a new user. A taken email, compared case-insensitively,
	// answers domain.ErrUserEmailExists.
	Create(ctx context.Context, u domain.User) error
	// MarkEmailVerified follows UserCredentialStore.MarkEmailVerified: it
	// keeps the first verification time, and tx must be the open transaction
	// the store was built on.
	MarkEmailVerified(ctx context.Context, tx Tx, userID uuid.UUID, verifiedAt time.Time) error
}

// InvitationAcceptTx is the work of one accept transaction. Every store is
// bound to that transaction, and Raw is that transaction for AuditLog.Append
// and MarkEmailVerified, so the claim, the user, the membership, the refresh
// token and the audit row commit or roll back together.
type InvitationAcceptTx struct {
	Claimer       InvitationClaimer
	Users         InvitedUserStore
	Memberships   MembershipJoinStore
	Merchants     SessionMerchantReader
	RefreshTokens RefreshTokenCreator
	Raw           Tx
}

// InvitationAcceptTransactor runs fn in one READ COMMITTED transaction. It
// commits when fn returns nil and rolls back otherwise, so a refusal after the
// claim leaves the invitation claimable. Inside fn, take locks in this order:
// the invitations row (ClaimByTokenHash), the users row (GetByEmailForUpdate),
// the membership row, then the audit chain lock (AuditLog.Append, last).
type InvitationAcceptTransactor interface {
	InInvitationAcceptTx(ctx context.Context, fn func(ctx context.Context, tx InvitationAcceptTx) error) error
}
