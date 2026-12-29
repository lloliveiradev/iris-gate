package application_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
)

// Fake token hashes of the resend tests.
const (
	fixturePriorVerifyHash = "fixture-prior-email-verification-hash"
	fixtureOtherVerifyHash = "fixture-other-user-verification-hash"
)

// resendHarness runs the resend use case on the store, mailer and log of the
// password-reset harness.
type resendHarness struct {
	*resetHarness
	uc *application.ResendVerificationUseCase
}

func newResendHarness(t *testing.T) *resendHarness {
	t.Helper()
	h := &resendHarness{resetHarness: newResetHarness(t)}
	// The reset use case of the harness has already hashed its own dummy.
	h.hasher.hashes.Store(0)
	h.uc = h.resendUseCase(t, h.gate)
	return h
}

func (h *resendHarness) resendUseCase(t *testing.T, mail application.Mailer) *application.ResendVerificationUseCase {
	t.Helper()
	uc, err := application.NewResendVerificationUseCase(application.ResendVerificationDeps{
		Users: h.db, Tx: h.db, Hasher: h.hasher, Mail: mail, Tokens: h.tokens, IDs: &seqIDs{},
		Clock: fixedClock{t: sessionNow}, Render: mailer.VerificationMessage,
		VerifyURLBase: fixtureVerifyURLBase, Logger: slog.New(slog.NewTextHandler(h.logs, nil)),
	})
	if err != nil {
		t.Fatalf("NewResendVerificationUseCase: %v", err)
	}
	return uc
}

func (h *resendHarness) seedTokens(t *testing.T) {
	t.Helper()
	live := sessionNow.Add(time.Hour)
	h.db.addToken(t, fakeUserID, domain.UserTokenEmailVerification, fixturePriorVerifyHash, live, nil)
	h.db.addToken(t, fakeUserID, domain.UserTokenPasswordReset, fixturePriorResetHash, live, nil)
	h.db.addToken(t, fakeUserID, domain.UserTokenPasswordSetup, fixtureSetupHash, live, nil)
	h.db.addToken(t, fixtureOtherUserID, domain.UserTokenEmailVerification, fixtureOtherVerifyHash, live, nil)
}

func mustUnverifiedUser(t *testing.T) domain.User {
	t.Helper()
	u, err := domain.NewUser(fakeUserID, fixtureLoginEmail, sessionNow)
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	return withPassword(t, u, fakePassword)
}

func TestResendVerification_EnumerationSafe(t *testing.T) {
	t.Parallel()

	withStatus := func(status domain.UserStatus) func(*testing.T) domain.User {
		return func(t *testing.T) domain.User {
			t.Helper()
			u := mustUnverifiedUser(t)
			u.Status = status
			return u
		}
	}
	cases := map[string]func(*testing.T) domain.User{
		"unknown email": nil,
		"already verified": func(t *testing.T) domain.User {
			t.Helper()
			return mustVerifiedUser(t, fakeUserID, fixtureLoginEmail)
		},
		"disabled and unverified": withStatus(domain.UserDisabled),
		"unknown status":          withStatus(fixtureUnknownUserStatus),
	}
	for name, account := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newResendHarness(t)
			if account != nil {
				h.db.addUser(account(t))
				h.seedTokens(t)
			}
			before := len(h.db.tokens)

			if err := h.uc.Execute(t.Context(), application.ResendVerificationInput{Email: fixtureLoginEmail}); err != nil {
				t.Fatalf("Execute: %v, want the success of an account that gets a link", err)
			}
			assertOneDummyVerification(t, h)
			if len(h.db.tokens) != before || h.db.commits.Load() != 0 || len(h.mail.Messages()) != 0 || h.logs.Len() != 0 {
				t.Fatalf("refusal wrote state: tokens=%d commits=%d mail=%d log=%q",
					len(h.db.tokens), h.db.commits.Load(), len(h.mail.Messages()), h.logs.String())
			}
			if account != nil {
				assertStillUnused(t, h.db, fixturePriorVerifyHash)
			}
		})
	}
}

