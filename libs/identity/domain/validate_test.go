package domain_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestCanonicalEmail(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		raw    string
		want   string
		reject bool
	}{
		{name: "trims and lowercases the domain", raw: "  " + fixtureMixedCaseEmail + "  ", want: fixtureCanonicalEmail},
		{name: "upper domain is the same mailbox", raw: fixtureUpperDomainEmail, want: fixtureCanonicalEmail},
		{name: "bare address", raw: fixtureEmail, want: fixtureEmail},
		{name: "trims surrounding line breaks", raw: fixtureTrailingLFEmail, want: fixtureEmail},
		{name: "display name", raw: fixtureDisplayNameEmail, reject: true},
		{name: "display name without space", raw: fixtureTightDisplayEmail, reject: true},
		{name: "angle brackets", raw: fixtureAngleAddrEmail, reject: true},
		{name: "quoted local part", raw: fixtureQuotedLocalEmail, reject: true},
		{name: "nul", raw: fixtureControlNULEmail, reject: true},
		{name: "line feed", raw: fixtureControlLFEmail, reject: true},
		{name: "carriage return", raw: fixtureControlCREmail, reject: true},
		{name: "tab", raw: fixtureTabEmail, reject: true},
		{name: "nbsp", raw: fixtureNBSPEmail, reject: true},
		{name: "internal space", raw: fixtureSpacedEmail, reject: true},
		{name: "consecutive dots", raw: fixtureDotDotEmail, reject: true},
		{name: "domain without a dot", raw: fixtureNoDotEmail, reject: true},
		{name: "not an address", raw: fixtureBadEmail, reject: true},
		{name: "blank", raw: "   ", reject: true},
		{name: "empty", raw: "", reject: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := domain.CanonicalEmail(tt.raw)
			if tt.reject {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				if got != "" {
					t.Fatalf("CanonicalEmail = %q", got)
				}
				assertAddressOmitted(t, err, tt.raw)
				assertConstructorsRejectEmail(t, tt.raw)
				return
			}
			if err != nil {
				t.Fatalf("CanonicalEmail: %v", err)
			}
			if got != tt.want {
				t.Fatalf("CanonicalEmail = %q, want %q", got, tt.want)
			}
		})
	}
}

func assertAddressOmitted(t *testing.T, err error, raw string) {
	t.Helper()
	text := err.Error()
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" && strings.Contains(text, trimmed) {
		t.Fatalf("validation error contains the address: %v", err)
	}
	if strings.Contains(raw, fixtureEmail) && strings.Contains(text, fixtureEmail) {
		t.Fatalf("validation error contains the mailbox: %v", err)
	}
}

func assertConstructorsRejectEmail(t *testing.T, raw string) {
	t.Helper()
	if _, err := domain.NewUser(uuid.New(), raw, fixtureNow); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("NewUser err = %v, want ErrValidation", err)
	}
	if _, err := domain.NewSelfSignupMerchant(uuid.New(), fixtureLegalName, fixtureDocument, raw, fixtureNow); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("NewSelfSignupMerchant err = %v, want ErrValidation", err)
	}
	args := validInvitationArgs()
	args.email = raw
	if _, err := newInvitation(args.id, args); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("NewInvitation err = %v, want ErrValidation", err)
	}
}
