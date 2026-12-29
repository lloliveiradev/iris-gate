package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

const acceptInvitationScopeReason = "joins a merchant from a single-use invitation token before a session or tenant context exists"

// RouteAcceptInvitation declares POST /v1/invitations/{token}/accept: public,
// spends a single-use invitation token. An access token is optional proof of
// an existing account, so the handler reads it instead of the access
// middleware.
var RouteAcceptInvitation = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/invitations/{" + invitationTokenParam + "}/accept",
	TenantScope: httproute.ScopePublic,
	ScopeReason: acceptInvitationScopeReason,
	Access:      httproute.Public(),
}

// Problem codes and fixed details of the accept handler. Details never echo
// the token, the password, the name or the email.
const (
	invitationTokenParam = "token"

	codeAuthenticationRequired = "authentication_required"

	detailAcceptUnavailable            = "the invitation is not valid or can no longer be accepted"
	detailAcceptAuthenticationRequired = "sign in to the invited account or send its password to accept the invitation"
	detailAcceptInvalidCredentials     = "the credentials of the invited account are not valid"
	detailInvalidAcceptInvitationBody  = "the body must be a JSON object; a new account needs a name of at most 120 characters and a password between 12 and 128 characters"
)

// InvitationSessionUsers loads the user behind a proving session. GetByID
// returns domain.ErrUserNotFound when there is none.
type InvitationSessionUsers interface {
	GetByID(ctx context.Context, id uuid.UUID) (domain.User, error)
}

// InvitationSessionResolver turns the optional bearer token of an accept
// request into the session proof AcceptInvitationUseCase checks.
type InvitationSessionResolver struct {
	accessTokens *application.AuthenticateAccessTokenUseCase
	users        InvitationSessionUsers
}

// NewInvitationSessionResolver wires the resolver. accessTokens may be nil
// while no signing key is configured: no request then carries a session.
func NewInvitationSessionResolver(
	accessTokens *application.AuthenticateAccessTokenUseCase,
	users InvitationSessionUsers,
) *InvitationSessionResolver {
	return &InvitationSessionResolver{accessTokens: accessTokens, users: users}
}

// resolve returns nil without an error when the request has no bearer token or
// the token is refused (an API key included): the invitee can still prove the
// account with its password. Any other failure is returned, so an outage is
// not reported as a missing session. The use case decides whether the session
// belongs to the invited account.
func (s *InvitationSessionResolver) resolve(r *http.Request) (*application.AcceptInvitationSession, error) {
	token, ok := bearerToken(r)
	if !ok || s.accessTokens == nil {
		return nil, nil
	}
	out, err := s.accessTokens.Execute(r.Context(), token)
	if errors.Is(err, domain.ErrAccessTokenInvalid) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("authenticate session: %w", err)
	}
	user, err := s.users.GetByID(r.Context(), out.Principal.ID)
	if errors.Is(err, domain.ErrUserNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load session user: %w", err)
	}
	return &application.AcceptInvitationSession{Principal: out.Principal, Email: user.Email}, nil
}

// handleAcceptInvitation spends the invitation token of the path and signs the
// invitee in on the merchant. auth_time is the one the use case returns: a
// session proof keeps its own, so accepting never renews step-up. Every reason
// the invitation cannot be accepted answers the same 410.
func handleAcceptInvitation(uc *application.AcceptInvitationUseCase, sessions *InvitationSessionResolver) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, ok := decodeAcceptInvitationInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidAcceptInvitationBody)
			return
		}
		session, err := sessions.resolve(r)
		if err != nil {
			slog.LogAttrs(r.Context(), slog.LevelError, "invitations.accept", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}
		in.Session = session

		out, err := uc.Execute(r.Context(), in)
		switch {
		case isInvitationUnacceptable(err):
			problem(w, r, http.StatusGone, codeInvitationUnavailable, detailAcceptUnavailable)
			return
		case errors.Is(err, application.ErrAuthenticationRequired):
			problem(w, r, http.StatusUnauthorized, codeAuthenticationRequired, detailAcceptAuthenticationRequired)
			return
		case errors.Is(err, domain.ErrInvalidCredentials):
			problem(w, r, http.StatusUnauthorized, codeInvalidCredentials, detailAcceptInvalidCredentials)
			return
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidAcceptInvitationBody)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "invitations.accept", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeTokenPair(w, out)
	}
}

// isInvitationUnacceptable reports whether err means the invitation cannot be
// accepted: the token is not claimable, or the membership or account it would
// create conflicts with one that exists. The contract has no 409 for this
// route, and one answer keeps the reasons indistinguishable.
func isInvitationUnacceptable(err error) bool {
	return errors.Is(err, domain.ErrInvitationUnavailable) ||
		errors.Is(err, domain.ErrMembershipExists) ||
		errors.Is(err, domain.ErrMerchantOwnerExists) ||
		errors.Is(err, domain.ErrCannotAssignOwner) ||
		errors.Is(err, domain.ErrUserEmailExists)
}

// decodeAcceptInvitationInput reads AcceptInvitationRequest strictly. Both
// fields are optional here: only the use case knows whether the invited email
// has an account. The body is a pointer so a JSON null is told apart from an
// empty object.
func decodeAcceptInvitationInput(w http.ResponseWriter, r *http.Request) (application.AcceptInvitationInput, bool) {
	var body *contracts.AcceptInvitationRequest
	if !decodeStrictJSON(w, r, &body) || body == nil {
		return application.AcceptInvitationInput{}, false
	}
	in := application.AcceptInvitationInput{
		Token:     chi.URLParam(r, invitationTokenParam),
		RequestID: middleware.GetReqID(r.Context()),
	}
	if body.Name != nil {
		name, ok := normalizeDisplayName(*body.Name, maxSignUpNameLength)
		if !ok {
			return application.AcceptInvitationInput{}, false
		}
		in.Name = name
	}
	if body.Password != nil {
		if utf8.RuneCountInString(*body.Password) > maxPasswordLength {
			return application.AcceptInvitationInput{}, false
		}
		in.Password = *body.Password
	}
	return in, true
}
