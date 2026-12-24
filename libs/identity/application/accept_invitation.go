package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// ActionMemberJoined is the audit action written when an invitee accepts an
// invitation and joins the merchant.
const ActionMemberJoined = "member.joined"

// ErrAuthenticationRequired is returned when the invited email belongs to an
// account that already exists and the request proves neither a session of
// that account nor its password. A handler maps it to 401
// authentication_required. Nothing is written and the invitation stays
// claimable.
var ErrAuthenticationRequired = errors.New("authentication required")

// sessionAuthTimeLeeway is how far ahead of this process's clock the auth_time
// of a proving session may be. It equals issuedAtLeeway of infra/tokens, the
// bound the access token verifier already applied, which this layer cannot
// import.
const sessionAuthTimeLeeway = 30 * time.Second

// AcceptInvitationSession is proof of an existing account by a signed-in
// dashboard session. Email is the address of the principal's user as the
// caller loaded it.
//
// The accept route is ScopePublic, so no access middleware runs before its
// handler. The handler must fill Principal only with the output of
// AuthenticateAccessTokenUseCase for the bearer token of the request, and
// leave Session nil when there is no token or it is refused. A principal built
// from anything else, such as a request field or an unverified claim, would
// let a caller join as another user.
type AcceptInvitationSession struct {
	Principal domain.Principal
	Email     string
}

// AcceptInvitationInput is an invitee accepting an invitation. Token is the
// plaintext from the invitation mail. Name and Password create the account
// when no user has the invited email. For an existing user, Session or
// Password proves the account; a supplied Password is then only checked and
// never stored. Token and Password are plaintext of this call only; the use
// case does not log them.
type AcceptInvitationInput struct {
	Token     string
	Name      string
	Password  string
	Session   *AcceptInvitationSession
	RequestID string
}

// AcceptInvitationDeps are the collaborators of AcceptInvitationUseCase.
// Invitations, Users and Merchants are read-only pool-backed readers used for
// preflight and Argon2id work before InInvitationAcceptTx opens; the
// transaction re-checks their invariants under its row locks through
// InvitationAcceptTx.
type AcceptInvitationDeps struct {
	Invitations InvitationPreflightReader
	Users       UserEmailReader
	Merchants   SessionMerchantReader
	Transactor  InvitationAcceptTransactor
	Audit       AuditLog
	Hasher      Hasher
	Issuer      AccessTokenIssuer
	Tokens      OpaqueTokenGen
	IDs         IDGen
	Clock       Clock
	// RefreshTokenTTL is DefaultRefreshTokenTTL when zero.
	RefreshTokenTTL time.Duration
}

// AcceptInvitationUseCase spends an invitation token once, joins the invitee
// to the merchant with the invited role, and signs the invitee in on that
// merchant (phase 08 task 08.9c). It never overwrites the password of an
// account that already exists.
type AcceptInvitationUseCase struct {
	invitations InvitationPreflightReader
	users       UserEmailReader
	merchants   SessionMerchantReader
	tx          InvitationAcceptTransactor
	audit       AuditLog
	hasher      Hasher
	opener      sessionOpener
	ids         IDGen
	clock       Clock
	dummyHash   string
}

// NewAcceptInvitationUseCase wires the use case and precomputes the
// timing-parity hash with the production hasher, as login does.
func NewAcceptInvitationUseCase(deps AcceptInvitationDeps) (*AcceptInvitationUseCase, error) {
	if err := requireAcceptDeps(deps); err != nil {
		return nil, err
	}
	if deps.RefreshTokenTTL < 0 {
		return nil, fmt.Errorf("%w: refresh token ttl must not be negative", domain.ErrValidation)
	}
	if deps.RefreshTokenTTL == 0 {
		deps.RefreshTokenTTL = DefaultRefreshTokenTTL
	}
	dummy, err := deps.Hasher.Hash(timingParitySecret)
	if err != nil {
		return nil, fmt.Errorf("hash timing-parity secret: %w", err)
	}
	return &AcceptInvitationUseCase{
		invitations: deps.Invitations,
		users:       deps.Users,
		merchants:   deps.Merchants,
		tx:          deps.Transactor,
		audit:       deps.Audit,
		hasher:      deps.Hasher,
		opener: sessionOpener{
			issuer: deps.Issuer, tokens: deps.Tokens, ids: deps.IDs, ttl: deps.RefreshTokenTTL,
		},
		ids:       deps.IDs,
		clock:     deps.Clock,
		dummyHash: dummy,
	}, nil
}

