package domain

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// MerchantStatus is the lifecycle state of a Merchant.
type MerchantStatus string

// Merchant statuses. A new merchant starts pending.
const (
	MerchantPending   MerchantStatus = "pending"
	MerchantActive    MerchantStatus = "active"
	MerchantSuspended MerchantStatus = "suspended"
)

// MerchantOnboarding says how a merchant joined the platform.
type MerchantOnboarding string

// Onboarding paths (to-be section 4.4). Sales-led merchants are created by the
// platform (today through irisctl); self-signup merchants sign up themselves.
const (
	MerchantSalesLed   MerchantOnboarding = "sales_led"
	MerchantSelfSignup MerchantOnboarding = "self_signup"
)

// Merchant is a business that takes payments through the platform.
type Merchant struct {
	ID           uuid.UUID
	LegalName    string
	Document     string
	ContactEmail string
	Status       MerchantStatus
	Onboarding   MerchantOnboarding
	// ApprovedAt is when the platform approved the merchant; nil until then.
	ApprovedAt *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Merchant field limits.
const maxLegalNameLength = 200

var (
	documentRE = regexp.MustCompile(`^[0-9]{14}$`)
	// emailRE is deliberately permissive: strict validation belongs at the edge
	// (the format the user sees) or in a dedicated adapter.
	emailRE = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
)

// NewMerchant validates its input and returns a pending, sales-led merchant,
// the path irisctl create-merchant takes. It does no I/O: the caller (a use
// case) injects the id and the clock.
func NewMerchant(id uuid.UUID, legalName, document, email string, now time.Time) (Merchant, error) {
	return newMerchant(id, legalName, document, email, MerchantSalesLed, now)
}

// NewSelfSignupMerchant validates its input and returns a pending merchant
// that signed up itself. Onboarding is self_signup and ApprovedAt stays nil
// until the platform approves the merchant. It does no I/O: the caller (a
// use case) injects the id and the clock.
func NewSelfSignupMerchant(id uuid.UUID, legalName, document, email string, now time.Time) (Merchant, error) {
	return newMerchant(id, legalName, document, email, MerchantSelfSignup, now)
}

func newMerchant(
	id uuid.UUID,
	legalName, document, email string,
	onboarding MerchantOnboarding,
	now time.Time,
) (Merchant, error) {
	if err := requireID("id", id); err != nil {
		return Merchant{}, err
	}
	legalName = strings.TrimSpace(legalName)
	if l := len(legalName); l < 1 || l > maxLegalNameLength {
		return Merchant{}, fmt.Errorf("%w: legal_name length %d", ErrValidation, l)
	}
	if !documentRE.MatchString(document) {
		return Merchant{}, fmt.Errorf("%w: document must be 14 digits", ErrValidation)
	}
	if !emailRE.MatchString(email) {
		return Merchant{}, fmt.Errorf("%w: contact_email", ErrValidation)
	}
	return Merchant{
		ID:           id,
		LegalName:    legalName,
		Document:     document,
		ContactEmail: email,
		Status:       MerchantPending,
		Onboarding:   onboarding,
		CreatedAt:    now,
		UpdatedAt:    now,
	}, nil
}

// Approve moves a pending merchant to active and records when it was approved.
// Any other status yields ErrInvalidStatusTransition.
func (m *Merchant) Approve(at time.Time) error {
	if m.Status != MerchantPending {
		return fmt.Errorf("%w: cannot approve from %s", ErrInvalidStatusTransition, m.Status)
	}
	m.Status = MerchantActive
	m.ApprovedAt = &at
	m.UpdatedAt = at
	return nil
}
