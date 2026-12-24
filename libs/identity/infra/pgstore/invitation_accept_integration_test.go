//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Invitation accept integration tests (card 08.9c). They share the helpers and
// the database setup of repositories_integration_test.go.

// parallelAcceptClaims is N of the concurrent accept race.
const parallelAcceptClaims = 8

func TestIntegration_Memberships_SaveReactivatedOnlyFromRemoved(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)
	user := createUser(ctx, t, pool)
	repo := pgstore.NewMembershipsRepo(pool)
	now := testNow()
	removed, err := domain.NewMembership(merchant.ID, user.ID, domain.RoleViewer, now)
	if err != nil {
		t.Fatalf("NewMembership: %v", err)
	}
	if err := removed.Remove(now); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if err := repo.Create(ctx, removed); err != nil {
		t.Fatalf("create membership: %v", err)
	}
	reactivated := removed
	if err := reactivated.Reactivate(domain.RoleDeveloper, now); err != nil {
		t.Fatalf("Reactivate: %v", err)
	}

	if err := repo.SaveReactivated(ctx, reactivated); err != nil {
		t.Fatalf("SaveReactivated: %v", err)
	}
	got, err := repo.Get(ctx, merchant.ID, user.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	requireEqual(t, "reactivated membership", got, reactivated)

	again := reactivated
	again.Role = domain.RoleAdmin
	requireErrorIs(t, "second reactivation", repo.SaveReactivated(ctx, again), domain.ErrInvalidStatusTransition)
	got, err = repo.Get(ctx, merchant.ID, user.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	requireEqual(t, "membership after refused reactivation", got, reactivated)

	missing := reactivated
	missing.UserID = uuid.New()
	requireErrorIs(t, "missing membership", repo.SaveReactivated(ctx, missing), domain.ErrInvalidStatusTransition)
}

func TestIntegration_Memberships_SaveReactivatedDefendsStatusAndOwner(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchantID, _ := seedMemberships(ctx, t, pool, domain.RoleOwner)
	user := createUser(ctx, t, pool)
	repo := pgstore.NewMembershipsRepo(pool)
	removed := createRemovedMembership(ctx, t, pool, merchantID, user.ID)

	requireErrorIs(t, "membership still removed", repo.SaveReactivated(ctx, removed), domain.ErrValidation)

	owner := removed
	owner.Role, owner.Status = domain.RoleOwner, domain.MembershipActive
	requireErrorIs(t, "second active owner", repo.SaveReactivated(ctx, owner), domain.ErrMerchantOwnerExists)

	requireEqual(t, "membership after refusals", storedMembership(ctx, t, repo, merchantID, user.ID), removed)
}

// TestIntegration_InvitationAcceptTx_UserLock holds the invitee's row the way
// an accept does: a disable and a password change wait, and a new row that
// references the user does not.
func TestIntegration_InvitationAcceptTx_UserLock(t *testing.T) {
	ctx := testContext(t)
	w := newAcceptWorld(ctx, t)
	otherMerchant := createMerchant(ctx, t, w.pool)

	err := pgstore.NewInvitationTransactor(w.pool).InInvitationAcceptTx(ctx, func(ctx context.Context, tx application.InvitationAcceptTx) error {
		locked, err := tx.Users.GetByEmailForUpdate(ctx, strings.ToUpper(w.user.Email))
		if err != nil {
			return err
		}
		requireEqual(t, "locked user", locked, w.user)

		for _, change := range []struct {
			name string
			sql  string
			arg  any
		}{
			{"disable", setUserStatusSQL, string(domain.UserDisabled)},
			{"password change", setUserPasswordSQL, fixtureArgon2idHashNext},
		} {
			waitCtx, cancel := context.WithTimeout(ctx, membershipLockBlock)
			_, err := w.pool.Exec(waitCtx, change.sql, w.user.ID, change.arg)
			cancel()
			if !errorIsLockWaitCanceled(err) {
				t.Errorf("%s = %v, want it to stay blocked until cancelled", change.name, err)
			}
		}

		fkCtx, cancel := context.WithTimeout(ctx, membershipLockWait)
		defer cancel()
		createMembership(fkCtx, t, pgstore.NewMembershipsRepo(w.pool), otherMerchant.ID, w.user.ID, domain.RoleViewer)
		return nil
	})
	if err != nil {
		t.Fatalf("accept transaction: %v", err)
	}

	if _, err := w.pool.Exec(ctx, setUserStatusSQL, w.user.ID, string(domain.UserDisabled)); err != nil {
		t.Fatalf("disable after the lock is released: %v", err)
	}
}

// TestIntegration_AcceptInvitation_LosesToAConcurrentChange starts an accept
// while another transaction holds an uncommitted change of the invitee, then
// commits that change. The accept must wait, see the change and roll its claim
// back. The invitee is verified, so the accept itself never writes the users
// row and only the lock can make it wait.
func TestIntegration_AcceptInvitation_LosesToAConcurrentChange(t *testing.T) {
	disable := func(ctx context.Context, tx pgx.Tx, w *acceptWorld) error {
		_, err := tx.Exec(ctx, setUserStatusSQL, w.user.ID, string(domain.UserDisabled))
		return err
	}
	for _, tt := range []struct {
		name        string
		withSession bool
		// removedMember seeds a removed membership of the invitee.
		removedMember bool
		change        func(ctx context.Context, tx pgx.Tx, w *acceptWorld) error
		wantErr       error
	}{
		{name: "user disabled, proved by password", change: disable, wantErr: domain.ErrInvalidCredentials},
		{name: "user disabled, proved by session", withSession: true, change: disable, wantErr: domain.ErrInvalidCredentials},
		{
			name: "password changed",
			change: func(ctx context.Context, tx pgx.Tx, w *acceptWorld) error {
				_, err := tx.Exec(ctx, setUserPasswordSQL, w.user.ID, fixtureArgon2idHashNext)
				return err
			},
			wantErr: domain.ErrInvalidCredentials,
		},
		{
			name:          "membership reactivated",
			removedMember: true,
			change: func(ctx context.Context, tx pgx.Tx, w *acceptWorld) error {
				repo := pgstore.NewMembershipsRepo(tx)
				m, err := repo.Get(ctx, w.inv.MerchantID, w.user.ID)
				if err != nil {
					return err
				}
				if err := m.Reactivate(domain.RoleViewer, w.now); err != nil {
					return err
				}
				return repo.SaveReactivated(ctx, m)
			},
			wantErr: domain.ErrMembershipExists,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := testContext(t)
			w := newAcceptWorld(ctx, t)
			if tt.removedMember {
				createRemovedMembership(ctx, t, w.pool, w.inv.MerchantID, w.user.ID)
			}
			holder, err := w.pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin holder: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if err := tt.change(ctx, holder, w); err != nil {
				t.Fatalf("change held by the other transaction: %v", err)
			}

			acceptDone := make(chan error, 1)
			go func() { acceptDone <- w.accept(ctx, tt.withSession) }()
			select {
			case err := <-acceptDone:
				t.Fatalf("accept = %v before the other transaction ended, want it to wait", err)
			case <-time.After(membershipLockBlock):
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("commit holder: %v", err)
			}

			err = <-acceptDone
			requireErrorIs(t, "accept", err, tt.wantErr)
			if errors.Is(err, domain.ErrInvalidStatusTransition) {
				t.Fatalf("accept err = %v also matches ErrInvalidStatusTransition", err)
			}
			w.requireNotJoined(ctx, t)
		})
	}
}

