package domain_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

const (
	fixtureKeyPrefix = "abcdef0123456789"           // gitleaks:allow fixture: not a real API key
	fixtureKeySecret = "secret-payload-base64url-x" // gitleaks:allow fixture: not a real API key
)

func TestParseToken_RoundTrip(t *testing.T) {
	t.Parallel()

	got, err := domain.ParseToken(domain.FormatToken(fixtureKeyPrefix, fixtureKeySecret))
	if err != nil {
		t.Fatalf("ParseToken err = %v", err)
	}
	want := domain.APIKeyToken{Kind: domain.APIKeySecret, Prefix: fixtureKeyPrefix, Secret: fixtureKeySecret}
	if got != want {
		t.Fatalf("ParseToken = %+v, want %+v", got, want)
	}
}

func TestParseToken_Kinds(t *testing.T) {
	t.Parallel()

	cases := map[string]domain.APIKeyToken{
		"irk_" + fixtureKeyPrefix + "." + fixtureKeySecret: {
			Kind: domain.APIKeySecret, Prefix: fixtureKeyPrefix, Secret: fixtureKeySecret,
		},
		"irr_" + fixtureKeyPrefix + "." + fixtureKeySecret: {
			Kind: domain.APIKeyRestricted, Prefix: fixtureKeyPrefix, Secret: fixtureKeySecret,
		},
		"ipk_" + fixtureKeyPrefix: {Kind: domain.APIKeyPublishable, Prefix: fixtureKeyPrefix},
	}
	for token, want := range cases {
		t.Run(string(want.Kind), func(t *testing.T) {
			t.Parallel()
			got, err := domain.ParseToken(token)
			if err != nil {
				t.Fatalf("ParseToken err = %v", err)
			}
			if got != want {
				t.Fatalf("ParseToken = %+v, want %+v", got, want)
			}
			if !domain.HasAPIKeyScheme(token) {
				t.Fatal("HasAPIKeyScheme = false, want true")
			}
		})
	}
}

func TestParseToken_Invalid(t *testing.T) {
	t.Parallel()

	cases := []string{
		"",
		"plain-string",
		"irk_only-prefix",
		"irk_.empty-prefix",
		"irk_prefix.",
		"irr_only-prefix",
		"irr_.empty-prefix",
		"irr_prefix.",
		"ipk_",
		"ipk_prefix.secret",
		"wrong_prefix.secret",
		"IRK_prefix.secret",
	}
	for _, in := range cases {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			_, err := domain.ParseToken(in)
			if !errors.Is(err, domain.ErrAPIKeyInvalid) {
				t.Fatalf("ParseToken(%q) err = %v, want ErrAPIKeyInvalid", in, err)
			}
		})
	}
}

func TestHasAPIKeyScheme_RejectsOtherTokens(t *testing.T) {
	t.Parallel()

	for _, token := range []string{"", "irk", "header.payload.signature", "wrong_prefix.secret", "bearer_irk_x"} {
		if domain.HasAPIKeyScheme(token) {
			t.Errorf("HasAPIKeyScheme(%q) = true, want false", token)
		}
	}
}

func TestAPIKey_IsExpiredAt(t *testing.T) {
	t.Parallel()

	past, future := fixtureNow.Add(-time.Second), fixtureNow.Add(time.Second)
	cases := map[string]struct {
		expiresAt *time.Time
		want      bool
	}{
		"no expiry":         {nil, false},
		"expiry in future":  {&future, false},
		"expiry is now":     {&fixtureNow, true},
		"expiry has passed": {&past, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := (domain.APIKey{ExpiresAt: tc.expiresAt}).IsExpiredAt(fixtureNow); got != tc.want {
				t.Fatalf("IsExpiredAt = %v, want %v", got, tc.want)
			}
		})
	}
}

// Fake key material of the lifecycle tests. None is a real credential.
const (
	fixtureSuccessorPrefix = "fedcba9876543210"                  // gitleaks:allow fixture: not a real API key
	fixtureKeyHash         = "fixture-argon2id-predecessor-hash" // gitleaks:allow fixture: not a real API key
	fixtureSuccessorHash   = "fixture-argon2id-successor-hash"   // gitleaks:allow fixture: not a real API key
	fixtureKeyName         = "checkout backend"
)

// apiKeyKinds lists every API key kind.
var apiKeyKinds = []domain.APIKeyKind{domain.APIKeySecret, domain.APIKeyRestricted, domain.APIKeyPublishable}

