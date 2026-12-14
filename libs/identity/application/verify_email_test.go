package application_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestVerifyEmail_ClaimsTokenAndMarksVerified(t *testing.T) {
	t.Parallel()

	userID := uuid.New()
	db := newCredentialFake()
	db.add(mustEmailToken(t, userID, domain.UserTokenEmailVerification, fixtureVerifyToken, sessionNow.Add(domain.EmailVerificationTTL), false))
	uc := newVerifyEmailUseCase(t, db)

	if err := uc.Execute(t.Context(), application.VerifyEmailInput{Token: "  " + fixtureVerifyToken + "  "}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if db.commits != 1 || db.attempts != 1 || db.markCalls != 1 || db.passwordWrites != 0 {
		t.Fatalf("commits=%d attempts=%d marks=%d passwordWrites=%d", db.commits, db.attempts, db.markCalls, db.passwordWrites)
	}
	if db.lastPurpose != domain.UserTokenEmailVerification || db.lastHash != application.HashRefreshToken(fixtureVerifyToken) || db.lastHash == fixtureVerifyToken {
		t.Fatalf("claim purpose=%s hash=%s", db.lastPurpose, db.lastHash)
	}
	claimed := db.token(domain.UserTokenEmailVerification, application.HashRefreshToken(fixtureVerifyToken))
	if claimed.UsedAt == nil || !claimed.UsedAt.Equal(sessionNow) || claimed.UserID != userID {
		t.Fatalf("claimed = %+v", claimed)
	}
	if got, ok := db.verified[userID]; !ok || !got.Equal(sessionNow) {
		t.Fatalf("verified = %v, present %v", got, ok)
	}
}

func TestVerifyEmail_RejectsInvalidExpiredAndUsed(t *testing.T) {
	t.Parallel()

	userID := uuid.New()
	hash := application.HashRefreshToken(fixtureVerifyToken)
	tests := []struct {
		name   string
		token  string
		seed   func(t *testing.T, db *credentialFake)
		want   error
		used   bool
		stored bool
	}{
		{
			name:  "unknown",
			token: fixtureVerifyTokenOther,
			want:  domain.ErrInvalidCredentials,
		},
		{
			name:  "expired",
			token: fixtureVerifyToken,
			seed: func(t *testing.T, db *credentialFake) {
				db.add(mustEmailToken(t, userID, domain.UserTokenEmailVerification, fixtureVerifyToken, sessionNow, false))
			},
			want:   domain.ErrInvalidCredentials,
			stored: true,
		},
		{
			name:  "used",
			token: fixtureVerifyToken,
			seed: func(t *testing.T, db *credentialFake) {
				db.add(mustEmailToken(t, userID, domain.UserTokenEmailVerification, fixtureVerifyToken, sessionNow.Add(time.Hour), true))
			},
			want:   domain.ErrInvalidCredentials,
			used:   true,
			stored: true,
		},
		{
			name:  "password reset token",
			token: fixtureVerifyToken,
			seed: func(t *testing.T, db *credentialFake) {
				db.add(mustEmailToken(t, userID, domain.UserTokenPasswordReset, fixtureVerifyToken, sessionNow.Add(time.Hour), false))
			},
			want:   domain.ErrInvalidCredentials,
			stored: true,
		},
		{
			name:  "empty",
			token: "  ",
			want:  domain.ErrValidation,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := newCredentialFake()
			if tt.seed != nil {
				tt.seed(t, db)
			}
			uc := newVerifyEmailUseCase(t, db)
			err := uc.Execute(t.Context(), application.VerifyEmailInput{Token: tt.token})
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if strings.Contains(err.Error(), strings.TrimSpace(tt.token)) && strings.TrimSpace(tt.token) != "" {
				t.Fatalf("error contains the token: %v", err)
			}
			if db.commits != 0 || len(db.verified) != 0 || db.passwordWrites != 0 {
				t.Fatalf("rejected token wrote state: commits=%d verified=%d passwordWrites=%d", db.commits, len(db.verified), db.passwordWrites)
			}
			if tt.want == domain.ErrValidation && db.attempts != 0 {
				t.Fatalf("validation opened a transaction: attempts=%d", db.attempts)
			}
			if !tt.stored {
				return
			}
			purpose := domain.UserTokenEmailVerification
			if tt.name == "password reset token" {
				purpose = domain.UserTokenPasswordReset
			}
			got := db.token(purpose, hash)
			if got.ID == uuid.Nil {
				t.Fatalf("stored token missing for %s", purpose)
			}
			if tt.used {
				if got.UsedAt == nil || !got.UsedAt.Equal(sessionNow) {
					t.Fatalf("used token changed: %+v", got)
				}
				return
			}
			if got.UsedAt != nil {
				t.Fatalf("unused token was spent: %+v", got)
			}
		})
	}

	t.Run("missing user rolls the claim back", func(t *testing.T) {
		t.Parallel()
		db := newCredentialFake()
		db.add(mustEmailToken(t, userID, domain.UserTokenEmailVerification, fixtureVerifyToken, sessionNow.Add(time.Hour), false))
		db.missing[userID] = struct{}{}
		uc := newVerifyEmailUseCase(t, db)
		err := uc.Execute(t.Context(), application.VerifyEmailInput{Token: fixtureVerifyToken})
		if !errors.Is(err, domain.ErrUserNotFound) {
			t.Fatalf("err = %v, want ErrUserNotFound", err)
		}
		if strings.Contains(err.Error(), fixtureVerifyToken) {
			t.Fatalf("error contains the token: %v", err)
		}
		got := db.token(domain.UserTokenEmailVerification, hash)
		if db.commits != 0 || got.UsedAt != nil || db.markCalls != 1 {
			t.Fatalf("rollback commits=%d used=%v marks=%d", db.commits, got.UsedAt, db.markCalls)
		}
	})
}

