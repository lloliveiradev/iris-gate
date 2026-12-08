package domain_test

import "time"

// Fake values shared by the domain tests. None is a real credential.
const (
	fixtureEmail          = "member@example.com"
	fixtureMixedCaseEmail = "Member@Example.com"
	fixtureBadEmail       = "not-an-email"
	fixtureTokenHash      = "fixture-sha256-token-hash"
	fixtureActorRef       = "user:fixture"
	// fixturePasswordHash and fixturePasswordHashNext open like an Argon2id
	// PHC string. They are not real hashes.
	fixturePasswordHash      = "$argon2id$fixture-password-hash"
	fixturePasswordHashNext  = "$argon2id$fixture-password-hash-next"
	fixturePlaintextPassword = "plaintext-password"
	fixtureWhitespaceHash    = "   "
	fixturePasswordUnit      = "a"
	// fixtureMultibyteUnit is U+00E9: one rune, two bytes.
	fixtureMultibyteUnit = "\u00e9"
	// fixtureShortPassword is 11 runes, one below the minimum.
	fixtureShortPassword = "short-passw"
)

// fixtureNow is the fixed clock of the domain tests.
var fixtureNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// fixtureExpiry is an expiry after fixtureNow.
var fixtureExpiry = fixtureNow.Add(time.Hour)