// activeAPIKey returns an active key of kind, without expiry, created a day
// before fixtureNow. A publishable key has no hash.
func activeAPIKey(kind domain.APIKeyKind) domain.APIKey {
	hash := fixtureKeyHash
	if kind == domain.APIKeyPublishable {
		hash = ""
	}
	return domain.APIKey{
		ID:             uuid.New(),
		MerchantID:     uuid.New(),
		Kind:           kind,
		Name:           fixtureKeyName,
		Prefix:         fixtureKeyPrefix,
		Hash:           hash,
		Status:         domain.APIKeyActive,
		Scopes:         []string{string(domain.PermPaymentsRead), string(domain.PermPaymentsWrite)},
		CreatedByActor: fixtureActorRef,
		CreatedAt:      fixtureNow.Add(-24 * time.Hour),
	}
}

// successorMaterial returns the caller's material for a successor of kind.
func successorMaterial(kind domain.APIKeyKind) domain.APIKeySuccessor {
	hash := fixtureSuccessorHash
	if kind == domain.APIKeyPublishable {
		hash = ""
	}
	return domain.APIKeySuccessor{
		ID:             uuid.New(),
		Prefix:         fixtureSuccessorPrefix,
		Hash:           hash,
		CreatedByActor: fixtureActorRef,
	}
}

// rollDefault rolls key at fixtureNow with the default overlap and a valid
// successor of its kind.
func rollDefault(key domain.APIKey) (domain.APIKey, domain.APIKey, error) {
	return key.Roll(fixtureNow, domain.DefaultRollOverlap, successorMaterial(key.Kind))
}

func TestAPIKey_Roll_Successor(t *testing.T) {
	t.Parallel()

	for _, kind := range apiKeyKinds {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			key, material := activeAPIKey(kind), successorMaterial(kind)

			predecessor, next, err := key.Roll(fixtureNow, domain.DefaultRollOverlap, material)
			if err != nil {
				t.Fatalf("Roll err = %v", err)
			}
			want := domain.APIKey{
				ID:             material.ID,
				MerchantID:     key.MerchantID,
				Kind:           kind,
				Name:           fixtureKeyName,
				Prefix:         fixtureSuccessorPrefix,
				Hash:           material.Hash,
				Status:         domain.APIKeyActive,
				Scopes:         key.Scopes,
				CreatedByActor: fixtureActorRef,
				CreatedAt:      fixtureNow,
			}
			if !reflect.DeepEqual(next, want) {
				t.Fatalf("successor = %+v, want %+v", next, want)
			}
			if predecessor.ID != key.ID || predecessor.Status != domain.APIKeyActive {
				t.Fatalf("predecessor = %+v, want the rolled key, still active", predecessor)
			}
			wantExpiry := fixtureNow.Add(domain.DefaultRollOverlap)
			if predecessor.ExpiresAt == nil || !predecessor.ExpiresAt.Equal(wantExpiry) {
				t.Fatalf("predecessor.ExpiresAt = %v, want %v", predecessor.ExpiresAt, wantExpiry)
			}
		})
	}
}

func TestAPIKey_Roll_ScopesAreCopied(t *testing.T) {
	t.Parallel()

	key := activeAPIKey(domain.APIKeyRestricted)
	predecessor, next, err := rollDefault(key)
	if err != nil {
		t.Fatalf("Roll err = %v", err)
	}
	next.Scopes[0] = string(domain.PermPaymentsCapture)
	if predecessor.Scopes[0] != string(domain.PermPaymentsRead) || key.Scopes[0] != string(domain.PermPaymentsRead) {
		t.Fatalf("mutating the successor scopes changed the predecessor: %v", predecessor.Scopes)
	}
}

func TestAPIKey_Roll_DoesNotMutateReceiver(t *testing.T) {
	t.Parallel()

	key := activeAPIKey(domain.APIKeySecret)
	expiry := fixtureNow.Add(48 * time.Hour)
	key.ExpiresAt = &expiry
	original := key
	original.Scopes = slices.Clone(key.Scopes)

	if _, _, err := rollDefault(key); err != nil {
		t.Fatalf("Roll err = %v", err)
	}
	if !reflect.DeepEqual(key, original) || !expiry.Equal(fixtureNow.Add(48*time.Hour)) {
		t.Fatalf("receiver = %+v, want unchanged %+v", key, original)
	}
}

