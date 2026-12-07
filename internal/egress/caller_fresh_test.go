package egress

import (
	"context"
	"errors"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestCallerSwappedIPsUseOwnApprovalsSettingsAndRefusals(t *testing.T) {
	mods := []Module{
		{ID: "clock", Enabled: true, Network: []modules.NetworkEntry{{Host: "clock.example.com", Port: 80}}, Settings: map[string]string{"server": "clock.example.com"}},
		{ID: "mail", Enabled: true, Network: []modules.NetworkEntry{{Host: "mail.example.com", Port: 80}}, Settings: map[string]string{"server": "mail.example.com"}},
	}
	addresses := map[string]string{"togavsu-mod-clock": "10.1.0.2", "togavsu-mod-mail": "10.1.0.3"}
	p, request, refusals := freshCallerProxy(t, mods, addresses)
	request("10.1.0.2", "clock.example.com", 200)
	request("10.1.0.3", "mail.example.com", 200)
	addresses["togavsu-mod-clock"], addresses["togavsu-mod-mail"] = "10.1.0.3", "10.1.0.2"
	for _, m := range mods {
		ip := addresses["togavsu-mod-"+m.ID]
		request(ip, m.Network[0].Host, 200)
		other := "clock.example.com"
		if m.ID == "clock" {
			other = "mail.example.com"
		}
		request(ip, other, 403)
		got, err := p.caller(context.Background(), net.JoinHostPort(ip, "1234"))
		if err != nil || got.ID != m.ID || !reflect.DeepEqual(got.Settings, m.Settings) {
			t.Fatalf("wrong caller settings after swap: %+v %v", got, err)
		}
	}
	if !reflect.DeepEqual(*refusals, []string{"clock:mail.example.com", "mail:clock.example.com"}) {
		t.Fatalf("wrong refusal attribution: %v", *refusals)
	}
}

func TestCallerReusedIPNeverGetsOldModuleAccess(t *testing.T) {
	mods := []Module{
		{ID: "old", Enabled: true, Network: []modules.NetworkEntry{{Host: "old.example.com", Port: 80}}},
		{ID: "new", Enabled: true, Network: []modules.NetworkEntry{{Host: "new.example.com", Port: 80}}},
	}
	addresses := map[string]string{"togavsu-mod-old": "10.1.0.2", "togavsu-mod-new": "10.1.0.3"}
	_, request, refusals := freshCallerProxy(t, mods, addresses)
	request("10.1.0.2", "old.example.com", 200)
	addresses["togavsu-mod-old"], addresses["togavsu-mod-new"] = "10.1.0.4", "10.1.0.2"
	request("10.1.0.2", "old.example.com", 403)
	request("10.1.0.2", "new.example.com", 200)
	if !reflect.DeepEqual(*refusals, []string{"new:old.example.com"}) {
		t.Fatalf("reused IP retained old identity: %v", *refusals)
	}
}

func TestCachedCallerDNSFailureFailsClosedBeforePolicy(t *testing.T) {
	mods := []Module{{ID: "clock", Enabled: true, Network: []modules.NetworkEntry{{Host: "clock.example.com", Port: 80}}}}
	addresses := map[string]string{"togavsu-mod-clock": "10.1.0.2"}
	p, request, refusals := freshCallerProxy(t, mods, addresses)
	request("10.1.0.2", "clock.example.com", 200)
	p.Resolver = resolverFunc(func(context.Context, string) ([]net.IPAddr, error) { return nil, errors.New("DNS unavailable") })
	request("10.1.0.2", "clock.example.com", 403)
	request("10.1.0.2", "other.example.com", 403)
	if len(*refusals) != 0 {
		t.Fatalf("unconfirmed caller was audited as old module: %v", *refusals)
	}
}

func freshCallerProxy(t *testing.T, mods []Module, addresses map[string]string) (*Proxy, func(string, string, int), *[]string) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	t.Cleanup(upstream.Close)
	refusals := new([]string)
	p := &Proxy{
		Modules: func(context.Context) ([]Module, error) { return mods, nil },
		Resolver: resolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
			if ip, ok := addresses[host]; ok {
				return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
			}
			return []net.IPAddr{{IP: net.ParseIP("203.0.113.1")}}, nil
		}),
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
		},
		Denied: func(_ context.Context, m Module, host string) error {
			*refusals = append(*refusals, m.ID+":"+host)
			return nil
		},
	}
	request := func(ip, host string, status int) {
		t.Helper()
		r := httptest.NewRequest("GET", "http://"+host+"/", nil)
		r.RemoteAddr = net.JoinHostPort(ip, "1234")
		r.Header.Set("X-Forwarded-For", "10.1.0.2")
		r.Header.Set("X-Module-ID", "old")
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s -> %s: status=%d want=%d", ip, host, w.Code, status)
		}
	}
	return p, request, refusals
}

