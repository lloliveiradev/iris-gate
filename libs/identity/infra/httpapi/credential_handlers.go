package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Scope reasons for the public credential routes that sit outside tenant
// isolation.
const (
	signupScopeReason               = "creates a new user and pending merchant before a session or tenant context exists"
	verifyEmailScopeReason          = "verifies an email address from a single-use token before a session or tenant context exists"
	resendVerificationScopeReason   = "requests a new email verification link before a session or tenant context exists"
	passwordResetScopeReason        = "requests a password reset email before a session or tenant context exists"
	passwordResetConfirmScopeReason = "sets a new password from a single-use reset or setup token before a session or tenant context exists"
)

// RouteSignUp declares POST /v1/auth/signup: public self-signup creating an
// unverified user, a pending merchant and an owner membership.
var RouteSignUp = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/auth/signup",
	TenantScope: httproute.ScopePublic,
	ScopeReason: signupScopeReason,
	Access:      httproute.Public(),
}

// RouteVerifyEmail declares POST /v1/auth/verify-email: public email
// verification using a single-use token.
var RouteVerifyEmail = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/auth/verify-email",
	TenantScope: httproute.ScopePublic,
	ScopeReason: verifyEmailScopeReason,
	Access:      httproute.Public(),
}

// RouteResendVerification declares POST /v1/auth/resend-verification: public
// request for a new email-verification link that always answers 202.
var RouteResendVerification = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/auth/resend-verification",
	TenantScope: httproute.ScopePublic,
	ScopeReason: resendVerificationScopeReason,
	Access:      httproute.Public(),
}

// RouteRequestPasswordReset declares POST /v1/auth/password-reset: public
// password reset request that always answers 202.
var RouteRequestPasswordReset = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/auth/password-reset",
	TenantScope: httproute.ScopePublic,
	ScopeReason: passwordResetScopeReason,
	Access:      httproute.Public(),
}

// RouteConfirmPasswordReset declares POST /v1/auth/password-reset/confirm:
// public password reset or password setup confirmation using a single-use
// token.
var RouteConfirmPasswordReset = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/auth/password-reset/confirm",
	TenantScope: httproute.ScopePublic,
	ScopeReason: passwordResetConfirmScopeReason,
	Access:      httproute.Public(),
}

// RouteChangePassword declares POST /v1/auth/password-change: a signed-in user
// (dashboard or platform, matching RouteLogout and RouteReauthenticate)
// replacing their password on their own account. API keys are refused by
// RequireAccess with 403 insufficient_scope.
var RouteChangePassword = httproute.RouteSpec{
	Method:      http.MethodPost,
	Pattern:     "/v1/auth/password-change",
	TenantScope: httproute.ScopeSelf,
	ScopeReason: selfScopeReason,
	Access:      httproute.Authenticated(),
}

// Problem codes, fixed details and input bounds of the credential handlers.
// Details are fixed text and never echo a token, password, email or document.
const (
	codeTokenInvalid          = "token_invalid"
	codeEmailAlreadyExists    = "email_already_exists"
	codeDocumentAlreadyExists = "document_already_exists"

	detailInvalidSignUpBody               = "the body must be a JSON object with name, email, password, legal_name and a 14-digit document"
	detailEmailAlreadyExists              = "an account with this email already exists"
	detailDocumentAlreadyExists           = "a merchant with this document already exists"
	detailInvalidVerifyEmailBody          = "the body must be a JSON object with a token between 16 and 256 characters"
	detailTokenInvalid                    = "the token is invalid, expired, or has already been used"
	detailInvalidEmailBody                = "the body must be a JSON object with a valid email"
	detailInvalidPasswordResetConfirmBody = "the body must be a JSON object with a token between 16 and 256 characters and a new_password between 12 and 128 characters"
	detailInvalidPasswordChangeBody       = "the body must be a JSON object with current_password and a new_password between 12 and 128 characters"

	// Input bounds mirroring libs/contracts/http/identity.openapi.yaml.
	minPasswordLength    = 12
	maxSignUpNameLength  = 120
	documentDigitsLength = 14
	minUserTokenLength   = 16
	maxUserTokenLength   = 256
)

