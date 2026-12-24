package application_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// parallelBootstraps is N of the bootstrap race.
const parallelBootstraps = 16

func newBootstrapAdmin(t *testing.T, db *bootstrapDB, tokens application.OpaqueTokenGen) *application.BootstrapAdminUseCase {
	t.Helper()
	uc, err := application.NewBootstrapAdminUseCase(application.BootstrapAdminDeps{
		Tx:     db,
		Tokens: tokens,
		IDs:    &seqIDs{},
		Clock:  fixedClock{t: sessionNow},
	})
	if err != nil {
		t.Fatalf("NewBootstrapAdminUseCase: %v", err)
	}
	return uc
}

func setupTokens() application.OpaqueTokenGen {
	return staticResetTokens{token: fixtureSetupPlaintext}
}

func TestBootstrapAdmin_CreatesAnActiveVerifiedAdminWithAHashedSetupToken(t *testing.T) {
	t.Parallel()
	db := newBootstrapDB()

	out, err := newBootstrapAdmin(t, db, setupTokens()).Execute(t.Context(), application.BootstrapAdminInput{Email: fixtureStaffEmail})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out.SetupToken != fixtureSetupPlaintext || !out.ExpiresAt.Equal(sessionNow.Add(time.Hour)) {
		t.Fatalf("output token or expiry wrong: expires_at=%s", out.ExpiresAt)
	}

	users, staff, tokens := db.rows()
	if len(users) != 1 || len(staff) != 1 || len(tokens) != 1 {
		t.Fatalf("rows = %d users, %d staff, %d tokens; want one of each", len(users), len(staff), len(tokens))
	}
	user := users[0]
	if user.ID != out.UserID || user.Email != fixtureStaffEmail || user.Status != domain.UserActive {
		t.Fatalf("user = %+v", user)
	}
	if user.PasswordHash != "" || user.PasswordChangedAt != nil {
		t.Fatal("bootstrap admin must start without a password")
	}
	if user.EmailVerifiedAt == nil || !user.EmailVerifiedAt.Equal(sessionNow) {
		t.Fatal("bootstrap admin email must be verified at creation")
	}
	if staff[0].UserID != user.ID || staff[0].Role != domain.PlatformAdmin {
		t.Fatalf("staff = %+v, want platform_admin of the new user", staff[0])
	}

	token := tokens[0]
	if token.UserID != user.ID || token.Purpose != domain.UserTokenPasswordSetup || token.UsedAt != nil {
		t.Fatalf("token = user %s purpose %s used %v", token.UserID, token.Purpose, token.UsedAt)
	}
	if token.TokenHash == fixtureSetupPlaintext || token.TokenHash != application.HashUserToken(fixtureSetupPlaintext) {
		t.Fatal("stored value must be the hash of the token, not the plaintext")
	}
	if got := token.ExpiresAt.Sub(token.CreatedAt); got != time.Hour || application.PasswordSetupTTL != time.Hour {
		t.Fatalf("token lifetime = %s, want 1h", got)
	}
}

func TestBootstrapAdmin_SecondRunFailsWithoutATokenOrAUser(t *testing.T) {
	t.Parallel()
	db := newBootstrapDB()
	uc := newBootstrapAdmin(t, db, &seqOpaqueTokens{})

	first, err := uc.Execute(t.Context(), application.BootstrapAdminInput{Email: fixtureStaffEmail})
	if err != nil {
		t.Fatalf("first bootstrap: %v", err)
	}
	second, err := uc.Execute(t.Context(), application.BootstrapAdminInput{Email: fixtureLoginEmail})
	if !errors.Is(err, application.ErrPlatformAdminExists) {
		t.Fatalf("second bootstrap err = %v, want ErrPlatformAdminExists", err)
	}
	if second != (application.BootstrapAdminOutput{}) {
		t.Fatal("a refused bootstrap must return no token")
	}
	users, staff, tokens := db.rows()
	if len(users) != 1 || len(staff) != 1 || len(tokens) != 1 || users[0].ID != first.UserID {
		t.Fatalf("rows = %d users, %d staff, %d tokens; want only the first admin", len(users), len(staff), len(tokens))
	}
	if strings.Contains(err.Error(), fixtureLoginEmail) || strings.Contains(err.Error(), fixtureStaffEmail) {
		t.Fatal("refusal echoes an email")
	}
}

