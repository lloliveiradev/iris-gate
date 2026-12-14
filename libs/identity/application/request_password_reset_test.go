package application_test

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
)

func TestRequestPasswordReset_EnumerationSafe(t *testing.T) {
	t.Parallel()

	if application.PasswordResetTTL != time.Hour {
		t.Fatalf("PasswordResetTTL = %s, want 1h", application.PasswordResetTTL)
	}

	type arranged struct {
		email string
		setup func(t *testing.T, db *resetDB)
	}
	cases := []struct {
		name string
		in   arranged
	}{
		{name: "unknown email", in: arranged{email: fixtureUnknownEmail}},
		{
			name: "disabled user",
			in: arranged{
				email: fixtureLoginEmail,
				setup: func(t *testing.T, db *resetDB) {
					u := mustVerifiedUser(t, fakeUserID, fixtureLoginEmail)
					u.Status = domain.UserDisabled
					u = withPassword(t, u, fakePassword)
					db.addUser(u)
					seedResetTokens(t, db, fakeUserID)
				},
			},
		},
		{
			name: "unverified user",
			in: arranged{
				email: fixtureLoginEmail,
				setup: func(t *testing.T, db *resetDB) {
					u, err := domain.NewUser(fakeUserID, fixtureLoginEmail, sessionNow)
					if err != nil {
						t.Fatalf("user: %v", err)
					}
					db.addUser(withPassword(t, u, fakePassword))
					seedResetTokens(t, db, fakeUserID)
				},
			},
		},
		{
			name: "unknown status",
			in: arranged{
				email: fixtureLoginEmail,
				setup: func(t *testing.T, db *resetDB) {
					u := mustVerifiedUser(t, fakeUserID, fixtureLoginEmail)
					u.Status = fixtureUnknownUserStatus
					db.addUser(u)
					seedResetTokens(t, db, fakeUserID)
				},
			},
		},
	}

	reference := newResetHarness(t)
	want, err := reference.uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: fixtureUnknownEmail})
	if err != nil {
		t.Fatalf("reference: %v", err)
	}
	if len(reference.hasher.seenHashes) != 1 {
		t.Fatal("reference did not do the dummy verification")
	}
	wantHash := reference.hasher.seenHashes[0]

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newResetHarness(t)
			if tt.in.setup != nil {
				tt.in.setup(t, h.db)
			}
			before := len(h.db.tokens)
			got, err := h.uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: tt.in.email})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if got != want {
				t.Fatalf("result = %+v, want the same success as an unknown address", got)
			}
			if h.hasher.verifies.Load() != 1 || h.hasher.hashes.Load() != 1 || len(h.hasher.seenHashes) != 1 {
				t.Fatalf("hash work hashes=%d verifies=%d seen=%d, want one dummy verification",
					h.hasher.hashes.Load(), h.hasher.verifies.Load(), len(h.hasher.seenHashes))
			}
			if h.hasher.seenHashes[0] != wantHash || h.hasher.seenHashes[0] == phcDigest(fakePassword) {
				t.Fatal("dummy verification differed from an unknown address or used the user's hash")
			}
			if len(h.db.tokens) != before || h.db.commits.Load() != 0 || len(h.mail.Messages()) != 0 || h.logs.Len() != 0 {
				t.Fatalf("refusal wrote state: tokens=%d commits=%d mail=%d log=%q",
					len(h.db.tokens), h.db.commits.Load(), len(h.mail.Messages()), h.logs.String())
			}
			assertSeedUntouched(t, h.db)
		})
	}
}

