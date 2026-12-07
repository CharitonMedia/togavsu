package egress

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestMailConnectPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, setting, host, ip string
		port                    int
		allowed                 bool
	}{
		{"LAN DNS", " Mail.Firm.Example ", "mail.firm.example", "192.168.1.10", 993, true},
		{"absolute DNS", "Mail.Firm.Example.", "mail.firm.example.", "192.168.1.10", 993, true},
		{"different saved spelling", "mail.firm.example.", "mail.firm.example", "192.168.1.10", 993, false},
		{"LAN literal", "10.10.1.10", "10.10.1.10", "10.10.1.10", 993, true},
		{"ULA", "fd99::10", "fd99::10", "fd99::10", 993, true},
		{"CGNAT", "100.65.1.10", "100.65.1.10", "100.65.1.10", 993, true},
		{"HTTPS URL", "https://mail.firm.example", "mail.firm.example", "192.168.1.10", 993, false},
		{"mail URL", "imaps://mail.firm.example", "mail.firm.example", "192.168.1.10", 993, false},
		{"wrong host", "mail.firm.example", "other.firm.example", "192.168.1.10", 993, false},
		{"wrong port", "mail.firm.example", "mail.firm.example", "192.168.1.10", 587, false},
		{"empty", "  ", "mail.firm.example", "192.168.1.10", 993, false},
		{"missing", "", "mail.firm.example", "192.168.1.10", 993, false},
		{"loopback", "127.0.0.1", "127.0.0.1", "127.0.0.1", 993, false},
		{"IPv6 loopback", "::1", "::1", "::1", 993, false},
		{"mapped loopback", "::ffff:127.0.0.1", "::ffff:127.0.0.1", "::ffff:127.0.0.1", 993, false},
		{"DNS loopback", "mail.firm.example", "mail.firm.example", "127.0.0.1", 993, false},
		{"link local", "169.254.169.254", "169.254.169.254", "169.254.169.254", 993, false},
		{"IPv6 link local", "fe80::1", "fe80::1", "fe80::1", 993, false},
		{"module subnet", "mail.firm.example", "mail.firm.example", "172.28.0.10", 993, false},
		{"database subnet", "mail.firm.example", "mail.firm.example", "172.29.0.10", 993, false},
		{"IPv6 core subnet", "mail.firm.example", "mail.firm.example", "fd11::10", 993, false},
		{"unspecified", "0.0.0.0", "0.0.0.0", "0.0.0.0", 993, false},
		{"IPv6 unspecified", "::", "::", "::", 993, false},
		{"multicast", "224.0.0.1", "224.0.0.1", "224.0.0.1", 993, false},
		{"broadcast", "255.255.255.255", "255.255.255.255", "255.255.255.255", 993, false},
		{"transition", "mail.firm.example", "mail.firm.example", "64:ff9b::a01:101", 993, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dials, denials := 0, 0
			p := &Proxy{Resolver: resolver("172.28.0.2", tc.ip), Modules: func(context.Context) ([]Module, error) {
				return []Module{{ID: "clock", Enabled: true, Network: []modules.NetworkEntry{{HostSetting: "server", Port: 993}}, Settings: map[string]string{"server": tc.setting}}}, nil
			}, InterfaceAddrs: mailInterfaces,
				Denied: func(context.Context, Module, string) error { denials++; return nil },
				DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
					dials++
					if network != "tcp" || addr != net.JoinHostPort(net.ParseIP(tc.ip).String(), strconv.Itoa(tc.port)) {
						t.Errorf("unvetted dial %s %s", network, addr)
					}
					return nil, errors.New("test stops at validated dial")
				}}
			r := httptest.NewRequest(http.MethodConnect, "http://"+net.JoinHostPort(tc.host, strconv.Itoa(tc.port)), nil)
			r.Host = net.JoinHostPort(tc.host, strconv.Itoa(tc.port))
			r.RemoteAddr = "172.28.0.2:12345"
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			if tc.allowed {
				if dials != 1 || denials != 0 || w.Code != 502 {
					t.Fatalf("dials=%d denials=%d status=%d", dials, denials, w.Code)
				}
			} else if dials != 0 || denials != 1 || w.Code != 403 {
				t.Fatalf("dials=%d denials=%d status=%d", dials, denials, w.Code)
			}
		})
	}
}

func mailInterfaces() ([]net.Addr, error) {
	out := []net.Addr{}
	for _, cidr := range []string{"172.28.0.1/24", "172.29.0.1/24", "fd11::1/64"} {
		_, subnet, _ := net.ParseCIDR(cidr)
		out = append(out, subnet)
	}
	return out, nil
}

func TestMailSettingChangesOnNextConnect(t *testing.T) {
	saved := "old.firm.example"
	dials, denied := 0, 0
	p := &Proxy{Resolver: resolver("172.28.0.2", "192.168.1.10"), InterfaceAddrs: mailInterfaces,
		Modules: func(context.Context) ([]Module, error) {
			return []Module{{ID: "clock", Enabled: true, Network: []modules.NetworkEntry{{HostSetting: "server", Port: 993}}, Settings: map[string]string{"server": saved}}}, nil
		},
		Denied: func(context.Context, Module, string) error { denied++; return nil },
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			dials++
			return nil, errors.New("test stops at validated dial")
		}}
	request := func(host string, method string) {
		r := httptest.NewRequest(method, "http://"+host+":993", nil)
		r.Host = host + ":993"
		r.RemoteAddr = "172.28.0.2:12345"
		p.ServeHTTP(httptest.NewRecorder(), r)
	}
	request("old.firm.example", http.MethodConnect)
	saved = "new.firm.example"
	request("old.firm.example", http.MethodConnect)
	request("new.firm.example", http.MethodConnect)
	request("new.firm.example", http.MethodGet) // only CONNECT gets the exception
	saved = ""
	request("new.firm.example", http.MethodConnect)
	if dials != 2 || denied != 3 {
		t.Fatalf("dials=%d denied=%d", dials, denied)
	}
}

func TestMailInterfaceAndMixedDNSFailuresRefuse(t *testing.T) {
	for _, failInterfaces := range []bool{true, false} {
		p := &Proxy{Resolver: resolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
			if host == "togavsu-mod-clock" {
				return []net.IPAddr{{IP: net.ParseIP("172.28.0.2")}}, nil
			}
			return []net.IPAddr{{IP: net.ParseIP("192.168.1.10")}, {IP: net.ParseIP("127.0.0.1")}}, nil
		}),
			Modules: func(context.Context) ([]Module, error) {
				return []Module{{ID: "clock", Enabled: true, Network: []modules.NetworkEntry{{HostSetting: "server", Port: 993}}, Settings: map[string]string{"server": "mail.firm.example"}}}, nil
			},
			InterfaceAddrs: func() ([]net.Addr, error) {
				if failInterfaces {
					return nil, errors.New("interfaces unavailable")
				}
				return mailInterfaces()
			},
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				t.Error("dial after policy failure")
				return nil, errors.New("unexpected dial")
			}}
		r := httptest.NewRequest(http.MethodConnect, "http://mail.firm.example:993", nil)
		r.Host = "mail.firm.example:993"
		r.RemoteAddr = "172.28.0.2:12345"
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
}
