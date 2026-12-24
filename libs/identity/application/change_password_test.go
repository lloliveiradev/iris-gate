package application_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestChangePassword_UpdatesHashAndRevokesEveryFamily(t *testing.T) {
	t.Parallel()

	h := newChangeHarness(t)
	seedPasswordChangeTokens(t, h.db)
	if err := h.uc.Execute(t.Context(), h.input(fakePassword, fixtureNewPassword)); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if h.db.commits.Load() != 1 || h.hasher.verifies.Load() != 1 {
		t.Fatalf("commits=%d verifies=%d", h.db.commits.Load(), h.hasher.verifies.Load())
	}
	u := h.db.mustUser(t, fakeUserID)
	if u.PasswordHash != phcDigest(fixtureNewPassword) || strings.Contains(u.PasswordHash, fixtureNewPassword) ||
		strings.Contains(u.PasswordHash, fakePassword) {
		t.Fatalf("password hash = %q", u.PasswordHash)
	}
	if u.PasswordChangedAt == nil || !u.PasswordChangedAt.Equal(sessionNow) {
		t.Fatalf("password_changed_at = %v", u.PasswordChangedAt)
	}
	assertFamiliesRevoked(t, h.db, fakeUserID, sessionNow)
	assertFamiliesOpen(t, h.db, fixtureOtherUserID)
	assertCredentialUsed(t, h.db, fixtureOutstandingResetToken, sessionNow)
	assertCredentialUsed(t, h.db, fixtureSetupPlaintext, sessionNow)
	assertCredentialUsed(t, h.db, fixtureSpentResetToken, fixtureSpentAt)
	assertCredentialUsed(t, h.db, fixtureSpentSetupToken, fixtureSpentAt)
	assertCredentialUnused(t, h.db, fixtureVerifyPlaintext)
	assertCredentialUnused(t, h.db, fixtureOtherResetToken)
	assertCredentialUnused(t, h.db, fixtureOtherSetupToken)
	if other := h.db.mustUser(t, fixtureOtherUserID); other.PasswordHash != phcDigest(fakePassword) {
		t.Fatal("another user's password changed")
	}

	confirmUC, err := application.NewConfirmPasswordResetUseCase(application.ConfirmPasswordResetDeps{
		Transactor: h.db, Hasher: h.hasher, Clock: fixedClock{t: sessionNow},
	})
	if err != nil {
		t.Fatalf("NewConfirmPasswordResetUseCase: %v", err)
	}
	for _, token := range []string{fixtureOutstandingResetToken, fixtureSetupPlaintext} {
		err := confirmUC.Execute(t.Context(), application.ConfirmPasswordResetInput{
			Token: token, NewPassword: fixtureNewPassword,
		})
		if !errors.Is(err, application.ErrPasswordTokenInvalid) {
			t.Fatalf("confirm retired token %s err = %v, want ErrPasswordTokenInvalid", token, err)
		}
	}
}

func TestChangePassword_RejectsWithoutWriting(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		userID      uuid.UUID
		current     string
		newPassword string
		arrange     func(*domain.User)
		dropUser    bool
		want        error
		verifies    int64
	}{
		{
			name: "wrong password", userID: fakeUserID, current: fakeWrongPassword, newPassword: fixtureNewPassword,
			want: domain.ErrInvalidCredentials, verifies: 1,
		},
		{
			name: "empty password", userID: fakeUserID, current: "", newPassword: fixtureNewPassword,
			want: domain.ErrInvalidCredentials, verifies: 0,
		},
		{
			name: "disabled user", userID: fakeUserID, current: fakePassword, newPassword: fixtureNewPassword,
			arrange: func(u *domain.User) { u.Status = domain.UserDisabled },
			want:    domain.ErrInvalidCredentials, verifies: 0,
		},
		{
			name: "user has no password", userID: fakeUserID, current: fakePassword, newPassword: fixtureNewPassword,
			arrange: func(u *domain.User) { u.PasswordHash = "" },
			want:    domain.ErrInvalidCredentials, verifies: 0,
		},
		{
			name: "unknown user", userID: fakeUserID, current: fakePassword, newPassword: fixtureNewPassword,
			dropUser: true, want: domain.ErrInvalidCredentials, verifies: 0,
		},
		{
			name: "short new password", userID: fakeUserID, current: fakePassword, newPassword: fixtureTooShortPassword,
			want: domain.ErrValidation, verifies: 1,
		},
		{
			name: "wrong current hides a short new password", userID: fakeUserID, current: fakeWrongPassword, newPassword: fixtureTooShortPassword,
			want: domain.ErrInvalidCredentials, verifies: 1,
		},
		{
			name: "nil user", userID: uuid.Nil, current: fakePassword, newPassword: fixtureNewPassword,
			want: domain.ErrValidation, verifies: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newChangeHarness(t)
			if tt.arrange != nil {
				u := h.db.mustUser(t, fakeUserID)
				tt.arrange(&u)
				h.db.users[fakeUserID] = u
			}
			if tt.dropUser {
				delete(h.db.users, fakeUserID)
			}
			err := h.uc.Execute(t.Context(), application.ChangePasswordInput{
				UserID: tt.userID, CurrentPassword: tt.current, NewPassword: tt.newPassword,
			})
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			assertNoSecrets(t, err.Error(), []string{fakePassword, fakeWrongPassword, fixtureNewPassword, fixtureTooShortPassword})
			if h.hasher.verifies.Load() != tt.verifies || h.db.commits.Load() != 0 {
				t.Fatalf("verifies=%d commits=%d, want verifies %d and no commit", h.hasher.verifies.Load(), h.db.commits.Load(), tt.verifies)
			}
			if !tt.dropUser {
				u := h.db.mustUser(t, fakeUserID)
				if u.PasswordHash == phcDigest(fixtureNewPassword) || u.PasswordHash == phcDigest(fixtureTooShortPassword) {
					t.Fatalf("password hash changed to %q", u.PasswordHash)
				}
				if tt.arrange == nil && u.PasswordHash != phcDigest(fakePassword) {
					t.Fatalf("password hash = %q, want it unchanged", u.PasswordHash)
				}
			}
			assertFamiliesOpen(t, h.db, fakeUserID)
			assertFamiliesOpen(t, h.db, fixtureOtherUserID)
		})
	}
}

