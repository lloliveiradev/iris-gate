//go:build integration

package pgstore_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Platform merchant creation integration tests (card 08.12b). They reuse the
// pool and helpers of repositories_integration_test.go,
// platform_merchant_transition_tx_integration_test.go and
// session_integration_test.go.

const (
	platformCreateIntegMerchantsSQL   = `SELECT count(*) FROM merchants WHERE document = $1`
	platformCreateIntegInvitationsSQL = `SELECT count(*) FROM invitations WHERE email = $1`
	// The actor id is unique per test, so it finds the audit rows of a merchant
	// whose id a rolled back creation never returned.
	platformCreateIntegEventsSQL = `SELECT count(*) FROM audit_events WHERE actor_id = $1`
)

// platformCreateIntegMailer reads the invitation through the pool, outside the
// use case's transaction, so it finds the row only once that has committed. It
// then fails with sendErr, if set.
type platformCreateIntegMailer struct {
	pool      *pgxpool.Pool
	tokenHash string
	sendErr   error
	calls     int
	readErr   error
}

func (m *platformCreateIntegMailer) Send(ctx context.Context, _ application.Message) error {
	m.calls++
	_, m.readErr = pgstore.NewInvitationsRepo(m.pool).GetByTokenHash(ctx, m.tokenHash)
	return m.sendErr
}

type platformCreateIntegWorld struct {
	pool  *pgxpool.Pool
	audit *pgstore.AuditEventsRepo
	mail  *platformCreateIntegMailer
	token string
	clock integrationFixedClock
	in    application.CreatePlatformMerchantInput
}

func newPlatformCreateIntegWorld(ctx context.Context, t *testing.T) *platformCreateIntegWorld {
	t.Helper()
	pool := newRepositoryPool(ctx, t)
	token := platformCreateTxTokenPrefix + uuid.NewString()
	now := testNow()
	return &platformCreateIntegWorld{
		pool:  pool,
		audit: pgstore.NewAuditEventsRepo(pool),
		mail:  &platformCreateIntegMailer{pool: pool, tokenHash: application.HashInvitationToken(token)},
		token: token,
		clock: integrationFixedClock{now: now},
		in: application.CreatePlatformMerchantInput{
			Principal:  platformMerchantIntegPrincipal(t, now),
			LegalName:  fixtureLegalName,
			Document:   uniqueDocument(),
			OwnerEmail: uniqueEmail(),
		},
	}
}

func (w *platformCreateIntegWorld) create(ctx context.Context, t *testing.T, audit application.AuditLog) (domain.Merchant, error) {
	t.Helper()
	uc, err := application.NewCreatePlatformMerchantUseCase(platformCreateTxDeps(
		pgstore.NewPlatformMerchantCreateTransactor(w.pool), audit, w.mail, w.token, w.clock,
	))
	if err != nil {
		t.Fatalf("NewCreatePlatformMerchantUseCase: %v", err)
	}
	return uc.Execute(ctx, w.in)
}

func (w *platformCreateIntegWorld) requireRows(ctx context.Context, t *testing.T, merchants, invitations, events int) {
	t.Helper()
	for _, row := range []struct {
		what, query string
		arg         any
		want        int
	}{
		{"merchants", platformCreateIntegMerchantsSQL, w.in.Document, merchants},
		{"invitations", platformCreateIntegInvitationsSQL, w.in.OwnerEmail, invitations},
		{"audit events", platformCreateIntegEventsSQL, w.in.Principal.ID.String(), events},
	} {
		if got := countRows(ctx, t, w.pool, row.query, row.arg); got != row.want {
			t.Errorf("%s = %d, want %d", row.what, got, row.want)
		}
	}
}

func TestIntegration_PlatformMerchantCreate_PersistsMerchantInvitationAndAudit(t *testing.T) {
	ctx := testContext(t)
	w := newPlatformCreateIntegWorld(ctx, t)

	created, err := w.create(ctx, t, w.audit)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	stored := platformMerchantIntegLoad(ctx, t, w.pool, created.ID)
	requireEqual(t, "created merchant", stored, created)
	if stored.Status != domain.MerchantActive || stored.Onboarding != domain.MerchantSalesLed {
		t.Errorf("stored = %+v, want an active sales-led merchant", stored)
	}
	requireTimeEqual(t, "approved_at", stored.ApprovedAt, w.clock.now)

	inv, err := pgstore.NewInvitationsRepo(w.pool).GetByTokenHash(ctx, w.mail.tokenHash)
	if err != nil {
		t.Fatalf("GetByTokenHash: %v", err)
	}
	if inv.MerchantID != created.ID || inv.Role != domain.RoleOwner || inv.Email != w.in.OwnerEmail {
		t.Errorf("invitation = %+v, want the owner of %s", inv, created.ID)
	}
	requireTimeEqual(t, "expires_at", &inv.ExpiresAt, w.clock.now.Add(domain.InvitationTTL))

	event := platformMerchantIntegEvent(ctx, t, w.audit, created.ID, application.ActionMerchantCreated)
	wantActor, err := w.in.Principal.Actor()
	if err != nil {
		t.Fatalf("Actor: %v", err)
	}
	if event.EntityType != application.MerchantEntityType || event.EntityID != created.ID.String() ||
		event.Actor != wantActor || event.Data["owner_invitation_id"] != inv.ID.String() {
		t.Errorf("event = %+v", event)
	}
	w.requireRows(ctx, t, 1, 1, 1)
	if err := domain.VerifyAuditChain(loadAuditChain(ctx, t, w.pool)); err != nil {
		t.Errorf("VerifyAuditChain: %v", err)
	}
}

