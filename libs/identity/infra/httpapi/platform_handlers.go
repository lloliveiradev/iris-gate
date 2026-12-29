package httpapi

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// platformMerchantsScopeReason says why the platform merchant routes sit
// outside tenant isolation.
const platformMerchantsScopeReason = "platform staff manage every merchant, so the route acts on no single tenant"

// Platform console routes over merchants. Each requires an iris-platform token
// whose staff role holds merchants.manage; a dashboard token answers 403
// wrong_audience.
var (
	// RouteListPlatformMerchants declares GET /v1/platform/merchants.
	RouteListPlatformMerchants = platformMerchantsRoute(http.MethodGet, "/v1/platform/merchants")
	// RouteCreatePlatformMerchant declares POST /v1/platform/merchants.
	RouteCreatePlatformMerchant = platformMerchantsRoute(http.MethodPost, "/v1/platform/merchants")
	// RouteApproveMerchant declares POST /v1/platform/merchants/{id}/approve.
	RouteApproveMerchant = platformMerchantsRoute(http.MethodPost, "/v1/platform/merchants/{id}/approve")
	// RouteSuspendMerchant declares POST /v1/platform/merchants/{id}/suspend.
	RouteSuspendMerchant = platformMerchantsRoute(http.MethodPost, "/v1/platform/merchants/{id}/suspend")
	// RouteReactivateMerchant declares POST /v1/platform/merchants/{id}/reactivate.
	RouteReactivateMerchant = platformMerchantsRoute(http.MethodPost, "/v1/platform/merchants/{id}/reactivate")
)

func platformMerchantsRoute(method, pattern string) httproute.RouteSpec {
	return httproute.RouteSpec{
		Method:      method,
		Pattern:     pattern,
		TenantScope: httproute.ScopePlatform,
		ScopeReason: platformMerchantsScopeReason,
		Access:      httproute.Platform(string(domain.PermPlatformMerchantsManage)),
	}
}

// Fixed details and input bounds of the platform merchant handlers. Details
// never echo a name, document, email, reason or merchant id.
const (
	detailPlatformMerchantNotFound      = "merchant not found"
	detailInvalidPlatformMerchantID     = "id must be a valid UUID"
	detailInvalidMerchantTransition     = "the merchant status does not allow this change"
	detailInvalidCreatePlatformMerchant = "the body must be a JSON object with legal_name (1 to 120 characters), a 14-digit document and a valid owner_email"
	detailInvalidSuspendBody            = "the body, when present, must be a JSON object with an optional reason of at most 500 characters"
	detailInvalidMerchantStatus         = "status must be pending, active or suspended"
	detailInvalidMerchantSearch         = "q must be at most 120 characters, without control characters"
	detailRepeatedMerchantParam         = "status, q, cursor and limit may each appear at most once"

	// maxPlatformLegalNameLength is the contract limit, in runes. The aggregate
	// allows longer names, which irisctl may still create.
	maxPlatformLegalNameLength = 120
)

// platformMerchantListParams are the query parameters GET
// /v1/platform/merchants reads.
var platformMerchantListParams = []string{"status", "q", "cursor", "limit"}

// handleListPlatformMerchants returns one page of merchants across every
// tenant, newest first.
func handleListPlatformMerchants(uc *application.ListPlatformMerchantsUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := requirePlatformPrincipal(w, r)
		if !ok {
			return
		}
		in, detail, ok := parsePlatformMerchantListQuery(r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detail)
			return
		}
		in.Principal = principal

		out, err := uc.Execute(r.Context(), in)
		switch {
		case errors.Is(err, application.ErrInsufficientRole):
			problem(w, r, http.StatusForbidden, codeInsufficientScope, detailInsufficientScope)
			return
		case errors.Is(err, application.ErrInvalidMerchantCursor):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidCursor)
			return
		case errors.Is(err, domain.ErrValidation):
			// The query string parser already checked status and limit.
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidMerchantSearch)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "platform.merchants.list", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusOK, toContractMerchantPage(out))
	}
}

