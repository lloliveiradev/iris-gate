package application_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

type harness struct {
	merchants *fakeMerchantRepo
	keys      *fakeAPIKeyRepo
	hasher    fakeHasher
	secrets   *seqSecrets
	clock     fixedClock
	ids       *seqIDs
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return &harness{
		merchants: newFakeMerchantRepo(),
		keys:      newFakeAPIKeyRepo(),
		hasher:    fakeHasher{},
		secrets:   &seqSecrets{},
		clock:     fixedClock{t: time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)},
		ids:       &seqIDs{},
	}
}

func TestCreateMerchant_OK(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	uc := application.NewCreateMerchantUseCase(h.merchants, h.clock, h.ids)
	m, err := uc.Execute(context.Background(), application.CreateMerchantInput{
		LegalName:    "ACME LTDA",
		Document:     "12345678000199",
		ContactEmail: "ops@acme.test",
	})
	if err != nil {
		t.Fatalf("Execute err = %v", err)
	}
	if m.Status != domain.MerchantPending {
		t.Errorf("status = %v", m.Status)
	}
	if m.ApprovedAt != nil {
		t.Errorf("approved_at = %v, want nil", m.ApprovedAt)
	}

	got, err := h.merchants.GetByID(context.Background(), m.ID)
	if err != nil || got.ID != m.ID {
		t.Fatalf("merchant not persisted: err=%v got=%v", err, got)
	}
}

func TestCreateMerchant_Active(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	uc := application.NewCreateMerchantUseCase(h.merchants, h.clock, h.ids)
	m, err := uc.Execute(context.Background(), application.CreateMerchantInput{
		LegalName:    "ACME LTDA",
		Document:     "12345678000199",
		ContactEmail: "ops@acme.test",
		Active:       true,
	})
	if err != nil {
		t.Fatalf("Execute err = %v", err)
	}
	if m.Status != domain.MerchantActive {
		t.Errorf("status = %v, want %v", m.Status, domain.MerchantActive)
	}
	if m.ApprovedAt == nil || !m.ApprovedAt.Equal(h.clock.t) {
		t.Errorf("approved_at = %v, want %v", m.ApprovedAt, h.clock.t)
	}

	got, err := h.merchants.GetByID(context.Background(), m.ID)
	if err != nil {
		t.Fatalf("GetByID err = %v", err)
	}
	if got.Status != domain.MerchantActive || got.ApprovedAt == nil || !got.ApprovedAt.Equal(h.clock.t) {
		t.Fatalf("persisted merchant = %+v, want active with approved_at %v", got, h.clock.t)
	}
}

func TestCreateMerchant_DuplicateDocument(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	uc := application.NewCreateMerchantUseCase(h.merchants, h.clock, h.ids)

	in := application.CreateMerchantInput{LegalName: "ACME", Document: "12345678000199", ContactEmail: "a@b.com"}
	if _, err := uc.Execute(context.Background(), in); err != nil {
		t.Fatalf("first execute: %v", err)
	}
	_, err := uc.Execute(context.Background(), in)
	if !errors.Is(err, domain.ErrDocumentExists) {
		t.Fatalf("err = %v, want ErrDocumentExists", err)
	}
}

func TestIssueAPIKey_OK(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	createUC := application.NewCreateMerchantUseCase(h.merchants, h.clock, h.ids)
	m, err := createUC.Execute(context.Background(), application.CreateMerchantInput{
		LegalName: "ACME", Document: "12345678000199", ContactEmail: "a@b.com",
	})
	if err != nil {
		t.Fatalf("create merchant: %v", err)
	}

	issueUC := issueKeyNewUseCase(t, h.merchants, h.keys, h.hasher, h.secrets, h.clock, h.ids)
	out, err := issueUC.Execute(context.Background(), application.IssueAPIKeyInput{
		MerchantID: m.ID,
		Kind:       domain.APIKeySecret,
		Name:       domain.LegacyAPIKeyName,
		Actor:      issueKeyTestActor,
	})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if out.Token == "" {
		t.Fatal("empty token")
	}
	if out.APIKey.Hash == "" || out.APIKey.Hash == "secret1" {
		t.Errorf("hash should be derived from the secret, got %q", out.APIKey.Hash)
	}
	if out.APIKey.Kind != domain.APIKeySecret || out.APIKey.Name != domain.LegacyAPIKeyName {
		t.Errorf("kind = %q, name = %q; want %q, %q", out.APIKey.Kind, out.APIKey.Name, domain.APIKeySecret, domain.LegacyAPIKeyName)
	}
	stored, err := h.keys.GetByID(context.Background(), m.ID, out.APIKey.ID)
	if err != nil || stored.Kind != domain.APIKeySecret || stored.Name != domain.LegacyAPIKeyName {
		t.Errorf("stored key kind = %q, name = %q, err = %v", stored.Kind, stored.Name, err)
	}
}

func TestAuthenticateAPIKey_FullFlow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	createUC := application.NewCreateMerchantUseCase(h.merchants, h.clock, h.ids)
	m, _ := createUC.Execute(context.Background(), application.CreateMerchantInput{
		LegalName: "ACME", Document: "12345678000199", ContactEmail: "a@b.com",
	})

	issueUC := issueKeyNewUseCase(t, h.merchants, h.keys, h.hasher, h.secrets, h.clock, h.ids)
	out, _ := issueUC.Execute(context.Background(), application.IssueAPIKeyInput{
		MerchantID: m.ID,
		Kind:       domain.APIKeySecret,
		Name:       domain.LegacyAPIKeyName,
		Actor:      issueKeyTestActor,
	})

	authUC := application.NewAuthenticateAPIKeyUseCase(h.keys, h.merchants, h.hasher, h.clock)

	t.Run("valid token", func(t *testing.T) {
		got, err := authUC.Execute(context.Background(), out.Token)
		if err != nil {
			t.Fatalf("authenticating a valid token failed: %v", err)
		}
		if got.Merchant.ID != m.ID {
			t.Fatalf("wrong merchant")
		}
	})

	t.Run("malformed token", func(t *testing.T) {
		_, err := authUC.Execute(context.Background(), "bogus")
		if !errors.Is(err, domain.ErrAPIKeyInvalid) {
			t.Fatalf("err = %v, want ErrAPIKeyInvalid", err)
		}
	})

	t.Run("wrong secret", func(t *testing.T) {
		_, err := authUC.Execute(context.Background(), domain.FormatToken(out.APIKey.Prefix, "wrong"))
		if !errors.Is(err, domain.ErrAPIKeyInvalid) {
			t.Fatalf("err = %v, want ErrAPIKeyInvalid", err)
		}
	})

	t.Run("revoked token", func(t *testing.T) {
		revokeUC := rollKeyRevokeOver(h.keys, h.clock)
		if _, err := revokeUC.Execute(context.Background(), rollKeyRevokeInput(m.ID, out.APIKey.ID)); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		_, err := authUC.Execute(context.Background(), out.Token)
		if !errors.Is(err, domain.ErrAPIKeyRevoked) {
			t.Fatalf("err = %v, want ErrAPIKeyRevoked", err)
		}
	})
}