func requireAcceptDeps(deps AcceptInvitationDeps) error {
	switch {
	case deps.Invitations == nil:
		return fmt.Errorf("%w: invitations preflight reader required", domain.ErrValidation)
	case deps.Users == nil:
		return fmt.Errorf("%w: users reader required", domain.ErrValidation)
	case deps.Merchants == nil:
		return fmt.Errorf("%w: merchants reader required", domain.ErrValidation)
	case deps.Transactor == nil:
		return fmt.Errorf("%w: transactor required", domain.ErrValidation)
	case deps.Audit == nil:
		return fmt.Errorf("%w: audit log required", domain.ErrValidation)
	case deps.Hasher == nil:
		return fmt.Errorf("%w: hasher required", domain.ErrValidation)
	case deps.Issuer == nil:
		return fmt.Errorf("%w: access token issuer required", domain.ErrValidation)
	case deps.Tokens == nil:
		return fmt.Errorf("%w: token source required", domain.ErrValidation)
	case deps.IDs == nil:
		return fmt.Errorf("%w: id source required", domain.ErrValidation)
	case deps.Clock == nil:
		return fmt.Errorf("%w: clock required", domain.ErrValidation)
	default:
		return nil
	}
}

// preparedAccept carries the internal preflight snapshot and outside-tx
// Argon2id result into the accept transaction. Nothing in it is ever returned
// to callers; the transaction re-checks every field it relied on.
type preparedAccept struct {
	invitationID uuid.UUID
	merchantID   uuid.UUID
	email        string

	// existing is true when preflight found a user for email.
	existing bool

	// New-user fields (when existing is false).
	newUserID    uuid.UUID
	newUserName  string
	passwordHash string

	// Existing-user fields (when existing is true).
	userID          uuid.UUID
	status          domain.UserStatus
	storedHash      string
	sessionAuthTime time.Time
}

// Execute runs a read-only preflight outside any transaction to check that the
// token is pending and its merchant allows a session, then runs all Argon2id
// work (password hashing for a new user, or one password verification with
// dummy-hash timing parity for an existing user) before InInvitationAcceptTx
// opens. Inside the transaction it claims the token, re-checks the invitation,
// merchant and invitee invariants without hashing or verifying, writes the
// user/membership/session and appends member.joined. Any refusal or failure
// rolls the whole transaction back, the claim included, so the token stays
// claimable.
//
// Errors:
//   - an unknown, expired, revoked or already accepted token, a lost
//     concurrent claim, a race that invalidates preflight, or a merchant that
//     does not allow a dashboard session: domain.ErrInvitationUnavailable;
//   - no user with the invited email and a missing or invalid name or
//     password: domain.ErrValidation;
//   - an existing user without a session of that account or a password:
//     ErrAuthenticationRequired;
//   - a wrong password, a disabled user with any proof, or an existing user
//     who was disabled or whose password changed before the transaction locked
//     the row: domain.ErrInvalidCredentials. When a password is supplied and no
//     session proves the account, the disabled-user check happens after one
//     password verification, as login; a session costs no verification;
//   - an invitee who is already an active member, including one a concurrent
//     transaction reactivated: domain.ErrMembershipExists;
//   - an owner invitation while the merchant has an active owner:
//     domain.ErrMerchantOwnerExists; one for a removed member:
//     domain.ErrCannotAssignOwner.
func (uc *AcceptInvitationUseCase) Execute(ctx context.Context, in AcceptInvitationInput) (SessionTokens, error) {
	if in.Token == "" || hasControlChar(in.Token) {
		return SessionTokens{}, domain.ErrInvitationUnavailable
	}
	tokenHash := HashInvitationToken(in.Token)
	prepared, err := uc.preflight(ctx, tokenHash, in)
	if err != nil {
		return SessionTokens{}, err
	}
	var session SessionTokens
	err = uc.tx.InInvitationAcceptTx(ctx, func(ctx context.Context, tx InvitationAcceptTx) error {
		now := uc.clock.Now()
		inv, err := tx.Claimer.ClaimByTokenHash(ctx, tokenHash, now)
		if err != nil {
			return err
		}
		if inv.ID != prepared.invitationID || inv.MerchantID != prepared.merchantID || inv.Email != prepared.email {
			return domain.ErrInvitationUnavailable
		}
		if err := requireAcceptMerchant(ctx, tx.Merchants, inv.MerchantID); err != nil {
			return err
		}
		user, authTime, err := resolveInvitee(ctx, tx, prepared, inv.Email, now)
		if err != nil {
			return err
		}
		if err := joinMerchant(ctx, tx.Memberships, inv, user.ID, now); err != nil {
			return err
		}
		role, err := merchantSessionRole(ctx, tx.Memberships, tx.Merchants, inv.MerchantID, user.ID)
		if errors.Is(err, errSessionNotAllowed) {
			return domain.ErrInvitationUnavailable
		}
		if err != nil {
			return err
		}
		session, err = uc.opener.open(ctx, tx.RefreshTokens, newSession{
			userID: user.ID, audience: domain.AudienceDashboard, merchantID: inv.MerchantID,
			role: role, authTime: authTime,
		}, now)
		if err != nil {
			return err
		}
		return uc.appendJoined(ctx, tx, inv, user.ID, in.RequestID, now)
	})
	if err != nil {
		return SessionTokens{}, err
	}
	return session, nil
}

