package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// AuditHashSize is the length in bytes of an audit chain hash (SHA-256).
const AuditHashSize = sha256.Size

// auditTimeLayout renders occurred_at in UTC with microsecond precision, the
// precision Postgres keeps, so a hash recomputed from a stored row matches.
const auditTimeLayout = "2006-01-02T15:04:05.000000Z"

var (
	// ErrAuditDataSensitiveKey is returned when audit data carries a key on the
	// denylist (passwords, secrets, tokens, hashes, a raw email, card data).
	ErrAuditDataSensitiveKey = errors.New("audit data carries a sensitive key")
	// ErrAuditChainBroken is returned when a sequence of audit events does not
	// form one valid hash chain from the genesis hash.
	ErrAuditChainBroken = errors.New("audit chain broken")
)

// AuditEvent is one administrative action (keys, members, settings, merchant
// status, staff) in the append-only audit log (to-be section 4.5). It is
// written in the same transaction as the change it describes. Entity and
// actor ids are plain values with no foreign key: history outlives what it
// describes.
type AuditEvent struct {
	ID uuid.UUID
	// MerchantID is nil for a platform-wide action, such as a staff change.
	MerchantID *uuid.UUID
	// Action names what happened, for example api_key.created or member.role_changed.
	Action     string
	EntityType string
	EntityID   string
	Actor      actor.Actor
	// Data holds sanitized details of the action. It never carries secrets,
	// tokens, passwords or a raw email.
	Data map[string]any
	// PrevHash and Hash chain the event to the one before it. The audit log
	// writer sets them while it holds the chain lock; they are nil until then.
	PrevHash   []byte
	Hash       []byte
	OccurredAt time.Time
}

