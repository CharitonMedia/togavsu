package core

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestModulesHTTPSNetworkAdminUI(t *testing.T) {
	x := newExt(t)
	x.trustKey("HTTPS test", x.priv.Public().(ed25519.PublicKey))
	raw := x.build(func(f map[string][]byte) {
		manifest := strings.Replace(string(f[modules.ManifestFile]), "permissions:\n", "permissions:\n  - scope: module_settings:write\n    reason: Configure the module.\n", 1)
		manifest = strings.Replace(manifest, "network: []", "network:\n  - host_setting: sign_url\n    port: 443\n    reason: Send agreements for signature.", 1)
		manifest = strings.Replace(manifest, "\nsettings:\n", "\nsettings:\n  - key: sign_url\n    label: E-signature server\n    type: string\n    secret: true\n    default: https://default.firm.example\n", 1)
		f[modules.ManifestFile] = []byte(manifest)
	})
	if r := x.admin.upload("/api/v1/modules", nil, raw); r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	check := func(address string) {
		t.Helper()
		tab := x.admin.must(http.StatusOK, "GET", "/admin/modules/matter-clock", nil)
		for _, want := range []string{"Server at the address in the E-signature server setting, port 443", "Send agreements for signature.", "saved address: " + address} {
			if !strings.Contains(tab.body, want) {
				t.Fatalf("missing %q", want)
			}
		}
	}
	check("none")
	x.approveOnTab("matter-clock")
	check("none")
	x.admin.must(http.StatusOK, "PUT", "/api/v1/modules/matter-clock/settings", map[string]string{"sign_url": "https://user:private-password@sign.firm.example/api?secret=private-query"})
	check("sign.firm.example")
	viewer, err := x.app.Modules.IssueContext(context.Background(), x.adminP(), "matter-clock", "")
	if err != nil {
		t.Fatal(err)
	}
	bot := testkit.NewClient(t, x.srv.URL)
	bot.Bearer = x.rt.Last("matter-clock").Secrets["togavsu_api_token"]
	body := map[string]string{"sign_url": "10.0.0.5"}
	refused := bot.Do("PUT", "/api/v1/modules/matter-clock/own-settings", body, modules.ContextHeader, viewer.Token)
	if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body, "only a firm admin") {
		t.Fatalf("REST destination write: %d %s", refused.Code, refused.Body)
	}
	refused = bot.Must(http.StatusOK, "POST", "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "putOwnModuleSettings", "arguments": map[string]any{
			"path": map[string]string{"module_id": "matter-clock"}, "body": body, "context_token": viewer.Token,
		}},
	})
	result, ok := refused.JSON["result"].(map[string]any)
	if !ok || result["isError"] != true || !strings.Contains(refused.Body, "only a firm admin") {
		t.Fatalf("MCP destination write: %s", refused.Body)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:matter-clock' AND field='setting_write_denied:sign_url' AND reason LIKE '%module=matter-clock%'`); n != 2 {
		t.Fatalf("REST and MCP refusal audits: %d", n)
	}
	check("sign.firm.example")
	page := x.admin.must(http.StatusOK, "GET", "/admin/modules/matter-clock", nil)
	for _, secret := range []string{"private-password", "private-query", "default.firm.example"} {
		if strings.Contains(page.body, secret) {
			t.Fatalf("network address display leaked %q", secret)
		}
	}
	x.admin.must(http.StatusSeeOther, "POST", "/admin/modules/settings", url.Values{"module_id": {"matter-clock"}, "setting:sign_url": {"10.0.0.8"}})
	check("10.0.0.8")
	// Ask for a new permission while the installed module keeps its saved address.
	update := x.build(func(f map[string][]byte) {
		manifest := strings.Replace(string(f[modules.ManifestFile]), `version: "1.0.0"`, `version: "1.1.0"`, 1)
		manifest = strings.Replace(manifest, "network: []", "network:\n  - host_setting: sign_url\n    port: 443\n    reason: Send agreements for signature.\n  - host: new.example.com\n    reason: New permission.", 1)
		manifest = strings.Replace(manifest, "settings:", "settings:\n  - key: sign_url\n    label: E-signature server\n    type: string\n    secret: true", 1)
		f[modules.ManifestFile] = []byte(manifest)
	})
	if r := x.admin.upload("/api/v1/modules/matter-clock/update", nil, update); r.code != http.StatusAccepted {
		t.Fatalf("update: %d %s", r.code, r.body)
	}
	check("10.0.0.8")
}
