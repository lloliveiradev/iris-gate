package application

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// MaxAuditCursorLength matches the Cursor parameter maxLength in
// libs/contracts/http/identity.openapi.yaml.
const MaxAuditCursorLength = 512

// ErrInvalidAuditCursor reports a client-supplied cursor that is malformed,
// oversized or incomplete. It wraps domain.ErrValidation, but callers must
// match this sentinel to tell a bad cursor apart from a validation failure
// raised while reading stored rows, which is a server fault.
var ErrInvalidAuditCursor = fmt.Errorf("%w: invalid audit cursor", domain.ErrValidation)

// ListAuditEventsInput narrows a merchant's audit log listing.
type ListAuditEventsInput struct {
	MerchantID uuid.UUID
	// Action, when non-empty, keeps only events with this exact action.
	Action string
	// Cursor is the opaque next_cursor returned by the previous page.
	Cursor string
	// Limit is the page size. Zero selects DefaultAuditListLimit; values
	// below zero or above MaxAuditListLimit answer domain.ErrValidation.
	Limit int
}

// ListAuditEventsOutput is one page of audit events in (occurred_at DESC, id
// DESC) order. NextCursor is empty on the last page.
type ListAuditEventsOutput struct {
	Events     []domain.AuditEvent
	NextCursor string
}

// ListAuditEventsUseCase lists the audit events of one merchant with optional
// exact action filtering and keyset cursor pagination. Platform rows
// (merchant_id IS NULL) and rows of other merchants are never returned.
type ListAuditEventsUseCase struct {
	audit AuditLog
}

// NewListAuditEventsUseCase wires the use case.
func NewListAuditEventsUseCase(audit AuditLog) *ListAuditEventsUseCase {
	return &ListAuditEventsUseCase{audit: audit}
}

// Execute validates the input, fetches one page (plus one lookahead row to
// detect whether another page exists), enforces merchant scope as defense in
// depth, and encodes NextCursor when more rows follow.
func (uc *ListAuditEventsUseCase) Execute(ctx context.Context, in ListAuditEventsInput) (ListAuditEventsOutput, error) {
	if in.MerchantID == uuid.Nil {
		return ListAuditEventsOutput{}, fmt.Errorf("%w: merchant_id is required", domain.ErrValidation)
	}
	if in.Limit < 0 || in.Limit > MaxAuditListLimit {
		return ListAuditEventsOutput{}, fmt.Errorf("%w: limit must be between 1 and %d", domain.ErrValidation, MaxAuditListLimit)
	}
	limit := in.Limit
	if limit == 0 {
		limit = DefaultAuditListLimit
	}

	var after *AuditCursor
	if in.Cursor != "" {
		c, err := DecodeAuditCursor(in.Cursor)
		if err != nil {
			return ListAuditEventsOutput{}, err
		}
		after = &c
	}

	events, err := uc.audit.ListByMerchant(ctx, in.MerchantID, AuditListFilter{
		Action:   in.Action,
		After:    after,
		Limit:    limit,
		PeekNext: true,
	})
	if err != nil {
		return ListAuditEventsOutput{}, fmt.Errorf("list audit events: %w", err)
	}

	// Defense in depth: refuse to return any platform row or foreign merchant
	// row even if a storage adapter violates the port contract.
	for _, e := range events {
		if e.MerchantID == nil || *e.MerchantID != in.MerchantID {
			return ListAuditEventsOutput{}, fmt.Errorf("audit log returned event %s outside merchant scope", e.ID)
		}
	}

	var nextCursor string
	if len(events) > limit {
		events = events[:limit]
		last := events[len(events)-1]
		nextCursor = EncodeAuditCursor(AuditCursor{OccurredAt: last.OccurredAt, ID: last.ID})
	}
	return ListAuditEventsOutput{Events: events, NextCursor: nextCursor}, nil
}

// EncodeAuditCursor renders c as an opaque URL-safe cursor string for
// (occurred_at DESC, id DESC) pagination.
func EncodeAuditCursor(c AuditCursor) string {
	raw := c.OccurredAt.UTC().Format(time.RFC3339Nano) + "|" + c.ID.String()
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// DecodeAuditCursor parses an opaque cursor produced by EncodeAuditCursor.
// Any malformed, oversized or incomplete cursor answers ErrInvalidAuditCursor.
func DecodeAuditCursor(raw string) (AuditCursor, error) {
	if raw == "" || len(raw) > MaxAuditCursorLength {
		return AuditCursor{}, ErrInvalidAuditCursor
	}
	// The base64 decoder silently skips CR and LF, so a cursor carrying them
	// would decode to the same value as a clean one; refuse it outright.
	if strings.ContainsAny(raw, "\r\n") {
		return AuditCursor{}, ErrInvalidAuditCursor
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil {
		return AuditCursor{}, ErrInvalidAuditCursor
	}
	tsStr, idStr, ok := strings.Cut(string(decoded), "|")
	if !ok || strings.Contains(idStr, "|") {
		return AuditCursor{}, ErrInvalidAuditCursor
	}
	ts, err := time.Parse(time.RFC3339Nano, tsStr)
	if err != nil || ts.IsZero() {
		return AuditCursor{}, ErrInvalidAuditCursor
	}
	id, err := uuid.Parse(idStr)
	if err != nil || id == uuid.Nil || id.String() != idStr {
		return AuditCursor{}, ErrInvalidAuditCursor
	}
	return AuditCursor{OccurredAt: ts.UTC(), ID: id}, nil
}
