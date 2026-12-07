package main

import (
	"context"
	"errors"
	"net"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/netpolicy"
)

// The alias exists only on the modules network. During updates Docker DNS may
// return both cores; intersect with local interface addresses to select this one.
func moduleProxyNetwork(ctx context.Context, resolver netpolicy.Resolver, local []net.Addr) (*net.IPNet, error) {
	ips, err := resolver.LookupIPAddr(ctx, domain.ModuleCoreAlias)
	if err != nil {
		return nil, err
	}
	var found *net.IPNet
	for _, addr := range local {
		network, ok := addr.(*net.IPNet)
		if !ok || network.IP.IsLoopback() || network.IP.IsUnspecified() {
			continue
		}
		for _, ip := range ips {
			if !network.IP.Equal(ip.IP) {
				continue
			}
			if found != nil && !found.IP.Equal(network.IP) {
				return nil, errors.New("core: ambiguous modules network address")
			}
			found = network
		}
	}
	if found == nil {
		return nil, errors.New("core: modules network address unavailable")
	}
	return found, nil
}

func moduleProxyListener(ctx context.Context) (net.Listener, error) {
	local, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	network, err := moduleProxyNetwork(ctx, net.DefaultResolver, local)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(network.IP.String(), domain.ModuleEgressProxyPort))
	if err != nil {
		return nil, err
	}
	return restrictModulePeers(listener, network), nil
}

// Also reject routed and malformed peers before HTTP parsing, module lookup,
// destination DNS, auditing or notification.
func restrictModulePeers(listener net.Listener, network *net.IPNet) net.Listener {
	return netpolicy.PeerListener{Listener: listener, Allow: func(addr net.Addr) bool {
		peer, ok := addr.(*net.TCPAddr)
		return ok && network != nil && peer.IP != nil && !peer.IP.IsLoopback() && !peer.IP.IsUnspecified() && network.Contains(peer.IP)
	}}
}