// Statements of the concurrent changes. $1 is the user id.
const (
	setUserStatusSQL   = `UPDATE users SET status = $2 WHERE id = $1`
	setUserPasswordSQL = `UPDATE users SET password_hash = $2 WHERE id = $1`
)

// fixtureAcceptTokenPrefix starts every generated invitation token. None is a
// real credential.
const fixtureAcceptTokenPrefix = "fixture-accept-token-"

// acceptWorld is a verified, active user with fixtureSessionPassword, one
// pending invitation of their email, and the accept use case on the pool.
type acceptWorld struct {
	pool  *pgxpool.Pool
	user  domain.User
	inv   domain.Invitation
	token string
	now   time.Time
	uc    *application.AcceptInvitationUseCase
}

func newAcceptWorld(ctx context.Context, t *testing.T) *acceptWorld {
	t.Helper()
	pool := newRepositoryPool(ctx, t)
	w := &acceptWorld{pool: pool, token: fixtureAcceptTokenPrefix + uuid.NewString(), now: testNow()}
	hash, err := sha256Hasher{}.Hash(fixtureSessionPassword)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	w.user, err = domain.NewUser(uuid.New(), uniqueEmail(), w.now)
	if err != nil {
		t.Fatalf("NewUser: %v", err)
	}
	w.user.PasswordHash, w.user.EmailVerifiedAt = hash, &w.now
	if err := pgstore.NewUsersRepo(pool).Create(ctx, w.user); err != nil {
		t.Fatalf("create user: %v", err)
	}

	invitations := pgstore.NewInvitationsRepo(pool)
	w.inv, err = domain.NewInvitation(uuid.New(), createMerchant(ctx, t, pool).ID, w.user.Email, domain.RoleDeveloper,
		application.HashInvitationToken(w.token), fixtureActor, w.now.Add(invitationTTL), w.now)
	if err != nil {
		t.Fatalf("NewInvitation: %v", err)
	}
	if err := invitations.Create(ctx, w.inv); err != nil {
		t.Fatalf("create invitation: %v", err)
	}

	merchants, _ := pgstore.New(pool).Repos()
	w.uc, err = application.NewAcceptInvitationUseCase(application.AcceptInvitationDeps{
		Invitations: invitations,
		Users:       pgstore.NewUsersRepo(pool),
		Merchants:   merchants,
		Transactor:  pgstore.NewInvitationTransactor(pool),
		Audit:       pgstore.NewAuditEventsRepo(pool),
		Hasher:      sha256Hasher{},
		Issuer:      &countingIssuer{},
		Tokens:      application.RandomOpaqueTokens{},
		IDs:         application.UUIDGen{},
		Clock:       integrationFixedClock{now: w.now},
	})
	if err != nil {
		t.Fatalf("NewAcceptInvitationUseCase: %v", err)
	}
	return w
}

