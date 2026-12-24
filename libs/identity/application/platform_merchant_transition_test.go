package application_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

const (
	platformMerchantTestLegalName = "Fixture Merchant LTDA"
	platformMerchantTestDocument  = "12345678000199"
	platformMerchantTestEmail     = "owner@example.com"
	platformMerchantTestRequestID = "req-platform-merchant-transition"
	platformMerchantTestReason    = "chargeback threshold exceeded"
	platformMerchantTestKeyPrefix = "pfx12345"

	platformMerchantStepBegin  = "begin"
	platformMerchantStepLock   = "lock"
	platformMerchantStepUpdate = "update"
	platformMerchantStepAudit  = "audit"
	platformMerchantStepCommit = "commit"
	platformMerchantStepRollbk = "rollback"
)

var (
	platformMerchantTestNow     = time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	platformMerchantTestCreated = platformMerchantTestNow.Add(-24 * time.Hour)
	errPlatformMerchantBroken   = errors.New("platform merchant simulated failure")
)

type platformMerchantDB struct {
	mu          sync.Mutex
	merchants   map[uuid.UUID]domain.Merchant
	events      []domain.AuditEvent
	steps       []string
	lockReturns *domain.Merchant
	failLock    error
	failUpdate  error
	failAudit   error
	txCalls     int
}

func platformMerchantNewDB(merchants ...domain.Merchant) *platformMerchantDB {
	db := &platformMerchantDB{merchants: make(map[uuid.UUID]domain.Merchant, len(merchants))}
	for _, m := range merchants {
		db.merchants[m.ID] = m
	}
	return db
}

type platformMerchantTxStore struct {
	db      *platformMerchantDB
	working map[uuid.UUID]domain.Merchant
}

func (s *platformMerchantTxStore) LockByID(_ context.Context, id uuid.UUID) (domain.Merchant, error) {
	s.db.steps = append(s.db.steps, platformMerchantStepLock)
	if s.db.failLock != nil {
		return domain.Merchant{}, s.db.failLock
	}
	if s.db.lockReturns != nil {
		return *s.db.lockReturns, nil
	}
	m, ok := s.working[id]
	if !ok {
		return domain.Merchant{}, domain.ErrMerchantNotFound
	}
	return m, nil
}

func (s *platformMerchantTxStore) UpdateStatus(_ context.Context, m domain.Merchant) (domain.Merchant, error) {
	s.db.steps = append(s.db.steps, platformMerchantStepUpdate)
	if s.db.failUpdate != nil {
		return domain.Merchant{}, s.db.failUpdate
	}
	if _, ok := s.working[m.ID]; !ok {
		return domain.Merchant{}, domain.ErrMerchantNotFound
	}
	s.working[m.ID] = m
	return m, nil
}

// platformMerchantTxAudit stores pending audit events inside the tx and only
// keeps them when the transaction commits, mirroring Postgres rollback.
type platformMerchantTxAudit struct {
	db *platformMerchantDB
}

type platformMerchantTxHandle struct {
	pending []domain.AuditEvent
}

func (h *platformMerchantTxHandle) record(e domain.AuditEvent) {
	h.pending = append(h.pending, e)
}

type platformMerchantTxWrapper struct {
	db *platformMerchantDB
}

func (w *platformMerchantTxWrapper) InPlatformMerchantTransitionTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.PlatformMerchantTransitionTx) error,
) error {
	w.db.mu.Lock()
	defer w.db.mu.Unlock()

	w.db.txCalls++
	w.db.steps = append(w.db.steps, platformMerchantStepBegin)
	working := make(map[uuid.UUID]domain.Merchant, len(w.db.merchants))
	for id, m := range w.db.merchants {
		working[id] = m
	}
	handle := &platformMerchantTxHandle{}
	err := fn(ctx, application.PlatformMerchantTransitionTx{
		Merchants: &platformMerchantTxStore{db: w.db, working: working},
		Raw:       handle,
	})
	if err != nil {
		w.db.steps = append(w.db.steps, platformMerchantStepRollbk)
		return err
	}
	w.db.merchants = working
	w.db.events = append(w.db.events, handle.pending...)
	w.db.steps = append(w.db.steps, platformMerchantStepCommit)
	return nil
}

