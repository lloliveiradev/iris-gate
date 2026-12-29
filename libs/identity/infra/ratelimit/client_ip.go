package ratelimit

import (
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// headerForwardedFor lists the hops of a request: each proxy appends the
// address of the peer that connected to it.
const headerForwardedFor = "X-Forwarded-For"

// ClientIPResolver finds the address a request came from.
//
// Without trusted proxies it uses the connection's peer address and reads no
// header, because any client can send X-Forwarded-For. When the peer is a
// trusted proxy it reads X-Forwarded-For from the right, skipping trusted
// proxies: the first other address is the client, and whatever is to its left
// was written by the client. A trusted proxy must therefore append to or
// overwrite X-Forwarded-For.
//
// X-Real-IP is never read. It carries no hop list, so a value the client sent
// through a proxy that does not set the header looks the same as a real one.
type ClientIPResolver struct {
	trustedProxies []netip.Prefix
}

// NewClientIPResolver returns a resolver that trusts the hops inside
// trustedProxies. An empty list trusts none.
func NewClientIPResolver(trustedProxies []netip.Prefix) *ClientIPResolver {
	return &ClientIPResolver{trustedProxies: slices.Clone(trustedProxies)}
}

// ClientIP returns the client address, without zone and with an IPv4-mapped
// address as plain IPv4. It reports false when the peer has no IP address, as
// on a unix socket.
func (c *ClientIPResolver) ClientIP(r *http.Request) (netip.Addr, bool) {
	client, ok := parseHop(r.RemoteAddr)
	if !ok {
		return netip.Addr{}, false
	}
	headers := r.Header.Values(headerForwardedFor)
	for _, header := range slices.Backward(headers) {
		for rest, more := header, true; more; {
			if !c.isTrusted(client) {
				return client, true
			}
			var entry string
			rest, entry, more = cutLastHop(rest)
			hop, valid := parseHop(entry)
			if !valid {
				// Nothing to the left of an unreadable hop can be vouched for.
				return client, true
			}
			client = hop
		}
	}
	return client, true
}

func (c *ClientIPResolver) isTrusted(addr netip.Addr) bool {
	return slices.ContainsFunc(c.trustedProxies, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// cutLastHop splits the last entry off a comma-separated list. more reports
// whether entries remain in rest.
func cutLastHop(list string) (rest, last string, more bool) {
	i := strings.LastIndexByte(list, ',')
	if i < 0 {
		return "", list, false
	}
	return list[:i], list[i+1:], true
}

// parseHop reads "ip" or "ip:port" and normalizes the address.
func parseHop(raw string) (netip.Addr, bool) {
	raw = strings.TrimSpace(raw)
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		addrPort, err := netip.ParseAddrPort(raw)
		if err != nil {
			return netip.Addr{}, false
		}
		addr = addrPort.Addr()
	}
	return addr.WithZone("").Unmap(), true
}
