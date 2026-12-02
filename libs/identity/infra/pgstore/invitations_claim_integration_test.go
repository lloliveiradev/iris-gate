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

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Claim and revoke integration tests (card 08.9a). They share the helpers and
// the database setup of repositories_integration_test.go.

const (
	// concurrentClaimers is how many goroutines claim one token hash at once.
	concurrentClaimers = 8
	// claimRevokeRounds is how many times a claim races a revoke, so both
	// orders of the row lock get exercised.
	claimRevokeRounds = 10
)

// claimResult is what one racing call returned and the clock it passed.
type claimResult struct {
	invitation domain.Invitation
	err        error
	at         time.Time
}

func storedInvitation(ctx context.Context, t *testing.T, repo *pgstore.InvitationsRepo, merchantID, id uuid.UUID) domain.Invitation {
	t.Helper()
	inv, err := repo.GetByID(ctx, merchantID, id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	return inv
}

func requireTimeEqual(t *testing.T, what string, got *time.Time, want time.Time) {
	t.Helper()
	if got == nil || !got.Equal(want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

// TestIntegration_Invitations_ConcurrentClaimsOneWinner releases
// concurrentClaimers claims of one hash together: exactly one gets the
// invitation, every other one gets ErrInvitationUnavailable, and the stored
// accepted_at is the winner's clock.
func TestIntegration_Invitations_ConcurrentClaimsOneWinner(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewInvitationsRepo(pool)
	merchant := createMerchant(ctx, t, pool)
	now := testNow()
	inv := createInvitation(ctx, t, repo, merchant.ID, now)

	// Each goroutine writes only its own slot; wg.Wait orders those writes
	// before the reads below.
	results := make([]claimResult, concurrentClaimers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		at := now.Add(time.Duration(i+1) * time.Millisecond)
		wg.Go(func() {
			<-start
			got, err := repo.ClaimByTokenHash(ctx, inv.TokenHash, at)
			results[i] = claimResult{invitation: got, err: err, at: at}
		})
	}
	close(start)
	wg.Wait()

	var winners []claimResult
	for i, r := range results {
		switch {
		case r.err == nil:
			winners = append(winners, r)
		case !errors.Is(r.err, domain.ErrInvitationUnavailable):
			t.Errorf("claim %d: err = %v, want nil or ErrInvitationUnavailable", i, r.err)
		}
	}
	if len(winners) != 1 {
		t.Fatalf("%d claims won, want exactly 1", len(winners))
	}
	winner := winners[0]
	if winner.invitation.ID != inv.ID {
		t.Fatalf("winner claimed invitation %s, want %s", winner.invitation.ID, inv.ID)
	}
	requireTimeEqual(t, "returned accepted_at", winner.invitation.AcceptedAt, winner.at)

	stored := storedInvitation(ctx, t, repo, merchant.ID, inv.ID)
	requireTimeEqual(t, "stored accepted_at", stored.AcceptedAt, winner.at)
	if stored.RevokedAt != nil {
		t.Fatalf("stored revoked_at = %v, want nil", stored.RevokedAt)
	}
}

// TestIntegration_Invitations_ClaimRacesRevoke races one claim and one revoke
// of the same pending invitation: exactly one succeeds, the other gets
// ErrInvitationUnavailable, and the row never ends both accepted and revoked.
func TestIntegration_Invitations_ClaimRacesRevoke(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewInvitationsRepo(pool)
	merchant := createMerchant(ctx, t, pool)

	for round := range claimRevokeRounds {
		now := testNow()
		inv := createInvitation(ctx, t, repo, merchant.ID, now)

		var claim, revoke claimResult
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			got, err := repo.ClaimByTokenHash(ctx, inv.TokenHash, now)
			claim = claimResult{invitation: got, err: err, at: now}
		})
		wg.Go(func() {
			<-start
			got, err := repo.RevokeByMerchant(ctx, merchant.ID, inv.ID, now)
			revoke = claimResult{invitation: got, err: err, at: now}
		})
		close(start)
		wg.Wait()

		stored := storedInvitation(ctx, t, repo, merchant.ID, inv.ID)
		switch {
		case claim.err == nil && errors.Is(revoke.err, domain.ErrInvitationUnavailable):
			requireTimeEqual(t, "stored accepted_at", stored.AcceptedAt, now)
			if stored.RevokedAt != nil {
				t.Fatalf("round %d: claim won but revoked_at = %v", round, stored.RevokedAt)
			}
		case revoke.err == nil && errors.Is(claim.err, domain.ErrInvitationUnavailable):
			requireTimeEqual(t, "stored revoked_at", stored.RevokedAt, now)
			if stored.AcceptedAt != nil {
				t.Fatalf("round %d: revoke won but accepted_at = %v", round, stored.AcceptedAt)
			}
		default:
			t.Fatalf("round %d: claim err = %v, revoke err = %v; want exactly one success and ErrInvitationUnavailable",
				round, claim.err, revoke.err)
		}
	}
}

// TestIntegration_Invitations_ClaimFailuresAreIndistinguishable checks that an
// unknown hash, a spent token, an expired invitation and a revoked one answer
// the very same error, which names neither the hash nor the email, and that a
// failed claim writes nothing.
func TestIntegration_Invitations_ClaimFailuresAreIndistinguishable(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewInvitationsRepo(pool)
	merchant := createMerchant(ctx, t, pool)
	now := testNow()

	spent := createInvitation(ctx, t, repo, merchant.ID, now)
	if _, err := repo.ClaimByTokenHash(ctx, spent.TokenHash, now); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	expired := createInvitation(ctx, t, repo, merchant.ID, now.Add(-invitationTTL-time.Hour))
	revoked := createInvitation(ctx, t, repo, merchant.ID, now)
	if _, err := repo.RevokeByMerchant(ctx, merchant.ID, revoked.ID, now); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	tests := []struct {
		name      string
		tokenHash string
		email     string
		stored    *domain.Invitation
	}{
		{"unknown hash", uniqueTokenHash(), uniqueEmail(), nil},
		{"already accepted", spent.TokenHash, spent.Email, &spent},
		{"expired", expired.TokenHash, expired.Email, &expired},
		{"revoked", revoked.TokenHash, revoked.Email, &revoked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var before domain.Invitation
			if tt.stored != nil {
				before = storedInvitation(ctx, t, repo, merchant.ID, tt.stored.ID)
			}

			got, err := repo.ClaimByTokenHash(ctx, tt.tokenHash, now.Add(time.Second))
			requireErrorIs(t, "claim", err, domain.ErrInvitationUnavailable)
			if errors.Is(err, domain.ErrInvitationNotFound) {
				t.Fatalf("claim err = %v also matches ErrInvitationNotFound", err)
			}
			if msg := err.Error(); msg != domain.ErrInvitationUnavailable.Error() {
				t.Fatalf("claim err message = %q, want exactly %q", msg, domain.ErrInvitationUnavailable.Error())
			}
			if msg := err.Error(); strings.Contains(msg, tt.tokenHash) || strings.Contains(msg, tt.email) {
				t.Fatalf("claim err message %q reveals the hash or the email", msg)
			}
			if got.ID != uuid.Nil {
				t.Fatalf("failed claim returned invitation %s", got.ID)
			}

			if tt.stored != nil {
				requireEqual(t, "stored invitation after a failed claim",
					storedInvitation(ctx, t, repo, merchant.ID, tt.stored.ID), before)
			}
		})
	}
}

