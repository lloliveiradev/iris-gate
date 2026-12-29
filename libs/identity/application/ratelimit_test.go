package application_test

import (
	"errors"
	"testing"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

func TestNewRateLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		requests     int
		window       time.Duration
		wantInterval time.Duration
		wantErr      error
	}{
		{name: "five per minute refill every twelve seconds", requests: 5, window: time.Minute, wantInterval: 12 * time.Second},
		{name: "one request per window", requests: 1, window: time.Hour, wantInterval: time.Hour},
		{name: "zero requests", requests: 0, window: time.Minute, wantErr: application.ErrInvalidRateLimit},
		{name: "negative requests", requests: -1, window: time.Minute, wantErr: application.ErrInvalidRateLimit},
		{name: "zero window", requests: 5, window: 0, wantErr: application.ErrInvalidRateLimit},
		{name: "negative window", requests: 5, window: -time.Second, wantErr: application.ErrInvalidRateLimit},
		{name: "refill below clock resolution", requests: 3, window: 2 * time.Nanosecond, wantErr: application.ErrInvalidRateLimit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			limit, err := application.NewRateLimit(tt.requests, tt.window)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				if !limit.IsZero() {
					t.Fatalf("limit = %+v, want the zero value on error", limit)
				}
				return
			}
			if limit.IsZero() || limit.Requests() != tt.requests || limit.RefillInterval() != tt.wantInterval {
				t.Fatalf("limit = %+v (interval %v), want %d requests and interval %v",
					limit, limit.RefillInterval(), tt.requests, tt.wantInterval)
			}
		})
	}
}