// accept runs the use case, proving the account by session or by password.
func (w *acceptWorld) accept(ctx context.Context, withSession bool) error {
	in := application.AcceptInvitationInput{Token: w.token, Password: fixtureSessionPassword, RequestID: uuid.NewString()}
	if withSession {
		in.Password = ""
		in.Session = &application.AcceptInvitationSession{
			Principal: domain.Principal{
				Type: domain.PrincipalUser, ID: w.user.ID, MerchantID: uuid.New(), SessionID: uuid.NewString(),
				Audience: domain.AudienceDashboard, AuthTime: w.now,
			},
			Email: w.user.Email,
		}
	}
	_, err := w.uc.Execute(ctx, in)
	return err
}

// requireNotJoined fails when a refused accept spent the token or left a
// session or an audit row behind.
func (w *acceptWorld) requireNotJoined(ctx context.Context, t *testing.T) {
	t.Helper()
	stored := storedInvitation(ctx, t, pgstore.NewInvitationsRepo(w.pool), w.inv.MerchantID, w.inv.ID)
	if stored.AcceptedAt != nil {
		t.Fatal("refused accept left the invitation accepted")
	}
	if n := countRows(ctx, t, w.pool, `SELECT count(*) FROM refresh_tokens WHERE user_id = $1`, w.user.ID); n != 0 {
		t.Fatalf("refresh tokens = %d, want 0", n)
	}
	if n := countRows(ctx, t, w.pool, `SELECT count(*) FROM audit_events WHERE entity_id = $1`, w.inv.ID.String()); n != 0 {
		t.Fatalf("audit rows = %d, want 0", n)
	}
	// The invitation is for a developer; a concurrent reactivation is not.
	if n := countRows(ctx, t, w.pool, `SELECT count(*) FROM merchant_memberships
		WHERE user_id = $1 AND role = 'developer'`, w.user.ID); n != 0 {
		t.Fatalf("memberships with the invited role = %d, want 0", n)
	}
}

func createRemovedMembership(ctx context.Context, t *testing.T, pool *pgxpool.Pool, merchantID, userID uuid.UUID) domain.Membership {
	t.Helper()
	now := testNow()
	m, err := domain.NewMembership(merchantID, userID, domain.RoleViewer, now)
	if err != nil {
		t.Fatalf("NewMembership: %v", err)
	}
	if err := m.Remove(now); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if err := pgstore.NewMembershipsRepo(pool).Create(ctx, m); err != nil {
		t.Fatalf("create membership: %v", err)
	}
	return m
}