func (a platformMerchantTxAudit) Append(
	_ context.Context,
	tx application.Tx,
	event domain.AuditEvent,
) (domain.AuditEvent, error) {
	handle, ok := tx.(*platformMerchantTxHandle)
	if !ok {
		return domain.AuditEvent{}, application.ErrAuditTxRequired
	}
	a.db.steps = append(a.db.steps, platformMerchantStepAudit)
	if a.db.failAudit != nil {
		return domain.AuditEvent{}, a.db.failAudit
	}
	handle.record(event)
	return event, nil
}

func (a platformMerchantTxAudit) ListByMerchant(
	context.Context,
	uuid.UUID,
	application.AuditListFilter,
) ([]domain.AuditEvent, error) {
	return nil, errors.New("unexpected ListByMerchant call")
}

func platformMerchantHarness(db *platformMerchantDB, clock application.Clock) (
	*application.ApproveMerchantUseCase,
	*application.SuspendMerchantUseCase,
	*application.ReactivateMerchantUseCase,
) {
	tx := &platformMerchantTxWrapper{db: db}
	audit := platformMerchantTxAudit{db: db}
	ids := &seqIDs{}
	approve := application.NewApproveMerchantUseCase(application.ApproveMerchantDeps{
		Transactor: tx, Audit: audit, IDs: ids, Clock: clock,
	})
	suspend := application.NewSuspendMerchantUseCase(application.SuspendMerchantDeps{
		Transactor: tx, Audit: audit, IDs: ids, Clock: clock,
	})
	reactivate := application.NewReactivateMerchantUseCase(application.ReactivateMerchantDeps{
		Transactor: tx, Audit: audit, IDs: ids, Clock: clock,
	})
	return approve, suspend, reactivate
}

func platformMerchantFixture(status domain.MerchantStatus, approvedAt *time.Time) domain.Merchant {
	return domain.Merchant{
		ID:           uuid.New(),
		LegalName:    platformMerchantTestLegalName,
		Document:     platformMerchantTestDocument,
		ContactEmail: platformMerchantTestEmail,
		Status:       status,
		Onboarding:   domain.MerchantSelfSignup,
		ApprovedAt:   approvedAt,
		CreatedAt:    platformMerchantTestCreated,
		UpdatedAt:    platformMerchantTestCreated,
	}
}

func platformMerchantAdminPrincipal(t *testing.T) domain.Principal {
	t.Helper()
	p, err := domain.NewPlatformPrincipal(domain.PlatformStaff{
		UserID: uuid.New(),
		Role:   domain.PlatformAdmin,
	}, platformMerchantTestNow)
	if err != nil {
		t.Fatalf("NewPlatformPrincipal: %v", err)
	}
	return p.WithRequestID(platformMerchantTestRequestID)
}

func platformMerchantSupportPrincipal(t *testing.T) domain.Principal {
	t.Helper()
	p, err := domain.NewPlatformPrincipal(domain.PlatformStaff{
		UserID: uuid.New(),
		Role:   domain.PlatformSupport,
	}, platformMerchantTestNow)
	if err != nil {
		t.Fatalf("NewPlatformPrincipal support: %v", err)
	}
	return p
}

func platformMerchantUserPrincipal(t *testing.T, merchantID uuid.UUID) domain.Principal {
	t.Helper()
	p, err := domain.NewUserPrincipal(domain.Membership{
		MerchantID: merchantID,
		UserID:     uuid.New(),
		Role:       domain.RoleOwner,
		Status:     domain.MembershipActive,
	}, platformMerchantTestNow)
	if err != nil {
		t.Fatalf("NewUserPrincipal: %v", err)
	}
	return p
}

func platformMerchantAPIKeyPrincipal(t *testing.T, merchantID uuid.UUID) domain.Principal {
	t.Helper()
	p, err := domain.NewAPIKeyPrincipal(domain.APIKey{
		ID:         uuid.New(),
		MerchantID: merchantID,
		Kind:       domain.APIKeySecret,
		Prefix:     platformMerchantTestKeyPrefix,
		Status:     domain.APIKeyActive,
	})
	if err != nil {
		t.Fatalf("NewAPIKeyPrincipal: %v", err)
	}
	return p
}