// platformCreateIntegHasher returns the shared Argon2id PHC fixture so
// domain.User.ChangePassword accepts the hash without running real Argon2id.
type platformCreateIntegHasher struct{}

func (platformCreateIntegHasher) Hash(string) (string, error) {
	return fixtureArgon2idHash, nil
}

func (platformCreateIntegHasher) Verify(_, hash string) (bool, error) {
	return hash == fixtureArgon2idHash, nil
}

// PLT1: the invited owner accepts and owns the active merchant.
func TestIntegration_PlatformMerchantCreate_InviteeAcceptsAsOwner(t *testing.T) {
	ctx := testContext(t)
	w := newPlatformCreateIntegWorld(ctx, t)
	created, err := w.create(ctx, t, w.audit)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	merchants, _ := pgstore.New(w.pool).Repos()
	accept, err := application.NewAcceptInvitationUseCase(application.AcceptInvitationDeps{
		Invitations: pgstore.NewInvitationsRepo(w.pool),
		Users:       pgstore.NewUsersRepo(w.pool),
		Merchants:   merchants,
		Transactor:  pgstore.NewInvitationTransactor(w.pool),
		Audit:       w.audit,
		Hasher:      platformCreateIntegHasher{},
		Issuer:      &countingIssuer{},
		Tokens:      application.RandomOpaqueTokens{},
		IDs:         application.UUIDGen{},
		Clock:       w.clock,
	})
	if err != nil {
		t.Fatalf("NewAcceptInvitationUseCase: %v", err)
	}

	if _, err := accept.Execute(ctx, application.AcceptInvitationInput{
		Token: w.token, Name: fixtureUserName, Password: fixtureSessionPassword, RequestID: uuid.NewString(),
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}

	owner, err := pgstore.NewUsersRepo(w.pool).GetByEmail(ctx, w.in.OwnerEmail)
	if err != nil {
		t.Fatalf("GetByEmail: %v", err)
	}
	membership, err := pgstore.NewMembershipsRepo(w.pool).Get(ctx, created.ID, owner.ID)
	if err != nil {
		t.Fatalf("Get membership: %v", err)
	}
	if membership.Role != domain.RoleOwner || membership.Status != domain.MembershipActive {
		t.Errorf("membership = %+v, want an active owner", membership)
	}
}

func TestIntegration_PlatformMerchantCreate_TakenDocumentWritesNothing(t *testing.T) {
	ctx := testContext(t)
	w := newPlatformCreateIntegWorld(ctx, t)
	w.in.Document = createMerchant(ctx, t, w.pool).Document

	_, err := w.create(ctx, t, w.audit)
	requireErrorIs(t, "create", err, domain.ErrDocumentExists)
	w.requireRows(ctx, t, 1, 0, 0)
	if w.mail.calls != 0 {
		t.Errorf("mails = %d, want 0", w.mail.calls)
	}
}

func TestIntegration_PlatformMerchantCreate_AuditFailureRollsBackEverything(t *testing.T) {
	ctx := testContext(t)
	w := newPlatformCreateIntegWorld(ctx, t)

	_, err := w.create(ctx, t, platformMerchantIntegFailingAudit{w.audit})
	requireErrorIs(t, "create", err, errRollbackOnPurpose)
	w.requireRows(ctx, t, 0, 0, 0)
	if w.mail.calls != 0 {
		t.Errorf("mails = %d, want 0", w.mail.calls)
	}
}

func TestIntegration_PlatformMerchantCreate_MailRunsAfterCommitAndMayFail(t *testing.T) {
	ctx := testContext(t)
	w := newPlatformCreateIntegWorld(ctx, t)
	w.mail.sendErr = errPlatformCreateTxExec

	if _, err := w.create(ctx, t, w.audit); err != nil {
		t.Fatalf("create: %v, want nil when only the mail fails", err)
	}
	if w.mail.calls != 1 || w.mail.readErr != nil {
		t.Errorf("mails = %d, read during send = %v; want 1 mail that sees the committed invitation",
			w.mail.calls, w.mail.readErr)
	}
	w.requireRows(ctx, t, 1, 1, 1)
}
