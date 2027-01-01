package core

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
	service "github.com/CharitonMedia/togavsu/marketplace"
)

func TestModulesNetworkAndReportAdminUI(t *testing.T) {
	x := newExt(t)
	x.trustKey("Safety test", x.priv.Public().(ed25519.PublicKey))
	raw := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]), "network: []", "network:\n  - host: \"*\"\n    reason: Connect to the firm mail server.", 1))
	})
	var signed marketplace.SignedPackage
	if err := json.Unmarshal(raw, &signed); err != nil {
		t.Fatal(err)
	}
	// Use the real marketplace handler so its actual answer reaches the core UI.
	cfg := service.Defaults()
	// Synthetic mail and registry fixtures retain the real verification gate.
	cfg.SMTPHost = "smtp.example.test"
	cfg.MailFrom = "market@example.test"
	cfg.OperatorEmail = "operator@example.test"
	cfg.AllowedInsecureRegistries = []string{"example.test", "ghcr.io"}
	cfg.SecureCookies = false
	cfg.IPRequestsPerMinute = 1000
	cfg.ReportWindowDays = 1
	cfg.ScannerTokenFile = filepath.Join(t.TempDir(), "scanner-token")
	if err := os.WriteFile(cfg.ScannerTokenFile, []byte(strings.Repeat("s", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	// This scanner fixture exposes the same database metadata as the real scanner.
	var scanDatabase atomic.Value
	scanDatabase.Store("27800/Dec 6 2026")
	var scanReply atomic.Value
	scanReply.Store(`{"verdict":"clean","image":{"available":true,"digest_matches":true,"exposed_ports":["8080/tcp"]}}`)
	scanner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("s", 32) {
			t.Error("bad scanner authorization")
		}
		if r.URL.Path == "/v1/database" && r.Method == http.MethodGet {
			json.NewEncoder(w).Encode(map[string]any{"clamav_db": scanDatabase.Load()})
			return
		}
		if r.URL.Path != "/v1/scan" || r.Method != http.MethodPost {
			t.Error("bad scanner request")
		}
		var reply map[string]any
		if err := json.Unmarshal([]byte(scanReply.Load().(string)), &reply); err != nil {
			t.Error(err)
		}
		reply["engine"] = map[string]any{"clamav_db": scanDatabase.Load()}
		json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(scanner.Close)
	cfg.ScannerURL = scanner.URL
	marketTime := time.Now().UTC()
	var clockOffset atomic.Int64
	marketNow := func() time.Time { return marketTime.Add(time.Duration(clockOffset.Load())) }
	m, err := service.Open(t.TempDir(), time.Hour, marketNow)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := service.NewServer(m, cfg, strings.Repeat("o", 32), marketNow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.RegisterAuthor("Safety author", "safety@example.test", "synthetic safety password"); err != nil {
		t.Fatal(err)
	}
	var token string
	m.SetMailSender(func(_ context.Context, msg service.Message) error {
		if strings.Contains(msg.Body, "token=") {
			token = strings.TrimSpace(strings.SplitN(msg.Body, "token=", 2)[1])
		}
		return nil
	})
	if err := m.MailTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if token == "" {
		t.Fatal("verification mail missing")
	}
	if err := m.VerifyEmail(token); err != nil {
		t.Fatal(err)
	}
	login, err := m.Login("safety@example.test", "synthetic safety password")
	if err != nil {
		t.Fatal(err)
	}
	author, err := m.Author(login)
	if err != nil {
		t.Fatal(err)
	}
	key, err := m.AddKey(author, marketplace.PublicKeyPEM(x.priv.Public().(ed25519.PublicKey)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.VerifyKey(author, key.KeyID, marketplace.Sign(x.priv, marketplace.KeyProofMessage(key.KeyID, key.Challenge))); err != nil {
		t.Fatal(err)
	}
	packageBytes, err := base64.StdEncoding.DecodeString(signed.PackageBase64)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Publish(author, service.Upload{Package: packageBytes, Signature: signed.Signature, KeyID: key.KeyID}); err != nil {
		t.Fatal(err)
	}
	if err := m.ScanTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	var reports atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/reports" {
			reports.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(body))
			var report map[string]string
			if err := json.Unmarshal(body, &report); err != nil {
				t.Error(err)
			}
			if report["module_id"] != "matter-clock" || report["version"] != "1.0.0" || report["source"] != "firm" || report["reason"] != "Unexpected mail access." {
				t.Errorf("report wire: %s", body)
			}
		}
		srv.Handler().ServeHTTP(w, r)
	}))
	defer server.Close()
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/modules.marketplace_address", map[string]any{"value": server.URL})
	x.admin.must(http.StatusAccepted, "POST", "/api/v1/modules", map[string]string{"source": "marketplace", "listing_id": "matter-clock", "version": "1.0.0"})
	tab := x.admin.must(http.StatusOK, "GET", "/admin/modules/matter-clock", nil)
	if !strings.Contains(tab.body, `<strong class="mod-warn">Any public address</strong>`) || !strings.Contains(tab.body, "Connect to the firm mail server.") {
		t.Fatalf("missing network warning/reason: %s", tab.body)
	}
	x.approveOnTab("matter-clock")
	tab = x.admin.must(http.StatusOK, "GET", "/admin/modules/matter-clock", nil)
	for _, want := range []string{`action="/admin/modules/report"`, `name="reason" required`, `Send report`} {
		if !strings.Contains(tab.body, want) {
			t.Fatalf("missing %s", want)
		}
	}
	if r := x.staff.do("POST", "/api/v1/modules/matter-clock/report", map[string]string{"reason": "Unexpected mail access."}); r.code != http.StatusForbidden {
		t.Fatalf("staff: %d %s", r.code, r.body)
	}
	// Real session writes must pass CSRF before the marketplace can see a report.
	csrf := x.admin.csrf
	x.admin.csrf = ""
	denied := x.admin.do("POST", "/api/v1/modules/matter-clock/report", map[string]string{"reason": "Unexpected mail access."})
	x.admin.csrf = csrf
	if denied.code != http.StatusForbidden || reports.Load() != 0 {
		t.Fatalf("CSRF: %d %s reports=%d", denied.code, denied.body, reports.Load())
	}
	notice, problem := x.tabForm(x.admin, "report", url.Values{"module_id": {"matter-clock"}, "reason": {"Unexpected mail access."}}, nil)
	if problem != "" || !strings.Contains(notice, "Report sent. The listing is hidden while the marketplace rescans it.") || strings.Contains(strings.ToLower(notice), "review") || reports.Load() != 1 {
		t.Fatalf("notice=%s problem=%s reports=%d", notice, problem, reports.Load())
	}
	// A worse automatic scan keeps the hold and the admin message explains why.
	scanReply.Store(`{"verdict":"clean","image":{"available":true,"digest_matches":true},"vulnerabilities":[{"id":"CVE-new","severity":"HIGH"}]}`)
	if err := m.ScanTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	flagged, err := x.app.Market.Check(context.Background())
	if err != nil || len(flagged.New) != 1 || flagged.New[0].Kind != marketplace.KindFlag {
		t.Fatalf("worse report rescan flag: %+v %v", flagged, err)
	}
	clockOffset.Store(int64(2 * 24 * time.Hour))
	notice, problem = x.tabForm(x.admin, "report", url.Values{"module_id": {"matter-clock"}, "reason": {"Unexpected mail access."}}, nil)
	if problem != "" || notice != "Report sent. Hidden after a report: the last automatic rescan found new security issues; it returns when a rescan clears them." {
		t.Fatalf("worse notice=%s problem=%s", notice, problem)
	}
	scanReply.Store(`{"verdict":"clean","image":{"available":true,"digest_matches":true}}`)
	// A clean rescan closes the first report. The per-module report window
	// still prevents a repeat from the same client IP.
	if err := m.ScanTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	closedRepeat := x.admin.do("POST", "/api/v1/modules/matter-clock/report", map[string]string{"reason": "Unexpected mail access."})
	if closedRepeat.code != http.StatusTooManyRequests || !strings.Contains(closedRepeat.body, `"code":"rate_limited"`) {
		t.Fatalf("closed report window: %d %s", closedRepeat.code, closedRepeat.body)
	}
	// During the 30-day protection period, both the tab and JSON answer
	// say the report was received without hiding this image again.
	clockOffset.Store(int64(4 * 24 * time.Hour))
	notice, problem = x.tabForm(x.admin, "report", url.Values{"module_id": {"matter-clock"}, "reason": {"Unexpected mail access."}}, nil)
	if problem != "" || notice != "Report sent. This version passed a recent report rescan, so it stays listed." {
		t.Fatalf("protected notice=%s problem=%s", notice, problem)
	}
	clockOffset.Store(int64(6 * 24 * time.Hour))
	protected := x.admin.do("POST", "/api/v1/modules/matter-clock/report", map[string]string{"reason": "Unexpected mail access."})
	if protected.code != http.StatusOK || !strings.Contains(protected.body, `"status":"received_protected"`) || !strings.Contains(protected.body, `"hidden":false`) {
		t.Fatalf("protected answer: %d %s", protected.code, protected.body)
	}
	// The JSON route accepts a new report after the report window elapses.
	clockOffset.Store(int64(40 * 24 * time.Hour))
	accepted := x.admin.do("POST", "/api/v1/modules/matter-clock/report", map[string]string{"reason": "Unexpected mail access."})
	if accepted.code != http.StatusOK || !strings.Contains(accepted.body, `"status":"rescan_queued"`) || !strings.Contains(accepted.body, `"hidden":true`) {
		t.Fatalf("report answer: %d %s", accepted.code, accepted.body)
	}
	// A duplicate report preserves the marketplace's rate limit and answer.
	limited := x.admin.do("POST", "/api/v1/modules/matter-clock/report", map[string]string{"reason": "Unexpected mail access."})
	if limited.code != http.StatusTooManyRequests || !strings.Contains(limited.body, `"code":"rate_limited"`) {
		t.Fatalf("report limit: %d %s", limited.code, limited.body)
	}
	// The core install route preserves the temporary rescan answer.
	install := x.admin.do("POST", "/api/v1/modules", map[string]string{"source": "marketplace", "listing_id": "matter-clock", "version": "1.0.0"})
	if install.code != http.StatusGone || !strings.Contains(install.body, `"code":"under_review"`) {
		t.Fatalf("hidden install: %d %s", install.code, install.body)
	}
	v, err := x.app.Modules.Get(context.Background(), x.adminP(), "matter-clock")
	if err != nil || !v.Enabled {
		t.Fatalf("report changed enabled state: %+v %v", v, err)
	}
	// One hit only pulls the listing. The automatic recheck with a newer
	// database must verify it before the core receives the ban alert.
	scanReply.Store(`{"verdict":"malware","malware":[{"where":"image","path":"app/fixture","signature":"Test.Malware"}],"image":{"available":true,"digest_matches":true}}`)
	if err := m.ScanTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	pending, err := x.app.Market.Check(context.Background())
	if err != nil || len(pending.New) != 1 || pending.New[0].Kind != marketplace.KindPull || !strings.Contains(pending.New[0].Warning, "pending automatic verification") {
		t.Fatalf("pending malware pull alert: %+v %v", pending, err)
	}
	tab = x.admin.must(http.StatusOK, "GET", "/admin?tab=modules&view=advanced", nil)
	if !strings.Contains(tab.body, "pending automatic verification") || strings.Contains(tab.body, "Disable it now") {
		t.Fatalf("pending warning on admin page: %s", tab.body)
	}
	v, err = x.app.Modules.Get(context.Background(), x.adminP(), "matter-clock")
	if err != nil || !v.Enabled {
		t.Fatalf("pending alert changed enabled state: %+v %v", v, err)
	}
	scanDatabase.Store("27801/Dec 7 2026")
	if err := m.ScanTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	checked, err := x.app.Market.Check(context.Background())
	if err != nil || len(checked.New) != 1 || checked.New[0].Kind != marketplace.KindMalware {
		t.Fatalf("malware alert: %+v %v", checked, err)
	}
	tab = x.admin.must(http.StatusOK, "GET", "/admin?tab=modules&view=advanced", nil)
	if !strings.Contains(tab.body, marketplace.Warning(marketplace.KindMalware, "")) || !strings.Contains(tab.body, "Nothing is switched off remotely: you decide") {
		t.Fatalf("malware warning on admin page: %s", tab.body)
	}
	v, err = x.app.Modules.Get(context.Background(), x.adminP(), "matter-clock")
	if err != nil || !v.Enabled {
		t.Fatalf("malware alert changed enabled state: %+v %v", v, err)
	}

}
