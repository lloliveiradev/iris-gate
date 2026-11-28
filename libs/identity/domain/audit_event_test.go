package domain_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

const (
	fixtureAction     = "api_key.created"
	fixtureEntityType = "api_key"
	fixtureRequestID  = "req-fixture"
	// fixtureSystemActorID is the actor id of the platform events.
	fixtureSystemActorID = "irisctl"
	// fixtureSensitiveValue stands in for a secret under a denylisted key.
	fixtureSensitiveValue = "fixture-sensitive-value"
)

// auditEventArgs are the NewAuditEvent arguments a test case changes.
type auditEventArgs struct {
	id         uuid.UUID
	merchantID *uuid.UUID
	action     string
	entityType string
	entityID   string
	by         actor.Actor
}

func validAuditEventArgs() auditEventArgs {
	merchantID := uuid.New()
	return auditEventArgs{
		id:         uuid.New(),
		merchantID: &merchantID,
		action:     fixtureAction,
		entityType: fixtureEntityType,
		entityID:   uuid.NewString(),
		by:         actor.Actor{Type: actor.TypeUser, ID: uuid.NewString(), RequestID: fixtureRequestID},
	}
}

func newAuditEvent(id uuid.UUID, a auditEventArgs, data map[string]any) (domain.AuditEvent, error) {
	return domain.NewAuditEvent(id, a.merchantID, a.action, a.entityType, a.entityID, a.by, data, fixtureNow)
}

func TestNewAuditEvent(t *testing.T) {
	t.Parallel()

	args := validAuditEventArgs()
	id := args.id
	data := map[string]any{"kind": "secret"}
	e, err := newAuditEvent(id, args, data)
	if err != nil {
		t.Fatalf("NewAuditEvent err = %v", err)
	}
	if e.ID != id || e.MerchantID != args.merchantID || e.Action != args.action || e.EntityType != args.entityType ||
		e.EntityID != args.entityID || e.Actor != args.by || e.Data["kind"] != "secret" || !e.OccurredAt.Equal(fixtureNow) {
		t.Errorf("audit event = %+v", e)
	}
	if e.PrevHash != nil || e.Hash != nil {
		t.Errorf("new event is chained: prev_hash %x, hash %x", e.PrevHash, e.Hash)
	}

	args.merchantID = nil
	args.by = actor.Actor{Type: actor.TypeSystem, ID: "irisctl"}
	if _, err := newAuditEvent(id, args, nil); err != nil {
		t.Errorf("platform-wide event by a system actor: err = %v", err)
	}
}

