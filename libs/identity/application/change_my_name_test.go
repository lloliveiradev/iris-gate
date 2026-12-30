package application_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Fake values of the name change tests.
const (
	fixturePreviousName  = "Previous Fixture"
	fixtureNewName       = "Renamed Fixture"
	fixtureNameUserEmail = "renamed@example.test"
)

var errUserNameStoreDown = errors.New("user store unavailable")

type nameUpdate struct {
	userID uuid.UUID
	name   string
}

// userNamesFake holds one user and records every name it is asked to store.
type userNamesFake struct {
	user      domain.User
	loadErr   error
	updateErr error
	updates   []nameUpdate
}

func (f *userNamesFake) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	if f.loadErr != nil {
		return domain.User{}, f.loadErr
	}
	if id != f.user.ID {
		return domain.User{}, domain.ErrUserNotFound
	}
	return f.user, nil
}

func (f *userNamesFake) UpdateName(_ context.Context, userID uuid.UUID, name string) error {
	f.updates = append(f.updates, nameUpdate{userID: userID, name: name})
	return f.updateErr
}

func newUserNamesFake() *userNamesFake {
	return &userNamesFake{user: domain.User{
		ID: uuid.New(), Email: fixtureNameUserEmail, Name: fixturePreviousName, Status: domain.UserActive,
	}}
}

// NAM1: the trimmed name is stored for the caller and returned with the rest
// of the user.
func TestChangeMyName_NAM1_StoresTheNormalizedName(t *testing.T) {
	t.Parallel()

	store := newUserNamesFake()
	got, err := application.NewChangeMyNameUseCase(store).Execute(t.Context(), application.ChangeMyNameInput{
		UserID: store.user.ID, Name: "  " + fixtureNewName + "  ",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	want := store.user
	want.Name = fixtureNewName
	if got != want {
		t.Errorf("user = %+v, want %+v", got, want)
	}
	if len(store.updates) != 1 || store.updates[0] != (nameUpdate{userID: store.user.ID, name: fixtureNewName}) {
		t.Errorf("updates = %+v, want one update of the caller to %q", store.updates, fixtureNewName)
	}
}

// NAM2: a name the aggregate refuses writes nothing and is not echoed.
func TestChangeMyName_NAM2_InvalidNameWritesNothing(t *testing.T) {
	t.Parallel()

	for label, raw := range map[string]string{
		"blank":         "   ",
		"121 runes":     strings.Repeat("é", 121),
		"control":       fixtureNewName + "\x00",
		"bidirectional": fixtureNewName + "\u202e",
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			store := newUserNamesFake()
			_, err := application.NewChangeMyNameUseCase(store).Execute(t.Context(), application.ChangeMyNameInput{
				UserID: store.user.ID, Name: raw,
			})
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
			if strings.Contains(err.Error(), fixtureNewName) {
				t.Errorf("err = %q echoes the name", err)
			}
			if len(store.updates) != 0 {
				t.Errorf("updates = %+v, want none", store.updates)
			}
		})
	}
}

// A user disabled or removed after authentication answers ErrUserNotFound,
// both when the load already shows it and when only the write does.
func TestChangeMyName_RefusesAUserThatNoLongerStands(t *testing.T) {
	t.Parallel()

	for label, tc := range map[string]struct {
		change      func(*userNamesFake)
		wantUpdates int
	}{
		"unknown":               {func(f *userNamesFake) { f.loadErr = domain.ErrUserNotFound }, 0},
		"disabled":              {func(f *userNamesFake) { f.user.Status = domain.UserDisabled }, 0},
		"disabled before write": {func(f *userNamesFake) { f.updateErr = domain.ErrUserNotFound }, 1},
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			store := newUserNamesFake()
			tc.change(store)
			_, err := application.NewChangeMyNameUseCase(store).Execute(t.Context(), application.ChangeMyNameInput{
				UserID: store.user.ID, Name: fixtureNewName,
			})
			if !errors.Is(err, domain.ErrUserNotFound) {
				t.Fatalf("err = %v, want ErrUserNotFound", err)
			}
			if len(store.updates) != tc.wantUpdates {
				t.Errorf("updates = %+v, want %d", store.updates, tc.wantUpdates)
			}
		})
	}
}

func TestChangeMyName_WrapsStoreErrors(t *testing.T) {
	t.Parallel()

	for label, change := range map[string]func(*userNamesFake){
		"load":   func(f *userNamesFake) { f.loadErr = errUserNameStoreDown },
		"update": func(f *userNamesFake) { f.updateErr = errUserNameStoreDown },
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			store := newUserNamesFake()
			change(store)
			_, err := application.NewChangeMyNameUseCase(store).Execute(t.Context(), application.ChangeMyNameInput{
				UserID: store.user.ID, Name: fixtureNewName,
			})
			if !errors.Is(err, errUserNameStoreDown) || errors.Is(err, domain.ErrUserNotFound) {
				t.Errorf("err = %v, want the wrapped store error", err)
			}
		})
	}
}
