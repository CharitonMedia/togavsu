package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"sync/atomic"

	"github.com/CharitonMedia/togavsu/internal/egress"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestModuleProxyHasFixedProtocolPort(t *testing.T) {
	if moduleProxyListen != ":3128" {
		t.Fatalf("proxy listen %q", moduleProxyListen)
	}
	reg, err := settings.New(settings.NewMemory(), fixedProxyAudit{})
	if err != nil {
		t.Fatal(err)
	}
	principal := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	if _, err := reg.Get(context.Background(), "modules.egress_listen"); !errors.Is(err, settings.ErrUnknown) {
		t.Fatalf("proxy address still readable as setting: %v", err)
	}
	if _, err := reg.Set(context.Background(), "modules.egress_listen", ":9999", principal); !errors.Is(err, settings.ErrUnknown) {
		t.Fatalf("proxy address still editable: %v", err)
	}
}

type fixedProxyAudit struct{}

func (fixedProxyAudit) SettingChanged(context.Context, settings.Change) error { return nil }

type moduleNetworkResolver func(context.Context, string) ([]net.IPAddr, error)

func (f moduleNetworkResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return f(ctx, host)
}

func TestModuleProxySelectsLocalModulesAddress(t *testing.T) {
	local := []net.Addr{&net.IPNet{IP: net.ParseIP("172.18.0.2"), Mask: net.CIDRMask(16, 32)}, &net.IPNet{IP: net.ParseIP("10.1.0.3"), Mask: net.CIDRMask(16, 32)}}
	for _, tc := range []struct {
		name string
		ips  []string
		fail bool
	}{
		{"modules only", []string{"10.1.0.3"}, false},
		{"rolling update", []string{"10.1.0.2", "10.1.0.3"}, false},
		{"missing alias", nil, true},
		{"other core only", []string{"10.1.0.2"}, true},
		{"ambiguous interfaces", []string{"172.18.0.2", "10.1.0.3"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := moduleNetworkResolver(func(_ context.Context, host string) ([]net.IPAddr, error) {
				if host != domain.ModuleCoreAlias {
					t.Fatal(host)
				}
				var ips []net.IPAddr
				for _, ip := range tc.ips {
					ips = append(ips, net.IPAddr{IP: net.ParseIP(ip)})
				}
				return ips, nil
			})
			network, err := moduleProxyNetwork(context.Background(), r, local)
			if tc.fail {
				if err == nil {
					t.Fatal("unidentified network accepted")
				}
				return
			}
			if err != nil || !network.IP.Equal(net.ParseIP("10.1.0.3")) {
				t.Fatalf("network=%v err=%v", network, err)
			}
		})
	}
	if _, err := moduleProxyNetwork(context.Background(), moduleNetworkResolver(func(context.Context, string) ([]net.IPAddr, error) { return nil, errors.New("DNS unavailable") }), local); err == nil {
		t.Fatal("DNS error accepted")
	}
}

func TestModuleListenerRejectsBeforeLookupOrDurableWrites(t *testing.T) {
	var calls atomic.Int64
	p := &egress.Proxy{
		Modules:  func(context.Context) ([]egress.Module, error) { calls.Add(1); return nil, nil },
		Resolver: moduleNetworkResolver(func(context.Context, string) ([]net.IPAddr, error) { calls.Add(1); return nil, nil }),
		Denied:   func(context.Context, egress.Module, string) error { calls.Add(1); return nil },
	}
	srv := httptest.NewUnstartedServer(p)
	srv.Listener = restrictModulePeers(srv.Listener, &net.IPNet{IP: net.ParseIP("10.1.0.0"), Mask: net.CIDRMask(16, 32)})
	srv.Start()
	defer srv.Close()
	res, err := srv.Client().Get(srv.URL)
	if res != nil {
		res.Body.Close()
	}
	if err == nil || calls.Load() != 0 {
		t.Fatalf("err=%v callbacks=%d", err, calls.Load())
	}
}

type modulePeerConn struct {
	net.Conn
	peer   net.Addr
	closed bool
}

func (c *modulePeerConn) RemoteAddr() net.Addr     { return c.peer }
func (c *modulePeerConn) Read([]byte) (int, error) { panic("read refused peer") }
func (c *modulePeerConn) Close() error             { c.closed = true; return nil }

type modulePeerListener struct {
	net.Listener
	peers []net.Conn
}

func (l *modulePeerListener) Accept() (net.Conn, error) {
	if len(l.peers) == 0 {
		return nil, io.EOF
	}
	c := l.peers[0]
	l.peers = l.peers[1:]
	return c, nil
}

func TestModuleListenerPeerSubnets(t *testing.T) {
	_, subnet, _ := net.ParseCIDR("10.1.0.0/16")
	for _, tc := range []struct {
		address net.Addr
		allowed bool
	}{
		{&net.TCPAddr{IP: net.ParseIP("10.1.0.2")}, true},
		{&net.TCPAddr{IP: net.ParseIP("::ffff:10.1.0.2")}, true},
		{&net.TCPAddr{IP: net.ParseIP("172.18.0.2")}, false},
		{&net.TCPAddr{IP: net.ParseIP("127.0.0.1")}, false},
		{&net.TCPAddr{IP: net.ParseIP("::1")}, false},
		{&net.TCPAddr{IP: net.ParseIP("2001:db8::1")}, false},
		{&net.TCPAddr{}, false}, {&net.UnixAddr{Name: "unknown"}, false}, {nil, false},
	} {
		c := &modulePeerConn{peer: tc.address}
		listener := restrictModulePeers(&modulePeerListener{peers: []net.Conn{c}}, subnet)
		got, err := listener.Accept()
		if tc.allowed {
			if got != c || err != nil || c.closed {
				t.Fatalf("allowed peer: %v %v", got, err)
			}
		} else if got != nil || err != io.EOF || !c.closed {
			t.Fatalf("refused peer: %v %v", got, err)
		}
	}
}