// NewAuditEvent validates its input and returns an event that is not chained
// yet. merchantID is nil for a platform-wide action.
func NewAuditEvent(
	id uuid.UUID,
	merchantID *uuid.UUID,
	action, entityType, entityID string,
	by actor.Actor,
	data map[string]any,
	now time.Time,
) (AuditEvent, error) {
	if err := requireID("id", id); err != nil {
		return AuditEvent{}, err
	}
	if merchantID != nil {
		if err := requireID("merchant_id", *merchantID); err != nil {
			return AuditEvent{}, err
		}
	}
	if err := requireText("action", action); err != nil {
		return AuditEvent{}, err
	}
	if err := requireText("entity_type", entityType); err != nil {
		return AuditEvent{}, err
	}
	if err := requireText("entity_id", entityID); err != nil {
		return AuditEvent{}, err
	}
	if _, err := actor.New(by.Type, by.ID, by.RequestID); err != nil {
		return AuditEvent{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	return AuditEvent{
		ID:         id,
		MerchantID: merchantID,
		Action:     action,
		EntityType: entityType,
		EntityID:   entityID,
		Actor:      by,
		Data:       data,
		OccurredAt: now,
	}, nil
}

// GenesisAuditHash returns the prev_hash of the first event of the chain:
// AuditHashSize zero bytes.
func GenesisAuditHash() []byte { return make([]byte, AuditHashSize) }

// Chain returns the event linked after prevHash: its data sanitized and in
// canonical form, occurred_at in UTC at microsecond precision, PrevHash set to
// prevHash and Hash computed. The audit log writer calls it while it holds the
// chain lock, so secrets never reach the hash input or the stored row.
func (e AuditEvent) Chain(prevHash []byte) (AuditEvent, error) {
	if len(prevHash) != AuditHashSize {
		return AuditEvent{}, fmt.Errorf("%w: prev_hash has %d bytes, want %d", ErrValidation, len(prevHash), AuditHashSize)
	}
	data, err := SanitizeAuditData(e.Data)
	if err != nil {
		return AuditEvent{}, err
	}
	e.Data = data
	e.OccurredAt = e.OccurredAt.UTC().Truncate(time.Microsecond)
	e.PrevHash = bytes.Clone(prevHash)
	sum, err := e.ComputeHash()
	if err != nil {
		return AuditEvent{}, err
	}
	e.Hash = sum
	return e, nil
}

// ComputeHash returns the SHA-256 of the event's canonical form:
//
//	prev_hash || id || merchant_id || action || entity_type || entity_id ||
//	actor_type || actor_id || request_id || canonical_data || occurred_at_utc
//
// Every field is written as a netstring (decimal length prefix), so moving
// bytes from one field to the next changes the hash. merchant_id is the 16
// UUID bytes, or empty for a platform event; canonical_data is CanonicalAuditData;
// occurred_at_utc is RFC 3339 in UTC with six fractional digits.
func (e AuditEvent) ComputeHash() ([]byte, error) {
	data, err := CanonicalAuditData(e.Data)
	if err != nil {
		return nil, err
	}
	var merchantID []byte
	if e.MerchantID != nil {
		merchantID = e.MerchantID[:]
	}
	h := sha256.New()
	for _, field := range [][]byte{
		e.PrevHash,
		e.ID[:],
		merchantID,
		[]byte(e.Action),
		[]byte(e.EntityType),
		[]byte(e.EntityID),
		[]byte(e.Actor.Type),
		[]byte(e.Actor.ID),
		[]byte(e.Actor.RequestID),
		data,
		[]byte(e.OccurredAt.UTC().Format(auditTimeLayout)),
	} {
		writeHashField(h, field)
	}
	return h.Sum(nil), nil
}

// writeHashField writes field as a netstring, "<decimal length>:<bytes>,".
func writeHashField(h hash.Hash, field []byte) {
	h.Write(strconv.AppendInt(nil, int64(len(field)), 10))
	h.Write([]byte{':'})
	h.Write(field)
	h.Write([]byte{','})
}

// VerifyAuditChain checks that events, in chain order, start at the genesis
// hash, that each one's PrevHash is the Hash of the one before it, and that
// every Hash matches the recomputed canonical hash. A tampered field, a
// removed or inserted event, or a reordering answers ErrAuditChainBroken.
func VerifyAuditChain(events []AuditEvent) error {
	prev := GenesisAuditHash()
	for i, e := range events {
		if !bytes.Equal(e.PrevHash, prev) {
			return fmt.Errorf("%w: event %d (%s) does not link to the previous hash", ErrAuditChainBroken, i, e.ID)
		}
		sum, err := e.ComputeHash()
		if err != nil {
			return fmt.Errorf("event %d (%s): %w", i, e.ID, err)
		}
		if !bytes.Equal(e.Hash, sum) {
			return fmt.Errorf("%w: event %d (%s) hash does not match its content", ErrAuditChainBroken, i, e.ID)
		}
		prev = e.Hash
	}
	return nil
}

// Denylisted audit data keys, checked case-insensitively at every nesting
// level. auditDeniedFragments match anywhere in the key once separators are
// removed (refresh_token, cardToken, new_password). auditDeniedWords are short
// words that also occur inside harmless keys (span, company), so they match
// only a whole word of the key, split on separators and camelCase (hash,
// key_hash, contactEmail, card_pan).
var (
	auditDeniedFragments = []string{"password", "secret", "token", "cvv"}
	auditDeniedWords     = []string{"hash", "email", "pan"}
)

// SanitizeAuditData returns data as plain JSON values (maps, slices, strings,
// bools, json.Number and nil) after checking every key, nested ones included,
// against the denylist. A denylisted key answers ErrAuditDataSensitiveKey
// wrapped in ErrValidation, naming the key path but never the value: the
// caller has a bug, and silently dropping the key would hide it. Nil data
// becomes an empty map.
func SanitizeAuditData(data map[string]any) (map[string]any, error) {
	if data == nil {
		return map[string]any{}, nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("%w: audit data is not JSON: %w", ErrValidation, err)
	}
	plain, err := DecodeAuditData(raw)
	if err != nil {
		return nil, err
	}
	if err := rejectSensitiveKeys("", plain); err != nil {
		return nil, err
	}
	return plain, nil
}

// DecodeAuditData parses a JSON object as audit data, keeping numbers as
// json.Number so they re-encode exactly as written.
func DecodeAuditData(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var data map[string]any
	if err := dec.Decode(&data); err != nil {
		return nil, fmt.Errorf("%w: decode audit data: %w", ErrValidation, err)
	}
	if data == nil {
		return nil, fmt.Errorf("%w: audit data must be a JSON object", ErrValidation)
	}
	return data, nil
}

// CanonicalAuditData encodes sanitized audit data as compact JSON with object
// keys sorted, the canonical_data input of the hash. Nil data encodes as {}.
func CanonicalAuditData(data map[string]any) ([]byte, error) {
	if data == nil {
		data = map[string]any{}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("%w: encode audit data: %w", ErrValidation, err)
	}
	return raw, nil
}

func rejectSensitiveKeys(path string, value any) error {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			keyPath := key
			if path != "" {
				keyPath = path + "." + key
			}
			if isSensitiveAuditKey(key) {
				return fmt.Errorf("%w: %w: %q", ErrValidation, ErrAuditDataSensitiveKey, keyPath)
			}
			if err := rejectSensitiveKeys(keyPath, child); err != nil {
				return err
			}
		}
	case []any:
		for i, child := range v {
			if err := rejectSensitiveKeys(fmt.Sprintf("%s[%d]", path, i), child); err != nil {
				return err
			}
		}
	}
	return nil
}

func isSensitiveAuditKey(key string) bool {
	words := auditKeyWords(key)
	compact := strings.Join(words, "")
	for _, fragment := range auditDeniedFragments {
		if strings.Contains(compact, fragment) {
			return true
		}
	}
	for _, word := range words {
		if slices.Contains(auditDeniedWords, word) {
			return true
		}
	}
	return false
}

// auditKeyWords splits a key into lower-case words at every character that is
// not a letter or digit and before an upper-case letter that follows a
// lower-case one or a digit: "contactEmail" and "contact_email" both give
// [contact email].
func auditKeyWords(key string) []string {
	var words []string
	var word []rune
	flush := func() {
		if len(word) > 0 {
			words = append(words, strings.ToLower(string(word)))
			word = word[:0]
		}
	}
	var prev rune
	for _, r := range key {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)):
			flush()
			word = append(word, r)
		default:
			word = append(word, r)
		}
		prev = r
	}
	flush()
	return words
}
