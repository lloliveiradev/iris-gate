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
	credentialPublicHTTPWebURL    = "http://app.example.test"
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
		name        string
		env         map[string]string
		want        string
		wantDefault bool
		wantErr     error
	}{
		{
			name:        "default points at local dashboard and is flagged",
			want:        credentialDefaultPublicWebURL,
			wantDefault: true,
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
			name: "http localhost accepted",
			env:  map[string]string{config.EnvPublicWebURL: "http://localhost:3000"},
			want: "http://localhost:3000",
		},
		{
			name: "http trailing-dot localhost accepted as fqdn loopback",
			env:  map[string]string{config.EnvPublicWebURL: "http://localhost.:3000"},
			want: "http://localhost.:3000",
		},
		{
			name: "http uppercase LOCALHOST accepted case-insensitively",
			env:  map[string]string{config.EnvPublicWebURL: "http://LOCALHOST:3000"},
			want: "http://LOCALHOST:3000",
		},
		{
			name: "http subdomain of localhost accepted",
			env:  map[string]string{config.EnvPublicWebURL: "http://app.localhost:3000"},
			want: "http://app.localhost:3000",
		},
		{
			name: "http nested subdomain of localhost accepted",
			env:  map[string]string{config.EnvPublicWebURL: "http://a.b.localhost:3000"},
			want: "http://a.b.localhost:3000",
		},
		{
			name: "http 127.0.0.1 accepted",
			env:  map[string]string{config.EnvPublicWebURL: "http://127.0.0.1:3000"},
			want: "http://127.0.0.1:3000",
		},
		{
			name: "http 127.255.255.254 accepted",
			env:  map[string]string{config.EnvPublicWebURL: "http://127.255.255.254:3000"},
			want: "http://127.255.255.254:3000",
		},
		{
			name: "http ipv6 loopback accepted",
			env:  map[string]string{config.EnvPublicWebURL: "http://[::1]:3000"},
			want: "http://[::1]:3000",
		},
		{
			name: "http ipv4-mapped ipv6 loopback accepted because netip unmaps 4-in-6",
			env:  map[string]string{config.EnvPublicWebURL: "http://[::ffff:127.0.0.1]:3000"},
			want: "http://[::ffff:127.0.0.1]:3000",
		},
		{
			name:    "http zoned ipv6 loopback refused",
			env:     map[string]string{config.EnvPublicWebURL: "http://[::1%25eth0]:3000"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "http unspecified 0.0.0.0 refused",
			env:     map[string]string{config.EnvPublicWebURL: "http://0.0.0.0:3000"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "http decimal integer loopback 2130706433 refused",
			env:     map[string]string{config.EnvPublicWebURL: "http://2130706433:3000"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "http hex integer loopback 0x7f000001 refused",
			env:     map[string]string{config.EnvPublicWebURL: "http://0x7f000001:3000"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "http on public host refused",
			env:     map[string]string{config.EnvPublicWebURL: credentialPublicHTTPWebURL},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "http localhost look-alike refused",
			env:     map[string]string{config.EnvPublicWebURL: "http://localhost.example.com"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "http loopback ip look-alike refused",
			env:     map[string]string{config.EnvPublicWebURL: "http://127.0.0.1.example.com"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "http bare dot localhost refused",
			env:     map[string]string{config.EnvPublicWebURL: "http://.localhost:3000"},
			wantErr: config.ErrInvalidPublicWebURL,
		},
		{
			name:    "http empty label subdomain a..localhost refused",
			env:     map[string]string{config.EnvPublicWebURL: "http://a..localhost:3000"},
			wantErr: config.ErrInvalidPublicWebURL,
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
				for _, val := range tt.env {
					if val != "" && strings.Contains(err.Error(), val) {
						t.Fatalf("error echoed env value %q: %q", val, err.Error())
					}
				}
				if strings.Contains(err.Error(), "secret-userinfo") {
					t.Fatalf("error echoed userinfo secret: %q", err.Error())
				}
				return
			}
			if cfg.PublicWebURL != tt.want {
				t.Errorf("PublicWebURL = %q, want %q", cfg.PublicWebURL, tt.want)
			}
			if cfg.PublicWebURLIsDefault != tt.wantDefault {
				t.Errorf("PublicWebURLIsDefault = %v, want %v", cfg.PublicWebURLIsDefault, tt.wantDefault)
			}
		})
	}
}
