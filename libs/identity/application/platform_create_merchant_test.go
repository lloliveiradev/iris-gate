package application_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Fake values of the platform merchant creation tests. None is real.
const (
	platformCreateRawLegalName   = "  Fixture Sales Led LTDA  "
	platformCreateLegalName      = "Fixture Sales Led LTDA"
	platformCreateDocument       = "11222333000144"
	platformCreateRawOwnerEmail  = " New.Owner@EXAMPLE.com "
	platformCreateOwnerEmail     = "New.Owner@example.com"
	platformCreateMaskedOwner    = "N***@example.com"
	platformCreateMalformedEmail = "not-an-address"

	platformCreateStepBegin      = "begin"
	platformCreateStepMerchant   = "merchant"
	platformCreateStepInvitation = "invitation"
	platformCreateStepAudit      = "audit"
	platformCreateStepCommit     = "commit"
	platformCreateStepRollback   = "rollback"
	platformCreateStepMail       = "mail"
)

var errPlatformCreateBroken = errors.New("platform create simulated failure")

// platformCreateDB is an in-memory transaction: the rows written through a
// platformCreateTx become visible only when it commits. steps records the
// order of the writes, the commit and the mail.
type platformCreateDB struct {
	merchants   []domain.Merchant
	invitations []domain.Invitation
	events      []domain.AuditEvent
	steps       []string

	failMerchant   error
	failInvitation error
	failAudit      error
	failCommit     error
}

type platformCreateTx struct {
	db          *platformCreateDB
	merchants   []domain.Merchant
	invitations []domain.Invitation
	events      []domain.AuditEvent
}

func (db *platformCreateDB) InPlatformMerchantCreateTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.PlatformMerchantCreateTx) error,
) error {
	db.steps = append(db.steps, platformCreateStepBegin)
	open := &platformCreateTx{db: db}
	err := fn(ctx, application.PlatformMerchantCreateTx{
		Merchants:   platformCreateMerchants{tx: open},
		Invitations: platformCreateInvitations{tx: open},
		Raw:         open,
	})
	if err == nil {
		err = db.failCommit
	}
	if err != nil {
		db.steps = append(db.steps, platformCreateStepRollback)
		return err
	}
	db.merchants = append(db.merchants, open.merchants...)
	db.invitations = append(db.invitations, open.invitations...)
	db.events = append(db.events, open.events...)
	db.steps = append(db.steps, platformCreateStepCommit)
	return nil
}

type platformCreateMerchants struct{ tx *platformCreateTx }

func (s platformCreateMerchants) Create(_ context.Context, m domain.Merchant) error {
	s.tx.db.steps = append(s.tx.db.steps, platformCreateStepMerchant)
	if s.tx.db.failMerchant != nil {
		return s.tx.db.failMerchant
	}
	s.tx.merchants = append(s.tx.merchants, m)
	return nil
}

type platformCreateInvitations struct{ tx *platformCreateTx }

func (s platformCreateInvitations) Create(_ context.Context, inv domain.Invitation) error {
	s.tx.db.steps = append(s.tx.db.steps, platformCreateStepInvitation)
	if s.tx.db.failInvitation != nil {
		return s.tx.db.failInvitation
	}
	s.tx.invitations = append(s.tx.invitations, inv)
	return nil
}

func (db *platformCreateDB) Append(_ context.Context, tx application.Tx, event domain.AuditEvent) (domain.AuditEvent, error) {
	open, ok := tx.(*platformCreateTx)
	if !ok {
		return domain.AuditEvent{}, application.ErrAuditTxRequired
	}
	db.steps = append(db.steps, platformCreateStepAudit)
	if db.failAudit != nil {
		return domain.AuditEvent{}, db.failAudit
	}
	if _, err := domain.SanitizeAuditData(event.Data); err != nil {
		return domain.AuditEvent{}, err
	}
	open.events = append(open.events, event)
	return event, nil
}

