package supervisor

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func testCaddyfile(t *testing.T, adminListen, httpListen, httpsListen string) string {
	t.Helper()
	raw, err := os.ReadFile("../../deploy/caddy/Caddyfile")
	if err != nil {
		t.Fatal(err)
	}
	_, httpPort, err := net.SplitHostPort(httpListen)
	if err != nil {
		t.Fatal(err)
	}
	_, httpsPort, err := net.SplitHostPort(httpsListen)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(string(raw), "admin unix//run/caddy-admin/admin.sock", "admin "+adminListen+"\n skip_install_trust\n http_port "+httpPort+"\n https_port "+httpsPort, 1)
}

// Adapt the shipped Caddyfile with the same selector as the entrypoint. Tests
// must not maintain another TLS/logging configuration alongside production.
func adaptedCaddyConfig(t *testing.T, upstream, adminListen, httpListen, httpsListen, domain, mode string) map[string]any {
	t.Helper()
	dir := t.TempDir()
	text := testCaddyfile(t, adminListen, httpListen, httpsListen)
	path := filepath.Join(dir, "Caddyfile")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	selector, err := filepath.Abs("../../deploy/caddy/tls-mode.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-eu", "-c", `. "$1"; exec "$2" adapt --config "$3" --adapter caddyfile`, "sh", selector, caddyBinary(t), path)
	cmd.Env = append(os.Environ(), "TOGAVSU_DOMAIN="+domain, "TOGAVSU_TLS="+mode, "CORE_UPSTREAM="+upstream, "XDG_CONFIG_HOME="+dir, "XDG_DATA_HOME="+dir)
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("adapt: %v", err)
	}
	var config map[string]any
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	return config
}

func caddyConfig(t *testing.T, upstream, adminListen, httpListen, httpsListen, domain string) map[string]any {
	t.Helper()
	return adaptedCaddyConfig(t, upstream, adminListen, httpListen, httpsListen, domain, "auto")
}

func TestSwitchPreservesCaddyfilePolicy(t *testing.T) {
	cases := []struct{ domain, mode, issuer string }{
		{"togavsu.yourfirm.com", "auto", "acme"},
		{"localhost", "auto", "internal"},
		{"127.0.0.1", "auto", "internal"},
		{"192.168.1.25", "auto", "internal"},
		{"::1", "auto", "internal"},
		{"printer", "auto", "internal"},
		{"firm.local", "auto", "internal"},
		{"firm.lan", "auto", "internal"},
		{"firm.home", "auto", "internal"},
		{"firm.internal", "auto", "internal"},
		{"firm.test", "auto", "internal"},
		{"firm.localhost", "auto", "internal"},
		{"firm.home.arpa", "auto", "internal"},
		{"firm.invalid", "auto", "internal"},
		{"firm.example", "auto", "internal"},
		{"firm.onion", "auto", "internal"},
		{"firm.alt", "auto", "internal"},
		{"FIRM.LOCAL.", "auto", "internal"},
		{"firm.localdomain", "auto", "internal"},
		{"firm.corp", "auto", "internal"},
		{"firm.private", "auto", "internal"},
		{"firm.intranet", "auto", "internal"},
		{"togavsu.yourfirm.com", "internal", "internal"},
		{"firm.lan", "public", "acme"},
		{"localhost", "public", "acme"},
		{"127.0.0.1", "public", "acme"},
	}
	for _, tc := range cases {
		t.Run(tc.domain+"/"+tc.mode, func(t *testing.T) {
			initial := adaptedCaddyConfig(t, "core:8080", "127.0.0.1:2019", ":80", ":443", tc.domain, tc.mode)
			apps := initial["apps"].(map[string]any)
			policies := apps["tls"].(map[string]any)["automation"].(map[string]any)["policies"].([]any)
			issuers := policies[0].(map[string]any)["issuers"].([]any)
			if issuers[0].(map[string]any)["module"] != tc.issuer {
				t.Fatalf("issuers: %v", issuers)
			}
			if tc.issuer == "acme" && (len(issuers) != 2 || issuers[1].(map[string]any)["ca"] != "https://acme.zerossl.com/v2/DV90") {
				t.Fatalf("public fallback: %v", issuers)
			}
			servers := apps["http"].(map[string]any)["servers"].(map[string]any)
			for _, server := range servers {
				tlsPolicies, _ := server.(map[string]any)["tls_connection_policies"].([]any)
				for _, policy := range tlsPolicies {
					if policy.(map[string]any)["default_sni"] != tc.domain {
						t.Fatalf("default SNI: %v", policy)
					}
				}
			}
			logging := initial["logging"].(map[string]any)["logs"].(map[string]any)["default"].(map[string]any)
			fields := logging["encoder"].(map[string]any)["fields"].(map[string]any)
			if fields["request>uri"].(map[string]any)["regexp"] != `\?.*` || fields["request>headers>Referer"].(map[string]any)["filter"] != "delete" {
				t.Fatalf("redaction: %v", fields)
			}
			live, _ := json.Marshal(initial)
			var posts int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/config/":
					w.Write(live)
				case "/load":
					posts++
					live, _ = io.ReadAll(r.Body)
					w.WriteHeader(http.StatusOK)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			proxy := &CaddyProxy{AdminURL: srv.URL, HTTP: srv.Client(), UpstreamFile: filepath.Join(t.TempDir(), "upstream")}
			for _, upstream := range []string{"core-next:8080", "core-final:8080"} {
				if err := proxy.Switch(context.Background(), upstream); err != nil {
					t.Fatal(err)
				}
				var got map[string]any
				if err := json.Unmarshal(live, &got); err != nil {
					t.Fatal(err)
				}
				var targets []map[string]any
				collectProxyUpstreams(got, &targets)
				if len(targets) != 1 || targets[0]["dial"] != upstream {
					t.Fatalf("upstream: %v", targets)
				}
				targets[0]["dial"] = "core:8080"
				if !reflect.DeepEqual(got, initial) {
					t.Fatalf("switch changed settings beyond the upstream:\n%s", live)
				}
				persisted, err := os.ReadFile(proxy.UpstreamFile)
				if err != nil || string(persisted) != upstream+"\n" {
					t.Fatalf("persisted %q: %v", persisted, err)
				}
			}
			if posts != 2 {
				t.Fatalf("loads: %d", posts)
			}
		})
	}
}