func TestAPIKey_Roll_Overlap(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		overlap time.Duration
		wantErr error
	}{
		"zero":          {0, nil},
		"default 24h":   {domain.DefaultRollOverlap, nil},
		"maximum 168h":  {domain.MaxRollOverlap, nil},
		"above maximum": {domain.MaxRollOverlap + time.Nanosecond, domain.ErrRollOverlapOutOfRange},
		"negative":      {-time.Nanosecond, domain.ErrRollOverlapOutOfRange},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			predecessor, _, err := activeAPIKey(domain.APIKeySecret).
				Roll(fixtureNow, tc.overlap, successorMaterial(domain.APIKeySecret))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Roll err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr != nil {
				return
			}
			if want := fixtureNow.Add(tc.overlap); !predecessor.ExpiresAt.Equal(want) {
				t.Fatalf("predecessor.ExpiresAt = %v, want %v", predecessor.ExpiresAt, want)
			}
		})
	}
}

func TestAPIKey_Roll_OverlapConstants(t *testing.T) {
	t.Parallel()

	if domain.DefaultRollOverlap != 24*time.Hour || domain.MaxRollOverlap != 168*time.Hour {
		t.Fatalf("overlap bounds = %v default, %v max; want 24h and 168h",
			domain.DefaultRollOverlap, domain.MaxRollOverlap)
	}
}

func TestAPIKey_Roll_ZeroOverlapRetiresPredecessorNow(t *testing.T) {
	t.Parallel()

	predecessor, next, err := activeAPIKey(domain.APIKeySecret).
		Roll(fixtureNow, 0, successorMaterial(domain.APIKeySecret))
	if err != nil {
		t.Fatalf("Roll err = %v", err)
	}
	if predecessor.IsUsable(fixtureNow) {
		t.Fatal("predecessor.IsUsable(now) = true, want false after a zero overlap")
	}
	if !next.IsUsable(fixtureNow) {
		t.Fatal("successor.IsUsable(now) = false, want true")
	}
}

func TestAPIKey_Roll_NeverLengthensPredecessor(t *testing.T) {
	t.Parallel()

	overlapEnd := fixtureNow.Add(domain.DefaultRollOverlap)
	earlier, later := fixtureNow.Add(time.Second), fixtureNow.Add(48*time.Hour)
	cases := map[string]struct {
		expiresAt time.Time
		want      time.Time
	}{
		"earlier expiry is kept":    {earlier, earlier},
		"later expiry is shortened": {later, overlapEnd},
		"same expiry is kept":       {overlapEnd, overlapEnd},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			key := activeAPIKey(domain.APIKeySecret)
			key.ExpiresAt = &tc.expiresAt
			predecessor, _, err := rollDefault(key)
			if err != nil {
				t.Fatalf("Roll err = %v", err)
			}
			if !predecessor.ExpiresAt.Equal(tc.want) {
				t.Fatalf("predecessor.ExpiresAt = %v, want %v", predecessor.ExpiresAt, tc.want)
			}
		})
	}
}

func TestAPIKey_Roll_Refused(t *testing.T) {
	t.Parallel()

	past := fixtureNow.Add(-time.Second)
	revoked, _ := activeAPIKey(domain.APIKeySecret).Revoke(fixtureNow.Add(-time.Hour))
	revokedAndExpired := revoked
	revokedAndExpired.ExpiresAt = &past
	expiresNow, expiredBefore := activeAPIKey(domain.APIKeySecret), activeAPIKey(domain.APIKeySecret)
	expiresNow.ExpiresAt, expiredBefore.ExpiresAt = &fixtureNow, &past

	cases := map[string]struct {
		key     domain.APIKey
		wantErr error
	}{
		"revoked":             {revoked, domain.ErrAPIKeyRevoked},
		"revoked and expired": {revokedAndExpired, domain.ErrAPIKeyRevoked},
		"expires exactly now": {expiresNow, domain.ErrAPIKeyExpired},
		"expired before now":  {expiredBefore, domain.ErrAPIKeyExpired},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := rollDefault(tc.key); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Roll err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestAPIKey_Roll_HashMustFitKind(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		kind domain.APIKeyKind
		hash string
	}{
		"secret without hash":     {domain.APIKeySecret, ""},
		"restricted without hash": {domain.APIKeyRestricted, ""},
		"publishable with hash":   {domain.APIKeyPublishable, fixtureSuccessorHash},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			material := successorMaterial(tc.kind)
			material.Hash = tc.hash
			_, _, err := activeAPIKey(tc.kind).Roll(fixtureNow, domain.DefaultRollOverlap, material)
			if !errors.Is(err, domain.ErrAPIKeyInvalid) {
				t.Fatalf("Roll err = %v, want ErrAPIKeyInvalid", err)
			}
		})
	}
}