func platformMerchantAssertAudit(
	t *testing.T,
	event domain.AuditEvent,
	merchantID uuid.UUID,
	caller domain.Principal,
	action, prevStatus, newStatus string,
	wantReason *string,
) {
	t.Helper()
	if event.Action != action {
		t.Errorf("audit action = %q, want %q", event.Action, action)
	}
	if event.EntityType != application.MerchantEntityType {
		t.Errorf("audit entity_type = %q, want %q", event.EntityType, application.MerchantEntityType)
	}
	if event.EntityID != merchantID.String() {
		t.Errorf("audit entity_id = %q, want %q", event.EntityID, merchantID.String())
	}
	if event.MerchantID == nil || *event.MerchantID != merchantID {
		t.Errorf("audit merchant_id = %v, want %s", event.MerchantID, merchantID)
	}
	wantActor, err := caller.Actor()
	if err != nil {
		t.Fatalf("caller.Actor: %v", err)
	}
	if event.Actor != wantActor {
		t.Errorf("audit actor = %+v, want %+v", event.Actor, wantActor)
	}
	if !event.OccurredAt.Equal(platformMerchantTestNow) {
		t.Errorf("audit occurred_at = %v, want %v", event.OccurredAt, platformMerchantTestNow)
	}
	if event.Data["previous_status"] != prevStatus || event.Data["status"] != newStatus {
		t.Errorf("audit statuses = %#v, want %s -> %s", event.Data, prevStatus, newStatus)
	}
	reasonVal, hasReason := event.Data["reason"]
	if wantReason == nil {
		if hasReason || len(event.Data) != 2 {
			t.Errorf("audit data = %#v, want no reason and 2 keys", event.Data)
		}
		return
	}
	if !hasReason || reasonVal != *wantReason || len(event.Data) != 3 {
		t.Errorf("audit data = %#v, want reason=%q and 3 keys", event.Data, *wantReason)
	}
}

