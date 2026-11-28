package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	openapi_types "github.com/oapi-codegen/runtime/types"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// RouteListAuditEvents declares GET /v1/audit-events: merchant-scoped audit
// log listing, requiring logs.read and open to pending merchants.
var RouteListAuditEvents = httproute.RouteSpec{
	Method:               http.MethodGet,
	Pattern:              "/v1/audit-events",
	TenantScope:          httproute.ScopeTenant,
	Access:               httproute.Merchant(string(domain.PermLogsRead)),
	AllowPendingMerchant: true,
}

const (
	codeValidationError = "validation_error"
	detailInvalidLimit  = "limit must be an integer between 1 and 100"
	detailInvalidCursor = "cursor is not valid"
	detailInvalidQuery  = "query string is not valid"
	detailRepeatedParam = "action, cursor and limit may each appear at most once"
)

// auditListParams are the query parameters GET /v1/audit-events reads.
var auditListParams = []string{"action", "cursor", "limit"}

// handleListAuditEvents returns one page of audit events for the caller's
// merchant, newest first, with optional exact action filtering and cursor
// pagination.
func handleListAuditEvents(uc *application.ListAuditEventsUseCase) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok || !principal.IsMerchant() {
			problem(w, r, http.StatusUnauthorized, codeNoPrincipal, detailNoPrincipal)
			return
		}

		action, cursor, limit, detail, ok := parseAuditListQuery(r)
		if !ok {
			problem(w, r, http.StatusBadRequest, codeValidationError, detail)
			return
		}

		out, err := uc.Execute(r.Context(), application.ListAuditEventsInput{
			MerchantID: principal.MerchantID,
			Action:     action,
			Cursor:     cursor,
			Limit:      limit,
		})
		// Only a bad client cursor is a 400. Any other error, including a
		// domain.ErrValidation raised while decoding a stored row, is a 500.
		switch {
		case errors.Is(err, application.ErrInvalidAuditCursor):
			problem(w, r, http.StatusBadRequest, codeValidationError, detailInvalidCursor)
			return
		case err != nil:
			slog.LogAttrs(r.Context(), slog.LevelError, "audit.list", slog.Any("err", err))
			problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
			return
		}

		writeJSON(w, http.StatusOK, toContractAuditPage(out))
	}
}

// parseAuditListQuery reads action, cursor and limit. It parses RawQuery
// itself because url.URL.Query drops parse errors, which would turn a
// malformed escape such as cursor=%ZZ into a silent first page. Each
// parameter may appear at most once.
func parseAuditListQuery(r *http.Request) (action, cursor string, limit int, detail string, ok bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", "", 0, detailInvalidQuery, false
	}
	for _, name := range auditListParams {
		if len(q[name]) > 1 {
			return "", "", 0, detailRepeatedParam, false
		}
	}
	action = q.Get("action")

	if q.Has("cursor") {
		cursor = q.Get("cursor")
		if cursor == "" {
			return "", "", 0, detailInvalidCursor, false
		}
	}
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > application.MaxAuditListLimit {
			return "", "", 0, detailInvalidLimit, false
		}
		limit = n
	}
	return action, cursor, limit, "", true
}

func toContractAuditPage(out application.ListAuditEventsOutput) contracts.AuditEventPage {
	items := make([]contracts.AuditEvent, 0, len(out.Events))
	for _, e := range out.Events {
		items = append(items, toContractAuditEvent(e))
	}
	page := contracts.AuditEventPage{Data: items}
	if out.NextCursor != "" {
		cursor := out.NextCursor
		page.NextCursor = &cursor
	}
	return page
}

func toContractAuditEvent(e domain.AuditEvent) contracts.AuditEvent {
	data := e.Data
	if data == nil {
		data = map[string]any{}
	}
	out := contracts.AuditEvent{
		Id:         openapi_types.UUID(e.ID),
		Action:     e.Action,
		EntityType: e.EntityType,
		ActorType:  contracts.ActorType(e.Actor.Type),
		ActorId:    e.Actor.ID,
		Data:       &data,
		OccurredAt: e.OccurredAt.UTC(),
	}
	if e.EntityID != "" {
		entityID := e.EntityID
		out.EntityId = &entityID
	}
	if e.Actor.RequestID != "" {
		reqID := e.Actor.RequestID
		out.RequestId = &reqID
	}
	return out
}