// TestIntegration_Invitations_RevokeScopedToMerchant checks that revoke only
// reaches the owning merchant's pending invitations.
func TestIntegration_Invitations_RevokeScopedToMerchant(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewInvitationsRepo(pool)
	owner := createMerchant(ctx, t, pool)
	other := createMerchant(ctx, t, pool)
	now := testNow()

	inv := createInvitation(ctx, t, repo, owner.ID, now)

	_, err := repo.RevokeByMerchant(ctx, other.ID, inv.ID, now)
	requireErrorIs(t, "revoke under another merchant", err, domain.ErrInvitationNotFound)
	if stored := storedInvitation(ctx, t, repo, owner.ID, inv.ID); stored.RevokedAt != nil {
		t.Fatalf("revoke under another merchant set revoked_at = %v", stored.RevokedAt)
	}

	_, err = repo.RevokeByMerchant(ctx, owner.ID, uuid.New(), now)
	requireErrorIs(t, "revoke of an unknown id", err, domain.ErrInvitationNotFound)

	got, err := repo.RevokeByMerchant(ctx, owner.ID, inv.ID, now)
	if err != nil {
		t.Fatalf("revoke under the owning merchant: %v", err)
	}
	requireTimeEqual(t, "returned revoked_at", got.RevokedAt, now)
	stored := storedInvitation(ctx, t, repo, owner.ID, inv.ID)
	requireTimeEqual(t, "stored revoked_at", stored.RevokedAt, now)
	if stored.AcceptedAt != nil {
		t.Fatalf("revoked invitation has accepted_at = %v", stored.AcceptedAt)
	}

	_, err = repo.RevokeByMerchant(ctx, owner.ID, inv.ID, now.Add(time.Second))
	requireErrorIs(t, "second revoke", err, domain.ErrInvitationUnavailable)
	requireTimeEqual(t, "revoked_at after a second revoke",
		storedInvitation(ctx, t, repo, owner.ID, inv.ID).RevokedAt, now)
}

// TestIntegration_Invitations_RevokeNotPending checks that an accepted or an
// expired invitation cannot be revoked and is left unchanged. The status
// precedence is accepted > revoked > expired > pending. Revoking an expired
// invitation fails closed on purpose: writing revoked_at would hide the
// expiry in that precedence without shortening the claim window, which
// already requires expires_at > now.
func TestIntegration_Invitations_RevokeNotPending(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewInvitationsRepo(pool)
	merchant := createMerchant(ctx, t, pool)
	now := testNow()

	accepted := createInvitation(ctx, t, repo, merchant.ID, now)
	if _, err := repo.ClaimByTokenHash(ctx, accepted.TokenHash, now); err != nil {
		t.Fatalf("claim: %v", err)
	}
	expired := createInvitation(ctx, t, repo, merchant.ID, now.Add(-invitationTTL-time.Hour))

	for name, inv := range map[string]domain.Invitation{"accepted": accepted, "expired": expired} {
		t.Run(name, func(t *testing.T) {
			before := storedInvitation(ctx, t, repo, merchant.ID, inv.ID)
			_, err := repo.RevokeByMerchant(ctx, merchant.ID, inv.ID, now.Add(time.Second))
			requireErrorIs(t, "revoke", err, domain.ErrInvitationUnavailable)
			requireEqual(t, "stored invitation after a failed revoke",
				storedInvitation(ctx, t, repo, merchant.ID, inv.ID), before)
		})
	}
}