// preflight checks the pending invitation and its merchant on pool-backed
// readers and completes all Argon2id work before InInvitationAcceptTx opens.
func (uc *AcceptInvitationUseCase) preflight(
	ctx context.Context,
	tokenHash string,
	in AcceptInvitationInput,
) (preparedAccept, error) {
	now := uc.clock.Now()
	inv, err := uc.invitations.GetPendingByTokenHash(ctx, tokenHash, now)
	if err != nil {
		return preparedAccept{}, err
	}
	if err := requireAcceptMerchant(ctx, uc.merchants, inv.MerchantID); err != nil {
		return preparedAccept{}, err
	}
	prepared := preparedAccept{
		invitationID: inv.ID,
		merchantID:   inv.MerchantID,
		email:        inv.Email,
	}
	user, err := uc.users.GetByEmail(ctx, inv.Email)
	if errors.Is(err, domain.ErrUserNotFound) {
		return uc.prepareNewInvitee(prepared, in, now)
	}
	if err != nil {
		return preparedAccept{}, fmt.Errorf("load invitee: %w", err)
	}
	sessionAuthTime, err := uc.proveAccount(user, in, now)
	if err != nil {
		return preparedAccept{}, err
	}
	prepared.existing = true
	prepared.userID = user.ID
	prepared.status = user.Status
	prepared.storedHash = user.PasswordHash
	prepared.sessionAuthTime = sessionAuthTime
	return prepared, nil
}

// prepareNewInvitee validates the new user's name and password and computes
// the Argon2id hash before the transaction opens.
func (uc *AcceptInvitationUseCase) prepareNewInvitee(
	prepared preparedAccept,
	in AcceptInvitationInput,
	now time.Time,
) (preparedAccept, error) {
	draft, err := domain.NewUser(uc.ids.NewUUID(), prepared.email, now)
	if err != nil {
		return preparedAccept{}, err
	}
	if err := draft.SetName(in.Name); err != nil {
		return preparedAccept{}, err
	}
	password, err := domain.NewPassword(in.Password)
	if err != nil {
		return preparedAccept{}, err
	}
	hash, err := uc.hasher.Hash(password.Plaintext())
	if err != nil {
		return preparedAccept{}, fmt.Errorf("hash password: %w", err)
	}
	if err := draft.ChangePassword(hash, now); err != nil {
		return preparedAccept{}, err
	}
	prepared.newUserID = draft.ID
	prepared.newUserName = draft.Name
	prepared.passwordHash = hash
	return prepared, nil
}

// requireAcceptMerchant checks that merchantID exists and allows a dashboard
// session (active or pending), mapping a missing or disallowed merchant to
// domain.ErrInvitationUnavailable.
func requireAcceptMerchant(ctx context.Context, merchants SessionMerchantReader, merchantID uuid.UUID) error {
	err := requireSessionMerchant(ctx, merchants, merchantID)
	if errors.Is(err, errSessionNotAllowed) {
		return domain.ErrInvitationUnavailable
	}
	return err
}

