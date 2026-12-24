package modules_test

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

// A module the firm signed itself is listed with how it was installed and who signed its
// current package, and keeps its Quick Create links.
func TestPGPrivateModuleKeepsQuickCreate(t *testing.T) {
	e := newEnv(t)
	raw := e.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = append(f[modules.ManifestFile], []byte("\nquick_create:\n  - id: private-link\n    title: Synthetic private link\n    path: /phone\n")...)
	})
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != 202 {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	e.approveAll("matter-clock")
	got, err := e.svc.InstalledModules(e.ctx)
	if err != nil || len(got) != 1 {
		t.Fatalf("installed %v %v", got, err)
	}
	if e.count(`SELECT COUNT(*) FROM core.trusted_signing_keys WHERE key_id = $1`, got[0].KeyID) != 1 || got[0].Source != "local" {
		t.Fatalf("installed %+v", got[0])
	}
	links := e.svc.QuickCreates(e.ctx, e.admin)
	if len(links) != 1 || links[0].Title != "Synthetic private link" {
		t.Fatalf("quick create %+v", links)
	}
}
