package core

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// The bundled Caddy overwrites X-Forwarded-For with its socket peer. Only
// Caddy's current container addresses and loopback may supply that header;
// other private-network peers are clients, not trusted proxies.
func loginClientIP(r *http.Request) netip.Addr {
	return resolveLoginClientIP(r, net.DefaultResolver.LookupNetIP)
}

func resolveLoginClientIP(r *http.Request, lookup func(context.Context, string, string) ([]netip.Addr, error)) netip.Addr {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	ip := peer.Addr().Unmap()
	forwarded := r.Header.Values("X-Forwarded-For")
	proxy := false
	if !ip.IsLoopback() {
		addresses, err := lookup(r.Context(), "ip", "caddy")
		if err != nil && len(forwarded) != 0 {
			// If Docker DNS is unavailable, a forwarded public request must
			// not fall back to Caddy's private socket address.
			return netip.Addr{}
		}
		if err == nil {
			for _, addr := range addresses {
				if addr.Unmap() == ip {
					proxy = true
					break
				}
			}
		}
	}
	if !proxy && (!ip.IsLoopback() || len(forwarded) == 0) {
		return ip
	}
	// Caddy sends exactly one address. Missing, repeated or chained values
	// fail closed rather than treating the private proxy itself as the client.
	if len(forwarded) != 1 {
		return netip.Addr{}
	}
	client, err := netip.ParseAddr(strings.TrimSpace(forwarded[0]))
	if err != nil {
		return netip.Addr{}
	}
	// Caddy retains an IPv6 link-local client's interface zone. It identifies
	// an interface on the proxy, not a different client address.
	return client.WithZone("").Unmap()
}
