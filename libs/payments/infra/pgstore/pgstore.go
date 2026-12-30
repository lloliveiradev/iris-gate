// Package pgstore implements PaymentIntentRepo and the idempotency Store (the
// HTTP middleware port) on Postgres with pgx v5.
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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/payments/application"
	"github.com/iris-gate/iris-gate/libs/payments/domain"
	"github.com/iris-gate/iris-gate/libs/payments/infra/idempotency"
	"github.com/iris-gate/iris-gate/libs/payments/infra/kafkarelay"
	"github.com/iris-gate/iris-gate/libs/shared/pgtenant"
)

// DBTX is the subset of pgx shared by pools and transactions.
type DBTX interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Repo is the Postgres PaymentIntentRepo and the relay's outbox source.
type Repo struct{ pool *pgxpool.Pool }

// New returns a Repo on pool.
func New(pool *pgxpool.Pool) *Repo { return &Repo{pool: pool} }

// intentColumns is the column list every payment_intents read scans, in
// scanIntent order.
const intentColumns = `id, merchant_id, amount_cents, currency, status, card_token, description,
	       created_at, authorized_at, captured_at, failure_code, version`

// CreateWithOutbox writes the intent and its outbox message in one
// transaction (Outbox pattern invariant).
func (r *Repo) CreateWithOutbox(ctx context.Context, p domain.PaymentIntent, ev application.OutboxMessage) error {
	return pgtenant.WithMerchant(ctx, r.pool, p.MerchantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		if err := insertPaymentIntent(ctx, tx, p); err != nil {
			return err
		}
		return insertOutbox(ctx, tx, ev)
	})
}

// UpdateWithOutbox saves the intent's state only while the row still has
// p.Version for p.ID and p.MerchantID, increments the version, and writes the
// transition event to the outbox in the same tx. The outbox row is written
// only after the update matched.
//
// When no row matches it tells the two causes apart inside the tx: the intent
// exists for that merchant (another request bumped the version first) →
// domain.ErrConcurrentUpdate; otherwise → domain.ErrPaymentIntentNotFound, so
// another merchant's intent is indistinguishable from a missing one.
func (r *Repo) UpdateWithOutbox(ctx context.Context, p domain.PaymentIntent, ev application.OutboxMessage) error {
	return pgtenant.WithMerchant(ctx, r.pool, p.MerchantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		const q = `
			UPDATE payment_intents
			SET status = $4, authorized_at = $5, captured_at = $6, failure_code = $7,
			    version = version + 1
			WHERE id = $1 AND merchant_id = $2 AND version = $3
		`
		tag, err := tx.Exec(ctx, q, p.ID, p.MerchantID, p.Version,
			string(p.Status), p.AuthorizedAt, p.CapturedAt, nullableFailureCode(p.FailureCode))
		if err != nil {
			return fmt.Errorf("update payment intent: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return missedUpdateCause(ctx, tx, p.MerchantID, p.ID)
		}
		return insertOutbox(ctx, tx, ev)
	})
}

func missedUpdateCause(ctx context.Context, db DBTX, merchantID, id uuid.UUID) error {
	const q = `SELECT EXISTS(SELECT 1 FROM payment_intents WHERE id = $1 AND merchant_id = $2)`
	var exists bool
	if err := db.QueryRow(ctx, q, id, merchantID).Scan(&exists); err != nil {
		return fmt.Errorf("check payment intent: %w", err)
	}
	if exists {
		return domain.ErrConcurrentUpdate
	}
	return domain.ErrPaymentIntentNotFound
}

// nullableFailureCode stores an empty code as NULL, which the
// failure_code-only-when-failed check requires for non-failed intents.
func nullableFailureCode(code domain.FailureCode) *string {
	if code == "" {
		return nil
	}
	s := string(code)
	return &s
}

// MarkPublished is called by the relay worker once the broker has
// confirmed the event. It runs without a merchant on purpose: outbox_messages
// has no merchant_id and no RLS policy, and the relay connects as iris_worker.
func (r *Repo) MarkPublished(ctx context.Context, ids []uuid.UUID, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	const q = `UPDATE outbox_messages SET published_at = $2 WHERE id = ANY($1)`
	_, err := r.pool.Exec(ctx, q, ids, at)
	return err
}

