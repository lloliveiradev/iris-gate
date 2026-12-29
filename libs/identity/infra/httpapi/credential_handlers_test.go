package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
)

// Named fake fixtures for the credential HTTP handler tests. None is a real
// credential, key, password, token or email.
const (
	credentialFixtureName            = "Ada Lovelace"
	credentialFixtureLegalName       = "Analytical Engines LTDA"
	credentialFixtureDocument        = "12345678000199"
	credentialFixtureOtherDocument   = "98765432000111"
	credentialFixtureEmail           = "ada.signup@example.test"
	credentialFixtureExistingEmail   = "member.cred@example.test"
	credentialFixturePlatformEmail   = "staff.cred@example.test"
	credentialFixtureUnknownEmail    = "unknown.cred@example.test"
	credentialFixtureDisabledEmail   = "disabled.cred@example.test"
	credentialFixtureUnverifiedEmail = "unverified.cred@example.test"
	credentialFixtureBadEmail        = "not-an-email"
	credentialFixturePassword        = "fixture-cred-password-01"
	credentialFixtureNewPassword     = "fixture-cred-password-02"
	credentialFixtureWrongPassword   = "fixture-cred-password-wrong"
	credentialFixtureShortPassword   = "short-pass"
	credentialFixtureVerifyBase      = "https://app.example.test/en/verify-email"
	credentialFixtureResetBase       = "https://app.example.test/en/password-reset"
	credentialFixtureTokenPrefix     = "fixture-cred-token-"
	credentialFixtureUnknownToken    = "fixture-unknown-user-token-0001"
	credentialFixtureExpiredReset    = "fixture-expired-reset-token-001"
	credentialFixtureExpiredSetup    = "fixture-expired-setup-token-001"
	credentialFixtureUsedReset       = "fixture-used-reset-token-000001"
	credentialFixtureUsedSetup       = "fixture-used-setup-token-000001"
	credentialFixtureValidSetup      = "fixture-valid-setup-token-00001"
	credentialFixtureExpiredVerify   = "fixture-expired-verify-tok-0001"
	credentialFixtureUsedVerify      = "fixture-used-verify-token-00001"
	credentialFixtureAPIKeyPrefix    = "pfxcredapikey001" // gitleaks:allow fixture: not a real API key
	credentialFixtureAPIKeySecret    = "fixture-cred-api-key-secret"
	credentialFixturePubKeyPrefix    = "pfxcredpubkey001" // gitleaks:allow fixture: not a real API key
	credentialFixtureKID             = "fixture-cred-kid-active"
	credentialFixtureSessionID       = "fixture-cred-session-0001"

	credentialCodeValidationError    = "validation_error"
	credentialCodeTokenInvalid       = "token_invalid"
	credentialCodeEmailAlreadyExists = "email_already_exists"
	credentialCodeDocAlreadyExists   = "document_already_exists"
	credentialCodeInvalidCredentials = "invalid_credentials"
	credentialCodeMissingCredentials = "missing_credentials"
	credentialCodeInvalidToken       = "invalid_token"
	credentialCodeInsufficientScope  = "insufficient_scope"
	credentialCodeInternal           = "internal"
	credentialJSONContentType        = "application/json"
	credentialProblemContentType     = "application/problem+json"
	credentialMaxBodyBytes           = 4 << 10
	credentialAsyncWait              = 2 * time.Second
	credentialArgon2idFixturePrefix  = "$argon2id$fixture$"
)

var (
	credentialTestNow    = time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	errCredentialBroken  = errors.New("credential store unavailable")
	errCredentialMailBad = errors.New("smtp transport down")
)

// ---------- isolated fakes (all credential-prefixed) ----------

type credentialPHCHasher struct {
	hashCalls *atomic.Int64
}

func (h credentialPHCHasher) Hash(secret string) (string, error) {
	if h.hashCalls != nil {
		h.hashCalls.Add(1)
	}
	sum := sha256.Sum256([]byte(secret))
	return credentialArgon2idFixturePrefix + hex.EncodeToString(sum[:]), nil
}

func (credentialPHCHasher) Verify(secret, hash string) (bool, error) {
	got, _ := (credentialPHCHasher{}).Hash(secret)
	return got == hash, nil
}

type credentialSeqTokens struct {
	mu sync.Mutex
	n  int
}

func (g *credentialSeqTokens) NewOpaqueToken() (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	return fmt.Sprintf("%s%06d", credentialFixtureTokenPrefix, g.n), nil
}

type credentialClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *credentialClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

type credentialSafeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *credentialSafeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *credentialSafeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type credentialMemoryStore struct {
	mu            sync.Mutex
	users         map[uuid.UUID]domain.User
	merchants     map[uuid.UUID]domain.Merchant
	memberships   map[credentialMembershipKey]domain.Membership
	staff         map[uuid.UUID]domain.PlatformStaff
	userTokens    map[string]domain.UserToken
	refreshTokens map[uuid.UUID]domain.RefreshToken

	failSignup      error
	failVerifyClaim error
	failResetLookup error
	failConfirm     error
	failChange      error
	changeCalls     atomic.Int64
	signupCalls     atomic.Int64
}

type credentialMembershipKey struct {
	merchantID uuid.UUID
	userID     uuid.UUID
}

func newCredentialMemoryStore() *credentialMemoryStore {
	return &credentialMemoryStore{
		users:         make(map[uuid.UUID]domain.User),
		merchants:     make(map[uuid.UUID]domain.Merchant),
		memberships:   make(map[credentialMembershipKey]domain.Membership),
		staff:         make(map[uuid.UUID]domain.PlatformStaff),
		userTokens:    make(map[string]domain.UserToken),
		refreshTokens: make(map[uuid.UUID]domain.RefreshToken),
	}
}

func credentialUserTokenKey(purpose domain.UserTokenPurpose, hash string) string {
	return string(purpose) + "\x00" + hash
}

func (s *credentialMemoryStore) seedUserToken(t *testing.T, userID uuid.UUID, purpose domain.UserTokenPurpose, raw string, expiresAt time.Time, usedAt *time.Time) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	tok := domain.UserToken{
		ID:        uuid.New(),
		UserID:    userID,
		Purpose:   purpose,
		TokenHash: application.HashUserToken(raw),
		ExpiresAt: expiresAt,
		UsedAt:    usedAt,
		CreatedAt: credentialTestNow.Add(-time.Hour),
	}
	s.userTokens[credentialUserTokenKey(purpose, tok.TokenHash)] = tok
}

func (s *credentialMemoryStore) seedRefresh(userID uuid.UUID) uuid.UUID {
	s.mu.Lock()
	defer s.mu.Unlock()
	familyID := uuid.New()
	id := uuid.New()
	s.refreshTokens[id] = domain.RefreshToken{
		ID:        id,
		UserID:    userID,
		FamilyID:  familyID,
		TokenHash: application.HashRefreshToken(id.String()),
		ExpiresAt: credentialTestNow.Add(24 * time.Hour),
		CreatedAt: credentialTestNow,
	}
	return familyID
}

func (s *credentialMemoryStore) allRefreshRevoked(userID uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	for _, rt := range s.refreshTokens {
		if rt.UserID != userID {
			continue
		}
		found = true
		if rt.RevokedAt == nil {
			return false
		}
	}
	return found
}

func (s *credentialMemoryStore) anyRefreshRevoked(userID uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rt := range s.refreshTokens {
		if rt.UserID == userID && rt.RevokedAt != nil {
			return true
		}
	}
	return false
}

func (s *credentialMemoryStore) userByID(id uuid.UUID) (domain.User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	return u, ok
}

func (s *credentialMemoryStore) tokenUsed(purpose domain.UserTokenPurpose, raw string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok, ok := s.userTokens[credentialUserTokenKey(purpose, application.HashUserToken(raw))]
	return ok && tok.UsedAt != nil
}

// --- direct read ports ---

type credentialUsersRepo struct{ s *credentialMemoryStore }

func (r credentialUsersRepo) Create(_ context.Context, u domain.User) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	for _, existing := range r.s.users {
		if strings.EqualFold(existing.Email, u.Email) {
			return domain.ErrUserEmailExists
		}
	}
	r.s.users[u.ID] = u
	return nil
}

func (r credentialUsersRepo) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	u, ok := r.s.users[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

func (r credentialUsersRepo) GetByEmail(_ context.Context, email string) (domain.User, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if r.s.failResetLookup != nil {
		return domain.User{}, r.s.failResetLookup
	}
	for _, u := range r.s.users {
		if strings.EqualFold(u.Email, email) {
			return u, nil
		}
	}
	return domain.User{}, domain.ErrUserNotFound
}

type credentialChangeUsersRepo struct{ s *credentialMemoryStore }

func (r credentialChangeUsersRepo) GetByID(_ context.Context, id uuid.UUID) (domain.User, error) {
	r.s.changeCalls.Add(1)
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if r.s.failChange != nil {
		return domain.User{}, r.s.failChange
	}
	u, ok := r.s.users[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return u, nil
}

type credentialMembershipsRepo struct{ s *credentialMemoryStore }

func (r credentialMembershipsRepo) Create(_ context.Context, m domain.Membership) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.memberships[credentialMembershipKey{m.MerchantID, m.UserID}] = m
	return nil
}

func (r credentialMembershipsRepo) Get(_ context.Context, merchantID, userID uuid.UUID) (domain.Membership, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	m, ok := r.s.memberships[credentialMembershipKey{merchantID, userID}]
	if !ok {
		return domain.Membership{}, domain.ErrMembershipNotFound
	}
	return m, nil
}

func (r credentialMembershipsRepo) ListActiveByMerchant(context.Context, uuid.UUID) ([]domain.Membership, error) {
	return nil, nil
}

func (r credentialMembershipsRepo) ListActiveByUser(context.Context, uuid.UUID) ([]domain.Membership, error) {
	return nil, nil
}

type credentialStaffRepo struct{ s *credentialMemoryStore }

func (r credentialStaffRepo) Create(_ context.Context, st domain.PlatformStaff) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.staff[st.UserID] = st
	return nil
}

