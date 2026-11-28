package pgstore_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

var _ application.AuditLog = (*pgstore.AuditEventsRepo)(nil)

// notATx stands in for another driver's transaction.
type notATx struct{}

// Append never falls back to a write outside the caller's transaction.
func TestAuditEventsRepo_AppendRequiresTx(t *testing.T) {
	t.Parallel()

	event, err := domain.NewAuditEvent(uuid.New(), nil, "staff.granted", "platform_staff", uuid.NewString(),
		actor.Actor{Type: actor.TypeSystem, ID: "irisctl"}, nil, time.Now())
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