func TestNewAuditEvent_Invalid(t *testing.T) {
	t.Parallel()

	nilMerchant := uuid.Nil
	tests := []struct {
		name   string
		mutate func(*auditEventArgs)
	}{
		{"nil id", func(a *auditEventArgs) { a.id = uuid.Nil }},
		{"nil merchant id", func(a *auditEventArgs) { a.merchantID = &nilMerchant }},
		{"no action", func(a *auditEventArgs) { a.action = "" }},
		{"no entity type", func(a *auditEventArgs) { a.entityType = "" }},
		{"no entity id", func(a *auditEventArgs) { a.entityID = "" }},
		{"unknown actor type", func(a *auditEventArgs) { a.by.Type = "robot" }},
		{"no actor id", func(a *auditEventArgs) { a.by.ID = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			args := validAuditEventArgs()
			tt.mutate(&args)
			if _, err := newAuditEvent(args.id, args, nil); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

// chainedEvents builds and chains n events, merchant and platform actions in
// turn, starting at the genesis hash.
func chainedEvents(t *testing.T, n int) []domain.AuditEvent {
	t.Helper()
	merchantID := uuid.New()
	prev := domain.GenesisAuditHash()
	events := make([]domain.AuditEvent, 0, n)
	for i := range n {
		args := validAuditEventArgs()
		args.merchantID = &merchantID
		if i%2 == 1 {
			args.merchantID = nil
			args.by = actor.Actor{Type: actor.TypeSystem, ID: fixtureSystemActorID}
		}
		e, err := newAuditEvent(args.id, args, map[string]any{"seq": i, "role": "admin"})
		if err != nil {
			t.Fatalf("NewAuditEvent err = %v", err)
		}
		chained, err := e.Chain(prev)
		if err != nil {
			t.Fatalf("Chain err = %v", err)
		}
		events = append(events, chained)
		prev = chained.Hash
	}
	return events
}

// AUD1: recomputing the chain across merchant and platform events verifies.
func TestVerifyAuditChain_MixedMerchantAndPlatformEvents(t *testing.T) {
	t.Parallel()

	events := chainedEvents(t, 6)
	if err := domain.VerifyAuditChain(events); err != nil {
		t.Fatalf("VerifyAuditChain err = %v", err)
	}
	if !bytes.Equal(events[0].PrevHash, make([]byte, domain.AuditHashSize)) {
		t.Errorf("first prev_hash = %x, want %d zero bytes", events[0].PrevHash, domain.AuditHashSize)
	}
	if events[1].MerchantID != nil {
		t.Errorf("platform event has merchant id %v", events[1].MerchantID)
	}
	if err := domain.VerifyAuditChain(nil); err != nil {
		t.Errorf("empty chain: err = %v", err)
	}
}

func TestVerifyAuditChain_DetectsTampering(t *testing.T) {
	t.Parallel()

	otherMerchant := uuid.New()
	tests := []struct {
		name   string
		tamper func(*domain.AuditEvent)
	}{
		{"action", func(e *domain.AuditEvent) { e.Action = "api_key.revoked" }},
		{"entity type", func(e *domain.AuditEvent) { e.EntityType = "membership" }},
		{"entity id", func(e *domain.AuditEvent) { e.EntityID = uuid.NewString() }},
		{"merchant id", func(e *domain.AuditEvent) { e.MerchantID = &otherMerchant }},
		{"merchant id removed", func(e *domain.AuditEvent) { e.MerchantID = nil }},
		{"actor type", func(e *domain.AuditEvent) { e.Actor.Type = actor.TypePlatformUser }},
		{"actor id", func(e *domain.AuditEvent) { e.Actor.ID = uuid.NewString() }},
		{"request id", func(e *domain.AuditEvent) { e.Actor.RequestID = "req-other" }},
		{"data", func(e *domain.AuditEvent) { e.Data = map[string]any{"seq": 0, "role": "owner"} }},
		{"occurred at", func(e *domain.AuditEvent) { e.OccurredAt = e.OccurredAt.Add(time.Microsecond) }},
		{"id", func(e *domain.AuditEvent) { e.ID = uuid.New() }},
		{"hash", func(e *domain.AuditEvent) { e.Hash = bytes.Repeat([]byte{1}, domain.AuditHashSize) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			events := chainedEvents(t, 4)
			tt.tamper(&events[2])
			if err := domain.VerifyAuditChain(events); !errors.Is(err, domain.ErrAuditChainBroken) {
				t.Fatalf("err = %v, want ErrAuditChainBroken", err)
			}
		})
	}
}

func TestVerifyAuditChain_DetectsReorderAndGaps(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		reshape func([]domain.AuditEvent) []domain.AuditEvent
	}{
		{"swapped", func(e []domain.AuditEvent) []domain.AuditEvent {
			e[1], e[2] = e[2], e[1]
			return e
		}},
		{"removed", func(e []domain.AuditEvent) []domain.AuditEvent { return append(e[:1], e[2:]...) }},
		{"first removed", func(e []domain.AuditEvent) []domain.AuditEvent { return e[1:] }},
		{"duplicated", func(e []domain.AuditEvent) []domain.AuditEvent {
			return append([]domain.AuditEvent{e[0], e[1]}, e[1:]...)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			events := tt.reshape(chainedEvents(t, 4))
			if err := domain.VerifyAuditChain(events); !errors.Is(err, domain.ErrAuditChainBroken) {
				t.Fatalf("err = %v, want ErrAuditChainBroken", err)
			}
		})
	}
}

// goldenAuditHash pins the canonical form: changing it breaks every stored
// chain, so this test must fail first.
const goldenAuditHash = "0f95ebceb73f39efd696423ab04b393f873e8fc3e613742787f46ae9052a00f3"

func TestAuditEventComputeHash_Golden(t *testing.T) {
	t.Parallel()

	merchantID := uuid.MustParse("6f1c2a52-6d0e-4d4c-9a54-3c1f0f6b8e01")
	e := domain.AuditEvent{
		ID:         uuid.MustParse("0b7f6c3e-2d1a-4b8e-9f3c-5a6d7e8f9a0b"),
		MerchantID: &merchantID,
		Action:     fixtureAction,
		EntityType: fixtureEntityType,
		EntityID:   "8d2e4f6a-1b3c-4d5e-8f7a-9b0c1d2e3f4a",
		Actor:      actor.Actor{Type: actor.TypeUser, ID: "user-1", RequestID: fixtureRequestID},
		Data:       map[string]any{"name": "ci", "scopes": []any{"payments.read"}, "count": 2},
		OccurredAt: fixtureNow,
	}
	chained, err := e.Chain(domain.GenesisAuditHash())
	if err != nil {
		t.Fatalf("Chain err = %v", err)
	}
	if got := hex.EncodeToString(chained.Hash); got != goldenAuditHash {
		t.Errorf("hash = %s, want %s", got, goldenAuditHash)
	}
}

func TestAuditEventComputeHash_FieldBoundaries(t *testing.T) {
	t.Parallel()

	a, err := newAuditEvent(uuid.New(), validAuditEventArgs(), nil)
	if err != nil {
		t.Fatalf("NewAuditEvent err = %v", err)
	}
	a.Action, a.EntityType = "ab", "c"
	b := a
	b.Action, b.EntityType = "a", "bc"
	chainedA, errA := a.Chain(domain.GenesisAuditHash())
	chainedB, errB := b.Chain(domain.GenesisAuditHash())
	if errA != nil || errB != nil {
		t.Fatalf("Chain err = %v, %v", errA, errB)
	}
	if bytes.Equal(chainedA.Hash, chainedB.Hash) {
		t.Error("moving a byte between action and entity_type kept the hash")
	}
}

func TestAuditEventChain_NormalizesInput(t *testing.T) {
	t.Parallel()

	args := validAuditEventArgs()
	brasilia := time.FixedZone("BRT", -3*60*60)
	local := time.Date(2026, 11, 28, 9, 0, 0, 123456789, brasilia)
	e, err := domain.NewAuditEvent(args.id, args.merchantID, args.action, args.entityType, args.entityID, args.by, nil, local)
	if err != nil {
		t.Fatalf("NewAuditEvent err = %v", err)
	}
	chained, err := e.Chain(domain.GenesisAuditHash())
	if err != nil {
		t.Fatalf("Chain err = %v", err)
	}
	want := time.Date(2026, 11, 28, 12, 0, 0, 123456000, time.UTC)
	if !chained.OccurredAt.Equal(want) || chained.OccurredAt.Location() != time.UTC {
		t.Errorf("occurred_at = %v, want %v", chained.OccurredAt, want)
	}
	if chained.Data == nil || len(chained.Data) != 0 {
		t.Errorf("nil data chained as %v, want an empty map", chained.Data)
	}
	if e.PrevHash != nil || e.Hash != nil {
		t.Error("Chain changed the receiver")
	}
}

func TestAuditEventChain_RejectsBadPrevHash(t *testing.T) {
	t.Parallel()

	e, err := newAuditEvent(uuid.New(), validAuditEventArgs(), nil)
	if err != nil {
		t.Fatalf("NewAuditEvent err = %v", err)
	}
	for _, prev := range [][]byte{nil, make([]byte, domain.AuditHashSize-1)} {
		if _, err := e.Chain(prev); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("Chain(%d bytes) err = %v, want ErrValidation", len(prev), err)
		}
	}
}

func TestAuditEventChain_RejectsSensitiveData(t *testing.T) {
	t.Parallel()

	e, err := newAuditEvent(uuid.New(), validAuditEventArgs(), map[string]any{"secret": fixtureSensitiveValue})
	if err != nil {
		t.Fatalf("NewAuditEvent err = %v", err)
	}
	if _, err := e.Chain(domain.GenesisAuditHash()); !errors.Is(err, domain.ErrAuditDataSensitiveKey) {
		t.Fatalf("err = %v, want ErrAuditDataSensitiveKey", err)
	}
}

func TestSanitizeAuditData_RejectsDenylistedKeys(t *testing.T) {
	t.Parallel()

	v := fixtureSensitiveValue
	tests := []struct {
		name string
		data map[string]any
	}{
		{"password", map[string]any{"password": v}},
		{"upper case", map[string]any{"PASSWORD": v}},
		{"new password", map[string]any{"new_password": v}},
		{"secret", map[string]any{"client_secret": v}},
		{"token", map[string]any{"refresh_token": v}},
		{"camel case token", map[string]any{"accessToken": v}},
		{"card token", map[string]any{"card_token": v}},
		{"hash", map[string]any{"hash": v}},
		{"key hash", map[string]any{"key-hash": v}},
		{"email", map[string]any{"Email": v}},
		{"contact email", map[string]any{"contact_email": v}},
		{"camel case email", map[string]any{"contactEmail": v}},
		{"masked email", map[string]any{"email_masked": v}},
		{"camel case hash", map[string]any{"keyHash": v}},
		{"pan", map[string]any{"PAN": v}},
		{"card pan", map[string]any{"card_pan": v}},
		{"cvv", map[string]any{"cvv": v}},
		{"emails", map[string]any{"emails": v}},
		{"user email in one word", map[string]any{"useremail": v}},
		{"contact email in one word", map[string]any{"contactemail": v}},
		{"e_mail", map[string]any{"e_mail": v}},
		{"email acronym", map[string]any{"EMAILAddress": v}},
		{"email with digit", map[string]any{"email1": v}},
		{"hashes", map[string]any{"hashes": v}},
		{"hash acronym", map[string]any{"HASHValue": v}},
		{"hash with digit", map[string]any{"hash2": v}},
		{"hash in one word", map[string]any{"passwordhash": v}},
		{"pans", map[string]any{"pans": v}},
		{"pans acronym", map[string]any{"PANs": v}},
		{"pans acronym before a word", map[string]any{"PANsList": v}},
		{"pan acronym", map[string]any{"PANNumber": v}},
		{"pan with digit", map[string]any{"pan1": v}},
		{"card number", map[string]any{"card_number": v}},
		{"camel case card number", map[string]any{"cardNumber": v}},
		{"card number in one word", map[string]any{"cardnumber": v}},
		{"nested", map[string]any{"user": map[string]any{"profile": map[string]any{"email": v}}}},
		{"in array", map[string]any{"keys": []any{map[string]any{"name": "a"}, map[string]any{"secret": v}}}},
		{"struct field", map[string]any{"changes": struct{ Password string }{v}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := domain.SanitizeAuditData(tt.data)
			if !errors.Is(err, domain.ErrAuditDataSensitiveKey) || !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrAuditDataSensitiveKey and ErrValidation", err)
			}
			if strings.Contains(err.Error(), v) {
				t.Errorf("error %q leaks the value", err)
			}
		})
	}
}

// The error names the full key path of the denylisted key, never its value.
func TestSanitizeAuditData_ErrorNamesKeyPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		data map[string]any
		path string
	}{
		{map[string]any{"user": map[string]any{"contactEmail": fixtureSensitiveValue}}, `"user.contactEmail"`},
		{map[string]any{"cards": []any{map[string]any{"PANNumber": fixtureSensitiveValue}}}, `"cards[0].PANNumber"`},
	}
	for _, tt := range tests {
		_, err := domain.SanitizeAuditData(tt.data)
		if !errors.Is(err, domain.ErrAuditDataSensitiveKey) {
			t.Fatalf("err = %v, want ErrAuditDataSensitiveKey", err)
		}
		if !strings.Contains(err.Error(), tt.path) || strings.Contains(err.Error(), fixtureSensitiveValue) {
			t.Errorf("error %q: want the path %s and not the value", err, tt.path)
		}
	}
}

