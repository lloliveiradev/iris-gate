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

func TestMerchant_LegalNameRuneLengthAndControls(t *testing.T) {
	t.Parallel()

	const marker = "secret-legal-name-marker"
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)

	constructors := []struct {
		name string
		fn   func(uuid.UUID, string, string, string, time.Time) (domain.Merchant, error)
	}{
		{"NewMerchant", domain.NewMerchant},
		{"NewSelfSignupMerchant", domain.NewSelfSignupMerchant},
	}

	tests := []struct {
		name      string
		legalName string
		wantErr   bool
	}{
		{name: "200 multibyte runes accepted", legalName: strings.Repeat("é", 200)},
		{name: "201 multibyte runes refused", legalName: strings.Repeat("é", 201), wantErr: true},
		{name: "nul refused", legalName: marker + "\x00", wantErr: true},
		{name: "newline refused", legalName: marker + "\nline2", wantErr: true},
		{name: "trailing newline refused", legalName: marker + "\n", wantErr: true},
		{name: "del refused", legalName: marker + "\x7f", wantErr: true},
		{name: "c1 control refused", legalName: marker + "\u0085", wantErr: true},
		{name: "invalid utf8 refused", legalName: marker + "\xff", wantErr: true},
	}

	for _, ctor := range constructors {
		for _, tt := range tests {
			t.Run(ctor.name+"/"+tt.name, func(t *testing.T) {
				t.Parallel()

				m, err := ctor.fn(uuid.New(), tt.legalName, "12345678000199", "ops@acme.test", now)
				if !tt.wantErr {
					if err != nil {
						t.Fatalf("err = %v, want nil", err)
					}
					if m.LegalName != tt.legalName {
						t.Fatalf("LegalName = %q, want %q", m.LegalName, tt.legalName)
					}
					return
				}
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), tt.legalName) {
					t.Fatalf("error echoed legal_name: %v", err)
				}
			})
		}
	}
}

func merchantStatusNewFixture(status domain.MerchantStatus, createdAt time.Time, approvedAt *time.Time) domain.Merchant {
	var approvedCopy *time.Time
	if approvedAt != nil {
		v := *approvedAt
		approvedCopy = &v
	}
	return domain.Merchant{
		ID:           uuid.New(),
		LegalName:    "ACME Pagamentos LTDA",
		Document:     "12345678000199",
		ContactEmail: "ops@acme.test",
		Status:       status,
		Onboarding:   domain.MerchantSalesLed,
		ApprovedAt:   approvedCopy,
		CreatedAt:    createdAt,
		UpdatedAt:    createdAt,
	}
}

func merchantStatusEqualTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func TestMerchant_StatusTransitions(t *testing.T) {
	t.Parallel()

	createdAt := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	approvedAt := createdAt.Add(time.Minute)
	actionAt := createdAt.Add(2 * time.Minute)

	methods := []struct {
		name string
		call func(*domain.Merchant, time.Time) error
	}{
		{"approve", (*domain.Merchant).Approve},
		{"suspend", (*domain.Merchant).Suspend},
		{"reactivate", (*domain.Merchant).Reactivate},
	}

	statuses := []struct {
		name       string
		status     domain.MerchantStatus
		approvedAt *time.Time
	}{
		{"pending", domain.MerchantPending, nil},
		{"active", domain.MerchantActive, &approvedAt},
		{"suspended", domain.MerchantSuspended, &approvedAt},
		{"empty", "", nil},
	}

	type merchantStatusExpect struct {
		wantOK         bool
		wantStatus     domain.MerchantStatus
		wantApprovedAt *time.Time
	}

	matrix := map[string]merchantStatusExpect{
		"pending/approve":      {wantOK: true, wantStatus: domain.MerchantActive, wantApprovedAt: &actionAt},
		"active/suspend":       {wantOK: true, wantStatus: domain.MerchantSuspended, wantApprovedAt: &approvedAt},
		"suspended/reactivate": {wantOK: true, wantStatus: domain.MerchantActive, wantApprovedAt: &approvedAt},
	}

	for _, st := range statuses {
		for _, method := range methods {
			key := st.name + "/" + method.name
			expect, defined := matrix[key]
			t.Run(key, func(t *testing.T) {
				t.Parallel()

				m := merchantStatusNewFixture(st.status, createdAt, st.approvedAt)
				before := m

				err := method.call(&m, actionAt)
				if defined && expect.wantOK {
					if err != nil {
						t.Fatalf("%s err = %v, want nil", key, err)
					}
					if m.Status != expect.wantStatus {
						t.Errorf("Status = %v, want %v", m.Status, expect.wantStatus)
					}
					if !merchantStatusEqualTimePtr(m.ApprovedAt, expect.wantApprovedAt) {
						t.Errorf("ApprovedAt = %v, want %v", m.ApprovedAt, expect.wantApprovedAt)
					}
					if !m.UpdatedAt.Equal(actionAt) {
						t.Errorf("UpdatedAt = %v, want %v", m.UpdatedAt, actionAt)
					}
					if !m.CreatedAt.Equal(createdAt) {
						t.Errorf("CreatedAt = %v, want %v", m.CreatedAt, createdAt)
					}
					return
				}

				if !errors.Is(err, domain.ErrInvalidStatusTransition) {
					t.Fatalf("%s err = %v, want ErrInvalidStatusTransition", key, err)
				}
				if m.ID != before.ID ||
					m.LegalName != before.LegalName ||
					m.Document != before.Document ||
					m.ContactEmail != before.ContactEmail ||
					m.Status != before.Status ||
					m.Onboarding != before.Onboarding ||
					!merchantStatusEqualTimePtr(m.ApprovedAt, before.ApprovedAt) ||
					m.ApprovedAt != before.ApprovedAt ||
					!m.CreatedAt.Equal(before.CreatedAt) ||
					!m.UpdatedAt.Equal(before.UpdatedAt) {
					t.Errorf("merchant mutated on error: got %+v, want %+v", m, before)
				}
			})
		}
	}
}

func TestMerchant_SuspendReactivateRoundTrip(t *testing.T) {
	t.Parallel()

	createdAt := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	approvedAt := createdAt.Add(time.Minute)
	suspendedAt := createdAt.Add(2 * time.Minute)
	reactivatedAt := createdAt.Add(3 * time.Minute)

	m, err := domain.NewMerchant(uuid.New(), "ACME Pagamentos LTDA", "12345678000199", "ops@acme.test", createdAt)
	if err != nil {
		t.Fatalf("NewMerchant err = %v", err)
	}
	if err := m.Approve(approvedAt); err != nil {
		t.Fatalf("Approve err = %v", err)
	}

	if err := m.Suspend(suspendedAt); err != nil {
		t.Fatalf("Suspend err = %v", err)
	}
	if m.Status != domain.MerchantSuspended {
		t.Errorf("after Suspend Status = %v, want %v", m.Status, domain.MerchantSuspended)
	}
	if m.ApprovedAt == nil || !m.ApprovedAt.Equal(approvedAt) {
		t.Errorf("after Suspend ApprovedAt = %v, want %v", m.ApprovedAt, approvedAt)
	}
	if !m.UpdatedAt.Equal(suspendedAt) {
		t.Errorf("after Suspend UpdatedAt = %v, want %v", m.UpdatedAt, suspendedAt)
	}
	if !m.CreatedAt.Equal(createdAt) {
		t.Errorf("after Suspend CreatedAt = %v, want %v", m.CreatedAt, createdAt)
	}

	if err := m.Reactivate(reactivatedAt); err != nil {
		t.Fatalf("Reactivate err = %v", err)
	}
	if m.Status != domain.MerchantActive {
		t.Errorf("after Reactivate Status = %v, want %v", m.Status, domain.MerchantActive)
	}
	if m.ApprovedAt == nil || !m.ApprovedAt.Equal(approvedAt) {
		t.Errorf("after Reactivate ApprovedAt = %v, want %v", m.ApprovedAt, approvedAt)
	}
	if !m.UpdatedAt.Equal(reactivatedAt) {
		t.Errorf("after Reactivate UpdatedAt = %v, want %v", m.UpdatedAt, reactivatedAt)
	}
	if !m.CreatedAt.Equal(createdAt) {
		t.Errorf("after Reactivate CreatedAt = %v, want %v", m.CreatedAt, createdAt)
	}
}