func TestRequestPasswordReset_IssuesTokenAndRetiresPriorReset(t *testing.T) {
	t.Parallel()

	h := newResetHarness(t)
	h.db.addUser(mustVerifiedUser(t, fakeUserID, fixtureLoginEmail))
	seedResetTokens(t, h.db, fakeUserID)
	h.db.addToken(t, fixtureOtherUserID, domain.UserTokenPasswordReset, fixtureOtherResetHash, sessionNow.Add(time.Hour), nil)

	first, err := h.uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: strings.ToUpper(fixtureLoginEmail)})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	refused, err := newResetHarness(t).uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: fixtureUnknownEmail})
	if err != nil || first != refused {
		t.Fatalf("issued result %v (%v) differs from an unknown address %v", first, err, refused)
	}
	if h.hasher.verifies.Load() != 1 || h.hasher.hashes.Load() != 1 || len(h.hasher.seenHashes) != 1 ||
		h.hasher.seenHashes[0] != refusedHarnessDummy(t) || h.hasher.seenHashes[0] == phcDigest(fakePassword) {
		t.Fatalf("issued path password work verifies=%d hashes=%d seen=%v",
			h.hasher.verifies.Load(), h.hasher.hashes.Load(), h.hasher.seenHashes)
	}
	if h.db.commits.Load() != 1 {
		t.Fatalf("commits=%d, want the token committed", h.db.commits.Load())
	}
	plaintext := fixtureResetTokenPrefix + "1"
	assertIssuedReset(t, h, plaintext)
	if h.gate.early.Load() {
		t.Fatal("mail ran before commit")
	}
	assertRetired(t, h.db, fixturePriorResetHash, &sessionNow)
	assertRetired(t, h.db, fixtureSpentResetHash, &fixtureSpentAt)
	assertStillUnused(t, h.db, fixtureSetupHash)
	assertStillUnused(t, h.db, fixtureOtherResetHash)
	if h.logs.Len() != 0 {
		t.Fatalf("success logged %q", h.logs.String())
	}

	if _, err := h.uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: fixtureLoginEmail}); err != nil {
		t.Fatalf("second Execute: %v", err)
	}
	if h.db.commits.Load() != 2 {
		t.Fatalf("commits=%d, want a second token", h.db.commits.Load())
	}
	assertRetired(t, h.db, application.HashUserToken(plaintext), &sessionNow)
	assertIssuedReset(t, h, fixtureResetTokenPrefix+"2")
	if len(h.mail.Messages()) != 2 {
		t.Fatalf("mail=%d, want a second mail", len(h.mail.Messages()))
	}
	assertStillUnused(t, h.db, fixtureSetupHash)
	assertStillUnused(t, h.db, fixtureOtherResetHash)
	assertRetired(t, h.db, fixtureSpentResetHash, &fixtureSpentAt)
}

func TestRequestPasswordReset_MailFailureAfterCommitStillSucceeds(t *testing.T) {
	t.Parallel()

	plaintext := fixtureResetTokenPrefix + "1"
	tokenHash := application.HashUserToken(plaintext)
	secrets := []string{fixtureLoginEmail, plaintext, tokenHash, fixtureResetURLBase + "/" + plaintext}

	t.Run("sender fails", func(t *testing.T) {
		t.Parallel()
		h := newResetHarness(t)
		h.db.addUser(mustVerifiedUser(t, fakeUserID, fixtureLoginEmail))
		h.mail.FailWith(errStoreBroken)
		gate := &commitGate{db: h.db, inner: leakingMailer{inner: h.mail}}
		uc := h.useCase(t, gate, mailer.PasswordResetMessage, h.tokens)
		got, err := uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: fixtureLoginEmail})
		if err != nil || got != (application.PasswordResetRequestResult{}) {
			t.Fatalf("Execute = %+v, %v; want success", got, err)
		}
		if gate.early.Load() || h.db.commits.Load() != 1 {
			t.Fatalf("early=%v commits=%d", gate.early.Load(), h.db.commits.Load())
		}
		if _, ok := h.db.byHash(tokenHash); !ok {
			t.Fatal("token was not kept after the mail failure")
		}
		logged := awaitLog(t, h, "stage="+fixtureMailStageSend)
		assertNoSecrets(t, logged, secrets)
		if strings.Contains(logged, "send failed") {
			t.Fatalf("log contains the mailer error: %s", logged)
		}
		if !strings.Contains(logged, application.MaskEmail(fixtureLoginEmail)) {
			t.Fatalf("log %q, want the masked recipient", logged)
		}
	})

	t.Run("renderer fails", func(t *testing.T) {
		t.Parallel()
		h := newResetHarness(t)
		h.db.addUser(mustVerifiedUser(t, fakeUserID, fixtureLoginEmail))
		uc := h.useCase(t, h.gate, func(to, token string, _ time.Time, resetURL string) (application.Message, error) {
			return application.Message{}, errors.New("render failed for " + to + " " + token + " " + resetURL)
		}, h.tokens)
		if _, err := uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: fixtureLoginEmail}); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if h.db.commits.Load() != 1 || len(h.mail.Messages()) != 0 {
			t.Fatalf("commits=%d mail=%d", h.db.commits.Load(), len(h.mail.Messages()))
		}
		logged := awaitLog(t, h, "stage="+fixtureMailStageRender)
		assertNoSecrets(t, logged, secrets)
		if !strings.Contains(logged, application.MaskEmail(fixtureLoginEmail)) {
			t.Fatalf("log %q, want the masked recipient", logged)
		}
		if len(h.mail.Messages()) != 0 {
			t.Fatal("a failed render sent mail")
		}
	})
}

