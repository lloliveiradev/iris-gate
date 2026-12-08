package mailer

import (
	"bytes"
	"fmt"
	htmltmpl "html/template"
	"net/url"
	"strings"
	texttmpl "text/template"
	"time"
	"unicode"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// invitationSubject is the subject of every invitation email. It carries no
// token and no address.
const invitationSubject = "You are invited to Iris Gate"

const invitationTextTemplate = `You have been invited to join a merchant on Iris Gate as {{.Role}}.

Open this link to accept the invitation. It expires at {{.ExpiresAt}} and can be used once:

{{.AcceptURL}}

If you were not expecting this invitation, you can ignore this message.`

const invitationHTMLTemplate = `<p>You have been invited to join a merchant on Iris Gate as {{.Role}}.</p>
<p><a href="{{.AcceptURL}}">Accept the invitation</a>. This link expires at {{.ExpiresAt}} and can be used once.</p>
<p>If you were not expecting this invitation, you can ignore this message.</p>`

type invitationMessageView struct {
	Role      string
	AcceptURL string
	ExpiresAt string
}

var (
	invitationText = texttmpl.Must(texttmpl.New("invitation_text").Parse(invitationTextTemplate))
	invitationHTML = htmltmpl.Must(htmltmpl.New("invitation_html").Parse(invitationHTMLTemplate))
)

// InvitationMessage builds the invitation email. The plaintext token is only
// inside acceptURL, which the caller assembled; it is not logged here. The
// message is the one Mailer.Send delivers after the invitation transaction
// commits.
func InvitationMessage(to, token string, role domain.Role, expiresAt time.Time, acceptURL string) (application.Message, error) {
	if strings.TrimSpace(token) == "" || !invitationLinkCarriesToken(acceptURL, token) {
		return application.Message{}, fmt.Errorf("%w: invitation link required", domain.ErrValidation)
	}
	if hasMessageControl(token) || hasMessageControl(acceptURL) || hasMessageControl(string(role)) || hasMessageControl(to) {
		return application.Message{}, fmt.Errorf("%w: invitation message", domain.ErrValidation)
	}
	if !role.Valid() {
		return application.Message{}, fmt.Errorf("%w: role %q", domain.ErrValidation, role)
	}
	if expiresAt.IsZero() {
		return application.Message{}, fmt.Errorf("%w: expires_at required", domain.ErrValidation)
	}
	view := invitationMessageView{
		Role:      string(role),
		AcceptURL: acceptURL,
		ExpiresAt: expiresAt.UTC().Format(time.RFC3339),
	}
	var textBuf bytes.Buffer
	if err := invitationText.Execute(&textBuf, view); err != nil {
		return application.Message{}, fmt.Errorf("render invitation text: %w", err)
	}
	var htmlBuf bytes.Buffer
	if err := invitationHTML.Execute(&htmlBuf, view); err != nil {
		return application.Message{}, fmt.Errorf("render invitation html: %w", err)
	}
	text, html, err := RenderBaseLayout(LayoutData{
		Title:    invitationSubject,
		BodyText: textBuf.String(),
		BodyHTML: htmltmpl.HTML(htmlBuf.String()),
	})
	if err != nil {
		return application.Message{}, err
	}
	msg := application.Message{To: to, Subject: invitationSubject, Text: text, HTML: html}
	if err := application.ValidateMessage(msg); err != nil {
		return application.Message{}, err
	}
	return msg, nil
}

// invitationLinkCarriesToken reports whether acceptURL is an http(s) URL
// whose last path segment is the token, escaped at most once. A non-http
// scheme, a query or a fragment is rejected. The token itself is not copied
// into the error by the caller.
func invitationLinkCarriesToken(acceptURL, token string) bool {
	u, err := url.Parse(acceptURL)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	if u.RawQuery != "" || u.Fragment != "" || hasMessageControl(acceptURL) {
		return false
	}
	path := u.EscapedPath()
	segment := path[strings.LastIndex(path, "/")+1:]
	decoded, err := url.PathUnescape(segment)
	return err == nil && decoded == token && token != ""
}

func hasMessageControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
