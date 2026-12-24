package application_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

const (
	issueKeyListPrefixActive  = "pfxlistactive001"
	issueKeyListPrefixRestr   = "pfxlistrestr0002"
	issueKeyListPrefixPub     = "pfxlistpub000003"
	issueKeyListPrefixRevoked = "pfxlistrev000004"
	issueKeyListPrefixExpired = "pfxlistexp000005"
	issueKeyListPrefixForeign = "pfxlistother0006"
)

var errIssueKeyListRepo = errors.New("api key list failed")

type issueKeySliceLister struct {
	rows []domain.APIKey
	leak bool
	err  error
}

func (l issueKeySliceLister) ListByMerchant(_ context.Context, merchantID uuid.UUID) ([]domain.APIKey, error) {
	if l.err != nil {
		return nil, l.err
	}
	if l.leak {
		return l.rows, nil
	}
	var out []domain.APIKey
	for _, k := range l.rows {
		if k.MerchantID == merchantID {
			out = append(out, k)
		}
	}
	return out, nil
}

func TestAPIKeyViewStatusAt(t *testing.T) {
	t.Parallel()

	future := issueKeyTestNow.Add(time.Hour)
	atNow := issueKeyTestNow
	past := issueKeyTestNow.Add(-time.Second)

	cases := []struct {
		name    string
		status  domain.APIKeyStatus
		expires *time.Time
		want    application.APIKeyViewStatus
	}{
		{name: "active without expiry", status: domain.APIKeyActive, want: application.APIKeyViewActive},
		{name: "active with future expiry", status: domain.APIKeyActive, expires: &future, want: application.APIKeyViewActive},
		{name: "expired at now", status: domain.APIKeyActive, expires: &atNow, want: application.APIKeyViewExpired},
		{name: "expired before now", status: domain.APIKeyActive, expires: &past, want: application.APIKeyViewExpired},
		{name: "revoked without expiry", status: domain.APIKeyRevoked, want: application.APIKeyViewRevoked},
		{name: "revoked beats expired", status: domain.APIKeyRevoked, expires: &past, want: application.APIKeyViewRevoked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k := domain.APIKey{Status: tc.status, ExpiresAt: tc.expires}
			if got := application.APIKeyViewStatusAt(k, issueKeyTestNow); got != tc.want {
				t.Fatalf("APIKeyViewStatusAt = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestListAPIKeys_ReturnsMetadataOnlyAndListsRevokedAndExpired(t *testing.T) {
	t.Parallel()

	// Ensure the view type exposes no Hash or Secret field.
	summaryType := reflect.TypeOf(application.APIKeySummary{})
	for i := range summaryType.NumField() {
		fieldName := strings.ToLower(summaryType.Field(i).Name)
		if strings.Contains(fieldName, "hash") || strings.Contains(fieldName, "secret") {
			t.Fatalf("APIKeySummary must not carry sensitive field %q", summaryType.Field(i).Name)
		}
	}

	merchantA, merchantB := uuid.New(), uuid.New()
	future := issueKeyTestNow.Add(24 * time.Hour)
	past := issueKeyTestNow.Add(-time.Hour)
	lastUsed := issueKeyTestNow.Add(-5 * time.Minute)
	revokedAt := issueKeyTestNow.Add(-10 * time.Minute)

	rows := []domain.APIKey{
		{
			ID: uuid.New(), MerchantID: merchantA, Kind: domain.APIKeySecret, Name: "secret-key",
			Prefix: issueKeyListPrefixActive, Hash: issueKeyFixtureHashRaw, Status: domain.APIKeyActive,
			Scopes: nil, CreatedAt: issueKeyTestNow.Add(-time.Minute), LastUsedAt: &lastUsed,
		},
		{
			ID: uuid.New(), MerchantID: merchantA, Kind: domain.APIKeyRestricted, Name: "restricted-key",
			Prefix: issueKeyListPrefixRestr, Hash: issueKeyFixtureHashRaw, Status: domain.APIKeyActive,
			Scopes: []string{string(domain.PermPaymentsRead)}, CreatedAt: issueKeyTestNow.Add(-2 * time.Minute), ExpiresAt: &future,
		},
		{
			ID: uuid.New(), MerchantID: merchantA, Kind: domain.APIKeyPublishable, Name: "publishable-key",
			Prefix: issueKeyListPrefixPub, Hash: "", Status: domain.APIKeyActive,
			Scopes: []string{}, CreatedAt: issueKeyTestNow.Add(-3 * time.Minute),
		},
		{
			ID: uuid.New(), MerchantID: merchantA, Kind: domain.APIKeySecret, Name: "revoked-key",
			Prefix: issueKeyListPrefixRevoked, Hash: issueKeyFixtureHashRaw, Status: domain.APIKeyRevoked,
			Scopes: []string{}, CreatedAt: issueKeyTestNow.Add(-4 * time.Minute), RevokedAt: &revokedAt, ExpiresAt: &past,
		},
		{
			ID: uuid.New(), MerchantID: merchantA, Kind: domain.APIKeyRestricted, Name: "expired-key",
			Prefix: issueKeyListPrefixExpired, Hash: issueKeyFixtureHashRaw, Status: domain.APIKeyActive,
			Scopes: []string{string(domain.PermLogsRead)}, CreatedAt: issueKeyTestNow.Add(-5 * time.Minute), ExpiresAt: &past,
		},
		{
			ID: uuid.New(), MerchantID: merchantB, Kind: domain.APIKeySecret, Name: "other-merchant-key",
			Prefix: issueKeyListPrefixForeign, Hash: issueKeyFixtureHashRaw, Status: domain.APIKeyActive,
			Scopes: []string{}, CreatedAt: issueKeyTestNow,
		},
	}

	uc := application.NewListAPIKeysUseCase(issueKeySliceLister{rows: rows}, fixedClock{t: issueKeyTestNow})
	got, err := uc.Execute(t.Context(), merchantA)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("len = %d, want 5", len(got))
	}

	// Secret key: active, empty non-nil scopes, no publishable key, last_used_at preserved.
	if got[0].ID != rows[0].ID || got[0].Status != application.APIKeyViewActive ||
		got[0].PublishableKey != "" || got[0].Scopes == nil || len(got[0].Scopes) != 0 ||
		got[0].LastUsedAt == nil || !got[0].LastUsedAt.Equal(lastUsed) {
		t.Fatalf("secret summary = %+v", got[0])
	}
	// Restricted key: active, scopes preserved, no publishable key, future expires_at preserved.
	if got[1].ID != rows[1].ID || got[1].Status != application.APIKeyViewActive ||
		got[1].PublishableKey != "" || !slices.Equal(got[1].Scopes, []string{string(domain.PermPaymentsRead)}) ||
		got[1].ExpiresAt == nil || !got[1].ExpiresAt.Equal(future) {
		t.Fatalf("restricted summary = %+v", got[1])
	}
	// Publishable key: PublishableKey is ipk_<prefix>.
	wantPub := domain.PublishableTokenScheme + "_" + issueKeyListPrefixPub
	if got[2].ID != rows[2].ID || got[2].Status != application.APIKeyViewActive || got[2].PublishableKey != wantPub {
		t.Fatalf("publishable summary = %+v, want publishable_key %q", got[2], wantPub)
	}
	// Revoked key: listed with revoked status even when also past expires_at.
	if got[3].ID != rows[3].ID || got[3].Status != application.APIKeyViewRevoked ||
		got[3].PublishableKey != "" || got[3].RevokedAt == nil || !got[3].RevokedAt.Equal(revokedAt) {
		t.Fatalf("revoked summary = %+v", got[3])
	}
	// Expired key: listed with expired status.
	if got[4].ID != rows[4].ID || got[4].Status != application.APIKeyViewExpired ||
		got[4].PublishableKey != "" || got[4].ExpiresAt == nil || !got[4].ExpiresAt.Equal(past) {
		t.Fatalf("expired summary = %+v", got[4])
	}

	// Mutating returned slice and pointers does not affect the stored rows.
	got[1].Scopes[0] = string(domain.PermPaymentsCapture)
	*got[1].ExpiresAt = future.Add(time.Hour)
	if rows[1].Scopes[0] != string(domain.PermPaymentsRead) || !rows[1].ExpiresAt.Equal(future) {
		t.Fatal("mutating APIKeySummary modified underlying row")
	}
}

func TestListAPIKeys_RejectsForeignRow(t *testing.T) {
	t.Parallel()
	merchantA, merchantB := uuid.New(), uuid.New()
	rows := []domain.APIKey{
		{ID: uuid.New(), MerchantID: merchantA, Kind: domain.APIKeySecret, Prefix: issueKeyListPrefixActive, Status: domain.APIKeyActive},
		{ID: uuid.New(), MerchantID: merchantB, Kind: domain.APIKeySecret, Prefix: issueKeyListPrefixForeign, Status: domain.APIKeyActive},
	}
	uc := application.NewListAPIKeysUseCase(issueKeySliceLister{rows: rows, leak: true}, fixedClock{t: issueKeyTestNow})

	got, err := uc.Execute(t.Context(), merchantA)
	if err == nil || got != nil {
		t.Fatalf("got = %v, err = %v; want nil slice and scope error", got, err)
	}
}

func TestListAPIKeys_EmptyValidationAndRepoError(t *testing.T) {
	t.Parallel()

	uc := application.NewListAPIKeysUseCase(issueKeySliceLister{}, fixedClock{t: issueKeyTestNow})
	got, err := uc.Execute(t.Context(), uuid.New())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty list = %#v, err = %v; want empty non-nil slice", got, err)
	}
	if _, err := uc.Execute(t.Context(), uuid.Nil); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("nil merchant err = %v, want ErrValidation", err)
	}

	broken := application.NewListAPIKeysUseCase(issueKeySliceLister{err: errIssueKeyListRepo}, fixedClock{t: issueKeyTestNow})
	if _, err := broken.Execute(t.Context(), uuid.New()); !errors.Is(err, errIssueKeyListRepo) {
		t.Fatalf("repo err = %v, want %v", err, errIssueKeyListRepo)
	}
}
