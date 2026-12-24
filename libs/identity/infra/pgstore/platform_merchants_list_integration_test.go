//go:build integration

package pgstore_test

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

const platformMerchantListMarkerPrefix = "pml-"

func platformMerchantListMarker() string {
	return platformMerchantListMarkerPrefix + uuid.NewString()
}

func platformMerchantListSeed(
	ctx context.Context,
	t *testing.T,
	pool *pgxpool.Pool,
	legalName string,
	status domain.MerchantStatus,
	createdAt time.Time,
) domain.Merchant {
	t.Helper()
	at := createdAt.UTC().Truncate(time.Microsecond)
	m, err := domain.NewMerchant(uuid.New(), legalName, uniqueDocument(), fixtureContactEmail, at)
	if err != nil {
		t.Fatalf("NewMerchant(%q): %v", legalName, err)
	}
	if status == domain.MerchantActive || status == domain.MerchantSuspended {
		if err := m.Approve(at); err != nil {
			t.Fatalf("Approve: %v", err)
		}
	}
	if status == domain.MerchantSuspended {
		if err := m.Suspend(at); err != nil {
			t.Fatalf("Suspend: %v", err)
		}
	}
	if err := pgstore.New(pool).Create(ctx, m); err != nil {
		t.Fatalf("create merchant %q: %v", legalName, err)
	}
	return m
}

func platformMerchantListAdmin(t *testing.T) domain.Principal {
	t.Helper()
	p, err := domain.NewPlatformPrincipal(domain.PlatformStaff{
		UserID: uuid.New(),
		Role:   domain.PlatformAdmin,
	}, testNow())
	if err != nil {
		t.Fatalf("NewPlatformPrincipal: %v", err)
	}
	return p
}

func platformMerchantListIDs(merchants []domain.Merchant) []uuid.UUID {
	ids := make([]uuid.UUID, len(merchants))
	for i, m := range merchants {
		ids[i] = m.ID
	}
	return ids
}

