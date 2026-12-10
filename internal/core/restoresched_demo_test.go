//go:build demo

package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// The public demo has no restores: every signed-in visitor's notice is none, a
// restore is refused as before, and the supervisor is never asked, even when one
// is configured.
func TestDemoRestoreNoticeIsAlwaysNone(t *testing.T) {
	var asked atomic.Int32
	sup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		writeJSON(w, http.StatusOK, map[string]any{"restores": []any{}})
	}))
	defer sup.Close()
	dsn := testDSN(t)
	a, err := Open(context.Background(), Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "fictional.example.test", DataDir: dataDir(t, dsn),
		SupervisorURL: sup.URL, SupervisorSecret: supSecret, NoBackground: true, MailEvery: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	setupSample(t, a)
	if _, err := a.LoadSampleFirm(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"Admin", "Staff", "Client"} {
		w := demoRequest(a, "POST", "/demo/sign-in/"+role, "", nil, "")
		if w.Code != http.StatusSeeOther {
			t.Fatalf("%s sign-in %d", role, w.Code)
		}
		cookies := w.Result().Cookies()
		var csrf string
		for _, c := range cookies {
			if c.Name != sessionCookie {
				csrf = c.Value
			}
		}
		n := demoRequest(a, "GET", "/api/v1/restore-notice", "", cookies, "")
		var body map[string]any
		if err := json.Unmarshal(n.Body.Bytes(), &body); err != nil || n.Code != http.StatusOK || body["state"] != "none" {
			t.Fatalf("%s notice %d %s", role, n.Code, n.Body.String())
		}
		if role == "Admin" {
			for _, call := range [][2]string{{"POST", "/api/v1/restores"}, {"GET", "/api/v1/restores/scheduled"}, {"DELETE", "/api/v1/restores/scheduled"}} {
				r := demoRequest(a, call[0], call[1], `{"backup_id":"20261112T090000Z-0123456789abcdef","passphrase":"x"}`, cookies, csrf)
				var problem map[string]any
				_ = json.Unmarshal(r.Body.Bytes(), &problem)
				if r.Code != http.StatusForbidden || problem["message"] != demo.Unavailable {
					t.Fatalf("demo %s %s: %d %s", call[0], call[1], r.Code, r.Body.String())
				}
			}
		}
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the demo asked the supervisor %d times", n)
	}
}
