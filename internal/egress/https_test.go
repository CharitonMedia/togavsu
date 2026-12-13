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

func TestHTTPSConnectPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, setting, host, ip string
		port                    int
		allowed                 bool
	}{
		{"URL", " https://Sign.Firm.Example/api/v1?tenant=firm#sign ", "sign.firm.example", "192.168.1.10", 443, true},
		{"explicit HTTPS port", "https://sign.firm.example:443/api", "sign.firm.example", "192.168.1.10", 443, true},
		{"numeric HTTPS port", "https://sign.firm.example:0443/api", "sign.firm.example", "192.168.1.10", 443, true},
		{"bare host", " Sign.Firm.Example ", "sign.firm.example", "192.168.1.10", 443, true},
		{"public", "https://sign.firm.example", "sign.firm.example", "8.8.8.8", 443, true},
		{"LAN literal", "10.10.1.10", "10.10.1.10", "10.10.1.10", 443, true},
		{"CGNAT", "https://100.65.1.10/api", "100.65.1.10", "100.65.1.10", 443, true},
		{"ULA", "https://[fd99::10]:443/api", "fd99::10", "fd99::10", 443, true},
		{"bracketed IPv6", " [fd99::10] ", "fd99::10", "fd99::10", 443, true},
		{"bracketed IPv6 loopback", "[::1]", "::1", "::1", 443, false},
		{"wrong URL port", "https://sign.firm.example:8443", "sign.firm.example", "192.168.1.10", 443, false},
		{"empty URL port", "https://sign.firm.example:", "sign.firm.example", "192.168.1.10", 443, false},
		{"invalid URL port", "https://sign.firm.example:abc", "sign.firm.example", "192.168.1.10", 443, false},
		{"http scheme", "http://sign.firm.example:443", "sign.firm.example", "192.168.1.10", 443, false},
		{"other scheme", "ftp://sign.firm.example", "sign.firm.example", "192.168.1.10", 443, false},
		{"missing URL host", "https:///sign.firm.example", "sign.firm.example", "192.168.1.10", 443, false},
		{"malformed URL", "https://[fd99::10", "fd99::10", "fd99::10", 443, false},
		{"wrong host", "https://sign.firm.example", "other.firm.example", "192.168.1.10", 443, false},
		{"wrong request port", "https://sign.firm.example", "sign.firm.example", "192.168.1.10", 993, false},
		{"empty", " ", "sign.firm.example", "192.168.1.10", 443, false},
		{"loopback", "https://127.0.0.1", "127.0.0.1", "127.0.0.1", 443, false},
		{"IPv6 loopback", "https://[::1]", "::1", "::1", 443, false},
		{"mapped loopback", "https://[::ffff:127.0.0.1]", "::ffff:127.0.0.1", "::ffff:127.0.0.1", 443, false},
		{"DNS loopback", "https://sign.firm.example", "sign.firm.example", "127.0.0.1", 443, false},
		{"link local", "169.254.169.254", "169.254.169.254", "169.254.169.254", 443, false},
		{"IPv6 link local", "https://[fe80::1]", "fe80::1", "fe80::1", 443, false},
		{"module subnet", "https://sign.firm.example", "sign.firm.example", "172.28.0.10", 443, false},
		{"database subnet", "https://sign.firm.example", "sign.firm.example", "172.29.0.10", 443, false},
		{"IPv6 core subnet", "https://sign.firm.example", "sign.firm.example", "fd11::10", 443, false},
		{"unspecified", "0.0.0.0", "0.0.0.0", "0.0.0.0", 443, false},
		{"IPv6 unspecified", "https://[::]", "::", "::", 443, false},
		{"multicast", "224.0.0.1", "224.0.0.1", "224.0.0.1", 443, false},
		{"IPv6 multicast", "https://[ff02::1]", "ff02::1", "ff02::1", 443, false},
		{"broadcast", "255.255.255.255", "255.255.255.255", "255.255.255.255", 443, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dials, denials := 0, 0
			p := &Proxy{Resolver: resolver("172.28.0.2", tc.ip), InterfaceAddrs: mailInterfaces,
				Modules: func(context.Context) ([]Module, error) {
					return []Module{{ID: "clock", Enabled: true, Network: []modules.NetworkEntry{{HostSetting: "server", Port: 443}}, Settings: map[string]string{"server": tc.setting}}}, nil
				},
				Denied: func(context.Context, Module, string) error { denials++; return nil },
				DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
					dials++
					if network != "tcp" || addr != net.JoinHostPort(net.ParseIP(tc.ip).String(), "443") {
						t.Errorf("unvetted dial %s %s", network, addr)
					}
					return nil, errors.New("test stops at validated dial")
				}}
			authority := net.JoinHostPort(tc.host, strconv.Itoa(tc.port))
			r := httptest.NewRequest(http.MethodConnect, "http://"+authority, nil)
			r.Host, r.RemoteAddr = authority, "172.28.0.2:12345"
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

func TestHTTPSSettingRequiresCONNECT(t *testing.T) {
	p := &Proxy{Resolver: resolver("172.28.0.2", "192.168.1.10"), InterfaceAddrs: mailInterfaces,
		Modules: func(context.Context) ([]Module, error) {
			return []Module{{ID: "clock", Enabled: true, Network: []modules.NetworkEntry{{HostSetting: "server", Port: 443}}, Settings: map[string]string{"server": "https://sign.firm.example"}}}, nil
		},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("HTTP forwarding used the setting grant")
			return nil, errors.New("unexpected dial")
		}}
	r := httptest.NewRequest(http.MethodGet, "http://sign.firm.example:443/", nil)
	r.RemoteAddr = "172.28.0.2:12345"
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatal(w.Code)
	}
}