func TestNewVerifyEmailUseCase_RejectsNilCollaborators(t *testing.T) {
	t.Parallel()

	if _, err := application.NewVerifyEmailUseCase(application.VerifyEmailDeps{Clock: fixedClock{t: sessionNow}}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("missing transactor err = %v", err)
	}
	if _, err := application.NewVerifyEmailUseCase(application.VerifyEmailDeps{Transactor: newCredentialFake()}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("missing clock err = %v", err)
	}
}

func newVerifyEmailUseCase(t *testing.T, db *credentialFake) *application.VerifyEmailUseCase {
	t.Helper()
	uc, err := application.NewVerifyEmailUseCase(application.VerifyEmailDeps{
		Transactor: db,
		Clock:      fixedClock{t: sessionNow},
	})
	if err != nil {
		t.Fatalf("NewVerifyEmailUseCase: %v", err)
	}
	return uc
}

func mustEmailToken(t *testing.T, userID uuid.UUID, purpose domain.UserTokenPurpose, raw string, expires time.Time, used bool) domain.UserToken {
	t.Helper()
	validExpires := expires
	if !validExpires.After(sessionNow) {
		validExpires = sessionNow.Add(time.Hour)
	}
	tok, err := domain.NewUserToken(uuid.New(), userID, purpose, application.HashRefreshToken(raw), validExpires, sessionNow)
	if err != nil {
		t.Fatalf("NewUserToken: %v", err)
	}
	tok.ExpiresAt = expires
	if used {
		if err := tok.Consume(sessionNow); err != nil {
			t.Fatalf("Consume: %v", err)
		}
	}
	return tok
}

// credentialFake is an in-memory credential transaction. Claim and
// MarkEmailVerified change a snapshot that replaces the rows only on commit,
// so a failed mark gives the token back.
type credentialFake struct {
	mu             sync.Mutex
	tokens         map[string]domain.UserToken
	verified       map[uuid.UUID]time.Time
	missing        map[uuid.UUID]struct{}
	commits        int
	attempts       int
	markCalls      int
	passwordWrites int
	lastPurpose    domain.UserTokenPurpose
	lastHash       string
}

