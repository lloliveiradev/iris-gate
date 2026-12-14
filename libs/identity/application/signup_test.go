package application_test

import (
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
)

func TestSignUp_CreatesPendingMerchantAndMailsAfterCommit(t *testing.T) {
	t.Parallel()

	db := newSignupDB()
	h := newSignupHarness(t, db)
	padded := "  " + fixtureInviteEmailOtherCase + "  "
	got, err := h.uc.Execute(t.Context(), h.input(padded))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if h.gate.early.Load() {
		t.Fatal("mail was attempted before commit")
	}
	if db.commits.Load() != 1 || db.attempts.Load() != 1 {
		t.Fatalf("commits=%d attempts=%d, want 1 and 1", db.commits.Load(), db.attempts.Load())
	}
	if h.hasher.calls != 1 {
		t.Fatalf("hash calls = %d, want 1", h.hasher.calls)
	}

	users, merchants, memberships, tokens := db.state()
	if len(users) != 1 || len(merchants) != 1 || len(memberships) != 1 || len(tokens) != 1 {
		t.Fatalf("rows users=%d merchants=%d memberships=%d tokens=%d", len(users), len(merchants), len(memberships), len(tokens))
	}
	user, merchant, membership, token := users[0], merchants[0], memberships[0], tokens[0]
	if got.UserID != user.ID || got.MerchantID != merchant.ID || got.MerchantStatus != domain.MerchantPending {
		t.Fatalf("result = %+v", got)
	}
	if user.Email != fixtureCanonicalInviteEmail || user.Name != fixtureSignupName || user.Status != domain.UserActive || user.EmailVerifiedAt != nil {
		t.Fatalf("user = %+v", user)
	}
	wantHash := phcDigest(fixtureSignupPassword)
	if user.PasswordHash != wantHash || strings.Contains(user.PasswordHash, fixtureSignupPassword) {
		t.Fatalf("password hash = %q", user.PasswordHash)
	}
	if user.PasswordChangedAt == nil || !user.PasswordChangedAt.Equal(sessionNow) || !user.CreatedAt.Equal(sessionNow) {
		t.Fatalf("user times changed=%v created=%s", user.PasswordChangedAt, user.CreatedAt)
	}
	if merchant.Status != domain.MerchantPending || merchant.Onboarding != domain.MerchantSelfSignup || merchant.ApprovedAt != nil {
		t.Fatalf("merchant status = %s onboarding = %s approved = %v", merchant.Status, merchant.Onboarding, merchant.ApprovedAt)
	}
	if merchant.LegalName != fixtureSignupLegalName || merchant.Document != fixtureSignupDocument || merchant.ContactEmail != user.Email {
		t.Fatalf("merchant = %+v", merchant)
	}
	if membership.MerchantID != merchant.ID || membership.UserID != user.ID || membership.Role != domain.RoleOwner || membership.Status != domain.MembershipActive {
		t.Fatalf("membership = %+v", membership)
	}
	raw := fixtureSignupTokenPrefix + "1"
	if token.UserID != user.ID || token.Purpose != domain.UserTokenEmailVerification || token.UsedAt != nil {
		t.Fatalf("token = %+v", token)
	}
	if token.TokenHash != application.HashRefreshToken(raw) || token.TokenHash == raw {
		t.Fatalf("token hash = %q", token.TokenHash)
	}
	if !token.ExpiresAt.Equal(sessionNow.Add(domain.EmailVerificationTTL)) || !token.CreatedAt.Equal(sessionNow) {
		t.Fatalf("token times expires=%s created=%s", token.ExpiresAt, token.CreatedAt)
	}

	messages := h.mail.Messages()
	if len(messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(messages))
	}
	if messages[0].To != user.Email || messages[0].To == padded {
		t.Fatalf("mail recipient = %q", messages[0].To)
	}
	if strings.Contains(messages[0].Subject, raw) || strings.Contains(messages[0].Subject, user.Email) {
		t.Fatalf("subject %q carries the token or the address", messages[0].Subject)
	}
	verifyURL := fixtureVerifyURLBase + "/" + raw
	for _, body := range []string{messages[0].Text, messages[0].HTML} {
		if !strings.Contains(body, raw) || !strings.Contains(body, verifyURL) {
			t.Fatalf("body missing the link: %s", body)
		}
		if strings.Contains(body, user.Email) || strings.Contains(body, fixtureSignupPassword) {
			t.Fatalf("body repeats a secret: %s", body)
		}
	}
	if h.logs.Len() != 0 {
		t.Fatalf("success logged %q", h.logs.String())
	}
}