func TestRequestPasswordReset_DoesNotWaitForTheMailer(t *testing.T) {
	t.Parallel()

	h := newResetHarness(t)
	h.db.addUser(mustVerifiedUser(t, fakeUserID, fixtureLoginEmail))
	releaseCh := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	gate := &commitGate{db: h.db, inner: &holdingMailer{release: releaseCh, inner: h.mail}}
	uc := h.useCase(t, gate, mailer.PasswordResetMessage, h.tokens)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := uc.Execute(ctx, application.RequestPasswordResetInput{Email: fixtureLoginEmail})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
	case <-time.After(fixtureAsyncWait):
		t.Fatal("Execute waited for the mailer")
	}
	if h.db.commits.Load() != 1 {
		t.Fatal("the token was not committed before the response")
	}
	cancel()
	release()
	msg := awaitResetMail(t, h, fixtureResetTokenPrefix+"1")
	if msg.To != fixtureLoginEmail || gate.early.Load() {
		t.Fatalf("mail = %+v early=%v", msg, gate.early.Load())
	}
}

func TestRequestPasswordReset_DoesNotMailWhenNothingIsCommitted(t *testing.T) {
	t.Parallel()

	t.Run("store failure", func(t *testing.T) {
		t.Parallel()
		h := newResetHarness(t)
		h.db.addUser(mustVerifiedUser(t, fakeUserID, fixtureLoginEmail))
		seedResetTokens(t, h.db, fakeUserID)
		h.db.failCreate = errStoreBroken
		_, err := h.uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: fixtureLoginEmail})
		if !errors.Is(err, errStoreBroken) {
			t.Fatalf("err = %v, want the store error", err)
		}
		if h.db.commits.Load() != 0 || len(h.mail.Messages()) != 0 || h.gate.early.Load() {
			t.Fatalf("failed store mailed or committed: commits=%d mail=%d early=%v",
				h.db.commits.Load(), len(h.mail.Messages()), h.gate.early.Load())
		}
		assertStillUnused(t, h.db, fixturePriorResetHash)
		assertStillUnused(t, h.db, fixtureSetupHash)
	})

	t.Run("commit failure", func(t *testing.T) {
		t.Parallel()
		h := newResetHarness(t)
		h.db.addUser(mustVerifiedUser(t, fakeUserID, fixtureLoginEmail))
		h.db.failCommit = errStoreBroken
		if _, err := h.uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: fixtureLoginEmail}); !errors.Is(err, errStoreBroken) {
			t.Fatalf("err = %v, want the commit error", err)
		}
		if _, ok := h.db.byHash(application.HashUserToken(fixtureResetTokenPrefix + "1")); ok || len(h.mail.Messages()) != 0 {
			t.Fatal("commit failure kept a token or sent mail")
		}
	})

	t.Run("lookup failure", func(t *testing.T) {
		t.Parallel()
		h := newResetHarness(t)
		h.db.failGet = errStoreBroken
		_, err := h.uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: fixtureLoginEmail})
		if !errors.Is(err, errStoreBroken) || h.hasher.verifies.Load() != 0 || len(h.mail.Messages()) != 0 {
			t.Fatalf("err = %v verifies=%d mail=%d", err, h.hasher.verifies.Load(), len(h.mail.Messages()))
		}
	})
}

