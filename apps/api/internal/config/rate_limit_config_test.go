package config_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/iris-gate/iris-gate/apps/api/internal/config"
)

func TestLoad_RateLimits(t *testing.T) {
	tests := []struct {
		name       string
		env        map[string]string
		wantLogin  int
		wantSignUp int
		wantErrEnv string
	}{
		{name: "defaults", wantLogin: 10, wantSignUp: 5},
		{
			name:      "configured",
			env:       map[string]string{config.EnvRateLimitLoginPerMin: "30", config.EnvRateLimitSignUpPerMin: " 7 "},
			wantLogin: 30, wantSignUp: 7,
		},
		{name: "login zero", env: map[string]string{config.EnvRateLimitLoginPerMin: "0"}, wantErrEnv: config.EnvRateLimitLoginPerMin},
		{name: "login empty", env: map[string]string{config.EnvRateLimitLoginPerMin: ""}, wantErrEnv: config.EnvRateLimitLoginPerMin},
		{name: "signup negative", env: map[string]string{config.EnvRateLimitSignUpPerMin: "-1"}, wantErrEnv: config.EnvRateLimitSignUpPerMin},
		{name: "signup not a number", env: map[string]string{config.EnvRateLimitSignUpPerMin: "ten"}, wantErrEnv: config.EnvRateLimitSignUpPerMin},
		{name: "above the maximum", env: map[string]string{config.EnvRateLimitLoginPerMin: "10001"}, wantErrEnv: config.EnvRateLimitLoginPerMin},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, tt.env)

			cfg, err := config.Load()

			if tt.wantErrEnv != "" {
				if !errors.Is(err, config.ErrInvalidRateLimit) || !strings.Contains(err.Error(), tt.wantErrEnv) {
					t.Fatalf("err = %v, want ErrInvalidRateLimit naming %s", err, tt.wantErrEnv)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.LoginPerMinute != tt.wantLogin || cfg.SignUpPerMinute != tt.wantSignUp {
				t.Fatalf("limits = %d and %d, want %d and %d", cfg.LoginPerMinute, cfg.SignUpPerMinute, tt.wantLogin, tt.wantSignUp)
			}
		})
	}
}
