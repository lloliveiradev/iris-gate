// Package httpapi exposes Payments as chi handlers.
package httpapi

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/payments"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/payments/application"
	"github.com/iris-gate/iris-gate/libs/payments/domain"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Merchant permissions the payment routes require. The identity context owns
// the permission matrix; apps/api refuses to start when a route names a
// permission the matrix does not know.
const (
	permPaymentsRead    = "payments.read"
	permPaymentsWrite   = "payments.write"
	permPaymentsCapture = "payments.capture"
)

const (
	paymentIntentsPattern = "/v1/payment-intents"
	paymentIntentPattern  = paymentIntentsPattern + "/{id}"

	// defaultListLimit and maxListLimit bound the list page size.
	defaultListLimit = 50
	maxListLimit     = 200
)

// Route declarations. Every payment route is scoped to the merchant of the
// principal and closed to a merchant that is not active: none sets
// AllowPendingMerchant, so a pending or suspended merchant answers 403
// merchant_not_active.
var (
	// RouteListPaymentIntents declares GET /v1/payment-intents.
	RouteListPaymentIntents = paymentRoute(http.MethodGet, paymentIntentsPattern, permPaymentsRead)
	// RouteCreatePaymentIntent declares POST /v1/payment-intents.
	RouteCreatePaymentIntent = paymentRoute(http.MethodPost, paymentIntentsPattern, permPaymentsWrite)
	// RouteGetPaymentIntent declares GET /v1/payment-intents/{id}.
	RouteGetPaymentIntent = paymentRoute(http.MethodGet, paymentIntentPattern, permPaymentsRead)
	// RouteAuthorizePaymentIntent declares POST /v1/payment-intents/{id}/authorize.
	RouteAuthorizePaymentIntent = paymentRoute(http.MethodPost, paymentIntentPattern+"/authorize", permPaymentsWrite)
	// RouteCapturePaymentIntent declares POST /v1/payment-intents/{id}/capture.
	RouteCapturePaymentIntent = paymentRoute(http.MethodPost, paymentIntentPattern+"/capture", permPaymentsCapture)
)

func paymentRoute(method, pattern, permission string) httproute.RouteSpec {
	return httproute.RouteSpec{
		Method:      method,
		Pattern:     pattern,
		TenantScope: httproute.ScopeTenant,
		Access:      httproute.Merchant(permission),
	}
}

// Routes returns the declaration of every route Mount registers. apps/api
// collects it into the route registry.
func Routes() []httproute.RouteSpec {
	return []httproute.RouteSpec{
		RouteListPaymentIntents,
		RouteCreatePaymentIntent,
		RouteGetPaymentIntent,
		RouteAuthorizePaymentIntent,
		RouteCapturePaymentIntent,
	}
}

// Deps groups what the handlers consume.
type Deps struct {
	CreatePaymentIntent *application.CreatePaymentIntentUseCase
	AuthorizePayment    *application.AuthorizePaymentUseCase
	CapturePayment      *application.CapturePaymentUseCase
	Repo                application.PaymentIntentRepo

	// RequireAccess and IdempotencyMW are plugged in by the composition root
	// (apps/api). RequireAccess builds the access middleware of a route from
	// its declaration and puts the principal in the context; IdempotencyMW
	// reads the merchant it sets, so it always runs after it.
	RequireAccess httproute.Guard
	IdempotencyMW func(http.Handler) http.Handler
}

// Mount registers the routes of Routes on r, each behind the access
// middleware of its declaration. POST /v1/payment-intents also runs the
// idempotency middleware, after access: a caller that may not create an
// intent never reserves a key.
//
// A route whose dependency is nil is not mounted, and nothing is when
// CreatePaymentIntent or RequireAccess is nil. apps/api refuses to start with
// a declared route that is not mounted, so this never drops a route silently.
func Mount(r chi.Router, d Deps) {
	if d.CreatePaymentIntent == nil || d.RequireAccess == nil {
		return
	}
	mount := func(spec httproute.RouteSpec, h http.Handler, extra ...func(http.Handler) http.Handler) {
		r.With(d.RequireAccess(spec)).With(extra...).Method(spec.Method, spec.Pattern, h)
	}

	if d.IdempotencyMW != nil {
		mount(RouteCreatePaymentIntent, handleCreatePaymentIntent(d.CreatePaymentIntent), d.IdempotencyMW)
	}
	// /authorize, /capture, GET list and GET detail are naturally idempotent or
	// read-only.
	if d.AuthorizePayment != nil {
		mount(RouteAuthorizePaymentIntent, handleAuthorize(d.AuthorizePayment))
	}
	if d.CapturePayment != nil {
		mount(RouteCapturePaymentIntent, handleCapture(d.CapturePayment))
	}
	if d.Repo != nil {
		mount(RouteListPaymentIntents, handleListPaymentIntents(d.Repo))
		mount(RouteGetPaymentIntent, handleGetPaymentIntent(d.Repo))
	}
}

// merchantID returns the merchant of the authenticated principal, the only
// source of the merchant a handler may use. It answers 401 when the access
// middleware did not run.
func merchantID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	principal, ok := identityhttp.PrincipalFromContext(r.Context())
	if !ok || !principal.IsMerchant() {
		problem(w, r, http.StatusUnauthorized, "no_principal", "merchant principal missing from context")
		return uuid.Nil, false
	}
	return principal.MerchantID, true
}

