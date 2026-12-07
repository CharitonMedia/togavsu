package egress

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

type resolverFunc func(context.Context, string) ([]net.IPAddr, error)

func (f resolverFunc) LookupIPAddr(ctx context.Context, h string) ([]net.IPAddr, error) {
	return f(ctx, h)
}
func resolver(caller, destination string) Resolver {
	return resolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
		ip := destination
		if host == "togavsu-mod-clock" {
			ip = caller
		}
		return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
	})
}
func TestProxyPolicyAndPlainHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, allow, host, ip, caller string
		port                          int
		enabled, ok                   bool
	}{
		{"any public", "*", "api.example.com", "203.0.113.1", "10.1.0.2", 443, true, true},
		{"any private", "*", "private.example.com", "10.1.1.1", "10.1.0.2", 443, true, false},
		{"any metadata", "*", "metadata.example.com", "169.254.169.254", "10.1.0.2", 443, true, false},
		{"exact", "api.example.com", "api.example.com", "203.0.113.1", "10.1.0.2", 443, true, true},
		{"wildcard", "*.example.com", "api.example.com", "203.0.113.1", "10.1.0.2", 443, true, true},
		{"apex", "*.example.com", "example.com", "203.0.113.1", "10.1.0.2", 443, true, false},
		{"port mismatch", "api.example.com", "api.example.com", "203.0.113.1", "10.1.0.2", 443, true, false},
		{"unknown caller", "api.example.com", "api.example.com", "203.0.113.1", "10.1.0.3", 443, true, false},
		{"disabled", "api.example.com", "api.example.com", "203.0.113.1", "10.1.0.2", 443, false, false},
		{"private", "api.example.com", "api.example.com", "10.1.1.1", "10.1.0.2", 443, true, false},
		{"metadata", "api.example.com", "api.example.com", "169.254.169.254", "10.1.0.2", 443, true, false},
		{"loopback", "api.example.com", "api.example.com", "127.0.0.1", "10.1.0.2", 443, true, false},
		{"CGNAT", "api.example.com", "api.example.com", "100.100.100.200", "10.1.0.2", 443, true, false},
		{"private v6", "api.example.com", "api.example.com", "fd00::1", "10.1.0.2", 443, true, false},
		{"mapped v4", "api.example.com", "api.example.com", "::ffff:192.168.1.1", "10.1.0.2", 443, true, false},
		{"plain HTTP", "api.example.com", "api.example.com", "203.0.113.1", "10.1.0.2", 80, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delivered := 0
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				delivered++
				if r.Host != tc.host+":"+portString(tc.port) || r.URL.Path != "/hello" || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("X-Hop") != "" {
					t.Errorf("forwarded request: %+v", r)
				}
				w.Header().Set("Connection", "X-Private")
				w.Header().Set("X-Private", "removed")
				io.WriteString(w, "forwarded")
			}))
			defer target.Close()
			denied, dials := 0, 0
			p := &Proxy{Resolver: resolver(tc.caller, tc.ip), Modules: func(context.Context) ([]Module, error) {
				return []Module{{ID: "clock", Name: "Clock", Enabled: tc.enabled, Network: []modules.NetworkEntry{{Host: tc.allow, Port: tc.port, Reason: "Sync."}}}}, nil
			}, Denied: func(context.Context, Module, string) error { denied++; return nil }}
			p.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				dials++
				if addr != net.JoinHostPort(tc.ip, portString(tc.port)) {
					t.Errorf("unvetted dial %s", addr)
				}
				return (&net.Dialer{}).DialContext(ctx, network, target.Listener.Addr().String())
			}
			requestPort := tc.port
			if tc.name == "port mismatch" {
				requestPort = 80
			}
			req := httptest.NewRequest("GET", "http://"+tc.host+":"+portString(requestPort)+"/hello", nil)
			req.RemoteAddr = "10.1.0.2:51234"
			req.Header.Set("Proxy-Authorization", "secret")
			req.Header.Set("Connection", "X-Hop")
			req.Header.Set("X-Hop", "removed")
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			if tc.ok {
				if rec.Code != 200 || rec.Body.String() != "forwarded" || dials != 1 || delivered != 1 || denied != 0 || rec.Header().Get("X-Private") != "" {
					t.Fatalf("status=%d body=%s dial=%d delivered=%d denied=%d", rec.Code, rec.Body.String(), dials, delivered, denied)
				}
			} else {
				wantDenied := 1
				if tc.name == "unknown caller" {
					wantDenied = 0
				}
				if rec.Code != 403 || dials != 0 || delivered != 0 || denied != wantDenied {
					t.Fatalf("status=%d dials=%d denied=%d", rec.Code, dials, denied)
				}
			}
		})
	}
}
func portString(p int) string {
	if p == 80 {
		return "80"
	}
	return "443"
}