// handleCreatePlatformMerchant creates an active sales-led merchant and
// invites its owner. A mail failure does not fail the request: the merchant
// and the invitation are already committed.
func handleCreatePlatformMerchant(uc *application.CreatePlatformMerchantUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := requirePlatformPrincipal(w, r)
		if !ok {
			return
		}
		in, ok := decodeCreatePlatformMerchantInput(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidCreatePlatformMerchant)
			return
		}
		in.Principal = principal

		merchant, err := uc.Execute(r.Context(), in)
		switch {
		case errors.Is(err, application.ErrInsufficientRole):
			problem(w, r, http.StatusForbidden, codeInsufficientScope, detailInsufficientScope)
			return
		case errors.Is(err, domain.ErrValidation):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidCreatePlatformMerchant)
			return
		case errors.Is(err, domain.ErrDocumentExists):
			problem(w, r, http.StatusConflict, codeDocumentAlreadyExists, detailDocumentAlreadyExists)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "platform.merchants.create", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusCreated, toContractMerchant(merchant))
	}
}

// handleApproveMerchant moves a pending merchant to active.
func handleApproveMerchant(uc *application.ApproveMerchantUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, merchantID, ok := requirePlatformMerchantTarget(w, r)
		if !ok {
			return
		}
		merchant, err := uc.Execute(r.Context(), application.ApproveMerchantInput{Principal: principal, MerchantID: merchantID})
		writeMerchantTransition(w, r, "platform.merchants.approve", merchant, err)
	}
}

// handleSuspendMerchant moves an active merchant to suspended. The optional
// reason goes only into the audit event.
func handleSuspendMerchant(uc *application.SuspendMerchantUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, merchantID, ok := requirePlatformMerchantTarget(w, r)
		if !ok {
			return
		}
		reason, ok := decodeSuspendReason(w, r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidSuspendBody)
			return
		}
		merchant, err := uc.Execute(r.Context(), application.SuspendMerchantInput{
			Principal: principal, MerchantID: merchantID, Reason: reason,
		})
		if errors.Is(err, domain.ErrValidation) {
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidSuspendBody)
			return
		}
		writeMerchantTransition(w, r, "platform.merchants.suspend", merchant, err)
	}
}

// handleReactivateMerchant moves a suspended merchant back to active.
func handleReactivateMerchant(uc *application.ReactivateMerchantUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, merchantID, ok := requirePlatformMerchantTarget(w, r)
		if !ok {
			return
		}
		merchant, err := uc.Execute(r.Context(), application.ReactivateMerchantInput{Principal: principal, MerchantID: merchantID})
		writeMerchantTransition(w, r, "platform.merchants.reactivate", merchant, err)
	}
}

// writeMerchantTransition answers the result of a merchant status change.
// event names the log line of an unexpected failure.
func writeMerchantTransition(w http.ResponseWriter, r *http.Request, event string, merchant domain.Merchant, err error) {
	switch {
	case errors.Is(err, application.ErrInsufficientRole):
		problem(w, r, http.StatusForbidden, codeInsufficientScope, detailInsufficientScope)
	case errors.Is(err, domain.ErrMerchantNotFound):
		problem(w, r, http.StatusNotFound, codeNotFound, detailPlatformMerchantNotFound)
	case errors.Is(err, domain.ErrInvalidStatusTransition):
		problem(w, r, http.StatusConflict, codeInvalidStatusTransition, detailInvalidMerchantTransition)
	case err != nil:
		slog.LogAttrs(r.Context(), slog.LevelError, event, slog.Any("err", err))
		problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
	default:
		writeJSON(w, http.StatusOK, toContractMerchant(merchant))
	}
}

// ---------- strict request decoders ----------

// requirePlatformPrincipal returns the platform staff caller, or answers the
// problem itself. RequireAccess already refuses other callers; this keeps a
// wiring mistake from exposing every merchant.
func requirePlatformPrincipal(w http.ResponseWriter, r *http.Request) (domain.Principal, bool) {
	principal, ok := PrincipalFromContext(r.Context())
	if !ok {
		problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
		return domain.Principal{}, false
	}
	if !principal.IsPlatform() {
		problem(w, r, http.StatusForbidden, codeWrongAudience, detailWrongAudience)
		return domain.Principal{}, false
	}
	return principal, true
}

