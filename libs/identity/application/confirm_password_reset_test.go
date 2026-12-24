package application_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestConfirmPasswordReset_PasswordResetToken(t *testing.T) {
	t.Parallel()

	h := newConfirmHarness(t)
	h.seedReset(t, fixtureUnknownResetToken)
	spent := fixtureSpentAt
	h.db.addToken(t, fakeUserID, domain.UserTokenPasswordReset, fixtureSpentResetToken, sessionNow.Add(time.Hour), &spent)
	h.db.addToken(t, fakeUserID, domain.UserTokenPasswordSetup, fixtureSpentSetupToken, sessionNow.Add(time.Hour), &spent)
	h.db.addToken(t, fakeUserID, domain.UserTokenEmailVerification, fixtureVerifyPlaintext, sessionNow.Add(time.Hour), nil)
	h.db.addToken(t, fixtureOtherUserID, domain.UserTokenPasswordReset, fixtureOtherResetToken, sessionNow.Add(time.Hour), nil)
	h.db.addToken(t, fixtureOtherUserID, domain.UserTokenPasswordSetup, fixtureOtherSetupToken, sessionNow.Add(time.Hour), nil)
	h.seedFamilies(t)

	if err := h.uc.Execute(t.Context(), h.input(fixtureUnknownResetToken)); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !slices.Equal(h.db.ops, []string{"lock", "claim", "retire", "save", "revoke"}) {
		t.Fatalf("ops = %v, want lock before claim, retire, save, revoke", h.db.ops)
	}
	if !slices.Equal(h.db.lockedUsers, []uuid.UUID{fakeUserID}) {
		t.Fatalf("lockedUsers = %v, want [%s]", h.db.lockedUsers, fakeUserID)
	}
	if len(h.db.claims) != 1 || h.db.claims[0] != domain.UserTokenPasswordReset {
		t.Fatalf("claims = %v, want one password_reset claim", h.db.claims)
	}
	h.assertSpent(t, fixtureUnknownResetToken, fakePassword, fixtureNewPassword)
	assertCredentialUsed(t, h.db, fixtureSecondResetToken, sessionNow)
	assertCredentialUsed(t, h.db, fixtureSetupPlaintext, sessionNow)
	assertCredentialUsed(t, h.db, fixtureSpentResetToken, fixtureSpentAt)
	assertCredentialUsed(t, h.db, fixtureSpentSetupToken, fixtureSpentAt)
	assertStillOpenToken(t, h.db, fixtureVerifyPlaintext)
	assertStillOpenToken(t, h.db, fixtureOtherResetToken)
	assertStillOpenToken(t, h.db, fixtureOtherSetupToken)

	for _, token := range []string{fixtureUnknownResetToken, fixtureSecondResetToken, fixtureSetupPlaintext} {
		if err := h.uc.Execute(t.Context(), h.input(token)); !errors.Is(err, application.ErrPasswordTokenInvalid) {
			t.Fatalf("Execute(%s) err = %v, want ErrPasswordTokenInvalid", token, err)
		}
	}
	if h.db.commits.Load() != 1 {
		t.Fatal("a used or retired token committed a second time")
	}
	h.assertPassword(t, fixtureNewPassword)
}

