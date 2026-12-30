//go:build integration

package pgstore_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Tests of the listing behind GET /v1/me/memberships (phase 09 task 09.3). They
// share the helpers and the database setup of repositories_integration_test.go.

func createMerchantWithStatus(ctx context.Context, t *testing.T, pool *pgxpool.Pool, legalName string, status domain.MerchantStatus) domain.Merchant {
	t.Helper()
	m, err := domain.NewMerchant(uuid.New(), legalName, uniqueDocument(), fixtureContactEmail, testNow())
	if err != nil {
		t.Fatalf("NewMerchant: %v", err)
	}
	m.Status = status
	if err := pgstore.New(pool).Create(ctx, m); err != nil {
		t.Fatalf("create merchant: %v", err)
	}
	return m
}

// joinMerchant stores a membership created at joinedAt and returns the row the
// listing must answer for it.
func joinMerchant(ctx context.Context, t *testing.T, repo *pgstore.MembershipsRepo, merchant domain.Merchant, userID uuid.UUID, role domain.Role, status domain.MembershipStatus, joinedAt time.Time) application.UserMembership {
	t.Helper()
	m, err := domain.NewMembership(merchant.ID, userID, role, joinedAt)
	if err != nil {
		t.Fatalf("NewMembership: %v", err)
	}
	m.Status = status
	if err := repo.Create(ctx, m); err != nil {
		t.Fatalf("create membership: %v", err)
	}
	return application.UserMembership{
		MerchantID: merchant.ID, LegalName: merchant.LegalName, MerchantStatus: merchant.Status, Role: role,
	}
}

func requireUserMemberships(ctx context.Context, t *testing.T, repo *pgstore.MembershipsRepo, what string, userID uuid.UUID, want ...application.UserMembership) {
	t.Helper()
	got, err := repo.ListActiveWithMerchantByUser(ctx, userID)
	if err != nil {
		t.Fatalf("%s: ListActiveWithMerchantByUser: %v", what, err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s =\n  %+v\nwant\n  %+v", what, got, want)
	}
}

// MSH1 and MSH3: active memberships come oldest first whatever the insertion
// order and the merchant status, each with its own merchant, and removed ones
// are left out.
func TestIntegration_UserMemberships_ActiveOldestFirst(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	user := createUser(ctx, t, pool)
	now := testNow()

	suspended := createMerchantWithStatus(ctx, t, pool, "Suspended Fixture Ltda", domain.MerchantSuspended)
	pending := createMerchantWithStatus(ctx, t, pool, "Pending Fixture Ltda", domain.MerchantPending)
	active := createMerchantWithStatus(ctx, t, pool, "Active Fixture Ltda", domain.MerchantActive)
	left := createMerchantWithStatus(ctx, t, pool, "Left Fixture Ltda", domain.MerchantActive)

	// Inserted newest first, so the insertion order cannot pass for the sort.
	newest := joinMerchant(ctx, t, repo, active, user.ID, domain.RoleViewer, domain.MembershipActive, now)
	joinMerchant(ctx, t, repo, left, user.ID, domain.RoleAdmin, domain.MembershipRemoved, now.Add(-time.Hour))
	middle := joinMerchant(ctx, t, repo, pending, user.ID, domain.RoleDeveloper, domain.MembershipActive, now.Add(-2*time.Hour))
	oldest := joinMerchant(ctx, t, repo, suspended, user.ID, domain.RoleOwner, domain.MembershipActive, now.Add(-3*time.Hour))

	requireUserMemberships(ctx, t, repo, "memberships", user.ID, oldest, middle, newest)
}

// MSH1: memberships created at the same instant come in merchant id order, so
// the list never changes between two calls.
func TestIntegration_UserMemberships_TieBrokenByMerchant(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	user := createUser(ctx, t, pool)
	joinedAt := testNow()

	merchants := []domain.Merchant{createMerchant(ctx, t, pool), createMerchant(ctx, t, pool), createMerchant(ctx, t, pool)}
	slices.SortFunc(merchants, func(a, b domain.Merchant) int { return slices.Compare(a.ID[:], b.ID[:]) })
	want := make([]application.UserMembership, len(merchants))
	for i, merchant := range slices.Backward(merchants) {
		want[i] = joinMerchant(ctx, t, repo, merchant, user.ID, domain.RoleViewer, domain.MembershipActive, joinedAt)
	}

	requireUserMemberships(ctx, t, repo, "memberships created together", user.ID, want...)
}

// MSH2: a user sees only their own memberships, also in a merchant they share
// with someone else, and a user without any gets an empty list.
func TestIntegration_UserMemberships_ScopedToTheUser(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	first, second, loner := createUser(ctx, t, pool), createUser(ctx, t, pool), createUser(ctx, t, pool)
	now := testNow()

	shared := createMerchantWithStatus(ctx, t, pool, "Shared Fixture Ltda", domain.MerchantActive)
	onlySecond := createMerchantWithStatus(ctx, t, pool, "Second Fixture Ltda", domain.MerchantActive)
	firstInShared := joinMerchant(ctx, t, repo, shared, first.ID, domain.RoleOwner, domain.MembershipActive, now)
	secondInShared := joinMerchant(ctx, t, repo, shared, second.ID, domain.RoleViewer, domain.MembershipActive, now)
	secondAlone := joinMerchant(ctx, t, repo, onlySecond, second.ID, domain.RoleOwner, domain.MembershipActive, now.Add(time.Minute))

	requireUserMemberships(ctx, t, repo, "memberships of the first user", first.ID, firstInShared)
	requireUserMemberships(ctx, t, repo, "memberships of the second user", second.ID, secondInShared, secondAlone)
	requireUserMemberships(ctx, t, repo, "memberships of a user without any", loner.ID)
}
