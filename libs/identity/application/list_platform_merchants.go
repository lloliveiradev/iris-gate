package application

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Platform merchant listing bounds, matching GET /v1/platform/merchants in
// libs/contracts/http/identity.openapi.yaml.
const (
	// DefaultPlatformMerchantListLimit is the page size when Limit is zero.
	DefaultPlatformMerchantListLimit = 25
	// MaxPlatformMerchantListLimit caps Limit.
	MaxPlatformMerchantListLimit = 100
	// MaxPlatformMerchantCursorLength matches the Cursor parameter maxLength.
	MaxPlatformMerchantCursorLength = 512
	// MaxPlatformMerchantQueryLength matches the q parameter maxLength (in runes).
	MaxPlatformMerchantQueryLength = 120
)

// ErrInvalidMerchantCursor reports a client-supplied cursor that is malformed,
// oversized or incomplete. It wraps domain.ErrValidation so callers can tell a
// bad cursor apart from other validation failures or storage faults.
var ErrInvalidMerchantCursor = fmt.Errorf("%w: invalid merchant cursor", domain.ErrValidation)

// MerchantCursor marks a position in the (created_at DESC, id DESC) listing of
// merchants. It carries no filter.
type MerchantCursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

// PlatformMerchantFilter narrows PlatformMerchantLister.List.
type PlatformMerchantFilter struct {
	// Status, when non-empty, keeps only merchants with this exact status.
	Status domain.MerchantStatus
	// Query, when non-empty, is a trimmed case-insensitive literal substring
	// to match against legal_name.
	Query string
	// After, when set, keeps only merchants strictly after this position in
	// (created_at DESC, id DESC) order.
	After *MerchantCursor
	// Limit is the page size; zero or less selects
	// DefaultPlatformMerchantListLimit, and it is capped at
	// MaxPlatformMerchantListLimit.
	Limit int
	// PeekNext asks List to fetch one row beyond EffectiveLimit so the caller
	// can detect whether another page exists without capping the extra row at
	// MaxPlatformMerchantListLimit.
	PeekNext bool
}

// EffectiveLimit returns Limit with the default and maximum applied.
func (f PlatformMerchantFilter) EffectiveLimit() int {
	switch {
	case f.Limit <= 0:
		return DefaultPlatformMerchantListLimit
	case f.Limit > MaxPlatformMerchantListLimit:
		return MaxPlatformMerchantListLimit
	default:
		return f.Limit
	}
}

// FetchLimit returns the row count List should request from storage:
// EffectiveLimit, or EffectiveLimit+1 when PeekNext is set.
func (f PlatformMerchantFilter) FetchLimit() int {
	n := f.EffectiveLimit()
	if f.PeekNext {
		return n + 1
	}
	return n
}

// PlatformMerchantLister reads pages of merchants across all tenants for the
// platform console.
type PlatformMerchantLister interface {
	// List returns merchants matching filter in (created_at DESC, id DESC)
	// order, with at most filter.FetchLimit() rows. When nothing matches it
	// returns an empty non-nil slice.
	List(ctx context.Context, filter PlatformMerchantFilter) ([]domain.Merchant, error)
}

// ListPlatformMerchantsInput narrows a platform console merchant listing.
type ListPlatformMerchantsInput struct {
	// Principal is the authenticated caller. Only PrincipalPlatformUser
	// holding domain.PermPlatformMerchantsManage may list.
	Principal domain.Principal
	// Status, when non-empty, keeps only merchants with this exact status.
	Status domain.MerchantStatus
	// Query is a case-insensitive literal substring match on legal_name.
	// Whitespace is trimmed; empty disables the filter.
	Query string
	// Cursor is the opaque next_cursor returned by the previous page.
	Cursor string
	// Limit is the page size. Zero selects DefaultPlatformMerchantListLimit;
	// values below zero or above MaxPlatformMerchantListLimit answer
	// domain.ErrValidation.
	Limit int
}

// ListPlatformMerchantsOutput is one page of merchants in (created_at DESC,
// id DESC) order. Merchants is always non-nil; NextCursor is empty on the last
// page.
type ListPlatformMerchantsOutput struct {
	Merchants  []domain.Merchant
	NextCursor string
}

// ListPlatformMerchantsUseCase lists merchants for the platform console with
// optional status and legal_name filters and keyset cursor pagination.
type ListPlatformMerchantsUseCase struct {
	merchants PlatformMerchantLister
}

// NewListPlatformMerchantsUseCase wires the use case.
func NewListPlatformMerchantsUseCase(merchants PlatformMerchantLister) *ListPlatformMerchantsUseCase {
	return &ListPlatformMerchantsUseCase{merchants: merchants}
}