func TestApproveMerchant_MovesPendingToActiveWithAudit(t *testing.T) {
	t.Parallel()
	merchant := platformMerchantFixture(domain.MerchantPending, nil)
	db := platformMerchantNewDB(merchant)
	caller := platformMerchantAdminPrincipal(t)
	approve, _, _ := platformMerchantHarness(db, fixedClock{t: platformMerchantTestNow})

	got, err := approve.Execute(t.Context(), application.ApproveMerchantInput{
		Principal:  caller,
		MerchantID: merchant.ID,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got.Status != domain.MerchantActive || got.ApprovedAt == nil || !got.ApprovedAt.Equal(platformMerchantTestNow) || !got.UpdatedAt.Equal(platformMerchantTestNow) {
		t.Fatalf("merchant = %+v, want active with approved_at and updated_at = %v", got, platformMerchantTestNow)
	}
	if stored := db.merchants[merchant.ID]; stored.Status != domain.MerchantActive || stored.ApprovedAt == nil || !stored.ApprovedAt.Equal(platformMerchantTestNow) {
		t.Fatalf("stored = %+v", stored)
	}
	wantSteps := []string{platformMerchantStepBegin, platformMerchantStepLock, platformMerchantStepUpdate, platformMerchantStepAudit, platformMerchantStepCommit}
	if !slices.Equal(db.steps, wantSteps) {
		t.Fatalf("steps = %v, want %v", db.steps, wantSteps)
	}
	if len(db.events) != 1 {
		t.Fatalf("events = %d, want 1", len(db.events))
	}
	platformMerchantAssertAudit(t, db.events[0], merchant.ID, caller, application.ActionMerchantApproved, string(domain.MerchantPending), string(domain.MerchantActive), nil)
}

func TestSuspendMerchant_MovesActiveToSuspendedAndHandlesReason(t *testing.T) {
	t.Parallel()
	approvedAt := platformMerchantTestNow.Add(-2 * time.Hour)
	longMultiByte := strings.Repeat("é", 520)
	wantTruncated := strings.Repeat("é", application.MaxSuspendReasonRunes)

	for name, tc := range map[string]struct {
		reason     string
		wantReason *string
	}{
		"omitted when empty": {
			reason:     "",
			wantReason: nil,
		},
		"omitted when whitespace only": {
			reason:     " \t\n  ",
			wantReason: nil,
		},
		"trimmed keeping newline and tab": {
			reason:     "  line one\n\tline two  ",
			wantReason: new("line one\n\tline two"),
		},
		"crlf normalized to lf": {
			reason:     "  line one\r\nline two\r\n\tline three  ",
			wantReason: new("line one\nline two\n\tline three"),
		},
		"omitted when crlf whitespace only": {
			reason:     " \r\n\t\r\n ",
			wantReason: nil,
		},
		"exact max runes kept": {
			reason:     strings.Repeat("界", application.MaxSuspendReasonRunes),
			wantReason: new(strings.Repeat("界", application.MaxSuspendReasonRunes)),
		},
		"truncated in runes without breaking utf8": {
			reason:     "  " + longMultiByte + "  ",
			wantReason: &wantTruncated,
		},
		"trailing whitespace trimmed after truncation": {
			reason:     strings.Repeat("a", application.MaxSuspendReasonRunes-3) + " \t\noverflow",
			wantReason: new(strings.Repeat("a", application.MaxSuspendReasonRunes-3)),
		},
		"multibyte trailing whitespace trimmed after truncation": {
			reason:     strings.Repeat("é", application.MaxSuspendReasonRunes-2) + "   tail",
			wantReason: new(strings.Repeat("é", application.MaxSuspendReasonRunes-2)),
		},
		"crlf at truncation boundary trimmed after conversion": {
			reason:     strings.Repeat("a", application.MaxSuspendReasonRunes-1) + "\r\ntail",
			wantReason: new(strings.Repeat("a", application.MaxSuspendReasonRunes-1)),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			merchant := platformMerchantFixture(domain.MerchantActive, &approvedAt)
			db := platformMerchantNewDB(merchant)
			caller := platformMerchantAdminPrincipal(t)
			_, suspend, _ := platformMerchantHarness(db, fixedClock{t: platformMerchantTestNow})

			got, err := suspend.Execute(t.Context(), application.SuspendMerchantInput{
				Principal:  caller,
				MerchantID: merchant.ID,
				Reason:     tc.reason,
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if got.Status != domain.MerchantSuspended || got.ApprovedAt == nil || !got.ApprovedAt.Equal(approvedAt) || !got.UpdatedAt.Equal(platformMerchantTestNow) {
				t.Fatalf("merchant = %+v", got)
			}
			if len(db.events) != 1 {
				t.Fatalf("events = %d, want 1", len(db.events))
			}
			if gotReason, ok := db.events[0].Data["reason"].(string); ok && !utf8.ValidString(gotReason) {
				t.Fatalf("audit reason is not valid UTF-8")
			}
			platformMerchantAssertAudit(t, db.events[0], merchant.ID, caller, application.ActionMerchantSuspended, string(domain.MerchantActive), string(domain.MerchantSuspended), tc.wantReason)
		})
	}
}

func TestSuspendMerchant_RejectsInvalidReasonsWithoutReadingOrEchoing(t *testing.T) {
	t.Parallel()
	approvedAt := platformMerchantTestNow.Add(-2 * time.Hour)
	for name, reason := range map[string]string{
		"nul only":                   "\x00",
		"embedded nul":               "risk\x00note",
		"nul past rune limit":        strings.Repeat("a", application.MaxSuspendReasonRunes+10) + "\x00",
		"lone carriage return":       "line1\rline2",
		"trailing lone carriage ret": "line1\r",
		"lone cr before crlf":        "line1\r\r\nline2",
		"lone cr past rune limit":    strings.Repeat("a", application.MaxSuspendReasonRunes+10) + "\r",
		"bell control":               "alert\x07",
		"escape control":             "esc\x1b",
		"del control":                "del\x7f",
		"c1 control":                 "c1\u0085",
		"invalid utf8":               string([]byte{0xff, 0xfe, 'a'}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			merchant := platformMerchantFixture(domain.MerchantActive, &approvedAt)
			db := platformMerchantNewDB(merchant)
			_, suspend, _ := platformMerchantHarness(db, fixedClock{t: platformMerchantTestNow})

			_, err := suspend.Execute(t.Context(), application.SuspendMerchantInput{
				Principal:  platformMerchantAdminPrincipal(t),
				MerchantID: merchant.ID,
				Reason:     reason,
			})
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
			if strings.Contains(err.Error(), reason) && reason != "" {
				t.Fatalf("error echoed raw reason")
			}
			if db.txCalls != 0 || len(db.events) != 0 {
				t.Fatalf("txCalls = %d, events = %d, want 0 and 0", db.txCalls, len(db.events))
			}
		})
	}
}

func TestReactivateMerchant_MovesSuspendedToActiveKeepingApprovedAt(t *testing.T) {
	t.Parallel()
	approvedAt := platformMerchantTestNow.Add(-48 * time.Hour)
	merchant := platformMerchantFixture(domain.MerchantSuspended, &approvedAt)
	db := platformMerchantNewDB(merchant)
	caller := platformMerchantAdminPrincipal(t)
	_, _, reactivate := platformMerchantHarness(db, fixedClock{t: platformMerchantTestNow})

	got, err := reactivate.Execute(t.Context(), application.ReactivateMerchantInput{
		Principal:  caller,
		MerchantID: merchant.ID,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got.Status != domain.MerchantActive || got.ApprovedAt == nil || !got.ApprovedAt.Equal(approvedAt) || !got.UpdatedAt.Equal(platformMerchantTestNow) {
		t.Fatalf("merchant = %+v", got)
	}
	if len(db.events) != 1 {
		t.Fatalf("events = %d, want 1", len(db.events))
	}
	platformMerchantAssertAudit(t, db.events[0], merchant.ID, caller, application.ActionMerchantReactivated, string(domain.MerchantSuspended), string(domain.MerchantActive), nil)
}

func TestPlatformMerchantTransitions_ForbiddenPrincipalsDeniedBeforeAnyRead(t *testing.T) {
	t.Parallel()
	merchant := platformMerchantFixture(domain.MerchantPending, nil)
	injectedUser := platformMerchantUserPrincipal(t, merchant.ID)
	injectedUser.Permissions = append(injectedUser.Permissions, domain.PermPlatformMerchantsManage)
	injectedKey := platformMerchantAPIKeyPrincipal(t, merchant.ID)
	injectedKey.Permissions = append(injectedKey.Permissions, domain.PermPlatformMerchantsManage)
	nilIDPlatform := platformMerchantAdminPrincipal(t)
	nilIDPlatform.ID = uuid.Nil

	principals := map[string]domain.Principal{
		"zero principal":            {},
		"merchant user":             platformMerchantUserPrincipal(t, merchant.ID),
		"merchant user with perm":   injectedUser,
		"api key":                   platformMerchantAPIKeyPrincipal(t, merchant.ID),
		"api key with perm":         injectedKey,
		"platform support":          platformMerchantSupportPrincipal(t),
		"platform user with nil id": nilIDPlatform,
	}

	for name, p := range principals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := platformMerchantNewDB(merchant)
			approve, suspend, reactivate := platformMerchantHarness(db, fixedClock{t: platformMerchantTestNow})

			_, errApprove := approve.Execute(t.Context(), application.ApproveMerchantInput{Principal: p, MerchantID: merchant.ID})
			_, errSuspend := suspend.Execute(t.Context(), application.SuspendMerchantInput{Principal: p, MerchantID: merchant.ID, Reason: "\x00"})
			_, errReactivate := reactivate.Execute(t.Context(), application.ReactivateMerchantInput{Principal: p, MerchantID: merchant.ID})

			for _, err := range []error{errApprove, errSuspend, errReactivate} {
				if !errors.Is(err, application.ErrInsufficientRole) {
					t.Errorf("err = %v, want ErrInsufficientRole", err)
				}
			}
			if db.txCalls != 0 || len(db.events) != 0 {
				t.Fatalf("txCalls = %d, events = %d, want 0 and 0", db.txCalls, len(db.events))
			}
		})
	}
}

func TestPlatformMerchantTransitions_ValidationUnknownAndWrongStatusWriteNothing(t *testing.T) {
	t.Parallel()
	approvedAt := platformMerchantTestNow.Add(-time.Hour)
	caller := platformMerchantAdminPrincipal(t)
	otherMerchant := platformMerchantFixture(domain.MerchantPending, nil)

	tests := []struct {
		name      string
		merchant  domain.Merchant
		targetID  uuid.UUID
		op        string
		breakDB   func(*platformMerchantDB)
		wantErr   error
		wantTxNum int
	}{
		{"approve nil id", platformMerchantFixture(domain.MerchantPending, nil), uuid.Nil, "approve", nil, domain.ErrValidation, 0},
		{"suspend nil id", platformMerchantFixture(domain.MerchantActive, &approvedAt), uuid.Nil, "suspend", nil, domain.ErrValidation, 0},
		{"reactivate nil id", platformMerchantFixture(domain.MerchantSuspended, &approvedAt), uuid.Nil, "reactivate", nil, domain.ErrValidation, 0},
		{"approve unknown", platformMerchantFixture(domain.MerchantPending, nil), uuid.New(), "approve", nil, domain.ErrMerchantNotFound, 1},
		{"suspend unknown", platformMerchantFixture(domain.MerchantActive, &approvedAt), uuid.New(), "suspend", nil, domain.ErrMerchantNotFound, 1},
		{"reactivate unknown", platformMerchantFixture(domain.MerchantSuspended, &approvedAt), uuid.New(), "reactivate", nil, domain.ErrMerchantNotFound, 1},
		{"approve mismatched lock row", platformMerchantFixture(domain.MerchantPending, nil), uuid.New(), "approve", func(db *platformMerchantDB) { db.lockReturns = &otherMerchant }, domain.ErrMerchantNotFound, 1},
		{"approve already active", platformMerchantFixture(domain.MerchantActive, &approvedAt), uuid.Nil, "approve", nil, domain.ErrInvalidStatusTransition, 1},
		{"approve suspended", platformMerchantFixture(domain.MerchantSuspended, &approvedAt), uuid.Nil, "approve", nil, domain.ErrInvalidStatusTransition, 1},
		{"suspend pending", platformMerchantFixture(domain.MerchantPending, nil), uuid.Nil, "suspend", nil, domain.ErrInvalidStatusTransition, 1},
		{"suspend already suspended", platformMerchantFixture(domain.MerchantSuspended, &approvedAt), uuid.Nil, "suspend", nil, domain.ErrInvalidStatusTransition, 1},
		{"reactivate pending", platformMerchantFixture(domain.MerchantPending, nil), uuid.Nil, "reactivate", nil, domain.ErrInvalidStatusTransition, 1},
		{"reactivate already active", platformMerchantFixture(domain.MerchantActive, &approvedAt), uuid.Nil, "reactivate", nil, domain.ErrInvalidStatusTransition, 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := platformMerchantNewDB(tc.merchant)
			if tc.breakDB != nil {
				tc.breakDB(db)
			}
			approve, suspend, reactivate := platformMerchantHarness(db, fixedClock{t: platformMerchantTestNow})
			targetID := tc.targetID
			if targetID == uuid.Nil && tc.wantTxNum > 0 {
				targetID = tc.merchant.ID
			}
			before := db.merchants[tc.merchant.ID]
			var err error
			switch tc.op {
			case "approve":
				_, err = approve.Execute(t.Context(), application.ApproveMerchantInput{Principal: caller, MerchantID: targetID})
			case "suspend":
				_, err = suspend.Execute(t.Context(), application.SuspendMerchantInput{Principal: caller, MerchantID: targetID, Reason: platformMerchantTestReason})
			case "reactivate":
				_, err = reactivate.Execute(t.Context(), application.ReactivateMerchantInput{Principal: caller, MerchantID: targetID})
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if db.txCalls != tc.wantTxNum {
				t.Errorf("txCalls = %d, want %d", db.txCalls, tc.wantTxNum)
			}
			if len(db.events) != 0 {
				t.Errorf("events = %d, want 0", len(db.events))
			}
			if got := db.merchants[tc.merchant.ID]; got.Status != before.Status || got.UpdatedAt != before.UpdatedAt {
				t.Errorf("merchant changed: got %+v, want %+v", got, before)
			}
			if slices.Contains(db.steps, platformMerchantStepUpdate) {
				t.Errorf("UpdateStatus was called unexpectedly: steps=%v", db.steps)
			}
		})
	}
}

func TestPlatformMerchantTransitions_UpdateAndAuditFailuresRollBack(t *testing.T) {
	t.Parallel()
	approvedAt := platformMerchantTestNow.Add(-time.Hour)
	caller := platformMerchantAdminPrincipal(t)

	for name, tc := range map[string]struct {
		op         string
		merchant   domain.Merchant
		failUpdate error
		failAudit  error
	}{
		"approve update fails":    {"approve", platformMerchantFixture(domain.MerchantPending, nil), errPlatformMerchantBroken, nil},
		"approve audit fails":     {"approve", platformMerchantFixture(domain.MerchantPending, nil), nil, errPlatformMerchantBroken},
		"suspend update fails":    {"suspend", platformMerchantFixture(domain.MerchantActive, &approvedAt), errPlatformMerchantBroken, nil},
		"suspend audit fails":     {"suspend", platformMerchantFixture(domain.MerchantActive, &approvedAt), nil, errPlatformMerchantBroken},
		"reactivate update fails": {"reactivate", platformMerchantFixture(domain.MerchantSuspended, &approvedAt), errPlatformMerchantBroken, nil},
		"reactivate audit fails":  {"reactivate", platformMerchantFixture(domain.MerchantSuspended, &approvedAt), nil, errPlatformMerchantBroken},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := platformMerchantNewDB(tc.merchant)
			db.failUpdate = tc.failUpdate
			db.failAudit = tc.failAudit
			approve, suspend, reactivate := platformMerchantHarness(db, fixedClock{t: platformMerchantTestNow})

			var (
				got domain.Merchant
				err error
			)
			switch tc.op {
			case "approve":
				got, err = approve.Execute(t.Context(), application.ApproveMerchantInput{Principal: caller, MerchantID: tc.merchant.ID})
			case "suspend":
				got, err = suspend.Execute(t.Context(), application.SuspendMerchantInput{Principal: caller, MerchantID: tc.merchant.ID, Reason: platformMerchantTestReason})
			case "reactivate":
				got, err = reactivate.Execute(t.Context(), application.ReactivateMerchantInput{Principal: caller, MerchantID: tc.merchant.ID})
			}
			if !errors.Is(err, errPlatformMerchantBroken) || got.ID != uuid.Nil {
				t.Fatalf("got = %+v, err = %v, want empty merchant and %v", got, err, errPlatformMerchantBroken)
			}
			stored := db.merchants[tc.merchant.ID]
			if stored.Status != tc.merchant.Status || !stored.UpdatedAt.Equal(tc.merchant.UpdatedAt) {
				t.Fatalf("merchant was not rolled back: got %+v, want %+v", stored, tc.merchant)
			}
			if len(db.events) != 0 {
				t.Fatalf("events = %d, want 0", len(db.events))
			}
			if !slices.Contains(db.steps, platformMerchantStepRollbk) {
				t.Fatalf("steps = %v, want rollback", db.steps)
			}
		})
	}
}