func (db *platformCreateDB) ListByMerchant(context.Context, uuid.UUID, application.AuditListFilter) ([]domain.AuditEvent, error) {
	return nil, errors.New("unexpected ListByMerchant call")
}

// platformCreateMailer records when the mail is sent relative to the commit.
type platformCreateMailer struct {
	db    *platformCreateDB
	inner application.Mailer
}

func (m platformCreateMailer) Send(ctx context.Context, msg application.Message) error {
	m.db.steps = append(m.db.steps, platformCreateStepMail)
	return m.inner.Send(ctx, msg)
}

type platformCreateHarness struct {
	db   *platformCreateDB
	mail *application.FakeMailer
	logs *bytes.Buffer
	deps application.CreatePlatformMerchantDeps
}

func newPlatformCreateHarness() platformCreateHarness {
	db := &platformCreateDB{}
	mail := application.NewFakeMailer()
	logs := &bytes.Buffer{}
	return platformCreateHarness{
		db: db, mail: mail, logs: logs,
		deps: application.CreatePlatformMerchantDeps{
			Transactor:    db,
			Audit:         db,
			Mail:          platformCreateMailer{db: db, inner: leakingMailer{inner: mail}},
			Tokens:        staticTokens{token: fixtureInviteTokenWithSlash},
			IDs:           &seqIDs{},
			Clock:         fixedClock{t: platformMerchantTestNow},
			Render:        mailer.InvitationMessage,
			AcceptURLBase: fixtureAcceptURLBase,
			Logger:        slog.New(slog.NewTextHandler(logs, nil)),
		},
	}
}

func (h platformCreateHarness) execute(t *testing.T, in application.CreatePlatformMerchantInput) (domain.Merchant, error) {
	t.Helper()
	uc, err := application.NewCreatePlatformMerchantUseCase(h.deps)
	if err != nil {
		t.Fatalf("NewCreatePlatformMerchantUseCase: %v", err)
	}
	return uc.Execute(t.Context(), in)
}

func (h platformCreateHarness) requireNothingStoredOrSent(t *testing.T) {
	t.Helper()
	if len(h.db.merchants)+len(h.db.invitations)+len(h.db.events) != 0 {
		t.Errorf("stored merchants=%d invitations=%d events=%d, want none",
			len(h.db.merchants), len(h.db.invitations), len(h.db.events))
	}
	if slices.Contains(h.db.steps, platformCreateStepMail) {
		t.Errorf("mail attempted: steps = %v", h.db.steps)
	}
}

func platformCreateInput(principal domain.Principal) application.CreatePlatformMerchantInput {
	return application.CreatePlatformMerchantInput{
		Principal:  principal,
		LegalName:  platformCreateRawLegalName,
		Document:   platformCreateDocument,
		OwnerEmail: platformCreateRawOwnerEmail,
	}
}

func TestCreatePlatformMerchant_StoresActiveSalesLedMerchant(t *testing.T) {
	t.Parallel()
	h := newPlatformCreateHarness()

	got, err := h.execute(t, platformCreateInput(platformMerchantAdminPrincipal(t)))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	approvedAt := platformMerchantTestNow
	want := domain.Merchant{
		ID:           got.ID,
		LegalName:    platformCreateLegalName,
		Document:     platformCreateDocument,
		ContactEmail: platformCreateOwnerEmail,
		Status:       domain.MerchantActive,
		Onboarding:   domain.MerchantSalesLed,
		ApprovedAt:   &approvedAt,
		CreatedAt:    platformMerchantTestNow,
		UpdatedAt:    platformMerchantTestNow,
	}
	if got.ID == uuid.Nil || !reflect.DeepEqual(got, want) {
		t.Errorf("merchant =\n  %+v\nwant\n  %+v", got, want)
	}
	if len(h.db.merchants) != 1 || !reflect.DeepEqual(h.db.merchants[0], want) {
		t.Errorf("stored merchants = %+v, want only %+v", h.db.merchants, want)
	}
}

