package core

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestMKT08LegacyNetworkInstallsAndShowsWarning(t *testing.T) {
	x := newExt(t)
	x.trustKey("Legacy network", x.priv.Public().(ed25519.PublicKey))
	raw := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]), "network: []", "", 1))
	})
	r := x.admin.upload("/api/v1/modules", nil, raw)
	if r.code != http.StatusAccepted {
		t.Fatalf("legacy install: %d %s", r.code, r.body)
	}
	tab := x.admin.must(http.StatusOK, "GET", "/admin/modules/matter-clock", nil)
	for _, want := range []string{modules.LegacyNetworkReason, "Can connect to any public internet address"} {
		if !strings.Contains(tab.body, want) {
			t.Fatalf("install screen omits %q", want)
		}
	}
	x.approveOnTab("matter-clock")
	installed, err := x.app.Modules.Installed(context.Background(), "matter-clock")
	if err != nil || installed.Version != "1.0.0" || len(installed.ApprovedNetwork) != 1 || installed.ApprovedNetwork[0].Host != "*" || x.rt.Last("matter-clock").Egress != "proxy" {
		t.Fatalf("legacy runtime: %+v %v", installed, err)
	}
	view, err := x.app.Modules.Get(context.Background(), x.adminP(), "matter-clock")
	if err != nil || !view.Enabled {
		t.Fatalf("legacy module stopped: %+v %v", view, err)
	}
}
