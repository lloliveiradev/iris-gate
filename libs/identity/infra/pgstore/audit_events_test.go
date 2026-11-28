package pgstore_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

var _ application.AuditLog = (*pgstore.AuditEventsRepo)(nil)

// unitSystemActorID is the actor id of the platform events in these tests.
const unitSystemActorID = "irisctl"

// notATx stands in for another driver's transaction.
type notATx struct{}

// Append never falls back to a write outside the caller's transaction.
func TestAuditEventsRepo_AppendRequiresTx(t *testing.T) {
	t.Parallel()

	event, err := domain.NewAuditEvent(uuid.New(), nil, "staff.granted", "platform_staff", uuid.NewString(),
		actor.Actor{Type: actor.TypeSystem, ID: unitSystemActorID}, nil, time.Now())
	if err != nil {
		t.Fatalf("NewAuditEvent err = %v", err)
	}
	repo := pgstore.NewAuditEventsRepo(nil)
	for _, tx := range []application.Tx{nil, notATx{}, &pgxpool.Pool{}} {
		if _, err := repo.Append(t.Context(), tx, event); !errors.Is(err, application.ErrAuditTxRequired) {
			t.Errorf("Append(%T) err = %v, want ErrAuditTxRequired", tx, err)
		}
	}
}

// Append validates the event before it touches the transaction, so a
// malformed event never reaches the chain lock or the table. The nil tx
// would answer ErrAuditTxRequired if validation ran later.
func TestAuditEventsRepo_AppendRejectsMalformedEvent(t *testing.T) {
	t.Parallel()

	nilMerchant := uuid.Nil
	valid := domain.AuditEvent{
		ID:         uuid.New(),
		Action:     "staff.granted",
		EntityType: "platform_staff",
		EntityID:   uuid.NewString(),
		Actor:      actor.Actor{Type: actor.TypeSystem, ID: unitSystemActorID},
		OccurredAt: time.Now(),
	}
	tests := []struct {
		name   string
		mutate func(*domain.AuditEvent)
	}{
		{"nil id", func(e *domain.AuditEvent) { e.ID = uuid.Nil }},
		{"nil merchant id", func(e *domain.AuditEvent) { e.MerchantID = &nilMerchant }},
		{"no action", func(e *domain.AuditEvent) { e.Action = "" }},
		{"no entity type", func(e *domain.AuditEvent) { e.EntityType = "" }},
		{"no entity id", func(e *domain.AuditEvent) { e.EntityID = "" }},
		{"invalid actor", func(e *domain.AuditEvent) { e.Actor = actor.Actor{} }},
	}
	repo := pgstore.NewAuditEventsRepo(nil)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			event := valid
			tt.mutate(&event)
			if _, err := repo.Append(t.Context(), nil, event); !errors.Is(err, domain.ErrValidation) {
				t.Errorf("Append err = %v, want ErrValidation", err)
			}
		})
	}
}

type recordingDB struct {
	sql  string
	args []any
	err  error
}

func (db *recordingDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, db.err
}

func (db *recordingDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	db.sql = sql
	db.args = args
	return nil, db.err
}

func (db *recordingDB) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

func TestAuditEventsRepo_ListByMerchantQueryShape(t *testing.T) {
	t.Parallel()

	sentinelErr := errors.New("stop after recording")
	merchantID := uuid.New()
	cursorID := uuid.New()
	cursorAt := time.Date(2026, 11, 28, 15, 0, 0, 123456000, time.FixedZone("BRT", -3*3600))

	t.Run("without cursor", func(t *testing.T) {
		t.Parallel()
		db := &recordingDB{err: sentinelErr}
		repo := pgstore.NewAuditEventsRepo(db)
		_, err := repo.ListByMerchant(t.Context(), merchantID, application.AuditListFilter{
			Action:   "api_key.created",
			Limit:    10,
			PeekNext: true,
		})
		if !errors.Is(err, sentinelErr) {
			t.Fatalf("err = %v, want sentinel", err)
		}
		if strings.Contains(db.sql, "(occurred_at, id) <") {
			t.Errorf("unexpected cursor predicate in SQL: %s", db.sql)
		}
		if len(db.args) != 3 || db.args[0] != merchantID || db.args[1] != "api_key.created" || db.args[2] != 11 {
			t.Fatalf("args = %#v, want [merchantID, action, 11]", db.args)
		}
	})

	t.Run("with cursor", func(t *testing.T) {
		t.Parallel()
		db := &recordingDB{err: sentinelErr}
		repo := pgstore.NewAuditEventsRepo(db)
		_, err := repo.ListByMerchant(t.Context(), merchantID, application.AuditListFilter{
			Action:   "api_key.created",
			After:    &application.AuditCursor{OccurredAt: cursorAt, ID: cursorID},
			Limit:    application.MaxAuditListLimit,
			PeekNext: true,
		})
		if !errors.Is(err, sentinelErr) {
			t.Fatalf("err = %v, want sentinel", err)
		}
		if !strings.Contains(db.sql, "(occurred_at, id) < ($3, $4)") {
			t.Errorf("missing cursor predicate in SQL: %s", db.sql)
		}
		if len(db.args) != 5 || db.args[0] != merchantID || db.args[1] != "api_key.created" ||
			!db.args[2].(time.Time).Equal(cursorAt.UTC()) || db.args[2].(time.Time).Location() != time.UTC ||
			db.args[3] != cursorID || db.args[4] != application.MaxAuditListLimit+1 {
			t.Fatalf("args = %#v", db.args)
		}
	})
}
