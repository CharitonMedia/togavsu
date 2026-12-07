package core

import (
	"crypto/ed25519"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestModulesHTTPSNetworkAdminUI(t *testing.T) {
	x := newExt(t)
	x.trustKey("HTTPS test", x.priv.Public().(ed25519.PublicKey))
	raw := x.build(func(f map[string][]byte) {
		manifest := strings.Replace(string(f[modules.ManifestFile]), "network: []", "network:\n  - host_setting: sign_url\n    port: 443\n    reason: Send agreements for signature.", 1)
		manifest = strings.Replace(manifest, "settings:", "settings:\n  - key: sign_url\n    label: E-signature server\n    type: string", 1)
		f[modules.ManifestFile] = []byte(manifest)
	})
	if r := x.admin.upload("/api/v1/modules", nil, raw); r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	check := func() {
		t.Helper()
		tab := x.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil)
		for _, want := range []string{"Server at the address in the E-signature server setting, port 443", "Send agreements for signature."} {
			if !strings.Contains(tab.body, want) {
				t.Fatalf("missing %q", want)
			}
		}
	}
	check()
	x.approveOnTab("matter-clock")
	check()
}