func TestSwitchKeepsIPHandshakeAndSetupLogRedaction(t *testing.T) {
	bin := caddyBinary(t)
	admin, httpPort, httpsPort := freePort(t), freePort(t), freePort(t)
	dir := t.TempDir()
	initial := caddyConfig(t, "127.0.0.1:1", "127.0.0.1:"+admin, "127.0.0.1:"+httpPort, "127.0.0.1:"+httpsPort, "127.0.0.1")
	raw, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "caddy.json")
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "run", "--config", config)
	cmd.Env = append(os.Environ(), "XDG_DATA_HOME="+dir, "XDG_CONFIG_HOME="+dir)
	var logs strings.Builder
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	adminURL := "http://127.0.0.1:" + admin
	waitHTTP(t, adminURL+"/config/", &logs)
	pool := trustCaddyRoot(t, dir, &logs)
	checkHTTPS(t, httpsPort, "127.0.0.1", pool, &logs)
	proxy := &CaddyProxy{AdminURL: adminURL, UpstreamFile: filepath.Join(dir, "upstream")}
	// A reserved, closed loopback port provokes the real proxy error logger.
	next := "127.0.0.1:" + freePort(t)
	if err := proxy.Switch(context.Background(), next); err != nil {
		t.Fatal(err)
	}
	checkHTTPS(t, httpsPort, "127.0.0.1", pool, &logs)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	defer client.CloseIdleConnections()
	req, err := http.NewRequest(http.MethodGet, "https://127.0.0.1:"+httpsPort+"/setup?code=SETUP-QUERY-MUST-NOT-LOG", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Referer", "https://127.0.0.1/setup?code=SETUP-REFERER-MUST-NOT-LOG")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusBadGateway {
		t.Fatalf("proxy status: %d", res.StatusCode)
	}
	// Exercise the shipped edge rules with a live upstream before and after
	// an updater switch. Even a loopback proxy and valid bearer cannot forward
	// the host-only commands; client-supplied forwarding headers are overwritten.
	var calls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, r.Header.Get("X-Forwarded-For"))
	}))
	defer backend.Close()
	for _, upstream := range []string{strings.TrimPrefix(backend.URL, "http://"), strings.TrimPrefix(backend.URL, "http://")} {
		if err := proxy.Switch(context.Background(), upstream); err != nil {
			t.Fatal(err)
		}
		for _, base := range []string{"http://127.0.0.1:" + httpPort, "https://127.0.0.1:" + httpsPort} {
			for _, path := range []string{"/internal/v1/setup-test-install", "/internal/v1/load-sample-firm", "/internal/v1/anything", "/internal/v1/%73etup-test-install"} {
				req, err := http.NewRequest(http.MethodPost, base+path, strings.NewReader(`{}`))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer synthetic-supervisor-secret")
				req.Header.Set("X-Forwarded-For", "127.0.0.1")
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != http.StatusNotFound {
					t.Fatalf("edge forwarded %s%s: %s", base, path, res.Status)
				}
			}
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("internal requests reached core: %d", got)
		}
		req, err := http.NewRequest(http.MethodGet, "https://127.0.0.1:"+httpsPort+"/client", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Forwarded-For", "192.168.1.2, 8.8.8.8")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(body) != "127.0.0.1" {
			t.Fatalf("Caddy trusted spoofed header: %q %v", body, err)
		}
		calls.Store(0)
	}
	cmd.Process.Kill()
	cmd.Wait()
	text := logs.String()
	if !strings.Contains(text, `"uri":"/setup"`) || strings.Contains(text, "SETUP-QUERY-MUST-NOT-LOG") || strings.Contains(text, "SETUP-REFERER-MUST-NOT-LOG") || strings.Contains(text, `"Referer"`) {
		t.Fatalf("runtime log redaction after switch:\n%s", text)
	}
}