func newCredentialFake() *credentialFake {
	return &credentialFake{
		tokens:   map[string]domain.UserToken{},
		verified: map[uuid.UUID]time.Time{},
		missing:  map[uuid.UUID]struct{}{},
	}
}

func (db *credentialFake) add(tok domain.UserToken) {
	db.tokens[credentialKey(tok.Purpose, tok.TokenHash)] = tok
}

func (db *credentialFake) token(purpose domain.UserTokenPurpose, hash string) domain.UserToken {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.tokens[credentialKey(purpose, hash)]
}

func (db *credentialFake) InCredentialTx(ctx context.Context, fn func(context.Context, application.CredentialTx) error) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.attempts++
	if err := ctx.Err(); err != nil {
		return err
	}
	snap := db.clone()
	err := fn(ctx, application.CredentialTx{Tx: db, Tokens: snap, Users: snap})
	if err != nil {
		return fmt.Errorf("credential transaction: %w", err)
	}
	db.tokens = snap.tokens
	db.verified = snap.verified
	db.commits++
	return nil
}

func (db *credentialFake) clone() *verifyEmailSnap {
	tokens := make(map[string]domain.UserToken, len(db.tokens))
	for k, v := range db.tokens {
		tokens[k] = v
	}
	verified := make(map[uuid.UUID]time.Time, len(db.verified))
	for k, v := range db.verified {
		verified[k] = v
	}
	return &verifyEmailSnap{parent: db, tokens: tokens, verified: verified}
}

// verifyEmailSnap is the in-transaction copy of an email verification.
// Password tests keep a separate credentialSnap; the two stores differ.
type verifyEmailSnap struct {
	parent   *credentialFake
	tokens   map[string]domain.UserToken
	verified map[uuid.UUID]time.Time
}

func (s *verifyEmailSnap) Claim(_ context.Context, tx application.Tx, purpose domain.UserTokenPurpose, tokenHash string, now time.Time) (domain.UserToken, error) {
	if tx == nil {
		return domain.UserToken{}, application.ErrCredentialTxRequired
	}
	s.parent.lastPurpose = purpose
	s.parent.lastHash = tokenHash
	tok, ok := s.tokens[credentialKey(purpose, tokenHash)]
	if !ok || tok.UsedAt != nil || !now.Before(tok.ExpiresAt) {
		return domain.UserToken{}, domain.ErrInvalidCredentials
	}
	usedAt := now
	tok.UsedAt = &usedAt
	s.tokens[credentialKey(purpose, tokenHash)] = tok
	return tok, nil
}

func (s *verifyEmailSnap) SavePassword(context.Context, application.Tx, uuid.UUID, string, time.Time) error {
	s.parent.passwordWrites++
	return errors.New("password write is not part of email verification")
}

func (s *verifyEmailSnap) ReplacePassword(context.Context, application.Tx, uuid.UUID, string, string, time.Time) error {
	s.parent.passwordWrites++
	return errors.New("password write is not part of email verification")
}

func (s *verifyEmailSnap) MarkEmailVerified(_ context.Context, tx application.Tx, userID uuid.UUID, verifiedAt time.Time) error {
	s.parent.markCalls++
	if tx == nil {
		return application.ErrCredentialTxRequired
	}
	if verifiedAt.IsZero() {
		return fmt.Errorf("%w: email_verified_at required", domain.ErrValidation)
	}
	if _, missing := s.parent.missing[userID]; missing {
		return domain.ErrUserNotFound
	}
	if _, ok := s.verified[userID]; !ok {
		s.verified[userID] = verifiedAt
	}
	return nil
}

func credentialKey(purpose domain.UserTokenPurpose, hash string) string {
	return string(purpose) + "\x00" + hash
}

var (
	_ application.CredentialTransactor = (*credentialFake)(nil)
	_ application.UserTokenClaimer     = (*verifyEmailSnap)(nil)
	_ application.UserCredentialStore  = (*verifyEmailSnap)(nil)
)
