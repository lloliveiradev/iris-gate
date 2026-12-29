package application_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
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

// resetTokens numbers the password-reset tokens it hands out.
type resetTokens struct{ n atomic.Int64 }

func (g *resetTokens) NewOpaqueToken() (string, error) {
	return fixtureResetTokenPrefix + strconv.FormatInt(g.n.Add(1), 10), nil
}

type staticResetTokens struct {
	token string
	err   error
}

func (g staticResetTokens) NewOpaqueToken() (string, error) {
	if g.err != nil {
		return "", g.err
	}
	return g.token, nil
}

// resetDB is the in-memory store of a password-reset request. A transaction
// works on a copy of the tokens and swaps it in only on commit.
type resetDB struct {
	mu            sync.Mutex
	users         map[uuid.UUID]domain.User
	tokens        map[uuid.UUID]domain.UserToken
	commits       atomic.Int32
	inTx          atomic.Bool
	failGet       error
	failRetire    error
	failReload    error
	failCreate    error
	failCommit    error
	onBeforeTx    func(users map[uuid.UUID]domain.User)
	onAfterRetire func(users map[uuid.UUID]domain.User)
	ops           []string
}

func newResetDB() *resetDB {
	return &resetDB{
		users:  make(map[uuid.UUID]domain.User),
		tokens: make(map[uuid.UUID]domain.UserToken),
	}
}

func (db *resetDB) addUser(u domain.User) { db.users[u.ID] = u }

func (db *resetDB) addToken(t *testing.T, userID uuid.UUID, purpose domain.UserTokenPurpose, hash string, expires time.Time, used *time.Time) domain.UserToken {
	t.Helper()
	// NewUserToken refuses an expiry that is not after now. Build a valid row,
	// then move the expiry so a fixture can represent an already expired token.
	tok, err := domain.NewUserToken(uuid.New(), userID, purpose, hash, sessionNow.Add(time.Hour), sessionNow)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	tok.ExpiresAt = expires
	tok.UsedAt = used
	db.tokens[tok.ID] = tok
	return tok
}

func (db *resetDB) GetByEmail(_ context.Context, email string) (domain.User, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.failGet != nil {
		return domain.User{}, db.failGet
	}
	for _, u := range db.users {
		if strings.EqualFold(u.Email, email) {
			return u, nil
		}
	}
	return domain.User{}, domain.ErrUserNotFound
}

func (db *resetDB) InPasswordResetTx(ctx context.Context, fn func(context.Context, application.PasswordResetTx) error) error {
	return db.inTokenTx(ctx, func(work *resetTokenSnap) error {
		return fn(ctx, application.PasswordResetTx{Tokens: work})
	})
}

func (db *resetDB) InEmailVerificationTx(ctx context.Context, fn func(context.Context, application.EmailVerificationTx) error) error {
	return db.inTokenTx(ctx, func(work *resetTokenSnap) error {
		return fn(ctx, application.EmailVerificationTx{Tokens: work, Users: work})
	})
}

func (db *resetDB) inTokenTx(ctx context.Context, fn func(work *resetTokenSnap) error) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if db.onBeforeTx != nil {
		db.onBeforeTx(db.users)
	}
	db.inTx.Store(true)
	defer db.inTx.Store(false)
	work := &resetTokenSnap{
		users:         maps.Clone(db.users),
		tokens:        maps.Clone(db.tokens),
		failRetire:    db.failRetire,
		failReload:    db.failReload,
		failCreate:    db.failCreate,
		onAfterRetire: db.onAfterRetire,
		ops:           &db.ops,
	}
	if err := fn(work); err != nil {
		return fmt.Errorf("token transaction: %w", err)
	}
	if db.failCommit != nil {
		return fmt.Errorf("token transaction: %w", db.failCommit)
	}
	db.tokens = work.tokens
	db.commits.Add(1)
	return nil
}