func handleListPaymentIntents(repo application.PaymentIntentRepo) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		merchant, ok := merchantID(w, r)
		if !ok {
			return
		}
		limit := defaultListLimit
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= maxListLimit {
				limit = n
			}
		}
		items, err := repo.ListByMerchant(r.Context(), merchant, limit)
		if err != nil {
			mapError(w, r, err)
			return
		}
		out := make([]contracts.PaymentIntent, 0, len(items))
		for _, p := range items {
			out = append(out, toContract(p))
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func handleGetPaymentIntent(repo application.PaymentIntentRepo) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		merchant, ok := merchantID(w, r)
		if !ok {
			return
		}
		id, err := parseIDParam(r, "id")
		if err != nil {
			problem(w, r, http.StatusBadRequest, "invalid_id", err.Error())
			return
		}
		pi, err := repo.GetByID(r.Context(), merchant, id)
		if err != nil {
			mapError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, toContract(pi))
	}
}

func handleCreatePaymentIntent(uc *application.CreatePaymentIntentUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		merchant, ok := merchantID(w, r)
		if !ok {
			return
		}

		var body contracts.CreatePaymentIntentRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			problem(w, r, http.StatusBadRequest, "invalid_body", err.Error())
			return
		}

		money, err := domain.NewMoney(body.Amount.AmountCents, string(body.Amount.Currency))
		if err != nil {
			problem(w, r, http.StatusBadRequest, "invalid_amount", err.Error())
			return
		}

		desc := ""
		if body.Description != nil {
			desc = *body.Description
		}

		pi, err := uc.Execute(r.Context(), application.CreatePaymentIntentInput{
			MerchantID:  merchant,
			Amount:      money,
			CardToken:   body.CardToken,
			Description: desc,
		})
		if err != nil {
			mapError(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, toContract(pi))
	}
}

func handleAuthorize(uc *application.AuthorizePaymentUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		merchant, ok := merchantID(w, r)
		if !ok {
			return
		}
		id, err := parseIDParam(r, "id")
		if err != nil {
			problem(w, r, http.StatusBadRequest, "invalid_id", err.Error())
			return
		}
		pi, err := uc.Execute(r.Context(), merchant, id)
		// A decline is a business outcome, not a failure: the contract answers
		// 200 with the persisted `failed` intent.
		if err != nil && !errors.Is(err, domain.ErrAcquirerRejected) {
			mapError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, toContract(pi))
	}
}

func handleCapture(uc *application.CapturePaymentUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		merchant, ok := merchantID(w, r)
		if !ok {
			return
		}
		id, err := parseIDParam(r, "id")
		if err != nil {
			problem(w, r, http.StatusBadRequest, "invalid_id", err.Error())
			return
		}
		pi, err := uc.Execute(r.Context(), merchant, id)
		if err != nil {
			mapError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, toContract(pi))
	}
}

func parseIDParam(r *http.Request, name string) (uuid.UUID, error) {
	return uuid.Parse(chi.URLParam(r, name))
}

// ---------- DTO mapping ----------

func toContract(p domain.PaymentIntent) contracts.PaymentIntent {
	out := contracts.PaymentIntent{
		Id:         openapi_types.UUID(p.ID),
		MerchantId: openapi_types.UUID(p.MerchantID),
		Amount: contracts.Money{
			AmountCents: p.Amount.AmountCents,
			Currency:    p.Amount.Currency,
		},
		Status:       contracts.PaymentIntentStatus(p.Status),
		CreatedAt:    p.CreatedAt,
		AuthorizedAt: p.AuthorizedAt,
		CapturedAt:   p.CapturedAt,
	}
	if p.CardToken != "" {
		ct := p.CardToken
		out.CardToken = &ct
	}
	if p.Description != "" {
		desc := p.Description
		out.Description = &desc
	}
	return out
}

// ---------- response helpers ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func problem(w http.ResponseWriter, r *http.Request, code int, title, detail string) {
	d := detail
	p := contracts.Problem{Type: "about:blank", Title: title, Status: code, Detail: &d}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(p)
	slog.LogAttrs(r.Context(), slog.LevelInfo, "http.problem",
		slog.Int("status", code), slog.String("title", title),
		slog.String("path", r.URL.Path),
	)
}

func mapError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrValidation):
		problem(w, r, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, domain.ErrIdempotencyConflict):
		problem(w, r, http.StatusConflict, "idempotency_conflict", err.Error())
	case errors.Is(err, domain.ErrPaymentIntentNotFound):
		problem(w, r, http.StatusNotFound, "payment_intent_not_found", "payment intent not found")
	case errors.Is(err, domain.ErrConcurrentUpdate):
		problem(w, r, http.StatusConflict, "concurrent_update", "payment intent was changed by another request; reload and retry")
	case errors.Is(err, domain.ErrInvalidStatusTransition):
		problem(w, r, http.StatusConflict, "invalid_status_transition", err.Error())
	default:
		slog.LogAttrs(r.Context(), slog.LevelError, "http.unhandled", slog.Any("err", err))
		problem(w, r, http.StatusInternalServerError, "internal", "internal error")
	}
}
