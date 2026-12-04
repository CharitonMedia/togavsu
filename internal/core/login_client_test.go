package core

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestLoginClientIPTrustsOnlyCaddyAndLoopback(t *testing.T) {
	for _, tc := range []struct {
		name, peer string
		xff        []string
		want       string
	}{
		{"direct public spoof", "8.8.8.8:1234", []string{"192.168.1.2"}, "8.8.8.8"},
		{"direct private spoof", "10.1.2.3:1234", []string{"8.8.8.8"}, "10.1.2.3"},
		{"direct loopback", "127.0.0.1:1234", nil, "127.0.0.1"},
		{"direct IPv6", "[fd12::1]:1234", nil, "fd12::1"},
		{"Caddy public", "172.20.0.5:1234", []string{"8.8.8.8"}, "8.8.8.8"},
		{"Caddy private", "172.20.0.5:1234", []string{"192.168.1.2"}, "192.168.1.2"},
		{"Caddy IPv6", "[fd12::5]:1234", []string{"2001:4860::1"}, "2001:4860::1"},
		{"loopback proxy", "[::1]:1234", []string{"8.8.8.8"}, "8.8.8.8"},
		{"mapped peer", "[::ffff:172.20.0.5]:1234", []string{"::ffff:8.8.8.8"}, "8.8.8.8"},
		{"missing proxy header", "172.20.0.5:1234", nil, ""},
		{"malformed", "127.0.0.1:1234", []string{"garbage"}, ""},
		{"chained", "127.0.0.1:1234", []string{"192.168.1.2, 8.8.8.8"}, ""},
		{"repeated", "127.0.0.1:1234", []string{"192.168.1.2", "8.8.8.8"}, ""},
		{"link-local zone", "127.0.0.1:1234", []string{"fe80::1%eth0"}, "fe80::1"},
		{"public zone", "127.0.0.1:1234", []string{"2001:4860::1%eth0"}, "2001:4860::1"},
		{"invalid peer", "broken", []string{"127.0.0.1"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/login", nil)
			r.RemoteAddr = tc.peer
			for _, value := range tc.xff {
				r.Header.Add("X-Forwarded-For", value)
			}
			r.Header.Set("X-Real-IP", "127.0.0.1")
			lookup := func(_ context.Context, network, host string) ([]netip.Addr, error) {
				if network != "ip" || host != "caddy" {
					t.Fatal(network, host)
				}
				return []netip.Addr{netip.MustParseAddr("172.20.0.5"), netip.MustParseAddr("fd12::5")}, nil
			}
			got := resolveLoginClientIP(r, lookup)
			want, _ := netip.ParseAddr(tc.want)
			if got != want {
				t.Fatalf("got %v want %v", got, want)
			}
		})
	}
	for _, peer := range []string{"8.8.8.8:1234", "172.20.0.5:1234"} {
		r := httptest.NewRequest("POST", "/login", nil)
		r.RemoteAddr = peer
		r.Header.Set("X-Forwarded-For", "8.8.8.8")
		got := resolveLoginClientIP(r, func(context.Context, string, string) ([]netip.Addr, error) { return nil, errors.New("DNS unavailable") })
		if got.IsValid() {
			t.Fatalf("DNS failure must not fall back to proxy address: %v", got)
		}
	}
}