// handleSignUp creates an unverified user, a pending merchant and an owner
// membership, then triggers the verification email after commit.
func handleSignUp(uc *application.SignUpUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, ok := decodeSignUpInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidSignUpBody)
			return
		}

		out, err := uc.Execute(r.Context(), in)
		switch {
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidSignUpBody)
			return
		case errors.Is(err, domain.ErrUserEmailExists):
			problem(w, r, http.StatusConflict, codeEmailAlreadyExists, detailEmailAlreadyExists)
			return
		case errors.Is(err, domain.ErrDocumentExists):
			problem(w, r, http.StatusConflict, codeDocumentAlreadyExists, detailDocumentAlreadyExists)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "auth.signup", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusCreated, contracts.SignUpResponse{
			UserId:         openapi_types.UUID(out.UserID),
			MerchantId:     openapi_types.UUID(out.MerchantID),
			MerchantStatus: contracts.MerchantStatus(out.MerchantStatus),
		})
	}
}

// handleVerifyEmail spends a single-use email_verification token and marks the
// user's email verified. Unknown, expired and already-used tokens all answer
// 410 token_invalid.
func handleVerifyEmail(uc *application.VerifyEmailUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, ok := decodeVerifyEmailInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidVerifyEmailBody)
			return
		}

		err := uc.Execute(r.Context(), in)
		switch {
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidVerifyEmailBody)
			return
		case errors.Is(err, domain.ErrInvalidCredentials):
			problem(w, r, http.StatusGone, codeTokenInvalid, detailTokenInvalid)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "auth.verify_email", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	}
}

// handleResendVerification accepts a request for a new verification link and
// always answers 202 once the body is valid, whether the email is unknown,
// already verified, ineligible or gets a new link.
func handleResendVerification(uc *application.ResendVerificationUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		email, ok := decodeEmailBody(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidEmailBody)
			return
		}

		err := uc.Execute(r.Context(), application.ResendVerificationInput{Email: email})
		switch {
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidEmailBody)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "auth.resend_verification", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		w.WriteHeader(http.StatusAccepted)
	}
}

// handleRequestPasswordReset accepts a password reset request and always
// answers 202 once the body is valid, regardless of whether the email exists
// or whether outbound mail succeeds.
func handleRequestPasswordReset(uc *application.RequestPasswordResetUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		email, ok := decodeEmailBody(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidEmailBody)
			return
		}

		_, err := uc.Execute(r.Context(), application.RequestPasswordResetInput{Email: email})
		switch {
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidEmailBody)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "auth.password_reset", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		w.WriteHeader(http.StatusAccepted)
	}
}

// handleConfirmPasswordReset spends a single-use password_reset or
// password_setup token, sets the new password and revokes every refresh family
// of the user. Unknown, expired and already-used tokens of either purpose all
// answer 410 token_invalid.
func handleConfirmPasswordReset(uc *application.ConfirmPasswordResetUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, ok := decodeConfirmPasswordResetInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidPasswordResetConfirmBody)
			return
		}

		err := uc.Execute(r.Context(), in)
		switch {
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidPasswordResetConfirmBody)
			return
		case errors.Is(err, application.ErrPasswordTokenInvalid):
			problem(w, r, http.StatusGone, codeTokenInvalid, detailTokenInvalid)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "auth.password_reset_confirm", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	}
}

// handleChangePassword replaces the password of the signed-in user and revokes
// every refresh family. ScopeSelf / Authenticated() admits dashboard and
// platform users (matching RouteLogout and RouteReauthenticate) and rejects
// API keys with 403 insufficient_scope; the handler also guards against a
// non-user principal reaching the use case directly.
func handleChangePassword(uc *application.ChangePasswordUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}
		if !principal.IsUser() || principal.ID == uuid.Nil {
			problem(w, r, http.StatusUnauthorized, codeInvalidToken, detailInvalidToken)
			return
		}

		in, ok := decodePasswordChangeInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidPasswordChangeBody)
			return
		}

		err := uc.Execute(r.Context(), application.ChangePasswordInput{
			UserID:          principal.ID,
			CurrentPassword: in.currentPassword,
			NewPassword:     in.newPassword,
		})
		switch {
		case errors.Is(err, domain.ErrInvalidCredentials):
			problem(w, r, http.StatusUnauthorized, codeInvalidCredentials, detailWrongPassword)
			return
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidPasswordChangeBody)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "auth.password_change", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	}
}

// ---------- strict request decoders ----------

// signUpRequestBody mirrors contracts.SignUpRequest with a raw string Email
// field so openapi_types.Email.UnmarshalJSON cannot silently strip a display
// name or angle brackets before domain.CanonicalEmail rejects them.
type signUpRequestBody struct {
	Document  string              `json:"document"`
	Email     string              `json:"email"`
	LegalName string              `json:"legal_name"`
	Name      string              `json:"name"`
	Password  *contracts.Password `json:"password,omitempty"`
}

// emailRequestBody mirrors contracts.PasswordResetRequest and
// contracts.ResendVerificationRequest with a raw string Email field for the
// same reason as signUpRequestBody.
type emailRequestBody struct {
	Email string `json:"email"`
}