func TestResendVerification_IssuesTokenAndRetiresPriorOnes(t *testing.T) {
	t.Parallel()

	h := newResendHarness(t)
	h.db.addUser(mustUnverifiedUser(t))
	h.seedTokens(t)

	if err := h.uc.Execute(t.Context(), application.ResendVerificationInput{Email: "  " + strings.ToUpper(fixtureLoginEmail) + " "}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	assertOneDummyVerification(t, h)
	first := fixtureResetTokenPrefix + "1"
	assertIssuedVerification(t, h, first)
	assertRetired(t, h.db, fixturePriorVerifyHash, &sessionNow)

	if err := h.uc.Execute(t.Context(), application.ResendVerificationInput{Email: fixtureLoginEmail}); err != nil {
		t.Fatalf("second Execute: %v", err)
	}
	assertIssuedVerification(t, h, fixtureResetTokenPrefix+"2")
	assertRetired(t, h.db, application.HashUserToken(first), &sessionNow)

	for _, untouched := range []string{fixturePriorResetHash, fixtureSetupHash, fixtureOtherVerifyHash} {
		assertStillUnused(t, h.db, untouched)
	}
	if h.gate.early.Load() || h.logs.Len() != 0 {
		t.Fatalf("mail before commit = %v, log = %q", h.gate.early.Load(), h.logs.String())
	}
}

func TestResendVerification_MailFailureStillSucceeds(t *testing.T) {
	t.Parallel()

	h := newResendHarness(t)
	h.db.addUser(mustUnverifiedUser(t))
	h.mail.FailWith(errStoreBroken)
	if err := h.uc.Execute(t.Context(), application.ResendVerificationInput{Email: fixtureLoginEmail}); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	plaintext := fixtureResetTokenPrefix + "1"
	tokenHash := application.HashUserToken(plaintext)
	if _, ok := h.db.byHash(tokenHash); !ok {
		t.Fatal("token was not kept after the mail failure")
	}
	logged := awaitLog(t, h.resetHarness, "stage="+fixtureMailStageSend)
	assertNoSecrets(t, logged, []string{fixtureLoginEmail, plaintext, tokenHash})
	if !strings.Contains(logged, application.MaskEmail(fixtureLoginEmail)) {
		t.Fatalf("log %q, want the masked recipient", logged)
	}
}

// The response time must not show that a mail is being sent, and the end of
// the request must not cancel it.
func TestResendVerification_DoesNotWaitForTheMailer(t *testing.T) {
	t.Parallel()

	h := newResendHarness(t)
	h.db.addUser(mustUnverifiedUser(t))
	release := make(chan struct{})
	uc := h.resendUseCase(t, &holdingMailer{release: release, inner: h.mail})

	done := make(chan error, 1)
	go func() { done <- uc.Execute(t.Context(), application.ResendVerificationInput{Email: fixtureLoginEmail}) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Execute: %v", err)
		}
	case <-time.After(fixtureAsyncWait):
		t.Error("Execute waited for the mailer")
	}
	close(release)
	awaitResetMail(t, h.resetHarness, fixtureResetTokenPrefix+"1")
}

func TestResendVerification_StoreFailuresKeepThePriorTokenAndSendNothing(t *testing.T) {
	t.Parallel()

	for name, fail := range map[string]func(*resetDB){
		"lookup": func(db *resetDB) { db.failGet = errStoreBroken },
		"retire": func(db *resetDB) { db.failRetire = errStoreBroken },
		"reload": func(db *resetDB) { db.failReload = errStoreBroken },
		"create": func(db *resetDB) { db.failCreate = errStoreBroken },
		"commit": func(db *resetDB) { db.failCommit = errStoreBroken },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newResendHarness(t)
			h.db.addUser(mustUnverifiedUser(t))
			h.seedTokens(t)
			fail(h.db)
			if err := h.uc.Execute(t.Context(), application.ResendVerificationInput{Email: fixtureLoginEmail}); !errors.Is(err, errStoreBroken) {
				t.Fatalf("err = %v, want the store error", err)
			}
			if h.db.commits.Load() != 0 || len(h.mail.Messages()) != 0 {
				t.Fatalf("commits=%d mail=%d, want none", h.db.commits.Load(), len(h.mail.Messages()))
			}
			assertStillUnused(t, h.db, fixturePriorVerifyHash)
		})
	}
}