func TestCreatePlatformMerchant_StoresOwnerInvitationWithHashedToken(t *testing.T) {
	t.Parallel()
	h := newPlatformCreateHarness()
	caller := platformMerchantAdminPrincipal(t)

	merchant, err := h.execute(t, platformCreateInput(caller))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if len(h.db.invitations) != 1 {
		t.Fatalf("invitations = %d, want 1", len(h.db.invitations))
	}
	inv := h.db.invitations[0]
	want := domain.Invitation{
		ID:             inv.ID,
		MerchantID:     merchant.ID,
		Email:          platformCreateOwnerEmail,
		Role:           domain.RoleOwner,
		TokenHash:      application.HashInvitationToken(fixtureInviteTokenWithSlash),
		InvitedByActor: string(actor.TypePlatformUser) + ":" + caller.ID.String(),
		ExpiresAt:      platformMerchantTestNow.Add(domain.InvitationTTL),
		CreatedAt:      platformMerchantTestNow,
	}
	if inv.ID == uuid.Nil || inv.ID == merchant.ID || !reflect.DeepEqual(inv, want) {
		t.Errorf("invitation =\n  %+v\nwant\n  %+v", inv, want)
	}
}

func TestCreatePlatformMerchant_AppendsMerchantCreatedAudit(t *testing.T) {
	t.Parallel()
	h := newPlatformCreateHarness()
	caller := platformMerchantAdminPrincipal(t)
	wantActor, err := caller.Actor()
	if err != nil {
		t.Fatalf("Actor: %v", err)
	}

	merchant, err := h.execute(t, platformCreateInput(caller))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if len(h.db.events) != 1 {
		t.Fatalf("events = %d, want 1", len(h.db.events))
	}
	event := h.db.events[0]
	want := domain.AuditEvent{
		ID:         event.ID,
		MerchantID: &merchant.ID,
		Action:     "merchant.created",
		EntityType: application.MerchantEntityType,
		EntityID:   merchant.ID.String(),
		Actor:      wantActor,
		Data: map[string]any{
			"status":              string(domain.MerchantActive),
			"onboarding":          string(domain.MerchantSalesLed),
			"owner_invitation_id": h.db.invitations[0].ID.String(),
		},
		OccurredAt: platformMerchantTestNow,
	}
	if !reflect.DeepEqual(event, want) {
		t.Errorf("event =\n  %+v\nwant\n  %+v", event, want)
	}
}

func TestCreatePlatformMerchant_SendsOwnerInvitationOnlyAfterCommit(t *testing.T) {
	t.Parallel()
	h := newPlatformCreateHarness()

	if _, err := h.execute(t, platformCreateInput(platformMerchantAdminPrincipal(t))); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	wantSteps := []string{
		platformCreateStepBegin, platformCreateStepMerchant, platformCreateStepInvitation,
		platformCreateStepAudit, platformCreateStepCommit, platformCreateStepMail,
	}
	if !slices.Equal(h.db.steps, wantSteps) {
		t.Errorf("steps = %v, want %v", h.db.steps, wantSteps)
	}
	acceptURL := fixtureAcceptURLBase + "/fixture-invite-token-a%2Fb"
	want, err := mailer.InvitationMessage(platformCreateOwnerEmail, fixtureInviteTokenWithSlash,
		domain.RoleOwner, platformMerchantTestNow.Add(domain.InvitationTTL), acceptURL)
	if err != nil {
		t.Fatalf("InvitationMessage: %v", err)
	}
	if got := h.mail.Messages(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("messages = %+v, want only %+v", got, want)
	}
	if h.logs.Len() != 0 {
		t.Errorf("logs = %q, want none", h.logs)
	}
}

// Postgres keeps microseconds, so the returned merchant must not carry more.
func TestCreatePlatformMerchant_TruncatesTimesToStoredPrecision(t *testing.T) {
	t.Parallel()
	h := newPlatformCreateHarness()
	h.deps.Clock = fixedClock{t: platformMerchantTestNow.Add(1500 * time.Nanosecond)}
	want := platformMerchantTestNow.Add(time.Microsecond)

	got, err := h.execute(t, platformCreateInput(platformMerchantAdminPrincipal(t)))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !got.CreatedAt.Equal(want) || !got.UpdatedAt.Equal(want) || got.ApprovedAt == nil || !got.ApprovedAt.Equal(want) {
		t.Errorf("times = %v %v %v, want %v", got.CreatedAt, got.UpdatedAt, got.ApprovedAt, want)
	}
}

