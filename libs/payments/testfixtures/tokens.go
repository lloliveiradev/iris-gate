// Package testfixtures holds fictitious values shared by the payments tests and
// by the fake acquirer, which decides by card token.
//
// Everything here is a fake, non-secret fixture. Keep values obviously fake
// and low-entropy (`tok_test_...`) so secret scanners do not mistake them for
// real credentials, and declare each one once instead of repeating literals.
package testfixtures

// Card tokens, grouped by the behavior a test expects from them.
const (
	// TokenApproved is an opaque card token that tests treat as a valid card.
	TokenApproved = "tok_test_visa"
	// TokenDeclined makes the fake acquirer decline with card_declined.
	TokenDeclined = "tok_test_declined"
	// TokenInsufficientFunds makes the fake acquirer decline with
	// insufficient_funds.
	TokenInsufficientFunds = "tok_test_insufficient_funds"
	// TokenTimeout makes the fake acquirer lose the answer of an authorization.
	TokenTimeout = "tok_test_timeout"
	// TokenTooShort is below the minimum card token length.
	TokenTooShort = "tok_a"
)

// AcquirerBearer is the fake bearer token the HTTP acquirer tests expect.
const AcquirerBearer = "acquirer_test_bearer"
