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
	e := AuditEvent{
		ID:         id,
		MerchantID: merchantID,
		Action:     action,
		EntityType: entityType,
		EntityID:   entityID,
		Actor:      by,
		Data:       data,
		OccurredAt: now,
	}
	if err := e.Validate(); err != nil {
		return AuditEvent{}, err
	}
	return e, nil
}

// Validate checks the event's invariants: a non-nil id, a non-nil merchant id
// when one is set, an action, an entity type and id, and a valid actor. The
// audit_events table has no CHECK constraints, so Chain and the audit log
// writer call it on events that may not come from NewAuditEvent (a struct
// literal, a mutated copy). It answers ErrValidation.
func (e AuditEvent) Validate() error {
	if err := requireID("id", e.ID); err != nil {
		return err
	}
	if e.MerchantID != nil {
		if err := requireID("merchant_id", *e.MerchantID); err != nil {
			return err
		}
	}
	if err := requireText("action", e.Action); err != nil {
		return err
	}
	if err := requireText("entity_type", e.EntityType); err != nil {
		return err
	}
	if err := requireText("entity_id", e.EntityID); err != nil {
		return err
	}
	if _, err := actor.New(e.Actor.Type, e.Actor.ID, e.Actor.RequestID); err != nil {
		return fmt.Errorf("%w: %w", ErrValidation, err)
	}
	return nil
}

// GenesisAuditHash returns the prev_hash of the first event of the chain:
// AuditHashSize zero bytes.
func GenesisAuditHash() []byte { return make([]byte, AuditHashSize) }

// Chain returns the event linked after prevHash: validated, its data sanitized
// and in canonical form, occurred_at in UTC at microsecond precision, PrevHash
// set to prevHash and Hash computed. The audit log writer calls it while it
// holds the chain lock, so secrets never reach the hash input or the stored
// row. Data already returned by SanitizeAuditData is only walked for
// denylisted keys again, not re-encoded.
func (e AuditEvent) Chain(prevHash []byte) (AuditEvent, error) {
	if err := e.Validate(); err != nil {
		return AuditEvent{}, err
	}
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
// level. A key is split into words at separators, camelCase and acronym
// boundaries ("PANNumber" gives [pan number]) and letter/digit boundaries
// ("pan1" gives [pan 1]). auditDeniedFragments match anywhere in the words
// joined back together (refresh_token, cardToken, new_password, useremail,
// e_mail, keyHashes, card_number). auditDeniedWords are short words that also
// occur inside harmless keys (span, company), so they match only a whole word
// of the key (pan, card_pan, PANs).
var (
	auditDeniedFragments = []string{"password", "secret", "token", "cvv", "email", "hash", "cardnumber"}
	auditDeniedWords     = []string{"pan", "pans"}
)

// SanitizeAuditData returns data as plain JSON values (maps, slices, strings,
// bools, json.Number and nil) after checking every key, nested ones included,
// against the denylist. A denylisted key answers ErrAuditDataSensitiveKey
// wrapped in ErrValidation, naming the key path but never the value: the
// caller has a bug, and silently dropping the key would hide it. Nil data
// becomes an empty map. Data that already holds only plain JSON values, such
// as the result of an earlier call, is checked in place with no JSON round
// trip.
func SanitizeAuditData(data map[string]any) (map[string]any, error) {
	if data == nil {
		return map[string]any{}, nil
	}
	plain := data
	if !isPlainAuditValue(data) {
		raw, err := json.Marshal(data)
		if err != nil {
			return nil, fmt.Errorf("%w: audit data is not JSON: %w", ErrValidation, err)
		}
		if plain, err = DecodeAuditData(raw); err != nil {
			return nil, err
		}
	}
	if err := rejectSensitiveKeys("", plain); err != nil {
		return nil, err
	}
	return plain, nil
}

// isPlainAuditValue reports whether value holds only the types DecodeAuditData
// produces, so a JSON round trip would not change it.
func isPlainAuditValue(value any) bool {
	switch v := value.(type) {
	case nil, string, bool, json.Number:
		return true
	case map[string]any:
		for _, child := range v {
			if !isPlainAuditValue(child) {
				return false
			}
		}
		return true
	case []any:
		for _, child := range v {
			if !isPlainAuditValue(child) {
				return false
			}
		}
		return true
	default:
		return false
	}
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
// '<', '>' and '&' are written as is, not HTML-escaped, so a verifier outside
// Go reproduces the bytes with a plain JSON encoder.
func CanonicalAuditData(data map[string]any) ([]byte, error) {
	if data == nil {
		data = map[string]any{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(data); err != nil {
		return nil, fmt.Errorf("%w: encode audit data: %w", ErrValidation, err)
	}
	// Encode ends every value with a newline that is not part of the JSON.
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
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
// not a letter or digit and at every isAuditWordBoundary: "contactEmail" and
// "contact_email" give [contact email], "PANNumber" gives [pan number] and
// "hash2" gives [hash 2].
func auditKeyWords(key string) []string {
	runes := []rune(key)
	var words []string
	var word []rune
	flush := func() {
		if len(word) > 0 {
			words = append(words, strings.ToLower(string(word)))
			word = word[:0]
		}
	}
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if i > 0 && isAuditWordBoundary(runes[i-1], r, runeAt(runes, i+1), runeAt(runes, i+2)) {
			flush()
		}
		word = append(word, r)
	}
	flush()
	return words
}

// isAuditWordBoundary reports whether a new word starts at r, the letter or
// digit after prev and before next and afterNext (0 past the end of the key):
// a switch between letters and digits, a lower-case letter followed by an
// upper-case one, or the last upper-case letter of an acronym when a
// lower-case word follows it (the N in "PANNumber"). A lone plural "s" after
// an acronym stays with it ("PANs" is one word).
func isAuditWordBoundary(prev, r, next, afterNext rune) bool {
	switch {
	case unicode.IsLetter(prev) && unicode.IsDigit(r), unicode.IsDigit(prev) && unicode.IsLetter(r):
		return true
	case unicode.IsUpper(r) && unicode.IsLower(prev):
		return true
	case unicode.IsUpper(r) && unicode.IsUpper(prev) && unicode.IsLower(next):
		return !isAcronymPlural(next, afterNext)
	default:
		return false
	}
}

// isAcronymPlural reports whether next is a plural "s" that ends the word
// after an acronym, as in "PANs" or "PANs_count".
func isAcronymPlural(next, afterNext rune) bool {
	return next == 's' && !unicode.IsLower(afterNext)
}

// runeAt returns runes[i], or 0 past the end.
func runeAt(runes []rune, i int) rune {
	if i < len(runes) {
		return runes[i]
	}
	return 0
}
