package config_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/iris-gate/iris-gate/apps/api/internal/config"
)

const (
	credentialDefaultPublicWebURL = "http://localhost:3000"
	credentialValidHTTPSWebURL    = "https://app.example.test"
	credentialTrailingSlashWebURL = "https://app.example.test/"
	credentialUserinfoWebURL      = "https://user:secret-userinfo@app.example.test"
)

func credentialResetEnv(t *testing.T, overrides map[string]string) {
	t.Helper()
	setEnv(t, nil)
	t.Setenv(config.EnvPublicWebURL, "")
	if err := os.Unsetenv(config.EnvPublicWebURL); err != nil {
		t.Fatal(err)
	}
	for k, v := range overrides {
		t.Setenv(k, v)
	}
}

func TestLoad_PublicWebURL(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    string
		wantErr error
	}{
		{
			name: "default points at local dashboard",
			want: credentialDefaultPublicWebURL,
		},
		{
			name: "https override accepted",
			env:  map[string]string{config.EnvPublicWebURL: credentialValidHTTPSWebURL},
			want: credentialValidHTTPSWebURL,
		},
		{
			name: "trailing slash is trimmed",
			env:  map[string]string{config.EnvPublicWebURL: "  " + credentialTrailingSlashWebURL + "  "},
			want: credentialValidHTTPSWebURL,
		},
		{
			name:    "empty fails",
			env:     map[string]string{config.EnvPublicWebURL: ""},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "non-http scheme fails",
			env:     map[string]string{config.EnvPublicWebURL: "javascript:alert(1)"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "missing host fails",
			env:     map[string]string{config.EnvPublicWebURL: "https:///path"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "userinfo fails without echoing credentials",
			env:     map[string]string{config.EnvPublicWebURL: credentialUserinfoWebURL},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "query fails",
			env:     map[string]string{config.EnvPublicWebURL: credentialValidHTTPSWebURL + "?next=1"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "fragment fails",
			env:     map[string]string{config.EnvPublicWebURL: credentialValidHTTPSWebURL + "#frag"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "control character fails",
			env:     map[string]string{config.EnvPublicWebURL: credentialValidHTTPSWebURL + "\r\n"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			credentialResetEnv(t, tt.env)

			cfg, err := config.Load()
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				if strings.Contains(err.Error(), "secret-userinfo") {
					t.Fatalf("error echoed userinfo secret: %q", err.Error())
				}
				return
			}
			if cfg.PublicWebURL != tt.want {
				t.Errorf("PublicWebURL = %q, want %q", cfg.PublicWebURL, tt.want)
			}
		})
	}
}