func TestConfirmPasswordReset_PasswordSetupToken(t *testing.T) {
	t.Parallel()

	h := newConfirmHarness(t)
	spent := fixtureSpentAt
	h.db.addToken(t, fakeUserID, domain.UserTokenPasswordSetup, fixtureSetupPlaintext, sessionNow.Add(time.Hour), nil)
	h.db.addToken(t, fakeUserID, domain.UserTokenPasswordSetup, fixtureSecondSetupToken, sessionNow.Add(time.Hour), nil)
	h.db.addToken(t, fakeUserID, domain.UserTokenPasswordReset, fixtureUnknownResetToken, sessionNow.Add(time.Hour), nil)
	h.db.addToken(t, fakeUserID, domain.UserTokenPasswordReset, fixtureSpentResetToken, sessionNow.Add(time.Hour), &spent)
	h.db.addToken(t, fakeUserID, domain.UserTokenEmailVerification, fixtureVerifyPlaintext, sessionNow.Add(time.Hour), nil)
	h.db.addToken(t, fixtureOtherUserID, domain.UserTokenPasswordReset, fixtureOtherResetToken, sessionNow.Add(time.Hour), nil)
	h.db.addToken(t, fixtureOtherUserID, domain.UserTokenPasswordSetup, fixtureOtherSetupToken, sessionNow.Add(time.Hour), nil)
	h.seedFamilies(t)

	if err := h.uc.Execute(t.Context(), h.input(fixtureSetupPlaintext)); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !slices.Equal(h.db.ops, []string{"lock", "claim", "claim", "retire", "save", "revoke"}) {
		t.Fatalf("ops = %v, want lock before claim attempts, retire, save, revoke", h.db.ops)
	}
	if !slices.Equal(h.db.lockedUsers, []uuid.UUID{fakeUserID}) {
		t.Fatalf("lockedUsers = %v, want [%s]", h.db.lockedUsers, fakeUserID)
	}
	if len(h.db.claims) != 2 || h.db.claims[0] != domain.UserTokenPasswordReset || h.db.claims[1] != domain.UserTokenPasswordSetup {
		t.Fatalf("claims = %v, want password_reset then password_setup", h.db.claims)
	}
	h.assertSpent(t, fixtureSetupPlaintext, fakePassword, fixtureNewPassword)
	assertCredentialUsed(t, h.db, fixtureSecondSetupToken, sessionNow)
	assertCredentialUsed(t, h.db, fixtureUnknownResetToken, sessionNow)
	assertCredentialUsed(t, h.db, fixtureSpentResetToken, fixtureSpentAt)
	assertStillOpenToken(t, h.db, fixtureVerifyPlaintext)
	assertStillOpenToken(t, h.db, fixtureOtherResetToken)
	assertStillOpenToken(t, h.db, fixtureOtherSetupToken)

	for _, token := range []string{fixtureSetupPlaintext, fixtureSecondSetupToken, fixtureUnknownResetToken} {
		if err := h.uc.Execute(t.Context(), h.input(token)); !errors.Is(err, application.ErrPasswordTokenInvalid) {
			t.Fatalf("Execute(%s) err = %v, want ErrPasswordTokenInvalid", token, err)
		}
	}
	if h.db.commits.Load() != 1 {
		t.Fatal("a used or retired token committed a second time")
	}
}

func TestConfirmPasswordReset_InvalidTokensShareOneError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		purpose    domain.UserTokenPurpose
		token      string
		expires    time.Time
		used       bool
		wantLocked bool
	}{
		{name: "unknown", token: fixtureUnknownResetToken},
		{name: "expired reset", purpose: domain.UserTokenPasswordReset, token: fixtureExpiredResetToken, expires: sessionNow, wantLocked: true},
		{name: "expired setup", purpose: domain.UserTokenPasswordSetup, token: fixtureExpiredSetupToken, expires: sessionNow, wantLocked: true},
		{name: "used reset", purpose: domain.UserTokenPasswordReset, token: fixtureUsedResetToken, expires: sessionNow.Add(time.Hour), used: true, wantLocked: true},
		{name: "used setup", purpose: domain.UserTokenPasswordSetup, token: fixtureUsedSetupToken, expires: sessionNow.Add(time.Hour), used: true, wantLocked: true},
		{name: "email verification", purpose: domain.UserTokenEmailVerification, token: fixtureVerifyPlaintext, expires: sessionNow.Add(time.Hour)},
	}
	ref := newConfirmHarness(t)
	refErr := ref.uc.Execute(t.Context(), ref.input(fixtureUnknownResetToken))
	if !errors.Is(refErr, application.ErrPasswordTokenInvalid) {
		t.Fatalf("reference err = %v, want ErrPasswordTokenInvalid", refErr)
	}
	want := refErr.Error()

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newConfirmHarness(t)
			if tt.purpose != "" {
				var usedAt *time.Time
				if tt.used {
					spent := fixtureSpentAt
					usedAt = &spent
				}
				h.db.addToken(t, fakeUserID, tt.purpose, tt.token, tt.expires, usedAt)
			}
			h.seedFamilies(t)
			err := h.uc.Execute(t.Context(), h.input(tt.token))
			if !errors.Is(err, application.ErrPasswordTokenInvalid) {
				t.Fatalf("err = %v, want ErrPasswordTokenInvalid", err)
			}
			if errors.Is(err, domain.ErrInvalidCredentials) || errors.Is(err, domain.ErrUserTokenNotFound) {
				t.Fatalf("err = %v also matches a distinguishing sentinel", err)
			}
			assertNoSecrets(t, err.Error(), []string{tt.token, application.HashUserToken(tt.token), fixtureNewPassword, fakePassword})
			if err.Error() != want {
				t.Fatalf("err = %q, want the same text as an unknown token %q", err, want)
			}
			if h.db.commits.Load() != 0 {
				t.Fatal("invalid token committed")
			}
			if tt.wantLocked {
				if !slices.Equal(h.db.lockedUsers, []uuid.UUID{fakeUserID}) || len(h.db.claims) == 0 {
					t.Fatalf("lockedUsers=%v claims=%v, want user lock then claim refusal", h.db.lockedUsers, h.db.claims)
				}
			} else if len(h.db.lockedUsers) != 0 || len(h.db.claims) != 0 {
				t.Fatalf("lockedUsers=%v claims=%v, want no lock and no claim for non-password or unknown token", h.db.lockedUsers, h.db.claims)
			}
			h.assertPassword(t, fakePassword)
			assertFamiliesOpen(t, h.db, fakeUserID)
			if tt.purpose != "" {
				tok, ok := h.db.tokenByPlaintext(tt.token)
				if !ok {
					t.Fatal("token row disappeared")
				}
				if tt.used {
					if tok.UsedAt == nil || !tok.UsedAt.Equal(fixtureSpentAt) {
						t.Fatalf("used_at = %v, want the original", tok.UsedAt)
					}
				} else if tok.UsedAt != nil {
					t.Fatal("refused token was consumed")
				}
			}
		})
	}
}