func TestIntegration_PlatformMerchantsList_StatusAndQueryFilters(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	uc := application.NewListPlatformMerchantsUseCase(pgstore.NewPlatformMerchantsLister(pool))
	admin := platformMerchantListAdmin(t)
	marker := platformMerchantListMarker()
	base := testNow()

	pending := platformMerchantListSeed(ctx, t, pool, marker+" Pending Co", domain.MerchantPending, base)
	active := platformMerchantListSeed(ctx, t, pool, marker+" Active Co", domain.MerchantActive, base.Add(time.Microsecond))
	suspended := platformMerchantListSeed(ctx, t, pool, marker+" Suspended Co", domain.MerchantSuspended, base.Add(2*time.Microsecond))

	tests := []struct {
		name   string
		status domain.MerchantStatus
		query  string
		want   []uuid.UUID
	}{
		{name: "all with marker", query: marker, want: []uuid.UUID{suspended.ID, active.ID, pending.ID}},
		{name: "case insensitive marker", query: strings.ToUpper(marker), want: []uuid.UUID{suspended.ID, active.ID, pending.ID}},
		{name: "pending only", status: domain.MerchantPending, query: marker, want: []uuid.UUID{pending.ID}},
		{name: "active only", status: domain.MerchantActive, query: marker, want: []uuid.UUID{active.ID}},
		{name: "suspended only", status: domain.MerchantSuspended, query: marker, want: []uuid.UUID{suspended.ID}},
		{name: "no matches", query: platformMerchantListMarker(), want: []uuid.UUID{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := uc.Execute(ctx, application.ListPlatformMerchantsInput{
				Principal: admin,
				Status:    tt.status,
				Query:     tt.query,
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if out.Merchants == nil {
				t.Fatal("Merchants slice is nil, want non-nil slice")
			}
			if got := platformMerchantListIDs(out.Merchants); !slices.Equal(got, tt.want) {
				t.Fatalf("ids = %v, want %v", got, tt.want)
			}
			if out.NextCursor != "" {
				t.Errorf("NextCursor = %q, want empty", out.NextCursor)
			}
			if len(out.Merchants) > 0 && out.Merchants[0].ID == active.ID {
				requireEqual(t, "active merchant round-trip", out.Merchants[0], active)
			}
		})
	}
}

func TestIntegration_PlatformMerchantsList_EscapesLikeWildcards(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	uc := application.NewListPlatformMerchantsUseCase(pgstore.NewPlatformMerchantsLister(pool))
	admin := platformMerchantListAdmin(t)
	marker := platformMerchantListMarker()
	base := testNow()

	withPercent := platformMerchantListSeed(ctx, t, pool, marker+" 100% real", domain.MerchantActive, base)
	platformMerchantListSeed(ctx, t, pool, marker+" 1000 real", domain.MerchantActive, base.Add(time.Microsecond))

	withUnderscore := platformMerchantListSeed(ctx, t, pool, marker+" a_b", domain.MerchantActive, base.Add(2*time.Microsecond))
	platformMerchantListSeed(ctx, t, pool, marker+" axb", domain.MerchantActive, base.Add(3*time.Microsecond))

	withBackslash := platformMerchantListSeed(ctx, t, pool, marker+` path\name`, domain.MerchantActive, base.Add(4*time.Microsecond))
	platformMerchantListSeed(ctx, t, pool, marker+" pathXname", domain.MerchantActive, base.Add(5*time.Microsecond))

	tests := []struct {
		name  string
		query string
		want  []uuid.UUID
	}{
		{name: "literal percent", query: marker + " 100%", want: []uuid.UUID{withPercent.ID}},
		{name: "literal underscore", query: marker + " a_b", want: []uuid.UUID{withUnderscore.ID}},
		{name: "literal backslash", query: marker + ` path\name`, want: []uuid.UUID{withBackslash.ID}},
		{name: "case insensitive with wildcard char", query: strings.ToUpper(marker) + " A_B", want: []uuid.UUID{withUnderscore.ID}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := uc.Execute(ctx, application.ListPlatformMerchantsInput{
				Principal: admin,
				Query:     tt.query,
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if got := platformMerchantListIDs(out.Merchants); !slices.Equal(got, tt.want) {
				t.Fatalf("ids = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIntegration_PlatformMerchantsList_WalkPagesWithTiedCreatedAt(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	uc := application.NewListPlatformMerchantsUseCase(pgstore.NewPlatformMerchantsLister(pool))
	admin := platformMerchantListAdmin(t)
	marker := platformMerchantListMarker()
	tiedAt := testNow()

	var seeded []domain.Merchant
	seeded = append(seeded, platformMerchantListSeed(ctx, t, pool, marker+" older", domain.MerchantPending, tiedAt.Add(-time.Microsecond)))
	for range 5 {
		seeded = append(seeded, platformMerchantListSeed(ctx, t, pool, marker+" tied", domain.MerchantActive, tiedAt))
	}
	seeded = append(seeded, platformMerchantListSeed(ctx, t, pool, marker+" newer", domain.MerchantSuspended, tiedAt.Add(time.Microsecond)))

	slices.SortFunc(seeded, func(a, b domain.Merchant) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return bytes.Compare(b.ID[:], a.ID[:])
	})
	wantIDs := platformMerchantListIDs(seeded)

	var (
		gotIDs []uuid.UUID
		cursor string
		pages  int
	)
	for {
		out, err := uc.Execute(ctx, application.ListPlatformMerchantsInput{
			Principal: admin,
			Query:     marker,
			Cursor:    cursor,
			Limit:     2,
		})
		if err != nil {
			t.Fatalf("page %d: %v", pages+1, err)
		}
		pages++
		gotIDs = append(gotIDs, platformMerchantListIDs(out.Merchants)...)
		if out.NextCursor == "" {
			break
		}
		cursor = out.NextCursor
		if pages > len(seeded)+1 {
			t.Fatalf("pagination did not terminate after %d pages", pages)
		}
	}

	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("walked ids = %v, want %v", gotIDs, wantIDs)
	}
}