func TestSuspendMerchant_ConcurrentSuspendsHaveOneWinner(t *testing.T) {
	t.Parallel()
	approvedAt := platformMerchantTestNow.Add(-time.Hour)
	merchant := platformMerchantFixture(domain.MerchantActive, &approvedAt)
	db := platformMerchantNewDB(merchant)
	caller := platformMerchantAdminPrincipal(t)
	_, suspend, _ := platformMerchantHarness(db, fixedClock{t: platformMerchantTestNow})

	const racers = 4
	errs := make([]error, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Go(func() {
			_, errs[i] = suspend.Execute(t.Context(), application.SuspendMerchantInput{
				Principal:  caller,
				MerchantID: merchant.ID,
				Reason:     platformMerchantTestReason,
			})
		})
	}
	wg.Wait()

	wins := 0
	for _, err := range errs {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, domain.ErrInvalidStatusTransition):
		default:
			t.Fatalf("unexpected err: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("wins = %d, want 1", wins)
	}
	if len(db.events) != 1 {
		t.Fatalf("events = %d, want 1", len(db.events))
	}
}

func TestPlatformMerchantTransitions_TruncateClockToMicroseconds(t *testing.T) {
	t.Parallel()
	nanoNow := time.Date(2026, 12, 24, 15, 0, 0, 123_456_789, time.UTC)
	wantNow := time.Date(2026, 12, 24, 15, 0, 0, 123_456_000, time.UTC)
	approvedAt := platformMerchantTestNow.Add(-2 * time.Hour)
	caller := platformMerchantAdminPrincipal(t)

	t.Run("approve", func(t *testing.T) {
		t.Parallel()
		merchant := platformMerchantFixture(domain.MerchantPending, nil)
		db := platformMerchantNewDB(merchant)
		approve, _, _ := platformMerchantHarness(db, fixedClock{t: nanoNow})

		got, err := approve.Execute(t.Context(), application.ApproveMerchantInput{
			Principal:  caller,
			MerchantID: merchant.ID,
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if got.ApprovedAt == nil || !got.ApprovedAt.Equal(wantNow) {
			t.Errorf("ApprovedAt = %v, want %v", got.ApprovedAt, wantNow)
		}
		if !got.UpdatedAt.Equal(wantNow) {
			t.Errorf("UpdatedAt = %v, want %v", got.UpdatedAt, wantNow)
		}
		stored := db.merchants[merchant.ID]
		if stored.ApprovedAt == nil || !stored.ApprovedAt.Equal(wantNow) || !stored.UpdatedAt.Equal(wantNow) {
			t.Errorf("stored = %+v, want timestamps %v", stored, wantNow)
		}
		if len(db.events) != 1 || !db.events[0].OccurredAt.Equal(wantNow) {
			t.Errorf("events = %+v, want one event at %v", db.events, wantNow)
		}
	})

	t.Run("suspend", func(t *testing.T) {
		t.Parallel()
		merchant := platformMerchantFixture(domain.MerchantActive, &approvedAt)
		db := platformMerchantNewDB(merchant)
		_, suspend, _ := platformMerchantHarness(db, fixedClock{t: nanoNow})

		got, err := suspend.Execute(t.Context(), application.SuspendMerchantInput{
			Principal:  caller,
			MerchantID: merchant.ID,
			Reason:     platformMerchantTestReason,
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !got.UpdatedAt.Equal(wantNow) {
			t.Errorf("UpdatedAt = %v, want %v", got.UpdatedAt, wantNow)
		}
		if got.ApprovedAt == nil || !got.ApprovedAt.Equal(approvedAt) {
			t.Errorf("ApprovedAt = %v, want %v", got.ApprovedAt, approvedAt)
		}
		if stored := db.merchants[merchant.ID]; !stored.UpdatedAt.Equal(wantNow) {
			t.Errorf("stored UpdatedAt = %v, want %v", stored.UpdatedAt, wantNow)
		}
		if len(db.events) != 1 || !db.events[0].OccurredAt.Equal(wantNow) {
			t.Errorf("events = %+v, want one event at %v", db.events, wantNow)
		}
	})

	t.Run("reactivate", func(t *testing.T) {
		t.Parallel()
		merchant := platformMerchantFixture(domain.MerchantSuspended, &approvedAt)
		db := platformMerchantNewDB(merchant)
		_, _, reactivate := platformMerchantHarness(db, fixedClock{t: nanoNow})

		got, err := reactivate.Execute(t.Context(), application.ReactivateMerchantInput{
			Principal:  caller,
			MerchantID: merchant.ID,
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !got.UpdatedAt.Equal(wantNow) {
			t.Errorf("UpdatedAt = %v, want %v", got.UpdatedAt, wantNow)
		}
		if got.ApprovedAt == nil || !got.ApprovedAt.Equal(approvedAt) {
			t.Errorf("ApprovedAt = %v, want %v", got.ApprovedAt, approvedAt)
		}
		if stored := db.merchants[merchant.ID]; !stored.UpdatedAt.Equal(wantNow) {
			t.Errorf("stored UpdatedAt = %v, want %v", stored.UpdatedAt, wantNow)
		}
		if len(db.events) != 1 || !db.events[0].OccurredAt.Equal(wantNow) {
			t.Errorf("events = %+v, want one event at %v", db.events, wantNow)
		}
	})
}
