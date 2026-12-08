//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Invitation transaction integration tests (card 08.9b). They share the helpers
// and the database setup of repositories_integration_test.go.

func TestIntegration_InvitationTx_RollsBackInvitationAndAudit(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)
	now := testNow()
	inv, err := domain.NewInvitation(uuid.New(), merchant.ID, uniqueEmail(), domain.RoleAdmin,
		uniqueTokenHash(), fixtureActor, now.Add(invitationTTL), now)
	if err != nil {
		t.Fatalf("NewInvitation: %v", err)
	}
	by := actor.Actor{Type: actor.TypeUser, ID: uuid.NewString(), RequestID: "req-" + uuid.NewString()}
	event, err := domain.NewAuditEvent(uuid.New(), &merchant.ID, application.ActionMemberInvited,
		application.InvitationEntityType, inv.ID.String(), by, map[string]any{"role": string(inv.Role)}, now)
	if err != nil {
		t.Fatalf("NewAuditEvent: %v", err)
	}

	err = pgstore.NewInvitationTransactor(pool).InInvitationTx(ctx, func(ctx context.Context, tx application.InvitationTx) error {
		if err := tx.Writer.Create(ctx, inv); err != nil {
			return err
		}
		if _, err := pgstore.NewAuditEventsRepo(pool).Append(ctx, tx.Raw, event); err != nil {
			return err
		}
		return errRollbackOnPurpose
	})
	if !errors.Is(err, errRollbackOnPurpose) {
		t.Fatalf("err = %v, want rollback", err)
	}
	_, err = pgstore.NewInvitationsRepo(pool).GetByID(ctx, merchant.ID, inv.ID)
	if !errors.Is(err, domain.ErrInvitationNotFound) {
		t.Fatalf("invitation after rollback: %v", err)
	}
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM audit_events WHERE id = $1`, event.ID); n != 0 {
		t.Fatalf("audit rows after rollback = %d", n)
	}
}

func TestIntegration_InvitationTx_EmailLookupIgnoresCase(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	merchant := createMerchant(ctx, t, pool)
	user := createUser(ctx, t, pool)
	now := testNow()
	inv, err := domain.NewInvitation(uuid.New(), merchant.ID, user.Email, domain.RoleDeveloper,
		uniqueTokenHash(), fixtureActor, now.Add(invitationTTL), now)
	if err != nil {
		t.Fatalf("NewInvitation: %v", err)
	}
	if err := pgstore.NewInvitationsRepo(pool).Create(ctx, inv); err != nil {
		t.Fatalf("create invitation: %v", err)
	}
	upper := strings.ToUpper(user.Email)

	var got domain.User
	var pending bool
	err = pgstore.NewInvitationTransactor(pool).InInvitationTx(ctx, func(ctx context.Context, tx application.InvitationTx) error {
		loaded, err := tx.Users.GetByEmail(ctx, upper)
		if err != nil {
			return err
		}
		got = loaded
		pending, err = tx.Pending.HasPendingInvitation(ctx, merchant.ID, upper, now)
		return err
	})
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if got.ID != user.ID {
		t.Fatalf("user = %s, want %s", got.ID, user.ID)
	}
	if !pending {
		t.Fatal("pending invitation was not found for the other case")
	}
	err = pgstore.NewInvitationTransactor(pool).InInvitationTx(ctx, func(ctx context.Context, tx application.InvitationTx) error {
		pending, err = tx.Pending.HasPendingInvitation(ctx, merchant.ID, uniqueEmail(), now)
		return err
	})
	if err != nil || pending {
		t.Fatalf("other address pending = %v, err = %v", pending, err)
	}
}

func TestIntegration_InvitationTx_RevokeOtherMerchantWritesNothing(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	owner := createMerchant(ctx, t, pool)
	other := createMerchant(ctx, t, pool)
	now := testNow()
	repo := pgstore.NewInvitationsRepo(pool)
	inv := createInvitation(ctx, t, repo, owner.ID, now)

	err := pgstore.NewInvitationTransactor(pool).InInvitationTx(ctx, func(ctx context.Context, tx application.InvitationTx) error {
		_, err := tx.Revoker.RevokeByMerchant(ctx, other.ID, inv.ID, now)
		if !errors.Is(err, domain.ErrInvitationNotFound) {
			return err
		}
		if strings.Contains(err.Error(), inv.Email) {
			return errors.New("not-found error contains an address")
		}
		raw, ok := tx.Raw.(pgx.Tx)
		if !ok {
			return errors.New("transaction raw value")
		}
		var revokedAt *string
		if err := raw.QueryRow(ctx, `SELECT revoked_at::text FROM invitations WHERE id = $1`, inv.ID).Scan(&revokedAt); err != nil {
			return err
		}
		if revokedAt != nil {
			return errors.New("revoke wrote revoked_at")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("revoke other merchant: %v", err)
	}
	stored := storedInvitation(ctx, t, repo, owner.ID, inv.ID)
	if stored.RevokedAt != nil || stored.AcceptedAt != nil {
		t.Fatalf("stored invitation changed: %+v", stored)
	}
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM audit_events WHERE entity_id = $1`, inv.ID.String()); n != 0 {
		t.Fatalf("audit rows = %d, want 0", n)
	}
}

func countRows(ctx context.Context, t *testing.T, pool *pgxpool.Pool, query string, arg any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, query, arg).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}