func TestRequestPasswordReset_NormalizesEmail(t *testing.T) {
	t.Parallel()

	h := newResetHarness(t)
	h.db.addUser(mustVerifiedUser(t, fakeUserID, fixtureLoginEmail))
	padded := "  " + strings.ToUpper(fixtureLoginEmail) + "  "
	if _, err := h.uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: padded}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	msg := awaitResetMail(t, h, fixtureResetTokenPrefix+"1")
	if msg.To != fixtureLoginEmail || strings.Contains(msg.Text, padded) {
		t.Fatalf("mail = %+v, want the stored address and not the raw input", msg)
	}
}

func TestRequestPasswordReset_RejectsAMalformedAddress(t *testing.T) {
	t.Parallel()

	h := newResetHarness(t)
	_, err := h.uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: "  " + fixtureNotAnEmail + "  "})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if strings.Contains(err.Error(), fixtureNotAnEmail) || h.hasher.verifies.Load() != 0 || h.db.commits.Load() != 0 {
		t.Fatalf("err = %v verifies=%d commits=%d", err, h.hasher.verifies.Load(), h.db.commits.Load())
	}
}

func TestRequestPasswordReset_EscapesTheTokenOnce(t *testing.T) {
	t.Parallel()

	h := newResetHarness(t)
	h.db.addUser(mustVerifiedUser(t, fakeUserID, fixtureLoginEmail))
	uc := h.useCase(t, h.gate, mailer.PasswordResetMessage, staticResetTokens{token: fixtureResetTokenWithSlash})
	if _, err := uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: fixtureLoginEmail}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	msg := awaitResetMail(t, h, url.PathEscape(fixtureResetTokenWithSlash))
	escaped := url.PathEscape(fixtureResetTokenWithSlash)
	if !strings.Contains(msg.Text, escaped) || strings.Contains(msg.Text, "%252F") {
		t.Fatalf("body = %s", msg.Text)
	}
	if strings.Contains(h.logs.String(), fixtureResetTokenWithSlash) || strings.Contains(h.logs.String(), escaped) {
		t.Fatalf("log contains the token: %s", h.logs.String())
	}
}