func TestSignUp_MailFailureDoesNotFailOrLogSecrets(t *testing.T) {
	t.Parallel()

	raw := fixtureSignupTokenPrefix + "1"
	tokenHash := application.HashRefreshToken(raw)
	secrets := []string{
		fixtureLoginEmail, fixtureInviteEmailOtherCase, fixtureSignupPassword,
		raw, tokenHash, fixtureVerifyURLBase + "/" + raw,
	}

	t.Run("sender fails", func(t *testing.T) {
		t.Parallel()
		db := newSignupDB()
		h := newSignupHarness(t, db)
		h.mail.FailWith(errStoreBroken)
		uc := h.useCase(t, leakingMailer{inner: h.mail}, nil, nil)
		got, err := uc.Execute(t.Context(), h.input(fixtureLoginEmail))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if got.MerchantStatus != domain.MerchantPending {
			t.Fatalf("result = %+v", got)
		}
		users, _, _, tokens := db.state()
		if db.commits.Load() != 1 || len(users) != 1 || len(tokens) != 1 {
			t.Fatalf("mail failure wrote extra rows: commits=%d users=%d tokens=%d", db.commits.Load(), len(users), len(tokens))
		}
		assertLogHidesSecrets(t, h.logs.String(), secrets)
		assertSignupMailLog(t, h.logs.String(), "send", users[0].ID)
	})

	t.Run("renderer fails", func(t *testing.T) {
		t.Parallel()
		db := newSignupDB()
		h := newSignupHarness(t, db)
		uc := h.useCase(t, h.gate, func(_, tok string, _ time.Time, verifyURL string) (application.Message, error) {
			return application.Message{}, errors.New("render failed for " + fixtureLoginEmail + " " + fixtureSignupPassword + " " + tok + " " + verifyURL)
		}, nil)
		if _, err := uc.Execute(t.Context(), h.input(fixtureLoginEmail)); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		users, _, _, tokens := db.state()
		if db.commits.Load() != 1 || len(users) != 1 || len(tokens) != 1 {
			t.Fatalf("render failure wrote extra rows: commits=%d users=%d tokens=%d", db.commits.Load(), len(users), len(tokens))
		}
		assertLogHidesSecrets(t, h.logs.String(), secrets)
		assertSignupMailLog(t, h.logs.String(), "render", users[0].ID)
	})
}

