package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// CaptureMethod says who captures an authorized payment.
type CaptureMethod string

// Capture methods: automatic captures inside confirm, manual waits for a
// capture request.
const (
	CaptureMethodAutomatic CaptureMethod = "automatic"
	CaptureMethodManual    CaptureMethod = "manual"
)

// Valid reports whether m is a known capture method.
func (m CaptureMethod) Valid() bool {
	return m == CaptureMethodAutomatic || m == CaptureMethodManual
}

// ReviewMode says who decides a payment held for review.
type ReviewMode string

// Review modes: merchant leaves the decision to the merchant's own users,
// platform to the Iris Gate risk staff.
const (
	ReviewModeMerchant ReviewMode = "merchant"
	ReviewModePlatform ReviewMode = "platform"
)

// Valid reports whether m is a known review mode.
func (m ReviewMode) Valid() bool {
	return m == ReviewModeMerchant || m == ReviewModePlatform
}

// Bounds and defaults of the payment settings, in hours. A review must end
// before the authorization does, so its timeout is at most the TTL minus
// reviewTimeoutMarginHours. That makes 2 h the smallest TTL that validates.
const (
	minAuthorizationTTLHours     = 1
	maxAuthorizationTTLHours     = 168
	minReviewTimeoutHours        = 1
	reviewTimeoutMarginHours     = 1
	defaultAuthorizationTTLHours = 168
	defaultReviewTimeoutHours    = 72
)

// PaymentSettings holds how a merchant's payments are captured and reviewed.
type PaymentSettings struct {
	MerchantID            uuid.UUID
	CaptureMethod         CaptureMethod
	AuthorizationTTLHours int
	ReviewMode            ReviewMode
	ReviewTimeoutHours    int
	// UpdatedAt is zero while the merchant still uses the defaults.
	UpdatedAt time.Time
}

// DefaultPaymentSettings returns the settings of a merchant that never changed
// them.
func DefaultPaymentSettings(merchantID uuid.UUID) PaymentSettings {
	return PaymentSettings{
		MerchantID:            merchantID,
		CaptureMethod:         CaptureMethodAutomatic,
		AuthorizationTTLHours: defaultAuthorizationTTLHours,
		ReviewMode:            ReviewModeMerchant,
		ReviewTimeoutHours:    defaultReviewTimeoutHours,
	}
}

// Validate checks every field and the relation between the two durations. A
// failure is ErrInvalidPaymentSettings.
func (s PaymentSettings) Validate() error {
	if s.MerchantID == uuid.Nil {
		return fmt.Errorf("%w: merchant_id required", ErrInvalidPaymentSettings)
	}
	if !s.CaptureMethod.Valid() {
		return fmt.Errorf("%w: unknown capture_method %q", ErrInvalidPaymentSettings, s.CaptureMethod)
	}
	if !s.ReviewMode.Valid() {
		return fmt.Errorf("%w: unknown review_mode %q", ErrInvalidPaymentSettings, s.ReviewMode)
	}
	if s.AuthorizationTTLHours < minAuthorizationTTLHours || s.AuthorizationTTLHours > maxAuthorizationTTLHours {
		return fmt.Errorf("%w: authorization_ttl_hours must be %d to %d (got %d)",
			ErrInvalidPaymentSettings, minAuthorizationTTLHours, maxAuthorizationTTLHours, s.AuthorizationTTLHours)
	}
	if s.ReviewTimeoutHours < minReviewTimeoutHours || s.ReviewTimeoutHours > s.AuthorizationTTLHours-reviewTimeoutMarginHours {
		return fmt.Errorf("%w: review_timeout_hours must be at least %d and at least %d below authorization_ttl_hours (got %d)",
			ErrInvalidPaymentSettings, minReviewTimeoutHours, reviewTimeoutMarginHours, s.ReviewTimeoutHours)
	}
	return nil
}
