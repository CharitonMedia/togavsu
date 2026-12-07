//go:build !demo

package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

func TestNormalBuildDemoDisabled(t *testing.T) {
	if demo.Enabled {
		t.Fatal("normal build enables demo")
	}
	a, srv := start(t, testDSN(t))
	firstRun(t, srv.URL)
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
		if path == "/login" && (!strings.Contains(w.Body.String(), `action="/login"`) || strings.Contains(w.Body.String(), "Username: Demo")) {
			t.Fatal("normal sign-in page lost its email and password form")
		}
	}
	// The demo's printed Demo/Demo login means nothing outside the demo build.
	demoLoginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("email=Demo&password=Demo"))
	demoLoginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, demoLoginReq)
	if w.Code == http.StatusSeeOther {
		t.Fatalf("Demo/Demo signed in on a normal build: %s", w.Header().Get("Location"))
	}
	w = httptest.NewRecorder()
	a.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/demo/sign-in/Admin", nil))
	if w.Code != 404 {
		t.Fatalf("demo route registered: %d %s", w.Code, w.Body.String())
	}
	// The demo's host-only setup routes do not exist in a normal build, even from loopback.
	for _, path := range []string{"/internal/v1/setup-test-install", "/internal/v1/load-sample-firm"} {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		r.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code == http.StatusOK {
			t.Fatalf("%s answered in a normal build", path)
		}
	}
	users, err := identity.NewPG(a.Pool).Users().List(context.Background(), repository.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var admin domain.Principal
	for _, u := range users.Items {
		roles, _ := domain.ParseRoles(u.Roles)
		p := domain.Principal{UserID: u.ID, Roles: roles, Source: domain.SourceService}
		if u.Active && u.ID != domain.SystemUserID && p.HasRole(domain.RoleAdmin) {
			admin = p
		}
	}
	if _, err := a.Settings.Set(context.Background(), "updates.paused", "true", admin); err != nil {
		t.Fatal("normal setting locked", err)
	}
}
