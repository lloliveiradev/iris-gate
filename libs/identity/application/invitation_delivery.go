package application

import (
	"context"
	"log/slog"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// invitationDelivery mails an invitation that is already committed. The member
// and the platform invitation paths share it, so both log a failure the same
// way.
type invitationDelivery struct {
	mail          Mailer
	render        InvitationMessageFunc
	acceptURLBase string
	logger        *slog.Logger
}

// deliver runs only after commit. Any failure is logged with the masked
// address and swallowed: the invitation is already stored. The recipient is
// the address on the row, not the raw input. token is the plaintext from this
// call only; it is not stored and the failure line does not include it.
func (d invitationDelivery) deliver(ctx context.Context, created domain.Invitation, token string) {
	acceptURL, err := invitationAcceptURL(d.acceptURLBase, token)
	if err != nil {
		d.logFailure(ctx, mailStageAcceptURL, created)
		return
	}
	msg, err := d.render(created.Email, token, created.Role, created.ExpiresAt, acceptURL)
	if err != nil {
		d.logFailure(ctx, mailStageRender, created)
		return
	}
	if err := d.mail.Send(ctx, msg); err != nil {
		d.logFailure(ctx, mailStageSend, created)
	}
}

func (d invitationDelivery) logFailure(ctx context.Context, stage string, created domain.Invitation) {
	d.logger.LogAttrs(ctx, slog.LevelWarn, "invitation mail failed",
		slog.String("stage", stage),
		slog.String("recipient", MaskEmail(created.Email)),
		slog.String("merchant_id", created.MerchantID.String()),
		slog.String("invitation_id", created.ID.String()),
	)
}