func TestSignUp_DuplicateEmailAndDocument(t *testing.T) {
	t.Parallel()

	secrets := []string{fixtureLoginEmail, fixtureInviteEmailOtherCase, fixtureSignupPassword, fixtureSignupDocument}

	t.Run("email", func(t *testing.T) {
		t.Parallel()
		db := newSignupDB()
		db.seedUser(mustUser(t, fixtureLoginEmail))
		h := newSignupHarness(t, db)
		_, err := h.uc.Execute(t.Context(), h.input(fixtureInviteEmailOtherCase))
		if !errors.Is(err, domain.ErrUserEmailExists) {
			t.Fatalf("err = %v, want ErrUserEmailExists", err)
		}
		assertSignupRejected(t, h, err, secrets, 1, 0)
	})

	t.Run("exact email", func(t *testing.T) {
		t.Parallel()
		db := newSignupDB()
		db.seedUser(mustUser(t, fixtureLoginEmail))
		h := newSignupHarness(t, db)
		_, err := h.uc.Execute(t.Context(), h.input("  "+fixtureLoginEmail+"  "))
		if !errors.Is(err, domain.ErrUserEmailExists) {
			t.Fatalf("err = %v, want ErrUserEmailExists", err)
		}
		assertSignupRejected(t, h, err, secrets, 1, 0)
	})

	t.Run("document", func(t *testing.T) {
		t.Parallel()
		db := newSignupDB()
		existing, err := domain.NewSelfSignupMerchant(uuid.New(), fixtureSignupLegalName, fixtureSignupDocument, fixtureStaffEmail, sessionNow)
		if err != nil {
			t.Fatalf("seed merchant: %v", err)
		}
		db.seedMerchant(existing)
		h := newSignupHarness(t, db)
		_, err = h.uc.Execute(t.Context(), h.input(fixtureLoginEmail))
		if !errors.Is(err, domain.ErrDocumentExists) {
			t.Fatalf("err = %v, want ErrDocumentExists", err)
		}
		assertSignupRejected(t, h, err, secrets, 0, 1)
	})
}

func TestSignUp_RejectsUnverifiableEmailBeforeAnyRow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		email string
	}{
		{name: "display name", email: fixtureSignupDisplayNameEmail},
		{name: "display name without space", email: fixtureSignupTightDisplayEmail},
		{name: "angle brackets", email: fixtureSignupAngleEmail},
		{name: "quoted local part", email: fixtureSignupQuotedLocalEmail},
		{name: "line feed", email: fixtureSignupControlLFEmail},
		{name: "carriage return", email: fixtureSignupControlCREmail},
		{name: "nul", email: fixtureSignupNULEmail},
		{name: "tab", email: fixtureSignupTabEmail},
		{name: "nbsp", email: fixtureSignupNBSPEmail},
		{name: "internal space", email: fixtureSignupSpacedEmail},
		{name: "consecutive dots", email: fixtureSignupDotDotEmail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := newSignupDB()
			h := newSignupHarness(t, db)
			_, err := h.uc.Execute(t.Context(), h.input(tt.email))
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
			if strings.Contains(err.Error(), tt.email) || strings.Contains(err.Error(), fixtureLoginEmail) || strings.Contains(err.Error(), fixtureSignupDocument) {
				t.Fatalf("error contains a secret: %v", err)
			}
			users, merchants, memberships, tokens := db.state()
			if h.hasher.calls != 0 || db.attempts.Load() != 0 || db.commits.Load() != 0 || len(h.mail.Messages()) != 0 ||
				len(users)+len(merchants)+len(memberships)+len(tokens) != 0 {
				t.Fatal("rejected address wrote a row or sent mail")
			}
			if _, err := h.uc.Execute(t.Context(), h.input(fixtureLoginEmail)); err != nil {
				t.Fatalf("bare address after rejection: %v", err)
			}
			users, merchants, _, _ = db.state()
			if len(users) != 1 || len(merchants) != 1 || merchants[0].Document != fixtureSignupDocument || users[0].Email != fixtureLoginEmail {
				t.Fatalf("users=%d merchants=%d", len(users), len(merchants))
			}
		})
	}
}

