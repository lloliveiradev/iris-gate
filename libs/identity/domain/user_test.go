package domain_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestNewUser(t *testing.T) {
	t.Parallel()

	id := uuid.New()
	u, err := domain.NewUser(id, fixtureEmail, fixtureNow)
	if err != nil {
		t.Fatalf("NewUser err = %v", err)
	}
	if u.ID != id || u.Email != fixtureEmail || u.Status != domain.UserActive || !u.CreatedAt.Equal(fixtureNow) {
		t.Errorf("user = %+v", u)
	}
	if u.Name != "" || u.PasswordHash != "" || u.EmailVerifiedAt != nil {
		t.Errorf("new user has name %q, password hash %q, verified at %v; want none", u.Name, u.PasswordHash, u.EmailVerifiedAt)
	}
}

func TestNewUser_Invalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		id    uuid.UUID
		email string
	}{
		{"nil id", uuid.Nil, fixtureEmail},
		{"bad email", uuid.New(), fixtureBadEmail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := domain.NewUser(tt.id, tt.email, fixtureNow); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}