func TestChangePassword_DoesNotApplyAStaleHash(t *testing.T) {
	t.Parallel()

	h := newChangeHarness(t)
	seedPasswordChangeTokens(t, h.db)
	h.db.divergedUser = fakeUserID
	h.db.divergedHash = fixtureDivergedPasswordHash
	err := h.uc.Execute(t.Context(), h.input(fakePassword, fixtureNewPassword))
	if !errors.Is(err, domain.ErrInvalidCredentials) || errors.Is(err, application.ErrPasswordNotCurrent) {
		t.Fatalf("err = %v, want ErrInvalidCredentials and not the store sentinel", err)
	}
	assertNoSecrets(t, err.Error(), []string{fakePassword, fixtureNewPassword, fixtureDivergedPasswordHash, phcDigest(fakePassword)})
	if h.db.commits.Load() != 0 || h.hasher.verifies.Load() != 1 {
		t.Fatalf("commits=%d verifies=%d", h.db.commits.Load(), h.hasher.verifies.Load())
	}
	if h.db.mustUser(t, fakeUserID).PasswordHash != phcDigest(fakePassword) {
		t.Fatal("a stale hash was replaced")
	}
	assertFamiliesOpen(t, h.db, fakeUserID)
	assertCredentialUnused(t, h.db, fixtureOutstandingResetToken)
	assertCredentialUnused(t, h.db, fixtureSetupPlaintext)
	assertCredentialUnused(t, h.db, fixtureVerifyPlaintext)
	assertCredentialUnused(t, h.db, fixtureOtherResetToken)
	assertCredentialUnused(t, h.db, fixtureOtherSetupToken)
	assertCredentialUsed(t, h.db, fixtureSpentResetToken, fixtureSpentAt)
	assertCredentialUsed(t, h.db, fixtureSpentSetupToken, fixtureSpentAt)
}

func TestChangePassword_RollsBackTogether(t *testing.T) {
	t.Parallel()

	t.Run("save failure", func(t *testing.T) {
		t.Parallel()
		h := newChangeHarness(t)
		seedPasswordChangeTokens(t, h.db)
		h.db.failSave = errStoreBroken
		err := h.uc.Execute(t.Context(), h.input(fakePassword, fixtureNewPassword))
		if !errors.Is(err, errStoreBroken) || errors.Is(err, domain.ErrInvalidCredentials) {
			t.Fatalf("err = %v, want the save error", err)
		}
		if h.db.mustUser(t, fakeUserID).PasswordHash != phcDigest(fakePassword) || h.db.commits.Load() != 0 {
			t.Fatal("save failure changed the password")
		}
		assertFamiliesOpen(t, h.db, fakeUserID)
		assertCredentialUnused(t, h.db, fixtureOutstandingResetToken)
		assertCredentialUnused(t, h.db, fixtureSetupPlaintext)
	})

	t.Run("revoke failure", func(t *testing.T) {
		t.Parallel()
		h := newChangeHarness(t)
		seedPasswordChangeTokens(t, h.db)
		h.db.failRevoke = errStoreBroken
		if err := h.uc.Execute(t.Context(), h.input(fakePassword, fixtureNewPassword)); !errors.Is(err, errStoreBroken) {
			t.Fatalf("err = %v, want the revoke error", err)
		}
		if h.db.mustUser(t, fakeUserID).PasswordHash != phcDigest(fakePassword) {
			t.Fatal("revoke failure kept the new password")
		}
		assertFamiliesOpen(t, h.db, fakeUserID)
		assertCredentialUnused(t, h.db, fixtureOutstandingResetToken)
		assertCredentialUnused(t, h.db, fixtureSetupPlaintext)
	})

	t.Run("retire failure", func(t *testing.T) {
		t.Parallel()
		h := newChangeHarness(t)
		seedPasswordChangeTokens(t, h.db)
		h.db.failRetire = errStoreBroken
		err := h.uc.Execute(t.Context(), h.input(fakePassword, fixtureNewPassword))
		if !errors.Is(err, errStoreBroken) || errors.Is(err, domain.ErrInvalidCredentials) {
			t.Fatalf("err = %v, want the retire error", err)
		}
		if h.db.mustUser(t, fakeUserID).PasswordHash != phcDigest(fakePassword) || h.db.commits.Load() != 0 {
			t.Fatal("retire failure changed the password")
		}
		assertFamiliesOpen(t, h.db, fakeUserID)
		assertCredentialUnused(t, h.db, fixtureOutstandingResetToken)
		assertCredentialUnused(t, h.db, fixtureSetupPlaintext)
	})

	t.Run("lookup failure", func(t *testing.T) {
		t.Parallel()
		h := newChangeHarness(t)
		h.db.failGet = errStoreBroken
		err := h.uc.Execute(t.Context(), h.input(fakePassword, fixtureNewPassword))
		if !errors.Is(err, errStoreBroken) || errors.Is(err, domain.ErrInvalidCredentials) || h.db.commits.Load() != 0 {
			t.Fatalf("err = %v commits=%d", err, h.db.commits.Load())
		}
	})
}

