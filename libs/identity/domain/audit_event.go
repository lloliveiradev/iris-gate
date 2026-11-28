package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// AuditEvent is one administrative action (keys, members, settings, merchant
// status, staff) in the append-only audit log (to-be section 4.5). It is
// written in the same transaction as the change it describes. Entity and
// actor ids are plain values with no foreign key: history outlives what it
// describes.
type AuditEvent struct {
	ID uuid.UUID
	// MerchantID is nil for a platform-wide action, such as a staff change.
	MerchantID *uuid.UUID
	// Action names what happened, for example api_key.created or member.role_changed.
	Action     string
	EntityType string
	EntityID   string
	Actor      actor.Actor
	// Data holds sanitized details of the action. It never carries secrets,
	// tokens, passwords or a raw email.
	Data map[string]any
	// PrevHash and Hash chain the event to the one before it. The audit log
	// writer sets them while it holds the chain lock; they are nil until then.
	PrevHash   []byte
	Hash       []byte
	OccurredAt time.Time
}

// NewAuditEvent validates its input and returns an event that is not chained
// yet. merchantID is nil for a platform-wide action.
func NewAuditEvent(
	id uuid.UUID,
	merchantID *uuid.UUID,
	action, entityType, entityID string,
	by actor.Actor,
	data map[string]any,
	now time.Time,
) (AuditEvent, error) {
	if err := requireID("id", id); err != nil {
		return AuditEvent{}, err
	}
	if merchantID != nil {
		if err := requireID("merchant_id", *merchantID); err != nil {
			return AuditEvent{}, err
		}
	}
	if err := requireText("action", action); err != nil {
		return AuditEvent{}, err
	}
	if err := requireText("entity_type", entityType); err != nil {
		return AuditEvent{}, err
	}
	if err := requireText("entity_id", entityID); err != nil {
		return AuditEvent{}, err
	}
	if _, err := actor.New(by.Type, by.ID, by.RequestID); err != nil {
		return AuditEvent{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	return AuditEvent{
		ID:         id,
		MerchantID: merchantID,
		Action:     action,
		EntityType: entityType,
		EntityID:   entityID,
		Actor:      by,
		Data:       data,
		OccurredAt: now,
	}, nil
}
