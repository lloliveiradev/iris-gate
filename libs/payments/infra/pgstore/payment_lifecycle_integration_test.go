//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	identitypg "github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/payments/application"
	"github.com/iris-gate/iris-gate/libs/payments/domain"
	"github.com/iris-gate/iris-gate/libs/payments/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/payments/testfixtures"
)

// Integration tests for migration 0012 (phase 11, task 11.3; plan tests MIG1,
// MIG2 and MIG4). MIG3 needs the database roles and lives in
// apps/api/cmd/migrate/roles_integration_test.go.

const (
	// migrationSchemaPrefix names the throwaway schema of each migration test.
	migrationSchemaPrefix = "payments_migrations_"
	migrationTimeout      = 30 * time.Second

	foreignKeyViolationCode = "23503"
	uniqueViolationCode     = "23505"
	checkViolationCode      = "23514"

	oneOpenAttemptIndex = "payment_attempts_one_open_per_intent_idx"
)

// Attempt statuses, as the payment_attempts check lists them.
const (
	attemptPending   = "pending"
	attemptUnknown   = "unknown"
	attemptSucceeded = "succeeded"
	attemptFailed    = "failed"
)

const (
	insertAttemptSQL = `INSERT INTO payment_attempts (id, merchant_id, payment_intent_id, kind, status) VALUES ($1,$2,$3,'authorize',$4)`
	settleAttemptSQL = `UPDATE payment_attempts SET status = $1, completed_at = now() WHERE id = $2`
	insertLegacySQL  = `INSERT INTO payment_intents (id, merchant_id, amount_cents, currency, status, card_token, failure_code) VALUES ($1,$2,1000,'BRL',$3,$4,$5)`
)

// lifecycleTable is a table migration 0012 creates, with a statement that
// inserts one valid row. $1 is the merchant and, when the row belongs to an
// intent, $2 is the intent.
type lifecycleTable struct {
	name            string
	insertSQL       string
	belongsToIntent bool
}

var lifecycleTables = []lifecycleTable{
	{name: "payment_settings", insertSQL: `INSERT INTO payment_settings (merchant_id) VALUES ($1)`},
	{name: "payment_attempts", belongsToIntent: true, insertSQL: `INSERT INTO payment_attempts (id, merchant_id, payment_intent_id, kind, status)
		VALUES (gen_random_uuid(),$1,$2,'authorize','pending')`},
	{name: "refunds", belongsToIntent: true, insertSQL: `INSERT INTO refunds (id, merchant_id, payment_intent_id, amount_cents, status, actor_type, actor_id)
		VALUES (gen_random_uuid(),$1,$2,1,'pending','user','fixture')`},
	{name: "reviews", belongsToIntent: true, insertSQL: `INSERT INTO reviews (payment_intent_id, merchant_id, mode, status, due_at)
		VALUES ($2,$1,'merchant','open',now())`},
	{name: "payment_intent_events", belongsToIntent: true, insertSQL: `INSERT INTO payment_intent_events (merchant_id, payment_intent_id, type, to_status, actor_type, actor_id)
		VALUES ($1,$2,'created','pending','user','fixture')`},
}

// insertRow inserts one row owned by merchantID, in a transaction scoped to
// scope: a row-level security test passes two different merchants.
func (l lifecycleTable) insertRow(pool *pgxpool.Pool, scope, merchantID, intentID uuid.UUID) error {
	args := []any{merchantID}
	if l.belongsToIntent {
		args = append(args, intentID)
	}
	_, err := execAsMerchant(pool, scope, l.insertSQL, args...)
	return err
}

func (l lifecycleTable) countAllSQL() string { return `SELECT count(*) FROM ` + l.name }

func (l lifecycleTable) countByMerchantSQL() string {
	return l.countAllSQL() + ` WHERE merchant_id = $1`
}

func requireSQLState(t *testing.T, what string, err error, code, constraint string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code || pgErr.ConstraintName != constraint {
		t.Errorf("%s: err = %v, want SQLSTATE %s on %s", what, err, code, constraint)
	}
}

// newSchemaPool creates an empty schema and returns a pool whose search_path
// is that schema, then public (where 00-extensions.sql installs citext), with
// the identity migrations applied. The schema is dropped when the test ends,
// so the test starts from nothing even on a migrated database.
func newSchemaPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv(databaseURLEnv)
	if url == "" {
		t.Skip(databaseURLEnv + " not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	schema := fmt.Sprintf("%s%d", migrationSchemaPrefix, time.Now().UnixNano())
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+quoted); err != nil {
		_ = admin.Close(ctx)
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), migrationTimeout)
		defer cancel()
		if _, err := admin.Exec(cleanupCtx, `DROP SCHEMA `+quoted+` CASCADE`); err != nil {
			t.Errorf("drop schema: %v", err)
		}
		_ = admin.Close(cleanupCtx)
	})

	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatalf("parse %s: %v", databaseURLEnv, err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ", public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := identitypg.MigrateEmbedded(ctx, pool); err != nil {
		t.Fatalf("identity migrate: %v", err)
	}
	return pool
}

