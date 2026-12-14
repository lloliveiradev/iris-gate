package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestNewMerchant_OK(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	id := uuid.New()
	m, err := domain.NewMerchant(id, "ACME Pagamentos LTDA", "12345678000199", "ops@acme.test", now)
	if err != nil {
		t.Fatalf("NewMerchant err = %v", err)
	}
	if m.ID != id {
		t.Errorf("ID = %v, want %v", m.ID, id)
	}
	if m.Status != domain.MerchantPending {
		t.Errorf("Status = %v, want pending", m.Status)
	}
	if m.Onboarding != domain.MerchantSalesLed || m.ApprovedAt != nil {
		t.Errorf("Onboarding = %v, ApprovedAt = %v; want sales_led and nil", m.Onboarding, m.ApprovedAt)
	}
	if !m.CreatedAt.Equal(now) || !m.UpdatedAt.Equal(now) {
		t.Errorf("timestamps = %v / %v, want %v", m.CreatedAt, m.UpdatedAt, now)
	}
}

func TestNewMerchant_Invalid(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		id               uuid.UUID
		name, doc, email string
	}{
		"nil id":       {uuid.Nil, "ok", "12345678000199", "a@b.com"},
		"empty name":   {uuid.New(), "", "12345678000199", "a@b.com"},
		"name too big": {uuid.New(), strings.Repeat("x", 201), "12345678000199", "a@b.com"},
		"bad doc":      {uuid.New(), "ok", "abc", "a@b.com"},
		"short doc":    {uuid.New(), "ok", "1234567890", "a@b.com"},
		"bad email":    {uuid.New(), "ok", "12345678000199", "not-an-email"},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := domain.NewMerchant(tc.id, tc.name, tc.doc, tc.email, time.Now())
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

func TestMerchant_Approve_OK(t *testing.T) {
	t.Parallel()

	createdAt := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	approvedAt := createdAt.Add(time.Minute)
	m, err := domain.NewMerchant(uuid.New(), "ACME Pagamentos LTDA", "12345678000199", "ops@acme.test", createdAt)
	if err != nil {
		t.Fatalf("NewMerchant err = %v", err)
	}

	if err := m.Approve(approvedAt); err != nil {
		t.Fatalf("Approve err = %v", err)
	}
	if m.Status != domain.MerchantActive {
		t.Errorf("Status = %v, want %v", m.Status, domain.MerchantActive)
	}
	if m.ApprovedAt == nil || !m.ApprovedAt.Equal(approvedAt) {
		t.Errorf("ApprovedAt = %v, want %v", m.ApprovedAt, approvedAt)
	}
	if !m.UpdatedAt.Equal(approvedAt) {
		t.Errorf("UpdatedAt = %v, want %v", m.UpdatedAt, approvedAt)
	}
	if !m.CreatedAt.Equal(createdAt) {
		t.Errorf("CreatedAt = %v, want %v", m.CreatedAt, createdAt)
	}
}

func TestMerchant_Approve_RejectsNonPending(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	cases := map[string]domain.MerchantStatus{
		"already active": domain.MerchantActive,
		"suspended":      domain.MerchantSuspended,
		"empty status":   "",
	}
	for name, status := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := domain.Merchant{
				ID:        uuid.New(),
				Status:    status,
				CreatedAt: now,
				UpdatedAt: now,
			}
			err := m.Approve(now.Add(time.Minute))
			if !errors.Is(err, domain.ErrInvalidStatusTransition) {
				t.Fatalf("err = %v, want ErrInvalidStatusTransition", err)
			}
			if m.Status != status {
				t.Errorf("Status mutated to %v, want %v", m.Status, status)
			}
			if m.ApprovedAt != nil {
				t.Errorf("ApprovedAt = %v, want nil", m.ApprovedAt)
			}
		})
	}
}

func TestNewSelfSignupMerchant_OK(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	id := uuid.New()
	m, err := domain.NewSelfSignupMerchant(id, "  ACME Pagamentos LTDA  ", "12345678000199", "ops@acme.test", now)
	if err != nil {
		t.Fatalf("NewSelfSignupMerchant err = %v", err)
	}
	if m.ID != id || m.LegalName != "ACME Pagamentos LTDA" || m.Document != "12345678000199" || m.ContactEmail != "ops@acme.test" {
		t.Fatalf("merchant = %+v", m)
	}
	if m.Status != domain.MerchantPending || m.Onboarding != domain.MerchantSelfSignup || m.ApprovedAt != nil {
		t.Fatalf("status = %s, onboarding = %s, approved = %v", m.Status, m.Onboarding, m.ApprovedAt)
	}
	if !m.CreatedAt.Equal(now) || !m.UpdatedAt.Equal(now) {
		t.Fatalf("timestamps = %s / %s", m.CreatedAt, m.UpdatedAt)
	}

	sales, err := domain.NewMerchant(uuid.New(), "ACME Pagamentos LTDA", "12345678000199", "ops@acme.test", now)
	if err != nil {
		t.Fatalf("NewMerchant err = %v", err)
	}
	if sales.Onboarding != domain.MerchantSalesLed || sales.Status != domain.MerchantPending {
		t.Fatalf("sales-led merchant = %+v", sales)
	}

	approvedAt := now.Add(time.Minute)
	if err := m.Approve(approvedAt); err != nil {
		t.Fatalf("Approve err = %v", err)
	}
	if m.Status != domain.MerchantActive || m.ApprovedAt == nil || !m.ApprovedAt.Equal(approvedAt) {
		t.Fatalf("after approve status = %s, approved = %v", m.Status, m.ApprovedAt)
	}
}

func TestNewSelfSignupMerchant_Invalid(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		id               uuid.UUID
		name, doc, email string
	}{
		"nil id":       {uuid.Nil, "ok", "12345678000199", "a@b.com"},
		"empty name":   {uuid.New(), "  ", "12345678000199", "a@b.com"},
		"name too big": {uuid.New(), strings.Repeat("x", 201), "12345678000199", "a@b.com"},
		"bad doc":      {uuid.New(), "ok", "abc", "a@b.com"},
		"short doc":    {uuid.New(), "ok", "1234567890", "a@b.com"},
		"bad email":    {uuid.New(), "ok", "12345678000199", "not-an-email"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := domain.NewSelfSignupMerchant(tc.id, tc.name, tc.doc, tc.email, time.Now())
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}