func TestNewRequestPasswordResetUseCase_RejectsNilCollaboratorsAndBadBase(t *testing.T) {
	t.Parallel()

	valid := func() application.RequestPasswordResetDeps {
		db := newResetDB()
		return application.RequestPasswordResetDeps{
			Users: db, Tx: db, Hasher: &phcHasher{}, Mail: application.NewFakeMailer(),
			Tokens: &resetTokens{}, IDs: &seqIDs{}, Clock: fixedClock{t: sessionNow},
			Render: mailer.PasswordResetMessage, ResetURLBase: fixtureResetURLBase,
			Logger: slog.New(slog.DiscardHandler),
		}
	}
	tests := []struct {
		name   string
		mutate func(*application.RequestPasswordResetDeps)
	}{
		{name: "users", mutate: func(d *application.RequestPasswordResetDeps) { d.Users = nil }},
		{name: "transactor", mutate: func(d *application.RequestPasswordResetDeps) { d.Tx = nil }},
		{name: "hasher", mutate: func(d *application.RequestPasswordResetDeps) { d.Hasher = nil }},
		{name: "mailer", mutate: func(d *application.RequestPasswordResetDeps) { d.Mail = nil }},
		{name: "token source", mutate: func(d *application.RequestPasswordResetDeps) { d.Tokens = nil }},
		{name: "clock", mutate: func(d *application.RequestPasswordResetDeps) { d.Clock = nil }},
		{name: "renderer", mutate: func(d *application.RequestPasswordResetDeps) { d.Render = nil }},
		{name: "logger", mutate: func(d *application.RequestPasswordResetDeps) { d.Logger = nil }},
		{name: "query", mutate: func(d *application.RequestPasswordResetDeps) { d.ResetURLBase += "?next=1" }},
		{name: "fragment", mutate: func(d *application.RequestPasswordResetDeps) { d.ResetURLBase += "#token" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			deps := valid()
			tt.mutate(&deps)
			if _, err := application.NewRequestPasswordResetUseCase(deps); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

func seedResetTokens(t *testing.T, db *resetDB, userID uuid.UUID) {
	t.Helper()
	live := sessionNow.Add(time.Hour)
	db.addToken(t, userID, domain.UserTokenPasswordReset, fixturePriorResetHash, live, nil)
	spent := fixtureSpentAt
	db.addToken(t, userID, domain.UserTokenPasswordReset, fixtureSpentResetHash, live, &spent)
	db.addToken(t, userID, domain.UserTokenPasswordSetup, fixtureSetupHash, live, nil)
}

func assertIssuedReset(t *testing.T, h *resetHarness, plaintext string) {
	t.Helper()
	hash := application.HashUserToken(plaintext)
	stored, ok := h.db.byHash(hash)
	if !ok {
		t.Fatal("issued token was not stored under its hash")
	}
	if stored.TokenHash == plaintext || stored.Purpose != domain.UserTokenPasswordReset || stored.UsedAt != nil ||
		stored.UserID != fakeUserID || !stored.ExpiresAt.Equal(sessionNow.Add(time.Hour)) {
		t.Fatalf("stored token = %+v", stored)
	}
	msg := awaitResetMail(t, h, plaintext)
	wantURL := fixtureResetURLBase + "/" + plaintext
	if msg.To != fixtureLoginEmail || !strings.Contains(msg.Text, plaintext) || !strings.Contains(msg.Text, wantURL) {
		t.Fatalf("mail = %+v", msg)
	}
	if strings.Contains(msg.Subject, plaintext) || strings.Contains(msg.Subject, fixtureLoginEmail) || strings.Contains(msg.Text, fixtureLoginEmail) {
		t.Fatalf("mail carries the address or the token in the subject: %+v", msg)
	}
	if strings.Contains(msg.Text, hash) {
		t.Fatal("mail carries the token hash")
	}
}

func refusedHarnessDummy(t *testing.T) string {
	t.Helper()
	h := newResetHarness(t)
	if _, err := h.uc.Execute(t.Context(), application.RequestPasswordResetInput{Email: fixtureUnknownEmail}); err != nil {
		t.Fatalf("reference: %v", err)
	}
	if h.hasher.verifies.Load() != 1 || len(h.hasher.seenHashes) != 1 {
		t.Fatalf("reference verifies=%d seen=%d", h.hasher.verifies.Load(), len(h.hasher.seenHashes))
	}
	return h.hasher.seenHashes[0]
}

func awaitResetMail(t *testing.T, h *resetHarness, plaintext string) application.Message {
	t.Helper()
	deadline := time.Now().Add(fixtureAsyncWait)
	for {
		for _, msg := range h.mail.Messages() {
			if strings.Contains(msg.Text, plaintext) {
				return msg
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("reset mail did not arrive; log %q", h.logs.String())
		}
		time.Sleep(time.Millisecond)
	}
}

func awaitLog(t *testing.T, h *resetHarness, fragment string) string {
	t.Helper()
	deadline := time.Now().Add(fixtureAsyncWait)
	for {
		logged := h.logs.String()
		if strings.Contains(logged, fragment) {
			return logged
		}
		if time.Now().After(deadline) {
			t.Fatalf("log %q, want %s", logged, fragment)
		}
		time.Sleep(time.Millisecond)
	}
}

type holdingMailer struct {
	release <-chan struct{}
	inner   application.Mailer
}

func (m *holdingMailer) Send(ctx context.Context, msg application.Message) error {
	select {
	case <-m.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return m.inner.Send(ctx, msg)
}

func assertRetired(t *testing.T, db *resetDB, hash string, usedAt *time.Time) {
	t.Helper()
	tok, ok := db.byHash(hash)
	if !ok || tok.UsedAt == nil || !tok.UsedAt.Equal(*usedAt) {
		t.Fatalf("token %s used at %v, want %s", hash, tok.UsedAt, usedAt)
	}
}

func assertStillUnused(t *testing.T, db *resetDB, hash string) {
	t.Helper()
	tok, ok := db.byHash(hash)
	if !ok || tok.UsedAt != nil {
		t.Fatalf("token %s = %+v, want it unused", hash, tok)
	}
}

func assertSeedUntouched(t *testing.T, db *resetDB) {
	t.Helper()
	if _, ok := db.byHash(fixturePriorResetHash); !ok {
		return
	}
	assertStillUnused(t, db, fixturePriorResetHash)
	assertStillUnused(t, db, fixtureSetupHash)
	assertRetired(t, db, fixtureSpentResetHash, &fixtureSpentAt)
}