func TestBootstrapAdmin_OnlyAPlatformAdminBlocks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		role    domain.PlatformRole
		wantErr error
	}{
		{name: "existing platform_admin", role: domain.PlatformAdmin, wantErr: application.ErrPlatformAdminExists},
		{name: "existing platform_support", role: domain.PlatformSupport, wantErr: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := newBootstrapDB()
			db.seedStaff(domain.PlatformStaff{UserID: fakeStaffID, Role: tc.role, CreatedAt: sessionNow})

			_, err := newBootstrapAdmin(t, db, setupTokens()).Execute(t.Context(), application.BootstrapAdminInput{Email: fixtureLoginEmail})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestBootstrapAdmin_ConcurrentRunsCreateExactlyOneAdmin(t *testing.T) {
	t.Parallel()
	db := newBootstrapDB()
	uc := newBootstrapAdmin(t, db, &seqOpaqueTokens{})

	var wg sync.WaitGroup
	errs := make([]error, parallelBootstraps)
	for i := range parallelBootstraps {
		wg.Go(func() {
			email := fmt.Sprintf("%d-%s", i, fixtureStaffEmail)
			_, errs[i] = uc.Execute(t.Context(), application.BootstrapAdminInput{Email: email})
		})
	}
	wg.Wait()

	winners := 0
	for _, err := range errs {
		switch {
		case err == nil:
			winners++
		case !errors.Is(err, application.ErrPlatformAdminExists):
			t.Fatalf("loser err = %v, want ErrPlatformAdminExists", err)
		}
	}
	users, staff, tokens := db.rows()
	if winners != 1 || len(users) != 1 || len(staff) != 1 || len(tokens) != 1 {
		t.Fatalf("winners = %d, rows = %d users, %d staff, %d tokens; want exactly one", winners, len(users), len(staff), len(tokens))
	}
}

func TestBootstrapAdmin_AFailedWriteRollsEverythingBack(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		fail func(db *bootstrapDB)
	}{
		{name: "lock", fail: func(db *bootstrapDB) { db.failLock = errStoreBroken }},
		{name: "staff", fail: func(db *bootstrapDB) { db.failStaff = errStoreBroken }},
		{name: "token", fail: func(db *bootstrapDB) { db.failTokens = errStoreBroken }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := newBootstrapDB()
			tc.fail(db)

			out, err := newBootstrapAdmin(t, db, setupTokens()).Execute(t.Context(), application.BootstrapAdminInput{Email: fixtureStaffEmail})
			if !errors.Is(err, errStoreBroken) || out.SetupToken != "" {
				t.Fatalf("err = %v, token returned = %t; want the store error and no token", err, out.SetupToken != "")
			}
			users, staff, tokens := db.rows()
			if len(users)+len(staff)+len(tokens) != 0 {
				t.Fatalf("rows = %d users, %d staff, %d tokens; want none", len(users), len(staff), len(tokens))
			}
		})
	}
}

func TestBootstrapAdmin_ATakenEmailWritesNothing(t *testing.T) {
	t.Parallel()
	db := newBootstrapDB()
	db.seedUser(mustUser(t, fixtureStaffEmail))

	out, err := newBootstrapAdmin(t, db, setupTokens()).Execute(t.Context(), application.BootstrapAdminInput{Email: fixtureStaffEmail})
	if !errors.Is(err, domain.ErrUserEmailExists) || out.SetupToken != "" {
		t.Fatalf("err = %v; want ErrUserEmailExists and no token", err)
	}
	users, staff, tokens := db.rows()
	if len(users) != 1 || len(staff) != 0 || len(tokens) != 0 {
		t.Fatalf("rows = %d users, %d staff, %d tokens; want only the seeded user", len(users), len(staff), len(tokens))
	}
}

func TestBootstrapAdmin_RejectsBadInputBeforeTheTransaction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		email   string
		tokens  application.OpaqueTokenGen
		wantErr error
	}{
		{name: "malformed email", email: fixtureNotAnEmail, tokens: setupTokens(), wantErr: domain.ErrValidation},
		{name: "token source fails", email: fixtureStaffEmail, tokens: staticResetTokens{err: errStoreBroken}, wantErr: errStoreBroken},
		{name: "empty token", email: fixtureStaffEmail, tokens: staticResetTokens{}, wantErr: domain.ErrValidation},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := newBootstrapDB()

			_, err := newBootstrapAdmin(t, db, tc.tokens).Execute(t.Context(), application.BootstrapAdminInput{Email: tc.email})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if db.txCount() != 0 {
				t.Fatal("bad input must not open a transaction")
			}
			if strings.Contains(err.Error(), tc.email) {
				t.Fatal("error echoes the email")
			}
		})
	}
}

func TestBootstrapAdminOutput_FormattingAndLoggingLeaveTheTokenOut(t *testing.T) {
	t.Parallel()
	out := application.BootstrapAdminOutput{
		UserID:     fakeStaffID,
		SetupToken: fixtureSetupPlaintext,
		ExpiresAt:  sessionNow.Add(time.Hour),
	}
	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("bootstrap", slog.Any("admin", out), slog.Any("admin_ptr", &out))

	for name, text := range map[string]string{
		"value %v":    fmt.Sprintf("%v", out),
		"value %+v":   fmt.Sprintf("%+v", out),
		"value %#v":   fmt.Sprintf("%#v", out),
		"pointer %v":  fmt.Sprintf("%v", &out),
		"pointer %+v": fmt.Sprintf("%+v", &out),
		"pointer %#v": fmt.Sprintf("%#v", &out),
		"log":         logs.String(),
	} {
		if strings.Contains(text, fixtureSetupPlaintext) {
			t.Fatalf("%s prints the setup token", name)
		}
		if !strings.Contains(text, fakeStaffID.String()) {
			t.Fatalf("%s lost the user id: %s", name, text)
		}
	}
}

func TestNewBootstrapAdminUseCase_RequiresEveryDependency(t *testing.T) {
	t.Parallel()
	full := application.BootstrapAdminDeps{
		Tx:     newBootstrapDB(),
		Tokens: setupTokens(),
		IDs:    &seqIDs{},
		Clock:  fixedClock{t: sessionNow},
	}
	cases := map[string]func(d *application.BootstrapAdminDeps){
		"tx":     func(d *application.BootstrapAdminDeps) { d.Tx = nil },
		"tokens": func(d *application.BootstrapAdminDeps) { d.Tokens = nil },
		"ids":    func(d *application.BootstrapAdminDeps) { d.IDs = nil },
		"clock":  func(d *application.BootstrapAdminDeps) { d.Clock = nil },
	}
	for name, drop := range cases {
		deps := full
		drop(&deps)
		if _, err := application.NewBootstrapAdminUseCase(deps); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("without %s: err = %v, want ErrValidation", name, err)
		}
	}
}