func TestNewChangePasswordUseCase_RejectsNilCollaborators(t *testing.T) {
	t.Parallel()

	db := newCredentialDB()
	deps := application.ChangePasswordDeps{Users: db, Transactor: db, Hasher: &phcHasher{}, Clock: fixedClock{t: sessionNow}}
	if _, err := application.NewChangePasswordUseCase(deps); err != nil {
		t.Fatalf("valid deps: %v", err)
	}
	deps.Hasher = nil
	if _, err := application.NewChangePasswordUseCase(deps); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
}

type changeHarness struct {
	db     *credentialDB
	uc     *application.ChangePasswordUseCase
	hasher *phcHasher
}

func newChangeHarness(t *testing.T) *changeHarness {
	t.Helper()
	db := newCredentialDB()
	db.addUser(withPassword(t, mustVerifiedUser(t, fakeUserID, fixtureLoginEmail), fakePassword))
	db.addUser(withPassword(t, mustVerifiedUser(t, fixtureOtherUserID, fixtureUnknownEmail), fakePassword))
	db.addRefresh(t, fakeUserID, fixtureFamilyOne)
	db.addRefresh(t, fakeUserID, fixtureFamilyTwo)
	db.addRefresh(t, fixtureOtherUserID, fixtureOtherFamily)
	hasher := &phcHasher{}
	uc, err := application.NewChangePasswordUseCase(application.ChangePasswordDeps{
		Users: db, Transactor: db, Hasher: hasher, Clock: fixedClock{t: sessionNow},
	})
	if err != nil {
		t.Fatalf("NewChangePasswordUseCase: %v", err)
	}
	return &changeHarness{db: db, uc: uc, hasher: hasher}
}

func (h *changeHarness) input(current, next string) application.ChangePasswordInput {
	return application.ChangePasswordInput{UserID: fakeUserID, CurrentPassword: current, NewPassword: next}
}

func seedPasswordChangeTokens(t *testing.T, db *credentialDB) {
	t.Helper()
	live := sessionNow.Add(time.Hour)
	spent := fixtureSpentAt
	db.addToken(t, fakeUserID, domain.UserTokenPasswordReset, fixtureOutstandingResetToken, live, nil)
	db.addToken(t, fakeUserID, domain.UserTokenPasswordReset, fixtureSpentResetToken, live, &spent)
	db.addToken(t, fakeUserID, domain.UserTokenPasswordSetup, fixtureSetupPlaintext, live, nil)
	db.addToken(t, fakeUserID, domain.UserTokenPasswordSetup, fixtureSpentSetupToken, live, &spent)
	db.addToken(t, fakeUserID, domain.UserTokenEmailVerification, fixtureVerifyPlaintext, live, nil)
	db.addToken(t, fixtureOtherUserID, domain.UserTokenPasswordReset, fixtureOtherResetToken, live, nil)
	db.addToken(t, fixtureOtherUserID, domain.UserTokenPasswordSetup, fixtureOtherSetupToken, live, nil)
}

func assertCredentialUsed(t *testing.T, db *credentialDB, plaintext string, used time.Time) {
	t.Helper()
	tok, ok := db.tokenByPlaintext(plaintext)
	if !ok || tok.UsedAt == nil || !tok.UsedAt.Equal(used) {
		t.Fatalf("token %s used at %v, want %s", plaintext, tok.UsedAt, used)
	}
}

func assertCredentialUnused(t *testing.T, db *credentialDB, plaintext string) {
	t.Helper()
	tok, ok := db.tokenByPlaintext(plaintext)
	if !ok || tok.UsedAt != nil {
		t.Fatalf("token %s = %+v, want it unused", plaintext, tok)
	}
}
