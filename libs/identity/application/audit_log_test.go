package application_test

import (
	"testing"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

func TestAuditListFilter_EffectiveLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		limit int
		want  int
	}{
		{"unset", 0, application.DefaultAuditListLimit},
		{"negative", -1, application.DefaultAuditListLimit},
		{"one", 1, 1},
		{"at the cap", application.MaxAuditListLimit, application.MaxAuditListLimit},
		{"above the cap", application.MaxAuditListLimit + 1, application.MaxAuditListLimit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := (application.AuditListFilter{Limit: tt.limit}).EffectiveLimit(); got != tt.want {
				t.Errorf("EffectiveLimit() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestAuditListFilter_FetchLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		filter application.AuditListFilter
		want   int
	}{
		{"default without peek", application.AuditListFilter{}, application.DefaultAuditListLimit},
		{"default with peek", application.AuditListFilter{PeekNext: true}, application.DefaultAuditListLimit + 1},
		{"cap without peek", application.AuditListFilter{Limit: application.MaxAuditListLimit}, application.MaxAuditListLimit},
		{"cap with peek", application.AuditListFilter{Limit: application.MaxAuditListLimit, PeekNext: true}, application.MaxAuditListLimit + 1},
		{"above cap with peek", application.AuditListFilter{Limit: application.MaxAuditListLimit + 10, PeekNext: true}, application.MaxAuditListLimit + 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.filter.FetchLimit(); got != tt.want {
				t.Errorf("FetchLimit() = %d, want %d", got, tt.want)
			}
		})
	}
}