// TestIntegration_InvitationAcceptTx_RollbackKeepsTheTokenClaimable writes
// everything an accept writes, then fails: nothing stays, and the token can
// still be claimed.
func TestIntegration_InvitationAcceptTx_RollbackKeepsTheTokenClaimable(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)
	invitations := pgstore.NewInvitationsRepo(pool)
	now := testNow()
	inv := createInvitation(ctx, t, invitations, merchant.ID, now)
	transactor := pgstore.NewInvitationTransactor(pool)
	var userID uuid.UUID

	err := transactor.InInvitationAcceptTx(ctx, func(ctx context.Context, tx application.InvitationAcceptTx) error {
		claimed, err := tx.Claimer.ClaimByTokenHash(ctx, inv.TokenHash, now)
		if err != nil {
			return err
		}
		user, err := domain.NewUser(uuid.New(), claimed.Email, now)
		if err != nil {
			return err
		}
		userID = user.ID
		if err := tx.Users.Create(ctx, user); err != nil {
			return err
		}
		if err := tx.Users.MarkEmailVerified(ctx, tx.Raw, user.ID, now); err != nil {
			return err
		}
		if err := writeJoin(ctx, pgstore.NewAuditEventsRepo(pool), tx, claimed, user.ID, now); err != nil {
			return err
		}
		return errRollbackOnPurpose
	})
	requireErrorIs(t, "accept transaction", err, errRollbackOnPurpose)

	stored := storedInvitation(ctx, t, invitations, merchant.ID, inv.ID)
	if stored.AcceptedAt != nil {
		t.Fatal("rolled back claim left the invitation accepted")
	}
	_, err = pgstore.NewUsersRepo(pool).GetByEmail(ctx, inv.Email)
	requireErrorIs(t, "user after rollback", err, domain.ErrUserNotFound)
	_, err = pgstore.NewMembershipsRepo(pool).Get(ctx, merchant.ID, userID)
	requireErrorIs(t, "membership after rollback", err, domain.ErrMembershipNotFound)
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM audit_events WHERE entity_id = $1`, inv.ID.String()); n != 0 {
		t.Fatalf("audit rows after rollback = %d", n)
	}
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM refresh_tokens WHERE user_id = $1`, userID); n != 0 {
		t.Fatalf("refresh tokens after rollback = %d", n)
	}

	err = transactor.InInvitationAcceptTx(ctx, func(ctx context.Context, tx application.InvitationAcceptTx) error {
		_, err := tx.Claimer.ClaimByTokenHash(ctx, inv.TokenHash, now)
		return err
	})
	if err != nil {
		t.Fatalf("claim after rollback: %v", err)
	}
}

