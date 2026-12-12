package mailer

import (
	"bytes"
	"fmt"
	htmltmpl "html/template"
	"net/url"
	"strings"
	texttmpl "text/template"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// verificationSubject is the subject of every email-verification message. It
// carries no token and no address.
const verificationSubject = "Verify your Iris Gate account"

const verificationTextTemplate = `Confirm your email address to finish creating your Iris Gate account.

Open this link to verify your email. It expires at {{.ExpiresAt}} and can be used once:

{{.VerifyURL}}

If you did not create an account, you can ignore this message.`

const verificationHTMLTemplate = `<p>Confirm your email address to finish creating your Iris Gate account.</p>
<p><a href="{{.VerifyURL}}">Verify your email</a>. This link expires at {{.ExpiresAt}} and can be used once.</p>
<p>If you did not create an account, you can ignore this message.</p>`

type verificationMessageView struct {
	VerifyURL string
	ExpiresAt string
}

var (
	verificationText = texttmpl.Must(texttmpl.New("verification_text").Parse(verificationTextTemplate))
	verificationHTML = htmltmpl.Must(htmltmpl.New("verification_html").Parse(verificationHTMLTemplate))
)

// VerificationMessage builds the email that carries the verification link.
// The plaintext token is only inside verifyURL, which the caller assembled;
// it is not logged here. The message is the one Mailer.Send delivers after
// the signup transaction commits.
func VerificationMessage(to, token string, expiresAt time.Time, verifyURL string) (application.Message, error) {
	if strings.TrimSpace(token) == "" || !verificationLinkCarriesToken(verifyURL, token) {
		return application.Message{}, fmt.Errorf("%w: verification link required", domain.ErrValidation)
	}
	if hasMessageControl(token) || hasMessageControl(verifyURL) || hasMessageControl(to) {
		return application.Message{}, fmt.Errorf("%w: verification message", domain.ErrValidation)
	}
	if expiresAt.IsZero() {
		return application.Message{}, fmt.Errorf("%w: expires_at required", domain.ErrValidation)
	}
	view := verificationMessageView{
		VerifyURL: verifyURL,
		ExpiresAt: expiresAt.UTC().Format(time.RFC3339),
	}
	var textBuf bytes.Buffer
	if err := verificationText.Execute(&textBuf, view); err != nil {
		return application.Message{}, fmt.Errorf("render verification text: %w", err)
	}
	var htmlBuf bytes.Buffer
	if err := verificationHTML.Execute(&htmlBuf, view); err != nil {
		return application.Message{}, fmt.Errorf("render verification html: %w", err)
	}
	text, html, err := RenderBaseLayout(LayoutData{
		Title:    verificationSubject,
		BodyText: textBuf.String(),
		BodyHTML: htmltmpl.HTML(htmlBuf.String()),
	})
	if err != nil {
		return application.Message{}, err
	}
	msg := application.Message{To: to, Subject: verificationSubject, Text: text, HTML: html}
	if err := application.ValidateMessage(msg); err != nil {
		return application.Message{}, err
	}
	return msg, nil
}

// verificationLinkCarriesToken reports whether verifyURL is an http(s) URL
// whose last path segment is the token, escaped at most once. A non-http
// scheme, a query or a fragment is rejected. The token itself is not copied
// into the error by the caller.
func verificationLinkCarriesToken(verifyURL, token string) bool {
	u, err := url.Parse(verifyURL)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	if u.RawQuery != "" || u.Fragment != "" || hasMessageControl(verifyURL) {
		return false
	}
	path := u.EscapedPath()
	segment := path[strings.LastIndex(path, "/")+1:]
	decoded, err := url.PathUnescape(segment)
	return err == nil && decoded == token && token != ""
}