func migratePayments(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if err := pgstore.MigrateEmbedded(context.Background(), pool); err != nil {
		t.Fatalf("payments migrate: %v", err)
	}
}

// migratePaymentsBefore0012 applies the payments migrations of a database at
// 0011 and records them as MigrateEmbedded does, so MigrateEmbedded later
// applies only 0012 and what follows it.
func migratePaymentsBefore0012(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	for _, entry := range entries { // sorted by name
		if entry.Name() >= migration0012 {
			break
		}
		body, err := os.ReadFile("migrations/" + entry.Name())
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", entry.Name(), err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO schema_migrations (name) VALUES ($1)`, entry.Name()); err != nil {
			t.Fatalf("record %s: %v", entry.Name(), err)
		}
	}
}

// applied0012 returns how many schema_migrations rows name 0012.
func applied0012(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM schema_migrations WHERE name = $1`, migration0012).Scan(&n); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return n
}

// MIG1: 0012 applies to an empty database, once.
func TestIntegration_Migration0012_OnAnEmptyDatabase(t *testing.T) {
	pool := newSchemaPool(t)

	for range 2 { // the second run applies nothing
		migratePayments(t, pool)
		if n := applied0012(t, pool); n != 1 {
			t.Fatalf("0012 recorded %d times, want 1", n)
		}
	}
	for _, table := range lifecycleTables {
		var rows int
		if err := pool.QueryRow(context.Background(), table.countAllSQL()).Scan(&rows); err != nil || rows != 0 {
			t.Errorf("%s: rows = %d err = %v, want an empty table", table.name, rows, err)
		}
	}
}

// MIG1: 0012 applies to a database at 0011 that holds an intent in every old
// status. The rows keep their status and get the defaults, and the current
// repository still reads, updates and creates intents.
func TestIntegration_Migration0012_OnADatabaseAt0011WithRows(t *testing.T) {
	pool := newSchemaPool(t)
	ctx := context.Background()
	migratePaymentsBefore0012(t, pool)
	merchant := seedMerchant(t, pool)

	cardDeclined := string(domain.FailureCardDeclined)
	legacy := map[string]uuid.UUID{}
	for _, status := range []string{"pending", "authorized", "captured", "refunded", "canceled", "failed"} {
		var failureCode *string
		if status == "failed" {
			failureCode = &cardDeclined
		}
		id := uuid.New()
		if _, err := pool.Exec(ctx, insertLegacySQL, id, merchant, status, testfixtures.TokenApproved, failureCode); err != nil {
			t.Fatalf("seed %s intent: %v", status, err)
		}
		legacy[status] = id
	}
	if _, err := pool.Exec(ctx, `INSERT INTO outbox_messages (topic, payload) VALUES ('legacy','{}')`); err != nil {
		t.Fatalf("seed outbox row: %v", err)
	}

	migratePayments(t, pool)
	if n := applied0012(t, pool); n != 1 {
		t.Fatalf("0012 recorded %d times, want 1", n)
	}

	for status, id := range legacy {
		requireLegacyDefaults(t, pool, id, status)
	}
	var numbered int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_messages WHERE seq IS NOT NULL`).Scan(&numbered); err != nil || numbered != 1 {
		t.Errorf("numbered outbox rows = %d err = %v, want the legacy row to have a seq", numbered, err)
	}
	requireRepositoryWorks(t, pgstore.New(pool), merchant, legacy["pending"])
}

