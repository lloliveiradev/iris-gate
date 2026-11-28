package domain_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestNewMembership(t *testing.T) {
	t.Parallel()

	merchantID, userID := uuid.New(), uuid.New()
	tests := []struct {
		name       string
		merchantID uuid.UUID
		userID     uuid.UUID
		role       domain.Role
		wantErr    bool
	}{
		{name: "owner", merchantID: merchantID, userID: userID, role: domain.RoleOwner},
		{name: "risk analyst", merchantID: merchantID, userID: userID, role: domain.RoleRiskAnalyst},
		{name: "unknown role", merchantID: merchantID, userID: userID, role: "superuser", wantErr: true},
		{name: "empty role", merchantID: merchantID, userID: userID, role: "", wantErr: true},
		{name: "no merchant", merchantID: uuid.Nil, userID: userID, role: domain.RoleViewer, wantErr: true},
		{name: "no user", merchantID: merchantID, userID: uuid.Nil, role: domain.RoleViewer, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, err := domain.NewMembership(tt.merchantID, tt.userID, tt.role, fixtureNow)
			if tt.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewMembership err = %v", err)
			}
			if m.MerchantID != tt.merchantID || m.UserID != tt.userID || m.Role != tt.role ||
				m.Status != domain.MembershipActive || !m.CreatedAt.Equal(fixtureNow) {
				t.Errorf("membership = %+v", m)
			}
		})
	}
}