func TestResendVerification_RejectsAMalformedAddress(t *testing.T) {
	t.Parallel()

	h := newResendHarness(t)
	err := h.uc.Execute(t.Context(), application.ResendVerificationInput{Email: fixtureNotAnEmail})
	if !errors.Is(err, domain.ErrValidation) || strings.Contains(err.Error(), fixtureNotAnEmail) {
		t.Fatalf("err = %v, want ErrValidation without the address", err)
	}
}

// Inside InEmailVerificationTx, RetireUnusedEmailVerifications runs before
// GetByIDForShare and Create, preserving credential_tx's lock order
// (advisory lock -> user_tokens -> users).
func TestResendVerification_LockOrderInsideTx(t *testing.T) {
	t.Parallel()

	h := newResendHarness(t)
	h.db.addUser(mustUnverifiedUser(t))
	h.seedTokens(t)

	if err := h.uc.Execute(t.Context(), application.ResendVerificationInput{Email: fixtureLoginEmail}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	awaitResetMail(t, h.resetHarness, fixtureResetTokenPrefix+"1")

	want := []string{"retire", "get_user_for_share", "create"}
	if !reflect.DeepEqual(h.db.ops, want) {
		t.Fatalf("tx ops = %v, want %v", h.db.ops, want)
	}
}

// If verification or account disablement commits after GetByEmail (during
// Argon2id or while RetireUnusedEmailVerifications waited), the locked re-read
// inside InEmailVerificationTx rolls the transaction back, preserves prior
// state, sends no mail, and still returns nil (HTTP 202).
func TestResendVerification_TOCTOURollsBackWhenUserChangesBeforeLockedRead(t *testing.T) {
	t.Parallel()

	verifyUser := func(users map[uuid.UUID]domain.User) {
		u := users[fakeUserID]
		verifiedAt := sessionNow
		u.EmailVerifiedAt = &verifiedAt
		users[fakeUserID] = u
	}
	disableUser := func(users map[uuid.UUID]domain.User) {
		u := users[fakeUserID]
		u.Status = domain.UserDisabled
		users[fakeUserID] = u
	}
	deleteUser := func(users map[uuid.UUID]domain.User) {
		delete(users, fakeUserID)
	}

	cases := map[string]struct {
		beforeTx    func(map[uuid.UUID]domain.User)
		afterRetire func(map[uuid.UUID]domain.User)
	}{
		"verified before tx":     {beforeTx: verifyUser},
		"disabled before tx":     {beforeTx: disableUser},
		"deleted before tx":      {beforeTx: deleteUser},
		"verified during retire": {afterRetire: verifyUser},
		"disabled during retire": {afterRetire: disableUser},
		"deleted during retire":  {afterRetire: deleteUser},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newResendHarness(t)
			h.db.addUser(mustUnverifiedUser(t))
			h.seedTokens(t)
			before := len(h.db.tokens)
			h.db.onBeforeTx = tc.beforeTx
			h.db.onAfterRetire = tc.afterRetire

			if err := h.uc.Execute(t.Context(), application.ResendVerificationInput{Email: fixtureLoginEmail}); err != nil {
				t.Fatalf("Execute: %v, want nil (202)", err)
			}
			assertOneDummyVerification(t, h)
			if len(h.db.tokens) != before || h.db.commits.Load() != 0 || len(h.mail.Messages()) != 0 || h.logs.Len() != 0 {
				t.Fatalf("stale user wrote state: tokens=%d (want %d) commits=%d mail=%d log=%q",
					len(h.db.tokens), before, h.db.commits.Load(), len(h.mail.Messages()), h.logs.String())
			}
			assertStillUnused(t, h.db, fixturePriorVerifyHash)
		})
	}
}

type nilIDs struct{}

func (nilIDs) NewUUID() uuid.UUID { return uuid.Nil }

