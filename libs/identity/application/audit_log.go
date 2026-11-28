package application

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Audit log listing bounds, the default and maximum of the limit parameter in
// libs/contracts/http/identity.openapi.yaml.
const (
	// DefaultAuditListLimit is the page size when AuditListFilter.Limit is not set.
	DefaultAuditListLimit = 25
	// MaxAuditListLimit caps AuditListFilter.Limit.
	MaxAuditListLimit = 100
)

var (
	// ErrAuditTxRequired is returned by AuditLog.Append when it is not handed
	// an open transaction of its own adapter (a pool, nil, another driver's
	// transaction). The audit row must commit or roll back with the change it
	// describes, so there is no fallback to a separate write.
	ErrAuditTxRequired = errors.New("audit log append needs the caller's transaction")
	// ErrAuditIsolation is returned by AuditLog.Append when the caller's
	// transaction is not READ COMMITTED: under a snapshot taken before the
	// chain lock, the writer would read a stale chain tail and fork the chain.
	ErrAuditIsolation = errors.New("audit log append needs a read committed transaction")
)

// Tx is the caller's open database transaction, the one that carries the
// change being audited. The application layer only passes it through; each
// AuditLog adapter accepts its own transaction type and answers
// ErrAuditTxRequired for anything else.
type Tx any

// AuditCursor marks a position in the (occurred_at DESC, id DESC) listing of
// audit_events. ListByMerchant returns events strictly after this position.
type AuditCursor struct {
	OccurredAt time.Time
	ID         uuid.UUID
}

// AuditListFilter narrows AuditLog.ListByMerchant.
type AuditListFilter struct {
	// Action, when set, keeps only events with exactly this action.
	Action string
	// After, when set, keeps only events strictly older than this position in
	// (occurred_at DESC, id DESC) order.
	After *AuditCursor
	// Limit is the maximum number of events; zero or less means
	// DefaultAuditListLimit, and it is capped at MaxAuditListLimit.
	Limit int
	// PeekNext asks ListByMerchant to fetch one row beyond EffectiveLimit so
	// the caller can tell whether another page exists without capping the
	// extra row at MaxAuditListLimit.
	PeekNext bool
}

// EffectiveLimit returns Limit with the default and the cap applied.
func (f AuditListFilter) EffectiveLimit() int {
	switch {
	case f.Limit <= 0:
		return DefaultAuditListLimit
	case f.Limit > MaxAuditListLimit:
		return MaxAuditListLimit
	default:
		return f.Limit
	}
}

// FetchLimit returns the row count ListByMerchant should request from storage:
// EffectiveLimit, or EffectiveLimit+1 when PeekNext is set.
func (f AuditListFilter) FetchLimit() int {
	n := f.EffectiveLimit()
	if f.PeekNext {
		return n + 1
	}
	return n
}

// AuditLog is the append-only, hash-chained audit log (to-be sections 4.5 and
// 8.1). audit_events has no row-level security (phase 08 plan section 2,
// Option B): merchant and platform events share one chain and one table.
type AuditLog interface {
	// Append links event to the tail of the chain and inserts it inside tx,
	// the caller's transaction, so the event commits or rolls back with the
	// change it describes. Call it after the change has taken its row locks:
	// Append then takes the transaction-scoped chain lock, which it holds
	// until tx ends. Append sanitizes event.Data (a denylisted key answers
	// domain.ErrAuditDataSensitiveKey) and returns the event as stored, with
	// PrevHash and Hash set.
	Append(ctx context.Context, tx Tx, event domain.AuditEvent) (domain.AuditEvent, error)
	// ListByMerchant returns the merchant's events, newest first (occurred_at,
	// then id as a tiebreaker). Platform events, whose merchant id is nil,
	// are never returned.
	ListByMerchant(ctx context.Context, merchantID uuid.UUID, filter AuditListFilter) ([]domain.AuditEvent, error)
}
