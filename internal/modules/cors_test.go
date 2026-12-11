package modules

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
		d: Deps{Runtime: corsTestRuntime{url: upstream}, Settings: corsTestSettings{}, Now: time.Now},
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
	requested := []string{"content-type", "x-csrf-token", "hx-request", "if-match", "if-unmodified-since", "x-togavsu-forms-offline"}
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

func TestPublicProxyOversizeReplayIsHeld(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available for public proxy replay check")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