func TestCreatePlatformMerchant_RefusesCallerWithoutMerchantsManage(t *testing.T) {
	t.Parallel()
	callers := map[string]domain.Principal{
		"platform support": platformMerchantSupportPrincipal(t),
		"merchant owner":   platformMerchantUserPrincipal(t, uuid.New()),
		"zero principal":   {},
	}
	for name, caller := range callers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newPlatformCreateHarness()
			_, err := h.execute(t, platformCreateInput(caller))
			if !errors.Is(err, application.ErrInsufficientRole) {
				t.Errorf("err = %v, want ErrInsufficientRole", err)
			}
			if len(h.db.steps) != 0 {
				t.Errorf("steps = %v, want no transaction and no mail", h.db.steps)
			}
		})
	}
}

func TestCreatePlatformMerchant_RejectsInvalidInputBeforeTransaction(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*application.CreatePlatformMerchantInput){
		"empty legal name":     func(in *application.CreatePlatformMerchantInput) { in.LegalName = "   " },
		"control in name":      func(in *application.CreatePlatformMerchantInput) { in.LegalName = "Fixture\nLTDA" },
		"short document":       func(in *application.CreatePlatformMerchantInput) { in.Document = platformCreateDocument[1:] },
		"formatted document":   func(in *application.CreatePlatformMerchantInput) { in.Document = "11.222.333/0001-44" },
		"empty owner email":    func(in *application.CreatePlatformMerchantInput) { in.OwnerEmail = "" },
		"malformed email":      func(in *application.CreatePlatformMerchantInput) { in.OwnerEmail = platformCreateMalformedEmail },
		"display name address": func(in *application.CreatePlatformMerchantInput) { in.OwnerEmail = "Owner <owner@example.com>" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newPlatformCreateHarness()
			in := platformCreateInput(platformMerchantAdminPrincipal(t))
			change(&in)
			_, err := h.execute(t, in)
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
			if in.OwnerEmail != "" && strings.Contains(err.Error(), in.OwnerEmail) {
				t.Errorf("err %q quotes the address", err)
			}
			if len(h.db.steps) != 0 {
				t.Errorf("steps = %v, want no transaction and no mail", h.db.steps)
			}
		})
	}
}

// platformCreateFailingTokens is a token source that has run out of entropy.
type platformCreateFailingTokens struct{}

func (platformCreateFailingTokens) NewOpaqueToken() (string, error) {
	return "", errPlatformCreateBroken
}

func TestCreatePlatformMerchant_RefusesUnusableTokenBeforeTransaction(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		tokens application.OpaqueTokenGen
		want   error
	}{
		"source fails":  {tokens: platformCreateFailingTokens{}, want: errPlatformCreateBroken},
		"empty token":   {tokens: staticTokens{}, want: domain.ErrValidation},
		"control in it": {tokens: staticTokens{token: fixtureInviteTokenPrefix + "\n"}, want: domain.ErrValidation},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newPlatformCreateHarness()
			h.deps.Tokens = tc.tokens
			_, err := h.execute(t, platformCreateInput(platformMerchantAdminPrincipal(t)))
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if len(h.db.steps) != 0 {
				t.Errorf("steps = %v, want no transaction and no mail", h.db.steps)
			}
		})
	}
}

