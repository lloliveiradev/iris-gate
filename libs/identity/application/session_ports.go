package application

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Session ports and values of login, refresh and logout (phase 08 task 08.6,
// ADR-0005). They live apart from ports.go so the session work does not
// collide with the other phase 08 tasks.

// Session defaults. apps/api overrides them from REFRESH_TOKEN_TTL and
// REFRESH_GRACE_WINDOW.
const (
	// DefaultRefreshTokenTTL is how long a refresh token lives (7 days).
	DefaultRefreshTokenTTL = 7 * 24 * time.Hour
	// DefaultRefreshGraceWindow is how long after a rotation the rotated token
	// may be presented again by a parallel request (ADR-0005).
	DefaultRefreshGraceWindow = 10 * time.Second
)

// opaqueTokenBytes is the entropy of a refresh token: 256 bits.
const opaqueTokenBytes = 32

// SessionUserReader reads users for the session checks.
type SessionUserReader interface {
	GetByID(ctx context.Context, id uuid.UUID) (domain.User, error)
}

// SessionMembershipReader reads one membership, whatever its status.
type SessionMembershipReader interface {
	Get(ctx context.Context, merchantID, userID uuid.UUID) (domain.Membership, error)
}

// SessionStaffReader reads the platform staff record of a user.
type SessionStaffReader interface {
	GetByUserID(ctx context.Context, userID uuid.UUID) (domain.PlatformStaff, error)
}

// SessionMerchantReader reads a merchant by id.
type SessionMerchantReader interface {
	GetByID(ctx context.Context, id uuid.UUID) (domain.Merchant, error)
}

// RefreshTokenCreator inserts a refresh token.
type RefreshTokenCreator interface {
	Create(ctx context.Context, t domain.RefreshToken) error
}

// RefreshTokenFamilyRevoker revokes refresh-token families. Revoking a family
// or a user that has nothing left to revoke succeeds.
type RefreshTokenFamilyRevoker interface {
	// RevokeFamily revokes every unrevoked token of the user's family.
	RevokeFamily(ctx context.Context, userID, familyID uuid.UUID, at time.Time) error
	// RevokeAllByUser revokes every unrevoked token of every family of the user.
	RevokeAllByUser(ctx context.Context, userID uuid.UUID, at time.Time) error
}

// RefreshTokenRotationStore is the refresh-token side of a session
// transaction.
type RefreshTokenRotationStore interface {
	RefreshTokenCreator
	// GetByTokenHashForUpdate loads the token and, until the transaction
	// ends, locks its session against concurrent revocation of the family or
	// the user, then its row (SELECT ... FOR UPDATE). It returns
	// domain.ErrRefreshTokenNotFound when no token has the hash.
	GetByTokenHashForUpdate(ctx context.Context, tokenHash string) (domain.RefreshToken, error)
	// GetLiveByFamilyForUpdate locks the user's family as
	// GetByTokenHashForUpdate does, then loads its token that is neither
	// rotated nor revoked, whatever its expiry. It returns
	// domain.ErrRefreshTokenNotFound when the family has none.
	GetLiveByFamilyForUpdate(ctx context.Context, userID, familyID uuid.UUID) (domain.RefreshToken, error)
	// MarkRotated records t.ReplacedBy and t.RotatedAt on a token that was
	// neither rotated nor revoked.
	MarkRotated(ctx context.Context, t domain.RefreshToken) error
	RevokeFamily(ctx context.Context, userID, familyID uuid.UUID, at time.Time) error
}

// SessionTx is what a refresh reads and writes inside one transaction. Every
// field is bound to that transaction.
type SessionTx struct {
	RefreshTokens RefreshTokenRotationStore
	Users         SessionUserReader
	Memberships   SessionMembershipReader
	Staff         SessionStaffReader
	Merchants     SessionMerchantReader
}

// SessionTransactor runs fn in one database transaction. It commits when fn
// returns nil and rolls back otherwise.
type SessionTransactor interface {
	InSessionTx(ctx context.Context, fn func(ctx context.Context, tx SessionTx) error) error
}

// RefreshGraceCache keeps, in process memory only, the session a refresh
// token was rotated into, so a parallel request presenting the same token
// within the grace window gets the same answer (ADR-0005). Entries are keyed
// by the id of the rotated token. The plaintext refresh token it holds is
// never written to the database or logs.
type RefreshGraceCache interface {
	// Put keeps s until expiresAt. now is the caller's clock; the cache reads
	// none, and uses it to drop entries that have expired.
	Put(rotatedTokenID uuid.UUID, s SessionTokens, expiresAt, now time.Time)
	// Get returns the entry while now is not after its expiry, matching
	// domain.RefreshToken.State, which keeps a token in grace up to and
	// including the end of the window.
	Get(rotatedTokenID uuid.UUID, now time.Time) (SessionTokens, bool)
	// Evict drops the entry.
	Evict(rotatedTokenID uuid.UUID)
}

// OpaqueTokenGen produces the plaintext of a new refresh token.
type OpaqueTokenGen interface {
	NewOpaqueToken() (string, error)
}

// SessionTokens is what a sign-in or a refresh hands to the client. It holds
// the plaintext refresh token: String, GoString and LogValue redact both
// tokens so a stray log line or format verb never prints them.
type SessionTokens struct {
	AccessToken          string
	AccessTokenExpiresIn time.Duration
	// AuthTime is when the user last proved the password (the auth_time claim).
	AuthTime         time.Time
	RefreshToken     string
	RefreshExpiresAt time.Time
	// SessionID is the family id, the sid claim of the access token.
	SessionID string
	Audience  domain.Audience
	// MerchantID is uuid.Nil for a platform session.
	MerchantID uuid.UUID
}

const redacted = "[REDACTED]"

// String describes the session without its tokens.
func (s SessionTokens) String() string {
	return fmt.Sprintf("SessionTokens{session=%s audience=%s merchant=%s access_token=%s refresh_token=%s}",
		s.SessionID, s.Audience, s.MerchantID, redacted, redacted)
}

// GoString implements fmt.GoStringer without the tokens.
func (s SessionTokens) GoString() string {
	return s.String()
}

// LogValue implements slog.LogValuer without the tokens.
func (s SessionTokens) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("session_id", s.SessionID),
		slog.String("audience", string(s.Audience)),
		slog.String("merchant_id", s.MerchantID.String()),
	)
}

// HashRefreshToken is the SHA-256 hex digest stored in refresh_tokens.token_hash.
// A refresh token has 256 bits of entropy, so a fast hash is enough.
func HashRefreshToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// RandomOpaqueTokens draws refresh tokens from crypto/rand: 32 bytes,
// base64url without padding.
type RandomOpaqueTokens struct{}

// NewOpaqueToken returns a new random token.
func (RandomOpaqueTokens) NewOpaqueToken() (string, error) {
	buf := make([]byte, opaqueTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
