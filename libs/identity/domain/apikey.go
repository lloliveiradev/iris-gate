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

// IsExpiredAt reports whether the key, rolled with an overlap, has reached its
// expiry at now.
func (k APIKey) IsExpiredAt(now time.Time) bool {
	return k.ExpiresAt != nil && !now.Before(*k.ExpiresAt)
}

// TokenPrefixLen is the length of the public prefix embedded in the token
// handed to the client. It stays short for the indexed lookup and carries no
// secret entropy.
const TokenPrefixLen = 16

// Token schemes: what opens the token of each API key kind.
const (
	// TokenScheme opens every secret key token.
	TokenScheme = "irk"
	// RestrictedTokenScheme opens every restricted key token.
	RestrictedTokenScheme = "irr"
	// PublishableTokenScheme opens every publishable key token.
	PublishableTokenScheme = "ipk"
)

const (
	tokenSchemeSeparator = "_"
	tokenSecretSeparator = "."
)

// tokenSchemeKinds maps each token scheme to the key kind it must belong to.
var tokenSchemeKinds = map[string]APIKeyKind{
	TokenScheme:            APIKeySecret,
	RestrictedTokenScheme:  APIKeyRestricted,
	PublishableTokenScheme: APIKeyPublishable,
}

// FormatToken returns the full secret key token, `irk_<prefix>.<secret>`.
func FormatToken(prefix, secret string) string {
	return TokenScheme + tokenSchemeSeparator + prefix + tokenSecretSeparator + secret
}

// APIKeyToken is a parsed API key token. Secret is empty for a publishable
// key, whose token is `ipk_<prefix>` and carries no secret.
type APIKeyToken struct {
	Kind   APIKeyKind
	Prefix string
	Secret string
}

// HasAPIKeyScheme reports whether the token opens with one of the API key
// schemes, so the caller can tell an API key from an access token.
func HasAPIKeyScheme(token string) bool {
	scheme, _, ok := strings.Cut(token, tokenSchemeSeparator)
	if !ok {
		return false
	}
	_, known := tokenSchemeKinds[scheme]
	return known
}

// ParseToken splits an API key token into its kind, prefix and secret:
// `irk_<prefix>.<secret>`, `irr_<prefix>.<secret>` or `ipk_<prefix>`. It
// returns ErrAPIKeyInvalid when the token does not have the format of its
// scheme.
func ParseToken(token string) (APIKeyToken, error) {
	scheme, tail, _ := strings.Cut(token, tokenSchemeSeparator)
	kind, known := tokenSchemeKinds[scheme]
	if !known {
		return APIKeyToken{}, fmt.Errorf("%w: bad scheme", ErrAPIKeyInvalid)
	}
	if kind == APIKeyPublishable {
		if tail == "" || strings.Contains(tail, tokenSecretSeparator) {
			return APIKeyToken{}, fmt.Errorf("%w: a publishable key is a prefix only", ErrAPIKeyInvalid)
		}
		return APIKeyToken{Kind: kind, Prefix: tail}, nil
	}
	prefix, secret, ok := strings.Cut(tail, tokenSecretSeparator)
	if !ok || prefix == "" || secret == "" {
		return APIKeyToken{}, fmt.Errorf("%w: missing prefix or secret", ErrAPIKeyInvalid)
	}
	return APIKeyToken{Kind: kind, Prefix: prefix, Secret: secret}, nil
}