func TestCreatePlatformMerchant_FailureInTransactionStoresAndSendsNothing(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		breakDB func(*platformCreateDB)
		want    error
	}{
		"document taken":    {func(db *platformCreateDB) { db.failMerchant = domain.ErrDocumentExists }, domain.ErrDocumentExists},
		"merchant insert":   {func(db *platformCreateDB) { db.failMerchant = errPlatformCreateBroken }, errPlatformCreateBroken},
		"invitation insert": {func(db *platformCreateDB) { db.failInvitation = errPlatformCreateBroken }, errPlatformCreateBroken},
		"audit append":      {func(db *platformCreateDB) { db.failAudit = errPlatformCreateBroken }, errPlatformCreateBroken},
		"commit":            {func(db *platformCreateDB) { db.failCommit = errPlatformCreateBroken }, errPlatformCreateBroken},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newPlatformCreateHarness()
			tc.breakDB(h.db)
			got, err := h.execute(t, platformCreateInput(platformMerchantAdminPrincipal(t)))
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if got != (domain.Merchant{}) {
				t.Errorf("merchant = %+v, want zero", got)
			}
			h.requireNothingStoredOrSent(t)
		})
	}
}

func TestCreatePlatformMerchant_MailFailureKeepsMerchantAndMasksLog(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		breakMail func(*platformCreateHarness)
		stage     string
	}{
		"send": {func(h *platformCreateHarness) { h.mail.FailWith(errPlatformCreateBroken) }, "send"},
		"render": {func(h *platformCreateHarness) {
			h.deps.Render = func(to, token string, _ domain.Role, _ time.Time, _ string) (application.Message, error) {
				return application.Message{}, errors.New("render failed for " + to + " with " + token)
			}
		}, "render"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newPlatformCreateHarness()
			tc.breakMail(&h)

			got, err := h.execute(t, platformCreateInput(platformMerchantAdminPrincipal(t)))
			if err != nil {
				t.Fatalf("Execute: %v, want nil after commit", err)
			}
			if got.Status != domain.MerchantActive || len(h.db.merchants) != 1 || len(h.db.invitations) != 1 || len(h.db.events) != 1 {
				t.Errorf("merchant = %+v, stored %d/%d/%d; want one committed row each",
					got, len(h.db.merchants), len(h.db.invitations), len(h.db.events))
			}
			line := h.logs.String()
			for _, want := range []string{"stage=" + tc.stage, platformCreateMaskedOwner, got.ID.String(), h.db.invitations[0].ID.String()} {
				if !strings.Contains(line, want) {
					t.Errorf("log %q lacks %q", line, want)
				}
			}
			for _, leak := range []string{
				platformCreateOwnerEmail, fixtureInviteTokenWithSlash,
				h.db.invitations[0].TokenHash, platformCreateDocument,
			} {
				if strings.Contains(line, leak) {
					t.Errorf("log leaks %q", leak)
				}
			}
		})
	}
}

func TestNewCreatePlatformMerchantUseCase_RefusesMissingDependency(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*application.CreatePlatformMerchantDeps){
		"transactor":        func(d *application.CreatePlatformMerchantDeps) { d.Transactor = nil },
		"audit":             func(d *application.CreatePlatformMerchantDeps) { d.Audit = nil },
		"mailer":            func(d *application.CreatePlatformMerchantDeps) { d.Mail = nil },
		"tokens":            func(d *application.CreatePlatformMerchantDeps) { d.Tokens = nil },
		"ids":               func(d *application.CreatePlatformMerchantDeps) { d.IDs = nil },
		"clock":             func(d *application.CreatePlatformMerchantDeps) { d.Clock = nil },
		"render":            func(d *application.CreatePlatformMerchantDeps) { d.Render = nil },
		"logger":            func(d *application.CreatePlatformMerchantDeps) { d.Logger = nil },
		"empty accept base": func(d *application.CreatePlatformMerchantDeps) { d.AcceptURLBase = "" },
		"accept base query": func(d *application.CreatePlatformMerchantDeps) { d.AcceptURLBase = fixtureAcceptURLBase + "?a=b" },
	}
	for name, remove := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			deps := newPlatformCreateHarness().deps
			remove(&deps)
			if _, err := application.NewCreatePlatformMerchantUseCase(deps); !errors.Is(err, domain.ErrValidation) {
				t.Errorf("err = %v, want ErrValidation", err)
			}
		})
	}
}
