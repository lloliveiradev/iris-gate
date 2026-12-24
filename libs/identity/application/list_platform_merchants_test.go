package application_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

const (
	platformMerchantListDocumentPrefix = "100000000000"
	platformMerchantListEmail          = "platform-list-fixture@example.com"
)

type platformMerchantListFakeStore struct {
	merchants  []domain.Merchant
	lastFilter application.PlatformMerchantFilter
	calls      int
	err        error
	returnNil  bool
}

func (f *platformMerchantListFakeStore) List(
	_ context.Context,
	filter application.PlatformMerchantFilter,
) ([]domain.Merchant, error) {
	f.calls++
	f.lastFilter = filter
	if f.err != nil {
		return nil, f.err
	}
	if f.returnNil {
		return nil, nil
	}

	out := make([]domain.Merchant, 0, len(f.merchants))
	for _, m := range f.merchants {
		if filter.Status != "" && m.Status != filter.Status {
			continue
		}
		if filter.Query != "" && !strings.Contains(strings.ToLower(m.LegalName), strings.ToLower(filter.Query)) {
			continue
		}
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b domain.Merchant) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return bytes.Compare(b.ID[:], a.ID[:])
	})
	if filter.After != nil {
		after := make([]domain.Merchant, 0, len(out))
		for _, m := range out {
			if m.CreatedAt.Before(filter.After.CreatedAt) ||
				(m.CreatedAt.Equal(filter.After.CreatedAt) && bytes.Compare(m.ID[:], filter.After.ID[:]) < 0) {
				after = append(after, m)
			}
		}
		out = after
	}
	if limit := filter.FetchLimit(); len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func platformMerchantListAdminPrincipal(t *testing.T) domain.Principal {
	t.Helper()
	p, err := domain.NewPlatformPrincipal(domain.PlatformStaff{
		UserID: uuid.New(),
		Role:   domain.PlatformAdmin,
	}, time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("NewPlatformPrincipal: %v", err)
	}
	return p
}

func platformMerchantListMakeMerchant(
	id uuid.UUID,
	name string,
	seq int,
	status domain.MerchantStatus,
	at time.Time,
) domain.Merchant {
	return domain.Merchant{
		ID:           id,
		LegalName:    name,
		Document:     fmt.Sprintf("%s%02d", platformMerchantListDocumentPrefix, seq),
		ContactEmail: platformMerchantListEmail,
		Status:       status,
		Onboarding:   domain.MerchantSalesLed,
		CreatedAt:    at.UTC(),
		UpdatedAt:    at.UTC(),
	}
}

func platformMerchantListIDs(merchants []domain.Merchant) []uuid.UUID {
	ids := make([]uuid.UUID, len(merchants))
	for i, m := range merchants {
		ids[i] = m.ID
	}
	return ids
}

func TestListPlatformMerchants_Authorization(t *testing.T) {
	t.Parallel()

	forbidden := map[string]domain.Principal{
		"zero principal": {},
		"merchant user with spoofed permission": {
			Type:        domain.PrincipalUser,
			ID:          uuid.New(),
			MerchantID:  uuid.New(),
			Role:        domain.RoleOwner,
			Permissions: []domain.Permission{domain.PermPlatformMerchantsManage},
		},
		"secret api key with spoofed permission": {
			Type:        domain.PrincipalAPIKey,
			ID:          uuid.New(),
			MerchantID:  uuid.New(),
			APIKeyKind:  domain.APIKeySecret,
			Permissions: []domain.Permission{domain.PermPlatformMerchantsManage},
		},
		"publishable api key": {
			Type:        domain.PrincipalAPIKey,
			ID:          uuid.New(),
			MerchantID:  uuid.New(),
			APIKeyKind:  domain.APIKeyPublishable,
			Permissions: domain.PublishableKeyPermissions(),
		},
		"platform user without permissions": {
			Type:         domain.PrincipalPlatformUser,
			ID:           uuid.New(),
			PlatformRole: domain.PlatformRole("platform_support"),
			Permissions:  nil,
		},
		"platform user with other permission only": {
			Type:         domain.PrincipalPlatformUser,
			ID:           uuid.New(),
			PlatformRole: domain.PlatformAdmin,
			Permissions:  []domain.Permission{domain.PermPlatformMetricsRead},
		},
	}

	for name, principal := range forbidden {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := &platformMerchantListFakeStore{}
			uc := application.NewListPlatformMerchantsUseCase(store)
			_, err := uc.Execute(t.Context(), application.ListPlatformMerchantsInput{
				Principal: principal,
				Status:    domain.MerchantStatus("invalid"),
				Limit:     -1,
				Cursor:    "bad",
			})
			if !errors.Is(err, application.ErrInsufficientRole) {
				t.Fatalf("Execute err = %v, want ErrInsufficientRole", err)
			}
			if store.calls != 0 {
				t.Errorf("store calls = %d, want 0", store.calls)
			}
		})
	}
}

