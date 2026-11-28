package domain_test

import "time"

// Fake values shared by the domain tests. None is a real credential.
const (
	fixtureEmail     = "member@example.com"
	fixtureBadEmail  = "not-an-email"
	fixtureTokenHash = "fixture-sha256-token-hash"
	fixtureActorRef  = "user:fixture"
)

// fixtureNow is the fixed clock of the domain tests.
var fixtureNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// fixtureExpiry is an expiry after fixtureNow.
var fixtureExpiry = fixtureNow.Add(time.Hour)
