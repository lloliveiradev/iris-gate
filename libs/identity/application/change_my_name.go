package application

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// UserNameStore loads a user and stores a new display name.
type UserNameStore interface {
	UserByID
	// UpdateName writes the name of an active user and no other column, so a
	// password change or an email verification that commits in between is kept.
	// A missing or disabled user answers domain.ErrUserNotFound.
	UpdateName(ctx context.Context, userID uuid.UUID, name string) error
}

// ChangeMyNameInput is the signed-in user replacing their display name. UserID
// comes from the authenticated principal, never from the request.
type ChangeMyNameInput struct {
	UserID uuid.UUID
	Name   string
}

// ChangeMyNameUseCase changes the display name of a signed-in user. Like
// ChangePasswordUseCase it acts on the caller's own account, which belongs to
// no merchant, so it appends no audit event.
type ChangeMyNameUseCase struct {
	users UserNameStore
}

// NewChangeMyNameUseCase wires the use case.
func NewChangeMyNameUseCase(users UserNameStore) *ChangeMyNameUseCase {
	return &ChangeMyNameUseCase{users: users}
}

// Execute stores the name as domain.User.SetName normalizes it and returns the
// user with it. A name SetName refuses answers domain.ErrValidation and writes
// nothing. A user who is missing or disabled, also when that happens after the
// load, answers domain.ErrUserNotFound.
func (uc *ChangeMyNameUseCase) Execute(ctx context.Context, in ChangeMyNameInput) (domain.User, error) {
	user, err := uc.users.GetByID(ctx, in.UserID)
	if err != nil {
		return domain.User{}, fmt.Errorf("load user: %w", err)
	}
	if user.Status != domain.UserActive {
		return domain.User{}, fmt.Errorf("%w: user is not active", domain.ErrUserNotFound)
	}
	if err := user.SetName(in.Name); err != nil {
		return domain.User{}, err
	}
	if err := uc.users.UpdateName(ctx, user.ID, user.Name); err != nil {
		return domain.User{}, fmt.Errorf("store user name: %w", err)
	}
	return user, nil
}
