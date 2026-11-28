package domain_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestNewPlatformStaff(t *testing.T) {
	t.Parallel()

	userID := uuid.New()
	tests := []struct {
		name    string
		userID  uuid.UUID
		role    domain.PlatformRole
		wantErr bool
	}{
		{name: "admin", userID: userID, role: domain.PlatformAdmin},
		{name: "support", userID: userID, role: domain.PlatformSupport},
		{name: "merchant role", userID: userID, role: domain.PlatformRole(domain.RoleOwner), wantErr: true},
		{name: "no user", userID: uuid.Nil, role: domain.PlatformAdmin, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, err := domain.NewPlatformStaff(tt.userID, tt.role, fixtureNow)
			if tt.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewPlatformStaff err = %v", err)
			}
			if s.UserID != tt.userID || s.Role != tt.role || !s.CreatedAt.Equal(fixtureNow) {
				t.Errorf("staff = %+v", s)
			}
		})
	}
}
