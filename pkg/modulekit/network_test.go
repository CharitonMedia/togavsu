package modulekit_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func TestHTTPClientHonorsProxyEnvironment(t *testing.T) {
	// ProxyFromEnvironment caches its first environment read. A child process gives
	// this behavior test a clean cache without depending on other tests' ordering.
	if os.Getenv("TOGAVSU_KIT_PROXY_CHILD") == "1" {
		client := modulekit.HTTPClient()
		transport, ok := client.Transport.(*http.Transport)
		if !ok {
			t.Fatal("missing HTTP transport")
		}
		proxyAddress := os.Getenv("TOGAVSU_KIT_PROXY_ADDRESS")
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != proxyAddress {
				return nil, fmt.Errorf("outside dial refused by test: %s", address)
			}
			return (&net.Dialer{}).DialContext(ctx, network, address)
		}
		res, err := client.Get("http://api.example.invalid/invoices")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || string(body) != "proxied" {
			t.Fatalf("body=%s err=%v", body, err)
		}
		return
	}
	calls := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.String() != "http://api.example.invalid/invoices" {
			t.Errorf("proxy URL %s", r.URL)
		}
		w.Write([]byte("proxied"))
	}))
	defer proxy.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestHTTPClientHonorsProxyEnvironment$")
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if key != "HTTP_PROXY" && key != "HTTPS_PROXY" && key != "http_proxy" && key != "https_proxy" && key != "NO_PROXY" && key != "no_proxy" && key != "TOGAVSU_KIT_PROXY_CHILD" {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "HTTP_PROXY="+proxy.URL, "HTTPS_PROXY="+proxy.URL, "NO_PROXY=", "TOGAVSU_KIT_PROXY_CHILD=1", "TOGAVSU_KIT_PROXY_ADDRESS="+proxy.Listener.Addr().String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("proxy client: %v %s", err, out)
	}
	if calls != 1 {
		t.Fatalf("proxy calls %d", calls)
	}
}
