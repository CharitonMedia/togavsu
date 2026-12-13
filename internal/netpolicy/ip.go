// Package netpolicy holds shared public-network address rules.
package netpolicy

import (
	"net"
	"net/netip"
)

var blocked = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	// Prevent translation and transition addresses from reaching a forbidden IPv4 peer.
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2001::/32"),
}

// PublicIP refuses local, private, metadata, CGNAT, unspecified and multicast addresses.
func PublicIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() {
		return false
	}
	for _, prefix := range blocked {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}
