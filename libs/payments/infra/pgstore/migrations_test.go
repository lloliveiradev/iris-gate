package pgstore_test

import (
	"io/fs"
	"os"
	"strings"
	"testing"
)

// TestMigration0003_StatesDestructiveRekey guards the contract of the D2
// migration without a database: it must say it deletes rows, and it must key
// the table by (merchant_id, scope, key). The behavior against Postgres is
// covered by the integration test.
func TestMigration0003_StatesDestructiveRekey(t *testing.T) {
	t.Parallel()
	body, err := fs.ReadFile(os.DirFS("migrations"), "0003_idempotency_per_merchant.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	sql := string(body)

	for _, want := range []string{
		"DESTRUCTIVE",
		"DELETE FROM idempotency_records;",
		"PRIMARY KEY (merchant_id, scope, key)",
		"merchant_id UUID NOT NULL REFERENCES merchants",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("migration lacks %q", want)
		}
	}
	if strings.Index(sql, "DELETE FROM idempotency_records;") > strings.Index(sql, "ADD COLUMN merchant_id") {
		t.Error("rows must be deleted before the NOT NULL column is added")
	}
}

// TestMigration0004_VersionAndFailureCode guards the D3/D4 migration without
// a database: existing rows get version 0, and a failure code is only allowed
// on a failed intent. The behavior against Postgres is covered by the
// integration test.
func TestMigration0004_VersionAndFailureCode(t *testing.T) {
	t.Parallel()
	body, err := fs.ReadFile(os.DirFS("migrations"), "0004_payment_intent_version_and_failure.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	sql := string(body)

	for _, want := range []string{
		"ADD COLUMN version INT NOT NULL DEFAULT 0",
		"ADD COLUMN failure_code TEXT;",
		"CHECK (failure_code IS NULL OR status = 'failed')",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("migration lacks %q", want)
		}
	}
	if strings.Contains(sql, "DELETE FROM") || strings.Contains(sql, "DROP ") {
		t.Error("0004 must not delete rows or drop objects")
	}
}