func TestAPIKey_Roll_RequiresSuccessorMaterial(t *testing.T) {
	t.Parallel()

	cases := map[string]func(*domain.APIKeySuccessor){
		"id":               func(s *domain.APIKeySuccessor) { s.ID = uuid.Nil },
		"prefix":           func(s *domain.APIKeySuccessor) { s.Prefix = "" },
		"created by actor": func(s *domain.APIKeySuccessor) { s.CreatedByActor = "" },
	}
	for name, unset := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			material := successorMaterial(domain.APIKeySecret)
			unset(&material)
			_, _, err := activeAPIKey(domain.APIKeySecret).Roll(fixtureNow, domain.DefaultRollOverlap, material)
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("Roll err = %v, want ErrValidation", err)
			}
		})
	}
}

func TestRollOverlap(t *testing.T) {
	t.Parallel()

	ptr := func(d time.Duration) *time.Duration { return &d }
	cases := map[string]struct {
		requested *time.Duration
		want      time.Duration
		wantErr   error
	}{
		"nil is the default": {nil, domain.DefaultRollOverlap, nil},
		"zero":               {ptr(0), 0, nil},
		"within range":       {ptr(time.Hour), time.Hour, nil},
		"maximum":            {ptr(domain.MaxRollOverlap), domain.MaxRollOverlap, nil},
		"above maximum":      {ptr(domain.MaxRollOverlap + time.Nanosecond), 0, domain.ErrRollOverlapOutOfRange},
		"negative":           {ptr(-time.Nanosecond), 0, domain.ErrRollOverlapOutOfRange},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := domain.RollOverlap(tc.requested)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("RollOverlap err = %v, want %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("RollOverlap = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAPIKey_Revoke(t *testing.T) {
	t.Parallel()

	key := activeAPIKey(domain.APIKeySecret)
	first, changed := key.Revoke(fixtureNow)
	if !changed {
		t.Fatal("first Revoke changed = false, want true")
	}
	if first.Status != domain.APIKeyRevoked || first.RevokedAt == nil || !first.RevokedAt.Equal(fixtureNow) {
		t.Fatalf("first Revoke = status %q, revoked_at %v; want revoked at %v", first.Status, first.RevokedAt, fixtureNow)
	}
	if key.IsRevoked() || key.RevokedAt != nil {
		t.Fatal("Revoke changed its receiver")
	}

	second, changed := first.Revoke(fixtureNow.Add(time.Hour))
	if changed {
		t.Fatal("second Revoke changed = true, want false")
	}
	if !reflect.DeepEqual(second, first) || !second.RevokedAt.Equal(fixtureNow) {
		t.Fatalf("second Revoke = %+v, want the key as is %+v", second, first)
	}
}

func TestAPIKey_Revoke_ExpiredKey(t *testing.T) {
	t.Parallel()

	key := activeAPIKey(domain.APIKeySecret)
	past := fixtureNow.Add(-time.Hour)
	key.ExpiresAt = &past
	revoked, changed := key.Revoke(fixtureNow)
	if !changed || !revoked.IsRevoked() || revoked.RevokedAt == nil || !revoked.RevokedAt.Equal(fixtureNow) {
		t.Fatalf("Revoke of an expired key = %+v, changed %v; want revoked at now", revoked, changed)
	}
}

func TestAPIKey_IsUsable(t *testing.T) {
	t.Parallel()

	past, future := fixtureNow.Add(-time.Second), fixtureNow.Add(time.Second)
	cases := map[string]struct {
		status    domain.APIKeyStatus
		expiresAt *time.Time
		want      bool
	}{
		"active without expiry":        {domain.APIKeyActive, nil, true},
		"active before expiry":         {domain.APIKeyActive, &future, true},
		"active at expiry":             {domain.APIKeyActive, &fixtureNow, false},
		"active after expiry":          {domain.APIKeyActive, &past, false},
		"revoked without revoked_at":   {domain.APIKeyRevoked, nil, false},
		"revoked with a future expiry": {domain.APIKeyRevoked, &future, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			key := domain.APIKey{Status: tc.status, ExpiresAt: tc.expiresAt}
			if got := key.IsUsable(fixtureNow); got != tc.want {
				t.Fatalf("IsUsable = %v, want %v", got, tc.want)
			}
		})
	}
}

// aliasProbeKey returns a key that carries every reference field (scopes,
// expires_at, last_used_at) and, separately, the value it must still equal
// after a method ran on it. The two share no memory: want is built from its own
// literals, so an alias that leaks a mutation into key shows up as a difference.
func aliasProbeKey() (key, want domain.APIKey) {
	key = activeAPIKey(domain.APIKeyRestricted)
	want = key
	key.Scopes = []string{string(domain.PermPaymentsRead), string(domain.PermPaymentsWrite)}
	want.Scopes = []string{string(domain.PermPaymentsRead), string(domain.PermPaymentsWrite)}
	keyExpiry, wantExpiry := fixtureNow.Add(48*time.Hour), fixtureNow.Add(48*time.Hour)
	keyLastUsed, wantLastUsed := fixtureNow.Add(-time.Hour), fixtureNow.Add(-time.Hour)
	key.ExpiresAt, want.ExpiresAt = &keyExpiry, &wantExpiry
	key.LastUsedAt, want.LastUsedAt = &keyLastUsed, &wantLastUsed
	return key, want
}

// scribble overwrites everything a caller could reach through returned: its
// scopes and the time behind each non-nil pointer.
func scribble(returned *domain.APIKey) {
	returned.Scopes[0] = string(domain.PermPaymentsCapture)
	for _, at := range []*time.Time{returned.ExpiresAt, returned.LastUsedAt, returned.RevokedAt} {
		if at != nil {
			*at = time.Time{}
		}
	}
}

func TestAPIKey_Roll_PredecessorDoesNotAliasReceiver(t *testing.T) {
	t.Parallel()

	key, want := aliasProbeKey()
	predecessor, _, err := rollDefault(key)
	if err != nil {
		t.Fatalf("Roll err = %v", err)
	}

	scribble(&predecessor)

	if !reflect.DeepEqual(key, want) {
		t.Fatalf("mutating the predecessor changed the receiver: %+v, want %+v", key, want)
	}
}

func TestAPIKey_Revoke_ResultDoesNotAliasReceiver(t *testing.T) {
	t.Parallel()

	t.Run("active key", func(t *testing.T) {
		t.Parallel()
		key, want := aliasProbeKey()
		revoked, changed := key.Revoke(fixtureNow)
		if !changed {
			t.Fatal("Revoke changed = false, want true")
		}

		scribble(&revoked)

		if !reflect.DeepEqual(key, want) {
			t.Fatalf("mutating the revoked key changed the receiver: %+v, want %+v", key, want)
		}
	})

	t.Run("already revoked key", func(t *testing.T) {
		t.Parallel()
		key, want := aliasProbeKey()
		keyRevokedAt, wantRevokedAt := fixtureNow.Add(-time.Hour), fixtureNow.Add(-time.Hour)
		key.Status, key.RevokedAt = domain.APIKeyRevoked, &keyRevokedAt
		want.Status, want.RevokedAt = domain.APIKeyRevoked, &wantRevokedAt

		again, changed := key.Revoke(fixtureNow)
		if changed {
			t.Fatal("Revoke changed = true, want false")
		}

		scribble(&again)

		if !reflect.DeepEqual(key, want) {
			t.Fatalf("mutating the idempotent result changed the receiver: %+v, want %+v", key, want)
		}
	})
}

func TestAPIKey_Roll_ExpiryAtBoundaryInAnotherZone(t *testing.T) {
	t.Parallel()

	saoPaulo := time.FixedZone("UTC-3", -3*60*60)
	tokyo := time.FixedZone("UTC+9", 9*60*60)
	for _, zone := range []*time.Location{saoPaulo, tokyo} {
		t.Run(zone.String(), func(t *testing.T) {
			t.Parallel()
			now := fixtureNow.In(zone)
			if !now.Equal(fixtureNow) || now.Location() == time.UTC {
				t.Fatalf("now = %v, want the instant %v in zone %v", now, fixtureNow, zone)
			}
			key := activeAPIKey(domain.APIKeySecret)
			key.ExpiresAt = &fixtureNow

			if key.IsUsable(now) {
				t.Error("IsUsable at the expiry instant = true, want false")
			}
			if !key.IsExpiredAt(now) {
				t.Error("IsExpiredAt at the expiry instant = false, want true")
			}
			_, _, err := key.Roll(now, domain.DefaultRollOverlap, successorMaterial(key.Kind))
			if !errors.Is(err, domain.ErrAPIKeyExpired) {
				t.Fatalf("Roll err = %v, want ErrAPIKeyExpired", err)
			}

			if justBefore := now.Add(-time.Nanosecond); !key.IsUsable(justBefore) {
				t.Error("IsUsable one nanosecond before expiry = false, want true")
			}
		})
	}
}

func TestAPIKey_Roll_RollingAgainDoesNotLengthenExpiry(t *testing.T) {
	t.Parallel()

	key := activeAPIKey(domain.APIKeySecret)
	firstOverlap := time.Hour
	predecessor, _, err := key.Roll(fixtureNow, firstOverlap, successorMaterial(key.Kind))
	if err != nil {
		t.Fatalf("first Roll err = %v", err)
	}
	wantExpiry := fixtureNow.Add(firstOverlap)

	again, _, err := predecessor.Roll(fixtureNow, domain.MaxRollOverlap, successorMaterial(key.Kind))
	if err != nil {
		t.Fatalf("second Roll err = %v", err)
	}
	if again.ExpiresAt == nil || !again.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("second Roll predecessor.ExpiresAt = %v, want the earlier %v", again.ExpiresAt, wantExpiry)
	}
}

func TestAPIKey_InputErrorsAreValidation(t *testing.T) {
	t.Parallel()

	tooLong := domain.MaxRollOverlap + time.Nanosecond
	key := activeAPIKey(domain.APIKeySecret)
	_, _, rollErr := key.Roll(fixtureNow, tooLong, successorMaterial(key.Kind))
	_, overlapErr := domain.RollOverlap(&tooLong)
	expiryErr := domain.ValidateAPIKeyExpiry(&fixtureNow, fixtureNow)

	cases := map[string]struct {
		err  error
		want error
	}{
		"Roll overlap":    {rollErr, domain.ErrRollOverlapOutOfRange},
		"RollOverlap":     {overlapErr, domain.ErrRollOverlapOutOfRange},
		"creation expiry": {expiryErr, domain.ErrAPIKeyExpiryNotInFuture},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !errors.Is(tc.err, tc.want) || !errors.Is(tc.err, domain.ErrValidation) {
				t.Fatalf("err = %v, want %v and ErrValidation", tc.err, tc.want)
			}
		})
	}
}

