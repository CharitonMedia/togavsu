package modules_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestPGPublicProxyExpiredCSRFHasOpaqueCORS(t *testing.T) {
	e := newEnv(t)
	e.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/save" {
			t.Error("expired CSRF reached the module")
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
