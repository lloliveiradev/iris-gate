package domain

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// APIKeyStatus is the lifecycle state of an APIKey.
type APIKeyStatus string

// API key statuses.
const (
	APIKeyActive  APIKeyStatus = "active"
	APIKeyRevoked APIKeyStatus = "revoked"
)

// APIKeyKind says what an API key may do and how it is stored (to-be section 4.3).
type APIKeyKind string

// API key kinds. A secret key has every merchant permission except the
// people-only ones; a restricted key has the scopes chosen at creation; a
// publishable key is public and has no secret, so it has no hash.
const (
	APIKeySecret      APIKeyKind = "secret"
	APIKeyRestricted  APIKeyKind = "restricted"
	APIKeyPublishable APIKeyKind = "publishable"
)

// LegacyAPIKeyName names a key issued without a name: every key that existed
// before migration 0008, and the keys irisctl issue-api-key creates until it
// takes a name (task 08.10).
const LegacyAPIKeyName = "legacy"

// APIKey is the stored API key. The plaintext secret is never stored; only
// Hash, the Argon2id PHC string of the secret, is.
type APIKey struct {
	ID         uuid.UUID
	MerchantID uuid.UUID
	Kind       APIKeyKind
	Name       string
	Prefix     string
	// Hash is empty for a publishable key, and only for one: it has no secret.
	Hash   string
	Status APIKeyStatus
	Scopes []string
	// CreatedByActor records who issued the key. It is empty for keys issued
	// before migration 0008, which recorded no actor.
	CreatedByActor string
	CreatedAt      time.Time
	// ExpiresAt is set when the key is rolled; nil while the key does not expire.
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// IsRevoked reports whether the key was revoked.
func (k APIKey) IsRevoked() bool { return k.Status == APIKeyRevoked }

// TokenPrefixLen is the length of the public prefix embedded in the token
// handed to the client. It stays short for the indexed lookup and carries no
// secret entropy.
const TokenPrefixLen = 16

// TokenScheme is the scheme that opens every secret key token.
const TokenScheme = "irk"

// FormatToken returns the full token in the `irk_<prefix>.<secret>` format.
func FormatToken(prefix, secret string) string {
	return fmt.Sprintf("%s_%s.%s", TokenScheme, prefix, secret)
}

// ParseToken splits a token into its prefix and secret. It returns
// ErrAPIKeyInvalid when the token does not have the expected format.
func ParseToken(token string) (prefix, secret string, err error) {
	const sep = "."

	tail, ok := strings.CutPrefix(token, TokenScheme+"_")
	if !ok {
		return "", "", fmt.Errorf("%w: bad scheme", ErrAPIKeyInvalid)
	}
	prefix, secret, ok = strings.Cut(tail, sep)
	if !ok || prefix == "" || secret == "" {
		return "", "", fmt.Errorf("%w: missing prefix or secret", ErrAPIKeyInvalid)
	}
	return prefix, secret, nil
}
