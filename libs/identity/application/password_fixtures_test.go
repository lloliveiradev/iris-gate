package application_test

import (
	"time"

	"github.com/google/uuid"
)

// Fake values of the password reset and change-password tests. None is a
// real credential, and none is repeated as a bare literal in the tests.
const (
	fixtureResetURLBase          = "https://app.example.test/password-reset"
	fixtureResetTokenPrefix      = "fixture-password-reset-token-"
	fixtureResetTokenWithSlash   = "fixture-reset-token/part"
	fixtureSetupPlaintext        = "fixture-password-setup-token-plain"
	fixtureUnknownResetToken     = "fixture-password-reset-token-unknown"
	fixtureExpiredResetToken     = "fixture-password-reset-token-expired"
	fixtureUsedResetToken        = "fixture-password-reset-token-used"
	fixtureExpiredSetupToken     = "fixture-password-setup-token-expired"
	fixtureUsedSetupToken        = "fixture-password-setup-token-used"
	fixtureVerifyPlaintext       = "fixture-email-verification-token"
	fixtureNewPassword           = "fixture-new-password"
	fixtureTooShortPassword      = "short-passw"
	fixturePriorResetHash        = "fixture-prior-password-reset-hash"
	fixtureSpentResetHash        = "fixture-spent-password-reset-hash"
	fixtureSetupHash             = "fixture-password-setup-hash"
	fixtureOtherResetHash        = "fixture-other-user-reset-hash"
	fixtureMailStageSend         = "send"
	fixtureMailStageRender       = "render"
	fixtureMailStageResetURL     = "reset_url"
	fixtureNotAnEmail            = "not-an-email"
	fixtureUnknownUserStatus     = "archived"
	fixtureOutstandingResetToken = "fixture-outstanding-password-reset"
	fixtureSecondResetToken      = "fixture-second-password-reset-token"
	fixtureSecondSetupToken      = "fixture-second-password-setup-token"
	fixtureSpentResetToken       = "fixture-spent-password-reset-token"
	fixtureSpentSetupToken       = "fixture-spent-password-setup-token"
	fixtureOtherResetToken       = "fixture-other-user-password-reset"
	fixtureOtherSetupToken       = "fixture-other-user-password-setup"
	fixtureDivergedPasswordHash  = "$argon2id$fixture-diverged-password-hash"
)

// fixtureAsyncWait is how long a test waits for the reset mail that runs
// after the use case has returned.
const fixtureAsyncWait = 2 * time.Second

var (
	fixtureOtherUserID = uuid.MustParse("00000000-0000-4000-8000-0000000000e4")
	fixtureFamilyOne   = uuid.MustParse("00000000-0000-4000-8000-0000000000e1")
	fixtureFamilyTwo   = uuid.MustParse("00000000-0000-4000-8000-0000000000e2")
	fixtureOtherFamily = uuid.MustParse("00000000-0000-4000-8000-0000000000e3")
	fixtureSpentAt     = sessionNow.Add(-2 * time.Hour)
)
