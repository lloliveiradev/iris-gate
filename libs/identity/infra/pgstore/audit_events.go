package pgstore

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// readCommitted is how current_setting('transaction_isolation') names READ
// COMMITTED, the only isolation level Append accepts.
const readCommitted = "read committed"

const auditEventColumns = `id, merchant_id, action, entity_type, entity_id, actor_type, actor_id, request_id, data, prev_hash, hash, occurred_at`

// Chain statements. The lock key is a constant every writer shares, so all
// appends in the database serialize on it; the transaction-scoped lock is
// released when the caller's transaction commits or rolls back.
const (
	lockAuditChainSQL = `SELECT pg_advisory_xact_lock(hashtext('audit_events_chain'))`
	// auditChainTailSQL finds the rows no other row points back to. The chain
	// is ordered by prev_hash -> hash links, never by id (a random UUID) or
	// occurred_at (set by the caller before it waited for the lock). A valid
	// chain has exactly one tail; LIMIT 2 is enough to see a fork.
	auditChainTailSQL = `
		SELECT a.hash FROM audit_events a
		 WHERE NOT EXISTS (SELECT 1 FROM audit_events b WHERE b.prev_hash = a.hash)
		 LIMIT 2`
	auditChainExistsSQL = `SELECT EXISTS (SELECT 1 FROM audit_events)`
	// normalizeJSONSQL renders JSON as Postgres stores it in a JSONB column, so
	// the hash covers the same numbers a later read gets back.
	normalizeJSONSQL = `SELECT $1::text::jsonb::text`
)

// AuditEventsRepo implements application.AuditLog on the audit_events table.
// The table has no row-level security (Option B): merchant and platform
// events are inserted and read as iris_app.
type AuditEventsRepo struct{ db DBTX }

// NewAuditEventsRepo returns an AuditEventsRepo whose reads run on db, a pool
// or a transaction. Append always runs on the transaction it is handed.
func NewAuditEventsRepo(db DBTX) *AuditEventsRepo { return &AuditEventsRepo{db: db} }

// Append implements application.AuditLog.Append. tx must be an open pgx.Tx at
// READ COMMITTED, so every statement after the chain lock sees the rows the
// previous lock holder committed. The event is validated and its data
// sanitized and normalized before the chain lock, so a malformed event never
// waits for it and the lock is held only for the tail read, the hash and the
// insert. Order inside tx: the caller's row locks (taken before Append), then
// the chain lock, then the tail read and the insert.
func (r *AuditEventsRepo) Append(ctx context.Context, tx application.Tx, event domain.AuditEvent) (domain.AuditEvent, error) {
	if err := event.Validate(); err != nil {
		return domain.AuditEvent{}, fmt.Errorf("validate audit event: %w", err)
	}
	pgTx, ok := tx.(pgx.Tx)
	if !ok {
		return domain.AuditEvent{}, application.ErrAuditTxRequired
	}
	if err := requireReadCommitted(ctx, pgTx); err != nil {
		return domain.AuditEvent{}, err
	}
	data, err := normalizeAuditData(ctx, pgTx, event.Data)
	if err != nil {
		return domain.AuditEvent{}, err
	}
	event.Data = data

	if _, err := pgTx.Exec(ctx, lockAuditChainSQL); err != nil {
		return domain.AuditEvent{}, fmt.Errorf("lock audit chain: %w", err)
	}
	prevHash, err := auditChainTail(ctx, pgTx)
	if err != nil {
		return domain.AuditEvent{}, err
	}
	chained, err := event.Chain(prevHash)
	if err != nil {
		return domain.AuditEvent{}, fmt.Errorf("chain audit event: %w", err)
	}
	if err := insertAuditEvent(ctx, pgTx, chained); err != nil {
		return domain.AuditEvent{}, err
	}
	return chained, nil
}

func requireReadCommitted(ctx context.Context, tx pgx.Tx) error {
	var isolation string
	if err := tx.QueryRow(ctx, `SELECT current_setting('transaction_isolation')`).Scan(&isolation); err != nil {
		return fmt.Errorf("read transaction isolation: %w", err)
	}
	if isolation != readCommitted {
		return fmt.Errorf("%w: got %s", application.ErrAuditIsolation, isolation)
	}
	return nil
}

// normalizeAuditData sanitizes data and returns it as Postgres would store it,
// as plain JSON values, so Chain under the chain lock only re-walks the keys.
func normalizeAuditData(ctx context.Context, tx pgx.Tx, data map[string]any) (map[string]any, error) {
	sanitized, err := domain.SanitizeAuditData(data)
	if err != nil {
		return nil, fmt.Errorf("sanitize audit data: %w", err)
	}
	canonical, err := domain.CanonicalAuditData(sanitized)
	if err != nil {
		return nil, err
	}
	var stored string
	if err := tx.QueryRow(ctx, normalizeJSONSQL, string(canonical)).Scan(&stored); err != nil {
		return nil, fmt.Errorf("normalize audit data: %w", err)
	}
	return domain.DecodeAuditData([]byte(stored))
}

