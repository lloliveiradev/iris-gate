package domain_test

import "time"

// Fake values shared by the domain tests. None is a real credential.
const (
	fixtureLocal            = "member"
	fixtureHostLabel        = "example"
	fixtureTLD              = "com"
	fixtureDomain           = fixtureHostLabel + "." + fixtureTLD
	fixtureEmail            = fixtureLocal + "@" + fixtureDomain
	fixtureMixedCaseLocal   = "Member"
	fixtureMixedCaseDomain  = "Example." + fixtureTLD
	fixtureMixedCaseEmail   = fixtureMixedCaseLocal + "@" + fixtureMixedCaseDomain
	fixtureCanonicalEmail   = fixtureMixedCaseLocal + "@" + fixtureDomain
	fixtureUpperDomainEmail = fixtureMixedCaseLocal + "@EXAMPLE." + fixtureTLD
	fixtureBadEmail         = "not-an-email"
	// fixtureDisplayNameEmail and the forms below are the same mailbox written
	// so citext would store a second row, or so the mailer would refuse it.
	fixtureDisplayNameEmail  = "Name <" + fixtureEmail + ">"
	fixtureTightDisplayEmail = "Name<" + fixtureEmail + ">"
	fixtureAngleAddrEmail    = "<" + fixtureEmail + ">"
	fixtureQuotedLocalEmail  = `"` + fixtureLocal + `"@` + fixtureDomain
	fixtureControlNULEmail   = fixtureLocal + "\x00@" + fixtureDomain
	fixtureControlLFEmail    = fixtureLocal + "\n@" + fixtureDomain
	fixtureControlCREmail    = fixtureLocal + "\r@" + fixtureDomain
	fixtureTrailingLFEmail   = "\n" + fixtureEmail + "\r\n"
	fixtureTabEmail          = fixtureLocal + "\t@" + fixtureDomain
	fixtureNBSPEmail         = fixtureLocal + "\u00a0@" + fixtureDomain
	fixtureSpacedEmail       = fixtureLocal + " @" + fixtureDomain
	fixtureDotDotEmail       = fixtureLocal + "@" + fixtureHostLabel + ".." + fixtureTLD
	fixtureNoDotEmail        = fixtureLocal + "@localhost"
	fixtureDocument          = "12345678000199"
	fixtureLegalName         = "ACME Pagamentos LTDA"
	fixtureTokenHash         = "fixture-sha256-token-hash"
	fixtureActorRef          = "user:fixture"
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
