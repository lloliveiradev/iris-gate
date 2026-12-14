package application_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
)

// Fake values of the signup tests. None is a real credential.
const (
	fixtureSignupName           = "Ada Lovelace"
	fixtureSignupPassword       = "fixture-signup-password"
	fixtureSignupShortPassword  = "short-passw"
	fixtureSignupDocument       = "12345678000199"
	fixtureSignupLegalName      = "ACME Pagamentos LTDA"
	fixtureSignupBadEmail       = "not-an-email"
	fixtureSignupTokenPrefix    = "fixture-signup-token-"
	fixtureSignupTokenWithSlash = "fixture-signup-token-a/b"
	fixtureVerifyURLBase        = "https://app.example.test/verify-email"
	fixtureSignupNameLeak       = "signup-name-must-not-leak"
	fixtureVerifyToken          = "fixture-verify-token"
	fixtureVerifyTokenOther     = "fixture-verify-token-other"
)

// Addresses signup must refuse before it inserts a user or a merchant. They
// are built from fixtureLoginEmail so the mailbox literal stays in one place.
var (
	fixtureSignupDisplayNameEmail  = "Name <" + fixtureLoginEmail + ">"
	fixtureSignupTightDisplayEmail = "Name<" + fixtureLoginEmail + ">"
	fixtureSignupAngleEmail        = "<" + fixtureLoginEmail + ">"
	fixtureSignupQuotedLocalEmail  = quoteLocal(fixtureLoginEmail)
	fixtureSignupControlLFEmail    = insertInLocal(fixtureLoginEmail, "\n")
	fixtureSignupControlCREmail    = insertInLocal(fixtureLoginEmail, "\r")
	fixtureSignupNULEmail          = insertInLocal(fixtureLoginEmail, "\x00")
	fixtureSignupTabEmail          = insertInLocal(fixtureLoginEmail, "\t")
	fixtureSignupNBSPEmail         = insertInLocal(fixtureLoginEmail, "\u00a0")
	fixtureSignupSpacedEmail       = insertInLocal(fixtureLoginEmail, " ")
	fixtureSignupDotDotEmail       = doubleDotHost(fixtureLoginEmail)
)

func quoteLocal(email string) string {
	local, host, _ := strings.Cut(email, "@")
	return `"` + local + `"@` + host
}

func insertInLocal(email, extra string) string {
	local, host, _ := strings.Cut(email, "@")
	return local + extra + "@" + host
}

func doubleDotHost(email string) string {
	local, host, _ := strings.Cut(email, "@")
	label, tld, _ := strings.Cut(host, ".")
	return local + "@" + label + ".." + tld
}

// phcHasher stands in for Argon2id. The digest is not a real PHC string; it
// only opens with the prefix domain.User.ChangePassword requires.
type phcHasher struct {
	calls int
	err   error
}

func (h *phcHasher) Hash(secret string) (string, error) {
	h.calls++
	if h.err != nil {
		return "", h.err
	}
	return phcDigest(secret), nil
}

func (h *phcHasher) Verify(secret, hash string) (bool, error) {
	if h.err != nil {
		return false, h.err
	}
	return phcDigest(secret) == hash, nil
}

func phcDigest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return "$argon2id$" + hex.EncodeToString(sum[:])
}

// signupTokens is a deterministic stand-in for RandomOpaqueTokens.
type signupTokens struct {
	n     int
	err   error
	token string
}

func (g *signupTokens) NewOpaqueToken() (string, error) {
	if g.err != nil {
		return "", g.err
	}
	if g.token != "" {
		return g.token, nil
	}
	g.n++
	return fixtureSignupTokenPrefix + strconv.Itoa(g.n), nil
}

// signupDB is an in-memory signup transaction. Writes land in a snapshot and
// become visible only when the transaction commits, which is what the mail
// ordering tests observe. Email uniqueness is case-insensitive, matching the
// citext column; document uniqueness is exact.
type signupDB struct {
	mu          sync.Mutex
	users       []domain.User
	merchants   []domain.Merchant
	memberships []domain.Membership
	tokens      []domain.UserToken
	commits     atomic.Int32
	attempts    atomic.Int32
	inTx        atomic.Bool
	failCommit  error
}

func newSignupDB() *signupDB { return &signupDB{} }

func (db *signupDB) seedUser(u domain.User) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.users = append(db.users, u)
}

func (db *signupDB) seedMerchant(m domain.Merchant) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.merchants = append(db.merchants, m)
}

func (db *signupDB) state() (users []domain.User, merchants []domain.Merchant, memberships []domain.Membership, tokens []domain.UserToken) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return append([]domain.User(nil), db.users...),
		append([]domain.Merchant(nil), db.merchants...),
		append([]domain.Membership(nil), db.memberships...),
		append([]domain.UserToken(nil), db.tokens...)
}

