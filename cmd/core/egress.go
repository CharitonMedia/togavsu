package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/CharitonMedia/togavsu/internal/core"
	"net"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/netpolicy"
)

var errModuleNetworkUnavailable = errors.New("core: modules network address unavailable")

// The alias exists only on the modules network. During updates Docker DNS may
// return both cores; intersect with local interface addresses to select this one.
func moduleProxyNetwork(ctx context.Context, resolver netpolicy.Resolver, local []net.Addr) (*net.IPNet, error) {
	ips, err := resolver.LookupIPAddr(ctx, domain.ModuleCoreAlias)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errModuleNetworkUnavailable, err)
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
		return nil, errModuleNetworkUnavailable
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

// initializeModuleEgress permits an in-app upgrade from an old supervisor, which
// attaches the new core only to the default network. Existing modules keep running.
// A binding failure on an identified modules network remains a startup error.
func initializeModuleEgress(ctx context.Context, app *core.App, open func(context.Context) (net.Listener, error), out io.Writer) (net.Listener, error) {
	listener, err := open(ctx)
	if err != nil && !errors.Is(err, errModuleNetworkUnavailable) {
		return nil, err
	}
	enabled := err == nil
	if err := app.SetModuleNetworkLimits(ctx, enabled); err != nil {
		if listener != nil {
			listener.Close()
		}
		return nil, err
	}
	if enabled {
		fmt.Fprintln(out, "togavsu core: module_egress=enabled")
	} else {
		fmt.Fprintln(out, "togavsu core: module_egress=disabled: "+core.ModuleNetworkLimitsWarning)
	}
	return listener, nil
}
