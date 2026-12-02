package domain

import (
	"errors"
	"fmt"
	"slices"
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
	// ExpiresAt is when the key stops being valid: chosen at creation (see
	// ValidateAPIKeyExpiry) or set when the key is rolled. Nil while the key
	// does not expire.
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// IsRevoked reports whether the key was revoked.
func (k APIKey) IsRevoked() bool { return k.Status == APIKeyRevoked }

// IsExpiredAt reports whether the key has reached its expiry at now, whether
// that expiry was chosen at creation or set by a roll.
func (k APIKey) IsExpiredAt(now time.Time) bool {
	return k.ExpiresAt != nil && !now.Before(*k.ExpiresAt)
}

// IsUsable reports whether the key may authenticate at now: it is active and
// has not reached its expiry. A revoked key is never usable.
func (k APIKey) IsUsable(now time.Time) bool {
	return k.Status == APIKeyActive && !k.IsExpiredAt(now)
}

// Roll overlap bounds (plan task 08.10): how long a rolled key keeps working
// next to its successor.
const (
	// DefaultRollOverlap is the overlap when the caller asks for none.
	DefaultRollOverlap = 24 * time.Hour
	// MaxRollOverlap is the longest overlap a roll may grant.
	MaxRollOverlap = 7 * 24 * time.Hour
)

// API key lifecycle errors. They are declared here, next to the rules that
// return them, rather than in errors.go, so this change does not collide with
// a parallel edit of that file; they can move there later.
var (
	// ErrAPIKeyExpired is returned when an expired key is rolled.
	ErrAPIKeyExpired = errors.New("api key expired")
	// ErrRollOverlapOutOfRange is returned for a roll overlap below zero or
	// above MaxRollOverlap.
	ErrRollOverlapOutOfRange = errors.New("roll overlap out of range")
	// ErrAPIKeyExpiryNotInFuture is returned when a key is created with an
	// expiry that is not after now.
	ErrAPIKeyExpiryNotInFuture = errors.New("api key expiry not in the future")
)

// RollOverlap resolves the overlap a caller asked for: DefaultRollOverlap for
// nil, the requested value when it lies within 0..MaxRollOverlap, and
// ErrRollOverlapOutOfRange otherwise.
func RollOverlap(requested *time.Duration) (time.Duration, error) {
	if requested == nil {
		return DefaultRollOverlap, nil
	}
	if err := requireRollOverlap(*requested); err != nil {
		return 0, err
	}
	return *requested, nil
}

// requireRollOverlap rejects an overlap outside 0..MaxRollOverlap.
func requireRollOverlap(overlap time.Duration) error {
	if overlap < 0 || overlap > MaxRollOverlap {
		return fmt.Errorf("%w: %w: %s not within 0..%s", ErrRollOverlapOutOfRange, ErrValidation, overlap, MaxRollOverlap)
	}
	return nil
}

// ValidateAPIKeyExpiry checks the expiry chosen when a key is created: nil
// (the key does not expire until it is rolled) or a time strictly after now.
// It returns ErrAPIKeyExpiryNotInFuture otherwise.
func ValidateAPIKeyExpiry(expiresAt *time.Time, now time.Time) error {
	if expiresAt != nil && !expiresAt.After(now) {
		return fmt.Errorf("%w: %w: expires_at must be after now", ErrAPIKeyExpiryNotInFuture, ErrValidation)
	}
	return nil
}

// APIKeySuccessor is the material of the key that replaces a rolled one. The
// caller picks the id, generates the prefix and the secret, and hashes the
// secret; Hash is empty for a publishable key and only for one.
type APIKeySuccessor struct {
	ID             uuid.UUID
	Prefix         string
	Hash           string
	CreatedByActor string
}

// Roll replaces the key with a successor of the same merchant, kind, name and
// scopes, created at now, active and without expiry. It returns the
// predecessor, which keeps working for overlap and then expires, and the
// successor; the receiver is not changed. A roll never lengthens the
// predecessor: an expiry earlier than now+overlap is kept.
//
// A revoked key answers ErrAPIKeyRevoked, a key expired at now
// ErrAPIKeyExpired, an overlap outside 0..MaxRollOverlap
// ErrRollOverlapOutOfRange, and a hash that does not fit the kind
// ErrAPIKeyInvalid.
func (k APIKey) Roll(now time.Time, overlap time.Duration, successor APIKeySuccessor) (APIKey, APIKey, error) {
	if k.IsRevoked() {
		return APIKey{}, APIKey{}, fmt.Errorf("roll api key: %w", ErrAPIKeyRevoked)
	}
	if k.IsExpiredAt(now) {
		return APIKey{}, APIKey{}, fmt.Errorf("roll api key: %w", ErrAPIKeyExpired)
	}
	if err := requireRollOverlap(overlap); err != nil {
		return APIKey{}, APIKey{}, fmt.Errorf("roll api key: %w", err)
	}
	next, err := k.successor(now, successor)
	if err != nil {
		return APIKey{}, APIKey{}, fmt.Errorf("roll api key: %w", err)
	}
	expiresAt := now.Add(overlap)
	if k.ExpiresAt != nil && k.ExpiresAt.Before(expiresAt) {
		expiresAt = *k.ExpiresAt
	}
	predecessor := k.clone()
	predecessor.ExpiresAt = &expiresAt
	return predecessor, next, nil
}

// successor validates the caller's material and builds the key that replaces k.
func (k APIKey) successor(now time.Time, s APIKeySuccessor) (APIKey, error) {
	if err := requireID("id", s.ID); err != nil {
		return APIKey{}, err
	}
	if err := requireText("prefix", s.Prefix); err != nil {
		return APIKey{}, err
	}
	if err := requireText("created_by_actor", s.CreatedByActor); err != nil {
		return APIKey{}, err
	}
	if err := requireKindHash(k.Kind, s.Hash); err != nil {
		return APIKey{}, err
	}
	return APIKey{
		ID:             s.ID,
		MerchantID:     k.MerchantID,
		Kind:           k.Kind,
		Name:           k.Name,
		Prefix:         s.Prefix,
		Hash:           s.Hash,
		Status:         APIKeyActive,
		Scopes:         slices.Clone(k.Scopes),
		CreatedByActor: s.CreatedByActor,
		CreatedAt:      now,
	}, nil
}

// requireKindHash checks that a publishable key has no hash and that a secret
// or restricted key has one.
func requireKindHash(kind APIKeyKind, hash string) error {
	switch kind {
	case APIKeyPublishable:
		if hash != "" {
			return fmt.Errorf("%w: a publishable key has no hash", ErrAPIKeyInvalid)
		}
	case APIKeySecret, APIKeyRestricted:
		if hash == "" {
			return fmt.Errorf("%w: a %s key needs a hash", ErrAPIKeyInvalid, kind)
		}
	default:
		return fmt.Errorf("%w: kind %q", ErrAPIKeyInvalid, kind)
	}
	return nil
}

// Revoke revokes the key at now and reports true. Revoking a key that is
// already revoked changes nothing, keeps its first RevokedAt and reports
// false, so the caller records the revocation once. An expired key that was
// not revoked is revoked normally.
func (k APIKey) Revoke(now time.Time) (APIKey, bool) {
	revoked := k.clone()
	if k.IsRevoked() {
		return revoked, false
	}
	revokedAt := now
	revoked.Status, revoked.RevokedAt = APIKeyRevoked, &revokedAt
	return revoked, true
}

// clone returns a deep copy: Scopes and the time pointers are not shared with
// k, so mutating the copy cannot change the receiver of Roll or Revoke.
func (k APIKey) clone() APIKey {
	k.Scopes = slices.Clone(k.Scopes)
	k.ExpiresAt = cloneTime(k.ExpiresAt)
	k.LastUsedAt = cloneTime(k.LastUsedAt)
	k.RevokedAt = cloneTime(k.RevokedAt)
	return k
}

// cloneTime returns a pointer to a copy of t, or nil for nil.
func cloneTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	copied := *t
	return &copied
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
