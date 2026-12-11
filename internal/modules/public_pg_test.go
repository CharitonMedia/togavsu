package modules_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestPGUnknownPublicModuleIDsShareLimiter(t *testing.T) {
	e := newEnv(t)
	routes := e.h.Routes()
	for i := 0; i <= 60; i++ {
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/p/missing-%d/save", i), nil)
		req.Header.Set("Origin", "null")
		res := httptest.NewRecorder()
		routes.ServeHTTP(res, req)
		want := http.StatusNotFound
		if i == 60 {
			want = http.StatusTooManyRequests
		}
		if res.Code != want || res.Header().Get("Access-Control-Allow-Origin") != "null" {
			t.Fatalf("unknown module %d: status %d, want %d, headers %v", i, res.Code, want, res.Header())
		}
	}
}

func TestPGPublicProxyExpiredCSRFHasOpaqueCORS(t *testing.T) {
	e := newEnv(t)
	e.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/save" {
			if r.Method != http.MethodGet || r.Header.Get("X-Togavsu-Autosave-Prepare") != "example" {
				t.Error("expired CSRF reached the module")
			}
			w.Header().Set("X-Togavsu-Autosave", "not-saved")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	res := e.do("POST", "/api/v1/modules", e.build(func(f map[string][]byte) {
		replace(f, modules.ManifestFile, "permissions:\n", "permissions:\n  - scope: public_pages:serve\n    reason: Public forms.\n")
		replace(f, modules.ManifestFile, "tabs:\n", "public_pages:\n  - path: /save\ntabs:\n")
	}), e.as("admin")...)
	if res.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", res.code, res.body)
	}
	e.approveAll("matter-clock")

	prepare, err := http.NewRequest(http.MethodGet, e.srv.URL+"/p/matter-clock/save", nil)
	if err != nil {
		t.Fatal(err)
	}
	prepare.Header.Set("Origin", "null")
	prepare.Header.Set("X-Togavsu-Autosave-Prepare", "example")
	prepared, err := http.DefaultClient.Do(prepare)
	if err != nil {
		t.Fatal(err)
	}
	prepared.Body.Close()
	if prepared.StatusCode != http.StatusNoContent || prepared.Header.Get("Access-Control-Allow-Origin") != "null" ||
		prepared.Header.Get("X-Togavsu-Autosave") != "not-saved" {
		t.Fatalf("preparation status %d, headers %v", prepared.StatusCode, prepared.Header)
	}

	secret := e.rt.Last("matter-clock").Secrets["togavsu_webhook_secret"]
	token, err := modules.IssueSignedPublicCSRF([]byte(secret), "matter-clock", time.Minute, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/p/matter-clock/save", strings.NewReader("name=Old"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "null")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set(modules.PublicCSRFHeader, token)
	rejected, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer rejected.Body.Close()
	if rejected.StatusCode != http.StatusForbidden || rejected.Header.Get("Access-Control-Allow-Origin") != "null" ||
		rejected.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("expired CSRF status %d, headers %v", rejected.StatusCode, rejected.Header)
	}
}