// Execute authorizes the caller, validates filters and cursor, fetches one
// page plus a lookahead row, and encodes NextCursor when more rows follow.
func (uc *ListPlatformMerchantsUseCase) Execute(
	ctx context.Context,
	in ListPlatformMerchantsInput,
) (ListPlatformMerchantsOutput, error) {
	if in.Principal.Type != domain.PrincipalPlatformUser || !in.Principal.Can(domain.PermPlatformMerchantsManage) {
		return ListPlatformMerchantsOutput{}, fmt.Errorf("%w: requires platform %s", ErrInsufficientRole, domain.PermPlatformMerchantsManage)
	}
	if in.Status != "" && !isValidMerchantStatus(in.Status) {
		return ListPlatformMerchantsOutput{}, fmt.Errorf("%w: unknown merchant status %q", domain.ErrValidation, in.Status)
	}
	query, err := normalizeMerchantQuery(in.Query)
	if err != nil {
		return ListPlatformMerchantsOutput{}, err
	}
	if in.Limit < 0 || in.Limit > MaxPlatformMerchantListLimit {
		return ListPlatformMerchantsOutput{}, fmt.Errorf("%w: limit must be between 1 and %d", domain.ErrValidation, MaxPlatformMerchantListLimit)
	}
	limit := in.Limit
	if limit == 0 {
		limit = DefaultPlatformMerchantListLimit
	}

	var after *MerchantCursor
	if in.Cursor != "" {
		c, err := DecodeMerchantCursor(in.Cursor)
		if err != nil {
			return ListPlatformMerchantsOutput{}, err
		}
		after = &c
	}

	merchants, err := uc.merchants.List(ctx, PlatformMerchantFilter{
		Status:   in.Status,
		Query:    query,
		After:    after,
		Limit:    limit,
		PeekNext: true,
	})
	if err != nil {
		return ListPlatformMerchantsOutput{}, fmt.Errorf("list platform merchants: %w", err)
	}

	var nextCursor string
	if len(merchants) > limit {
		merchants = merchants[:limit]
		last := merchants[len(merchants)-1]
		nextCursor = EncodeMerchantCursor(MerchantCursor{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	if merchants == nil {
		merchants = []domain.Merchant{}
	}
	return ListPlatformMerchantsOutput{Merchants: merchants, NextCursor: nextCursor}, nil
}

func isValidMerchantStatus(s domain.MerchantStatus) bool {
	switch s {
	case domain.MerchantPending, domain.MerchantActive, domain.MerchantSuspended:
		return true
	default:
		return false
	}
}

// normalizeMerchantQuery checks UTF-8 validity and rejects control characters
// before trimming so leading or trailing control chars (such as \n or \t) are
// not silently stripped.
func normalizeMerchantQuery(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("%w: query must be valid UTF-8", domain.ErrValidation)
	}
	if hasControlChar(raw) {
		return "", fmt.Errorf("%w: query must not contain control characters", domain.ErrValidation)
	}
	q := strings.TrimSpace(raw)
	if utf8.RuneCountInString(q) > MaxPlatformMerchantQueryLength {
		return "", fmt.Errorf("%w: query must be at most %d characters", domain.ErrValidation, MaxPlatformMerchantQueryLength)
	}
	return q, nil
}

// EncodeMerchantCursor renders c as an opaque URL-safe cursor string for
// (created_at DESC, id DESC) pagination. It carries no filter.
func EncodeMerchantCursor(c MerchantCursor) string {
	raw := c.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + c.ID.String()
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// DecodeMerchantCursor parses an opaque cursor produced by
// EncodeMerchantCursor. Any malformed, oversized or incomplete cursor answers
// ErrInvalidMerchantCursor.
func DecodeMerchantCursor(raw string) (MerchantCursor, error) {
	if raw == "" || len(raw) > MaxPlatformMerchantCursorLength {
		return MerchantCursor{}, ErrInvalidMerchantCursor
	}
	// The base64 decoder silently skips CR and LF, so refuse them outright.
	if strings.ContainsAny(raw, "\r\n") {
		return MerchantCursor{}, ErrInvalidMerchantCursor
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil {
		return MerchantCursor{}, ErrInvalidMerchantCursor
	}
	tsStr, idStr, ok := strings.Cut(string(decoded), "|")
	if !ok || strings.Contains(idStr, "|") {
		return MerchantCursor{}, ErrInvalidMerchantCursor
	}
	ts, err := time.Parse(time.RFC3339Nano, tsStr)
	if err != nil || ts.IsZero() {
		return MerchantCursor{}, ErrInvalidMerchantCursor
	}
	id, err := uuid.Parse(idStr)
	if err != nil || id == uuid.Nil || id.String() != idStr {
		return MerchantCursor{}, ErrInvalidMerchantCursor
	}
	return MerchantCursor{CreatedAt: ts.UTC(), ID: id}, nil
}