func requireLegacyDefaults(t *testing.T, pool *pgxpool.Pool, id uuid.UUID, wantStatus string) {
	t.Helper()
	var status, captureMethod, reviewMode string
	var captured, refunded int64
	var hasUpdatedAt, newColumnsAreNull bool
	err := pool.QueryRow(context.Background(), `
		SELECT status, capture_method, review_mode, amount_captured, amount_refunded, updated_at IS NOT NULL,
		       num_nonnulls(card_fingerprint, risk_decision, risk_score, risk_reasons, risk_assessment_id,
		                    acquirer_ref, cancellation_reason, canceled_at, expires_at) = 0
		FROM payment_intents WHERE id = $1`, id).
		Scan(&status, &captureMethod, &reviewMode, &captured, &refunded, &hasUpdatedAt, &newColumnsAreNull)
	if err != nil {
		t.Fatalf("read %s intent: %v", wantStatus, err)
	}
	if status != wantStatus || captureMethod != "manual" || reviewMode != "merchant" || captured != 0 || refunded != 0 {
		t.Errorf("%s intent = (%s, %s, %s, captured %d, refunded %d), want (%s, manual, merchant, 0, 0)",
			wantStatus, status, captureMethod, reviewMode, captured, refunded, wantStatus)
	}
	if !hasUpdatedAt || !newColumnsAreNull {
		t.Errorf("%s intent: updated_at set = %t, other new columns null = %t, want both true", wantStatus, hasUpdatedAt, newColumnsAreNull)
	}
}

// requireRepositoryWorks runs the repository as the code before phase 11 uses
// it: load and authorize a legacy intent, create a new one and list them.
func requireRepositoryWorks(t *testing.T, repo *pgstore.Repo, merchant, pendingID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	intent, err := repo.GetByID(ctx, merchant, pendingID)
	if err != nil {
		t.Fatalf("load legacy intent: %v", err)
	}
	if err := intent.MarkAuthorized(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateWithOutbox(ctx, intent, intentEvent(application.TopicPaymentIntentAuthorizedV1, pendingID)); err != nil {
		t.Errorf("authorize legacy intent: %v", err)
	}
	created := seedIntentFor(t, repo, merchant)
	list, err := repo.ListByMerchant(ctx, merchant, 10)
	if err != nil || !slices.ContainsFunc(list, func(p domain.PaymentIntent) bool { return p.ID == created.ID }) {
		t.Errorf("list = %d intents err = %v, want the new intent in it", len(list), err)
	}
}

// Migration 0012 accepts the old and the new statuses, a null card token and a
// merchant payments does not know, and refuses amounts and reasons that
// contradict the intent.
func TestIntegration_Migration0012_PaymentIntentRules(t *testing.T) {
	pool := newPool(t)
	const insert = `INSERT INTO payment_intents
		(id, merchant_id, amount_cents, currency, status, amount_captured, amount_refunded, cancellation_reason)
		VALUES (gen_random_uuid(),$1,100,'BRL',$2,$3,$4,$5)`
	const (
		amountsCheck = "payment_intents_amounts_within_bounds"
		reasonCheck  = "payment_intents_cancellation_reason_only_when_canceled"
		statusCheck  = "payment_intents_status_check"
	)
	requested := "requested"

	tests := []struct {
		name               string
		status             string
		captured, refunded int64
		reason             *string
		violates           string // constraint name; empty when the row is valid
	}{
		{name: "old pending", status: "pending"},
		{name: "old authorized", status: "authorized"},
		{name: "old captured", status: "captured"},
		{name: "old refunded", status: "refunded"},
		{name: "requires_payment_method", status: "requires_payment_method"},
		{name: "processing", status: "processing"},
		{name: "requires_review", status: "requires_review"},
		{name: "requires_capture", status: "requires_capture"},
		{name: "failed", status: "failed"},
		{name: "fully refunded", status: "succeeded", captured: 100, refunded: 100},
		{name: "canceled with a reason", status: "canceled", reason: &requested},
		{name: "canceled without a reason", status: "canceled"},
		{name: "unknown status", status: "settled", violates: statusCheck},
		{name: "reason on a succeeded intent", status: "succeeded", reason: &requested, violates: reasonCheck},
		{name: "captured above the amount", status: "succeeded", captured: 101, violates: amountsCheck},
		{name: "refunded above the capture", status: "succeeded", captured: 50, refunded: 51, violates: amountsCheck},
		{name: "negative refund", status: "succeeded", captured: 50, refunded: -1, violates: amountsCheck},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			merchant := uuid.New() // no merchants row: the FK is gone
			_, err := execAsMerchant(pool, merchant, insert, merchant, tt.status, tt.captured, tt.refunded, tt.reason)
			if tt.violates != "" {
				requireSQLState(t, tt.name, err, checkViolationCode, tt.violates)
				return
			}
			if err != nil {
				t.Errorf("insert: %v", err)
			}
		})
	}
}