func insertPaymentIntent(ctx context.Context, db DBTX, p domain.PaymentIntent) error {
	const q = `
		INSERT INTO payment_intents
			(id, merchant_id, amount_cents, currency, status, card_token, description, created_at, authorized_at, captured_at,
			 failure_code, version)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
	`
	_, err := db.Exec(ctx, q,
		p.ID, p.MerchantID, p.Amount.AmountCents, p.Amount.Currency,
		string(p.Status), p.CardToken, p.Description, p.CreatedAt, p.AuthorizedAt, p.CapturedAt,
		nullableFailureCode(p.FailureCode), p.Version,
	)
	return err
}

func insertOutbox(ctx context.Context, db DBTX, ev application.OutboxMessage) error {
	const q = `
		INSERT INTO outbox_messages (topic, msg_key, payload, headers)
		VALUES ($1,$2,$3,$4)
	`
	headers := ev.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	_, err := db.Exec(ctx, q, ev.Topic, ev.Key, ev.Payload, headers)
	return err
}

// GetByID loads an intent owned by merchantID. Another merchant's intent
// yields ErrPaymentIntentNotFound, the same as a missing id.
func (r *Repo) GetByID(ctx context.Context, merchantID, id uuid.UUID) (domain.PaymentIntent, error) {
	const q = `SELECT ` + intentColumns + ` FROM payment_intents WHERE id = $1 AND merchant_id = $2`
	var p domain.PaymentIntent
	err := pgtenant.WithMerchant(ctx, r.pool, merchantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		var scanErr error
		p, scanErr = scanIntent(tx.QueryRow(ctx, q, id, merchantID))
		return scanErr
	})
	if err != nil {
		return domain.PaymentIntent{}, err
	}
	return p, nil
}