func TestConfirmPasswordReset_ShortPasswordDoesNotSpendTheToken(t *testing.T) {
	t.Parallel()

	h := newConfirmHarness(t)
	h.seedReset(t, fixtureUnknownResetToken)
	h.seedFamilies(t)
	err := h.uc.Execute(t.Context(), application.ConfirmPasswordResetInput{
		Token: fixtureUnknownResetToken, NewPassword: fixtureTooShortPassword,
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	assertNoSecrets(t, err.Error(), []string{fixtureTooShortPassword, fixtureUnknownResetToken, fakePassword})
	if h.db.commits.Load() != 0 || len(h.db.claims) != 0 || len(h.db.lockedUsers) != 0 {
		t.Fatalf("commits=%d claims=%v locked=%v", h.db.commits.Load(), h.db.claims, h.db.lockedUsers)
	}
	assertStillOpenToken(t, h.db, fixtureUnknownResetToken)
	h.assertPassword(t, fakePassword)
	assertFamiliesOpen(t, h.db, fakeUserID)
}

func TestConfirmPasswordReset_RollsBackTogether(t *testing.T) {
	t.Parallel()

	t.Run("save failure", func(t *testing.T) {
		t.Parallel()
		h := newConfirmHarness(t)
		h.seedReset(t, fixtureUnknownResetToken)
		h.seedFamilies(t)
		h.db.failSave = errStoreBroken
		err := h.uc.Execute(t.Context(), h.input(fixtureUnknownResetToken))
		if !errors.Is(err, errStoreBroken) || errors.Is(err, application.ErrPasswordTokenInvalid) {
			t.Fatalf("err = %v, want the save error", err)
		}
		if h.db.commits.Load() != 0 {
			t.Fatal("save failure committed")
		}
		assertStillOpenToken(t, h.db, fixtureUnknownResetToken)
		assertStillOpenToken(t, h.db, fixtureSecondResetToken)
		assertStillOpenToken(t, h.db, fixtureSetupPlaintext)
		h.assertPassword(t, fakePassword)
		assertFamiliesOpen(t, h.db, fakeUserID)
	})

	t.Run("revoke failure", func(t *testing.T) {
		t.Parallel()
		h := newConfirmHarness(t)
		h.seedReset(t, fixtureUnknownResetToken)
		h.seedFamilies(t)
		h.db.failRevoke = errStoreBroken
		if err := h.uc.Execute(t.Context(), h.input(fixtureUnknownResetToken)); !errors.Is(err, errStoreBroken) {
			t.Fatalf("err = %v, want the revoke error", err)
		}
		assertStillOpenToken(t, h.db, fixtureUnknownResetToken)
		assertStillOpenToken(t, h.db, fixtureSecondResetToken)
		assertStillOpenToken(t, h.db, fixtureSetupPlaintext)
		h.assertPassword(t, fakePassword)
		assertFamiliesOpen(t, h.db, fakeUserID)
	})

	t.Run("retire failure", func(t *testing.T) {
		t.Parallel()
		h := newConfirmHarness(t)
		h.seedReset(t, fixtureUnknownResetToken)
		h.seedFamilies(t)
		h.db.failRetire = errStoreBroken
		err := h.uc.Execute(t.Context(), h.input(fixtureUnknownResetToken))
		if !errors.Is(err, errStoreBroken) || errors.Is(err, application.ErrPasswordTokenInvalid) {
			t.Fatalf("err = %v, want the retire error", err)
		}
		if h.db.commits.Load() != 0 {
			t.Fatal("retire failure committed")
		}
		assertStillOpenToken(t, h.db, fixtureUnknownResetToken)
		assertStillOpenToken(t, h.db, fixtureSecondResetToken)
		assertStillOpenToken(t, h.db, fixtureSetupPlaintext)
		h.assertPassword(t, fakePassword)
		assertFamiliesOpen(t, h.db, fakeUserID)
	})

	t.Run("lock failure is not an invalid token", func(t *testing.T) {
		t.Parallel()
		h := newConfirmHarness(t)
		h.seedReset(t, fixtureUnknownResetToken)
		h.db.failLock = errStoreBroken
		err := h.uc.Execute(t.Context(), h.input(fixtureUnknownResetToken))
		if !errors.Is(err, errStoreBroken) || errors.Is(err, application.ErrPasswordTokenInvalid) {
			t.Fatalf("err = %v, want the lock error", err)
		}
		if h.db.commits.Load() != 0 || len(h.db.claims) != 0 {
			t.Fatalf("commits=%d claims=%v, want no commit and no claim after lock error", h.db.commits.Load(), h.db.claims)
		}
		assertStillOpenToken(t, h.db, fixtureUnknownResetToken)
	})

	t.Run("claim failure is not an invalid token", func(t *testing.T) {
		t.Parallel()
		h := newConfirmHarness(t)
		h.seedReset(t, fixtureUnknownResetToken)
		h.db.failClaim = errStoreBroken
		err := h.uc.Execute(t.Context(), h.input(fixtureUnknownResetToken))
		if !errors.Is(err, errStoreBroken) || errors.Is(err, application.ErrPasswordTokenInvalid) {
			t.Fatalf("err = %v, want the claim error", err)
		}
		assertStillOpenToken(t, h.db, fixtureUnknownResetToken)
	})
}

func TestNewConfirmPasswordResetUseCase_RejectsNilCollaborators(t *testing.T) {
	t.Parallel()

	db := newCredentialDB()
	deps := application.ConfirmPasswordResetDeps{Transactor: db, Hasher: &phcHasher{}, Clock: fixedClock{t: sessionNow}}
	if _, err := application.NewConfirmPasswordResetUseCase(deps); err != nil {
		t.Fatalf("valid deps: %v", err)
	}
	deps.Transactor = nil
	if _, err := application.NewConfirmPasswordResetUseCase(deps); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
}

type confirmHarness struct {
	db     *credentialDB
	uc     *application.ConfirmPasswordResetUseCase
	hasher *phcHasher
}

func newConfirmHarness(t *testing.T) *confirmHarness {
	t.Helper()
	db := newCredentialDB()
	db.addUser(withPassword(t, mustVerifiedUser(t, fakeUserID, fixtureLoginEmail), fakePassword))
	db.addUser(withPassword(t, mustVerifiedUser(t, fixtureOtherUserID, fixtureUnknownEmail), fakePassword))
	hasher := &phcHasher{}
	uc, err := application.NewConfirmPasswordResetUseCase(application.ConfirmPasswordResetDeps{
		Transactor: db, Hasher: hasher, Clock: fixedClock{t: sessionNow},
	})
	if err != nil {
		t.Fatalf("NewConfirmPasswordResetUseCase: %v", err)
	}
	return &confirmHarness{db: db, uc: uc, hasher: hasher}
}

func (h *confirmHarness) seedReset(t *testing.T, plaintext string) {
	t.Helper()
	h.db.addToken(t, fakeUserID, domain.UserTokenPasswordReset, plaintext, sessionNow.Add(time.Hour), nil)
	h.db.addToken(t, fakeUserID, domain.UserTokenPasswordReset, fixtureSecondResetToken, sessionNow.Add(time.Hour), nil)
	h.db.addToken(t, fakeUserID, domain.UserTokenPasswordSetup, fixtureSetupPlaintext, sessionNow.Add(time.Hour), nil)
}

func (h *confirmHarness) seedFamilies(t *testing.T) {
	t.Helper()
	h.db.addRefresh(t, fakeUserID, fixtureFamilyOne)
	h.db.addRefresh(t, fakeUserID, fixtureFamilyTwo)
	h.db.addRefresh(t, fixtureOtherUserID, fixtureOtherFamily)
}

func (h *confirmHarness) input(token string) application.ConfirmPasswordResetInput {
	return application.ConfirmPasswordResetInput{Token: token, NewPassword: fixtureNewPassword}
}

func (h *confirmHarness) assertSpent(t *testing.T, plaintext, previous, next string) {
	t.Helper()
	if h.db.commits.Load() != 1 {
		t.Fatalf("commits = %d, want 1", h.db.commits.Load())
	}
	tok, ok := h.db.tokenByPlaintext(plaintext)
	if !ok || tok.UsedAt == nil || !tok.UsedAt.Equal(sessionNow) || tok.TokenHash == plaintext {
		t.Fatalf("spent token = %+v", tok)
	}
	if tok.TokenHash != application.HashUserToken(plaintext) {
		t.Fatalf("hash = %s", tok.TokenHash)
	}
	h.assertPassword(t, next)
	if strings.Contains(h.db.mustUser(t, fakeUserID).PasswordHash, previous) {
		t.Fatal("stored hash contains the previous password")
	}
	assertFamiliesRevoked(t, h.db, fakeUserID, sessionNow)
	assertFamiliesOpen(t, h.db, fixtureOtherUserID)
}

func (h *confirmHarness) assertPassword(t *testing.T, password string) {
	t.Helper()
	u := h.db.mustUser(t, fakeUserID)
	if u.PasswordHash != phcDigest(password) || u.PasswordChangedAt == nil || !u.PasswordChangedAt.Equal(sessionNow) {
		t.Fatalf("user password = %+v, want the hash of the expected password at %s", u.PasswordHash, sessionNow)
	}
	if strings.Contains(u.PasswordHash, password) {
		t.Fatal("stored hash contains the plaintext password")
	}
}

func assertStillOpenToken(t *testing.T, db *credentialDB, plaintext string) {
	t.Helper()
	tok, ok := db.tokenByPlaintext(plaintext)
	if !ok || tok.UsedAt != nil {
		t.Fatalf("token %s = %+v, want it unused", plaintext, tok)
	}
}

func assertFamiliesRevoked(t *testing.T, db *credentialDB, userID uuid.UUID, at time.Time) {
	t.Helper()
	rows := db.refreshOf(userID)
	if len(rows) == 0 {
		t.Fatal("no refresh tokens")
	}
	for _, row := range rows {
		if row.RevokedAt == nil || !row.RevokedAt.Equal(at) {
			t.Fatalf("token %s revoked at %v, want %s", row.ID, row.RevokedAt, at)
		}
	}
}

func assertFamiliesOpen(t *testing.T, db *credentialDB, userID uuid.UUID) {
	t.Helper()
	rows := db.refreshOf(userID)
	if len(rows) == 0 {
		t.Fatal("no refresh tokens")
	}
	for _, row := range rows {
		if row.RevokedAt != nil {
			t.Fatalf("token %s was revoked", row.ID)
		}
	}
}

func (db *credentialDB) mustUser(t *testing.T, id uuid.UUID) domain.User {
	t.Helper()
	u, ok := db.user(id)
	if !ok {
		t.Fatal("user missing")
	}
	return u
}
