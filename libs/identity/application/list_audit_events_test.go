package application_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

type fakeAuditLog struct {
	events     []domain.AuditEvent
	lastFilter application.AuditListFilter
	err        error
	// rawReturn bypasses scoping when set, to test defense in depth.
	rawReturn []domain.AuditEvent
}

func (f *fakeAuditLog) Append(_ context.Context, _ application.Tx, e domain.AuditEvent) (domain.AuditEvent, error) {
	f.events = append(f.events, e)
	return e, nil
}

func (f *fakeAuditLog) ListByMerchant(_ context.Context, merchantID uuid.UUID, filter application.AuditListFilter) ([]domain.AuditEvent, error) {
	f.lastFilter = filter
	if f.err != nil {
		return nil, f.err
	}
	if f.rawReturn != nil {
		return slices.Clone(f.rawReturn), nil
	}

	var out []domain.AuditEvent
	for _, e := range f.events {
		if e.MerchantID == nil || *e.MerchantID != merchantID {
			continue
		}
		if filter.Action != "" && e.Action != filter.Action {
			continue
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b domain.AuditEvent) int {
		if !a.OccurredAt.Equal(b.OccurredAt) {
			if a.OccurredAt.After(b.OccurredAt) {
				return -1
			}
			return 1
		}
		return bytes.Compare(b.ID[:], a.ID[:])
	})
	if filter.After != nil {
		var after []domain.AuditEvent
		for _, e := range out {
			if e.OccurredAt.Before(filter.After.OccurredAt) ||
				(e.OccurredAt.Equal(filter.After.OccurredAt) && bytes.Compare(e.ID[:], filter.After.ID[:]) < 0) {
				after = append(after, e)
			}
		}
		out = after
	}
	if limit := filter.FetchLimit(); len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func makeAuditEvent(id uuid.UUID, merchantID *uuid.UUID, action string, at time.Time) domain.AuditEvent {
	return domain.AuditEvent{
		ID:         id,
		MerchantID: merchantID,
		Action:     action,
		EntityType: "api_key",
		EntityID:   uuid.NewString(),
		Actor:      actor.Actor{Type: actor.TypeUser, ID: uuid.NewString(), RequestID: "req-1"},
		Data:       map[string]any{"name": "default"},
		OccurredAt: at.UTC(),
	}
}

func TestListAuditEvents_PaginationAndTieBreaker(t *testing.T) {
	t.Parallel()

	merchantA := uuid.New()
	merchantB := uuid.New()
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	// Two events share the exact same occurred_at so pagination must break ties
	// by id DESC without duplicating or skipping rows.
	idLow := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	idHigh := uuid.MustParse("00000000-0000-4000-8000-000000000002")
	idNewest := uuid.MustParse("00000000-0000-4000-8000-000000000003")
	idOldest := uuid.MustParse("00000000-0000-4000-8000-000000000004")

	store := &fakeAuditLog{
		events: []domain.AuditEvent{
			makeAuditEvent(idOldest, &merchantA, "api_key.revoked", base),
			makeAuditEvent(idLow, &merchantA, "api_key.created", base.Add(time.Second)),
			makeAuditEvent(idHigh, &merchantA, "api_key.created", base.Add(time.Second)),
			makeAuditEvent(idNewest, &merchantA, "member.invited", base.Add(2*time.Second)),
			// Foreign merchant and platform rows must never appear.
			makeAuditEvent(uuid.New(), &merchantB, "api_key.created", base.Add(3*time.Second)),
			makeAuditEvent(uuid.New(), nil, "staff.granted", base.Add(4*time.Second)),
		},
	}
	uc := application.NewListAuditEventsUseCase(store)

	// Walk all 4 events of merchantA with page size 2.
	page1, err := uc.Execute(t.Context(), application.ListAuditEventsInput{
		MerchantID: merchantA,
		Limit:      2,
	})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if !store.lastFilter.PeekNext {
		t.Error("expected PeekNext to be true")
	}
	if len(page1.Events) != 2 || page1.Events[0].ID != idNewest || page1.Events[1].ID != idHigh {
		t.Fatalf("page 1 ids = %v, want [%s, %s]", auditIDs(page1.Events), idNewest, idHigh)
	}
	if page1.NextCursor == "" {
		t.Fatal("page 1 NextCursor is empty, want cursor for page 2")
	}

	page2, err := uc.Execute(t.Context(), application.ListAuditEventsInput{
		MerchantID: merchantA,
		Cursor:     page1.NextCursor,
		Limit:      2,
	})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if len(page2.Events) != 2 || page2.Events[0].ID != idLow || page2.Events[1].ID != idOldest {
		t.Fatalf("page 2 ids = %v, want [%s, %s]", auditIDs(page2.Events), idLow, idOldest)
	}
	if page2.NextCursor != "" {
		t.Fatalf("page 2 NextCursor = %q, want empty on exact final page", page2.NextCursor)
	}
}

func TestListAuditEvents_ActionFilterAndMaxLimitNextCursor(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	// Seed MaxAuditListLimit + 1 matching events plus an unrelated action to
	// verify NextCursor is still emitted at the maximum page size.
	events := make([]domain.AuditEvent, 0, application.MaxAuditListLimit+2)
	for i := range application.MaxAuditListLimit + 1 {
		events = append(events, makeAuditEvent(uuid.New(), &merchantID, "api_key.created", base.Add(time.Duration(i)*time.Microsecond)))
	}
	events = append(events, makeAuditEvent(uuid.New(), &merchantID, "member.removed", base.Add(time.Hour)))

	uc := application.NewListAuditEventsUseCase(&fakeAuditLog{events: events})
	page1, err := uc.Execute(t.Context(), application.ListAuditEventsInput{
		MerchantID: merchantID,
		Action:     "api_key.created",
		Limit:      application.MaxAuditListLimit,
	})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if len(page1.Events) != application.MaxAuditListLimit {
		t.Fatalf("page 1 len = %d, want %d", len(page1.Events), application.MaxAuditListLimit)
	}
	if page1.NextCursor == "" {
		t.Fatal("expected NextCursor when MaxAuditListLimit+1 events exist")
	}
	for _, e := range page1.Events {
		if e.Action != "api_key.created" {
			t.Fatalf("unexpected action %q", e.Action)
		}
	}

	page2, err := uc.Execute(t.Context(), application.ListAuditEventsInput{
		MerchantID: merchantID,
		Action:     "api_key.created",
		Cursor:     page1.NextCursor,
		Limit:      application.MaxAuditListLimit,
	})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if len(page2.Events) != 1 || page2.NextCursor != "" {
		t.Fatalf("page 2 len=%d next=%q, want 1 and empty", len(page2.Events), page2.NextCursor)
	}
}

func TestListAuditEvents_DefaultLimit(t *testing.T) {
	t.Parallel()

	store := &fakeAuditLog{}
	uc := application.NewListAuditEventsUseCase(store)
	out, err := uc.Execute(t.Context(), application.ListAuditEventsInput{MerchantID: uuid.New()})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(out.Events) != 0 || out.NextCursor != "" {
		t.Fatalf("got %+v, want empty page", out)
	}
	if store.lastFilter.Limit != application.DefaultAuditListLimit {
		t.Errorf("filter.Limit = %d, want %d", store.lastFilter.Limit, application.DefaultAuditListLimit)
	}
}

func TestListAuditEvents_ValidationErrors(t *testing.T) {
	t.Parallel()

	merchantID := uuid.New()
	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

	tests := []struct {
		name string
		in   application.ListAuditEventsInput
	}{
		{"nil merchant id", application.ListAuditEventsInput{}},
		{"negative limit", application.ListAuditEventsInput{MerchantID: merchantID, Limit: -1}},
		{"limit above max", application.ListAuditEventsInput{MerchantID: merchantID, Limit: application.MaxAuditListLimit + 1}},
		{"cursor not base64", application.ListAuditEventsInput{MerchantID: merchantID, Cursor: "not!valid!base64"}},
		{"cursor oversized", application.ListAuditEventsInput{MerchantID: merchantID, Cursor: strings.Repeat("a", application.MaxAuditCursorLength+1)}},
		{"cursor missing separator", application.ListAuditEventsInput{MerchantID: merchantID, Cursor: encode("2026-11-28T12:00:00Z")}},
		{"cursor extra separator", application.ListAuditEventsInput{MerchantID: merchantID, Cursor: encode("2026-11-28T12:00:00Z|" + uuid.NewString() + "|extra")}},
		{"cursor bad timestamp", application.ListAuditEventsInput{MerchantID: merchantID, Cursor: encode("not-a-time|" + uuid.NewString())}},
		{"cursor zero timestamp", application.ListAuditEventsInput{MerchantID: merchantID, Cursor: encode("0001-01-01T00:00:00Z|" + uuid.NewString())}},
		{"cursor bad uuid", application.ListAuditEventsInput{MerchantID: merchantID, Cursor: encode("2026-11-28T12:00:00Z|not-a-uuid")}},
		{"cursor nil uuid", application.ListAuditEventsInput{MerchantID: merchantID, Cursor: encode("2026-11-28T12:00:00Z|" + uuid.Nil.String())}},
		{"cursor non-canonical uuid", application.ListAuditEventsInput{MerchantID: merchantID, Cursor: encode("2026-11-28T12:00:00Z|urn:uuid:" + uuid.NewString())}},
	}
	uc := application.NewListAuditEventsUseCase(&fakeAuditLog{})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := uc.Execute(t.Context(), tt.in)
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("Execute err = %v, want ErrValidation", err)
			}
			if isCursorCase := tt.in.Cursor != ""; errors.Is(err, application.ErrInvalidAuditCursor) != isCursorCase {
				t.Errorf("errors.Is(err, ErrInvalidAuditCursor) = %v, want %v (err %v)", !isCursorCase, isCursorCase, err)
			}
		})
	}
}