func (db *resetDB) byHash(hash string) (domain.UserToken, bool) {
	db.mu.Lock()
	defer db.mu.Unlock()
	for _, tok := range db.tokens {
		if tok.TokenHash == hash {
			return tok, true
		}
	}
	return domain.UserToken{}, false
}

func (db *resetDB) tokensOf(userID uuid.UUID, purpose domain.UserTokenPurpose) []domain.UserToken {
	db.mu.Lock()
	defer db.mu.Unlock()
	var out []domain.UserToken
	for _, tok := range db.tokens {
		if tok.UserID == userID && tok.Purpose == purpose {
			out = append(out, tok)
		}
	}
	return out
}

type resetTokenSnap struct {
	users         map[uuid.UUID]domain.User
	tokens        map[uuid.UUID]domain.UserToken
	failRetire    error
	failReload    error
	failCreate    error
	onAfterRetire func(users map[uuid.UUID]domain.User)
	ops           *[]string
}

func (s *resetTokenSnap) RetireUnusedPasswordResets(_ context.Context, userID uuid.UUID, now time.Time) error {
	return s.retire(domain.UserTokenPasswordReset, userID, now)
}

func (s *resetTokenSnap) RetireUnusedEmailVerifications(_ context.Context, userID uuid.UUID, now time.Time) error {
	return s.retire(domain.UserTokenEmailVerification, userID, now)
}

func (s *resetTokenSnap) retire(purpose domain.UserTokenPurpose, userID uuid.UUID, now time.Time) error {
	*s.ops = append(*s.ops, "retire")
	if s.failRetire != nil {
		return s.failRetire
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", domain.ErrValidation)
	}
	for id, tok := range s.tokens {
		if tok.UserID != userID || tok.Purpose != purpose || tok.UsedAt != nil {
			continue
		}
		used := now
		tok.UsedAt = &used
		s.tokens[id] = tok
	}
	if s.onAfterRetire != nil {
		s.onAfterRetire(s.users)
	}
	return nil
}