func TestCallerNegativeCacheRecoversAfterDNSRegistration(t *testing.T) {
	for _, failure := range []string{"lookup error", "empty answer", "invalid answer", "successful miss"} {
		t.Run(failure, func(t *testing.T) {
			mods := []Module{{ID: "clock", Enabled: true, Network: []modules.NetworkEntry{{Host: "clock.example.com", Port: 80}}}}
			addresses := map[string]string{"togavsu-mod-clock": "10.1.0.2"}
			p, request, refusals := freshCallerProxy(t, mods, addresses)
			good := p.Resolver
			ready, lookups := false, 0
			p.Resolver = resolverFunc(func(ctx context.Context, host string) ([]net.IPAddr, error) {
				if host != "togavsu-mod-clock" {
					return good.LookupIPAddr(ctx, host)
				}
				lookups++
				if ready {
					return good.LookupIPAddr(ctx, host)
				}
				switch failure {
				case "lookup error":
					return nil, errors.New("not registered yet")
				case "empty answer":
					return nil, nil
				case "invalid answer":
					return []net.IPAddr{{}}, nil
				default:
					return []net.IPAddr{{IP: net.ParseIP("10.1.0.3")}}, nil
				}
			})
			now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
			p.callerNow = func() time.Time { return now }
			request("10.1.0.2", "clock.example.com", 403)
			if failure != "successful miss" && len(p.misses) != 0 {
				t.Fatal("failed rebuild cached a miss", p.misses)
			}
			ready = true
			for i := 0; i < 100; i++ {
				request("10.1.0.2", "clock.example.com", 403)
			}
			if lookups != 1 || len(*refusals) != 0 {
				t.Fatalf("failure burst caused lookups=%d refusals=%v", lookups, *refusals)
			}
			now = now.Add(domain.ModuleCallerRebuildInterval - time.Nanosecond)
			request("10.1.0.2", "clock.example.com", 403)
			if lookups != 1 {
				t.Fatal("rebuilt before interval")
			}
			now = now.Add(time.Nanosecond)
			request("10.1.0.2", "clock.example.com", 200)
			if lookups != 2 || p.misses["10.1.0.2"] {
				t.Fatalf("DNS recovery did not identify and allow module: lookups=%d", lookups)
			}
		})
	}
}

func TestCallerPartialDNSRebuildDoesNotCacheMiss(t *testing.T) {
	now := time.Unix(1, 0)
	ready := false
	p := &Proxy{callerNow: func() time.Time { return now }, Modules: func(context.Context) ([]Module, error) {
		return []Module{{ID: "clock"}, {ID: "mail"}}, nil
	}, Resolver: resolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host == "togavsu-mod-mail" && !ready {
			return nil, errors.New("mail alias unavailable")
		}
		ip := "10.1.0.2"
		if host == "togavsu-mod-mail" {
			ip = "10.1.0.3"
		}
		return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
	})}
	if m, err := p.caller(context.Background(), "10.1.0.2:1234"); err != nil || m.ID != "clock" {
		t.Fatalf("healthy alias lost identity: %+v %v", m, err)
	}
	if _, err := p.caller(context.Background(), "10.1.0.3:1234"); err == nil || len(p.misses) != 0 {
		t.Fatal("partial failure cached a miss", err, p.misses)
	}
	ready = true
	now = now.Add(domain.ModuleCallerRebuildInterval)
	if m, err := p.caller(context.Background(), "10.1.0.3:1234"); err != nil || m.ID != "mail" {
		t.Fatalf("partial rebuild did not recover: %+v %v", m, err)
	}
}