// auditChainTail returns the hash of the last event, or the genesis hash when
// the log is empty. More than one tail, or none in a non-empty log, means the
// chain is already broken; Append refuses to extend it.
func auditChainTail(ctx context.Context, tx pgx.Tx) ([]byte, error) {
	rows, err := tx.Query(ctx, auditChainTailSQL)
	if err != nil {
		return nil, fmt.Errorf("query audit chain tail: %w", err)
	}
	tails, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return nil, fmt.Errorf("collect audit chain tail: %w", err)
	}
	switch len(tails) {
	case 1:
		return tails[0], nil
	case 0:
		var exists bool
		if err := tx.QueryRow(ctx, auditChainExistsSQL).Scan(&exists); err != nil {
			return nil, fmt.Errorf("check audit log: %w", err)
		}
		if exists {
			return nil, fmt.Errorf("%w: audit log has rows but no tail", domain.ErrAuditChainBroken)
		}
		return domain.GenesisAuditHash(), nil
	default:
		return nil, fmt.Errorf("%w: audit chain has more than one tail", domain.ErrAuditChainBroken)
	}
}

func insertAuditEvent(ctx context.Context, tx pgx.Tx, e domain.AuditEvent) error {
	data, err := domain.CanonicalAuditData(e.Data)
	if err != nil {
		return err
	}
	const q = `INSERT INTO audit_events (` + auditEventColumns + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::text::jsonb,$10,$11,$12)`
	_, err = tx.Exec(ctx, q,
		e.ID, e.MerchantID, e.Action, e.EntityType, e.EntityID,
		string(e.Actor.Type), e.Actor.ID, e.Actor.RequestID,
		string(data), e.PrevHash, e.Hash, e.OccurredAt)
	if err != nil {
		return fmt.Errorf("insert audit event: %w", err)
	}
	return nil
}

// ListByMerchant implements application.AuditLog.ListByMerchant. The
// merchant_id = $1 predicate never matches a platform row, whose merchant_id
// is NULL.
func (r *AuditEventsRepo) ListByMerchant(
	ctx context.Context,
	merchantID uuid.UUID,
	filter application.AuditListFilter,
) ([]domain.AuditEvent, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if filter.After != nil {
		const q = `SELECT ` + auditEventColumns + ` FROM audit_events
			WHERE merchant_id = $1
			  AND ($2::text = '' OR action = $2::text)
			  AND (occurred_at, id) < ($3, $4)
			ORDER BY occurred_at DESC, id DESC
			LIMIT $5`
		rows, err = r.db.Query(ctx, q, merchantID, filter.Action, filter.After.OccurredAt.UTC(), filter.After.ID, filter.FetchLimit())
	} else {
		const q = `SELECT ` + auditEventColumns + ` FROM audit_events
			WHERE merchant_id = $1 AND ($2::text = '' OR action = $2::text)
			ORDER BY occurred_at DESC, id DESC
			LIMIT $3`
		rows, err = r.db.Query(ctx, q, merchantID, filter.Action, filter.FetchLimit())
	}
	if err != nil {
		return nil, fmt.Errorf("query audit events: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.AuditEvent, error) {
		return scanAuditEvent(row)
	})
	if err != nil {
		return nil, fmt.Errorf("collect audit events: %w", err)
	}
	return events, nil
}

// scanAuditEvent reads a row selected with auditEventColumns. Its data is
// decoded as the hash input was, so domain.VerifyAuditChain can recompute it.
func scanAuditEvent(row pgx.Row) (domain.AuditEvent, error) {
	var e domain.AuditEvent
	var actorType string
	var data []byte
	err := row.Scan(&e.ID, &e.MerchantID, &e.Action, &e.EntityType, &e.EntityID,
		&actorType, &e.Actor.ID, &e.Actor.RequestID, &data, &e.PrevHash, &e.Hash, &e.OccurredAt)
	if err != nil {
		return domain.AuditEvent{}, fmt.Errorf("scan audit event: %w", err)
	}
	e.Actor.Type = actor.Type(actorType)
	e.OccurredAt = e.OccurredAt.UTC()
	if e.Data, err = domain.DecodeAuditData(data); err != nil {
		return domain.AuditEvent{}, fmt.Errorf("audit event %s: %w", e.ID, err)
	}
	return e, nil
}