func TestAPIKey_StateErrorsAreNotValidation(t *testing.T) {
	t.Parallel()

	revoked, _ := activeAPIKey(domain.APIKeySecret).Revoke(fixtureNow.Add(-time.Hour))
	expired := activeAPIKey(domain.APIKeySecret)
	expired.ExpiresAt = &fixtureNow
	_, _, revokedErr := rollDefault(revoked)
	_, _, expiredErr := rollDefault(expired)

	cases := map[string]struct {
		err      error
		sentinel error
	}{
		"revoked key": {revokedErr, domain.ErrAPIKeyRevoked},
		"expired key": {expiredErr, domain.ErrAPIKeyExpired},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !errors.Is(tc.err, tc.sentinel) {
				t.Fatalf("Roll err = %v, want %v", tc.err, tc.sentinel)
			}
			for _, notWant := range []error{domain.ErrValidation, domain.ErrAPIKeyInvalid} {
				if errors.Is(tc.err, notWant) || errors.Is(tc.sentinel, notWant) {
					t.Errorf("%v must not be %v", tc.sentinel, notWant)
				}
			}
		})
	}
}

func TestValidateAPIKeyExpiry(t *testing.T) {
	t.Parallel()

	past, future := fixtureNow.Add(-time.Second), fixtureNow.Add(time.Second)
	cases := map[string]struct {
		expiresAt *time.Time
		wantErr   error
	}{
		"nil":          {nil, nil},
		"in future":    {&future, nil},
		"equal to now": {&fixtureNow, domain.ErrAPIKeyExpiryNotInFuture},
		"in the past":  {&past, domain.ErrAPIKeyExpiryNotInFuture},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := domain.ValidateAPIKeyExpiry(tc.expiresAt, fixtureNow); !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateAPIKeyExpiry err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