// A child row cannot point to another merchant's intent, even when row-level
// security is bypassed: the foreign key includes the merchant.
func TestIntegration_Migration0012_ChildrenCannotReferenceForeignIntent(t *testing.T) {
	pool := newPool(t)
	owner, other := seedMerchant(t, pool), seedMerchant(t, pool)
	intent := seedIntentFor(t, pgstore.New(pool), owner)

	for _, table := range lifecycleTables {
		if !table.belongsToIntent {
			continue
		}
		t.Run(table.name, func(t *testing.T) {
			err := table.insertRow(pool, other, other, intent.ID)
			requireSQLState(t, "row of another merchant", err, foreignKeyViolationCode, table.name+"_payment_intent_fkey")
			if err := table.insertRow(pool, owner, owner, intent.ID); err != nil {
				t.Errorf("row of the owner: %v", err)
			}
		})
	}
}

// MIG4 (D3): an intent has at most one pending or unknown attempt; a settled
// one does not block the next.
func TestIntegration_PaymentAttempts_OneOpenPerIntent(t *testing.T) {
	pool := newPool(t)
	repo := pgstore.New(pool)
	merchant := seedMerchant(t, pool)

	for _, tt := range []struct{ open, second, settled string }{
		{open: attemptPending, second: attemptPending, settled: attemptSucceeded},
		{open: attemptPending, second: attemptUnknown, settled: attemptFailed},
		{open: attemptUnknown, second: attemptPending, settled: attemptSucceeded},
		{open: attemptUnknown, second: attemptUnknown, settled: attemptFailed},
	} {
		t.Run(strings.Join([]string{tt.open, tt.second, tt.settled}, "_"), func(t *testing.T) {
			intent, otherIntent := seedIntentFor(t, repo, merchant), seedIntentFor(t, repo, merchant)
			first := uuid.New()
			insert := func(id, intentID uuid.UUID, status string) error {
				_, err := execAsMerchant(pool, merchant, insertAttemptSQL, id, merchant, intentID, status)
				return err
			}

			if err := insert(first, intent.ID, tt.open); err != nil {
				t.Fatalf("first attempt: %v", err)
			}
			requireSQLState(t, "second open attempt", insert(uuid.New(), intent.ID, tt.second), uniqueViolationCode, oneOpenAttemptIndex)
			if err := insert(uuid.New(), otherIntent.ID, tt.second); err != nil {
				t.Errorf("open attempt on another intent: %v", err)
			}

			if _, err := execAsMerchant(pool, merchant, settleAttemptSQL, tt.settled, first); err != nil {
				t.Fatalf("settle the first attempt: %v", err)
			}
			if err := insert(uuid.New(), intent.ID, tt.second); err != nil {
				t.Errorf("attempt after a %s one: %v", tt.settled, err)
			}
		})
	}
}

// MIG2: as iris_app, a row of the tables 0012 creates is visible to its
// merchant only, and to nobody when no merchant is set.
func TestIntegration_RLS_LifecycleTablesIsolated(t *testing.T) {
	pool := newPool(t)
	appPool := newAppPool(t)
	owner, other := seedMerchant(t, pool), seedMerchant(t, pool)
	intent := seedIntentFor(t, pgstore.New(pool), owner)

	for _, table := range lifecycleTables {
		t.Run(table.name, func(t *testing.T) {
			if err := table.insertRow(appPool, owner, owner, intent.ID); err != nil {
				t.Fatalf("owner inserts its row as iris_app: %v", err)
			}
			requireOwnRowVisible(t, appPool, owner, table.countByMerchantSQL(), owner)

			if n := countAsMerchant(t, appPool, other, table.countAllSQL()); n != 0 {
				t.Errorf("another merchant sees %d rows, want 0", n)
			}
			// Twice, so a statement may reuse a connection whose
			// transaction-local setting already ended (empty string, not NULL).
			for range 2 {
				var n int
				if err := appPool.QueryRow(context.Background(), table.countAllSQL()).Scan(&n); err != nil {
					t.Fatalf("count without merchant: %v", err)
				}
				if n != 0 {
					t.Errorf("rows without merchant = %d, want 0", n)
				}
			}
		})
	}
}

// MIG2: WITH CHECK refuses a row that names another merchant.
func TestIntegration_RLS_LifecycleTablesRefuseForeignMerchant(t *testing.T) {
	pool := newPool(t)
	appPool := newAppPool(t)
	a, b := seedMerchant(t, pool), seedMerchant(t, pool)
	intentB := seedIntentFor(t, pgstore.New(pool), b)

	for _, table := range lifecycleTables {
		t.Run(table.name, func(t *testing.T) {
			err := table.insertRow(appPool, a, b, intentB.ID)
			requireRLSViolation(t, err, "A inserts a row for B")
			if n := countAsMerchant(t, pool, b, table.countByMerchantSQL(), b); n != 0 {
				t.Errorf("B has %d rows, want 0", n)
			}
		})
	}
}
