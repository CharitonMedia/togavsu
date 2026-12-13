package scanner

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type proxyResolver func(context.Context, string) ([]net.IPAddr, error)

func (f proxyResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return f(ctx, host)
}

func TestProxyRefusesRebindingAndRedirects(t *testing.T) {
	for _, tc := range []struct{ name, target string }{
		{"private", "http://10.1.2.3/private"},
		{"metadata", "http://169.254.169.254/token"},
		{"loopback", "http://127.0.0.1/private"},
		{"marketplace DNS", "http://togavsu-marketplace/private"},
		{"rebound DNS", "http://registry.example.test/again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, tc.target, http.StatusFound) }))
			defer target.Close()
			resolutions, dials := 0, 0
			proxy := networkProxy{resolver: proxyResolver(func(_ context.Context, host string) ([]net.IPAddr, error) {
				if host == "registry.example.test" {
					resolutions++
					if resolutions == 1 {
						return []net.IPAddr{{IP: net.ParseIP("203.0.113.1")}}, nil
					}
				}
				return []net.IPAddr{{IP: net.ParseIP("172.18.0.2")}}, nil
			}), dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				dials++
				if address != "203.0.113.1:80" {
					t.Errorf("unvetted address: %s", address)
				}
				return (&net.Dialer{}).DialContext(ctx, network, target.Listener.Addr().String())
			}}
			server := httptest.NewServer(proxy)
			defer server.Close()
			proxyURL, _ := url.Parse(server.URL)
			transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport}
			res, err := client.Get("http://registry.example.test/start")
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != http.StatusForbidden || dials != 1 {
				t.Fatalf("status=%d dials=%d", res.StatusCode, dials)
			}
		})
	}
}

func TestProxyCONNECTRefusesPrivateAnswers(t *testing.T) {
	for _, ip := range []string{"10.0.0.2", "169.254.169.254", "127.0.0.1", "::ffff:192.168.1.1", "fd00::1"} {
		t.Run(ip, func(t *testing.T) {
			p := networkProxy{resolver: proxyResolver(func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("203.0.113.1")}, {IP: net.ParseIP(ip)}}, nil
			}), dial: func(context.Context, string, string) (net.Conn, error) {
				t.Fatal("dialed a mixed public/private answer")
				return nil, nil
			}}
			req := httptest.NewRequest(http.MethodConnect, "http://registry.example.test:443", nil)
			req.Host = "registry.example.test:443"
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatal(rec.Code)
			}
		})
	}
}

func TestToolProxyEnvironmentForRunAndStreaming(t *testing.T) {
	for _, key := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy", "NO_PROXY", "no_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(key, "bypass.invalid")
	}
	ctx := context.WithValue(context.Background(), proxyKey{}, "http://127.0.0.1:3128")
	ctx = context.WithValue(ctx, tempDirectoryKey{}, t.TempDir())
	script := `printf '%s\n' "$HTTPS_PROXY" "$HTTP_PROXY" "$https_proxy" "$http_proxy" "$NO_PROXY" "$no_proxy" "$TMPDIR"`
	want := strings.Repeat("http://127.0.0.1:3128\n", 4) + "\n\n" + ctx.Value(tempDirectoryKey{}).(string) + "\n"
	out, stderr, err := (ExecRunner{}).Run(ctx, "sh", "-c", script)
	if err != nil || string(out) != want {
		t.Fatalf("env: %q %s %v", out, stderr, err)
	}
	var stream strings.Builder
	stderr, err = (ExecRunner{}).RunTo(ctx, &stream, "sh", "-c", script)
	if err != nil || stream.String() != want {
		t.Fatalf("stream env: %q %s %v", stream.String(), stderr, err)
	}
}

func TestProxyForwardsPublicHTTPAndKeepsAuthority(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "registry.example.test" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("incorrect forwarded headers")
		}
		_, _ = io.WriteString(w, "public image")
	}))
	defer target.Close()
	p := networkProxy{resolver: proxyResolver(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("203.0.113.1")}}, nil
	}), dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "203.0.113.1:80" {
			t.Errorf("unvetted dial: %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, target.Listener.Addr().String())
	}}
	req := httptest.NewRequest("GET", "http://registry.example.test/image", nil)
	req.Header.Set("Proxy-Authorization", "secret")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "public image" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
