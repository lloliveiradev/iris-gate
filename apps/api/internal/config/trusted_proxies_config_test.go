package config_test

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/iris-gate/iris-gate/apps/api/internal/config"
)

func TestLoad_TrustedProxies(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    []string
		wantErr error
	}{
		{name: "unset trusts no proxy"},
		{name: "empty trusts no proxy", env: map[string]string{config.EnvTrustedProxies: ""}},
		{name: "blank trusts no proxy", env: map[string]string{config.EnvTrustedProxies: "  "}},
		{
			name: "networks and single addresses",
			env:  map[string]string{config.EnvTrustedProxies: "10.0.0.0/8, 192.0.2.1,2001:db8::/32 , 2001:db8::1"},
			want: []string{"10.0.0.0/8", "192.0.2.1/32", "2001:db8::/32", "2001:db8::1/128"},
		},
		{
			name: "host bits are masked",
			env:  map[string]string{config.EnvTrustedProxies: "10.1.2.3/8"},
			want: []string{"10.0.0.0/8"},
		},
		{name: "host name", env: map[string]string{config.EnvTrustedProxies: "proxy.internal"}, wantErr: config.ErrInvalidTrustedProxies},
		{name: "prefix out of range", env: map[string]string{config.EnvTrustedProxies: "10.0.0.0/33"}, wantErr: config.ErrInvalidTrustedProxies},
		{name: "empty entry", env: map[string]string{config.EnvTrustedProxies: "10.0.0.0/8,,192.0.2.1"}, wantErr: config.ErrInvalidTrustedProxies},
		{name: "trailing comma", env: map[string]string{config.EnvTrustedProxies: "10.0.0.0/8,"}, wantErr: config.ErrInvalidTrustedProxies},
		{name: "address with a zone", env: map[string]string{config.EnvTrustedProxies: "fe80::1%en0"}, wantErr: config.ErrInvalidTrustedProxies},
		{name: "IPv4-mapped address", env: map[string]string{config.EnvTrustedProxies: "::ffff:10.0.0.1"}, wantErr: config.ErrInvalidTrustedProxies},
		{name: "every IPv4 address", env: map[string]string{config.EnvTrustedProxies: "0.0.0.0/0"}, wantErr: config.ErrInvalidTrustedProxies},
		{name: "every IPv6 address", env: map[string]string{config.EnvTrustedProxies: "::/0"}, wantErr: config.ErrInvalidTrustedProxies},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, tt.env)

			cfg, err := config.Load()

			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				if !strings.Contains(err.Error(), config.EnvTrustedProxies) {
					t.Errorf("error %q does not name %s", err, config.EnvTrustedProxies)
				}
				if strings.Contains(err.Error(), tt.env[config.EnvTrustedProxies]) {
					t.Errorf("error %q echoes the value", err)
				}
				return
			}
			var want []netip.Prefix
			for _, prefix := range tt.want {
				want = append(want, netip.MustParsePrefix(prefix))
			}
			if !slices.Equal(cfg.TrustedProxies, want) {
				t.Fatalf("TrustedProxies = %v, want %v", cfg.TrustedProxies, want)
			}
		})
	}
}