// TestMigration0005_EnablesForcedRLSOnMerchantTables guards the RLS migration
// without a database: both merchant-scoped tables get enabled and forced RLS
// with a policy for USING and WITH CHECK, and the outbox stays unscoped.
func TestMigration0005_EnablesForcedRLSOnMerchantTables(t *testing.T) {
	t.Parallel()
	body, err := fs.ReadFile(os.DirFS("migrations"), "0005_rls_payments.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	sql := string(body)

	for _, table := range []string{"payment_intents", "idempotency_records"} {
		for _, want := range []string{
			"ALTER TABLE " + table + " ENABLE ROW LEVEL SECURITY;",
			"ALTER TABLE " + table + " FORCE ROW LEVEL SECURITY;",
			"CREATE POLICY " + table + "_merchant_isolation ON " + table,
		} {
			if !strings.Contains(sql, want) {
				t.Errorf("migration lacks %q", want)
			}
		}
	}
	const predicate = "merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid"
	if strings.Count(sql, predicate) != 4 {
		t.Errorf("want the tenant predicate in USING and WITH CHECK of both policies, got %d", strings.Count(sql, predicate))
	}
	if strings.Contains(sql, "ALTER TABLE outbox_messages") {
		t.Error("outbox_messages has no merchant_id and must not get RLS")
	}
}

// TestMigration0010_AddsNullableLeaseToken guards the lease-token migration
// without a database: it only adds a nullable column, so it neither rewrites
// nor deletes rows and leaves the 0005 policy alone. The behavior against
// Postgres is covered by the integration tests.
func TestMigration0010_AddsNullableLeaseToken(t *testing.T) {
	t.Parallel()
	body, err := fs.ReadFile(os.DirFS("migrations"), "0010_idempotency_lease_token.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	sql := string(body)

	if !strings.Contains(sql, "ALTER TABLE idempotency_records ADD COLUMN lease_token UUID;") {
		t.Error("migration lacks the nullable lease_token column")
	}
	for _, forbidden := range []string{"DELETE FROM", "DROP ", "NOT NULL", "POLICY", "ROW LEVEL SECURITY"} {
		if strings.Contains(sql, forbidden) {
			t.Errorf("0010 must be additive and leave RLS alone, found %q", forbidden)
		}
	}
}

// migration0012 is the payment lifecycle schema (phase 11, task 11.3).
const migration0012 = "0012_payment_lifecycle_tables.sql"

// migrationStatements returns a migration without its comment lines, so a
// check on what the file must not do is not misled by what it explains.
func migrationStatements(t *testing.T, name string) string {
	t.Helper()
	body, err := fs.ReadFile(os.DirFS("migrations"), name)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	var statements strings.Builder
	for line := range strings.Lines(string(body)) {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			statements.WriteString(line)
		}
	}
	return statements.String()
}

// TestMigration0012_ForcesRLSOnEveryNewTable guards the lifecycle migration
// without a database: every table it creates gets enabled and forced RLS with
// the 0005 predicate in USING and WITH CHECK.
func TestMigration0012_ForcesRLSOnEveryNewTable(t *testing.T) {
	t.Parallel()
	sql := migrationStatements(t, migration0012)

	tables := []string{"payment_settings", "payment_attempts", "refunds", "reviews", "payment_intent_events"}
	for _, table := range tables {
		for _, want := range []string{
			"CREATE TABLE " + table + " (",
			"ALTER TABLE " + table + " ENABLE ROW LEVEL SECURITY;",
			"ALTER TABLE " + table + " FORCE ROW LEVEL SECURITY;",
			"CREATE POLICY " + table + "_merchant_isolation ON " + table,
		} {
			if !strings.Contains(sql, want) {
				t.Errorf("migration lacks %q", want)
			}
		}
	}
	if got := strings.Count(sql, "CREATE TABLE "); got != len(tables) {
		t.Errorf("migration creates %d tables, want the %d this test covers", got, len(tables))
	}
	const predicate = "(merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid)"
	for _, clause := range []string{"USING " + predicate, "WITH CHECK " + predicate} {
		if got := strings.Count(sql, clause); got != len(tables) {
			t.Errorf("%q appears %d times, want once per table (%d)", clause, got, len(tables))
		}
	}
}

// TestMigration0012_ChangesNoRows guards two rules that a superuser test run
// would hide. iris_migrator is subject to the forced RLS of payment_intents,
// so a data statement there would match zero rows and report success; data
// moves in 0013. And payments must not reference identity's tables.
func TestMigration0012_ChangesNoRows(t *testing.T) {
	t.Parallel()
	sql := migrationStatements(t, migration0012)

	for _, forbidden := range []string{"INSERT INTO", "UPDATE payment_", "DELETE FROM", "NO FORCE", "REFERENCES merchants", "REFERENCES users"} {
		if strings.Contains(sql, forbidden) {
			t.Errorf("0012 must not contain %q", forbidden)
		}
	}
}

// TestMigration0012_RevokesOnlyWhereTheRolesExist checks that the append-only
// revoke sits behind the pg_roles guard: the go-libs CI job has no service
// roles, and a bare REVOKE would fail there.
func TestMigration0012_RevokesOnlyWhereTheRolesExist(t *testing.T) {
	t.Parallel()
	sql := migrationStatements(t, migration0012)

	const revoke = "REVOKE UPDATE, DELETE ON payment_intent_events FROM iris_app, iris_worker;"
	guard, revokeAt := strings.Index(sql, "FROM pg_roles"), strings.Index(sql, revoke)
	if guard < 0 || revokeAt < guard {
		t.Errorf("want %q after the pg_roles guard (guard at %d, revoke at %d)", revoke, guard, revokeAt)
	}
	if got := strings.Count(sql, "REVOKE "); got != 1 {
		t.Errorf("migration has %d REVOKE statements, want 1", got)
	}
}