func TestDecodeAuditCursor_RejectsLineBreaks(t *testing.T) {
	t.Parallel()

	valid := application.EncodeAuditCursor(application.AuditCursor{
		OccurredAt: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC),
		ID:         uuid.New(),
	})
	if _, err := application.DecodeAuditCursor(valid); err != nil {
		t.Fatalf("DecodeAuditCursor(valid): %v", err)
	}
	mid := len(valid) / 2
	for name, raw := range map[string]string{
		"embedded LF":   valid[:mid] + "\n" + valid[mid:],
		"embedded CR":   valid[:mid] + "\r" + valid[mid:],
		"trailing CRLF": valid + "\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := application.DecodeAuditCursor(raw); !errors.Is(err, application.ErrInvalidAuditCursor) {
				t.Errorf("DecodeAuditCursor err = %v, want ErrInvalidAuditCursor", err)
			}
		})
	}
}

func TestListAuditEvents_RefusesLeakedPlatformOrForeignRow(t *testing.T) {
	t.Parallel()

	merchantA := uuid.New()
	merchantB := uuid.New()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	cases := map[string]domain.AuditEvent{
		"platform row (nil merchant_id)": makeAuditEvent(uuid.New(), nil, "staff.granted", now),
		"foreign merchant row":           makeAuditEvent(uuid.New(), &merchantB, "api_key.created", now),
	}
	for name, leaked := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uc := application.NewListAuditEventsUseCase(&fakeAuditLog{rawReturn: []domain.AuditEvent{leaked}})
			out, err := uc.Execute(t.Context(), application.ListAuditEventsInput{MerchantID: merchantA})
			if err == nil {
				t.Fatalf("expected error on leaked event, got %+v", out)
			}
			if errors.Is(err, domain.ErrValidation) {
				t.Errorf("leaked row should be an internal error, not ErrValidation: %v", err)
			}
		})

		// The leaked row sits only in the PeekNext lookahead slot (index
		// limit): the scope check must run over it before events[:limit]
		// trims it away.
		t.Run(name+" in lookahead slot", func(t *testing.T) {
			t.Parallel()
			const limit = 2
			rows := []domain.AuditEvent{
				makeAuditEvent(uuid.New(), &merchantA, "api_key.created", now.Add(2*time.Second)),
				makeAuditEvent(uuid.New(), &merchantA, "api_key.created", now.Add(time.Second)),
				leaked,
			}
			uc := application.NewListAuditEventsUseCase(&fakeAuditLog{rawReturn: rows})
			out, err := uc.Execute(t.Context(), application.ListAuditEventsInput{MerchantID: merchantA, Limit: limit})
			if err == nil {
				t.Fatalf("expected error on leaked lookahead event, got %+v", out)
			}
			if errors.Is(err, domain.ErrValidation) {
				t.Errorf("leaked row should be an internal error, not ErrValidation: %v", err)
			}
		})
	}
}

func TestListAuditEvents_StorageValidationErrorIsNotACursorError(t *testing.T) {
	t.Parallel()

	stored := fmt.Errorf("decode audit data: %w", domain.ErrValidation)
	uc := application.NewListAuditEventsUseCase(&fakeAuditLog{err: stored})
	_, err := uc.Execute(t.Context(), application.ListAuditEventsInput{MerchantID: uuid.New()})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want it to wrap the storage error", err)
	}
	if errors.Is(err, application.ErrInvalidAuditCursor) {
		t.Errorf("storage ErrValidation must not match ErrInvalidAuditCursor: %v", err)
	}
}

func TestListAuditEvents_PropagatesRepoError(t *testing.T) {
	t.Parallel()

	boom := errors.New("db down")
	uc := application.NewListAuditEventsUseCase(&fakeAuditLog{err: boom})
	if _, err := uc.Execute(t.Context(), application.ListAuditEventsInput{MerchantID: uuid.New()}); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}

func auditIDs(events []domain.AuditEvent) []uuid.UUID {
	ids := make([]uuid.UUID, len(events))
	for i, e := range events {
		ids[i] = e.ID
	}
	return ids
}
