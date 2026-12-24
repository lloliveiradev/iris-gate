package application

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Audit actions of platform merchant lifecycle transitions (to-be section 4.5).
// The audit entity type reuses MerchantEntityType.
const (
	// ActionMerchantApproved is appended when the platform approves a pending merchant.
	ActionMerchantApproved = "merchant.approved"
	// ActionMerchantSuspended is appended when the platform suspends an active merchant.
	ActionMerchantSuspended = "merchant.suspended"
	// ActionMerchantReactivated is appended when the platform reactivates a suspended merchant.
	ActionMerchantReactivated = "merchant.reactivated"
)

// MaxSuspendReasonRunes matches SuspendMerchantRequest.reason maxLength in
// libs/contracts/http/identity.openapi.yaml.
const MaxSuspendReasonRunes = 500

// PlatformMerchantTransitionStore reads and updates one merchant inside an
// open READ COMMITTED transaction. Call LockByID first: UpdateStatus relies
// on the row lock it takes.
type PlatformMerchantTransitionStore interface {
	// LockByID locks the merchant row until the transaction ends (SELECT ...
	// FOR NO KEY UPDATE) and returns it as last committed. FOR NO KEY UPDATE
	// blocks concurrent status changes without blocking foreign key checks
	// (FOR KEY SHARE) from payment and session inserts. A missing id answers
	// domain.ErrMerchantNotFound.
	LockByID(ctx context.Context, id uuid.UUID) (domain.Merchant, error)
	// UpdateStatus writes status, approved_at and updated_at for the locked
	// merchant and returns the updated row. It fails if the update does not
	// affect exactly one row.
	UpdateStatus(ctx context.Context, m domain.Merchant) (domain.Merchant, error)
}

// PlatformMerchantTransitionTx is the work of one platform merchant status
// transition. Raw is the open READ COMMITTED transaction AuditLog.Append
// requires, so the merchant update and the audit row commit or roll back
// together.
type PlatformMerchantTransitionTx struct {
	Merchants PlatformMerchantTransitionStore
	Raw       Tx
}

// PlatformMerchantTransitionTransactor runs fn in one READ COMMITTED
// database transaction. It commits when fn returns nil and rolls back
// otherwise.
//
// Lock order:
//  1. the merchants row (LockByID, SELECT ... FOR NO KEY UPDATE);
//  2. the audit chain lock (AuditLog.Append), always last.
type PlatformMerchantTransitionTransactor interface {
	InPlatformMerchantTransitionTx(
		ctx context.Context,
		fn func(ctx context.Context, tx PlatformMerchantTransitionTx) error,
	) error
}

type platformMerchantTransitioner struct {
	tx    PlatformMerchantTransitionTransactor
	audit AuditLog
	ids   IDGen
	clock Clock
}

type platformMerchantTransitionSpec struct {
	principal       domain.Principal
	merchantID      uuid.UUID
	action          string
	apply           func(m *domain.Merchant, at time.Time) error
	normalizeReason func() (string, error)
}

func (tr platformMerchantTransitioner) execute(
	ctx context.Context,
	spec platformMerchantTransitionSpec,
) (domain.Merchant, error) {
	acted, err := platformMerchantCallerOf(spec.principal)
	if err != nil {
		return domain.Merchant{}, err
	}
	if spec.merchantID == uuid.Nil {
		return domain.Merchant{}, fmt.Errorf("%w: merchant_id required", domain.ErrValidation)
	}
	var reason string
	if spec.normalizeReason != nil {
		reason, err = spec.normalizeReason()
		if err != nil {
			return domain.Merchant{}, err
		}
	}
	// Postgres timestamptz stores microsecond precision, so truncate once here
	// before applying it to the aggregate and audit event; otherwise the
	// returned merchant would keep sub-microsecond nanoseconds that Postgres
	// drops on write.
	now := tr.clock.Now().UTC().Truncate(time.Microsecond)
	var updated domain.Merchant
	err = tr.tx.InPlatformMerchantTransitionTx(ctx, func(ctx context.Context, tx PlatformMerchantTransitionTx) error {
		locked, err := tx.Merchants.LockByID(ctx, spec.merchantID)
		if err != nil {
			return err
		}
		if locked.ID != spec.merchantID {
			return domain.ErrMerchantNotFound
		}
		previousStatus := locked.Status
		if err := spec.apply(&locked, now); err != nil {
			return err
		}
		stored, err := tx.Merchants.UpdateStatus(ctx, locked)
		if err != nil {
			return err
		}
		data := map[string]any{
			"previous_status": string(previousStatus),
			"status":          string(stored.Status),
		}
		if reason != "" {
			data["reason"] = reason
		}
		merchantID := stored.ID
		event, err := domain.NewAuditEvent(
			tr.ids.NewUUID(),
			&merchantID,
			spec.action,
			MerchantEntityType,
			stored.ID.String(),
			acted,
			data,
			now,
		)
		if err != nil {
			return err
		}
		if _, err := tr.audit.Append(ctx, tx.Raw, event); err != nil {
			return fmt.Errorf("audit %s: %w", spec.action, err)
		}
		updated = stored
		return nil
	})
	if err != nil {
		return domain.Merchant{}, err
	}
	return updated, nil
}

// platformMerchantCallerOf accepts only a platform staff user holding
// merchants.manage (defense in depth behind the route). Anyone else answers
// ErrInsufficientRole before any database read.
func platformMerchantCallerOf(p domain.Principal) (actor.Actor, error) {
	if !p.IsPlatform() || p.ID == uuid.Nil {
		return actor.Actor{}, fmt.Errorf("%w: not a platform user", ErrInsufficientRole)
	}
	if !p.Can(domain.PermPlatformMerchantsManage) {
		return actor.Actor{}, fmt.Errorf("%w: missing %s", ErrInsufficientRole, domain.PermPlatformMerchantsManage)
	}
	acted, err := p.Actor()
	if err != nil {
		return actor.Actor{}, fmt.Errorf("%w: actor: %w", domain.ErrValidation, err)
	}
	return acted, nil
}

// normalizeSuspendReason validates and normalizes the optional suspend reason
// (owner decision 18). CRLF line endings (\r\n) are normalized to \n before
// validation; invalid UTF-8 or any remaining control character other than
// newline and tab (including a lone \r) answers domain.ErrValidation without
// echoing the raw text. The normalized value is trimmed, truncated to
// MaxSuspendReasonRunes runes without splitting a multi-byte UTF-8 sequence,
// and trimmed of any trailing whitespace exposed by truncation.
func normalizeSuspendReason(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("%w: suspend reason must be valid UTF-8", domain.ErrValidation)
	}
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	for _, r := range normalized {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return "", fmt.Errorf("%w: suspend reason contains control characters", domain.ErrValidation)
		}
	}
	trimmed := strings.TrimSpace(normalized)
	if trimmed == "" {
		return "", nil
	}
	return strings.TrimRightFunc(truncateRunes(trimmed, MaxSuspendReasonRunes), unicode.IsSpace), nil
}

func truncateRunes(s string, maxRunes int) string {
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}