func (db *signupDB) InSignupTx(ctx context.Context, fn func(context.Context, application.SignupTx) error) error {
	db.attempts.Add(1)
	if err := ctx.Err(); err != nil {
		return err
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	db.inTx.Store(true)
	defer db.inTx.Store(false)

	snap := &signupSnapshot{
		users:       append([]domain.User(nil), db.users...),
		merchants:   append([]domain.Merchant(nil), db.merchants...),
		memberships: append([]domain.Membership(nil), db.memberships...),
		tokens:      append([]domain.UserToken(nil), db.tokens...),
	}
	err := fn(ctx, application.SignupTx{
		Users:       signupUsers{snap},
		Merchants:   signupMerchants{snap},
		Memberships: signupMemberships{snap},
		Tokens:      signupTokenRows{snap},
	})
	if err != nil {
		return err
	}
	if db.failCommit != nil {
		return db.failCommit
	}
	db.users = snap.users
	db.merchants = snap.merchants
	db.memberships = snap.memberships
	db.tokens = snap.tokens
	db.commits.Add(1)
	return nil
}

type signupSnapshot struct {
	users       []domain.User
	merchants   []domain.Merchant
	memberships []domain.Membership
	tokens      []domain.UserToken
}

type signupUsers struct{ snap *signupSnapshot }

func (s signupUsers) Create(_ context.Context, u domain.User) error {
	for _, existing := range s.snap.users {
		if strings.EqualFold(existing.Email, u.Email) {
			return domain.ErrUserEmailExists
		}
	}
	s.snap.users = append(s.snap.users, u)
	return nil
}

type signupMerchants struct{ snap *signupSnapshot }

func (s signupMerchants) Create(_ context.Context, m domain.Merchant) error {
	for _, existing := range s.snap.merchants {
		if existing.Document == m.Document {
			return domain.ErrDocumentExists
		}
	}
	s.snap.merchants = append(s.snap.merchants, m)
	return nil
}

type signupMemberships struct{ snap *signupSnapshot }

func (s signupMemberships) Create(_ context.Context, m domain.Membership) error {
	s.snap.memberships = append(s.snap.memberships, m)
	return nil
}

type signupTokenRows struct{ snap *signupSnapshot }

func (s signupTokenRows) Create(_ context.Context, t domain.UserToken) error {
	s.snap.tokens = append(s.snap.tokens, t)
	return nil
}

// signupCommitMailer refuses to send while the transaction is open or before
// it commits, and records that refusal for the test.
type signupCommitMailer struct {
	db    *signupDB
	inner *application.FakeMailer
	early atomic.Bool
}

func (m *signupCommitMailer) Send(ctx context.Context, msg application.Message) error {
	if m.db.inTx.Load() || m.db.commits.Load() == 0 {
		m.early.Store(true)
		return errors.New("mail before commit")
	}
	return m.inner.Send(ctx, msg)
}

type signupHarness struct {
	db     *signupDB
	uc     *application.SignUpUseCase
	mail   *application.FakeMailer
	gate   *signupCommitMailer
	logs   *bytes.Buffer
	hasher *phcHasher
	tokens *signupTokens
}

func newSignupHarness(t *testing.T, db *signupDB) signupHarness {
	t.Helper()
	mailFake := application.NewFakeMailer()
	gate := &signupCommitMailer{db: db, inner: mailFake}
	hasher := &phcHasher{}
	tokens := &signupTokens{}
	var logs bytes.Buffer
	uc, err := application.NewSignUpUseCase(application.SignUpDeps{
		Transactor:    db,
		Hasher:        hasher,
		Mail:          gate,
		Tokens:        tokens,
		IDs:           &seqIDs{},
		Clock:         fixedClock{t: sessionNow},
		Render:        mailer.VerificationMessage,
		VerifyURLBase: fixtureVerifyURLBase,
		Logger:        slog.New(slog.NewTextHandler(&logs, nil)),
	})
	if err != nil {
		t.Fatalf("NewSignUpUseCase: %v", err)
	}
	return signupHarness{
		db: db, uc: uc, mail: mailFake, gate: gate, logs: &logs, hasher: hasher, tokens: tokens,
	}
}

func (h signupHarness) input(email string) application.SignUpInput {
	return application.SignUpInput{
		Name:      fixtureSignupName,
		Email:     email,
		Password:  fixtureSignupPassword,
		LegalName: fixtureSignupLegalName,
		Document:  fixtureSignupDocument,
	}
}

func (h signupHarness) useCase(
	t *testing.T,
	mail application.Mailer,
	render application.VerificationMessageFunc,
	tokens application.OpaqueTokenGen,
) *application.SignUpUseCase {
	t.Helper()
	if render == nil {
		render = mailer.VerificationMessage
	}
	if tokens == nil {
		tokens = h.tokens
	}
	uc, err := application.NewSignUpUseCase(application.SignUpDeps{
		Transactor:    h.db,
		Hasher:        h.hasher,
		Mail:          mail,
		Tokens:        tokens,
		IDs:           &seqIDs{},
		Clock:         fixedClock{t: sessionNow},
		Render:        render,
		VerifyURLBase: fixtureVerifyURLBase,
		Logger:        slog.New(slog.NewTextHandler(h.logs, nil)),
	})
	if err != nil {
		t.Fatalf("NewSignUpUseCase: %v", err)
	}
	return uc
}

var _ application.SignupTransactor = (*signupDB)(nil)