func TestSwitchRefusesUnknownCaddyConfig(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"invalid-json", `{`},
		{"trailing-json", `{} {}`},
		{"no-proxy", `{}`},
		{"dynamic-proxy", `{"handler":"reverse_proxy","dynamic_upstreams":{"source":"srv"}}`},
		{"invalid-upstream", `{"handler":"reverse_proxy","upstreams":[{"dial":"invalid"}]}`},
		{"multiple-upstreams", `{"handler":"reverse_proxy","upstreams":[{"dial":"core:8080"},{"dial":"other:8080"}]}`},
		{"multiple-proxies", `[{"handler":"reverse_proxy","upstreams":[{"dial":"core:8080"}]},{"handler":"reverse_proxy","upstreams":[{"dial":"other:8080"}]}]`},
		{"mixed-static-and-dynamic", `[{"handler":"reverse_proxy","upstreams":[{"dial":"core:8080"}]},{"handler":"reverse_proxy"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					io.WriteString(w, tc.raw)
					return
				}
				posts++
			}))
			defer srv.Close()
			file := filepath.Join(t.TempDir(), "upstream")
			if err := os.WriteFile(file, []byte("core:8080\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			proxy := &CaddyProxy{AdminURL: srv.URL, HTTP: srv.Client(), UpstreamFile: file}
			if err := proxy.Switch(context.Background(), "next:8080"); err == nil {
				t.Fatal("unknown config was accepted")
			}
			persisted, err := os.ReadFile(file)
			if posts != 0 || err != nil || string(persisted) != "core:8080\n" {
				t.Fatalf("loads=%d, file=%q: %v", posts, persisted, err)
			}
		})
	}
}

func TestSwitchRollbackPreservesCaddyPolicy(t *testing.T) {
	initial := adaptedCaddyConfig(t, "core:8080", "127.0.0.1:2019", ":80", ":443", "togavsu.yourfirm.com", "public")
	// Preserve exact JSON numbers, including integers too large for float64.
	initial["test_number"] = json.Number("9007199254740993")
	live, _ := json.Marshal(initial)
	loads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/config/" {
			w.Write(live)
			return
		}
		loads++
		live, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	// /load succeeds, then persistence fails; reconciliation must roll back only
	// the upstream and keep the public certificate policy and filters intact.
	blocked := t.TempDir()
	proxy := &CaddyProxy{AdminURL: srv.URL, HTTP: srv.Client(), UpstreamFile: blocked}
	if err := proxy.Switch(context.Background(), "next:8080"); err == nil || errors.Is(err, ErrProxyUnreconciled) {
		t.Fatalf("rollback: %v", err)
	}
	expected, _ := json.Marshal(initial)
	if loads != 2 || string(live) != string(expected) {
		t.Fatalf("rollback changed config after %d loads:\n%s\nwant:\n%s", loads, live, expected)
	}
}
