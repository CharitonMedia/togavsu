package modules

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

type corsTestSettings struct {
	Settings
}

func (corsTestSettings) Get(_ context.Context, key string) (string, error) {
	if key == publicPageMaxBytesKey {
		return "32", nil
	}
	return "60", nil
}

type corsTestRuntime struct {
	Runtime
	url string
}

func (r corsTestRuntime) BaseURL(string) string { return r.url }

func corsTestRoutes(upstream string) http.Handler {
	svc := &Service{
		d:            Deps{Runtime: corsTestRuntime{url: upstream}, Settings: corsTestSettings{}, Now: time.Now},
		installedIDs: map[string]bool{"forms": true},
		cache: map[string]*Installed{
			"forms": {
				Enabled:  true,
				Approved: map[string]bool{"public_pages:serve": true},
				Manifest: Manifest{PublicPages: []PublicPage{{Path: "/save"}}},
			},
		},
	}
	return (&Handler{Svc: svc}).Routes()
}

func TestOpaqueOriginProxyPreflight(t *testing.T) {
	routes := corsTestRoutes("http://unused.example.test")
	requested := []string{"content-type", "x-csrf-token", "hx-request", "if-match", "if-none-match", "if-modified-since", "if-unmodified-since", "x-togavsu-forms-offline", "x-togavsu-autosave-draft", "x-togavsu-autosave-form", "x-togavsu-autosave-check", "x-togavsu-autosave-prepare", "x-togavsu-autosave-revision", "x-togavsu-public-step", "x-togavsu-context-token"}
	for _, path := range []string{"/p/forms/save", "/m/forms/save"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodOptions, path, nil)
			req.Header.Set("Origin", "null")
			req.Header.Set("Access-Control-Request-Method", "POST")
			req.Header.Set("Access-Control-Request-Headers", strings.Join(requested, ", "))
			res := httptest.NewRecorder()
			routes.ServeHTTP(res, req)
			if res.Code != http.StatusNoContent || res.Header().Get("Access-Control-Allow-Origin") != "null" ||
				res.Header().Get("Access-Control-Allow-Credentials") != "true" {
				t.Fatalf("preflight status %d, headers %v", res.Code, res.Header())
			}
			allowed := strings.Split(strings.ToLower(res.Header().Get("Access-Control-Allow-Headers")), ", ")
			for _, name := range requested {
				if !slices.Contains(allowed, name) {
					t.Errorf("preflight did not allow %s", name)
				}
			}
		})
	}
}

func TestPublicAutosaveStatusSharesRateLimit(t *testing.T) {
	routes := corsTestRoutes("http://unused.example.test")
	const path = "/p/forms/removed"
	preflight := httptest.NewRequest(http.MethodOptions, path, nil)
	preflight.Header.Set("Origin", "null")
	preflight.Header.Set("Access-Control-Request-Method", "GET")
	preflight.Header.Set("Access-Control-Request-Headers", "x-togavsu-autosave-check, x-togavsu-autosave-form")
	res := httptest.NewRecorder()
	routes.ServeHTTP(res, preflight)
	if res.Code != http.StatusNoContent {
		t.Fatalf("status check preflight returned %d", res.Code)
	}
	for i := 1; i <= 61; i++ {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Origin", "null")
		req.Header.Set("X-Togavsu-Autosave-Check", "10.example")
		res := httptest.NewRecorder()
		routes.ServeHTTP(res, req)
		want := http.StatusNotFound
		if i == 61 {
			want = http.StatusTooManyRequests
			if res.Header().Get("Retry-After") == "" {
				t.Error("status check rate limit lacked Retry-After")
			}
		}
		if res.Code != want || res.Header().Get("Access-Control-Allow-Origin") != "null" {
			t.Fatalf("status check %d: status %d, want %d, headers %v", i, res.Code, want, res.Header())
		}
	}
}

