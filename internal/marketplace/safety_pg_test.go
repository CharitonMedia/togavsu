package marketplace_test

import (
	"encoding/json"
	"fmt"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	service "github.com/CharitonMedia/togavsu/marketplace"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPGMalwareAlertDelivery(t *testing.T) {
	w := newWorld(t)
	w.inst.m = []marketplace.InstalledModule{{ID: "matter-clock", Version: "1.0.0"}}
	srv := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/alerts":
			json.NewEncoder(out).Encode(map[string]any{"data": []marketplace.Alert{{ID: "malware-1", ModuleID: "matter-clock", Kind: marketplace.KindMalware, CreatedAt: w.now}}})
		default:
			http.NotFound(out, r)
		}
	}))
	defer srv.Close()
	w.set.m["modules.marketplace_address"] = srv.URL
	for i := 0; i < 2; i++ {
		res, err := w.svc.Check(w.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && (len(res.New) != 1 || res.New[0].Kind != marketplace.KindMalware) {
			t.Fatalf("alerts: %+v", res)
		}
	}
	if n := w.count(`SELECT COUNT(*) FROM module_alerts WHERE kind='malware'`); n != 1 {
		t.Fatalf("malware alerts: %d", n)
	}
	if n := w.count(`SELECT COUNT(*) FROM notifications WHERE kind='module_alert'`); n != 2 {
		t.Fatalf("notifications: %d", n)
	}
	if n := w.count(`SELECT COUNT(*) FROM mail_outbox WHERE kind='module_alert'`); n != 1 {
		t.Fatalf("mail: %d", n)
	}
	var body string
	if err := w.db.QueryRowContext(w.ctx, `SELECT body FROM mail_outbox WHERE kind='module_alert'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, marketplace.Warning(marketplace.KindMalware, "")) || !strings.Contains(body, "Nothing has been switched off. You decide") {
		t.Fatalf("mail body: %s", body)
	}
}

// A real marketplace report rescan bans the author and emits alerts which the
// core ingests through /v1/alerts, preserving firm control of installed modules.
func TestPGMarketplaceMalwareBanReachesInstalledFirms(t *testing.T) {
	w := newWorld(t)
	w.publish("matter-clock", "1.0.0")
	w.publish("other-module", "1.0.0")
	w.inst.m = []marketplace.InstalledModule{{ID: "matter-clock", Version: "1.0.0"}, {ID: "other-module", Version: "1.0.0"}}
	var database atomic.Uint64
	database.Store(27800)
	scanner := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("s", 32) {
			t.Error("bad scanner authorization")
		}
		out.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/database" && r.Method == http.MethodGet {
			fmt.Fprintf(out, `{"clamav_db":"%d/Dec 7 2026"}`, database.Load())
			return
		}
		if r.URL.Path != "/v1/scan" || r.Method != http.MethodPost {
			t.Error("bad scanner request")
		}
		fmt.Fprintf(out, `{"verdict":"malware","engine":{"clamav_db":"%d/Dec 7 2026"},"malware":[{"where":"image","path":"app/fixture","signature":"Test.Malware"}],"image":{"available":true,"digest_matches":true}}`, database.Load())
	}))
	defer scanner.Close()
	cfg := service.Defaults()
	// Synthetic mail and registry fixtures retain the real verification gate.
	cfg.SMTPHost = "smtp.example.test"
	cfg.MailFrom = "market@example.test"
	cfg.OperatorEmail = "operator@example.test"
	cfg.AllowedInsecureRegistries = []string{"example.test", "ghcr.io"}
	cfg.ScannerURL = scanner.URL
	cfg.ScannerTokenFile = filepath.Join(t.TempDir(), "scanner-token")
	if err := os.WriteFile(cfg.ScannerTokenFile, []byte(strings.Repeat("s", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.marketService.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := w.marketService.Report("192.0.2.1", service.Report{ModuleID: "matter-clock", Version: "1.0.0", Reason: "Unexpected traffic.", Source: "firm"}); err != nil {
		t.Fatal(err)
	}
	before, err := w.svc.Check(w.ctx)
	if err != nil || len(before.New) != 0 {
		t.Fatalf("hiding sent an alert: %+v %v", before, err)
	}
	if err := w.marketService.ScanTick(w.ctx); err != nil {
		t.Fatal(err)
	}
	result, err := w.svc.Check(w.ctx)
	if err != nil || len(result.New) != 0 {
		t.Fatalf("unverified hit alerted firms: %+v %v", result, err)
	}
	if code, _ := w.call("GET", "/v1/listings/matter-clock/versions/1.0.0/package", "", nil); code != http.StatusGone {
		t.Fatal("hit package still served")
	}
	if code, _ := w.call("GET", "/v1/listings/other-module/versions/1.0.0/package", "", nil); code != http.StatusOK {
		t.Fatal("hit pulled another listing")
	}
	if code, b := w.call("GET", "/v1/signing-keys", "", nil); code != http.StatusOK || !strings.Contains(string(b), w.keyID) {
		t.Fatal("hit revoked key")
	}
	if len(w.inst.m) != 2 {
		t.Fatal("hit removed installed module")
	}
	// An updated database automatically confirms the hit and reaches installed firms.
	database.Store(27801)
	if err := w.marketService.ScanTick(w.ctx); err != nil {
		t.Fatal(err)
	}
	result, err = w.svc.Check(w.ctx)
	if err != nil || len(result.New) != 2 {
		t.Fatalf("marketplace alerts: %+v %v", result, err)
	}
	kinds := map[string]string{}
	for _, alert := range result.New {
		kinds[alert.ModuleID] = alert.Kind
	}
	if kinds["matter-clock"] != marketplace.KindMalware || kinds["other-module"] != marketplace.KindPull {
		t.Fatalf("ban kinds: %v", kinds)
	}
	for _, id := range []string{"matter-clock", "other-module"} {
		if code, b := w.call("GET", "/v1/listings/"+id+"/versions/1.0.0/package", "", nil); code != http.StatusGone || !strings.Contains(string(b), `"code":"yanked"`) {
			t.Fatalf("pulled %s: %d %s", id, code, b)
		}
	}
	if code, b := w.call("POST", "/v1/sessions", "", map[string]string{"email": "author@example.test", "password": "synthetic author password"}); code != http.StatusForbidden || !strings.Contains(string(b), `"code":"author_banned"`) {
		t.Fatalf("banned login: %d %s", code, b)
	}
	if code, b := w.call("GET", "/v1/signing-keys", "", nil); code != http.StatusOK || strings.Contains(string(b), w.keyID) {
		t.Fatalf("revoked signing key: %d %s", code, b)
	}
	var body string
	if err := w.db.QueryRowContext(w.ctx, `SELECT body FROM mail_outbox WHERE kind='module_alert' AND body LIKE '%Disable it now.%'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, marketplace.Warning(marketplace.KindMalware, "")) || !strings.Contains(body, "Nothing has been switched off. You decide") {
		t.Fatalf("firm warning: %s", body)
	}
	if len(w.inst.m) != 2 {
		t.Fatal("ban removed an installed module")
	}
	again, err := w.svc.Check(w.ctx)
	if err != nil || len(again.New) != 0 {
		t.Fatalf("duplicate alerts: %+v %v", again, err)
	}
}
