package mailer

import (
	"bytes"
	"fmt"
	htmltmpl "html/template"
	"strings"
	texttmpl "text/template"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// passwordResetSubject is the subject of every password-reset email. It
// carries no token and no address.
const passwordResetSubject = "Reset your Iris Gate password"

const passwordResetTextTemplate = `Reset your Iris Gate password.

Open this link to choose a new password. It expires at {{.ExpiresAt}} and can be used once:

{{.ResetURL}}

If you did not ask to reset your password, you can ignore this message.`

const passwordResetHTMLTemplate = `<p>Reset your Iris Gate password.</p>
<p><a href="{{.ResetURL}}">Choose a new password</a>. This link expires at {{.ExpiresAt}} and can be used once.</p>
<p>If you did not ask to reset your password, you can ignore this message.</p>`

type passwordResetMessageView struct {
	ResetURL  string
	ExpiresAt string
}

var (
	passwordResetText = texttmpl.Must(texttmpl.New("password_reset_text").Parse(passwordResetTextTemplate))
	passwordResetHTML = htmltmpl.Must(htmltmpl.New("password_reset_html").Parse(passwordResetHTMLTemplate))
)

// PasswordResetMessage builds the password-reset email. The plaintext token is
// only inside resetURL, which the caller assembled; it is not logged here. The
// message is the one Mailer.Send delivers after the reset transaction commits.
func PasswordResetMessage(to, token string, expiresAt time.Time, resetURL string) (application.Message, error) {
	if strings.TrimSpace(token) == "" || !invitationLinkCarriesToken(resetURL, token) {
		return application.Message{}, fmt.Errorf("%w: password reset link required", domain.ErrValidation)
	}
	if hasMessageControl(token) || hasMessageControl(resetURL) || hasMessageControl(to) {
		return application.Message{}, fmt.Errorf("%w: password reset message", domain.ErrValidation)
	}
	if expiresAt.IsZero() {
		return application.Message{}, fmt.Errorf("%w: expires_at required", domain.ErrValidation)
	}
	view := passwordResetMessageView{
		ResetURL:  resetURL,
		ExpiresAt: expiresAt.UTC().Format(time.RFC3339),
	}
	var textBuf bytes.Buffer
	if err := passwordResetText.Execute(&textBuf, view); err != nil {
		return application.Message{}, fmt.Errorf("render password reset text: %w", err)
	}
	var htmlBuf bytes.Buffer
	if err := passwordResetHTML.Execute(&htmlBuf, view); err != nil {
		return application.Message{}, fmt.Errorf("render password reset html: %w", err)
	}
	text, html, err := RenderBaseLayout(LayoutData{
		Title:    passwordResetSubject,
		BodyText: textBuf.String(),
		BodyHTML: htmltmpl.HTML(htmlBuf.String()),
	})
	if err != nil {
		return application.Message{}, err
	}
	msg := application.Message{To: to, Subject: passwordResetSubject, Text: text, HTML: html}
	if err := application.ValidateMessage(msg); err != nil {
		return application.Message{}, err
	}
	return msg, nil
}
