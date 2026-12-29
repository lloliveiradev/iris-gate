package ratelimit_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/iris-gate/iris-gate/libs/identity/infra/ratelimit"
)

// Documentation addresses (RFC 5737, RFC 3849) and private proxy addresses.
const (
	clientIP         = "203.0.113.7"
	spoofedIP        = "198.51.100.99"
	untrustedHopIP   = "192.0.2.44"
	proxyIP          = "10.0.0.5"
	innerProxyIP     = "10.0.0.6"
	ipv6InnerProxyIP = "2001:db8:ffff::6"
	proxyRemote      = proxyIP + ":41000"
	ipv6ProxyRemote  = "[2001:db8:ffff::5]:41000"
	clientRemote     = clientIP + ":52000"
	headerXFF        = "X-Forwarded-For"
	headerXRealIP    = "X-Real-IP"
	headerForwarded  = "Forwarded"
)

var (
	proxyNetwork     = netip.MustParsePrefix("10.0.0.0/24")
	ipv6ProxyNetwork = netip.MustParsePrefix("2001:db8:ffff::/48")
)

func requestFrom(remoteAddr string, forwardedFor ...string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/auth/login", nil)
	r.RemoteAddr = remoteAddr
	for _, value := range forwardedFor {
		r.Header.Add(headerXFF, value)
	}
	return r
}

// RL2: with no trusted proxy, no forwarding header changes the client address.
func TestClientIP_RL2_IgnoresForwardingHeadersWithoutTrustedProxies(t *testing.T) {
	t.Parallel()
	resolver := ratelimit.NewClientIPResolver(nil)

	for _, remote := range []string{clientRemote, "127.0.0.1:9000", proxyRemote} {
		r := requestFrom(remote, spoofedIP)
		r.Header.Set(headerXRealIP, spoofedIP)
		r.Header.Set(headerForwarded, "for="+spoofedIP)

		got, ok := resolver.ClientIP(r)
		if want := netip.MustParseAddrPort(remote).Addr(); !ok || got != want {
			t.Errorf("ClientIP from %s = %v, %v; want %v", remote, got, ok, want)
		}
	}
}

func TestClientIP_WithTrustedProxies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		remote       string
		forwardedFor []string
		realIP       string
		want         string
	}{
		{name: "untrusted peer cannot forward", remote: clientRemote, forwardedFor: []string{spoofedIP}, want: clientIP},
		{name: "trusted peer forwards the client", remote: proxyRemote, forwardedFor: []string{clientIP}, want: clientIP},
		{name: "entry the client prepended is skipped", remote: proxyRemote, forwardedFor: []string{spoofedIP + ", " + clientIP}, want: clientIP},
		{name: "trusted hops are skipped", remote: proxyRemote, forwardedFor: []string{spoofedIP + "," + clientIP + " , " + innerProxyIP}, want: clientIP},
		{name: "untrusted hop in the middle ends the walk", remote: proxyRemote, forwardedFor: []string{spoofedIP + ", " + untrustedHopIP + ", " + innerProxyIP}, want: untrustedHopIP},
		{name: "trusted hop behind an untrusted one is not believed", remote: proxyRemote, forwardedFor: []string{spoofedIP + ", " + innerProxyIP + ", " + untrustedHopIP}, want: untrustedHopIP},
		{name: "trusted IPv6 proxy forwards the client", remote: ipv6ProxyRemote, forwardedFor: []string{clientIP}, want: clientIP},
		{name: "trusted IPv6 hop is skipped", remote: ipv6ProxyRemote, forwardedFor: []string{spoofedIP + ", 2001:db8::1, " + ipv6InnerProxyIP}, want: "2001:db8::1"},
		{name: "untrusted IPv6 peer cannot forward", remote: "[2001:db8::1]:52000", forwardedFor: []string{spoofedIP}, want: "2001:db8::1"},
		{name: "repeated headers read as one list", remote: proxyRemote, forwardedFor: []string{spoofedIP, clientIP, innerProxyIP}, want: clientIP},
		{name: "only trusted hops give the farthest one", remote: proxyRemote, forwardedFor: []string{innerProxyIP}, want: innerProxyIP},
		{name: "no header gives the peer", remote: proxyRemote, want: proxyIP},
		{name: "empty header gives the peer", remote: proxyRemote, forwardedFor: []string{""}, want: proxyIP},
		{name: "malformed entry stops at the last trusted hop", remote: proxyRemote, forwardedFor: []string{spoofedIP + ", unknown, " + innerProxyIP}, want: innerProxyIP},
		{name: "X-Real-IP is never read", remote: proxyRemote, realIP: spoofedIP, want: proxyIP},
		{name: "entry with a port", remote: proxyRemote, forwardedFor: []string{clientIP + ":1234"}, want: clientIP},
		{name: "IPv6 client", remote: proxyRemote, forwardedFor: []string{"2001:db8::1"}, want: "2001:db8::1"},
		{name: "IPv4-mapped peer matches an IPv4 network", remote: "[::ffff:" + proxyIP + "]:41000", forwardedFor: []string{clientIP}, want: clientIP},
		{name: "IPv4-mapped client is unmapped", remote: proxyRemote, forwardedFor: []string{"::ffff:" + clientIP}, want: clientIP},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := requestFrom(tt.remote, tt.forwardedFor...)
			if tt.realIP != "" {
				r.Header.Set(headerXRealIP, tt.realIP)
			}
			got, ok := ratelimit.NewClientIPResolver([]netip.Prefix{proxyNetwork, ipv6ProxyNetwork}).ClientIP(r)
			if !ok || got != netip.MustParseAddr(tt.want) {
				t.Fatalf("ClientIP = %v, %v; want %s", got, ok, tt.want)
			}
		})
	}
}

func TestClientIP_RemoteAddrForms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		remote string
		want   string
		wantOK bool
	}{
		{name: "IPv6 with a zone", remote: "[fe80::1%en0]:443", want: "fe80::1", wantOK: true},
		{name: "address without a port", remote: clientIP, want: clientIP, wantOK: true},
		{name: "unix socket", remote: "@"},
		{name: "empty", remote: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			resolver := ratelimit.NewClientIPResolver([]netip.Prefix{proxyNetwork})
			got, ok := resolver.ClientIP(requestFrom(tt.remote, spoofedIP))
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if tt.wantOK && got != netip.MustParseAddr(tt.want) {
				t.Fatalf("ClientIP = %v, want %s", got, tt.want)
			}
		})
	}
}