func TestListPlatformMerchants_PaginationAndTieBreaker(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 24, 12, 0, 0, 123456000, time.UTC)
	idOldest := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	idTieLow := uuid.MustParse("00000000-0000-4000-8000-000000000002")
	idTieHigh := uuid.MustParse("00000000-0000-4000-8000-000000000003")
	idNewest := uuid.MustParse("00000000-0000-4000-8000-000000000004")

	store := &platformMerchantListFakeStore{
		merchants: []domain.Merchant{
			platformMerchantListMakeMerchant(idOldest, "Alpha Store", 1, domain.MerchantPending, base),
			platformMerchantListMakeMerchant(idTieLow, "Beta Store", 2, domain.MerchantActive, base.Add(time.Microsecond)),
			platformMerchantListMakeMerchant(idTieHigh, "Gamma Store", 3, domain.MerchantSuspended, base.Add(time.Microsecond)),
			platformMerchantListMakeMerchant(idNewest, "Delta Store", 4, domain.MerchantActive, base.Add(2*time.Microsecond)),
		},
	}
	uc := application.NewListPlatformMerchantsUseCase(store)
	admin := platformMerchantListAdminPrincipal(t)

	page1, err := uc.Execute(t.Context(), application.ListPlatformMerchantsInput{
		Principal: admin,
		Limit:     2,
	})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if !store.lastFilter.PeekNext {
		t.Error("expected PeekNext to be true")
	}
	if got, want := platformMerchantListIDs(page1.Merchants), []uuid.UUID{idNewest, idTieHigh}; !slices.Equal(got, want) {
		t.Fatalf("page 1 ids = %v, want %v", got, want)
	}
	if page1.NextCursor == "" {
		t.Fatal("page 1 NextCursor is empty, want cursor for page 2")
	}

	page2, err := uc.Execute(t.Context(), application.ListPlatformMerchantsInput{
		Principal: admin,
		Cursor:    page1.NextCursor,
		Limit:     2,
	})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if got, want := platformMerchantListIDs(page2.Merchants), []uuid.UUID{idTieLow, idOldest}; !slices.Equal(got, want) {
		t.Fatalf("page 2 ids = %v, want %v", got, want)
	}
	if page2.NextCursor != "" {
		t.Fatalf("page 2 NextCursor = %q, want empty on exact final page", page2.NextCursor)
	}
}

