package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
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
	reports := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/listings/matter-clock":
			json.NewEncoder(w).Encode(marketplace.Listing{ID: "matter-clock", ModuleID: "matter-clock", Name: "Matter Clock", Version: "1.0.0"})
		case "/v1/listings":
			json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
		case "/v1/signing-keys", "/v1/alerts":
			json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
		case "/v1/listings/matter-clock/versions/1.0.0/package":
			json.NewEncoder(w).Encode(signed)
		case "/v1/reports":
			reports++
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"message":"The listing is under review."}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/modules.marketplace_address", map[string]any{"value": server.URL})
	x.admin.must(http.StatusAccepted, "POST", "/api/v1/modules", map[string]string{"source": "marketplace", "listing_id": "matter-clock", "version": "1.0.0"})
	tab := x.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil)
	if !strings.Contains(tab.body, `class="warning">Can connect to any internet address`) || !strings.Contains(tab.body, "Connect to the firm mail server.") {
		t.Fatalf("missing network warning/reason: %s", tab.body)
	}
	x.approveOnTab("matter-clock")
	tab = x.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil)
	for _, want := range []string{`action="/admin/modules/report"`, `name="reason" required`, `Report this module`} {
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
	if denied.code != http.StatusForbidden || reports != 0 {
		t.Fatalf("CSRF: %d %s reports=%d", denied.code, denied.body, reports)
	}
	notice, problem := x.tabForm(x.admin, "report", url.Values{"module_id": {"matter-clock"}, "reason": {"Unexpected mail access."}}, nil)
	if problem != "" || !strings.Contains(notice, "The listing is under review.") || reports != 1 {
		t.Fatalf("notice=%s problem=%s reports=%d", notice, problem, reports)
	}
	v, err := x.app.Modules.Get(context.Background(), x.adminP(), "matter-clock")
	if err != nil || !v.Enabled {
		t.Fatalf("report changed enabled state: %+v %v", v, err)
	}
}