func TestSignUp_ValidationWritesNothing(t *testing.T) {
	t.Parallel()

	longName := fixtureSignupNameLeak + strings.Repeat("n", 120)
	tests := []struct {
		name  string
		input application.SignUpInput
	}{
		{name: "bad email", input: application.SignUpInput{Name: fixtureSignupName, Email: fixtureSignupBadEmail, Password: fixtureSignupPassword, LegalName: fixtureSignupLegalName, Document: fixtureSignupDocument}},
		{name: "empty name", input: application.SignUpInput{Name: "  ", Email: fixtureLoginEmail, Password: fixtureSignupPassword, LegalName: fixtureSignupLegalName, Document: fixtureSignupDocument}},
		{name: "name too long", input: application.SignUpInput{Name: longName, Email: fixtureLoginEmail, Password: fixtureSignupPassword, LegalName: fixtureSignupLegalName, Document: fixtureSignupDocument}},
		{name: "short password", input: application.SignUpInput{Name: fixtureSignupName, Email: fixtureLoginEmail, Password: fixtureSignupShortPassword, LegalName: fixtureSignupLegalName, Document: fixtureSignupDocument}},
		{name: "empty legal name", input: application.SignUpInput{Name: fixtureSignupName, Email: fixtureLoginEmail, Password: fixtureSignupPassword, LegalName: " ", Document: fixtureSignupDocument}},
		{name: "bad document", input: application.SignUpInput{Name: fixtureSignupName, Email: fixtureLoginEmail, Password: fixtureSignupPassword, LegalName: fixtureSignupLegalName, Document: "123"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := newSignupDB()
			h := newSignupHarness(t, db)
			_, err := h.uc.Execute(t.Context(), tt.input)
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
			for _, secret := range []string{fixtureSignupPassword, fixtureSignupShortPassword, fixtureSignupBadEmail, fixtureSignupNameLeak, longName} {
				if secret != "" && strings.Contains(err.Error(), secret) {
					t.Fatalf("error contains %q: %v", secret, err)
				}
			}
			if h.hasher.calls != 0 || db.attempts.Load() != 0 || db.commits.Load() != 0 || len(h.mail.Messages()) != 0 {
				t.Fatalf("validation did work: hash=%d attempts=%d commits=%d mail=%d", h.hasher.calls, db.attempts.Load(), db.commits.Load(), len(h.mail.Messages()))
			}
		})
	}

	t.Run("hasher failure", func(t *testing.T) {
		t.Parallel()
		db := newSignupDB()
		h := newSignupHarness(t, db)
		h.hasher.err = errStoreBroken
		_, err := h.uc.Execute(t.Context(), h.input(fixtureLoginEmail))
		if err == nil || errors.Is(err, domain.ErrValidation) {
			t.Fatalf("err = %v, want the hasher error", err)
		}
		if strings.Contains(err.Error(), fixtureSignupPassword) {
			t.Fatalf("error contains the password: %v", err)
		}
		if db.attempts.Load() != 0 || len(h.mail.Messages()) != 0 {
			t.Fatalf("hasher failure opened a transaction or sent mail: attempts=%d mail=%d", db.attempts.Load(), len(h.mail.Messages()))
		}
	})

	t.Run("commit failure does not mail", func(t *testing.T) {
		t.Parallel()
		db := newSignupDB()
		db.failCommit = errStoreBroken
		h := newSignupHarness(t, db)
		if _, err := h.uc.Execute(t.Context(), h.input(fixtureLoginEmail)); err == nil {
			t.Fatal("Execute err = nil, want commit failure")
		}
		users, merchants, memberships, tokens := db.state()
		if len(users)+len(merchants)+len(memberships)+len(tokens) != 0 || len(h.mail.Messages()) != 0 || h.gate.early.Load() {
			t.Fatal("commit failure left rows or sent mail")
		}
	})

	t.Run("token failure rolls back", func(t *testing.T) {
		t.Parallel()
		db := newSignupDB()
		h := newSignupHarness(t, db)
		h.tokens.err = errStoreBroken
		if _, err := h.uc.Execute(t.Context(), h.input(fixtureLoginEmail)); err == nil {
			t.Fatal("Execute err = nil, want token failure")
		}
		users, merchants, memberships, tokens := db.state()
		if db.commits.Load() != 0 || len(users)+len(merchants)+len(memberships)+len(tokens) != 0 || len(h.mail.Messages()) != 0 {
			t.Fatal("token failure committed or sent mail")
		}
	})
}