func TestListPlatformMerchants_FiltersDefaultLimitAndEmptySlice(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	admin := platformMerchantListAdminPrincipal(t)

	t.Run("default limit and nil store slice yields empty non-nil slice", func(t *testing.T) {
		t.Parallel()
		store := &platformMerchantListFakeStore{returnNil: true}
		uc := application.NewListPlatformMerchantsUseCase(store)
		out, err := uc.Execute(t.Context(), application.ListPlatformMerchantsInput{Principal: admin})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if out.Merchants == nil || len(out.Merchants) != 0 || out.NextCursor != "" {
			t.Fatalf("got %#v, want non-nil empty slice and empty NextCursor", out)
		}
		if store.lastFilter.Limit != application.DefaultPlatformMerchantListLimit {
			t.Errorf("filter.Limit = %d, want %d", store.lastFilter.Limit, application.DefaultPlatformMerchantListLimit)
		}
	})

	t.Run("trims query and filters by status and case-insensitive substring", func(t *testing.T) {
		t.Parallel()
		store := &platformMerchantListFakeStore{
			merchants: []domain.Merchant{
				platformMerchantListMakeMerchant(uuid.New(), "Acme Payments", 1, domain.MerchantActive, base),
				platformMerchantListMakeMerchant(uuid.New(), "Acme Sandbox", 2, domain.MerchantPending, base.Add(time.Second)),
				platformMerchantListMakeMerchant(uuid.New(), "Other Corp", 3, domain.MerchantActive, base.Add(2*time.Second)),
			},
		}
		uc := application.NewListPlatformMerchantsUseCase(store)
		out, err := uc.Execute(t.Context(), application.ListPlatformMerchantsInput{
			Principal: admin,
			Status:    domain.MerchantActive,
			Query:     "  aCmE  ",
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if store.lastFilter.Query != "aCmE" || store.lastFilter.Status != domain.MerchantActive {
			t.Fatalf("filter = %+v, want status=active query=aCmE", store.lastFilter)
		}
		if len(out.Merchants) != 1 || out.Merchants[0].LegalName != "Acme Payments" {
			t.Fatalf("merchants = %+v, want only Acme Payments", out.Merchants)
		}
	})

	t.Run("whitespace-only query disables filter", func(t *testing.T) {
		t.Parallel()
		store := &platformMerchantListFakeStore{}
		uc := application.NewListPlatformMerchantsUseCase(store)
		if _, err := uc.Execute(t.Context(), application.ListPlatformMerchantsInput{
			Principal: admin,
			Query:     "   ",
		}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if store.lastFilter.Query != "" {
			t.Errorf("filter.Query = %q, want empty", store.lastFilter.Query)
		}
	})

	t.Run("max query length counts runes", func(t *testing.T) {
		t.Parallel()
		store := &platformMerchantListFakeStore{}
		uc := application.NewListPlatformMerchantsUseCase(store)
		exact := strings.Repeat("é", application.MaxPlatformMerchantQueryLength)
		if _, err := uc.Execute(t.Context(), application.ListPlatformMerchantsInput{
			Principal: admin,
			Query:     "  " + exact + "  ",
		}); err != nil {
			t.Fatalf("Execute with 120 runes: %v", err)
		}
		if store.lastFilter.Query != exact {
			t.Errorf("filter.Query len = %d, want %d bytes", len(store.lastFilter.Query), len(exact))
		}
	})

	t.Run("max limit still emits next cursor when limit+1 rows exist", func(t *testing.T) {
		t.Parallel()
		merchants := make([]domain.Merchant, 0, application.MaxPlatformMerchantListLimit+1)
		for i := range application.MaxPlatformMerchantListLimit + 1 {
			merchants = append(merchants, platformMerchantListMakeMerchant(
				uuid.New(), "Merchant", i, domain.MerchantActive, base.Add(time.Duration(i)*time.Microsecond),
			))
		}
		uc := application.NewListPlatformMerchantsUseCase(&platformMerchantListFakeStore{merchants: merchants})
		page1, err := uc.Execute(t.Context(), application.ListPlatformMerchantsInput{
			Principal: admin,
			Limit:     application.MaxPlatformMerchantListLimit,
		})
		if err != nil {
			t.Fatalf("page 1: %v", err)
		}
		if len(page1.Merchants) != application.MaxPlatformMerchantListLimit || page1.NextCursor == "" {
			t.Fatalf("page 1 len=%d next=%q, want %d and non-empty",
				len(page1.Merchants), page1.NextCursor, application.MaxPlatformMerchantListLimit)
		}
		page2, err := uc.Execute(t.Context(), application.ListPlatformMerchantsInput{
			Principal: admin,
			Cursor:    page1.NextCursor,
			Limit:     application.MaxPlatformMerchantListLimit,
		})
		if err != nil {
			t.Fatalf("page 2: %v", err)
		}
		if len(page2.Merchants) != 1 || page2.NextCursor != "" {
			t.Fatalf("page 2 len=%d next=%q, want 1 and empty", len(page2.Merchants), page2.NextCursor)
		}
	})
}

func TestListPlatformMerchants_ValidationErrors(t *testing.T) {
	t.Parallel()

	admin := platformMerchantListAdminPrincipal(t)
	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

	tests := []struct {
		name         string
		in           application.ListPlatformMerchantsInput
		isCursorCase bool
	}{
		{"unknown status", application.ListPlatformMerchantsInput{Principal: admin, Status: "archived"}, false},
		{"negative limit", application.ListPlatformMerchantsInput{Principal: admin, Limit: -1}, false},
		{"limit above max", application.ListPlatformMerchantsInput{Principal: admin, Limit: application.MaxPlatformMerchantListLimit + 1}, false},
		{"query too long in runes", application.ListPlatformMerchantsInput{Principal: admin, Query: strings.Repeat("é", application.MaxPlatformMerchantQueryLength+1)}, false},
		{"query with NUL", application.ListPlatformMerchantsInput{Principal: admin, Query: "acme\x00corp"}, false},
		{"query with newline", application.ListPlatformMerchantsInput{Principal: admin, Query: "acme\ncorp"}, false},
		{"query with trailing newline", application.ListPlatformMerchantsInput{Principal: admin, Query: "acme\n"}, false},
		{"query with leading tab", application.ListPlatformMerchantsInput{Principal: admin, Query: "\tacme"}, false},
		{"query with DEL", application.ListPlatformMerchantsInput{Principal: admin, Query: "acme\x7f"}, false},
		{"query with invalid utf8", application.ListPlatformMerchantsInput{Principal: admin, Query: "acme\xff\xfe"}, false},
		{"cursor not base64", application.ListPlatformMerchantsInput{Principal: admin, Cursor: "not!valid!base64"}, true},
		{"cursor padded base64", application.ListPlatformMerchantsInput{Principal: admin, Cursor: base64.URLEncoding.EncodeToString([]byte("2026-12-24T12:00:00.1Z|" + uuid.NewString()))}, true},
		{"cursor oversized", application.ListPlatformMerchantsInput{Principal: admin, Cursor: strings.Repeat("a", application.MaxPlatformMerchantCursorLength+1)}, true},
		{"cursor missing separator", application.ListPlatformMerchantsInput{Principal: admin, Cursor: encode("2026-12-24T12:00:00Z")}, true},
		{"cursor extra separator", application.ListPlatformMerchantsInput{Principal: admin, Cursor: encode("2026-12-24T12:00:00Z|" + uuid.NewString() + "|active")}, true},
		{"cursor bad timestamp", application.ListPlatformMerchantsInput{Principal: admin, Cursor: encode("not-a-time|" + uuid.NewString())}, true},
		{"cursor zero timestamp", application.ListPlatformMerchantsInput{Principal: admin, Cursor: encode("0001-01-01T00:00:00Z|" + uuid.NewString())}, true},
		{"cursor bad uuid", application.ListPlatformMerchantsInput{Principal: admin, Cursor: encode("2026-12-24T12:00:00Z|not-a-uuid")}, true},
		{"cursor nil uuid", application.ListPlatformMerchantsInput{Principal: admin, Cursor: encode("2026-12-24T12:00:00Z|" + uuid.Nil.String())}, true},
		{"cursor non-canonical uuid", application.ListPlatformMerchantsInput{Principal: admin, Cursor: encode("2026-12-24T12:00:00Z|urn:uuid:" + uuid.NewString())}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := &platformMerchantListFakeStore{}
			uc := application.NewListPlatformMerchantsUseCase(store)
			_, err := uc.Execute(t.Context(), tt.in)
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("Execute err = %v, want ErrValidation", err)
			}
			if errors.Is(err, application.ErrInvalidMerchantCursor) != tt.isCursorCase {
				t.Errorf("errors.Is(err, ErrInvalidMerchantCursor) = %v, want %v (err %v)",
					!tt.isCursorCase, tt.isCursorCase, err)
			}
			if store.calls != 0 {
				t.Errorf("store calls = %d, want 0", store.calls)
			}
		})
	}
}

func TestMerchantCursor_RoundTripMicrosecondAndLineBreaks(t *testing.T) {
	t.Parallel()

	want := application.MerchantCursor{
		CreatedAt: time.Date(2026, 12, 24, 15, 30, 45, 123456000, time.FixedZone("BRT", -3*3600)),
		ID:        uuid.New(),
	}
	encoded := application.EncodeMerchantCursor(want)
	if len(encoded) > application.MaxPlatformMerchantCursorLength {
		t.Fatalf("encoded cursor len = %d, exceeds %d", len(encoded), application.MaxPlatformMerchantCursorLength)
	}
	decodedRaw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode raw cursor: %v", err)
	}
	if strings.Count(string(decodedRaw), "|") != 1 {
		t.Fatalf("decoded cursor %q must carry only timestamp and id", string(decodedRaw))
	}

	got, err := application.DecodeMerchantCursor(encoded)
	if err != nil {
		t.Fatalf("DecodeMerchantCursor: %v", err)
	}
	if !got.CreatedAt.Equal(want.CreatedAt) || got.CreatedAt.Location() != time.UTC || got.ID != want.ID {
		t.Fatalf("decoded = %+v, want %s / %s UTC", got, want.CreatedAt.UTC(), want.ID)
	}

	mid := len(encoded) / 2
	for name, raw := range map[string]string{
		"empty":         "",
		"embedded LF":   encoded[:mid] + "\n" + encoded[mid:],
		"embedded CR":   encoded[:mid] + "\r" + encoded[mid:],
		"trailing CRLF": encoded + "\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := application.DecodeMerchantCursor(raw); !errors.Is(err, application.ErrInvalidMerchantCursor) {
				t.Errorf("DecodeMerchantCursor err = %v, want ErrInvalidMerchantCursor", err)
			}
		})
	}
}

