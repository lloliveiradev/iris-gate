// Package pgstore implements the identity repository ports of the application
// layer on Postgres with pgx v5.
//
// Decision (2026-05-10): queries are written by hand for now. architecture.md
// names sqlc as the target; moving to sqlc is straightforward once the number
// of queries justifies it. Source: docs/roadmap.md (phase 2, deltas).
//
// Identity tables have no row-level security (phase 08 plan section 2,
// Option B): every query on a merchant-scoped table filters by the merchant id
// its method takes, except the lookups that run before a merchant is known.
package pgstore

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// DBTX is what both pgxpool.Pool and pgx.Tx satisfy, so a repository can run
// on the pool or inside a caller's transaction.
type DBTX interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Repo stores merchants and API keys. Repos adapts it to the application ports.
type Repo struct{ db DBTX }

// New returns a Repo backed by db.
func New(db DBTX) *Repo { return &Repo{db: db} }

// ---------- Merchants ----------

const merchantColumns = `id, legal_name, document, contact_email, status, onboarding, approved_at, created_at, updated_at`

// Create inserts a merchant. A taken document answers domain.ErrDocumentExists.
func (r *Repo) Create(ctx context.Context, m domain.Merchant) error {
	const q = `INSERT INTO merchants (` + merchantColumns + `) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`
	_, err := r.db.Exec(ctx, q,
		m.ID, m.LegalName, m.Document, m.ContactEmail, string(m.Status),
		string(m.Onboarding), m.ApprovedAt, m.CreatedAt, m.UpdatedAt)
	if isUniqueViolation(err, "merchants_document_key") {
		return domain.ErrDocumentExists
	}
	if err != nil {
		return fmt.Errorf("insert merchant: %w", err)
	}
	return nil
}

// GetByID loads a merchant by id.
func (r *Repo) GetByID(ctx context.Context, id uuid.UUID) (domain.Merchant, error) {
	const q = `SELECT ` + merchantColumns + ` FROM merchants WHERE id = $1`
	return scanMerchant(r.db.QueryRow(ctx, q, id))
}

// GetByDocument loads a merchant by its 14-digit document.
func (r *Repo) GetByDocument(ctx context.Context, doc string) (domain.Merchant, error) {
	const q = `SELECT ` + merchantColumns + ` FROM merchants WHERE document = $1`
	return scanMerchant(r.db.QueryRow(ctx, q, doc))
}

func scanMerchant(row pgx.Row) (domain.Merchant, error) {
	var m domain.Merchant
	var status, onboarding string
	err := row.Scan(&m.ID, &m.LegalName, &m.Document, &m.ContactEmail, &status,
		&onboarding, &m.ApprovedAt, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Merchant{}, domain.ErrMerchantNotFound
	}
	if err != nil {
		return domain.Merchant{}, fmt.Errorf("scan merchant: %w", err)
	}
	m.Status = domain.MerchantStatus(status)
	m.Onboarding = domain.MerchantOnboarding(onboarding)
	return m, nil
}

// ---------- API keys ----------

const apiKeyColumns = `id, merchant_id, kind, name, prefix, hash, status, scopes, created_by_actor, created_at, expires_at, last_used_at, revoked_at`

// CreateAPIKey inserts a key. A publishable key's empty hash is stored as
// NULL, as api_keys_hash_matches_kind_check requires.
func (r *Repo) CreateAPIKey(ctx context.Context, k domain.APIKey) error {
	const q = `INSERT INTO api_keys (` + apiKeyColumns + `) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`
	scopes := k.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	_, err := r.db.Exec(ctx, q,
		k.ID, k.MerchantID, string(k.Kind), k.Name, k.Prefix, nullIfEmpty(k.Hash), string(k.Status),
		scopes, nullIfEmpty(k.CreatedByActor), k.CreatedAt, k.ExpiresAt, k.LastUsedAt, k.RevokedAt)
	if err != nil {
		return fmt.Errorf("insert api key: %w", err)
	}
	return nil
}

// GetAPIKeyByPrefix loads a key by its public prefix. It spans merchants:
// authentication reads it before the merchant is known.
func (r *Repo) GetAPIKeyByPrefix(ctx context.Context, prefix string) (domain.APIKey, error) {
	const q = `SELECT ` + apiKeyColumns + ` FROM api_keys WHERE prefix = $1`
	return scanAPIKey(r.db.QueryRow(ctx, q, prefix))
}

// GetAPIKeyByID loads one of the merchant's API keys. Another merchant's key
// answers domain.ErrAPIKeyNotFound, the same as a missing id.
func (r *Repo) GetAPIKeyByID(ctx context.Context, merchantID, id uuid.UUID) (domain.APIKey, error) {
	const q = `SELECT ` + apiKeyColumns + ` FROM api_keys WHERE merchant_id = $1 AND id = $2`
	return scanAPIKey(r.db.QueryRow(ctx, q, merchantID, id))
}

// RevokeAPIKey revokes an active key owned by merchantID and returns it. A
// missing id or another merchant's key answers domain.ErrAPIKeyNotFound
// without modifying anything. Revoking a key that is already revoked returns
// it unchanged.
func (r *Repo) RevokeAPIKey(ctx context.Context, merchantID, id uuid.UUID, at time.Time) (domain.APIKey, error) {
	const q = `
		UPDATE api_keys
		SET status = 'revoked',
		    revoked_at = CASE WHEN status = 'active' THEN $3 ELSE revoked_at END
		WHERE merchant_id = $1 AND id = $2
		RETURNING ` + apiKeyColumns
	return scanAPIKey(r.db.QueryRow(ctx, q, merchantID, id, at))
}

