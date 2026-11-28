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