// Short denylisted words still let harmless keys that contain them through.
func TestSanitizeAuditData_KeepsKeysThatOnlyContainShortWords(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"span", "timeSpan", "SPAN", "company", "companyName", "expand", "panel", "pancake", "japan"} {
		if _, err := domain.SanitizeAuditData(map[string]any{key: "x"}); err != nil {
			t.Errorf("SanitizeAuditData(%q) err = %v, want nil", key, err)
		}
	}
}

// Sanitizing data that is already sanitized gives the same data and still
// rejects a denylisted key added to it.
func TestSanitizeAuditData_PlainDataIsCheckedInPlace(t *testing.T) {
	t.Parallel()

	first, err := domain.SanitizeAuditData(map[string]any{"seq": 1, "nested": map[string]any{"kind": "rotation"}})
	if err != nil {
		t.Fatalf("SanitizeAuditData err = %v", err)
	}
	second, err := domain.SanitizeAuditData(first)
	if err != nil {
		t.Fatalf("second SanitizeAuditData err = %v", err)
	}
	want, _ := domain.CanonicalAuditData(first)
	got, _ := domain.CanonicalAuditData(second)
	if !bytes.Equal(got, want) {
		t.Errorf("second sanitize = %s, want %s", got, want)
	}

	first["nested"].(map[string]any)["refresh_token"] = fixtureSensitiveValue
	if _, err := domain.SanitizeAuditData(first); !errors.Is(err, domain.ErrAuditDataSensitiveKey) {
		t.Errorf("err = %v, want ErrAuditDataSensitiveKey", err)
	}
}