func TestListPlatformMerchants_PropagatesErrorsWithoutMaskingCursorSentinel(t *testing.T) {
	t.Parallel()

	admin := platformMerchantListAdminPrincipal(t)

	t.Run("storage validation error does not match ErrInvalidMerchantCursor", func(t *testing.T) {
		t.Parallel()
		stored := fmt.Errorf("corrupt merchant row: %w", domain.ErrValidation)
		uc := application.NewListPlatformMerchantsUseCase(&platformMerchantListFakeStore{err: stored})
		_, err := uc.Execute(t.Context(), application.ListPlatformMerchantsInput{Principal: admin})
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("err = %v, want wrapped ErrValidation", err)
		}
		if errors.Is(err, application.ErrInvalidMerchantCursor) {
			t.Errorf("storage ErrValidation must not match ErrInvalidMerchantCursor: %v", err)
		}
	})

	t.Run("generic storage error propagates", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("db unavailable")
		uc := application.NewListPlatformMerchantsUseCase(&platformMerchantListFakeStore{err: boom})
		if _, err := uc.Execute(t.Context(), application.ListPlatformMerchantsInput{Principal: admin}); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})
}

func TestListPlatformMerchants_ContractLimits(t *testing.T) {
	t.Parallel()

	if application.DefaultPlatformMerchantListLimit != 25 {
		t.Errorf("DefaultPlatformMerchantListLimit = %d, want 25", application.DefaultPlatformMerchantListLimit)
	}
	if application.MaxPlatformMerchantListLimit != 100 {
		t.Errorf("MaxPlatformMerchantListLimit = %d, want 100", application.MaxPlatformMerchantListLimit)
	}
	if application.MaxPlatformMerchantQueryLength != 120 {
		t.Errorf("MaxPlatformMerchantQueryLength = %d, want 120", application.MaxPlatformMerchantQueryLength)
	}
	if application.MaxPlatformMerchantCursorLength != 512 {
		t.Errorf("MaxPlatformMerchantCursorLength = %d, want 512", application.MaxPlatformMerchantCursorLength)
	}
}