// Internal failures inside issue() (zero clock, broken token source, nil UUID)
// must never wrap domain.ErrValidation: the caller's email was valid, so the
// HTTP handler must answer 500 internal rather than 400 validation_error.
func TestResendVerification_InternalIssueFailuresAreNotValidationErrors(t *testing.T) {
	t.Parallel()

	const badControlToken = "fixture-bad\ntoken-0001"
	cases := map[string]func(*application.ResendVerificationDeps){
		"zero clock": func(d *application.ResendVerificationDeps) {
			d.Clock = fixedClock{}
		},
		"empty generated token": func(d *application.ResendVerificationDeps) {
			d.Tokens = staticResetTokens{token: ""}
		},
		"control char in generated token": func(d *application.ResendVerificationDeps) {
			d.Tokens = staticResetTokens{token: badControlToken}
		},
		"token generator error": func(d *application.ResendVerificationDeps) {
			d.Tokens = staticResetTokens{err: errStoreBroken}
		},
		"token generator validation error": func(d *application.ResendVerificationDeps) {
			d.Tokens = staticResetTokens{err: fmt.Errorf("%w: bad entropy", domain.ErrValidation)}
		},
		"nil uuid generator": func(d *application.ResendVerificationDeps) {
			d.IDs = nilIDs{}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newResendHarness(t)
			h.db.addUser(mustUnverifiedUser(t))
			h.seedTokens(t)
			before := len(h.db.tokens)

			deps := application.ResendVerificationDeps{
				Users: h.db, Tx: h.db, Hasher: h.hasher, Mail: h.gate,
				Tokens: h.tokens, IDs: &seqIDs{}, Clock: fixedClock{t: sessionNow},
				Render: mailer.VerificationMessage, VerifyURLBase: fixtureVerifyURLBase,
				Logger: slog.New(slog.NewTextHandler(h.logs, nil)),
			}
			mutate(&deps)
			uc, err := application.NewResendVerificationUseCase(deps)
			if err != nil {
				t.Fatalf("NewResendVerificationUseCase: %v", err)
			}

			err = uc.Execute(t.Context(), application.ResendVerificationInput{Email: fixtureLoginEmail})
			if err == nil {
				t.Fatal("Execute = nil, want an internal error")
			}
			if errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, must not wrap domain.ErrValidation", err)
			}
			if strings.Contains(err.Error(), badControlToken) {
				t.Fatalf("err leaked generated token: %v", err)
			}
			if len(h.db.tokens) != before || h.db.commits.Load() != 0 || len(h.mail.Messages()) != 0 {
				t.Fatalf("internal failure wrote state: tokens=%d commits=%d mail=%d",
					len(h.db.tokens), h.db.commits.Load(), len(h.mail.Messages()))
			}
			assertStillUnused(t, h.db, fixturePriorVerifyHash)
		})
	}
}

// commitCountGate records if mail is sent before any transaction has committed.
// Unlike commitGate, it permits another resend's transaction to be open while
// an already-committed resend sends its mail asynchronously.
type commitCountGate struct {
	db    *resetDB
	inner application.Mailer
	early atomic.Bool
}

func (m *commitCountGate) Send(ctx context.Context, msg application.Message) error {
	if m.db.commits.Load() == 0 {
		m.early.Store(true)
		return errors.New("mail before any commit")
	}
	return m.inner.Send(ctx, msg)
}

// Concurrent resends for the same active unverified user all succeed and leave
// exactly one unused email_verification token while leaving other purposes and
// other users untouched.
func TestResendVerification_ConcurrentResendsLeaveOneUnusedToken(t *testing.T) {
	t.Parallel()

	const parallelResends = 8
	h := newResendHarness(t)
	h.db.addUser(mustUnverifiedUser(t))
	h.seedTokens(t)
	gate := &commitCountGate{db: h.db, inner: h.mail}

	uc, err := application.NewResendVerificationUseCase(application.ResendVerificationDeps{
		Users: h.db, Tx: h.db, Hasher: h.hasher, Mail: gate,
		Tokens: h.tokens, IDs: application.UUIDGen{}, Clock: fixedClock{t: sessionNow},
		Render: mailer.VerificationMessage, VerifyURLBase: fixtureVerifyURLBase,
		Logger: slog.New(slog.NewTextHandler(h.logs, nil)),
	})
	if err != nil {
		t.Fatalf("NewResendVerificationUseCase: %v", err)
	}

	errs := make([]error, parallelResends)
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(parallelResends)
	for i := range parallelResends {
		done.Go(func() {
			ready.Done()
			<-start
			errs[i] = uc.Execute(t.Context(), application.ResendVerificationInput{Email: fixtureLoginEmail})
		})
	}
	ready.Wait()
	close(start)
	done.Wait()

	for i, execErr := range errs {
		if execErr != nil {
			t.Fatalf("resend %d: %v", i, execErr)
		}
	}
	tokens := h.db.tokensOf(fakeUserID, domain.UserTokenEmailVerification)
	if len(tokens) != 1+parallelResends {
		t.Fatalf("email_verification tokens = %d, want %d", len(tokens), 1+parallelResends)
	}
	var unused int
	for _, tok := range tokens {
		if tok.UsedAt == nil {
			unused++
		}
	}
	if unused != 1 {
		t.Fatalf("unused email_verification tokens = %d, want exactly 1", unused)
	}
	assertRetired(t, h.db, fixturePriorVerifyHash, &sessionNow)
	for _, untouched := range []string{fixturePriorResetHash, fixtureSetupHash, fixtureOtherVerifyHash} {
		assertStillUnused(t, h.db, untouched)
	}
	if gate.early.Load() {
		t.Fatal("mail was sent before any commit")
	}
}