func decodeSignUpInput(w http.ResponseWriter, r *http.Request) (application.SignUpInput, bool) {
	var body signUpRequestBody
	if !decodeStrictJSON(w, r, &body) {
		return application.SignUpInput{}, false
	}
	name, ok := normalizeDisplayName(body.Name, maxSignUpNameLength)
	if !ok {
		return application.SignUpInput{}, false
	}
	legalName, ok := normalizeDisplayName(body.LegalName, maxSignUpNameLength)
	if !ok {
		return application.SignUpInput{}, false
	}
	email, ok := validateRequestEmail(body.Email)
	if !ok {
		return application.SignUpInput{}, false
	}
	if body.Password == nil || !isValidNewPassword(*body.Password) {
		return application.SignUpInput{}, false
	}
	if !isFourteenDigits(body.Document) {
		return application.SignUpInput{}, false
	}
	return application.SignUpInput{
		Name:      name,
		Email:     email,
		Password:  *body.Password,
		LegalName: legalName,
		Document:  body.Document,
	}, true
}

func decodeVerifyEmailInput(w http.ResponseWriter, r *http.Request) (application.VerifyEmailInput, bool) {
	var body contracts.TokenRequest
	if !decodeStrictJSON(w, r, &body) {
		return application.VerifyEmailInput{}, false
	}
	if !isValidUserToken(body.Token) {
		return application.VerifyEmailInput{}, false
	}
	return application.VerifyEmailInput{Token: body.Token}, true
}

// decodeEmailBody reads a body that holds only an email and returns the
// canonical address.
func decodeEmailBody(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body emailRequestBody
	if !decodeStrictJSON(w, r, &body) {
		return "", false
	}
	return validateRequestEmail(body.Email)
}

func decodeConfirmPasswordResetInput(w http.ResponseWriter, r *http.Request) (application.ConfirmPasswordResetInput, bool) {
	var body contracts.PasswordResetConfirmRequest
	if !decodeStrictJSON(w, r, &body) {
		return application.ConfirmPasswordResetInput{}, false
	}
	if !isValidUserToken(body.Token) {
		return application.ConfirmPasswordResetInput{}, false
	}
	if body.NewPassword == nil || !isValidNewPassword(*body.NewPassword) {
		return application.ConfirmPasswordResetInput{}, false
	}
	return application.ConfirmPasswordResetInput{
		Token:       body.Token,
		NewPassword: *body.NewPassword,
	}, true
}

type passwordChangePayload struct {
	currentPassword string
	newPassword     string
}

func decodePasswordChangeInput(w http.ResponseWriter, r *http.Request) (passwordChangePayload, bool) {
	var body contracts.PasswordChangeRequest
	if !decodeStrictJSON(w, r, &body) {
		return passwordChangePayload{}, false
	}
	if body.CurrentPassword == nil || *body.CurrentPassword == "" || utf8.RuneCountInString(*body.CurrentPassword) > maxPasswordLength {
		return passwordChangePayload{}, false
	}
	if body.NewPassword == nil || !isValidNewPassword(*body.NewPassword) {
		return passwordChangePayload{}, false
	}
	return passwordChangePayload{
		currentPassword: *body.CurrentPassword,
		newPassword:     *body.NewPassword,
	}, true
}

func validateRequestEmail(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxEmailLength {
		return "", false
	}
	canonical, err := domain.CanonicalEmail(trimmed)
	if err != nil {
		return "", false
	}
	return canonical, true
}

// normalizeDisplayName rejects disallowed display runes (before trimming so
// leading or trailing controls, line/paragraph separators, and bidi controls
// are refused), trims surrounding whitespace, and returns the normalized text
// if its rune length is in [1, maxRunes].
func normalizeDisplayName(raw string, maxRunes int) (string, bool) {
	for _, r := range raw {
		if domain.IsDisallowedDisplayRune(r) {
			return "", false
		}
	}
	trimmed := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(trimmed)
	if n < 1 || n > maxRunes {
		return "", false
	}
	return trimmed, true
}

func isValidNewPassword(password string) bool {
	n := utf8.RuneCountInString(password)
	return n >= minPasswordLength && n <= maxPasswordLength
}

func isValidUserToken(token string) bool {
	n := utf8.RuneCountInString(token)
	if n < minUserTokenLength || n > maxUserTokenLength || strings.TrimSpace(token) == "" {
		return false
	}
	for _, r := range token {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func isFourteenDigits(s string) bool {
	if len(s) != documentDigitsLength {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
