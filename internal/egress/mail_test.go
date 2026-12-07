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
	for _, mailPort := range []int{25, 465, 587, 143, 993} {
		for _, tc := range []struct {
			name, setting, host, ip string
			port                    int
			allowed                 bool
		}{
			{"LAN DNS", " Mail.Firm.Example ", "mail.firm.example", "192.168.1.10", mailPort, true},
			{"absolute DNS", "Mail.Firm.Example.", "mail.firm.example.", "192.168.1.10", mailPort, true},
			{"different saved spelling", "mail.firm.example.", "mail.firm.example", "192.168.1.10", mailPort, false},
			{"LAN literal", "10.10.1.10", "10.10.1.10", "10.10.1.10", mailPort, true},
			{"ULA", "fd99::10", "fd99::10", "fd99::10", mailPort, true},
			{"CGNAT", "100.65.1.10", "100.65.1.10", "100.65.1.10", mailPort, true},
			{"HTTPS URL", "https://mail.firm.example", "mail.firm.example", "192.168.1.10", mailPort, false},
			{"mail URL", "imaps://mail.firm.example", "mail.firm.example", "192.168.1.10", mailPort, false},
			{"matching host port", " Mail.Firm.Example:" + strconv.Itoa(mailPort) + " ", "mail.firm.example", "192.168.1.10", mailPort, true},
			{"matching IP port", "192.168.1.10:" + strconv.Itoa(mailPort), "192.168.1.10", "192.168.1.10", mailPort, true},
			{"matching IPv6 port", "[fd99::10]:" + strconv.Itoa(mailPort), "fd99::10", "fd99::10", mailPort, true},
			{"bracketed IPv6", " [FD99::10] ", "fd99::10", "fd99::10", mailPort, true},
			{"bracketed name", "[mail.firm.example]", "mail.firm.example", "192.168.1.10", mailPort, false},
			{"bracketed IPv6 zone", "[fe80::1%eth0]", "fe80::1", "fe80::1", mailPort, false},
			{"different saved port", "mail.firm.example:443", "mail.firm.example", "192.168.1.10", mailPort, false},
			{"missing saved port", "mail.firm.example:", "mail.firm.example", "192.168.1.10", mailPort, false},
			{"invalid saved port", "mail.firm.example:not-a-port", "mail.firm.example", "192.168.1.10", mailPort, false},
			{"port suffix", "mail.firm.example:" + strconv.Itoa(mailPort) + "/", "mail.firm.example", "192.168.1.10", mailPort, false},
			{"URL with matching port", "https://mail.firm.example:" + strconv.Itoa(mailPort), "mail.firm.example", "192.168.1.10", mailPort, false},
			{"wrong host", "mail.firm.example", "other.firm.example", "192.168.1.10", mailPort, false},
			{"wrong port", "mail.firm.example", "mail.firm.example", "192.168.1.10", 443, false},
			{"empty", "  ", "mail.firm.example", "192.168.1.10", mailPort, false},
			{"missing", "", "mail.firm.example", "192.168.1.10", mailPort, false},
			{"loopback", "127.0.0.1", "127.0.0.1", "127.0.0.1", mailPort, false},
			{"IPv6 loopback", "::1", "::1", "::1", mailPort, false},
			{"mapped loopback", "::ffff:127.0.0.1", "::ffff:127.0.0.1", "::ffff:127.0.0.1", mailPort, false},
			{"DNS loopback", "mail.firm.example", "mail.firm.example", "127.0.0.1", mailPort, false},
			{"link local", "169.254.169.254", "169.254.169.254", "169.254.169.254", mailPort, false},
			{"IPv6 link local", "fe80::1", "fe80::1", "fe80::1", mailPort, false},
			{"module subnet", "mail.firm.example", "mail.firm.example", "172.28.0.10", mailPort, false},
			{"database subnet", "mail.firm.example", "mail.firm.example", "172.29.0.10", mailPort, false},
			{"IPv6 core subnet", "mail.firm.example", "mail.firm.example", "fd11::10", mailPort, false},
			{"unspecified", "0.0.0.0", "0.0.0.0", "0.0.0.0", mailPort, false},
			{"IPv6 unspecified", "::", "::", "::", mailPort, false},
			{"multicast", "224.0.0.1", "224.0.0.1", "224.0.0.1", mailPort, false},
			{"broadcast", "255.255.255.255", "255.255.255.255", "255.255.255.255", mailPort, false},
			{"transition", "mail.firm.example", "mail.firm.example", "64:ff9b::a01:101", mailPort, false},
		} {
			t.Run(strconv.Itoa(mailPort)+"/"+tc.name, func(t *testing.T) {
				dials, denials := 0, 0
				p := &Proxy{Resolver: resolver("172.28.0.2", tc.ip), Modules: func(context.Context) ([]Module, error) {
					return []Module{{ID: "clock", Enabled: true, Network: []modules.NetworkEntry{{HostSetting: "server", Port: mailPort}}, Settings: map[string]string{"server": tc.setting}}}, nil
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
	saved = "new.firm.example:993"
	request("new.firm.example", http.MethodConnect)
	saved = "new.firm.example:587"
	request("new.firm.example", http.MethodConnect)
	if dials != 3 || denied != 4 {
		t.Fatalf("after saved port changes: dials=%d denied=%d", dials, denied)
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