func TestFrameProxyAutosaveStatus(t *testing.T) {
	module := http.NewServeMux()
	module.Handle("/api/responses/{id}/autosave", forms.AutosaveHandlerWithAuthorization(func(*http.Request, forms.AutosavePatch) (forms.Answers, error) {
		return nil, nil
	}, func(r *http.Request) (string, error) {
		if r.PathValue("id") != "example" {
			t.Errorf("module route saw response ID %q", r.PathValue("id"))
		}
		return r.PathValue("id"), nil
	}))
	upstream := httptest.NewServer(module)
	defer upstream.Close()
	routes := corsTestRoutes(upstream.URL)
	const path = "/m/forms/api/responses/example/autosave"
	post := httptest.NewRequest(http.MethodPost, path, strings.NewReader("name=Avery"))
	post.Header.Set("X-Togavsu-Autosave-Draft", "10.example")
	check := httptest.NewRequest(http.MethodGet, path, nil)
	check.Header.Set("X-Togavsu-Autosave-Check", "10.example")
	prepare := httptest.NewRequest(http.MethodGet, path, nil)
	prepare.Header.Set("X-Togavsu-Autosave-Prepare", "10.example")
	for _, req := range []*http.Request{prepare, post, check} {
		want := "saved"
		if req == prepare {
			want = "not-saved"
		}
		req.Header.Set("Origin", "null")
		res := httptest.NewRecorder()
		routes.ServeHTTP(res, req)
		if res.Code != http.StatusNoContent || res.Header().Get("X-Togavsu-Autosave") != want ||
			res.Header().Get("Access-Control-Allow-Origin") != "null" {
			t.Fatalf("%s: status %d, headers %v", req.Method, res.Code, res.Header())
		}
		if req == prepare {
			revision := res.Header().Get("X-Togavsu-Autosave-Revision")
			post.Header.Set("X-Togavsu-Autosave-Revision", revision)
			check.Header.Set("X-Togavsu-Autosave-Revision", revision)
		}
	}
}

func TestFrameProxyForwardsPublicAddress(t *testing.T) {
	var got http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	routes := corsTestRoutes(upstream.URL)
	for _, tc := range []struct {
		name, proto, forwardedHost, wantProto string
	}{
		{"https", "https", "", "https"},
		{"false forwarded host", "https", "evil.example.test", "https"},
		{"plain http", "", "", "http"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got = nil
			req := httptest.NewRequest(http.MethodGet, "/m/forms/setup", nil)
			req.Host = "firm.example.test"
			if tc.proto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.proto)
			}
			if tc.forwardedHost != "" {
				req.Header.Set("X-Forwarded-Host", tc.forwardedHost)
			}
			req.Header.Set("Cookie", "session=example")
			req.Header.Set("Authorization", "Bearer example")
			res := httptest.NewRecorder()
			routes.ServeHTTP(res, req)
			if res.Code != http.StatusNoContent {
				t.Fatalf("status %d, body %s", res.Code, res.Body)
			}
			if hosts := got.Values("X-Forwarded-Host"); !slices.Equal(hosts, []string{"firm.example.test"}) {
				t.Errorf("X-Forwarded-Host = %q", hosts)
			}
			if protos := got.Values("X-Forwarded-Proto"); !slices.Equal(protos, []string{tc.wantProto}) {
				t.Errorf("X-Forwarded-Proto = %q, want %q", protos, tc.wantProto)
			}
			for _, name := range []string{"Cookie", "Authorization"} {
				if v := got.Get(name); v != "" {
					t.Errorf("module received %s %q", name, v)
				}
			}
		})
	}
}

func TestPublicRateLimitPreflightExemption(t *testing.T) {
	for _, tc := range []struct {
		name, origin, method, headers string
		want, limited                 int
	}{
		{"header preflight", "null", "POST", "x-csrf-token", http.StatusNoContent, http.StatusNoContent},
		{"missing headers", "null", "POST", "", http.StatusNoContent, http.StatusTooManyRequests},
		{"missing method", "null", "", "x-csrf-token", http.StatusNoContent, http.StatusTooManyRequests},
		{"regular origin", "https://forms.example.test", "POST", "x-csrf-token", http.StatusNotFound, http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := corsTestRoutes("http://unused.example.test")
			for i := 0; i <= 60; i++ {
				req := httptest.NewRequest(http.MethodOptions, "/p/forms/removed", nil)
				req.Header.Set("Origin", tc.origin)
				req.Header.Set("Access-Control-Request-Method", tc.method)
				req.Header.Set("Access-Control-Request-Headers", tc.headers)
				res := httptest.NewRecorder()
				routes.ServeHTTP(res, req)
				want := tc.want
				if i == 60 {
					want = tc.limited
				}
				if res.Code != want || (tc.origin == "null" && res.Header().Get("Access-Control-Allow-Origin") != "null") {
					t.Fatalf("preflight %d: status %d, want %d, headers %v", i+1, res.Code, want, res.Header())
				}
			}
		})
	}
}