func (s *resetTokenSnap) GetByIDForShare(_ context.Context, id uuid.UUID) (domain.User, error) {
	*s.ops = append(*s.ops, "get_user_for_share")
	if s.failReload != nil {
		return domain.User{}, s.failReload
	}
	u, ok := s.users[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

func (s *resetTokenSnap) Create(_ context.Context, token domain.UserToken) error {
	*s.ops = append(*s.ops, "create")
	if s.failCreate != nil {
		return s.failCreate
	}
	for _, existing := range s.tokens {
		if existing.TokenHash == token.TokenHash {
			return errors.New("duplicate token hash")
		}
	}
	s.tokens[token.ID] = token
	return nil
}

// credentialDB is the in-memory store of confirm and change-password. The
// token claim, the password write and the refresh revocation share one copy
// and land only when the callback returns nil.
type credentialDB struct {
	mu           sync.Mutex
	users        map[uuid.UUID]domain.User
	tokens       map[uuid.UUID]domain.UserToken
	refresh      map[uuid.UUID]domain.RefreshToken
	commits      atomic.Int32
	failGet      error
	failLock     error
	failClaim    error
	failSave     error
	failRetire   error
	failRevoke   error
	claims       []domain.UserTokenPurpose
	lockedUsers  []uuid.UUID
	ops          []string
	divergedUser uuid.UUID
	divergedHash string
}

func newCredentialDB() *credentialDB {
	return &credentialDB{
		users:   make(map[uuid.UUID]domain.User),
		tokens:  make(map[uuid.UUID]domain.UserToken),
		refresh: make(map[uuid.UUID]domain.RefreshToken),
	}
}

func (db *credentialDB) addUser(u domain.User) { db.users[u.ID] = u }

func (db *credentialDB) addToken(t *testing.T, userID uuid.UUID, purpose domain.UserTokenPurpose, plaintext string, expires time.Time, used *time.Time) domain.UserToken {
	t.Helper()
	tok, err := domain.NewUserToken(uuid.New(), userID, purpose, application.HashUserToken(plaintext), sessionNow.Add(time.Hour), sessionNow)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	tok.ExpiresAt = expires
	tok.UsedAt = used
	db.tokens[tok.ID] = tok
	return tok
}

func (db *credentialDB) addRefresh(t *testing.T, userID, familyID uuid.UUID) domain.RefreshToken {
	t.Helper()
	tok, err := domain.NewRefreshToken(domain.RefreshTokenParams{
		ID: uuid.New(), UserID: userID, FamilyID: familyID,
		Audience: domain.AudienceDashboard, MerchantID: fakeMerchantID,
		TokenHash: "fixture-refresh-hash-" + familyID.String(),
		AuthTime:  sessionNow, ExpiresAt: sessionNow.Add(fixtureRefreshTTL),
	}, sessionNow)
	if err != nil {
		t.Fatalf("refresh token: %v", err)
	}
	db.refresh[tok.ID] = tok
	return tok
}

func (db *credentialDB) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.failGet != nil {
		return domain.User{}, db.failGet
	}
	u, ok := db.users[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

func (db *credentialDB) InCredentialTx(ctx context.Context, fn func(context.Context, application.CredentialTx) error) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	snap := &credentialSnap{
		db:         db,
		users:      maps.Clone(db.users),
		tokens:     maps.Clone(db.tokens),
		refresh:    maps.Clone(db.refresh),
		failLock:   db.failLock,
		failClaim:  db.failClaim,
		failSave:   db.failSave,
		failRetire: db.failRetire,
		failRevoke: db.failRevoke,
	}
	if db.divergedUser != uuid.Nil {
		if u, ok := snap.users[db.divergedUser]; ok {
			u.PasswordHash = db.divergedHash
			snap.users[db.divergedUser] = u
		}
	}
	err := fn(ctx, application.CredentialTx{
		Tx:             db,
		Tokens:         snap,
		Users:          snap,
		RefreshTokens:  snap,
		PasswordTokens: snap,
	})
	if err != nil {
		return fmt.Errorf("credential transaction: %w", err)
	}
	db.users = snap.users
	db.tokens = snap.tokens
	db.refresh = snap.refresh
	db.commits.Add(1)
	return nil
}

func (db *credentialDB) user(id uuid.UUID) (domain.User, bool) {
	db.mu.Lock()
	defer db.mu.Unlock()
	u, ok := db.users[id]
	return u, ok
}

func (db *credentialDB) tokenByPlaintext(plaintext string) (domain.UserToken, bool) {
	db.mu.Lock()
	defer db.mu.Unlock()
	hash := application.HashUserToken(plaintext)
	for _, tok := range db.tokens {
		if tok.TokenHash == hash {
			return tok, true
		}
	}
	return domain.UserToken{}, false
}

func (db *credentialDB) refreshOf(userID uuid.UUID) []domain.RefreshToken {
	db.mu.Lock()
	defer db.mu.Unlock()
	var out []domain.RefreshToken
	for _, tok := range db.refresh {
		if tok.UserID == userID {
			out = append(out, tok)
		}
	}
	return out
}

type credentialSnap struct {
	db         *credentialDB
	users      map[uuid.UUID]domain.User
	tokens     map[uuid.UUID]domain.UserToken
	refresh    map[uuid.UUID]domain.RefreshToken
	failLock   error
	failClaim  error
	failSave   error
	failRetire error
	failRevoke error
}

func (s *credentialSnap) LockPasswordTokensByHash(_ context.Context, tokenHash string) error {
	s.db.ops = append(s.db.ops, "lock")
	if s.failLock != nil {
		return s.failLock
	}
	for _, tok := range s.tokens {
		if tok.TokenHash != tokenHash {
			continue
		}
		if tok.Purpose != domain.UserTokenPasswordReset && tok.Purpose != domain.UserTokenPasswordSetup {
			continue
		}
		s.db.lockedUsers = append(s.db.lockedUsers, tok.UserID)
		return nil
	}
	return application.ErrPasswordTokenInvalid
}

func (s *credentialSnap) Claim(_ context.Context, tx application.Tx, purpose domain.UserTokenPurpose, tokenHash string, now time.Time) (domain.UserToken, error) {
	s.db.ops = append(s.db.ops, "claim")
	s.db.claims = append(s.db.claims, purpose)
	if tx != s.db {
		return domain.UserToken{}, application.ErrCredentialTxRequired
	}
	if s.failClaim != nil {
		return domain.UserToken{}, s.failClaim
	}
	for id, tok := range s.tokens {
		if tok.TokenHash != tokenHash || tok.Purpose != purpose {
			continue
		}
		if tok.UsedAt != nil || !now.Before(tok.ExpiresAt) {
			return domain.UserToken{}, domain.ErrInvalidCredentials
		}
		used := now
		tok.UsedAt = &used
		s.tokens[id] = tok
		return tok, nil
	}
	return domain.UserToken{}, domain.ErrInvalidCredentials
}

func (s *credentialSnap) ReplacePassword(_ context.Context, tx application.Tx, userID uuid.UUID, currentHash, newHash string, changedAt time.Time) error {
	s.db.ops = append(s.db.ops, "save")
	if tx != s.db {
		return application.ErrCredentialTxRequired
	}
	if s.failSave != nil {
		return s.failSave
	}
	u, ok := s.users[userID]
	if !ok || u.PasswordHash != currentHash || u.Status != domain.UserActive {
		return application.ErrPasswordNotCurrent
	}
	if err := u.ChangePassword(newHash, changedAt); err != nil {
		return err
	}
	s.users[userID] = u
	return nil
}

func (s *credentialSnap) RetireUnusedPasswordTokens(_ context.Context, userID uuid.UUID, now time.Time) error {
	s.db.ops = append(s.db.ops, "retire")
	if s.failRetire != nil {
		return s.failRetire
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", domain.ErrValidation)
	}
	if userID == uuid.Nil {
		return fmt.Errorf("%w: user_id required", domain.ErrValidation)
	}
	for id, tok := range s.tokens {
		if tok.UserID != userID || tok.UsedAt != nil {
			continue
		}
		if tok.Purpose != domain.UserTokenPasswordReset && tok.Purpose != domain.UserTokenPasswordSetup {
			continue
		}
		used := now
		tok.UsedAt = &used
		s.tokens[id] = tok
	}
	return nil
}

func (s *credentialSnap) SavePassword(_ context.Context, tx application.Tx, userID uuid.UUID, passwordHash string, changedAt time.Time) error {
	s.db.ops = append(s.db.ops, "save")
	if tx != s.db {
		return application.ErrCredentialTxRequired
	}
	if s.failSave != nil {
		return s.failSave
	}
	u, ok := s.users[userID]
	if !ok {
		return domain.ErrUserNotFound
	}
	if err := u.ChangePassword(passwordHash, changedAt); err != nil {
		return err
	}
	s.users[userID] = u
	return nil
}

func (s *credentialSnap) MarkEmailVerified(context.Context, application.Tx, uuid.UUID, time.Time) error {
	return errors.New("password change does not verify email")
}

func (s *credentialSnap) RevokeAllByUser(_ context.Context, userID uuid.UUID, at time.Time) error {
	s.db.ops = append(s.db.ops, "revoke")
	if s.failRevoke != nil {
		return s.failRevoke
	}
	if at.IsZero() {
		return fmt.Errorf("%w: now required", domain.ErrValidation)
	}
	for id, tok := range s.refresh {
		if tok.UserID != userID || tok.RevokedAt != nil {
			continue
		}
		revoked := at
		tok.RevokedAt = &revoked
		s.refresh[id] = tok
	}
	return nil
}

func (s *credentialSnap) RevokeFamily(context.Context, uuid.UUID, uuid.UUID, time.Time) error {
	return errors.New("password change revokes every family")
}

// commitGate refuses to send while the reset transaction is open or before it
// commits, and records that refusal for the test.
type commitGate struct {
	db    *resetDB
	inner application.Mailer
	early atomic.Bool
}

func (m *commitGate) Send(ctx context.Context, msg application.Message) error {
	if m.db.inTx.Load() || m.db.commits.Load() == 0 {
		m.early.Store(true)
		return errors.New("mail before commit")
	}
	return m.inner.Send(ctx, msg)
}

type resetHarness struct {
	db     *resetDB
	uc     *application.RequestPasswordResetUseCase
	mail   *application.FakeMailer
	gate   *commitGate
	hasher *phcHasher
	tokens *resetTokens
	logs   *safeLog
}

func newResetHarness(t *testing.T) *resetHarness {
	t.Helper()
	db := newResetDB()
	mail := application.NewFakeMailer()
	h := &resetHarness{
		db:     db,
		mail:   mail,
		gate:   &commitGate{db: db, inner: mail},
		hasher: &phcHasher{},
		tokens: &resetTokens{},
		logs:   &safeLog{},
	}
	h.uc = h.useCase(t, h.gate, mailer.PasswordResetMessage, h.tokens)
	return h
}

func (h *resetHarness) useCase(t *testing.T, mail application.Mailer, render application.PasswordResetMessageFunc, tokens application.OpaqueTokenGen) *application.RequestPasswordResetUseCase {
	t.Helper()
	uc, err := application.NewRequestPasswordResetUseCase(application.RequestPasswordResetDeps{
		Users:        h.db,
		Tx:           h.db,
		Hasher:       h.hasher,
		Mail:         mail,
		Tokens:       tokens,
		IDs:          &seqIDs{},
		Clock:        fixedClock{t: sessionNow},
		Render:       render,
		ResetURLBase: fixtureResetURLBase,
		Logger:       slog.New(slog.NewTextHandler(h.logs, nil)),
	})
	if err != nil {
		t.Fatalf("NewRequestPasswordResetUseCase: %v", err)
	}
	return uc
}

func mustVerifiedUser(t *testing.T, id uuid.UUID, email string) domain.User {
	t.Helper()
	u, err := domain.NewUser(id, email, sessionNow)
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	verified := sessionNow
	u.EmailVerifiedAt = &verified
	return u
}

func withPassword(t *testing.T, u domain.User, password string) domain.User {
	t.Helper()
	if err := u.ChangePassword(phcDigest(password), sessionNow); err != nil {
		t.Fatalf("password: %v", err)
	}
	return u
}

func assertNoSecrets(t *testing.T, text string, secrets []string) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("text contains %q: %s", secret, text)
		}
	}
}

var (
	_ application.PasswordResetTransactor     = (*resetDB)(nil)
	_ application.PasswordResetTokenStore     = (*resetTokenSnap)(nil)
	_ application.UserByEmail                 = (*resetDB)(nil)
	_ application.EmailVerificationTransactor = (*resetDB)(nil)
	_ application.EmailVerificationTokenStore = (*resetTokenSnap)(nil)
	_ application.EmailVerificationUserReader = (*resetTokenSnap)(nil)
	_ application.CredentialTransactor        = (*credentialDB)(nil)
	_ application.UserTokenClaimer            = (*credentialSnap)(nil)
	_ application.UserCredentialStore         = (*credentialSnap)(nil)
	_ application.RefreshTokenFamilyRevoker   = (*credentialSnap)(nil)
	_ application.UserByID                    = (*credentialDB)(nil)
	_ application.PasswordTokenRetirer        = (*credentialSnap)(nil)
)

// safeLog is a writer the reset mail goroutine and the test can share.
type safeLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeLog) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeLog) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (s *safeLog) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Len()
}