func (r credentialStaffRepo) GetByUserID(_ context.Context, userID uuid.UUID) (domain.PlatformStaff, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	st, ok := r.s.staff[userID]
	if !ok {
		return domain.PlatformStaff{}, domain.ErrPlatformStaffNotFound
	}
	return st, nil
}

type credentialMerchantsRepo struct{ s *credentialMemoryStore }

func (r credentialMerchantsRepo) Create(_ context.Context, m domain.Merchant) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	for _, existing := range r.s.merchants {
		if existing.Document == m.Document {
			return domain.ErrDocumentExists
		}
	}
	r.s.merchants[m.ID] = m
	return nil
}

func (r credentialMerchantsRepo) GetByID(_ context.Context, id uuid.UUID) (domain.Merchant, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	m, ok := r.s.merchants[id]
	if !ok {
		return domain.Merchant{}, domain.ErrMerchantNotFound
	}
	return m, nil
}

func (r credentialMerchantsRepo) GetByDocument(_ context.Context, doc string) (domain.Merchant, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	for _, m := range r.s.merchants {
		if m.Document == doc {
			return m, nil
		}
	}
	return domain.Merchant{}, domain.ErrMerchantNotFound
}

// --- transactional fakes ---

type credentialSignupSnap struct {
	users       map[uuid.UUID]domain.User
	merchants   map[uuid.UUID]domain.Merchant
	memberships map[credentialMembershipKey]domain.Membership
	userTokens  map[string]domain.UserToken
}

func (s *credentialSignupSnap) CreateUser(_ context.Context, u domain.User) error {
	for _, existing := range s.users {
		if strings.EqualFold(existing.Email, u.Email) {
			return domain.ErrUserEmailExists
		}
	}
	s.users[u.ID] = u
	return nil
}

type credentialSignupUsers struct{ snap *credentialSignupSnap }

func (w credentialSignupUsers) Create(ctx context.Context, u domain.User) error {
	return w.snap.CreateUser(ctx, u)
}

type credentialSignupMerchants struct{ snap *credentialSignupSnap }

func (w credentialSignupMerchants) Create(_ context.Context, m domain.Merchant) error {
	for _, existing := range w.snap.merchants {
		if existing.Document == m.Document {
			return domain.ErrDocumentExists
		}
	}
	w.snap.merchants[m.ID] = m
	return nil
}

type credentialSignupMemberships struct{ snap *credentialSignupSnap }

func (w credentialSignupMemberships) Create(_ context.Context, m domain.Membership) error {
	w.snap.memberships[credentialMembershipKey{m.MerchantID, m.UserID}] = m
	return nil
}

type credentialSignupTokens struct{ snap *credentialSignupSnap }

func (w credentialSignupTokens) Create(_ context.Context, t domain.UserToken) error {
	w.snap.userTokens[credentialUserTokenKey(t.Purpose, t.TokenHash)] = t
	return nil
}

func (s *credentialMemoryStore) InSignupTx(ctx context.Context, fn func(context.Context, application.SignupTx) error) error {
	s.signupCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSignup != nil {
		return s.failSignup
	}
	snap := &credentialSignupSnap{
		users:       maps.Clone(s.users),
		merchants:   maps.Clone(s.merchants),
		memberships: maps.Clone(s.memberships),
		userTokens:  maps.Clone(s.userTokens),
	}
	if err := fn(ctx, application.SignupTx{
		Users:       credentialSignupUsers{snap: snap},
		Merchants:   credentialSignupMerchants{snap: snap},
		Memberships: credentialSignupMemberships{snap: snap},
		Tokens:      credentialSignupTokens{snap: snap},
	}); err != nil {
		return err
	}
	s.users = snap.users
	s.merchants = snap.merchants
	s.memberships = snap.memberships
	s.userTokens = snap.userTokens
	return nil
}

type credentialResetTxTokens struct {
	tokens map[string]domain.UserToken
}

func (w *credentialResetTxTokens) RetireUnusedPasswordResets(_ context.Context, userID uuid.UUID, now time.Time) error {
	return w.retire(domain.UserTokenPasswordReset, userID, now)
}

func (w *credentialResetTxTokens) RetireUnusedEmailVerifications(_ context.Context, userID uuid.UUID, now time.Time) error {
	return w.retire(domain.UserTokenEmailVerification, userID, now)
}

func (w *credentialResetTxTokens) retire(purpose domain.UserTokenPurpose, userID uuid.UUID, now time.Time) error {
	for k, tok := range w.tokens {
		if tok.UserID == userID && tok.Purpose == purpose && tok.UsedAt == nil {
			used := now
			tok.UsedAt = &used
			w.tokens[k] = tok
		}
	}
	return nil
}

func (w *credentialResetTxTokens) Create(_ context.Context, tok domain.UserToken) error {
	w.tokens[credentialUserTokenKey(tok.Purpose, tok.TokenHash)] = tok
	return nil
}

