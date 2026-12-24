package pgstore_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

const (
	issueKeyListUnitPrefixA = "pfxpglist0000001"
	issueKeyListUnitPrefixB = "pfxpglist0000002"
	issueKeyListUnitActor   = "system:irisctl"
)

var errIssueKeyListUnitDB = errors.New("query failed")

type issueKeyMetadataRow struct {
	id             uuid.UUID
	merchantID     uuid.UUID
	kind           string
	name           string
	prefix         string
	status         string
	scopes         []string
	createdByActor *string
	createdAt      time.Time
	expiresAt      *time.Time
	lastUsedAt     *time.Time
	revokedAt      *time.Time
}

type issueKeyMetadataRows struct {
	pgx.Rows
	rows   []issueKeyMetadataRow
	idx    int
	closed bool
}

func (r *issueKeyMetadataRows) Close()                                       { r.closed = true }
func (r *issueKeyMetadataRows) Err() error                                   { return nil }
func (r *issueKeyMetadataRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *issueKeyMetadataRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *issueKeyMetadataRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *issueKeyMetadataRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	*dest[0].(*uuid.UUID) = row.id
	*dest[1].(*uuid.UUID) = row.merchantID
	*dest[2].(*string) = row.kind
	*dest[3].(*string) = row.name
	*dest[4].(*string) = row.prefix
	*dest[5].(*string) = row.status
	*dest[6].(*[]string) = row.scopes
	*dest[7].(**string) = row.createdByActor
	*dest[8].(*time.Time) = row.createdAt
	*dest[9].(**time.Time) = row.expiresAt
	*dest[10].(**time.Time) = row.lastUsedAt
	*dest[11].(**time.Time) = row.revokedAt
	return nil
}

func (r *issueKeyMetadataRows) Values() ([]any, error) { return nil, errors.New("unused") }
func (r *issueKeyMetadataRows) RawValues() [][]byte    { return nil }
func (r *issueKeyMetadataRows) Conn() *pgx.Conn        { return nil }

type issueKeyListStubDB struct {
	sql      string
	args     []any
	rows     []issueKeyMetadataRow
	queryErr error
}

func (db *issueKeyListStubDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected Exec")
}

func (db *issueKeyListStubDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return stubErrRow{err: errors.New("unexpected QueryRow")}
}

func (db *issueKeyListStubDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	db.sql = strings.Join(strings.Fields(sql), " ")
	db.args = append([]any(nil), args...)
	if db.queryErr != nil {
		return nil, db.queryErr
	}
	return &issueKeyMetadataRows{rows: db.rows}, nil
}

func TestAPIKeysRepo_ListByMerchant_QueryAndScan(t *testing.T) {
	t.Parallel()

	var _ application.APIKeyLister = pgstore.APIKeysRepo{}

	merchantID := uuid.New()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	expiresAt := now.Add(24 * time.Hour)
	revokedAt := now.Add(time.Hour)
	actorStr := issueKeyListUnitActor

	db := &issueKeyListStubDB{
		rows: []issueKeyMetadataRow{
			{
				id: uuid.New(), merchantID: merchantID, kind: string(domain.APIKeyRestricted), name: "ci-key",
				prefix: issueKeyListUnitPrefixA, status: string(domain.APIKeyActive),
				scopes: []string{string(domain.PermPaymentsRead)}, createdByActor: &actorStr,
				createdAt: now, expiresAt: &expiresAt,
			},
			{
				id: uuid.New(), merchantID: merchantID, kind: string(domain.APIKeySecret), name: "old-key",
				prefix: issueKeyListUnitPrefixB, status: string(domain.APIKeyRevoked),
				scopes: nil, createdByActor: nil,
				createdAt: now.Add(-time.Hour), revokedAt: &revokedAt,
			},
		},
	}

	_, keys := pgstore.New(db).Repos()
	got, err := keys.ListByMerchant(t.Context(), merchantID)
	if err != nil {
		t.Fatalf("ListByMerchant: %v", err)
	}

	if !strings.Contains(db.sql, "WHERE merchant_id = $1") {
		t.Fatalf("SQL = %q, want WHERE merchant_id = $1", db.sql)
	}
	if !strings.Contains(db.sql, "ORDER BY created_at DESC, id DESC") {
		t.Fatalf("SQL = %q, want deterministic newest-first ORDER BY", db.sql)
	}
	if strings.Contains(strings.ToLower(db.sql), "hash") {
		t.Fatalf("SQL must not select hash: %q", db.sql)
	}
	if len(db.args) != 1 || db.args[0] != merchantID {
		t.Fatalf("args = %#v, want [%s]", db.args, merchantID)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].Hash != "" || got[0].Kind != domain.APIKeyRestricted || got[0].Name != "ci-key" ||
		got[0].CreatedByActor != issueKeyListUnitActor ||
		!slices.Equal(got[0].Scopes, []string{string(domain.PermPaymentsRead)}) ||
		got[0].ExpiresAt == nil || !got[0].ExpiresAt.Equal(expiresAt) {
		t.Fatalf("first key = %+v", got[0])
	}
	if got[1].Hash != "" || got[1].Status != domain.APIKeyRevoked ||
		got[1].Scopes == nil || len(got[1].Scopes) != 0 ||
		got[1].RevokedAt == nil || !got[1].RevokedAt.Equal(revokedAt) {
		t.Fatalf("second key = %+v", got[1])
	}

	db.queryErr = errIssueKeyListUnitDB
	if _, err := keys.ListByMerchant(t.Context(), merchantID); !errors.Is(err, errIssueKeyListUnitDB) {
		t.Fatalf("query error = %v, want %v", err, errIssueKeyListUnitDB)
	}
}
