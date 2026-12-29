package pgstore_test

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Fake values of the platform merchant creation tests. None is a real
// credential.
const (
	platformCreateTxTokenPrefix   = "fixture-owner-invite-token-"
	platformCreateTxAcceptURLBase = "https://app.example.test/invitations"
	platformCreateTxMailSubject   = "Fixture owner invitation"
	platformCreateTxMailBody      = "fixture body"

	platformCreateTxUniqueViolation    = "23505"
	platformCreateTxDocumentConstraint = "merchants_document_key"
)

var errPlatformCreateTxExec = errors.New("platform create exec failed")

type platformCreateTxTokens struct{ token string }

func (g platformCreateTxTokens) NewOpaqueToken() (string, error) { return g.token, nil }

func platformCreateTxMessage(to, _ string, _ domain.Role, _ time.Time, _ string) (application.Message, error) {
	return application.Message{To: to, Subject: platformCreateTxMailSubject, Text: platformCreateTxMailBody}, nil
}

// platformCreateTxDeps completes the use case around a transactor, an audit
// log and a mailer.
func platformCreateTxDeps(
	tx application.PlatformMerchantCreateTransactor,
	audit application.AuditLog,
	mail application.Mailer,
	token string,
	clock application.Clock,
) application.CreatePlatformMerchantDeps {
	return application.CreatePlatformMerchantDeps{
		Transactor:    tx,
		Audit:         audit,
		Mail:          mail,
		Tokens:        platformCreateTxTokens{token: token},
		IDs:           application.UUIDGen{},
		Clock:         clock,
		Render:        platformCreateTxMessage,
		AcceptURLBase: platformCreateTxAcceptURLBase,
		Logger:        slog.New(slog.DiscardHandler),
	}
}

func platformCreateTxExecute(
	t *testing.T,
	pgTx *platformMerchantStubPgTx,
	audit *platformMerchantAuditStub,
	mail *application.FakeMailer,
) (*platformMerchantBeginnerStub, error) {
	t.Helper()
	beginner := &platformMerchantBeginnerStub{tx: pgTx}
	uc, err := application.NewCreatePlatformMerchantUseCase(platformCreateTxDeps(
		pgstore.NewPlatformMerchantCreateTransactor(beginner), audit, mail,
		platformCreateTxTokenPrefix+"unit", unitClock{now: platformMerchantTxNow},
	))
	if err != nil {
		t.Fatalf("NewCreatePlatformMerchantUseCase: %v", err)
	}
	_, err = uc.Execute(t.Context(), application.CreatePlatformMerchantInput{
		Principal:  platformMerchantTxPrincipal(t),
		LegalName:  platformMerchantTxTestLegalName,
		Document:   platformMerchantTxTestDocument,
		OwnerEmail: platformMerchantTxTestEmail,
	})
	return beginner, err
}

func TestPlatformMerchantCreateTransactor_ReadCommittedAndStatementOrder(t *testing.T) {
	t.Parallel()
	pgTx := &platformMerchantStubPgTx{}
	audit := &platformMerchantAuditStub{}
	mail := application.NewFakeMailer()

	beginner, err := platformCreateTxExecute(t, pgTx, audit, mail)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if beginner.gotOpts.IsoLevel != pgx.ReadCommitted {
		t.Errorf("IsoLevel = %q, want %q", beginner.gotOpts.IsoLevel, pgx.ReadCommitted)
	}
	if len(pgTx.calls) != 2 ||
		!strings.HasPrefix(pgTx.calls[0].sql, "INSERT INTO merchants ") ||
		!strings.HasPrefix(pgTx.calls[1].sql, "INSERT INTO invitations ") {
		t.Fatalf("calls = %+v, want the merchant insert, then the invitation insert", pgTx.calls)
	}
	if pgTx.committed != 1 || pgTx.rolledBack != 0 || audit.calls != 1 || len(mail.Messages()) != 1 {
		t.Errorf("committed=%d rolledBack=%d audit=%d mails=%d, want 1/0/1/1",
			pgTx.committed, pgTx.rolledBack, audit.calls, len(mail.Messages()))
	}
}

func TestPlatformMerchantCreateTransactor_RollsBackOnError(t *testing.T) {
	t.Parallel()
	taken := &pgconn.PgError{Code: platformCreateTxUniqueViolation, ConstraintName: platformCreateTxDocumentConstraint}
	for name, tc := range map[string]struct {
		execErr  error
		auditErr error
		want     error
	}{
		"document taken":     {execErr: taken, want: domain.ErrDocumentExists},
		"insert fails":       {execErr: errPlatformCreateTxExec, want: errPlatformCreateTxExec},
		"audit append fails": {auditErr: errPlatformMerchantTxAudit, want: errPlatformMerchantTxAudit},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pgTx := &platformMerchantStubPgTx{execErr: tc.execErr}
			mail := application.NewFakeMailer()

			_, err := platformCreateTxExecute(t, pgTx, &platformMerchantAuditStub{err: tc.auditErr}, mail)
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if pgTx.committed != 0 || pgTx.rolledBack != 1 || len(mail.Messages()) != 0 {
				t.Errorf("committed=%d rolledBack=%d mails=%d, want 0/1/0",
					pgTx.committed, pgTx.rolledBack, len(mail.Messages()))
			}
		})
	}
}
