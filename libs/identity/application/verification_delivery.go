package application

import (
	"context"
	"log/slog"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// mailStageVerifyURL is the stage recorded when the verification link cannot
// be built. It is a fixed word, never the address, the token or its hash.
const mailStageVerifyURL = "verify_url"

// verificationDelivery mails an email-verification token that is already
// committed. Signup and resend-verification share it, so both send the same
// message and log a failure the same way.
type verificationDelivery struct {
	mail          Mailer
	render        VerificationMessageFunc
	verifyURLBase string
	logger        *slog.Logger
}

// deliver runs only after commit. Any failure is logged with the masked
// address and swallowed: the token is already stored. The recipient is the
// address on the user, not the raw input. rawToken is the plaintext from this
// call only; the failure line does not include it.
func (d verificationDelivery) deliver(ctx context.Context, user domain.User, rawToken string, expiresAt time.Time) {
	verifyURL, err := verificationURL(d.verifyURLBase, rawToken)
	if err != nil {
		d.logFailure(ctx, mailStageVerifyURL, user)
		return
	}
	msg, err := d.render(user.Email, rawToken, expiresAt, verifyURL)
	if err != nil {
		d.logFailure(ctx, mailStageRender, user)
		return
	}
	if err := d.mail.Send(ctx, msg); err != nil {
		d.logFailure(ctx, mailStageSend, user)
	}
}

func (d verificationDelivery) logFailure(ctx context.Context, stage string, user domain.User) {
	d.logger.LogAttrs(ctx, slog.LevelWarn, "verification mail failed",
		slog.String("stage", stage),
		slog.String("recipient", MaskEmail(user.Email)),
		slog.String("user_id", user.ID.String()),
	)
}