// requirePlatformMerchantTarget returns the platform staff caller and the
// merchant id of the path, or answers the problem itself.
func requirePlatformMerchantTarget(w http.ResponseWriter, r *http.Request) (domain.Principal, uuid.UUID, bool) {
	principal, ok := requirePlatformPrincipal(w, r)
	if !ok {
		return domain.Principal{}, uuid.Nil, false
	}
	merchantID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil || merchantID == uuid.Nil {
		problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidPlatformMerchantID)
		return domain.Principal{}, uuid.Nil, false
	}
	return principal, merchantID, true
}

// parsePlatformMerchantListQuery reads status, q, cursor and limit. Like
// parseAuditListQuery, it parses RawQuery itself so a malformed escape is
// refused. An explicit limit=0 is refused here because the use case reads a
// zero limit as the default page size.
func parsePlatformMerchantListQuery(r *http.Request) (in application.ListPlatformMerchantsInput, detail string, ok bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return application.ListPlatformMerchantsInput{}, detailInvalidQuery, false
	}
	for _, name := range platformMerchantListParams {
		if len(q[name]) > 1 {
			return application.ListPlatformMerchantsInput{}, detailRepeatedMerchantParam, false
		}
	}
	if q.Has("status") && !contracts.MerchantStatus(q.Get("status")).Valid() {
		return application.ListPlatformMerchantsInput{}, detailInvalidMerchantStatus, false
	}
	if q.Has("cursor") && q.Get("cursor") == "" {
		return application.ListPlatformMerchantsInput{}, detailInvalidCursor, false
	}
	var limit int
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > application.MaxPlatformMerchantListLimit {
			return application.ListPlatformMerchantsInput{}, detailInvalidLimit, false
		}
	}
	return application.ListPlatformMerchantsInput{
		Status: domain.MerchantStatus(q.Get("status")),
		Query:  q.Get("q"),
		Cursor: q.Get("cursor"),
		Limit:  limit,
	}, "", true
}

// createPlatformMerchantRequestBody mirrors
// contracts.CreatePlatformMerchantRequest with a raw string OwnerEmail field
// for the same reason as signUpRequestBody.
type createPlatformMerchantRequestBody struct {
	LegalName  string `json:"legal_name"`
	Document   string `json:"document"`
	OwnerEmail string `json:"owner_email"`
}

func decodeCreatePlatformMerchantInput(w http.ResponseWriter, r *http.Request) (application.CreatePlatformMerchantInput, bool) {
	var body *createPlatformMerchantRequestBody
	if !decodeStrictJSON(w, r, &body) || body == nil {
		return application.CreatePlatformMerchantInput{}, false
	}
	legalName, ok := normalizeDisplayName(body.LegalName, maxPlatformLegalNameLength)
	if !ok {
		return application.CreatePlatformMerchantInput{}, false
	}
	ownerEmail, ok := validateRequestEmail(body.OwnerEmail)
	if !ok || !isFourteenDigits(body.Document) {
		return application.CreatePlatformMerchantInput{}, false
	}
	return application.CreatePlatformMerchantInput{
		LegalName:  legalName,
		Document:   body.Document,
		OwnerEmail: ownerEmail,
	}, true
}

// decodeSuspendReason reads the optional SuspendMerchantRequest. No body at
// all means no reason. A body that is sent must be a JSON object: it decodes
// into a pointer so a JSON null is told apart from an empty object.
func decodeSuspendReason(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAuthBodyBytes))
	if err != nil {
		return "", false
	}
	if len(raw) == 0 {
		return "", true
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))

	var body *contracts.SuspendMerchantRequest
	if !decodeStrictJSON(w, r, &body) || body == nil {
		return "", false
	}
	if body.Reason == nil {
		return "", true
	}
	if utf8.RuneCountInString(*body.Reason) > application.MaxSuspendReasonRunes {
		return "", false
	}
	return *body.Reason, true
}

// ---------- DTO mapping ----------

func toContractMerchantPage(out application.ListPlatformMerchantsOutput) contracts.MerchantPage {
	items := make([]contracts.Merchant, 0, len(out.Merchants))
	for _, m := range out.Merchants {
		items = append(items, toContractMerchant(m))
	}
	page := contracts.MerchantPage{Data: items}
	if out.NextCursor != "" {
		page.NextCursor = &out.NextCursor
	}
	return page
}