// resolveInvitee locks the invitee's row inside the accept transaction and
// re-checks it against what preflight observed and proved, without running
// Argon2id. The lock holds until commit, so a disable or a password change
// either is seen here or waits for this transaction. A new user is stored with
// the hash prepared outside; an existing user must keep the same id, active
// status and password hash, whichever proof was given, and gets their email
// marked verified. The returned auth_time is never after now.
func resolveInvitee(
	ctx context.Context,
	tx InvitationAcceptTx,
	prepared preparedAccept,
	email string,
	now time.Time,
) (domain.User, time.Time, error) {
	current, err := tx.Users.GetByEmailForUpdate(ctx, email)
	if !prepared.existing {
		if err == nil {
			return domain.User{}, time.Time{}, domain.ErrInvitationUnavailable
		}
		if !errors.Is(err, domain.ErrUserNotFound) {
			return domain.User{}, time.Time{}, fmt.Errorf("load invitee: %w", err)
		}
		created, err := createPreparedInvitee(ctx, tx.Users, prepared, email, now)
		return created, now, err
	}
	if errors.Is(err, domain.ErrUserNotFound) {
		return domain.User{}, time.Time{}, rejectCredentials(reasonEmailOrPassword)
	}
	if err != nil {
		return domain.User{}, time.Time{}, fmt.Errorf("load invitee: %w", err)
	}
	if current.ID != prepared.userID ||
		current.Status != domain.UserActive ||
		current.Status != prepared.status ||
		current.PasswordHash != prepared.storedHash {
		return domain.User{}, time.Time{}, rejectCredentials(reasonEmailOrPassword)
	}
	if err := verifyInviteeEmail(ctx, tx, &current, now); err != nil {
		return domain.User{}, time.Time{}, err
	}
	authTime := now
	if !prepared.sessionAuthTime.IsZero() && prepared.sessionAuthTime.Before(now) {
		authTime = prepared.sessionAuthTime
	}
	return current, authTime, nil
}

// createPreparedInvitee stores an active user with the invited email and the
// password hash computed during preflight, verified now: the token arrived at
// that address.
func createPreparedInvitee(
	ctx context.Context,
	users InvitedUserStore,
	prepared preparedAccept,
	email string,
	now time.Time,
) (domain.User, error) {
	user, err := domain.NewUser(prepared.newUserID, email, now)
	if err != nil {
		return domain.User{}, err
	}
	if err := user.SetName(prepared.newUserName); err != nil {
		return domain.User{}, err
	}
	if err := user.ChangePassword(prepared.passwordHash, now); err != nil {
		return domain.User{}, err
	}
	if err := user.VerifyEmail(now); err != nil {
		return domain.User{}, err
	}
	if err := users.Create(ctx, user); err != nil {
		return domain.User{}, fmt.Errorf("save user: %w", err)
	}
	return user, nil
}

// proveAccount accepts a session of the account or its password and returns
// the session's auth_time (or zero when proved by password, so the session
// opened in the transaction gets auth_time = now). A disabled user, or a
// status this process does not know, is refused like a wrong password and
// never named.
func (uc *AcceptInvitationUseCase) proveAccount(user domain.User, in AcceptInvitationInput, now time.Time) (time.Time, error) {
	if authTime, ok := sessionProves(user, in.Session, now); ok {
		if user.Status != domain.UserActive {
			return time.Time{}, rejectCredentials(reasonEmailOrPassword)
		}
		return authTime, nil
	}
	if in.Password == "" {
		return time.Time{}, ErrAuthenticationRequired
	}
	if err := uc.verifyPassword(user, in.Password); err != nil {
		return time.Time{}, err
	}
	return time.Time{}, nil
}

// verifyPassword runs exactly one password verification, against the user's
// hash or against the dummy hash when the user has none, before it decides,
// as LoginUseCase.authenticate does.
func (uc *AcceptInvitationUseCase) verifyPassword(user domain.User, password string) error {
	found := user.PasswordHash != ""
	hash := uc.dummyHash
	if found {
		hash = user.PasswordHash
	}
	ok, err := uc.hasher.Verify(password, hash)
	if err != nil {
		return fmt.Errorf("verify password: %w", err)
	}
	if !found || !ok || user.Status != domain.UserActive {
		return rejectCredentials(reasonEmailOrPassword)
	}
	return nil
}