func TestSignUp_VerifyURLEscapesTokenOnce(t *testing.T) {
	t.Parallel()

	db := newSignupDB()
	h := newSignupHarness(t, db)
	uc := h.useCase(t, h.gate, nil, staticTokens{token: fixtureSignupTokenWithSlash})
	if _, err := uc.Execute(t.Context(), h.input(fixtureLoginEmail)); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	messages := h.mail.Messages()
	if len(messages) != 1 {
		t.Fatalf("messages = %d, log %q", len(messages), h.logs.String())
	}
	escaped := fixtureVerifyURLBase + "/" + url.PathEscape(fixtureSignupTokenWithSlash)
	if !strings.Contains(messages[0].Text, escaped) || strings.Contains(messages[0].Text, "%252F") {
		t.Fatalf("body = %s", messages[0].Text)
	}
	if strings.Contains(h.logs.String(), fixtureSignupTokenWithSlash) {
		t.Fatalf("log contains the token: %s", h.logs.String())
	}
}

func TestNewSignUpUseCase_RejectsNilCollaboratorsAndBadBase(t *testing.T) {
	t.Parallel()

	valid := func() application.SignUpDeps {
		return application.SignUpDeps{
			Transactor:    newSignupDB(),
			Hasher:        &phcHasher{},
			Mail:          application.NewFakeMailer(),
			Tokens:        &signupTokens{},
			IDs:           &seqIDs{},
			Clock:         fixedClock{t: sessionNow},
			Render:        mailer.VerificationMessage,
			VerifyURLBase: fixtureVerifyURLBase,
			Logger:        slog.New(slog.DiscardHandler),
		}
	}
	tests := []struct {
		name   string
		mutate func(*application.SignUpDeps)
	}{
		{name: "transactor", mutate: func(d *application.SignUpDeps) { d.Transactor = nil }},
		{name: "hasher", mutate: func(d *application.SignUpDeps) { d.Hasher = nil }},
		{name: "mailer", mutate: func(d *application.SignUpDeps) { d.Mail = nil }},
		{name: "token source", mutate: func(d *application.SignUpDeps) { d.Tokens = nil }},
		{name: "clock", mutate: func(d *application.SignUpDeps) { d.Clock = nil }},
		{name: "logger", mutate: func(d *application.SignUpDeps) { d.Logger = nil }},
		{name: "query", mutate: func(d *application.SignUpDeps) { d.VerifyURLBase += "?next=1" }},
		{name: "fragment", mutate: func(d *application.SignUpDeps) { d.VerifyURLBase += "#token" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			deps := valid()
			tt.mutate(&deps)
			if _, err := application.NewSignUpUseCase(deps); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

func assertSignupRejected(t *testing.T, h signupHarness, err error, secrets []string, users, merchants int) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(err.Error(), secret) {
			t.Fatalf("error contains %q: %v", secret, err)
		}
	}
	if h.db.commits.Load() != 0 || len(h.mail.Messages()) != 0 || h.gate.early.Load() {
		t.Fatalf("conflict wrote state: commits=%d mail=%d early=%v", h.db.commits.Load(), len(h.mail.Messages()), h.gate.early.Load())
	}
	gotUsers, gotMerchants, memberships, tokens := h.db.state()
	if len(gotUsers) != users || len(gotMerchants) != merchants || len(memberships) != 0 || len(tokens) != 0 {
		t.Fatalf("rows users=%d merchants=%d memberships=%d tokens=%d", len(gotUsers), len(gotMerchants), len(memberships), len(tokens))
	}
}

func assertSignupMailLog(t *testing.T, logged, stage string, userID uuid.UUID) {
	t.Helper()
	if !strings.Contains(logged, "stage="+stage) || !strings.Contains(logged, userID.String()) {
		t.Fatalf("log %q, want stage %s and user %s", logged, stage, userID)
	}
	if !strings.Contains(logged, application.MaskEmail(fixtureLoginEmail)) {
		t.Fatalf("log %q, want masked recipient", logged)
	}
	if strings.Contains(logged, fixtureLoginEmail) {
		t.Fatalf("log contains the address: %s", logged)
	}
}
