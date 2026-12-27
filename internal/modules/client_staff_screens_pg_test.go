package modules_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestPGClientRefusedStaffModuleTabs(t *testing.T) {
	e := newEnv(t)
	e.user("Cora Client", "cora@client.example", domain.RoleClient)
	raw := e.build(func(f map[string][]byte) {
		replace(f, modules.ManifestFile,
			"  - id: hours\n    title: Matter Clock\n    placement: home\n    path: /tab\n",
			"  - id: hours\n    title: Matter Clock\n    placement: home\n    path: /tab\n"+
				"  - id: unfiled\n    title: Unfiled email\n    placement: home\n    path: /tab\n")
	})
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	e.approveAll("matter-clock")

	for _, path := range []string{"/modules/matter-clock/tabs/hours", "/modules/matter-clock/tabs/unfiled"} {
		r := e.do("GET", path, nil, e.as("client")...)
		if r.code != http.StatusNotFound {
			t.Errorf("client GET %s: %d %s", path, r.code, r.body)
		}
		if strings.Contains(r.body, "Unfiled email") || strings.Contains(r.body, "/m/matter-clock/") {
			t.Errorf("client GET %s leaked the staff frame", path)
		}
		for _, who := range []string{"staff", "attorney", "admin"} {
			got := e.do("GET", path, nil, e.as(who)...)
			if got.code != http.StatusOK || !strings.Contains(got.body, "/m/matter-clock/") {
				t.Errorf("%s GET %s: %d %s", who, path, got.code, got.body)
			}
		}
	}
	if r := e.do("GET", "/portal", nil, e.as("client")...); r.code != http.StatusOK {
		t.Fatalf("client portal: %d %s", r.code, r.body)
	}
}