func TestConnectTunnelsBufferedBytes(t *testing.T) {
	p := &Proxy{Resolver: resolver("127.0.0.1", "203.0.113.1"), Modules: func(context.Context) ([]Module, error) {
		return []Module{{ID: "clock", Enabled: true, Network: []modules.NetworkEntry{{Host: "api.example.com", Reason: "Sync."}}}}, nil
	}}
	p.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr != "203.0.113.1:443" {
			t.Errorf("dial %s", addr)
		}
		a, b := net.Pipe()
		go func() { defer b.Close(); _, _ = io.Copy(b, b) }()
		return a, nil
	}
	server := httptest.NewServer(p)
	defer server.Close()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = io.WriteString(conn, "CONNECT api.example.com:443 HTTP/1.1\r\nHost: api.example.com:443\r\n\r\nhello")
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	status, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(status, "200") {
		t.Fatalf("status %s %v", status, err)
	}
	if _, err = reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, len("hello"))
	if _, err = io.ReadFull(reader, echo); err != nil || string(echo) != "hello" {
		t.Fatalf("echo %q %v", echo, err)
	}
}

func TestDestinationIPFilter(t *testing.T) {
	for _, ip := range []string{"0.0.0.0", "::", "127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "fe80::1", "fc00::1", "100.64.0.1", "224.0.0.1", "::ffff:127.0.0.1"} {
		if PublicIP(net.ParseIP(ip)) {
			t.Errorf("allowed %s", ip)
		}
	}
	for _, ip := range []string{"203.0.113.1", "2001:db8::1"} {
		if !PublicIP(net.ParseIP(ip)) {
			t.Errorf("blocked public %s", ip)
		}
	}
}

func TestNonModuleCallersNeverAuditAndLoadEgressSetOnce(t *testing.T) {
	loads, audits := 0, 0
	p := &Proxy{Modules: func(context.Context) ([]Module, error) { loads++; return []Module{{ID: "clock", Enabled: true}}, nil }, Resolver: resolver("10.1.0.2", "169.254.169.254"), Denied: func(context.Context, Module, string) error { audits++; return nil }}
	for _, remote := range []string{"10.1.0.3:5678", "127.0.0.1:5678", "not-an-address"} {
		for i := 0; i < 20; i++ {
			req := httptest.NewRequest(http.MethodGet, "http://blocked.example.com/", nil)
			req.RemoteAddr = remote
			req.Header.Set("X-Forwarded-For", "10.1.0.2")
			rec := httptest.NewRecorder()
			before := loads
			p.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || audits != 0 || loads-before > 1 {
				t.Fatalf("status=%d audit=%d loads=%d", rec.Code, audits, loads-before)
			}
		}
	}
	req := httptest.NewRequest(http.MethodGet, "http://blocked.example.com/", nil)
	req.RemoteAddr = "10.1.0.2:5678"
	before := loads
	p.ServeHTTP(httptest.NewRecorder(), req)
	if audits != 1 || loads-before != 1 {
		t.Fatalf("audit=%d loads=%d", audits, loads-before)
	}
}

func TestUnknownPeerConnectionIsClosedWithoutAudit(t *testing.T) {
	p := &Proxy{Modules: func(context.Context) ([]Module, error) { return []Module{{ID: "clock", Enabled: true}}, nil }, Resolver: resolver("10.1.0.2", "203.0.113.1"), Denied: func(context.Context, Module, string) error {
		t.Error("unknown peer reached audit callback")
		return nil
	}}
	server := httptest.NewServer(p)
	defer server.Close()
	res, err := server.Client().Get(server.URL)
	if res != nil {
		res.Body.Close()
	}
	if err == nil {
		t.Fatal("unknown peer connection was kept open")
	}
}