func TestNewResendVerificationUseCase_RejectsNilCollaboratorsAndBadBase(t *testing.T) {
	t.Parallel()

	for name, mutate := range map[string]func(*application.ResendVerificationDeps){
		"users":        func(d *application.ResendVerificationDeps) { d.Users = nil },
		"transactor":   func(d *application.ResendVerificationDeps) { d.Tx = nil },
		"hasher":       func(d *application.ResendVerificationDeps) { d.Hasher = nil },
		"mailer":       func(d *application.ResendVerificationDeps) { d.Mail = nil },
		"token source": func(d *application.ResendVerificationDeps) { d.Tokens = nil },
		"ids":          func(d *application.ResendVerificationDeps) { d.IDs = nil },
		"clock":        func(d *application.ResendVerificationDeps) { d.Clock = nil },
		"renderer":     func(d *application.ResendVerificationDeps) { d.Render = nil },
		"logger":       func(d *application.ResendVerificationDeps) { d.Logger = nil },
		"empty base":   func(d *application.ResendVerificationDeps) { d.VerifyURLBase = "" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := newResetDB()
			deps := application.ResendVerificationDeps{
				Users: db, Tx: db, Hasher: &phcHasher{}, Mail: application.NewFakeMailer(),
				Tokens: &resetTokens{}, IDs: &seqIDs{}, Clock: fixedClock{t: sessionNow},
				Render: mailer.VerificationMessage, VerifyURLBase: fixtureVerifyURLBase,
				Logger: slog.New(slog.DiscardHandler),
			}
			mutate(&deps)
			if _, err := application.NewResendVerificationUseCase(deps); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

// assertOneDummyVerification checks the password work of one Execute: a single
// verification, against the hash prepared at construction and never the
// user's own.
func assertOneDummyVerification(t *testing.T, h *resendHarness) {
	t.Helper()
	if h.hasher.hashes.Load() != 1 || h.hasher.verifies.Load() != 1 || len(h.hasher.seenHashes) != 1 {
		t.Fatalf("hash work hashes=%d verifies=%d seen=%d, want one dummy verification",
			h.hasher.hashes.Load(), h.hasher.verifies.Load(), len(h.hasher.seenHashes))
	}
	if h.hasher.seenHashes[0] != refusedHarnessDummy(t) || h.hasher.seenHashes[0] == phcDigest(fakePassword) {
		t.Fatal("the verification did not use the timing-parity hash")
	}
}

func assertIssuedVerification(t *testing.T, h *resendHarness, plaintext string) {
	t.Helper()
	stored, ok := h.db.byHash(application.HashUserToken(plaintext))
	if !ok {
		t.Fatal("issued token was not stored under its hash")
	}
	if stored.Purpose != domain.UserTokenEmailVerification || stored.UsedAt != nil || stored.UserID != fakeUserID ||
		!stored.ExpiresAt.Equal(sessionNow.Add(domain.EmailVerificationTTL)) {
		t.Fatalf("stored token = %+v", stored)
	}
	msg := awaitResetMail(t, h.resetHarness, plaintext)
	if msg.To != fixtureLoginEmail || !strings.Contains(msg.Text, fixtureVerifyURLBase+"/"+plaintext) {
		t.Fatalf("mail = %+v, want the link sent to the stored address", msg)
	}
}
