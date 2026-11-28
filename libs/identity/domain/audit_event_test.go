package domain_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

const (
	fixtureAction     = "api_key.created"
	fixtureEntityType = "api_key"
	fixtureRequestID  = "req-fixture"
)

// auditEventArgs are the NewAuditEvent arguments a test case changes.
type auditEventArgs struct {
	id         uuid.UUID
	merchantID *uuid.UUID
	action     string
	entityType string
	entityID   string
	by         actor.Actor
}

func validAuditEventArgs() auditEventArgs {
	merchantID := uuid.New()
	return auditEventArgs{
		id:         uuid.New(),
		merchantID: &merchantID,
		action:     fixtureAction,
		entityType: fixtureEntityType,
		entityID:   uuid.NewString(),
		by:         actor.Actor{Type: actor.TypeUser, ID: uuid.NewString(), RequestID: fixtureRequestID},
	}
}

func newAuditEvent(id uuid.UUID, a auditEventArgs, data map[string]any) (domain.AuditEvent, error) {
	return domain.NewAuditEvent(id, a.merchantID, a.action, a.entityType, a.entityID, a.by, data, fixtureNow)
}

func TestNewAuditEvent(t *testing.T) {
	t.Parallel()

	args := validAuditEventArgs()
	id := args.id
	data := map[string]any{"kind": "secret"}
	e, err := newAuditEvent(id, args, data)
	if err != nil {
		t.Fatalf("NewAuditEvent err = %v", err)
	}
	if e.ID != id || e.MerchantID != args.merchantID || e.Action != args.action || e.EntityType != args.entityType ||
		e.EntityID != args.entityID || e.Actor != args.by || e.Data["kind"] != "secret" || !e.OccurredAt.Equal(fixtureNow) {
		t.Errorf("audit event = %+v", e)
	}
	if e.PrevHash != nil || e.Hash != nil {
		t.Errorf("new event is chained: prev_hash %x, hash %x", e.PrevHash, e.Hash)
	}

	args.merchantID = nil
	args.by = actor.Actor{Type: actor.TypeSystem, ID: "irisctl"}
	if _, err := newAuditEvent(id, args, nil); err != nil {
		t.Errorf("platform-wide event by a system actor: err = %v", err)
	}
}

func TestNewAuditEvent_Invalid(t *testing.T) {
	t.Parallel()

	nilMerchant := uuid.Nil
	tests := []struct {
		name   string
		mutate func(*auditEventArgs)
	}{
		{"nil id", func(a *auditEventArgs) { a.id = uuid.Nil }},
		{"nil merchant id", func(a *auditEventArgs) { a.merchantID = &nilMerchant }},
		{"no action", func(a *auditEventArgs) { a.action = "" }},
		{"no entity type", func(a *auditEventArgs) { a.entityType = "" }},
		{"no entity id", func(a *auditEventArgs) { a.entityID = "" }},
		{"unknown actor type", func(a *auditEventArgs) { a.by.Type = "robot" }},
		{"no actor id", func(a *auditEventArgs) { a.by.ID = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			args := validAuditEventArgs()
			tt.mutate(&args)
			if _, err := newAuditEvent(args.id, args, nil); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}
