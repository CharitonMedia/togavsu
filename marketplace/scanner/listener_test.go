package scanner

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
)

// ProxyFromEnvironment caches its environment process-wide, just as in each
// crane/trivy child. Use a fresh child to test the real environment selection.
func TestToolEnvironmentRedirectClient(t *testing.T) {
	start := os.Getenv("SCANNER_REDIRECT_TEST_URL")
	if start == "" {
		return
	}
	u, err := url.Parse(start)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := http.ProxyFromEnvironment(&http.Request{URL: u})
	if err != nil || proxy == nil {
		t.Fatalf("registry did not use environment proxy: %v %v", proxy, err)
	}
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		proxy, err := http.ProxyFromEnvironment(r)
		if err != nil || proxy != nil {
			t.Errorf("loopback did not bypass proxy: %v %v", proxy, err)
		}
		return nil
	}}
	res, err := client.Get(start)
	if res != nil {
		res.Body.Close()
	}
	if err == nil {
		t.Fatal("registry redirect reached scanner API")
	}
}

func TestRegistryRedirectCannotReachLoopbackAPI(t *testing.T) {
	service := fixture(t, "clean")
	callsBefore, err := os.ReadFile(os.Getenv("CALLS"))
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"127.0.0.1", "127.0.0.2", "localhost", "::1", "::ffff:127.0.0.1"} {
		t.Run(host, func(t *testing.T) {
			bind := host
			if bind == "localhost" {
				bind = "127.0.0.1"
			}
			listener, err := net.Listen("tcp", net.JoinHostPort(bind, "0"))
			if err != nil {
				t.Fatal(err)
			}
			var handled, proxied atomic.Int64
			api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handled.Add(1)
				service.ServeHTTP(w, r)
			}))
			api.Listener.Close()
			api.Listener = APIListener(listener)
			api.Start()
			defer api.Close()
			targetURL := "http://" + net.JoinHostPort(host, portOf(t, listener.Addr().String())) + "/v1/scan"
			registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxied.Add(1)
				http.Redirect(w, r, targetURL, http.StatusFound)
			}))
			defer registry.Close()
			proxy := httptest.NewServer(networkProxy{resolver: proxyResolver(func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("203.0.113.1")}}, nil
			}), dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, registry.Listener.Addr().String())
			}})
			defer proxy.Close()
			cmd := exec.Command(os.Args[0], "-test.run=^TestToolEnvironmentRedirectClient$")
			cmd.Env = append(toolEnvironment(context.WithValue(context.Background(), proxyKey{}, proxy.URL)), "SCANNER_REDIRECT_TEST_URL=http://registry.example.test/start")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("environment client: %v\n%s", err, out)
			}
			if handled.Load() != 0 || proxied.Load() != 1 {
				t.Fatalf("API handled=%d registry requests=%d", handled.Load(), proxied.Load())
			}
		})
	}
	callsAfter, err := os.ReadFile(os.Getenv("CALLS"))
	if err != nil || string(callsAfter) != string(callsBefore) {
		t.Fatalf("redirect executed scanner tools: %s %v", callsAfter, err)
	}
}

func portOf(t *testing.T, address string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestPlainProxyRequestTouchesNothing(t *testing.T) {
	p := networkProxy{resolver: proxyResolver(func(context.Context, string) ([]net.IPAddr, error) {
		t.Error("plain request reached DNS")
		return nil, errors.New("unexpected lookup")
	}), dial: func(context.Context, string, string) (net.Conn, error) {
		t.Error("plain request reached dial")
		return nil, errors.New("unexpected dial")
	}}
	server := httptest.NewServer(p)
	defer server.Close()
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	res, err := (&http.Client{Transport: transport}).Get(server.URL + "/v1/scan")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("plain proxy request: %s", res.Status)
	}
	_, _ = io.Copy(io.Discard, res.Body)
}