// Canonical data writes '<', '>' and '&' as is, the bytes any JSON encoder
// without HTML escaping produces.
func TestCanonicalAuditData_DoesNotEscapeHTML(t *testing.T) {
	t.Parallel()

	got, err := domain.CanonicalAuditData(map[string]any{"note": "<a&b>"})
	if err != nil {
		t.Fatalf("CanonicalAuditData err = %v", err)
	}
	if want := `{"note":"<a&b>"}`; string(got) != want {
		t.Errorf("CanonicalAuditData = %s, want %s", got, want)
	}
}

// Chain validates the event itself: a struct literal or a mutated copy that
// NewAuditEvent would have refused is never chained.
func TestAuditEventChain_RejectsMalformedEvent(t *testing.T) {
	t.Parallel()

	nilMerchant := uuid.Nil
	tests := []struct {
		name   string
		mutate func(*domain.AuditEvent)
	}{
		{"nil id", func(e *domain.AuditEvent) { e.ID = uuid.Nil }},
		{"nil merchant id", func(e *domain.AuditEvent) { e.MerchantID = &nilMerchant }},
		{"no action", func(e *domain.AuditEvent) { e.Action = "" }},
		{"no entity type", func(e *domain.AuditEvent) { e.EntityType = "" }},
		{"no entity id", func(e *domain.AuditEvent) { e.EntityID = "" }},
		{"unknown actor type", func(e *domain.AuditEvent) { e.Actor.Type = "robot" }},
		{"no actor id", func(e *domain.AuditEvent) { e.Actor.ID = "" }},
		{"zero value", func(e *domain.AuditEvent) { *e = domain.AuditEvent{} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			args := validAuditEventArgs()
			e, err := newAuditEvent(args.id, args, nil)
			if err != nil {
				t.Fatalf("NewAuditEvent err = %v", err)
			}
			tt.mutate(&e)
			if err := e.Validate(); !errors.Is(err, domain.ErrValidation) {
				t.Errorf("Validate err = %v, want ErrValidation", err)
			}
			if _, err := e.Chain(domain.GenesisAuditHash()); !errors.Is(err, domain.ErrValidation) {
				t.Errorf("Chain err = %v, want ErrValidation", err)
			}
		})
	}
}