// TouchAPIKeyLastUsed records when a key was last used.
func (r *Repo) TouchAPIKeyLastUsed(ctx context.Context, id uuid.UUID, at time.Time) error {
	const q = `UPDATE api_keys SET last_used_at = $2 WHERE id = $1`
	if _, err := r.db.Exec(ctx, q, id, at); err != nil {
		return fmt.Errorf("touch api key: %w", err)
	}
	return nil
}

func scanAPIKey(row pgx.Row) (domain.APIKey, error) {
	var k domain.APIKey
	var kind, status string
	var hash, createdBy *string
	err := row.Scan(&k.ID, &k.MerchantID, &kind, &k.Name, &k.Prefix, &hash, &status,
		&k.Scopes, &createdBy, &k.CreatedAt, &k.ExpiresAt, &k.LastUsedAt, &k.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.APIKey{}, domain.ErrAPIKeyNotFound
	}
	if err != nil {
		return domain.APIKey{}, fmt.Errorf("scan api key: %w", err)
	}
	k.Kind = domain.APIKeyKind(kind)
	k.Hash = emptyIfNull(hash)
	k.Status = domain.APIKeyStatus(status)
	k.CreatedByActor = emptyIfNull(createdBy)
	return k, nil
}

// ---------- Adapters to the application ports ----------

// MerchantsRepo adapts Repo to application.MerchantRepo.
type MerchantsRepo struct{ r *Repo }

// Create delegates to Repo.Create.
func (m MerchantsRepo) Create(ctx context.Context, x domain.Merchant) error {
	return m.r.Create(ctx, x)
}

// GetByID delegates to Repo.GetByID.
func (m MerchantsRepo) GetByID(ctx context.Context, id uuid.UUID) (domain.Merchant, error) {
	return m.r.GetByID(ctx, id)
}

// GetByDocument delegates to Repo.GetByDocument.
func (m MerchantsRepo) GetByDocument(ctx context.Context, doc string) (domain.Merchant, error) {
	return m.r.GetByDocument(ctx, doc)
}

// APIKeysRepo adapts Repo to application.APIKeyRepo.
type APIKeysRepo struct{ r *Repo }

// Create delegates to Repo.CreateAPIKey.
func (k APIKeysRepo) Create(ctx context.Context, x domain.APIKey) error {
	return k.r.CreateAPIKey(ctx, x)
}

// GetByID delegates to Repo.GetAPIKeyByID.
func (k APIKeysRepo) GetByID(ctx context.Context, merchantID, id uuid.UUID) (domain.APIKey, error) {
	return k.r.GetAPIKeyByID(ctx, merchantID, id)
}

// GetByPrefix delegates to Repo.GetAPIKeyByPrefix.
func (k APIKeysRepo) GetByPrefix(ctx context.Context, prefix string) (domain.APIKey, error) {
	return k.r.GetAPIKeyByPrefix(ctx, prefix)
}

// Revoke delegates to Repo.RevokeAPIKey.
func (k APIKeysRepo) Revoke(ctx context.Context, merchantID, id uuid.UUID, at time.Time) (domain.APIKey, error) {
	return k.r.RevokeAPIKey(ctx, merchantID, id, at)
}

// TouchLastUsed delegates to Repo.TouchAPIKeyLastUsed.
func (k APIKeysRepo) TouchLastUsed(ctx context.Context, id uuid.UUID, at time.Time) error {
	return k.r.TouchAPIKeyLastUsed(ctx, id, at)
}

// Repos returns both adapters at once.
func (r *Repo) Repos() (MerchantsRepo, APIKeysRepo) {
	return MerchantsRepo{r}, APIKeysRepo{r}
}

// ---------- Helpers ----------

// uniqueViolationCode is the SQLSTATE of a unique or primary key violation.
const uniqueViolationCode = "23505"

// isUniqueViolation reports whether err is a unique violation of constraint,
// or of any constraint when constraint is empty.
func isUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	if pgErr.Code != uniqueViolationCode {
		return false
	}
	return constraint == "" || pgErr.ConstraintName == constraint
}

// nullIfEmpty maps an empty optional text to NULL.
func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// emptyIfNull maps a NULL optional text to the empty string.
func emptyIfNull(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ---------- Migrations ----------

//go:embed migrations/*.sql
var migrationsFS embed.FS

// MigrateEmbedded applies every migration embedded from this package's
// migrations/ directory. It is idempotent: a plain schema_migrations table
// records what was applied.
//
// Production should use a dedicated tool such as atlas or golang-migrate;
// this helper is enough for local development and integration tests.
func MigrateEmbedded(ctx context.Context, db DBTX) error {
	if _, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return fmt.Errorf("init schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	for _, name := range names {
		var exists bool
		if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE name = $1)`, name).Scan(&exists); err != nil {
			return fmt.Errorf("check %s: %w", name, err)
		}
		if exists {
			continue
		}
		body, err := fs.ReadFile(migrationsFS, "migrations/"+name)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		if _, err := db.Exec(ctx, string(body)); err != nil {
			return fmt.Errorf("apply %s: %w", name, err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO schema_migrations(name) VALUES ($1)`, name); err != nil {
			return fmt.Errorf("record %s: %w", name, err)
		}
	}
	return nil
}