// TestIntegration_InvitationAcceptTx_ConcurrentAcceptsOneMembership races
// full accept transactions on one token: exactly one commits its membership
// and audit row, and every other answers ErrInvitationUnavailable.
func TestIntegration_InvitationAcceptTx_ConcurrentAcceptsOneMembership(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)
	user := createUser(ctx, t, pool)
	now := testNow()
	inv := createInvitation(ctx, t, pgstore.NewInvitationsRepo(pool), merchant.ID, now)
	transactor := pgstore.NewInvitationTransactor(pool)

	errs := make([]error, parallelAcceptClaims)
	var wg sync.WaitGroup
	for i := range parallelAcceptClaims {
		wg.Go(func() {
			errs[i] = transactor.InInvitationAcceptTx(ctx, func(ctx context.Context, tx application.InvitationAcceptTx) error {
				claimed, err := tx.Claimer.ClaimByTokenHash(ctx, inv.TokenHash, now)
				if err != nil {
					return err
				}
				return writeJoin(ctx, pgstore.NewAuditEventsRepo(pool), tx, claimed, user.ID, now)
			})
		})
	}
	wg.Wait()

	winners := 0
	for _, err := range errs {
		switch {
		case err == nil:
			winners++
		case !errors.Is(err, domain.ErrInvitationUnavailable):
			t.Fatalf("loser err = %v, want ErrInvitationUnavailable", err)
		}
	}
	if winners != 1 {
		t.Fatalf("winners = %d, want 1", winners)
	}
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM merchant_memberships WHERE merchant_id = $1`, merchant.ID); n != 1 {
		t.Fatalf("memberships = %d, want 1", n)
	}
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM audit_events WHERE entity_id = $1`, inv.ID.String()); n != 1 {
		t.Fatalf("audit rows = %d, want 1", n)
	}
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM refresh_tokens WHERE user_id = $1`, user.ID); n != 1 {
		t.Fatalf("refresh tokens = %d, want 1", n)
	}
}

// TestIntegration_Invitations_GetPendingByTokenHash checks that the read-only
// preflight lookup returns a pending invitation without claiming it and maps
// unknown, accepted, expired and revoked tokens to the exact same
// ErrInvitationUnavailable sentinel as ClaimByTokenHash.
func TestIntegration_Invitations_GetPendingByTokenHash(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewInvitationsRepo(pool)
	merchant := createMerchant(ctx, t, pool)
	now := testNow()

	pending := createInvitation(ctx, t, repo, merchant.ID, now)
	got, err := repo.GetPendingByTokenHash(ctx, pending.TokenHash, now)
	if err != nil {
		t.Fatalf("GetPendingByTokenHash pending: %v", err)
	}
	requireEqual(t, "pending invitation", got, pending)
	if stored := storedInvitation(ctx, t, repo, merchant.ID, pending.ID); stored.AcceptedAt != nil {
		t.Fatal("GetPendingByTokenHash marked the invitation accepted")
	}

	spent := createInvitation(ctx, t, repo, merchant.ID, now)
	if _, err := repo.ClaimByTokenHash(ctx, spent.TokenHash, now); err != nil {
		t.Fatalf("claim: %v", err)
	}
	expired := createInvitation(ctx, t, repo, merchant.ID, now.Add(-invitationTTL-time.Hour))
	revoked := createInvitation(ctx, t, repo, merchant.ID, now)
	if _, err := repo.RevokeByMerchant(ctx, merchant.ID, revoked.ID, now); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	for _, tt := range []struct {
		name      string
		tokenHash string
		email     string
	}{
		{"unknown hash", uniqueTokenHash(), uniqueEmail()},
		{"already accepted", spent.TokenHash, spent.Email},
		{"expired", expired.TokenHash, expired.Email},
		{"revoked", revoked.TokenHash, revoked.Email},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := repo.GetPendingByTokenHash(ctx, tt.tokenHash, now.Add(time.Second))
			requireErrorIs(t, "preflight", err, domain.ErrInvitationUnavailable)
			if errors.Is(err, domain.ErrInvitationNotFound) {
				t.Fatalf("preflight err = %v also matches ErrInvitationNotFound", err)
			}
			if msg := err.Error(); msg != domain.ErrInvitationUnavailable.Error() {
				t.Fatalf("preflight err message = %q, want %q", msg, domain.ErrInvitationUnavailable.Error())
			}
			if msg := err.Error(); strings.Contains(msg, tt.tokenHash) || strings.Contains(msg, tt.email) {
				t.Fatalf("preflight err message %q leaks hash or email", msg)
			}
			if got.ID != uuid.Nil {
				t.Fatalf("failed preflight returned invitation %s", got.ID)
			}
		})
	}
}

// writeJoin writes the membership, the refresh token and the member.joined
// row of an accept, in that order, as the use case does.
func writeJoin(
	ctx context.Context,
	audit application.AuditLog,
	tx application.InvitationAcceptTx,
	inv domain.Invitation,
	userID uuid.UUID,
	now time.Time,
) error {
	membership, err := domain.NewMembership(inv.MerchantID, userID, inv.Role, now)
	if err != nil {
		return err
	}
	if err := tx.Memberships.Create(ctx, membership); err != nil {
		return err
	}
	if _, err := tx.Merchants.GetByID(ctx, inv.MerchantID); err != nil {
		return err
	}
	token, err := domain.NewRefreshToken(domain.RefreshTokenParams{
		ID: uuid.New(), UserID: userID, FamilyID: uuid.New(), Audience: domain.AudienceDashboard,
		MerchantID: inv.MerchantID, TokenHash: uniqueTokenHash(), AuthTime: now, ExpiresAt: now.Add(refreshTokenTTL),
	}, now)
	if err != nil {
		return err
	}
	if err := tx.RefreshTokens.Create(ctx, token); err != nil {
		return err
	}
	by := actor.Actor{Type: actor.TypeUser, ID: userID.String(), RequestID: uuid.NewString()}
	event, err := domain.NewAuditEvent(uuid.New(), &inv.MerchantID, application.ActionMemberJoined,
		application.InvitationEntityType, inv.ID.String(), by, map[string]any{"role": string(inv.Role)}, now)
	if err != nil {
		return err
	}
	_, err = audit.Append(ctx, tx.Raw, event)
	return err
}