// ListByMerchant returns the merchant's intents, newest first.
func (r *Repo) ListByMerchant(ctx context.Context, merchantID uuid.UUID, limit int) ([]domain.PaymentIntent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	const q = `
		SELECT ` + intentColumns + `
		FROM payment_intents
		WHERE merchant_id = $1
		ORDER BY created_at DESC
		LIMIT $2
	`
	var out []domain.PaymentIntent
	err := pgtenant.WithMerchant(ctx, r.pool, merchantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, queryErr := tx.Query(ctx, q, merchantID, limit)
		if queryErr != nil {
			return queryErr
		}
		defer rows.Close()
		for rows.Next() {
			p, scanErr := scanIntent(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func scanIntent(row pgx.Row) (domain.PaymentIntent, error) {
	var p domain.PaymentIntent
	var status, currency string
	var amount int64
	var failureCode *string
	if err := row.Scan(&p.ID, &p.MerchantID, &amount, &currency, &status, &p.CardToken, &p.Description,
		&p.CreatedAt, &p.AuthorizedAt, &p.CapturedAt, &failureCode, &p.Version); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.PaymentIntent{}, domain.ErrPaymentIntentNotFound
		}
		return domain.PaymentIntent{}, err
	}
	p.Status = domain.PaymentIntentStatus(status)
	if failureCode != nil {
		p.FailureCode = domain.FailureCode(*failureCode)
	}
	money, err := domain.NewMoney(amount, currency)
	if err != nil {
		return domain.PaymentIntent{}, fmt.Errorf("scan money: %w", err)
	}
	p.Amount = money
	return p, nil
}

// ---------- Outbox: relay worker (stub) ----------

// PullUnpublished returns up to `limit` unpublished messages in FIFO order.
// Rows of one transaction share created_at, so seq orders them. It implements kafkarelay.Source. It runs without a merchant on purpose: the
// relay drains every tenant's outbox as iris_worker, and outbox_messages has
// no merchant_id and no RLS policy.
func (r *Repo) PullUnpublished(ctx context.Context, limit int) ([]kafkarelay.PendingMessage, error) {
	const q = `
		SELECT id, topic, msg_key, payload, headers
		FROM outbox_messages
		WHERE published_at IS NULL
		ORDER BY created_at, seq
		LIMIT $1
	`
	rows, err := r.pool.Query(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kafkarelay.PendingMessage
	for rows.Next() {
		var pm kafkarelay.PendingMessage
		var headers map[string]string
		if err := rows.Scan(&pm.ID, &pm.Topic, &pm.Key, &pm.Payload, &headers); err != nil {
			return nil, err
		}
		pm.Headers = headers
		out = append(out, pm)
	}
	return out, rows.Err()
}

// ---------- Idempotency store ----------

// IdempotencyStore is the Postgres store of the HTTP idempotency middleware.
//
// A key is reserved by a row whose response_status is reservedResponseStatus,
// inserted before the handler runs, with the holder's lease_token and the
// lease start in created_at. Completing the request writes the response on
// that row; releasing it deletes the row. Both match the lease_token, so a
// holder whose lease was taken over (idempotency.LeaseTTL) settles nothing.
// Every statement runs inside pgtenant.WithMerchant, because
// idempotency_records has forced row-level security.
//
// Lease age is measured with the store's clock on both ends (created_at is
// written from it, and the takeover cutoff is computed from it), so replicas
// must keep their clocks within a few seconds of each other: the margin of
// LeaseTTL over the request timeout absorbs that skew. Fencing does not
// depend on clocks: it compares tokens.
type IdempotencyStore struct {
	pool  *pgxpool.Pool
	clock application.Clock
}

// NewIdempotencyStore returns an IdempotencyStore on pool, on the system
// clock.
func NewIdempotencyStore(pool *pgxpool.Pool) *IdempotencyStore {
	return NewIdempotencyStoreWithClock(pool, application.SystemClock{})
}

// NewIdempotencyStoreWithClock returns an IdempotencyStore on pool that
// measures lease age with clock. A nil clock falls back to the system clock.
func NewIdempotencyStoreWithClock(pool *pgxpool.Pool, clock application.Clock) *IdempotencyStore {
	if clock == nil {
		clock = application.SystemClock{}
	}
	return &IdempotencyStore{pool: pool, clock: clock}
}

// reservedResponseStatus is the response_status of a reservation: a key
// claimed by a request whose response is not stored yet. HTTP statuses start
// at 100, so no stored response has it.
const reservedResponseStatus = 0

// reserveAttempts bounds how often Reserve claims the key again when the row
// it collided with was released before Reserve could read it.
const reserveAttempts = 3

// errReservationContended is returned when the key was released and claimed
// again by other requests on every attempt.
var errReservationContended = errors.New("idempotency key kept changing hands during reservation")

// errNoReservation is returned by Complete when the key holds no reservation
// under the caller's lease, so a stored response, or the reservation of the
// request that took the lease over, is never overwritten.
var errNoReservation = errors.New("idempotency key holds no reservation under this lease")

// Reserve claims (merchantID, scope, key) under lease, or returns the record
// already stored for it. Records are never shared across merchants.
//
// Each attempt runs up to three statements in one transaction, under READ
// COMMITTED (the default WithMerchant keeps), where each statement takes a new
// snapshot:
//
//  1. INSERT ... ON CONFLICT DO NOTHING waits for a concurrent, uncommitted
//     insert of the same key, so of several racing callers exactly one
//     inserts.
//  2. Otherwise a conditional UPDATE takes over a reservation older than
//     idempotency.LeaseTTL with the same request hash. Racing takeovers queue
//     on the row lock; after the first commits, Postgres re-checks the WHERE
//     clause on the new row version, whose created_at is no longer stale, so
//     exactly one takes the lease. A completed record never matches. The
//     UPDATE locks no row it does not match, so replays and in-progress
//     answers take no lock.
//  3. Otherwise the SELECT reads the row the first two collided with. If that
//     row was released in between, the key is free again and Reserve claims
//     it again.
func (s *IdempotencyStore) Reserve(ctx context.Context, merchantID uuid.UUID, scope, key string, lease uuid.UUID, requestHash []byte) (*idempotency.Record, error) {
	const insertQ = `
		INSERT INTO idempotency_records (merchant_id, scope, key, request_hash, response_status, response_body, created_at, lease_token)
		VALUES ($1, $2, $3, $4, $5, '', $6, $7)
		ON CONFLICT (merchant_id, scope, key) DO NOTHING
	`
	const takeoverQ = `
		UPDATE idempotency_records
		SET created_at = $6, lease_token = $7
		WHERE merchant_id = $1 AND scope = $2 AND key = $3 AND request_hash = $4
		  AND response_status = $5 AND created_at <= $8
	`
	var existing *idempotency.Record
	err := pgtenant.WithMerchant(ctx, s.pool, merchantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		for range reserveAttempts {
			now := s.clock.Now()
			tag, err := tx.Exec(ctx, insertQ, merchantID, scope, key, requestHash, reservedResponseStatus, now, lease)
			if err != nil {
				return fmt.Errorf("insert idempotency reservation: %w", err)
			}
			if tag.RowsAffected() == 1 {
				return nil
			}
			staleBefore := now.Add(-idempotency.LeaseTTL)
			tag, err = tx.Exec(ctx, takeoverQ, merchantID, scope, key, requestHash, reservedResponseStatus, now, lease, staleBefore)
			if err != nil {
				return fmt.Errorf("take over idempotency reservation: %w", err)
			}
			if tag.RowsAffected() == 1 {
				return nil
			}
			rec, err := selectIdempotencyRecord(ctx, tx, merchantID, scope, key)
			if errors.Is(err, pgx.ErrNoRows) {
				continue // released between the two statements: claim it again
			}
			if err != nil {
				return err
			}
			existing = rec
			return nil
		}
		return errReservationContended
	})
	if err != nil {
		return nil, err
	}
	return existing, nil
}

func selectIdempotencyRecord(ctx context.Context, db DBTX, merchantID uuid.UUID, scope, key string) (*idempotency.Record, error) {
	const q = `
		SELECT request_hash, response_status, response_body
		FROM idempotency_records
		WHERE merchant_id = $1 AND scope = $2 AND key = $3
	`
	var rec idempotency.Record
	err := db.QueryRow(ctx, q, merchantID, scope, key).Scan(&rec.RequestHash, &rec.ResponseStatus, &rec.ResponseBody)
	if err != nil {
		return nil, fmt.Errorf("read idempotency record: %w", err)
	}
	rec.InProgress = rec.ResponseStatus == reservedResponseStatus
	return &rec, nil
}

// Complete stores the response on the reservation of (merchantID, scope,
// key) held under lease. It returns errNoReservation when the key holds no
// reservation under lease: it was completed, released, or taken over. A
// concurrent takeover and Complete serialize on the row lock, and whichever
// commits second matches no row.
func (s *IdempotencyStore) Complete(ctx context.Context, merchantID uuid.UUID, scope, key string, lease uuid.UUID, status int, body []byte) error {
	const q = `
		UPDATE idempotency_records
		SET response_status = $4, response_body = $5
		WHERE merchant_id = $1 AND scope = $2 AND key = $3 AND response_status = $6 AND lease_token = $7
	`
	// response_body is NOT NULL, and pgx sends a nil slice as NULL.
	if body == nil {
		body = []byte{}
	}
	return pgtenant.WithMerchant(ctx, s.pool, merchantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, q, merchantID, scope, key, status, body, reservedResponseStatus, lease)
		if err != nil {
			return fmt.Errorf("complete idempotency record: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return errNoReservation
		}
		return nil
	})
}

// Release deletes the reservation of (merchantID, scope, key) held under
// lease. A completed record, a reservation under another lease (it was taken
// over), or a key with no record, is left as it is.
func (s *IdempotencyStore) Release(ctx context.Context, merchantID uuid.UUID, scope, key string, lease uuid.UUID) error {
	const q = `
		DELETE FROM idempotency_records
		WHERE merchant_id = $1 AND scope = $2 AND key = $3 AND response_status = $4 AND lease_token = $5
	`
	return pgtenant.WithMerchant(ctx, s.pool, merchantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, q, merchantID, scope, key, reservedResponseStatus, lease); err != nil {
			return fmt.Errorf("release idempotency reservation: %w", err)
		}
		return nil
	})
}

// ---------- Migrations ----------

//go:embed migrations/*.sql
var migrationsFS embed.FS

// MigrateEmbedded applies this context's migrations in name order, once each.
func MigrateEmbedded(ctx context.Context, db DBTX) error {
	if _, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return fmt.Errorf("init schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("read embedded: %w", err)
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

// SinceEpoch returns t as Unix seconds, an explicit helper for time travel in tests.
func SinceEpoch(t time.Time) int64 { return t.Unix() }