func TestUnknownPublicModuleIDsShareLimiter(t *testing.T) {
	routes := corsTestRoutes("http://unused.example.test")
	for i := 0; i <= 60; i++ {
		method, want := http.MethodPost, http.StatusNotFound
		if i%2 == 1 {
			method, want = http.MethodOptions, http.StatusNoContent
		}
		if i == 60 {
			want = http.StatusTooManyRequests
		}
		req := httptest.NewRequest(method, fmt.Sprintf("/p/Unknown-%d/save", i), nil)
		req.RemoteAddr = fmt.Sprintf("192.0.2.%d:1000", i+1)
		req.Header.Set("Origin", "null")
		res := httptest.NewRecorder()
		routes.ServeHTTP(res, req)
		if res.Code != want || res.Header().Get("Access-Control-Allow-Origin") != "null" {
			t.Fatalf("unknown module %d: status %d, want %d, headers %v", i, res.Code, want, res.Header())
		}
		if i == 60 && res.Header().Get("Retry-After") == "" {
			t.Fatal("rate limit response did not include Retry-After")
		}
	}
	req := httptest.NewRequest(http.MethodOptions, "/p/forms/save", nil)
	req.Header.Set("Origin", "null")
	res := httptest.NewRecorder()
	routes.ServeHTTP(res, req)
	if res.Code != http.StatusNoContent {
		t.Fatalf("known module preflight shares unknown module limit: %d", res.Code)
	}
}

func TestSaturatedUnknownPublicAdmissionSkipsModuleLookup(t *testing.T) {
	now := time.Now()
	svc := &Service{installedIDs: map[string]bool{}, d: Deps{
		Settings: corsTestSettings{},
		Now:      func() time.Time { return now },
	}}
	for range 60 {
		if wait, err := svc.admitPublic(context.Background(), ""); wait != 0 || err != nil {
			t.Fatalf("fill shared bucket: wait %s, error %v", wait, err)
		}
	}
	// A valid slug would reach the module database on a manifest cache miss.
	// No module database is configured. The limiter still reads the live setting.
	routes := (&Handler{Svc: svc}).Routes()
	for i := range 3 {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/p/missing-%d/save", i), nil)
		req.Header.Set("Origin", "null")
		res := httptest.NewRecorder()
		routes.ServeHTTP(res, req)
		if res.Code != http.StatusTooManyRequests || res.Header().Get("Retry-After") != "60" ||
			res.Header().Get("Access-Control-Allow-Origin") != "null" {
			t.Fatalf("saturated bucket: status %d, headers %v", res.Code, res.Header())
		}
	}
}

// A module that limits or records visitors by address has to see the visitor, not the
// proxy in front of the core: with the proxy's address, all visitors share one limit.
func TestPublicProxyPassesOnlyTheVisitorAddress(t *testing.T) {
	got := make(chan []string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got <- r.Header.Values("X-Forwarded-For")
	}))
	defer upstream.Close()
	routes := corsTestRoutes(upstream.URL)
	for _, tc := range []struct{ name, peer, header, want string }{
		{"behind a proxy", "192.168.240.4:41000", "203.0.113.7", "203.0.113.7"},
		{"another visitor behind it", "192.168.240.4:41001", "203.0.113.8", "203.0.113.8"},
		{"made-up hop before the proxy's", "192.168.240.4:41002", "198.51.100.1, 203.0.113.7", "203.0.113.7"},
		{"IPv6 visitor", "192.168.240.4:41003", "2001:db8::7", "2001:db8::7"},
		{"no proxy, made-up header", "203.0.113.9:41004", "198.51.100.1", "203.0.113.9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/p/forms/save", nil)
			req.RemoteAddr = tc.peer
			req.Header.Set("X-Forwarded-For", tc.header)
			res := httptest.NewRecorder()
			routes.ServeHTTP(res, req)
			if res.Code != http.StatusOK {
				t.Fatalf("status %d: %s", res.Code, res.Body)
			}
			if hops := <-got; !slices.Equal(hops, []string{tc.want}) {
				t.Fatalf("the module was told %q, want only %q", hops, tc.want)
			}
		})
	}
}

func TestPublicProxyRejectedReplaysAreHeld(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available for public proxy replay check")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("X-Togavsu-Autosave-Prepare") != "" {
			w.Header().Set("X-Togavsu-Autosave", "not-saved")
			w.Header().Set("X-Togavsu-Autosave-Revision", "1")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/save" || r.Header.Get("X-Togavsu-Forms-Offline") != "1" {
			t.Errorf("unexpected proxied replay: %s %s, offline %q", r.Method, r.URL.Path, r.Header.Get("X-Togavsu-Forms-Offline"))
		}
		w.Header().Set("X-Togavsu-Autosave", "saved")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	server := httptest.NewServer(corsTestRoutes(upstream.URL))
	defer server.Close()

	script := filepath.Join("..", "..", "pkg", "modulekit", "forms", "offline_queue_test.js")
	out, err := exec.Command(node, script, "--public-proxy", server.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("public proxy replay: %v\n%s", err, out)
	}
}
