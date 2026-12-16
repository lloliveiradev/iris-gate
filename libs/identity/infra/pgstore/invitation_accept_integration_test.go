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