func TestSanitizeAuditData_KeepsAllowedData(t *testing.T) {
	t.Parallel()

	const bigNumber = "9007199254740993" // above 2^53: a float64 would round it
	data := map[string]any{
		"name":      "ci key",
		"company":   "Acme",
		"span":      "24h",
		"timeSpan":  "1h",
		"recipient": "a***@example.com",
		"role":      "admin",
		"scopes":    []any{"payments.read", "payments.write"},
		"count":     json.Number(bigNumber),
		"active":    true,
		"previous":  nil,
		"nested":    map[string]any{"kind": "rotation"},
	}
	got, err := domain.SanitizeAuditData(data)
	if err != nil {
		t.Fatalf("SanitizeAuditData err = %v", err)
	}
	canonical, err := domain.CanonicalAuditData(got)
	if err != nil {
		t.Fatalf("CanonicalAuditData err = %v", err)
	}
	if !strings.Contains(string(canonical), `"count":`+bigNumber) {
		t.Errorf("canonical data %s lost the number %s", canonical, bigNumber)
	}
	if !strings.HasPrefix(string(canonical), `{"active":true,"company":"Acme"`) {
		t.Errorf("canonical data %s is not key-sorted", canonical)
	}

	empty, err := domain.SanitizeAuditData(nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("SanitizeAuditData(nil) = %v, %v; want an empty map", empty, err)
	}
}

func TestSanitizeAuditData_RejectsNonJSON(t *testing.T) {
	t.Parallel()

	if _, err := domain.SanitizeAuditData(map[string]any{"ch": make(chan int)}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
}

func TestDecodeAuditData_RejectsNonObject(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{`null`, `[]`, `"x"`, `{`} {
		if _, err := domain.DecodeAuditData([]byte(raw)); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("DecodeAuditData(%s) err = %v, want ErrValidation", raw, err)
		}
	}
}