// sessionProves reports whether s is a dashboard session of user: a session id
// and a merchant, the same user id, and the same email, compared
// case-insensitively after the canonicalization signup applies, as the citext
// column compares it. It returns the session's auth_time. An auth_time that is
// not after the Unix epoch, or is more than sessionAuthTimeLeeway after now,
// proves nothing; one inside the leeway may still be after now.
func sessionProves(user domain.User, s *AcceptInvitationSession, now time.Time) (time.Time, bool) {
	if s == nil {
		return time.Time{}, false
	}
	p := s.Principal
	if p.Type != domain.PrincipalUser || p.Audience != domain.AudienceDashboard ||
		p.ID != user.ID || p.SessionID == "" || p.MerchantID == uuid.Nil {
		return time.Time{}, false
	}
	if p.AuthTime.Unix() <= 0 || p.AuthTime.After(now.Add(sessionAuthTimeLeeway)) {
		return time.Time{}, false
	}
	email, err := domain.CanonicalEmail(s.Email)
	if err != nil || !strings.EqualFold(email, user.Email) {
		return time.Time{}, false
	}
	return p.AuthTime, true
}

// verifyInviteeEmail marks a proved, active user's email verified: the token
// reached that address. A verified email keeps its first time.
func verifyInviteeEmail(ctx context.Context, tx InvitationAcceptTx, user *domain.User, now time.Time) error {
	if user.EmailVerifiedAt != nil {
		return nil
	}
	if err := user.VerifyEmail(now); err != nil {
		return err
	}
	if err := tx.Users.MarkEmailVerified(ctx, tx.Raw, user.ID, now); err != nil {
		return fmt.Errorf("verify email: %w", err)
	}
	return nil
}

// joinMerchant inserts the invited membership, or reactivates a removed one
// with the invited role. An active membership, one that a concurrent
// transaction reactivated after the read, or a status this process does not
// know, fails closed with domain.ErrMembershipExists.
func joinMerchant(ctx context.Context, store MembershipJoinStore, inv domain.Invitation, userID uuid.UUID, now time.Time) error {
	current, err := store.Get(ctx, inv.MerchantID, userID)
	switch {
	case errors.Is(err, domain.ErrMembershipNotFound):
		membership, err := domain.NewMembership(inv.MerchantID, userID, inv.Role, now)
		if err != nil {
			return err
		}
		if err := store.Create(ctx, membership); err != nil {
			return fmt.Errorf("save membership: %w", err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("load membership: %w", err)
	case current.Status == domain.MembershipRemoved:
		if err := current.Reactivate(inv.Role, now); err != nil {
			return err
		}
		err := store.SaveReactivated(ctx, current)
		if errors.Is(err, domain.ErrInvalidStatusTransition) {
			return errAlreadyMember()
		}
		if err != nil {
			return fmt.Errorf("reactivate membership: %w", err)
		}
		return nil
	default:
		return errAlreadyMember()
	}
}

func errAlreadyMember() error {
	return fmt.Errorf("%w: invitee is already a member", domain.ErrMembershipExists)
}

// appendJoined records member.joined, acted by the user who joined. It runs
// last, after every row lock of the transaction, as AuditLog.Append requires.
func (uc *AcceptInvitationUseCase) appendJoined(
	ctx context.Context,
	tx InvitationAcceptTx,
	inv domain.Invitation,
	userID uuid.UUID,
	requestID string,
	now time.Time,
) error {
	acted, err := actor.New(actor.TypeUser, userID.String(), requestID)
	if err != nil {
		return fmt.Errorf("%w: actor: %w", domain.ErrValidation, err)
	}
	merchantID := inv.MerchantID
	event, err := domain.NewAuditEvent(
		uc.ids.NewUUID(), &merchantID, ActionMemberJoined, InvitationEntityType, inv.ID.String(),
		acted, map[string]any{"role": string(inv.Role)}, now,
	)
	if err != nil {
		return err
	}
	if _, err := uc.audit.Append(ctx, tx.Raw, event); err != nil {
		return fmt.Errorf("audit member joined: %w", err)
	}
	return nil
}
