package domain_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/payments/domain"
)

func TestDefaultPaymentSettings(t *testing.T) {
	t.Parallel()
	merchantID := uuid.New()
	got := domain.DefaultPaymentSettings(merchantID)
	want := domain.PaymentSettings{
		MerchantID:            merchantID,
		CaptureMethod:         domain.CaptureMethodAutomatic,
		AuthorizationTTLHours: 168,
		ReviewMode:            domain.ReviewModeMerchant,
		ReviewTimeoutHours:    72,
	}
	if got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("defaults do not validate: %v", err)
	}
}

// SET1: the authorization TTL and review timeout bounds.
func TestPaymentSettings_ValidateHours(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		ttl, reviewTimeout int
		valid              bool
	}{
		"negative ttl":                  {ttl: -1, reviewTimeout: 1},
		"ttl 0":                         {ttl: 0, reviewTimeout: 1},
		"ttl 1 leaves no room (A4)":     {ttl: 1, reviewTimeout: 1},
		"ttl 1 with review timeout 0":   {ttl: 1, reviewTimeout: 0},
		"ttl 2 with review timeout 1":   {ttl: 2, reviewTimeout: 1, valid: true},
		"ttl 168":                       {ttl: 168, reviewTimeout: 72, valid: true},
		"ttl 169":                       {ttl: 169, reviewTimeout: 72},
		"negative review timeout":       {ttl: 168, reviewTimeout: -1},
		"review timeout 0":              {ttl: 168, reviewTimeout: 0},
		"review timeout 1":              {ttl: 168, reviewTimeout: 1, valid: true},
		"review timeout one below ttl":  {ttl: 168, reviewTimeout: 167, valid: true},
		"review timeout equal to ttl":   {ttl: 168, reviewTimeout: 168},
		"review timeout above ttl":      {ttl: 168, reviewTimeout: 169},
		"short ttl, timeout equal":      {ttl: 24, reviewTimeout: 24},
		"short ttl, timeout one below":  {ttl: 24, reviewTimeout: 23, valid: true},
		"ttl lowered below the default": {ttl: 48, reviewTimeout: 72},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings := domain.DefaultPaymentSettings(uuid.New())
			settings.AuthorizationTTLHours = tc.ttl
			settings.ReviewTimeoutHours = tc.reviewTimeout
			assertSettingsValidity(t, settings, tc.valid)
		})
	}
}

func TestPaymentSettings_ValidateFields(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		change func(*domain.PaymentSettings)
		valid  bool
	}{
		"manual capture":         {func(s *domain.PaymentSettings) { s.CaptureMethod = domain.CaptureMethodManual }, true},
		"platform review":        {func(s *domain.PaymentSettings) { s.ReviewMode = domain.ReviewModePlatform }, true},
		"nil merchant":           {func(s *domain.PaymentSettings) { s.MerchantID = uuid.Nil }, false},
		"empty capture method":   {func(s *domain.PaymentSettings) { s.CaptureMethod = "" }, false},
		"unknown capture method": {func(s *domain.PaymentSettings) { s.CaptureMethod = "Automatic" }, false},
		"empty review mode":      {func(s *domain.PaymentSettings) { s.ReviewMode = "" }, false},
		"unknown review mode":    {func(s *domain.PaymentSettings) { s.ReviewMode = "automatic" }, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings := domain.DefaultPaymentSettings(uuid.New())
			tc.change(&settings)
			assertSettingsValidity(t, settings, tc.valid)
		})
	}
}

// assertSettingsValidity also checks that an invalid setting stays an
// ErrValidation, which infra maps to 400.
func assertSettingsValidity(t *testing.T, settings domain.PaymentSettings, valid bool) {
	t.Helper()
	err := settings.Validate()
	if valid {
		if err != nil {
			t.Fatalf("Validate(%+v) = %v, want nil", settings, err)
		}
		return
	}
	if !errors.Is(err, domain.ErrInvalidPaymentSettings) || !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Validate(%+v) = %v, want ErrInvalidPaymentSettings wrapping ErrValidation", settings, err)
	}
}
