//go:build !demo

package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/demo"
)

func TestNormalBuildDemoDisabled(t *testing.T) {
	if demo.Enabled {
		t.Fatal("normal build enables demo")
	}
	a := sampleApp(t)
	admin := setupSample(t, a)
	for _, path := range []string{"/api/v1/health", "/login"} {
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		if path == "/api/v1/health" && !strings.Contains(w.Body.String(), `"demo":false`) {
			t.Fatal(w.Body.String())
		}
		if strings.Contains(w.Body.String(), "Public demo.") || strings.Contains(w.Body.String(), "/demo/sign-in/") {
			t.Fatal("normal page contains demo UI")
		}
	}
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/demo/sign-in/Admin", nil))
	if w.Code != 404 {
		t.Fatalf("demo route registered: %d %s", w.Code, w.Body.String())
	}
	if _, err := a.Settings.Set(context.Background(), "updates.paused", "true", admin); err != nil {
		t.Fatal("normal setting locked", err)
	}
}