func (s *credentialMemoryStore) InPasswordResetTx(ctx context.Context, fn func(context.Context, application.PasswordResetTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	work := &credentialResetTxTokens{tokens: maps.Clone(s.userTokens)}
	if err := fn(ctx, application.PasswordResetTx{Tokens: work}); err != nil {
		return err
	}
	s.userTokens = work.tokens
	return nil
}

type credentialEmailVerifyUsers struct {
	users map[uuid.UUID]domain.User
}

func (u credentialEmailVerifyUsers) GetByIDForShare(_ context.Context, id uuid.UUID) (domain.User, error) {
	user, ok := u.users[id]
	if !ok {
		return domain.User{}, domain.ErrUserNotFound
	}
	return user, nil
}

func (s *credentialMemoryStore) InEmailVerificationTx(ctx context.Context, fn func(context.Context, application.EmailVerificationTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	work := &credentialResetTxTokens{tokens: maps.Clone(s.userTokens)}
	if err := fn(ctx, application.EmailVerificationTx{
		Tokens: work,
		Users:  credentialEmailVerifyUsers{users: maps.Clone(s.users)},
	}); err != nil {
		return err
	}
	s.userTokens = work.tokens
	return nil
}

type credentialTxSnap struct {
	users         map[uuid.UUID]domain.User
	userTokens    map[string]domain.UserToken
	refreshTokens map[uuid.UUID]domain.RefreshToken
	failVerify    error
	failConfirm   error
}

func (tx *credentialTxSnap) Claim(_ context.Context, _ application.Tx, purpose domain.UserTokenPurpose, tokenHash string, now time.Time) (domain.UserToken, error) {
	if purpose == domain.UserTokenEmailVerification && tx.failVerify != nil {
		return domain.UserToken{}, tx.failVerify
	}
	if (purpose == domain.UserTokenPasswordReset || purpose == domain.UserTokenPasswordSetup) && tx.failConfirm != nil {
		return domain.UserToken{}, tx.failConfirm
	}
	k := credentialUserTokenKey(purpose, tokenHash)
	tok, ok := tx.userTokens[k]
	if !ok || tok.UsedAt != nil || !now.Before(tok.ExpiresAt) {
		return domain.UserToken{}, domain.ErrInvalidCredentials
	}
	used := now
	tok.UsedAt = &used
	tx.userTokens[k] = tok
	return tok, nil
}

func (tx *credentialTxSnap) SavePassword(_ context.Context, _ application.Tx, userID uuid.UUID, passwordHash string, changedAt time.Time) error {
	u, ok := tx.users[userID]
	if !ok {
		return domain.ErrUserNotFound
	}
	if err := u.ChangePassword(passwordHash, changedAt); err != nil {
		return err
	}
	tx.users[userID] = u
	return nil
}

func (tx *credentialTxSnap) ReplacePassword(_ context.Context, _ application.Tx, userID uuid.UUID, currentHash, newHash string, changedAt time.Time) error {
	u, ok := tx.users[userID]
	if !ok || u.Status != domain.UserActive || u.PasswordHash != currentHash {
		return application.ErrPasswordNotCurrent
	}
	if err := u.ChangePassword(newHash, changedAt); err != nil {
		return err
	}
	tx.users[userID] = u
	return nil
}

func (tx *credentialTxSnap) MarkEmailVerified(_ context.Context, _ application.Tx, userID uuid.UUID, verifiedAt time.Time) error {
	u, ok := tx.users[userID]
	if !ok {
		return domain.ErrUserNotFound
	}
	if err := u.VerifyEmail(verifiedAt); err != nil {
		return err
	}
	tx.users[userID] = u
	return nil
}

func (tx *credentialTxSnap) RevokeFamily(_ context.Context, userID, familyID uuid.UUID, at time.Time) error {
	for id, rt := range tx.refreshTokens {
		if rt.UserID == userID && rt.FamilyID == familyID && rt.RevokedAt == nil {
			revoked := at
			rt.RevokedAt = &revoked
			tx.refreshTokens[id] = rt
		}
	}
	return nil
}

func (tx *credentialTxSnap) RevokeAllByUser(_ context.Context, userID uuid.UUID, at time.Time) error {
	for id, rt := range tx.refreshTokens {
		if rt.UserID == userID && rt.RevokedAt == nil {
			revoked := at
			rt.RevokedAt = &revoked
			tx.refreshTokens[id] = rt
		}
	}
	return nil
}

func (tx *credentialTxSnap) LockPasswordTokensByHash(_ context.Context, tokenHash string) error {
	if tx.failConfirm != nil {
		return tx.failConfirm
	}
	for _, purpose := range []domain.UserTokenPurpose{domain.UserTokenPasswordReset, domain.UserTokenPasswordSetup} {
		if _, ok := tx.userTokens[credentialUserTokenKey(purpose, tokenHash)]; ok {
			return nil
		}
	}
	return application.ErrPasswordTokenInvalid
}

func (tx *credentialTxSnap) RetireUnusedPasswordTokens(_ context.Context, userID uuid.UUID, now time.Time) error {
	for k, tok := range tx.userTokens {
		if tok.UserID == userID && (tok.Purpose == domain.UserTokenPasswordReset || tok.Purpose == domain.UserTokenPasswordSetup) && tok.UsedAt == nil {
			used := now
			tok.UsedAt = &used
			tx.userTokens[k] = tok
		}
	}
	return nil
}

func (s *credentialMemoryStore) InCredentialTx(ctx context.Context, fn func(context.Context, application.CredentialTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := &credentialTxSnap{
		users:         maps.Clone(s.users),
		userTokens:    maps.Clone(s.userTokens),
		refreshTokens: maps.Clone(s.refreshTokens),
		failVerify:    s.failVerifyClaim,
		failConfirm:   s.failConfirm,
	}
	if err := fn(ctx, application.CredentialTx{
		Tx:             snap,
		Tokens:         snap,
		Users:          snap,
		RefreshTokens:  snap,
		PasswordTokens: snap,
	}); err != nil {
		return err
	}
	s.users = snap.users
	s.userTokens = snap.userTokens
	s.refreshTokens = snap.refreshTokens
	return nil
}

// ---------- test world ----------

type credentialWorld struct {
	router              http.Handler
	store               *credentialMemoryStore
	mail                *application.FakeMailer
	logs                *credentialSafeBuffer
	issuer              *tokens.Issuer
	signupHashCalls     atomic.Int64
	userID              uuid.UUID
	otherUserID         uuid.UUID
	platformUserID      uuid.UUID
	merchantActiveID    uuid.UUID
	merchantPendingID   uuid.UUID
	merchantSuspendedID uuid.UUID
	dashboardToken      string
	pendingDashToken    string
	suspendedDashToken  string
	platformToken       string
	secretAPIKey        string
	publishableAPIKey   string
}

func newCredentialWorld(t *testing.T, customLogger *slog.Logger) *credentialWorld {
	t.Helper()
	return newCredentialWorldWithLimits(t, customLogger, unlimitedRateLimits())
}

func newCredentialWorldWithLimits(t *testing.T, customLogger *slog.Logger, limits httpapi.RateLimits) *credentialWorld {
	t.Helper()

	clock := &credentialClock{t: credentialTestNow}
	activeKey := newSigningKey(t, credentialFixtureKID, nil)
	keySet, err := tokens.ParseKeySet(signingKeysJSON(t, activeKey), credentialFixtureKID, clock.Now())
	if err != nil {
		t.Fatalf("ParseKeySet: %v", err)
	}
	issuer := tokens.NewIssuer(keySet, tokens.WithClock(clock.Now))
	verifier := tokens.NewVerifier(keySet, tokens.WithClock(clock.Now))

	hasher := credentialPHCHasher{}
	pwHash, err := hasher.Hash(credentialFixturePassword)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	keyHash, err := hasher.Hash(credentialFixtureAPIKeySecret)
	if err != nil {
		t.Fatalf("hash api key: %v", err)
	}

	store := newCredentialMemoryStore()
	verifiedAt := credentialTestNow.Add(-time.Hour)

	w := &credentialWorld{
		store:               store,
		mail:                application.NewFakeMailer(),
		logs:                &credentialSafeBuffer{},
		issuer:              issuer,
		userID:              uuid.New(),
		otherUserID:         uuid.New(),
		platformUserID:      uuid.New(),
		merchantActiveID:    uuid.New(),
		merchantPendingID:   uuid.New(),
		merchantSuspendedID: uuid.New(),
		secretAPIKey:        domain.FormatToken(credentialFixtureAPIKeyPrefix, credentialFixtureAPIKeySecret),
		publishableAPIKey:   domain.PublishableTokenScheme + "_" + credentialFixturePubKeyPrefix,
	}

	store.merchants[w.merchantActiveID] = domain.Merchant{
		ID: w.merchantActiveID, LegalName: "Active Cred Co", Document: credentialFixtureOtherDocument,
		ContactEmail: credentialFixtureExistingEmail, Status: domain.MerchantActive, CreatedAt: credentialTestNow,
	}
	store.merchants[w.merchantPendingID] = domain.Merchant{
		ID: w.merchantPendingID, LegalName: "Pending Cred Co", Document: "22222222000100",
		ContactEmail: credentialFixtureExistingEmail, Status: domain.MerchantPending, CreatedAt: credentialTestNow,
	}
	store.merchants[w.merchantSuspendedID] = domain.Merchant{
		ID: w.merchantSuspendedID, LegalName: "Suspended Cred Co", Document: "33333333000100",
		ContactEmail: credentialFixtureExistingEmail, Status: domain.MerchantSuspended, CreatedAt: credentialTestNow,
	}

	disabledID := uuid.New()
	unverifiedID := uuid.New()
	store.users[w.userID] = domain.User{
		ID: w.userID, Email: credentialFixtureExistingEmail, Name: "Member Cred",
		Status: domain.UserActive, PasswordHash: pwHash, EmailVerifiedAt: &verifiedAt,
	}
	store.users[w.otherUserID] = domain.User{
		ID: w.otherUserID, Email: "other.cred@example.test", Name: "Other Cred",
		Status: domain.UserActive, PasswordHash: pwHash, EmailVerifiedAt: &verifiedAt,
	}
	store.users[w.platformUserID] = domain.User{
		ID: w.platformUserID, Email: credentialFixturePlatformEmail, Name: "Platform Cred",
		Status: domain.UserActive, PasswordHash: pwHash, EmailVerifiedAt: &verifiedAt,
	}
	store.users[disabledID] = domain.User{
		ID: disabledID, Email: credentialFixtureDisabledEmail, Name: "Disabled Cred",
		Status: domain.UserDisabled, PasswordHash: pwHash, EmailVerifiedAt: &verifiedAt,
	}
	store.users[unverifiedID] = domain.User{
		ID: unverifiedID, Email: credentialFixtureUnverifiedEmail, Name: "Unverified Cred",
		Status: domain.UserActive, PasswordHash: pwHash, EmailVerifiedAt: nil,
	}

	store.memberships[credentialMembershipKey{w.merchantActiveID, w.userID}] = domain.Membership{
		MerchantID: w.merchantActiveID, UserID: w.userID, Role: domain.RoleOwner, Status: domain.MembershipActive,
	}
	store.memberships[credentialMembershipKey{w.merchantPendingID, w.userID}] = domain.Membership{
		MerchantID: w.merchantPendingID, UserID: w.userID, Role: domain.RoleOwner, Status: domain.MembershipActive,
	}
	store.memberships[credentialMembershipKey{w.merchantSuspendedID, w.userID}] = domain.Membership{
		MerchantID: w.merchantSuspendedID, UserID: w.userID, Role: domain.RoleOwner, Status: domain.MembershipActive,
	}
	store.staff[w.platformUserID] = domain.PlatformStaff{UserID: w.platformUserID, Role: domain.PlatformAdmin}

	w.dashboardToken = credentialIssueJWT(t, issuer, tokens.Claims{
		Subject: w.userID.String(), Audience: tokens.AudienceDashboard,
		MerchantID: w.merchantActiveID.String(), Role: string(domain.RoleOwner),
		SessionID: credentialFixtureSessionID, AuthTime: credentialTestNow,
	})
	w.pendingDashToken = credentialIssueJWT(t, issuer, tokens.Claims{
		Subject: w.userID.String(), Audience: tokens.AudienceDashboard,
		MerchantID: w.merchantPendingID.String(), Role: string(domain.RoleOwner),
		SessionID: credentialFixtureSessionID, AuthTime: credentialTestNow,
	})
	w.suspendedDashToken = credentialIssueJWT(t, issuer, tokens.Claims{
		Subject: w.userID.String(), Audience: tokens.AudienceDashboard,
		MerchantID: w.merchantSuspendedID.String(), Role: string(domain.RoleOwner),
		SessionID: credentialFixtureSessionID, AuthTime: credentialTestNow,
	})
	w.platformToken = credentialIssueJWT(t, issuer, tokens.Claims{
		Subject: w.platformUserID.String(), Audience: tokens.AudiencePlatform,
		Role:      string(domain.PlatformAdmin),
		SessionID: credentialFixtureSessionID, AuthTime: credentialTestNow,
	})

	apiKeys := newFakeAPIKeyRepo()
	if err := apiKeys.Create(context.Background(), domain.APIKey{
		ID: uuid.New(), MerchantID: w.merchantActiveID, Kind: domain.APIKeySecret,
		Prefix: credentialFixtureAPIKeyPrefix, Hash: keyHash, Status: domain.APIKeyActive,
	}); err != nil {
		t.Fatalf("seed secret api key: %v", err)
	}
	if err := apiKeys.Create(context.Background(), domain.APIKey{
		ID: uuid.New(), MerchantID: w.merchantActiveID, Kind: domain.APIKeyPublishable,
		Prefix: credentialFixturePubKeyPrefix, Status: domain.APIKeyActive,
	}); err != nil {
		t.Fatalf("seed publishable api key: %v", err)
	}

	logger := customLogger
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}

	usersRepo := credentialUsersRepo{s: store}
	membershipsRepo := credentialMembershipsRepo{s: store}
	staffRepo := credentialStaffRepo{s: store}
	merchantsRepo := credentialMerchantsRepo{s: store}
	tokenSource := &credentialSeqTokens{}

	signUpUC, err := application.NewSignUpUseCase(application.SignUpDeps{
		Transactor:    store,
		Hasher:        credentialPHCHasher{hashCalls: &w.signupHashCalls},
		Mail:          w.mail,
		Tokens:        tokenSource,
		IDs:           application.UUIDGen{},
		Clock:         clock,
		Render:        mailer.VerificationMessage,
		VerifyURLBase: credentialFixtureVerifyBase,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("NewSignUpUseCase: %v", err)
	}
	verifyEmailUC, err := application.NewVerifyEmailUseCase(application.VerifyEmailDeps{
		Transactor: store,
		Clock:      clock,
	})
	if err != nil {
		t.Fatalf("NewVerifyEmailUseCase: %v", err)
	}
	resendVerificationUC, err := application.NewResendVerificationUseCase(application.ResendVerificationDeps{
		Users:         usersRepo,
		Tx:            store,
		Hasher:        hasher,
		Mail:          w.mail,
		Tokens:        tokenSource,
		IDs:           application.UUIDGen{},
		Clock:         clock,
		Render:        mailer.VerificationMessage,
		VerifyURLBase: credentialFixtureVerifyBase,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("NewResendVerificationUseCase: %v", err)
	}
	requestResetUC, err := application.NewRequestPasswordResetUseCase(application.RequestPasswordResetDeps{
		Users:        usersRepo,
		Tx:           store,
		Hasher:       hasher,
		Mail:         w.mail,
		Tokens:       tokenSource,
		IDs:          application.UUIDGen{},
		Clock:        clock,
		Render:       mailer.PasswordResetMessage,
		ResetURLBase: credentialFixtureResetBase,
		Logger:       logger,
	})
	if err != nil {
		t.Fatalf("NewRequestPasswordResetUseCase: %v", err)
	}
	confirmResetUC, err := application.NewConfirmPasswordResetUseCase(application.ConfirmPasswordResetDeps{
		Transactor: store,
		Hasher:     hasher,
		Clock:      clock,
	})
	if err != nil {
		t.Fatalf("NewConfirmPasswordResetUseCase: %v", err)
	}
	changePasswordUC, err := application.NewChangePasswordUseCase(application.ChangePasswordDeps{
		Users:      credentialChangeUsersRepo{s: store},
		Transactor: store,
		Hasher:     hasher,
		Clock:      clock,
	})
	if err != nil {
		t.Fatalf("NewChangePasswordUseCase: %v", err)
	}

	auth := httpapi.NewAuthenticator(
		application.NewAuthenticateAPIKeyUseCase(apiKeys, merchantsRepo, hasher, clock),
		application.NewAuthenticateAccessTokenUseCase(tokens.NewAccessTokenVerifier(verifier), usersRepo, membershipsRepo, staffRepo, merchantsRepo),
		clock,
	)

	r := chi.NewRouter()
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess:        auth.RequireAccess,
		RateLimits:           limits,
		SignUp:               signUpUC,
		VerifyEmail:          verifyEmailUC,
		ResendVerification:   resendVerificationUC,
		RequestPasswordReset: requestResetUC,
		ConfirmPasswordReset: confirmResetUC,
		ChangePassword:       changePasswordUC,
		Clock:                clock,
	})
	w.router = r
	return w
}

func credentialIssueJWT(t *testing.T, issuer *tokens.Issuer, claims tokens.Claims) string {
	t.Helper()
	tok, err := issuer.Issue(claims)
	if err != nil {
		t.Fatalf("issue jwt: %v", err)
	}
	return tok
}

func (w *credentialWorld) do(method, path, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", credentialJSONContentType)
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func credentialMarshal(t *testing.T, payload any) string {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

func credentialProblemCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != credentialProblemContentType {
		t.Errorf("Content-Type = %q, want %q", ct, credentialProblemContentType)
	}
	var p struct {
		Status int    `json:"status"`
		Title  string `json:"title"`
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem: %v body=%s", err, rec.Body)
	}
	if p.Status != rec.Code || p.Title != p.Code || p.Detail == "" {
		t.Errorf("malformed problem body: %s", rec.Body)
	}
	return p.Code
}

func credentialAssertNoEcho(t *testing.T, body string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(body, secret) {
			t.Errorf("output leaked %q: %s", secret, body)
		}
	}
}

func credentialAwaitMail(t *testing.T, mail *application.FakeMailer, wantCount int) []application.Message {
	t.Helper()
	deadline := time.Now().Add(credentialAsyncWait)
	for {
		msgs := mail.Messages()
		if len(msgs) >= wantCount {
			return msgs
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d messages, got %d", wantCount, len(msgs))
		}
		time.Sleep(time.Millisecond)
	}
}

func credentialAwaitLogFragment(t *testing.T, buf *credentialSafeBuffer, fragment string) string {
	t.Helper()
	deadline := time.Now().Add(credentialAsyncWait)
	for {
		out := buf.String()
		if strings.Contains(out, fragment) {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for log fragment %q in:\n%s", fragment, out)
		}
		time.Sleep(time.Millisecond)
	}
}

// ---------- POST /v1/auth/signup ----------

func TestSignUp_CreatesPendingMerchantAndReturns201(t *testing.T) {
	t.Parallel()
	w := newCredentialWorld(t, nil)

	local, host, _ := strings.Cut(credentialFixtureEmail, "@")
	body := credentialMarshal(t, map[string]any{
		"name":       credentialFixtureName,
		"email":      "  " + local + "@" + strings.ToUpper(host) + "  ",
		"password":   credentialFixturePassword,
		"legal_name": credentialFixtureLegalName,
		"document":   credentialFixtureDocument,
	})
	rec := w.do(httpapi.RouteSignUp.Method, httpapi.RouteSignUp.Pattern, "", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != credentialJSONContentType {
		t.Errorf("Content-Type = %q, want %q", ct, credentialJSONContentType)
	}

	var out struct {
		UserID         uuid.UUID `json:"user_id"`
		MerchantID     uuid.UUID `json:"merchant_id"`
		MerchantStatus string    `json:"merchant_status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v body=%s", err, rec.Body)
	}
	if out.UserID == uuid.Nil || out.MerchantID == uuid.Nil || out.MerchantStatus != string(domain.MerchantPending) {
		t.Fatalf("response = %+v", out)
	}
	credentialAssertNoEcho(t, rec.Body.String(), credentialFixturePassword, credentialFixtureEmail, credentialFixtureDocument, credentialFixtureTokenPrefix)

	msgs := w.mail.Messages()
	if len(msgs) != 1 || msgs[0].To != credentialFixtureEmail {
		t.Fatalf("verification mail = %+v, want 1 message to %s", msgs, credentialFixtureEmail)
	}
}

func TestSignUp_MailFailureStillReturns201(t *testing.T) {
	t.Parallel()
	w := newCredentialWorld(t, nil)
	w.mail.FailWith(errCredentialMailBad)

	body := credentialMarshal(t, map[string]any{
		"name":       credentialFixtureName,
		"email":      credentialFixtureEmail,
		"password":   credentialFixturePassword,
		"legal_name": credentialFixtureLegalName,
		"document":   credentialFixtureDocument,
	})
	rec := w.do(httpapi.RouteSignUp.Method, httpapi.RouteSignUp.Pattern, "", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 even when mailer fails; body=%s", rec.Code, rec.Body)
	}
}

func TestSignUp_DuplicateEmailAndDocumentReturn409(t *testing.T) {
	t.Parallel()

	t.Run("duplicate email", func(t *testing.T) {
		t.Parallel()
		w := newCredentialWorld(t, nil)
		body := credentialMarshal(t, map[string]any{
			"name":       credentialFixtureName,
			"email":      strings.ToUpper(credentialFixtureExistingEmail),
			"password":   credentialFixturePassword,
			"legal_name": credentialFixtureLegalName,
			"document":   credentialFixtureDocument,
		})
		rec := w.do(httpapi.RouteSignUp.Method, httpapi.RouteSignUp.Pattern, "", body)
		if rec.Code != http.StatusConflict || credentialProblemCode(t, rec) != credentialCodeEmailAlreadyExists {
			t.Fatalf("status = %d body=%s, want 409 %s", rec.Code, rec.Body, credentialCodeEmailAlreadyExists)
		}
		credentialAssertNoEcho(t, rec.Body.String(), credentialFixtureExistingEmail, credentialFixturePassword, credentialFixtureDocument)
	})

	t.Run("duplicate document", func(t *testing.T) {
		t.Parallel()
		w := newCredentialWorld(t, nil)
		body := credentialMarshal(t, map[string]any{
			"name":       credentialFixtureName,
			"email":      credentialFixtureEmail,
			"password":   credentialFixturePassword,
			"legal_name": credentialFixtureLegalName,
			"document":   credentialFixtureOtherDocument,
		})
		rec := w.do(httpapi.RouteSignUp.Method, httpapi.RouteSignUp.Pattern, "", body)
		if rec.Code != http.StatusConflict || credentialProblemCode(t, rec) != credentialCodeDocAlreadyExists {
			t.Fatalf("status = %d body=%s, want 409 %s", rec.Code, rec.Body, credentialCodeDocAlreadyExists)
		}
		credentialAssertNoEcho(t, rec.Body.String(), credentialFixtureEmail, credentialFixturePassword, credentialFixtureOtherDocument)
	})
}

func TestSignUp_AcceptsZWNJAndZWJInDisplayNames(t *testing.T) {
	t.Parallel()
	w := newCredentialWorld(t, nil)

	body := credentialMarshal(t, map[string]any{
		"name":       "Ada\u200cLovelace",
		"email":      credentialFixtureEmail,
		"password":   credentialFixturePassword,
		"legal_name": "Analytical\u200dEngines",
		"document":   credentialFixtureDocument,
	})
	rec := w.do(httpapi.RouteSignUp.Method, httpapi.RouteSignUp.Pattern, "", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body)
	}
}

func TestSignUp_ValidationAndStoreErrors(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"empty body":               ``,
		"malformed json":           `{`,
		"unknown field":            `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `","extra":1}`,
		"trailing tokens":          `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}{}`,
		"oversized body":           `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"` + strings.Repeat(" ", credentialMaxBodyBytes) + `}`,
		"blank name":               `{"name":"   ","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name too long":            `{"name":"` + strings.Repeat("a", 121) + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name nul char":            `{"name":"Ada\u0000Lovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name newline":             `{"name":"Ada\nLovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name del char":            `{"name":"Ada\u007fLovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name c1 control":          `{"name":"Ada\u0085Lovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name line separator":      `{"name":"Ada\u2028Lovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name paragraph separator": `{"name":"Ada\u2029Lovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name bidi lre":            `{"name":"Ada\u202aLovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name bidi rle":            `{"name":"Ada\u202bLovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name bidi pdf":            `{"name":"Ada\u202cLovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name bidi lro":            `{"name":"Ada\u202dLovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name bidi rlo":            `{"name":"Ada\u202eLovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name bidi lri":            `{"name":"Ada\u2066Lovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name bidi rli":            `{"name":"Ada\u2067Lovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name bidi fsi":            `{"name":"Ada\u2068Lovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name bidi pdi":            `{"name":"Ada\u2069Lovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"name invalid utf8":        `{"name":"Ada` + "\xff" + `Lovelace","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"legal_name too long":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + strings.Repeat("b", 121) + `","document":"` + credentialFixtureDocument + `"}`,
		"legal_name nul":           `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u0000LTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name newline":       `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\nLTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name del":           `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u007fLTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name c1 ctrl":       `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u0085LTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name line sep":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u2028LTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name para sep":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u2029LTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name bidi lre":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u202aLTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name bidi rle":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u202bLTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name bidi pdf":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u202cLTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name bidi lro":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u202dLTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name bidi rlo":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u202eLTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name bidi lri":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u2066LTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name bidi rli":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u2067LTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name bidi fsi":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u2068LTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name bidi pdi":      `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME\u2069LTDA","document":"` + credentialFixtureDocument + `"}`,
		"legal_name invalid utf8":  `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"ACME` + "\xff" + `LTDA","document":"` + credentialFixtureDocument + `"}`,
		"malformed email":          `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureBadEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"display-name email":       `{"name":"` + credentialFixtureName + `","email":"Ada <` + credentialFixtureEmail + `>","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"missing password":         `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"short password":           `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixtureShortPassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"password too long":        `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + strings.Repeat("p", 129) + `","legal_name":"` + credentialFixtureLegalName + `","document":"` + credentialFixtureDocument + `"}`,
		"bad document":             `{"name":"` + credentialFixtureName + `","email":"` + credentialFixtureEmail + `","password":"` + credentialFixturePassword + `","legal_name":"` + credentialFixtureLegalName + `","document":"1234"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorld(t, nil)
			rec := w.do(httpapi.RouteSignUp.Method, httpapi.RouteSignUp.Pattern, "", body)
			if rec.Code != http.StatusBadRequest || credentialProblemCode(t, rec) != credentialCodeValidationError {
				t.Fatalf("status = %d body=%s, want 400 %s", rec.Code, rec.Body, credentialCodeValidationError)
			}
			if w.signupHashCalls.Load() != 0 || w.store.signupCalls.Load() != 0 {
				t.Fatalf("signup validation error reached hasher (%d) or tx (%d)", w.signupHashCalls.Load(), w.store.signupCalls.Load())
			}
			credentialAssertNoEcho(t, rec.Body.String(), credentialFixtureEmail, credentialFixturePassword, credentialFixtureShortPassword, credentialFixtureBadEmail, credentialFixtureDocument)
		})
	}

	t.Run("store error answers 500 internal", func(t *testing.T) {
		t.Parallel()
		w := newCredentialWorld(t, nil)
		w.store.failSignup = errCredentialBroken
		body := credentialMarshal(t, map[string]any{
			"name":       credentialFixtureName,
			"email":      credentialFixtureEmail,
			"password":   credentialFixturePassword,
			"legal_name": credentialFixtureLegalName,
			"document":   credentialFixtureDocument,
		})
		rec := w.do(httpapi.RouteSignUp.Method, httpapi.RouteSignUp.Pattern, "", body)
		if rec.Code != http.StatusInternalServerError || credentialProblemCode(t, rec) != credentialCodeInternal {
			t.Fatalf("status = %d body=%s, want 500 %s", rec.Code, rec.Body, credentialCodeInternal)
		}
	})
}

// ---------- POST /v1/auth/verify-email ----------

func TestVerifyEmail_VerifiesValidTokenAndRejectsReplayWith410(t *testing.T) {
	t.Parallel()
	w := newCredentialWorld(t, nil)

	signupRec := w.do(httpapi.RouteSignUp.Method, httpapi.RouteSignUp.Pattern, "", credentialMarshal(t, map[string]any{
		"name":       credentialFixtureName,
		"email":      credentialFixtureEmail,
		"password":   credentialFixturePassword,
		"legal_name": credentialFixtureLegalName,
		"document":   credentialFixtureDocument,
	}))
	if signupRec.Code != http.StatusCreated {
		t.Fatalf("signup status = %d body=%s", signupRec.Code, signupRec.Body)
	}
	var created struct {
		UserID uuid.UUID `json:"user_id"`
	}
	if err := json.Unmarshal(signupRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode signup: %v", err)
	}

	rawToken := credentialFixtureTokenPrefix + "000001"
	rec := w.do(httpapi.RouteVerifyEmail.Method, httpapi.RouteVerifyEmail.Pattern, "", credentialMarshal(t, map[string]string{
		"token": rawToken,
	}))
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("verify status = %d body=%q, want 204 empty", rec.Code, rec.Body.String())
	}
	u, ok := w.store.userByID(created.UserID)
	if !ok || u.EmailVerifiedAt == nil {
		t.Fatalf("user was not marked verified: %+v", u)
	}

	// Replaying the same token answers 410 token_invalid.
	replay := w.do(httpapi.RouteVerifyEmail.Method, httpapi.RouteVerifyEmail.Pattern, "", credentialMarshal(t, map[string]string{
		"token": rawToken,
	}))
	if replay.Code != http.StatusGone || credentialProblemCode(t, replay) != credentialCodeTokenInvalid {
		t.Fatalf("replay status = %d body=%s, want 410 %s", replay.Code, replay.Body, credentialCodeTokenInvalid)
	}
	credentialAssertNoEcho(t, replay.Body.String(), rawToken)
}

func TestVerifyEmail_UnknownExpiredUsedAndWrongPurposeAllReturnIdentical410(t *testing.T) {
	t.Parallel()

	spentAt := credentialTestNow.Add(-time.Minute)
	cases := []struct {
		name  string
		token string
		seed  func(t *testing.T, w *credentialWorld)
	}{
		{name: "unknown", token: credentialFixtureUnknownToken},
		{
			name: "expired", token: credentialFixtureExpiredVerify,
			seed: func(t *testing.T, w *credentialWorld) {
				w.store.seedUserToken(t, w.userID, domain.UserTokenEmailVerification, credentialFixtureExpiredVerify, credentialTestNow, nil)
			},
		},
		{
			name: "already used", token: credentialFixtureUsedVerify,
			seed: func(t *testing.T, w *credentialWorld) {
				w.store.seedUserToken(t, w.userID, domain.UserTokenEmailVerification, credentialFixtureUsedVerify, credentialTestNow.Add(time.Hour), &spentAt)
			},
		},
		{
			name: "password_reset token", token: credentialFixtureValidSetup,
			seed: func(t *testing.T, w *credentialWorld) {
				w.store.seedUserToken(t, w.userID, domain.UserTokenPasswordReset, credentialFixtureValidSetup, credentialTestNow.Add(time.Hour), nil)
			},
		},
	}

	var baseline string
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newCredentialWorld(t, nil)
			if tc.seed != nil {
				tc.seed(t, w)
			}
			rec := w.do(httpapi.RouteVerifyEmail.Method, httpapi.RouteVerifyEmail.Pattern, "", credentialMarshal(t, map[string]string{
				"token": tc.token,
			}))
			if rec.Code != http.StatusGone || credentialProblemCode(t, rec) != credentialCodeTokenInvalid {
				t.Fatalf("status = %d body=%s, want 410 %s", rec.Code, rec.Body, credentialCodeTokenInvalid)
			}
			credentialAssertNoEcho(t, rec.Body.String(), tc.token)
			if baseline == "" {
				baseline = rec.Body.String()
			} else if rec.Body.String() != baseline {
				t.Errorf("410 body differed across failure modes:\ngot:  %s\nwant: %s", rec.Body.String(), baseline)
			}
		})
	}
}

func TestVerifyEmail_ValidationAndStoreErrors(t *testing.T) {
	t.Parallel()

	oversizedToken := strings.Repeat("t", 257)
	cases := map[string]string{
		"empty body":      ``,
		"malformed json":  `{`,
		"unknown field":   `{"token":"` + credentialFixtureUnknownToken + `","extra":true}`,
		"trailing tokens": `{"token":"` + credentialFixtureUnknownToken + `"}{}`,
		"oversized body":  `{"token":"` + credentialFixtureUnknownToken + `"` + strings.Repeat(" ", credentialMaxBodyBytes) + `}`,
		"missing token":   `{}`,
		"short token":     `{"token":"too-short"}`,
		"token too long":  `{"token":"` + oversizedToken + `"}`,
		"blank token":     `{"token":"                "}`,
		"control char":    `{"token":"fixture-token-001\n"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorld(t, nil)
			rec := w.do(httpapi.RouteVerifyEmail.Method, httpapi.RouteVerifyEmail.Pattern, "", body)
			if rec.Code != http.StatusBadRequest || credentialProblemCode(t, rec) != credentialCodeValidationError {
				t.Fatalf("status = %d body=%s, want 400 %s", rec.Code, rec.Body, credentialCodeValidationError)
			}
			credentialAssertNoEcho(t, rec.Body.String(), credentialFixtureUnknownToken, oversizedToken)
		})
	}

	t.Run("store error answers 500 internal", func(t *testing.T) {
		t.Parallel()
		w := newCredentialWorld(t, nil)
		w.store.failVerifyClaim = errCredentialBroken
		rec := w.do(httpapi.RouteVerifyEmail.Method, httpapi.RouteVerifyEmail.Pattern, "", credentialMarshal(t, map[string]string{
			"token": credentialFixtureUnknownToken,
		}))
		if rec.Code != http.StatusInternalServerError || credentialProblemCode(t, rec) != credentialCodeInternal {
			t.Fatalf("status = %d body=%s, want 500 %s", rec.Code, rec.Body, credentialCodeInternal)
		}
	})
}

// ---------- POST /v1/auth/password-reset ----------

func TestRequestPasswordReset_AlwaysReturns202RegardlessOfAccountOrMailer(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		email      string
		failMailer bool
		wantMail   bool
	}{
		{name: "active verified user", email: strings.ToUpper(credentialFixtureExistingEmail), wantMail: true},
		{name: "unknown email", email: credentialFixtureUnknownEmail},
		{name: "disabled user", email: credentialFixtureDisabledEmail},
		{name: "unverified user", email: credentialFixtureUnverifiedEmail},
		{name: "mailer fails after commit", email: credentialFixtureExistingEmail, failMailer: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorld(t, nil)
			if tc.failMailer {
				w.mail.FailWith(errCredentialMailBad)
			}
			rec := w.do(httpapi.RouteRequestPasswordReset.Method, httpapi.RouteRequestPasswordReset.Pattern, "", credentialMarshal(t, map[string]string{
				"email": tc.email,
			}))
			if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
				t.Fatalf("status = %d body=%q, want 202 empty", rec.Code, rec.Body.String())
			}
			if tc.wantMail {
				msgs := credentialAwaitMail(t, w.mail, 1)
				if msgs[0].To != credentialFixtureExistingEmail {
					t.Errorf("mail to = %q, want %q", msgs[0].To, credentialFixtureExistingEmail)
				}
			}
			if tc.failMailer {
				credentialAwaitLogFragment(t, w.logs, `"stage":"send"`)
			}
		})
	}
}

func TestRequestPasswordReset_ValidationAndStoreErrors(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"empty body":         ``,
		"malformed json":     `{`,
		"unknown field":      `{"email":"` + credentialFixtureExistingEmail + `","extra":1}`,
		"trailing tokens":    `{"email":"` + credentialFixtureExistingEmail + `"}{}`,
		"oversized body":     `{"email":"` + credentialFixtureExistingEmail + `"` + strings.Repeat(" ", credentialMaxBodyBytes) + `}`,
		"missing email":      `{}`,
		"malformed email":    `{"email":"` + credentialFixtureBadEmail + `"}`,
		"display-name email": `{"email":"Member <` + credentialFixtureExistingEmail + `>"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorld(t, nil)
			rec := w.do(httpapi.RouteRequestPasswordReset.Method, httpapi.RouteRequestPasswordReset.Pattern, "", body)
			if rec.Code != http.StatusBadRequest || credentialProblemCode(t, rec) != credentialCodeValidationError {
				t.Fatalf("status = %d body=%s, want 400 %s", rec.Code, rec.Body, credentialCodeValidationError)
			}
			credentialAssertNoEcho(t, rec.Body.String(), credentialFixtureExistingEmail, credentialFixtureBadEmail)
		})
	}

	t.Run("store error answers 500 internal", func(t *testing.T) {
		t.Parallel()
		w := newCredentialWorld(t, nil)
		w.store.failResetLookup = errCredentialBroken
		rec := w.do(httpapi.RouteRequestPasswordReset.Method, httpapi.RouteRequestPasswordReset.Pattern, "", credentialMarshal(t, map[string]string{
			"email": credentialFixtureExistingEmail,
		}))
		if rec.Code != http.StatusInternalServerError || credentialProblemCode(t, rec) != credentialCodeInternal {
			t.Fatalf("status = %d body=%s, want 500 %s", rec.Code, rec.Body, credentialCodeInternal)
		}
	})
}

// ---------- POST /v1/auth/password-reset/confirm ----------

func TestConfirmPasswordReset_AcceptsResetAndSetupTokensAndRevokesSessions(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		purpose domain.UserTokenPurpose
		token   string
	}{
		{name: "password_reset token", purpose: domain.UserTokenPasswordReset, token: credentialFixtureTokenPrefix + "reset01"},
		{name: "password_setup token", purpose: domain.UserTokenPasswordSetup, token: credentialFixtureValidSetup},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorld(t, nil)
			w.store.seedUserToken(t, w.userID, tc.purpose, tc.token, credentialTestNow.Add(time.Hour), nil)
			w.store.seedRefresh(w.userID)
			w.store.seedRefresh(w.otherUserID)

			rec := w.do(httpapi.RouteConfirmPasswordReset.Method, httpapi.RouteConfirmPasswordReset.Pattern, "", credentialMarshal(t, map[string]string{
				"token":        tc.token,
				"new_password": credentialFixtureNewPassword,
			}))
			if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
				t.Fatalf("status = %d body=%q, want 204 empty", rec.Code, rec.Body.String())
			}

			u, _ := w.store.userByID(w.userID)
			wantHash, _ := credentialPHCHasher{}.Hash(credentialFixtureNewPassword)
			if u.PasswordHash != wantHash {
				t.Fatalf("password hash was not updated")
			}
			if !w.store.allRefreshRevoked(w.userID) {
				t.Fatal("user refresh families were not revoked")
			}
			if w.store.anyRefreshRevoked(w.otherUserID) {
				t.Fatal("another user's refresh family was revoked")
			}

			// Replaying the spent token answers 410 token_invalid.
			replay := w.do(httpapi.RouteConfirmPasswordReset.Method, httpapi.RouteConfirmPasswordReset.Pattern, "", credentialMarshal(t, map[string]string{
				"token":        tc.token,
				"new_password": credentialFixtureNewPassword,
			}))
			if replay.Code != http.StatusGone || credentialProblemCode(t, replay) != credentialCodeTokenInvalid {
				t.Fatalf("replay status = %d body=%s, want 410 %s", replay.Code, replay.Body, credentialCodeTokenInvalid)
			}
			credentialAssertNoEcho(t, replay.Body.String(), tc.token, credentialFixtureNewPassword)
		})
	}
}

func TestConfirmPasswordReset_InvalidExpiredAndUsedTokensReturnIdentical410(t *testing.T) {
	t.Parallel()

	spentAt := credentialTestNow.Add(-time.Minute)
	cases := []struct {
		name    string
		purpose domain.UserTokenPurpose
		token   string
		expires time.Time
		usedAt  *time.Time
	}{
		{name: "unknown", token: credentialFixtureUnknownToken},
		{name: "expired password_reset", purpose: domain.UserTokenPasswordReset, token: credentialFixtureExpiredReset, expires: credentialTestNow},
		{name: "expired password_setup", purpose: domain.UserTokenPasswordSetup, token: credentialFixtureExpiredSetup, expires: credentialTestNow},
		{name: "used password_reset", purpose: domain.UserTokenPasswordReset, token: credentialFixtureUsedReset, expires: credentialTestNow.Add(time.Hour), usedAt: &spentAt},
		{name: "used password_setup", purpose: domain.UserTokenPasswordSetup, token: credentialFixtureUsedSetup, expires: credentialTestNow.Add(time.Hour), usedAt: &spentAt},
		{name: "email_verification token", purpose: domain.UserTokenEmailVerification, token: credentialFixtureExpiredVerify, expires: credentialTestNow.Add(time.Hour)},
	}

	var baseline string
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newCredentialWorld(t, nil)
			if tc.purpose != "" {
				w.store.seedUserToken(t, w.userID, tc.purpose, tc.token, tc.expires, tc.usedAt)
			}
			rec := w.do(httpapi.RouteConfirmPasswordReset.Method, httpapi.RouteConfirmPasswordReset.Pattern, "", credentialMarshal(t, map[string]string{
				"token":        tc.token,
				"new_password": credentialFixtureNewPassword,
			}))
			if rec.Code != http.StatusGone || credentialProblemCode(t, rec) != credentialCodeTokenInvalid {
				t.Fatalf("status = %d body=%s, want 410 %s", rec.Code, rec.Body, credentialCodeTokenInvalid)
			}
			credentialAssertNoEcho(t, rec.Body.String(), tc.token, credentialFixtureNewPassword)
			if baseline == "" {
				baseline = rec.Body.String()
			} else if rec.Body.String() != baseline {
				t.Errorf("410 body differed across failure modes:\ngot:  %s\nwant: %s", rec.Body.String(), baseline)
			}
		})
	}
}

func TestConfirmPasswordReset_ValidationAndStoreErrors(t *testing.T) {
	t.Parallel()

	oversizedToken := strings.Repeat("t", 257)
	cases := map[string]string{
		"empty body":         ``,
		"malformed json":     `{`,
		"unknown field":      `{"token":"` + credentialFixtureValidSetup + `","new_password":"` + credentialFixtureNewPassword + `","extra":1}`,
		"trailing tokens":    `{"token":"` + credentialFixtureValidSetup + `","new_password":"` + credentialFixtureNewPassword + `"}{}`,
		"oversized body":     `{"token":"` + credentialFixtureValidSetup + `","new_password":"` + credentialFixtureNewPassword + `"` + strings.Repeat(" ", credentialMaxBodyBytes) + `}`,
		"short token":        `{"token":"short","new_password":"` + credentialFixtureNewPassword + `"}`,
		"token too long":     `{"token":"` + oversizedToken + `","new_password":"` + credentialFixtureNewPassword + `"}`,
		"missing password":   `{"token":"` + credentialFixtureValidSetup + `"}`,
		"short new_password": `{"token":"` + credentialFixtureValidSetup + `","new_password":"` + credentialFixtureShortPassword + `"}`,
		"password too long":  `{"token":"` + credentialFixtureValidSetup + `","new_password":"` + strings.Repeat("p", 129) + `"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorld(t, nil)
			w.store.seedUserToken(t, w.userID, domain.UserTokenPasswordSetup, credentialFixtureValidSetup, credentialTestNow.Add(time.Hour), nil)

			rec := w.do(httpapi.RouteConfirmPasswordReset.Method, httpapi.RouteConfirmPasswordReset.Pattern, "", body)
			if rec.Code != http.StatusBadRequest || credentialProblemCode(t, rec) != credentialCodeValidationError {
				t.Fatalf("status = %d body=%s, want 400 %s", rec.Code, rec.Body, credentialCodeValidationError)
			}
			credentialAssertNoEcho(t, rec.Body.String(), credentialFixtureValidSetup, oversizedToken, credentialFixtureNewPassword, credentialFixtureShortPassword)
			if w.store.tokenUsed(domain.UserTokenPasswordSetup, credentialFixtureValidSetup) {
				t.Fatal("validation error must not spend the token")
			}
		})
	}

	t.Run("store error answers 500 internal", func(t *testing.T) {
		t.Parallel()
		w := newCredentialWorld(t, nil)
		w.store.failConfirm = errCredentialBroken
		rec := w.do(httpapi.RouteConfirmPasswordReset.Method, httpapi.RouteConfirmPasswordReset.Pattern, "", credentialMarshal(t, map[string]string{
			"token":        credentialFixtureUnknownToken,
			"new_password": credentialFixtureNewPassword,
		}))
		if rec.Code != http.StatusInternalServerError || credentialProblemCode(t, rec) != credentialCodeInternal {
			t.Fatalf("status = %d body=%s, want 500 %s", rec.Code, rec.Body, credentialCodeInternal)
		}
	})
}

// ---------- POST /v1/auth/password-change ----------

func TestChangePassword_AllowsDashboardAndPlatformUsersAndRevokesSessions(t *testing.T) {
	t.Parallel()

	// Matches the existing ScopeSelf / Authenticated() pattern of RouteLogout
	// and RouteReauthenticate: dashboard users (any merchant status) and
	// platform users may change their own password; API keys are rejected.
	cases := []struct {
		name   string
		bearer func(*credentialWorld) string
		userID func(*credentialWorld) uuid.UUID
	}{
		{
			name:   "dashboard user on active merchant",
			bearer: func(w *credentialWorld) string { return w.dashboardToken },
			userID: func(w *credentialWorld) uuid.UUID { return w.userID },
		},
		{
			name:   "dashboard user on pending merchant",
			bearer: func(w *credentialWorld) string { return w.pendingDashToken },
			userID: func(w *credentialWorld) uuid.UUID { return w.userID },
		},
		{
			name:   "dashboard user on suspended merchant",
			bearer: func(w *credentialWorld) string { return w.suspendedDashToken },
			userID: func(w *credentialWorld) uuid.UUID { return w.userID },
		},
		{
			name:   "platform user",
			bearer: func(w *credentialWorld) string { return w.platformToken },
			userID: func(w *credentialWorld) uuid.UUID { return w.platformUserID },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorld(t, nil)
			uid := tc.userID(w)
			w.store.seedRefresh(uid)
			w.store.seedRefresh(w.otherUserID)

			rec := w.do(httpapi.RouteChangePassword.Method, httpapi.RouteChangePassword.Pattern, tc.bearer(w), credentialMarshal(t, map[string]string{
				"current_password": credentialFixturePassword,
				"new_password":     credentialFixtureNewPassword,
			}))
			if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
				t.Fatalf("status = %d body=%q, want 204 empty", rec.Code, rec.Body.String())
			}

			u, _ := w.store.userByID(uid)
			wantHash, _ := credentialPHCHasher{}.Hash(credentialFixtureNewPassword)
			if u.PasswordHash != wantHash {
				t.Fatal("password hash was not updated")
			}
			if !w.store.allRefreshRevoked(uid) {
				t.Fatal("caller refresh families were not revoked")
			}
			if w.store.anyRefreshRevoked(w.otherUserID) {
				t.Fatal("another user's refresh family was revoked")
			}
		})
	}
}

func TestChangePassword_RefusalsAndValidationErrors(t *testing.T) {
	t.Parallel()

	authCases := map[string]struct {
		bearer     func(*credentialWorld) string
		body       string
		wantStatus int
		wantCode   string
		noUseCase  bool
	}{
		"anonymous": {
			bearer:     func(*credentialWorld) string { return "" },
			body:       `{"current_password":"` + credentialFixturePassword + `","new_password":"` + credentialFixtureNewPassword + `"}`,
			wantStatus: http.StatusUnauthorized,
			wantCode:   credentialCodeMissingCredentials,
			noUseCase:  true,
		},
		"invalid access token": {
			bearer:     func(*credentialWorld) string { return fakeUnknownAccessJWT },
			body:       `{"current_password":"` + credentialFixturePassword + `","new_password":"` + credentialFixtureNewPassword + `"}`,
			wantStatus: http.StatusUnauthorized,
			wantCode:   credentialCodeInvalidToken,
			noUseCase:  true,
		},
		"secret api key refused before use case": {
			bearer:     func(w *credentialWorld) string { return w.secretAPIKey },
			body:       `{"current_password":"` + credentialFixturePassword + `","new_password":"` + credentialFixtureNewPassword + `"}`,
			wantStatus: http.StatusForbidden,
			wantCode:   credentialCodeInsufficientScope,
			noUseCase:  true,
		},
		"publishable api key refused before use case": {
			bearer:     func(w *credentialWorld) string { return w.publishableAPIKey },
			body:       `{"current_password":"` + credentialFixturePassword + `","new_password":"` + credentialFixtureNewPassword + `"}`,
			wantStatus: http.StatusForbidden,
			wantCode:   credentialCodeInsufficientScope,
			noUseCase:  true,
		},
		"wrong current password": {
			bearer:     func(w *credentialWorld) string { return w.dashboardToken },
			body:       `{"current_password":"` + credentialFixtureWrongPassword + `","new_password":"` + credentialFixtureNewPassword + `"}`,
			wantStatus: http.StatusUnauthorized,
			wantCode:   credentialCodeInvalidCredentials,
		},
		"short new password with wrong current": {
			bearer:     func(w *credentialWorld) string { return w.dashboardToken },
			body:       `{"current_password":"` + credentialFixtureWrongPassword + `","new_password":"` + credentialFixtureShortPassword + `"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   credentialCodeValidationError,
			noUseCase:  true,
		},
		"short new password": {
			bearer:     func(w *credentialWorld) string { return w.dashboardToken },
			body:       `{"current_password":"` + credentialFixturePassword + `","new_password":"` + credentialFixtureShortPassword + `"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   credentialCodeValidationError,
			noUseCase:  true,
		},
		"empty body": {
			bearer:     func(w *credentialWorld) string { return w.dashboardToken },
			body:       ``,
			wantStatus: http.StatusBadRequest,
			wantCode:   credentialCodeValidationError,
			noUseCase:  true,
		},
		"malformed json": {
			bearer:     func(w *credentialWorld) string { return w.dashboardToken },
			body:       `{`,
			wantStatus: http.StatusBadRequest,
			wantCode:   credentialCodeValidationError,
			noUseCase:  true,
		},
		"unknown field": {
			bearer:     func(w *credentialWorld) string { return w.dashboardToken },
			body:       `{"current_password":"` + credentialFixturePassword + `","new_password":"` + credentialFixtureNewPassword + `","extra":1}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   credentialCodeValidationError,
			noUseCase:  true,
		},
		"trailing tokens": {
			bearer:     func(w *credentialWorld) string { return w.dashboardToken },
			body:       `{"current_password":"` + credentialFixturePassword + `","new_password":"` + credentialFixtureNewPassword + `"}{}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   credentialCodeValidationError,
			noUseCase:  true,
		},
		"oversized body": {
			bearer:     func(w *credentialWorld) string { return w.dashboardToken },
			body:       `{"current_password":"` + credentialFixturePassword + `","new_password":"` + credentialFixtureNewPassword + `"` + strings.Repeat(" ", credentialMaxBodyBytes) + `}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   credentialCodeValidationError,
			noUseCase:  true,
		},
		"missing current password": {
			bearer:     func(w *credentialWorld) string { return w.dashboardToken },
			body:       `{"new_password":"` + credentialFixtureNewPassword + `"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   credentialCodeValidationError,
			noUseCase:  true,
		},
		"missing new password": {
			bearer:     func(w *credentialWorld) string { return w.dashboardToken },
			body:       `{"current_password":"` + credentialFixturePassword + `"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   credentialCodeValidationError,
			noUseCase:  true,
		},
		"new password too long": {
			bearer:     func(w *credentialWorld) string { return w.dashboardToken },
			body:       `{"current_password":"` + credentialFixturePassword + `","new_password":"` + strings.Repeat("p", 129) + `"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   credentialCodeValidationError,
			noUseCase:  true,
		},
	}

	for name, tc := range authCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCredentialWorld(t, nil)
			rec := w.do(httpapi.RouteChangePassword.Method, httpapi.RouteChangePassword.Pattern, tc.bearer(w), tc.body)
			if rec.Code != tc.wantStatus || credentialProblemCode(t, rec) != tc.wantCode {
				t.Fatalf("status = %d body=%s, want %d %s", rec.Code, rec.Body, tc.wantStatus, tc.wantCode)
			}
			credentialAssertNoEcho(t, rec.Body.String(),
				credentialFixturePassword, credentialFixtureWrongPassword, credentialFixtureNewPassword,
				credentialFixtureShortPassword, credentialFixtureAPIKeySecret, w.secretAPIKey)
			if tc.noUseCase && w.store.changeCalls.Load() != 0 {
				t.Fatalf("use case was called %d times, want 0", w.store.changeCalls.Load())
			}
			if name == "short new password" || name == "short new password with wrong current" || name == "new password too long" {
				if !strings.Contains(rec.Body.String(), "between 12 and 128 characters") {
					t.Errorf("detail missing 12..128 character limit: %s", rec.Body.String())
				}
			}
		})
	}

	t.Run("store error answers 500 internal", func(t *testing.T) {
		t.Parallel()
		w := newCredentialWorld(t, nil)
		w.store.failChange = errCredentialBroken
		rec := w.do(httpapi.RouteChangePassword.Method, httpapi.RouteChangePassword.Pattern, w.dashboardToken, credentialMarshal(t, map[string]string{
			"current_password": credentialFixturePassword,
			"new_password":     credentialFixtureNewPassword,
		}))
		if rec.Code != http.StatusInternalServerError || credentialProblemCode(t, rec) != credentialCodeInternal {
			t.Fatalf("status = %d body=%s, want 500 %s", rec.Code, rec.Body, credentialCodeInternal)
		}
	})
}

// ---------- slog redaction across all five routes ----------

// TestCredentialHandlers_LogsNeverContainTokenPasswordOrEmail installs a JSON
// slog capture as the default logger (so problem() and authenticator logs are
// captured alongside use-case logs) and exercises every credential route on
// success and failure paths, verifying no token, password or raw email appears.
// Intentionally not parallel because it replaces slog.Default().
func TestCredentialHandlers_LogsNeverContainTokenPasswordOrEmail(t *testing.T) {
	prev := slog.Default()
	buf := &credentialSafeBuffer{}
	logger := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(prev) })

	w := newCredentialWorld(t, logger)
	w.mail.FailWith(errCredentialMailBad)

	// 1. Signup success with failing mailer (logs masked mail failure).
	if rec := w.do(httpapi.RouteSignUp.Method, httpapi.RouteSignUp.Pattern, "", credentialMarshal(t, map[string]any{
		"name":       credentialFixtureName,
		"email":      credentialFixtureEmail,
		"password":   credentialFixturePassword,
		"legal_name": credentialFixtureLegalName,
		"document":   credentialFixtureDocument,
	})); rec.Code != http.StatusCreated {
		t.Fatalf("signup status = %d body=%s", rec.Code, rec.Body)
	}
	// 2. Duplicate signup (409 problem log).
	if rec := w.do(httpapi.RouteSignUp.Method, httpapi.RouteSignUp.Pattern, "", credentialMarshal(t, map[string]any{
		"name":       credentialFixtureName,
		"email":      credentialFixtureEmail,
		"password":   credentialFixturePassword,
		"legal_name": credentialFixtureLegalName,
		"document":   credentialFixtureOtherDocument,
	})); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate signup status = %d body=%s", rec.Code, rec.Body)
	}
	// 3. Verify email: valid (204) and invalid/replay (410 problem log).
	verifyToken := credentialFixtureTokenPrefix + "000001"
	if rec := w.do(httpapi.RouteVerifyEmail.Method, httpapi.RouteVerifyEmail.Pattern, "", credentialMarshal(t, map[string]string{
		"token": verifyToken,
	})); rec.Code != http.StatusNoContent {
		t.Fatalf("verify status = %d body=%s", rec.Code, rec.Body)
	}
	if rec := w.do(httpapi.RouteVerifyEmail.Method, httpapi.RouteVerifyEmail.Pattern, "", credentialMarshal(t, map[string]string{
		"token": verifyToken,
	})); rec.Code != http.StatusGone {
		t.Fatalf("replay verify status = %d body=%s", rec.Code, rec.Body)
	}
	// 4. Password reset request with failing mailer (202 + async masked log) and unknown email (202).
	if rec := w.do(httpapi.RouteRequestPasswordReset.Method, httpapi.RouteRequestPasswordReset.Pattern, "", credentialMarshal(t, map[string]string{
		"email": credentialFixtureExistingEmail,
	})); rec.Code != http.StatusAccepted {
		t.Fatalf("reset request status = %d body=%s", rec.Code, rec.Body)
	}
	if rec := w.do(httpapi.RouteRequestPasswordReset.Method, httpapi.RouteRequestPasswordReset.Pattern, "", credentialMarshal(t, map[string]string{
		"email": credentialFixtureUnknownEmail,
	})); rec.Code != http.StatusAccepted {
		t.Fatalf("unknown reset request status = %d body=%s", rec.Code, rec.Body)
	}
	// Wait for the background reset mail failure log line before scanning logs.
	credentialAwaitLogFragment(t, buf, `"msg":"password reset mail failed"`)

	// 5. Password reset confirm: unknown (410 problem log) and valid setup token (204).
	w.store.seedUserToken(t, w.userID, domain.UserTokenPasswordSetup, credentialFixtureValidSetup, credentialTestNow.Add(time.Hour), nil)
	if rec := w.do(httpapi.RouteConfirmPasswordReset.Method, httpapi.RouteConfirmPasswordReset.Pattern, "", credentialMarshal(t, map[string]string{
		"token":        credentialFixtureUnknownToken,
		"new_password": credentialFixtureNewPassword,
	})); rec.Code != http.StatusGone {
		t.Fatalf("unknown confirm status = %d body=%s", rec.Code, rec.Body)
	}
	if rec := w.do(httpapi.RouteConfirmPasswordReset.Method, httpapi.RouteConfirmPasswordReset.Pattern, "", credentialMarshal(t, map[string]string{
		"token":        credentialFixtureValidSetup,
		"new_password": credentialFixtureNewPassword,
	})); rec.Code != http.StatusNoContent {
		t.Fatalf("valid confirm status = %d body=%s", rec.Code, rec.Body)
	}
	// 6. Password change: wrong password (401 problem log), API key (403), then valid (204).
	if rec := w.do(httpapi.RouteChangePassword.Method, httpapi.RouteChangePassword.Pattern, w.dashboardToken, credentialMarshal(t, map[string]string{
		"current_password": credentialFixtureWrongPassword,
		"new_password":     credentialFixturePassword,
	})); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong change status = %d body=%s", rec.Code, rec.Body)
	}
	if rec := w.do(httpapi.RouteChangePassword.Method, httpapi.RouteChangePassword.Pattern, w.secretAPIKey, credentialMarshal(t, map[string]string{
		"current_password": credentialFixtureNewPassword,
		"new_password":     credentialFixturePassword,
	})); rec.Code != http.StatusForbidden {
		t.Fatalf("api key change status = %d body=%s", rec.Code, rec.Body)
	}
	if rec := w.do(httpapi.RouteChangePassword.Method, httpapi.RouteChangePassword.Pattern, w.dashboardToken, credentialMarshal(t, map[string]string{
		"current_password": credentialFixtureNewPassword,
		"new_password":     credentialFixturePassword,
	})); rec.Code != http.StatusNoContent {
		t.Fatalf("valid change status = %d body=%s", rec.Code, rec.Body)
	}

	logged := buf.String()
	// Control: confirm logs were actually captured.
	if !strings.Contains(logged, `"msg":"http.problem"`) || !strings.Contains(logged, `"msg":"verification mail failed"`) {
		t.Fatalf("expected problem and mail failure logs to be captured; got:\n%s", logged)
	}

	resetToken := credentialFixtureTokenPrefix + "000002"
	forbidden := []string{
		verifyToken,
		resetToken,
		credentialFixtureValidSetup,
		credentialFixtureUnknownToken,
		credentialFixturePassword,
		credentialFixtureNewPassword,
		credentialFixtureWrongPassword,
		credentialFixtureEmail,
		credentialFixtureExistingEmail,
		credentialFixtureUnknownEmail,
		credentialFixtureAPIKeySecret,
		w.secretAPIKey,
		application.HashUserToken(verifyToken),
		application.HashUserToken(resetToken),
	}
	for _, secret := range forbidden {
		if strings.Contains(logged, secret) {
			t.Errorf("slog output leaked %q:\n%s", secret, logged)
		}
	}
}
